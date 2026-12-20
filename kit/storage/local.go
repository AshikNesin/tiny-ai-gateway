package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
)

// Local stores objects as plain files under a root directory (groot's
// localStorage). The content type comes from the extension, and
// directories a delete leaves empty are pruned so folders disappear as on
// an object store. Every file operation goes through os.Root, so neither
// a "../" key nor a symlink inside the root reaches outside it; keys that
// are not clean paths (ValidKey) are refused with ErrInvalidKey.
type Local struct {
	root *os.Root
}

// NewLocal opens (creating it if needed) dir as a Local adapter.
func NewLocal(dir string) (*Local, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("storage: create uploads dir: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("storage: open uploads dir: %w", err)
	}
	return &Local{root: root}, nil
}

// Close releases the root directory.
func (l *Local) Close() error { return l.root.Close() }

// Name is "local".
func (l *Local) Name() string { return "local" }

// missing reports a stat failure that means "no such object": the path
// does not exist, or a parent of it is a file.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

func (l *Local) head(key string) (Object, error) {
	if err := checkKey(key); err != nil {
		return Object{}, err
	}
	info, err := l.root.Stat(key)
	if err != nil && !missing(err) {
		return Object{}, err
	}
	if err != nil || !info.Mode().IsRegular() {
		return Object{}, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	t := info.ModTime()
	return Object{Key: key, Size: info.Size(), ContentType: ContentTypeOf(key), LastModified: &t}, nil
}

// Head describes the file at key.
func (l *Local) Head(_ context.Context, key string) (Object, error) { return l.head(key) }

func tempName(key string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return key + "." + hex.EncodeToString(b[:]) + ".tmp"
}

// writeFile writes body beside key, then renames it over key: an
// interrupted overwrite leaves the previous object intact.
func (l *Local) writeFile(key string, body io.Reader) error {
	if dir := path.Dir(key); dir != "." {
		if err := l.root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	temp := tempName(key)
	f, err := l.root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = l.root.Rename(temp, key)
	}
	if err != nil {
		_ = l.root.Remove(temp)
	}
	return err
}

// Put writes body to the file at key; contentType is not stored.
func (l *Local) Put(_ context.Context, key string, body io.Reader, _ string) (Object, error) {
	if err := checkKey(key); err != nil {
		return Object{}, err
	}
	if err := l.writeFile(key, body); err != nil {
		return Object{}, err
	}
	return l.head(key)
}

// Open opens the file at key.
func (l *Local) Open(_ context.Context, key string) (io.ReadCloser, Object, error) {
	obj, err := l.head(key)
	if err != nil {
		return nil, Object{}, err
	}
	f, err := l.root.Open(key)
	if err != nil {
		if missing(err) {
			return nil, Object{}, fmt.Errorf("%w: %s", ErrNotFound, key)
		}
		return nil, Object{}, err
	}
	return f, obj, nil
}

// Delete removes the files at keys (ignoring missing ones) and prunes the
// directories left empty.
func (l *Local) Delete(_ context.Context, keys []string) error {
	for _, key := range keys {
		if _, err := l.head(key); err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return err
		}
		if err := l.root.Remove(key); err != nil && !missing(err) {
			return err
		}
		for dir := path.Dir(key); dir != "."; dir = path.Dir(dir) {
			if l.root.Remove(dir) != nil { // not empty (or gone): stop here
				break
			}
		}
	}
	return nil
}

// List walks the deepest directory that fully contains the prefix.
func (l *Local) List(_ context.Context, opts ListOptions) (ListResult, error) {
	start := "."
	if i := strings.LastIndex(opts.Prefix, "/"); i > 0 {
		start = opts.Prefix[:i]
		if !ValidKey(start) {
			return ListResult{}, nil
		}
	}
	var keys []string
	err := fs.WalkDir(l.root.FS(), start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == start && missing(err) { // the folder does not exist
				return fs.SkipAll
			}
			return err
		}
		if d.Type().IsRegular() && ValidKey(p) {
			keys = append(keys, p)
		}
		return nil
	})
	if err != nil {
		return ListResult{}, err
	}
	objects, prefixes, cursor, err := listKeys(keys, opts)
	if err != nil {
		return ListResult{}, err
	}
	res := ListResult{Prefixes: prefixes, Cursor: cursor}
	for _, k := range objects {
		obj, err := l.head(k)
		if errors.Is(err, ErrNotFound) { // deleted since the walk
			continue
		}
		if err != nil {
			return ListResult{}, err
		}
		res.Objects = append(res.Objects, obj)
	}
	return res, nil
}

// Copy replaces the file at `to` with a copy of `from`.
func (l *Local) Copy(ctx context.Context, from, to string) error {
	if err := checkKey(to); err != nil {
		return err
	}
	rc, _, err := l.Open(ctx, from)
	if err != nil {
		return err
	}
	defer rc.Close()
	return l.writeFile(to, rc)
}
