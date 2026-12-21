package main

// check and sync: pull groot-go's changes into a project.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Manifest is .groot/needs-review/manifest.json: conflicts sync could not
// merge, with the commits needed to merge them again later.
type Manifest struct {
	Files []ManifestEntry `json:"files"`
}

// ManifestEntry is one unresolved conflict.
type ManifestEntry struct {
	Path string `json:"path"`
	Kind Kind   `json:"kind"`
	// BaseCommit and TargetCommit are the groot-go commits of the merge:
	// the file is ours merged with TargetCommit against BaseCommit.
	BaseCommit   string `json:"base_commit"`
	TargetCommit string `json:"target_commit"`
	// Markers is true when sync wrote conflict markers into the file, false
	// after --skip-conflicts left the file as it was.
	Markers bool `json:"markers"`
}

func loadManifest(root string) (Manifest, error) {
	var m Manifest
	raw, err := os.ReadFile(filepath.Join(root, manifestPath))
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	return m, jsonUnmarshal(raw, &m, manifestPath)
}

func saveManifest(root string, m Manifest) error {
	p := filepath.Join(root, manifestPath)
	if len(m.Files) == 0 {
		err := os.Remove(p)
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		_ = os.Remove(filepath.Dir(p)) // only if empty
		return err
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	return writeJSON(p, m)
}

// VersionRef names a groot-go version.
type VersionRef struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

func (v VersionRef) String() string {
	short := v.Commit
	if len(short) > 7 {
		short = short[:7]
	}
	if v.Version == "" {
		return short
	}
	return fmt.Sprintf("v%s (%s)", v.Version, short)
}

// Report is .groot/sync-report.json, written by check and sync.
type Report struct {
	From     VersionRef    `json:"from"`
	To       VersionRef    `json:"to"`
	Items    []Item        `json:"items"`
	Counts   map[Kind]int  `json:"counts"`
	GoMod    []GoModChange `json:"go_mod"`
	Packages []PkgChange   `json:"package_json"`
	// Pending are conflicts from an earlier sync whose markers are still
	// in the file: sync leaves them alone until they are resolved.
	Pending []string `json:"pending"`
	// Drift are paths groot-go changed that match no list in patterns.go.
	Drift []string `json:"drift"`
	// AppOwned are groot-go changes to the example app: never applied,
	// listed for a look.
	AppOwned  []string `json:"app_owned"`
	Changelog string   `json:"changelog"`
}

// UpToDate reports whether sync has nothing to apply.
func (r *Report) UpToDate() bool {
	for _, it := range r.Items {
		if it.Kind.Applies() || it.Kind == KindConflict || it.Kind == KindBinaryConflict {
			return false
		}
	}
	for _, p := range r.Packages {
		if !p.Kept {
			return false
		}
	}
	return len(r.GoMod) == 0
}

type syncOpts struct {
	root          string
	from          string // a groot-go checkout (default: see acquire)
	ref           string // the groot-go commit to sync to (default HEAD)
	apply         bool
	skipConflicts bool
	force         bool
}

// state is everything one run reads.
type state struct {
	root         string
	cfg          Config
	module       string
	src          *source
	cls          *Classifier
	baseCommit   string
	targetCommit string
	base, theirs Tree // project module form
	ours         Tree
	manifest     Manifest
	baseFor      func(string) ([]byte, bool, bool)
	pending      []string
}

func (s *state) close() {
	if s.src != nil {
		s.src.cleanup()
	}
}

// prepare loads config, the groot-go trees and the project's files.
func prepare(root, from, ref string, log io.Writer) (*state, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	cfg, err := loadConfig(root)
	if err != nil {
		return nil, err
	}
	module, err := projectModule(root)
	if err != nil {
		return nil, err
	}
	if module == cfg.Boilerplate.Module {
		return nil, fmt.Errorf("this is %s itself (module %s): sync and upstream run in projects built on it", cfg.Boilerplate.Name, module)
	}
	s := &state{root: root, cfg: cfg, module: module, cls: NewClassifier(cfg.AdditionalExclusions)}
	if s.src, err = acquire(cfg.Boilerplate, from, log); err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			s.close()
		}
	}()

	if ref == "" {
		ref = "HEAD"
	}
	if s.targetCommit, err = resolveCommit(s.src.dir, ref); err != nil {
		return nil, err
	}
	if s.baseCommit, err = resolveCommit(s.src.dir, cfg.LastSync.Commit); err != nil {
		return nil, fmt.Errorf("last sync commit %s is not reachable in %s: fetch its full history (git fetch --unshallow), or correct last_sync.commit in %s",
			cfg.LastSync.Commit, s.src.dir, configPath)
	}
	for _, c := range []string{s.baseCommit, s.targetCommit} {
		if src, err := git(s.src.dir, "show", c+":.groot/patterns.go"); err == nil {
			s.cls.AddSynced(syncedPatternsIn([]byte(src))...)
		}
	}
	if s.base, err = s.boilerplateTree(s.baseCommit); err != nil {
		return nil, err
	}
	if s.theirs, err = s.boilerplateTree(s.targetCommit); err != nil {
		return nil, err
	}

	files, err := listProjectFiles(root)
	if err != nil {
		return nil, err
	}
	s.ours = Tree{}
	for _, p := range files {
		if s.cls.Synced(p) {
			b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
			if err != nil {
				return nil, err
			}
			s.ours[p] = b
		}
	}

	if s.manifest, err = loadManifest(root); err != nil {
		return nil, err
	}
	if err := s.loadCarriedConflicts(); err != nil {
		return nil, err
	}
	ok = true
	return s, nil
}

// boilerplateTree reads the synced files and the merged ones (go.mod,
// web/package.json, CHANGELOG.md) of a groot-go commit, in the project's
// module form.
func (s *state) boilerplateTree(commit string) (Tree, error) {
	t, err := readTree(s.src.dir, commit, func(p string) bool {
		return s.cls.Synced(p) || p == goModPath || p == packageJSONPath || p == "CHANGELOG.md"
	})
	if err != nil {
		return nil, err
	}
	return rewriteTree(t, s.cfg.Boilerplate.Module, s.module), nil
}

// loadCarriedConflicts handles conflicts recorded by earlier syncs. A file
// whose markers are still there is left out of this run (pending). A file
// left as it was by --skip-conflicts is merged again from the base it
// was recorded with, so groot-go's change is not lost.
func (s *state) loadCarriedConflicts() error {
	trees := map[string]Tree{}
	bases := map[string]string{}
	var keep []ManifestEntry
	for _, e := range s.manifest.Files {
		cur, exists := s.ours[e.Path]
		switch {
		case e.Markers && exists && hasConflictMarkers(cur):
			s.pending = append(s.pending, e.Path)
			delete(s.ours, e.Path) // and from the plan below
			keep = append(keep, e)
		case e.Markers:
			// resolved by hand since: the normal base applies
		default:
			if _, ok := trees[e.BaseCommit]; !ok {
				commit, err := resolveCommit(s.src.dir, e.BaseCommit)
				if err != nil {
					return fmt.Errorf("%s: %w", manifestPath, err)
				}
				t, err := s.boilerplateTree(commit)
				if err != nil {
					return err
				}
				trees[e.BaseCommit] = t
			}
			bases[e.Path] = e.BaseCommit
			keep = append(keep, e)
		}
	}
	s.manifest.Files = keep
	pending := map[string]bool{}
	for _, p := range s.pending {
		pending[p] = true
	}
	s.baseFor = func(p string) ([]byte, bool, bool) {
		if pending[p] {
			// Pretend everything agrees so the engine skips the file.
			return nil, false, false
		}
		c, ok := bases[p]
		if !ok {
			return nil, false, false
		}
		b, has := trees[c][p]
		return b, has, true
	}
	return nil
}

func (s *state) synced(p string) bool {
	for _, q := range s.pending {
		if q == p {
			return false
		}
	}
	return s.cls.Synced(p)
}

// buildReport reconciles and computes the merged-file changes.
func (s *state) buildReport() (*Report, Plan, []byte, error) {
	plan, err := Reconcile(s.base, s.theirs, s.ours, s.synced, s.baseFor)
	if err != nil {
		return nil, Plan{}, nil, err
	}
	r := &Report{
		From:    VersionRef{Version: s.cfg.LastSync.Version, Commit: s.baseCommit},
		To:      VersionRef{Version: versionOf(s.theirs), Commit: s.targetCommit},
		Items:   plan.Items,
		Counts:  map[Kind]int{},
		Pending: s.pending,
	}
	for _, it := range plan.Items {
		r.Counts[it.Kind]++
	}

	// go.mod
	if theirsMod, ok := s.theirs[goModPath]; ok {
		oursMod, err := os.ReadFile(filepath.Join(s.root, goModPath))
		if err != nil {
			return nil, Plan{}, nil, err
		}
		om, err := parseGoMod(oursMod)
		if err != nil {
			return nil, Plan{}, nil, err
		}
		tm, err := parseGoMod(theirsMod)
		if err != nil {
			return nil, Plan{}, nil, err
		}
		r.GoMod = goModChanges(om, tm)
	}

	// web/package.json (only when the project has one)
	var pkgOut []byte
	oursPkg, err := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(packageJSONPath)))
	if theirsPkg, ok := s.theirs[packageJSONPath]; ok && err == nil && s.cls.Classify(packageJSONPath) != ClassExcluded {
		basePkg, hasBase := s.base[packageJSONPath]
		if !hasBase {
			basePkg = []byte("{}")
		}
		pkgOut, r.Packages, err = mergePackageJSON(basePkg, theirsPkg, oursPkg)
		if err != nil {
			return nil, Plan{}, nil, err
		}
	}

	// What else groot-go changed.
	if s.baseCommit != s.targetCommit {
		out, err := git(s.src.dir, "diff", "--name-only", "--no-renames", s.baseCommit, s.targetCommit)
		if err != nil {
			return nil, Plan{}, nil, err
		}
		for _, p := range strings.Split(out, "\n") {
			if p == "" || p == goModPath || p == packageJSONPath {
				continue
			}
			switch s.cls.Classify(p) {
			case ClassNone:
				r.Drift = append(r.Drift, p)
			case ClassAppOwned:
				r.AppOwned = append(r.AppOwned, p)
			}
		}
	}
	r.Changelog = changelogBetween(s.theirs["CHANGELOG.md"], s.cfg.LastSync.Version, r.To.Version)
	return r, plan, pkgOut, nil
}

func runSync(o syncOpts, stdout io.Writer) (*Report, error) {
	s, err := prepare(o.root, o.from, o.ref, stdout)
	if err != nil {
		return nil, err
	}
	defer s.close()
	r, plan, pkgOut, err := s.buildReport()
	if err != nil {
		return nil, err
	}
	if err := writeJSON(filepath.Join(s.root, reportPath), r); err != nil {
		return nil, err
	}
	printReport(stdout, r, o.apply)
	if !o.apply {
		return r, nil
	}
	if err := s.apply(r, plan, pkgOut, o); err != nil {
		return r, err
	}
	printApplied(stdout, r, o)
	return r, nil
}

// apply writes the plan. Files with uncommitted changes are never
// overwritten without force. The config is written last, so a failure
// part-way leaves last_sync where it was and the next run redoes the work.
func (s *state) apply(r *Report, plan Plan, pkgOut []byte, o syncOpts) error {
	var touched []string
	for _, it := range plan.Items {
		if it.Kind.Applies() || (it.Kind == KindConflict && !o.skipConflicts) {
			touched = append(touched, it.Path)
		}
	}
	if pkgOut != nil {
		touched = append(touched, packageJSONPath)
	}
	if len(r.GoMod) > 0 {
		touched = append(touched, goModPath, "go.sum")
	}
	if !o.force {
		dirty, err := dirtyPaths(s.root, touched)
		if err != nil {
			return err
		}
		if len(dirty) > 0 {
			var list []string
			for p := range dirty {
				list = append(list, "  "+p)
			}
			sort.Strings(list)
			return fmt.Errorf("these files have uncommitted changes and sync would change them:\n%s\ncommit or stash them, or run again with -force", strings.Join(list, "\n"))
		}
	}

	conflicts := map[string]ManifestEntry{}
	for _, e := range s.manifest.Files {
		conflicts[e.Path] = e
	}
	for _, it := range plan.Items {
		full := filepath.Join(s.root, filepath.FromSlash(it.Path))
		switch it.Kind {
		case KindAdd, KindUpdate, KindMerged:
			if err := writeFile(full, it.Content); err != nil {
				return err
			}
			delete(conflicts, it.Path)
		case KindDelete:
			if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			removeEmptyDirs(s.root, filepath.Dir(full))
			delete(conflicts, it.Path)
		case KindConflict, KindBinaryConflict:
			base := s.baseCommit
			if prev, ok := conflicts[it.Path]; ok && !prev.Markers {
				base = prev.BaseCommit
			}
			markers := it.Kind == KindConflict && !o.skipConflicts
			if markers {
				if err := writeFile(full, it.Content); err != nil {
					return err
				}
			}
			conflicts[it.Path] = ManifestEntry{Path: it.Path, Kind: it.Kind, BaseCommit: base, TargetCommit: s.targetCommit, Markers: markers}
		default:
			// A carried conflict that no longer differs is settled.
			if e, ok := conflicts[it.Path]; ok && !e.Markers {
				delete(conflicts, it.Path)
			}
		}
	}
	// A carried --skip-conflicts entry that reconciles to nothing at all
	// (ours equals theirs now) does not appear in the plan: settle it.
	inPlan := map[string]bool{}
	for _, it := range plan.Items {
		inPlan[it.Path] = true
	}
	for p, e := range conflicts {
		if !e.Markers && !inPlan[p] {
			delete(conflicts, p)
		}
	}
	var m Manifest
	for _, e := range conflicts {
		m.Files = append(m.Files, e)
	}
	if err := saveManifest(s.root, m); err != nil {
		return err
	}

	if pkgOut != nil {
		if err := writeFile(filepath.Join(s.root, filepath.FromSlash(packageJSONPath)), pkgOut); err != nil {
			return err
		}
	}
	if err := applyGoModChanges(s.root, r.GoMod); err != nil {
		return err
	}

	s.cfg.LastSync = LastSync{Version: r.To.Version, Commit: s.targetCommit, Date: time.Now().UTC().Format(time.RFC3339)}
	return saveConfig(s.root, s.cfg)
}

func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	} else if bytes.HasPrefix(b, []byte("#!")) {
		mode = 0o755
	}
	return os.WriteFile(path, b, mode)
}

// removeEmptyDirs removes dir and its empty parents, up to root.
func removeEmptyDirs(root, dir string) {
	for dir != root && strings.HasPrefix(dir, root) {
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

func printReport(w io.Writer, r *Report, applying bool) {
	fmt.Fprintf(w, "groot-go %s → %s\n", r.From, r.To)
	if r.Changelog != "" {
		fmt.Fprintf(w, "\n%s\n", r.Changelog)
	}
	sections := []struct {
		kind  Kind
		title string
	}{
		{KindAdd, "New from groot-go"},
		{KindUpdate, "Updated (unchanged here)"},
		{KindMerged, "Merged with your changes"},
		{KindDelete, "Deleted upstream"},
		{KindConflict, "CONFLICTS: changed on both sides"},
		{KindBinaryConflict, "BINARY CONFLICTS: reconcile by hand"},
		{KindDeleteReview, "Deleted upstream but changed here (kept; review)"},
		{KindKeptLocalDeletion, "Deleted here (left deleted)"},
		{KindLocalChange, "Your changes (`go run ./.groot upstream` to send them back)"},
	}
	byKind := map[Kind][]string{}
	for _, it := range r.Items {
		byKind[it.Kind] = append(byKind[it.Kind], it.Path)
	}
	for _, sec := range sections {
		if paths := byKind[sec.kind]; len(paths) > 0 {
			fmt.Fprintf(w, "\n%s (%d):\n", sec.title, len(paths))
			for _, p := range paths {
				fmt.Fprintf(w, "  %s\n", p)
			}
		}
	}
	printList(w, "Unresolved conflicts from an earlier sync (resolve, then sync again)", r.Pending)
	var gm []string
	for _, c := range r.GoMod {
		gm = append(gm, c.String())
	}
	printList(w, "go.mod", gm)
	var pk []string
	for _, c := range r.Packages {
		pk = append(pk, c.String())
	}
	printList(w, packageJSONPath, pk)
	printList(w, "Drift: changed in groot-go, in no list of .groot/patterns.go", r.Drift)
	if len(r.AppOwned) > 0 {
		fmt.Fprintf(w, "\ngroot-go also changed %d file(s) of its example app (never synced; `git diff %s %s` in groot-go to see them).\n",
			len(r.AppOwned), short(r.From.Commit), short(r.To.Commit))
	}
	if r.UpToDate() {
		fmt.Fprintln(w, "\nUp to date.")
	} else if !applying {
		fmt.Fprintln(w, "\nDry run. Apply with: go run ./.groot sync")
	}
}

func printList(w io.Writer, title string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s (%d):\n", title, len(items))
	for _, it := range items {
		fmt.Fprintf(w, "  %s\n", it)
	}
}

func printApplied(w io.Writer, r *Report, o syncOpts) {
	fmt.Fprintf(w, "\nSynced to %s.\n", r.To)
	conflicts := r.Counts[KindConflict] + r.Counts[KindBinaryConflict]
	if conflicts > 0 {
		if o.skipConflicts {
			fmt.Fprintf(w, "%d conflict(s) recorded in %s and left as they were.\n", conflicts, manifestPath)
		} else {
			fmt.Fprintf(w, "%d conflict(s) have markers; recorded in %s.\n", conflicts, manifestPath)
		}
		fmt.Fprintln(w, "Resolve them with `go run ./.groot resolve` (an AI agent) or by hand.")
	}
	for _, c := range r.Packages {
		if !c.Kept {
			fmt.Fprintln(w, "web/package.json changed: run `make web` (pnpm install) to update web/pnpm-lock.yaml.")
			break
		}
	}
	fmt.Fprintln(w, "Next: go build ./... && go test ./..., then commit.")
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
