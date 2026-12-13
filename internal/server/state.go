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

// State holds the live configuration snapshot and rebuilds it when the
// configuration or the keys change in SQLite. Requests call Load, which is
// one atomic read; they never wait for a reload. See
// learn/05-config-and-snapshots.md and ADR-0021.
type State struct {
	db   *db.DB
	pool *upstream.Pool
	snap atomic.Pointer[config.Snapshot]

	mu         sync.Mutex // serializes rebuilds and changes
	file       *config.File
	cfgVersion int64
	keysVer    string
}

// Errors from Change, which the admin API turns into status codes.
var (
	// ErrStale: the configuration changed since the caller read it (409).
	ErrStale = errors.New("the configuration changed since you loaded it; reload the page and try again")
	// ErrInvalid wraps a change that would not build a working config (422).
	ErrInvalid = errors.New("invalid change")
)

// NewState loads the configuration and keys from the database. The first
// time a database is used, an existing YAML file at importPath (the old
// gateway.yaml) is imported into it. The gateway does not start on a
// configuration that does not build.
func NewState(importPath string, d *db.DB, pool *upstream.Pool) (*State, error) {
	st := &State{db: d, pool: pool}
	if err := st.importOnce(importPath); err != nil {
		return nil, err
	}
	if err := st.Reload(); err != nil {
		return nil, err
	}
	return st, nil
}

// importOnce copies a YAML file into an empty database. Afterwards the
// file is no longer read, and a warning says so at every start.
func (st *State) importOnce(path string) error {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = config.Import(st.db, b, false, path)
	if errors.Is(err, config.ErrAlreadyConfigured) {
		slog.Warn("the config file is not read: the configuration lives in the database (edit it on the admin page, or run `tiny-ai-gateway config import`)", "file", path)
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not import the config file: %w", err)
	}
	slog.Info("imported the config file into the database; from now on it is edited on the admin page", "file", path)
	return nil
}

// Load returns the current snapshot.
func (st *State) Load() *config.Snapshot { return st.snap.Load() }

// Reload reads the configuration and keys from the database. On error the
// old snapshot stays in place.
func (st *State) Reload() error {
	st.mu.Lock()
	defer st.mu.Unlock()
	f, info, err := config.Load(st.db)
	if err != nil {
		return err
	}
	if err := st.rebuild(f); err != nil {
		return err
	}
	st.file, st.cfgVersion = f, info.Version
	return nil
}

// ReloadKeys rebuilds from the current configuration with fresh keys.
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
	s, err := config.Compile(st.db, f, st.pool.ClientFor)
	if err != nil {
		return fmt.Errorf("invalid config:\n%w", err)
	}
	st.store(s)
	st.keysVer = ver
	return nil
}

// store serves a new snapshot. A provider problem (a key that cannot be
// read) is logged once, when it appears or changes, not on every rebuild.
// Clients the new snapshot does not use are dropped from the pool.
func (st *State) store(s *config.Snapshot) {
	old := map[string]string{}
	if prev := st.snap.Load(); prev != nil {
		old = prev.Problems()
	}
	for name, problem := range s.Problems() {
		if old[name] != problem {
			slog.Warn("provider has a problem", "provider", name, "problem", problem)
		}
	}
	st.snap.Store(s)
	st.pool.Keep(s)
}

// Current returns a copy of the stored configuration and its version, for
// the admin page to show and edit.
func (st *State) Current() (*config.File, db.ConfigInfo, error) { return config.Load(st.db) }

// Change applies a change to the stored configuration (ADR-0021):
//
//  1. Load the configuration. Refuse if its version is not version: someone
//     else changed it since the caller read it (ErrStale).
//  2. Let apply change it.
//  3. Build a snapshot from the result, the same check a start does. A
//     change that fails stops here and nothing is saved (ErrInvalid).
//  4. Save every row in one transaction, which checks the version again,
//     and serve the new snapshot at once.
//
// It returns the new version.
func (st *State) Change(version int64, apply func(f *config.File) error) (int64, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	f, info, err := config.Load(st.db)
	if err != nil {
		return 0, err
	}
	if info.Version != version {
		return 0, ErrStale
	}
	if err := apply(f); err != nil {
		return 0, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	snap, err := config.Compile(st.db, f, st.pool.ClientFor)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	newRows, err := config.ToRows(f)
	if err != nil {
		return 0, err
	}
	v, err := st.db.SaveConfig(version, newRows, "")
	if errors.Is(err, db.ErrConflict) {
		return 0, ErrStale
	}
	if err != nil {
		return 0, err
	}
	st.store(snap)
	st.file, st.cfgVersion = f, v
	return v, nil
}

// Watch polls the keys table and the configuration version every second,
// so a key revoked or a model changed by the CLI takes effect within about
// a second. SIGHUP handling lives in main and calls Reload.
func (st *State) Watch(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		cv, err1 := st.db.ConfigVersion()
		kv, err2 := st.db.KeysVersion()
		if err1 != nil || err2 != nil {
			continue
		}
		st.mu.Lock()
		cfgChanged, keysChanged := cv != st.cfgVersion, kv != st.keysVer
		st.mu.Unlock()
		switch {
		case cfgChanged:
			if err := st.Reload(); err != nil {
				slog.Error("config reload failed; keeping the previous config", "err", err)
				st.mu.Lock()
				st.cfgVersion = cv // do not retry until it changes again
				st.mu.Unlock()
			} else {
				slog.Info("config reloaded", "version", cv)
			}
		case keysChanged:
			if err := st.ReloadKeys(); err != nil {
				slog.Error("reload keys", "err", err)
			} else {
				slog.Info("keys reloaded")
			}
		}
	}
}
