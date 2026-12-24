// Package tailnet runs the gateway as a node of the owner's tailnet with
// tsnet (ADR-0044): its own machine on the tailnet, with its own state
// directory, so nothing depends on a tailscaled running on the host. It
// serves the gateway's handler on the tailnet at http://NAME/ (port 80)
// and, when the tailnet has HTTPS certificates turned on, at
// https://NAME.TAILNET.ts.net/ (port 443), and answers WhoIs so the
// gateway can let the tailnet's own machines in without a key (ADR-0045).
package tailnet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tsnet"

	"github.com/ashiknesin/tiny-ai-gateway/internal/gateway"
)

// Options configure a Node.
type Options struct {
	Hostname string // the machine name on the tailnet, e.g. tiny-ai-gateway
	Dir      string // tsnet's state: the node key and certificates; keep it on the volume
	// Handler is served on the tailnet. It is wrapped with
	// gateway.ViaTailnet, which marks requests as having come that way.
	Handler http.Handler
	// AuthKey joins the tailnet without a browser. Empty: TS_AUTHKEY, or
	// a login URL in the log and on Settings > Tailnet.
	AuthKey string
}

// Node is the gateway's tailnet node. It starts and stops on demand
// (SetEnabled), so the admin page can turn it on and off.
type Node struct {
	o Options

	toggle sync.Mutex // one start or stop at a time
	mu     sync.Mutex // guards the fields below
	srv    *tsnet.Server
	lc     *local.Client
	cancel context.CancelFunc
	done   chan struct{}
	st     gateway.TailnetStatus // what is known; refreshed while not running
}

// New makes a Node that is off.
func New(o Options) *Node {
	if os.Getenv("TS_NO_LOGS_NO_SUPPORT") == "" {
		// tsnet uploads its debug logs to Tailscale unless told not to.
		// The gateway keeps everything on the owner's machines.
		os.Setenv("TS_NO_LOGS_NO_SUPPORT", "true")
	}
	return &Node{o: o, st: gateway.TailnetStatus{State: "off", Hostname: o.Hostname}}
}

// SetEnabled starts or stops the node. It returns at once; the node comes
// up in the background (a first start may wait for a login).
func (n *Node) SetEnabled(on bool) {
	n.toggle.Lock()
	defer n.toggle.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case on && n.srv == nil:
		n.start()
	case !on && n.srv != nil:
		n.stop()
	}
}

// Close stops the node, if it runs.
func (n *Node) Close() { n.SetEnabled(false) }

func (n *Node) start() {
	if err := os.MkdirAll(n.o.Dir, 0o700); err != nil {
		n.st = gateway.TailnetStatus{State: "error", Hostname: n.o.Hostname, Error: err.Error()}
		slog.Error("tailnet: cannot create the state directory", "dir", n.o.Dir, "err", err)
		return
	}
	n.srv = &tsnet.Server{
		Hostname: n.o.Hostname,
		Dir:      n.o.Dir,
		AuthKey:  n.o.AuthKey,
		// What tsnet says for a person to read: the login URL, mostly.
		UserLogf: func(format string, args ...any) {
			slog.Info("tailnet: " + strings.TrimSpace(fmt.Sprintf(format, args...)))
		},
		Logf: func(string, ...any) {}, // the backend's debug log is very chatty
	}
	n.st = gateway.TailnetStatus{State: "starting", Hostname: n.o.Hostname}
	ctx, cancel := context.WithCancel(context.Background())
	n.cancel, n.done = cancel, make(chan struct{})
	go n.run(ctx, n.srv, n.done)
}

func (n *Node) stop() {
	n.cancel()
	srv, done := n.srv, n.done
	n.srv, n.lc = nil, nil
	n.st = gateway.TailnetStatus{State: "off", Hostname: n.o.Hostname}
	n.mu.Unlock()
	srv.Close()
	<-done
	n.mu.Lock()
	slog.Info("tailnet: node stopped")
}

// run brings the node up and serves until ctx is done.
func (n *Node) run(ctx context.Context, srv *tsnet.Server, done chan struct{}) {
	defer close(done)
	h := gateway.ViaTailnet(n.o.Handler)
	var servers []*http.Server
	defer func() {
		for _, hs := range servers {
			hs.Close()
		}
	}()
	serve := func(ln net.Listener) {
		hs := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second, MaxHeaderBytes: 64 << 10}
		servers = append(servers, hs)
		go hs.Serve(ln)
	}
	fail := func(what string, err error) {
		if ctx.Err() != nil {
			return
		}
		slog.Error("tailnet: "+what, "err", err)
		n.set(ctx, func(st *gateway.TailnetStatus) { st.State, st.Error = "error", what+": "+err.Error() })
	}

	ln, err := srv.Listen("tcp", ":80") // starts the node
	if err != nil {
		fail("cannot listen on the tailnet", err)
		return
	}
	serve(ln)
	lc, err := srv.LocalClient()
	if err != nil {
		fail("no local client", err)
		return
	}
	n.mu.Lock()
	if ctx.Err() == nil {
		n.lc = lc
	}
	n.mu.Unlock()

	st, err := srv.Up(ctx) // waits for a login, if one is needed
	if err != nil {
		fail("could not join the tailnet", err)
		return
	}
	n.set(ctx, func(s *gateway.TailnetStatus) { *s = statusOf(st, n.o.Hostname) })
	cur := n.Status()
	slog.Info("tailnet: node up", "name", cur.Name, "tailnet", cur.Tailnet, "ips", strings.Join(cur.IPs, " "))

	if len(st.CertDomains) > 0 && st.CurrentTailnet != nil && st.CurrentTailnet.MagicDNSEnabled {
		tln, err := srv.ListenTLS("tcp", ":443")
		if err != nil {
			slog.Warn("tailnet: no https on :443", "err", err)
		} else {
			serve(tln)
			n.set(ctx, func(s *gateway.TailnetStatus) { s.HTTPS = true })
			slog.Info("tailnet: serving https://" + st.CertDomains[0] + "/")
		}
	} else {
		slog.Info("tailnet: serving http://" + n.o.Hostname + "/ (turn on HTTPS certificates in the Tailscale admin console for https)")
	}
	<-ctx.Done()
}

// set changes the cached status unless the node was stopped meanwhile.
func (n *Node) set(ctx context.Context, f func(*gateway.TailnetStatus)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if ctx.Err() == nil {
		f(&n.st)
	}
}

// statusOf reads what Settings > Tailnet shows from tsnet's status.
func statusOf(st *ipnstate.Status, hostname string) gateway.TailnetStatus {
	out := gateway.TailnetStatus{Hostname: hostname, LoginURL: st.AuthURL}
	switch st.BackendState {
	case "Running":
		out.State = "running"
	case "NeedsLogin", "NeedsMachineAuth":
		out.State = "needs_login"
	default:
		out.State = "starting"
	}
	if t := st.CurrentTailnet; t != nil {
		out.Tailnet, out.MagicDNSSuffix = t.Name, t.MagicDNSSuffix
	}
	if st.Self != nil {
		out.Name = strings.TrimSuffix(st.Self.DNSName, ".")
	}
	for _, ip := range st.TailscaleIPs {
		out.IPs = append(out.IPs, ip.String())
	}
	return out
}

// Status is the node's state. While it is not yet running it asks tsnet,
// so a login URL shows up as soon as there is one.
func (n *Node) Status() gateway.TailnetStatus {
	n.mu.Lock()
	st, lc := n.st, n.lc
	n.mu.Unlock()
	if lc == nil || st.State == "running" || st.State == "error" {
		return st
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if s, err := lc.StatusWithoutPeers(ctx); err == nil {
		fresh := statusOf(s, n.o.Hostname)
		fresh.HTTPS = st.HTTPS
		if fresh.State == "running" {
			fresh.State = "starting" // run() says running once it serves
		}
		return fresh
	}
	return st
}

// WhoIs says which machine a remote address on the tailnet belongs to.
func (n *Node) WhoIs(ctx context.Context, remoteAddr string) (gateway.TailnetPeer, error) {
	n.mu.Lock()
	lc := n.lc
	n.mu.Unlock()
	if lc == nil {
		return gateway.TailnetPeer{}, errors.New("the tailnet node is not running")
	}
	who, err := lc.WhoIs(ctx, remoteAddr)
	if err != nil {
		return gateway.TailnetPeer{}, err
	}
	return peerOf(who)
}

// peerOf reads the caller out of a WhoIs answer.
func peerOf(who *apitype.WhoIsResponse) (gateway.TailnetPeer, error) {
	if who == nil || who.Node == nil {
		return gateway.TailnetPeer{}, errors.New("no machine at that address")
	}
	name := who.Node.Name
	if name == "" {
		name = who.Node.ComputedName
	}
	if name == "" && who.Node.Hostinfo.Valid() {
		name = who.Node.Hostinfo.Hostname()
	}
	p := gateway.TailnetPeer{
		Name:   name,
		Tagged: who.Node.IsTagged(),
		// A machine shared in from another tailnet: its owner is someone
		// else (Sharer), or it is in the map only because its owner was
		// given access to a share (ShareeNode).
		Shared: who.Node.Sharer != 0 || (who.Node.Hostinfo.Valid() && who.Node.Hostinfo.ShareeNode()),
	}
	if who.UserProfile != nil && !p.Tagged {
		p.Login = who.UserProfile.LoginName
	}
	return p, nil
}
