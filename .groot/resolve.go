package main

// resolve: merge the conflicts sync recorded, with an AI coding agent.
//
// By default it runs the pi coding agent (https://pi.dev) in a locked-down
// single shot: no session, no tools, no extensions, no context files; the
// conflicted file on stdin, the merged file on stdout. GROOT_RESOLVE_CMD
// replaces it with any command that reads the whole prompt on stdin and
// prints the merged file, for example GROOT_RESOLVE_CMD='claude -p'.
// Output is checked before anything is written: not empty, no conflict
// markers left. A bad answer is retried once with the reason.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type resolveOpts struct {
	root     string
	from     string
	files    []string
	dryRun   bool
	noVerify bool
	model    string
}

const resolveSystemPrompt = `You resolve merge conflicts in a Go project built on the groot-go boilerplate.
The file you get contains diff3 conflict markers:
  <<<<<<< yours        the project's version
  ||||||| last sync    groot-go's version when the project last synced
  =======
  >>>>>>> groot-go     groot-go's version now
Produce the merged file: keep every intentional change the project made AND every change groot-go made since the last sync. When both changed the same thing in incompatible ways, prefer the project's behaviour and adapt groot-go's change to it.
Output ONLY the complete merged file content: no explanation, no markdown fences, no conflict markers.`

func runResolve(o resolveOpts, stdout io.Writer) error {
	root, err := filepath.Abs(o.root)
	if err != nil {
		return err
	}
	m, err := loadManifest(root)
	if err != nil {
		return err
	}
	var todo []ManifestEntry
	for _, e := range m.Files {
		if len(o.files) == 0 || contains(o.files, e.Path) {
			todo = append(todo, e)
		}
	}
	if len(todo) == 0 {
		fmt.Fprintln(stdout, "No conflicts to resolve.")
		return nil
	}
	fmt.Fprintf(stdout, "%d conflict(s):\n", len(todo))
	for _, e := range todo {
		fmt.Fprintf(stdout, "  %s (%s)\n", e.Path, e.Kind)
	}
	if o.dryRun {
		return nil
	}

	agent, err := newAgent(o.model)
	if err != nil {
		return err
	}
	cfg, err := loadConfig(root)
	if err != nil {
		return err
	}
	module, err := projectModule(root)
	if err != nil {
		return err
	}
	var src *source // acquired only when markers must be regenerated
	defer func() {
		if src != nil {
			src.cleanup()
		}
	}()
	agentsMD, _ := os.ReadFile(filepath.Join(root, "AGENTS.md"))

	resolved := map[string]bool{}
	var failures []string
	goTouched := false
	for _, e := range todo {
		if e.Kind == KindBinaryConflict {
			failures = append(failures, e.Path+": binary, reconcile by hand")
			continue
		}
		full := filepath.Join(root, filepath.FromSlash(e.Path))
		cur, err := os.ReadFile(full)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		conflicted := cur
		if !hasConflictMarkers(cur) {
			// --skip-conflicts left the file as it was: merge it again.
			if src == nil {
				if src, err = acquire(cfg.Boilerplate, o.from, stdout); err != nil {
					return err
				}
			}
			base, theirs, err := carriedSides(src.dir, e, cfg.Boilerplate.Module, module)
			if err != nil {
				failures = append(failures, e.Path+": "+err.Error())
				continue
			}
			out, clean, err := mergeFile(cur, base, theirs, syncLabels)
			if err != nil {
				return err
			}
			if clean { // it merges cleanly now
				if err := writeFile(full, out); err != nil {
					return err
				}
				resolved[e.Path] = true
				goTouched = goTouched || strings.HasSuffix(e.Path, ".go")
				fmt.Fprintf(stdout, "✓ %s (merged cleanly)\n", e.Path)
				continue
			}
			conflicted = out
		}

		fmt.Fprintf(stdout, "… %s\n", e.Path)
		merged, err := resolveWithRetry(agent, e.Path, conflicted, agentsMD)
		if err != nil {
			failures = append(failures, e.Path+": "+err.Error())
			continue
		}
		if err := writeFile(full, merged); err != nil {
			return err
		}
		resolved[e.Path] = true
		goTouched = goTouched || strings.HasSuffix(e.Path, ".go")
		fmt.Fprintf(stdout, "✓ %s\n", e.Path)
	}

	var keep []ManifestEntry
	for _, e := range m.Files {
		if !resolved[e.Path] {
			keep = append(keep, e)
		}
	}
	if err := saveManifest(root, Manifest{Files: keep}); err != nil {
		return err
	}
	if goTouched && !o.noVerify {
		fmt.Fprintln(stdout, "Verifying: go build ./...")
		if err := goCmd(root, "build", "./..."); err != nil {
			return fmt.Errorf("the resolved files do not build; review them:\n%w", err)
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("%d conflict(s) not resolved:\n  %s", len(failures), strings.Join(failures, "\n  "))
	}
	fmt.Fprintln(stdout, "All resolved. Review the diff, then commit.")
	return nil
}

// carriedSides reads a carried conflict's base and target versions.
func carriedSides(dir string, e ManifestEntry, from, to string) (base, theirs []byte, err error) {
	read := func(commit string) ([]byte, error) {
		t, err := readTree(dir, commit, func(p string) bool { return p == e.Path })
		if err != nil {
			return nil, err
		}
		return rewriteModule(e.Path, t[e.Path], from, to), nil
	}
	if base, err = read(e.BaseCommit); err != nil {
		return nil, nil, err
	}
	theirs, err = read(e.TargetCommit)
	return base, theirs, err
}

// agent turns a prompt into a merged file.
type agent func(system, user string, file []byte) ([]byte, error)

func newAgent(model string) (agent, error) {
	if c := strings.TrimSpace(os.Getenv("GROOT_RESOLVE_CMD")); c != "" {
		return func(system, user string, file []byte) ([]byte, error) {
			prompt := system + "\n\n" + user + "\n\n--- FILE ---\n" + string(file)
			return runAgent(exec.Command("sh", "-c", c), prompt)
		}, nil
	}
	if _, err := exec.LookPath("pi"); err != nil {
		return nil, errors.New("the pi coding agent is not installed: npm install -g --ignore-scripts @earendil-works/pi-coding-agent\n" +
			"(or set GROOT_RESOLVE_CMD to a command that reads a prompt on stdin, e.g. GROOT_RESOLVE_CMD='claude -p')")
	}
	if model == "" {
		model = os.Getenv("GROOT_RESOLVE_MODEL")
	}
	return func(system, user string, file []byte) ([]byte, error) {
		args := []string{"-p", "--no-session", "--no-tools", "--no-extensions", "--no-skills",
			"--no-prompt-templates", "--no-context-files", "--system-prompt", system}
		if p := os.Getenv("GROOT_RESOLVE_PROVIDER"); p != "" {
			args = append(args, "--provider", p)
		}
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, user)
		return runAgent(exec.Command("pi", args...), string(file))
	}, nil
}

func runAgent(cmd *exec.Cmd, stdin string) ([]byte, error) {
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func resolveWithRetry(a agent, path string, conflicted, agentsMD []byte) ([]byte, error) {
	system := resolveSystemPrompt
	if len(agentsMD) > 0 {
		system += "\n\n--- The project's AGENTS.md ---\n" + string(agentsMD)
	}
	user := fmt.Sprintf("Resolve the conflicts in %s. The file follows.", path)
	feedback := ""
	for attempt := 0; attempt < 2; attempt++ {
		out, err := a(system, user+feedback, conflicted)
		if err != nil {
			return nil, err
		}
		merged := stripFences(out)
		switch {
		case len(bytes.TrimSpace(merged)) == 0:
			feedback = "\n\nYour previous answer was empty. Output the complete merged file."
		case hasConflictMarkers(merged):
			feedback = "\n\nYour previous answer still contained conflict markers. Output the merged file with none."
		default:
			if bytes.HasSuffix(conflicted, []byte("\n")) && !bytes.HasSuffix(merged, []byte("\n")) {
				merged = append(merged, '\n')
			}
			return merged, nil
		}
	}
	return nil, errors.New("the agent did not produce a valid merge (" + strings.TrimSpace(strings.TrimPrefix(feedback, "\n\n")) + ")")
}

// stripFences removes a markdown code fence wrapped around the whole answer.
func stripFences(b []byte) []byte {
	s := strings.TrimSpace(string(b))
	if !strings.HasPrefix(s, "```") {
		return b
	}
	lines := strings.Split(s, "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[len(lines)-1]) != "```" {
		return b
	}
	return []byte(strings.Join(lines[1:len(lines)-1], "\n") + "\n")
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
