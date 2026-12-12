// Reads a stored request and response (ADR-0028) as a conversation: who said
// what, in order. Bodies are in whichever format the client used (OpenAI Chat
// or Responses, Anthropic Messages, Gemini), and a response may be one JSON
// document or a stream of server-sent events. Anything not understood comes
// back as null, and the page falls back to the raw text.

export interface Turn {
  /** system, user, assistant, tool, or the provider's own word (model). */
  role: string;
  text: string;
  /** Set when the text is a tool call or a tool's result, not prose. */
  tool?: boolean;
}

type Json = Record<string, unknown>;
const isObj = (v: unknown): v is Json =>
  typeof v === "object" && v !== null && !Array.isArray(v);
const str = (v: unknown) => (typeof v === "string" ? v : "");
const pretty = (v: unknown) =>
  typeof v === "string" ? v : JSON.stringify(v, null, 2);

/** The text of a message's content: a string, or a list of typed parts. */
function partsText(content: unknown): string {
  if (typeof content === "string") return content;
  if (content == null) return "";
  if (!Array.isArray(content))
    return isObj(content) && "text" in content
      ? str(content.text)
      : pretty(content);
  return content
    .map((p) => {
      if (typeof p === "string") return p;
      if (!isObj(p)) return "";
      switch (p.type) {
        case "image":
        case "image_url":
        case "input_image":
          return "[image]";
        case "document":
        case "file":
        case "input_file":
          return "[file]";
        case "tool_use":
          return `${str(p.name)}(${pretty(p.input)})`;
        case "tool_result":
          return partsText(p.content);
        case "thinking":
          return str(p.thinking);
      }
      if ("text" in p) return str(p.text);
      if (isObj(p.functionCall))
        return `${str(p.functionCall.name)}(${pretty(p.functionCall.args)})`;
      if (isObj(p.functionResponse)) return pretty(p.functionResponse.response);
      if (isObj(p.inlineData)) return "[file]";
      return pretty(p);
    })
    .filter(Boolean)
    .join("\n\n");
}

/** A content list that is only tool calls or tool results. */
function isToolContent(content: unknown): boolean {
  return (
    Array.isArray(content) &&
    content.length > 0 &&
    content.every(
      (p) =>
        isObj(p) &&
        (p.type === "tool_use" ||
          p.type === "tool_result" ||
          "functionCall" in p ||
          "functionResponse" in p),
    )
  );
}

/** The turns of a request body, or null when it is not a chat request. */
export function requestTurns(body: string): Turn[] | null {
  let j: unknown;
  try {
    j = JSON.parse(body);
  } catch {
    return null;
  }
  if (!isObj(j)) return null;
  const turns: Turn[] = [];
  // Anthropic and Gemini keep the system prompt outside the messages.
  if (j.system) turns.push({ role: "system", text: partsText(j.system) });
  if (isObj(j.systemInstruction))
    turns.push({ role: "system", text: partsText(j.systemInstruction.parts) });
  if (typeof j.instructions === "string")
    turns.push({ role: "system", text: j.instructions });

  const list = Array.isArray(j.messages)
    ? j.messages
    : Array.isArray(j.contents)
      ? j.contents
      : Array.isArray(j.input)
        ? j.input
        : null;
  if (list) {
    for (const m of list) {
      if (!isObj(m)) continue;
      const content = m.content ?? m.parts ?? m.output ?? m.arguments;
      let text = partsText(content);
      // OpenAI puts tool calls beside the content.
      if (Array.isArray(m.tool_calls)) {
        const calls = m.tool_calls
          .filter(isObj)
          .map((c) =>
            isObj(c.function)
              ? `${str(c.function.name)}(${str(c.function.arguments)})`
              : pretty(c),
          );
        text = [text, ...calls].filter(Boolean).join("\n\n");
      }
      const role =
        str(m.role) ||
        (m.type === "function_call_output" ? "tool" : str(m.type)) ||
        "user";
      turns.push({
        role,
        text,
        tool:
          role === "tool" ||
          isToolContent(content) ||
          (!partsText(content) && !!m.tool_calls),
      });
    }
  } else if (typeof j.input === "string") {
    turns.push({ role: "user", text: j.input });
  } else if (typeof j.prompt === "string") {
    turns.push({ role: "user", text: j.prompt });
  }
  return turns.length ? turns : null;
}

/** Collects a reply from complete documents or stream events, in order. */
class Reply {
  text = "";
  calls: { name: string; args: string }[] = [];
  error = "";

  /** One JSON document: a whole response, or one stream event's data. */
  feed(j: unknown) {
    if (Array.isArray(j)) return j.forEach((x) => this.feed(x)); // Gemini's JSON-array stream
    if (!isObj(j)) return;
    if (isObj(j.error)) this.error ||= str(j.error.message) || pretty(j.error);
    // OpenAI Chat: a whole message, or a delta.
    if (Array.isArray(j.choices) && isObj(j.choices[0])) {
      const c = j.choices[0];
      const m = isObj(c.message) ? c.message : isObj(c.delta) ? c.delta : null;
      if (m) {
        this.text += str(m.content);
        if (Array.isArray(m.tool_calls))
          for (const t of m.tool_calls.filter(isObj)) {
            const f = isObj(t.function) ? t.function : {};
            const i = typeof t.index === "number" ? t.index : this.calls.length;
            this.calls[i] ??= { name: "", args: "" };
            this.calls[i].name += str(f.name);
            this.calls[i].args += str(f.arguments);
          }
      }
      return;
    }
    // Anthropic: a whole message, or stream events.
    if (j.type === "message" && Array.isArray(j.content)) {
      for (const b of j.content.filter(isObj)) {
        if (b.type === "text") this.text += str(b.text);
        if (b.type === "tool_use")
          this.calls.push({ name: str(b.name), args: JSON.stringify(b.input) });
      }
      return;
    }
    if (
      j.type === "content_block_start" &&
      isObj(j.content_block) &&
      j.content_block.type === "tool_use"
    ) {
      this.calls.push({ name: str(j.content_block.name), args: "" });
      return;
    }
    if (j.type === "content_block_delta" && isObj(j.delta)) {
      if (j.delta.type === "text_delta") this.text += str(j.delta.text);
      if (j.delta.type === "input_json_delta" && this.calls.length)
        this.calls[this.calls.length - 1].args += str(j.delta.partial_json);
      return;
    }
    // OpenAI Responses.
    if (j.type === "response.output_text.delta") {
      this.text += str(j.delta);
      return;
    }
    if (typeof j.output_text === "string") {
      this.text += j.output_text;
      return;
    }
    // Gemini.
    if (
      Array.isArray(j.candidates) &&
      isObj(j.candidates[0]) &&
      isObj(j.candidates[0].content)
    ) {
      const parts = j.candidates[0].content.parts;
      if (Array.isArray(parts))
        for (const p of parts.filter(isObj)) {
          this.text += str(p.text);
          if (isObj(p.functionCall))
            this.calls.push({
              name: str(p.functionCall.name),
              args: JSON.stringify(p.functionCall.args),
            });
        }
    }
  }

  turns(): Turn[] | null {
    const out: Turn[] = [];
    if (this.text) out.push({ role: "assistant", text: this.text });
    for (const c of this.calls)
      out.push({
        role: "assistant",
        text: `${c.name}(${prettyArgs(c.args)})`,
        tool: true,
      });
    if (this.error) out.push({ role: "error", text: this.error });
    return out.length ? out : null;
  }
}

function prettyArgs(args: string): string {
  try {
    return JSON.stringify(JSON.parse(args), null, 2);
  } catch {
    return args;
  }
}

/** Whether a body is a stream of server-sent events. */
export const isEventStream = (body: string) =>
  /^(data|event):/m.test(body.slice(0, 200));

/** The reply in a response body, or null when none can be read from it. */
export function responseTurns(body: string): Turn[] | null {
  const r = new Reply();
  if (isEventStream(body)) {
    for (const line of body.split("\n")) {
      if (!line.startsWith("data:")) continue;
      const data = line.slice(5).trim();
      if (!data || data === "[DONE]") continue;
      try {
        r.feed(JSON.parse(data));
      } catch {
        // A line cut by the size limit, or not JSON: skip it.
      }
    }
  } else {
    try {
      r.feed(JSON.parse(body));
    } catch {
      return null;
    }
  }
  return r.turns();
}

/** JSON indented for reading; anything else (a stream's events) as it was. */
export function prettyBody(text: string): string {
  try {
    return JSON.stringify(JSON.parse(text), null, 2);
  } catch {
    return text;
  }
}

/**
 * A body as a value for the JSON viewer: the parsed document, or for a
 * stream, `{ streamed_data: [...] }` with one entry per event's data (a line
 * that is not JSON, such as one cut by the size limit, stays a string).
 * Null when it is neither.
 */
export function bodyValue(text: string): unknown {
  if (!text) return null;
  if (isEventStream(text)) {
    const events: unknown[] = [];
    for (const line of text.split("\n")) {
      if (!line.startsWith("data:")) continue;
      const data = line.slice(5).trim();
      if (!data || data === "[DONE]") continue;
      try {
        events.push(JSON.parse(data));
      } catch {
        events.push(data);
      }
    }
    return { streamed_data: events };
  }
  try {
    return JSON.parse(text);
  } catch {
    return null;
  }
}
