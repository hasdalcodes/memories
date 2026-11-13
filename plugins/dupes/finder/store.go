package finder

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

var migrations = []string{
	`CREATE TABLE hashes (
		media_id INTEGER PRIMARY KEY,
		owner_id INTEGER NOT NULL,
		size     INTEGER NOT NULL,
		mtime    INTEGER NOT NULL,
		hash     INTEGER,          -- NULL when hashing failed
		error    TEXT
	);
	CREATE INDEX hashes_owner ON hashes(owner_id);
	CREATE TABLE dismissed (
		owner_id   INTEGER NOT NULL,
		a          INTEGER NOT NULL,
		b          INTEGER NOT NULL,
		created_at INTEGER NOT NULL,
		PRIMARY KEY (owner_id, a, b)
	);
	CREATE TABLE runs (
		owner_id    INTEGER PRIMARY KEY,
		finished_at INTEGER NOT NULL,
		hashed      INTEGER NOT NULL,
		failed      INTEGER NOT NULL
	);`,
}

func migrate(ctx context.Context, db *sql.DB) error {
	var v int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	for i := v; i < len(migrations); i++ {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("dupes migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

type hashRow struct {
	size, mtime int64
	hash        *uint64
}

func loadHashes(ctx context.Context, db *sql.DB, owner int64) (map[int64]hashRow, error) {
	rows, err := db.QueryContext(ctx, `SELECT media_id, size, mtime, hash FROM hashes WHERE owner_id = ?`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]hashRow{}
	for rows.Next() {
		var id int64
		var r hashRow
		var h sql.NullInt64
		if err := rows.Scan(&id, &r.size, &r.mtime, &h); err != nil {
			return nil, err
		}
		if h.Valid {
			u := uint64(h.Int64)
			r.hash = &u
		}
		out[id] = r
	}
	return out, rows.Err()
}

func saveHash(ctx context.Context, db *sql.DB, owner, id, size, mtime int64, hash *uint64, why string) error {
	var h any
	if hash != nil {
		h = int64(*hash) // SQLite integers are signed; the bits are kept
	}
	var e any
	if why != "" {
		e = why
	}
	_, err := db.ExecContext(ctx, `INSERT OR REPLACE INTO hashes(media_id, owner_id, size, mtime, hash, error) VALUES (?,?,?,?,?,?)`,
		id, owner, size, mtime, h, e)
	return err
}

func loadDismissed(ctx context.Context, db *sql.DB, owner int64) (map[pair]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT a, b FROM dismissed WHERE owner_id = ?`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[pair]bool{}
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.a, &p.b); err != nil {
			return nil, err
		}
		out[p] = true
	}
	return out, rows.Err()
}

func dismiss(ctx context.Context, db *sql.DB, owner int64, pairs []pair) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	for _, p := range pairs {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO dismissed(owner_id, a, b, created_at) VALUES (?,?,?,?)`, owner, p.a, p.b, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func undismiss(ctx context.Context, db *sql.DB, owner int64, pairs []pair) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range pairs {
		if _, err := tx.ExecContext(ctx, `DELETE FROM dismissed WHERE owner_id=? AND a=? AND b=?`, owner, p.a, p.b); err != nil {
			return err
		}
	}
	return tx.Commit()
}
