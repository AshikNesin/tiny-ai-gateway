// Package groot holds groot-go's shared packages, laid out like groot's
// npm workspace: groot/core is @groot/core (auth, sessions, passkeys, MCP,
// storage, settings, kv, logging, …), groot/jobs is @groot/jobs and
// groot/ai is @groot/ai. Everything under groot/ is synced from groot-go by
// `go run ./.groot sync` (docs/groot/sync.md): change it in a project only
// to fix a bug or add something every project wants, then send it back with
// `go run ./.groot upstream`.
//
// Rules for code in groot/:
//   - Standard library plus the dependencies already in groot-go's go.mod.
//   - Never import a package outside groot/: it is the boilerplate, the
//     project's own code is not.
//   - Import other groot packages by the full module path. Sync rewrites
//     github.com/ashiknesin/groot-go to the project's module path.
package groot
