package library

import (
	"context"
	"database/sql"
	"fmt"
	"os"

	"memories/internal/metawrite"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// trashRel is where an item sits in its root's trash: one folder per item
// keeps names from clashing.
func trashRel(id int64, rel string) string {
	return TrashDir + "/" + strconv.FormatInt(id, 10) + "/" + path.Base(rel)
}

// PreviewDelete lists what Delete would move to the trash.
func (f *Files) PreviewDelete(ctx context.Context, owner int64, ids []int64) (Plan, error) {
	items, err := loadItems(ctx, f.DB, owner, ids, liveItem)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{Items: []Planned{}}
	for _, it := range items {
		pl := Planned{ID: it.ID, From: it.label(), Name: path.Base(it.Rel), item: it, rootID: it.RootID, rel: trashRel(it.ID, it.Rel)}
		if pl.Problem = canMove(it.abs()); pl.Problem == "" {
			pl.To = "Trash"
			p.Ready++
		}
		p.Items = append(p.Items, pl)
	}
	return p, nil
}

// Delete moves items to the trash of their library folder.
func (f *Files) Delete(ctx context.Context, owner int64, ids []int64) (int64, Plan, error) {
	fileMu.Lock()
	defer fileMu.Unlock()
	p, err := f.PreviewDelete(ctx, owner, ids)
	if err != nil {
		return 0, p, err
	}
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, p, err
	}
	defer tx.Rollback()
	op, err := newOp(ctx, tx, owner, OpDelete, "Deleted "+plural(p.Ready, "item", "items"))
	if err != nil {
		return 0, p, err
	}
	for i := range p.Items {
		pl := &p.Items[i]
		if pl.Problem != "" {
			continue
		}
		if why := trashOne(ctx, tx, pl.item); why != "" {
			pl.Problem, pl.To = why, ""
			p.Ready--
			continue
		}
		if err := op.add(ctx, pl.ID, place{pl.item.RootID, pl.item.Rel}, place{pl.item.RootID, pl.rel}); err != nil {
			return 0, p, err
		}
	}
	id, err := op.finish(ctx)
	if err != nil {
		return 0, p, err
	}
	if err := tx.Commit(); err != nil {
		return 0, p, err
	}
	if p.Ready > 0 {
		RecomputeTrips(ctx, f.DB, owner, f.Trips)
	}
	return id, p, nil
}

// trashOne moves one live item into the trash; returns a problem or "".
func trashOne(ctx context.Context, tx *sql.Tx, it fileItem) string {
	rel := trashRel(it.ID, it.Rel)
	dst := filepath.Join(it.RootPath, filepath.FromSlash(rel))
	if err := moveWithSidecar(it.abs(), dst); err != nil {
		return err.Error()
	}
	if _, err := tx.ExecContext(ctx, `UPDATE media SET rel_path=?, trash_from=?, trashed_at=?, missing=1 WHERE id=?`,
		rel, it.Rel, time.Now().Unix(), it.ID); err != nil {
		moveWithSidecar(dst, it.abs())
		return err.Error()
	}
	return ""
}

// TrashItem is one entry of the trash page.
type TrashItem struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	From      string `json:"from"`
	Kind      string `json:"kind"`
	Size      int64  `json:"size"`
	TrashedAt int64  `json:"trashed_at"`
}

// Trash lists owner's trash, most recently deleted first.
func Trash(ctx context.Context, db *sql.DB, owner int64) ([]TrashItem, int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT m.id, m.trash_from, r.name, m.kind, m.size, m.trashed_at
		FROM media m JOIN library_roots r ON r.id = m.root_id
		WHERE r.owner_id = ? AND m.trashed_at IS NOT NULL ORDER BY m.trashed_at DESC, m.id DESC`, owner)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []TrashItem{}
	var total int64
	for rows.Next() {
		var t TrashItem
		var from, root string
		if err := rows.Scan(&t.ID, &from, &root, &t.Kind, &t.Size, &t.TrashedAt); err != nil {
			return nil, 0, err
		}
		t.Name, t.From = path.Base(from), root+" / "+from
		total += t.Size
		out = append(out, t)
	}
	return out, total, rows.Err()
}

// trashedIDs returns owner's trashed ids among ids (all of them if ids is nil).
func trashedIDs(ctx context.Context, db *sql.DB, owner int64, ids []int64) ([]int64, error) {
	q := `SELECT m.id FROM media m JOIN library_roots r ON r.id = m.root_id WHERE r.owner_id = ? AND m.trashed_at IS NOT NULL`
	if ids == nil {
		return queryIDs(ctx, db, q, owner)
	}
	var out []int64
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(start+500, len(ids))]
		args := []any{owner}
		for _, id := range chunk {
			args = append(args, id)
		}
		got, err := queryIDs(ctx, db, q+` AND m.id IN (?`+strings.Repeat(",?", len(chunk)-1)+`)`, args...)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

func queryIDs(ctx context.Context, db *sql.DB, q string, args ...any) ([]int64, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Restore puts trashed items back where they were (a taken name gets a
// number added). nil ids restores everything.
func (f *Files) Restore(ctx context.Context, owner int64, ids []int64) (int64, []string, error) {
	fileMu.Lock()
	defer fileMu.Unlock()
	ids, err := trashedIDs(ctx, f.DB, owner, ids)
	if err != nil || len(ids) == 0 {
		return 0, nil, err
	}
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback()
	op, err := newOp(ctx, tx, owner, OpRestore, "Restored "+plural(len(ids), "item", "items")+" from the trash")
	if err != nil {
		return 0, nil, err
	}
	var problems []string
	nm := &namer{ctx: ctx, q: tx, taken: map[string]bool{}}
	for _, id := range ids {
		var it fileItem
		var from string
		row := tx.QueryRowContext(ctx, `SELECT `+fileItemCols+`, m.trash_from FROM media m JOIN library_roots r ON r.id = m.root_id WHERE m.id = ?`, id)
		if err := row.Scan(&it.ID, &it.RootID, &it.RootPath, &it.RootName, &it.Rel, &it.Mime, &it.Kind, &it.Local, &it.TakenUTC, &from); err != nil {
			return 0, nil, err
		}
		rel, _ := nm.claim(it.RootID, it.RootPath, from, it.ID)
		dst := filepath.Join(it.RootPath, filepath.FromSlash(rel))
		if why := canCreateIn(filepath.Dir(dst)); why != "" {
			problems = append(problems, path.Base(from)+": "+why)
			continue
		}
		if err := moveWithSidecar(it.abs(), dst); err != nil {
			problems = append(problems, path.Base(from)+": "+err.Error())
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE media SET rel_path=?, trash_from=NULL, trashed_at=NULL, missing=0 WHERE id=?`, rel, id); err != nil {
			moveWithSidecar(dst, it.abs())
			return 0, nil, err
		}
		tidyTrash(it.abs())
		if err := op.add(ctx, id, place{it.RootID, it.Rel}, place{it.RootID, rel}); err != nil {
			return 0, nil, err
		}
	}
	opID, err := op.finish(ctx)
	if err != nil {
		return 0, nil, err
	}
	if err := tx.Commit(); err != nil {
		return 0, nil, err
	}
	RecomputeTrips(ctx, f.DB, owner, f.Trips)
	return opID, problems, nil
}

// EmptyTrash deletes trashed files for good (nil ids: the whole trash).
// Changes in the history that needed them can no longer be undone.
func (f *Files) EmptyTrash(ctx context.Context, owner int64, ids []int64) (int, int64, error) {
	fileMu.Lock()
	defer fileMu.Unlock()
	ids, err := trashedIDs(ctx, f.DB, owner, ids)
	if err != nil || len(ids) == 0 {
		return 0, 0, err
	}
	var freed int64
	var gone []int64
	for _, id := range ids {
		var root, rel string
		var size int64
		if err := f.DB.QueryRowContext(ctx, `SELECT r.path, m.rel_path, m.size FROM media m JOIN library_roots r ON r.id = m.root_id WHERE m.id=?`, id).
			Scan(&root, &rel, &size); err != nil {
			return 0, 0, err
		}
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
			return len(gone), freed, fmt.Errorf("delete %s: %w", path.Base(rel), err)
		}
		os.Remove(metawrite.SidecarPath(abs))
		tidyTrash(abs)
		gone = append(gone, id)
		freed += size
	}
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	if err := markLost(ctx, tx, gone, "the trash was emptied"); err != nil {
		return 0, 0, err
	}
	for _, id := range gone {
		if _, err := tx.ExecContext(ctx, `DELETE FROM media WHERE id=?`, id); err != nil {
			return 0, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	if f.OnPurge != nil {
		f.OnPurge(gone)
	}
	return len(gone), freed, nil
}

// retrash puts restored or copied items back into the trash (undo of a
// restore or an edit). Items already gone are reported.
func (f *Files) retrash(ctx context.Context, tx *sql.Tx, owner int64, items []opItem) []string {
	var problems []string
	for _, it := range items {
		cur, err := loadItems(ctx, tx, owner, []int64{it.media}, liveItem)
		if err != nil || len(cur) == 0 {
			problems = append(problems, fmt.Sprintf("item %d is no longer in the library", it.media))
			continue
		}
		if why := canMove(cur[0].abs()); why != "" {
			problems = append(problems, cur[0].label()+": "+why)
			continue
		}
		if why := trashOne(ctx, tx, cur[0]); why != "" {
			problems = append(problems, cur[0].label()+": "+why)
		}
	}
	return problems
}

// tidyTrash removes the per-item trash folder of abs (and the trash folder
// itself) once they are empty. Anything outside a trash is left alone.
func tidyTrash(abs string) {
	dir := filepath.Dir(abs)
	if filepath.Base(filepath.Dir(dir)) != TrashDir {
		return
	}
	if os.Remove(dir) == nil {
		os.Remove(filepath.Dir(dir))
	}
}
