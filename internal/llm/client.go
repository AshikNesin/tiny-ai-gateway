package llm

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// ErrBlockedAddress is returned when a provider resolves to a private,
// loopback or link-local address and allow_private is not set.
var ErrBlockedAddress = errors.New("upstream address is not public")

// DialContextFunc dials a network address, matching net.Dialer.DialContext.
type DialContextFunc func(ctx context.Context, network, address string) (net.Conn, error)

// DialWrapper wraps a provider's direct dialer (for example, to route
// outbound traffic through a Tailscale exit node with fallback to direct).
type DialWrapper func(direct DialContextFunc, allowPrivate bool, connectTimeout time.Duration) DialContextFunc

// NewClient builds a client with its own connection pool.
//
// There is deliberately no http.Client.Timeout: it would cut a healthy
// ten-minute stream. The watchdog in watch.go enforces timeouts instead.
func NewClient(allowPrivate bool, connectTimeout time.Duration) *http.Client {
	return NewClientWithDialer(allowPrivate, connectTimeout, nil)
}

// NewClientWithDialer builds a client like NewClient, letting wrap customize
// how connections are dialed. When wrap is nil, the direct dialer is used as-is.
func NewClientWithDialer(allowPrivate bool, connectTimeout time.Duration, wrap DialWrapper) *http.Client {
	if connectTimeout <= 0 {
		connectTimeout = 10 * time.Second
	}
	d := &net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}
	if !allowPrivate {
		d.Control = blockPrivate
	}
	dial := d.DialContext
	if wrap != nil {
		dial = wrap(dial, allowPrivate, connectTimeout)
	}
	tr := &http.Transport{
		Proxy:                 nil, // never let HTTP_PROXY redirect provider traffic
		DialContext:           dial,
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
