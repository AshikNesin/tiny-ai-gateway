package kv

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/schema"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/sqlitedb"
)

type clock struct{ t atomic.Int64 }

func (c *clock) now() time.Time          { return time.UnixMilli(c.t.Load()) }
func (c *clock) advance(d time.Duration) { c.t.Add(d.Milliseconds()) }

func newStore(t *testing.T) (*Store, *clock) {
	t.Helper()
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "kv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := schema.Migrate(db); err != nil {
		t.Fatal(err)
	}
	c := &clock{}
	c.t.Store(1_700_000_000_000)
	return New(db, c.now), c
}

func TestSetGetExpire(t *testing.T) {
	s, c := newStore(t)
	ctx := t.Context()
	if err := s.Set(ctx, "a", map[string]int{"n": 1}, time.Minute); err != nil {
		t.Fatal(err)
	}
	var v map[string]int
	if ok, err := s.Get(ctx, "a", &v); !ok || err != nil || v["n"] != 1 {
		t.Fatalf("get: %v %v %v", ok, err, v)
	}
	c.advance(time.Minute)
	if ok, _ := s.Get(ctx, "a", &v); ok {
		t.Fatal("expired value returned")
	}
	if n, _ := s.PurgeExpired(ctx); n != 1 {
		t.Fatalf("purged %d, want 1", n)
	}
}

func TestAddWritesOnlyWhenFree(t *testing.T) {
	s, c := newStore(t)
	ctx := t.Context()
	if ok, _ := s.Add(ctx, "k", "first", time.Second); !ok {
		t.Fatal("first add refused")
	}
	if ok, _ := s.Add(ctx, "k", "second", time.Second); ok {
		t.Fatal("second add over a live key accepted")
	}
	c.advance(time.Second)
	if ok, _ := s.Add(ctx, "k", "third", 0); !ok {
		t.Fatal("add over an expired key refused")
	}
	var v string
	s.Get(ctx, "k", &v)
	if v != "third" {
		t.Fatalf("value %q", v)
	}
	if ok, _ := s.Add(ctx, "k", "fourth", 0); ok {
		t.Fatal("add over a never-expiring key accepted")
	}
}

func TestTakeIsSingleUse(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	s.Set(ctx, "challenge", "abc", time.Minute)
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var v string
			if ok, err := s.Take(ctx, "challenge", &v); ok && err == nil && v == "abc" {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("%d takes won, want 1", wins.Load())
	}
}

func TestClaimOncePerInterval(t *testing.T) {
	s, c := newStore(t)
	ctx := t.Context()
	if ok, _ := s.Claim(ctx, "housekeeping", 10*time.Minute); !ok {
		t.Fatal("first claim refused")
	}
	c.advance(9 * time.Minute)
	if ok, _ := s.Claim(ctx, "housekeeping", 10*time.Minute); ok {
		t.Fatal("claim inside the interval accepted")
	}
	c.advance(time.Minute)
	if ok, _ := s.Claim(ctx, "housekeeping", 10*time.Minute); !ok {
		t.Fatal("claim after the interval refused")
	}
}

func TestNamespacesListAndClearAreCaseSensitive(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	users := s.Namespace("users")
	users.Set(ctx, "a:1", 1, 0)
	users.Set(ctx, "a:2", 2, 0)
	users.Set(ctx, "A:3", 3, 0)
	s.Set(ctx, "a:9", 9, 0) // outside the namespace

	list, err := users.List(ctx, "a:")
	if err != nil || len(list) != 2 || list[0].Key != "a:1" || string(list[1].Value) != "2" {
		t.Fatalf("list %+v %v", list, err)
	}
	if n, _ := users.Clear(ctx, "a:"); n != 2 {
		t.Fatalf("cleared %d, want 2", n)
	}
	if ok, _ := users.Has(ctx, "A:3"); !ok {
		t.Fatal("clear removed a key of other case")
	}
	if ok, _ := s.Has(ctx, "a:9"); !ok {
		t.Fatal("clear reached outside its namespace")
	}
}
