package auth

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
)

func TestGenerateCheck(t *testing.T) {
	full, id, hash := Generate()
	if !strings.HasPrefix(full, "tgw_") || len(full) != 4+8+1+43 {
		t.Fatalf("bad key %q", full)
	}
	s := &config.Snapshot{Keys: map[string]*config.Key{id: {ID: id, Hash: hash}}}
	now := time.Now()
	if k, err := Check(s, full, now); err != nil || k.ID != id {
		t.Fatalf("Check = %v, %v", k, err)
	}
	if _, err := Check(s, full[:len(full)-1]+"x", now); err == nil {
		t.Fatal("wrong secret accepted")
	}
	other, _, _ := Generate()
	if _, err := Check(s, other, now); err != ErrInvalid {
		t.Fatalf("unknown id: %v", err)
	}
	s.Keys[id].ExpiresAt = now.Add(-time.Second)
	if _, err := Check(s, full, now); err != ErrExpired {
		t.Fatalf("expired: %v", err)
	}
	s.Keys[id].Revoked = true
	if _, err := Check(s, full, now); err != ErrRevoked {
		t.Fatalf("revoked: %v", err)
	}
	if _, err := Check(s, "sk-abc", now); err != ErrMalformed {
		t.Fatal("malformed")
	}
	if _, err := Check(s, full[:len(full)-3], now); err != ErrTruncated {
		t.Fatalf("truncated: %v", err)
	}
}

func TestFromRequest(t *testing.T) {
	r := httptest.NewRequest("GET", "/x?key=q", nil)
	if FromRequest(r, false) != "" || FromRequest(r, true) != "q" {
		t.Fatal("query")
	}
	r.Header.Set("x-api-key", "a")
	if FromRequest(r, true) != "a" {
		t.Fatal("x-api-key")
	}
	r.Header.Set("Authorization", "Bearer b")
	if FromRequest(r, true) != "b" {
		t.Fatal("bearer")
	}
}

func TestUniform(t *testing.T) {
	counts := map[byte]int{}
	for range 2000 {
		for _, c := range []byte(randomString(43)) {
			counts[c]++
		}
	}
	if len(counts) != 62 {
		t.Fatalf("saw %d letters", len(counts))
	}
}
