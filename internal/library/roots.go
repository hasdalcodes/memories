// Package library manages library roots (folders on disk) and scans them into the index.
package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mattn/go-sqlite3"
)

var (
	ErrNotFound    = errors.New("not found")
	ErrRootExists  = errors.New("this folder is already a library root")
	ErrRootOverlap = errors.New("folder overlaps an existing library root")
	ErrNotAllowed  = errors.New("folder is outside the allowed locations")
)

type Root struct {
	OwnerID    int64  `json:"owner_id"`
	OwnerEmail string `json:"owner_email,omitempty"`
	ID         int64  `json:"id"`
	Path       string `json:"path"`
	Name       string `json:"name"`
	LastScanAt *int64 `json:"last_scan_at"`
	Items      int    `json:"items"`
	Writable   bool   `json:"writable"` // files can be moved, renamed, deleted and edited
}

type Roots struct {
	DB *sql.DB
	// Allowed, if non-empty, restricts roots to these directories (and below).
	Allowed []string
}

// Add validates and registers a folder for owner.
func (r *Roots) Add(ctx context.Context, owner int64, path, name string) (Root, error) {
	if !filepath.IsAbs(path) {
		return Root{}, fmt.Errorf("path must be absolute")
	}
	clean, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return Root{}, fmt.Errorf("folder not accessible: %w", err)
	}
	st, err := os.Stat(clean)
	if err != nil || !st.IsDir() {
		return Root{}, fmt.Errorf("not a directory: %s", path)
	}
	if !r.allowed(clean) {
		return Root{}, ErrNotAllowed
	}
	existing, err := r.List(ctx, owner)
	if err != nil {
		return Root{}, err
	}
	for _, e := range existing {
		if e.Path == clean {
			return Root{}, ErrRootExists
		}
		// Nested roots would index the same files twice.
		if within(clean, e.Path) || within(e.Path, clean) {
			return Root{}, fmt.Errorf("%w: %s", ErrRootOverlap, e.Path)
		}
	}
	if strings.TrimSpace(name) == "" {
		name = filepath.Base(clean)
	}
	res, err := r.DB.ExecContext(ctx, `INSERT INTO library_roots(owner_id, path, name) VALUES (?,?,?)`, owner, clean, name)
	if err != nil {
		var se sqlite3.Error
		if errors.As(err, &se) && se.ExtendedCode == sqlite3.ErrConstraintUnique {
			return Root{}, ErrRootExists
		}
		return Root{}, err
	}
	id, _ := res.LastInsertId()
	return Root{ID: id, OwnerID: owner, Path: clean, Name: name}, nil
}

func within(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..")
}

func (r *Roots) allowed(p string) bool {
	if len(r.Allowed) == 0 {
		return true
	}
	for _, a := range r.Allowed {
		if a = filepath.Clean(a); p == a || within(p, a) {
			return true
		}
	}
	return false
}

func (r *Roots) List(ctx context.Context, owner int64) ([]Root, error) {
	rows, err := r.DB.QueryContext(ctx, `SELECT r.id, r.path, r.name, r.last_scan_at,
		(SELECT count(*) FROM media m WHERE m.root_id = r.id AND m.missing = 0)
		FROM library_roots r WHERE r.owner_id=? ORDER BY r.name`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Root{}
	for rows.Next() {
		var x Root
		if err := rows.Scan(&x.ID, &x.Path, &x.Name, &x.LastScanAt, &x.Items); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// Get returns a root only if owner owns it.
func (r *Roots) Get(ctx context.Context, owner, id int64) (Root, error) {
	var x Root
	err := r.DB.QueryRowContext(ctx, `SELECT id, owner_id, path, name, last_scan_at FROM library_roots
		WHERE id=? AND owner_id=?`, id, owner).Scan(&x.ID, &x.OwnerID, &x.Path, &x.Name, &x.LastScanAt)
	if errors.Is(err, sql.ErrNoRows) {
		return x, ErrNotFound
	}
	return x, err
}

// Remove unregisters a root and drops its index rows. Files on disk are untouched.
func (r *Roots) Remove(ctx context.Context, owner, id int64) error {
	res, err := r.DB.ExecContext(ctx, `DELETE FROM library_roots WHERE id=? AND owner_id=?`, id, owner)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
