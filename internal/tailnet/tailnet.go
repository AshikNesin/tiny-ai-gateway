// Package tailnet answers one question for keyless access (ADR-0043): is
// this connection from a machine in the gateway's own tailnet?
//
// Tailscale runs a daemon, tailscaled, on every machine in a tailnet. The
// daemon knows every peer, and it serves a small HTTP API (the LocalAPI) on
// a Unix socket that only programs on the same machine can reach. Its
// whois call takes the address a connection came from and names the machine
// and user behind it, or says it knows no such peer.
//
// The daemon checks every packet it delivers against the sending machine's
// WireGuard key, so a peer cannot borrow another's address. A whois answer
// is therefore proof of who sent the request, as long as the connection
// reached the gateway directly over the tailnet. See
// learn/16-tailnet-access.md.
package tailnet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

// DefaultSocket is where tailscaled listens on Linux.
const DefaultSocket = "/var/run/tailscale/tailscaled.sock"

// Errors from Lookup. None of them may let a request in.
var (
	ErrNotPeer   = errors.New("not a machine in this gateway's tailnet")
	ErrShared    = errors.New("a machine shared in from another tailnet")
	ErrNoDaemon  = errors.New("cannot reach tailscaled")
	ErrNoTailnet = errors.New("this gateway's machine is not in a tailnet")
)

// Tailscale gives machines addresses only from these ranges: the CGNAT
// range for IPv4 and its own IPv6 prefix. Anything else is not a tailnet
// machine, whatever tailscaled would say.
var ranges = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}

// InRange reports whether ip is in Tailscale's address ranges. Being in
// range proves nothing (other networks use the CGNAT range too); it only
// saves asking tailscaled about addresses that cannot be its peers.
func InRange(ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, p := range ranges {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// Peer is the machine and user a connection came from.
type Peer struct {
	Host string // machine name, without the tailnet suffix: "laptop"
	User string // login name of the machine's owner; empty for a tagged machine
}

// Client asks tailscaled about connections. Its zero value is not usable;
// use New.
type Client struct {
	socket string
	hc     *http.Client
	now    func() time.Time

	mu     sync.Mutex
	suffix string    // this tailnet's MagicDNS suffix, "tail1234.ts.net"
	suffAt time.Time // when suffix was read
	cache  map[netip.Addr]cached
}

type cached struct {
	peer Peer
	err  error
	at   time.Time
}

// How long answers are kept. A machine removed from the tailnet can still
// get in for up to peerTTL; a short TTL keeps the daemon off the hot path
// without making that window long.
const (
	peerTTL   = 30 * time.Second
	suffixTTL = 5 * time.Minute
	maxCache  = 1024 // entries; the cache is emptied when it fills
	timeout   = 2 * time.Second
)

// New returns a client for the daemon listening on socket.
func New(socket string) *Client {
	d := net.Dialer{Timeout: timeout}
	return &Client{
		socket: socket,
		hc: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return d.DialContext(ctx, "unix", socket)
				},
				MaxIdleConns: 4,
			},
		},
		now:   time.Now,
		cache: map[netip.Addr]cached{},
	}
}

// Socket returns the socket path the client uses.
func (c *Client) Socket() string { return c.socket }

// Lookup names the machine behind a connection's remote address (the
// "ip:port" of http.Request.RemoteAddr). It succeeds only for a machine
// that belongs to the gateway's own tailnet: a machine shared in from
// another tailnet is refused, even though it can reach the gateway.
func (c *Client) Lookup(ctx context.Context, remoteAddr string) (Peer, error) {
	ap, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return Peer{}, ErrNotPeer
	}
	ip := ap.Addr().Unmap()
	if !InRange(ip) {
		return Peer{}, ErrNotPeer // not a Tailscale address: no need to ask
	}
	ap = netip.AddrPortFrom(ip, ap.Port())
	now := c.now()
	c.mu.Lock()
	if e, ok := c.cache[ip]; ok && now.Sub(e.at) < peerTTL {
		c.mu.Unlock()
		return e.peer, e.err
	}
	c.mu.Unlock()

	suffix, err := c.tailnetSuffix(ctx)
	if err != nil {
		return Peer{}, err
	}
	p, err := c.whois(ctx, ap, suffix)
	if errors.Is(err, ErrNoDaemon) {
		return p, err // not the peer's fault: ask again next time
	}
	c.mu.Lock()
	if len(c.cache) >= maxCache {
		clear(c.cache)
	}
	c.cache[ip] = cached{p, err, now}
	c.mu.Unlock()
	return p, err
}

// whoisResponse is the part of the LocalAPI's apitype.WhoIsResponse the
// gateway reads.
type whoisResponse struct {
	Node *struct {
		Name     string // FQDN with a trailing dot: "laptop.tail1234.ts.net."
		Sharer   int64  // set when another tailnet shared this machine in
		Tags     []string
		Hostinfo struct {
			// ShareeNode: the machine belongs to someone this tailnet
			// shared a machine with. It is in the peer list only so it
			// can connect to the shared machine.
			ShareeNode bool
		}
	}
	UserProfile *struct {
		LoginName string
	}
}

func (c *Client) whois(ctx context.Context, ap netip.AddrPort, suffix string) (Peer, error) {
	var res whoisResponse
	status, err := c.get(ctx, "/localapi/v0/whois?addr="+url.QueryEscape(ap.String()), &res)
	if err != nil {
		return Peer{}, err
	}
	if status == http.StatusNotFound || res.Node == nil {
		return Peer{}, ErrNotPeer
	}
	n := res.Node
	if n.Sharer != 0 || n.Hostinfo.ShareeNode {
		return Peer{}, ErrShared
	}
	host, ok := strings.CutSuffix(strings.TrimSuffix(n.Name, "."), "."+suffix)
	if !ok || host == "" {
		return Peer{}, ErrShared // named under another tailnet's domain
	}
	p := Peer{Host: host}
	if res.UserProfile != nil && len(n.Tags) == 0 {
		p.User = res.UserProfile.LoginName
	}
	return p, nil
}

// statusResponse is the part of ipnstate.Status the gateway reads.
type statusResponse struct {
	BackendState   string
	CurrentTailnet *struct {
		MagicDNSSuffix string
	}
}

// tailnetSuffix returns the tailnet's MagicDNS suffix, which every one of
// its machine names ends in. It tells this tailnet's machines from machines
// of other tailnets.
func (c *Client) tailnetSuffix(ctx context.Context) (string, error) {
	now := c.now()
	c.mu.Lock()
	if c.suffix != "" && now.Sub(c.suffAt) < suffixTTL {
		defer c.mu.Unlock()
		return c.suffix, nil
	}
	c.mu.Unlock()
	var st statusResponse
	if _, err := c.get(ctx, "/localapi/v0/status?peers=false", &st); err != nil {
		return "", err
	}
	if st.BackendState != "Running" || st.CurrentTailnet == nil || st.CurrentTailnet.MagicDNSSuffix == "" {
		return "", ErrNoTailnet
	}
	c.mu.Lock()
	c.suffix, c.suffAt = st.CurrentTailnet.MagicDNSSuffix, now
	c.mu.Unlock()
	return st.CurrentTailnet.MagicDNSSuffix, nil
}

// Check reports whether the daemon answers and this machine is in a
// tailnet, for the startup log and the admin page.
func (c *Client) Check(ctx context.Context) (suffix string, err error) {
	return c.tailnetSuffix(ctx)
}

// get calls the LocalAPI and decodes a 200 answer into out. The host name
// must be "local-tailscaled.sock": the daemon refuses others, which stops a
// web page from reaching the API through DNS rebinding.
func (c *Client) get(ctx context.Context, path string, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://local-tailscaled.sock"+path, nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%w at %s: %v", ErrNoDaemon, c.socket, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, fmt.Errorf("%w at %s: %v", ErrNoDaemon, c.socket, err)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return resp.StatusCode, nil
	case resp.StatusCode != http.StatusOK:
		return resp.StatusCode, fmt.Errorf("%w at %s: %s: %s", ErrNoDaemon, c.socket, resp.Status, strings.TrimSpace(string(body)))
	}
	if err := json.Unmarshal(body, out); err != nil {
		return resp.StatusCode, fmt.Errorf("%w at %s: unexpected answer: %v", ErrNoDaemon, c.socket, err)
	}
	return resp.StatusCode, nil
}
