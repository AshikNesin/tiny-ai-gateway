package main

// Which paths sync moves between groot-go and a project. This file is the
// single source of truth: sync, upstream and adopt all classify with it,
// and docs/groot/sync.md points here rather than repeating the lists.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Synced paths are boilerplate: groot-go owns them, sync three-way merges
// them into a project, and upstream sends a project's changes back.
var syncedPatterns = []string{
	"groot/**",
	".groot/**",
	"web/vendor/groot/**",
	"web/embed.go",
	"web/tsconfig.groot.json",
	"web/vite.groot.ts",
	"groot.mk",
	"docs/groot/**",
	".github/workflows/groot-sync.yml",
}

// Immutable paths are never synced, and additional_exclusions cannot make
// them synced: per-project sync state and secrets.
var immutablePatterns = []string{
	".groot/boilerplate-sync.json",
	".groot/sync-report.json",
	".groot/needs-review/**",
	"**/.env",
	"**/.env.*",
	"**/*.pem",
	"**/*.key",
}

// Merged paths are app-owned files that carry something groot/ needs;
// sync merges only that part (see gomod.go and pkgjson.go).
const (
	goModPath       = "go.mod"
	packageJSONPath = "web/package.json"
)

// App-owned paths are the example app and project files: a project
// replaces them, so sync never touches them. groot-go changes to them are
// counted in the report, not applied. Anything that matches none of these
// lists is reported as drift: new boilerplate surface to classify here.
var appOwnedPatterns = []string{
	"app/**",
	"cmd/**",
	"web/src/**",
	"web/public/**",
	"web/scripts/**",
	"web/index.html",
	"web/package.json",
	"web/pnpm-lock.yaml",
	"web/pnpm-workspace.yaml",
	"web/tsconfig.json",
	"web/vite.config.ts",
	"web/dist/.gitkeep",
	"go.mod",
	"go.sum",
	"Makefile",
	"Dockerfile",
	".dockerignore",
	".gitignore",
	"README.md",
	"AGENTS.md",
	"CLAUDE.md",
	"CHANGELOG.md",
	"LICENSE",
	".github/workflows/ci.yml",
	".github/workflows/release.yml",
	"docs/adr/**",
}

// Class says how sync treats a path.
type Class int

const (
	ClassNone      Class = iota // matches no list: drift when it changes upstream
	ClassSynced                 // boilerplate: three-way merged
	ClassAppOwned               // the project's own: never touched
	ClassExcluded               // synced, but the project opted out (additional_exclusions)
	ClassImmutable              // never synced
)

// Classifier classifies paths for one project's exclusions.
type Classifier struct {
	exclusions []string
	synced     []string // more synced patterns: see AddSynced
}

// AddSynced adds synced patterns to this copy's own. Sync adds those of the
// groot-go commits it syncs between, so a release that moves boilerplate
// (kit/ to groot/ in 0.3.0) syncs right even when an older copy of this
// tool runs it: the old paths are deleted and the new ones added.
func (c *Classifier) AddSynced(patterns ...string) {
	c.synced = append(c.synced, patterns...)
}

// syncedPatternsIn returns the syncedPatterns list of a patterns.go source:
// nil when there is none to read.
func syncedPatternsIn(src []byte) []string {
	f, err := parser.ParseFile(token.NewFileSet(), "patterns.go", src, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			if name.Name != "syncedPatterns" || i >= len(spec.Values) {
				continue
			}
			lit, ok := spec.Values[i].(*ast.CompositeLit)
			if !ok {
				continue
			}
			for _, e := range lit.Elts {
				if b, ok := e.(*ast.BasicLit); ok && b.Kind == token.STRING {
					if v, err := strconv.Unquote(b.Value); err == nil {
						out = append(out, v)
					}
				}
			}
		}
		return false
	})
	return out
}

// NewClassifier returns a Classifier honouring the project's
// additional_exclusions.
func NewClassifier(exclusions []string) *Classifier {
	return &Classifier{exclusions: exclusions}
}

// Classify returns p's class. p is slash-separated and relative to the
// project root.
func (c *Classifier) Classify(p string) Class {
	switch {
	case matchAny(immutablePatterns, p):
		return ClassImmutable
	case matchAny(c.exclusions, p):
		return ClassExcluded
	case matchAny(syncedPatterns, p), matchAny(c.synced, p):
		return ClassSynced
	case matchAny(appOwnedPatterns, p):
		return ClassAppOwned
	}
	return ClassNone
}

// Synced reports whether p is synced for this project.
func (c *Classifier) Synced(p string) bool { return c.Classify(p) == ClassSynced }

func matchAny(patterns []string, p string) bool {
	for _, pat := range patterns {
		if Match(pat, p) {
			return true
		}
	}
	return false
}

var (
	globMu    sync.Mutex
	globCache = map[string]*regexp.Regexp{}
)

// Match reports whether the slash-separated path p matches glob pattern
// pat. "*" matches within one path segment, "**" matches any number of
// segments (including none), "?" one character. A pattern with no glob
// characters that names a directory ("groot") matches everything under it.
func Match(pat, p string) bool {
	p = path.Clean(strings.TrimPrefix(p, "./"))
	pat = strings.TrimSuffix(strings.TrimPrefix(pat, "./"), "/")
	if !strings.ContainsAny(pat, "*?[") {
		return p == pat || strings.HasPrefix(p, pat+"/")
	}
	globMu.Lock()
	re, ok := globCache[pat]
	if !ok {
		re = regexp.MustCompile(globToRegexp(pat))
		globCache[pat] = re
	}
	globMu.Unlock()
	return re.MatchString(p)
}

func globToRegexp(pat string) string {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pat); i++ {
		c := pat[i]
		switch {
		case c == '*' && i+1 < len(pat) && pat[i+1] == '*':
			i++
			if i+1 < len(pat) && pat[i+1] == '/' {
				i++
				b.WriteString("(?:.*/)?") // "**/" : zero or more directories
			} else {
				b.WriteString(".*")
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return b.String()
}
