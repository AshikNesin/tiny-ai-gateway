package gateway

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
	"github.com/ashiknesin/tiny-ai-gateway/internal/mockllm"
)

// TestExitNodeConfigPersistenceAndAdminAPI checks saving exit_node via
// PUT /api/tailnet, YAML export/import, env/flag override (exit_node_forced),
// and GET /api/tailnet status reporting.
func TestExitNodeConfigPersistenceAndAdminAPI(t *testing.T) {
	tn := newFakeTailnet()
	tn.exitStatus = ExitNodeStatus{
		Configured: "exit-nyc.tail1234.ts.net",
		Status:     ExitNodeConnected,
		ActivePath: OutboundPathExitNode,
		ActiveNode: &ExitNodePeer{
			ID:       "node-nyc",
			HostName: "exit-nyc",
			DNSName:  "exit-nyc.tail1234.ts.net",
			IPs:      []string{"100.64.0.99"},
			Online:   true,
			Active:   true,
		},
		Available: []ExitNodePeer{
			{ID: "node-nyc", HostName: "exit-nyc", DNSName: "exit-nyc.tail1234.ts.net", IPs: []string{"100.64.0.99"}, Online: true, Active: true},
			{ID: "node-lon", HostName: "exit-lon", DNSName: "exit-lon.tail1234.ts.net", IPs: []string{"100.64.0.98"}, Online: false},
		},
	}
	tn.hasExitStatus = true

	g := newGatewayWith(t, Options{Tailnet: tn})

	// Initially disabled -> active_path is direct, available peers still exposed.
	code, out := g.adminCall(t, "GET", "/api/tailnet", "")
	if code != 200 {
		t.Fatalf("GET /api/tailnet: %d %v", code, out)
	}
	en, _ := out["exit_node"].(map[string]any)
	if en["status"] != ExitNodeDisabled || en["active_path"] != OutboundPathDirect || out["exit_node_forced"] != false {
		t.Fatalf("initial exit_node = %v", en)
	}
	if avail, _ := en["available"].([]any); len(avail) != 2 {
		t.Fatalf("expected 2 discovered exit nodes even when disabled, got %v", en["available"])
	}

	// Save exit_node via PUT /api/tailnet: persisted in SQLite and applied live.
	if code, out := g.setTailnet(t, `{"enabled":true,"exit_node":"exit-nyc.tail1234.ts.net"}`); code != 200 {
		t.Fatalf("PUT /api/tailnet: %d %v", code, out)
	}
	if got := tn.exitSelectorValue(); got != "exit-nyc.tail1234.ts.net" {
		t.Fatalf("SetExitNode got %q", got)
	}

	// GET /api/config/all shows persisted exit_node.
	code, cfgOut := g.adminCall(t, "GET", "/api/config/all", "")
	sMap, _ := cfgOut["settings"].(map[string]any)
	tnMap, _ := sMap["tailnet"].(map[string]any)
	if code != 200 || tnMap["exit_node"] != "exit-nyc.tail1234.ts.net" {
		t.Fatalf("GET /api/config/all tailnet = %v", tnMap)
	}

	// GET /api/tailnet reports active_path=exit_node, status=connected, and active_node.
	code, out = g.adminCall(t, "GET", "/api/tailnet", "")
	en, _ = out["exit_node"].(map[string]any)
	active, _ := en["active_node"].(map[string]any)
	if code != 200 || en["status"] != ExitNodeConnected || en["active_path"] != OutboundPathExitNode || active["hostname"] != "exit-nyc" {
		t.Fatalf("connected exit_node = %v", en)
	}

	// YAML export round-trips exit_node.
	exported, err := ExportConfig(g.s.Config())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(exported), "exit_node: exit-nyc.tail1234.ts.net") {
		t.Fatalf("exported YAML missing exit_node:\n%s", exported)
	}
	parsed, err := ParseConfig(exported)
	if err != nil || parsed.Tailnet.ExitNode != "exit-nyc.tail1234.ts.net" {
		t.Fatalf("ParseConfig round-trip: %+v %v", parsed, err)
	}
}

// TestExitNodeForcedOverride checks that TailnetExitNodeForced (set by
// TINY_AIGW_TAILSCALE_EXIT_NODE / --tailscale-exit-node) overrides saved config.
func TestExitNodeForcedOverride(t *testing.T) {
	tn := newFakeTailnet()
	tn.state = "off"
	g := newGatewayWith(t, Options{Tailnet: tn, TailnetExitNodeForced: "auto"})

	for range 100 {
		if tn.exitSelectorValue() == "auto" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := tn.exitSelectorValue(); got != "auto" {
		t.Fatalf("forced exit node not applied: got %q", got)
	}
	// Saving a different exit_node in settings does not override the forced flag.
	if code, out := g.setTailnet(t, `{"enabled":false,"exit_node":"other-node"}`); code != 200 {
		t.Fatalf("PUT /api/tailnet: %d %v", code, out)
	}
	if got := tn.exitSelectorValue(); got != "auto" {
		t.Fatalf("saved setting overrode forced exit node: got %q", got)
	}
	code, out := g.adminCall(t, "GET", "/api/tailnet", "")
	en, _ := out["exit_node"].(map[string]any)
	if code != 200 || out["exit_node_forced"] != true || en["configured"] != "auto" ||
		en["status"] != ExitNodeFallbackDirect || en["active_path"] != OutboundPathDirect {
		t.Fatalf("GET /api/tailnet forced = %v", out)
	}
}

// TestOutboundRouterDialBehavior tests every branch of WrapDialer directly:
// exit node healthy, tailnet off/unavailable, dial failure -> direct fallback +
// cooldown + recovery, caller cancellation, loopback bypass, and SSRF guard.
func TestOutboundRouterDialBehavior(t *testing.T) {
	// Fake listener standing in for an upstream server.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	var nowMu sync.Mutex
	curTime := time.Unix(1000, 0)
	advance := func(d time.Duration) {
		nowMu.Lock()
		curTime = curTime.Add(d)
		nowMu.Unlock()
	}
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curTime
	}

	var exitFail atomic.Bool
	var directFail atomic.Bool
	var directCalls atomic.Int32
	directDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		directCalls.Add(1)
		if directFail.Load() {
			return nil, errors.New("direct unreachable")
		}
		return net.Dial(network, ln.Addr().String())
	}

	tn := newFakeTailnet()
	tn.hasExitStatus = true
	tn.exitStatus = ExitNodeStatus{
		Configured: "auto",
		Status:     ExitNodeConnected,
		ActivePath: OutboundPathExitNode,
		ActiveNode: &ExitNodePeer{ID: "node-1", HostName: "home-pi", Online: true, Active: true},
	}
	tn.dialFn = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if exitFail.Load() {
			return nil, errors.New("exit node connection reset")
		}
		return net.Dial(network, ln.Addr().String())
	}

	g := newGatewayWith(t, Options{Tailnet: tn, TailnetExitNodeForced: "auto", Now: nowFn})
	dialPublic := g.s.outbound.WrapDialer(directDial, false, time.Second)
	dialPrivate := g.s.outbound.WrapDialer(directDial, true, time.Second)

	// 1. Healthy exit node: public address goes via tsnet, not direct.
	conn, err := dialPublic(t.Context(), "tcp", "api.anthropic.com:443")
	if err != nil {
		t.Fatalf("healthy exit node dial: %v", err)
	}
	conn.Close()
	if tn.dialCount() != 1 || directCalls.Load() != 0 {
		t.Fatalf("expected 1 exit dial and 0 direct, got exit=%d direct=%d", tn.dialCount(), directCalls.Load())
	}
	if st := g.s.exitNodeStatus(); st.ActivePath != OutboundPathExitNode || st.Status != ExitNodeConnected {
		t.Fatalf("status while healthy = %+v", st)
	}

	// 2. Loopback always bypasses exit node (never calls tsnet).
	for _, addr := range []string{"127.0.0.1:11434", "localhost:11434", "sub.localhost:11434", "[::1]:11434"} {
		c, err := dialPrivate(t.Context(), "tcp", addr)
		if err != nil {
			t.Fatalf("loopback %s: %v", addr, err)
		}
		c.Close()
	}
	if tn.dialCount() != 1 || directCalls.Load() != 4 {
		t.Fatalf("loopback bypassed wrongly: exit=%d direct=%d", tn.dialCount(), directCalls.Load())
	}

	// 3. Literal non-public IP rejected when allow_private is false (SSRF guard).
	for _, addr := range []string{"169.254.169.254:80", "10.0.0.1:443", "100.64.0.5:80"} {
		if _, err := dialPublic(t.Context(), "tcp", addr); !errors.Is(err, llm.ErrBlockedAddress) {
			t.Fatalf("SSRF %s: err = %v, want ErrBlockedAddress", addr, err)
		}
	}
	if tn.dialCount() != 1 {
		t.Fatalf("blocked IP should not touch tsnet: exit=%d", tn.dialCount())
	}

	// 4. Exit node dial fails at connect time -> automatic fallback to direct, request succeeds!
	exitFail.Store(true)
	conn, err = dialPublic(t.Context(), "tcp", "api.openai.com:443")
	if err != nil {
		t.Fatalf("expected direct fallback to succeed, got %v", err)
	}
	conn.Close()
	if tn.dialCount() != 2 || directCalls.Load() != 5 {
		t.Fatalf("fallback counts: exit=%d direct=%d", tn.dialCount(), directCalls.Load())
	}
	st := g.s.exitNodeStatus()
	if st.Status != ExitNodeFallbackDirect || st.ActivePath != OutboundPathDirect || !strings.Contains(st.Reason, "exit node dial failed") {
		t.Fatalf("degraded status = %+v", st)
	}

	// 5. During cooldown, subsequent dials go straight to direct without hammering tsnet.
	advance(5 * time.Second)
	conn, err = dialPublic(t.Context(), "tcp", "api.openai.com:443")
	if err != nil {
		t.Fatalf("during cooldown dial: %v", err)
	}
	conn.Close()
	if tn.dialCount() != 2 || directCalls.Load() != 6 {
		t.Fatalf("cooldown should skip tsnet: exit=%d direct=%d", tn.dialCount(), directCalls.Load())
	}

	// 6. After cooldown expires and exit node recovers, next dial probes tsnet and restores exit_node path!
	exitFail.Store(false)
	advance(defaultDialFallbackCooldown + time.Second)
	conn, err = dialPublic(t.Context(), "tcp", "api.openai.com:443")
	if err != nil {
		t.Fatalf("recovery dial: %v", err)
	}
	conn.Close()
	if tn.dialCount() != 3 || directCalls.Load() != 6 {
		t.Fatalf("recovery should dial tsnet: exit=%d direct=%d", tn.dialCount(), directCalls.Load())
	}
	if st := g.s.exitNodeStatus(); st.Status != ExitNodeConnected || st.ActivePath != OutboundPathExitNode {
		t.Fatalf("recovered status = %+v", st)
	}

	// 7. Caller-cancelled context does not fall back to direct or mark degraded.
	exitFail.Store(true)
	cctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := dialPublic(cctx, "tcp", "api.openai.com:443"); err == nil {
		t.Fatal("cancelled dial succeeded")
	}
	if directCalls.Load() != 6 {
		t.Fatalf("cancelled dial should not fall back to direct: direct=%d", directCalls.Load())
	}
	if st := g.s.exitNodeStatus(); st.ActivePath != OutboundPathExitNode {
		t.Fatalf("cancelled dial should not degrade exit node: %+v", st)
	}

	// 8. When both exit node and direct fail (upstream itself unreachable), error is returned honestly
	// without entering degraded cooldown.
	directFail.Store(true)
	if _, err := dialPublic(t.Context(), "tcp", "api.openai.com:443"); err == nil {
		t.Fatal("expected error when both exit and direct fail")
	}
	if st := g.s.exitNodeStatus(); st.ActivePath != OutboundPathExitNode {
		t.Fatalf("upstream-down error should not mark exit node degraded: %+v", st)
	}

	// 9. When tailnet reports exit node offline/unavailable, dial goes straight to direct.
	directFail.Store(false)
	tn.mu.Lock()
	tn.exitStatus = ExitNodeStatus{
		Configured: "auto",
		Status:     ExitNodeFallbackDirect,
		ActivePath: OutboundPathDirect,
		Reason:     "all advertised exit nodes are offline",
	}
	tn.mu.Unlock()
	prevExitCalls := tn.dialCount()
	conn, err = dialPublic(t.Context(), "tcp", "api.openai.com:443")
	if err != nil {
		t.Fatalf("offline exit node direct dial: %v", err)
	}
	conn.Close()
	if tn.dialCount() != prevExitCalls {
		t.Fatalf("offline exit node should not call tsnet.DialContext")
	}
}

// TestExitNodeEndToEndHTTPAndRetryFallback verifies end-to-end LLM requests
// through Server:
//   - routing through the exit node when healthy
//   - closing idle connections when switching exit node off/on
//   - provider-side 500/429 still triggering existing retry/fallback/circuit-breaker logic
func TestExitNodeEndToEndHTTPAndRetryFallback(t *testing.T) {
	mock := mockllm.New()
	var acceptedConns atomic.Int32
	ms := httptest.NewUnstartedServer(mock)
	ms.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			acceptedConns.Add(1)
		}
	}
	ms.Start()
	defer ms.Close()

	// Real TCP dialer to the local mock server, triggered via fakeTailnet.DialContext
	// because the provider uses a non-loopback hostname (upstream.mock.test).
	tn := newFakeTailnet()
	tn.hasExitStatus = true
	tn.exitStatus = ExitNodeStatus{
		Configured: "exit-nyc",
		Status:     ExitNodeConnected,
		ActivePath: OutboundPathExitNode,
		ActiveNode: &ExitNodePeer{ID: "node-nyc", HostName: "exit-nyc", Online: true, Active: true},
	}
	tn.dialFn = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, ms.Listener.Addr().String())
	}

	extra := "\n  - {name: remote, kind: openai_compatible, base_url: \"http://upstream.mock.test/v1\", allow_private: true, keys: [\"value:k\"]}"
	g := newGatewayWith(t, Options{Tailnet: tn}, extra)
	if code, out := g.setTailnet(t, `{"enabled":true,"exit_node":"exit-nyc"}`); code != 200 {
		t.Fatalf("enable exit node: %d %v", code, out)
	}

	// First request goes through fakeTailnet.DialContext -> mock server.
	r1 := g.post(t, "/v1/chat/completions", g.key, chatBody("remote/mock_tokens5", false))
	if r1.StatusCode != 200 {
		t.Fatalf("first request via exit node: %d", r1.StatusCode)
	}
	if tn.dialCount() != 1 || acceptedConns.Load() != 1 {
		t.Fatalf("after first request: exitDials=%d conns=%d", tn.dialCount(), acceptedConns.Load())
	}

	// Second request reuses the keep-alive connection.
	r2 := g.post(t, "/v1/chat/completions", g.key, chatBody("remote/mock_tokens5", false))
	if r2.StatusCode != 200 {
		t.Fatalf("second request: %d", r2.StatusCode)
	}
	if acceptedConns.Load() != 1 {
		t.Fatalf("expected keep-alive reuse, got %d conns", acceptedConns.Load())
	}

	// Switching exit node closes idle connections so the next request dials a fresh socket.
	if code, out := g.setTailnet(t, `{"enabled":true,"exit_node":"exit-lon"}`); code != 200 {
		t.Fatalf("switch exit node: %d %v", code, out)
	}
	r3 := g.post(t, "/v1/chat/completions", g.key, chatBody("remote/mock_tokens5", false))
	if r3.StatusCode != 200 {
		t.Fatalf("request after switch: %d", r3.StatusCode)
	}
	if tn.dialCount() != 2 || acceptedConns.Load() != 2 {
		t.Fatalf("expected fresh connection after switching exit node: exitDials=%d conns=%d", tn.dialCount(), acceptedConns.Load())
	}

	// Provider-side failures (HTTP 503) still trigger existing retries/health accounting
	// without blaming or degrading the exit node.
	rFail := g.post(t, "/v1/chat/completions", g.key, chatBody("remote/mock_fail503", false))
	if rFail.StatusCode != 503 {
		t.Fatalf("provider 503 status = %d, want 503", rFail.StatusCode)
	}
	row := g.rows(t, 4)[0]
	if row.Attempts < 2 || row.Status != 503 {
		t.Fatalf("expected gateway retry on provider 503, got status=%d attempts=%d", row.Status, row.Attempts)
	}
	if st := g.s.exitNodeStatus(); st.ActivePath != OutboundPathExitNode || st.Status != ExitNodeConnected {
		t.Fatalf("provider 500 should not degrade exit node: %+v", st)
	}
}
