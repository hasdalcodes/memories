package library

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"memories/internal/metadata"
	"memories/internal/metawrite"
)

// MetaWriter writes queued metadata changes (media.meta_dirty) into files in
// the background, one file at a time. The index is updated right away by
// the edits themselves; this only brings the files in step.
type MetaWriter struct {
	DB   *sql.DB
	Log  *slog.Logger
	kick chan struct{}
}

func NewMetaWriter(db *sql.DB, log *slog.Logger) *MetaWriter {
	return &MetaWriter{DB: db, Log: log, kick: make(chan struct{}, 1)}
}

// Kick wakes the writer (safe on a nil writer).
func (w *MetaWriter) Kick() {
	if w == nil {
		return
	}
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// Run writes until ctx is done.
func (w *MetaWriter) Run(ctx context.Context) {
	for {
		w.Drain(ctx)
		select {
		case <-ctx.Done():
			return
		case <-w.kick:
		case <-time.After(30 * time.Second):
		}
	}
}

// Drain writes everything that is queued.
func (w *MetaWriter) Drain(ctx context.Context) {
	for ctx.Err() == nil {
		ids, err := queryIDs(ctx, w.DB, `SELECT id FROM media WHERE meta_dirty != 0 AND meta_error IS NULL
			AND missing = 0 AND trashed_at IS NULL ORDER BY id LIMIT 100`)
		if err != nil {
			w.Log.Error("metadata writer", "err", err)
			return
		}
		if len(ids) == 0 {
			return
		}
		for _, id := range ids {
			if err := w.writeOne(ctx, id); err != nil {
				w.Log.Error("metadata writer", "id", id, "err", err)
				return
			}
		}
	}
}

func (w *MetaWriter) writeOne(ctx context.Context, id int64) error {
	fileMu.Lock()
	defer fileMu.Unlock()
	var root, rel, mime, tz string
	var dirty, seq int
	var utc sql.NullInt64
	var local sql.NullString
	var lat, lon sql.NullFloat64
	var title, desc sql.NullString
	err := w.DB.QueryRowContext(ctx, `SELECT r.path, m.rel_path, COALESCE(m.mime,''), m.meta_dirty, m.meta_seq,
		m.taken_at_utc, m.taken_local, COALESCE(m.taken_tz,'UTC'), m.lat, m.lon, m.title, m.description
		FROM media m JOIN library_roots r ON r.id = m.root_id WHERE m.id = ? AND m.meta_dirty != 0`, id).
		Scan(&root, &rel, &mime, &dirty, &seq, &utc, &local, &tz, &lat, &lon, &title, &desc)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	abs := filepath.Join(root, filepath.FromSlash(rel))
	done := func(errText any) error {
		_, err := w.DB.ExecContext(ctx, `UPDATE media SET meta_dirty = CASE WHEN meta_seq = ? THEN 0 ELSE meta_dirty END,
			meta_error = ? WHERE id = ?`, seq, errText, id)
		return err
	}

	sidecar := metawrite.TargetFor(mime) == metawrite.Sidecar
	target := abs
	if sidecar {
		if _, err := os.Stat(metawrite.SidecarPath(abs)); err == nil {
			target = metawrite.SidecarPath(abs)
		} else {
			target = filepath.Dir(abs)
		}
	}
	if CanWrite(target) != "" || (!sidecar && CanWrite(filepath.Dir(abs)) != "") {
		return done(nil) // read-only: the change stays in the app (the UI says so)
	}

	var c metawrite.Change
	if dirty&DirtyDate != 0 && utc.Valid && local.Valid {
		t := time.Unix(utc.Int64, 0).UTC()
		c.Date = &metawrite.Date{Local: local.String, Offset: t.In(metadata.ZoneByName(tz)).Format("-07:00"), UTC: t}
	}
	if dirty&DirtyLocation != 0 {
		if lat.Valid && lon.Valid {
			c.GPS = &[2]float64{lat.Float64, lon.Float64}
		} else {
			c.ClearGPS = true
		}
	}
	if dirty&DirtyText != 0 {
		c.Title, c.Description = &title.String, &desc.String
	}
	if dirty&DirtyTags != 0 {
		names, err := itemTags(ctx, w.DB, id)
		if err != nil {
			return err
		}
		c.Keywords = &names
	}
	written, werr := metawrite.Write(abs, mime, c)
	var warn any
	if werr != nil {
		if !errors.Is(werr, metawrite.ErrXMPOnly) {
			w.Log.Warn("metadata write failed", "path", abs, "err", werr)
			_, err := w.DB.ExecContext(ctx, `UPDATE media SET meta_error = ? WHERE id = ?`, werr.Error(), id)
			return err
		}
		warn = werr.Error()
	}
	// Keep the index in step with the new file, so a rescan doesn't redo it.
	if st, err := os.Stat(abs); err == nil {
		hash, _ := quickHash(abs, st.Size())
		var xmpMtime any
		if sidecar {
			if sst, err := os.Stat(written); err == nil {
				xmpMtime = sst.ModTime().Unix()
			}
		}
		if _, err := w.DB.ExecContext(ctx, `UPDATE media SET size=?, mtime=?, sha256_quick=?, xmp_mtime=COALESCE(?, xmp_mtime) WHERE id=?`,
			st.Size(), st.ModTime().Unix(), hash, xmpMtime, id); err != nil {
			return err
		}
	}
	if c.Keywords != nil {
		if _, err := w.DB.ExecContext(ctx, `UPDATE media_tags SET in_file = 1 WHERE media_id = ?`, id); err != nil {
			return err
		}
	}
	return done(warn)
}

// MetaStatus counts owner's queued and failed metadata writes.
func MetaStatus(ctx context.Context, db *sql.DB, owner int64) (pending, failed int, err error) {
	err = db.QueryRowContext(ctx, `SELECT
		COALESCE(sum(m.meta_dirty != 0 AND m.meta_error IS NULL), 0),
		COALESCE(sum(m.meta_dirty != 0 AND m.meta_error IS NOT NULL), 0)
		FROM media m JOIN library_roots r ON r.id = m.root_id
		WHERE r.owner_id = ? AND m.meta_dirty != 0 AND m.missing = 0 AND m.trashed_at IS NULL`, owner).Scan(&pending, &failed)
	return
}

// MetaFailure is a file whose metadata could not be written.
type MetaFailure struct {
	ID    int64  `json:"id"`
	Path  string `json:"path"`
	Error string `json:"error"`
}

// MetaFailures lists owner's failed writes (at most 200).
func MetaFailures(ctx context.Context, db *sql.DB, owner int64) ([]MetaFailure, error) {
	rows, err := db.QueryContext(ctx, `SELECT m.id, r.name || ' / ' || m.rel_path, m.meta_error
		FROM media m JOIN library_roots r ON r.id = m.root_id
		WHERE r.owner_id = ? AND m.meta_dirty != 0 AND m.meta_error IS NOT NULL AND m.missing = 0 ORDER BY m.id LIMIT 200`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MetaFailure{}
	for rows.Next() {
		var f MetaFailure
		if err := rows.Scan(&f.ID, &f.Path, &f.Error); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// RetryMeta queues owner's failed writes again.
func (w *MetaWriter) Retry(ctx context.Context, owner int64) (int, error) {
	res, err := w.DB.ExecContext(ctx, `UPDATE media SET meta_error = NULL WHERE meta_dirty != 0 AND meta_error IS NOT NULL
		AND root_id IN (SELECT id FROM library_roots WHERE owner_id = ?)`, owner)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	w.Kick()
	return int(n), nil
}
