package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// fakeAgent points GROOT_RESOLVE_CMD at a shell script: the AI agent is a
// subprocess boundary. Each call appends a line to the returned log and
// saves the prompt it read.
func fakeAgent(t *testing.T, body string) (calls, prompt string) {
	t.Helper()
	dir := t.TempDir()
	calls, prompt = filepath.Join(dir, "calls"), filepath.Join(dir, "prompt")
	script := filepath.Join(dir, "agent.sh")
	src := "#!/bin/sh\ncat > '" + prompt + "'\necho call >> '" + calls + "'\n" + body
	if err := os.WriteFile(script, []byte(src), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GROOT_RESOLVE_CMD", script)
	return calls, prompt
}

func TestResolveWithAgent(t *testing.T) {
	bp, proj, _, _ := conflicted(t)
	mustRun(t, "sync", "-project", proj, "-from", bp)
	commitAll(t, proj, "sync with markers")

	// The agent answers in a markdown fence, which resolve strips.
	calls, prompt := fakeAgent(t, "printf '```go\\npackage b\\n\\nfunc B() string {\\n\\treturn \"bx2\"\\n}\\n```\\n'\n")

	if out := mustRun(t, "resolve", "-project", proj, "-dry-run"); !strings.Contains(out, "1 conflict(s):\n  groot/b/b.go (conflict)\n") {
		t.Errorf("dry run:\n%s", out)
	}
	if _, err := os.Stat(calls); err == nil {
		t.Fatal("-dry-run called the agent")
	}

	out := mustRun(t, "resolve", "-project", proj)
	if got := readT(t, proj, "groot/b/b.go"); got != "package b\n\nfunc B() string {\n\treturn \"bx2\"\n}\n" {
		t.Errorf("groot/b/b.go = %q", got)
	}
	if exists(proj, manifestPath) {
		t.Errorf("manifest entry not removed: %+v", loadManifestT(t, proj))
	}
	if !strings.Contains(out, "Verifying: go build ./...") || !strings.Contains(out, "All resolved.") {
		t.Errorf("resolve output:\n%s", out)
	}
	if got := readT(t, filepath.Dir(calls), "calls"); got != "call\n" {
		t.Errorf("agent calls %q, want one", got)
	}
	p := readT(t, filepath.Dir(prompt), "prompt")
	if !strings.Contains(p, "Resolve the conflicts in groot/b/b.go.") || !strings.HasSuffix(p, "--- FILE ---\n"+bMarkers) {
		t.Errorf("prompt:\n%s", p)
	}

	if out := mustRun(t, "resolve", "-project", proj); out != "No conflicts to resolve.\n" {
		t.Errorf("second resolve: %q", out)
	}
}

func TestResolveRejectsAnAnswerWithMarkers(t *testing.T) {
	bp, proj, c1, c2 := conflicted(t)
	mustRun(t, "sync", "-project", proj, "-from", bp)
	calls, _ := fakeAgent(t, "printf 'package b\\n<<<<<<< yours\\nx\\n=======\\ny\\n>>>>>>> groot-go\\n'\n")

	out, err := runT(t, "resolve", "-project", proj, "-no-verify")
	if err == nil || !strings.Contains(err.Error(), "1 conflict(s) not resolved") ||
		!strings.Contains(err.Error(), "groot/b/b.go: the agent did not produce a valid merge (Your previous answer still contained conflict markers.") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if got := readT(t, filepath.Dir(calls), "calls"); got != "call\ncall\n" {
		t.Errorf("agent calls %q, want two (one retry)", got)
	}
	if got := readT(t, proj, "groot/b/b.go"); got != bMarkers {
		t.Errorf("groot/b/b.go changed:\n%s", got)
	}
	want := ManifestEntry{Path: "groot/b/b.go", Kind: KindConflict, BaseCommit: c1, TargetCommit: c2, Markers: true}
	if m := loadManifestT(t, proj); len(m.Files) != 1 || m.Files[0] != want {
		t.Errorf("manifest = %+v", m.Files)
	}
}

func TestResolveSkippedConflict(t *testing.T) {
	bp, proj, _, _ := conflicted(t)
	mustRun(t, "sync", "-project", proj, "-from", bp, "-skip-conflicts")
	commitAll(t, proj, "sync, conflicts skipped")
	_, prompt := fakeAgent(t, "printf 'package b\\n\\nfunc B() string {\\n\\treturn \"bx2\"\\n}\\n'\n")

	// The file has no markers: resolve merges it again from the commits
	// the manifest recorded, and hands the agent that.
	mustRun(t, "resolve", "-project", proj, "-from", bp, "-no-verify")
	if got := readT(t, filepath.Dir(prompt), "prompt"); !strings.HasSuffix(got, "--- FILE ---\n"+bMarkers) {
		t.Errorf("prompt:\n%s", got)
	}
	if got := readT(t, proj, "groot/b/b.go"); got != "package b\n\nfunc B() string {\n\treturn \"bx2\"\n}\n" {
		t.Errorf("groot/b/b.go = %q", got)
	}
	if exists(proj, manifestPath) {
		t.Error("manifest entry not removed")
	}
}

func TestUpstream(t *testing.T) {
	// groot-go's origin is a local bare repository; bp is a checkout of it.
	origin := filepath.Join(t.TempDir(), "groot-go.git")
	gitT(t, "", "init", "--quiet", "--bare", "-b", "main", origin)
	bp, _ := newBoilerplate(t)
	gitT(t, bp, "remote", "add", "origin", origin)
	gitT(t, bp, "push", "--quiet", "origin", "main")

	proj := newAdoptedProject(t, bp)
	cfg := loadConfigT(t, proj)
	cfg.Boilerplate.Repo = origin
	if err := saveConfig(proj, cfg); err != nil {
		t.Fatal(err)
	}
	extra := "func Extra() string { return b.B() + \"!\" }\n"
	writeFiles(t, proj, map[string]string{"groot/a/a.go": readT(t, proj, "groot/a/a.go") + extra})
	commitAll(t, proj, "a groot/ fix")

	// groot-go changes another file meanwhile; upstream must keep it.
	writeFiles(t, bp, map[string]string{"groot/b/b.go": strings.Replace(bpB1, `"b1"`, `"b2"`, 1)})
	c2 := commitAll(t, bp, "C2")
	gitT(t, bp, "push", "--quiet", "origin", "main")

	out := mustRun(t, "upstream", "-project", proj, "-from", bp, "-dry-run")
	if !regexp.MustCompile(`(?m)^  groot/a/a\.go +\+1 -0$`).MatchString(out) {
		t.Errorf("dry run does not list groot/a/a.go +1 -0:\n%s", out)
	}
	if strings.Contains(out, "groot/b/b.go") {
		t.Errorf("dry run lists groot/b/b.go, which only groot-go changed:\n%s", out)
	}
	if refs := gitT(t, origin, "for-each-ref", "refs/heads/upstream/"); refs != "" {
		t.Fatalf("dry run pushed: %s", refs)
	}

	out = mustRun(t, "upstream", "-project", proj, "-from", bp, "-all", "-no-pr")
	branch := gitT(t, origin, "for-each-ref", "--format=%(refname:short)", "refs/heads/upstream/")
	if !regexp.MustCompile(`^upstream/proj/\d{8}-\d{6}$`).MatchString(branch) {
		t.Fatalf("pushed branches: %q\n%s", branch, out)
	}
	if !strings.Contains(out, "Pushed "+branch) {
		t.Errorf("output:\n%s", out)
	}
	wantA := `package a

import "github.com/ashiknesin/groot-go/groot/b"

// top

func A() string { return b.B() }

// middle
// middle
// middle

func Bottom() int { return 1 }
func Extra() string { return b.B() + "!" }
`
	if got := gitT(t, origin, "show", branch+":groot/a/a.go") + "\n"; got != wantA {
		t.Errorf("upstreamed groot/a/a.go:\n%s\nwant:\n%s", got, wantA)
	}
	if got := gitT(t, origin, "show", branch+":groot/b/b.go"); !strings.Contains(got, `return "b2"`) {
		t.Errorf("upstream reverted groot-go's groot/b/b.go:\n%s", got)
	}
	if parent := gitT(t, origin, "rev-parse", branch+"^"); parent != c2 {
		t.Errorf("branch starts at %s, want groot-go's HEAD %s", parent, c2)
	}
	if subject := gitT(t, origin, "log", "-1", "--format=%s", branch); subject != "Upstream from proj: 1 file(s)" {
		t.Errorf("commit subject %q", subject)
	}
	if files := gitT(t, origin, "diff", "--name-only", c2, branch); files != "groot/a/a.go" {
		t.Errorf("branch changes %q, want only groot/a/a.go", files)
	}
}

func TestUpstreamNothing(t *testing.T) {
	bp, _ := newBoilerplate(t)
	proj := newAdoptedProject(t, bp)
	out := mustRun(t, "upstream", "-project", proj, "-from", bp, "-all", "-no-pr")
	if !strings.Contains(out, "Nothing to upstream") {
		t.Errorf("output:\n%s", out)
	}
}

func TestUpstreamListsConflicts(t *testing.T) {
	bp, proj, _, _ := conflicted(t)
	out := mustRun(t, "upstream", "-project", proj, "-from", bp, "-dry-run")
	if !strings.Contains(out, "Changed on both sides: run `go run ./.groot sync`, resolve, then upstream again (1):\n  groot/b/b.go\n") {
		t.Errorf("output:\n%s", out)
	}
}

func TestInit(t *testing.T) {
	files := boilerplateFiles()
	files["cmd/groot-go/main.go"] = "package main\n\nimport \"github.com/ashiknesin/groot-go/app\"\n\nfunc main() { println(app.Name) }\n"
	files["app/server.go"] = "package app\n\nconst Name = \"groot-go\"\n"
	files["Makefile"] = "APP := groot-go\ninclude groot.mk\n"
	files["Dockerfile"] = "RUN go build -o /app ./cmd/groot-go\n"
	files["web/src/lib/app.ts"] = "export const APP_NAME = \"groot-go\";\n"
	fixture := newRepo(t, files)
	c1 := commitAll(t, fixture, "C1")

	clone := filepath.Join(t.TempDir(), "newapp")
	gitT(t, "", "clone", "--quiet", fixture, clone)
	out := mustRun(t, "init", "-project", clone, "-module", "example.com/new", "-name", "newapp")
	if !strings.Contains(out, "Created newapp (module example.com/new) from groot-go v0.1.0 ("+c1[:7]+").") {
		t.Errorf("output:\n%s", out)
	}

	want := map[string]string{
		"go.mod":             "module example.com/new\n\ngo 1.22\n",
		"cmd/newapp/main.go": "package main\n\nimport \"example.com/new/app\"\n\nfunc main() { println(app.Name) }\n",
		"app/server.go":      "package app\n\nconst Name = \"newapp\"\n",
		"Makefile":           "APP := newapp\ninclude groot.mk\n",
		"Dockerfile":         "RUN go build -o /app ./cmd/newapp\n",
		"web/src/lib/app.ts": "export const APP_NAME = \"newapp\";\n",
		"groot/b/b.go":       bpB1,
		".groot/tool.go":     "package main\n\nconst self = \"github.com/ashiknesin/groot-go\"\n",
		"groot/a/a.go":       strings.Replace(bpA1, "github.com/ashiknesin/groot-go/groot/b", "example.com/new/groot/b", 1),
	}
	for p, w := range want {
		if got := readT(t, clone, p); got != w {
			t.Errorf("%s:\n%s\nwant:\n%s", p, got, w)
		}
	}
	for _, p := range []string{"cmd/groot-go", "CHANGELOG.md"} {
		if exists(clone, p) {
			t.Errorf("%s still there", p)
		}
	}
	if got := readT(t, clone, "README.md"); !strings.HasPrefix(got, "# newapp\n") {
		t.Errorf("README.md:\n%s", got)
	}
	cfg := loadConfigT(t, clone)
	if cfg.LastSync.Commit != c1 || cfg.LastSync.Version != "0.1.0" || cfg.Boilerplate.Module != "github.com/ashiknesin/groot-go" {
		t.Errorf("config = %+v", cfg)
	}
	if n := gitT(t, clone, "rev-list", "--count", "HEAD"); n != "1" {
		t.Errorf("%s commits, want a fresh history of one", n)
	}
	if st := gitT(t, clone, "status", "--porcelain"); st != "" {
		t.Errorf("uncommitted after init:\n%s", st)
	}
	if remotes := gitT(t, clone, "remote"); remotes != "" {
		t.Errorf("remotes %q, want none", remotes)
	}
	if out, err := exec.Command("go", "-C", clone, "build", "./...").CombinedOutput(); err != nil {
		t.Errorf("the new project does not build: %v\n%s", err, out)
	}

	// The new project syncs from the commit it was created from.
	writeFiles(t, fixture, map[string]string{"groot/b/b.go": strings.Replace(bpB1, `"b1"`, `"b2"`, 1)})
	commitAll(t, fixture, "C2")
	mustRun(t, "sync", "-project", clone, "-from", fixture)
	if got := readT(t, clone, "groot/b/b.go"); !strings.Contains(got, `return "b2"`) {
		t.Errorf("groot/b/b.go after sync:\n%s", got)
	}
	if r := loadReportT(t, clone); !equalMaps(kinds(r.Items), map[string]Kind{"groot/b/b.go": KindUpdate}) {
		t.Errorf("items %v, want only groot/b/b.go updated", kinds(r.Items))
	}
}

func TestInitRejects(t *testing.T) {
	fixture := newRepo(t, boilerplateFiles())
	commitAll(t, fixture, "C1")
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"init", "-project", fixture, "-module", "not a module"}, "-module: want a Go module path"},
		{[]string{"init", "-project", fixture, "-module", "example.com/x", "-name", "Bad_Name"}, "-name: want lowercase"},
	}
	for _, tc := range tests {
		if _, err := runT(t, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err = %v, want %q", tc.args, err, tc.want)
		}
	}
	writeFiles(t, fixture, map[string]string{"dirty.txt": "x\n"})
	if _, err := runT(t, "init", "-project", fixture, "-module", "example.com/x"); err == nil || !strings.Contains(err.Error(), "needs a clean groot-go clone") {
		t.Errorf("dirty clone: err = %v", err)
	}
	if got := readT(t, fixture, "go.mod"); got != bpGoMod {
		t.Errorf("go.mod changed by a refused init: %q", got)
	}
}

func TestUpstreamDoesNotSendASkippedConflict(t *testing.T) {
	bp, proj, _, _ := conflicted(t)
	mustRun(t, "sync", "-project", proj, "-from", bp, "-skip-conflicts")
	commitAll(t, proj, "sync, conflicts skipped")

	// Against the new last sync (c2) the project's "bx" looks like a local
	// change, but sending it would revert groot-go's "b1" → "b2".
	out := mustRun(t, "upstream", "-project", proj, "-from", bp, "-dry-run")
	if strings.Contains(out, "Can be upstreamed") {
		t.Errorf("a skipped conflict offered for upstream:\n%s", out)
	}
	if !strings.Contains(out, "Changed on both sides: run `go run ./.groot sync`, resolve, then upstream again (1):\n  groot/b/b.go\n") {
		t.Errorf("output:\n%s", out)
	}
}
