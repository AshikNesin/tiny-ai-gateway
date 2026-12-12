package server

import (
	"net/http"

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
func (s *Server) adminPlaygroundChat(w http.ResponseWriter, r *http.Request) {
	snap := s.st.Load()
	k := &config.Key{ID: PlaygroundKeyID, Name: "Playground",
		Limits: config.Limits{MaxBodyBytes: snap.Defaults.KeyLimits.MaxBodyBytes}}
	s.unifiedChat(w, r, schema.FormatOpenAI, k)
}
