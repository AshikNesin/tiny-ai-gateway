package main

// adopt and init: the two ways a project starts syncing.
//
//	init   a fresh clone of groot-go becomes a new project: the module path
//	       and app name are rewritten, and last_sync points at the commit
//	       it was cloned from.
//	adopt  an existing project (not cloned from groot-go) takes every
//	       synced file it lacks, keeps its own version of the ones it has,
//	       and records groot-go's HEAD as its last sync. Its own versions
//	       then show up as local changes: upstream candidates, or paths to
//	       list in additional_exclusions.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type adoptOpts struct {
	project     string
	boilerplate string // the groot-go checkout (adopt runs from it)
	exclude     []string
}

func runAdopt(o adoptOpts, stdout io.Writer) error {
	bp, err := filepath.Abs(o.boilerplate)
	if err != nil {
		return err
	}
	root, err := filepath.Abs(o.project)
	if err != nil {
		return err
	}
	if bp == root {
		return errors.New("adopt runs from a groot-go checkout and points at a project: go -C ~/Code/groot-go run ./.groot adopt -project /path/to/project")
	}
	if m, err := projectModule(bp); err != nil || m != boilerplateModule {
		return fmt.Errorf("%s is not a groot-go checkout (its module is not %s)", bp, boilerplateModule)
	}
	module, err := projectModule(root)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(root, configPath)); err == nil {
		return fmt.Errorf("%s already exists: the project is set up; use `go run ./.groot sync`", configPath)
	}
	if _, err := git(root, "rev-parse", "--git-dir"); err != nil {
		return fmt.Errorf("%s is not a git repository", root)
	}
	head, err := resolveCommit(bp, "HEAD")
	if err != nil {
		return err
	}
	if st, _ := git(bp, "status", "--porcelain"); st != "" {
		fmt.Fprintln(stdout, "note: the groot-go checkout has uncommitted changes; adopt uses its last commit")
	}

	cls := NewClassifier(o.exclude)
	theirs, err := readTree(bp, head, func(p string) bool {
		return cls.Synced(p) || p == goModPath || p == packageJSONPath
	})
	if err != nil {
		return err
	}
	theirs = rewriteTree(theirs, boilerplateModule, module)

	var added, same, kept []string
	paths := make([]string, 0, len(theirs))
	for p := range theirs {
		if cls.Synced(p) {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		full := filepath.Join(root, filepath.FromSlash(p))
		cur, err := os.ReadFile(full)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if err := writeFile(full, theirs[p]); err != nil {
				return err
			}
			added = append(added, p)
		case err != nil:
			return err
		case bytes.Equal(cur, theirs[p]):
			same = append(same, p)
		default:
			kept = append(kept, p)
		}
	}

	var gm []GoModChange
	if tm, ok := theirs[goModPath]; ok {
		om, err := os.ReadFile(filepath.Join(root, goModPath))
		if err != nil {
			return err
		}
		a, err := parseGoMod(om)
		if err != nil {
			return err
		}
		b, err := parseGoMod(tm)
		if err != nil {
			return err
		}
		gm = goModChanges(a, b)
		if err := applyGoModChanges(root, gm); err != nil {
			return err
		}
	}
	var pk []PkgChange
	if tp, ok := theirs[packageJSONPath]; ok {
		op, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(packageJSONPath)))
		if err == nil {
			out, changes, err := mergePackageJSON(nil, tp, op)
			if err != nil {
				return err
			}
			pk = changes
			if out != nil {
				if err := writeFile(filepath.Join(root, filepath.FromSlash(packageJSONPath)), out); err != nil {
					return err
				}
			}
		}
	}

	cfg := defaultConfig()
	if o.exclude != nil {
		cfg.AdditionalExclusions = o.exclude
	}
	cfg.LastSync = LastSync{Version: versionOf(theirs), Commit: head, Date: time.Now().UTC().Format(time.RFC3339)}
	if err := saveConfig(root, cfg); err != nil {
		return err
	}

	fmt.Fprintf(stdout, "Adopted groot-go %s into %s.\n", VersionRef{Version: cfg.LastSync.Version, Commit: head}, root)
	printList(stdout, "Added", added)
	fmt.Fprintf(stdout, "\nAlready identical: %d file(s).\n", len(same))
	printList(stdout, "Kept your version (now local changes: upstream them, align them with groot-go, or add them to additional_exclusions)", kept)
	var gml []string
	for _, c := range gm {
		gml = append(gml, c.String())
	}
	printList(stdout, "go.mod", gml)
	var pkl []string
	for _, c := range pk {
		pkl = append(pkl, c.String())
	}
	printList(stdout, packageJSONPath, pkl)
	fmt.Fprintln(stdout, "\nNext: add `APP := <binary name>` and `include groot.mk` to the Makefile, ignore .groot/sync-report.json in .gitignore,\nthen go build ./... and commit. Later syncs: go run ./.groot sync")
	return nil
}

type initOpts struct {
	root    string
	module  string
	name    string
	keepGit bool
}

var validModule = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._~/-]*[a-zA-Z0-9]$`)
var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Files init removes: they belong to groot-go itself.
var templateOnly = []string{"web/scripts/sync-groot.sh", "CHANGELOG.md", ".github/workflows/ci.yml"}

func runInit(o initOpts, stdout io.Writer) error {
	root, err := filepath.Abs(o.root)
	if err != nil {
		return err
	}
	if !validModule.MatchString(o.module) || strings.Contains(o.module, "//") {
		return fmt.Errorf("-module: want a Go module path such as github.com/me/myapp, got %q", o.module)
	}
	if o.name == "" {
		o.name = strings.ToLower(path.Base(o.module))
	}
	if !validName.MatchString(o.name) {
		return fmt.Errorf("-name: want lowercase letters, digits and dashes, got %q", o.name)
	}
	cur, err := projectModule(root)
	if err != nil {
		return err
	}
	if cur != boilerplateModule {
		return fmt.Errorf("init turns a fresh groot-go clone into a project; this module is %s. For an existing project use adopt", cur)
	}
	if st, err := git(root, "status", "--porcelain"); err != nil || st != "" {
		return errors.New("init needs a clean groot-go clone (git status shows changes)")
	}
	head, err := resolveCommit(root, "HEAD")
	if err != nil {
		return err
	}
	version := strings.TrimSpace(readOr(filepath.Join(root, versionPath), ""))

	// 1. Rewrite the module path in every Go file and go.mod.
	err = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if nb := rewriteModule(filepath.ToSlash(rel), b, boilerplateModule, o.module); !bytes.Equal(nb, b) {
			return os.WriteFile(p, nb, 0o644)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := goCmd(root, "mod", "edit", "-module", o.module); err != nil {
		return err
	}

	// 2. The app's name.
	if o.name != boilerplateName {
		if err := os.Rename(filepath.Join(root, "cmd", boilerplateName), filepath.Join(root, "cmd", o.name)); err != nil {
			return err
		}
	}
	replacements := []struct{ file, old, new string }{
		{"Makefile", "APP := " + boilerplateName, "APP := " + o.name},
		{"Dockerfile", "./cmd/" + boilerplateName, "./cmd/" + o.name},
		{"app/server.go", `const Name = "` + boilerplateName + `"`, `const Name = "` + o.name + `"`},
		{"web/src/lib/app.ts", `APP_NAME = "` + boilerplateName + `"`, `APP_NAME = "` + o.name + `"`},
		{"web/index.html", "<title>" + boilerplateName + "</title>", "<title>" + o.name + "</title>"},
		{"web/package.json", `"name": "` + boilerplateName + `-web"`, `"name": "` + o.name + `-web"`},
	}
	for _, r := range replacements {
		p := filepath.Join(root, filepath.FromSlash(r.file))
		b, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(p, bytes.ReplaceAll(b, []byte(r.old), []byte(r.new)), 0o644); err != nil {
			return err
		}
	}
	for _, f := range templateOnly {
		_ = os.Remove(filepath.Join(root, filepath.FromSlash(f)))
	}
	readme := fmt.Sprintf("# %s\n\nBuilt on [groot-go](%s) %s.\n\n```bash\nmake dev      # Go server + Vite with live reload: http://localhost:5173\nmake test\nmake build    # one binary in bin/\n```\n\nKeep the boilerplate current with `go run ./.groot sync`; see docs/groot/sync.md.\n",
		o.name, boilerplateRepo, VersionRef{Version: version, Commit: head})
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte(readme), 0o644); err != nil {
		return err
	}

	// 3. The sync config.
	cfg := defaultConfig()
	cfg.LastSync = LastSync{Version: version, Commit: head, Date: time.Now().UTC().Format(time.RFC3339)}
	if err := saveConfig(root, cfg); err != nil {
		return err
	}

	// 4. A fresh history, unless asked to keep groot-go's.
	if !o.keepGit {
		if err := os.RemoveAll(filepath.Join(root, ".git")); err != nil {
			return err
		}
		if _, err := git(root, "init", "--quiet", "-b", "main"); err != nil {
			return err
		}
		if _, err := git(root, "add", "-A"); err != nil {
			return err
		}
		msg := "Start " + o.name + " from groot-go " + VersionRef{Version: version, Commit: head}.String()
		if _, err := git(root, "commit", "--quiet", "-m", msg); err != nil {
			fmt.Fprintln(stdout, "note: could not commit (set git user.name and user.email), files are staged")
		}
	}
	fmt.Fprintf(stdout, "Created %s (module %s) from groot-go %s.\nNext: make dev\n", o.name, o.module, VersionRef{Version: version, Commit: head})
	return nil
}

func readOr(p, def string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return def
	}
	return string(b)
}
