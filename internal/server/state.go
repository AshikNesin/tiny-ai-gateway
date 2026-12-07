package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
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

// Errors from EditFile, which the admin API turns into status codes.
var (
	// ErrStale: the file changed since the caller read it (409).
	ErrStale = errors.New("gateway.yaml changed since you loaded it; reload the page and try again")
	// ErrInvalid wraps a change that would not build a working config (422).
	ErrInvalid = errors.New("invalid change")
)

// FileState is what the admin page needs to edit gateway.yaml.
type FileState struct {
	Path        string
	Data        []byte // nil when the file does not exist yet
	Version     string // config.Fingerprint(Data)
	Writable    bool
	NotWritable string // why not, when Writable is false
}

// ReadFile returns the config file as it is on disk now.
func (st *State) ReadFile() (FileState, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.readFile()
}

func (st *State) readFile() (FileState, error) {
	b, err := os.ReadFile(st.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return FileState{}, err
	}
	fs := FileState{Path: st.path, Data: b, Version: config.Fingerprint(b)}
	fs.Writable, fs.NotWritable = writable(st.path)
	return fs, nil
}

// writable checks that the gateway may replace the file: it must be able
// to create a file next to it (for the atomic rename) and write the file
// itself. A read-only mount fails here, and the page offers "Copy YAML".
func writable(path string) (bool, string) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".gateway-*.tmp")
	if err != nil {
		return false, "cannot create files in " + filepath.Dir(path)
	}
	tmp.Close()
	os.Remove(tmp.Name())
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return true, ""
	}
	if err != nil {
		return false, path + " is read-only"
	}
	f.Close()
	return true, ""
}

// Edit is the result of EditFile.
type Edit struct {
	Diff    []config.DiffLine
	Version string // the file's fingerprint after the change (before, for a dry run)
	Data    []byte // the whole new file
}

// EditFile changes gateway.yaml (ADR-0021). It runs the steps in this
// order, under the same lock as a reload, so a reload never sees half a
// change:
//
//  1. Refuse if the file's fingerprint is not version (ErrStale).
//  2. Apply change to the file's bytes.
//  3. Build a snapshot from the result: the same validation a reload does.
//     A change that fails stops here and nothing is written (ErrInvalid).
//  4. Unless dryRun: copy the old file to gateway.yaml.prev, write the new
//     one beside it and rename it into place, then serve the new snapshot.
func (st *State) EditFile(version string, dryRun bool, change func([]byte) ([]byte, error)) (Edit, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	cur, err := st.readFile()
	if err != nil {
		return Edit{}, err
	}
	if version != cur.Version {
		return Edit{}, ErrStale
	}
	out, err := change(cur.Data)
	if err != nil {
		return Edit{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	f, err := config.Parse(out)
	if err != nil {
		return Edit{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	keys, err := st.db.ListKeys()
	if err != nil {
		return Edit{}, err
	}
	snap, err := config.Build(f, keys, st.pool.ClientFor)
	if err != nil {
		return Edit{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	e := Edit{Diff: config.LineDiff(string(cur.Data), string(out)), Version: cur.Version, Data: out}
	if dryRun {
		return e, nil
	}
	if ok, why := writable(st.path); !ok {
		return Edit{}, errors.New(why)
	}
	if cur.Data != nil {
		if err := os.WriteFile(st.path+".prev", cur.Data, 0o600); err != nil {
			return Edit{}, err
		}
	}
	if err := writeAtomic(st.path, out); err != nil {
		return Edit{}, err
	}
	st.snap.Store(snap)
	st.file = f
	if info, err := os.Stat(st.path); err == nil {
		st.fileMod = info.ModTime() // so the watcher does not reload it again
	}
	e.Version = config.Fingerprint(out)
	return e, nil
}

// writeAtomic writes data to a temporary file in the same directory and
// renames it over path. A rename within one directory is atomic, so a
// reader sees the old file or the new one, never half of each. The file
// keeps its permissions.
func writeAtomic(path string, data []byte) error {
	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".gateway-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		// A file bind-mounted on its own (Docker -v ./gateway.yaml:...)
		// cannot be replaced by a rename. Write it in place instead.
		return os.WriteFile(path, data, mode)
	}
	return nil
}
