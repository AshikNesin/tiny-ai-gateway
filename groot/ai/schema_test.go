package ai

import (
	"encoding/json"
	"testing"
	"time"
)

type invoice struct {
	ID       int               `json:"id"`
	Status   string            `json:"status" enum:"open,paid"`
	Lines    []line            `json:"lines"`
	Note     *string           `json:"note"`
	Tags     map[string]string `json:"tags,omitempty"`
	Due      time.Time         `json:"due"`
	Extra    json.RawMessage   `json:"extra,omitempty"`
	internal int
	Skip     string `json:"-"`
}

type line struct {
	Amount float64 `json:"amount"`
}

func TestSchemaOf(t *testing.T) {
	got, err := SchemaOf(&invoice{})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"additionalProperties":false,"properties":{"due":{"format":"date-time","type":"string"},"extra":{},"id":{"type":"integer"},` +
		`"lines":{"items":{"additionalProperties":false,"properties":{"amount":{"type":"number"}},"required":["amount"],"type":"object"},"type":"array"},` +
		`"note":{"type":"string"},"status":{"enum":["open","paid"],"type":"string"},"tags":{"additionalProperties":{"type":"string"},"type":"object"}},` +
		`"required":["id","status","lines","due"],"type":"object"}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestValidate(t *testing.T) {
	raw, _ := SchemaOf(invoice{})
	schema, _ := parseSchema(raw)
	var v any
	_ = json.Unmarshal([]byte(`{"id":1.5,"status":"void","lines":[{"amount":"x"}],"bogus":true}`), &v)
	got := validate(schema, v, "")
	want := map[string]bool{
		"due: required":                                     true,
		"id: expected integer, received number":             true,
		"status: void is not one of [open paid]":            true,
		"lines[0].amount: expected number, received string": true,
		"bogus: unexpected field":                           true,
	}
	if len(got) != len(want) {
		t.Fatalf("%q", got)
	}
	for _, p := range got {
		if !want[p] {
			t.Fatalf("unexpected problem %q in %q", p, got)
		}
	}
}
