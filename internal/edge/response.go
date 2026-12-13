package edge

import (
	"bytes"
	"encoding/json"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
)

type oaUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details,omitempty"`
}

func toOAUsage(u schema.Usage) oaUsage {
	o := oaUsage{PromptTokens: u.Input, CompletionTokens: u.Output, TotalTokens: u.Input + u.Output}
	if u.CachedInput > 0 {
		o.PromptTokensDetails = &struct {
			CachedTokens int `json:"cached_tokens"`
		}{u.CachedInput}
	}
	if u.Reasoning > 0 {
		o.CompletionTokensDetails = &struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		}{u.Reasoning}
	}
	return o
}

// EncodeChatResponse renders a complete response as an OpenAI
// chat.completion object.
func EncodeChatResponse(r *schema.ChatResponse, model string, includeReasoning bool) []byte {
	type fn struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}
	type call struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function fn     `json:"function"`
	}
	msg := struct {
		Role             string  `json:"role"`
		Content          *string `json:"content"`
		ReasoningContent string  `json:"reasoning_content,omitempty"`
		ToolCalls        []call  `json:"tool_calls,omitempty"`
	}{Role: "assistant"}
	if r.Text != "" || len(r.ToolCalls) == 0 {
		msg.Content = &r.Text
	}
	if includeReasoning {
		msg.ReasoningContent = r.Reasoning
	}
	for _, tc := range r.ToolCalls {
		msg.ToolCalls = append(msg.ToolCalls, call{ID: tc.ID, Type: "function", Function: fn{tc.Name, tc.Arguments}})
	}
	type choice struct {
		Index        int    `json:"index"`
		Message      any    `json:"message"`
		FinishReason string `json:"finish_reason"`
	}
	out := struct {
		ID      string   `json:"id"`
		Object  string   `json:"object"`
		Created int64    `json:"created"`
		Model   string   `json:"model"`
		Choices []choice `json:"choices"`
		Usage   oaUsage  `json:"usage"`
	}{
		ID: r.ID, Object: "chat.completion", Created: time.Now().Unix(), Model: model,
		Choices: []choice{{Message: msg, FinishReason: r.Finish}}, Usage: toOAUsage(r.Usage),
	}
	if out.ID == "" {
		out.ID = "chatcmpl-" + NewID()
	}
	b, _ := json.Marshal(out)
	return b
}

// StreamEncoder turns canonical events into OpenAI chunk SSE events. The
// constant start of every chunk is built once, so each event costs one
// append of the delta.
type StreamEncoder struct {
	model            string
	prefix           []byte // data: {"id":..,"object":..,"created":..,"model":..,"choices":[{"index":0,"delta":
	head             []byte // data: {"id":..,"object":..,"created":..,"model":..,
	includeUsage     bool
	includeReasoning bool
	started          bool
	raw              bool // upstream chunks are forwarded as-is
}

// NewStreamEncoder prepares an encoder for one response.
func NewStreamEncoder(model string, includeUsage, includeReasoning bool) *StreamEncoder {
	head := []byte(`data: {"id":"chatcmpl-` + NewID() + `","object":"chat.completion.chunk","created":` +
		strconv.FormatInt(time.Now().Unix(), 10) + `,"model":`)
	head = appendString(head, model)
	head = append(head, ',')
	prefix := append(append([]byte{}, head...), `"choices":[{"index":0,"delta":`...)
	return &StreamEncoder{model: model, prefix: prefix, head: head, includeUsage: includeUsage, includeReasoning: includeReasoning}
}

const chunkEnd = `,"finish_reason":null}]}` + "\n\n"

// Encode appends the SSE bytes for ev to dst. Raw events are copied as
// they are. Events the client did not ask for produce nothing.
func (e *StreamEncoder) Encode(dst []byte, ev schema.StreamEvent) []byte {
	if ev.Kind == schema.EvRaw {
		e.started, e.raw = true, true
		dst = append(dst, "data: "...)
		dst = appendWithModel(dst, ev.Data, e.model)
		return append(dst, "\n\n"...)
	}
	if e.raw && (ev.Kind == schema.EvFinish || ev.Kind == schema.EvUsage) {
		// The forwarded upstream chunks already carried the finish reason
		// and, if the client asked for it, the usage.
		return dst
	}
	if !e.started && ev.Kind != schema.EvUsage && ev.Kind != schema.EvError {
		e.started = true
		dst = append(dst, e.prefix...)
		dst = append(dst, `{"role":"assistant","content":""}`...)
		dst = append(dst, chunkEnd...)
	}
	switch ev.Kind {
	case schema.EvText:
		dst = append(dst, e.prefix...)
		dst = append(dst, `{"content":`...)
		dst = appendString(dst, string(ev.Data))
		dst = append(dst, '}')
		dst = append(dst, chunkEnd...)
	case schema.EvReasoning:
		if !e.includeReasoning {
			return dst
		}
		dst = append(dst, e.prefix...)
		dst = append(dst, `{"reasoning_content":`...)
		dst = appendString(dst, string(ev.Data))
		dst = append(dst, '}')
		dst = append(dst, chunkEnd...)
	case schema.EvToolStart:
		dst = append(dst, e.prefix...)
		dst = append(dst, `{"tool_calls":[{"index":`...)
		dst = strconv.AppendInt(dst, int64(ev.ToolIndex), 10)
		dst = append(dst, `,"id":`...)
		dst = appendString(dst, ev.ToolID)
		dst = append(dst, `,"type":"function","function":{"name":`...)
		dst = appendString(dst, ev.ToolName)
		dst = append(dst, `,"arguments":""}}]}`...)
		dst = append(dst, chunkEnd...)
	case schema.EvToolArgs:
		dst = append(dst, e.prefix...)
		dst = append(dst, `{"tool_calls":[{"index":`...)
		dst = strconv.AppendInt(dst, int64(ev.ToolIndex), 10)
		dst = append(dst, `,"function":{"arguments":`...)
		dst = appendString(dst, string(ev.Data))
		dst = append(dst, `}}]}`...)
		dst = append(dst, chunkEnd...)
	case schema.EvFinish:
		dst = append(dst, e.prefix...)
		dst = append(dst, `{},"finish_reason":`...)
		dst = appendString(dst, ev.Finish)
		dst = append(dst, "}]}\n\n"...)
	case schema.EvUsage:
		if !e.includeUsage {
			return dst
		}
		u, _ := json.Marshal(toOAUsage(ev.Usage))
		dst = append(dst, e.head...)
		dst = append(dst, `"choices":[],"usage":`...)
		dst = append(dst, u...)
		dst = append(dst, "}\n\n"...)
	case schema.EvError:
		dst = append(dst, "data: "...)
		dst = append(dst, ErrorBody(ev.Err.Status, ev.Err.Class.String(), ev.Err.Message)...)
		dst = append(dst, "\n\n"...)
	}
	return dst
}

// Done is the stream terminator.
const Done = "data: [DONE]\n\n"

// End appends what closes the stream.
func (e *StreamEncoder) End(dst []byte) []byte { return append(dst, Done...) }

// WithModel returns a copy of a JSON response with its "model" set to
// model. The gateway answers with the model name the client asked for on
// every route, whether it translated the response or forwarded the
// provider's own bytes; the provider's name for it is in X-Gateway-Model.
func WithModel(b []byte, model string) []byte { return appendWithModel(nil, b, model) }

// appendWithModel appends b to dst with the value of the first "model"
// field replaced. It scans bytes instead of decoding, because it runs on
// every forwarded stream chunk. Inside a JSON string a quote is escaped, so
// an unescaped "model" followed by a colon can only be a key.
func appendWithModel(dst, b []byte, model string) []byte {
	key := []byte(`"model"`)
	for off := 0; ; {
		i := bytes.Index(b[off:], key)
		if i < 0 {
			return append(dst, b...)
		}
		j := skipSpace(b, off+i+len(key))
		if j < len(b) && b[j] == ':' {
			if start := skipSpace(b, j+1); start < len(b) && b[start] == '"' {
				for end := start + 1; end < len(b); end++ {
					if b[end] == '\\' {
						end++
						continue
					}
					if b[end] == '"' {
						dst = append(dst, b[:start]...)
						dst = appendString(dst, model)
						return append(dst, b[end+1:]...)
					}
				}
			}
		}
		off += i + len(key)
	}
}

func skipSpace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	return i
}

const hex = "0123456789abcdef"

// appendString appends s as a JSON string. Invalid UTF-8 becomes U+FFFD,
// as encoding/json does.
func appendString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= 0x20 && c != '"' && c != '\\' {
				i++
				continue
			}
			dst = append(dst, s[start:i]...)
			switch c {
			case '"', '\\':
				dst = append(dst, '\\', c)
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			dst = append(dst, s[start:i]...)
			dst = append(dst, `�`...)
			i++
			start = i
			continue
		}
		i += size
	}
	dst = append(dst, s[start:]...)
	return append(dst, '"')
}
