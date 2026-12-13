package server

import (
	"fmt"
	"net/http"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
)

// PlaygroundKeyID is the key id the playground's requests are logged and
// charged under. Real key ids are 8 base62 characters, so this one can never
// collide with a key someone created.
const PlaygroundKeyID = "playground"

// adminPlaygroundChat is POST /admin/api/playground/chat: the admin page's
// playground (ADR-0035). The body is an OpenAI Chat Completions request,
// and it takes the same path a client's request does (routing, fallbacks,
// retries, translation, streaming, the request log), so what the playground
// shows is what an app would get.
//
// The admin token already proved who is asking, so instead of a virtual key
// the request runs as the built-in playground identity: every model, no
// rate limits or budget, and the gateway's body size limit. Its bodies are
// not stored, like any key that has not opted in (ADR-0028).
//
// With ?key=<key id> it runs as that key instead: its allowlist, rate
// limits and budget apply and the request is logged under it, so the admin
// can check what an app with that key would get without its secret.
func (s *Server) adminPlaygroundChat(w http.ResponseWriter, r *http.Request) {
	snap := s.st.Load()
	k := &config.Key{ID: PlaygroundKeyID, Name: "Playground",
		Limits: config.Limits{MaxBodyBytes: snap.Defaults.KeyLimits.MaxBodyBytes}}
	if id := r.URL.Query().Get("key"); id != "" {
		as, status, err := playgroundKey(snap, id, s.now())
		if err != nil {
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
		k = as
	}
	s.unifiedChat(w, r, schema.FormatOpenAI, k)
}

// playgroundKey finds the key the playground runs as, refusing one an app
// could not use either.
func playgroundKey(snap *config.Snapshot, id string, now time.Time) (*config.Key, int, error) {
	k := snap.Keys[id]
	switch {
	case k == nil:
		return nil, http.StatusNotFound, fmt.Errorf("no key with id %q: pick one from the Keys page", id)
	case k.Revoked:
		return nil, http.StatusForbidden, fmt.Errorf("key %s is revoked", k.Name)
	case !k.ExpiresAt.IsZero() && now.After(k.ExpiresAt):
		return nil, http.StatusForbidden, fmt.Errorf("key %s has expired", k.Name)
	}
	return k, 0, nil
}
