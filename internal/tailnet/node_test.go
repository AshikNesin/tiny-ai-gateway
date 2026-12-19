package tailnet

import (
	"net/netip"
	"testing"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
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

// A node that was never started is off and answers no WhoIs.
func TestNodeOff(t *testing.T) {
	n := New(Options{Hostname: "h", Dir: t.TempDir()})
	if st := n.Status(); st.State != "off" {
		t.Fatalf("status = %+v", st)
	}
	if _, err := n.WhoIs(t.Context(), "100.64.0.5:1"); err == nil {
		t.Fatal("WhoIs on a stopped node")
	}
	n.Close()
}
