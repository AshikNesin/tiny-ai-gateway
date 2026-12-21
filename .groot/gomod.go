package main

// go.mod is the project's own file, but groot/ code needs groot-go's
// dependencies and Go version. Sync raises the project to them: the go
// directive and each direct requirement of groot-go's go.mod, when the
// project has an older version or none. It never lowers a version or
// removes a requirement; `go mod tidy` afterwards drops what nothing uses.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type goModule struct {
	Path    string
	Version string
}

type goModFile struct {
	Module  struct{ Path string }
	Go      string
	Require []struct {
		Path     string
		Version  string
		Indirect bool
	}
}

// GoModChange is one change sync makes to the project's go.mod.
type GoModChange struct {
	Path string `json:"path"` // "go" for the go directive
	From string `json:"from"`
	To   string `json:"to"`
}

func (c GoModChange) String() string {
	from := c.From
	if from == "" {
		from = "(none)"
	}
	return fmt.Sprintf("%s %s → %s", c.Path, from, c.To)
}

// parseGoMod parses go.mod content with `go mod edit -json`.
func parseGoMod(content []byte) (goModFile, error) {
	dir, err := os.MkdirTemp("", "groot-gomod-")
	if err != nil {
		return goModFile{}, err
	}
	defer os.RemoveAll(dir)
	f := filepath.Join(dir, "go.mod")
	if err := os.WriteFile(f, content, 0o644); err != nil {
		return goModFile{}, err
	}
	out, err := exec.Command("go", "mod", "edit", "-json", f).Output()
	if err != nil {
		return goModFile{}, fmt.Errorf("parse go.mod: %w", exitDetail(err))
	}
	var m goModFile
	return m, json.Unmarshal(out, &m)
}

// goModChanges lists what raising ours to theirs needs.
func goModChanges(ours, theirs goModFile) []GoModChange {
	var changes []GoModChange
	if theirs.Go != "" && compareVersions(theirs.Go, ours.Go) > 0 {
		changes = append(changes, GoModChange{Path: "go", From: ours.Go, To: theirs.Go})
	}
	have := map[string]string{}
	for _, r := range ours.Require {
		have[r.Path] = r.Version
	}
	for _, r := range theirs.Require {
		if r.Indirect || r.Path == ours.Module.Path {
			continue
		}
		if cur, ok := have[r.Path]; !ok || compareVersions(r.Version, cur) > 0 {
			changes = append(changes, GoModChange{Path: r.Path, From: cur, To: r.Version})
		}
	}
	return changes
}

// applyGoModChanges runs the go commands that make the changes, then
// `go mod tidy`.
func applyGoModChanges(root string, changes []GoModChange) error {
	if len(changes) == 0 {
		return nil
	}
	var gets []string
	for _, c := range changes {
		if c.Path == "go" {
			if err := goCmd(root, "mod", "edit", "-go="+c.To); err != nil {
				return err
			}
			continue
		}
		gets = append(gets, c.Path+"@"+c.To)
	}
	if len(gets) > 0 {
		if err := goCmd(root, append([]string{"get"}, gets...)...); err != nil {
			return err
		}
	}
	return goCmd(root, "mod", "tidy")
}

func goCmd(dir string, args ...string) error {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return nil
}

func exitDetail(err error) error {
	if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(ee.Stderr)))
	}
	return err
}

// compareVersions compares semantic versions ("v1.2.3", "v1.2.3-pre",
// pseudo-versions) and Go versions ("1.26", "1.26.0", "1.27rc1"). It
// returns -1, 0 or +1. An empty version is lower than any other.
func compareVersions(a, b string) int {
	if a == b {
		return 0
	}
	if a == "" {
		return -1
	}
	if b == "" {
		return 1
	}
	aCore, aPre := splitVersion(a)
	bCore, bPre := splitVersion(b)
	for i := 0; i < max(len(aCore), len(bCore)); i++ {
		var x, y int
		if i < len(aCore) {
			x = aCore[i]
		}
		if i < len(bCore) {
			y = bCore[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	switch {
	case aPre == bPre:
		return 0
	case aPre == "": // a release is newer than its pre-releases
		return 1
	case bPre == "":
		return -1
	case aPre < bPre:
		return -1
	}
	return 1
}

func splitVersion(v string) ([]int, string) {
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexByte(v, '+'); i >= 0 {
		v = v[:i]
	}
	pre := ""
	if i := strings.IndexByte(v, '-'); i >= 0 {
		v, pre = v[:i], v[i+1:]
	}
	// Go's own pre-releases: 1.27rc1, 1.27beta2.
	for _, tag := range []string{"rc", "beta", "alpha"} {
		if i := strings.Index(v, tag); i >= 0 {
			v, pre = v[:i], v[i:]
			break
		}
	}
	var core []int
	for _, part := range strings.Split(v, ".") {
		n, _ := strconv.Atoi(part)
		core = append(core, n)
	}
	return core, pre
}
