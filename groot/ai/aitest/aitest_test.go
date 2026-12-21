package aitest

import (
	"context"
	"errors"
	"testing"

	"github.com/ashiknesin/tiny-ai-gateway/groot/ai"
)

type person struct {
	Name string `json:"name"`
	Age  int    `json:"age"`
}

func TestFakeDrivesTheRealClient(t *testing.T) {
	fake := New()
	c := fake.Client("my-model")
	if c.Provider() != "fake" || c.Model() != "my-model" {
		t.Fatalf("%s/%s", c.Provider(), c.Model())
	}
	fake.SetResponses(
		ToolCall("extract_data", map[string]any{"name": "Jane", "age": 28}),
		func(call *ai.Call) *ai.Response {
			return Text("echo: " + call.Messages[0].Content + " @" + call.Reasoning)
		},
		Error("provider exploded"),
		Text("Hel", "lo"),
		ToolCall("extract_data", map[string]any{"name": "Jo"}),
	)

	var p person
	if err := c.GenerateObject(context.Background(), ai.ObjectRequest{Prompt: "Jane is 28."}, &p); err != nil || p != (person{"Jane", 28}) {
		t.Fatalf("%+v %v", p, err)
	}
	// A custom model gets reasoning capped: "max" becomes "high".
	if got, err := c.Text(context.Background(), "ping", ai.Options{Reasoning: "max"}); err != nil || got != "echo: ping @high" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := c.Text(context.Background(), "x"); err == nil || err.Error() != "provider exploded" {
		t.Fatalf("%v", err)
	}
	var deltas []string
	if text, err := c.Stream(context.Background(), ai.Request{Prompt: "s"}, func(d string) error { deltas = append(deltas, d); return nil }); err != nil || text != "Hello" || len(deltas) != 2 {
		t.Fatalf("%q %v %v", text, deltas, err)
	}
	if err := c.GenerateObject(context.Background(), ai.ObjectRequest{Prompt: "Jo"}, &p); err == nil || err.Error() != "AI output failed schema validation: age: required" {
		t.Fatalf("%v", err)
	}
	if _, err := c.Text(context.Background(), "none left"); !errors.Is(err, ErrNoResponse) {
		t.Fatalf("%v", err)
	}
	calls := fake.Calls()
	if len(calls) != 6 || calls[0].Output == nil || calls[0].Output.Name != "extract_data" || calls[1].Output != nil {
		t.Fatalf("%d calls: %+v", len(calls), calls)
	}
}
