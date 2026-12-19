// Gateway keys (virtual keys): creating and checking them.
//
// A virtual key looks like tgw_<id>_<secret>. The id (8 chars) is public and
// is used to find the key; the secret (43 base62 chars, about 256 bits) is
// never stored, only its SHA-256 hash. Verification hashes the presented
// secret and compares in constant time. See learn/06-auth-and-virtual-keys.md and
// ADR-0007.

package gateway

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"
)

const (
	prefix    = "tgw_"
	idLen     = 8
	secretLen = 43
	alphabet  = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
)

// Errors returned by checkKey. All map to 401 except errModelNotAllowed (403).
var (
	errKeyMissing      = errors.New("missing API key: send a gateway key (tgw_...) as the API key")
	errKeyMalformed    = errors.New("malformed API key: expected a gateway key (tgw_...), not a provider key")
	errKeyTruncated    = errors.New("this gateway key looks truncated (wrong length): copy the whole tgw_... key")
	errKeyInvalid      = errors.New("invalid API key")
	errKeyRevoked      = errors.New("API key revoked")
	errKeyExpired      = errors.New("API key expired")
	errModelNotAllowed = errors.New("this key may not use that model")
)

// generateKey returns a new full key, its id and the SHA-256 of its secret.
func generateKey() (full, id string, hash [sha256.Size]byte) {
	id = randomString(idLen)
	sec := randomString(secretLen)
	return prefix + id + "_" + sec, id, sha256.Sum256([]byte(sec))
}

// randomString draws base62 characters without bias by rejection sampling:
// bytes 248..255 are thrown away because 256 is not a multiple of 62, and
// keeping them would make the first 8 letters slightly more likely.
func randomString(n int) string {
	out := make([]byte, 0, n)
	buf := make([]byte, n+n/4+8)
	for len(out) < n {
		rand.Read(buf) // never fails (Go 1.24+)
		for _, b := range buf {
			if b < 248 && len(out) < n {
				out = append(out, alphabet[b%62])
			}
		}
	}
	return string(out)
}

// ParseKey splits a full key into id and secret.
func ParseKey(full string) (id, sec string, err error) {
	rest, ok := strings.CutPrefix(full, prefix)
	if !ok {
		return "", "", errKeyMalformed
	}
	if len(rest) != idLen+1+secretLen || rest[idLen] != '_' {
		return "", "", errKeyTruncated
	}
	return rest[:idLen], rest[idLen+1:], nil
}

// dummy is compared against when the id is unknown, so a miss costs the
// same time as a hit and timing does not reveal which ids exist.
var dummy = sha256.Sum256([]byte("tiny-ai-gateway"))

// checkKey verifies a presented key against the snapshot.
func checkKey(s *Snapshot, full string, now time.Time) (*Caller, error) {
	if full == "" {
		return nil, errKeyMissing
	}
	id, sec, err := ParseKey(full)
	if err != nil {
		return nil, err
	}
	got := sha256.Sum256([]byte(sec))
	k := s.Keys[id]
	want := dummy
	if k != nil {
		want = k.Hash
	}
	if subtle.ConstantTimeCompare(got[:], want[:]) != 1 || k == nil {
		return nil, errKeyInvalid
	}
	if k.Revoked {
		return nil, errKeyRevoked
	}
	if !k.ExpiresAt.IsZero() && now.After(k.ExpiresAt) {
		return nil, errKeyExpired
	}
	return k, nil
}

// FromRequest finds the presented key. Clients put it in different places:
// OpenAI SDKs use Authorization: Bearer, Anthropic SDKs and Claude Code use
// x-api-key, Gemini SDKs use x-goog-api-key or ?key=.
func keyFromRequest(r *http.Request, allowQuery bool) string {
	if v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return strings.TrimSpace(v)
	}
	if v := r.Header.Get("X-Api-Key"); v != "" {
		return v
	}
	if v := r.Header.Get("X-Goog-Api-Key"); v != "" {
		return v
	}
	if allowQuery {
		return r.URL.Query().Get("key")
	}
	return ""
}

// Status returns the HTTP status for an auth error.
func keyErrStatus(err error) int {
	if errors.Is(err, errModelNotAllowed) {
		return http.StatusForbidden
	}
	return http.StatusUnauthorized
}
