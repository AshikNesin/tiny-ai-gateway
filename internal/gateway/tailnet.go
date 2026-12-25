package gateway

// Keyless access from the tailnet (ADR-0044, ADR-0045).
//
// The gateway can join the owner's tailnet as a node of its own (package
// tailnet, built on tsnet) and serve the same handler there. A request that
// arrives on that listener with no key is not refused: the node asks the
// tailnet who the caller is (WhoIs), and if it is a machine of the
// gateway's own tailnet, not one shared in from another, and its address
// passes the allow and deny lists, the request runs as the built-in caller
// "Tailnet", with that caller's models, limits and budget. The machine's
// name goes into the request log's client column.
//
// A valid virtual key always runs as that key; on the tailnet listener with
// keyless access on, a missing, blank, or invalid key is ignored and falls
// through to the Tailnet caller (ADR-0051). The public listener always needs
// a valid key.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// TailnetCallerID is the Tailnet caller's id in the request log and spend.
const TailnetCallerID = "tailnet"

// OutboundPath constants report how upstream LLM requests are currently routed.
const (
	OutboundPathDirect   = "direct"
	OutboundPathExitNode = "exit_node"
)

// ExitNodeState constants report the exit-node routing status.
const (
	ExitNodeDisabled       = "disabled"
	ExitNodeConnected      = "connected"
	ExitNodeFallbackDirect = "fallback_direct"
)

// Tailnet is the embedded tailnet node, as the gateway needs it. Package
// tailnet implements it; tests use a fake.
type Tailnet interface {
	// WhoIs says which machine of the tailnet a remote address belongs to.
	WhoIs(ctx context.Context, remoteAddr string) (TailnetPeer, error)
	// Status is the node's state for Settings > Tailnet.
	Status() TailnetStatus
	// SetEnabled starts or stops the node.
	SetEnabled(on bool)
	// SetExitNode configures the desired outbound exit-node selector
	// ("", "auto", hostname, MagicDNS name, Tailscale IP, or StableNodeID).
	SetExitNode(selector string)
	// ExitNodeStatus reports the node's live exit-node state and discovered
	// advertised exit nodes.
	ExitNodeStatus() ExitNodeStatus
	// DialContext dials an address through the embedded tailnet node.
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// ExitNodePeer is a tailnet peer advertising itself as an exit node
// (ExitNodeOption == true).
type ExitNodePeer struct {
	ID       string   `json:"id"`
	HostName string   `json:"hostname"`
	DNSName  string   `json:"dns_name,omitempty"` // MagicDNS name without trailing dot
	IPs      []string `json:"ips,omitempty"`
	Online   bool     `json:"online"`
	Active   bool     `json:"active,omitempty"`
}

// ExitNodeStatus describes live outbound exit-node routing state (ADR-0053).
type ExitNodeStatus struct {
	Configured string         `json:"configured"`            // "", "auto", hostname, DNS name, IP, or node ID
	Status     string         `json:"status"`                // disabled | connected | fallback_direct
	ActivePath string         `json:"active_path"`           // exit_node | direct
	Reason     string         `json:"reason,omitempty"`      // why falling back to direct when configured
	ActiveNode *ExitNodePeer  `json:"active_node,omitempty"` // matched exit node (online or offline)
	Available  []ExitNodePeer `json:"available,omitempty"`   // advertised exit nodes discovered on the tailnet
}

// TailnetPeer is the machine on the other end of a tailnet connection.
type TailnetPeer struct {
	Name   string // its MagicDNS name, e.g. "laptop.tail1234.ts.net."
	Login  string // the user who owns it; empty for a tagged machine
	Tagged bool   // owned by tags rather than a user
	// Shared: the machine belongs to another tailnet and was shared into
	// this one. It may reach the gateway, but it is not the owner's.
	Shared bool
}

// TailnetStatus is the node's state for Settings > Tailnet.
type TailnetStatus struct {
	State          string   `json:"state"` // off | starting | needs_login | running | error
	Hostname       string   `json:"hostname"`
	Name           string   `json:"name,omitempty"`    // this node's MagicDNS name, no trailing dot
	Tailnet        string   `json:"tailnet,omitempty"` // the tailnet's name
	MagicDNSSuffix string   `json:"magic_dns_suffix,omitempty"`
	IPs            []string `json:"ips,omitempty"`
	LoginURL       string   `json:"login_url,omitempty"` // open it to add the node, while state is needs_login
	HTTPS          bool     `json:"https"`               // also serving https on :443
	Error          string   `json:"error,omitempty"`
}

// viaTailnetKey marks a request that arrived on the tailnet listener.
type viaTailnetKey struct{}

// ViaTailnet wraps the handler the tailnet listener serves: requests
// through it may run as the Tailnet caller. Only that listener may wrap.
func ViaTailnet(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), viaTailnetKey{}, true)))
	})
}

func viaTailnet(r *http.Request) bool { return r.Context().Value(viaTailnetKey{}) != nil }

// TailnetPolicy is TailnetSettings compiled.
type TailnetPolicy struct {
	Enabled, Keyless bool
	ExitNode         string
	allow, deny      []netip.Prefix
	Caller           *Caller // the Tailnet caller, its limits filled in from the defaults
}

// compileTailnet parses the allow and deny lists and builds the caller.
func compileTailnet(t TailnetSettings, defaults Limits) (TailnetPolicy, error) {
	p := TailnetPolicy{Enabled: t.Enabled, Keyless: t.Keyless, ExitNode: strings.TrimSpace(t.ExitNode)}
	var bad []string
	for _, list := range []struct {
		in  []string
		out *[]netip.Prefix
	}{{t.Allow, &p.allow}, {t.Deny, &p.deny}} {
		for _, s := range list.in {
			pfx, err := parsePrefix(s)
			if err != nil {
				bad = append(bad, fmt.Sprintf("%q", s))
				continue
			}
			*list.out = append(*list.out, pfx)
		}
	}
	if len(bad) > 0 {
		return p, fmt.Errorf("tailnet allow and deny lists take IP addresses or CIDR prefixes (100.64.0.0/10, fd7a:115c:a1e0::/48); not %s",
			strings.Join(bad, ", "))
	}
	c := &Caller{ID: TailnetCallerID, Name: "Tailnet", Limits: defaults, BudgetUSD: t.BudgetUSDMonth, LogBodies: t.LogBodies}
	if len(t.Models) > 0 {
		c.Models = map[string]bool{}
		for _, m := range t.Models {
			c.Models[m] = true
		}
	}
	for dst, v := range map[*int64]int64{&c.Limits.RPM: t.RPM, &c.Limits.TPM: t.TPM, &c.Limits.Concurrency: t.Concurrency} {
		if v > 0 {
			*dst = v
		}
	}
	p.Caller = c
	return p, nil
}

// parsePrefix reads "100.101.102.103" or "100.64.0.0/10".
func parsePrefix(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		return p.Masked(), err
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()), nil
}

// admits applies the allow and deny lists to an address. Deny wins.
func (p TailnetPolicy) admits(a netip.Addr) error {
	a = a.Unmap()
	for _, d := range p.deny {
		if d.Contains(a) {
			return fmt.Errorf("%s is on the tailnet deny list (Settings > Tailnet)", a)
		}
	}
	if len(p.allow) == 0 {
		return nil
	}
	for _, al := range p.allow {
		if al.Contains(a) {
			return nil
		}
	}
	return fmt.Errorf("%s is not on the tailnet allow list (Settings > Tailnet)", a)
}

// Why a keyless tailnet request was refused.
var (
	errKeylessOff = errors.New("missing API key: send a gateway key (tgw_...); keyless access from the tailnet is off " +
		"(turn it on under Settings > Tailnet)")
)

// tailnetCaller identifies a keyless request that came over the tailnet.
// It returns the Tailnet caller and the machine to log as its client, or a
// refusal that says why. Any peer known to WhoIs (including shared-in
// machines) is admitted if it passes the allow and deny lists (ADR-0051).
func (s *Server) tailnetCaller(ctx context.Context, snap *Snapshot, remoteAddr string) (*Caller, string, error) {
	pol := snap.Tailnet
	if s.tailnet == nil || !pol.Keyless {
		return nil, "", errKeylessOff
	}
	ap, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return nil, "", fmt.Errorf("cannot read the caller's address %q", remoteAddr)
	}
	if err := pol.admits(ap.Addr()); err != nil {
		return nil, "", err
	}
	peer, err := s.whois.lookup(ctx, s.tailnet, remoteAddr, s.now())
	if err != nil {
		return nil, "", fmt.Errorf("could not tell which tailnet machine this is (%v); send a gateway key instead", err)
	}
	machine := strings.TrimSuffix(peer.Name, ".")
	client, _, _ := strings.Cut(machine, ".")
	if client == "" {
		client = ap.Addr().Unmap().String()
	}
	if !peer.Tagged && peer.Login != "" {
		client += " (" + peer.Login + ")"
	}
	return pol.Caller, client, nil
}

// whoisTTL is how long a WhoIs answer is reused for the same address. A
// machine's identity at an address rarely changes; asking on every request
// would add a local round trip to each.
const whoisTTL = 30 * time.Second

// whoisCache remembers WhoIs answers per IP address (not per port: every
// connection from a machine comes from a new port).
type whoisCache struct {
	mu sync.Mutex
	m  map[netip.Addr]whoisEntry
}

type whoisEntry struct {
	peer TailnetPeer
	err  error
	at   time.Time
}

func (c *whoisCache) lookup(ctx context.Context, tn Tailnet, remoteAddr string, now time.Time) (TailnetPeer, error) {
	ap, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return TailnetPeer{}, err
	}
	ip := ap.Addr().Unmap()
	c.mu.Lock()
	if e, ok := c.m[ip]; ok && now.Sub(e.at) < whoisTTL {
		c.mu.Unlock()
		return e.peer, e.err
	}
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	peer, err := tn.WhoIs(ctx, remoteAddr)
	if ctx.Err() != nil && err != nil {
		return peer, err // a timeout or a client that left: not worth remembering
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) > 4096 {
		c.m = map[netip.Addr]whoisEntry{} // simplest bound: start over
	}
	c.m[ip] = whoisEntry{peer, err, now}
	return peer, err
}

// applyTailnet starts or stops the node and updates its exit-node selector
// to match the settings (or the flags that override them). It runs at start
// and after every config change.
func (s *Server) applyTailnet() {
	enabled := s.tailnetForced || s.st.Load().Tailnet.Enabled
	exitNode := s.effectiveExitNode()
	changed := s.outbound.setConfig(enabled, exitNode)
	if s.tailnet != nil {
		// Pass exitNode before enabling so a newly starting node already knows
		// its target as soon as it joins the tailnet.
		s.tailnet.SetExitNode(exitNode)
		s.tailnet.SetEnabled(enabled)
	}
	if changed && s.pool != nil {
		s.pool.CloseIdleConnections()
	}
}

// effectiveExitNode returns the configured exit-node selector: the CLI flag or
// TINY_AIGW_TAILSCALE_EXIT_NODE override wins when non-empty.
func (s *Server) effectiveExitNode() string {
	if s.tailnetExitNodeForced != "" {
		return s.tailnetExitNodeForced
	}
	if s.st == nil {
		return ""
	}
	if snap := s.st.Load(); snap != nil {
		return snap.Tailnet.ExitNode
	}
	return ""
}

// tailnetView is GET /backstage/api/tailnet: Settings > Tailnet's live part.
type tailnetView struct {
	Available      bool           `json:"available"`        // this binary has a node (false in tests and some builds)
	Forced         bool           `json:"forced"`           // on by flag or environment; the toggle cannot turn it off
	ExitNodeForced bool           `json:"exit_node_forced"` // exit node set by flag or environment; overrides saved setting
	Status         *TailnetStatus `json:"status,omitempty"`
	ExitNode       ExitNodeStatus `json:"exit_node"`
	// SpendUSD and Inflight are the Tailnet caller's, like a key's.
	SpendUSD float64 `json:"spend_usd_month"`
	Inflight int64   `json:"inflight"`
}

func (s *Server) adminTailnet(w http.ResponseWriter, r *http.Request) {
	v := tailnetView{
		Available:      s.tailnet != nil,
		Forced:         s.tailnetForced,
		ExitNodeForced: s.tailnetExitNodeForced != "",
		ExitNode:       s.exitNodeStatus(),
	}
	if s.tailnet != nil {
		st := s.tailnet.Status()
		v.Status = &st
	}
	m := s.meters.Get(TailnetCallerID)
	v.SpendUSD, v.Inflight = nanoToUSD(m.Spend.Load()), m.Inflight.Load()
	writeJSON(w, http.StatusOK, v)
}
