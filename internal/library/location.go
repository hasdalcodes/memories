package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"memories/internal/geo"
	"memories/internal/trips"
)

var ErrBadLocation = errors.New("invalid location")

// Guess is a suggested location for an item without one.
type Guess struct {
	Lat        float64 `json:"lat"`
	Lon        float64 `json:"lon"`
	Confidence float64 `json:"confidence"` // 0..1
	Place      string  `json:"place,omitempty"`
}

// Unlocated is an item without a location, with a suggestion if one exists.
type Unlocated struct {
	ID            int64  `json:"id"`
	TakenLocal    string `json:"taken_local"`
	DateUncertain bool   `json:"date_uncertain"`
	Guess         *Guess `json:"guess"`
}

// Locator edits item locations for their owner.
type Locator struct {
	DB       *sql.DB
	Geocoder func() *geo.Geocoder // may return nil (place names not loaded yet)
	Window   time.Duration        // suggestions only from photos this close in time
	Trips    trips.Params
}

// ownedIDs keeps the ids that belong to owner (and are not missing).
func ownedIDs(ctx context.Context, db *sql.DB, owner int64, ids []int64) ([]int64, error) {
	var out []int64
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(start+500, len(ids))]
		args := []any{owner}
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := db.QueryContext(ctx, `SELECT m.id FROM media m JOIN library_roots r ON r.id = m.root_id
			WHERE r.owner_id = ? AND m.missing = 0 AND m.id IN (?`+strings.Repeat(",?", len(chunk)-1)+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (l *Locator) place(lat, lon float64) geo.Place {
	if l.Geocoder == nil {
		return geo.Place{}
	}
	p, _ := l.Geocoder().Lookup(lat, lon)
	return p
}

func nullIf(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// setLoc writes one location (nil lat = clear) inside tx.
func (l *Locator) setLoc(ctx context.Context, tx *sql.Tx, id int64, lat, lon *float64, source string) error {
	if lat == nil {
		_, err := tx.ExecContext(ctx, `UPDATE media SET lat=NULL, lon=NULL, alt=NULL, gps_source=NULL, gps_confirmed=0,
			city=NULL, country=NULL, district=NULL WHERE id=?`, id)
		return err
	}
	p := l.place(*lat, *lon)
	_, err := tx.ExecContext(ctx, `UPDATE media SET lat=?, lon=?, alt=NULL, gps_source=?, gps_confirmed=1,
		city=?, country=?, district=? WHERE id=?`, *lat, *lon, source, nullIf(p.City), nullIf(p.Country), nullIf(p.District), id)
	return err
}

func validLatLon(lat, lon float64) bool {
	return !math.IsNaN(lat) && !math.IsNaN(lon) && lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180
}

// Place sets a hand-picked location on owner's items. Returns how many changed.
func (l *Locator) Place(ctx context.Context, owner int64, ids []int64, lat, lon float64) (int, error) {
	if !validLatLon(lat, lon) {
		return 0, ErrBadLocation
	}
	return l.apply(ctx, owner, ids, func(ctx context.Context, tx *sql.Tx, id int64) (bool, error) {
		return true, l.setLoc(ctx, tx, id, &lat, &lon, "manual")
	})
}

// Restore puts back the camera's own GPS, or clears the location of items
// that never had one.
func (l *Locator) Restore(ctx context.Context, owner int64, ids []int64) (int, error) {
	return l.apply(ctx, owner, ids, func(ctx context.Context, tx *sql.Tx, id int64) (bool, error) {
		var elat, elon sql.NullFloat64
		if err := tx.QueryRowContext(ctx, `SELECT exif_lat, exif_lon FROM media WHERE id=?`, id).Scan(&elat, &elon); err != nil {
			return false, err
		}
		if elat.Valid && elon.Valid {
			return true, l.setLoc(ctx, tx, id, &elat.Float64, &elon.Float64, "exif")
		}
		return true, l.setLoc(ctx, tx, id, nil, nil, "")
	})
}

// Accept applies the current suggestion to each item that has one.
func (l *Locator) Accept(ctx context.Context, owner int64, ids []int64) (int, error) {
	own, err := ownedIDs(ctx, l.DB, owner, ids)
	if err != nil {
		return 0, err
	}
	guesses, err := l.guesses(ctx, owner, own)
	if err != nil {
		return 0, err
	}
	return l.apply(ctx, owner, own, func(ctx context.Context, tx *sql.Tx, id int64) (bool, error) {
		g, ok := guesses[id]
		if !ok {
			return false, nil
		}
		return true, l.setLoc(ctx, tx, id, &g.Lat, &g.Lon, "interpolated")
	})
}

// apply runs fn for each of owner's items in one transaction, then refreshes
// trips (distance splits depend on locations).
func (l *Locator) apply(ctx context.Context, owner int64, ids []int64, fn func(context.Context, *sql.Tx, int64) (bool, error)) (int, error) {
	if len(ids) == 0 || len(ids) > 10000 {
		return 0, fmt.Errorf("%w: 1-10000 items", ErrBadLocation)
	}
	own, err := ownedIDs(ctx, l.DB, owner, ids)
	if err != nil {
		return 0, err
	}
	tx, err := l.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	for _, id := range own {
		ok, err := fn(ctx, tx, id)
		if err != nil {
			return 0, err
		}
		if ok {
			n++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if n > 0 {
		if _, err := RecomputeTrips(ctx, l.DB, owner, l.Trips); err != nil {
			return n, err
		}
	}
	return n, nil
}

// interpolator builds an estimator from owner's located items.
func (l *Locator) interpolator(ctx context.Context, owner int64) (*geo.Interpolator, error) {
	rows, err := l.DB.QueryContext(ctx, `SELECT m.taken_at_utc, m.lat, m.lon FROM media m JOIN library_roots r ON r.id = m.root_id
		WHERE r.owner_id = ? AND m.missing = 0 AND m.lat IS NOT NULL AND m.lon IS NOT NULL
			AND m.taken_at_utc IS NOT NULL AND m.date_uncertain = 0`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var fixes []geo.Fix
	for rows.Next() {
		var t int64
		var f geo.Fix
		if err := rows.Scan(&t, &f.Lat, &f.Lon); err != nil {
			return nil, err
		}
		f.T = time.Unix(t, 0)
		fixes = append(fixes, f)
	}
	return geo.NewInterpolator(fixes, l.Window), rows.Err()
}

// guesses suggests locations for the given items (only unlocated items with
// a trustworthy date get one).
func (l *Locator) guesses(ctx context.Context, owner int64, ids []int64) (map[int64]Guess, error) {
	ip, err := l.interpolator(ctx, owner)
	if err != nil {
		return nil, err
	}
	out := map[int64]Guess{}
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(start+500, len(ids))]
		args := []any{}
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := l.DB.QueryContext(ctx, `SELECT id, taken_at_utc FROM media WHERE lat IS NULL AND date_uncertain = 0
			AND taken_at_utc IS NOT NULL AND id IN (?`+strings.Repeat(",?", len(chunk)-1)+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, t int64
			if err := rows.Scan(&id, &t); err != nil {
				rows.Close()
				return nil, err
			}
			if g, ok := ip.Estimate(time.Unix(t, 0)); ok {
				out[id] = Guess{Lat: g.Lat, Lon: g.Lon, Confidence: math.Round(g.Confidence*100) / 100}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// MaxUnlocated caps the review list.
const MaxUnlocated = 2000

// ListUnlocated returns owner's items without a location matching where/args
// (a gallery filter over "media m JOIN library_roots r"), oldest first, with
// suggestions. total counts all matches (the list stops at MaxUnlocated).
func (l *Locator) ListUnlocated(ctx context.Context, owner int64, from, where string, args []any) ([]Unlocated, int, error) {
	var total int
	if err := l.DB.QueryRowContext(ctx, `SELECT count(*) `+from+where+` AND m.lat IS NULL`, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := l.DB.QueryContext(ctx, `SELECT m.id, COALESCE(m.taken_local, ''), m.date_uncertain `+from+where+
		` AND m.lat IS NULL ORDER BY m.taken_at_utc, m.id LIMIT ?`, append(args, MaxUnlocated)...)
	if err != nil {
		return nil, 0, err
	}
	out := []Unlocated{}
	var ids []int64
	for rows.Next() {
		var u Unlocated
		if err := rows.Scan(&u.ID, &u.TakenLocal, &u.DateUncertain); err != nil {
			rows.Close()
			return nil, 0, err
		}
		out = append(out, u)
		ids = append(ids, u.ID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(ids) == 0 {
		return out, total, nil
	}
	gs, err := l.guesses(ctx, owner, ids)
	if err != nil {
		return nil, 0, err
	}
	for i := range out {
		if g, ok := gs[out[i].ID]; ok {
			if p := l.place(g.Lat, g.Lon); p.City != "" {
				g.Place = p.City
				if p.Country != "" {
					g.Place += ", " + p.Country
				}
			}
			out[i].Guess = &g
		}
	}
	return out, total, nil
}
