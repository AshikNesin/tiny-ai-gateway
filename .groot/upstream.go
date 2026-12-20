package main

// upstream: send a project's changes to synced files back to groot-go.
// It is sync with the sides swapped: each changed file is three-way merged
// onto groot-go's HEAD (base = the last sync), so anything groot-go changed
// since is kept, not reverted. Files that merge cleanly can be sent; the
// rest are listed. The selected files are committed on a new branch of a
// fresh groot-go clone, pushed, and opened as a pull request with gh.

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type upstreamOpts struct {
	root   string
	from   string
	files  []string
	all    bool
	dryRun bool
	noPR   bool
}

// candidate is one file upstream can send.
type candidate struct {
	path    string
	content []byte // groot-go's module form; nil = delete
	added   int
	removed int
}

type upstreamPlan struct {
	candidates []candidate
	conflicts  []string // groot-go changed the same lines: sync first
	gone       []string // groot-go deleted the file since
}

// planUpstream finds the project's changes and merges each onto groot-go.
func planUpstream(s *state) (upstreamPlan, error) {
	var up upstreamPlan
	from, to := s.module, s.cfg.Boilerplate.Module
	paths := map[string]bool{}
	for p := range s.ours {
		paths[p] = true
	}
	for p := range s.base {
		if s.cls.Synced(p) {
			paths[p] = true
		}
	}
	sorted := make([]string, 0, len(paths))
	for p := range paths {
		if s.synced(p) {
			sorted = append(sorted, p)
		}
	}
	sort.Strings(sorted)
	// A conflict --skip-conflicts left unmerged is not a local change:
	// sending it would revert groot-go's side of it.
	skipped := map[string]bool{}
	for _, e := range s.manifest.Files {
		skipped[e.Path] = true
	}

	for _, p := range sorted {
		o, hasO := s.ours[p]
		b, hasB := s.base[p]
		t, hasT := s.theirs[p]
		if same(o, hasO, b, hasB) || !hasO {
			continue // unchanged here, or deleted here (deletions are not sent)
		}
		if skipped[p] {
			up.conflicts = append(up.conflicts, p)
			continue
		}
		// Back to groot-go's form for the merge and the commit.
		o = rewriteModule(p, o, from, to)
		b = rewriteModule(p, b, from, to)
		t = rewriteModule(p, t, from, to)
		switch {
		case hasB && !hasT:
			up.gone = append(up.gone, p)
			continue
		case !hasB && !hasT: // a new file here
			up.candidates = append(up.candidates, candidate{path: p, content: o})
			continue
		}
		var merged []byte
		if !hasB { // added on both sides
			if !bytes.Equal(o, t) {
				up.conflicts = append(up.conflicts, p)
			}
			continue
		}
		if isBinary(o) || isBinary(t) {
			if bytes.Equal(t, b) {
				up.candidates = append(up.candidates, candidate{path: p, content: o})
			} else {
				up.conflicts = append(up.conflicts, p)
			}
			continue
		}
		out, clean, err := mergeFile(t, b, o, [3]string{"groot-go", "last sync", "yours"})
		if err != nil {
			return up, err
		}
		if !clean {
			up.conflicts = append(up.conflicts, p)
			continue
		}
		merged = out
		if bytes.Equal(merged, t) {
			continue // groot-go has it already
		}
		up.candidates = append(up.candidates, candidate{path: p, content: merged})
	}
	for i := range up.candidates {
		c := &up.candidates[i]
		c.added, c.removed = lineStats(s.theirs[c.path], c.content, s.module, s.cfg.Boilerplate.Module, c.path)
	}
	return up, nil
}

// lineStats counts added and removed lines between groot-go's file and
// the candidate, with git diff --no-index --numstat.
func lineStats(theirs, content []byte, from, to, p string) (int, int) {
	dir, err := os.MkdirTemp("", "groot-stat-")
	if err != nil {
		return 0, 0
	}
	defer os.RemoveAll(dir)
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	_ = os.WriteFile(a, rewriteModule(p, theirs, from, to), 0o600)
	_ = os.WriteFile(b, content, 0o600)
	out, _ := exec.Command("git", "diff", "--no-index", "--numstat", a, b).Output()
	var add, del int
	fmt.Sscanf(string(out), "%d\t%d", &add, &del)
	return add, del
}

func runUpstream(o upstreamOpts, stdin io.Reader, stdout io.Writer) error {
	s, err := prepare(o.root, o.from, "HEAD", stdout)
	if err != nil {
		return err
	}
	defer s.close()
	up, err := planUpstream(s)
	if err != nil {
		return err
	}

	printList(stdout, "Changed on both sides: run `go run ./.groot sync`, resolve, then upstream again", up.conflicts)
	printList(stdout, "Deleted in groot-go since your last sync (skipped)", up.gone)
	if len(up.candidates) == 0 {
		fmt.Fprintln(stdout, "\nNothing to upstream: your synced files match groot-go.")
		return nil
	}
	fmt.Fprintf(stdout, "\nCan be upstreamed (%d):\n", len(up.candidates))
	for _, c := range up.candidates {
		fmt.Fprintf(stdout, "  %-50s +%d -%d\n", c.path, c.added, c.removed)
	}
	if o.dryRun {
		return nil
	}

	selected, err := selectCandidates(up.candidates, o, stdin, stdout)
	if err != nil {
		return err
	}
	if len(selected) == 0 {
		fmt.Fprintln(stdout, "Nothing selected.")
		return nil
	}
	return openUpstreamPR(s, selected, o, stdout)
}

func selectCandidates(cands []candidate, o upstreamOpts, stdin io.Reader, stdout io.Writer) ([]candidate, error) {
	if o.all {
		return cands, nil
	}
	if len(o.files) > 0 {
		var out []candidate
		for _, f := range o.files {
			found := false
			for _, c := range cands {
				if c.path == f {
					out = append(out, c)
					found = true
				}
			}
			if !found {
				return nil, fmt.Errorf("%s is not among the files that can be upstreamed", f)
			}
		}
		return out, nil
	}
	r := bufio.NewReader(stdin)
	var out []candidate
	fmt.Fprintln(stdout)
	for _, c := range cands {
		fmt.Fprintf(stdout, "Upstream %s? [y/N] ", c.path)
		line, err := r.ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a == "y" || a == "yes" {
			out = append(out, c)
		}
		if err != nil {
			fmt.Fprintln(stdout)
			break
		}
	}
	return out, nil
}

func openUpstreamPR(s *state, selected []candidate, o upstreamOpts, stdout io.Writer) error {
	if !o.noPR {
		if _, err := exec.LookPath("gh"); err != nil {
			return fmt.Errorf("the GitHub CLI (gh) is needed to open the pull request: install it and run `gh auth login` (or pass -no-pr)")
		}
	}
	tmp, err := os.MkdirTemp("", "groot-upstream-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	// Clone what the project syncs from, so the branch starts at its HEAD.
	origin := s.cfg.Boilerplate.Repo
	if u, err := git(s.src.dir, "remote", "get-url", "origin"); err == nil && sameRepo(u, s.cfg.Boilerplate.Repo) {
		origin = u
	} else if o.from != "" || os.Getenv("GROOT_GO_DIR") != "" {
		origin = s.src.dir // a local checkout without that origin (tests, forks)
	}
	fmt.Fprintf(stdout, "Cloning %s\n", origin)
	if _, err := git("", "clone", "--quiet", origin, tmp); err != nil {
		return err
	}

	project := path.Base(s.module)
	branch := fmt.Sprintf("upstream/%s/%s", project, time.Now().UTC().Format("20060102-150405"))
	if _, err := git(tmp, "checkout", "--quiet", "-b", branch); err != nil {
		return err
	}
	var applied []candidate
	for _, c := range selected {
		full := filepath.Join(tmp, filepath.FromSlash(c.path))
		// Re-merge onto the fresh clone: HEAD may have moved since.
		cur, err := os.ReadFile(full)
		if err == nil && s.base[c.path] != nil {
			b := rewriteModule(c.path, s.base[c.path], s.module, s.cfg.Boilerplate.Module)
			mine := rewriteModule(c.path, s.ours[c.path], s.module, s.cfg.Boilerplate.Module)
			out, clean, err := mergeFile(cur, b, mine, [3]string{"groot-go", "last sync", "yours"})
			if err != nil {
				return err
			}
			if !clean {
				fmt.Fprintf(stdout, "skipped %s: groot-go changed it again meanwhile; sync first\n", c.path)
				continue
			}
			c.content = out
		}
		if err := writeFile(full, c.content); err != nil {
			return err
		}
		applied = append(applied, c)
	}
	if len(applied) == 0 {
		return fmt.Errorf("nothing left to upstream")
	}
	if _, err := git(tmp, "add", "-A"); err != nil {
		return err
	}
	var list strings.Builder
	for _, c := range applied {
		fmt.Fprintf(&list, "- `%s` (+%d -%d)\n", c.path, c.added, c.removed)
	}
	title := fmt.Sprintf("Upstream from %s: %d file(s)", project, len(applied))
	body := fmt.Sprintf("Changes made in **%s** (module `%s`) to files synced from groot-go, merged onto groot-go's HEAD by `go run ./.groot upstream`.\n\n%s\nLast synced: %s.\n\nBefore merging: add a CHANGELOG.md entry and bump .groot/VERSION if this is a release-worthy change.\n",
		project, s.module, list.String(), VersionRef{Version: s.cfg.LastSync.Version, Commit: s.cfg.LastSync.Commit})
	if _, err := git(tmp, "commit", "--quiet", "-m", title, "-m", list.String()); err != nil {
		// No git identity configured: commit as the tool.
		if _, err := git(tmp, "-c", "user.name=groot upstream", "-c", "user.email=groot-upstream@users.noreply.github.com",
			"commit", "--quiet", "-m", title, "-m", list.String()); err != nil {
			return err
		}
	}
	if _, err := git(tmp, "push", "--quiet", "-u", "origin", branch); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Pushed %s\n", branch)
	if o.noPR {
		return nil
	}
	slug, err := githubSlug(s.cfg.Boilerplate.Repo)
	if err != nil {
		return err
	}
	cmd := exec.Command("gh", "pr", "create", "--repo", slug, "--head", branch, "--title", title, "--body", body)
	cmd.Dir = tmp
	cmd.Stdout, cmd.Stderr = stdout, stdout
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("gh pr create failed (%v); open it by hand: https://github.com/%s/compare/%s?expand=1", err, slug, branch)
	}
	return nil
}
