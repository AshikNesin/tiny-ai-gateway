// Package upstream owns the HTTP clients that talk to providers: one
// connection pool per provider, a dialer that refuses private addresses
// (SSRF protection), and a watchdog that enforces the header, idle and total
// timeouts of a streaming request. See learn/03-streaming-and-sse.md
// and learn/11-performance-and-memory.md.
package upstream

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"syscall"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
)

// ErrBlockedAddress is returned when a provider resolves to a private,
// loopback or link-local address and allow_private is not set.
var ErrBlockedAddress = errors.New("upstream address is not public")

// Pool keeps one *http.Client per provider. Clients survive config reloads
// when the provider's network settings did not change, so warm connections
// are kept.
type Pool struct {
	mu      sync.Mutex
	clients map[string]*http.Client // by poolKey
}

// NewPool returns an empty pool.
func NewPool() *Pool { return &Pool{clients: map[string]*http.Client{}} }

// ClientFor returns the shared client for a provider. It is passed to
// config.Build and only called while a snapshot is built, never on the
// request path.
func (p *Pool) ClientFor(pr *config.Provider) *http.Client {
	key := fmt.Sprintf("%s|%s|%t|%s", pr.Name, pr.BaseURL, pr.AllowPrivate, pr.Timeouts.Connect)
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := p.clients[key]; c != nil {
		return c
	}
	c := NewClient(pr.AllowPrivate, pr.Timeouts.Connect)
	p.clients[key] = c
	return c
}

// Keep drops the clients that snapshot s does not use, after a reload
// changed a provider's network settings or removed it. Their idle
// connections are closed; requests still running on them finish.
func (p *Pool) Keep(s *config.Snapshot) {
	used := map[*http.Client]bool{}
	for _, pr := range s.Providers {
		used[pr.Client] = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, c := range p.clients {
		if !used[c] {
			c.CloseIdleConnections()
			delete(p.clients, k)
		}
	}
}

// Len returns how many clients the pool holds.
func (p *Pool) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.clients)
}

// NewClient builds a client with its own connection pool.
//
// There is deliberately no http.Client.Timeout: it would cut a healthy
// ten-minute stream. The watchdog in watch.go enforces timeouts instead.
func NewClient(allowPrivate bool, connectTimeout time.Duration) *http.Client {
	if connectTimeout <= 0 {
		connectTimeout = 10 * time.Second
	}
	d := &net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}
	if !allowPrivate {
		d.Control = blockPrivate
	}
	tr := &http.Transport{
		Proxy:                 nil, // never let HTTP_PROXY redirect provider traffic
		DialContext:           d.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          1024,
		MaxIdleConnsPerHost:   256, // the default (2) forces a new TLS handshake under load
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   connectTimeout,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true, // pass bytes through; never decompress on the hot path
	}
	return &http.Client{
		Transport: tr,
		// Never follow redirects: a redirect to an internal host would
		// bypass the address check, and providers do not redirect APIs.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// blockPrivate runs after DNS resolution, on the exact IP about to be
// dialed, so DNS tricks (a public name resolving to 127.0.0.1) are caught.
func blockPrivate(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	if !IsPublic(ip) {
		return fmt.Errorf("%w: %s", ErrBlockedAddress, ip)
	}
	return nil
}

var (
	cgnat     = netip.MustParsePrefix("100.64.0.0/10")
	thisNet   = netip.MustParsePrefix("0.0.0.0/8")
	benchmark = netip.MustParsePrefix("198.18.0.0/15")
)

// IsPublic reports whether ip is a normal internet address.
func IsPublic(ip netip.Addr) bool {
	ip = ip.Unmap() // ::ffff:127.0.0.1 is 127.0.0.1
	switch {
	case !ip.IsValid(), ip.IsLoopback(), ip.IsPrivate(), ip.IsLinkLocalUnicast(),
		ip.IsLinkLocalMulticast(), ip.IsInterfaceLocalMulticast(), ip.IsMulticast(),
		ip.IsUnspecified(), cgnat.Contains(ip), thisNet.Contains(ip), benchmark.Contains(ip):
		return false
	}
	return true
}
