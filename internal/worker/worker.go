package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

// Config is what the worker process is started with: flags or
// TINY_AIGW_WORKER_* environment variables (see cmd/tiny-ai-worker).
type Config struct {
	GatewayURL  string
	Token       string
	Name        string
	AGYPath     string
	Workspace   string
	Mode        string // ACP mode: default (default), plan, auto, accept-edits
	AllowTools  bool   // answer session/request_permission with allow (default: cancel)
	Concurrency int
	JobTimeout  time.Duration
	Models      []string // optional allowlist of agent model ids; empty means all
	Version     string
}

// DefaultConfig returns the safe defaults.
func DefaultConfig() Config {
	host, _ := os.Hostname()
	if host == "" {
		host = "worker"
	}
	return Config{
		Name: host, AGYPath: "agy", Mode: "default",
		Concurrency: 1, JobTimeout: 10 * time.Minute,
	}
}

// Runner is the worker's runtime. HTTP and StartACP are injectable for tests.
type Runner struct {
	cfg   Config
	log   *log.Logger
	http  *http.Client
	start func(ctx context.Context) (*Client, error)
	sleep func(ctx context.Context, d time.Duration) bool
}

// NewRunner builds a Runner. A nil logger writes to stderr.
func NewRunner(cfg Config, logger *log.Logger) *Runner {
	if logger == nil {
		logger = log.New(os.Stderr, "tiny-ai-worker: ", log.LstdFlags)
	}
	r := &Runner{cfg: cfg, log: logger, http: &http.Client{}, sleep: sleepCtx}
	r.start = func(ctx context.Context) (*Client, error) {
		return StartProcess(ctx, cfg.AGYPath, logger.Writer())
	}
	return r
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// modelInfo maps a gateway model id (an ACP availableModel id such as
// "gemini-4-neon-high") to the config option values that select it.
type modelInfo struct {
	ID    string
	Name  string
	Base  string
	Level string
}

type optionInfo struct {
	ID     string
	Values []string
	Has    bool
}

type runnerState struct {
	client                        *Client
	caps                          Capabilities
	agent                         AgentInfo
	tier                          string
	models                        []modelInfo
	modelOpt, thoughtOpt, modeOpt optionInfo
}

// Run probes the agent, registers with the gateway, and keeps the control
// stream open until ctx ends. Transient failures reconnect with backoff.
func (r *Runner) Run(ctx context.Context) error {
	if r.cfg.GatewayURL == "" {
		return errors.New("gateway URL is required: set -gateway or TINY_AIGW_WORKER_GATEWAY (for example https://gateway.example.com)")
	}
	if r.cfg.Token == "" {
		return errors.New("worker token is required: set -token or TINY_AIGW_WORKER_TOKEN (create one on the gateway with `tiny-ai-gateway workers create`)")
	}
	if r.cfg.Concurrency <= 0 {
		r.cfg.Concurrency = 1
	}
	if r.cfg.JobTimeout <= 0 {
		r.cfg.JobTimeout = 10 * time.Minute
	}
	if r.cfg.Name == "" {
		r.cfg.Name = "worker"
	}
	if r.cfg.AGYPath == "" {
		r.cfg.AGYPath = "agy"
	}
	if r.cfg.Workspace == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		r.cfg.Workspace = wd
	}
	ws, err := filepath.Abs(r.cfg.Workspace)
	if err != nil {
		return fmt.Errorf("workspace %q: %w", r.cfg.Workspace, err)
	}
	if fi, err := os.Stat(ws); err != nil || !fi.IsDir() {
		return fmt.Errorf("workspace %q is not a directory: create it or pass -workspace", ws)
	}
	r.cfg.Workspace = ws
	r.cfg.GatewayURL = strings.TrimRight(r.cfg.GatewayURL, "/")

	client, err := r.start(ctx)
	if err != nil {
		return err
	}
	defer client.Close()
	client.readRoot = ws
	client.permission = func(p permissionParams) string {
		if !r.cfg.AllowTools {
			return "" // cancel every tool request unless explicitly allowed
		}
		for _, o := range p.Options {
			if o.Kind == "allow_always" {
				return o.OptionID
			}
		}
		for _, o := range p.Options {
			if o.Kind == "allow_once" {
				return o.OptionID
			}
		}
		return ""
	}
	initCtx, cancelInit := context.WithTimeout(ctx, 30*time.Second)
	initRes, caps, err := client.Initialize(initCtx)
	cancelInit()
	if err != nil {
		return fmt.Errorf("ACP initialize: %w (check `agy login` works on this machine)", err)
	}
	st, err := r.probe(ctx, client, initRes, caps)
	if err != nil {
		return err
	}
	st.client = client
	st.caps = caps
	r.log.Printf("agent %s %s, tier %s, %d model(s), workspace %s",
		initRes.AgentInfo.Name, initRes.AgentInfo.Version, cmpOr(st.tier, "unknown"), len(st.models), ws)

	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		started := time.Now()
		reg, err := r.register(ctx, st)
		var sessionErr error
		if err != nil {
			sessionErr = err
		} else {
			sessionErr = r.runControl(ctx, st, reg)
		}
		if ctx.Err() != nil {
			return nil
		}
		if sessionErr != nil {
			r.log.Printf("gateway link lost: %v (retrying in %s)", sessionErr, backoff)
		}
		if time.Since(started) > 30*time.Second {
			backoff = time.Second
		}
		if !r.sleep(ctx, backoff) {
			return nil
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

func cmpOr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

func (r *Runner) probe(ctx context.Context, c *Client, init *InitializeResult, caps Capabilities) (*runnerState, error) {
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := c.NewSession(pctx, r.cfg.Workspace, "", false)
	if err != nil {
		return nil, fmt.Errorf("ACP session/new: %w (check that the Antigravity CLI is signed in with `agy login`)", err)
	}
	c.CloseSession(pctx, res.SessionID, caps.CloseSession)
	st := &runnerState{agent: init.AgentInfo, tier: res.Meta.Antigravity.Tier.Name}
	for _, o := range res.ConfigOptions {
		info := optionInfo{ID: o.ID, Has: true}
		for _, v := range o.Options {
			info.Values = append(info.Values, v.Value)
		}
		switch o.ID {
		case "model":
			st.modelOpt = info
		case "thought_level":
			st.thoughtOpt = info
		case "mode":
			st.modeOpt = info
		}
	}
	avail := res.Models.AvailableModels
	if len(avail) == 0 && len(st.modelOpt.Values) > 0 {
		for _, v := range st.modelOpt.Values {
			avail = append(avail, AvailableModel{ModelID: v, Name: v})
		}
	}
	if len(avail) == 0 {
		return nil, errors.New("the agent reported no available models: run `agy login` and check the Antigravity CLI can open a session")
	}
	allow := map[string]bool{}
	for _, m := range r.cfg.Models {
		allow[strings.TrimSpace(m)] = true
	}
	for _, m := range avail {
		if len(allow) > 0 && !allow[m.ModelID] {
			continue
		}
		mi := modelInfo{ID: m.ModelID, Name: cmpOr(m.Name, m.ModelID)}
		base, level := splitModelID(m.ModelID, st.modelOpt, st.thoughtOpt)
		mi.Base, mi.Level = base, level
		st.models = append(st.models, mi)
	}
	if len(allow) > 0 {
		var found []string
		for _, m := range st.models {
			found = append(found, m.ID)
		}
		for name := range allow {
			if name == "" {
				continue
			}
			ok := false
			for _, m := range st.models {
				if m.ID == name {
					ok = true
				}
			}
			if !ok {
				return nil, fmt.Errorf("-models includes %q, which the agent does not offer (available: %s)", name, strings.Join(modelIDs(avail), ", "))
			}
		}
		if len(found) == 0 {
			return nil, fmt.Errorf("no available agent model matched -models (available: %s)", strings.Join(modelIDs(avail), ", "))
		}
	}
	if r.cfg.Mode != "" && st.modeOpt.Has {
		found := false
		for _, v := range st.modeOpt.Values {
			if v == r.cfg.Mode {
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("-mode %q is not one of the agent's modes (%s)", r.cfg.Mode, strings.Join(st.modeOpt.Values, ", "))
		}
	}
	return st, nil
}

func modelIDs(ms []AvailableModel) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.ModelID)
	}
	return out
}

func splitModelID(id string, modelOpt, thoughtOpt optionInfo) (base, level string) {
	for _, v := range modelOpt.Values {
		if id == v {
			return id, ""
		}
	}
	// Prefer a base + thought level suffix such as "gemini-4-neon-high".
	for _, v := range modelOpt.Values {
		prefix := v + "-"
		if !strings.HasPrefix(id, prefix) {
			continue
		}
		suffix := strings.TrimPrefix(id, prefix)
		if len(thoughtOpt.Values) > 0 {
			for _, lv := range thoughtOpt.Values {
				if strings.EqualFold(suffix, lv) {
					return v, lv
				}
			}
			continue
		}
		if suffix != "" {
			return v, suffix
		}
	}
	return id, ""
}

type registerResponse struct {
	WorkerID         string `json:"worker_id"`
	HeartbeatSeconds int    `json:"heartbeat_seconds"`
}

func (r *Runner) register(ctx context.Context, st *runnerState) (registerResponse, error) {
	reg := map[string]any{
		"name": r.cfg.Name, "version": r.cfg.Version, "workspace": r.cfg.Workspace,
		"agent": st.agent.Name, "agent_version": st.agent.Version, "tier": st.tier,
		"models": func() []map[string]string {
			out := make([]map[string]string, 0, len(st.models))
			for _, m := range st.models {
				out = append(out, map[string]string{"id": m.ID, "name": m.Name})
			}
			return out
		}(),
		"limits": map[string]int{"concurrency": r.cfg.Concurrency},
		"capabilities": map[string]bool{
			"system_prompt_append": st.caps.SystemPromptAppend,
			"turn_usage":           st.caps.TurnUsage,
			"modes":                st.modeOpt.Has,
			"config_options":       st.modelOpt.Has || st.thoughtOpt.Has || st.modeOpt.Has,
		},
	}
	body, _ := json.Marshal(reg)
	rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, r.cfg.GatewayURL+"/backstage/workers/register", bytes.NewReader(body))
	if err != nil {
		return registerResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+r.cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.http.Do(req)
	if err != nil {
		return registerResponse{}, err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return registerResponse{}, fmt.Errorf("register: %s: %s", resp.Status, apiError(rb))
	}
	var out registerResponse
	if err := json.Unmarshal(rb, &out); err != nil || out.WorkerID == "" {
		return registerResponse{}, fmt.Errorf("register: unreadable response")
	}
	if out.HeartbeatSeconds <= 0 {
		out.HeartbeatSeconds = 10
	}
	return out, nil
}

func apiError(b []byte) string {
	var env struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &env) == nil && env.Error != "" {
		return env.Error
	}
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

type controlEvent struct {
	Type  string `json:"type"`
	JobID string `json:"job_id"`
	llm.WorkerJob
}

type jobHandle struct {
	cancel context.CancelFunc
}

func (r *Runner) runControl(ctx context.Context, st *runnerState, reg registerResponse) error {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	controlURL := r.cfg.GatewayURL + "/backstage/workers/" + url.PathEscape(reg.WorkerID) + "/control"
	req, err := http.NewRequestWithContext(sctx, http.MethodGet, controlURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.cfg.Token)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := r.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		rb, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		return fmt.Errorf("control stream: %s: %s", resp.Status, apiError(rb))
	}

	var active atomic.Int64
	var mu sync.Mutex
	jobs := map[string]*jobHandle{}
	var wg sync.WaitGroup
	defer func() {
		mu.Lock()
		for _, j := range jobs {
			j.cancel()
		}
		mu.Unlock()
		wg.Wait()
	}()

	// Heartbeat loop: POST liveness + active count; a failed heartbeat
	// tears down the control stream so the worker reconnects.
	hbEvery := time.Duration(reg.HeartbeatSeconds) * time.Second
	if hbEvery <= 0 {
		hbEvery = 10 * time.Second
	}
	go func() {
		t := time.NewTicker(hbEvery)
		defer t.Stop()
		for {
			select {
			case <-sctx.Done():
				return
			case <-t.C:
				hbURL := r.cfg.GatewayURL + "/backstage/workers/" + url.PathEscape(reg.WorkerID) + "/heartbeat"
				body, _ := json.Marshal(map[string]int{"active": int(active.Load())})
				hctx, hcancel := context.WithTimeout(sctx, 10*time.Second)
				hreq, err := http.NewRequestWithContext(hctx, http.MethodPost, hbURL, bytes.NewReader(body))
				if err == nil {
					hreq.Header.Set("Authorization", "Bearer "+r.cfg.Token)
					hreq.Header.Set("Content-Type", "application/json")
					var hresp *http.Response
					hresp, err = r.http.Do(hreq)
					if err == nil {
						_, _ = io.Copy(io.Discard, io.LimitReader(hresp.Body, 8<<10))
						hresp.Body.Close()
						if hresp.StatusCode != http.StatusOK {
							err = fmt.Errorf("heartbeat: %s", hresp.Status)
						}
					}
				}
				hcancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	var data strings.Builder
	handleBlock := func() {
		if data.Len() == 0 {
			return
		}
		raw := data.String()
		data.Reset()
		var ev controlEvent
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			r.log.Printf("control: unreadable event: %v", err)
			return
		}
		switch ev.Type {
		case "job":
			if ev.JobID == "" {
				return
			}
			jctx, jcancel := context.WithCancel(sctx)
			h := &jobHandle{cancel: jcancel}
			mu.Lock()
			jobs[ev.JobID] = h
			mu.Unlock()
			active.Add(1)
			wg.Add(1)
			go func(job controlEvent, ctx context.Context, cancel context.CancelFunc) {
				defer wg.Done()
				defer func() {
					cancel()
					mu.Lock()
					delete(jobs, job.JobID)
					mu.Unlock()
					active.Add(-1)
				}()
				r.handleJob(ctx, st, reg.WorkerID, job.JobID, &job.WorkerJob)
			}(ev, jctx, jcancel)
		case "cancel":
			mu.Lock()
			if h := jobs[ev.JobID]; h != nil {
				h.cancel()
			}
			mu.Unlock()
		}
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			handleBlock()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if v, ok := strings.CutPrefix(line, "data:"); ok {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(v, " "))
			continue
		}
		// event: lines are redundant with the JSON type field.
	}
	handleBlock()
	if err := sc.Err(); err != nil {
		return err
	}
	if sctx.Err() != nil {
		return errors.New("connection to the gateway ended")
	}
	return errors.New("control stream closed")
}

// upload streams NDJSON job events to the gateway over one POST.
type upload struct {
	token  string
	client *http.Client
	pw     *io.PipeWriter
	cancel context.CancelFunc

	mu     sync.Mutex
	closed bool

	done chan struct{}
	rerr error
	code int
	body string
}

func (r *Runner) startUpload(ctx context.Context, workerID, jobID string) *upload {
	uctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	u := &upload{token: r.cfg.Token, client: r.http, pw: pw, cancel: cancel, done: make(chan struct{})}
	url := r.cfg.GatewayURL + "/backstage/workers/" + url.PathEscape(workerID) + "/jobs/" + url.PathEscape(jobID) + "/events"
	go func() {
		defer close(u.done)
		req, err := http.NewRequestWithContext(uctx, http.MethodPost, url, pr)
		if err != nil {
			u.rerr = err
			_ = pr.Close()
			return
		}
		req.Header.Set("Authorization", "Bearer "+u.token)
		req.Header.Set("Content-Type", "application/x-ndjson")
		resp, err := u.client.Do(req)
		if err != nil {
			u.rerr = err
			return
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		u.code, u.body = resp.StatusCode, apiError(b)
	}()
	return u
}

func (u *upload) emit(ev llm.WorkerEvent) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return io.ErrClosedPipe
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if _, err := u.pw.Write(b); err != nil {
		u.cancel()
		return err
	}
	return nil
}

func (u *upload) finish() error {
	u.mu.Lock()
	if !u.closed {
		u.closed = true
		_ = u.pw.Close()
	}
	u.mu.Unlock()
	<-u.done
	if u.rerr != nil {
		return u.rerr
	}
	if u.code/100 != 2 {
		return fmt.Errorf("upload events: HTTP %d: %s", u.code, u.body)
	}
	return nil
}

func workerUsage(u *Usage) *llm.WorkerUsage {
	if u == nil {
		return nil
	}
	return &llm.WorkerUsage{Input: u.Input, Output: u.Output, CachedInput: u.CachedInput,
		CacheWrite: u.CacheWrite, Reasoning: u.Reasoning}
}

func (r *Runner) resolveModel(st *runnerState, name string) (modelInfo, bool) {
	for _, m := range st.models {
		if m.ID == name {
			return m, true
		}
	}
	// Also accept the base model id (for example "gemini-4-neon").
	for _, m := range st.models {
		if m.Base == name {
			return modelInfo{ID: m.ID, Name: m.Name, Base: m.Base}, true
		}
	}
	return modelInfo{}, false
}

func (r *Runner) handleJob(parent context.Context, st *runnerState, workerID, jobID string, job *llm.WorkerJob) {
	jobCtx, cancelJob := context.WithTimeout(parent, r.cfg.JobTimeout)
	defer cancelJob()
	up := r.startUpload(jobCtx, workerID, jobID)
	terminal := false
	emit := func(ev llm.WorkerEvent) error {
		if ev.Type == "finish" || ev.Type == "error" {
			terminal = true
		}
		if err := up.emit(ev); err != nil {
			cancelJob()
			return err
		}
		return nil
	}
	fail := func(class, msg string) {
		if terminal {
			return
		}
		_ = emit(llm.WorkerEvent{Type: "error", Class: class, Message: msg})
	}
	// If the gateway rejects the upload (cancelled job, gateway restart,
	// bad token), stop the agent promptly.
	go func() {
		<-up.done
		if up.rerr != nil || up.code/100 != 2 {
			cancelJob()
		}
	}()
	defer func() {
		if err := up.finish(); err != nil {
			r.log.Printf("job %s: %v", jobID, err)
		}
	}()

	model, ok := r.resolveModel(st, job.Model)
	if !ok {
		ids := make([]string, 0, len(st.models))
		for _, m := range st.models {
			ids = append(ids, m.ID)
		}
		fail("bad_request", fmt.Sprintf("model %q is not offered by this worker (available: %s)", job.Model, strings.Join(ids, ", ")))
		return
	}
	system := job.System
	// Older agents without systemPrompt.append get the system text prepended
	// by buildPrompt below.
	sess, err := st.client.NewSession(jobCtx, r.cfg.Workspace, system, st.caps.SystemPromptAppend)
	if err != nil {
		if jobCtx.Err() != nil {
			fail("timeout", "agent session could not start before the job timed out or was cancelled")
		} else {
			fail("unavailable", "agent session/new failed: "+err.Error())
		}
		return
	}
	closed := false
	closeSess := func() {
		if closed {
			return
		}
		closed = true
		cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer ccancel()
		st.client.CloseSession(cctx, sess.SessionID, st.caps.CloseSession)
	}
	defer closeSess()

	setOpt := func(id, value string) error {
		_, err := st.client.SetConfigOption(jobCtx, sess.SessionID, id, value)
		return err
	}
	if st.modelOpt.Has {
		if err := setOpt("model", model.Base); err != nil {
			fail("bad_request", "agent rejected model "+model.Base+": "+err.Error())
			return
		}
	}
	level := model.Level
	if job.ReasoningEffort != "" && st.thoughtOpt.Has {
		want := strings.ToLower(strings.TrimSpace(job.ReasoningEffort))
		found := ""
		for _, v := range st.thoughtOpt.Values {
			if strings.EqualFold(v, want) {
				found = v
				break
			}
		}
		if found == "" {
			fail("bad_request", fmt.Sprintf("thought_level %q is not supported by the agent (options: %s)", job.ReasoningEffort, strings.Join(st.thoughtOpt.Values, ", ")))
			return
		}
		level = found
	}
	if level != "" && st.thoughtOpt.Has {
		if err := setOpt("thought_level", level); err != nil {
			fail("bad_request", "agent rejected thought_level "+level+": "+err.Error())
			return
		}
	}
	if r.cfg.Mode != "" && st.modeOpt.Has {
		if err := setOpt("mode", r.cfg.Mode); err != nil {
			fail("unavailable", "agent rejected mode "+r.cfg.Mode+": "+err.Error())
			return
		}
	}

	prompt := buildPrompt(job.Messages, system, st.caps.SystemPromptAppend)
	if strings.TrimSpace(prompt) == "" {
		fail("bad_request", "the request has no user text for the agent")
		return
	}
	if err := emit(llm.WorkerEvent{Type: "start"}); err != nil {
		return
	}
	var lastUsage *Usage
	sendUsage := func(u *Usage) {
		if u == nil {
			return
		}
		if lastUsage != nil && *u == *lastUsage {
			return
		}
		uu := *u
		lastUsage = &uu
		_ = emit(llm.WorkerEvent{Type: "usage", Usage: workerUsage(u)})
	}
	update := func(u SessionUpdate) {
		sendUsage(u.Usage())
		text := u.Text()
		if text == "" {
			return
		}
		typ := "delta"
		if u.Kind() == "agent_thought_chunk" {
			typ = "reasoning_delta"
		}
		_ = emit(llm.WorkerEvent{Type: typ, Text: text})
	}
	res, err := st.client.Prompt(jobCtx, sess.SessionID, prompt, update)
	if err != nil {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			fail("timeout", "the agent did not finish within the job timeout")
		case errors.Is(err, context.Canceled):
			fail("client_canceled", "the job was cancelled")
		default:
			class, msg := classifyAgentError(err)
			fail(class, msg)
		}
		return
	}
	if u := res.Usage(); u != nil {
		sendUsage(u)
	}
	if jobCtx.Err() != nil {
		if errors.Is(jobCtx.Err(), context.DeadlineExceeded) {
			fail("timeout", "the agent did not finish within the job timeout")
		} else {
			fail("client_canceled", "the job was cancelled")
		}
		return
	}
	switch res.StopReason {
	case "cancelled", "canceled":
		fail("client_canceled", "the agent cancelled the prompt")
	case "refusal":
		_ = emit(llm.WorkerEvent{Type: "finish", Reason: "content_filter"})
	case "max_tokens":
		_ = emit(llm.WorkerEvent{Type: "finish", Reason: "length"})
	default:
		_ = emit(llm.WorkerEvent{Type: "finish", Reason: "stop"})
	}
}

func classifyAgentError(err error) (string, string) {
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "context") && (strings.Contains(lower, "length") || strings.Contains(lower, "window") || strings.Contains(lower, "too long")):
		return "context_length_exceeded", msg
	case strings.Contains(lower, "quota") || strings.Contains(lower, "rate limit") || strings.Contains(lower, "too many requests"):
		return "rate_limited", msg
	case strings.Contains(lower, "login") || strings.Contains(lower, "not authenticated") || strings.Contains(lower, "unauthorized"):
		return "upstream_auth", "Antigravity authentication failed: run `agy login` on the worker machine (" + msg + ")"
	case strings.Contains(lower, "unknown model") || strings.Contains(lower, "invalid model") || strings.Contains(lower, "bad request"):
		return "bad_request", msg
	case strings.Contains(lower, "cancel"):
		return "client_canceled", msg
	}
	return "unavailable", "agent failed the job: " + msg
}

// buildPrompt flattens an OpenAI/Anthropic-style message list into the one
// text prompt an ACP session takes. Prior turns become a transcript because
// one ACP session is one prompt (no synthetic replay of earlier turns).
func buildPrompt(msgs []llm.WorkerMessage, system string, systemAppended bool) string {
	var b strings.Builder
	if system != "" && !systemAppended {
		b.WriteString("System instructions:\n")
		b.WriteString(system)
		b.WriteString("\n\n")
	}
	if len(msgs) == 1 && msgs[0].Role == llm.RoleUser {
		b.WriteString(msgs[0].Text)
		return b.String()
	}
	last := len(msgs) - 1
	if last >= 0 && msgs[last].Role == llm.RoleUser {
		b.WriteString("Conversation so far:\n")
		for _, m := range msgs[:last] {
			b.WriteString(roleLabel(m.Role))
			b.WriteString(": ")
			b.WriteString(m.Text)
			b.WriteString("\n")
		}
		b.WriteString("\nCurrent user message:\n")
		b.WriteString(msgs[last].Text)
		return b.String()
	}
	b.WriteString("Conversation so far:\n")
	for _, m := range msgs {
		b.WriteString(roleLabel(m.Role))
		b.WriteString(": ")
		b.WriteString(m.Text)
		b.WriteString("\n")
	}
	b.WriteString("\nContinue the conversation as the assistant.")
	return b.String()
}

func roleLabel(role string) string {
	switch role {
	case llm.RoleAssistant:
		return "Assistant"
	case llm.RoleUser:
		return "User"
	case llm.RoleSystem, llm.RoleDeveloper:
		return "System"
	}
	return role
}
