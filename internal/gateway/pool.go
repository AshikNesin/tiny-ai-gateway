package gateway

import (
	"fmt"
	"net/http"
	"sync"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

// clientPool keeps one *http.Client per provider. Clients survive config reloads
// when the provider's network settings did not change, so warm connections
// are kept.
type clientPool struct {
	mu           sync.Mutex
	clients      map[string]*http.Client // by poolKey
	dialWrap     llm.DialWrapper
	worker       http.RoundTripper
	workerClient *http.Client
}

// newClientPool returns an empty pool.
func newClientPool() *clientPool { return newClientPoolWith(nil) }

// newClientPoolWith returns an empty pool whose clients wrap their dialer
// with dialWrap (used for optional Tailscale exit-node routing).
func newClientPoolWith(dialWrap llm.DialWrapper) *clientPool {
	return &clientPool{clients: map[string]*http.Client{}, dialWrap: dialWrap}
}

// ClientFor returns the shared client for a provider. It is passed to
// buildSnapshot and only called while a snapshot is built, never on the
// request path.
func (p *clientPool) ClientFor(pr *Provider) *http.Client {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pr.Kind == llm.KindWorker {
		// Worker requests are answered by the gateway's worker registry,
		// not an upstream HTTP server.
		if p.workerClient == nil && p.worker != nil {
			p.workerClient = &http.Client{Transport: p.worker}
		}
		return p.workerClient
	}
	key := fmt.Sprintf("%s|%s|%t|%s", pr.Name, pr.BaseURL, pr.AllowPrivate, pr.Timeouts.Connect)
	if c := p.clients[key]; c != nil {
		return c
	}
	c := llm.NewClientWithDialer(pr.AllowPrivate, pr.Timeouts.Connect, p.dialWrap)
	p.clients[key] = c
	return c
}

// CloseIdleConnections closes idle keep-alive connections across every pooled
// upstream client so new requests pick up an outbound route change at once
// (for example, switching a Tailscale exit node on, off, or to another peer).
func (p *clientPool) CloseIdleConnections() {
	p.mu.Lock()
	clients := make([]*http.Client, 0, len(p.clients))
	for _, c := range p.clients {
		clients = append(clients, c)
	}
	p.mu.Unlock()
	for _, c := range clients {
		c.CloseIdleConnections()
	}
}

// Keep drops the clients that snapshot s does not use, after a reload
// changed a provider's network settings or removed it. Their idle
// connections are closed; requests still running on them finish.
func (p *clientPool) Keep(s *Snapshot) {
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
