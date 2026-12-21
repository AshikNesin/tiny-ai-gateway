package storage

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"time"
)

// Memory is an in-memory Adapter for tests and quick experiments.
type Memory struct {
	mu      sync.Mutex
	now     func() time.Time
	objects map[string]memoryEntry
}

type memoryEntry struct {
	bytes       []byte
	contentType string
	modified    time.Time
}

// NewMemory returns an empty Memory adapter. now may be nil (time.Now).
func NewMemory(now func() time.Time) *Memory {
	if now == nil {
		now = time.Now
	}
	return &Memory{now: now, objects: map[string]memoryEntry{}}
}

// Name is "memory".
func (m *Memory) Name() string { return "memory" }

func (e memoryEntry) object(key string) Object {
	t := e.modified
	return Object{Key: key, Size: int64(len(e.bytes)), ContentType: e.contentType, LastModified: &t}
}

// Put stores body under key.
func (m *Memory) Put(_ context.Context, key string, body io.Reader, contentType string) (Object, error) {
	if err := checkKey(key); err != nil {
		return Object{}, err
	}
	b, err := io.ReadAll(body)
	if err != nil {
		return Object{}, err
	}
	if contentType == "" {
		contentType = octetStream
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e := memoryEntry{bytes: b, contentType: contentType, modified: m.now()}
	m.objects[key] = e
	return e.object(key), nil
}

// Open returns a reader over a copy of the object's bytes.
func (m *Memory) Open(_ context.Context, key string) (io.ReadCloser, Object, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.objects[key]
	if !ok {
		return nil, Object{}, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	return io.NopCloser(bytes.NewReader(bytes.Clone(e.bytes))), e.object(key), nil
}

// Head describes the object at key.
func (m *Memory) Head(_ context.Context, key string) (Object, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.objects[key]
	if !ok {
		return Object{}, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	return e.object(key), nil
}

// Delete removes keys, ignoring missing ones.
func (m *Memory) Delete(_ context.Context, keys []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range keys {
		delete(m.objects, k)
	}
	return nil
}

// List returns one page of keys.
func (m *Memory) List(_ context.Context, opts ListOptions) (ListResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := make([]string, 0, len(m.objects))
	for k := range m.objects {
		keys = append(keys, k)
	}
	objects, prefixes, cursor, err := listKeys(keys, opts)
	if err != nil {
		return ListResult{}, err
	}
	res := ListResult{Prefixes: prefixes, Cursor: cursor}
	for _, k := range objects {
		res.Objects = append(res.Objects, m.objects[k].object(k))
	}
	return res, nil
}

// Copy replaces `to` with `from`'s bytes and content type.
func (m *Memory) Copy(_ context.Context, from, to string) error {
	if err := checkKey(to); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.objects[from]
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, from)
	}
	m.objects[to] = memoryEntry{bytes: bytes.Clone(e.bytes), contentType: e.contentType, modified: m.now()}
	return nil
}
