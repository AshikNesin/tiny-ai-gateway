package tailnet_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ashiknesin/tiny-ai-gateway/internal/tailnet"
	"github.com/ashiknesin/tiny-ai-gateway/internal/tailnet/tailnettest"
)

func TestLookup(t *testing.T) {
	d := tailnettest.Start(t, "tail1234.ts.net")
	d.Add("100.64.0.1", tailnettest.Node{Name: "laptop.tail1234.ts.net.", User: "me@example.com"})
	d.Add("fd7a:115c:a1e0::1", tailnettest.Node{Name: "phone.tail1234.ts.net.", User: "me@example.com"})
	d.Add("100.64.0.2", tailnettest.Node{Name: "ci.tail1234.ts.net.", User: "me@example.com", Tags: []string{"tag:ci"}})
	d.Add("100.64.0.3", tailnettest.Node{Name: "friend.tail9999.ts.net.", User: "friend@example.com", Sharer: 42})
	d.Add("100.64.0.4", tailnettest.Node{Name: "visitor.tail1234.ts.net.", User: "visitor@example.com", ShareeNode: true})
	d.Add("100.64.0.5", tailnettest.Node{Name: "other.tail9999.ts.net.", User: "x@example.com"})
	c := tailnet.New(d.Socket)
	ctx := context.Background()

	for _, tc := range []struct {
		addr, host, user string
		err              error
	}{
		{"100.64.0.1:5000", "laptop", "me@example.com", nil},
		{"[fd7a:115c:a1e0::1]:5000", "phone", "me@example.com", nil},
		{"[::ffff:100.64.0.1]:5000", "laptop", "me@example.com", nil}, // IPv4 seen on an IPv6 socket
		{"100.64.0.2:5000", "ci", "", nil},                            // tagged: no user
		{"100.64.0.3:5000", "", "", tailnet.ErrShared},                // shared in from another tailnet
		{"100.64.0.4:5000", "", "", tailnet.ErrShared},                // someone we shared a machine with
		{"100.64.0.5:5000", "", "", tailnet.ErrShared},                // another tailnet's name
		{"100.64.0.9:5000", "", "", tailnet.ErrNotPeer},               // no such peer
		{"203.0.113.5:5000", "", "", tailnet.ErrNotPeer},              // the internet
		{"not an address", "", "", tailnet.ErrNotPeer},
	} {
		p, err := c.Lookup(ctx, tc.addr)
		if !errors.Is(err, tc.err) || p.Host != tc.host || p.User != tc.user {
			t.Errorf("%s: got %+v, %v; want %q %q, %v", tc.addr, p, err, tc.host, tc.user, tc.err)
		}
	}
}

func TestLookupCaches(t *testing.T) {
	d := tailnettest.Start(t, "tail1234.ts.net")
	d.Add("100.64.0.1", tailnettest.Node{Name: "laptop.tail1234.ts.net."})
	c := tailnet.New(d.Socket)
	for range 3 {
		if _, err := c.Lookup(context.Background(), "100.64.0.1:1"); err != nil {
			t.Fatal(err)
		}
	}
	// An address outside Tailscale's ranges is refused without asking.
	if _, err := c.Lookup(context.Background(), "203.0.113.5:1"); !errors.Is(err, tailnet.ErrNotPeer) {
		t.Fatal(err)
	}
	if d.Whois != 1 {
		t.Fatalf("whois asked %d times, want 1", d.Whois)
	}
}

func TestDaemonProblems(t *testing.T) {
	c := tailnet.New("/nonexistent/tailscaled.sock")
	if _, err := c.Lookup(context.Background(), "100.64.0.1:1"); !errors.Is(err, tailnet.ErrNoDaemon) {
		t.Fatalf("no daemon: %v", err)
	}
	d := tailnettest.Start(t, "") // running, but not logged in to a tailnet
	if _, err := tailnet.New(d.Socket).Check(context.Background()); !errors.Is(err, tailnet.ErrNoTailnet) {
		t.Fatalf("logged out: %v", err)
	}
}
