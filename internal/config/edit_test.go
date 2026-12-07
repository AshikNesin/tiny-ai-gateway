package config

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func mustParse(t *testing.T, b []byte) *File {
	t.Helper()
	f, err := Parse(b)
	if err != nil {
		t.Fatalf("edited file does not parse: %v\n%s", err, b)
	}
	return f
}

func TestEditKeepsCommentsAndStyle(t *testing.T) {
	src, err := os.ReadFile("../../gateway.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f := mustParse(t, src)
	var sonnet ModelFile
	for _, m := range f.Models {
		if m.Name == "sonnet" {
			sonnet = m
		}
	}
	sonnet.Price.OutputPerMTok = 16
	out, err := SetModel(src, sonnet)
	if err != nil {
		t.Fatal(err)
	}
	got := mustParse(t, out)
	if got.Models[0].Price.OutputPerMTok != 16 || got.Models[0].Name != "sonnet" {
		t.Fatalf("price not changed: %+v", got.Models[0])
	}
	// Every comment in the original survives, and the diff is one line.
	for _, line := range strings.Split(string(src), "\n") {
		if c := strings.TrimSpace(line); strings.HasPrefix(c, "#") && !strings.Contains(string(out), c) {
			t.Errorf("comment lost: %q", c)
		}
	}
	if !strings.Contains(string(out), "# if Anthropic is rate limited or down") {
		t.Error("line comment lost")
	}
	var changed []string
	for _, d := range LineDiff(string(src), string(out)) {
		if d.Op == "+" || d.Op == "-" {
			changed = append(changed, d.Op+d.Text)
		}
	}
	if len(changed) != 2 || !strings.Contains(changed[1], "output_per_mtok: 16") || !strings.Contains(changed[1], "{input_per_mtok: 3") {
		t.Fatalf("want one line changed, in flow style; got %q", changed)
	}
	if Fingerprint(src) == Fingerprint(out) {
		t.Fatal("fingerprint did not change")
	}
}

func TestEditAddAndDelete(t *testing.T) {
	src := []byte("models:\n  - {name: a, provider: openai, upstream_model: x}\nroutes:\n  r:\n    deployments: [{model: a}]\n")
	out, err := SetModel(src, ModelFile{Name: "b", Provider: "openai", UpstreamModel: "z", Price: PriceFile{InputPerMTok: 1, OutputPerMTok: 2}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "- {name: b, provider: openai, upstream_model: z, price: {input_per_mtok: 1, output_per_mtok: 2}}") {
		t.Fatalf("new model not written like its neighbours:\n%s", out)
	}
	out, err = SetRoute(out, "s", RouteFile{Deployments: []RouteTargetFile{{Model: "b"}}, Fallback: []string{"r"}})
	if err != nil {
		t.Fatal(err)
	}
	f := mustParse(t, out)
	if len(f.Routes["s"].Deployments) != 1 || f.Routes["s"].Fallback[0] != "r" {
		t.Fatalf("route s: %+v", f.Routes["s"])
	}
	if out, err = DeleteRoute(out, "s"); err != nil {
		t.Fatal(err)
	}
	if out, err = DeleteModel(out, "b"); err != nil {
		t.Fatal(err)
	}
	if f := mustParse(t, out); len(f.Models) != 1 || len(f.Routes) != 1 {
		t.Fatalf("after deletes: %s", out)
	}
	if _, err := DeleteModel(out, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing: %v", err)
	}
}

func TestEditEmptyFile(t *testing.T) {
	out, err := SetRoute(nil, "smart", RouteFile{Deployments: []RouteTargetFile{{Model: "openai/gpt-5"}}, Retry: RetryFile{BackoffBase: Duration(2e8)}})
	if err != nil {
		t.Fatal(err)
	}
	f := mustParse(t, out)
	if f.Routes["smart"].Retry.BackoffBase != Duration(2e8) {
		t.Fatalf("got:\n%s", out)
	}
	if !strings.Contains(string(out), "backoff_base: 200ms") {
		t.Fatalf("duration not readable:\n%s", out)
	}
	// "models:" with no value is null in YAML; adding to it must work.
	if out, err = SetModel([]byte("models:\n"), ModelFile{Name: "a", Provider: "openai"}); err != nil || len(mustParse(t, out).Models) != 1 {
		t.Fatalf("null models: %v\n%s", err, out)
	}
}

func TestLineDiff(t *testing.T) {
	d := LineDiff("a\nb\nc\nd\ne\nf\ng\n", "a\nb\nc\nX\ne\nf\ng\n")
	var s []string
	for _, l := range d {
		s = append(s, l.Op+l.Text)
	}
	if strings.Join(s, "|") != "~| b| c|-d|+X| e| f|~" {
		t.Fatalf("diff: %q", s)
	}
}

func TestEditSplicesIntoBlockStyle(t *testing.T) {
	// List items at column 0, blank lines and comments: all kept, and a new
	// entry indented like its siblings.
	src := "models:\n- name: a\n  provider: openai\n\n# b next\n- name: b\n  provider: openai   # aligned\n"
	out, err := SetModel([]byte(src), ModelFile{Name: "a", Provider: "gemini"})
	if err != nil {
		t.Fatal(err)
	}
	if out, err = SetModel(out, ModelFile{Name: "c", Provider: "openai"}); err != nil {
		t.Fatal(err)
	}
	want := "models:\n- name: a\n  provider: gemini\n\n# b next\n- name: b\n  provider: openai   # aligned\n- name: c\n  provider: openai\n"
	if string(out) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	mustParse(t, out)
}
