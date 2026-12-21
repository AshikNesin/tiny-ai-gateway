// Package schema holds groot's own tables (users, kv, passkeys, jobs,
// MCP, storage...) as numbered migrations, recorded in their own
// groot_migrations table so they never collide with an app's migrations.
//
// Never edit a migration that has shipped: add the next number. Numbers
// are reserved per feature in migrations/README.md.
package schema

import (
	"database/sql"
	"embed"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/sqlitedb"
)

//go:embed migrations/*.sql
var files embed.FS

// Table records which groot migrations ran.
const Table = "groot_migrations"

// Migrate applies groot's pending migrations.
func Migrate(db *sql.DB) ([]string, error) {
	return sqlitedb.Migrate(db, sqlitedb.Migrations{FS: files, Dir: "migrations", Table: Table})
}
