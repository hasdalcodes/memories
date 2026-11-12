package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"memories/internal/trips"
)

// tripFixture: Sydney 12-13 May 2023 (3 items), Melbourne 17 May (2 items, >12h later),
// Paris 2-3 Sep 2023 (3 items), one item of another user in between.
func tripFixture(t *testing.T) (*sql.DB, int64, map[string]int64) {
	d, owner := setup(t)
	d.Exec(`INSERT INTO users(email, pw_hash, created_at) VALUES ('b@x.io','x',0)`)
	d.Exec(`INSERT INTO library_roots(id, owner_id, path, name) VALUES (1, ?, '/a', 'a'), (2, ?+1, '/b', 'b')`, owner, owner)
	ids := map[string]int64{}
	add := func(name string, root int, local string, tz int, city string) {
		lt, _ := time.Parse("2006-01-02T15:04", local)
		utc := lt.Add(-time.Duration(tz) * time.Hour)
		res, err := d.Exec(`INSERT INTO media(root_id, rel_path, size, mtime, kind, taken_at_utc, taken_local, lat, lon, city)
			VALUES (?, ?, 1, 0, 'photo', ?, ?, 1, 1, ?)`, root, name, utc.Unix(), lt.Format("2006-01-02T15:04:05"), city)
		if err != nil {
			t.Fatal(err)
		}
		ids[name], _ = res.LastInsertId()
	}
	add("s1", 1, "2023-05-12T09:00", 10, "Sydney")
	add("s2", 1, "2023-05-12T21:00", 10, "Sydney")
	add("s3", 1, "2023-05-13T08:00", 10, "Bondi")
	add("m1", 1, "2023-05-17T09:00", 10, "Melbourne")
	add("m2", 1, "2023-05-17T11:00", 10, "Melbourne")
	add("other", 2, "2023-07-01T10:00", 0, "Elsewhere")
	add("p1", 1, "2023-09-02T10:00", 2, "Paris")
	add("p2", 1, "2023-09-02T22:00", 2, "Paris")
	add("p3", 1, "2023-09-03T09:00", 2, "Lyon")
	return d, owner, ids
}

func names(t *testing.T, d *sql.DB, owner int64) string {
	t.Helper()
	ts, err := ListTrips(context.Background(), d, owner)
	if err != nil {
		t.Fatal(err)
	}
	s := ""
	for _, tr := range ts {
		s += fmt.Sprintf("[%s %d/%d auto=%v]", tr.Name, tr.Items, tr.Located, tr.Auto)
	}
	return s
}

func tripID(t *testing.T, d *sql.DB, owner int64, i int) int64 {
	t.Helper()
	ts, _ := ListTrips(context.Background(), d, owner)
	return ts[i].ID
}

func TestTripEdits(t *testing.T) {
	ctx := context.Background()
	d, owner, ids := tripFixture(t)
	p := trips.DefaultParams
	if _, err := RecomputeTrips(ctx, d, owner, p); err != nil {
		t.Fatal(err)
	}
	want := "[Sydney · 12–13 May 2023 3/3 auto=true][Melbourne · 17 May 2023 2/2 auto=true][Paris · 2–3 Sep 2023 3/3 auto=true]"
	if got := names(t, d, owner); got != want {
		t.Fatalf("auto trips:\n got %s\nwant %s", got, want)
	}
	ts, _ := ListTrips(ctx, d, owner)
	if ts[0].BBox == nil || ts[0].BBox[0] != 1 {
		t.Fatalf("bbox %+v", ts[0].BBox)
	}

	// Rename makes the trip manual; it survives recompute.
	if err := RenameTrip(ctx, d, owner, tripID(t, d, owner, 2), "France"); err != nil {
		t.Fatal(err)
	}
	if err := RenameTrip(ctx, d, owner, tripID(t, d, owner, 2), "  "); !errors.Is(err, ErrTripInvalid) {
		t.Fatal(err)
	}
	RecomputeTrips(ctx, d, owner, p)
	if got := names(t, d, owner); got != "[Sydney · 12–13 May 2023 3/3 auto=true][Melbourne · 17 May 2023 2/2 auto=true][France 3/3 auto=false]" {
		t.Fatalf("after rename: %s", got)
	}

	// Merge Sydney + Melbourne.
	if _, err := MergeTrips(ctx, d, owner, []int64{tripID(t, d, owner, 1), tripID(t, d, owner, 0)}, p); err != nil {
		t.Fatal(err)
	}
	if got := names(t, d, owner); got != "[Sydney · 12–17 May 2023 5/5 auto=false][France 3/3 auto=false]" {
		t.Fatalf("after merge: %s", got)
	}
	if _, err := MergeTrips(ctx, d, owner, []int64{tripID(t, d, owner, 0)}, p); !errors.Is(err, ErrTripInvalid) {
		t.Fatal("merging one trip")
	}

	// Split the merged trip before m1.
	aus := tripID(t, d, owner, 0)
	if _, err := SplitTrip(ctx, d, owner, aus, ids["m1"], p); err != nil {
		t.Fatal(err)
	}
	if got := names(t, d, owner); got != "[Sydney · 12–13 May 2023 3/3 auto=false][Melbourne · 17 May 2023 2/2 auto=false][France 3/3 auto=false]" {
		t.Fatalf("after split: %s", got)
	}
	if _, err := SplitTrip(ctx, d, owner, aus, ids["s1"], p); !errors.Is(err, ErrTripInvalid) {
		t.Fatalf("split before first: %v", err)
	}
	if _, err := SplitTrip(ctx, d, owner, aus, ids["p1"], p); !errors.Is(err, ErrTripInvalid) {
		t.Fatalf("split with outside item: %v", err)
	}
	if _, err := SplitTrip(ctx, d, owner, aus, ids["other"], p); !errors.Is(err, ErrTripInvalid) {
		t.Fatalf("split with someone else's item: %v", err)
	}

	// Hide: gone, and not re-suggested.
	if err := HideTrip(ctx, d, owner, tripID(t, d, owner, 2)); err != nil {
		t.Fatal(err)
	}
	RecomputeTrips(ctx, d, owner, p)
	if got := names(t, d, owner); got != "[Sydney · 12–13 May 2023 3/3 auto=false][Melbourne · 17 May 2023 2/2 auto=false]" {
		t.Fatalf("after hide: %s", got)
	}

	// Another user cannot touch these trips.
	other := owner + 1
	if err := RenameTrip(ctx, d, other, aus, "x"); !errors.Is(err, ErrTripNotFound) {
		t.Fatal(err)
	}
	if err := HideTrip(ctx, d, other, aus); !errors.Is(err, ErrTripNotFound) {
		t.Fatal(err)
	}
	if _, err := MergeTrips(ctx, d, other, []int64{aus, aus + 1}, p); !errors.Is(err, ErrTripNotFound) {
		t.Fatal(err)
	}

	// Reset brings back the automatic trips.
	if err := ResetTrips(ctx, d, owner, p); err != nil {
		t.Fatal(err)
	}
	if got := names(t, d, owner); got != want {
		t.Fatalf("after reset: %s", got)
	}
}

func TestDateRange(t *testing.T) {
	d := func(s string) time.Time { v, _ := time.Parse("2006-01-02", s); return v }
	for _, c := range [][3]string{
		{"2023-05-12", "2023-05-12", "12 May 2023"},
		{"2023-05-12", "2023-05-16", "12–16 May 2023"},
		{"2023-04-30", "2023-05-02", "30 Apr – 2 May 2023"},
		{"2023-12-30", "2024-01-02", "30 Dec 2023 – 2 Jan 2024"},
	} {
		if got := dateRange(d(c[0]), d(c[1])); got != c[2] {
			t.Errorf("%v: %q", c, got)
		}
	}
}

func TestRecomputeKeepsIDs(t *testing.T) {
	ctx := context.Background()
	d, owner, _ := tripFixture(t)
	RecomputeTrips(ctx, d, owner, trips.DefaultParams)
	before, _ := ListTrips(ctx, d, owner)
	RenameTrip(ctx, d, owner, before[0].ID, "Australia")
	RecomputeTrips(ctx, d, owner, trips.DefaultParams)
	after, _ := ListTrips(ctx, d, owner)
	if len(after) != len(before) {
		t.Fatalf("%d vs %d", len(after), len(before))
	}
	for i := range after {
		if after[i].ID != before[i].ID {
			t.Errorf("trip %d id changed %d -> %d", i, before[i].ID, after[i].ID)
		}
	}
}
