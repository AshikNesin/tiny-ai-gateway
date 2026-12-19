package gateway

import (
	"errors"
	"fmt"

	"github.com/ashiknesin/tiny-ai-gateway/internal/store"
)

// The stored configuration (ADR-0021). Every reader of the configuration
// in the database goes through these three functions: the running gateway
// (server.State), the admin API, and the CLI (check, config export and
// import). Loading, checking and saving therefore follow one set of rules.

// ErrAlreadyConfigured is returned by Import when the database already has
// a configuration and the caller did not ask to replace it.
var ErrAlreadyConfigured = errors.New("the database already has a configuration; add -replace to overwrite it (export it first to keep a copy)")

// Load reads the stored configuration and its version. Version 0 means
// nothing was ever saved: the File is empty and only providers from the
// environment are on.
func loadConfig(d *store.DB) (*File, store.ConfigInfo, error) {
	info, rows, err := d.LoadConfig()
	if err != nil {
		return nil, info, err
	}
	f, err := fromRows(rows)
	return f, info, err
}

// Compile builds a snapshot from f and the keys stored in d. It is the check
// a start, an import and an admin change all run before anything is served
// or saved. clientFor may be nil (the CLI checks without making clients).
func compileSnapshot(d *store.DB, f *File, clientFor ClientFunc) (*Snapshot, error) {
	keys, err := d.ListKeys()
	if err != nil {
		return nil, err
	}
	return buildSnapshot(f, keys, clientFor)
}

// Import replaces the stored configuration with a YAML document, if it
// builds, and returns the new version. With replace false it refuses a
// database that already has a configuration. from names the source in the
// config history.
func ImportConfig(d *store.DB, yamlDoc []byte, replace bool, from string) (int64, error) {
	f, err := ParseConfig(yamlDoc)
	if err != nil {
		return 0, fmt.Errorf("%s is not valid YAML:\n%w", from, err)
	}
	expect, err := d.ConfigVersion()
	if err != nil {
		return 0, err
	}
	if expect > 0 && !replace {
		return 0, ErrAlreadyConfigured
	}
	// Compile checks structure only: a key that cannot be read in this
	// shell (a variable not set here, another TINY_AIGW_SECRET_KEY) is a
	// provider problem, not an error, so an export from one machine
	// imports on another.
	if _, err := compileSnapshot(d, f, nil); err != nil {
		return 0, fmt.Errorf("%s is not valid:\n%w", from, err)
	}
	for name := range f.Routes {
		if err := CheckRouteName(name); err != nil {
			return 0, fmt.Errorf("%s is not valid:\n%w", from, err)
		}
	}
	rows, err := toRows(f)
	if err != nil {
		return 0, err
	}
	return d.SaveConfig(expect, rows, from)
}

// LoadConfig reads the config stored in the database, for the CLI.
func LoadConfig(d *store.DB) (*File, store.ConfigInfo, error) { return loadConfig(d) }

// BuildSnapshot checks a config and its keys without touching the
// database or the network, for `check`.
func BuildSnapshot(f *File, keys []store.KeyRecord) (*Snapshot, error) {
	return buildSnapshot(f, keys, nil)
}

// CompileSnapshot builds the snapshot of a config with the keys stored in
// d, for the CLI.
func CompileSnapshot(d *store.DB, f *File) (*Snapshot, error) {
	return compileSnapshot(d, f, nil)
}
