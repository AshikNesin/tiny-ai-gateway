package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The fixture boilerplate's second commit: groot/b changed, groot/c added,
// groot/old deleted, groot/a changed at the bottom, a release, a Go bump, an
// example-app change and a path no list covers.
func boilerplateC2(t *testing.T, bp string) string {
	t.Helper()
	writeFiles(t, bp, map[string]string{
		"go.mod":         "module github.com/ashiknesin/groot-go\n\ngo 1.23\n",
		"groot/a/a.go":   strings.Replace(bpA1, "return 1", "return 2", 1),
		"groot/b/b.go":   strings.Replace(bpB1, `"b1"`, `"b2"`, 1),
		"groot/c/c.go":   "package c\n\nimport \"github.com/ashiknesin/groot-go/groot/b\"\n\nfunc C() string { return b.B() }\n",
		".groot/VERSION": "0.2.0\n",
		"CHANGELOG.md":   "# Changelog\n\n## 0.2.0\n\n- Added groot/c.\n\n## 0.1.0\n\n- First release.\n",
		"app/x.go":       "package app\n\n// changed\n",
		"tools/gen.txt":  "drift\n",
	})
	removeT(t, bp, "groot/old/old.go")
	return commitAll(t, bp, "C2")
}

func TestAdopt(t *testing.T) {
	bp, c1 := newBoilerplate(t)
	proj := newRepo(t, map[string]string{
		"go.mod":       projGoMod,
		"main.go":      "package main\n\nfunc main() {}\n",
		"groot/b/b.go": "package b\n\nfunc B() string { return \"mine\" }\n",
	})
	commitAll(t, proj, "init")
	t.Chdir(bp)
	out := mustRun(t, "adopt", "-project", proj)

	wantA := `package a

import "example.com/proj/groot/b"

// top

func A() string { return b.B() }

// middle
// middle
// middle

func Bottom() int { return 1 }
`
	if got := readT(t, proj, "groot/a/a.go"); got != wantA {
		t.Errorf("groot/a/a.go:\n%s\nwant:\n%s", got, wantA)
	}
	// The project's own version of a synced file is kept.
	if got := readT(t, proj, "groot/b/b.go"); got != "package b\n\nfunc B() string { return \"mine\" }\n" {
		t.Errorf("groot/b/b.go overwritten: %q", got)
	}
	if got := readT(t, proj, ".groot/VERSION"); got != "0.1.0\n" {
		t.Errorf(".groot/VERSION = %q", got)
	}
	// The sync tool's own source is copied as it is: it names groot-go.
	if got := readT(t, proj, ".groot/tool.go"); got != "package main\n\nconst self = \"github.com/ashiknesin/groot-go\"\n" {
		t.Errorf(".groot/tool.go = %q", got)
	}
	if got := readT(t, proj, "groot.mk"); got != "# groot.mk\n" {
		t.Errorf("groot.mk = %q", got)
	}
	for _, p := range []string{"app/x.go", "README.md", "CHANGELOG.md"} {
		if exists(proj, p) {
			t.Errorf("%s copied: app-owned files are never synced", p)
		}
	}
	if got := readT(t, proj, "go.mod"); got != projGoMod {
		t.Errorf("go.mod changed: %q", got)
	}
	cfg := loadConfigT(t, proj)
	if cfg.LastSync.Commit != c1 || cfg.LastSync.Version != "0.1.0" {
		t.Errorf("last_sync = %+v, want commit %s version 0.1.0", cfg.LastSync, c1)
	}
	if cfg.Boilerplate.Module != "github.com/ashiknesin/groot-go" {
		t.Errorf("boilerplate.module = %q", cfg.Boilerplate.Module)
	}
	if !strings.Contains(out, "Kept your version") || !strings.Contains(out, "  groot/b/b.go\n") {
		t.Errorf("adopt output does not list the kept file:\n%s", out)
	}

	// A second adopt refuses: the project is set up.
	if _, err := runT(t, "adopt", "-project", proj); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("second adopt: %v", err)
	}
	// So does adopt from a directory that is not groot-go.
	t.Chdir(proj)
	if _, err := runT(t, "adopt", "-project", bp); err == nil || !strings.Contains(err.Error(), "is not a groot-go checkout") {
		t.Errorf("adopt from a project: %v", err)
	}
}

func TestCheckThenSync(t *testing.T) {
	bp, c1 := newBoilerplate(t)
	proj := newAdoptedProject(t, bp)
	c2 := boilerplateC2(t, bp)

	// A local change to groot/a, apart from groot-go's.
	writeFiles(t, proj, map[string]string{"groot/a/a.go": strings.Replace(readT(t, proj, "groot/a/a.go"), "// top", "// top, edited here", 1)})
	commitAll(t, proj, "local edit")

	out := mustRun(t, "check", "-project", proj, "-from", bp)
	if st := gitT(t, proj, "status", "--porcelain"); st != "?? .groot/sync-report.json" {
		t.Errorf("check changed the project; git status:\n%s", st)
	}
	if !strings.Contains(out, "Dry run. Apply with: go run ./.groot sync") {
		t.Errorf("check output:\n%s", out)
	}
	r := loadReportT(t, proj)
	wantKinds := map[string]Kind{
		".groot/VERSION":   KindUpdate,
		"groot/a/a.go":     KindMerged,
		"groot/b/b.go":     KindUpdate,
		"groot/c/c.go":     KindAdd,
		"groot/old/old.go": KindDelete,
	}
	if got := kinds(r.Items); !equalMaps(got, wantKinds) {
		t.Errorf("report items %v, want %v", got, wantKinds)
	}
	if r.From != (VersionRef{Version: "0.1.0", Commit: c1}) || r.To != (VersionRef{Version: "0.2.0", Commit: c2}) {
		t.Errorf("from %v to %v", r.From, r.To)
	}
	if len(r.GoMod) != 1 || r.GoMod[0] != (GoModChange{Path: "go", From: "1.22", To: "1.23"}) {
		t.Errorf("go_mod = %v", r.GoMod)
	}
	if strings.Join(r.Drift, ",") != "tools/gen.txt" {
		t.Errorf("drift = %v", r.Drift)
	}
	if strings.Join(r.AppOwned, ",") != "CHANGELOG.md,app/x.go" {
		t.Errorf("app_owned = %v", r.AppOwned)
	}
	if r.Changelog != "## 0.2.0\n\n- Added groot/c." {
		t.Errorf("changelog = %q", r.Changelog)
	}

	// A dirty file sync does not touch does not block it.
	writeFiles(t, proj, map[string]string{"main.go": "package main\n\nfunc main() { println() }\n"})

	out = mustRun(t, "sync", "-project", proj, "-from", bp)
	if !strings.Contains(out, "Synced to v0.2.0 ("+c2[:7]+").") {
		t.Errorf("sync output:\n%s", out)
	}
	wantA := `package a

import "example.com/proj/groot/b"

// top, edited here

func A() string { return b.B() }

// middle
// middle
// middle

func Bottom() int { return 2 }
`
	if got := readT(t, proj, "groot/a/a.go"); got != wantA {
		t.Errorf("merged groot/a/a.go:\n%s\nwant:\n%s", got, wantA)
	}
	if got := readT(t, proj, "groot/b/b.go"); got != "package b\n\nfunc B() string {\n\treturn \"b2\"\n}\n" {
		t.Errorf("groot/b/b.go = %q", got)
	}
	if got := readT(t, proj, "groot/c/c.go"); got != "package c\n\nimport \"example.com/proj/groot/b\"\n\nfunc C() string { return b.B() }\n" {
		t.Errorf("groot/c/c.go = %q", got)
	}
	if exists(proj, "groot/old/old.go") || exists(proj, "groot/old") {
		t.Error("groot/old/old.go (deleted upstream) is still there, or its empty directory")
	}
	if got := readT(t, proj, ".groot/VERSION"); got != "0.2.0\n" {
		t.Errorf(".groot/VERSION = %q", got)
	}
	if got := readT(t, proj, "go.mod"); got != "module example.com/proj\n\ngo 1.23\n" {
		t.Errorf("go.mod = %q", got)
	}
	for _, p := range []string{"app/x.go", "tools/gen.txt", "CHANGELOG.md", manifestPath} {
		if exists(proj, p) {
			t.Errorf("%s written by sync", p)
		}
	}
	if got := readT(t, proj, "main.go"); got != "package main\n\nfunc main() { println() }\n" {
		t.Errorf("main.go = %q", got)
	}
	cfg := loadConfigT(t, proj)
	if cfg.LastSync.Commit != c2 || cfg.LastSync.Version != "0.2.0" {
		t.Errorf("last_sync = %+v, want %s 0.2.0", cfg.LastSync, c2)
	}
	if r := loadReportT(t, proj); r.Changelog != "## 0.2.0\n\n- Added groot/c." {
		t.Errorf("sync report changelog = %q", r.Changelog)
	}
	if out, err := exec.Command("go", "-C", proj, "build", "./...").CombinedOutput(); err != nil {
		t.Errorf("the synced project does not build: %v\n%s", err, out)
	}
	if got := mustRun(t, "version", "-project", proj); got != "v0.2.0 ("+c2[:7]+")\n" {
		t.Errorf("version = %q", got)
	}

	commitAll(t, proj, "sync")
	if out := mustRun(t, "check", "-project", proj, "-from", bp); !strings.Contains(out, "Up to date.") {
		t.Errorf("check after sync:\n%s", out)
	}
	// What is left is the project's own edit: an upstream candidate.
	if got := kinds(loadReportT(t, proj).Items); !equalMaps(got, map[string]Kind{"groot/a/a.go": KindLocalChange}) {
		t.Errorf("items after sync: %v", got)
	}
}

func TestSyncRefusesDirtyFiles(t *testing.T) {
	bp, c1 := newBoilerplate(t)
	proj := newAdoptedProject(t, bp)
	c2 := boilerplateC2(t, bp)
	edited := strings.Replace(readT(t, proj, "groot/a/a.go"), "// top", "// top, uncommitted", 1)
	writeFiles(t, proj, map[string]string{"groot/a/a.go": edited})

	_, err := runT(t, "sync", "-project", proj, "-from", bp)
	if err == nil || !strings.Contains(err.Error(), "\n  groot/a/a.go\n") || !strings.Contains(err.Error(), "-force") {
		t.Fatalf("sync over a dirty file: err = %v", err)
	}
	if got := readT(t, proj, "groot/a/a.go"); got != edited {
		t.Errorf("groot/a/a.go changed:\n%s", got)
	}
	if got := readT(t, proj, "groot/b/b.go"); got != bpB1 {
		t.Errorf("groot/b/b.go changed although sync refused: %q", got)
	}
	if cfg := loadConfigT(t, proj); cfg.LastSync.Commit != c1 {
		t.Errorf("last_sync moved to %s although sync refused", cfg.LastSync.Commit)
	}

	mustRun(t, "sync", "-project", proj, "-from", bp, "-force")
	if got := readT(t, proj, "groot/a/a.go"); !strings.Contains(got, "// top, uncommitted") || !strings.Contains(got, "return 2") {
		t.Errorf("groot/a/a.go after -force:\n%s", got)
	}
	if cfg := loadConfigT(t, proj); cfg.LastSync.Commit != c2 {
		t.Errorf("last_sync = %s, want %s", cfg.LastSync.Commit, c2)
	}
}

// conflicted returns a project whose groot/b/b.go ("bx") and groot-go's
// ("b2") changed the same line since the last sync (c1).
func conflicted(t *testing.T) (bp, proj, c1, c2 string) {
	t.Helper()
	bp, c1 = newBoilerplate(t)
	proj = newAdoptedProject(t, bp)
	writeFiles(t, bp, map[string]string{"groot/b/b.go": strings.Replace(bpB1, `"b1"`, `"b2"`, 1)})
	c2 = commitAll(t, bp, "C2")
	writeFiles(t, proj, map[string]string{"groot/b/b.go": strings.Replace(bpB1, `"b1"`, `"bx"`, 1)})
	commitAll(t, proj, "local edit")
	return bp, proj, c1, c2
}

const bMarkers = `package b

func B() string {
<<<<<<< yours
	return "bx"
||||||| last sync
	return "b1"
=======
	return "b2"
>>>>>>> groot-go
}
`

func TestSyncConflictMarkersThenPending(t *testing.T) {
	bp, proj, c1, c2 := conflicted(t)

	out := mustRun(t, "sync", "-project", proj, "-from", bp)
	if !strings.Contains(out, "1 conflict(s) have markers") {
		t.Errorf("sync output:\n%s", out)
	}
	if got := readT(t, proj, "groot/b/b.go"); got != bMarkers {
		t.Errorf("groot/b/b.go:\n%s\nwant:\n%s", got, bMarkers)
	}
	m := loadManifestT(t, proj)
	want := ManifestEntry{Path: "groot/b/b.go", Kind: KindConflict, BaseCommit: c1, TargetCommit: c2, Markers: true}
	if len(m.Files) != 1 || m.Files[0] != want {
		t.Errorf("manifest = %+v, want %+v", m.Files, want)
	}
	if cfg := loadConfigT(t, proj); cfg.LastSync.Commit != c2 {
		t.Errorf("last_sync = %s, want %s", cfg.LastSync.Commit, c2)
	}
	commitAll(t, proj, "sync with markers")

	// groot-go moves on, groot/b included. The file with markers is pending:
	// left alone until it is resolved.
	writeFiles(t, bp, map[string]string{
		"groot/b/b.go": strings.Replace(bpB1, `"b1"`, `"b3"`, 1),
		"groot/d/d.go": "package d\n",
	})
	c3 := commitAll(t, bp, "C3")
	out = mustRun(t, "sync", "-project", proj, "-from", bp)
	r := loadReportT(t, proj)
	if strings.Join(r.Pending, ",") != "groot/b/b.go" {
		t.Errorf("pending = %v", r.Pending)
	}
	if got := kinds(r.Items); !equalMaps(got, map[string]Kind{"groot/d/d.go": KindAdd}) {
		t.Errorf("items = %v, want only groot/d/d.go added", got)
	}
	if !strings.Contains(out, "Unresolved conflicts from an earlier sync") {
		t.Errorf("sync output:\n%s", out)
	}
	if got := readT(t, proj, "groot/b/b.go"); got != bMarkers {
		t.Errorf("pending file touched:\n%s", got)
	}
	if got := readT(t, proj, "groot/d/d.go"); got != "package d\n" {
		t.Errorf("groot/d/d.go = %q", got)
	}
	if m := loadManifestT(t, proj); len(m.Files) != 1 || m.Files[0] != want {
		t.Errorf("manifest = %+v, want %+v", m.Files, want)
	}
	if cfg := loadConfigT(t, proj); cfg.LastSync.Commit != c3 {
		t.Errorf("last_sync = %s, want %s", cfg.LastSync.Commit, c3)
	}
}

func TestSyncSkipConflictsCarriesTheBase(t *testing.T) {
	bp, proj, c1, c2 := conflicted(t)
	mine := strings.Replace(bpB1, `"b1"`, `"bx"`, 1)

	out := mustRun(t, "sync", "-project", proj, "-from", bp, "-skip-conflicts")
	if !strings.Contains(out, "1 conflict(s) recorded in .groot/needs-review/manifest.json and left as they were.") {
		t.Errorf("sync output:\n%s", out)
	}
	if got := readT(t, proj, "groot/b/b.go"); got != mine {
		t.Errorf("groot/b/b.go changed with -skip-conflicts:\n%s", got)
	}
	m := loadManifestT(t, proj)
	want := ManifestEntry{Path: "groot/b/b.go", Kind: KindConflict, BaseCommit: c1, TargetCommit: c2, Markers: false}
	if len(m.Files) != 1 || m.Files[0] != want {
		t.Errorf("manifest = %+v, want %+v", m.Files, want)
	}
	if cfg := loadConfigT(t, proj); cfg.LastSync.Commit != c2 {
		t.Errorf("last_sync = %s, want %s", cfg.LastSync.Commit, c2)
	}
	commitAll(t, proj, "sync, conflicts skipped")

	// groot-go moves on elsewhere. Against the new last sync (c2) groot/b
	// would look like a local change; it is still the conflict with c1.
	writeFiles(t, bp, map[string]string{"groot/d/d.go": "package d\n"})
	c3 := commitAll(t, bp, "C3")
	mustRun(t, "sync", "-project", proj, "-from", bp, "-skip-conflicts")
	r := loadReportT(t, proj)
	if got := kinds(r.Items); !equalMaps(got, map[string]Kind{"groot/b/b.go": KindConflict, "groot/d/d.go": KindAdd}) {
		t.Errorf("items = %v", got)
	}
	want = ManifestEntry{Path: "groot/b/b.go", Kind: KindConflict, BaseCommit: c1, TargetCommit: c3, Markers: false}
	if m := loadManifestT(t, proj); len(m.Files) != 1 || m.Files[0] != want {
		t.Errorf("manifest = %+v, want %+v", m.Files, want)
	}
	if got := readT(t, proj, "groot/b/b.go"); got != mine {
		t.Errorf("groot/b/b.go changed with -skip-conflicts:\n%s", got)
	}
	commitAll(t, proj, "sync again")

	// Without -skip-conflicts the markers come from the carried base.
	mustRun(t, "sync", "-project", proj, "-from", bp)
	if got := readT(t, proj, "groot/b/b.go"); got != bMarkers {
		t.Errorf("groot/b/b.go:\n%s\nwant:\n%s", got, bMarkers)
	}
	want = ManifestEntry{Path: "groot/b/b.go", Kind: KindConflict, BaseCommit: c1, TargetCommit: c3, Markers: true}
	if m := loadManifestT(t, proj); len(m.Files) != 1 || m.Files[0] != want {
		t.Errorf("manifest = %+v, want %+v", m.Files, want)
	}
}

func TestSyncSkippedConflictSettlesWhenTaken(t *testing.T) {
	bp, proj, _, c2 := conflicted(t)
	mustRun(t, "sync", "-project", proj, "-from", bp, "-skip-conflicts")
	// The project takes groot-go's version by hand.
	writeFiles(t, proj, map[string]string{"groot/b/b.go": strings.Replace(bpB1, `"b1"`, `"b2"`, 1)})
	commitAll(t, proj, "take groot-go's")

	mustRun(t, "sync", "-project", proj, "-from", bp)
	if exists(proj, manifestPath) {
		t.Errorf("manifest still there: %+v", loadManifestT(t, proj))
	}
	if r := loadReportT(t, proj); len(r.Items) != 0 || r.To.Commit != c2 {
		t.Errorf("report items %v to %v", kinds(r.Items), r.To)
	}
}

func TestSyncRefusesInGrootGoItself(t *testing.T) {
	bp, c1 := newBoilerplate(t)
	writeFiles(t, bp, map[string]string{configPath: `{"last_sync": {"commit": "` + c1 + `"}}`})
	_, err := runT(t, "check", "-project", bp, "-from", bp)
	if err == nil || !strings.Contains(err.Error(), "this is groot-go itself") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(bp + "/" + reportPath); err == nil {
		t.Error("report written")
	}
}

// A release that moves boilerplate (0.3.0 moved kit/ to groot/) syncs with
// the lists of the commits it syncs between, so the copy of the tool that
// runs need not know either path: here it knows neither lib/ nor pkg/.
func TestSyncMovesBoilerplateTheRunningToolDoesNotList(t *testing.T) {
	patterns := func(dir string) string {
		return "package main\n\nvar syncedPatterns = []string{\n\t\"" + dir + "/**\",\n\t\".groot/**\",\n}\n"
	}
	bp, _ := newBoilerplate(t)
	writeFiles(t, bp, map[string]string{
		".groot/patterns.go": patterns("lib"),
		"lib/l.txt":          "boilerplate\n",
	})
	commitAll(t, bp, "lib")
	proj := newAdoptedProject(t, bp)
	writeFiles(t, proj, map[string]string{"lib/l.txt": "boilerplate\n"})
	commitAll(t, proj, "lib as adopted by a tool that lists it")

	removeT(t, bp, "lib/l.txt")
	writeFiles(t, bp, map[string]string{
		".groot/patterns.go": patterns("pkg"),
		"pkg/l.txt":          "boilerplate\n",
	})
	commitAll(t, bp, "move lib/ to pkg/")

	mustRun(t, "sync", "-project", proj, "-from", bp)
	if exists(proj, "lib/l.txt") {
		t.Error("lib/l.txt kept: the base commit's list syncs it, and groot-go deleted it")
	}
	if got := readT(t, proj, "pkg/l.txt"); got != "boilerplate\n" {
		t.Errorf("pkg/l.txt = %q, want the boilerplate's file: the target commit's list syncs it", got)
	}
}

func TestSyncedPatternsIn(t *testing.T) {
	src := "package main\n\nvar other = []string{\"x\"}\n\nvar syncedPatterns = []string{\n\t\"groot/**\", // comment\n\t`.groot/**`,\n}\n"
	got := syncedPatternsIn([]byte(src))
	if strings.Join(got, ",") != "groot/**,.groot/**" {
		t.Errorf("syncedPatternsIn = %q", got)
	}
	if got := syncedPatternsIn([]byte("not go")); got != nil {
		t.Errorf("syncedPatternsIn(broken) = %q, want nil", got)
	}
}
