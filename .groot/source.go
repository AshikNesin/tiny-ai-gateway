package main

// Finding a groot-go checkout to read from. Sync only ever reads commits
// (never a working tree), so any checkout that has them will do.

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type source struct {
	dir     string
	cleanup func()
}

// acquire returns a groot-go checkout, in this order:
//
//  1. from (the -from flag) or $GROOT_GO_DIR: used as it is.
//  2. ~/Code/<boilerplate name> when its origin is the configured repo and
//     its working tree is clean: fast-forwarded (best effort) and used.
//  3. a fresh clone of the configured repo into a temp directory, removed
//     afterwards.
//
// A checkout found at 1 or 2 is never modified beyond that fast-forward.
func acquire(b Boilerplate, from string, log io.Writer) (*source, error) {
	if from == "" {
		from = os.Getenv("GROOT_GO_DIR")
	}
	if from != "" {
		abs, err := filepath.Abs(from)
		if err != nil {
			return nil, err
		}
		if _, err := git(abs, "rev-parse", "--git-dir"); err != nil {
			return nil, fmt.Errorf("%s is not a git checkout of %s", abs, b.Name)
		}
		return &source{dir: abs, cleanup: func() {}}, nil
	}

	if home, err := os.UserHomeDir(); err == nil {
		local := filepath.Join(home, "Code", b.Name)
		if reusable(local, b.Repo) {
			fmt.Fprintf(log, "Using %s\n", local)
			if branch, err := git(local, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
				_, _ = git(local, "checkout", "--quiet", strings.TrimPrefix(branch, "origin/"))
			}
			_, _ = git(local, "pull", "--quiet", "--ff-only")
			return &source{dir: local, cleanup: func() {}}, nil
		}
	}

	tmp, err := os.MkdirTemp("", "groot-go-")
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(log, "Cloning %s\n", b.Repo)
	if _, err := git("", "clone", "--quiet", "--no-checkout", b.Repo, tmp); err != nil {
		os.RemoveAll(tmp)
		return nil, err
	}
	return &source{dir: tmp, cleanup: func() { os.RemoveAll(tmp) }}, nil
}

func reusable(dir, repo string) bool {
	origin, err := git(dir, "remote", "get-url", "origin")
	if err != nil || !sameRepo(origin, repo) {
		return false
	}
	status, err := git(dir, "status", "--porcelain")
	return err == nil && status == ""
}
