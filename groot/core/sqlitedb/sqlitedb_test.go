package sqlitedb

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

func TestDSNKeepsCallerParameters(t *testing.T) {
	cases := map[string]string{
		"a.db":            "a.db?" + Pragmas,
		"a.db?mode=ro":    "a.db?mode=ro&" + Pragmas,
		"a.db?":           "a.db?" + Pragmas,
		"a.db?mode=ro&":   "a.db?mode=ro&" + Pragmas,
		"file:x?cache=sh": "file:x?cache=sh&" + Pragmas,
	}
	for in, want := range cases {
		if got := DSN(in); got != want {
			t.Errorf("DSN(%q) = %q, want %q", in, got, want)
		}
	}
}

func open(t *testing.T) *sql.DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestOpenTurnsOnForeignKeysAndWAL(t *testing.T) {
	db := open(t)
	var fk int
	var mode string
	if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if fk != 1 || mode != "wal" {
		t.Fatalf("foreign_keys=%d journal_mode=%s, want 1 and wal", fk, mode)
	}
}

func TestMigrateRunsPendingFilesInOrderOnce(t *testing.T) {
	db := open(t)
	files := fstest.MapFS{
		"migrations/002-add-done.sql": {Data: []byte(`ALTER TABLE todos ADD COLUMN done INTEGER NOT NULL DEFAULT 0;`)},
		"migrations/001-todos.sql":    {Data: []byte(`CREATE TABLE todos (id INTEGER PRIMARY KEY, title TEXT NOT NULL);`)},
		"migrations/README.md":        {Data: []byte(`not a migration`)},
	}
	m := Migrations{FS: files, Dir: "migrations"}

	ran, err := Migrate(db, m)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"001-todos.sql", "002-add-done.sql"}; !reflect.DeepEqual(ran, want) {
		t.Fatalf("first run applied %v, want %v", ran, want)
	}
	if _, err := db.Exec(`INSERT INTO todos (title, done) VALUES ('x', 1)`); err != nil {
		t.Fatalf("schema not applied: %v", err)
	}

	ran, err = Migrate(db, m)
	if err != nil || len(ran) != 0 {
		t.Fatalf("second run applied %v (err %v), want nothing", ran, err)
	}

	files["migrations/003-index.sql"] = &fstest.MapFile{Data: []byte(`CREATE INDEX todos_done ON todos(done);`)}
	ran, err = Migrate(db, m)
	if err != nil || !reflect.DeepEqual(ran, []string{"003-index.sql"}) {
		t.Fatalf("third run applied %v (err %v), want [003-index.sql]", ran, err)
	}
}

func TestMigrateRollsBackAFailedFile(t *testing.T) {
	db := open(t)
	files := fstest.MapFS{
		"m/001-bad.sql": {Data: []byte(`CREATE TABLE a (id INTEGER); CREATE TABLE oops (;`)},
	}
	_, err := Migrate(db, Migrations{FS: files, Dir: "m"})
	if err == nil || !strings.Contains(err.Error(), "001-bad.sql") {
		t.Fatalf("err = %v, want one naming 001-bad.sql", err)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'a'`).Scan(&n)
	if n != 0 {
		t.Fatal("table a exists: the failed migration was not rolled back")
	}
	db.QueryRow(`SELECT COUNT(*) FROM migrations`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d migrations recorded, want 0", n)
	}
}

func TestMigrateRefusesDuplicateNumbers(t *testing.T) {
	db := open(t)
	files := fstest.MapFS{
		"m/001-a.sql": {Data: []byte(`SELECT 1;`)},
		"m/001-b.sql": {Data: []byte(`SELECT 1;`)},
	}
	_, err := Migrate(db, Migrations{FS: files, Dir: "m"})
	if err == nil || !strings.Contains(err.Error(), "share number 001") {
		t.Fatalf("err = %v, want a duplicate-number error", err)
	}
}

func TestMigrateRecordsAppliedUnrecordedWithoutRunning(t *testing.T) {
	db := open(t)
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER, extra TEXT)`); err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{
		"m/001-extra.sql": {Data: []byte(`ALTER TABLE t ADD COLUMN extra TEXT;`)}, // would fail: column exists
	}
	_, err := Migrate(db, Migrations{FS: files, Dir: "m", AppliedUnrecorded: map[int]func(*sql.DB) bool{
		1: func(*sql.DB) bool { return true },
	}})
	if err != nil {
		t.Fatal(err)
	}
	var name string
	if err := db.QueryRow(`SELECT migration_name FROM migrations WHERE migration_number = 1`).Scan(&name); err != nil || name != "001-extra.sql" {
		t.Fatalf("recorded %q (err %v), want 001-extra.sql", name, err)
	}
}

func TestMigrateKeepsSeparateTablesApart(t *testing.T) {
	db := open(t)
	kit := fstest.MapFS{"m/001-kit.sql": {Data: []byte(`CREATE TABLE kit_t (id INTEGER);`)}}
	app := fstest.MapFS{"m/001-app.sql": {Data: []byte(`CREATE TABLE app_t (id INTEGER);`)}}
	if ran, err := Migrate(db, Migrations{FS: kit, Dir: "m", Table: "groot_migrations"}); err != nil || len(ran) != 1 {
		t.Fatalf("kit: %v %v", ran, err)
	}
	if ran, err := Migrate(db, Migrations{FS: app, Dir: "m"}); err != nil || !reflect.DeepEqual(ran, []string{"001-app.sql"}) {
		t.Fatalf("app 001 must run although kit 001 ran: %v %v", ran, err)
	}
	if _, err := Migrate(db, Migrations{FS: app, Dir: "m", Table: "bad name"}); err == nil {
		t.Fatal("a bad table name was accepted")
	}
}
