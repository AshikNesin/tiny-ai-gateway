package mcp

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode/utf16"
)

// Tool argument (and output) checks. groot's tools declare zod schemas,
// which the SDK lists as JSON Schema and validates with zod; here the
// JSON Schema is what an app declares, and validateSchema reports what
// the equivalent zod schema reports, in zod v4's order and words. The
// SDK joins the issues as "path: message, …"
// (core-internal/src/util/standardSchema.ts, formatIssue and
// validateStandardSchema).

const maxSafeInteger = 1<<53 - 1

// validateSchema checks v (a decoded JSON value) against schema.
func validateSchema(v any, schema obj) []issue {
	return check(v, true, schema, nil)
}

// joinIssues is validateStandardSchema's error string.
func joinIssues(issues []issue) string {
	parts := make([]string, len(issues))
	for i, is := range issues {
		if len(is.path) == 0 {
			parts[i] = is.message
			continue
		}
		segs := make([]string, len(is.path))
		for j, p := range is.path {
			segs[j] = fmt.Sprint(p)
		}
		parts[i] = strings.Join(segs, ".") + ": " + is.message
	}
	return strings.Join(parts, ", ")
}

func at(path []any, msg string) issue { return issue{path: path, message: msg} }

func with(path []any, seg any) []any {
	return append(append([]any{}, path...), seg)
}

// zodType is the type name zod's invalid_type issue expects for a JSON
// Schema type (z.int()'s base is z.number()).
func zodType(t string) string {
	if t == "integer" {
		return "number"
	}
	return t
}

func schemaTypes(schema obj) []string {
	switch t, _ := schema.get("type"); tt := t.(type) {
	case string:
		return []string{tt}
	case []any:
		var out []string
		for _, x := range tt {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func isJSONType(v any, t string) bool {
	switch t {
	case "object":
		return isPlainObject(v)
	case "array":
		return isArray(v)
	case "string":
		return isString(v)
	case "number", "integer":
		_, ok := v.(json.Number)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "null":
		return v == nil
	}
	return true
}

// check is one schema node: present is false for a missing property.
func check(v any, present bool, schema obj, path []any) []issue {
	// z.enum / z.literal: the value check stands in for the type check.
	if e, ok := schema.get("enum"); ok {
		if list, ok := e.([]any); ok {
			if present && containsJSON(list, v) {
				return nil
			}
			return []issue{at(path, enumIssue(list))}
		}
	}
	if c, ok := schema.get("const"); ok {
		if present && equalJSON(c, v) {
			return nil
		}
		return []issue{at(path, "Invalid input: expected "+string(encode(c)))}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if alts, ok := schema.get(key); ok {
			if list, ok := alts.([]any); ok && len(list) > 0 {
				matched := 0
				for _, a := range list {
					if ao, ok := a.(obj); ok && present && len(check(v, true, ao, path)) == 0 {
						matched++
					}
				}
				if matched == 0 || (key == "oneOf" && matched > 1) {
					return []issue{at(path, "Invalid input")}
				}
			}
		}
	}
	types := schemaTypes(schema)
	switch {
	case len(types) == 0:
		if !present {
			return nil // z.unknown()
		}
		return checkValue(v, "", schema, path)
	case len(types) == 2 && (types[0] == "null" || types[1] == "null"):
		// T.nullable(): null passes; anything else is checked as T.
		inner := types[0]
		if inner == "null" {
			inner = types[1]
		}
		if present && v == nil {
			return nil
		}
		types = []string{inner}
	case len(types) > 1:
		if present {
			for _, t := range types {
				if isJSONType(v, t) {
					return checkValue(v, t, schema, path)
				}
			}
		}
		return []issue{at(path, "Invalid input")}
	}
	t := types[0]
	if !present || !isJSONType(v, zodType(t)) {
		return []issue{invalidType(zodType(t), v, present, path...)}
	}
	return checkValue(v, t, schema, path)
}

// checkValue runs the checks of a value whose type is right.
func checkValue(v any, t string, schema obj, path []any) []issue {
	var out []issue
	switch x := v.(type) {
	case json.Number:
		f, _ := x.Float64()
		if t == "integer" {
			if f != math.Trunc(f) || math.IsInf(f, 0) {
				return []issue{at(path, "Invalid input: expected int, received number")}
			}
			if f > maxSafeInteger {
				out = append(out, at(path, "Too big: expected int to be <=9007199254740991"))
			}
			if f < -maxSafeInteger {
				out = append(out, at(path, "Too small: expected int to be >=-9007199254740991"))
			}
		}
		if n, ok := num(schema, "minimum"); ok && f < n {
			out = append(out, at(path, "Too small: expected number to be >="+jsNumber(n)))
		}
		if n, ok := num(schema, "exclusiveMinimum"); ok && f <= n {
			out = append(out, at(path, "Too small: expected number to be >"+jsNumber(n)))
		}
		if n, ok := num(schema, "maximum"); ok && f > n {
			out = append(out, at(path, "Too big: expected number to be <="+jsNumber(n)))
		}
		if n, ok := num(schema, "exclusiveMaximum"); ok && f >= n {
			out = append(out, at(path, "Too big: expected number to be <"+jsNumber(n)))
		}
		if n, ok := num(schema, "multipleOf"); ok && n != 0 && math.Mod(f, n) != 0 {
			out = append(out, at(path, "Invalid number: must be a multiple of "+jsNumber(n)))
		}
	case string:
		l := float64(len(utf16.Encode([]rune(x)))) // JavaScript's String#length
		if n, ok := num(schema, "minLength"); ok && l < n {
			out = append(out, at(path, "Too small: expected string to have >="+jsNumber(n)+" characters"))
		}
		if n, ok := num(schema, "maxLength"); ok && l > n {
			out = append(out, at(path, "Too big: expected string to have <="+jsNumber(n)+" characters"))
		}
		if p, ok := schema.get("pattern"); ok {
			if ps, ok := p.(string); ok {
				if re, err := regexp.Compile(ps); err == nil && !re.MatchString(x) {
					out = append(out, at(path, "Invalid string: must match pattern /"+ps+"/"))
				}
			}
		}
	case []any:
		if items, ok := schema.get("items"); ok {
			if io, ok := items.(obj); ok {
				for i, el := range x {
					out = append(out, check(el, true, io, with(path, i))...)
				}
			}
		}
		if n, ok := num(schema, "minItems"); ok && float64(len(x)) < n {
			out = append(out, at(path, "Too small: expected array to have >="+jsNumber(n)+" items"))
		}
		if n, ok := num(schema, "maxItems"); ok && float64(len(x)) > n {
			out = append(out, at(path, "Too big: expected array to have <="+jsNumber(n)+" items"))
		}
	case obj:
		out = checkObject(x, schema, path)
	}
	return out
}

// checkObject is z.object: the shape's keys in schema order, then the
// keys outside it (z.strictObject's unrecognized_keys, or a catchall).
func checkObject(x obj, schema obj, path []any) []issue {
	var out []issue
	props, _ := schema.get("properties")
	shape, _ := props.(obj)
	required := map[string]bool{}
	if r, ok := schema.get("required"); ok {
		if list, ok := r.([]any); ok {
			for _, k := range list {
				if s, ok := k.(string); ok {
					required[s] = true
				}
			}
		}
	}
	for _, p := range shape {
		ps, ok := p.v.(obj)
		if !ok {
			continue
		}
		v, present := x.get(p.k)
		if !present && !required[p.k] {
			continue
		}
		out = append(out, check(v, present, ps, with(path, p.k))...)
	}
	var unknown []string
	ap, _ := schema.get("additionalProperties")
	for _, m := range x {
		if shape.has(m.k) {
			continue
		}
		switch a := ap.(type) {
		case bool:
			if !a {
				unknown = append(unknown, string(encode(m.k)))
			}
		case obj:
			out = append(out, check(m.v, true, a, with(path, m.k))...)
		}
	}
	switch len(unknown) {
	case 0:
	case 1:
		out = append(out, at(path, "Unrecognized key: "+unknown[0]))
	default:
		out = append(out, at(path, "Unrecognized keys: "+strings.Join(unknown, ", ")))
	}
	return out
}

// enumIssue is zod's message for a value outside z.enum / a literal union.
func enumIssue(list []any) string {
	if len(list) == 1 {
		return "Invalid input: expected " + string(encode(list[0]))
	}
	quoted := make([]string, len(list))
	for i, v := range list {
		quoted[i] = string(encode(v))
	}
	return "Invalid option: expected one of " + strings.Join(quoted, "|")
}

func num(schema obj, key string) (float64, bool) {
	v, ok := schema.get(key)
	if !ok {
		return 0, false
	}
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	return f, err == nil
}

func containsJSON(list []any, v any) bool {
	for _, x := range list {
		if equalJSON(x, v) {
			return true
		}
	}
	return false
}

// equalJSON compares two decoded JSON values (numbers by value).
func equalJSON(a, b any) bool {
	if an, ok := a.(json.Number); ok {
		bn, ok := b.(json.Number)
		if !ok {
			return false
		}
		af, _ := an.Float64()
		bf, _ := bn.Float64()
		return af == bf
	}
	return string(encode(a)) == string(encode(b))
}
