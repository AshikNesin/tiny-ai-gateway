package schema

import (
	"path/filepath"
	"testing"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/sqlitedb"
)

func TestMigrateCreatesTheCoreTablesOnce(t *testing.T) {
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ran, err := Migrate(db)
	if err != nil || len(ran) == 0 || ran[0] != "001-core.sql" {
		t.Fatalf("first run: %v %v", ran, err)
	}
	if ran, err = Migrate(db); err != nil || len(ran) != 0 {
		t.Fatalf("second run: %v %v", ran, err)
	}
	for _, table := range []string{"users", "kv", Table} {
		var n int
		db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n)
		if n != 1 {
			t.Errorf("table %s missing", table)
		}
	}
}
