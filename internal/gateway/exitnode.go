package gateway

// Outbound Tailscale exit-node routing with automatic direct fallback (ADR-0053).
//
// When an exit node is configured and the embedded tsnet node has a healthy
// online exit node selected, upstream provider HTTP traffic dials through
// tsnet.Server.Dial. Whenever the tailnet node is off/disconnected, no matching
// online exit node is available, or dialing through tsnet fails at connection
// time (while the caller's context is still alive), the dialer transparently
// falls back to the standard direct net.Dialer so LLM requests keep working.
//
// Loopback addresses (localhost, 127.0.0.1, ::1) always bypass the exit node
// so local providers (Ollama, mock servers) are never misrouted into tsnet.
// Literal non-public IPs on providers with allow_private=false are still
// rejected with llm.ErrBlockedAddress before touching tsnet.

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

// defaultDialFallbackCooldown is how long the router stays on direct outbound
// after a tsnet dial failure before probing the exit node again.
const defaultDialFallbackCooldown = 30 * time.Second

// routeChangeHook is optionally implemented by a Tailnet node so it can tell
// the gateway whenever its active exit node changes (peer goes online/offline
// or switches) and idle pooled HTTP connections should be closed.
type routeChangeHook interface {
	SetOnRouteChange(fn func())
}

// outboundRouter decides per-connection whether an upstream provider dial goes
// through the Tailscale exit node or directly, tracks dial-time fallback state,
// and reports the active outbound path for GET /backstage/api/tailnet.
type outboundRouter struct {
	s        *Server
	cooldown time.Duration

	mu       sync.Mutex
	inited   bool
	enabled  bool
	selector string

	// Dial-time fallback state: set when tsnet dialing fails while direct
	// dialing succeeds, cleared on recovery or config/route change.
	degradedNodeID string
	degradedUntil  time.Time
	degradedReason string
}

func newOutboundRouter(s *Server) *outboundRouter {
	return &outboundRouter{s: s, cooldown: defaultDialFallbackCooldown}
}

// setConfig updates the remembered tailnet enablement and exit-node selector.
// It clears any dial-fallback cooldown and returns true when either changed,
// telling the caller to drop idle keep-alive connections.
func (r *outboundRouter) setConfig(enabled bool, selector string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := r.inited && (r.enabled != enabled || r.selector != selector)
	r.inited, r.enabled, r.selector = true, enabled, selector
	if changed || selector == "" || !enabled {
		r.degradedNodeID = ""
		r.degradedUntil = time.Time{}
		r.degradedReason = ""
	}
	return changed
}

// onTailnetRouteChange clears dial-fallback state when the tailnet node's
// active exit node changes (e.g. a peer comes back online or switches).
func (r *outboundRouter) onTailnetRouteChange() {
	r.mu.Lock()
	r.degradedNodeID = ""
	r.degradedUntil = time.Time{}
	r.degradedReason = ""
	r.mu.Unlock()
}

// WrapDialer wraps a provider's direct dialer with exit-node routing and
// automatic direct fallback.
func (r *outboundRouter) WrapDialer(direct llm.DialContextFunc, allowPrivate bool, connectTimeout time.Duration) llm.DialContextFunc {
	if connectTimeout <= 0 {
		connectTimeout = 10 * time.Second
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err == nil {
			// Always bypass the exit node for loopback so local providers
			// (Ollama, mock servers) dial the host loopback directly (and
			// still hit direct's blockPrivate when allow_private is false).
			if isLoopbackHost(host) {
				return direct(ctx, network, address)
			}
			// Preserve SSRF protection for literal non-public IPs even when
			// dialing via an exit node.
			if !allowPrivate {
				if ip, err := netip.ParseAddr(host); err == nil && !llm.IsPublic(ip) {
					return nil, fmt.Errorf("%w: %s", llm.ErrBlockedAddress, ip)
				}
			}
		}

		selector := r.s.effectiveExitNode()
		tn := r.s.tailnet
		if selector == "" || tn == nil {
			return direct(ctx, network, address)
		}

		tnSt := tn.ExitNodeStatus()
		if tnSt.ActivePath != OutboundPathExitNode {
			return direct(ctx, network, address)
		}

		nodeID, nodeLabel := exitNodeIdentity(tnSt.ActiveNode, selector)
		now := r.s.now()
		if r.inDialCooldown(nodeID, now) {
			return direct(ctx, network, address)
		}

		dialCtx, cancel := context.WithTimeout(ctx, connectTimeout)
		conn, dialErr := tn.DialContext(dialCtx, network, address)
		cancel()
		if dialErr == nil {
			if r.clearDialFallback() {
				slog.Info("tailnet: exit node recovered; routing outbound via exit node", "exit_node", nodeLabel)
				if r.s.pool != nil {
					r.s.pool.CloseIdleConnections()
				}
			}
			return conn, nil
		}

		// If the caller cancelled or the overall request deadline expired,
		// do not blame the exit node or silently retry directly.
		if ctx.Err() != nil {
			return nil, dialErr
		}

		// Exit-node dial failed while the request is still alive: try direct
		// outbound so the request succeeds instead of failing.
		directConn, directErr := direct(ctx, network, address)
		if directErr == nil {
			r.recordDialFallback(nodeID, dialErr, r.s.now())
			slog.Warn("tailnet: exit node dial failed; falling back to direct outbound",
				"exit_node", nodeLabel, "addr", address, "err", dialErr)
			if r.s.pool != nil {
				r.s.pool.CloseIdleConnections()
			}
			return directConn, nil
		}

		// Direct dial also failed (upstream itself is unreachable or blocked):
		// return the direct error so retries and circuit breakers handle it.
		return nil, directErr
	}
}

func (r *outboundRouter) inDialCooldown(nodeID string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.degradedUntil.IsZero() {
		return false
	}
	if r.degradedNodeID != "" && nodeID != "" && r.degradedNodeID != nodeID {
		return false
	}
	return now.Before(r.degradedUntil)
}

func (r *outboundRouter) recordDialFallback(nodeID string, err error, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.degradedNodeID = nodeID
	r.degradedUntil = now.Add(r.cooldown)
	r.degradedReason = fmt.Sprintf("exit node dial failed (%v); falling back to direct outbound", err)
}

func (r *outboundRouter) clearDialFallback() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	was := !r.degradedUntil.IsZero()
	r.degradedNodeID = ""
	r.degradedUntil = time.Time{}
	r.degradedReason = ""
	return was
}

func (r *outboundRouter) dialFallbackReason(nodeID string, now time.Time) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.degradedUntil.IsZero() || !now.Before(r.degradedUntil) {
		return "", false
	}
	if r.degradedNodeID != "" && nodeID != "" && r.degradedNodeID != nodeID {
		return "", false
	}
	return r.degradedReason, true
}

// exitNodeStatus computes the live exit-node status and active outbound path
// for GET /backstage/api/tailnet.
func (s *Server) exitNodeStatus() ExitNodeStatus {
	configured := s.effectiveExitNode()
	var tnSt ExitNodeStatus
	if s.tailnet != nil {
		tnSt = s.tailnet.ExitNodeStatus()
	}

	if configured == "" {
		return ExitNodeStatus{
			Configured: "",
			Status:     ExitNodeDisabled,
			ActivePath: OutboundPathDirect,
			Available:  tnSt.Available,
		}
	}

	if s.tailnet == nil {
		return ExitNodeStatus{
			Configured: configured,
			Status:     ExitNodeFallbackDirect,
			ActivePath: OutboundPathDirect,
			Reason:     "tailnet node is not available",
		}
	}

	// Ensure the configured field always reflects the gateway's effective
	// setting even before the node's background loop finishes reconciling.
	tnSt.Configured = configured
	if tnSt.ActivePath == "" {
		tnSt.ActivePath = OutboundPathDirect
	}
	if tnSt.Status == "" {
		tnSt.Status = ExitNodeFallbackDirect
	}
	if tnSt.ActivePath != OutboundPathExitNode {
		tnSt.Status = ExitNodeFallbackDirect
		if tnSt.Reason == "" {
			tnSt.Reason = tailnetOfflineReason(s.tailnet.Status())
		}
		return tnSt
	}

	// Node reports an online exit node, but a recent dial failed and fell
	// back to direct outbound: report the degraded state honestly.
	nodeID, _ := exitNodeIdentity(tnSt.ActiveNode, configured)
	if reason, ok := s.outbound.dialFallbackReason(nodeID, s.now()); ok {
		tnSt.Status = ExitNodeFallbackDirect
		tnSt.ActivePath = OutboundPathDirect
		tnSt.Reason = reason
	}
	return tnSt
}

func tailnetOfflineReason(st TailnetStatus) string {
	switch st.State {
	case "off", "":
		return "tailnet node is off"
	case "starting":
		return "tailnet node is starting"
	case "needs_login":
		return "tailnet node is waiting for login"
	case "error":
		if st.Error != "" {
			return "tailnet node error: " + st.Error
		}
		return "tailnet node is in error state"
	default:
		return "no exit node active"
	}
}

func exitNodeIdentity(p *ExitNodePeer, fallback string) (id, label string) {
	if p == nil {
		return "", fallback
	}
	label = p.DNSName
	if label == "" {
		label = p.HostName
	}
	if label == "" {
		label = p.ID
	}
	if label == "" {
		label = fallback
	}
	return p.ID, label
}

// isLoopbackHost reports whether host is localhost or a loopback IP address.
func isLoopbackHost(host string) bool {
	h := strings.Trim(host, "[]")
	lower := strings.ToLower(strings.TrimSuffix(h, "."))
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(h)
	return err == nil && ip.Unmap().IsLoopback()
}
