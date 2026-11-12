package library

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"testing"
	"time"

	"memories/internal/trips"
)

// sharedCount is how many items user uid sees through one share.
func sharedCount(t *testing.T, d *sql.DB, kind string, id, uid int64) int {
	t.Helper()
	cond, args, err := SharedScope(kind, id, uid)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM media m JOIN library_roots r ON r.id = m.root_id WHERE m.missing = 0 AND `+cond, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// sharedTrips returns "name:items" of trips shared with uid.
func sharedTrips(t *testing.T, d *sql.DB, uid int64) []string {
	t.Helper()
	list, err := SharedWithMe(context.Background(), d, uid)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range list {
		if x.Kind == KindTrip {
			out = append(out, x.Name+":"+strconv.Itoa(x.Items))
		}
	}
	return out
}

func TestTripShareFollowsTrip(t *testing.T) {
	ctx := context.Background()
	d, owner, ids := tripFixture(t)
	bob := owner + 1
	p := trips.DefaultParams
	if _, err := RecomputeTrips(ctx, d, owner, p); err != nil {
		t.Fatal(err)
	}
	sydney := tripID(t, d, owner, 0)

	// Errors: unknown email, yourself, someone else's trip.
	if _, err := Share(ctx, d, owner, KindTrip, sydney, "nobody@x.io"); !errors.Is(err, ErrNoSuchUser) {
		t.Fatalf("unknown email: %v", err)
	}
	if _, err := Share(ctx, d, owner, KindTrip, sydney, "a@x.io"); !errors.Is(err, ErrShareSelf) {
		t.Fatalf("self: %v", err)
	}
	if _, err := Share(ctx, d, bob, KindTrip, sydney, "a@x.io"); !errors.Is(err, ErrShareNotFound) {
		t.Fatalf("not owner: %v", err)
	}
	r, err := Share(ctx, d, owner, KindTrip, sydney, " B@x.io ")
	if err != nil || r.UserID != bob || r.Since == 0 {
		t.Fatalf("share: %+v %v", r, err)
	}
	if _, err := Share(ctx, d, owner, KindTrip, sydney, "b@x.io"); err != nil {
		t.Fatalf("sharing twice should be a no-op: %v", err)
	}
	if got := sharedTrips(t, d, bob); len(got) != 1 || got[0] != "Sydney · 12–13 May 2023:3" {
		t.Fatalf("shared with bob: %v", got)
	}
	if n := sharedCount(t, d, KindTrip, sydney, owner+5); n != 0 {
		t.Fatalf("non-member sees %d items", n)
	}

	// A rescan adds a photo that extends the trip: the automatic trip gets a
	// new row, the share follows it.
	lt := time.Date(2023, 5, 13, 15, 0, 0, 0, time.UTC)
	if _, err := d.Exec(`INSERT INTO media(root_id, rel_path, size, mtime, kind, taken_at_utc, taken_local, lat, lon, city)
		VALUES (1, 's4', 1, 0, 'photo', ?, ?, 1, 1, 'Sydney')`, lt.Add(-10*time.Hour).Unix(), lt.Format("2006-01-02T15:04:05")); err != nil {
		t.Fatal(err)
	}
	if _, err := RecomputeTrips(ctx, d, owner, p); err != nil {
		t.Fatal(err)
	}
	if got := sharedTrips(t, d, bob); len(got) != 1 || got[0] != "Sydney · 12–13 May 2023:4" {
		t.Fatalf("after rescan: %v", got)
	}

	// Merge with Melbourne: one shared trip with everything.
	if _, err := MergeTrips(ctx, d, owner, []int64{tripID(t, d, owner, 0), tripID(t, d, owner, 1)}, p); err != nil {
		t.Fatal(err)
	}
	if got := sharedTrips(t, d, bob); len(got) != 1 || got[0] != "Sydney · 12–17 May 2023:6" {
		t.Fatalf("after merge: %v", got)
	}

	// Split it again at Melbourne: both parts stay shared.
	if _, err := SplitTrip(ctx, d, owner, tripID(t, d, owner, 0), ids["m1"], p); err != nil {
		t.Fatal(err)
	}
	if got := sharedTrips(t, d, bob); len(got) != 2 {
		t.Fatalf("after split: %v", got)
	}

	// Undo all edits: shares land on the automatic trips again.
	if err := ResetTrips(ctx, d, owner, p); err != nil {
		t.Fatal(err)
	}
	got := sharedTrips(t, d, bob)
	if len(got) != 2 || got[0] != "Melbourne · 17 May 2023:2" && got[1] != "Melbourne · 17 May 2023:2" {
		t.Fatalf("after reset: %v", got)
	}

	// Removing a trip ends its share; the recipient can also leave one.
	if err := HideTrip(ctx, d, owner, tripID(t, d, owner, 1)); err != nil { // Melbourne
		t.Fatal(err)
	}
	if got := sharedTrips(t, d, bob); len(got) != 1 || got[0] != "Sydney · 12–13 May 2023:4" {
		t.Fatalf("after remove: %v", got)
	}
	if err := Leave(ctx, d, bob, KindTrip, tripID(t, d, owner, 0)); err != nil {
		t.Fatal(err)
	}
	if got := sharedTrips(t, d, bob); len(got) != 0 {
		t.Fatalf("after leave: %v", got)
	}
}

func TestAlbumShare(t *testing.T) {
	ctx := context.Background()
	d, owner, ids := tripFixture(t)
	bob := owner + 1
	res, _ := d.Exec(`INSERT INTO albums(owner_id, name, created_at) VALUES (?, 'Paris', 0)`, owner)
	album, _ := res.LastInsertId()
	d.Exec(`INSERT INTO album_items(album_id, media_id) VALUES (?, ?), (?, ?)`, album, ids["p1"], album, ids["p2"])

	if _, err := Share(ctx, d, owner, KindAlbum, album, "b@x.io"); err != nil {
		t.Fatal(err)
	}
	if n := sharedCount(t, d, KindAlbum, album, bob); n != 2 {
		t.Fatalf("bob sees %d", n)
	}
	// Items added later are shared too.
	d.Exec(`INSERT INTO album_items(album_id, media_id) VALUES (?, ?)`, album, ids["p3"])
	info, err := SharedInfo(ctx, d, bob, KindAlbum, album)
	if err != nil || info.Items != 3 || info.Located != 3 || info.CoverID == nil || info.BBox == nil || info.Start == nil {
		t.Fatalf("info %+v %v", info, err)
	}
	// Someone else's item smuggled into the album isn't shared.
	d.Exec(`INSERT INTO album_items(album_id, media_id) VALUES (?, ?)`, album, ids["other"])
	if n := sharedCount(t, d, KindAlbum, album, bob); n != 3 {
		t.Fatalf("foreign item leaked: %d", n)
	}
	rs, _ := Recipients(ctx, d, owner, KindAlbum, album)
	if len(rs) != 1 || rs[0].Email != "b@x.io" {
		t.Fatalf("recipients %+v", rs)
	}
	if _, err := SharedInfo(ctx, d, owner, KindAlbum, album); !errors.Is(err, ErrShareNotFound) {
		t.Fatalf("owner is not a recipient: %v", err)
	}
	if err := Unshare(ctx, d, owner, KindAlbum, album, bob); err != nil {
		t.Fatal(err)
	}
	if n := sharedCount(t, d, KindAlbum, album, bob); n != 0 {
		t.Fatalf("after unshare bob sees %d", n)
	}
}
