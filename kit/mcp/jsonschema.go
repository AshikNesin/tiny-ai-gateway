package mcp

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"unicode/utf8"
)

// validateSchema checks v (decoded with encoding/json into any) against
// a subset of JSON Schema and returns one message per problem, each
// prefixed with its path ("limit: must be <= 100").
func validateSchema(v any, schema map[string]any, path string) []string {
	if schema == nil {
		return nil
	}
	at := func(msg string) string {
		if path == "" {
			return msg
		}
		return path + ": " + msg
	}
	var out []string
	if t, ok := schema["type"]; ok {
		types := []string{}
		switch tt := t.(type) {
		case string:
			types = append(types, tt)
		case []any:
			for _, x := range tt {
				if s, ok := x.(string); ok {
					types = append(types, s)
				}
			}
		}
		matched := len(types) == 0
		for _, ty := range types {
			if isType(v, ty) {
				matched = true
			}
		}
		if !matched {
			return []string{at(fmt.Sprintf("expected %s, received %s", joinOr(types), kindOf(v)))}
		}
	}
	if c, ok := schema["const"]; ok && !reflect.DeepEqual(c, v) {
		out = append(out, at(fmt.Sprintf("must be %s", jsonText(c))))
	}
	if e, ok := schema["enum"].([]any); ok {
		found := false
		for _, x := range e {
			if reflect.DeepEqual(x, v) {
				found = true
			}
		}
		if !found {
			out = append(out, at(fmt.Sprintf("must be one of %s", jsonText(e))))
		}
	}
	switch x := v.(type) {
	case float64:
		if n, ok := num(schema["minimum"]); ok && x < n {
			out = append(out, at(fmt.Sprintf("must be >= %v", n)))
		}
		if n, ok := num(schema["maximum"]); ok && x > n {
			out = append(out, at(fmt.Sprintf("must be <= %v", n)))
		}
		if n, ok := num(schema["exclusiveMinimum"]); ok && x <= n {
			out = append(out, at(fmt.Sprintf("must be > %v", n)))
		}
		if n, ok := num(schema["exclusiveMaximum"]); ok && x >= n {
			out = append(out, at(fmt.Sprintf("must be < %v", n)))
		}
	case string:
		l := float64(utf8.RuneCountInString(x))
		if n, ok := num(schema["minLength"]); ok && l < n {
			out = append(out, at(fmt.Sprintf("must have at least %v characters", n)))
		}
		if n, ok := num(schema["maxLength"]); ok && l > n {
			out = append(out, at(fmt.Sprintf("must have at most %v characters", n)))
		}
	case []any:
		if n, ok := num(schema["minItems"]); ok && float64(len(x)) < n {
			out = append(out, at(fmt.Sprintf("must have at least %v items", n)))
		}
		if n, ok := num(schema["maxItems"]); ok && float64(len(x)) > n {
			out = append(out, at(fmt.Sprintf("must have at most %v items", n)))
		}
		if items, ok := schema["items"].(map[string]any); ok {
			for i, el := range x {
				out = append(out, validateSchema(el, items, fmt.Sprintf("%s[%d]", path, i))...)
			}
		}
	case map[string]any:
		props, _ := schema["properties"].(map[string]any)
		if req, ok := schema["required"].([]any); ok {
			for _, r := range req {
				if name, ok := r.(string); ok {
					if _, has := x[name]; !has {
						out = append(out, join(path, name)+": is required")
					}
				}
			}
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if ps, ok := props[k].(map[string]any); ok {
				out = append(out, validateSchema(x[k], ps, join(path, k))...)
				continue
			}
			switch ap := schema["additionalProperties"].(type) {
			case bool:
				if !ap {
					out = append(out, join(path, k)+": is not allowed")
				}
			case map[string]any:
				out = append(out, validateSchema(x[k], ap, join(path, k))...)
			}
		}
	}
	return out
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func isType(v any, t string) bool {
	switch t {
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "number":
		_, ok := v.(float64)
		return ok
	case "integer":
		f, ok := v.(float64)
		return ok && f == math.Trunc(f) && !math.IsInf(f, 0)
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "null":
		return v == nil
	}
	return true
}

func kindOf(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64:
		if x == math.Trunc(x) {
			return "integer"
		}
		return "number"
	}
	return "unknown"
}

func joinOr(types []string) string {
	s := ""
	for i, t := range types {
		if i > 0 {
			s += " or "
		}
		s += t
	}
	return s
}

func num(v any) (float64, bool) {
	f, ok := v.(float64)
	return f, ok
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
