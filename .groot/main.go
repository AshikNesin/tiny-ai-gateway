// Command groot keeps a project in step with the groot-go boilerplate.
// Run it from the project root:
//
//	go run ./.groot check      dry run: what sync would change
//	go run ./.groot sync       pull groot-go's changes (three-way merge)
//	go run ./.groot resolve    resolve sync conflicts with an AI coding agent
//	go run ./.groot upstream   send the project's groot/ changes back as a pull request
//	go run ./.groot version    the groot-go version last synced
//
// And from a groot-go checkout:
//
//	go run ./.groot init -module example.com/myapp     turn a fresh clone into a new project
//	go -C ~/Code/groot-go run ./.groot adopt -project .   set up an existing project
//
// See docs/groot/sync.md. The tool uses only the standard library, git
// and the go command, so it runs in any project without extra modules.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "groot:", err)
		}
		os.Exit(1)
	}
}

const usage = `usage: go run ./.groot <command> [flags]

  check      dry run: what sync would change (writes .groot/sync-report.json)
  sync       pull groot-go's changes into this project
  resolve    resolve sync conflicts with an AI coding agent
  upstream   send this project's groot/ changes back to groot-go as a pull request
  version    print the groot-go version this project last synced
  adopt      (from a groot-go checkout) set up an existing project for sync
  init       (in a fresh groot-go clone) turn it into a new project

Run a command with -h for its flags. Guide: docs/groot/sync.md`

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprintln(stdout, usage)
		return nil
	}
	cmd, rest := args[0], args[1:]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	project := fs.String("project", ".", "the project's root directory")
	switch cmd {
	case "check", "sync":
		from := fs.String("from", "", "a groot-go checkout to read from (default: $GROOT_GO_DIR, ~/Code/groot-go, else a fresh clone)")
		ref := fs.String("ref", "HEAD", "the groot-go commit, branch or tag to sync to")
		skip := fs.Bool("skip-conflicts", false, "sync: record conflicts without writing markers (keeps the tree compilable, for CI)")
		force := fs.Bool("force", false, "sync: overwrite files that have uncommitted changes")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		_, err := runSync(syncOpts{root: *project, from: *from, ref: *ref, apply: cmd == "sync", skipConflicts: *skip, force: *force}, stdout)
		return err
	case "resolve":
		from := fs.String("from", "", "a groot-go checkout to read from (to regenerate markers)")
		var files multiFlag
		fs.Var(&files, "file", "resolve only this file (repeatable)")
		dry := fs.Bool("dry-run", false, "list the pending conflicts only")
		noVerify := fs.Bool("no-verify", false, "skip `go build ./...` afterwards")
		model := fs.String("model", "", "pi: the model to use ($GROOT_RESOLVE_MODEL)")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		return runResolve(resolveOpts{root: *project, from: *from, files: files, dryRun: *dry, noVerify: *noVerify, model: *model}, stdout)
	case "upstream":
		from := fs.String("from", "", "a groot-go checkout to read from (to compute the diff)")
		var files multiFlag
		fs.Var(&files, "file", "upstream this file (repeatable); default: ask about each")
		all := fs.Bool("all", false, "upstream every file that merges cleanly")
		dry := fs.Bool("dry-run", false, "list what would be upstreamed")
		noPR := fs.Bool("no-pr", false, "push the branch but do not open a pull request")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		return runUpstream(upstreamOpts{root: *project, from: *from, files: files, all: *all, dryRun: *dry, noPR: *noPR}, stdin, stdout)
	case "adopt":
		var exclude multiFlag
		fs.Var(&exclude, "exclude", "keep this path (glob) your own: never synced (repeatable)")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		return runAdopt(adoptOpts{project: *project, boilerplate: ".", exclude: exclude}, stdout)
	case "init":
		module := fs.String("module", "", "the new project's Go module path (required), e.g. github.com/me/myapp")
		name := fs.String("name", "", "the app's name (default: the module path's last element)")
		keepGit := fs.Bool("keep-git", false, "keep groot-go's git history instead of starting a fresh repository")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		return runInit(initOpts{root: *project, module: *module, name: *name, keepGit: *keepGit}, stdout)
	case "version":
		if err := fs.Parse(rest); err != nil {
			return err
		}
		cfg, err := loadConfig(*project)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s\n", VersionRef{Version: cfg.LastSync.Version, Commit: cfg.LastSync.Commit})
		return nil
	case "help", "-h", "-help", "--help":
		fmt.Fprintln(stdout, usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", cmd, usage)
}

type multiFlag []string

func (m *multiFlag) String() string     { return fmt.Sprint(*m) }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }
