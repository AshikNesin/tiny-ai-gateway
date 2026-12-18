// Package tailnettest runs a stand-in for tailscaled's LocalAPI on a Unix
// socket, so tests can check keyless access without a real tailnet.
package tailnettest

import (
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Node is what the fake daemon answers for one tailnet address.
type Node struct {
	Name       string // FQDN with the trailing dot: "laptop.tail1234.ts.net."
	User       string
	Sharer     int64
	ShareeNode bool
	Tags       []string
}

// Daemon is a fake tailscaled.
type Daemon struct {
	Socket string
	Suffix string // the tailnet's MagicDNS suffix; "" = not logged in

	mu     sync.Mutex
	nodes  map[netip.Addr]Node
	Whois  int // whois calls answered, to test caching
	closed bool
}

// Start runs a fake daemon until the test ends. The socket lives in a short
// temporary directory: Unix socket paths are limited to about 100 bytes.
func Start(t *testing.T, suffix string) *Daemon {
	t.Helper()
	dir, err := os.MkdirTemp("", "ts")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	d := &Daemon{Socket: filepath.Join(dir, "s.sock"), Suffix: suffix, nodes: map[netip.Addr]Node{}}
	ln, err := net.Listen("unix", d.Socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: d}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return d
}

// Add makes ip a peer.
func (d *Daemon) Add(ip string, n Node) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.nodes[netip.MustParseAddr(ip)] = n
}

// Remove takes ip out of the tailnet.
func (d *Daemon) Remove(ip string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.nodes, netip.MustParseAddr(ip))
}

func (d *Daemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != "local-tailscaled.sock" {
		http.Error(w, "invalid host", http.StatusForbidden)
		return
	}
	switch r.URL.Path {
	case "/localapi/v0/status":
		state := "Running"
		if d.Suffix == "" {
			state = "NeedsLogin"
		}
		json.NewEncoder(w).Encode(map[string]any{"BackendState": state,
			"CurrentTailnet": map[string]string{"MagicDNSSuffix": d.Suffix}})
	case "/localapi/v0/whois":
		ap, err := netip.ParseAddrPort(r.FormValue("addr"))
		if err != nil {
			http.Error(w, "invalid 'addr' parameter", http.StatusBadRequest)
			return
		}
		d.mu.Lock()
		n, ok := d.nodes[ap.Addr()]
		d.Whois++
		d.mu.Unlock()
		if !ok {
			http.Error(w, "no match for IP:port", http.StatusNotFound)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"Node": map[string]any{"Name": n.Name, "Sharer": n.Sharer, "Tags": n.Tags,
				"Hostinfo": map[string]any{"ShareeNode": n.ShareeNode}},
			"UserProfile": map[string]any{"LoginName": n.User},
		})
	default:
		http.NotFound(w, r)
	}
}
