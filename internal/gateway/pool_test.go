package gateway

import (
	"testing"
	"time"
)

// Clients for settings no snapshot uses any more are dropped.
func TestPoolKeep(t *testing.T) {
	p := newClientPool()
	a := &Provider{Name: "a", BaseURL: "https://a.example"}
	old := p.ClientFor(a)
	a.Timeouts.Connect = 3 * time.Second // a reload changed its settings
	a.Client = p.ClientFor(a)
	if len(p.clients) != 2 || a.Client == old {
		t.Fatalf("len = %d", len(p.clients))
	}
	p.Keep(&Snapshot{Providers: map[string]*Provider{"a": a}})
	if len(p.clients) != 1 || p.ClientFor(a) != a.Client {
		t.Fatalf("after Keep: len = %d", len(p.clients))
	}
}
