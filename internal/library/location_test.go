package library

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"memories/internal/geo"
	"memories/internal/testmedia"
	"memories/internal/trips"
)

const places = "1\tParis\tParis\t\t48.85341\t2.3488\tP\tPPLC\tFR\t\t11\t\t\t\t2138551\n" +
	"2\tLyon\tLyon\t\t45.74846\t4.84671\tP\tPPLA\tFR\t\t84\t\t\t\t522969\n"

type locRow struct {
	lat, lon  sql.NullFloat64
	src, city sql.NullString
	elat      sql.NullFloat64
}

func loc(t *testing.T, d *sql.DB, id int64) locRow {
	t.Helper()
	var r locRow
	if err := d.QueryRow(`SELECT lat, lon, gps_source, city, exif_lat FROM media WHERE id=?`, id).Scan(&r.lat, &r.lon, &r.src, &r.city, &r.elat); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestLocator(t *testing.T) {
	ctx := context.Background()
	d, owner := setup(t)
	d.Exec(`INSERT INTO users(email, pw_hash, created_at) VALUES ('b@x.io','x',0)`)
	d.Exec(`INSERT INTO library_roots(id, owner_id, path, name) VALUES (1, ?, '/a', 'a'), (2, ?+1, '/b', 'b')`, owner, owner)
	base := time.Date(2023, 9, 2, 10, 0, 0, 0, time.UTC).Unix()
	add := func(root int, rel string, dt time.Duration, lat, lon any, uncertain int) int64 {
		var src any
		if lat != nil {
			src = "exif"
		}
		res, err := d.Exec(`INSERT INTO media(root_id, rel_path, size, mtime, kind, taken_at_utc, taken_local, lat, lon, exif_lat, exif_lon, gps_source, date_uncertain)
			VALUES (?, ?, 1, 0, 'photo', ?, ?, ?, ?, ?, ?, ?, ?)`, root, rel, base+int64(dt/time.Second),
			time.Unix(base+int64(dt/time.Second), 0).UTC().Format("2006-01-02T15:04:05"), lat, lon, lat, lon, src, uncertain)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	a := add(1, "a", 0, 48.85, 2.35, 0)                     // Paris 10:00
	b := add(1, "b", 30*time.Minute, nil, nil, 0)           // 10:30, between a and c
	c := add(1, "c", time.Hour, 48.86, 2.36, 0)             // 11:00
	far := add(1, "far", 5*time.Hour, nil, nil, 0)          // 15:00: no neighbour within 1 h
	guessDate := add(1, "unc", 35*time.Minute, nil, nil, 1) // date is a guess: no suggestion
	other := add(2, "other", 30*time.Minute, nil, nil, 0)   // another user's

	gc, err := geo.ParseGeoNames(strings.NewReader(places), 50)
	if err != nil {
		t.Fatal(err)
	}
	l := &Locator{DB: d, Geocoder: func() *geo.Geocoder { return gc }, Window: time.Hour, Trips: trips.DefaultParams}

	list, total, err := l.ListUnlocated(ctx, owner, `FROM media m JOIN library_roots r ON r.id = m.root_id`, ` WHERE r.owner_id = ? AND m.missing = 0`, []any{owner})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(list) != 3 || list[0].ID != b || list[1].ID != guessDate || list[2].ID != far {
		t.Fatalf("list %+v total %d", list, total)
	}
	if g := list[0].Guess; g == nil || g.Lat < 48.85 || g.Lat > 48.86 || g.Place != "Paris, France" || g.Confidence <= 0 {
		t.Fatalf("guess %+v", list[0].Guess)
	}
	if list[1].Guess != nil || list[2].Guess != nil {
		t.Fatal("suggestion for an uncertain date or a lonely photo")
	}

	// Accept: only items with a suggestion change; other users' items are ignored.
	n, err := l.Accept(ctx, owner, []int64{b, far, guessDate, other})
	if err != nil || n != 1 {
		t.Fatalf("accept %d %v", n, err)
	}
	if r := loc(t, d, b); r.src.String != "interpolated" || r.city.String != "Paris" {
		t.Fatalf("accepted %+v", r)
	}
	if r := loc(t, d, other); r.lat.Valid {
		t.Fatal("changed another user's item")
	}

	// Place by hand (also moves a camera-located photo), then restore.
	if n, err := l.Place(ctx, owner, []int64{far, a, other}, 45.75, 4.85); err != nil || n != 2 {
		t.Fatalf("place %d %v", n, err)
	}
	if r := loc(t, d, a); r.src.String != "manual" || r.city.String != "Lyon" || r.elat.Float64 != 48.85 {
		t.Fatalf("moved %+v", r)
	}
	if _, err := l.Place(ctx, owner, []int64{a}, 91, 0); !errors.Is(err, ErrBadLocation) {
		t.Fatal("bad latitude accepted")
	}
	if n, err := l.Restore(ctx, owner, []int64{a, far}); err != nil || n != 2 {
		t.Fatalf("restore %d %v", n, err)
	}
	if r := loc(t, d, a); r.src.String != "exif" || r.lat.Float64 != 48.85 || r.city.String != "Paris" {
		t.Fatalf("restored %+v", r)
	}
	if r := loc(t, d, far); r.lat.Valid || r.src.Valid {
		t.Fatalf("cleared %+v", r)
	}
	_ = c
}

// Re-scanning keeps hand-placed locations even over the file's own GPS, and
// accepted estimates only while the file has no GPS.
func TestRescanKeepsPlacedLocations(t *testing.T) {
	ctx := context.Background()
	d, owner := setup(t)
	dir := t.TempDir()
	day := time.Date(2023, 9, 2, 10, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(testmedia.WriteJPEG(filepath.Join(dir, "gps.jpg"), 8, 8, testmedia.EXIF{Taken: day, GPS: true, Lat: 48.85, Lon: 2.35}, day))
	must(testmedia.WriteJPEG(filepath.Join(dir, "nogps.jpg"), 8, 8, testmedia.EXIF{Taken: day.Add(time.Minute)}, day))
	roots := &Roots{DB: d}
	root, err := roots.Add(ctx, owner, dir, "r")
	must(err)
	s := &Scanner{DB: d, Log: quiet, DefaultTZ: time.UTC}
	_, err = s.Scan(ctx, root, func(float64) {})
	must(err)
	var gpsID, noID int64
	d.QueryRow(`SELECT id FROM media WHERE rel_path='gps.jpg'`).Scan(&gpsID)
	d.QueryRow(`SELECT id FROM media WHERE rel_path='nogps.jpg'`).Scan(&noID)
	if r := loc(t, d, gpsID); r.elat.Float64 != 48.85 || r.src.String != "exif" {
		t.Fatalf("camera gps not recorded %+v", r)
	}
	l := &Locator{DB: d, Window: time.Hour, Trips: trips.DefaultParams}
	_, err = l.Place(ctx, owner, []int64{gpsID}, 10, 20)
	must(err)
	_, err = l.Accept(ctx, owner, []int64{noID})
	must(err)
	// Touch both files so the next scan re-reads them.
	later := day.Add(time.Hour)
	must(os.Chtimes(filepath.Join(dir, "gps.jpg"), later, later))
	must(os.Chtimes(filepath.Join(dir, "nogps.jpg"), later, later))
	st, err := s.Scan(ctx, root, func(float64) {})
	must(err)
	if st.Updated != 2 {
		t.Fatalf("rescan %+v", st)
	}
	if r := loc(t, d, gpsID); r.src.String != "manual" || r.lat.Float64 != 10 || r.elat.Float64 != 48.85 {
		t.Fatalf("manual lost %+v", r)
	}
	if r := loc(t, d, noID); r.src.String != "interpolated" {
		t.Fatalf("estimate lost %+v", r)
	}
}
