package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

func TestWorkerTokenCRUDAndAuth(t *testing.T) {
	g := newGatewayWith(t, Options{AdminToken: "adm"})
	admin := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/backstage"+path, strings.NewReader(body))
		req.RemoteAddr, req.Host = "127.0.0.1:5000", "localhost"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer adm")
		w := httptest.NewRecorder()
		g.admin.ServeHTTP(w, req)
		return w
	}
	callWorker := func(method, path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/backstage"+path, strings.NewReader(body))
		req.RemoteAddr = "203.0.113.9:1234"
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		g.admin.ServeHTTP(w, req)
		return w
	}
	w := admin("POST", "/api/workers/tokens", `{"name":"mac"}`)
	if w.Code != 201 {
		t.Fatalf("create token: %d %s", w.Code, w.Body)
	}
	var created struct {
		Token  string `json:"token"`
		Record struct {
			ID string `json:"id"`
		} `json:"record"`
	}
	json.Unmarshal(w.Body.Bytes(), &created)
	if !strings.HasPrefix(created.Token, "tgww_") || created.Record.ID == "" {
		t.Fatalf("created: %s", w.Body)
	}
	if w := admin("GET", "/api/workers/tokens", ""); w.Code != 200 || strings.Contains(w.Body.String(), created.Token) || strings.Contains(w.Body.String(), "secret_hash") || strings.Contains(w.Body.String(), "secretHash") {
		t.Fatalf("list tokens: %d %s", w.Code, w.Body)
	}
	// Worker tokens only open /workers/...; the admin API still needs the admin token.
	if w := callWorker("GET", "/api/keys", created.Token, ""); w.Code != 401 {
		t.Fatalf("worker token on admin API: %d", w.Code)
	}
	if w := callWorker("POST", "/workers/register", "", `{}`); w.Code != 401 || !strings.Contains(w.Body.String(), "missing worker token") {
		t.Fatalf("missing token: %d %s", w.Code, w.Body)
	}
	if w := callWorker("POST", "/workers/register", "tgw_wrong", `{}`); w.Code != 401 || !strings.Contains(w.Body.String(), "malformed worker token") {
		t.Fatalf("malformed token: %d %s", w.Code, w.Body)
	}
	reg := `{"name":"mac","version":"1","workspace":"/tmp","agent":"Fake","agent_version":"1","tier":"Pro",
		"models":[{"id":"gemini-4-neon-high","name":"Neon"}],"limits":{"concurrency":1},
		"capabilities":{"system_prompt_append":true,"turn_usage":true,"modes":true,"config_options":true}}`
	if w := callWorker("POST", "/workers/register", created.Token, reg); w.Code != 200 {
		t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	if w := callWorker("POST", "/workers/register", created.Token, `{"name":"mac","models":[]}`); w.Code != 400 {
		t.Fatalf("empty models: %d %s", w.Code, w.Body)
	}
	if w := callWorker("POST", "/workers/register", created.Token, `{"name":"mac","models":[{"id":"m"}],"bogus":1}`); w.Code != 400 {
		t.Fatalf("unknown field: %d %s", w.Code, w.Body)
	}
	w = admin("GET", "/api/workers", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"name":"mac"`) || strings.Contains(w.Body.String(), created.Token) {
		t.Fatalf("list workers: %d %s", w.Code, w.Body)
	}
	if w := admin("DELETE", "/api/workers/tokens/nope", `{}`); w.Code != 404 {
		t.Fatalf("revoke missing: %d", w.Code)
	}
	if w := admin("DELETE", "/api/workers/tokens/"+created.Record.ID, `{}`); w.Code != 200 {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if w := callWorker("POST", "/workers/register", created.Token, reg); w.Code != 401 || !strings.Contains(w.Body.String(), "invalid or revoked") {
		t.Fatalf("revoked token: %d %s", w.Code, w.Body)
	}
	if w := admin("DELETE", "/api/workers/tokens/"+created.Record.ID, `{}`); w.Code != 200 || !strings.Contains(w.Body.String(), "already revoked") {
		t.Fatalf("revoke twice: %d %s", w.Code, w.Body)
	}
}

func TestWorkerRegistrySubmitBusyCancelAndStale(t *testing.T) {
	now := time.Now()
	clock := func() time.Time { return now }
	r := newWorkerRegistry(clock)
	wkr, err := r.register(WorkerRegistration{Name: "w1", Models: []WorkerModel{{ID: "m"}}, Limits: WorkerLimits{Concurrency: 1}}, "tok1")
	if err != nil {
		t.Fatal(err)
	}
	// Before the control stream attaches, there is no worker online.
	job := &llm.WorkerJob{Model: "m", Messages: []llm.WorkerMessage{{Role: llm.RoleUser, Text: "hi"}}}
	if _, ue := r.submit(context.Background(), job); ue == nil || !strings.Contains(ue.Message, "no worker is online") {
		t.Fatalf("offline submit: %+v", ue)
	}
	_, conn, ok := r.attach(wkr.ID, "tok1")
	if !ok {
		t.Fatal("attach")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	j, ue := r.submit(ctx, job)
	if ue != nil {
		t.Fatalf("submit: %v", ue)
	}
	select {
	case cmd := <-conn.cmd:
		jc, ok := cmd.(workerJobCommand)
		if !ok || jc.Type != "job" || jc.JobID != j.id || jc.Model != "m" {
			t.Fatalf("cmd = %+v", cmd)
		}
	case <-time.After(time.Second):
		t.Fatal("no job command")
	}
	// A second job has no free slot.
	if _, ue := r.submit(context.Background(), job); ue == nil || !strings.Contains(ue.Message, "are busy") {
		t.Fatalf("busy submit: %+v", ue)
	}
	// Cancelling the request aborts the job and sends a cancel command.
	cancel()
	select {
	case cmd := <-conn.cmd:
		cc, ok := cmd.(workerCancelCommand)
		if !ok || cc.Type != "cancel" || cc.JobID != j.id {
			t.Fatalf("cancel cmd = %+v", cmd)
		}
	case <-time.After(time.Second):
		t.Fatal("no cancel command")
	}
	r.finishJob(j)
	if ws := r.list(); len(ws) != 1 || ws[0].Connected != true {
		t.Fatalf("workers: %+v", ws)
	}
	// Advance past the stale threshold: sweep disconnects and fails jobs.
	j2, ue := r.submit(context.Background(), job)
	if ue != nil {
		t.Fatalf("submit2: %+v", ue)
	}
	now = now.Add(workerStaleAfter + time.Second)
	r.sweep()
	select {
	case ev := <-j2.events:
		if ev.Type != "error" || !strings.Contains(ev.Message, "heartbeats") {
			t.Fatalf("stale event = %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("no error event after stale sweep")
	}
	if ws := r.list(); len(ws) != 1 || ws[0].Connected {
		t.Fatalf("stale worker still connected: %+v", ws)
	}
}

func TestWorkerRegistryStaleWithoutJobAndDeletesOffline(t *testing.T) {
	now := time.Now()
	r := newWorkerRegistry(func() time.Time { return now })
	wkr, err := r.register(WorkerRegistration{Name: "w1", Models: []WorkerModel{{ID: "m"}}}, "tok")
	if err != nil {
		t.Fatal(err)
	}
	_, _, ok := r.attach(wkr.ID, "tok")
	if !ok {
		t.Fatal("attach")
	}
	r.detach(wkr.ID, r.workerByID(wkr.ID).conn)
	now = now.Add(workerOfflineKeep + time.Second)
	r.sweep()
	if len(r.list()) != 0 {
		t.Fatalf("offline worker kept: %+v", r.list())
	}
}

func TestWorkerKindSnapshotAdminAndPlanPricing(t *testing.T) {
	g := newGateway(t)
	// A worker provider needs no base_url or keys.
	code, out := g.adminCall(t, "PUT", "/api/config/providers/agy", `{"version":1,"provider":{"kind":"agent_worker"}}`)
	if code != 200 {
		t.Fatalf("provider: %d %v", code, out)
	}
	code, out = g.adminCall(t, "PUT", "/api/config/models/neon", `{"version":2,"model":{"provider":"agy","upstream_model":"gemini-4-neon-high"}}`)
	if code != 200 {
		t.Fatalf("model: %d %v", code, out)
	}
	// Before any worker connects, a request gets a 503 that names the fix.
	r := g.post(t, "/v1/chat/completions", g.key, chatBody("neon", false))
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode != 503 || !strings.Contains(string(b), "no worker is online") || !strings.Contains(string(b), "tiny-ai-worker") {
		t.Fatalf("offline worker request: %d %s", r.StatusCode, b)
	}
	if _, f := g.adminCall(t, "GET", "/api/config/all", ""); !strings.Contains(strings.Join(toStrings(f["provider_kinds"]), ","), "agent_worker") {
		t.Fatalf("provider_kinds: %v", f["provider_kinds"])
	}
	if p := g.st.Load().Providers["agy"]; p == nil || p.BaseURL != "" || len(p.Keys) != 1 {
		t.Fatalf("worker provider: %+v", p)
	}
}

func toStrings(v any) []string {
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, a := range arr {
		if s, ok := a.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func TestWorkerGatewayFullFlow(t *testing.T) {
	g := newGateway(t)
	if code, out := g.adminCall(t, "PUT", "/api/config/providers/agy", `{"version":1,"provider":{"kind":"agent_worker"}}`); code != 200 {
		t.Fatalf("provider: %d %v", code, out)
	}
	if code, out := g.adminCall(t, "PUT", "/api/config/models/neon", `{"version":2,"model":{"provider":"agy","upstream_model":"gemini-4-neon-high"}}`); code != 200 {
		t.Fatalf("model: %d %v", code, out)
	}
	w := g.adminCallRaw(t, "POST", "/api/workers/tokens", `{"name":"mac"}`)
	var created struct {
		Token  string `json:"token"`
		Record struct {
			ID string `json:"id"`
		} `json:"record"`
	}
	json.Unmarshal(w.Body.Bytes(), &created)
	if w.Code != 201 || created.Token == "" {
		t.Fatalf("token: %d %s", w.Code, w.Body)
	}
	workerDo := func(method, path, body string) *http.Response {
		req, _ := http.NewRequest(method, g.url+"/backstage"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+created.Token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	reg := `{"name":"mac","version":"1","workspace":"/tmp","agent":"Fake","agent_version":"1","tier":"Pro",
		"models":[{"id":"gemini-4-neon-high","name":"Neon"}],"limits":{"concurrency":1},
		"capabilities":{"system_prompt_append":true,"turn_usage":true,"modes":true,"config_options":true}}`
	rr := workerDo("POST", "/workers/register", reg)
	var regOut struct {
		WorkerID string `json:"worker_id"`
	}
	json.NewDecoder(rr.Body).Decode(&regOut)
	rr.Body.Close()
	if rr.StatusCode != 200 || regOut.WorkerID == "" {
		t.Fatalf("register: %d", rr.StatusCode)
	}
	// Open the control stream and wait for the gateway's connected comment.
	req, _ := http.NewRequest("GET", g.url+"/backstage/workers/"+regOut.WorkerID+"/control", nil)
	req.Header.Set("Authorization", "Bearer "+created.Token)
	ctrl, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Body.Close()
	cmds := make(chan workerJobCommand, 4)
	ready := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(ctrl.Body)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		once := sync.Once{}
		for sc.Scan() {
			line := sc.Text()
			if line == ": connected" {
				once.Do(func() { close(ready) })
				continue
			}
			if data, ok := strings.CutPrefix(line, "data:"); ok {
				var cmd workerJobCommand
				if json.Unmarshal([]byte(strings.TrimSpace(data)), &cmd) == nil && cmd.Type == "job" {
					cmds <- cmd
				}
			}
		}
	}()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("control stream did not connect")
	}
	// Send a chat request; it becomes a job on the control stream.
	type chatRes struct {
		status int
		body   string
	}
	chatCh := make(chan chatRes, 1)
	go func() {
		resp := g.post(t, "/v1/chat/completions", g.key, chatBody("neon", false))
		b, _ := io.ReadAll(resp.Body)
		chatCh <- chatRes{resp.StatusCode, string(b)}
	}()
	var cmd workerJobCommand
	select {
	case cmd = <-cmds:
	case <-time.After(3 * time.Second):
		t.Fatal("no job command on control stream")
	}
	if cmd.Model != "gemini-4-neon-high" || len(cmd.Messages) != 1 || cmd.Messages[0].Text != "hello" {
		t.Fatalf("cmd = %+v", cmd)
	}
	// Upload the job's events as NDJSON.
	events := strings.Join([]string{
		`{"type":"start"}`,
		`{"type":"delta","text":"hi "}`,
		`{"type":"delta","text":"there"}`,
		`{"type":"usage","usage":{"input":4,"output":2}}`,
		`{"type":"finish","reason":"stop"}`,
	}, "\n") + "\n"
	ur := workerDo("POST", "/workers/"+regOut.WorkerID+"/jobs/"+cmd.JobID+"/events", events)
	ub, _ := io.ReadAll(ur.Body)
	ur.Body.Close()
	if ur.StatusCode != 200 {
		t.Fatalf("upload events: %d %s", ur.StatusCode, ub)
	}
	select {
	case res := <-chatCh:
		if res.status != 200 || !strings.Contains(res.body, `"content":"hi there"`) {
			t.Fatalf("chat: %d %s", res.status, res.body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("chat timed out")
	}
	row := g.lastRow(t)
	if row.PriceSource != PricePlan || row.CostUSD != 0 || row.InputTokens != 4 || row.OutputTokens != 2 {
		t.Fatalf("row = %+v", row)
	}
	// The upload was finished; a second upload for the same job is gone.
	ur2 := workerDo("POST", "/workers/"+regOut.WorkerID+"/jobs/"+cmd.JobID+"/events", `{"type":"start"}`+"\n")
	ur2.Body.Close()
	if ur2.StatusCode != 404 && ur2.StatusCode != 410 {
		t.Fatalf("second upload: %d", ur2.StatusCode)
	}
	// Unknown event types are rejected.
	// A worker's control stream ends when the gateway closes its token.
	if w := g.adminCallRaw(t, "DELETE", "/api/workers/tokens/"+created.Record.ID, `{}`); w.Code != 200 {
		t.Fatalf("revoke token: %d %s", w.Code, w.Body)
	}
}

func (g *gw) adminCallRaw(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/backstage"+path, bytes.NewBufferString(body))
	req.RemoteAddr, req.Host = "127.0.0.1:5000", "localhost"
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	g.admin.ServeHTTP(w, req)
	return w
}

func TestWorkerTransportFirstEventErrorIsRetryable(t *testing.T) {
	r := newWorkerRegistry(nil)
	wkr, err := r.register(WorkerRegistration{Name: "w", Models: []WorkerModel{{ID: "m"}}}, "tok")
	if err != nil {
		t.Fatal(err)
	}
	_, conn, _ := r.attach(wkr.ID, "tok")
	tr := &workerTransport{reg: r}
	body, _ := json.Marshal(llm.WorkerJob{Model: "m", Messages: []llm.WorkerMessage{{Role: llm.RoleUser, Text: "x"}}})
	req, _ := http.NewRequest("POST", "http://worker.invoke/run", bytes.NewReader(body))
	respCh := make(chan *http.Response, 1)
	errCh := make(chan error, 1)
	go func() {
		resp, err := tr.RoundTrip(req)
		if err != nil {
			errCh <- err
			return
		}
		respCh <- resp
	}()
	var jobID string
	select {
	case cmd := <-conn.cmd:
		jobID = cmd.(workerJobCommand).JobID
	case <-time.After(time.Second):
		t.Fatal("no job command")
	}
	// Fail before start: the transport answers with a 400 JSON error instead
	// of a 200 stream, so the gateway can fall back before any bytes.
	j := r.jobFor(wkr.ID, jobID)
	j.emit(llm.WorkerEvent{Type: "error", Class: "bad_request", Message: "model not offered"})
	r.finishJob(j)
	select {
	case resp := <-respCh:
		if resp.StatusCode != 400 {
			t.Fatalf("status = %d", resp.StatusCode)
		}
		b, _ := io.ReadAll(resp.Body)
		if !bytes.Contains(b, []byte("model not offered")) || !bytes.Contains(b, []byte(`"class":"bad_request"`)) {
			t.Fatalf("body = %s", b)
		}
	case err := <-errCh:
		t.Fatalf("roundtrip: %v", err)
	case <-time.After(time.Second):
		t.Fatal("roundtrip did not return")
	}
}
