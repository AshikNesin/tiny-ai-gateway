package main

// Test fixtures: real git repositories in temp directories, and an
// environment that never reads the developer's own git or Go config,
// ~/Code/groot-go, or the network.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	// Keep the build and module caches where they are before HOME moves.
	for _, k := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
		out, err := exec.Command("go", "env", k).Output()
		if err != nil {
			fmt.Fprintln(os.Stderr, "go env:", err)
			return 1
		}
		os.Setenv(k, strings.TrimSpace(string(out)))
	}
	home, err := os.MkdirTemp("", "groot-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(home)
	env := map[string]string{
		"HOME":                home, // no ~/Code/groot-go
		"XDG_CONFIG_HOME":     filepath.Join(home, ".config"),
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME":     "Test",
		"GIT_AUTHOR_EMAIL":    "test@example.com",
		"GIT_COMMITTER_NAME":  "Test",
		"GIT_COMMITTER_EMAIL": "test@example.com",
		"GOTOOLCHAIN":         "local",
		"GOFLAGS":             "-mod=mod",
		"GOPROXY":             "off",
		"GOWORK":              "off",
	}
	for k, v := range env {
		os.Setenv(k, v)
	}
	for _, k := range []string{"GROOT_GO_DIR", "GROOT_RESOLVE_CMD", "GROOT_RESOLVE_MODEL", "GROOT_RESOLVE_PROVIDER"} {
		os.Unsetenv(k)
	}
	return m.Run()
}

// sh runs git in dir and fails the test on error.
func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, c := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func readT(t *testing.T, dir, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(dir, p string) bool {
	_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(p)))
	return err == nil
}

func removeT(t *testing.T, dir, p string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, filepath.FromSlash(p))); err != nil {
		t.Fatal(err)
	}
}

// commitAll commits everything in dir and returns the commit's SHA.
func commitAll(t *testing.T, dir, msg string) string {
	t.Helper()
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "--quiet", "--allow-empty", "-m", msg)
	return gitT(t, dir, "rev-parse", "HEAD")
}

func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	gitT(t, dir, "init", "--quiet", "-b", "main")
	writeFiles(t, dir, files)
	return dir
}

// runT runs a groot command and returns its stdout.
func runT(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err := run(args, strings.NewReader(""), &out, &errOut)
	return out.String() + errOut.String(), err
}

func mustRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := runT(t, args...)
	if err != nil {
		t.Fatalf("groot %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func loadConfigT(t *testing.T, dir string) Config {
	t.Helper()
	c, err := loadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func loadReportT(t *testing.T, dir string) Report {
	t.Helper()
	var r Report
	if err := json.Unmarshal([]byte(readT(t, dir, reportPath)), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func loadManifestT(t *testing.T, dir string) Manifest {
	t.Helper()
	m, err := loadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// kinds maps each report item's path to its kind.
func kinds(items []Item) map[string]Kind {
	out := map[string]Kind{}
	for _, it := range items {
		out[it.Path] = it.Kind
	}
	return out
}

func equalMaps[K comparable, V comparable](a, b map[K]V) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// The fixture boilerplate at its first commit.
const (
	bpGoMod = "module github.com/ashiknesin/groot-go\n\ngo 1.22\n"

	bpA1 = `package a

import "github.com/ashiknesin/groot-go/groot/b"

// top

func A() string { return b.B() }

// middle
// middle
// middle

func Bottom() int { return 1 }
`
	bpB1 = `package b

func B() string {
	return "b1"
}
`
	bpOld = "package old\n"

	bpChangelog1 = "# Changelog\n\n## 0.1.0\n\n- First release.\n"

	projGoMod = "module example.com/proj\n\ngo 1.22\n"
)

func boilerplateFiles() map[string]string {
	return map[string]string{
		"go.mod":           bpGoMod,
		"groot/a/a.go":     bpA1,
		"groot/b/b.go":     bpB1,
		"groot/old/old.go": bpOld,
		".groot/VERSION":   "0.1.0\n",
		".groot/tool.go":   "package main\n\nconst self = \"github.com/ashiknesin/groot-go\"\n",
		"CHANGELOG.md":     bpChangelog1,
		"groot.mk":         "# groot.mk\n",
		"app/x.go":         "package app\n",
		"README.md":        "# groot-go\n",
	}
}

// newBoilerplate creates the fixture groot-go repository and returns its
// directory and first commit.
func newBoilerplate(t *testing.T) (string, string) {
	t.Helper()
	dir := newRepo(t, boilerplateFiles())
	return dir, commitAll(t, dir, "C1")
}

// newAdoptedProject creates a project (module example.com/proj), adopts
// the boilerplate into it and commits.
func newAdoptedProject(t *testing.T, bp string) string {
	t.Helper()
	proj := newRepo(t, map[string]string{
		"go.mod":  projGoMod,
		"main.go": "package main\n\nfunc main() {}\n",
	})
	commitAll(t, proj, "init")
	t.Chdir(bp)
	mustRun(t, "adopt", "-project", proj)
	commitAll(t, proj, "adopt groot-go")
	return proj
}
