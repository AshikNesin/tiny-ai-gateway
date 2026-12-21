package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/auth"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
)

type routes struct {
	*harness
	q             *Queue
	srv           *httptest.Server
	admin, member string // bearer tokens
}

func newRoutes(t *testing.T) *routes {
	t.Helper()
	h := newHarness(t)
	h.cfg.Auth.PasswordIterations = 1000
	env := config.Env{Mode: "test", JWTSecret: strings.Repeat("s", 32), AdminAuthKey: "k"}
	svc := auth.New(h.db, env, h.cfg, nil, h.clock.now)
	q := h.queue()
	rt := api.NewRouter(http.NewServeMux()).Group("/api/v1")
	q.RegisterRoutes(rt, svc.RequireSession)
	r := &routes{harness: h, q: q, srv: httptest.NewServer(rt.Mux())}
	t.Cleanup(r.srv.Close)

	token := func(u auth.User, err error) string {
		if err != nil {
			t.Fatal(err)
		}
		s, err := svc.StartSession(h.ctx, httptest.NewRecorder(), u)
		if err != nil {
			t.Fatal(err)
		}
		return s.Token
	}
	r.admin = token(svc.SetupFirstUser(h.ctx, auth.CreateUserInput{Email: "admin@example.com", Password: "secret1"}))
	r.member = token(svc.CreateUser(h.ctx, auth.CreateUserInput{Email: "member@example.com", Password: "secret1"}, false))
	return r
}

type reply struct {
	status int
	body   struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
		Error   struct {
			Code    string          `json:"code"`
			Message string          `json:"message"`
			Details json.RawMessage `json:"details"`
		} `json:"error"`
	}
}

func (r *routes) call(t *testing.T, token, method, path, body string) reply {
	t.Helper()
	req, _ := http.NewRequest(method, r.srv.URL+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out reply
	out.status = res.StatusCode
	if err := json.NewDecoder(res.Body).Decode(&out.body); err != nil {
		t.Fatalf("%s %s: decode: %v", method, path, err)
	}
	return out
}

func (r *routes) do(t *testing.T, method, path, body string) reply {
	t.Helper()
	return r.call(t, r.admin, method, path, body)
}

func expectError(t *testing.T, got reply, status int, code, message string) {
	t.Helper()
	if got.status != status || got.body.Error.Code != code || got.body.Error.Message != message {
		t.Fatalf("got %d %s %q, want %d %s %q", got.status, got.body.Error.Code, got.body.Error.Message, status, code, message)
	}
}

func expectData(t *testing.T, got reply, status int, want string) {
	t.Helper()
	if got.status != status || string(got.body.Data) != want {
		t.Fatalf("got %d %s (%+v), want %d %s", got.status, got.body.Data, got.body.Error, status, want)
	}
}

func TestRoutesAreAdminOnly(t *testing.T) {
	r := newRoutes(t)
	expectError(t, r.call(t, "", "GET", "/api/v1/jobs/stats", ""), 401, "SESSION_INVALID", "No token provided")
	expectError(t, r.call(t, r.member, "GET", "/api/v1/jobs/stats", ""), 403, "FORBIDDEN", "Admin access required")
	expectError(t, r.call(t, r.member, "POST", "/api/v1/jobs", `{"jobName":"x"}`), 403, "FORBIDDEN", "Admin access required")
	expectData(t, r.do(t, "GET", "/api/v1/jobs/stats", ""), 200, `{"active":0,"cancelled":0,"completed":0,"created":0,"failed":0}`)
}

func TestRoutesRequireSessionMiddleware(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("RegisterRoutes without a session guard must panic")
		}
	}()
	New(Options{}).RegisterRoutes(api.NewRouter(http.NewServeMux()), nil)
}

func TestCreateAndReadJob(t *testing.T) {
	r := newRoutes(t)
	res := r.do(t, "POST", "/api/v1/jobs", `{"jobName":"send-email","data":{"to":"a@b.c"},"options":{"priority":"5","delaySeconds":60,"singletonKey":"u1"},"extra":true}`)
	var created struct {
		JobID   string          `json:"jobId"`
		JobName string          `json:"jobName"`
		Data    json.RawMessage `json:"data"`
	}
	json.Unmarshal(res.body.Data, &created)
	if res.status != 201 || created.JobName != "send-email" || string(created.Data) != `{"to":"a@b.c"}` || len(created.JobID) != 36 {
		t.Fatalf("create = %d %s", res.status, res.body.Data)
	}
	want := `{"id":"` + created.JobID + `","name":"send-email","data":{"to":"a@b.c"},"state":"created","priority":5,` +
		`"retryLimit":3,"retryCount":0,"retryDelay":60,"runAt":"2026-12-20T10:01:00.000Z","startedAt":null,` +
		`"completedAt":null,"createdAt":"2026-12-20T10:00:00.000Z","output":null,"error":null,"singletonKey":"u1"}`
	expectData(t, r.do(t, "GET", "/api/v1/jobs/"+created.JobID, ""), 200, want)
	expectError(t, r.do(t, "GET", "/api/v1/jobs/nope", ""), 404, CodeJobNotFound, "Job not found: nope")

	// The same singleton key answers the existing job's id.
	again := r.do(t, "POST", "/api/v1/jobs", `{"jobName":"send-email","options":{"singletonKey":"u1"}}`)
	if !strings.Contains(string(again.body.Data), created.JobID) || strings.Contains(string(again.body.Data), `"data"`) {
		t.Fatalf("singleton = %s", again.body.Data)
	}
}

func TestCreateJobValidation(t *testing.T) {
	r := newRoutes(t)
	res := r.do(t, "POST", "/api/v1/jobs", `{"jobName":"","options":{"retryLimit":101,"priority":1.5,"delaySeconds":"soon","singletonKey":""}}`)
	expectError(t, res, 400, "VALIDATION_ERROR", "Validation failed")
	var details map[string][]string
	json.Unmarshal(res.body.Error.Details, &details)
	want := map[string]string{
		"jobName":              "Too small: expected string to have >=1 characters",
		"options.retryLimit":   "Too big: expected number to be <=100",
		"options.priority":     "Invalid input: expected int, received number",
		"options.delaySeconds": "Invalid input: expected number, received NaN",
		"options.singletonKey": "Too small: expected string to have >=1 characters",
	}
	if len(details) != len(want) {
		t.Fatalf("details = %v", details)
	}
	for k, msg := range want {
		if len(details[k]) != 1 || details[k][0] != msg {
			t.Errorf("details[%s] = %v, want %q", k, details[k], msg)
		}
	}
	res = r.do(t, "POST", "/api/v1/jobs", `{}`)
	if !strings.Contains(string(res.body.Error.Details), `"jobName":["Invalid input: expected string, received undefined"]`) {
		t.Fatalf("missing name: %s", res.body.Error.Details)
	}
	expectError(t, r.do(t, "POST", "/api/v1/jobs", `{`), 400, "VALIDATION_ERROR", "Invalid JSON body")
}

func TestListFilterAndStats(t *testing.T) {
	r := newRoutes(t)
	r.q.Register("ok", func(ctx context.Context, job *Context) error { return nil })
	r.q.Register("bad", func(ctx context.Context, job *Context) error { return errors.New("no") })
	a := mustAdd(t, r.q, "ok", nil, SendOptions{})
	r.clock.add(time.Second)
	mustAdd(t, r.q, "bad", nil, SendOptions{RetryLimit: Int(0)})
	mustTick(t, r.q)
	r.clock.set(t0.Add(time.Hour))
	mustAdd(t, r.q, "report_100%", nil, SendOptions{})

	expectData(t, r.do(t, "GET", "/api/v1/jobs/stats", ""), 200, `{"active":0,"cancelled":0,"completed":1,"created":1,"failed":1}`)
	expectData(t, r.do(t, "GET", "/api/v1/jobs/available", ""), 200, `{"jobs":["bad","ok","report_100%"]}`)

	list := func(query string) (names []string, total int) {
		res := r.do(t, "GET", "/api/v1/jobs"+query, "")
		var body struct {
			Jobs  []struct{ Name string } `json:"jobs"`
			Total int                     `json:"total"`
		}
		if res.status != 200 || json.Unmarshal(res.body.Data, &body) != nil {
			t.Fatalf("GET %s = %d %+v", query, res.status, res.body.Error)
		}
		for _, j := range body.Jobs {
			names = append(names, j.Name)
		}
		return names, body.Total
	}
	if names, total := list(""); !equalStrings(names, []string{"report_100%", "bad", "ok"}) || total != 3 {
		t.Fatalf("all = %v %d", names, total)
	}
	if names, total := list("?limit=1&offset=1"); !equalStrings(names, []string{"bad"}) || total != 3 {
		t.Fatalf("page = %v %d", names, total)
	}
	if names, _ := list("?state=completed"); !equalStrings(names, []string{"ok"}) {
		t.Fatalf("completed = %v", names)
	}
	if names, _ := list("?search=OK"); !equalStrings(names, []string{"ok"}) {
		t.Fatalf("search name = %v", names)
	}
	if names, _ := list("?search=" + a[:8]); !equalStrings(names, []string{"ok"}) {
		t.Fatalf("search id = %v", names)
	}
	if names, _ := list("?search=_100%25"); !equalStrings(names, []string{"report_100%"}) {
		t.Fatalf("search wildcards literally = %v", names)
	}
	if names, _ := list("?startDate=2026-12-20T10:30:00.000Z&endDate=2026-12-20T11:00:00.000Z"); !equalStrings(names, []string{"report_100%"}) {
		t.Fatalf("date range = %v", names)
	}
	expectError(t, r.do(t, "GET", "/api/v1/jobs?state=bogus", ""), 400, "BAD_REQUEST",
		"Invalid job state: bogus. Valid states: created, active, completed, failed, cancelled")
	expectError(t, r.do(t, "GET", "/api/v1/jobs?startDate=yesterday", ""), 400, "BAD_REQUEST", "Invalid startDate: yesterday")
	res := r.do(t, "GET", "/api/v1/jobs?limit=0", "")
	expectError(t, res, 400, "VALIDATION_ERROR", "Validation failed")
	if d := details(res); len(d) != 1 || len(d["limit"]) != 1 || d["limit"][0] != "Too small: expected number to be >=1" {
		t.Fatalf("details = %s", res.body.Error.Details)
	}

	expectData(t, r.do(t, "DELETE", "/api/v1/jobs/state/failed", ""), 200, `{"count":1}`)
	expectError(t, r.do(t, "DELETE", "/api/v1/jobs/state/nope", ""), 400, "BAD_REQUEST",
		"Invalid job state: nope. Valid states: created, active, completed, failed, cancelled")
}

func TestJobActionRoutes(t *testing.T) {
	r := newRoutes(t)
	r.q.Register("ok", func(ctx context.Context, job *Context) error {
		job.Logger.Warn("careful", "n", 2)
		return nil
	})
	done := mustAdd(t, r.q, "ok", nil, SendOptions{})
	mustTick(t, r.q)
	queued := mustAdd(t, r.q, "ok", nil, SendOptions{DelaySeconds: 60})

	expectError(t, r.do(t, "POST", "/api/v1/jobs/"+done+"/cancel", ""), 400, CodeJobActionNotAllowed,
		"Cannot cancel a completed job (allowed from: created, active)")
	expectError(t, r.do(t, "POST", "/api/v1/jobs/nope/retry", ""), 404, CodeJobNotFound, "Job not found: nope")
	expectData(t, r.do(t, "POST", "/api/v1/jobs/"+queued+"/cancel", ""), 200, `{"success":true}`)
	expectData(t, r.do(t, "POST", "/api/v1/jobs/"+queued+"/resume", ""), 200, `{"success":true}`)
	expectData(t, r.do(t, "POST", "/api/v1/jobs/"+queued+"/cancel", ""), 200, `{"success":true}`)
	expectData(t, r.do(t, "POST", "/api/v1/jobs/"+queued+"/retry", ""), 200, `{"success":true}`)

	res := r.do(t, "POST", "/api/v1/jobs/"+done+"/rerun", "")
	var rerun struct {
		NewJobID string `json:"newJobId"`
	}
	json.Unmarshal(res.body.Data, &rerun)
	if res.status != 200 || len(rerun.NewJobID) != 36 || rerun.NewJobID == done {
		t.Fatalf("rerun = %d %s", res.status, res.body.Data)
	}

	res = r.do(t, "POST", "/api/v1/jobs/bulk-rerun", `{"jobIds":["`+done+`","`+queued+`"]}`)
	var bulk []BulkRerunResult
	json.Unmarshal(res.body.Data, &bulk)
	if res.status != 200 || len(bulk) != 2 || !bulk[0].Success || bulk[0].NewJobID == "" ||
		bulk[1].Success || bulk[1].Error != "Cannot rerun a created job (allowed from: completed, failed)" ||
		strings.Contains(string(res.body.Data), `"newJobId":""`) {
		t.Fatalf("bulk = %s", res.body.Data)
	}
	res = r.do(t, "POST", "/api/v1/jobs/bulk-rerun", `{"jobIds":[]}`)
	if d := details(res); res.status != 400 || len(d) != 1 || len(d["jobIds"]) != 1 || d["jobIds"][0] != "Too small: expected array to have >=1 items" {
		t.Fatalf("empty bulk = %d %s", res.status, res.body.Error.Details)
	}

	logs := r.do(t, "GET", "/api/v1/jobs/"+done+"/logs", "")
	var rows []struct {
		ID        int64           `json:"id"`
		JobID     string          `json:"jobId"`
		JobName   string          `json:"jobName"`
		Level     string          `json:"level"`
		Message   string          `json:"message"`
		Data      json.RawMessage `json:"data"`
		Timestamp string          `json:"timestamp"`
	}
	json.Unmarshal(logs.body.Data, &rows)
	if len(rows) != 3 || rows[1].Level != "warn" || rows[1].Message != "careful" || string(rows[1].Data) != `{"n":2}` ||
		rows[1].JobName != "ok" || rows[1].JobID != done || rows[1].Timestamp != "2026-12-20T10:00:00.000Z" {
		t.Fatalf("logs = %s", logs.body.Data)
	}
	after := r.do(t, "GET", "/api/v1/jobs/"+done+"/logs?afterId="+jsonNumber(rows[1].ID), "")
	if !strings.Contains(string(after.body.Data), `"message":"Job ok completed"`) || strings.Contains(string(after.body.Data), "careful") {
		t.Fatalf("logs after = %s", after.body.Data)
	}

	expectData(t, r.do(t, "DELETE", "/api/v1/jobs/"+done, ""), 200, `{"success":true}`)
	expectData(t, r.do(t, "GET", "/api/v1/jobs/"+done+"/logs", ""), 200, `[]`)
	expectError(t, r.do(t, "DELETE", "/api/v1/jobs/"+done, ""), 404, CodeJobNotFound, "Job not found: "+done)
}

func details(r reply) map[string][]string {
	var d map[string][]string
	json.Unmarshal(r.body.Error.Details, &d)
	return d
}

func jsonNumber(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestScheduleRoutes(t *testing.T) {
	r := newRoutes(t)
	expectData(t, r.do(t, "GET", "/api/v1/jobs/schedule", ""), 200, `[]`)
	expectError(t, r.do(t, "POST", "/api/v1/jobs/schedule", `{"jobName":"digest","cron":"not a cron"}`), 400,
		CodeScheduleValidation, `Invalid cron expression: "not a cron" has 3 fields; five or six space-separated fields are required`)

	want := `{"name":"digest","cron":"0 3 * * *","data":{"days":30},"timezone":"Asia/Kolkata","lastRunAt":null,` +
		`"createdAt":"2026-12-20T10:00:00.000Z","updatedAt":"2026-12-20T10:00:00.000Z"}`
	expectData(t, r.do(t, "POST", "/api/v1/jobs/schedule", `{"jobName":"digest","cron":"0 3 * * *","data":{"days":30},"options":{"timezone":"Asia/Kolkata"}}`), 201, want)
	expectData(t, r.do(t, "GET", "/api/v1/jobs/schedule", ""), 200, "["+want+"]")
	expectData(t, r.do(t, "DELETE", "/api/v1/jobs/schedule/digest", ""), 200, `{"success":true}`)
	expectError(t, r.do(t, "DELETE", "/api/v1/jobs/schedule/digest", ""), 404, "NOT_FOUND", "Schedule not found: digest")

	// A name with a slash, as the client's encodeURIComponent sends it.
	r.do(t, "POST", "/api/v1/jobs/schedule", `{"jobName":"a/b","cron":"@daily"}`)
	expectData(t, r.do(t, "DELETE", "/api/v1/jobs/schedule/a%2Fb", ""), 200, `{"success":true}`)
}
