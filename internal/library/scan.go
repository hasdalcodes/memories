package library

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"memories/internal/geo"
	"memories/internal/metadata"
)

// Scanner walks a root and upserts media rows.
type Scanner struct {
	DB        *sql.DB
	Log       *slog.Logger
	geocoder  atomic.Pointer[geo.Geocoder] // nil disables place names; see SetGeocoder
	TZLookup  metadata.TZLookup            // nil disables GPS-based timezones
	DefaultTZ *time.Location
	Workers   int
	ReadVideo func(ctx context.Context, path, mime string) (metadata.Raw, error) // overridable in tests
}

type Stats struct {
	Seen, Added, Updated, Unchanged, Missing, Errors int
}

type existing struct {
	id      int64
	size    int64
	mtime   int64
	missing bool
}

type candidate struct {
	rel   string
	abs   string
	kind  metadata.Kind
	mime  string
	size  int64
	mtime time.Time
}

type result struct {
	c     candidate
	raw   metadata.Raw
	res   metadata.Resolved
	hash  []byte
	place geo.Place
	err   error
}

// Scan indexes root. Unchanged files (same size and mtime) are skipped; files
// that disappeared are flagged missing (not deleted, so albums/tags survive a
// temporarily unmounted drive).
func (s *Scanner) Scan(ctx context.Context, root Root, progress func(float64)) (Stats, error) {
	var st Stats
	known, err := s.loadKnown(ctx, root.ID)
	if err != nil {
		return st, err
	}

	var todo []candidate
	seen := map[string]bool{}
	err = filepath.WalkDir(root.Path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			s.Log.Warn("scan: skipping unreadable path", "path", p, "err", err)
			st.Errors++
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := d.Name()
		if d.IsDir() {
			if p != root.Path && strings.HasPrefix(name, ".") {
				return fs.SkipDir // hidden dirs: .thumbnails, .git, .Trash ...
			}
			return nil
		}
		if strings.HasPrefix(name, ".") || !d.Type().IsRegular() {
			return nil // hidden files, symlinks, sockets
		}
		kind, mime, ok := metadata.Classify(name)
		if !ok {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			st.Errors++
			return nil
		}
		rel, _ := filepath.Rel(root.Path, p)
		rel = filepath.ToSlash(rel)
		seen[rel] = true
		st.Seen++
		if k, ok := known[rel]; ok && k.size == info.Size() && k.mtime == info.ModTime().Unix() {
			st.Unchanged++
			return nil
		}
		todo = append(todo, candidate{rel: rel, abs: p, kind: kind, mime: mime, size: info.Size(), mtime: info.ModTime()})
		return nil
	})
	if err != nil {
		return st, err
	}

	if err := s.process(ctx, root, todo, known, &st, progress); err != nil {
		return st, err
	}

	// Flag vanished files; un-flag ones that came back.
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return st, err
	}
	defer tx.Rollback()
	for rel, k := range known {
		switch {
		case !seen[rel]:
			if !k.missing {
				if _, err := tx.Exec(`UPDATE media SET missing=1 WHERE id=?`, k.id); err != nil {
					return st, err
				}
			}
			st.Missing++
		case k.missing: // came back unchanged (e.g. drive re-mounted)
			if _, err := tx.Exec(`UPDATE media SET missing=0 WHERE id=?`, k.id); err != nil {
				return st, err
			}
		}
	}
	if _, err := tx.Exec(`UPDATE library_roots SET last_scan_at=? WHERE id=?`, time.Now().Unix(), root.ID); err != nil {
		return st, err
	}
	if err := tx.Commit(); err != nil {
		return st, err
	}
	progress(1)
	return st, nil
}

func (s *Scanner) loadKnown(ctx context.Context, rootID int64) (map[string]existing, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, rel_path, size, mtime, missing FROM media WHERE root_id=?`, rootID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]existing{}
	for rows.Next() {
		var e existing
		var rel string
		if err := rows.Scan(&e.id, &rel, &e.size, &e.mtime, &e.missing); err != nil {
			return nil, err
		}
		m[rel] = e
	}
	return m, rows.Err()
}

func (s *Scanner) process(ctx context.Context, root Root, todo []candidate, known map[string]existing, st *Stats, progress func(float64)) error {
	workers := s.Workers
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	in := make(chan candidate)
	out := make(chan result, workers*2)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range in {
				out <- s.extract(ctx, c)
			}
		}()
	}
	go func() {
		defer close(in)
		for _, c := range todo {
			select {
			case in <- c:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { wg.Wait(); close(out) }()

	// Single writer: batch upserts into transactions.
	const batch = 200
	var tx *sql.Tx
	var stmt *sql.Stmt
	n := 0
	flush := func() error {
		if tx == nil {
			return nil
		}
		stmt.Close()
		err := tx.Commit()
		tx, stmt = nil, nil
		return err
	}
	defer func() {
		if tx != nil {
			tx.Rollback()
		}
	}()
	for r := range out {
		n++
		if len(todo) > 0 {
			progress(0.99 * float64(n) / float64(len(todo)))
		}
		if r.err != nil {
			s.Log.Warn("scan: metadata error (indexed with file date)", "path", r.c.abs, "err", r.err)
			st.Errors++
		}
		if tx == nil {
			var err error
			if tx, err = s.DB.BeginTx(ctx, nil); err != nil {
				return err
			}
			if stmt, err = tx.Prepare(upsertSQL); err != nil {
				return err
			}
		}
		if err := upsert(stmt, root.ID, r); err != nil {
			return err
		}
		if _, ok := known[r.c.rel]; ok {
			st.Updated++
		} else {
			st.Added++
		}
		if n%batch == 0 {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}
	return ctx.Err()
}

func (s *Scanner) extract(ctx context.Context, c candidate) result {
	r := result{c: c}
	switch c.kind {
	case metadata.Photo:
		r.raw, r.err = metadata.ReadPhoto(c.abs, c.mime)
	case metadata.Video:
		rv := s.ReadVideo
		if rv == nil {
			rv = metadata.ReadVideo
		}
		r.raw, r.err = rv(ctx, c.abs, c.mime)
	}
	r.raw.Kind, r.raw.Mime = c.kind, c.mime
	def := s.DefaultTZ
	if def == nil {
		def = time.UTC
	}
	r.res = metadata.Resolve(r.raw, c.abs, c.mtime, s.TZLookup, def)
	if gc := s.geocoder.Load(); r.raw.HasGPS && gc != nil {
		r.place, _ = gc.Lookup(r.raw.Lat, r.raw.Lon)
	}
	h, err := quickHash(c.abs, c.size)
	if err != nil && r.err == nil {
		r.err = err
	}
	r.hash = h
	return r
}

// quickHash hashes size + first and last 64 KiB: cheap change/duplicate signal, not a full checksum.
func quickHash(path string, size int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	binary.Write(h, binary.LittleEndian, size)
	const chunk = 64 << 10
	if _, err := io.CopyN(h, f, chunk); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if size > 2*chunk {
		if _, err := f.Seek(-chunk, io.SeekEnd); err != nil {
			return nil, err
		}
		if _, err := io.Copy(h, f); err != nil {
			return nil, err
		}
	}
	return h.Sum(nil), nil
}

// Location precedence on re-scan: a hand-placed location always wins; an
// accepted estimate wins only while the file has no GPS of its own. The
// camera's GPS is always recorded in exif_lat/exif_lon (for "restore").
const keepLoc = `(media.gps_source = 'manual' OR (excluded.gps_source IS NULL AND media.gps_source = 'interpolated'))`

var upsertSQL = `INSERT INTO media (root_id, rel_path, size, mtime, sha256_quick, kind, mime, width, height, duration,
	taken_at_utc, taken_tz, date_source, date_uncertain, lat, lon, alt, gps_source, camera_make, camera_model,
	city, country, district, video_codec, audio_codec, taken_local, exif_lat, exif_lon, thumb_status, missing)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'pending',0)
ON CONFLICT(root_id, rel_path) DO UPDATE SET
	size=excluded.size, mtime=excluded.mtime, sha256_quick=excluded.sha256_quick, kind=excluded.kind,
	mime=excluded.mime, width=excluded.width, height=excluded.height, duration=excluded.duration,
	taken_at_utc=excluded.taken_at_utc, taken_tz=excluded.taken_tz, date_source=excluded.date_source,
	date_uncertain=excluded.date_uncertain,
	lat=CASE WHEN ` + keepLoc + ` THEN media.lat ELSE excluded.lat END,
	lon=CASE WHEN ` + keepLoc + ` THEN media.lon ELSE excluded.lon END,
	alt=CASE WHEN ` + keepLoc + ` THEN media.alt ELSE excluded.alt END,
	city=CASE WHEN ` + keepLoc + ` THEN media.city ELSE excluded.city END,
	country=CASE WHEN ` + keepLoc + ` THEN media.country ELSE excluded.country END,
	district=CASE WHEN ` + keepLoc + ` THEN media.district ELSE excluded.district END,
	gps_source=CASE WHEN ` + keepLoc + ` THEN media.gps_source ELSE excluded.gps_source END,
	exif_lat=excluded.exif_lat, exif_lon=excluded.exif_lon,
	camera_make=excluded.camera_make, camera_model=excluded.camera_model,
	video_codec=excluded.video_codec, audio_codec=excluded.audio_codec, taken_local=excluded.taken_local,
	thumb_status='pending', missing=0`

func upsert(stmt *sql.Stmt, rootID int64, r result) error {
	raw := r.raw
	var lat, lon, alt, gpsSrc, city, country, district any
	if raw.HasGPS {
		lat, lon, alt, gpsSrc = raw.Lat, raw.Lon, raw.Alt, "exif"
	}
	if r.place.City != "" {
		city, country, district = r.place.City, r.place.Country, nullStr(r.place.District)
	}
	_, err := stmt.Exec(rootID, r.c.rel, r.c.size, r.c.mtime.Unix(), r.hash, string(raw.Kind), raw.Mime,
		nullInt(raw.Width), nullInt(raw.Height), nullFloat(raw.Duration),
		r.res.TakenUTC.Unix(), r.res.TZ, string(r.res.Source), r.res.Uncertain,
		lat, lon, alt, gpsSrc, nullStr(raw.Make), nullStr(raw.Model), city, country, district, nullStr(raw.VideoCodec), nullStr(raw.AudioCodec), r.res.Local(), lat, lon)
	return err
}

func nullInt(v int) any {
	if v == 0 {
		return nil
	}
	return v
}

func nullFloat(v float64) any {
	if v == 0 {
		return nil
	}
	return v
}

func nullStr(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// SetGeocoder installs (or replaces) the reverse geocoder; safe during scans.
func (s *Scanner) SetGeocoder(g *geo.Geocoder) { s.geocoder.Store(g) }

// Geocoder returns the current reverse geocoder (nil until place data is loaded).
func (s *Scanner) Geocoder() *geo.Geocoder { return s.geocoder.Load() }

// BackfillPlaces fills city/country for geotagged rows that have none (e.g.
// scanned before the GeoNames data finished downloading).
func BackfillPlaces(ctx context.Context, db *sql.DB, g *geo.Geocoder) (int, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, lat, lon FROM media WHERE lat IS NOT NULL AND lon IS NOT NULL AND city IS NULL`)
	if err != nil {
		return 0, err
	}
	type upd struct {
		id int64
		p  geo.Place
	}
	var todo []upd
	for rows.Next() {
		var id int64
		var lat, lon float64
		if err := rows.Scan(&id, &lat, &lon); err != nil {
			rows.Close()
			return 0, err
		}
		if p, ok := g.Lookup(lat, lon); ok {
			todo = append(todo, upd{id, p})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, u := range todo {
		if _, err := tx.Exec(`UPDATE media SET city=?, country=?, district=? WHERE id=?`, u.p.City, u.p.Country, nullStr(u.p.District), u.id); err != nil {
			return 0, err
		}
	}
	return len(todo), tx.Commit()
}

// BackfillLocal fills taken_local for rows indexed before the column existed.
func BackfillLocal(ctx context.Context, db *sql.DB) (int, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, taken_at_utc, COALESCE(taken_tz,'UTC') FROM media
		WHERE taken_local IS NULL AND taken_at_utc IS NOT NULL`)
	if err != nil {
		return 0, err
	}
	type upd struct {
		id    int64
		local string
	}
	var todo []upd
	for rows.Next() {
		var id, t int64
		var tz string
		if err := rows.Scan(&id, &t, &tz); err != nil {
			rows.Close()
			return 0, err
		}
		todo = append(todo, upd{id, metadata.Resolved{TakenUTC: time.Unix(t, 0).UTC(), TZ: tz}.Local()})
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(todo) == 0 {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, u := range todo {
		if _, err := tx.Exec(`UPDATE media SET taken_local=? WHERE id=?`, u.local, u.id); err != nil {
			return 0, err
		}
	}
	return len(todo), tx.Commit()
}
