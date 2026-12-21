package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
)

// The endpoint's wire bytes are the TypeScript SDK's: objects keep their
// key order (JavaScript insertion order), strings are escaped the way
// JSON.stringify escapes them, and numbers print the way JavaScript prints
// them. Values decoded from a request are nil, bool, string, json.Number,
// []any and obj, so a request's own values (an id, a filter) echo back as
// the SDK echoes them.

// member is one member of an obj.
type member struct {
	k string
	v any
}

// obj is a JSON object that keeps its key order.
type obj []member

// get returns the value of key k.
func (o obj) get(k string) (any, bool) {
	for _, m := range o {
		if m.k == k {
			return m.v, true
		}
	}
	return nil, false
}

// has reports whether k is a key of o.
func (o obj) has(k string) bool {
	_, ok := o.get(k)
	return ok
}

// set replaces k's value in place, or appends k (JavaScript's assignment).
func (o obj) set(k string, v any) obj {
	for i := range o {
		if o[i].k == k {
			o[i].v = v
			return o
		}
	}
	return append(o, member{k, v})
}

// without returns a copy of o without key k.
func (o obj) without(k string) obj {
	out := make(obj, 0, len(o))
	for _, m := range o {
		if m.k != k {
			out = append(out, m)
		}
	}
	return out
}

func (o obj) MarshalJSON() ([]byte, error) { return encode(o), nil }

// decodeJSON parses one JSON document, keeping object key order and
// numbers as written. A repeated key keeps its first position and its
// last value, as JSON.parse does.
func decodeJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			o := obj{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, _ := kt.(string)
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				o = o.set(k, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return o, nil
		case '[':
			a := []any{}
			for dec.More() {
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return a, nil
		}
		return nil, errors.New("unexpected delimiter")
	default:
		return t, nil
	}
}

// encode writes v as JSON.stringify would.
func encode(v any) []byte {
	var b bytes.Buffer
	writeJSON(&b, v)
	return b.Bytes()
}

func writeJSON(b *bytes.Buffer, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case string:
		writeString(b, x)
	case json.Number:
		f, err := x.Float64()
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			b.WriteString("null")
			return
		}
		b.WriteString(jsNumber(f))
	case float64:
		b.WriteString(jsNumber(x))
	case int:
		b.WriteString(strconv.Itoa(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case obj:
		b.WriteByte('{')
		first := true
		for _, m := range x {
			if !first {
				b.WriteByte(',')
			}
			first = false
			writeString(b, m.k)
			b.WriteByte(':')
			writeJSON(b, m.v)
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSON(b, e)
		}
		b.WriteByte(']')
	case []string:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writeString(b, e)
		}
		b.WriteByte(']')
	case json.RawMessage:
		if len(bytes.TrimSpace(x)) == 0 {
			b.WriteString("null")
			return
		}
		if d, err := decodeJSON(x); err == nil {
			writeJSON(b, d)
			return
		}
		b.WriteString("null")
	default:
		// Anything else (an app's struct or map) goes through encoding/json
		// and is read back so its strings and numbers print like the rest.
		var raw bytes.Buffer
		enc := json.NewEncoder(&raw)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			b.WriteString("null")
			return
		}
		writeJSON(b, json.RawMessage(raw.Bytes()))
	}
}

// writeString quotes s as JSON.stringify does: \b \f \n \r \t, \uXXXX for
// other control characters, everything else as is.
func writeString(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(`\u00`)
				b.WriteByte("0123456789abcdef"[r>>4])
				b.WriteByte("0123456789abcdef"[r&0xf])
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// jsNumber prints f as JavaScript's Number#toString does.
func jsNumber(f float64) string {
	switch {
	case math.IsNaN(f) || math.IsInf(f, 0):
		return "null" // JSON.stringify(NaN) and (Infinity) are null
	case f == 0:
		return "0"
	}
	if a := math.Abs(f); a >= 1e-7 && a < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	s := strconv.FormatFloat(f, 'e', -1, 64) // 1e+21, 1.5e-07
	mant, exp, _ := strings.Cut(s, "e")
	sign := exp[:1]
	exp = strings.TrimLeft(exp[1:], "0")
	return mant + "e" + sign + exp
}

// jsonType is the type name zod reports for a decoded value ("received …").
func jsonType(v any, present bool) string {
	if !present {
		return "undefined"
	}
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		return "number"
	case []any:
		return "array"
	case obj:
		return "object"
	}
	return "unknown"
}

// isInteger reports whether v is a number with no fractional part
// (JavaScript's Number.isInteger).
func isInteger(v any) bool {
	n, ok := v.(json.Number)
	if !ok {
		return false
	}
	f, err := n.Float64()
	return err == nil && !math.IsInf(f, 0) && f == math.Trunc(f)
}

// issue is one zod issue, as the SDK prints a failed request-params parse
// (String(zodError): JSON.stringify(issues, null, 2)).
type issue struct {
	expected string // invalid_type
	path     []any
	message  string
}

// invalidType is zod's invalid_type issue.
func invalidType(expected string, v any, present bool, path ...any) issue {
	return issue{expected: expected, path: path, message: "Invalid input: expected " + expected + ", received " + jsonType(v, present)}
}

// formatIssues is String(zodError) for issues.
func formatIssues(issues []issue) string {
	list := make([]any, 0, len(issues))
	for _, is := range issues {
		path := is.path
		if path == nil {
			path = []any{}
		}
		list = append(list, obj{{"expected", is.expected}, {"code", "invalid_type"}, {"path", path}, {"message", is.message}})
	}
	var out bytes.Buffer
	_ = json.Indent(&out, encode(list), "", "  ")
	return out.String()
}
