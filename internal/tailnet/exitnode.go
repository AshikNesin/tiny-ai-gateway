package tailnet

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"

	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"

	"github.com/ashiknesin/tiny-ai-gateway/internal/gateway"
)

// exitNodeReconcileInterval is how often a running node refreshes its tailnet
// peer list and exit-node health to detect peers coming online or offline.
const exitNodeReconcileInterval = 10 * time.Second

// exitNodeClient is the subset of *local.Client used for exit-node discovery
// and preference updates, kept small so reconciliation can be unit-tested
// without a live Tailscale control server.
type exitNodeClient interface {
	Status(ctx context.Context) (*ipnstate.Status, error)
	EditPrefs(ctx context.Context, mp *ipn.MaskedPrefs) (*ipn.Prefs, error)
}

// isAutoExitNode reports whether selector requests automatic exit-node selection.
func isAutoExitNode(sel string) bool {
	return strings.EqualFold(sel, "auto") ||
		strings.EqualFold(sel, "auto:any") ||
		strings.EqualFold(sel, "true")
}

// exitNodePeers extracts every peer advertising itself as an exit node
// (ExitNodeOption == true), sorted deterministically (online peers first,
// then alphabetically by DNS name / hostname / ID).
func exitNodePeers(st *ipnstate.Status) []gateway.ExitNodePeer {
	if st == nil || len(st.Peer) == 0 {
		return nil
	}
	var out []gateway.ExitNodePeer
	for _, p := range st.Peer {
		if p == nil || !p.ExitNodeOption {
			continue
		}
		ep := gateway.ExitNodePeer{
			ID:       string(p.ID),
			HostName: p.HostName,
			DNSName:  strings.TrimSuffix(p.DNSName, "."),
			Online:   p.Online,
			Active:   p.ExitNode,
		}
		for _, ip := range p.TailscaleIPs {
			ep.IPs = append(ep.IPs, ip.String())
		}
		out = append(out, ep)
	}
	slices.SortFunc(out, func(a, b gateway.ExitNodePeer) int {
		if a.Online != b.Online {
			if a.Online {
				return -1
			}
			return 1
		}
		ka, kb := strings.ToLower(exitNodeSortKey(a)), strings.ToLower(exitNodeSortKey(b))
		if c := cmp.Compare(ka, kb); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

func exitNodeSortKey(p gateway.ExitNodePeer) string {
	if p.DNSName != "" {
		return p.DNSName
	}
	if p.HostName != "" {
		return p.HostName
	}
	return p.ID
}

func exitNodeLabel(p *gateway.ExitNodePeer, fallback string) string {
	if p == nil {
		return fallback
	}
	if p.DNSName != "" {
		return p.DNSName
	}
	if p.HostName != "" {
		return p.HostName
	}
	if p.ID != "" {
		return p.ID
	}
	return fallback
}

// selectExitNode picks the peer matching selector from peers (already sorted).
// In auto mode, currentID is kept if still online so adding a new peer does
// not churn active connections. If a specific peer matches but is offline,
// that peer is returned alongside a non-empty reason so callers can report it
// while falling back to direct outbound.
func selectExitNode(peers []gateway.ExitNodePeer, selector, currentID string) (*gateway.ExitNodePeer, string) {
	sel := strings.TrimSpace(selector)
	if sel == "" {
		return nil, ""
	}
	if isAutoExitNode(sel) {
		if len(peers) == 0 {
			return nil, "no advertised exit nodes available in tailnet"
		}
		if currentID != "" {
			for i := range peers {
				if peers[i].ID == currentID && peers[i].Online {
					cp := peers[i]
					return &cp, ""
				}
			}
		}
		for i := range peers {
			if peers[i].Online {
				cp := peers[i]
				return &cp, ""
			}
		}
		return nil, "all advertised exit nodes are offline"
	}

	selIP, ipErr := netip.ParseAddr(strings.Trim(sel, "[]"))
	if ipErr == nil {
		selIP = selIP.Unmap()
	}

	var offlineMatch *gateway.ExitNodePeer
	for i := range peers {
		if !matchesExitNode(peers[i], sel, selIP) {
			continue
		}
		if peers[i].Online {
			cp := peers[i]
			return &cp, ""
		}
		if offlineMatch == nil {
			cp := peers[i]
			offlineMatch = &cp
		}
	}
	if offlineMatch != nil {
		return offlineMatch, fmt.Sprintf("exit node %q is offline", exitNodeLabel(offlineMatch, sel))
	}
	if len(peers) == 0 {
		return nil, fmt.Sprintf("exit node %q not found (no advertised exit nodes in tailnet)", sel)
	}
	return nil, fmt.Sprintf("exit node %q not found among advertised exit nodes", sel)
}

func matchesExitNode(p gateway.ExitNodePeer, sel string, selIP netip.Addr) bool {
	if p.ID != "" && p.ID == sel {
		return true
	}
	if selIP.IsValid() {
		for _, s := range p.IPs {
			if ip, err := netip.ParseAddr(s); err == nil && ip.Unmap() == selIP {
				return true
			}
		}
	}
	trimmed := strings.TrimSuffix(sel, ".")
	if p.DNSName != "" {
		if strings.EqualFold(p.DNSName, trimmed) {
			return true
		}
		if short, _, _ := strings.Cut(p.DNSName, "."); short != "" && strings.EqualFold(short, trimmed) {
			return true
		}
	}
	return p.HostName != "" && strings.EqualFold(p.HostName, trimmed)
}

// offlineExitNodeStatus builds an ExitNodeStatus when the tailnet node itself
// is not running.
func offlineExitNodeStatus(selector string, st gateway.TailnetStatus) gateway.ExitNodeStatus {
	sel := strings.TrimSpace(selector)
	if sel == "" {
		return gateway.ExitNodeStatus{
			Configured: "",
			Status:     gateway.ExitNodeDisabled,
			ActivePath: gateway.OutboundPathDirect,
		}
	}
	var reason string
	switch st.State {
	case "off", "":
		reason = "tailnet node is off"
	case "starting":
		reason = "tailnet node is starting"
	case "needs_login":
		reason = "tailnet node is waiting for login"
	case "error":
		if st.Error != "" {
			reason = "tailnet node error: " + st.Error
		} else {
			reason = "tailnet node is in error state"
		}
	default:
		reason = "tailnet node is not running"
	}
	return gateway.ExitNodeStatus{
		Configured: sel,
		Status:     gateway.ExitNodeFallbackDirect,
		ActivePath: gateway.OutboundPathDirect,
		Reason:     reason,
	}
}

// reconcileExitNode queries the tailnet's peer list, selects the configured
// exit node (if any and online), applies or clears tsnet's ExitNodeID pref via
// LocalClient.EditPrefs, and updates the cached ExitNodeStatus.
func (n *Node) reconcileExitNode(ctx context.Context, lc exitNodeClient) {
	n.exitMu.Lock()
	defer n.exitMu.Unlock()

	n.mu.Lock()
	selector := n.exitSelector
	appliedID := n.appliedExitID
	nodeSt := n.st
	prevSt := n.exitState
	n.mu.Unlock()

	if lc == nil || nodeSt.State != "running" {
		n.commitExitState(ctx, "", offlineExitNodeStatus(selector, nodeSt), prevSt)
		return
	}

	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	st, err := lc.Status(qctx)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		next := gateway.ExitNodeStatus{
			Configured: selector,
			Status:     gateway.ExitNodeDisabled,
			ActivePath: gateway.OutboundPathDirect,
			Available:  prevSt.Available,
		}
		if selector != "" {
			next.Status = gateway.ExitNodeFallbackDirect
			next.Reason = "could not query tailnet status: " + err.Error()
		}
		n.commitExitState(ctx, appliedID, next, prevSt)
		return
	}

	peers := exitNodePeers(st)
	if st.BackendState != "Running" {
		next := offlineExitNodeStatus(selector, statusOf(st, n.o.Hostname))
		next.Available = peers
		n.commitExitState(ctx, appliedID, next, prevSt)
		return
	}

	matched, reason := selectExitNode(peers, selector, appliedID)
	wantID := ""
	if selector != "" && matched != nil && matched.Online {
		wantID = matched.ID
	}

	// Also clear any stale ExitNodeID persisted in the tsnet state directory
	// when we want direct outbound.
	tsActiveID := ""
	if st.ExitNodeStatus != nil {
		tsActiveID = string(st.ExitNodeStatus.ID)
	}
	needEdit := wantID != appliedID || (wantID == "" && tsActiveID != "") || (wantID != "" && tsActiveID != wantID)

	nextApplied := appliedID
	if needEdit {
		ectx, ecancel := context.WithTimeout(ctx, 5*time.Second)
		_, editErr := lc.EditPrefs(ectx, &ipn.MaskedPrefs{
			Prefs: ipn.Prefs{
				ExitNodeID:   tailcfg.StableNodeID(wantID),
				ExitNodeIP:   netip.Addr{},
				AutoExitNode: "",
			},
			ExitNodeIDSet:   true,
			ExitNodeIPSet:   true,
			AutoExitNodeSet: true,
		})
		ecancel()
		if editErr != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("tailnet: could not update exit node preference", "want_id", wantID, "err", editErr)
			if wantID != "" {
				next := gateway.ExitNodeStatus{
					Configured: selector,
					Status:     gateway.ExitNodeFallbackDirect,
					ActivePath: gateway.OutboundPathDirect,
					Reason:     "could not configure exit node: " + editErr.Error(),
					ActiveNode: matched,
					Available:  markActivePeer(peers, ""),
				}
				n.commitExitState(ctx, nextApplied, next, prevSt)
				return
			}
		} else {
			nextApplied = wantID
			switch {
			case wantID != "" && wantID != appliedID:
				slog.Info("tailnet: outbound exit node active", "exit_node", exitNodeLabel(matched, wantID), "id", wantID)
			case wantID == "" && appliedID != "":
				if selector == "" {
					slog.Info("tailnet: outbound exit node disabled; using direct outbound")
				} else {
					slog.Warn("tailnet: outbound exit node unavailable; falling back to direct outbound", "reason", reason)
				}
			}
		}
	}

	var next gateway.ExitNodeStatus
	switch {
	case selector == "":
		next = gateway.ExitNodeStatus{
			Configured: "",
			Status:     gateway.ExitNodeDisabled,
			ActivePath: gateway.OutboundPathDirect,
			Available:  markActivePeer(peers, ""),
		}
	case wantID != "":
		active := *matched
		active.Active = true
		next = gateway.ExitNodeStatus{
			Configured: selector,
			Status:     gateway.ExitNodeConnected,
			ActivePath: gateway.OutboundPathExitNode,
			ActiveNode: &active,
			Available:  markActivePeer(peers, wantID),
		}
	default:
		next = gateway.ExitNodeStatus{
			Configured: selector,
			Status:     gateway.ExitNodeFallbackDirect,
			ActivePath: gateway.OutboundPathDirect,
			Reason:     reason,
			ActiveNode: matched,
			Available:  markActivePeer(peers, ""),
		}
	}
	n.commitExitState(ctx, nextApplied, next, prevSt)
}

func markActivePeer(peers []gateway.ExitNodePeer, activeID string) []gateway.ExitNodePeer {
	if len(peers) == 0 {
		return nil
	}
	out := make([]gateway.ExitNodePeer, len(peers))
	copy(out, peers)
	for i := range out {
		out[i].Active = activeID != "" && out[i].ID == activeID
	}
	return out
}

func (n *Node) commitExitState(ctx context.Context, appliedID string, next, prev gateway.ExitNodeStatus) {
	if ctx.Err() != nil {
		return
	}
	n.mu.Lock()
	// Avoid clobbering state if the node was stopped while an RPC was in flight.
	if n.st.State == "off" && next.ActivePath == gateway.OutboundPathExitNode {
		n.mu.Unlock()
		return
	}
	n.appliedExitID = appliedID
	n.exitState = next
	cb := n.onRouteChange
	n.mu.Unlock()

	if exitRouteChanged(prev, next) && cb != nil {
		cb()
	}
}

func exitRouteChanged(prev, next gateway.ExitNodeStatus) bool {
	if prev.ActivePath != next.ActivePath {
		return true
	}
	var prevID, nextID string
	if prev.ActiveNode != nil {
		prevID = prev.ActiveNode.ID
	}
	if next.ActiveNode != nil {
		nextID = next.ActiveNode.ID
	}
	return prev.ActivePath == gateway.OutboundPathExitNode && prevID != nextID
}
