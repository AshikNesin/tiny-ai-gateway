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
	mu      sync.Mutex
	clients map[string]*http.Client // by poolKey
}

// newClientPool returns an empty pool.
func newClientPool() *clientPool { return &clientPool{clients: map[string]*http.Client{}} }

// ClientFor returns the shared client for a provider. It is passed to
// buildSnapshot and only called while a snapshot is built, never on the
// request path.
func (p *clientPool) ClientFor(pr *Provider) *http.Client {
	key := fmt.Sprintf("%s|%s|%t|%s", pr.Name, pr.BaseURL, pr.AllowPrivate, pr.Timeouts.Connect)
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := p.clients[key]; c != nil {
		return c
	}
	c := llm.NewClient(pr.AllowPrivate, pr.Timeouts.Connect)
	p.clients[key] = c
	return c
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
