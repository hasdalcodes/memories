package library

import (
	"context"
	"database/sql"
	"sort"
	"time"

	"memories/internal/trips"
)

// tripItem is one item considered for trips, with what naming needs.
type tripItem struct {
	pt    trips.Point
	local string // wall-clock capture time where taken, "YYYY-MM-DDTHH:MM:SS"
	city  string
}

// RecomputeTrips replaces owner's auto-suggested trips. Manual trips (auto=0,
// including hidden ones) are kept and take precedence over suggestions.
func RecomputeTrips(ctx context.Context, db *sql.DB, owner int64, p trips.Params) (int, error) {
	rows, err := db.QueryContext(ctx, `SELECT m.taken_at_utc, m.lat, m.lon, COALESCE(m.taken_local, ''), COALESCE(m.city, '')
		FROM media m JOIN library_roots r ON r.id = m.root_id
		WHERE r.owner_id=? AND m.missing=0 AND m.taken_at_utc IS NOT NULL ORDER BY m.taken_at_utc`, owner)
	if err != nil {
		return 0, err
	}
	var items []tripItem
	var pts []trips.Point
	for rows.Next() {
		var t int64
		var lat, lon sql.NullFloat64
		var it tripItem
		if err := rows.Scan(&t, &lat, &lon, &it.local, &it.city); err != nil {
			rows.Close()
			return 0, err
		}
		it.pt = trips.Point{T: time.Unix(t, 0).UTC(), HasGPS: lat.Valid && lon.Valid, Lat: lat.Float64, Lon: lon.Float64}
		items = append(items, it)
		pts = append(pts, it.pt)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	manual, err := manualTrips(ctx, db, owner)
	if err != nil {
		return 0, err
	}
	spans := trips.Merge(manual, trips.Suggest(pts, p), pts)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Unchanged automatic trips keep their id (the UI may have one selected).
	old := map[[2]int64]int64{}
	erows, err := tx.Query(`SELECT id, start_utc, end_utc FROM trips WHERE owner_id=? AND auto=1`, owner)
	if err != nil {
		return 0, err
	}
	for erows.Next() {
		var id, a, b int64
		if err := erows.Scan(&id, &a, &b); err != nil {
			erows.Close()
			return 0, err
		}
		old[[2]int64{a, b}] = id
	}
	erows.Close()
	for _, s := range spans {
		key := [2]int64{s.Start.Unix(), s.End.Unix()}
		name := tripName(items, s)
		if id, ok := old[key]; ok {
			delete(old, key)
			if _, err := tx.Exec(`UPDATE trips SET name=? WHERE id=?`, name, id); err != nil {
				return 0, err
			}
			continue
		}
		if _, err := tx.Exec(`INSERT INTO trips(owner_id, name, start_utc, end_utc, auto) VALUES (?,?,?,?,1)`,
			owner, name, key[0], key[1]); err != nil {
			return 0, err
		}
	}
	// Changed trips get new rows; their shares move to whatever trip now
	// covers that time.
	var orphans []orphanShare
	for _, id := range old {
		o, err := takeTripShares(ctx, tx, `t.id = ?`, id)
		if err != nil {
			return 0, err
		}
		orphans = append(orphans, o...)
		if _, err := tx.Exec(`DELETE FROM trips WHERE id=?`, id); err != nil {
			return 0, err
		}
	}
	if err := reattachTripShares(ctx, tx, owner, orphans); err != nil {
		return 0, err
	}
	return len(spans), tx.Commit()
}

// tripName is "<most photographed city> · <local date range>", e.g.
// "Sydney · 12–16 May 2023" (just the dates when no item has a place).
func tripName(items []tripItem, s trips.Span) string {
	lo := sort.Search(len(items), func(i int) bool { return !items[i].pt.T.Before(s.Start) })
	hi := sort.Search(len(items), func(i int) bool { return items[i].pt.T.After(s.End) })
	if lo >= hi {
		return dateRange(s.Start, s.End)
	}
	// Most photographed city; on a tie, the one visited first.
	counts := map[string]int{}
	for _, it := range items[lo:hi] {
		if it.city != "" {
			counts[it.city]++
		}
	}
	best := ""
	for _, it := range items[lo:hi] {
		if it.city != "" && counts[it.city] > counts[best] {
			best = it.city
		}
	}
	first, last := localTime(items[lo]), localTime(items[hi-1])
	if best == "" {
		return dateRange(first, last)
	}
	return best + " · " + dateRange(first, last)
}

func localTime(it tripItem) time.Time {
	if t, err := time.Parse("2006-01-02T15:04:05", it.local); err == nil {
		return t
	}
	return it.pt.T
}

// dateRange formats "12 May 2023", "12–16 May 2023", "30 Apr – 2 May 2023"
// or "30 Dec 2023 – 2 Jan 2024".
func dateRange(a, b time.Time) string {
	switch {
	case a.Year() != b.Year():
		return a.Format("2 Jan 2006") + " – " + b.Format("2 Jan 2006")
	case a.Month() != b.Month():
		return a.Format("2 Jan") + " – " + b.Format("2 Jan 2006")
	case a.Day() != b.Day():
		return a.Format("2") + "–" + b.Format("2 Jan 2006")
	}
	return a.Format("2 Jan 2006")
}

func manualTrips(ctx context.Context, db *sql.DB, owner int64) ([]trips.Span, error) {
	rows, err := db.QueryContext(ctx, `SELECT start_utc, end_utc FROM trips WHERE owner_id=? AND auto=0`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []trips.Span
	for rows.Next() {
		var a, b int64
		if err := rows.Scan(&a, &b); err != nil {
			return nil, err
		}
		out = append(out, trips.Span{Start: time.Unix(a, 0).UTC(), End: time.Unix(b, 0).UTC()})
	}
	return out, rows.Err()
}

// RecomputeAllTrips refreshes automatic trips for every user (at startup, so
// upgrades and newly available place names show up in trip names).
func RecomputeAllTrips(ctx context.Context, db *sql.DB, p trips.Params) error {
	rows, err := db.QueryContext(ctx, `SELECT id FROM users`)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		if _, err := RecomputeTrips(ctx, db, id, p); err != nil {
			return err
		}
	}
	return rows.Err()
}
