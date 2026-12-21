// Package sqlitedb opens a SQLite database and applies numbered migrations.
//
// It uses modernc.org/sqlite, a pure-Go driver, so CGO_ENABLED=0 builds
// work and the binary needs no C library. Pragmas ride on the DSN rather
// than a one-off Exec: the driver applies DSN parameters to every pooled
// connection, and foreign_keys in particular is per connection in SQLite.
package sqlitedb

import (
	"database/sql"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// Pragmas are appended to every DSN that Open builds.
//
//   - foreign_keys: enforce REFERENCES and ON DELETE CASCADE.
//   - busy_timeout: a second writer (a CLI against the same file) waits up
//     to five seconds instead of failing with SQLITE_BUSY.
//   - journal_mode(wal): readers do not block the writer.
//   - synchronous(normal): safe with WAL, and much faster than FULL.
const Pragmas = "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(wal)&_pragma=synchronous(normal)"

// DSN returns path with Pragmas appended, keeping any query parameters the
// caller already put on it.
func DSN(path string) string {
	switch {
	case !strings.Contains(path, "?"):
		return path + "?" + Pragmas
	case strings.HasSuffix(path, "?"), strings.HasSuffix(path, "&"):
		return path + Pragmas
	default:
		return path + "&" + Pragmas
	}
}

// Open opens the SQLite database at path (created if missing). It does not
// run migrations: call Migrate.
func Open(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", DSN(path))
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return db, nil
}

// Migrations says where the migration files are.
type Migrations struct {
	// FS holds the files, usually an embed.FS.
	FS fs.FS
	// Dir is the directory inside FS that holds NNN-name.sql files.
	Dir string
	// AppliedUnrecorded detects a migration that ran on an existing database
	// before it was recorded in the migrations table. When the probe for a
	// pending migration's number returns true, the migration is recorded
	// without running it. Most projects never need this.
	AppliedUnrecorded map[int]func(*sql.DB) bool
	// Table records which files ran; default "migrations". groot's own
	// schema (groot/core/schema) uses its own table, so its numbers never collide
	// with the app's.
	Table string
}

var fileName = regexp.MustCompile(`^(\d{3})-.+\.sql$`)

// The migrations table. Projects that created it in their own first
// migration (CREATE TABLE IF NOT EXISTS) keep their definition.
const createTable = `CREATE TABLE IF NOT EXISTS %s (
    migration_number INTEGER PRIMARY KEY,
    migration_name TEXT NOT NULL,
    executed_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
)`

// Migrate runs every NNN-name.sql file in m.Dir that is not yet recorded
// in the migrations table, in numeric order. Each file runs in its own
// transaction together with the row that records it, so a failed file
// leaves no partial schema and is retried on the next start. It returns
// the names of the files it ran.
func Migrate(db *sql.DB, m Migrations) ([]string, error) {
	files, err := migrationFiles(m)
	if err != nil {
		return nil, err
	}
	table := m.Table
	if table == "" {
		table = "migrations"
	}
	if !tableName.MatchString(table) {
		return nil, fmt.Errorf("migrations: bad table name %q", table)
	}
	recordSQL := fmt.Sprintf(recordFmt, table)
	if _, err := db.Exec(fmt.Sprintf(createTable, table)); err != nil {
		return nil, fmt.Errorf("create migrations table: %w", err)
	}
	done := map[int]bool{}
	rows, err := db.Query(`SELECT migration_number FROM ` + table)
	if err != nil {
		return nil, fmt.Errorf("read migrations table: %w", err)
	}
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		done[n] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var ran []string
	for _, f := range files {
		if done[f.number] {
			continue
		}
		if probe := m.AppliedUnrecorded[f.number]; probe != nil && probe(db) {
			if _, err := db.Exec(recordSQL, f.number, f.name); err != nil {
				return ran, fmt.Errorf("record %s: %w", f.name, err)
			}
			slog.Info("db: recorded migration applied earlier", "file", f.name)
			continue
		}
		body, err := fs.ReadFile(m.FS, path.Join(m.Dir, f.name))
		if err != nil {
			return ran, err
		}
		if err := run(db, f, string(body), recordSQL); err != nil {
			return ran, err
		}
		slog.Info("db: applied migration", "file", f.name)
		ran = append(ran, f.name)
	}
	return ran, nil
}

const recordFmt = `INSERT OR IGNORE INTO %s (migration_number, migration_name) VALUES (?, ?)`

var tableName = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

type migrationFile struct {
	number int
	name   string
}

func migrationFiles(m Migrations) ([]migrationFile, error) {
	if m.FS == nil {
		return nil, fmt.Errorf("migrations: FS is nil")
	}
	dir := m.Dir
	if dir == "" {
		dir = "."
	}
	entries, err := fs.ReadDir(m.FS, dir)
	if err != nil {
		return nil, fmt.Errorf("read migrations dir: %w", err)
	}
	seen := map[int]string{}
	var files []migrationFile
	for _, e := range entries {
		match := fileName.FindStringSubmatch(e.Name())
		if e.IsDir() || match == nil {
			continue
		}
		n, _ := strconv.Atoi(match[1])
		if other, dup := seen[n]; dup {
			return nil, fmt.Errorf("migrations %s and %s share number %03d: renumber one", other, e.Name(), n)
		}
		seen[n] = e.Name()
		files = append(files, migrationFile{number: n, name: e.Name()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].number < files[j].number })
	return files, nil
}

func run(db *sql.DB, f migrationFile, body, recordSQL string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit
	if _, err := tx.Exec(body); err != nil {
		return fmt.Errorf("migration %s: %w", f.name, err)
	}
	if _, err := tx.Exec(recordSQL, f.number, f.name); err != nil {
		return fmt.Errorf("record %s: %w", f.name, err)
	}
	return tx.Commit()
}
