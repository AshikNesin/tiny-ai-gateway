package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"
	"unicode"

	"github.com/ashiknesin/tiny-ai-gateway/internal/auth"
	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/tailnet"
)

// Where a request comes from (ADR-0043): which key it acts as, which
// tailnet machine sent it when it sent no key, and which app it says it is.

// errNoKey refuses a request without a key that keyless access does not
// cover. It does not say why (not in the tailnet, denied, forwarded): a
// caller outside the tailnet learns nothing about it.
var errNoKey = errors.New("missing API key: send a gateway key (tgw_...) as the API key; " +
	"only allowed machines in the gateway's tailnet may call without one")

// identify finds the key a request acts as: the key it sent, or, when it
// sent none and keyless access is on, the tailnet key, provided the request
// came straight from an allowed machine in the gateway's tailnet. client is
// that machine's name, empty for a request that sent a key.
func (s *Server) identify(r *http.Request, snap *config.Snapshot, now time.Time, allowQuery bool) (k *config.Key, client string, err error) {
	presented := auth.FromRequest(r, allowQuery)
	t := &snap.Tailnet
	if presented != "" || !t.On() || s.tailnet == nil {
		k, err = auth.Check(snap, presented, now)
		return k, "", err
	}
	peer, err := s.fromTailnet(r, t)
	if err != nil {
		return nil, "", err
	}
	if err := auth.Usable(t.Key, now); err != nil {
		return nil, "", err
	}
	return t.Key, peer.Host, nil
}

// fromTailnet checks that a request came straight from a machine in the
// gateway's tailnet that the allow and deny lists let in.
func (s *Server) fromTailnet(r *http.Request, t *config.Tailnet) (tailnet.Peer, error) {
	// A proxy on a tailnet machine would make the whole internet look
	// like that machine, so a forwarded request always needs a key.
	if forwarded(r) {
		return tailnet.Peer{}, errNoKey
	}
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !t.Permits(ap.Addr()) {
		return tailnet.Peer{}, errNoKey
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	peer, err := s.tailnet.Lookup(ctx, r.RemoteAddr)
	switch {
	case errors.Is(err, tailnet.ErrNoDaemon), errors.Is(err, tailnet.ErrNoTailnet):
		slog.Warn("keyless access: cannot check the caller with tailscaled", "err", err)
		return peer, err
	case err != nil:
		return peer, errNoKey
	}
	return peer, nil
}

// identifyStatus is the HTTP status for an identify error. tailscaled not
// answering is the gateway's problem, not the caller's.
func identifyStatus(err error) int {
	if errors.Is(err, tailnet.ErrNoDaemon) || errors.Is(err, tailnet.ErrNoTailnet) {
		return http.StatusServiceUnavailable
	}
	return auth.Status(err)
}

// identifyMessage is what the caller is told. The daemon's own error names
// a socket path, which is the operator's business.
func identifyMessage(err error) string {
	if errors.Is(err, tailnet.ErrNoDaemon) || errors.Is(err, tailnet.ErrNoTailnet) {
		return "the gateway cannot check tailnet callers right now (tailscaled is not answering, or not logged in): send a gateway key, or try again"
	}
	return err.Error()
}

// appName reads the name an app gives itself: X-App-Name, the gateway's
// own header, first. OpenRouter's headers (X-OpenRouter-Title, and the
// older X-Title) are read next, so apps already set up for OpenRouter are
// named here without a change. Control characters are dropped and the name
// is cut to 100 characters.
func appName(r *http.Request) string {
	var v string
	for _, h := range []string{"X-App-Name", "X-OpenRouter-Title", "X-Title"} {
		if v = r.Header.Get(h); v != "" {
			break
		}
	}
	v = strings.TrimSpace(strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return -1
		}
		return c
	}, v))
	if rs := []rune(v); len(rs) > 100 {
		v = string(rs[:100])
	}
	return v
}
