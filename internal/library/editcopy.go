package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var ErrNotEditable = errors.New("this item can't be edited")

// EditCopy saves an edited version of a photo next to it as
// "<name>-edit<ext>" (numbered if taken). render writes the new file at dst.
// The copy takes over the original's date, location, title, description,
// tags and albums, and is queued so the file says the same.
func (f *Files) EditCopy(ctx context.Context, owner, id int64, ext string, render func(src, mime, dst string) error) (int64, int64, error) {
	if f.Index == nil {
		return 0, 0, errors.New("edited copies need an indexer")
	}
	fileMu.Lock()
	defer fileMu.Unlock()
	items, err := loadItems(ctx, f.DB, owner, []int64{id}, liveItem)
	if err != nil {
		return 0, 0, err
	}
	if len(items) == 0 {
		return 0, 0, ErrNotFound
	}
	it := items[0]
	if it.Kind != "photo" {
		return 0, 0, ErrNotEditable
	}
	if why := canCreateIn(filepath.Dir(it.abs())); why != "" {
		return 0, 0, fmt.Errorf("%w: %s", ErrNotEditable, why)
	}
	base := strings.TrimSuffix(path.Base(it.Rel), path.Ext(it.Rel))
	nm := &namer{ctx: ctx, q: f.DB, taken: map[string]bool{}}
	rel, _ := nm.claim(it.RootID, it.RootPath, path.Join(path.Dir(it.Rel), base+"-edit"+ext), 0)
	dst := filepath.Join(it.RootPath, filepath.FromSlash(rel))

	// Render into a hidden temp file, then give it its name.
	tmp, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".memories-*")
	if err != nil {
		return 0, 0, err
	}
	tmp.Close()
	if err := render(it.abs(), it.Mime, tmp.Name()); err != nil {
		os.Remove(tmp.Name())
		return 0, 0, err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		os.Remove(tmp.Name())
		return 0, 0, err
	}
	newID, err := f.Index(ctx, Root{ID: it.RootID, Path: it.RootPath, Name: it.RootName, OwnerID: owner}, rel)
	if err != nil {
		os.Remove(dst)
		return 0, 0, err
	}

	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	fail := func(err error) (int64, int64, error) {
		tx.Rollback()
		f.DB.ExecContext(ctx, `DELETE FROM media WHERE id=?`, newID)
		os.Remove(dst)
		return 0, 0, err
	}
	// Everything the app knows about the original.
	if _, err := tx.ExecContext(ctx, `UPDATE media SET
		(taken_at_utc, taken_tz, taken_local, date_source, date_uncertain, date_edited,
		 lat, lon, alt, gps_source, gps_confirmed, city, country, district, exif_lat, exif_lon,
		 title, description, camera_make, camera_model) =
		(SELECT taken_at_utc, taken_tz, taken_local, date_source, date_uncertain, date_edited,
		 lat, lon, alt, gps_source, gps_confirmed, city, country, district, exif_lat, exif_lon,
		 title, description, camera_make, camera_model FROM media WHERE id = ?)
		WHERE id = ?`, id, newID); err != nil {
		return fail(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO media_tags(media_id, tag_id) SELECT ?, tag_id FROM media_tags WHERE media_id = ?`, newID, id); err != nil {
		return fail(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO album_items(album_id, media_id, added_at)
		SELECT album_id, ?, strftime('%s','now') FROM album_items WHERE media_id = ?`, newID, id); err != nil {
		return fail(err)
	}
	// Write it all into the copy too (a guessed date stays out of the file).
	var uncertain bool
	tx.QueryRowContext(ctx, `SELECT date_uncertain FROM media WHERE id=?`, id).Scan(&uncertain)
	mask := DirtyLocation | DirtyText | DirtyTags
	if !uncertain {
		mask |= DirtyDate
	}
	if err := markDirty(ctx, tx, newID, mask); err != nil {
		return fail(err)
	}
	op, err := newOp(ctx, tx, owner, OpEdit, "Saved an edited copy of "+path.Base(it.Rel))
	if err != nil {
		return fail(err)
	}
	if err := op.add(ctx, newID, struct{}{}, place{it.RootID, rel}); err != nil {
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	RecomputeTrips(ctx, f.DB, owner, f.Trips)
	f.Writer.Kick()
	return op.id, newID, nil
}
