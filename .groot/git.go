package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Tree maps slash-separated paths to file contents.
type Tree map[string][]byte

// git runs git in dir and returns its trimmed stdout.
func git(dir string, args ...string) (string, error) {
	out, err := gitBytes(dir, nil, args...)
	return strings.TrimSpace(string(out)), err
}

func gitBytes(dir string, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return out, fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return out, nil
}

// readTree reads every blob of commit in the repository at dir whose path
// keep accepts. Symlinks and submodules are skipped.
func readTree(dir, commit string, keep func(string) bool) (Tree, error) {
	out, err := gitBytes(dir, nil, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return nil, err
	}
	var paths, shas []string
	for _, rec := range bytes.Split(out, []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		meta, p, ok := bytes.Cut(rec, []byte{'\t'})
		if !ok {
			continue
		}
		f := strings.Fields(string(meta)) // mode type sha
		if len(f) != 3 || f[1] != "blob" || f[0] == "120000" {
			continue
		}
		if keep != nil && !keep(string(p)) {
			continue
		}
		paths = append(paths, string(p))
		shas = append(shas, f[2])
	}
	tree := make(Tree, len(paths))
	if len(paths) == 0 {
		return tree, nil
	}
	blobs, err := catBlobs(dir, shas)
	if err != nil {
		return nil, err
	}
	for i, p := range paths {
		tree[p] = blobs[i]
	}
	return tree, nil
}

// catBlobs reads blobs in one `git cat-file --batch` process.
func catBlobs(dir string, shas []string) ([][]byte, error) {
	cmd := exec.Command("git", "cat-file", "--batch")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(strings.Join(shas, "\n") + "\n")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	r := bufio.NewReader(stdout)
	blobs := make([][]byte, 0, len(shas))
	for range shas {
		header, err := r.ReadString('\n')
		if err != nil {
			cmd.Wait()
			return nil, fmt.Errorf("git cat-file: %v %s", err, stderr.String())
		}
		f := strings.Fields(header) // sha type size
		if len(f) != 3 {
			cmd.Wait()
			return nil, fmt.Errorf("git cat-file: unexpected %q", header)
		}
		size, _ := strconv.Atoi(f[2])
		buf := make([]byte, size+1) // content and its trailing newline
		if _, err := io.ReadFull(r, buf); err != nil {
			cmd.Wait()
			return nil, err
		}
		blobs = append(blobs, buf[:size])
	}
	return blobs, cmd.Wait()
}

// resolveCommit returns the full SHA of rev, or an error naming it.
func resolveCommit(dir, rev string) (string, error) {
	sha, err := git(dir, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil || sha == "" {
		return "", fmt.Errorf("commit %s is not in %s", rev, dir)
	}
	return sha, nil
}

// listProjectFiles lists tracked and untracked-but-not-ignored files.
func listProjectFiles(root string) ([]string, error) {
	out, err := gitBytes(root, nil, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return nil, fmt.Errorf("%w (groot-go sync needs the project to be a git repository)", err)
	}
	seen := map[string]bool{}
	var files []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		// ls-files --cached lists files deleted from the working tree too.
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(p))); err == nil {
			files = append(files, p)
		}
	}
	return files, nil
}

// dirtyPaths returns which of paths have uncommitted changes.
func dirtyPaths(root string, paths []string) (map[string]bool, error) {
	dirty := map[string]bool{}
	if len(paths) == 0 {
		return dirty, nil
	}
	args := append([]string{"status", "--porcelain", "-z", "--untracked-files=all", "--"}, paths...)
	out, err := gitBytes(root, nil, args...)
	if err != nil {
		return nil, err
	}
	recs := strings.Split(string(out), "\x00")
	for i := 0; i < len(recs); i++ {
		rec := recs[i]
		if len(rec) < 4 {
			continue
		}
		dirty[rec[3:]] = true
		if rec[0] == 'R' || rec[0] == 'C' { // a rename carries its source next
			i++
		}
	}
	return dirty, nil
}

// sameRepo reports whether two remote URLs name the same repository
// (https and ssh forms, with or without .git, any case).
func sameRepo(a, b string) bool {
	return normalizeRepo(a) == normalizeRepo(b)
}

func normalizeRepo(u string) string {
	u = strings.ToLower(strings.TrimSpace(u))
	u = strings.TrimSuffix(strings.TrimSuffix(u, "/"), ".git")
	for _, p := range []string{"https://", "http://", "ssh://", "git://"} {
		u = strings.TrimPrefix(u, p)
	}
	u = strings.TrimPrefix(u, "git@")
	if i := strings.Index(u, "@"); i >= 0 { // https://token@github.com/...
		u = u[i+1:]
	}
	return strings.Replace(u, ":", "/", 1)
}

// githubSlug returns "owner/repo" for a GitHub remote URL.
func githubSlug(repo string) (string, error) {
	n := normalizeRepo(repo)
	rest, ok := strings.CutPrefix(n, "github.com/")
	if !ok || strings.Count(rest, "/") != 1 {
		return "", errors.New("not a GitHub repository URL: " + repo)
	}
	return rest, nil
}

// isBinary reports whether content looks binary (a NUL in the first 8 KB).
func isBinary(b []byte) bool {
	if len(b) > 8000 {
		b = b[:8000]
	}
	return bytes.IndexByte(b, 0) >= 0
}

// mergeFile three-way merges with `git merge-file --diff3`. clean is false
// when the result holds conflict markers.
func mergeFile(ours, base, theirs []byte, labels [3]string) (out []byte, clean bool, err error) {
	dir, err := os.MkdirTemp("", "groot-merge-")
	if err != nil {
		return nil, false, err
	}
	defer os.RemoveAll(dir)
	names := [3]string{"ours", "base", "theirs"}
	for i, b := range [3][]byte{ours, base, theirs} {
		if err := os.WriteFile(filepath.Join(dir, names[i]), b, 0o600); err != nil {
			return nil, false, err
		}
	}
	cmd := exec.Command("git", "merge-file", "-p", "--diff3",
		"-L", labels[0], "-L", labels[1], "-L", labels[2], "ours", "base", "theirs")
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err = cmd.Output()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return out, true, nil
	case errors.As(err, &exit) && exit.ExitCode() > 0 && exit.ExitCode() < 128:
		return out, false, nil // the exit code counts the conflicts
	default:
		return nil, false, fmt.Errorf("git merge-file: %v %s", err, stderr.String())
	}
}

// hasConflictMarkers reports whether b contains a line that starts a
// conflict block.
func hasConflictMarkers(b []byte) bool {
	for _, line := range bytes.Split(b, []byte{'\n'}) {
		for _, m := range []string{"<<<<<<< ", ">>>>>>> ", "||||||| "} {
			if bytes.HasPrefix(line, []byte(m)) {
				return true
			}
		}
		if bytes.Equal(bytes.TrimRight(line, "\r"), []byte("=======")) {
			return true
		}
	}
	return false
}
