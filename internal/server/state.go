package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/db"
	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/upstream"
)

// State holds the live configuration snapshot and rebuilds it when
// gateway.yaml or the keys table change. Requests call Load, which is one
// atomic read; they never wait for a reload. See learn/05-config-and-snapshots.md.
type State struct {
	path string
	db   *db.DB
	pool *upstream.Pool
	snap atomic.Pointer[config.Snapshot]

	mu      sync.Mutex // serializes rebuilds
	file    *config.File
	fileMod time.Time
	keysVer string
}

// NewState loads the config file and keys. It fails if either is invalid:
// the gateway does not start on a broken config.
func NewState(path string, d *db.DB, pool *upstream.Pool) (*State, error) {
	st := &State{path: path, db: d, pool: pool}
	if err := st.ReloadFile(); err != nil {
		return nil, err
	}
	return st, nil
}

// Load returns the current snapshot.
func (st *State) Load() *config.Snapshot { return st.snap.Load() }

// Store replaces the snapshot (tests use this directly).
func (st *State) Store(s *config.Snapshot) { st.snap.Store(s) }

// ReloadFile re-reads gateway.yaml and the keys. On error the old snapshot
// stays in place.
func (st *State) ReloadFile() error {
	st.mu.Lock()
	defer st.mu.Unlock()
	f, mod, err := readConfig(st.path)
	if err != nil {
		return err
	}
	if err := st.rebuild(f); err != nil {
		return err
	}
	st.file, st.fileMod = f, mod
	return nil
}

// readConfig parses the config file. A missing file is an empty config:
// providers then come from their environment variables alone.
func readConfig(path string) (*config.File, time.Time, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &config.File{}, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	f, err := config.Parse(b)
	return f, info.ModTime(), err
}

// ReloadKeys rebuilds from the last good file with fresh keys.
func (st *State) ReloadKeys() error {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.rebuild(st.file)
}

func (st *State) rebuild(f *config.File) error {
	ver, err := st.db.KeysVersion()
	if err != nil {
		return err
	}
	keys, err := st.db.ListKeys()
	if err != nil {
		return err
	}
	s, err := config.Build(f, keys, st.pool.ClientFor)
	if err != nil {
		return fmt.Errorf("invalid config:\n%w", err)
	}
	st.snap.Store(s)
	st.keysVer = ver
	return nil
}

// Watch polls for changes: the keys table every second (so a revoked key
// stops working within about a second) and the file's modification time
// every two seconds. SIGHUP handling lives in main and calls ReloadFile.
func (st *State) Watch(ctx context.Context) {
	keys := time.NewTicker(time.Second)
	file := time.NewTicker(2 * time.Second)
	defer keys.Stop()
	defer file.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-keys.C:
			ver, err := st.db.KeysVersion()
			st.mu.Lock()
			changed := err == nil && ver != st.keysVer
			st.mu.Unlock()
			if changed {
				if err := st.ReloadKeys(); err != nil {
					slog.Error("reload keys", "err", err)
				} else {
					slog.Info("keys reloaded")
				}
			}
		case <-file.C:
			var mod time.Time // zero when the file does not exist
			if info, err := os.Stat(st.path); err == nil {
				mod = info.ModTime()
			}
			st.mu.Lock()
			changed := !mod.Equal(st.fileMod)
			st.mu.Unlock()
			if changed {
				if err := st.ReloadFile(); err != nil {
					slog.Error("config reload failed; keeping the previous config", "err", err)
					st.mu.Lock()
					st.fileMod = mod // do not retry until it changes again
					st.mu.Unlock()
				} else {
					slog.Info("config reloaded", "path", st.path)
				}
			}
		}
	}
}
