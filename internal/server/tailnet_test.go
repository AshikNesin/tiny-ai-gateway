package server

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/db"
	"github.com/ashiknesin/tiny-ai-gateway/internal/auth"
	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/tailnet"
	"github.com/ashiknesin/tiny-ai-gateway/internal/tailnet/tailnettest"
)

// keylessGateway is a gateway whose tailnet has a laptop, a machine shared
// in from another tailnet, and a box the deny list names. Keyless requests
// act as the key it returns.
func keylessGateway(t *testing.T) (*gw, *tailnettest.Daemon, string) {
	t.Helper()
	g := newGateway(t)
	d := tailnettest.Start(t, "tail1234.ts.net")
	d.Add("100.64.0.1", tailnettest.Node{Name: "laptop.tail1234.ts.net.", User: "me@example.com"})
	d.Add("100.64.0.2", tailnettest.Node{Name: "shared-box.tail1234.ts.net.", User: "me@example.com"})
	d.Add("100.64.0.3", tailnettest.Node{Name: "friend.tail9999.ts.net.", User: "friend@example.com", Sharer: 7})
	g.s.tailnet = tailnet.New(d.Socket)
	_, rec, err := auth.Create(g.db, nil, auth.CreateRequest{Name: "tailnet"})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.st.ReloadKeys(); err != nil {
		t.Fatal(err)
	}
	setTailnet(t, g, config.TailnetFile{Key: rec.ID, Deny: []string{"100.64.0.2"}})
	return g, d, rec.ID
}

func setTailnet(t *testing.T, g *gw, tf config.TailnetFile) {
	t.Helper()
	_, info, err := g.st.Current()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.Change(info.Version, func(f *config.File) error { f.Tailnet = tf; return nil }); err != nil {
		t.Fatal(err)
	}
}

// from sends a chat request as if from addr, without a key unless one is given.
func (g *gw) from(addr, key string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody("fast", false)))
	req.RemoteAddr = addr
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	g.admin.ServeHTTP(w, req)
	return w
}

// rowWhere waits for a logged request that matches.
func (g *gw) rowWhere(t *testing.T, match func(db.RequestRow) bool) db.RequestRow {
	t.Helper()
	for range 200 {
		rows, _ := g.db.RecentRequests(50, "", time.Time{})
		for _, r := range rows {
			if match(r) {
				return r
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("no matching request row written")
	return db.RequestRow{}
}

func TestKeylessFromTailnet(t *testing.T) {
	g, _, id := keylessGateway(t)

	w := g.from("100.64.0.1:5000", "", "X-App-Name", "mimmi")
	if w.Code != 200 {
		t.Fatalf("laptop without a key: %d %s", w.Code, w.Body)
	}
	row := g.lastRow(t)
	if row.KeyID != id || row.App != "mimmi" || row.Client != "laptop" {
		t.Fatalf("row: key %q app %q client %q", row.KeyID, row.App, row.Client)
	}

	for _, tc := range []struct {
		name, addr string
		header     []string
	}{
		{"the internet", "203.0.113.5:5000", nil},
		{"a denied machine", "100.64.0.2:5000", nil},
		{"a machine shared in from another tailnet", "100.64.0.3:5000", nil},
		{"an unknown tailnet address", "100.64.0.9:5000", nil},
		{"a request a proxy forwarded", "100.64.0.1:5000", []string{"X-Forwarded-For", "203.0.113.5"}},
	} {
		w := g.from(tc.addr, "", tc.header...)
		if w.Code != 401 || !strings.Contains(w.Body.String(), "missing API key") {
			t.Errorf("%s: %d %s", tc.name, w.Code, w.Body)
		}
	}

	// A key still works from anywhere, and the app name is kept.
	w = g.from("203.0.113.5:5000", g.key, "X-OpenRouter-Title", "  pi\x07 ")
	if w.Code != 200 {
		t.Fatalf("with a key: %d %s", w.Code, w.Body)
	}
	row = g.rowWhere(t, func(r db.RequestRow) bool { return r.App == "pi" })
	if row.App != "pi" || row.Client != "" || row.KeyID == id {
		t.Fatalf("keyed row: key %q app %q client %q", row.KeyID, row.App, row.Client)
	}
	// A wrong key from the tailnet is refused, not served keyless.
	if w := g.from("100.64.0.1:5000", "tgw_wrong"); w.Code != 401 {
		t.Fatalf("bad key from the tailnet: %d", w.Code)
	}

	// /v1/models answers keyless too.
	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.RemoteAddr = "100.64.0.1:5000"
	rw := httptest.NewRecorder()
	g.admin.ServeHTTP(rw, req)
	if rw.Code != 200 {
		t.Fatalf("models: %d %s", rw.Code, rw.Body)
	}
}

func TestKeylessAllowList(t *testing.T) {
	g, _, id := keylessGateway(t)
	setTailnet(t, g, config.TailnetFile{Key: id, Allow: []string{"100.64.0.0/30"}, Deny: []string{"100.64.0.2"}})
	if w := g.from("100.64.0.1:5000", ""); w.Code != 200 {
		t.Fatalf("allowed: %d %s", w.Code, w.Body)
	}
	setTailnet(t, g, config.TailnetFile{Key: id, Allow: []string{"100.100.0.0/16"}})
	if w := g.from("100.64.0.1:5000", ""); w.Code != 401 {
		t.Fatalf("not on the allow list: %d", w.Code)
	}
}

func TestKeylessOffAndBroken(t *testing.T) {
	g, d, id := keylessGateway(t)

	// The tailnet key is revoked: keyless requests are refused with that reason.
	if err := g.db.RevokeKey(id); err != nil {
		t.Fatal(err)
	}
	g.st.ReloadKeys()
	if w := g.from("100.64.0.1:5000", ""); w.Code != 401 || !strings.Contains(w.Body.String(), "revoked") {
		t.Fatalf("revoked tailnet key: %d %s", w.Code, w.Body)
	}

	// Keyless access off: no key means no entry, even from the tailnet.
	setTailnet(t, g, config.TailnetFile{})
	if w := g.from("100.64.0.1:5000", ""); w.Code != 401 {
		t.Fatalf("off: %d", w.Code)
	}

	// tailscaled not answering is the gateway's problem: 503, retryable.
	_, rec, _ := auth.Create(g.db, nil, auth.CreateRequest{Name: "tailnet2"})
	g.st.ReloadKeys()
	setTailnet(t, g, config.TailnetFile{Key: rec.ID})
	g.s.tailnet = tailnet.New(d.Socket + ".gone")
	w := g.from("100.64.0.1:5000", "")
	if w.Code != 503 || w.Header().Get("X-Should-Retry") == "false" || strings.Contains(w.Body.String(), ".gone") {
		t.Fatalf("no daemon: %d %v %s", w.Code, w.Header(), w.Body)
	}
}

func TestTailnetSettingsAdmin(t *testing.T) {
	g, _, id := keylessGateway(t)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr, req.Host = "127.0.0.1:5000", "localhost"
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		g.admin.ServeHTTP(w, req)
		return w
	}
	w := call("GET", "/admin/api/config/all", "")
	if !strings.Contains(w.Body.String(), `"tailnet":{"key":"`+id+`","deny":["100.64.0.2"]}`) {
		t.Fatalf("settings do not show the tailnet: %s", w.Body)
	}
	v := func() string { _, info, _ := g.st.Current(); return strconv.FormatInt(info.Version, 10) }
	if w := call("PUT", "/admin/api/config/settings", `{"version":`+v()+`,"settings":{"tailnet":{"key":"nosuchid"}}}`); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown key: %d %s", w.Code, w.Body)
	}
	if w := call("PUT", "/admin/api/config/settings", `{"version":`+v()+`,"settings":{"tailnet":{"key":"`+id+`","allow":["nonsense"]}}}`); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad address: %d %s", w.Code, w.Body)
	}
	// A page that does not send the tailnet keeps it.
	if w := call("PUT", "/admin/api/config/settings", `{"version":`+v()+`,"settings":{"defaults":{}}}`); w.Code != 200 {
		t.Fatalf("settings without tailnet: %d %s", w.Code, w.Body)
	}
	if g.st.Load().Tailnet.Key == nil {
		t.Fatal("saving settings without the tailnet turned keyless access off")
	}
	if w := call("GET", "/admin/api/tailnet", ""); !strings.Contains(w.Body.String(), `"tailnet":"tail1234.ts.net"`) {
		t.Fatalf("tailnet status: %s", w.Body)
	}
}

func TestAppName(t *testing.T) {
	for _, tc := range []struct {
		headers []string
		want    string
	}{
		{nil, ""},
		{[]string{"X-Title", "old"}, "old"},
		{[]string{"X-Title", "old", "X-OpenRouter-Title", "or"}, "or"},
		{[]string{"X-Title", "old", "X-OpenRouter-Title", "or", "X-App-Name", "mimmi"}, "mimmi"},
		{[]string{"X-App-Name", " \tpi\x07 "}, "pi"},
		{[]string{"X-App-Name", strings.Repeat("é", 150)}, strings.Repeat("é", 100)},
	} {
		r := httptest.NewRequest("GET", "/v1/models", nil)
		for i := 0; i+1 < len(tc.headers); i += 2 {
			r.Header.Set(tc.headers[i], tc.headers[i+1])
		}
		if got := appName(r); got != tc.want {
			t.Errorf("%v: got %q, want %q", tc.headers, got, tc.want)
		}
	}
}
