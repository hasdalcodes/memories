package db

import (
	"path/filepath"
	"testing"
)

func TestMigrateIdempotentAndFKs(t *testing.T) {
	p := filepath.Join(t.TempDir(), "m.db")
	d, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	d, err = Open(p) // re-open must not re-run migrations
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	var n int
	d.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&n)
	if n != 9 {
		t.Fatalf("migrations recorded = %d", n)
	}
	if _, err := d.Exec(`INSERT INTO library_roots(owner_id, path, name) VALUES (999, '/x', 'x')`); err == nil {
		t.Fatal("foreign keys not enforced")
	}
}
