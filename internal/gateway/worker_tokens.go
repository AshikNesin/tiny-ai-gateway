package gateway

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/store"
)

// Worker tokens authenticate tiny-ai-worker processes against the
// gateway's /backstage/workers/... endpoints. They are separate from
// admin tokens and virtual keys, scoped to worker endpoints only, and
// revocable (ADR-0054).
const workerTokenPrefix = "tgww_"

var (
	errWorkerTokenMissing   = errors.New("missing worker token: set TINY_AIGW_WORKER_TOKEN to a worker token created on the gateway")
	errWorkerTokenMalformed = errors.New("malformed worker token: expected a worker token (tgww_...)")
	errWorkerTokenInvalid   = errors.New("worker token is invalid or revoked: create a new one on the gateway")
)

func generateWorkerToken() (full, id string, hash [sha256.Size]byte) {
	id = randomString(idLen)
	sec := randomString(secretLen)
	return workerTokenPrefix + id + "_" + sec, id, sha256.Sum256([]byte(sec))
}

func parseWorkerToken(full string) (id, sec string, err error) {
	rest, ok := strings.CutPrefix(full, workerTokenPrefix)
	if !ok {
		return "", "", errWorkerTokenMalformed
	}
	if len(rest) != idLen+1+secretLen || rest[idLen] != '_' {
		return "", "", errWorkerTokenMalformed
	}
	return rest[:idLen], rest[idLen+1:], nil
}

// CreateWorkerToken makes a worker token and stores its hash. The full
// token is returned once and never again.
func CreateWorkerToken(d *store.DB, name string) (string, store.WorkerTokenRecord, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", store.WorkerTokenRecord{}, errors.New("name is required")
	}
	full, id, hash := generateWorkerToken()
	rec := store.WorkerTokenRecord{ID: id, SecretHash: hash[:], Name: name, CreatedAt: time.Now().UTC()}
	if err := d.CreateWorkerToken(rec); err != nil {
		return "", store.WorkerTokenRecord{}, err
	}
	return full, rec, nil
}

// workerAuth checks a presented worker token and passes the token record
// to next. It is used instead of adminAuth for /backstage/workers/... so a
// worker token cannot call admin endpoints, and an admin token is not a
// worker credential.
func (s *Server) workerAuth(next func(http.ResponseWriter, *http.Request, store.WorkerTokenRecord)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		full, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		full = strings.TrimSpace(full)
		if full == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": errWorkerTokenMissing.Error()})
			return
		}
		id, sec, err := parseWorkerToken(full)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
			return
		}
		rec, err := s.db.WorkerToken(id)
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": errWorkerTokenInvalid.Error()})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		got := sha256.Sum256([]byte(sec))
		if rec.RevokedAt != nil || subtle.ConstantTimeCompare(got[:], rec.SecretHash) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": errWorkerTokenInvalid.Error()})
			return
		}
		next(w, r, rec)
	}
}

func (s *Server) adminListWorkerTokens(w http.ResponseWriter, r *http.Request) {
	toks, err := s.db.ListWorkerTokens()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, toks)
}

func (s *Server) adminCreateWorkerToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if err := readJSONBody(w, r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	full, rec, err := CreateWorkerToken(s.db, in.Name)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"token": full, "record": rec,
		"note": "store this token now: it cannot be shown again; set TINY_AIGW_WORKER_TOKEN on the worker"})
}

func (s *Server) adminRevokeWorkerToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := s.db.RevokeWorkerToken(id)
	if errors.Is(err, store.ErrAlreadyRevoked) {
		s.workers.closeToken(id)
		writeJSON(w, http.StatusOK, map[string]string{"status": "already revoked"})
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such worker token"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.workers.closeToken(id)
	writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}

func (s *Server) adminListWorkers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.workers.list())
}

// readJSONBody decodes a small JSON body, capped and without unknown fields.
func readJSONBody(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
