package server

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/auth"
	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
)

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func authCheck(snap *config.Snapshot, r *http.Request, now time.Time) (*config.Key, error) {
	return auth.Check(snap, auth.FromRequest(r, false), now)
}
