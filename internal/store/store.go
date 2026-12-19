// Package store opens the SQLite file, runs migrations and holds every query.
//
// It follows release-hub's db package: modernc.org/sqlite (pure Go, so
// CGO_ENABLED=0 builds work), pragmas on the DSN so every pooled connection
// gets them, and numbered migrations embedded in the binary. Queries are
// written by hand rather than generated with sqlc (ADR-0016).
//
// Nothing on the request path calls this package: keys are served from the
// in-memory snapshot and writes go through one background goroutine
// (ADR-0011). See learn/09-usage-and-cost.md.
package store

import (
	"database/sql"
	"embed"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// DB wraps the connection pool.
type DB struct{ *sql.DB }

// Open opens path and applies pending migrations.
//
// WAL mode lets the admin API read while the writer goroutine writes.
// busy_timeout makes a second writer (the keys CLI) wait instead of failing.
func Open(path string) (*DB, error) {
	dsn := path
	if strings.Contains(dsn, "?") {
		dsn += "&"
	} else {
		dsn += "?"
	}
	dsn += "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(wal)&_pragma=synchronous(normal)"
	sqldb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	d := &DB{sqldb}
	if err := d.migrate(); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return d, nil
}

var migrationName = regexp.MustCompile(`^(\d{3})-.*\.sql$`)

// migrate runs every migrations/NNN-*.sql not yet recorded, in order, each
// in its own transaction.
func (d *DB) migrate() error {
	if _, err := d.Exec(`CREATE TABLE IF NOT EXISTS migrations (
		migration_number INTEGER PRIMARY KEY, migration_name TEXT NOT NULL,
		executed_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')))`); err != nil {
		return err
	}
	done := map[int]bool{}
	rows, err := d.Query(`SELECT migration_number FROM migrations`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		done[n] = true
	}
	rows.Close()

	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if migrationName.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		n, _ := strconv.Atoi(migrationName.FindStringSubmatch(name)[1])
		if done[n] {
			continue
		}
		body, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		tx, err := d.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("%s: %w", name, err)
		}
		if _, err := tx.Exec(`INSERT INTO migrations (migration_number, migration_name) VALUES (?, ?)`, n, name); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}
