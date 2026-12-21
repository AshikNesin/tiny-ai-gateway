package passkey

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/auth"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/schema"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/sqlitedb"
)

type env struct {
	srv  *httptest.Server
	db   *sql.DB
	auth *auth.Service
	now  time.Time
}

func newServer(t *testing.T) *env {
	t.Helper()
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "passkey.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := schema.Migrate(db); err != nil {
		t.Fatal(err)
	}
	e := &env{db: db, now: time.Unix(1_700_000_000, 0)}
	clock := func() time.Time { return e.now }
	cfgEnv := config.Env{Mode: "test", JWTSecret: strings.Repeat("s", 32), Origin: "http://localhost:3000", RPID: "localhost", RPName: "Groot"}
	cfg := config.Default(cfgEnv)
	cfg.Auth.PasswordIterations = 1000
	e.auth = auth.New(db, cfgEnv, &cfg, nil, clock)
	svc := New(db, e.auth, OptionsFrom(&cfg), nil, clock)
	rt := api.NewRouter(http.NewServeMux()).Group("/api/v1")
	e.auth.Register(rt)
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
			Code    string              `json:"code"`
			Message string              `json:"message"`
			Details map[string][]string `json:"details"`
		} `json:"error"`
	}
}

func (e *env) do(t *testing.T, method, path string, body any, token string) reply {
	t.Helper()
	var raw string
	switch b := body.(type) {
	case nil:
	case string:
		raw = b
	default:
		j, _ := json.Marshal(b)
		raw = string(j)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(raw))
	if raw != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var r reply
	r.status = res.StatusCode
	r.cookies = res.Cookies()
	if res.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(res.Body).Decode(&r.body); err != nil {
			t.Fatalf("%s %s: decode: %v", method, path, err)
		}
	}
	return r
}

func data[T any](t *testing.T, r reply) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(r.body.Data, &v); err != nil {
		t.Fatalf("decode data %s: %v", r.body.Data, err)
	}
	return v
}

// user creates an account and signs it in with its password.
func (e *env) user(t *testing.T, email string) (auth.User, string) {
	t.Helper()
	u, err := e.auth.CreateUser(context.Background(), auth.CreateUserInput{Email: email, Password: "secret1"}, false)
	if err != nil {
		t.Fatal(err)
	}
	r := e.do(t, "POST", "/api/v1/auth/login", map[string]string{"email": email, "password": "secret1"}, "")
	return u, data[auth.SignInResponse](t, r).Token
}

func (e *env) challenge(t *testing.T, path, token string) string {
	t.Helper()
	r := e.do(t, "POST", "/api/v1/passkey/"+path, map[string]any{}, token)
	if r.status != 200 {
		t.Fatalf("%s = %d %+v", path, r.status, r.body.Error)
	}
	return data[struct{ Challenge string }](t, r).Challenge
}

// registered runs the whole registration ceremony for a.
func (e *env) registered(t *testing.T, a *authenticator, token string) Summary {
	t.Helper()
	r := e.do(t, "POST", "/api/v1/passkey/register/verify",
		map[string]any{"response": a.register(e.challenge(t, "register/options", token), attestation{})}, token)
	if r.status != 200 {
		t.Fatalf("register = %d %+v", r.status, r.body.Error)
	}
	return data[Summary](t, r)
}

func wantError(t *testing.T, r reply, status int, code, message string) {
	t.Helper()
	if r.status != status || r.body.Error.Code != code || r.body.Error.Message != message {
		t.Fatalf("got %d %s %q, want %d %s %q", r.status, r.body.Error.Code, r.body.Error.Message, status, code, message)
	}
}

func TestOptionsShape(t *testing.T) {
	e := newServer(t)
	_, token := e.user(t, "ada@example.com")

	r := e.do(t, "POST", "/api/v1/passkey/register/options", nil, token)
	var reg map[string]any
	_ = json.Unmarshal(r.body.Data, &reg)
	if len(reg["challenge"].(string)) != 43 { // 32 random bytes, base64url
		t.Fatalf("challenge = %v", reg["challenge"])
	}
	user := reg["user"].(map[string]any)
	if user["name"] != "ada@example.com" || user["displayName"] != "ada@example.com" || len(user["id"].(string)) != 43 {
		t.Fatalf("user = %v", user)
	}
	delete(reg, "challenge")
	delete(reg, "user")
	got, _ := json.Marshal(reg)
	want := `{"attestation":"none","authenticatorSelection":{"authenticatorAttachment":"platform","requireResidentKey":false,"residentKey":"preferred","userVerification":"preferred"},"excludeCredentials":[],"extensions":{"credProps":true},"hints":[],"pubKeyCredParams":[{"alg":-8,"type":"public-key"},{"alg":-7,"type":"public-key"},{"alg":-257,"type":"public-key"}],"rp":{"id":"localhost","name":"Groot"},"timeout":60000}`
	if string(got) != want {
		t.Fatalf("register options =\n%s\nwant\n%s", got, want)
	}

	// Signed out: no registration options.
	wantError(t, e.do(t, "POST", "/api/v1/passkey/register/options", nil, ""), 401, "SESSION_INVALID", "No token provided")

	// Sign-in options look the same whatever email is sent.
	for _, body := range []any{nil, map[string]any{}, map[string]string{"email": "ada@example.com"}, map[string]string{"email": "nobody@example.com"}} {
		r := e.do(t, "POST", "/api/v1/passkey/login/options", body, "")
		var o map[string]any
		_ = json.Unmarshal(r.body.Data, &o)
		delete(o, "challenge")
		got, _ := json.Marshal(o)
		if r.status != 200 || string(got) != `{"allowCredentials":[],"rpId":"localhost","timeout":60000,"userVerification":"preferred"}` {
			t.Fatalf("login options for %v = %d %s", body, r.status, got)
		}
	}
	r = e.do(t, "POST", "/api/v1/passkey/login/options", map[string]string{"email": "not-an-email"}, "")
	wantError(t, r, 400, "VALIDATION_ERROR", "Validation failed")
	if r.body.Error.Details["email"][0] != "Invalid email address" {
		t.Fatalf("details = %v", r.body.Error.Details)
	}
}

func TestRegisterThenSignIn(t *testing.T) {
	for _, tc := range []struct {
		name string
		alg  int
	}{{"ES256", algES256}, {"EdDSA", algEdDSA}, {"RS256", algRS256}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newServer(t)
			u, token := e.user(t, "ada@example.com")
			a := newAuthenticator(t, tc.alg)

			p := e.registered(t, a, token)
			if p.CredentialName == nil || *p.CredentialName != "This device" || p.Kind != KindDevice ||
				p.Label != "Device-bound passkey" || p.CanDelete || p.BackedUp || p.LastUsedAt != nil ||
				p.CreatedAt != "2023-11-14T22:13:20.000Z" {
				t.Fatalf("registered = %+v", p)
			}
			var credID, transports, deviceType string
			var counter int
			if err := e.db.QueryRow(`SELECT credential_id, transports, device_type, counter FROM passkeys WHERE id = ?`, p.ID).
				Scan(&credID, &transports, &deviceType, &counter); err != nil {
				t.Fatal(err)
			}
			if credID != a.id() || transports != `["internal","hybrid"]` || deviceType != "singleDevice" || counter != 0 {
				t.Fatalf("row = %s %s %s %d", credID, transports, deviceType, counter)
			}

			// Registration options now exclude this credential.
			r := e.do(t, "POST", "/api/v1/passkey/register/options", nil, token)
			ex := data[CreationOptions](t, r).ExcludeCredentials
			if len(ex) != 1 || ex[0].ID != a.id() || ex[0].Type != "public-key" || strings.Join(ex[0].Transports, ",") != "internal,hybrid" {
				t.Fatalf("excludeCredentials = %+v", ex)
			}

			e.now = e.now.Add(time.Minute)
			response := a.assert(t, e.challenge(t, "login/options", ""))
			r = e.do(t, "POST", "/api/v1/passkey/login/verify", map[string]any{"response": response}, "")
			if r.status != 200 {
				t.Fatalf("sign in = %d %+v", r.status, r.body.Error)
			}
			s := data[auth.SignInResponse](t, r)
			if s.User.ID != u.ID || s.User.Email != "ada@example.com" || s.User.IsAdmin || s.Token == "" {
				t.Fatalf("sign in = %+v", s)
			}
			if len(r.cookies) != 1 || r.cookies[0].Name != "token" || r.cookies[0].Value != s.Token || !r.cookies[0].HttpOnly {
				t.Fatalf("cookie = %+v", r.cookies)
			}
			if me := e.do(t, "GET", "/api/v1/auth/me", nil, s.Token); me.status != 200 {
				t.Fatalf("me with passkey session = %d", me.status)
			}
			var lastUsed int64
			_ = e.db.QueryRow(`SELECT counter, last_used_at FROM passkeys WHERE id = ?`, p.ID).Scan(&counter, &lastUsed)
			if counter != 1 || lastUsed != 1_700_000_060_000 {
				t.Fatalf("after sign in: counter %d lastUsedAt %d", counter, lastUsed)
			}

			// The same response again: its challenge is gone.
			r = e.do(t, "POST", "/api/v1/passkey/login/verify", map[string]any{"response": response}, "")
			wantError(t, r, 400, "BAD_REQUEST", "Challenge not found or expired")

			list := data[[]Summary](t, e.do(t, "GET", "/api/v1/passkey/list", nil, token))
			if len(list) != 1 || *list[0].LastUsedAt != "2023-11-14T22:14:20.000Z" {
				t.Fatalf("list = %+v", list)
			}
		})
	}
}

func TestPackedSelfAttestation(t *testing.T) {
	e := newServer(t)
	_, token := e.user(t, "ada@example.com")
	a := newAuthenticator(t, algES256)
	r := e.do(t, "POST", "/api/v1/passkey/register/verify", map[string]any{
		"response":       a.register(e.challenge(t, "register/options", token), attestation{fmt: "packed", attStmt: a.packedSelf(t)}),
		"credentialName": "  Work laptop  ",
	}, token)
	if r.status != 200 || *data[Summary](t, r).CredentialName != "Work laptop" {
		t.Fatalf("packed = %d %+v %s", r.status, r.body.Error, r.body.Data)
	}

	// Signed by a different key: refused.
	other := newAuthenticator(t, algES256)
	b := newAuthenticator(t, algES256)
	r = e.do(t, "POST", "/api/v1/passkey/register/verify", map[string]any{
		"response": b.register(e.challenge(t, "register/options", token), attestation{fmt: "packed", attStmt: other.packedSelf(t)}),
	}, token)
	wantError(t, r, 400, "BAD_REQUEST", "Passkey registration verification failed: Packed attestation signature could not be verified")

	r = e.do(t, "POST", "/api/v1/passkey/register/verify", map[string]any{
		"response": b.register(e.challenge(t, "register/options", token), attestation{fmt: "tpm"}),
	}, token)
	wantError(t, r, 400, "BAD_REQUEST", "Passkey registration verification failed: Unsupported Attestation Format: tpm")
}

func TestRegistrationRefusals(t *testing.T) {
	e := newServer(t)
	_, token := e.user(t, "ada@example.com")
	_, eve := e.user(t, "eve@example.com")
	verify := func(response map[string]any, token string) reply {
		return e.do(t, "POST", "/api/v1/passkey/register/verify", map[string]any{"response": response}, token)
	}
	prefix := "Passkey registration verification failed: "

	a := newAuthenticator(t, algES256)
	a.origin = "https://evil.example"
	ch := e.challenge(t, "register/options", token)
	wantError(t, verify(a.register(ch, attestation{}), token), 400, "BAD_REQUEST",
		prefix+`Unexpected registration response origin "https://evil.example", expected "http://localhost:3000"`)
	// That challenge was consumed by the failed attempt.
	a.origin = "http://localhost:3000"
	wantError(t, verify(a.register(ch, attestation{}), token), 400, "BAD_REQUEST", "Challenge not found or expired")

	a.rpID = "evil.example"
	wantError(t, verify(a.register(e.challenge(t, "register/options", token), attestation{}), token), 400, "BAD_REQUEST",
		prefix+"Unexpected RP ID hash")
	a.rpID = "localhost"

	wantError(t, verify(a.register(e.challenge(t, "register/options", token), attestation{flags: flagUP | flagAT}), token), 400, "BAD_REQUEST",
		prefix+"User verification was required, but user could not be verified")

	// A challenge issued to Ada does not register a passkey for Eve, nor
	// does a sign-in challenge.
	wantError(t, verify(a.register(e.challenge(t, "register/options", token), attestation{}), eve), 400, "BAD_REQUEST",
		"Challenge not found or expired")
	wantError(t, verify(a.register(e.challenge(t, "login/options", ""), attestation{}), token), 400, "BAD_REQUEST",
		"Challenge not found or expired")

	// An expired challenge.
	ch = e.challenge(t, "register/options", token)
	e.now = e.now.Add(ChallengeTTL)
	wantError(t, verify(a.register(ch, attestation{}), token), 400, "BAD_REQUEST", "Challenge not found or expired")

	// Garbage.
	wantError(t, e.do(t, "POST", "/api/v1/passkey/register/verify", map[string]any{"response": map[string]any{
		"id": "x", "rawId": "x", "type": "public-key", "response": map[string]string{"clientDataJSON": "!!!"}}}, token),
		400, "BAD_REQUEST", "Invalid WebAuthn response: malformed clientDataJSON")
	wantError(t, e.do(t, "POST", "/api/v1/passkey/register/verify", map[string]any{}, token),
		400, "BAD_REQUEST", "Invalid WebAuthn response: malformed clientDataJSON")
	bogus := map[string]any{"id": "cred", "rawId": "cred", "type": "public-key", "response": map[string]string{
		"clientDataJSON":    b64(clientDataJSON("webauthn.create", e.challenge(t, "register/options", token), "http://localhost:3000")),
		"attestationObject": "AA"}}
	r := verify(bogus, token)
	if r.status != 400 || !strings.HasPrefix(r.body.Error.Message, prefix) {
		t.Fatalf("bogus attestation = %d %q", r.status, r.body.Error.Message)
	}

	// Registered once, then again: a worded 409, one row.
	e.registered(t, a, token)
	wantError(t, verify(a.register(e.challenge(t, "register/options", token), attestation{}), token), 409, "CONFLICT",
		"This passkey is already registered")
	var n int
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM passkeys`).Scan(&n)
	if n != 1 {
		t.Fatalf("rows = %d", n)
	}

	r = e.do(t, "POST", "/api/v1/passkey/register/verify", map[string]any{"response": map[string]any{}, "credentialName": "  "}, token)
	wantError(t, r, 400, "VALIDATION_ERROR", "Validation failed")
	if r.body.Error.Details["credentialName"][0] != "Too small: expected string to have >=1 characters" {
		t.Fatalf("details = %v", r.body.Error.Details)
	}
}

func TestSignInRefusals(t *testing.T) {
	e := newServer(t)
	_, token := e.user(t, "ada@example.com")
	signIn := func(response map[string]any) reply {
		return e.do(t, "POST", "/api/v1/passkey/login/verify", map[string]any{"response": response}, "")
	}
	prefix := "Passkey authentication verification failed: "
	a := newAuthenticator(t, algES256)
	e.registered(t, a, token)

	// Wrong origin.
	a.origin = "https://evil.example"
	wantError(t, signIn(a.assert(t, e.challenge(t, "login/options", ""))), 401, "UNAUTHORIZED",
		prefix+`Unexpected authentication response origin "https://evil.example", expected "http://localhost:3000"`)
	a.origin = "http://localhost:3000"

	// Bad signature: signed by another key.
	forged := newAuthenticator(t, algES256)
	forged.credentialID = a.credentialID
	resp := forged.assert(t, e.challenge(t, "login/options", ""))
	wantError(t, signIn(resp), 401, "UNAUTHORIZED", "Passkey authentication verification failed")

	// A tampered signature over the right key.
	resp = a.assert(t, e.challenge(t, "login/options", ""))
	sig, _ := b64url(resp["response"].(map[string]any)["signature"].(string))
	sig[len(sig)-1] ^= 1
	resp["response"].(map[string]any)["signature"] = b64(sig)
	wantError(t, signIn(resp), 401, "UNAUTHORIZED", "Passkey authentication verification failed")

	// User verification missing.
	a.flags = flagUP
	wantError(t, signIn(a.assert(t, e.challenge(t, "login/options", ""))), 401, "UNAUTHORIZED",
		prefix+"User verification required, but user could not be verified")
	a.flags = flagUP | flagUV

	// Unknown credential.
	stranger := newAuthenticator(t, algES256)
	wantError(t, signIn(stranger.assert(t, e.challenge(t, "login/options", ""))), 401, "UNAUTHORIZED", "Passkey not found")

	// A registration challenge does not sign anyone in.
	wantError(t, signIn(a.assert(t, e.challenge(t, "register/options", token))), 400, "BAD_REQUEST", "Challenge not found or expired")

	// None of the failures above moved the stored counter.
	var counter int
	_ = e.db.QueryRow(`SELECT counter FROM passkeys`).Scan(&counter)
	if counter != 0 {
		t.Fatalf("counter = %d", counter)
	}

	// Sign in at counter 7, then a clone replays counter 7: refused.
	a.counter = 6
	if r := signIn(a.assert(t, e.challenge(t, "login/options", ""))); r.status != 200 {
		t.Fatalf("sign in = %d %+v", r.status, r.body.Error)
	}
	a.counter = 6
	wantError(t, signIn(a.assert(t, e.challenge(t, "login/options", ""))), 401, "UNAUTHORIZED",
		prefix+"Response counter value 7 was lower than expected 7")
}

func TestSyncedPasskeyCounterStaysZero(t *testing.T) {
	e := newServer(t)
	_, token := e.user(t, "ada@example.com")
	a := newAuthenticator(t, algES256)
	a.step = 0
	r := e.do(t, "POST", "/api/v1/passkey/register/verify", map[string]any{
		"response": a.register(e.challenge(t, "register/options", token), attestation{flags: flagUP | flagUV | flagAT | flagBE | flagBS}),
	}, token)
	p := data[Summary](t, r)
	if p.Kind != KindSynced || p.Label != "Synced passkey" || !p.BackedUp {
		t.Fatalf("synced = %+v", p)
	}
	for i := 0; i < 2; i++ {
		r := e.do(t, "POST", "/api/v1/passkey/login/verify", map[string]any{"response": a.assert(t, e.challenge(t, "login/options", ""))}, "")
		if r.status != 200 {
			t.Fatalf("sign in %d = %d %+v", i, r.status, r.body.Error)
		}
	}
}

func insertPasskey(t *testing.T, db *sql.DB, userID int64, name, transports, deviceType string, createdAt int64) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO passkeys (user_id, credential_id, public_key, transports, device_type, credential_name, created_at, updated_at)
		VALUES (?, ?, x'010203', ?, ?, ?, ?, ?)`, userID, "cred-"+name, transports, deviceType, name, createdAt, createdAt); err != nil {
		t.Fatal(err)
	}
}

func TestListRenameDelete(t *testing.T) {
	e := newServer(t)
	u, token := e.user(t, "ada@example.com")
	other, otherToken := e.user(t, "eve@example.com")

	if r := e.do(t, "GET", "/api/v1/passkey/list", nil, token); string(r.body.Data) != "[]" {
		t.Fatalf("empty list = %s", r.body.Data)
	}
	insertPasskey(t, e.db, u.ID, "YubiKey", `["usb","nfc"]`, "singleDevice", 1000)
	insertPasskey(t, e.db, u.ID, "Phone", `["internal","hybrid"]`, "multiDevice", 2000)
	insertPasskey(t, e.db, u.ID, "Laptop", `["internal"]`, "singleDevice", 3000)
	insertPasskey(t, e.db, other.ID, "Eve's", `["internal"]`, "singleDevice", 4000)

	r := e.do(t, "GET", "/api/v1/passkey/list", nil, token)
	want := `[{"id":3,"credentialName":"Laptop","kind":"device","label":"Device-bound passkey","backedUp":false,"canDelete":true,"lastUsedAt":null,"createdAt":"1970-01-01T00:00:03.000Z"},` +
		`{"id":2,"credentialName":"Phone","kind":"synced","label":"Synced passkey","backedUp":false,"canDelete":true,"lastUsedAt":null,"createdAt":"1970-01-01T00:00:02.000Z"},` +
		`{"id":1,"credentialName":"YubiKey","kind":"security-key","label":"Security key (USB, NFC)","backedUp":false,"canDelete":true,"lastUsedAt":null,"createdAt":"1970-01-01T00:00:01.000Z"}]`
	if string(r.body.Data) != want {
		t.Fatalf("list =\n%s\nwant\n%s", r.body.Data, want)
	}

	wantError(t, e.do(t, "DELETE", "/api/v1/passkey/4", nil, token), 404, "NOT_FOUND", "Passkey not found")
	wantError(t, e.do(t, "DELETE", "/api/v1/passkey/abc", nil, token), 400, "BAD_REQUEST", "Invalid id format")
	wantError(t, e.do(t, "PATCH", "/api/v1/passkey/4", map[string]string{"credentialName": "Mine"}, token), 404, "NOT_FOUND", "Passkey not found")
	wantError(t, e.do(t, "PATCH", "/api/v1/passkey/0", map[string]string{"credentialName": "x"}, token), 400, "BAD_REQUEST", "Invalid id format")
	r = e.do(t, "PATCH", "/api/v1/passkey/1", map[string]string{"credentialName": " "}, token)
	wantError(t, r, 400, "VALIDATION_ERROR", "Validation failed")
	if r.body.Error.Details["credentialName"][0] != "Passkey name must not be empty" {
		t.Fatalf("details = %v", r.body.Error.Details)
	}

	if r := e.do(t, "DELETE", "/api/v1/passkey/3", nil, token); r.status != 204 {
		t.Fatalf("delete = %d", r.status)
	}
	if r := e.do(t, "DELETE", "/api/v1/passkey/2", nil, token); r.status != 204 {
		t.Fatalf("delete = %d", r.status)
	}
	wantError(t, e.do(t, "DELETE", "/api/v1/passkey/1", nil, token), 400, "BAD_REQUEST",
		"Cannot delete the last passkey. Please add another passkey first.")

	e.now = time.UnixMilli(5000)
	r = e.do(t, "PATCH", "/api/v1/passkey/1", map[string]string{"credentialName": " Renamed "}, token)
	if string(r.body.Data) != `{"id":1,"credentialName":"Renamed","kind":"security-key","label":"Security key (USB, NFC)","backedUp":false,"canDelete":false,"lastUsedAt":null,"createdAt":"1970-01-01T00:00:01.000Z"}` {
		t.Fatalf("rename = %d %s", r.status, r.body.Data)
	}
	var updated int64
	_ = e.db.QueryRow(`SELECT updated_at FROM passkeys WHERE id = 1`).Scan(&updated)
	if updated != 5000 {
		t.Fatalf("updated_at = %d", updated)
	}
	if r := e.do(t, "GET", "/api/v1/passkey/list", nil, otherToken); len(data[[]Summary](t, r)) != 1 {
		t.Fatalf("eve's list = %s", r.body.Data)
	}
}
