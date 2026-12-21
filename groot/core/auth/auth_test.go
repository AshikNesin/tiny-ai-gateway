package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/schema"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/sqlitedb"
)

type env struct {
	srv *httptest.Server
	now time.Time
}

func newServer(t *testing.T) *env {
	t.Helper()
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := schema.Migrate(db); err != nil {
		t.Fatal(err)
	}
	e := &env{now: time.Unix(1_700_000_000, 0)}
	cfg := config.Default(config.Env{Mode: "test"})
	cfg.Auth.PasswordIterations = 1000
	svc := New(db, config.Env{Mode: "test", JWTSecret: strings.Repeat("s", 32), AdminAuthKey: "admin-key"}, &cfg, nil, func() time.Time { return e.now })
	rt := api.NewRouter(http.NewServeMux()).Group("/api/v1")
	svc.Register(rt)
	e.srv = httptest.NewServer(rt.Mux())
	t.Cleanup(e.srv.Close)
	return e
}

type reply struct {
	status  int
	cookies []*http.Cookie
	body    struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
		Error   struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
}

func (e *env) do(t *testing.T, method, path, body string, hdr map[string]string) reply {
	t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var r reply
	r.status = res.StatusCode
	r.cookies = res.Cookies()
	if err := json.NewDecoder(res.Body).Decode(&r.body); err != nil {
		t.Fatalf("%s %s: decode: %v", method, path, err)
	}
	return r
}

func signIn(t *testing.T, r reply) SignInResponse {
	t.Helper()
	var s SignInResponse
	if err := json.Unmarshal(r.body.Data, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

func TestSetupThenLoginThenLogout(t *testing.T) {
	e := newServer(t)

	if r := e.do(t, "GET", "/api/v1/auth/setup", "", nil); string(r.body.Data) != `{"needsSetup":true}` {
		t.Fatalf("setup before = %s", r.body.Data)
	}
	r := e.do(t, "POST", "/api/v1/auth/setup", `{"email":"Ada@Example.com","password":"secret1","name":"Ada"}`, nil)
	if r.status != 201 {
		t.Fatalf("setup status = %d %+v", r.status, r.body.Error)
	}
	first := signIn(t, r)
	if first.User.Email != "ada@example.com" || !first.User.IsAdmin || *first.User.Name != "Ada" {
		t.Fatalf("setup user = %+v", first.User)
	}
	if len(r.cookies) != 1 || r.cookies[0].Name != "token" || !r.cookies[0].HttpOnly || r.cookies[0].Value != first.Token {
		t.Fatalf("setup cookie = %+v", r.cookies)
	}

	r = e.do(t, "POST", "/api/v1/auth/setup", `{"email":"eve@example.com","password":"secret1"}`, nil)
	if r.status != 403 || r.body.Error.Message != "Setup is already complete. Sign in instead." {
		t.Fatalf("second setup = %d %+v", r.status, r.body.Error)
	}

	r = e.do(t, "POST", "/api/v1/auth/login", `{"email":"ada@example.com","password":"wrong"}`, nil)
	if r.status != 401 || r.body.Error.Message != "Invalid email or password" {
		t.Fatalf("bad login = %d %+v", r.status, r.body.Error)
	}
	r = e.do(t, "POST", "/api/v1/auth/login", `{"email":"nobody@example.com","password":"secret1"}`, nil)
	if r.status != 401 || r.body.Error.Message != "Invalid email or password" {
		t.Fatalf("unknown login = %d %+v", r.status, r.body.Error)
	}
	r = e.do(t, "POST", "/api/v1/auth/login", `{"email":"ada@example.com","password":"secret1"}`, nil)
	if r.status != 200 {
		t.Fatalf("login = %d %+v", r.status, r.body.Error)
	}
	tok := signIn(t, r).Token

	r = e.do(t, "GET", "/api/v1/auth/me", "", bearer(tok))
	if r.status != 200 || !strings.Contains(string(r.body.Data), `"email":"ada@example.com"`) {
		t.Fatalf("me = %d %s", r.status, r.body.Data)
	}
	r = e.do(t, "GET", "/api/v1/auth/me", "", map[string]string{"Cookie": "token=" + tok})
	if r.status != 200 {
		t.Fatalf("me by cookie = %d", r.status)
	}

	r = e.do(t, "POST", "/api/v1/auth/logout", "", bearer(tok))
	if r.status != 200 || string(r.body.Data) != `{"status":"logged out"}` {
		t.Fatalf("logout = %d %s", r.status, r.body.Data)
	}
	// Logout ends every session: the earlier setup token too.
	for _, old := range []string{tok, first.Token} {
		r = e.do(t, "GET", "/api/v1/auth/me", "", bearer(old))
		if r.status != 401 || r.body.Error.Code != "SESSION_INVALID" || r.body.Error.Message != "Session ended: sign in again" {
			t.Fatalf("me after logout = %d %+v", r.status, r.body.Error)
		}
	}
}

func TestSessionGuardMessages(t *testing.T) {
	e := newServer(t)
	r := e.do(t, "POST", "/api/v1/auth/setup", `{"email":"ada@example.com","password":"secret1"}`, nil)
	tok := signIn(t, r).Token

	cases := []struct {
		name string
		hdr  map[string]string
		msg  string
	}{
		{"none", nil, "No token provided"},
		{"garbage", bearer("abc.def.ghi"), "Invalid or expired token"},
		{"tampered", bearer(tok[:len(tok)-2] + "xx"), "Invalid or expired token"},
	}
	for _, c := range cases {
		r := e.do(t, "GET", "/api/v1/auth/me", "", c.hdr)
		if r.status != 401 || r.body.Error.Code != "SESSION_INVALID" || r.body.Error.Message != c.msg {
			t.Errorf("%s: %d %+v", c.name, r.status, r.body.Error)
		}
	}

	e.now = e.now.Add(31 * 24 * time.Hour)
	r = e.do(t, "GET", "/api/v1/auth/me", "", bearer(tok))
	if r.status != 401 || r.body.Error.Message != "Invalid or expired token" {
		t.Fatalf("expired = %d %+v", r.status, r.body.Error)
	}
}

func TestAdminKeyUsers(t *testing.T) {
	e := newServer(t)
	body := `{"email":"bob@example.com","password":"secret1"}`

	if r := e.do(t, "POST", "/api/v1/auth/users", body, nil); r.status != 401 || r.body.Error.Message != "Admin authentication required" {
		t.Fatalf("no key = %d %+v", r.status, r.body.Error)
	}
	if r := e.do(t, "POST", "/api/v1/auth/users", body, map[string]string{"X-Admin-Auth-Key": "nope"}); r.status != 403 || r.body.Error.Message != "Invalid admin auth key" {
		t.Fatalf("bad key = %d %+v", r.status, r.body.Error)
	}
	key := map[string]string{"X-Admin-Auth-Key": "admin-key"}
	r := e.do(t, "POST", "/api/v1/auth/users", body, key)
	if r.status != 201 || !strings.Contains(string(r.body.Data), `"isAdmin":false`) {
		t.Fatalf("create = %d %s", r.status, r.body.Data)
	}
	r = e.do(t, "POST", "/api/v1/auth/users", body, key)
	if r.status != 409 || r.body.Error.Message != "User with this email already exists" {
		t.Fatalf("dupe = %d %+v", r.status, r.body.Error)
	}
	r = e.do(t, "POST", "/api/v1/auth/users", `{"email":"not-an-email","password":"secret1"}`, key)
	if r.status != 400 || r.body.Error.Code != "VALIDATION_ERROR" || r.body.Error.Message != "Validation failed" {
		t.Fatalf("bad email = %d %+v", r.status, r.body.Error)
	}
	r = e.do(t, "POST", "/api/v1/auth/users", `{"email":"c@example.com","password":"12345"}`, key)
	if r.status != 400 || r.body.Error.Message != "Validation failed" {
		t.Fatalf("short password = %d %+v", r.status, r.body.Error)
	}
	r = e.do(t, "GET", "/api/v1/auth/users", "", key)
	var users []User
	if err := json.Unmarshal(r.body.Data, &users); err != nil || len(users) != 1 || users[0].Email != "bob@example.com" {
		t.Fatalf("list = %s", r.body.Data)
	}
	// An account made by the admin key does not close setup's door to
	// nobody: setup is only for an empty database.
	if r := e.do(t, "GET", "/api/v1/auth/setup", "", nil); string(r.body.Data) != `{"needsSetup":false}` {
		t.Fatalf("setup after = %s", r.body.Data)
	}
}

func TestPasswordHashFormat(t *testing.T) {
	h, err := HashPassword("pw", 1000)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(h, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" || parts[1] != "1000" || len(parts[2]) != 22 || len(parts[3]) != 43 {
		t.Fatalf("hash = %q", h)
	}
	if !VerifyPassword("pw", h) || VerifyPassword("pw2", h) || VerifyPassword("pw", "bcrypt$x") {
		t.Fatal("verify")
	}
}

// A hash in groot's format made by Node's crypto.pbkdf2Sync (salt 16
// bytes of 7, 1000 rounds): accounts move between groot and groot-go apps.
func TestVerifiesNodeHash(t *testing.T) {
	const h = "pbkdf2-sha256$1000$BwcHBwcHBwcHBwcHBwcHBw$dIlzPY4qZEtgqhDKVZVVpnf_fEAPmDybdJPV0UwbEdc"
	if !VerifyPassword("password123", h) || VerifyPassword("password124", h) {
		t.Fatal("node hash")
	}
}
