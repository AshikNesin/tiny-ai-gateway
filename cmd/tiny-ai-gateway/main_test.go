package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ashiknesin/tiny-ai-gateway/internal/gateway"
	"github.com/ashiknesin/tiny-ai-gateway/internal/store"
)

func TestParseFlagsAnywhere(t *testing.T) {
	fl := newFlags("t", "t")
	db := dbFlag(fl)
	replace := fl.Bool("replace", false, "")
	rest, err := parse(fl, []string{"a.yaml", "-db", "x.db", "b", "-replace"})
	if err != nil {
		t.Fatal(err)
	}
	if *db != "x.db" || !*replace || !slices.Equal(rest, []string{"a.yaml", "b"}) {
		t.Fatalf("db=%q replace=%v rest=%q", *db, *replace, rest)
	}
}

func TestParseHelpAndBadFlag(t *testing.T) {
	fl := newFlags("t", "t")
	fl.SetOutput(new(strings.Builder))
	if _, err := parse(fl, []string{"x", "-h"}); !errors.Is(err, errHelp) {
		t.Fatalf("-h: %v", err)
	}
	if _, err := parse(fl, []string{"-nope"}); !errors.Is(err, errFlags) {
		t.Fatalf("-nope: %v", err)
	}
}

func TestEnvBool(t *testing.T) {
	for v, want := range map[string]bool{"1": true, "true": true, "0": false, "false": false, "maybe": true, "": true} {
		t.Setenv("TINY_AIGW_TEST_BOOL", v)
		if got := envBool("TEST_BOOL", true); got != want {
			t.Errorf("%q: got %v", v, got)
		}
	}
}

func TestTailscaleExitNodeFlagAndEnv(t *testing.T) {
	t.Setenv("TINY_AIGW_TAILSCALE_EXIT_NODE", "auto")
	fl := newFlags("serve", "serve")
	exitNode := fl.String("tailscale-exit-node", env("TAILSCALE_EXIT_NODE", ""), "")
	if _, err := parse(fl, nil); err != nil {
		t.Fatal(err)
	}
	if *exitNode != "auto" {
		t.Fatalf("env default = %q, want auto", *exitNode)
	}
	if _, err := parse(fl, []string{"--tailscale-exit-node", "home-pi"}); err != nil {
		t.Fatal(err)
	}
	if *exitNode != "home-pi" {
		t.Fatalf("flag override = %q, want home-pi", *exitNode)
	}
}

func TestKeyIDAcceptsFullKey(t *testing.T) {
	id := "abcd1234"
	full := "tgw_" + id + "_" + strings.Repeat("x", 43)
	if got := keyID(full); got != id {
		t.Fatalf("keyID(full) = %q, want %q", got, id)
	}
	if got := keyID("abcd1234"); got != "abcd1234" {
		t.Fatalf("keyID(id) = %q", got)
	}
}

// Management commands must not create a database: a typo in -db would
// otherwise leave an empty file behind and report nothing wrong.
func TestManagementCommandsDoNotCreateDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "typo", "gw.db")
	for _, args := range [][]string{
		{"config", "export", "-db", path},
		{"keys", "list", "-db", path},
		{"keys", "revoke", "abc", "-db", path},
		{"keys", "create", "-name", "x", "-db", path},
	} {
		err := run(args[0], args[1:])
		if err == nil || !strings.Contains(err.Error(), "no database at") {
			t.Errorf("%q: err = %v", args, err)
		}
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a directory was created: %v", err)
	}
}

func TestHelpOpensNoDatabase(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, args := range [][]string{{"keys", "-h"}, {"config", "--help"}, {"help", "keys", "create"}} {
		if err := run(args[0], args[1:]); err != nil && !errors.Is(err, errHelp) {
			t.Errorf("%q: %v", args, err)
		}
	}
	if _, err := os.Stat("data"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("help created data/")
	}
}

func TestKeysCreateRejectsNegatives(t *testing.T) {
	for _, f := range []string{"-budget", "-expires-days", "-rpm"} {
		err := run("keys", []string{"create", "-name", "x", f, "-1"})
		if err == nil || !strings.Contains(err.Error(), "negative") {
			t.Errorf("%s -1: %v", f, err)
		}
	}
}

func TestCheckValidatesTheFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, e := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY", "OPENROUTER_API_KEY"} {
		t.Setenv(e, "")
	}
	os.WriteFile("typo.yaml", []byte("providerz: []\n"), 0o600)
	if err := run("check", []string{"-config", "typo.yaml"}); err == nil || !strings.Contains(err.Error(), "typo.yaml is not valid") {
		t.Fatalf("typo: %v", err)
	}
	if err := run("check", []string{"-config", "missing.yaml"}); err == nil {
		t.Fatal("a missing -config file passed")
	}
	if err := run("check", nil); err == nil || !strings.Contains(err.Error(), "no providers") {
		t.Fatalf("no providers: %v", err)
	}
	t.Setenv("OPENAI_API_KEY", "sk-test")
	if err := run("check", nil); err != nil {
		t.Fatalf("env provider: %v", err)
	}
}

func TestCheckFailsOnDisabledProvider(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("TINY_AIGW_TEST_UNSET_KEY", "")
	os.WriteFile("c.yaml", []byte("auto_providers: false\nproviders:\n  - {name: p, kind: openai_compatible, base_url: \"https://example.com/v1\", keys: [{ref: \"env:TINY_AIGW_TEST_UNSET_KEY\"}]}\n"), 0o600)
	err := run("check", []string{"-config", "c.yaml"})
	if err == nil || !strings.Contains(err.Error(), "p disabled") {
		t.Fatalf("disabled provider: %v", err)
	}
}

func TestProviderSummary(t *testing.T) {
	s := &gateway.Snapshot{Providers: map[string]*gateway.Provider{"openai": {}, "anthropic": {}}}
	f := &gateway.File{Providers: []gateway.ProviderFile{{Name: "openai"}}}
	want := "anthropic (from environment), openai (from config)"
	if got := providerSummary(s, f); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// A first start that fails on the config file leaves no empty database
// behind: otherwise the next start would skip the fixed file.
func TestServeRemovesNewDBOnBadConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("TINY_AIGW_SECRET_KEY", "a-long-enough-test-secret")
	os.WriteFile("bad.yaml", []byte("models:\n  - {name: x, provider: opnai}\n"), 0o600)
	err := run("serve", []string{"-config", "bad.yaml", "-db", "data/gw.db", "-addr", "127.0.0.1:0"})
	if err == nil || !strings.Contains(err.Error(), `unknown provider "opnai"`) {
		t.Fatalf("err = %v", err)
	}
	if dbExists("data/gw.db") {
		t.Fatal("an empty database was left behind")
	}
}

// check says which built-in providers the models need, what is turned
// off, and which models a budget cannot see.
func TestCheckNotes(t *testing.T) {
	for _, e := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY", "OPENROUTER_API_KEY"} {
		t.Setenv(e, "")
	}
	t.Setenv("ANTHROPIC_API_KEY", "a")
	f, err := gateway.ParseConfig([]byte(`
disabled_providers: [openrouter]
providers: [{name: local, kind: openai_compatible, base_url: "http://127.0.0.1:9/v1", allow_private: true}]
models:
  - {name: gpt, provider: openai, upstream_model: gpt-5}
  - {name: mine, provider: local, upstream_model: my-own-model}
`))
	if err != nil {
		t.Fatal(err)
	}
	budget := 5.0
	s, err := gateway.BuildSnapshot(f, []store.KeyRecord{{ID: "k", Name: "k", BudgetUSDMonth: &budget}})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(checkNotes(s, f), "\n")
	for _, want := range []string{
		"openai is built in but OPENAI_API_KEY is not set; models gpt answer with that",
		"turned off on the admin page (disabled_providers): openrouter",
		"can use these unpriced ones without limit: mine ",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}
