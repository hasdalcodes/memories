package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"memories/internal/trips"
)

// Trip is a trip as listed for its owner.
type Trip struct {
	ID      int64       `json:"id"`
	Name    string      `json:"name"`
	Start   int64       `json:"start"` // unix, inclusive
	End     int64       `json:"end"`
	Auto    bool        `json:"auto"`        // still an untouched automatic suggestion
	Items   int         `json:"items"`       // photos and videos in the trip
	Located int         `json:"located"`     // ... of which have a location
	BBox    *[4]float64 `json:"bbox"`        // min lon, min lat, max lon, max lat of located items
	Shared  int         `json:"shared_with"` // accounts it is shared with
}

var (
	ErrTripNotFound = errors.New("trip not found")
	ErrTripInvalid  = errors.New("invalid trip edit")
)

// ListTrips returns owner's visible trips in time order with item counts.
func ListTrips(ctx context.Context, db *sql.DB, owner int64) ([]Trip, error) {
	rows, err := db.QueryContext(ctx, `SELECT t.id, t.name, t.start_utc, t.end_utc, t.auto,
			count(m.id), count(m.lat), min(m.lon), min(m.lat), max(m.lon), max(m.lat),
			(SELECT count(*) FROM trip_shares s WHERE s.trip_id = t.id)
		FROM trips t
		LEFT JOIN media m ON m.taken_at_utc BETWEEN t.start_utc AND t.end_utc AND m.missing = 0
			AND m.root_id IN (SELECT id FROM library_roots WHERE owner_id = t.owner_id)
		WHERE t.owner_id = ? AND t.hidden = 0
		GROUP BY t.id ORDER BY t.start_utc, t.id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Trip{}
	for rows.Next() {
		var t Trip
		var b [4]sql.NullFloat64
		if err := rows.Scan(&t.ID, &t.Name, &t.Start, &t.End, &t.Auto, &t.Items, &t.Located, &b[0], &b[1], &b[2], &b[3], &t.Shared); err != nil {
			return nil, err
		}
		if b[0].Valid {
			t.BBox = &[4]float64{b[0].Float64, b[1].Float64, b[2].Float64, b[3].Float64}
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

type tripRow struct {
	id         int64
	name       string
	start, end int64
	auto       bool
}

func getTrip(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, owner, id int64) (tripRow, error) {
	var t tripRow
	err := q.QueryRowContext(ctx, `SELECT id, name, start_utc, end_utc, auto FROM trips WHERE id = ? AND owner_id = ? AND hidden = 0`, id, owner).
		Scan(&t.id, &t.name, &t.start, &t.end, &t.auto)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrTripNotFound
	}
	return t, err
}

// RenameTrip names a trip; an automatic trip becomes a manual one so the
// name survives rescans.
func RenameTrip(ctx context.Context, db *sql.DB, owner, id int64, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 200 {
		return fmt.Errorf("%w: name must be 1-200 characters", ErrTripInvalid)
	}
	res, err := db.ExecContext(ctx, `UPDATE trips SET name = ?, auto = 0 WHERE id = ? AND owner_id = ? AND hidden = 0`, name, id, owner)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrTripNotFound
	}
	return nil
}

// MergeTrips joins trips into one manual trip spanning all of them (and
// anything between them). It keeps the earliest trip's name.
func MergeTrips(ctx context.Context, db *sql.DB, owner int64, ids []int64, p trips.Params) (int64, error) {
	if len(ids) < 2 {
		return 0, fmt.Errorf("%w: pick at least two trips", ErrTripInvalid)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var first tripRow
	var end int64
	for i, id := range ids {
		t, err := getTrip(ctx, tx, owner, id)
		if err != nil {
			return 0, err
		}
		if i == 0 || t.start < first.start {
			first = t
		}
		end = max(end, t.end)
	}
	// Everything inside the merged span (including hidden spans) is absorbed;
	// shares of the absorbed trips move to the merged one.
	orphans, err := takeTripShares(ctx, tx, `t.owner_id = ? AND t.start_utc <= ? AND t.end_utc >= ?`, owner, end, first.start)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM trips WHERE owner_id = ? AND start_utc <= ? AND end_utc >= ?`, owner, end, first.start); err != nil {
		return 0, err
	}
	name := first.name
	generated := first.auto
	if !generated {
		auto, err := autoName(ctx, tx, owner, first.start, first.end)
		if err != nil {
			return 0, err
		}
		generated = auto == first.name
	}
	if generated {
		if name, err = autoName(ctx, tx, owner, first.start, end); err != nil {
			return 0, err
		}
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO trips(owner_id, name, start_utc, end_utc, auto) VALUES (?, ?, ?, ?, 0)`, owner, name, first.start, end)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	if err := reattachTripShares(ctx, tx, owner, orphans); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	_, err = RecomputeTrips(ctx, db, owner, p)
	return id, err
}

// SplitTrip splits a trip before the given item: the item and everything
// after it form a new trip. Returns the new trip's id.
func SplitTrip(ctx context.Context, db *sql.DB, owner, id, mediaID int64, p trips.Params) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	t, err := getTrip(ctx, tx, owner, id)
	if err != nil {
		return 0, err
	}
	var at int64
	err = tx.QueryRowContext(ctx, `SELECT m.taken_at_utc FROM media m JOIN library_roots r ON r.id = m.root_id
		WHERE m.id = ? AND r.owner_id = ? AND m.missing = 0`, mediaID, owner).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: item not found", ErrTripInvalid)
	}
	if err != nil {
		return 0, err
	}
	if at < t.start || at > t.end {
		return 0, fmt.Errorf("%w: the item is not in this trip", ErrTripInvalid)
	}
	var before sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT max(m.taken_at_utc) FROM media m JOIN library_roots r ON r.id = m.root_id
		WHERE r.owner_id = ? AND m.missing = 0 AND m.taken_at_utc >= ? AND m.taken_at_utc < ?`, owner, t.start, at).Scan(&before); err != nil {
		return 0, err
	}
	if !before.Valid {
		return 0, fmt.Errorf("%w: cannot split before the first item", ErrTripInvalid)
	}
	name1, name2 := t.name, t.name+" (2)"
	generated := t.auto
	if !generated { // a merged trip keeps a generated name until the user renames it
		auto, err := autoName(ctx, tx, owner, t.start, t.end)
		if err != nil {
			return 0, err
		}
		generated = auto == t.name
	}
	if generated { // generated names describe the new parts instead
		if name1, err = autoName(ctx, tx, owner, t.start, before.Int64); err != nil {
			return 0, err
		}
		if name2, err = autoName(ctx, tx, owner, at, t.end); err != nil {
			return 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE trips SET name = ?, end_utc = ?, auto = 0 WHERE id = ?`, name1, before.Int64, t.id); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO trips(owner_id, name, start_utc, end_utc, auto) VALUES (?, ?, ?, ?, 0)`,
		owner, name2, at, t.end)
	if err != nil {
		return 0, err
	}
	nid, _ := res.LastInsertId()
	// Both parts stay shared with whoever had the whole trip.
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO trip_shares(trip_id, user_id, created_at)
		SELECT ?, user_id, created_at FROM trip_shares WHERE trip_id = ?`, nid, t.id); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	_, err = RecomputeTrips(ctx, db, owner, p)
	return nid, err
}

// HideTrip removes a trip: its items belong to no trip, and automatic
// suggestions do not bring it back.
func HideTrip(ctx context.Context, db *sql.DB, owner, id int64) error {
	res, err := db.ExecContext(ctx, `UPDATE trips SET hidden = 1, auto = 0 WHERE id = ? AND owner_id = ? AND hidden = 0`, id, owner)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrTripNotFound
	}
	// Removing a trip ends its shares.
	_, err = db.ExecContext(ctx, `DELETE FROM trip_shares WHERE trip_id = ?`, id)
	return err
}

// ResetTrips drops every manual edit and recomputes automatic trips. Shares
// of edited trips move to the automatic trips that replace them.
func ResetTrips(ctx context.Context, db *sql.DB, owner int64, p trips.Params) error {
	orphans, err := takeTripShares(ctx, db, `t.owner_id = ? AND t.auto = 0 AND t.hidden = 0`, owner)
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM trips WHERE owner_id = ? AND auto = 0`, owner); err != nil {
		return err
	}
	if _, err := RecomputeTrips(ctx, db, owner, p); err != nil {
		return err
	}
	return reattachTripShares(ctx, db, owner, orphans)
}

// autoName names a span the way automatic trips are named.
func autoName(ctx context.Context, tx *sql.Tx, owner, start, end int64) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT m.taken_at_utc, COALESCE(m.taken_local, ''), COALESCE(m.city, '')
		FROM media m JOIN library_roots r ON r.id = m.root_id
		WHERE r.owner_id = ? AND m.missing = 0 AND m.taken_at_utc BETWEEN ? AND ? ORDER BY m.taken_at_utc`, owner, start, end)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var items []tripItem
	for rows.Next() {
		var t int64
		var it tripItem
		if err := rows.Scan(&t, &it.local, &it.city); err != nil {
			return "", err
		}
		it.pt.T = time.Unix(t, 0).UTC()
		items = append(items, it)
	}
	return tripName(items, trips.Span{Start: time.Unix(start, 0).UTC(), End: time.Unix(end, 0).UTC()}), rows.Err()
}
