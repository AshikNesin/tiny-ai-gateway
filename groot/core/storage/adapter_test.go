package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// adapters runs fn against a fresh Memory and a fresh Local adapter.
func adapters(t *testing.T, fn func(t *testing.T, a Adapter)) {
	t.Run("memory", func(t *testing.T) { fn(t, NewMemory(nil)) })
	t.Run("local", func(t *testing.T) {
		l, err := NewLocal(filepath.Join(t.TempDir(), "uploads"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		fn(t, l)
	})
}

func put(t *testing.T, a Adapter, key, body, contentType string) Object {
	t.Helper()
	obj, err := a.Put(context.Background(), key, strings.NewReader(body), contentType)
	if err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	return obj
}

func TestAdapterContract(t *testing.T) {
	ctx := context.Background()
	adapters(t, func(t *testing.T, a Adapter) {
		obj := put(t, a, "docs/report.txt", "hello", "text/plain")
		if obj.Key != "docs/report.txt" || obj.Size != 5 || obj.ContentType != "text/plain" || obj.LastModified == nil {
			t.Fatalf("put returned %+v", obj)
		}
		b, got, err := ReadAll(ctx, a, "docs/report.txt")
		if err != nil || string(b) != "hello" || got.Size != 5 {
			t.Fatalf("read = %q %+v %v", b, got, err)
		}
		put(t, a, "docs/report.txt", "replaced!", "text/plain")
		if h, err := a.Head(ctx, "docs/report.txt"); err != nil || h.Size != 9 {
			t.Fatalf("head after overwrite = %+v %v", h, err)
		}
		if _, err := a.Head(ctx, "docs/none.txt"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("head missing: %v", err)
		}
		if _, _, err := a.Open(ctx, "docs/report.txt/deeper"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("open under a file: %v", err)
		}

		put(t, a, "docs/sub/a.txt", "a", "")
		put(t, a, "docs/sub/b.txt", "b", "")
		put(t, a, "docs2/c.txt", "c", "")
		put(t, a, "top.txt", "t", "")

		page, err := a.List(ctx, ListOptions{Prefix: "docs/", Delimiter: "/"})
		if err != nil {
			t.Fatal(err)
		}
		if keys(page.Objects) != "docs/report.txt" || !reflect.DeepEqual(page.Prefixes, []string{"docs/sub/"}) || page.Cursor != "" {
			t.Fatalf("folder listing = %v %v %q", keys(page.Objects), page.Prefixes, page.Cursor)
		}
		root, _ := a.List(ctx, ListOptions{Delimiter: "/"})
		if keys(root.Objects) != "top.txt" || !reflect.DeepEqual(root.Prefixes, []string{"docs/", "docs2/"}) {
			t.Fatalf("root listing = %v %v", keys(root.Objects), root.Prefixes)
		}

		// Paging: two at a time over every key under docs.
		var seen []string
		opts := ListOptions{Prefix: "docs", Limit: 2}
		for {
			p, err := a.List(ctx, opts)
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range p.Objects {
				seen = append(seen, o.Key)
			}
			if p.Cursor == "" {
				break
			}
			opts.Cursor = p.Cursor
		}
		want := []string{"docs/report.txt", "docs/sub/a.txt", "docs/sub/b.txt", "docs2/c.txt"}
		if !reflect.DeepEqual(seen, want) {
			t.Fatalf("paged = %v", seen)
		}

		if err := a.Copy(ctx, "docs/sub/a.txt", "copied/a.txt"); err != nil {
			t.Fatal(err)
		}
		if b, _, _ := ReadAll(ctx, a, "copied/a.txt"); string(b) != "a" {
			t.Fatalf("copy = %q", b)
		}
		if err := a.Copy(ctx, "nope.txt", "x.txt"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("copy missing: %v", err)
		}

		if err := a.Delete(ctx, []string{"docs/sub/a.txt", "docs/sub/b.txt", "never.txt"}); err != nil {
			t.Fatal(err)
		}
		page, _ = a.List(ctx, ListOptions{Prefix: "docs/", Delimiter: "/"})
		if len(page.Prefixes) != 0 {
			t.Fatalf("emptied folder still listed: %v", page.Prefixes)
		}
	})
}

func keys(objs []Object) string {
	var k []string
	for _, o := range objs {
		k = append(k, o.Key)
	}
	return strings.Join(k, ",")
}

func TestAdaptersRefuseKeysThatEscape(t *testing.T) {
	ctx := context.Background()
	adapters(t, func(t *testing.T, a Adapter) {
		for _, key := range []string{"../escape.txt", "a/../../escape.txt", "/abs.txt", "a//b", `a\..\b`, "."} {
			if _, err := a.Put(ctx, key, strings.NewReader("x"), ""); !errors.Is(err, ErrInvalidKey) {
				t.Errorf("put %q: err = %v", key, err)
			}
		}
	})
}

func TestLocalDoesNotFollowSymlinksOutOfRoot(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("top secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "uploads")
	l, err := NewLocal(root)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}

	if b, _, err := ReadAll(ctx, l, "link/secret.txt"); err == nil {
		t.Fatalf("read through a symlink out of the root: %q", b)
	}
	if _, err := l.Put(ctx, "link/planted.txt", strings.NewReader("x"), ""); err == nil {
		t.Fatal("wrote through a symlink out of the root")
	}
	if _, err := os.Stat(filepath.Join(outside, "planted.txt")); !os.IsNotExist(err) {
		t.Fatalf("planted file exists outside the root: %v", err)
	}
}

func TestLocalContentTypeComesFromTheExtension(t *testing.T) {
	l, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	cases := map[string]string{"a.PNG": "image/png", "b.json": "application/json", "c": "application/octet-stream", "d.weird": "application/octet-stream"}
	for key, want := range cases {
		if got := put(t, l, key, "x", "text/plain").ContentType; got != want {
			t.Errorf("%s: %s, want %s", key, got, want)
		}
	}
}

func TestMemoryStampsLastModifiedFromItsClock(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 8_000_000, time.UTC)
	m := NewMemory(func() time.Time { return at })
	if obj := put(t, m, "a.txt", "x", ""); !obj.LastModified.Equal(at) || obj.ContentType != "application/octet-stream" {
		t.Fatalf("got %+v", obj)
	}
}
