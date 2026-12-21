package notification

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
)

type pushover struct {
	mu     sync.Mutex
	status int
	calls  []call
}

type call struct {
	method, path, contentType string
	form                      url.Values
}

func newPushover(t *testing.T, status int) (*pushover, *httptest.Server) {
	p := &pushover{status: status}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		p.mu.Lock()
		p.calls = append(p.calls, call{r.Method, r.URL.Path, r.Header.Get("Content-Type"), r.PostForm})
		p.mu.Unlock()
		w.WriteHeader(p.status)
		_, _ = w.Write([]byte(`{"status":1}`))
	}))
	t.Cleanup(srv.Close)
	return p, srv
}

func keys() config.Env { return config.Env{PushoverUser: "user-key", PushoverToken: "api-token"} }

func TestSilentWithoutKeys(t *testing.T) {
	p, srv := newPushover(t, 200)
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	for _, env := range []config.Env{{}, {PushoverUser: "user-key"}, {PushoverToken: "api-token"}} {
		n := New(env, Options{APIURL: srv.URL + "/1/messages.json", Logger: log})
		sent, err := n.Send(context.Background(), Notification{Title: "t", Message: "m"})
		if sent || err != nil {
			t.Fatalf("%+v: sent=%v err=%v", env, sent, err)
		}
	}
	if len(p.calls) != 0 {
		t.Fatalf("made %d requests", len(p.calls))
	}
	if !strings.Contains(logs.String(), "Pushover keys not configured, skipping push notification") {
		t.Fatalf("log: %s", logs.String())
	}
}

func TestPostsToPushover(t *testing.T) {
	p, srv := newPushover(t, 200)
	n := New(keys(), Options{APIURL: srv.URL + "/1/messages.json"})
	sent, err := n.Send(context.Background(), Notification{
		Title: "Server started", Message: "on port 3000", Priority: 1,
		URL: "https://example.com", URLTitle: "Open",
	})
	if !sent || err != nil {
		t.Fatalf("sent=%v err=%v", sent, err)
	}
	if len(p.calls) != 1 {
		t.Fatalf("%d calls", len(p.calls))
	}
	c := p.calls[0]
	if c.method != "POST" || c.path != "/1/messages.json" || c.contentType != "application/x-www-form-urlencoded" {
		t.Fatalf("%+v", c)
	}
	want := url.Values{
		"token": {"api-token"}, "user": {"user-key"}, "title": {"Server started"},
		"message": {"on port 3000"}, "priority": {"1"}, "url": {"https://example.com"}, "url_title": {"Open"},
	}
	if c.form.Encode() != want.Encode() {
		t.Fatalf("form %s\nwant %s", c.form.Encode(), want.Encode())
	}
}

func TestDefaultsAndStartupPing(t *testing.T) {
	p, srv := newPushover(t, 200)
	n := New(keys(), Options{APIURL: srv.URL})
	if err := n.SendServerStartup(context.Background(), 3000, "test"); err != nil {
		t.Fatal(err)
	}
	f := p.calls[0].form
	if f.Get("title") != "Server started" || f.Get("message") != "Server is running on port 3000 in test mode" || f.Get("priority") != "0" {
		t.Fatalf("%v", f)
	}
	if _, has := f["url"]; has {
		t.Fatalf("url sent without one: %v", f)
	}
	if _, has := f["url_title"]; has {
		t.Fatalf("url_title sent without one: %v", f)
	}
}

func TestRejectedRequestIsAnError(t *testing.T) {
	_, srv := newPushover(t, 400)
	n := New(keys(), Options{APIURL: srv.URL})
	sent, err := n.Send(context.Background(), Notification{Title: "t", Message: "m"})
	if sent || err == nil || err.Error() != "Pushover request failed with status 400" {
		t.Fatalf("sent=%v err=%v", sent, err)
	}
}
