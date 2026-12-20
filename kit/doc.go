// Package kit holds the groot-go boilerplate packages that every project
// built from groot-go shares. Everything under kit/ is synced from the
// boilerplate by `go run ./.groot sync` (docs/groot/sync.md): change it in a
// project only to fix a bug or add something every project wants, then send
// it back with `go run ./.groot upstream`.
//
// Rules for code in kit/:
//   - Standard library plus the dependencies already in groot-go's go.mod.
//   - Never import a package outside kit/: kit/ is the boilerplate, the
//     project's own code is not.
//   - Import other kit packages by the full module path. Sync rewrites
//     github.com/ashiknesin/groot-go to the project's module path.
package kit
