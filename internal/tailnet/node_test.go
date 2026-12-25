package tailnet

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"

	"github.com/ashiknesin/tiny-ai-gateway/internal/gateway"
)

func TestPeerOf(t *testing.T) {
	user := &tailcfg.UserProfile{LoginName: "owner@example.com"}
	own := &tailcfg.Node{Name: "laptop.tail1234.ts.net.", Hostinfo: (&tailcfg.Hostinfo{}).View()}
	tagged := &tailcfg.Node{Name: "ci.tail1234.ts.net.", Tags: []string{"tag:ci"}}
	sharedIn := &tailcfg.Node{Name: "friend.tail9999.ts.net.", Sharer: 42}
	sharee := &tailcfg.Node{Name: "x.tail1234.ts.net.", Hostinfo: (&tailcfg.Hostinfo{ShareeNode: true}).View()}

	if p, err := peerOf(&apitype.WhoIsResponse{Node: own, UserProfile: user}); err != nil || p.Shared || p.Tagged || p.Login != "owner@example.com" || p.Name != own.Name {
		t.Fatalf("own machine: %+v %v", p, err)
	}
	if p, _ := peerOf(&apitype.WhoIsResponse{Node: tagged, UserProfile: user}); !p.Tagged || p.Login != "" || p.Shared {
		t.Fatalf("tagged machine: %+v", p)
	}
	if p, _ := peerOf(&apitype.WhoIsResponse{Node: sharedIn, UserProfile: user}); !p.Shared {
		t.Fatalf("shared-in machine: %+v", p)
	}
	if p, _ := peerOf(&apitype.WhoIsResponse{Node: sharee, UserProfile: user}); !p.Shared {
		t.Fatalf("sharee machine: %+v", p)
	}
	if _, err := peerOf(&apitype.WhoIsResponse{}); err == nil {
		t.Fatal("no node: no error")
	}
}

func TestStatusOf(t *testing.T) {
	st := &ipnstate.Status{
		BackendState:   "Running",
		TailscaleIPs:   []netip.Addr{netip.MustParseAddr("100.64.0.1")},
		Self:           &ipnstate.PeerStatus{DNSName: "tiny-ai-gateway.tail1234.ts.net.", PublicKey: key.NewNode().Public()},
		CurrentTailnet: &ipnstate.TailnetStatus{Name: "example.com", MagicDNSSuffix: "tail1234.ts.net", MagicDNSEnabled: true},
	}
	got := statusOf(st, "tiny-ai-gateway")
	if got.State != "running" || got.Name != "tiny-ai-gateway.tail1234.ts.net" || got.MagicDNSSuffix != "tail1234.ts.net" || len(got.IPs) != 1 {
		t.Fatalf("running: %+v", got)
	}
	if got := statusOf(&ipnstate.Status{BackendState: "NeedsLogin", AuthURL: "https://login.tailscale.com/a/xyz"}, "h"); got.State != "needs_login" || got.LoginURL == "" {
		t.Fatalf("needs login: %+v", got)
	}
}

// A node that was never started is off and answers no WhoIs or DialContext.
func TestNodeOff(t *testing.T) {
	n := New(Options{Hostname: "h", Dir: t.TempDir()})
	if st := n.Status(); st.State != "off" {
		t.Fatalf("status = %+v", st)
	}
	if _, err := n.WhoIs(t.Context(), "100.64.0.5:1"); err == nil {
		t.Fatal("WhoIs on a stopped node")
	}
	if _, err := n.DialContext(t.Context(), "tcp", "203.0.113.1:443"); err == nil {
		t.Fatal("DialContext on a stopped node succeeded")
	}
	// Exit node configured while node is off reports fallback_direct cleanly.
	n.SetExitNode("auto")
	es := n.ExitNodeStatus()
	if es.Status != gateway.ExitNodeFallbackDirect || es.ActivePath != gateway.OutboundPathDirect || !strings.Contains(es.Reason, "off") {
		t.Fatalf("exit node status while off = %+v", es)
	}
	n.SetExitNode("")
	if es := n.ExitNodeStatus(); es.Status != gateway.ExitNodeDisabled || es.ActivePath != gateway.OutboundPathDirect {
		t.Fatalf("exit node status when disabled = %+v", es)
	}
	n.Close()
}

func sampleExitPeers() []gateway.ExitNodePeer {
	st := &ipnstate.Status{
		BackendState: "Running",
		Peer: map[key.NodePublic]*ipnstate.PeerStatus{
			key.NewNode().Public(): {
				ID:             "node-regular",
				HostName:       "laptop",
				DNSName:        "laptop.tail1234.ts.net.",
				TailscaleIPs:   []netip.Addr{netip.MustParseAddr("100.64.0.5")},
				Online:         true,
				ExitNodeOption: false, // not an exit node
			},
			key.NewNode().Public(): {
				ID:             "node-b",
				HostName:       "exit-us",
				DNSName:        "exit-us.tail1234.ts.net.",
				TailscaleIPs:   []netip.Addr{netip.MustParseAddr("100.64.0.20"), netip.MustParseAddr("fd7a:115c:a1e0::20")},
				Online:         true,
				ExitNodeOption: true,
			},
			key.NewNode().Public(): {
				ID:             "node-a",
				HostName:       "Home-Pi",
				DNSName:        "exit-eu.tail1234.ts.net.",
				TailscaleIPs:   []netip.Addr{netip.MustParseAddr("100.64.0.10")},
				Online:         true,
				ExitNodeOption: true,
			},
			key.NewNode().Public(): {
				ID:             "node-off",
				HostName:       "exit-off",
				DNSName:        "exit-off.tail1234.ts.net.",
				TailscaleIPs:   []netip.Addr{netip.MustParseAddr("100.64.0.30")},
				Online:         false,
				ExitNodeOption: true,
			},
		},
	}
	return exitNodePeers(st)
}

func TestExitNodePeersSortingAndFiltering(t *testing.T) {
	peers := sampleExitPeers()
	if len(peers) != 3 {
		t.Fatalf("got %d exit peers, want 3: %+v", len(peers), peers)
	}
	// Online peers sorted alphabetically first, then offline peers.
	if peers[0].ID != "node-a" || peers[1].ID != "node-b" || peers[2].ID != "node-off" {
		t.Fatalf("unexpected order: %+v", peers)
	}
	if peers[0].DNSName != "exit-eu.tail1234.ts.net" {
		t.Fatalf("trailing dot not trimmed: %q", peers[0].DNSName)
	}
}

func TestSelectExitNode(t *testing.T) {
	peers := sampleExitPeers()

	cases := []struct {
		name      string
		peers     []gateway.ExitNodePeer
		selector  string
		currentID string
		wantID    string
		wantOff   bool
		wantErr   string
	}{
		{name: "disabled", peers: peers, selector: "", wantID: ""},
		{name: "auto picks first online", peers: peers, selector: "auto", wantID: "node-a"},
		{name: "auto:any", peers: peers, selector: "AUTO:ANY", wantID: "node-a"},
		{name: "true alias", peers: peers, selector: "true", wantID: "node-a"},
		{name: "auto sticky to current online", peers: peers, selector: "auto", currentID: "node-b", wantID: "node-b"},
		{name: "auto switches when current offline", peers: peers, selector: "auto", currentID: "node-off", wantID: "node-a"},
		{name: "auto no peers", peers: nil, selector: "auto", wantErr: "no advertised exit nodes"},
		{name: "auto all offline", peers: peers[2:], selector: "auto", wantErr: "offline"},
		{name: "hostname case-insensitive", peers: peers, selector: "home-pi", wantID: "node-a"},
		{name: "magicdns short label", peers: peers, selector: "exit-eu", wantID: "node-a"},
		{name: "magicdns full without dot", peers: peers, selector: "exit-us.tail1234.ts.net", wantID: "node-b"},
		{name: "magicdns full with dot", peers: peers, selector: "EXIT-US.tail1234.ts.net.", wantID: "node-b"},
		{name: "ipv4", peers: peers, selector: "100.64.0.20", wantID: "node-b"},
		{name: "ipv6", peers: peers, selector: "fd7a:115c:a1e0::20", wantID: "node-b"},
		{name: "stable node id", peers: peers, selector: "node-b", wantID: "node-b"},
		{name: "offline peer", peers: peers, selector: "exit-off", wantID: "node-off", wantOff: true, wantErr: "offline"},
		{name: "not found", peers: peers, selector: "missing-node", wantErr: "not found"},
		{name: "not found empty tailnet", peers: nil, selector: "missing-node", wantErr: "no advertised exit nodes"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := selectExitNode(tc.peers, tc.selector, tc.currentID)
			if tc.wantID == "" {
				if got != nil {
					t.Fatalf("got peer %+v, want nil", got)
				}
			} else {
				if got == nil || got.ID != tc.wantID {
					t.Fatalf("got peer %+v, want ID %q (reason=%q)", got, tc.wantID, reason)
				}
				if tc.wantOff && got.Online {
					t.Fatalf("expected offline peer, got %+v", got)
				}
				if !tc.wantOff && !got.Online {
					t.Fatalf("expected online peer, got %+v", got)
				}
			}
			if tc.wantErr == "" && reason != "" {
				t.Fatalf("unexpected reason %q", reason)
			}
			if tc.wantErr != "" && !strings.Contains(reason, tc.wantErr) {
				t.Fatalf("reason %q does not contain %q", reason, tc.wantErr)
			}
		})
	}
}

type fakeExitClient struct {
	status    *ipnstate.Status
	statusErr error
	editErr   error
	edits     []*ipn.MaskedPrefs
}

func (f *fakeExitClient) Status(context.Context) (*ipnstate.Status, error) {
	return f.status, f.statusErr
}

func (f *fakeExitClient) EditPrefs(_ context.Context, mp *ipn.MaskedPrefs) (*ipn.Prefs, error) {
	f.edits = append(f.edits, mp)
	if f.editErr != nil {
		return nil, f.editErr
	}
	if f.status != nil {
		if mp.ExitNodeID == "" {
			f.status.ExitNodeStatus = nil
		} else {
			f.status.ExitNodeStatus = &ipnstate.ExitNodeStatus{ID: mp.ExitNodeID, Online: true}
		}
	}
	return &mp.Prefs, nil
}

func TestReconcileExitNodeLifecycle(t *testing.T) {
	n := New(Options{Hostname: "gw", Dir: t.TempDir()})
	n.mu.Lock()
	n.st.State = "running"
	n.exitSelector = "exit-us"
	n.mu.Unlock()

	routeChanges := 0
	n.SetOnRouteChange(func() { routeChanges++ })

	peerKey := key.NewNode().Public()
	peer := &ipnstate.PeerStatus{
		ID:             "node-us",
		HostName:       "exit-us",
		DNSName:        "exit-us.tail1234.ts.net.",
		TailscaleIPs:   []netip.Addr{netip.MustParseAddr("100.64.0.20")},
		Online:         true,
		ExitNodeOption: true,
	}
	fc := &fakeExitClient{
		status: &ipnstate.Status{
			BackendState: "Running",
			Peer:         map[key.NodePublic]*ipnstate.PeerStatus{peerKey: peer},
		},
	}

	// 1. Peer is online: applies ExitNodeID via EditPrefs and switches to exit_node.
	n.reconcileExitNode(t.Context(), fc)
	es := n.ExitNodeStatus()
	if es.Status != gateway.ExitNodeConnected || es.ActivePath != gateway.OutboundPathExitNode || es.ActiveNode == nil || es.ActiveNode.ID != "node-us" {
		t.Fatalf("connected state = %+v", es)
	}
	if len(fc.edits) != 1 || fc.edits[0].ExitNodeID != "node-us" || !fc.edits[0].ExitNodeIDSet || !fc.edits[0].ExitNodeIPSet || !fc.edits[0].AutoExitNodeSet {
		t.Fatalf("unexpected EditPrefs call: %+v", fc.edits)
	}
	if routeChanges != 1 {
		t.Fatalf("routeChanges = %d, want 1", routeChanges)
	}

	// 2. Peer goes offline: clears ExitNodeID so tsnet doesn't blackhole, falls back to direct.
	peer.Online = false
	n.reconcileExitNode(t.Context(), fc)
	es = n.ExitNodeStatus()
	if es.Status != gateway.ExitNodeFallbackDirect || es.ActivePath != gateway.OutboundPathDirect || !strings.Contains(es.Reason, "offline") {
		t.Fatalf("offline fallback state = %+v", es)
	}
	if len(fc.edits) != 2 || fc.edits[1].ExitNodeID != "" {
		t.Fatalf("expected EditPrefs to clear ExitNodeID: %+v", fc.edits)
	}
	if routeChanges != 2 {
		t.Fatalf("routeChanges = %d, want 2", routeChanges)
	}

	// 3. Peer comes back online, but EditPrefs fails: stays on direct with error reason.
	peer.Online = true
	fc.editErr = errors.New("permission denied")
	n.reconcileExitNode(t.Context(), fc)
	es = n.ExitNodeStatus()
	if es.Status != gateway.ExitNodeFallbackDirect || es.ActivePath != gateway.OutboundPathDirect || !strings.Contains(es.Reason, "permission denied") {
		t.Fatalf("edit error state = %+v", es)
	}

	// 4. EditPrefs succeeds again: recovers back to exit_node.
	fc.editErr = nil
	n.reconcileExitNode(t.Context(), fc)
	es = n.ExitNodeStatus()
	if es.Status != gateway.ExitNodeConnected || es.ActivePath != gateway.OutboundPathExitNode {
		t.Fatalf("recovered state = %+v", es)
	}
	if routeChanges != 3 {
		t.Fatalf("routeChanges = %d, want 3", routeChanges)
	}

	// 5. Disabled (""): clears ExitNodeID and reports disabled while keeping discovered peers.
	n.mu.Lock()
	n.exitSelector = ""
	n.mu.Unlock()
	n.reconcileExitNode(t.Context(), fc)
	es = n.ExitNodeStatus()
	if es.Status != gateway.ExitNodeDisabled || es.ActivePath != gateway.OutboundPathDirect || len(es.Available) != 1 {
		t.Fatalf("disabled state = %+v", es)
	}
	if fc.edits[len(fc.edits)-1].ExitNodeID != "" {
		t.Fatalf("expected clear edit, got %+v", fc.edits[len(fc.edits)-1])
	}
}
