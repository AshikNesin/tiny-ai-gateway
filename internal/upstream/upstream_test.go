package upstream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
)

func TestIsPublic(t *testing.T) {
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true,
		"127.0.0.1": false, "10.1.2.3": false, "192.168.0.1": false, "169.254.169.254": false,
		"100.64.0.1": false, "::1": false, "fd00::1": false, "::ffff:127.0.0.1": false, "0.0.0.0": false,
	} {
		if got := IsPublic(netip.MustParseAddr(addr)); got != want {
			t.Errorf("IsPublic(%s) = %v", addr, got)
		}
	}
}

func TestBlocksLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL, nil)
	_, err := Do(context.Background(), NewClient(false, time.Second), req, config.Timeouts{})
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("err = %v", err)
	}
	req, _ = http.NewRequest("GET", srv.URL, nil)
	resp, err := Do(context.Background(), NewClient(true, time.Second), req, config.Timeouts{})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

func TestWatchdog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slowheaders" {
			time.Sleep(300 * time.Millisecond)
		}
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		for range 3 { // three quick chunks, then a stall
			w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			time.Sleep(20 * time.Millisecond)
		}
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer srv.Close()
	c := NewClient(true, time.Second)

	req, _ := http.NewRequest("GET", srv.URL+"/slowheaders", nil)
	_, err := Do(context.Background(), c, req, config.Timeouts{Headers: 50 * time.Millisecond})
	if !errors.Is(err, ErrHeaderTimeout) || Classify(err) != schema.ClassTimeout {
		t.Fatalf("headers: %v", err)
	}

	req, _ = http.NewRequest("GET", srv.URL, nil)
	resp, err := Do(context.Background(), c, req, config.Timeouts{Idle: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "xxx" || !errors.Is(err, ErrIdleTimeout) {
		t.Fatalf("idle: %q %v", b, err)
	}

	req, _ = http.NewRequest("GET", srv.URL, nil)
	resp, err = Do(context.Background(), c, req, config.Timeouts{Idle: time.Second, Total: 150 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !errors.Is(err, ErrTotalTimeout) {
		t.Fatalf("total: %v", err)
	}
}

// Clients for settings no snapshot uses any more are dropped.
func TestPoolKeep(t *testing.T) {
	p := NewPool()
	a := &config.Provider{Name: "a", BaseURL: "https://a.example"}
	old := p.ClientFor(a)
	a.Timeouts.Connect = 3 * time.Second // a reload changed its settings
	a.Client = p.ClientFor(a)
	if p.Len() != 2 || a.Client == old {
		t.Fatalf("len = %d", p.Len())
	}
	p.Keep(&config.Snapshot{Providers: map[string]*config.Provider{"a": a}})
	if p.Len() != 1 || p.ClientFor(a) != a.Client {
		t.Fatalf("after Keep: len = %d", p.Len())
	}
}
