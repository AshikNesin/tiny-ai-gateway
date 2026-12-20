package api

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ClientAddress is the client's IP address (groot's clientAddress): the
// TCP peer, unless the peer is a trusted proxy, in which case the
// rightmost address of X-Forwarded-For that is not a trusted proxy.
func ClientAddress(r *http.Request, trusted []netip.Prefix) string {
	peer := r.RemoteAddr
	if host, _, err := net.SplitHostPort(peer); err == nil {
		peer = host
	}
	addr, err := netip.ParseAddr(peer)
	if err != nil {
		return peer
	}
	addr = addr.Unmap()
	fwd := r.Header.Get("X-Forwarded-For")
	if fwd == "" || !isTrusted(addr, trusted) {
		return addr.String()
	}
	hops := strings.Split(fwd, ",")
	var first string
	for i := len(hops) - 1; i >= 0; i-- {
		h, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			continue
		}
		h = h.Unmap()
		first = h.String()
		if !isTrusted(h, trusted) {
			return h.String()
		}
	}
	if first != "" { // every hop is trusted: the leftmost one
		return first
	}
	return addr.String()
}

func isTrusted(a netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// RateLimitKey groups addresses for rate limiting: an IPv4 address as it
// is, an IPv6 address by its /64 (one host usually holds a whole /64).
func RateLimitKey(address string) string {
	a, err := netip.ParseAddr(address)
	if err != nil {
		return address
	}
	a = a.Unmap()
	if a.Is4() {
		return a.String()
	}
	p, _ := a.Prefix(64)
	return p.String()
}
