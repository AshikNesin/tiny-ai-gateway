package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGenerateCheck(t *testing.T) {
	full, id, hash := generateKey()
	if !strings.HasPrefix(full, "tgw_") || len(full) != 4+8+1+43 {
		t.Fatalf("bad key %q", full)
	}
	s := &Snapshot{Keys: map[string]*Caller{id: {ID: id, Hash: hash}}}
	now := time.Now()
	if k, err := checkKey(s, full, now); err != nil || k.ID != id {
		t.Fatalf("Check = %v, %v", k, err)
	}
	if _, err := checkKey(s, full[:len(full)-1]+"x", now); err == nil {
		t.Fatal("wrong secret accepted")
	}
	other, _, _ := generateKey()
	if _, err := checkKey(s, other, now); err != errKeyInvalid {
		t.Fatalf("unknown id: %v", err)
	}
	s.Keys[id].ExpiresAt = now.Add(-time.Second)
	if _, err := checkKey(s, full, now); err != errKeyExpired {
		t.Fatalf("expired: %v", err)
	}
	s.Keys[id].Revoked = true
	if _, err := checkKey(s, full, now); err != errKeyRevoked {
		t.Fatalf("revoked: %v", err)
	}
	if _, err := checkKey(s, "sk-abc", now); err != errKeyMalformed {
		t.Fatal("malformed")
	}
	if _, err := checkKey(s, full[:len(full)-3], now); err != errKeyTruncated {
		t.Fatalf("truncated: %v", err)
	}
}

func TestFromRequest(t *testing.T) {
	r := httptest.NewRequest("GET", "/x?key=q", nil)
	if keyFromRequest(r, false) != "" || keyFromRequest(r, true) != "q" {
		t.Fatal("query")
	}
	r.Header.Set("x-api-key", "a")
	if keyFromRequest(r, true) != "a" {
		t.Fatal("x-api-key")
	}
	r.Header.Set("Authorization", "Bearer b")
	if keyFromRequest(r, true) != "b" {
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
