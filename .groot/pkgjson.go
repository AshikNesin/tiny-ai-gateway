package main

// web/package.json is the project's own file, but the vendored groot UI
// (web/vendor/groot) needs groot-go's npm dependencies. Sync merges the
// "dependencies" and "devDependencies" sections key by key, three ways:
//
//	unchanged upstream since last sync   keep the project's entry
//	unchanged here since last sync       take groot-go's (added, bumped or removed)
//	changed on both sides                keep the project's, and say so
//
// Every other key, and the order of keys, stays as the project has it.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
)

var pkgSections = []string{"dependencies", "devDependencies"}

// PkgChange is one dependency change in web/package.json.
type PkgChange struct {
	Section string `json:"section"`
	Name    string `json:"name"`
	From    string `json:"from"` // "" when added
	To      string `json:"to"`   // "" when removed
	Kept    bool   `json:"kept"` // changed on both sides: the project's entry kept
}

func (c PkgChange) String() string {
	switch {
	case c.Kept:
		return fmt.Sprintf("%s %s: kept yours (%s); groot-go has %s", c.Section, c.Name, c.From, orNone(c.To))
	case c.From == "":
		return fmt.Sprintf("%s %s: added %s", c.Section, c.Name, c.To)
	case c.To == "":
		return fmt.Sprintf("%s %s: removed (was %s)", c.Section, c.Name, c.From)
	}
	return fmt.Sprintf("%s %s: %s → %s", c.Section, c.Name, c.From, c.To)
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// orderedObject is a JSON object that remembers its key order.
type orderedObject struct {
	keys   []string
	values map[string]json.RawMessage
}

func (o *orderedObject) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("want a JSON object")
	}
	o.values = map[string]json.RawMessage{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key := tok.(string)
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return err
		}
		if _, dup := o.values[key]; !dup {
			o.keys = append(o.keys, key)
		}
		o.values[key] = raw
	}
	return nil
}

// marshal writes the object indented by two spaces, as npm and pnpm do.
func (o *orderedObject) marshal() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("{\n")
	for i, k := range o.keys {
		kj, _ := json.Marshal(k)
		var v bytes.Buffer
		if err := json.Indent(&v, o.values[k], "  ", "  "); err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "  %s: %s", kj, v.Bytes())
		if i < len(o.keys)-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString("}\n")
	return b.Bytes(), nil
}

func deps(o *orderedObject, section string) (map[string]string, error) {
	out := map[string]string{}
	raw, ok := o.values[section]
	if !ok {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%s is not an object of strings: %w", section, err)
	}
	return out, nil
}

func parsePackageJSON(b []byte) (*orderedObject, error) {
	o := &orderedObject{}
	if err := json.Unmarshal(b, o); err != nil {
		return nil, fmt.Errorf("%s: %w", packageJSONPath, err)
	}
	return o, nil
}

// mergePackageJSON merges theirs' dependency sections into ours against
// base (nil base: only add what ours lacks, the adopt case). It returns
// the new content (nil when nothing changes) and what changed.
func mergePackageJSON(base, theirs, ours []byte) ([]byte, []PkgChange, error) {
	o, err := parsePackageJSON(ours)
	if err != nil {
		return nil, nil, err
	}
	t, err := parsePackageJSON(theirs)
	if err != nil {
		return nil, nil, err
	}
	var b *orderedObject
	if base != nil {
		if b, err = parsePackageJSON(base); err != nil {
			return nil, nil, err
		}
	}

	var changes []PkgChange
	changed := false
	for _, section := range pkgSections {
		od, err := deps(o, section)
		if err != nil {
			return nil, nil, err
		}
		td, err := deps(t, section)
		if err != nil {
			return nil, nil, err
		}
		bd := map[string]string{}
		if b != nil {
			if bd, err = deps(b, section); err != nil {
				return nil, nil, err
			}
		}
		names := map[string]bool{}
		for n := range td {
			names[n] = true
		}
		for n := range bd {
			names[n] = true
		}
		sorted := make([]string, 0, len(names))
		for n := range names {
			sorted = append(sorted, n)
		}
		sort.Strings(sorted)

		sectionChanged := false
		for _, n := range sorted {
			ov, hasO := od[n]
			tv, hasT := td[n]
			bv, hasB := bd[n]
			if b == nil { // adopt: add what is missing, change nothing else
				if hasT && !hasO {
					od[n] = tv
					sectionChanged = true
					changes = append(changes, PkgChange{Section: section, Name: n, To: tv})
				}
				continue
			}
			switch {
			case hasO == hasT && ov == tv: // same already
			case hasT == hasB && tv == bv: // groot-go did not change it
			case hasO == hasB && ov == bv: // the project did not change it: take groot-go's
				if hasT {
					od[n] = tv
				} else {
					delete(od, n)
				}
				sectionChanged = true
				changes = append(changes, PkgChange{Section: section, Name: n, From: ov, To: tv})
			default:
				changes = append(changes, PkgChange{Section: section, Name: n, From: ov, To: tv, Kept: true})
			}
		}
		if sectionChanged {
			changed = true
			raw, err := sortedObject(od)
			if err != nil {
				return nil, nil, err
			}
			if _, ok := o.values[section]; !ok {
				o.keys = append(o.keys, section)
			}
			o.values[section] = raw
		}
	}
	if !changed {
		return nil, changes, nil
	}
	out, err := o.marshal()
	return out, changes, err
}

// sortedObject marshals m with its keys in alphabetical order (pnpm's).
func sortedObject(m map[string]string) (json.RawMessage, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kj, _ := json.Marshal(k)
		vj, _ := json.Marshal(m[k])
		b.Write(kj)
		b.WriteByte(':')
		b.Write(vj)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}
