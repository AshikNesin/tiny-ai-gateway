package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
	"github.com/ashiknesin/tiny-ai-gateway/internal/store"
)

// Worker protocol v1 (ADR-0054):
//
//	POST /backstage/workers/register             register (token scoped)
//	GET  /backstage/workers/{id}/control          long-lived SSE downlink
//	POST /backstage/workers/{id}/heartbeat        liveness + active count
//	POST /backstage/workers/{id}/jobs/{job}/events  streaming NDJSON upload
const (
	workerHeartbeatEvery = 10 * time.Second
	workerStaleAfter     = 45 * time.Second
	workerOfflineKeep    = 5 * time.Minute
	workerJobBuffer      = 64
	workerUploadLimit    = 16 << 20
)

// WorkerModel is one model a worker reports as available.
type WorkerModel struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// WorkerLimits describes the worker's own bounds.
type WorkerLimits struct {
	Concurrency int `json:"concurrency"`
}

// WorkerCapabilities are the ACP/agent features the worker found.
type WorkerCapabilities struct {
	SystemPromptAppend bool `json:"system_prompt_append"`
	TurnUsage          bool `json:"turn_usage"`
	Modes              bool `json:"modes"`
	ConfigOptions      bool `json:"config_options"`
}

// WorkerRegistration is the body of POST /backstage/workers/register.
type WorkerRegistration struct {
	Name         string             `json:"name"`
	Version      string             `json:"version,omitempty"`
	Workspace    string             `json:"workspace,omitempty"`
	Agent        string             `json:"agent,omitempty"`
	AgentVersion string             `json:"agent_version,omitempty"`
	Tier         string             `json:"tier,omitempty"`
	Models       []WorkerModel      `json:"models"`
	Limits       WorkerLimits       `json:"limits"`
	Capabilities WorkerCapabilities `json:"capabilities"`
}

// workerJobCommand is a command sent down the SSE control stream.
type workerJobCommand struct {
	Type  string `json:"type"`
	JobID string `json:"job_id"`
	llm.WorkerJob
}

type workerCancelCommand struct {
	Type  string `json:"type"`
	JobID string `json:"job_id"`
}

type workerState struct {
	ID          string
	TokenID     string
	Reg         WorkerRegistration
	Connected   bool
	conn        *workerConn
	active      int
	lastSeen    time.Time
	connectedAt time.Time
}

func (w *workerState) concurrency() int {
	if w.Reg.Limits.Concurrency > 0 {
		return w.Reg.Limits.Concurrency
	}
	return 1
}

func (w *workerState) supports(model string) bool {
	for _, m := range w.Reg.Models {
		if m.ID == model {
			return true
		}
	}
	return false
}

type workerConn struct {
	cmd  chan any
	done chan struct{}
	once sync.Once
}

func newWorkerConn() *workerConn {
	return &workerConn{cmd: make(chan any, 64), done: make(chan struct{})}
}

func (c *workerConn) close() {
	c.once.Do(func() { close(c.done) })
}

type workerJob struct {
	id       string
	workerID string
	model    string
	reg      *workerRegistry

	events chan llm.WorkerEvent
	done   chan struct{}
	abort  chan struct{}
	abortO sync.Once
	cancel sync.Once

	mu     sync.Mutex
	closed bool
}

func (j *workerJob) abortJob() {
	j.abortO.Do(func() { close(j.abort) })
}

// emit hands an event to the gateway's worker transport. It returns false
// when the gateway no longer wants the job (cancelled or closed).
func (j *workerJob) emit(ev llm.WorkerEvent) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return false
	}
	select {
	case j.events <- ev:
		return true
	case <-j.abort:
		return false
	case <-time.After(15 * time.Second):
		return false
	}
}

func (j *workerJob) close() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return
	}
	j.closed = true
	close(j.events)
	close(j.done)
}

// workerRegistry tracks connected workers and in-flight jobs. It is
// in-memory only: a gateway restart makes workers reconnect.
type workerRegistry struct {
	mu      sync.Mutex
	workers map[string]*workerState
	jobs    map[string]*workerJob
	now     func() time.Time
}

func newWorkerRegistry(now func() time.Time) *workerRegistry {
	if now == nil {
		now = time.Now
	}
	return &workerRegistry{workers: map[string]*workerState{}, jobs: map[string]*workerJob{}, now: now}
}

// WorkerView is the admin view of a worker.
type WorkerView struct {
	ID           string             `json:"id"`
	TokenID      string             `json:"token_id"`
	Name         string             `json:"name"`
	Version      string             `json:"version,omitempty"`
	Workspace    string             `json:"workspace,omitempty"`
	Agent        string             `json:"agent,omitempty"`
	AgentVersion string             `json:"agent_version,omitempty"`
	Tier         string             `json:"tier,omitempty"`
	Models       []WorkerModel      `json:"models"`
	Limits       WorkerLimits       `json:"limits"`
	Capabilities WorkerCapabilities `json:"capabilities"`
	Connected    bool               `json:"connected"`
	Active       int                `json:"active"`
	ConnectedAt  *time.Time         `json:"connected_at,omitempty"`
	LastSeen     time.Time          `json:"last_seen"`
}

// models returns the model ids offered by online workers, sorted and unique.
// The admin page uses them to suggest model names for a worker provider.
func (r *workerRegistry) models() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []string
	for _, w := range r.workers {
		if !w.Connected {
			continue
		}
		for _, m := range w.Reg.Models {
			ids = append(ids, m.ID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func (r *workerRegistry) list() []WorkerView {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]WorkerView, 0, len(r.workers))
	for _, w := range r.workers {
		v := WorkerView{ID: w.ID, TokenID: w.TokenID, Name: w.Reg.Name, Version: w.Reg.Version,
			Workspace: w.Reg.Workspace, Agent: w.Reg.Agent, AgentVersion: w.Reg.AgentVersion, Tier: w.Reg.Tier,
			Models: w.Reg.Models, Limits: w.Reg.Limits, Capabilities: w.Reg.Capabilities,
			Connected: w.Connected, Active: w.active, LastSeen: w.lastSeen}
		if !w.connectedAt.IsZero() {
			t := w.connectedAt
			v.ConnectedAt = &t
		}
		out = append(out, v)
	}
	// Stable order by name then id.
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].Name < out[i].Name || (out[j].Name == out[i].Name && out[j].ID < out[i].ID) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func (r *workerRegistry) register(reg WorkerRegistration, tokenID string) (*workerState, error) {
	if len(reg.Models) == 0 {
		return nil, errors.New("register at least one model: the worker could not find any available agent models")
	}
	if reg.Limits.Concurrency <= 0 {
		reg.Limits.Concurrency = 1
	}
	r.mu.Lock()
	now := r.now()
	var oldJobs []*workerJob
	// One live connection per worker name + token is enough for a
	// reconnecting worker; other workers need their own name.
	for id, w := range r.workers {
		if w.TokenID == tokenID && w.Reg.Name == reg.Name && w.Connected {
			if w.conn != nil {
				w.conn.close()
			}
			w.Connected = false
			w.conn = nil
			for _, j := range r.jobs {
				if j.workerID == id {
					oldJobs = append(oldJobs, j)
				}
			}
		}
	}
	w := &workerState{ID: "w_" + randomString(10), TokenID: tokenID, Reg: reg, lastSeen: now}
	r.workers[w.ID] = w
	r.mu.Unlock()
	r.failJobs(oldJobs, "worker reconnected while running the job")
	return w, nil
}

// attach binds an SSE control connection to a worker. A second control
// stream for the same worker replaces the first.
func (r *workerRegistry) attach(workerID, tokenID string) (*workerState, *workerConn, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	w := r.workers[workerID]
	if w == nil || w.TokenID != tokenID {
		return nil, nil, false
	}
	if w.conn != nil {
		w.conn.close()
	}
	c := newWorkerConn()
	w.conn = c
	w.Connected = true
	w.connectedAt = r.now()
	w.lastSeen = r.now()
	return w, c, true
}

func (r *workerRegistry) detach(workerID string, c *workerConn) {
	r.mu.Lock()
	w := r.workers[workerID]
	if w == nil || w.conn != c {
		r.mu.Unlock()
		return
	}
	w.Connected = false
	w.conn = nil
	c.close()
	var affected []*workerJob
	for _, j := range r.jobs {
		if j.workerID == workerID {
			affected = append(affected, j)
		}
	}
	r.mu.Unlock()
	r.failJobs(affected, "worker disconnected while running the job")
}

func (r *workerRegistry) touch(workerID, tokenID string, active int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	w := r.workers[workerID]
	if w == nil || w.TokenID != tokenID {
		return false
	}
	w.lastSeen = r.now()
	if active >= 0 {
		w.active = active
	}
	return true
}

// submit picks a connected worker that offers the model and has a free
// slot, assigns a job, and pushes it down the control stream.
func (r *workerRegistry) submit(ctx context.Context, job *llm.WorkerJob) (*workerJob, *llm.UpstreamError) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var pick *workerState
	best := math.MaxInt
	knownModel := false
	for _, w := range r.workers {
		if !w.Connected || w.conn == nil || !w.supports(job.Model) {
			continue
		}
		knownModel = true
		if w.active >= w.concurrency() {
			continue
		}
		if w.active < best {
			pick, best = w, w.active
		}
	}
	if pick == nil {
		if knownModel {
			return nil, &llm.UpstreamError{Status: http.StatusServiceUnavailable, Class: llm.ClassUnavailable,
				Message: fmt.Sprintf("all workers for model %q are busy: wait for a running job to finish, raise the worker's concurrency, or add another worker", job.Model)}
		}
		return nil, &llm.UpstreamError{Status: http.StatusServiceUnavailable, Class: llm.ClassUnavailable,
			Message: fmt.Sprintf("no worker is online for model %q: start tiny-ai-worker with that model (run `tiny-ai-worker -gateway <url> -token <worker token>`)", job.Model)}
	}
	j := &workerJob{id: "j_" + randomString(12), workerID: pick.ID, model: job.Model, reg: r,
		events: make(chan llm.WorkerEvent, workerJobBuffer), done: make(chan struct{}), abort: make(chan struct{})}
	cmd := workerJobCommand{Type: "job", JobID: j.id, WorkerJob: *job}
	select {
	case pick.conn.cmd <- cmd:
	default:
		return nil, &llm.UpstreamError{Status: http.StatusServiceUnavailable, Class: llm.ClassUnavailable,
			Message: fmt.Sprintf("worker %q is not reading its job stream: restart it or check its connection to the gateway", pick.Reg.Name)}
	}
	r.jobs[j.id] = j
	pick.active++
	go func() {
		select {
		case <-ctx.Done():
			r.cancelJob(j, pick, cmd.JobID)
		case <-j.done:
		}
	}()
	return j, nil
}

func (r *workerRegistry) cancelJob(j *workerJob, w *workerState, jobID string) {
	j.cancel.Do(func() {
		j.abortJob()
		r.mu.Lock()
		if w == nil {
			w = r.workers[j.workerID]
		}
		var conn *workerConn
		if w != nil {
			conn = w.conn
		}
		if conn != nil && r.jobs[j.id] == j {
			select {
			case conn.cmd <- workerCancelCommand{Type: "cancel", JobID: jobID}:
			default:
			}
		}
		r.mu.Unlock()
		go func() {
			select {
			case <-j.done:
			case <-time.After(10 * time.Second):
				r.finishJob(j)
			}
		}()
	})
}

func (r *workerRegistry) jobFor(workerID, jobID string) *workerJob {
	r.mu.Lock()
	defer r.mu.Unlock()
	j := r.jobs[jobID]
	if j == nil || j.workerID != workerID {
		return nil
	}
	return j
}

func (r *workerRegistry) finishJob(j *workerJob) {
	r.mu.Lock()
	if r.jobs[j.id] != j {
		r.mu.Unlock()
		return
	}
	delete(r.jobs, j.id)
	if w := r.workers[j.workerID]; w != nil && w.active > 0 {
		w.active--
	}
	r.mu.Unlock()
	j.close()
}

func (r *workerRegistry) failJobs(jobs []*workerJob, msg string) {
	for _, j := range jobs {
		j.emit(llm.WorkerEvent{Type: "error", Class: "unavailable", Message: msg})
		j.abortJob()
		r.finishJob(j)
	}
}

func (r *workerRegistry) closeToken(tokenID string) {
	r.mu.Lock()
	var conns []*workerConn
	for _, w := range r.workers {
		if w.TokenID == tokenID && w.conn != nil {
			conns = append(conns, w.conn)
		}
	}
	r.mu.Unlock()
	for _, c := range conns {
		c.close()
	}
}

// run sweeps stale connections and expired offline workers until ctx ends.
func (r *workerRegistry) run(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.sweep()
		}
	}
}

func (r *workerRegistry) sweep() {
	now := r.now()
	r.mu.Lock()
	var staleConns []*workerConn
	var staleJobs []*workerJob
	for id, w := range r.workers {
		if w.Connected && now.Sub(w.lastSeen) > workerStaleAfter {
			w.Connected = false
			if w.conn != nil {
				staleConns = append(staleConns, w.conn)
				w.conn.close()
				w.conn = nil
			}
			for _, j := range r.jobs {
				if j.workerID == id {
					staleJobs = append(staleJobs, j)
				}
			}
		}
		if w.Connected {
			continue
		}
		// Keep offline workers briefly for the admin page, then forget.
		hasJob := false
		for _, j := range r.jobs {
			if j.workerID == id {
				hasJob = true
				break
			}
		}
		if !hasJob && now.Sub(w.lastSeen) > workerOfflineKeep {
			delete(r.workers, id)
		}
	}
	r.mu.Unlock()
	_ = staleConns
	r.failJobs(staleJobs, "worker stopped sending heartbeats while running the job")
}

// --- worker endpoints (under /backstage, guarded by workerAuth) ---

func (s *Server) workerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/workers", s.adminListWorkers)
	mux.HandleFunc("GET /api/workers/tokens", s.adminListWorkerTokens)
	mux.HandleFunc("POST /api/workers/tokens", s.adminCreateWorkerToken)
	mux.HandleFunc("DELETE /api/workers/tokens/{id}", s.adminRevokeWorkerToken)
	mux.HandleFunc("POST /workers/register", s.workerAuth(s.handleWorkerRegister))
	mux.HandleFunc("GET /workers/{id}/control", s.workerAuth(s.handleWorkerControl))
	mux.HandleFunc("POST /workers/{id}/heartbeat", s.workerAuth(s.handleWorkerHeartbeat))
	mux.HandleFunc("POST /workers/{id}/jobs/{job}/events", s.workerAuth(s.handleWorkerJobEvents))
}

func (s *Server) handleWorkerRegister(w http.ResponseWriter, r *http.Request, tok store.WorkerTokenRecord) {
	var reg WorkerRegistration
	if err := readJSONBody(w, r, &reg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid worker registration: " + err.Error()})
		return
	}
	wkr, err := s.workers.register(reg, tok.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"worker_id": wkr.ID, "heartbeat_seconds": int(workerHeartbeatEvery / time.Second),
		"control_path": "/backstage/workers/" + wkr.ID + "/control",
		"events_path":  "/backstage/workers/" + wkr.ID + "/jobs/{job_id}/events",
	})
}

func (s *Server) handleWorkerControl(w http.ResponseWriter, r *http.Request, tok store.WorkerTokenRecord) {
	wkr, conn, ok := s.workers.attach(r.PathValue("id"), tok.ID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such worker: register again (the gateway may have restarted)"})
		return
	}
	defer s.workers.detach(wkr.ID, conn)
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flush := func() bool {
		_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
		if err := rc.Flush(); err != nil {
			return false
		}
		return true
	}
	_, _ = io.WriteString(w, ": connected\n\n")
	if !flush() {
		return
	}
	heartbeat := time.NewTicker(workerHeartbeatEvery)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-conn.done:
			return
		case cmd := <-conn.cmd:
			b, err := json.Marshal(cmd)
			if err != nil {
				continue
			}
			typ := "message"
			switch c := cmd.(type) {
			case workerJobCommand:
				typ = c.Type
			case workerCancelCommand:
				typ = c.Type
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, b)
			if !flush() {
				return
			}
		case <-heartbeat.C:
			_, _ = io.WriteString(w, ": ping\n\n")
			if !flush() {
				return
			}
			_ = s.workers.touch(wkr.ID, tok.ID, -1)
		}
	}
}

func (s *Server) handleWorkerHeartbeat(w http.ResponseWriter, r *http.Request, tok store.WorkerTokenRecord) {
	var in struct {
		Active int `json:"active"`
	}
	if r.ContentLength != 0 {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in)
	}
	if !s.workers.touch(r.PathValue("id"), tok.ID, in.Active) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such worker: register again (the gateway may have restarted)"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "active": in.Active})
}

func (s *Server) handleWorkerJobEvents(w http.ResponseWriter, r *http.Request, tok store.WorkerTokenRecord) {
	workerID, jobID := r.PathValue("id"), r.PathValue("job")
	j := s.workers.jobFor(workerID, jobID)
	if j == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown job: it may have finished, been cancelled, or the gateway restarted"})
		return
	}
	// Confirm the job's worker belongs to this token.
	found := false
	s.workers.mu.Lock()
	if w := s.workers.workers[workerID]; w != nil && w.TokenID == tok.ID {
		found = true
	}
	s.workers.mu.Unlock()
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown job: it does not belong to this worker token"})
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, workerUploadLimit))
	for {
		var ev llm.WorkerEvent
		err := dec.Decode(&ev)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid worker event stream: " + err.Error()})
			s.workers.finishJob(j)
			return
		}
		switch ev.Type {
		case "start", "delta", "reasoning_delta", "usage":
		case "finish", "error":
		default:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown worker event type " + ev.Type})
			s.workers.finishJob(j)
			return
		}
		if !j.emit(ev) {
			writeJSON(w, http.StatusGone, map[string]string{"error": "job is no longer active: it was cancelled or the client disconnected"})
			s.workers.finishJob(j)
			return
		}
		if ev.Type == "finish" || ev.Type == "error" {
			// Keep reading only until the terminal event; anything after is noise.
			break
		}
	}
	s.workers.finishJob(j)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- worker transport: resolves an HTTP request from llm.Worker into a job ---

type workerTransport struct {
	reg *workerRegistry
}

func (t *workerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body == nil {
		return nil, errors.New("worker request has no body")
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, 8<<20))
	_ = req.Body.Close()
	if err != nil {
		return nil, err
	}
	var job llm.WorkerJob
	if err := json.Unmarshal(body, &job); err != nil {
		return nil, fmt.Errorf("worker request body: %w", err)
	}
	j, ue := t.reg.submit(req.Context(), &job)
	if ue != nil {
		return workerErrorResponse(ue.Status, ue.Class.String(), ue.Message), nil
	}
	// Wait for the worker's first event before answering, so a worker that
	// could not start the session becomes a retryable/fallbackable failure
	// before any byte reaches the client (run.go's committed rule).
	var first llm.WorkerEvent
	var ok bool
	select {
	case first, ok = <-j.events:
	case <-req.Context().Done():
		// The client or timeout went away before the worker started.
		t.reg.cancelJob(j, t.reg.workerByID(j.workerID), j.id)
		return nil, req.Context().Err()
	}
	if !ok {
		return workerErrorResponse(http.StatusBadGateway, llm.ClassUnavailable.String(), "worker closed the job before starting"), nil
	}
	if first.Type == "error" {
		status, class := workerEventStatus(first.Class)
		t.reg.finishJob(j)
		return workerErrorResponse(status, class, first.Message), nil
	}
	pr, pw := io.Pipe()
	resp := &http.Response{StatusCode: http.StatusOK, Status: "200 OK",
		Header: http.Header{"Content-Type": []string{"application/x-ndjson"}}, Body: pr, Request: req}
	go func() {
		defer pw.Close()
		enc := json.NewEncoder(pw)
		send := func(ev llm.WorkerEvent) bool {
			if err := enc.Encode(ev); err != nil {
				return false
			}
			if ev.Type == "finish" || ev.Type == "error" {
				return false
			}
			return true
		}
		if !send(first) {
			return
		}
		for {
			select {
			case ev, ok := <-j.events:
				if !ok {
					return
				}
				if !send(ev) {
					return
				}
			case <-req.Context().Done():
				t.reg.cancelJob(j, t.reg.workerByID(j.workerID), j.id)
				return
			}
		}
	}()
	return resp, nil
}

func (r *workerRegistry) workerByID(id string) *workerState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.workers[id]
}

func workerEventStatus(class string) (int, string) {
	switch class {
	case "bad_request":
		return http.StatusBadRequest, llm.ClassBadRequest.String()
	case "context_length_exceeded":
		return http.StatusBadRequest, llm.ClassContextLength.String()
	case "rate_limited":
		return http.StatusTooManyRequests, llm.ClassRateLimited.String()
	case "upstream_auth":
		return http.StatusUnauthorized, llm.ClassAuth.String()
	case "timeout":
		return http.StatusGatewayTimeout, llm.ClassTimeout.String()
	case "connect":
		return http.StatusBadGateway, llm.ClassConnect.String()
	case "truncated":
		return http.StatusBadGateway, llm.ClassTruncated.String()
	case "client_canceled":
		return 499, llm.ClassCanceled.String()
	}
	return http.StatusServiceUnavailable, llm.ClassUnavailable.String()
}

func workerErrorResponse(status int, class, msg string) *http.Response {
	if status < 400 {
		status = http.StatusBadGateway
	}
	b, _ := json.Marshal(map[string]any{"error": map[string]string{"message": msg, "class": class}})
	return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header: http.Header{"Content-Type": []string{"application/json"}},
		Body:   io.NopCloser(bytes.NewReader(b))}
}
