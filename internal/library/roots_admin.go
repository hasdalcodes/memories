package library

import (
	"context"
	"database/sql"
	"errors"
)

// ListAll returns every root with its owner (admin view).
func (r *Roots) ListAll(ctx context.Context) ([]Root, error) {
	rows, err := r.DB.QueryContext(ctx, `SELECT r.id, r.owner_id, u.email, r.path, r.name, r.last_scan_at,
		(SELECT count(*) FROM media m WHERE m.root_id = r.id AND m.missing = 0)
		FROM library_roots r JOIN users u ON u.id = r.owner_id ORDER BY u.email, r.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Root{}
	for rows.Next() {
		var x Root
		if err := rows.Scan(&x.ID, &x.OwnerID, &x.OwnerEmail, &x.Path, &x.Name, &x.LastScanAt, &x.Items); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// GetAny returns a root regardless of owner (admin use only).
func (r *Roots) GetAny(ctx context.Context, id int64) (Root, error) {
	var x Root
	err := r.DB.QueryRowContext(ctx, `SELECT id, owner_id, path, name, last_scan_at FROM library_roots WHERE id=?`, id).
		Scan(&x.ID, &x.OwnerID, &x.Path, &x.Name, &x.LastScanAt)
	if errors.Is(err, sql.ErrNoRows) {
		return x, ErrNotFound
	}
	return x, err
}

// RemoveAny unregisters a root regardless of owner (admin use only). Files on disk are untouched.
func (r *Roots) RemoveAny(ctx context.Context, id int64) error {
	res, err := r.DB.ExecContext(ctx, `DELETE FROM library_roots WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
