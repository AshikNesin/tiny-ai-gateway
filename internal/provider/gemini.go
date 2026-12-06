package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
	"github.com/ashiknesin/tiny-ai-gateway/internal/secret"
	"github.com/ashiknesin/tiny-ai-gateway/internal/sse"
)

// Gemini translates to and from the generateContent API.
type Gemini struct{}

var geminiSupported = map[string]bool{
	"model": true, "messages": true, "tools": true, "tool_choice": true, "max_tokens": true,
	"max_completion_tokens": true, "temperature": true, "top_p": true, "stop": true, "stream": true,
	"stream_options": true, "reasoning_effort": true, "n": true, "include_reasoning": true,
	"response_format": true, "parallel_tool_calls": true,
}

// Authorize sets x-goog-api-key.
func (Gemini) Authorize(h http.Header, key secret.Secret) { h.Set("x-goog-api-key", key.Reveal()) }

type gPart struct {
	Text             string        `json:"text,omitempty"`
	Thought          bool          `json:"thought,omitempty"`
	InlineData       *gBlob        `json:"inlineData,omitempty"`
	FileData         *gFile        `json:"fileData,omitempty"`
	FunctionCall     *gFuncCall    `json:"functionCall,omitempty"`
	FunctionResponse *gFuncResults `json:"functionResponse,omitempty"`
}

type gBlob struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type gFile struct {
	MimeType string `json:"mimeType,omitempty"`
	FileURI  string `json:"fileUri"`
}

type gFuncCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type gFuncResults struct {
	ID       string          `json:"id,omitempty"`
	Name     string          `json:"name"`
	Response json.RawMessage `json:"response"`
}

type gContent struct {
	Role  string  `json:"role,omitempty"`
	Parts []gPart `json:"parts"`
}

type gRequest struct {
	Contents          []gContent `json:"contents"`
	SystemInstruction *gContent  `json:"systemInstruction,omitempty"`
	Tools             []struct {
		FunctionDeclarations []gFuncDecl `json:"functionDeclarations"`
	} `json:"tools,omitempty"`
	ToolConfig       json.RawMessage `json:"toolConfig,omitempty"`
	GenerationConfig gGenConfig      `json:"generationConfig"`
}

type gFuncDecl struct {
	Name                 string          `json:"name"`
	Description          string          `json:"description,omitempty"`
	ParametersJSONSchema json.RawMessage `json:"parametersJsonSchema,omitempty"`
}

type gGenConfig struct {
	MaxOutputTokens    *int            `json:"maxOutputTokens,omitempty"`
	Temperature        *float64        `json:"temperature,omitempty"`
	TopP               *float64        `json:"topP,omitempty"`
	StopSequences      []string        `json:"stopSequences,omitempty"`
	ResponseMimeType   string          `json:"responseMimeType,omitempty"`
	ResponseJSONSchema json.RawMessage `json:"responseJsonSchema,omitempty"`
	ThinkingConfig     *struct {
		ThinkingBudget  int  `json:"thinkingBudget"`
		IncludeThoughts bool `json:"includeThoughts,omitempty"`
	} `json:"thinkingConfig,omitempty"`
}

// Chat translates an OpenAI-shaped request into generateContent.
//
// Differences: the assistant role is "model"; the system prompt is
// systemInstruction; a tool result must name the function (OpenAI only
// gives the call id, so the name is looked up from earlier tool calls) and
// its response must be a JSON object.
func (g Gemini) Chat(ctx context.Context, m *config.Model, key secret.Secret, req *schema.ChatRequest) (*http.Request, []string, error) {
	if req.N > 1 {
		return nil, nil, fmt.Errorf("%w: n > 1", ErrUnsupported)
	}
	var out gRequest
	names := map[string]string{} // tool call id -> function name
	var system []gPart
	for _, msg := range req.Messages {
		var c gContent
		switch msg.Role {
		case schema.RoleSystem, schema.RoleDeveloper:
			system = append(system, gPart{Text: msg.Text()})
			continue
		case schema.RoleUser:
			c.Role = "user"
			for _, p := range msg.Parts {
				if p.Kind == schema.PartImage {
					if mt, data, ok := parseDataURL(p.ImageURL); ok {
						c.Parts = append(c.Parts, gPart{InlineData: &gBlob{MimeType: mt, Data: data}})
					} else {
						c.Parts = append(c.Parts, gPart{FileData: &gFile{FileURI: p.ImageURL, MimeType: guessImageType(p.ImageURL)}})
					}
				} else if p.Text != "" {
					c.Parts = append(c.Parts, gPart{Text: p.Text})
				}
			}
		case schema.RoleAssistant:
			c.Role = "model"
			if t := msg.Text(); t != "" {
				c.Parts = append(c.Parts, gPart{Text: t})
			}
			for _, tc := range msg.ToolCalls {
				names[tc.ID] = tc.Name
				args := json.RawMessage(tc.Arguments)
				if !json.Valid(args) {
					args = json.RawMessage("{}")
				}
				c.Parts = append(c.Parts, gPart{FunctionCall: &gFuncCall{Name: tc.Name, Args: args}})
			}
		case schema.RoleTool:
			c.Role = "user"
			name := names[msg.ToolCallID]
			if name == "" {
				name = msg.Name
			}
			c.Parts = []gPart{{FunctionResponse: &gFuncResults{Name: name, Response: toolResponseObject(msg.Text())}}}
		}
		if len(c.Parts) == 0 {
			continue
		}
		if n := len(out.Contents); n > 0 && out.Contents[n-1].Role == c.Role {
			out.Contents[n-1].Parts = append(out.Contents[n-1].Parts, c.Parts...)
		} else {
			out.Contents = append(out.Contents, c)
		}
	}
	if len(system) > 0 {
		out.SystemInstruction = &gContent{Parts: system}
	}
	if len(req.Tools) > 0 {
		decls := make([]gFuncDecl, 0, len(req.Tools))
		for _, t := range req.Tools {
			decls = append(decls, gFuncDecl{Name: t.Name, Description: t.Description, ParametersJSONSchema: t.Parameters})
		}
		out.Tools = append(out.Tools, struct {
			FunctionDeclarations []gFuncDecl `json:"functionDeclarations"`
		}{decls})
		out.ToolConfig = geminiToolChoice(req.ToolChoice)
	}
	gc := &out.GenerationConfig
	gc.MaxOutputTokens, gc.Temperature, gc.TopP, gc.StopSequences = req.MaxTokens, req.Temperature, req.TopP, req.Stop
	if gc.MaxOutputTokens == nil && m.DefaultMaxTokens > 0 {
		gc.MaxOutputTokens = &m.DefaultMaxTokens
	}
	if len(req.ResponseFormat) > 0 {
		var rf struct {
			Type       string `json:"type"`
			JSONSchema struct {
				Schema json.RawMessage `json:"schema"`
			} `json:"json_schema"`
		}
		json.Unmarshal(req.ResponseFormat, &rf)
		switch rf.Type {
		case "json_object":
			gc.ResponseMimeType = "application/json"
		case "json_schema":
			gc.ResponseMimeType, gc.ResponseJSONSchema = "application/json", rf.JSONSchema.Schema
		}
	}
	if req.ReasoningEffort != "" && m.Caps.Reasoning {
		budget := m.ReasoningBudgets[req.ReasoningEffort]
		if budget == 0 {
			budget = defaultBudgets[req.ReasoningEffort] // "none" -> 0 turns thinking off
		}
		gc.ThinkingConfig = &struct {
			ThinkingBudget  int  `json:"thinkingBudget"`
			IncludeThoughts bool `json:"includeThoughts,omitempty"`
		}{budget, req.IncludeReasoning && budget > 0}
	} else if req.IncludeReasoning && m.Caps.Reasoning {
		gc.ThinkingConfig = &struct {
			ThinkingBudget  int  `json:"thinkingBudget"`
			IncludeThoughts bool `json:"includeThoughts,omitempty"`
		}{-1, true} // -1: let the model decide
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, nil, err
	}
	u := m.Provider.BaseURL + "/v1beta/models/" + url.PathEscape(m.Upstream)
	if req.Stream {
		u += ":streamGenerateContent?alt=sse"
	} else {
		u += ":generateContent"
	}
	r, err := newRequest(ctx, u, b)
	if err != nil {
		return nil, nil, err
	}
	g.Authorize(r.Header, key)
	return r, dropped(req.Fields, geminiSupported), nil
}

// toolResponseObject wraps a tool result: Gemini requires an object.
func toolResponseObject(text string) json.RawMessage {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, "{") && json.Valid([]byte(t)) {
		return json.RawMessage(t)
	}
	b, _ := json.Marshal(map[string]string{"result": text})
	return b
}

func guessImageType(u string) string {
	switch {
	case strings.HasSuffix(u, ".png"):
		return "image/png"
	case strings.HasSuffix(u, ".webp"):
		return "image/webp"
	case strings.HasSuffix(u, ".gif"):
		return "image/gif"
	}
	return "image/jpeg"
}

func geminiToolChoice(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		mode := map[string]string{"none": "NONE", "required": "ANY"}[s]
		if mode == "" {
			mode = "AUTO"
		}
		return json.RawMessage(`{"functionCallingConfig":{"mode":"` + mode + `"}}`)
	}
	var obj struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.Function.Name != "" {
		b, _ := json.Marshal(map[string]any{"functionCallingConfig": map[string]any{"mode": "ANY", "allowedFunctionNames": []string{obj.Function.Name}}})
		return b
	}
	return nil
}

type gUsage struct {
	PromptTokenCount        int `json:"promptTokenCount"`
	CandidatesTokenCount    int `json:"candidatesTokenCount"`
	ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
	CachedContentTokenCount int `json:"cachedContentTokenCount"`
}

// canonical normalizes: Gemini counts thoughts separately from candidates;
// the canonical Output includes reasoning.
func (u gUsage) canonical() schema.Usage {
	return schema.Usage{Input: u.PromptTokenCount, Output: u.CandidatesTokenCount + u.ThoughtsTokenCount,
		CachedInput: u.CachedContentTokenCount, Reasoning: u.ThoughtsTokenCount}
}

type gResponse struct {
	ResponseID string `json:"responseId"`
	Candidates []struct {
		Content      gContent `json:"content"`
		FinishReason string   `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata *gUsage `json:"usageMetadata"`
	ModelVersion  string  `json:"modelVersion"`
	Error         *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

func geminiFinish(reason string, sawTools bool) string {
	switch reason {
	case "MAX_TOKENS":
		return schema.FinishLength
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY":
		return schema.FinishContentFilter
	}
	if sawTools {
		return schema.FinishToolCalls
	}
	return schema.FinishStop
}

func callID(c *gFuncCall, n int) string {
	if c.ID != "" {
		return c.ID
	}
	return "call_" + strconv.Itoa(n)
}

func argsString(a json.RawMessage) string {
	if len(a) == 0 {
		return "{}"
	}
	return string(a)
}

// ParseChat translates a complete generateContent response.
func (Gemini) ParseChat(body []byte) (*schema.ChatResponse, error) {
	var in gResponse
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, err
	}
	r := &schema.ChatResponse{ID: in.ResponseID, Model: in.ModelVersion}
	if in.UsageMetadata != nil {
		r.Usage = in.UsageMetadata.canonical()
	}
	var finish string
	if len(in.Candidates) > 0 {
		c := in.Candidates[0]
		finish = c.FinishReason
		var text, reasoning strings.Builder
		for _, p := range c.Content.Parts {
			switch {
			case p.FunctionCall != nil:
				r.ToolCalls = append(r.ToolCalls, schema.ToolCall{ID: callID(p.FunctionCall, len(r.ToolCalls)), Name: p.FunctionCall.Name, Arguments: argsString(p.FunctionCall.Args)})
			case p.Thought:
				reasoning.WriteString(p.Text)
			default:
				text.WriteString(p.Text)
			}
		}
		r.Text, r.Reasoning = text.String(), reasoning.String()
	}
	r.Finish = geminiFinish(finish, len(r.ToolCalls) > 0)
	return r, nil
}

// Stream decodes streamGenerateContent?alt=sse. Each event is a complete
// partial response; there is no terminal event, so the stream counts as
// complete once a finishReason has been seen.
func (Gemini) Stream(body io.Reader, req *schema.ChatRequest) Decoder {
	return &geminiDecoder{r: sse.NewReader(body, sse.DefaultMaxLine)}
}

type geminiDecoder struct {
	r      *sse.Reader
	q      queue
	usage  gUsage
	finish string
	tools  int
	done   bool
	texts  [][]byte // owned copies; queued events point into them
}

func (d *geminiDecoder) own(s string) []byte {
	b := []byte(s)
	d.texts = append(d.texts, b)
	return b
}

func (d *geminiDecoder) Next() (schema.StreamEvent, error) {
	for {
		if ev, ok := d.q.pop(); ok {
			return ev, nil
		}
		d.texts = d.texts[:0]
		if d.done {
			return schema.StreamEvent{}, io.EOF
		}
		raw, err := d.r.Next()
		if err == io.EOF {
			d.done = true
			if d.finish == "" {
				return schema.StreamEvent{}, ErrTruncated
			}
			d.q.push(schema.StreamEvent{Kind: schema.EvFinish, Finish: geminiFinish(d.finish, d.tools > 0)})
			d.q.push(schema.StreamEvent{Kind: schema.EvUsage, Usage: d.usage.canonical()})
			continue
		}
		if err != nil {
			return schema.StreamEvent{}, err
		}
		var chunk gResponse
		if err := json.Unmarshal(raw.Data, &chunk); err != nil {
			continue
		}
		if chunk.Error != nil {
			d.done = true
			return schema.StreamEvent{Kind: schema.EvError, Err: &schema.UpstreamError{Status: 502, Class: schema.ClassUnavailable, Message: chunk.Error.Message}}, nil
		}
		if chunk.UsageMetadata != nil {
			d.usage = *chunk.UsageMetadata
		}
		if len(chunk.Candidates) == 0 {
			continue
		}
		c := chunk.Candidates[0]
		for _, p := range c.Content.Parts {
			switch {
			case p.FunctionCall != nil:
				// Gemini sends a call whole, so it becomes a start plus
				// one arguments fragment.
				d.q.push(schema.StreamEvent{Kind: schema.EvToolStart, ToolIndex: d.tools, ToolID: callID(p.FunctionCall, d.tools), ToolName: p.FunctionCall.Name})
				d.q.push(schema.StreamEvent{Kind: schema.EvToolArgs, ToolIndex: d.tools, Data: d.own(argsString(p.FunctionCall.Args))})
				d.tools++
			case p.Thought && p.Text != "":
				d.q.push(schema.StreamEvent{Kind: schema.EvReasoning, Data: d.own(p.Text)})
			case p.Text != "":
				d.q.push(schema.StreamEvent{Kind: schema.EvText, Data: d.own(p.Text)})
			}
		}
		if c.FinishReason != "" {
			d.finish = c.FinishReason
		}
	}
}

// ParseError reads {"error":{"code":...,"message":...,"status":...}}.
func (Gemini) ParseError(status int, h http.Header, body []byte) *schema.UpstreamError {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	// Errors from :streamGenerateContent can arrive wrapped in an array.
	if len(body) > 0 && body[0] == '[' {
		var arr []json.RawMessage
		if json.Unmarshal(body, &arr) == nil && len(arr) > 0 {
			body = arr[0]
		}
	}
	json.Unmarshal(body, &e)
	ue := newError(status, h, e.Error.Message, body)
	if e.Error.Status == "RESOURCE_EXHAUSTED" {
		ue.Class = schema.ClassRateLimited
	}
	return ue
}

// Embeddings translates an OpenAI embeddings body to batchEmbedContents.
func (g Gemini) Embeddings(ctx context.Context, m *config.Model, key secret.Secret, body []byte) (*http.Request, error) {
	_, inputs, err := embeddingInputs(body)
	if err != nil {
		return nil, err
	}
	type req struct {
		Model   string   `json:"model"`
		Content gContent `json:"content"`
	}
	out := struct {
		Requests []req `json:"requests"`
	}{}
	for _, in := range inputs {
		out.Requests = append(out.Requests, req{Model: "models/" + m.Upstream, Content: gContent{Parts: []gPart{{Text: in}}}})
	}
	b, _ := json.Marshal(out)
	r, err := newRequest(ctx, m.Provider.BaseURL+"/v1beta/models/"+url.PathEscape(m.Upstream)+":batchEmbedContents", b)
	if err != nil {
		return nil, err
	}
	g.Authorize(r.Header, key)
	return r, nil
}

// ParseEmbeddings converts the response to OpenAI's shape. Gemini reports
// no token counts here, so usage is estimated.
func (Gemini) ParseEmbeddings(body []byte, model string, inputBytes int) ([]byte, schema.Usage, error) {
	var in struct {
		Embeddings []struct {
			Values []float64 `json:"values"`
		} `json:"embeddings"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, schema.Usage{}, err
	}
	type item struct {
		Object    string    `json:"object"`
		Index     int       `json:"index"`
		Embedding []float64 `json:"embedding"`
	}
	u := estimateEmbeddingUsage(inputBytes)
	out := struct {
		Object string `json:"object"`
		Data   []item `json:"data"`
		Model  string `json:"model"`
		Usage  struct {
			PromptTokens int `json:"prompt_tokens"`
			TotalTokens  int `json:"total_tokens"`
		} `json:"usage"`
	}{Object: "list", Model: model}
	for i, e := range in.Embeddings {
		out.Data = append(out.Data, item{"embedding", i, e.Values})
	}
	out.Usage.PromptTokens, out.Usage.TotalTokens = u.Input, u.Input
	b, err := json.Marshal(out)
	return b, u, err
}
