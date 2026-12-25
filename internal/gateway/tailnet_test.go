package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeTailnet stands in for the tsnet node: WhoIs answers from a table.
type fakeTailnet struct {
	mu            sync.Mutex
	peers         map[string]TailnetPeer // by IP
	calls         int
	enabled       bool
	state         string
	exitSelector  string
	exitStatus    ExitNodeStatus
	hasExitStatus bool
	dialFn        func(ctx context.Context, network, address string) (net.Conn, error)
	dialCalls     int
	onRouteChange func()
}

func (f *fakeTailnet) WhoIs(_ context.Context, remoteAddr string) (TailnetPeer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	ip, _, _ := net.SplitHostPort(remoteAddr)
	p, ok := f.peers[ip]
	if !ok {
		return p, errors.New("no such peer")
	}
	return p, nil
}

func (f *fakeTailnet) Status() TailnetStatus {
	f.mu.Lock()
	st := f.state
	f.mu.Unlock()
	if st == "" {
		st = "running"
	}
	return TailnetStatus{State: st, Hostname: "tiny-ai-gateway", Name: "tiny-ai-gateway.tail1234.ts.net",
		Tailnet: "example.com", MagicDNSSuffix: "tail1234.ts.net", IPs: []string{"100.64.0.1"}}
}

func (f *fakeTailnet) SetEnabled(on bool) { f.mu.Lock(); f.enabled = on; f.mu.Unlock() }

func (f *fakeTailnet) SetExitNode(sel string) { f.mu.Lock(); f.exitSelector = sel; f.mu.Unlock() }

func (f *fakeTailnet) SetOnRouteChange(fn func()) { f.mu.Lock(); f.onRouteChange = fn; f.mu.Unlock() }

func (f *fakeTailnet) ExitNodeStatus() ExitNodeStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hasExitStatus {
		return f.exitStatus
	}
	if f.exitSelector == "" {
		return ExitNodeStatus{Status: ExitNodeDisabled, ActivePath: OutboundPathDirect}
	}
	return ExitNodeStatus{
		Configured: f.exitSelector,
		Status:     ExitNodeFallbackDirect,
		ActivePath: OutboundPathDirect,
		Reason:     "no advertised exit nodes available in tailnet",
	}
}

func (f *fakeTailnet) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	f.mu.Lock()
	f.dialCalls++
	fn := f.dialFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, network, address)
	}
	return nil, errors.New("fake tailnet dial not configured")
}

func (f *fakeTailnet) isEnabled() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.enabled }

func (f *fakeTailnet) whoisCalls() int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }

func (f *fakeTailnet) exitSelectorValue() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.exitSelector
}

func (f *fakeTailnet) dialCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dialCalls
}

func newFakeTailnet() *fakeTailnet {
	return &fakeTailnet{peers: map[string]TailnetPeer{
		"100.64.0.5":  {Name: "laptop.tail1234.ts.net.", Login: "owner@example.com"},
		"100.64.0.6":  {Name: "ci-runner.tail1234.ts.net.", Tagged: true},
		"100.64.0.7":  {Name: "friend.tail9999.ts.net.", Login: "friend@example.org", Shared: true},
		"100.64.0.8":  {Name: "odd.tail9999.ts.net.", Login: "x@example.org"},
		"100.64.0.9":  {Name: "denied.tail1234.ts.net.", Login: "owner@example.com"},
		"fd7a::1":     {Name: "v6.tail1234.ts.net.", Tagged: true},
		"100.100.0.1": {Name: "other.tail1234.ts.net.", Tagged: true},
	}}
}

// setTailnet saves Settings > Tailnet the way the admin page does.
func (g *gw) setTailnet(t *testing.T, settings string) (int, map[string]any) {
	t.Helper()
	return g.adminCall(t, "PUT", "/api/tailnet", fmt.Sprintf(`{"version":%s,"tailnet":%s}`, g.configVersion(t), settings))
}

// viaTailnet sends a request as the tailnet listener would: wrapped, from
// a tailnet address.
func (g *gw) tailnetPost(t *testing.T, ip, key, body string, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.RemoteAddr = net.JoinHostPort(ip, "41000")
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	ViaTailnet(g.admin).ServeHTTP(w, req)
	return w
}

func newTailnetGateway(t *testing.T, settings string) (*gw, *fakeTailnet) {
	t.Helper()
	tn := newFakeTailnet()
	g := newGatewayWith(t, Options{Tailnet: tn})
	if code, out := g.setTailnet(t, settings); code != 200 {
		t.Fatalf("save tailnet settings: %d %v", code, out)
	}
	return g, tn
}

func TestTailnetKeylessRunsAsTailnetCaller(t *testing.T) {
	g, tn := newTailnetGateway(t, `{"enabled":true,"keyless":true}`)
	if !tn.isEnabled() {
		t.Fatal("saving enabled did not start the node")
	}
	w := g.tailnetPost(t, "100.64.0.5", "", chatBody("fast", false))
	if w.Code != 200 {
		t.Fatalf("keyless from an own machine: %d %s", w.Code, w.Body)
	}
	row := g.lastRow(t)
	if row.KeyID != TailnetCallerID || row.Client != "laptop (owner@example.com)" {
		t.Fatalf("row: key %q client %q", row.KeyID, row.Client)
	}
	// A tagged machine has no owner to name.
	if w := g.tailnetPost(t, "100.64.0.6", "", chatBody("fast", false)); w.Code != 200 {
		t.Fatalf("tagged: %d %s", w.Code, w.Body)
	}
	if row := g.rows(t, 2)[0]; row.Client != "ci-runner" {
		t.Fatalf("tagged client = %q", row.Client)
	}
	// /v1/models works keyless too.
	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.RemoteAddr = "100.64.0.5:41000"
	rec := httptest.NewRecorder()
	ViaTailnet(g.admin).ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"fast"`) {
		t.Fatalf("models: %d %s", rec.Code, rec.Body)
	}
	// Usage groups by machine.
	code, out := g.adminCall(t, "GET", "/api/usage?group=machine&since=1h", "")
	if b, _ := json.Marshal(out["rows"]); code != 200 || !strings.Contains(string(b), "ci-runner") {
		t.Fatalf("usage by machine: %d %s", code, b)
	}
}

func TestTailnetAllowsSharedAndRefusesUnknown(t *testing.T) {
	g, tn := newTailnetGateway(t, `{"enabled":true,"keyless":true}`)
	// Shared-in and cross-tailnet peers are allowed (ADR-0051), including one with no DNS name.
	tn.peers["100.64.0.10"] = TailnetPeer{Login: "shared@example.org", Shared: true}
	for ip, wantClient := range map[string]string{
		"100.64.0.7":  "friend (friend@example.org)",
		"100.64.0.8":  "odd (x@example.org)",
		"100.64.0.10": "100.64.0.10 (shared@example.org)",
	} {
		w := g.tailnetPost(t, ip, "", chatBody("fast", false))
		if w.Code != 200 {
			t.Errorf("%s: %d %s", ip, w.Code, w.Body)
		}
		_ = wantClient
	}
	// Unknown peer (WhoIs fails) is still refused.
	w := g.tailnetPost(t, "100.64.0.2", "", chatBody("fast", false))
	if w.Code != 403 || !strings.Contains(w.Body.String(), "could not tell which tailnet machine") {
		t.Errorf("unknown peer: %d %s", w.Code, w.Body)
	}
}

func TestTailnetKeylessOff(t *testing.T) {
	g, tn := newTailnetGateway(t, `{"enabled":true}`)
	if !tn.isEnabled() {
		t.Fatal("node not started")
	}
	w := g.tailnetPost(t, "100.64.0.5", "", chatBody("fast", false))
	if w.Code != 401 || !strings.Contains(w.Body.String(), "keyless access from the tailnet is off") {
		t.Fatalf("keyless off: %d %s", w.Code, w.Body)
	}
	// A key still works over the tailnet, and a bad key is rejected while keyless is off.
	if w := g.tailnetPost(t, "100.64.0.5", "unused", chatBody("fast", false)); w.Code != 401 {
		t.Fatalf("bad key with keyless off: %d %s", w.Code, w.Body)
	}
	if w := g.tailnetPost(t, "100.64.0.5", g.key, chatBody("fast", false)); w.Code != 200 {
		t.Fatalf("key over tailnet: %d %s", w.Code, w.Body)
	}
	if code, _ := g.setTailnet(t, `{"enabled":false}`); code != 200 || tn.isEnabled() {
		t.Fatal("turning the node off")
	}
}

// The public listener always requires a valid key. On the tailnet listener
// with keyless access on, a valid key still runs as that key, while a blank,
// placeholder, or wrong key is ignored and runs as the Tailnet caller (ADR-0051).
func TestTailnetKeylessFallback(t *testing.T) {
	g, _ := newTailnetGateway(t, `{"enabled":true,"keyless":true}`)
	if r := g.post(t, "/v1/chat/completions", "", chatBody("fast", false)); r.StatusCode != 401 {
		t.Fatalf("public listener without a key: %d", r.StatusCode)
	}
	// Even from a tailnet address, if it is not the tailnet listener.
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody("fast", false)))
	req.RemoteAddr = "100.64.0.5:41000"
	w := httptest.NewRecorder()
	g.admin.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatalf("public listener from a tailnet address: %d", w.Code)
	}
	// Wrong, dummy, and blank keys on the tailnet listener fall through to keyless.
	bad := "tgw_abcd1234_" + strings.Repeat("x", 43)
	for i, key := range []string{"   ", "unused", "sk-placeholder", bad} {
		w := g.tailnetPost(t, "100.64.0.5", key, chatBody("fast", false))
		if w.Code != 200 {
			t.Fatalf("tailnet with key %q: %d %s", key, w.Code, w.Body)
		}
		if row := g.rows(t, i+1)[0]; row.KeyID != TailnetCallerID || row.Client != "laptop (owner@example.com)" {
			t.Fatalf("tailnet with key %q logged as %q / %q", key, row.KeyID, row.Client)
		}
	}
	// Unknown peers (WhoIs fails) are still refused even when they send a dummy key.
	if w := g.tailnetPost(t, "100.64.0.2", "unused", chatBody("fast", false)); w.Code != 403 {
		t.Fatalf("unknown peer with dummy key: %d %s", w.Code, w.Body)
	}
	// A valid virtual key still runs as that key, not as the Tailnet caller.
	if w := g.tailnetPost(t, "100.64.0.5", g.key, chatBody("fast", false)); w.Code != 200 {
		t.Fatalf("good key over tailnet: %d", w.Code)
	}
	if row := g.rows(t, 5)[0]; row.KeyID == TailnetCallerID || row.Client != "" {
		t.Fatalf("keyed request logged as %q / %q", row.KeyID, row.Client)
	}
}

func TestTailnetAllowDeny(t *testing.T) {
	g, _ := newTailnetGateway(t, `{"enabled":true,"keyless":true,"allow":["100.64.0.0/24","fd7a::/16"],"deny":["100.64.0.9"]}`)
	for ip, want := range map[string]int{"100.64.0.5": 200, "100.64.0.9": 403, "100.100.0.1": 403, "fd7a::1": 200} {
		if w := g.tailnetPost(t, ip, "", chatBody("fast", false)); w.Code != want {
			t.Errorf("%s: %d, want %d: %s", ip, w.Code, want, w.Body)
		}
	}
	if w := g.tailnetPost(t, "100.64.0.9", "", chatBody("fast", false)); !strings.Contains(w.Body.String(), "deny list") {
		t.Errorf("deny message: %s", w.Body)
	}
	if code, out := g.setTailnet(t, `{"enabled":true,"keyless":true,"allow":["nope"]}`); code != 422 || !strings.Contains(fmt.Sprint(out["error"]), `"nope"`) {
		t.Fatalf("bad allow entry: %d %v", code, out)
	}
}

// The Tailnet caller has its own allowlist and budget, like a key.
func TestTailnetCallerLimits(t *testing.T) {
	g, _ := newTailnetGateway(t, `{"enabled":true,"keyless":true,"models":["fast"],"budget_usd_month":5,"rpm":1000}`)
	if w := g.tailnetPost(t, "100.64.0.5", "", chatBody("claude", false)); w.Code != 403 {
		t.Fatalf("model outside the allowlist: %d %s", w.Code, w.Body)
	}
	if w := g.tailnetPost(t, "100.64.0.5", "", chatBody("fast", false)); w.Code != 200 {
		t.Fatalf("allowed model: %d %s", w.Code, w.Body)
	}
	g.s.meters.Get(TailnetCallerID).Spend.Store(usdToNano(6))
	w := g.tailnetPost(t, "100.64.0.5", "", chatBody("fast", false))
	if w.Code != 429 || !strings.Contains(w.Body.String(), "budget") {
		t.Fatalf("over budget: %d %s", w.Code, w.Body)
	}
	// The key's own budget is not touched.
	if r := g.post(t, "/v1/chat/completions", g.key, chatBody("fast", false)); r.StatusCode != 200 {
		t.Fatalf("key after the Tailnet caller's budget: %d", r.StatusCode)
	}
	code, out := g.adminCall(t, "GET", "/api/tailnet", "")
	st, _ := out["status"].(map[string]any)
	if code != 200 || out["available"] != true || st["state"] != "running" || out["spend_usd_month"].(float64) != 6 {
		t.Fatalf("GET /api/tailnet: %d %v", code, out)
	}
	if code, out := g.setTailnet(t, `{"enabled":true,"keyless":true,"models":["nosuch/x"]}`); code != 422 {
		t.Fatalf("unknown provider in the tailnet allowlist: %d %v", code, out)
	}
}

// -tailscale turns the node on whatever the settings say.
func TestTailnetForced(t *testing.T) {
	tn := newFakeTailnet()
	newGatewayWith(t, Options{Tailnet: tn, TailnetForced: true})
	for range 100 {
		if tn.isEnabled() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("forced node not started")
}

// WhoIs answers are kept 30 seconds per IP, whatever the port.
func TestWhoisCache(t *testing.T) {
	tn := newFakeTailnet()
	var c whoisCache
	now := time.Unix(1000, 0)
	for _, addr := range []string{"100.64.0.5:1", "100.64.0.5:2", "[::ffff:100.64.0.5]:3"} {
		if p, err := c.lookup(context.Background(), tn, addr, now); err != nil || p.Name != "laptop.tail1234.ts.net." {
			t.Fatalf("%s: %v %v", addr, p, err)
		}
	}
	if tn.whoisCalls() != 1 {
		t.Fatalf("calls = %d, want 1", tn.whoisCalls())
	}
	c.lookup(context.Background(), tn, "100.64.0.5:4", now.Add(whoisTTL))
	if tn.whoisCalls() != 2 {
		t.Fatalf("not asked again after the TTL: %d", tn.whoisCalls())
	}
	// A cancelled lookup is not remembered.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	slow := &cancelTailnet{}
	if _, err := c.lookup(ctx, slow, "100.64.0.6:1", now); err == nil {
		t.Fatal("cancelled lookup succeeded")
	}
	if _, ok := c.m[mustAddr("100.64.0.6")]; ok {
		t.Fatal("a cancelled lookup was cached")
	}
}

type cancelTailnet struct{ fakeTailnet }

func (*cancelTailnet) WhoIs(ctx context.Context, _ string) (TailnetPeer, error) {
	<-ctx.Done()
	return TailnetPeer{}, ctx.Err()
}

func TestAppName(t *testing.T) {
	for in, want := range map[string]string{
		"  my-app  ":             "my-app",
		"a\x00b\tc\x7fd\u0085e":  "abcde",
		strings.Repeat("é", 150): strings.Repeat("é", 100),
		"":                       "",
	} {
		if got := appName(in); got != want {
			t.Errorf("appName(%q) = %q, want %q", in, got, want)
		}
	}
}

// X-App-Name is stored, filtered and grouped.
func TestXAppName(t *testing.T) {
	g := newGateway(t)
	send := func(app string) {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody("fast", false)))
		req.Header.Set("Authorization", "Bearer "+g.key)
		if app != "" {
			req.Header.Set("X-App-Name", app)
		}
		w := httptest.NewRecorder()
		g.admin.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("chat: %d", w.Code)
		}
	}
	send(" pi\x01 ")
	send("")
	send("cline")
	rows := g.rows(t, 3)
	if rows[2].App != "pi" || rows[1].App != "" || rows[0].App != "cline" {
		t.Fatalf("apps: %q %q %q", rows[2].App, rows[1].App, rows[0].App)
	}
	req := httptest.NewRequest("GET", "/backstage/api/requests?app=pi", nil)
	req.RemoteAddr, req.Host = "127.0.0.1:5000", "localhost:8080"
	w := httptest.NewRecorder()
	g.admin.ServeHTTP(w, req)
	var got []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		var wrapped struct{ Rows []map[string]any }
		json.Unmarshal(w.Body.Bytes(), &wrapped)
		got = wrapped.Rows
	}
	if len(got) != 1 || got[0]["app"] != "pi" {
		t.Fatalf("filter by app: %s", w.Body)
	}
	_, out := g.adminCall(t, "GET", "/api/usage?group=app&since=1h", "")
	if b, _ := json.Marshal(out["rows"]); !strings.Contains(string(b), `"cline"`) {
		t.Fatalf("usage by app: %s", b)
	}
}

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

// Keyless calls store bodies only when Settings > Tailnet says so, like a key.
func TestTailnetLogBodies(t *testing.T) {
	g, _ := newTailnetGateway(t, `{"enabled":true,"keyless":true}`)
	if w := g.tailnetPost(t, "100.64.0.5", "", chatBody("fast", false)); w.Code != 200 {
		t.Fatalf("keyless: %d %s", w.Code, w.Body)
	}
	if row := g.lastRow(t); row.HasBody {
		t.Fatal("body stored for keyless calls with log_bodies off")
	}
	if code, out := g.setTailnet(t, `{"enabled":true,"keyless":true,"log_bodies":true}`); code != 200 {
		t.Fatalf("turn on: %d %v", code, out)
	}
	w := g.tailnetPost(t, "100.64.0.5", "", chatBody("fast", false))
	if w.Code != 200 {
		t.Fatalf("keyless: %d %s", w.Code, w.Body)
	}
	b := g.waitBody(t, w.Header().Get("X-Gateway-Request-Id"))
	if b.KeyID != TailnetCallerID || b.Request != chatBody("fast", false) || b.Response != w.Body.String() {
		t.Fatalf("stored body = %+v\nclient got %q", b, w.Body)
	}
	code, out := g.adminCall(t, "GET", "/api/config/all", "")
	s, _ := out["settings"].(map[string]any)
	if tn, _ := s["tailnet"].(map[string]any); code != 200 || tn["log_bodies"] != true {
		t.Fatalf("config does not show tailnet log_bodies: %d %v", code, s)
	}
}
