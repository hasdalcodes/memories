package library

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"memories/internal/db"
	"memories/internal/geo"
	"memories/internal/metadata"
	"memories/internal/testmedia"
	"memories/internal/trips"
)

func setup(t *testing.T) (*sql.DB, int64) {
	t.Helper()
	d, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	res, err := d.Exec(`INSERT INTO users(email, pw_hash, created_at) VALUES ('a@x.io','x',0)`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return d, id
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestRootsValidation(t *testing.T) {
	d, owner := setup(t)
	r := &Roots{DB: d}
	ctx := context.Background()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755)
	os.WriteFile(filepath.Join(dir, "file.txt"), nil, 0o644)

	if _, err := r.Add(ctx, owner, "relative/path", ""); err == nil {
		t.Error("relative path accepted")
	}
	if _, err := r.Add(ctx, owner, filepath.Join(dir, "file.txt"), ""); err == nil {
		t.Error("file accepted as root")
	}
	if _, err := r.Add(ctx, owner, filepath.Join(dir, "nope"), ""); err == nil {
		t.Error("missing dir accepted")
	}
	a, err := r.Add(ctx, owner, filepath.Join(dir, "a"), "")
	if err != nil || a.Name != "a" {
		t.Fatalf("add: %+v %v", a, err)
	}
	if _, err := r.Add(ctx, owner, filepath.Join(dir, "a")+"/", ""); !errors.Is(err, ErrRootExists) {
		t.Errorf("duplicate: %v", err)
	}
	if _, err := r.Add(ctx, owner, filepath.Join(dir, "a", "b"), ""); !errors.Is(err, ErrRootOverlap) {
		t.Errorf("nested child: %v", err)
	}
	if _, err := r.Add(ctx, owner, dir, ""); !errors.Is(err, ErrRootOverlap) {
		t.Errorf("parent of existing: %v", err)
	}

	r.Allowed = []string{filepath.Join(dir, "a")}
	other := t.TempDir()
	if _, err := r.Add(ctx, owner, other, ""); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("allowlist: %v", err)
	}

	// Another user cannot see or delete owner's root.
	res, _ := d.Exec(`INSERT INTO users(email, pw_hash, created_at) VALUES ('b@x.io','x',0)`)
	bob, _ := res.LastInsertId()
	if _, err := r.Get(ctx, bob, a.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("cross-user get: %v", err)
	}
	if err := r.Remove(ctx, bob, a.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("cross-user remove: %v", err)
	}
	if l, _ := r.List(ctx, bob); len(l) != 0 {
		t.Errorf("cross-user list: %+v", l)
	}
}

type row struct {
	date      string
	src       string
	uncertain bool
	lat, lon  sql.NullFloat64
	gpsSrc    sql.NullString
	city      sql.NullString
	tz        string
	missing   bool
	kind      string
}

func get(t *testing.T, d *sql.DB, rel string) row {
	t.Helper()
	var r row
	var ts int64
	err := d.QueryRow(`SELECT taken_at_utc, date_source, date_uncertain, lat, lon, gps_source, city, taken_tz, missing, kind
		FROM media WHERE rel_path=?`, rel).Scan(&ts, &r.src, &r.uncertain, &r.lat, &r.lon, &r.gpsSrc, &r.city, &r.tz, &r.missing, &r.kind)
	if err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	r.date = time.Unix(ts, 0).UTC().Format(time.DateTime)
	return r
}

func TestScan(t *testing.T) {
	d, owner := setup(t)
	ctx := context.Background()
	dir := t.TempDir()
	mtime := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)

	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(dir, "trip", "day1"), 0o755)
	os.MkdirAll(filepath.Join(dir, ".thumbnails"), 0o755)
	// Berlin, local 12:00 summer -> 10:00Z via GPS timezone.
	must(testmedia.WriteJPEG(filepath.Join(dir, "trip", "day1", "berlin.jpg"), 16, 16, testmedia.EXIF{
		Make: "Canon", Taken: time.Date(2023, 7, 1, 12, 0, 0, 0, time.UTC), GPS: true, Lat: 52.52, Lon: 13.405}, mtime))
	// No EXIF; date in filename (default TZ = UTC).
	must(testmedia.WriteJPEG(filepath.Join(dir, "IMG_20230702_090000.jpg"), 16, 16, testmedia.EXIF{}, mtime))
	// No EXIF, no filename date -> mtime.
	must(testmedia.WriteJPEG(filepath.Join(dir, "scan.jpg"), 16, 16, testmedia.EXIF{}, mtime))
	// Corrupt file: still indexed (mtime), counted as error.
	must(os.WriteFile(filepath.Join(dir, "broken.jpg"), []byte("nope"), 0o644))
	must(os.Chtimes(filepath.Join(dir, "broken.jpg"), mtime, mtime))
	// Video via stubbed ffprobe.
	must(os.WriteFile(filepath.Join(dir, "clip.mov"), []byte("fake video"), 0o644))
	// Ignored: hidden dir, hidden file, non-media.
	must(testmedia.WriteJPEG(filepath.Join(dir, ".thumbnails", "x.jpg"), 4, 4, testmedia.EXIF{}, mtime))
	must(testmedia.WriteJPEG(filepath.Join(dir, ".hidden.jpg"), 4, 4, testmedia.EXIF{}, mtime))
	must(os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644))

	gc, err := geo.ParseGeoNames(strings.NewReader("1\tBerlin\tBerlin\t\t52.52437\t13.41053\tP\tPPLC\tDE\n"), 50)
	must(err)
	roots := &Roots{DB: d}
	root, err := roots.Add(ctx, owner, dir, "Photos")
	must(err)
	s := &Scanner{DB: d, Log: quiet, TZLookup: geo.TimezoneAt, DefaultTZ: time.UTC, Workers: 3,
		ReadVideo: func(ctx context.Context, path, mime string) (metadata.Raw, error) {
			return metadata.Raw{Kind: metadata.Video, HasUTC: true, UTC: time.Date(2023, 7, 3, 8, 0, 0, 0, time.UTC),
				HasGPS: true, Lat: 48.85, Lon: 2.35, Duration: 3}, nil
		}}

	// First scan runs before GeoNames is available (as on first start while downloading).
	var last float64
	st, err := s.Scan(ctx, root, func(f float64) { last = f })
	must(err)
	if st.Seen != 5 || st.Added != 5 || st.Errors != 1 || last != 1 {
		t.Fatalf("stats: %+v progress=%v", st, last)
	}
	if b := get(t, d, "trip/day1/berlin.jpg"); b.city.Valid {
		t.Fatalf("city set without geocoder: %+v", b)
	}
	n, err := BackfillPlaces(ctx, d, gc) // Berlin photo + Paris video; Paris isn't in the sample data
	must(err)
	if n != 1 {
		t.Errorf("backfilled %d rows, want 1", n)
	}
	s.SetGeocoder(gc)

	b := get(t, d, "trip/day1/berlin.jpg")
	if b.date != "2023-07-01 10:00:00" || b.tz != "Europe/Berlin" || b.src != "exif" || b.uncertain ||
		b.gpsSrc.String != "exif" || b.city.String != "Berlin" {
		t.Errorf("berlin: %+v", b)
	}
	if f := get(t, d, "IMG_20230702_090000.jpg"); f.date != "2023-07-02 09:00:00" || f.src != "filename" || !f.uncertain || f.lat.Valid {
		t.Errorf("filename: %+v", f)
	}
	if m := get(t, d, "scan.jpg"); m.date != "2024-01-02 03:04:05" || m.src != "mtime" || !m.uncertain {
		t.Errorf("mtime: %+v", m)
	}
	if v := get(t, d, "clip.mov"); v.kind != "video" || v.date != "2023-07-03 08:00:00" || v.tz != "Europe/Paris" {
		t.Errorf("video: %+v", v)
	}
	if l, _ := roots.List(ctx, owner); len(l) != 1 || l[0].Items != 5 || l[0].LastScanAt == nil {
		t.Errorf("root list: %+v", l)
	}

	// Rescan: nothing changed.
	st, err = s.Scan(ctx, root, func(float64) {})
	must(err)
	if st.Unchanged != 5 || st.Added != 0 || st.Updated != 0 {
		t.Errorf("rescan: %+v", st)
	}

	// User places scan.jpg manually; then the file changes (new mtime) without GPS: manual location survives.
	must(execOK(d, `UPDATE media SET lat=1.5, lon=2.5, gps_source='manual', gps_confirmed=1 WHERE rel_path='scan.jpg'`))
	must(os.Chtimes(filepath.Join(dir, "scan.jpg"), mtime.Add(time.Hour), mtime.Add(time.Hour)))
	// berlin.jpg disappears.
	must(os.Rename(filepath.Join(dir, "trip", "day1", "berlin.jpg"), filepath.Join(t.TempDir(), "x.jpg")))
	st, err = s.Scan(ctx, root, func(float64) {})
	must(err)
	if st.Updated != 1 || st.Missing != 1 {
		t.Errorf("third scan: %+v", st)
	}
	if m := get(t, d, "scan.jpg"); m.lat.Float64 != 1.5 || m.gpsSrc.String != "manual" {
		t.Errorf("manual gps lost: %+v", m)
	}
	if b := get(t, d, "trip/day1/berlin.jpg"); !b.missing {
		t.Error("vanished file not flagged missing")
	}

	// Trips: Berlin(1 Jul, missing now) excluded; 2 Jul 09:00, 3 Jul 08:00 (23h gap) -> 2 trips; 2024 -> 3rd.
	n, err = RecomputeTrips(ctx, d, owner, trips.DefaultParams)
	must(err)
	if n != 3 {
		t.Errorf("trips: %d", n)
	}
}

func execOK(d *sql.DB, q string) error { _, err := d.Exec(q); return err }
