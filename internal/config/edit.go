package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Editing gateway.yaml from the admin page (ADR-0021).
//
// The file is edited as a YAML node tree, not decoded into File and written
// out again. Decoding would throw away comments, key order and the choice
// between `{a: 1}` and block style; the tree keeps all three. Only the one
// model or route being changed is touched, and inside it only the fields
// whose values changed.
//
// Writing the whole tree back out would still lose blank lines and the
// alignment of end-of-line comments. So the tree is written out only to
// get the new text of the one entry that changed, and that text is spliced
// into the original file in place of the old entry. See
// learn/05-config-and-snapshots.md.

// ErrNotFound is returned when the model or route to change does not exist.
var ErrNotFound = errors.New("not found")

// Fingerprint names one version of the file's bytes. The admin page sends
// it back with every change, so a change based on an old copy is refused
// instead of silently undoing an edit made since (optimistic concurrency).
func Fingerprint(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// SetModel adds the model, or changes the one with the same name.
func SetModel(src []byte, m ModelFile) ([]byte, error) {
	if m.Name == "" {
		return nil, errors.New("a model needs a name")
	}
	return edit(src, spot{"models", m.Name}, func(root *yaml.Node) error {
		seq := child(root, "models", yaml.SequenceNode)
		n, err := encode(m)
		if err != nil {
			return err
		}
		if i := findByName(seq, m.Name); i >= 0 {
			merge(seq.Content[i], n)
			return nil
		}
		if len(seq.Content) > 0 { // look like the entries already there
			n.Style = seq.Content[len(seq.Content)-1].Style
		}
		seq.Content = append(seq.Content, n)
		return nil
	})
}

// DeleteModel removes the model with this name.
func DeleteModel(src []byte, name string) ([]byte, error) {
	return edit(src, spot{"models", name}, func(root *yaml.Node) error {
		seq := lookup(root, "models")
		i := -1
		if seq != nil && seq.Kind == yaml.SequenceNode {
			i = findByName(seq, name)
		}
		if i < 0 {
			return fmt.Errorf("model %q: %w", name, ErrNotFound)
		}
		seq.Content = append(seq.Content[:i], seq.Content[i+1:]...)
		return nil
	})
}

// SetRoute adds the route, or changes the one with this name.
func SetRoute(src []byte, name string, r RouteFile) ([]byte, error) {
	if name == "" {
		return nil, errors.New("a route needs a name")
	}
	return edit(src, spot{"routes", name}, func(root *yaml.Node) error {
		routes := child(root, "routes", yaml.MappingNode)
		n, err := encode(r)
		if err != nil {
			return err
		}
		if v := lookup(routes, name); v != nil {
			merge(v, n)
			return nil
		}
		routes.Content = append(routes.Content, scalar(name), n)
		return nil
	})
}

// DeleteRoute removes the route with this name.
func DeleteRoute(src []byte, name string) ([]byte, error) {
	return edit(src, spot{"routes", name}, func(root *yaml.Node) error {
		routes := lookup(root, "routes")
		if routes == nil || routes.Kind != yaml.MappingNode {
			return fmt.Errorf("route %q: %w", name, ErrNotFound)
		}
		for i := 0; i+1 < len(routes.Content); i += 2 {
			if routes.Content[i].Value == name {
				routes.Content = append(routes.Content[:i], routes.Content[i+2:]...)
				return nil
			}
		}
		return fmt.Errorf("route %q: %w", name, ErrNotFound)
	})
}

// spot names the entry an edit changes: a model in the models list or a
// route in the routes mapping.
type spot struct{ list, name string }

// edit parses src into a tree, lets change modify the top-level mapping,
// writes the tree out, and splices the changed entry into src. An empty or
// missing file starts as an empty mapping.
func edit(src []byte, at spot, change func(root *yaml.Node) error) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, fmt.Errorf("parse gateway.yaml: %w", err)
	}
	if doc.Kind == 0 { // empty file
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("gateway.yaml: the top level must be a mapping")
	}
	if err := change(root); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	enc.Close()
	if out, ok := splice(src, buf.Bytes(), at); ok {
		return out, nil
	}
	return buf.Bytes(), nil // the whole file, rewritten: correct, but tidier only by luck
}

// splice copies the lines of one entry from the rewritten file (out) into
// the original (src): replacing the old entry, adding the new one after the
// last of its siblings, or removing it. It reports false when the layout is
// one it does not handle (a list written on one line, `models: [...]`), and
// the caller then uses the rewritten file as a whole.
func splice(src, out []byte, at spot) ([]byte, bool) {
	var d0, d1 yaml.Node
	if yaml.Unmarshal(src, &d0) != nil || yaml.Unmarshal(out, &d1) != nil || d0.Kind == 0 || d1.Kind == 0 {
		return nil, false
	}
	old, upd := splitLines(string(src)), splitLines(string(out))
	o := extent(d0.Content[0], old, at)
	n := extent(d1.Content[0], upd, at)
	if o.flow || n.flow {
		return nil, false
	}
	var lines []string
	switch {
	case o.found && n.found: // changed
		lines = join(old[:o.start], indent(upd[n.start:n.end], o.col-n.col), old[o.end:])
	case o.found: // deleted
		lines = join(old[:o.start], old[o.end:])
	case n.found && o.list && o.last >= 0: // added to a list that exists
		lines = join(old[:o.last], indent(upd[n.start:n.end], o.col-n.col), old[o.last:])
	case n.found && !o.list: // the list itself is new: append it, key and all
		lines = join(old, []string{""}, upd[n.listStart:n.end])
	default:
		return nil, false
	}
	return []byte(strings.Join(lines, "\n") + "\n"), true
}

// where says where an entry, and the list holding it, sit in a file's lines.
type where struct {
	list, found, flow bool
	listStart         int // line of the list's own key
	start, end        int // the entry's lines, [start, end)
	col               int // the column the entry starts at
	last              int // end of the list's last entry, where a new one goes; -1 if none
}

func extent(root *yaml.Node, lines []string, at spot) where {
	w := where{last: -1}
	ki := -1
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == at.list {
			ki = i
		}
	}
	if ki < 0 {
		return w
	}
	list := root.Content[ki+1]
	w.list, w.listStart = true, root.Content[ki].Line-1
	if list.Style&yaml.FlowStyle != 0 {
		w.flow = true
		return w
	}
	listEnd := len(lines)
	if ki+2 < len(root.Content) {
		listEnd = root.Content[ki+2].Line - 1
	}
	// The first node of each entry: the item of a list, the key of a mapping.
	var heads []*yaml.Node
	var names []string
	switch list.Kind {
	case yaml.SequenceNode:
		for _, it := range list.Content {
			name := ""
			if n := lookup(it, "name"); n != nil {
				name = n.Value
			}
			heads, names = append(heads, it), append(names, name)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(list.Content); i += 2 {
			heads, names = append(heads, list.Content[i]), append(names, list.Content[i].Value)
		}
	default:
		return w // null: "models:" with nothing under it
	}
	span := func(i int) (int, int) {
		start, end := heads[i].Line-1, listEnd
		if i+1 < len(heads) {
			end = heads[i+1].Line - 1
		}
		// Blank and comment lines at the end belong to what follows.
		for end > start+1 && isBlankOrComment(lines[end-1]) {
			end--
		}
		return start, end
	}
	for i, h := range heads {
		if heads[i].Line == heads[max(i-1, 0)].Line && i > 0 {
			w.flow = true // two entries on one line
			return w
		}
		if names[i] == at.name {
			w.found = true
			w.start, w.end = span(i)
			w.col = h.Column
		}
	}
	if len(heads) > 0 {
		_, w.last = span(len(heads) - 1)
		if !w.found {
			w.col = heads[len(heads)-1].Column
		}
	}
	if !w.found {
		w.end = listEnd
		for w.end > w.listStart+1 && isBlankOrComment(lines[w.end-1]) {
			w.end--
		}
	}
	return w
}

func isBlankOrComment(line string) bool {
	t := strings.TrimSpace(line)
	return t == "" || strings.HasPrefix(t, "#")
}

// indent shifts lines right (n > 0) or left (n < 0) by n spaces, so an
// entry fits the indentation of the file it is spliced into.
func indent(lines []string, n int) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		switch {
		case n > 0 && l != "":
			l = strings.Repeat(" ", n) + l
		case n < 0:
			l = l[min(-n, len(l)-len(strings.TrimLeft(l, " "))):]
		}
		out[i] = l
	}
	return out
}

func join(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// encode turns a value into a node. Small collections inside it (a price,
// a list of fallbacks) are written on one line, `{input_per_mtok: 3}`,
// which is how gateway.example.yaml writes them.
func encode(v any) (*yaml.Node, error) {
	var n yaml.Node
	if err := n.Encode(v); err != nil {
		return nil, err
	}
	for i := 1; i < len(n.Content); i += 2 {
		flowSmall(n.Content[i])
	}
	return &n, nil
}

// flowSmall sets flow style on a collection whose members are all scalars
// or flow collections, and reports whether it did.
func flowSmall(n *yaml.Node) bool {
	if n.Kind == yaml.ScalarNode {
		return true
	}
	for _, c := range n.Content {
		if !flowSmall(c) {
			return false
		}
	}
	n.Style = yaml.FlowStyle
	return true
}

// merge copies the values of src into dst, a mapping already in the file.
// Keys present in both keep dst's position, comments and style; only the
// value changes. Keys only in src are added at the end; keys missing from
// src are removed.
func merge(dst, src *yaml.Node) {
	if dst.Kind != src.Kind || dst.Kind != yaml.MappingNode {
		replace(dst, src)
		return
	}
	keep := dst.Content[:0:0]
	for i := 0; i+1 < len(dst.Content); i += 2 {
		k, v := dst.Content[i], dst.Content[i+1]
		if nv := lookup(src, k.Value); nv != nil {
			if v.Kind == yaml.ScalarNode && nv.Kind == yaml.ScalarNode {
				if v.Tag != nv.Tag { // e.g. a string becoming a number: drop old quoting
					v.Style = nv.Style
				}
				v.Value, v.Tag = nv.Value, nv.Tag
			} else {
				merge(v, nv)
			}
			keep = append(keep, k, v)
		}
	}
	for i := 0; i+1 < len(src.Content); i += 2 {
		if lookup(dst, src.Content[i].Value) == nil {
			keep = append(keep, src.Content[i], src.Content[i+1])
		}
	}
	dst.Content = keep
}

// replace puts src's content in dst, keeping dst's comments and, for a
// collection that stays a collection, dst's flow or block style.
func replace(dst, src *yaml.Node) {
	style := dst.Style
	head, line, foot := dst.HeadComment, dst.LineComment, dst.FootComment
	kind := dst.Kind
	*dst = *src
	if kind == src.Kind && kind != yaml.ScalarNode {
		dst.Style = style
	}
	dst.HeadComment, dst.LineComment, dst.FootComment = head, line, foot
}

func lookup(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// child returns the value under key, adding an empty one of kind if the
// key is missing or null.
func child(m *yaml.Node, key string, kind yaml.Kind) *yaml.Node {
	tag := map[yaml.Kind]string{yaml.MappingNode: "!!map", yaml.SequenceNode: "!!seq"}[kind]
	if v := lookup(m, key); v != nil {
		if v.Kind != kind { // "models:" with nothing after it is a null scalar
			v.Kind, v.Tag, v.Value, v.Style = kind, tag, "", 0
		}
		return v
	}
	v := &yaml.Node{Kind: kind, Tag: tag}
	m.Content = append(m.Content, scalar(key), v)
	return v
}

func findByName(seq *yaml.Node, name string) int {
	for i, item := range seq.Content {
		if n := lookup(item, "name"); n != nil && n.Value == name {
			return i
		}
	}
	return -1
}

func scalar(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }

// DiffLine is one line of LineDiff's output. Op is ' ' (unchanged), '-'
// (only in the old text), '+' (only in the new text) or '~' (unchanged
// lines left out).
type DiffLine struct {
	Op   string `json:"op"`
	Text string `json:"text"`
}

// LineDiff compares two texts line by line and returns the changes with
// two lines of context around each, for the admin page to show before a
// save. It finds the longest common subsequence of lines, which is O(n*m);
// config files are small, and larger ones get no diff.
func LineDiff(a, b string) []DiffLine {
	x, y := splitLines(a), splitLines(b)
	if len(x)*len(y) > 4_000_000 {
		return []DiffLine{{"~", "file too large to compare"}}
	}
	// l[i][j] = length of the longest common subsequence of x[i:] and y[j:].
	l := make([][]int, len(x)+1)
	for i := range l {
		l[i] = make([]int, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				l[i][j] = l[i+1][j+1] + 1
			} else {
				l[i][j] = max(l[i+1][j], l[i][j+1])
			}
		}
	}
	var all []DiffLine
	i, j := 0, 0
	for i < len(x) || j < len(y) {
		switch {
		case i < len(x) && j < len(y) && x[i] == y[j]:
			all = append(all, DiffLine{" ", x[i]})
			i, j = i+1, j+1
		case j < len(y) && (i == len(x) || l[i][j+1] > l[i+1][j]):
			all = append(all, DiffLine{"+", y[j]})
			j++
		default:
			all = append(all, DiffLine{"-", x[i]})
			i++
		}
	}
	// Keep changed lines and two lines either side of them.
	const ctx = 2
	show := make([]bool, len(all))
	for k, d := range all {
		if d.Op != " " {
			for c := max(0, k-ctx); c <= min(len(all)-1, k+ctx); c++ {
				show[c] = true
			}
		}
	}
	var out []DiffLine
	for k, d := range all {
		if show[k] {
			out = append(out, d)
		} else if len(out) == 0 || out[len(out)-1].Op != "~" {
			out = append(out, DiffLine{"~", ""})
		}
	}
	return out
}

func splitLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
