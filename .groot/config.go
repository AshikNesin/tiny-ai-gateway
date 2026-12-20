package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The boilerplate's own identity.
const (
	boilerplateName   = "groot-go"
	boilerplateRepo   = "https://github.com/AshikNesin/groot-go"
	boilerplateModule = "github.com/ashiknesin/groot-go"
)

const (
	configPath   = ".groot/boilerplate-sync.json"
	reportPath   = ".groot/sync-report.json"
	manifestPath = ".groot/needs-review/manifest.json"
	versionPath  = ".groot/VERSION"
)

// Config is .groot/boilerplate-sync.json: where the boilerplate lives and
// which of its commits the project last synced.
type Config struct {
	Boilerplate          Boilerplate `json:"boilerplate"`
	LastSync             LastSync    `json:"last_sync"`
	AdditionalExclusions []string    `json:"additional_exclusions"`
}

// Boilerplate names the groot-go repository.
type Boilerplate struct {
	Name   string `json:"name"`
	Repo   string `json:"repo"`
	Module string `json:"module"`
}

// LastSync is the boilerplate commit the project's synced files match.
type LastSync struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Date    string `json:"date"`
}

var shaPattern = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

func defaultConfig() Config {
	return Config{
		Boilerplate:          Boilerplate{Name: boilerplateName, Repo: boilerplateRepo, Module: boilerplateModule},
		AdditionalExclusions: []string{},
	}
}

// loadConfig reads the project's config.
func loadConfig(root string) (Config, error) {
	raw, err := os.ReadFile(filepath.Join(root, configPath))
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, fmt.Errorf("%s not found: this project is not set up for groot-go sync yet.\n"+
			"Set it up from a groot-go checkout:  go -C ~/Code/groot-go run ./.groot adopt -project %q", configPath, root)
	}
	if err != nil {
		return Config{}, err
	}
	c := defaultConfig()
	if err := json.Unmarshal(raw, &c); err != nil {
		return Config{}, fmt.Errorf("%s: %w", configPath, err)
	}
	if c.Boilerplate.Module == "" {
		c.Boilerplate.Module = boilerplateModule
	}
	if c.Boilerplate.Name == "" {
		c.Boilerplate.Name = boilerplateName
	}
	if c.Boilerplate.Repo == "" {
		c.Boilerplate.Repo = boilerplateRepo
	}
	if c.AdditionalExclusions == nil {
		c.AdditionalExclusions = []string{}
	}
	if !shaPattern.MatchString(c.LastSync.Commit) {
		return Config{}, fmt.Errorf("%s: last_sync.commit %q is not a 7-40 character hex commit SHA; set it to the groot-go commit you last synced from", configPath, c.LastSync.Commit)
	}
	return c, nil
}

func saveConfig(root string, c Config) error {
	return writeJSON(filepath.Join(root, configPath), c)
}

func writeJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o644)
}

var moduleLine = regexp.MustCompile(`(?m)^module\s+("?)([^\s"]+)("?)\s*$`)

// modulePath returns the module path declared in go.mod content.
func modulePath(goMod []byte) (string, error) {
	m := moduleLine.FindSubmatch(goMod)
	if m == nil {
		return "", errors.New("go.mod has no module line")
	}
	return string(m[2]), nil
}

func projectModule(root string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", fmt.Errorf("read go.mod: %w (groot-go sync works on a Go module)", err)
	}
	return modulePath(raw)
}

// versionOf reads .groot/VERSION from a tree.
func versionOf(tree Tree) string {
	return strings.TrimSpace(string(tree[versionPath]))
}
