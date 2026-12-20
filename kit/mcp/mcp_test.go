package mcp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/kit/api"
	"github.com/ashiknesin/tiny-ai-gateway/kit/auth"
	"github.com/ashiknesin/tiny-ai-gateway/kit/config"
	"github.com/ashiknesin/tiny-ai-gateway/kit/ratelimit"
	"github.com/ashiknesin/tiny-ai-gateway/kit/schema"
	"github.com/ashiknesin/tiny-ai-gateway/kit/sqlitedb"
)

const origin = "https://app.example.com"

// A PKCE pair worked out with openssl:
// printf %s "$verifier" | openssl dgst -sha256 -binary | openssl base64 -A | tr '+/' '-_' | tr -d '='
const (
	verifier  = "groot-test-verifier-0123456789-abcdefghijklmnop"
	challenge = "bnKy1gi_GQGJzl0r1z7U3sZxtm1oieTIb5_YjbXH_w8"
)

type env struct {
	t       *testing.T
	srv     *httptest.Server
	db      *sql.DB
	now     time.Time
	cfg     *config.Config
	svc     *Service
	session string // Ada's session token
	adaID   int64
}

type setup struct {
	configure func(*config.Config)
	options   func(*Options)
}

func newEnv(t *testing.T, st setup) *env {
	t.Helper()
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "mcp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := schema.Migrate(db); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, db: db, now: time.UnixMilli(1_700_000_000_000)}
	cfgEnv := config.Env{Mode: "test", Origin: origin, JWTSecret: strings.Repeat("s", 32)}
	cfg := config.Default(cfgEnv)
	cfg.Auth.PasswordIterations = 1000
	if st.configure != nil {
		st.configure(&cfg)
	}
	e.cfg = &cfg
	clock := func() time.Time { return e.now }
	authSvc := auth.New(db, cfgEnv, &cfg, nil, clock)
	opt := Options{DB: db, Env: cfgEnv, Config: &cfg, Auth: authSvc, Now: clock}
	if st.options != nil {
		st.options(&opt)
	}
	e.svc = New(opt)
	e.svc.AddTool(Whoami)
	e.svc.AddTool(Tool{
		Name:        "add",
		Description: "Add two numbers.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"integer","maximum":100},"b":{"type":"integer"}},"required":["a","b"],"additionalProperties":false}`),
		Handler: func(_ context.Context, _ Caller, args json.RawMessage) (any, error) {
			var in struct{ A, B int }
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, err
			}
			return map[string]int{"sum": in.A + in.B}, nil
		},
	})
	e.svc.AddTool(Tool{
		Name: "find_post",
		Handler: func(context.Context, Caller, json.RawMessage) (any, error) {
			return nil, api.NotFound("Post not found")
		},
	})
	e.svc.AddTool(Tool{
		Name:    "admin_only",
		Visible: func(c Caller) bool { return c.User.IsAdmin },
		Handler: func(context.Context, Caller, json.RawMessage) (any, error) { return "secret", nil },
	})
	rt := api.NewRouter(http.NewServeMux()).Group("/api/v1")
	authSvc.Register(rt)
	e.svc.Register(rt)
	e.srv = httptest.NewServer(rt.Mux())
	t.Cleanup(e.srv.Close)

	u, err := authSvc.CreateUser(context.Background(), auth.CreateUserInput{Email: "ada@example.com", Password: "secret1"}, false)
	if err != nil {
		t.Fatal(err)
	}
	e.adaID = u.ID
	res, err := authSvc.StartSession(context.Background(), httptest.NewRecorder(), u)
	if err != nil {
		t.Fatal(err)
	}
	e.session = res.Token
	return e
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func (r response) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.body, &m); err != nil {
		t.Fatalf("decode %q: %v", r.body, err)
	}
	return m
}

// envelope decodes {success, data | error}.
func (r response) envelope(t *testing.T) (data json.RawMessage, code, message string, details map[string][]string) {
	t.Helper()
	var b struct {
		Data  json.RawMessage `json:"data"`
		Error struct {
			Code    string              `json:"code"`
			Message string              `json:"message"`
			Details map[string][]string `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(r.body, &b); err != nil {
		t.Fatalf("decode %q: %v", r.body, err)
	}
	return b.Data, b.Error.Code, b.Error.Message, b.Error.Details
}

var noRedirects = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (e *env) do(method, path string, body io.Reader, hdr map[string]string) response {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, body)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := noRedirects.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return response{status: res.StatusCode, header: res.Header, body: raw}
}

func (e *env) account(method, path, body string) response {
	hdr := map[string]string{"Authorization": "Bearer " + e.session}
	if body != "" {
		hdr["Content-Type"] = "application/json"
	}
	return e.do(method, "/api/v1/mcp"+path, strings.NewReader(body), hdr)
}

func (e *env) form(path string, values url.Values, hdr map[string]string) response {
	if hdr == nil {
		hdr = map[string]string{}
	}
	hdr["Content-Type"] = "application/x-www-form-urlencoded"
	return e.do("POST", path, strings.NewReader(values.Encode()), hdr)
}

// rpc posts one JSON-RPC message to /mcp with a bearer credential.
func (e *env) rpc(credential, body string) response {
	return e.do("POST", "/mcp", strings.NewReader(body), map[string]string{
		"Authorization": "Bearer " + credential, "Content-Type": "application/json",
		"Accept": "application/json, text/event-stream"})
}

// result decodes a JSON-RPC response's result.
func result(t *testing.T, r response) map[string]any {
	t.Helper()
	if r.status != 200 {
		t.Fatalf("rpc status = %d %s", r.status, r.body)
	}
	m := r.json(t)
	if m["error"] != nil {
		t.Fatalf("rpc error = %v", m["error"])
	}
	return m["result"].(map[string]any)
}

func compact(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// register registers a public client with a loopback redirect.
func (e *env) register(body string) map[string]any {
	e.t.Helper()
	r := e.do("POST", "/oauth/register", strings.NewReader(body), map[string]string{"Content-Type": "application/json"})
	if r.status != 201 {
		e.t.Fatalf("register = %d %s", r.status, r.body)
	}
	return r.json(e.t)
}

// authorize runs /oauth/authorize and returns the Location.
func (e *env) authorize(q url.Values) *url.URL {
	e.t.Helper()
	r := e.do("GET", "/oauth/authorize?"+q.Encode(), nil, nil)
	if r.status != 302 {
		e.t.Fatalf("authorize = %d %s", r.status, r.body)
	}
	u, err := url.Parse(r.header.Get("Location"))
	if err != nil {
		e.t.Fatal(err)
	}
	return u
}

// approve authorizes clientID and approves on the consent page,
// returning the code.
func (e *env) approve(clientID, redirect string) string {
	e.t.Helper()
	loc := e.authorize(url.Values{"client_id": {clientID}, "redirect_uri": {redirect}, "response_type": {"code"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}, "state": {"xyz"}})
	id := loc.Query().Get("request")
	r := e.account("POST", "/authorizations/"+id, `{"approve":true}`)
	data, _, _, _ := r.envelope(e.t)
	var out struct{ RedirectTo string }
	_ = json.Unmarshal(data, &out)
	to, _ := url.Parse(out.RedirectTo)
	return to.Query().Get("code")
}

func TestHashTokenWorkedExample(t *testing.T) {
	if got := HashToken("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("HashToken = %s", got)
	}
	if got := S256Challenge(verifier); got != challenge {
		t.Fatalf("S256Challenge = %s", got)
	}
}

func TestDiscoveryMetadata(t *testing.T) {
	e := newEnv(t, setup{})
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		r := e.do("GET", path, nil, nil)
		want := `{"authorization_servers":["https://app.example.com"],"bearer_methods_supported":["header"],"resource":"https://app.example.com/mcp","resource_name":"Groot","scopes_supported":["mcp"]}`
		if r.status != 200 || compact(t, r.json(t)) != want {
			t.Fatalf("%s = %d %s", path, r.status, r.body)
		}
	}
	r := e.do("GET", "/.well-known/oauth-authorization-server", nil, nil)
	m := r.json(t)
	if m["issuer"] != origin || m["token_endpoint"] != origin+"/oauth/token" ||
		m["registration_endpoint"] != origin+"/oauth/register" || m["client_id_metadata_document_supported"] != true ||
		compact(t, m["code_challenge_methods_supported"]) != `["S256"]` {
		t.Fatalf("as metadata = %s", r.body)
	}
}

func TestOAuthFlowEndToEnd(t *testing.T) {
	e := newEnv(t, setup{})

	// No credential: the RFC 9728 challenge.
	r := e.do("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), map[string]string{"Content-Type": "application/json"})
	if r.status != 401 || r.header.Get("WWW-Authenticate") != `Bearer resource_metadata="https://app.example.com/.well-known/oauth-protected-resource/mcp", scope="mcp"` ||
		compact(t, r.json(t)) != `{"error":"invalid_request","error_description":"Authorization required"}` {
		t.Fatalf("unauthenticated = %d %v %s", r.status, r.header, r.body)
	}

	reg := e.register(`{"client_name":"Claude","redirect_uris":["http://127.0.0.1:3000/callback"],"token_endpoint_auth_method":"none","grant_types":["authorization_code","refresh_token"]}`)
	clientID := reg["client_id"].(string)
	if reg["client_secret"] != nil || reg["client_name"] != "Claude" || reg["client_id_issued_at"] != float64(1_700_000_000) {
		t.Fatalf("registration = %v", reg)
	}

	// A loopback redirect may use any port.
	loc := e.authorize(url.Values{"client_id": {clientID}, "redirect_uri": {"http://127.0.0.1:4567/callback"},
		"response_type": {"code"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "state": {"xyz"}})
	reqID := loc.Query().Get("request")
	if loc.Path != "/connect" || reqID == "" {
		t.Fatalf("authorize location = %s", loc)
	}

	r = e.account("GET", "/authorizations/"+reqID, "")
	data, _, _, _ := r.envelope(t)
	want := `{"id":"` + reqID + `","client":{"id":"` + clientID + `","name":"Claude","uri":null,"logoUri":null,"kind":"registered","host":null},"redirectUri":"http://127.0.0.1:4567/callback","redirectHost":"127.0.0.1:4567","redirectIsLoopback":true,"scopes":[{"name":"mcp","description":"Use this app's MCP tools, resources and prompts as you"}]}`
	if r.status != 200 || string(data) != want {
		t.Fatalf("consent view = %d %s", r.status, data)
	}

	r = e.account("POST", "/authorizations/"+reqID, `{"approve":true}`)
	data, _, _, _ = r.envelope(t)
	var decision struct{ RedirectTo string }
	_ = json.Unmarshal(data, &decision)
	to, _ := url.Parse(decision.RedirectTo)
	code := to.Query().Get("code")
	if to.Host != "127.0.0.1:4567" || to.Query().Get("state") != "xyz" || to.Query().Get("iss") != origin || !strings.HasPrefix(code, "groot_ac_") {
		t.Fatalf("decision = %s", decision.RedirectTo)
	}
	// The request was consumed.
	r = e.account("GET", "/authorizations/"+reqID, "")
	if _, c, _, _ := r.envelope(t); r.status != 404 || c != "AUTHORIZATION_REQUEST_NOT_FOUND" {
		t.Fatalf("answered request = %d %s", r.status, r.body)
	}

	exchange := url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code},
		"code_verifier": {verifier}, "redirect_uri": {"http://127.0.0.1:4567/callback"}, "resource": {origin + "/mcp"}}
	r = e.form("/oauth/token", exchange, nil)
	if r.status != 200 || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("token = %d %s", r.status, r.body)
	}
	var tok TokenResponse
	_ = json.Unmarshal(r.body, &tok)
	if tok.TokenType != "Bearer" || tok.ExpiresIn != 3600 || tok.Scope != "mcp" ||
		!strings.HasPrefix(tok.AccessToken, "groot_at_") || !strings.HasPrefix(tok.RefreshToken, "groot_rt_") {
		t.Fatalf("tokens = %+v", tok)
	}
	// A code works once.
	r = e.form("/oauth/token", exchange, nil)
	if r.status != 400 || compact(t, r.json(t)) != `{"error":"invalid_grant","error_description":"The authorization code is invalid or expired"}` {
		t.Fatalf("code reuse = %d %s", r.status, r.body)
	}

	// Only hashes are stored.
	var accessHash string
	_ = e.db.QueryRow(`SELECT access_token_hash FROM oauth_grants`).Scan(&accessHash)
	if len(accessHash) != 64 || strings.Contains(accessHash, "groot_") {
		t.Fatalf("stored access token = %q", accessHash)
	}

	// The tools, as the signed-in user.
	list := result(t, e.rpc(tok.AccessToken, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	var names []string
	for _, tl := range list["tools"].([]any) {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "whoami,add,find_post" {
		t.Fatalf("tools = %v", names)
	}
	call := result(t, e.rpc(tok.AccessToken, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`))
	if compact(t, call) != `{"content":[{"text":"{\"email\":\"ada@example.com\",\"via\":\"oauth\"}","type":"text"}],"structuredContent":{"email":"ada@example.com","via":"oauth"}}` {
		t.Fatalf("whoami = %s", compact(t, call))
	}

	r = e.account("GET", "/connections", "")
	data, _, _, _ = r.envelope(t)
	wantConn := `[{"id":1,"clientId":"` + clientID + `","clientName":"Claude","scopes":["mcp"],"lastUsedAt":"2023-11-14T22:13:20.000Z","createdAt":"2023-11-14T22:13:20.000Z"}]`
	if string(data) != wantConn {
		t.Fatalf("connections = %s", data)
	}

	// Refresh rotates both tokens; the old refresh token then fails.
	e.now = e.now.Add(10 * time.Minute)
	refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {tok.RefreshToken}}
	r = e.form("/oauth/token", refresh, nil)
	var next TokenResponse
	_ = json.Unmarshal(r.body, &next)
	if r.status != 200 || next.AccessToken == tok.AccessToken || next.RefreshToken == tok.RefreshToken {
		t.Fatalf("refresh = %d %s", r.status, r.body)
	}
	r = e.form("/oauth/token", refresh, nil)
	if r.status != 400 || compact(t, r.json(t)) != `{"error":"invalid_grant","error_description":"The refresh token is invalid or expired"}` {
		t.Fatalf("refresh reuse = %d %s", r.status, r.body)
	}
	r = e.rpc(tok.AccessToken, `{"jsonrpc":"2.0","id":3,"method":"ping"}`)
	if r.status != 401 || r.header.Get("WWW-Authenticate") != `Bearer resource_metadata="https://app.example.com/.well-known/oauth-protected-resource/mcp", scope="mcp", error="invalid_token", error_description="The access token is invalid or expired"` {
		t.Fatalf("old access token = %d %v", r.status, r.header)
	}
	if got := compact(t, result(t, e.rpc(next.AccessToken, `{"jsonrpc":"2.0","id":4,"method":"ping"}`))); got != `{}` {
		t.Fatalf("ping = %s", got)
	}

	// The access token expires after its hour.
	e.now = e.now.Add(time.Hour)
	if r = e.rpc(next.AccessToken, `{"jsonrpc":"2.0","id":5,"method":"ping"}`); r.status != 401 {
		t.Fatalf("expired access = %d", r.status)
	}
	r = e.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {next.RefreshToken}}, nil)
	var third TokenResponse
	_ = json.Unmarshal(r.body, &third)
	if r.status != 200 {
		t.Fatalf("second refresh = %d %s", r.status, r.body)
	}

	// Revocation ends the grant: both tokens stop.
	r = e.form("/oauth/revoke", url.Values{"client_id": {clientID}, "token": {third.RefreshToken}}, nil)
	if r.status != 200 || len(r.body) != 0 {
		t.Fatalf("revoke = %d %s", r.status, r.body)
	}
	r = e.rpc(third.AccessToken, `{"jsonrpc":"2.0","id":6,"method":"tools/list"}`)
	if r.status != 401 || compact(t, r.json(t)) != `{"error":"invalid_token","error_description":"The access token is invalid or expired"}` {
		t.Fatalf("after revoke = %d %s", r.status, r.body)
	}
	if r = e.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {third.RefreshToken}}, nil); r.status != 400 {
		t.Fatalf("refresh after revoke = %d", r.status)
	}
	// An unknown token is not an error.
	if r = e.form("/oauth/revoke", url.Values{"client_id": {clientID}, "token": {"nope"}}, nil); r.status != 200 {
		t.Fatalf("revoke unknown = %d", r.status)
	}
}

func TestConfidentialClientAndTokenErrors(t *testing.T) {
	e := newEnv(t, setup{})
	reg := e.register(`{"client_name":"Web app","redirect_uris":["https://client.example.com/cb"]}`)
	clientID, secret := reg["client_id"].(string), reg["client_secret"].(string)
	if reg["token_endpoint_auth_method"] != "client_secret_basic" || !strings.HasPrefix(secret, "groot_cs_") {
		t.Fatalf("registration = %v", reg)
	}
	var stored string
	_ = e.db.QueryRow(`SELECT secret_hash FROM oauth_clients WHERE id = ?`, clientID).Scan(&stored)
	if stored == secret || len(stored) != 64 {
		t.Fatalf("stored secret = %q", stored)
	}

	code := e.approve(clientID, "https://client.example.com/cb")
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier}}

	// No secret, then a wrong one: 401 invalid_client with a Basic challenge.
	r := e.form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code}, "code_verifier": {verifier}}, nil)
	if r.status != 401 || r.header.Get("WWW-Authenticate") != `Basic realm="oauth"` ||
		compact(t, r.json(t)) != `{"error":"invalid_client","error_description":"Client authentication failed"}` {
		t.Fatalf("no secret = %d %s", r.status, r.body)
	}
	basic := func(id, s string) map[string]string {
		req, _ := http.NewRequest("GET", "/", nil)
		req.SetBasicAuth(id, s)
		return map[string]string{"Authorization": req.Header.Get("Authorization")}
	}
	if r = e.form("/oauth/token", form, basic(clientID, "wrong")); r.status != 401 {
		t.Fatalf("wrong secret = %d %s", r.status, r.body)
	}
	// A wrong verifier fails (and spends the code).
	bad := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {"not-the-verifier-not-the-verifier-0123456"}}
	r = e.form("/oauth/token", bad, basic(clientID, secret))
	if r.status != 400 || compact(t, r.json(t)) != `{"error":"invalid_grant","error_description":"code_verifier does not match the code_challenge"}` {
		t.Fatalf("wrong verifier = %d %s", r.status, r.body)
	}

	code = e.approve(clientID, "https://client.example.com/cb")
	form.Set("code", code)
	form.Set("redirect_uri", "https://client.example.com/other")
	r = e.form("/oauth/token", form, basic(clientID, secret))
	if r.status != 400 || r.json(t)["error_description"] != "redirect_uri does not match the authorization request" {
		t.Fatalf("redirect mismatch = %d %s", r.status, r.body)
	}

	code = e.approve(clientID, "https://client.example.com/cb")
	form.Set("code", code)
	form.Del("redirect_uri")
	if r = e.form("/oauth/token", form, basic(clientID, secret)); r.status != 200 {
		t.Fatalf("basic exchange = %d %s", r.status, r.body)
	}

	r = e.form("/oauth/token", url.Values{"grant_type": {"password"}}, nil)
	if r.status != 400 || compact(t, r.json(t)) != `{"error":"unsupported_grant_type","error_description":"grant_type password is not supported"}` {
		t.Fatalf("password grant = %d %s", r.status, r.body)
	}
}

func TestAuthorizeErrors(t *testing.T) {
	e := newEnv(t, setup{})
	clientID := e.register(`{"redirect_uris":["https://client.example.com/cb"],"token_endpoint_auth_method":"none"}`)["client_id"].(string)

	// Untrusted client or redirect: the consent page shows the error.
	loc := e.authorize(url.Values{"client_id": {"nobody"}})
	if loc.String() != "/connect?error=invalid_client&error_description=Unknown+client_id" {
		t.Fatalf("unknown client = %s", loc)
	}
	loc = e.authorize(url.Values{"client_id": {clientID}, "redirect_uri": {"https://evil.example.com/cb"}})
	if loc.Path != "/connect" || loc.Query().Get("error_description") != "redirect_uri is not registered for this client" {
		t.Fatalf("unregistered redirect = %s", loc)
	}
	// Other errors go back to the client, with state and iss.
	loc = e.authorize(url.Values{"client_id": {clientID}, "response_type": {"code"}, "state": {"s1"}})
	if loc.String() != "https://client.example.com/cb?error=invalid_request&error_description=code_challenge+is+required+%28PKCE%29&iss=https%3A%2F%2Fapp.example.com&state=s1" {
		t.Fatalf("no PKCE = %s", loc)
	}
	loc = e.authorize(url.Values{"client_id": {clientID}, "response_type": {"code"}, "code_challenge": {challenge}})
	if loc.Query().Get("error_description") != "code_challenge_method must be S256" {
		t.Fatalf("plain PKCE = %s", loc)
	}
	loc = e.authorize(url.Values{"client_id": {clientID}, "response_type": {"code"}, "code_challenge": {challenge},
		"code_challenge_method": {"S256"}, "resource": {"https://other.example.com/mcp"}})
	if loc.Query().Get("error") != "invalid_target" {
		t.Fatalf("other resource = %s", loc)
	}

	// Deny.
	loc = e.authorize(url.Values{"client_id": {clientID}, "response_type": {"code"}, "code_challenge": {challenge},
		"code_challenge_method": {"S256"}, "state": {"s2"}})
	r := e.account("POST", "/authorizations/"+loc.Query().Get("request"), `{"approve":false}`)
	data, _, _, _ := r.envelope(t)
	if string(data) != `{"redirectTo":"https://client.example.com/cb?error=access_denied\u0026error_description=The+user+denied+the+request\u0026iss=https%3A%2F%2Fapp.example.com\u0026state=s2"}` {
		t.Fatalf("deny = %s", data)
	}
	r = e.account("POST", "/authorizations/x", `{}`)
	if _, c, m, d := r.envelope(t); r.status != 400 || c != "VALIDATION_ERROR" || m != "Validation failed" ||
		d["approve"][0] != "Invalid input: expected boolean, received undefined" {
		t.Fatalf("no approve = %d %s", r.status, r.body)
	}

	// Registration problems.
	r = e.do("POST", "/oauth/register", strings.NewReader(`{"redirect_uris":["http://example.com/cb"]}`), map[string]string{"Content-Type": "application/json"})
	if r.status != 400 || compact(t, r.json(t)) != `{"error":"invalid_redirect_uri","error_description":"http://example.com/cb must use HTTPS (plain HTTP is allowed only for localhost)"}` {
		t.Fatalf("http redirect = %d %s", r.status, r.body)
	}
	r = e.do("POST", "/oauth/register", strings.NewReader(`{"redirect_uris":[]}`), map[string]string{"Content-Type": "application/json"})
	if r.status != 400 || r.json(t)["error_description"] != "redirect_uris: redirect_uris is required" {
		t.Fatalf("no redirects = %d %s", r.status, r.body)
	}
}

func TestClientIDMetadataDocument(t *testing.T) {
	const clientID = "https://client.example.com/oauth/metadata.json"
	doc := `{"client_id":"` + clientID + `","client_name":"Inspector","redirect_uris":["http://localhost:6274/oauth/callback"],"client_uri":"https://client.example.com"}`
	fetched := 0
	transport := roundTrip(func(r *http.Request) (*http.Response, error) {
		fetched++
		if r.URL.String() != clientID {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(doc)), Request: r}, nil
	})
	e := newEnv(t, setup{options: func(o *Options) { o.HTTPClient = &http.Client{Transport: transport} }})

	loc := e.authorize(url.Values{"client_id": {clientID}, "response_type": {"code"}, "code_challenge": {challenge},
		"code_challenge_method": {"S256"}})
	r := e.account("GET", "/authorizations/"+loc.Query().Get("request"), "")
	data, _, _, _ := r.envelope(t)
	var view AuthorizationRequestView
	_ = json.Unmarshal(data, &view)
	if fetched != 1 || view.Client.Kind != "metadata-document" || view.Client.Name != "Inspector" ||
		*view.Client.Host != "client.example.com" || *view.Client.URI != "https://client.example.com/" ||
		view.RedirectURI != "http://localhost:6274/oauth/callback" || !view.RedirectIsLoopback {
		t.Fatalf("view = %s", data)
	}
	code := e.approve(clientID, "http://localhost:6274/oauth/callback")
	r = e.form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code}, "code_verifier": {verifier}}, nil)
	if r.status != 200 {
		t.Fatalf("token = %d %s", r.status, r.body)
	}

	// Internal hosts are never fetched.
	loc = e.authorize(url.Values{"client_id": {"https://127.0.0.1/meta.json"}})
	if loc.Query().Get("error_description") != "The client metadata document is on an internal host" {
		t.Fatalf("internal = %s", loc)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDynamicRegistrationDisabled(t *testing.T) {
	e := newEnv(t, setup{configure: func(c *config.Config) { c.MCP.DynamicClientRegistration = false }})
	r := e.do("POST", "/oauth/register", strings.NewReader(`{"redirect_uris":["https://a.example.com/cb"]}`), map[string]string{"Content-Type": "application/json"})
	if r.status != 400 || compact(t, r.json(t)) != `{"error":"invalid_request","error_description":"Dynamic client registration is disabled"}` {
		t.Fatalf("register = %d %s", r.status, r.body)
	}
	if _, ok := e.do("GET", "/.well-known/oauth-authorization-server", nil, nil).json(t)["registration_endpoint"]; ok {
		t.Fatal("metadata still names registration_endpoint")
	}
}

func TestOAuthRateLimit(t *testing.T) {
	e := &env{}
	e = newEnv(t, setup{
		configure: func(c *config.Config) { c.RateLimits.OAuth = config.RateLimitWindow{Window: time.Minute, Max: 2} },
		options: func(o *Options) {
			o.Limits = ratelimit.NewSet(o.Config, nil, ratelimit.NewMemory(nil))
		},
	})
	for i := 0; i < 2; i++ {
		if r := e.form("/oauth/token", url.Values{}, nil); r.status != 400 {
			t.Fatalf("hit %d = %d", i, r.status)
		}
	}
	r := e.form("/oauth/token", url.Values{}, nil)
	if _, c, _, _ := r.envelope(t); r.status != 429 || c != "RATE_LIMIT_EXCEEDED" {
		t.Fatalf("over limit = %d %s", r.status, r.body)
	}
	// Discovery and the endpoint are not limited.
	if r = e.do("GET", "/.well-known/oauth-authorization-server", nil, nil); r.status != 200 {
		t.Fatalf("metadata = %d", r.status)
	}
}

func TestAPIKeys(t *testing.T) {
	e := newEnv(t, setup{})

	r := e.account("POST", "/keys", `{"name":"  "}`)
	if _, c, m, d := r.envelope(t); r.status != 400 || c != "VALIDATION_ERROR" || m != "Validation failed" || d["name"][0] != "Name is required" {
		t.Fatalf("blank name = %d %s", r.status, r.body)
	}
	r = e.account("POST", "/keys", `{"name":"CI","expiresInDays":0}`)
	if _, _, _, d := r.envelope(t); r.status != 400 || d["expiresInDays"][0] != "Too small: expected number to be >0" {
		t.Fatalf("zero days = %d %s", r.status, r.body)
	}

	r = e.account("POST", "/keys", `{"name":" Cursor ","expiresInDays":1}`)
	data, _, _, _ := r.envelope(t)
	var created CreatedAPIKey
	_ = json.Unmarshal(data, &created)
	if r.status != 201 || !strings.HasPrefix(created.Secret, "groot_sk_") || len(created.Secret) != len("groot_sk_")+43 ||
		created.APIKey.Name != "Cursor" || created.APIKey.Prefix != created.Secret[:13] ||
		*created.APIKey.ExpiresAt != "2023-11-15T22:13:20.000Z" || created.APIKey.CreatedAt != "2023-11-14T22:13:20.000Z" ||
		created.APIKey.LastUsedAt != nil {
		t.Fatalf("create = %d %s", r.status, data)
	}
	var hash string
	_ = e.db.QueryRow(`SELECT key_hash FROM api_keys`).Scan(&hash)
	if len(hash) != 64 || hash == created.Secret {
		t.Fatalf("stored key = %q", hash)
	}

	call := result(t, e.rpc(created.Secret, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami"}}`))
	if compact(t, call["structuredContent"]) != `{"email":"ada@example.com","via":"api_key"}` {
		t.Fatalf("whoami = %v", call)
	}

	r = e.account("GET", "/keys", "")
	data, _, _, _ = r.envelope(t)
	want := `[{"id":1,"name":"Cursor","prefix":"` + created.Secret[:13] + `","lastUsedAt":"2023-11-14T22:13:20.000Z","expiresAt":"2023-11-15T22:13:20.000Z","createdAt":"2023-11-14T22:13:20.000Z"}]`
	if string(data) != want {
		t.Fatalf("list = %s", data)
	}

	// The key stops after a day.
	e.now = e.now.Add(25 * time.Hour)
	r = e.rpc(created.Secret, `{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if r.status != 401 || r.json(t)["error_description"] != "The API key is invalid, deleted or expired" {
		t.Fatalf("expired key = %d %s", r.status, r.body)
	}

	r = e.account("POST", "/keys", `{"name":"forever"}`)
	data, _, _, _ = r.envelope(t)
	_ = json.Unmarshal(data, &created)
	if created.APIKey.ExpiresAt != nil {
		t.Fatalf("no expiry = %s", data)
	}
	if r = e.account("DELETE", "/keys/2", ""); r.status != 204 {
		t.Fatalf("delete = %d %s", r.status, r.body)
	}
	r = e.account("DELETE", "/keys/2", "")
	if _, c, m, _ := r.envelope(t); r.status != 404 || c != "NOT_FOUND" || m != "API key not found" {
		t.Fatalf("delete again = %d %s", r.status, r.body)
	}
	r = e.account("DELETE", "/keys/abc", "")
	if _, c, m, _ := r.envelope(t); r.status != 400 || c != "BAD_REQUEST" || m != "Invalid id format" {
		t.Fatalf("bad id = %d %s", r.status, r.body)
	}
	if r = e.rpc(created.Secret, `{"jsonrpc":"2.0","id":3,"method":"ping"}`); r.status != 401 {
		t.Fatalf("deleted key = %d", r.status)
	}
}

func TestAccountRoutesNeedSession(t *testing.T) {
	e := newEnv(t, setup{})
	r := e.do("GET", "/api/v1/mcp/keys", nil, nil)
	if _, c, _, _ := r.envelope(t); r.status != 401 || c != "SESSION_INVALID" {
		t.Fatalf("no session = %d %s", r.status, r.body)
	}
	r = e.account("GET", "/server", "")
	if data, _, _, _ := r.envelope(t); string(data) != `{"url":"https://app.example.com/mcp","issuer":"https://app.example.com"}` {
		t.Fatalf("server = %s", data)
	}
}

func TestDisconnectStopsTokens(t *testing.T) {
	e := newEnv(t, setup{})
	clientID := e.register(`{"redirect_uris":["https://client.example.com/cb"],"token_endpoint_auth_method":"none"}`)["client_id"].(string)
	code := e.approve(clientID, "https://client.example.com/cb")
	r := e.form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code}, "code_verifier": {verifier}}, nil)
	var tok TokenResponse
	_ = json.Unmarshal(r.body, &tok)

	if r = e.account("DELETE", "/connections/1", ""); r.status != 204 {
		t.Fatalf("disconnect = %d %s", r.status, r.body)
	}
	if r = e.rpc(tok.AccessToken, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); r.status != 401 {
		t.Fatalf("access after disconnect = %d", r.status)
	}
	r = e.account("DELETE", "/connections/1", "")
	if _, _, m, _ := r.envelope(t); r.status != 404 || m != "Connection not found" {
		t.Fatalf("disconnect again = %d %s", r.status, r.body)
	}

	// Deleting the account deletes its grants and keys.
	e.account("POST", "/keys", `{"name":"k"}`)
	code = e.approve(clientID, "https://client.example.com/cb")
	e.form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code}, "code_verifier": {verifier}}, nil)
	if _, err := e.db.Exec(`DELETE FROM users WHERE id = ?`, e.adaID); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = e.db.QueryRow(`SELECT (SELECT COUNT(*) FROM api_keys) + (SELECT COUNT(*) FROM oauth_grants)`).Scan(&n)
	if n != 0 {
		t.Fatalf("rows left = %d", n)
	}
}

func TestJSONRPC(t *testing.T) {
	e := newEnv(t, setup{})
	key := e.svc.mustKey(t, e.adaID)

	init := result(t, e.rpc(key, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
	if compact(t, init) != `{"capabilities":{"tools":{"listChanged":false}},"protocolVersion":"2025-06-18","serverInfo":{"name":"groot","version":"1.0.0"}}` {
		t.Fatalf("initialize = %s", compact(t, init))
	}
	init = result(t, e.rpc(key, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`))
	if init["protocolVersion"] != "2025-11-25" {
		t.Fatalf("negotiated = %v", init["protocolVersion"])
	}
	disc := result(t, e.rpc(key, `{"jsonrpc":"2.0","id":2,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`))
	if compact(t, disc) != `{"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"groot","version":"1.0.0"}},"capabilities":{"tools":{"listChanged":false}},"supportedVersions":["2026-07-28","2025-11-25","2025-06-18","2025-03-26","2024-11-05"]}` {
		t.Fatalf("discover = %s", compact(t, disc))
	}

	if r := e.rpc(key, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); r.status != 202 || len(r.body) != 0 {
		t.Fatalf("notification = %d %s", r.status, r.body)
	}
	r := e.rpc(key, `{"jsonrpc":"2.0","id":3,"method":"resources/list"}`)
	if compact(t, r.json(t)) != `{"error":{"code":-32601,"message":"Method not found: resources/list"},"id":3,"jsonrpc":"2.0"}` {
		t.Fatalf("unknown method = %s", r.body)
	}
	if r = e.rpc(key, `{nope`); r.status != 400 || r.json(t)["error"].(map[string]any)["code"] != float64(-32700) {
		t.Fatalf("parse error = %d %s", r.status, r.body)
	}

	call := result(t, e.rpc(key, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"add","arguments":{"a":2,"b":40}}}`))
	if compact(t, call) != `{"content":[{"text":"{\"sum\":42}","type":"text"}],"structuredContent":{"sum":42}}` {
		t.Fatalf("add = %s", compact(t, call))
	}
	call = result(t, e.rpc(key, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"add","arguments":{"a":101,"b":"x","c":1}}}`))
	if compact(t, call) != `{"content":[{"text":"Input validation error: Invalid arguments for tool add: a: must be \u003c= 100; b: expected integer, received string; c: is not allowed","type":"text"}],"isError":true}` {
		t.Fatalf("invalid args = %s", compact(t, call))
	}
	call = result(t, e.rpc(key, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"find_post","arguments":{}}}`))
	if compact(t, call) != `{"content":[{"text":"Post not found","type":"text"}],"isError":true}` {
		t.Fatalf("tool error = %s", compact(t, call))
	}
	// A hidden tool is neither listed nor callable.
	r = e.rpc(key, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"admin_only"}}`)
	if compact(t, r.json(t)["error"]) != `{"code":-32602,"message":"Tool admin_only not found"}` {
		t.Fatalf("hidden tool = %s", r.body)
	}

	// Batches answer each request.
	r = e.rpc(key, `[{"jsonrpc":"2.0","id":8,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/cancelled"}]`)
	if r.status != 200 || string(bytes.TrimSpace(r.body)) != `[{"jsonrpc":"2.0","id":8,"result":{}}]` {
		t.Fatalf("batch = %d %s", r.status, r.body)
	}

	r = e.do("GET", "/mcp", nil, map[string]string{"Authorization": "Bearer " + key})
	if r.status != 405 || r.header.Get("Allow") != "POST, OPTIONS" {
		t.Fatalf("GET = %d", r.status)
	}
	r = e.do("POST", "/mcp", strings.NewReader(`{}`), map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/json", "Origin": "https://evil.example.com"})
	if r.status != 403 || compact(t, r.json(t)) != `{"error":"forbidden","error_description":"Origin not allowed"}` {
		t.Fatalf("bad origin = %d %s", r.status, r.body)
	}
	r = e.do("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`), map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/json", "Origin": origin})
	if r.status != 200 || r.header.Get("Access-Control-Expose-Headers") != "WWW-Authenticate, MCP-Protocol-Version" {
		t.Fatalf("own origin = %d %v", r.status, r.header)
	}
	r = e.do("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`), map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/json", "MCP-Protocol-Version": "1999-01-01"})
	if r.status != 400 {
		t.Fatalf("bad version header = %d", r.status)
	}
}

func TestRejectLegacyClients(t *testing.T) {
	e := newEnv(t, setup{options: func(o *Options) { o.RejectLegacyClients = true }})
	key := e.svc.mustKey(t, e.adaID)
	r := e.rpc(key, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if r.json(t)["error"].(map[string]any)["code"] != float64(-32602) {
		t.Fatalf("initialize = %s", r.body)
	}
	disc := result(t, e.rpc(key, `{"jsonrpc":"2.0","id":2,"method":"server/discover"}`))
	if compact(t, disc["supportedVersions"]) != `["2026-07-28"]` {
		t.Fatalf("discover = %v", disc)
	}
}

// mustKey makes an API key for userID.
func (s *Service) mustKey(t *testing.T, userID int64) string {
	t.Helper()
	k, err := s.CreateAPIKey(context.Background(), userID, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	return k.Secret
}
