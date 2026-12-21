package api

import (
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestClientAddress(t *testing.T) {
	private := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("127.0.0.0/8")}
	cases := []struct {
		peer, xff string
		trusted   []netip.Prefix
		want      string
	}{
		{"203.0.113.9:1234", "", private, "203.0.113.9"},
		{"203.0.113.9:1234", "1.2.3.4", private, "203.0.113.9"},             // untrusted peer: header ignored
		{"10.0.0.2:1234", "1.2.3.4, 198.51.100.7", private, "198.51.100.7"}, // rightmost untrusted hop
		{"10.0.0.2:1234", "1.2.3.4, 10.0.0.5", private, "1.2.3.4"},
		{"10.0.0.2:1234", "10.0.0.7, 10.0.0.5", private, "10.0.0.7"}, // all trusted: leftmost
		{"10.0.0.2:1234", "1.2.3.4", nil, "10.0.0.2"},                // TRUSTED_PROXIES=none
		{"[::ffff:192.0.2.1]:80", "", private, "192.0.2.1"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.peer
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := ClientAddress(r, c.trusted); got != c.want {
			t.Errorf("peer %s xff %q: got %s, want %s", c.peer, c.xff, got, c.want)
		}
	}
}

func TestRateLimitKey(t *testing.T) {
	cases := map[string]string{
		"192.0.2.1":            "192.0.2.1",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64",
		"::ffff:192.0.2.1":     "192.0.2.1",
		"not-an-ip":            "not-an-ip",
	}
	for in, want := range cases {
		if got := RateLimitKey(in); got != want {
			t.Errorf("RateLimitKey(%s) = %s, want %s", in, got, want)
		}
	}
}
