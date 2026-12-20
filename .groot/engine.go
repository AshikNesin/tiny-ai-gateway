package main

// The reconcile engine: given three versions of every synced file, decide
// what happens to each one.
//
//	base    groot-go at the commit the project last synced (last_sync.commit)
//	theirs  groot-go now
//	ours    the project's working tree
//
// All three are in the project's module path form (rewrite.go). The
// engine is pure apart from git merge-file: it reads and writes nothing,
// so check, sync and upstream share it.

import (
	"bytes"
	"sort"
)

// Kind is what happens to one file.
type Kind string

const (
	KindAdd               Kind = "add"                 // new upstream
	KindUpdate            Kind = "update"              // unchanged here, changed upstream
	KindMerged            Kind = "merged"              // changed on both sides, clean three-way merge
	KindConflict          Kind = "conflict"            // changed on both sides, overlapping
	KindBinaryConflict    Kind = "binary-conflict"     // a binary file changed on both sides
	KindDelete            Kind = "delete"              // removed upstream, unchanged here
	KindDeleteReview      Kind = "delete-review"       // removed upstream, changed here: kept
	KindKeptLocalDeletion Kind = "kept-local-deletion" // deleted here, still upstream: left deleted
	KindLocalChange       Kind = "local-change"        // changed only here: an upstream candidate
)

// Applies reports whether sync writes or deletes the file.
func (k Kind) Applies() bool {
	switch k {
	case KindAdd, KindUpdate, KindMerged, KindDelete:
		return true
	}
	return false
}

// Item is the decision for one path.
type Item struct {
	Path string `json:"path"`
	Kind Kind   `json:"kind"`
	// Content is what sync writes (Add, Update, Merged) or the file with
	// conflict markers (Conflict). Nil for the others.
	Content []byte `json:"-"`
}

// Plan is every decision of one reconcile.
type Plan struct {
	Items []Item
}

// Count returns how many items have kind k.
func (p Plan) Count(k Kind) int {
	n := 0
	for _, it := range p.Items {
		if it.Kind == k {
			n++
		}
	}
	return n
}

// Of returns the paths of items of kind k.
func (p Plan) Of(k Kind) []string {
	var out []string
	for _, it := range p.Items {
		if it.Kind == k {
			out = append(out, it.Path)
		}
	}
	return out
}

// Labels for conflict markers.
var syncLabels = [3]string{"yours", "last sync", "groot-go"}

// Reconcile decides every path present in any of the three trees. A path
// in ours, base or theirs is considered only if synced says so. baseFor
// may give a path its own base (a conflict carried over from an earlier
// sync); it returns ok=false to use base.
func Reconcile(base, theirs, ours Tree, synced func(string) bool, baseFor func(string) ([]byte, bool, bool)) (Plan, error) {
	paths := map[string]bool{}
	for _, t := range []Tree{base, theirs, ours} {
		for p := range t {
			if synced(p) {
				paths[p] = true
			}
		}
	}
	sorted := make([]string, 0, len(paths))
	for p := range paths {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)

	var plan Plan
	for _, p := range sorted {
		b, hasB := base[p]
		if baseFor != nil {
			if ob, has, ok := baseFor(p); ok {
				b, hasB = ob, has
			}
		}
		t, hasT := theirs[p]
		o, hasO := ours[p]
		it, err := decide(p, b, hasB, t, hasT, o, hasO)
		if err != nil {
			return Plan{}, err
		}
		if it.Kind != "" {
			plan.Items = append(plan.Items, it)
		}
	}
	return plan, nil
}

func same(a []byte, hasA bool, b []byte, hasB bool) bool {
	return hasA == hasB && bytes.Equal(a, b)
}

func decide(p string, b []byte, hasB bool, t []byte, hasT bool, o []byte, hasO bool) (Item, error) {
	it := Item{Path: p}
	if same(o, hasO, t, hasT) {
		return it, nil // already in sync (or deleted on both sides)
	}
	switch {
	case !hasB:
		switch {
		case hasT && !hasO:
			it.Kind, it.Content = KindAdd, t
		case !hasT && hasO:
			it.Kind = KindLocalChange // a file added here
		default: // added on both sides, differently
			if isBinary(o) || isBinary(t) {
				it.Kind = KindBinaryConflict
				return it, nil
			}
			out, clean, err := mergeFile(o, nil, t, syncLabels)
			if err != nil {
				return it, err
			}
			it.Kind, it.Content = KindMerged, out
			if !clean {
				it.Kind = KindConflict
			}
		}
	case !hasT: // removed upstream
		if same(o, hasO, b, hasB) {
			it.Kind = KindDelete
		} else if hasO {
			it.Kind = KindDeleteReview
		}
	case !hasO: // removed here
		it.Kind = KindKeptLocalDeletion
	case bytes.Equal(o, b):
		it.Kind, it.Content = KindUpdate, t
	case bytes.Equal(t, b):
		it.Kind = KindLocalChange
	case isBinary(o) || isBinary(t) || isBinary(b):
		it.Kind = KindBinaryConflict
	default:
		out, clean, err := mergeFile(o, b, t, syncLabels)
		if err != nil {
			return it, err
		}
		it.Kind, it.Content = KindMerged, out
		switch {
		case !clean:
			it.Kind = KindConflict
		case bytes.Equal(out, o): // groot-go's change is already here
			it.Kind, it.Content = KindLocalChange, nil
		}
	}
	return it, nil
}
