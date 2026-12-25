// Package worker runs the tiny-ai-worker companion: it spawns the official
// Antigravity CLI in ACP mode (`agy acp --stdio`), turns gateway jobs into
// ACP sessions, and streams the agent's events back to the gateway
// (ADR-0054). Authentication stays with the official CLI (`agy login`).
package worker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// rpcError is a JSON-RPC error returned by the agent.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("ACP error %d: %s", e.Code, e.Message) }

type rpcResponse struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

type rpcIncoming struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

// Client is a minimal ACP (Agent Client Protocol) JSON-RPC v1 client over
// a bidirectional byte stream (a child process's stdio, or a net.Pipe in tests).
type Client struct {
	rw     io.ReadWriteCloser
	onExit func() error // called by Close to stop the child process

	wmu sync.Mutex
	mu  sync.Mutex

	next    atomic.Int64
	pending map[int64]chan rpcResponse
	closed  bool
	readErr error
	done    chan struct{}

	sessions map[string]*sessionState

	// permission decides session/request_permission. It returns the
	// selected optionId, or "" to cancel the request (the safe default).
	permission func(params permissionParams) string
	// readRoot confines fs/read_text_file to the configured workspace.
	readRoot string
}

type sessionState struct {
	mu    sync.Mutex
	queue []SessionUpdate
	wake  chan struct{}
}

func newClient(rw io.ReadWriteCloser, onExit func() error) *Client {
	c := &Client{
		rw: rw, onExit: onExit,
		pending:  map[int64]chan rpcResponse{},
		done:     make(chan struct{}),
		sessions: map[string]*sessionState{},
	}
	go c.readLoop()
	return c
}

// StartProcess spawns `agy acp --stdio` and returns a client for it.
// stderr is passed to the caller's logger (the agent's own diagnostics),
// never parsed as protocol.
func StartProcess(ctx context.Context, bin string, stderr io.Writer) (*Client, error) {
	if bin == "" {
		bin = "agy"
	}
	cmd := exec.CommandContext(ctx, bin, "acp", "--stdio")
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s acp --stdio: %w (install the Antigravity CLI and run `agy login`)", bin, err)
	}
	conn := &procConn{stdin: stdin, stdout: stdout, cmd: cmd}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	return newClient(conn, func() error {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
		}
		return nil
	}), nil
}

type procConn struct {
	stdin  io.WriteCloser
	stdout io.ReadCloser
	cmd    *exec.Cmd
}

func (p *procConn) Read(b []byte) (int, error)  { return p.stdout.Read(b) }
func (p *procConn) Write(b []byte) (int, error) { return p.stdin.Write(b) }
func (p *procConn) Close() error {
	_ = p.stdin.Close()
	_ = p.stdout.Close()
	return nil
}

func (c *Client) readLoop() {
	defer func() {
		c.mu.Lock()
		c.closed = true
		if c.readErr == nil {
			c.readErr = io.EOF
		}
		for id, ch := range c.pending {
			delete(c.pending, id)
			select {
			case ch <- rpcResponse{Error: &rpcError{Code: -32000, Message: "ACP connection closed"}}:
			default:
			}
		}
		c.mu.Unlock()
		close(c.done)
	}()
	dec := json.NewDecoder(bufio.NewReaderSize(c.rw, 1<<20))
	for {
		var in rpcIncoming
		if err := dec.Decode(&in); err != nil {
			c.mu.Lock()
			c.readErr = err
			c.mu.Unlock()
			return
		}
		switch {
		case in.Method != "" && len(in.ID) > 0 && string(in.ID) != "null":
			id := append(json.RawMessage(nil), in.ID...)
			method, params := in.Method, in.Params
			go c.answerServerRequest(id, method, params)
		case in.Method != "":
			c.handleNotification(in.Method, in.Params)
		default:
			id, err := parseRPCID(in.ID)
			if err != nil {
				continue
			}
			c.mu.Lock()
			ch := c.pending[id]
			delete(c.pending, id)
			c.mu.Unlock()
			if ch != nil {
				rerr := in.Error
				if rerr == nil && len(in.Result) == 0 {
					rerr = &rpcError{Code: -32000, Message: "ACP response has neither result nor error"}
				}
				ch <- rpcResponse{ID: in.ID, Result: in.Result, Error: rerr}
			}
		}
	}
}

func parseRPCID(raw json.RawMessage) (int64, error) {
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, err
	}
	return n, nil
}

func (c *Client) writeMessage(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	c.wmu.Lock()
	defer c.wmu.Unlock()
	select {
	case <-c.done:
		return errors.New("ACP connection is closed")
	default:
	}
	_, err = c.rw.Write(b)
	return err
}

// Call sends a JSON-RPC request and decodes its result into out (if non-nil).
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	raw, err := c.callRaw(ctx, method, params)
	if err != nil {
		return err
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode %s result: %w", method, err)
		}
	}
	return nil
}

func (c *Client) callRaw(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.next.Add(1)
	ch := make(chan rpcResponse, 1)
	c.mu.Lock()
	if c.closed {
		err := c.readErr
		c.mu.Unlock()
		if err == nil {
			err = errors.New("ACP connection is closed")
		}
		return nil, err
	}
	c.pending[id] = ch
	c.mu.Unlock()
	req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
	if err := c.writeMessage(req); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}
	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ctx.Err()
	case <-c.done:
		c.mu.Lock()
		err := c.readErr
		c.mu.Unlock()
		if err == nil {
			err = io.EOF
		}
		return nil, err
	}
}

// Notify sends a JSON-RPC notification (no response expected).
func (c *Client) Notify(method string, params any) error {
	return c.writeMessage(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *Client) reply(id json.RawMessage, result any, rerr *rpcError) {
	msg := map[string]any{"jsonrpc": "2.0", "id": id}
	if rerr != nil {
		msg["error"] = rerr
	} else {
		msg["result"] = result
	}
	_ = c.writeMessage(msg)
}

// Close closes the connection and stops the child process, if any.
func (c *Client) Close() error {
	c.mu.Lock()
	already := c.closed
	c.mu.Unlock()
	if c.onExit != nil {
		_ = c.onExit()
	}
	err := c.rw.Close()
	if already {
		return err
	}
	select {
	case <-c.done:
	case <-time.After(time.Second):
	}
	return err
}

func (c *Client) handleNotification(method string, params json.RawMessage) {
	if method != "session/update" {
		return
	}
	var p struct {
		SessionID string          `json:"sessionId"`
		Update    json.RawMessage `json:"update"`
		Meta      json.RawMessage `json:"_meta"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.SessionID == "" {
		return
	}
	c.mu.Lock()
	st := c.sessions[p.SessionID]
	c.mu.Unlock()
	if st == nil {
		return
	}
	st.push(SessionUpdate{Params: params, Update: p.Update, Meta: p.Meta})
}

func (s *sessionState) push(u SessionUpdate) {
	s.mu.Lock()
	if len(s.queue) >= 4096 {
		// A runaway agent should not grow memory without bound; keep the
		// newest text so the caller can still see the stream.
		s.queue = s.queue[1:]
	}
	s.queue = append(s.queue, u)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *sessionState) drain() []SessionUpdate {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.queue
	s.queue = nil
	return out
}

func (c *Client) session(id string) *sessionState {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.sessions[id]
	if st == nil {
		st = &sessionState{wake: make(chan struct{}, 1)}
		c.sessions[id] = st
	}
	return st
}

func (c *Client) forgetSession(id string) {
	c.mu.Lock()
	delete(c.sessions, id)
	c.mu.Unlock()
}

// --- server requests (agent -> client) ---

type permissionParams struct {
	SessionID string `json:"sessionId"`
	ToolCall  struct {
		ToolCallID string `json:"toolCallId"`
		Title      string `json:"title"`
		Kind       string `json:"kind"`
	} `json:"toolCall"`
	Options []struct {
		OptionID string `json:"optionId"`
		Name     string `json:"name"`
		Kind     string `json:"kind"`
	} `json:"options"`
}

func (c *Client) answerServerRequest(id json.RawMessage, method string, params json.RawMessage) {
	switch method {
	case "session/request_permission":
		var p permissionParams
		if err := json.Unmarshal(params, &p); err != nil {
			c.reply(id, nil, &rpcError{Code: -32602, Message: "bad permission request"})
			return
		}
		opt := ""
		if c.permission != nil {
			opt = c.permission(p)
		}
		if opt == "" {
			c.reply(id, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil)
			return
		}
		c.reply(id, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": opt}}, nil)
	case "fs/read_text_file":
		var p struct {
			SessionID string `json:"sessionId"`
			Path      string `json:"path"`
			Line      *int   `json:"line,omitempty"`
			Limit     *int   `json:"limit,omitempty"`
		}
		if err := json.Unmarshal(params, &p); err != nil || p.Path == "" {
			c.reply(id, nil, &rpcError{Code: -32602, Message: "bad read_text_file request"})
			return
		}
		content, err := readWorkspaceFile(c.readRoot, p.Path, p.Line, p.Limit)
		if err != nil {
			c.reply(id, nil, &rpcError{Code: -32000, Message: err.Error()})
			return
		}
		c.reply(id, map[string]string{"content": content}, nil)
	default:
		c.reply(id, nil, &rpcError{Code: -32601, Message: "method not supported by tiny-ai-worker: " + method})
	}
}

const maxWorkerReadFile = 1 << 20

// readWorkspaceFile serves ACP fs/read_text_file inside root only.
func readWorkspaceFile(root, path string, line, limit *int) (string, error) {
	if root == "" {
		return "", errors.New("file reads are disabled: no workspace is configured")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if realRoot, err := filepath.EvalSymlinks(rootAbs); err == nil {
		rootAbs = realRoot
	}
	p := path
	if !filepath.IsAbs(p) {
		p = filepath.Join(rootAbs, p)
	}
	p = filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	rel, err := filepath.Rel(rootAbs, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("path is outside the worker workspace")
	}
	f, err := openFileLimited(p, maxWorkerReadFile)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxWorkerReadFile+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxWorkerReadFile {
		return "", errors.New("file is larger than 1 MiB")
	}
	if line == nil && limit == nil {
		return string(b), nil
	}
	lines := strings.Split(string(b), "\n")
	start := 1
	if line != nil {
		start = *line
	}
	if start < 1 {
		start = 1
	}
	if start > len(lines) {
		return "", nil
	}
	end := len(lines)
	if limit != nil && *limit > 0 && start-1+*limit < end {
		end = start - 1 + *limit
	}
	return strings.Join(lines[start-1:end], "\n"), nil
}

func openFileLimited(path string, _ int) (io.ReadCloser, error) {
	return os.Open(path)
}

// --- ACP methods ---

type Capabilities struct {
	LoadSession        bool
	CloseSession       bool
	SystemPromptAppend bool
	TurnUsage          bool
	Modes              bool
	ConfigOptions      bool
}

type AgentInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type AuthMethod struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type InitializeResult struct {
	ProtocolVersion   int          `json:"protocolVersion"`
	AgentInfo         AgentInfo    `json:"agentInfo"`
	AuthMethods       []AuthMethod `json:"authMethods"`
	AgentCapabilities struct {
		LoadSession         bool            `json:"loadSession"`
		SessionCapabilities json.RawMessage `json:"sessionCapabilities"`
		Meta                struct {
			Antigravity struct {
				Tier         bool `json:"tier"`
				TurnUsage    bool `json:"turnUsage"`
				SystemPrompt struct {
					Append bool `json:"append"`
				} `json:"systemPrompt"`
			} `json:"antigravity"`
		} `json:"_meta"`
	} `json:"agentCapabilities"`
}

func (c *Client) Initialize(ctx context.Context) (*InitializeResult, Capabilities, error) {
	params := map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": true, "writeTextFile": false},
			"terminal": false,
		},
	}
	var res InitializeResult
	if err := c.Call(ctx, "initialize", params, &res); err != nil {
		return nil, Capabilities{}, err
	}
	if res.ProtocolVersion != 1 && res.ProtocolVersion != 0 {
		return nil, Capabilities{}, fmt.Errorf("ACP protocol version %d is not supported (expected 1)", res.ProtocolVersion)
	}
	meta := res.AgentCapabilities.Meta.Antigravity
	caps := Capabilities{
		LoadSession:        res.AgentCapabilities.LoadSession,
		CloseSession:       rawHasKey(res.AgentCapabilities.SessionCapabilities, "close"),
		SystemPromptAppend: meta.SystemPrompt.Append,
		TurnUsage:          meta.TurnUsage,
		Modes:              rawHasKey(res.AgentCapabilities.SessionCapabilities, "modes") || meta.Tier,
		ConfigOptions:      true,
	}
	return &res, caps, nil
}

func rawHasKey(raw json.RawMessage, key string) bool {
	if len(raw) == 0 {
		return false
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	_, ok := m[key]
	return ok
}

type ConfigOptionValue struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type ConfigOption struct {
	ID           string              `json:"id"`
	Name         string              `json:"name"`
	Category     string              `json:"category"`
	Type         string              `json:"type"`
	CurrentValue string              `json:"currentValue"`
	Options      []ConfigOptionValue `json:"options"`
}

type AvailableModel struct {
	ModelID string `json:"modelId"`
	Name    string `json:"name"`
}

type NewSessionResult struct {
	SessionID string `json:"sessionId"`
	Models    struct {
		AvailableModels []AvailableModel `json:"availableModels"`
	} `json:"models"`
	Modes         json.RawMessage `json:"modes"`
	ConfigOptions []ConfigOption  `json:"configOptions"`
	Meta          struct {
		Antigravity struct {
			Tier struct {
				Name string `json:"name"`
				ID   string `json:"id"`
			} `json:"tier"`
		} `json:"antigravity"`
	} `json:"_meta"`
}

// NewSession asks the agent for a fresh session. systemAppend, when not
// empty, is passed as _meta.antigravity.systemPrompt.append (the agent's
// documented per-session system prompt extension).
func (c *Client) NewSession(ctx context.Context, cwd, systemAppend string, withSystemAppend bool) (*NewSessionResult, error) {
	params := map[string]any{"cwd": cwd, "mcpServers": []any{}}
	if systemAppend != "" && withSystemAppend {
		params["_meta"] = map[string]any{"antigravity": map[string]any{"systemPrompt": map[string]string{"append": systemAppend}}}
	}
	var res NewSessionResult
	if err := c.Call(ctx, "session/new", params, &res); err != nil {
		return nil, err
	}
	if res.SessionID == "" {
		return nil, errors.New("session/new returned no sessionId")
	}
	c.session(res.SessionID)
	return &res, nil
}

// SetConfigOption changes one of the session's config options (model,
// thought_level, mode) and returns the agent's updated option list.
func (c *Client) SetConfigOption(ctx context.Context, sessionID, configID, value string) ([]ConfigOption, error) {
	var res struct {
		ConfigOptions []ConfigOption `json:"configOptions"`
	}
	err := c.Call(ctx, "session/set_config_option", map[string]any{"sessionId": sessionID, "configId": configID, "value": value}, &res)
	return res.ConfigOptions, err
}

// CancelSession asks the agent to stop the prompt running in a session.
// It is a notification in ACP, so there is nothing to wait for.
func (c *Client) CancelSession(sessionID string) error {
	return c.Notify("session/cancel", map[string]any{"sessionId": sessionID})
}

// CloseSession frees the agent session if the agent advertises close.
func (c *Client) CloseSession(ctx context.Context, sessionID string, supported bool) {
	if supported {
		_ = c.Call(ctx, "session/close", map[string]any{"sessionId": sessionID}, nil)
	}
	c.forgetSession(sessionID)
}

type PromptResult struct {
	StopReason string          `json:"stopReason"`
	Meta       json.RawMessage `json:"_meta"`
	Raw        json.RawMessage
}

// SessionUpdate is one session/update notification, kept raw so newer
// update kinds and _meta fields do not break the decoder.
type SessionUpdate struct {
	Params json.RawMessage
	Update json.RawMessage
	Meta   json.RawMessage
}

// Text returns the text content of a chunk update, accepting either one
// content block or an array of them. Non-text blocks are ignored.
func (u SessionUpdate) Text() string {
	var v struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(u.Update, &v) != nil || len(v.Content) == 0 {
		return ""
	}
	return contentBlockText(v.Content)
}

func contentBlockText(raw json.RawMessage) string {
	trim := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trim, "[") {
		var blocks []json.RawMessage
		if json.Unmarshal(raw, &blocks) != nil {
			return ""
		}
		var b strings.Builder
		for _, blk := range blocks {
			b.WriteString(contentBlockText(blk))
		}
		return b.String()
	}
	var blk struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blk) == nil && blk.Type == "text" {
		return blk.Text
	}
	return ""
}

func (u SessionUpdate) Kind() string {
	var v struct {
		SessionUpdate string `json:"sessionUpdate"`
	}
	_ = json.Unmarshal(u.Update, &v)
	return v.SessionUpdate
}

// Usage extracts an Antigravity turnUsage object from anywhere in this
// update or the notification params, tolerating the version differences in
// where the agent attaches it.
func (u SessionUpdate) Usage() *Usage {
	if m := findObjectWithKey(rawToAny(u.Update), "turnUsage"); m != nil {
		return parseTurnUsage(m)
	}
	if m := findObjectWithKey(rawToAny(u.Params), "turnUsage"); m != nil {
		return parseTurnUsage(m)
	}
	if m := findObjectWithKey(rawToAny(u.Params), "turn_usage"); m != nil {
		return parseTurnUsage(m)
	}
	return nil
}

func (r PromptResult) Usage() *Usage {
	if m := findObjectWithKey(rawToAny(r.Meta), "turnUsage"); m != nil {
		return parseTurnUsage(m)
	}
	if m := findObjectWithKey(rawToAny(r.Raw), "turnUsage"); m != nil {
		return parseTurnUsage(m)
	}
	return nil
}

// Usage is token accounting normalized from ACP turnUsage.
type Usage struct {
	Input       int
	Output      int
	CachedInput int
	CacheWrite  int
	Reasoning   int
}

func rawToAny(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return v
}

func findObjectWithKey(v any, key string) map[string]any {
	switch t := v.(type) {
	case map[string]any:
		if raw, ok := t[key]; ok {
			if m, ok := raw.(map[string]any); ok {
				return m
			}
		}
		for _, val := range t {
			if m := findObjectWithKey(val, key); m != nil {
				return m
			}
		}
	case []any:
		for _, val := range t {
			if m := findObjectWithKey(val, key); m != nil {
				return m
			}
		}
	}
	return nil
}

func parseTurnUsage(m map[string]any) *Usage {
	first := func(keys ...string) int {
		for _, k := range keys {
			for mk, mv := range m {
				if strings.EqualFold(mk, k) {
					switch n := mv.(type) {
					case float64:
						return int(n)
					case json.Number:
						i, _ := n.Int64()
						return int(i)
					}
				}
			}
		}
		return 0
	}
	u := &Usage{
		Input:       first("inputTokens", "input_tokens", "promptTokens", "prompt_tokens"),
		Output:      first("outputTokens", "output_tokens", "completionTokens", "completion_tokens", "responseTokens"),
		CachedInput: first("cachedInputTokens", "cached_input_tokens", "cacheReadTokens", "cache_read_tokens"),
		CacheWrite:  first("cacheWriteTokens", "cache_write_tokens", "cacheCreationTokens"),
		Reasoning:   first("thinkingTokens", "thinking_tokens", "reasoningTokens", "reasoning_tokens", "thoughtTokens"),
	}
	if u.Input == 0 && u.Output == 0 && u.CachedInput == 0 && u.CacheWrite == 0 && u.Reasoning == 0 {
		return nil
	}
	return u
}

// Prompt sends one prompt to the session and streams session/update
// notifications to onUpdate until the prompt finishes. Cancelling ctx
// sends session/cancel and waits briefly for the agent to settle.
func (c *Client) Prompt(ctx context.Context, sessionID, text string, onUpdate func(SessionUpdate)) (PromptResult, error) {
	st := c.session(sessionID)
	callCtx, cancelCall := context.WithCancel(ctx)
	defer cancelCall()
	type outcome struct {
		res PromptResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		params := map[string]any{
			"sessionId": sessionID,
			"prompt":    []map[string]any{{"type": "text", "text": text}},
		}
		var res PromptResult
		raw, err := c.callRaw(callCtx, "session/prompt", params)
		if err == nil {
			res.Raw = raw
			_ = json.Unmarshal(raw, &res)
		}
		done <- outcome{res: res, err: err}
	}()
	flush := func() error {
		for _, u := range st.drain() {
			if onUpdate != nil {
				onUpdate(u)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		return nil
	}
	for {
		select {
		case o := <-done:
			if err := flush(); err != nil {
				return PromptResult{}, err
			}
			return o.res, o.err
		case <-st.wake:
			if err := flush(); err != nil {
				return PromptResult{}, err
			}
		case <-ctx.Done():
			_ = c.CancelSession(sessionID)
			select {
			case o := <-done:
				return o.res, ctx.Err()
			case <-time.After(5 * time.Second):
				return PromptResult{}, ctx.Err()
			}
		case <-c.done:
			select {
			case o := <-done:
				return o.res, o.err
			default:
				return PromptResult{}, errors.New("ACP connection closed while prompting")
			}
		}
	}
}
