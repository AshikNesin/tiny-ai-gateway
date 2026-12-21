package main

// Module path rewriting. groot/ code imports other groot packages by the full
// module path ("github.com/ashiknesin/groot-go/groot/core/api"). In a project
// whose module is example.com/myapp that import must read
// "example.com/myapp/groot/core/api". Sync rewrites every synced .go file on the
// way in, upstream rewrites it back on the way out, and three-way merges
// compare files in the project's form, so the rewrite never shows up as a
// change.

import (
	"bytes"
	"strings"
)

// rewriteModule replaces module path from with to in a .go file's quoted
// import paths ("from" and "from/..."). Other files are returned as they
// are, and so is the sync tool's own source (.groot/): it imports no groot
// package, and it names groot-go's module itself, which must stay
// groot-go's in every project.
func rewriteModule(path string, content []byte, from, to string) []byte {
	if from == to || !strings.HasSuffix(path, ".go") || strings.HasPrefix(path, ".groot/") {
		return content
	}
	content = bytes.ReplaceAll(content, []byte(`"`+from+`/`), []byte(`"`+to+`/`))
	return bytes.ReplaceAll(content, []byte(`"`+from+`"`), []byte(`"`+to+`"`))
}

// rewriteTree applies rewriteModule to every file of t, in a new Tree.
func rewriteTree(t Tree, from, to string) Tree {
	out := make(Tree, len(t))
	for p, b := range t {
		out[p] = rewriteModule(p, b, from, to)
	}
	return out
}
