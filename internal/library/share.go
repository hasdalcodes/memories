package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Sharing: an owner shares an album or a trip with other accounts (by exact
// email). Recipients can view and download its photos, with locations, on a
// separate "Shared with me" page. An album share follows the album's items;
// a trip share follows the trip through edits and rescans and ends when the
// trip is removed.

var (
	ErrShareNotFound = errors.New("not found")
	ErrNoSuchUser    = errors.New("no account with this email")
	ErrShareSelf     = errors.New("you can't share with yourself")
)

const (
	KindAlbum = "album"
	KindTrip  = "trip"
)

// Recipient is someone an album or trip is shared with.
type Recipient struct {
	UserID int64  `json:"user_id"`
	Email  string `json:"email"`
	Since  int64  `json:"since"`
}

// shareTable maps a kind to its table and key column.
func shareTable(kind string) (table, key string, err error) {
	switch kind {
	case KindAlbum:
		return "album_shares", "album_id", nil
	case KindTrip:
		return "trip_shares", "trip_id", nil
	}
	return "", "", fmt.Errorf("unknown share kind %q", kind)
}

// ownsShareable reports whether owner has a (visible) album/trip id.
func ownsShareable(ctx context.Context, db *sql.DB, owner int64, kind string, id int64) error {
	q := `SELECT 1 FROM albums WHERE id=? AND owner_id=?`
	if kind == KindTrip {
		q = `SELECT 1 FROM trips WHERE id=? AND owner_id=? AND hidden=0`
	}
	var one int
	err := db.QueryRowContext(ctx, q, id, owner).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrShareNotFound
	}
	return err
}

// Share gives the account with this email access to owner's album or trip.
// Sharing again with the same person is a no-op.
func Share(ctx context.Context, db *sql.DB, owner int64, kind string, id int64, email string) (Recipient, error) {
	table, key, err := shareTable(kind)
	if err != nil {
		return Recipient{}, err
	}
	if err := ownsShareable(ctx, db, owner, kind, id); err != nil {
		return Recipient{}, err
	}
	var r Recipient
	err = db.QueryRowContext(ctx, `SELECT id, email FROM users WHERE email=?`, strings.ToLower(strings.TrimSpace(email))).Scan(&r.UserID, &r.Email)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNoSuchUser
	}
	if err != nil {
		return r, err
	}
	if r.UserID == owner {
		return r, ErrShareSelf
	}
	now := time.Now().Unix()
	if _, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO `+table+`(`+key+`, user_id, created_at) VALUES (?,?,?)`, id, r.UserID, now); err != nil {
		return r, err
	}
	err = db.QueryRowContext(ctx, `SELECT created_at FROM `+table+` WHERE `+key+`=? AND user_id=?`, id, r.UserID).Scan(&r.Since)
	return r, err
}

// Unshare ends one person's access to owner's album or trip.
func Unshare(ctx context.Context, db *sql.DB, owner int64, kind string, id, userID int64) error {
	table, key, err := shareTable(kind)
	if err != nil {
		return err
	}
	if err := ownsShareable(ctx, db, owner, kind, id); err != nil {
		return err
	}
	res, err := db.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+key+`=? AND user_id=?`, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrShareNotFound
	}
	return nil
}

// Recipients lists who owner's album or trip is shared with.
func Recipients(ctx context.Context, db *sql.DB, owner int64, kind string, id int64) ([]Recipient, error) {
	table, key, err := shareTable(kind)
	if err != nil {
		return nil, err
	}
	if err := ownsShareable(ctx, db, owner, kind, id); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT u.id, u.email, s.created_at FROM `+table+` s JOIN users u ON u.id = s.user_id
		WHERE s.`+key+`=? ORDER BY u.email`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Recipient{}
	for rows.Next() {
		var r Recipient
		if err := rows.Scan(&r.UserID, &r.Email, &r.Since); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Leave removes a share from the recipient's side.
func Leave(ctx context.Context, db *sql.DB, uid int64, kind string, id int64) error {
	table, key, err := shareTable(kind)
	if err != nil {
		return err
	}
	res, err := db.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+key+`=? AND user_id=?`, id, uid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrShareNotFound
	}
	return nil
}

// Shared is an album or trip shared with the current user.
type Shared struct {
	Kind       string      `json:"kind"` // album | trip
	ID         int64       `json:"id"`
	Name       string      `json:"name"`
	OwnerEmail string      `json:"owner_email"`
	Since      int64       `json:"since"`
	Items      int         `json:"items"`
	Located    int         `json:"located"`
	CoverID    *int64      `json:"cover_id"`
	Start      *int64      `json:"start"` // unix, first item (trip: span start)
	End        *int64      `json:"end"`
	BBox       *[4]float64 `json:"bbox"` // located items: min lon, min lat, max lon, max lat
}

// Membership conditions for one album / trip share, over media m joined
// with library_roots r. Each takes (share id, user id).
const (
	albumMembers = `m.id IN (SELECT ai.media_id FROM album_items ai JOIN album_shares s ON s.album_id = ai.album_id
		JOIN albums a ON a.id = ai.album_id WHERE s.album_id = ? AND s.user_id = ? AND a.owner_id = r.owner_id)`
	tripMembers = `EXISTS (SELECT 1 FROM trip_shares s JOIN trips t ON t.id = s.trip_id WHERE s.trip_id = ? AND s.user_id = ?
		AND t.hidden = 0 AND t.owner_id = r.owner_id AND m.taken_at_utc BETWEEN t.start_utc AND t.end_utc)`
)

// SharedScope returns the SQL condition (over media m / library_roots r)
// selecting the items of a share the user is a member of; no rows if not.
func SharedScope(kind string, id, uid int64) (string, []any, error) {
	switch kind {
	case KindAlbum:
		return albumMembers, []any{id, uid}, nil
	case KindTrip:
		return tripMembers, []any{id, uid}, nil
	}
	return "", nil, fmt.Errorf("unknown share kind %q", kind)
}

// SharedWithMe lists what other accounts share with uid, newest first.
func SharedWithMe(ctx context.Context, db *sql.DB, uid int64) ([]Shared, error) {
	out := []Shared{}
	rows, err := db.QueryContext(ctx, `SELECT 'album', a.id, a.name, u.email, s.created_at,
			(SELECT ai.media_id FROM album_items ai WHERE ai.album_id = a.id AND ai.media_id = a.cover_media_id)
		FROM album_shares s JOIN albums a ON a.id = s.album_id JOIN users u ON u.id = a.owner_id WHERE s.user_id = ?
		UNION ALL
		SELECT 'trip', t.id, t.name, u.email, s.created_at, NULL
		FROM trip_shares s JOIN trips t ON t.id = s.trip_id JOIN users u ON u.id = t.owner_id WHERE s.user_id = ? AND t.hidden = 0
		ORDER BY 5 DESC, 2 DESC`, uid, uid)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var x Shared
		var cover sql.NullInt64
		if err := rows.Scan(&x.Kind, &x.ID, &x.Name, &x.OwnerEmail, &x.Since, &cover); err != nil {
			rows.Close()
			return nil, err
		}
		if cover.Valid {
			x.CoverID = &cover.Int64
		}
		out = append(out, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if err := fillStats(ctx, db, uid, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// SharedInfo describes one share for a member; ErrShareNotFound otherwise.
func SharedInfo(ctx context.Context, db *sql.DB, uid int64, kind string, id int64) (Shared, error) {
	list, err := SharedWithMe(ctx, db, uid)
	if err != nil {
		return Shared{}, err
	}
	for _, x := range list {
		if x.Kind == kind && x.ID == id {
			return x, nil
		}
	}
	return Shared{}, ErrShareNotFound
}

func fillStats(ctx context.Context, db *sql.DB, uid int64, x *Shared) error {
	cond, args, err := SharedScope(x.Kind, x.ID, uid)
	if err != nil {
		return err
	}
	var start, end sql.NullInt64
	var b [4]sql.NullFloat64
	err = db.QueryRowContext(ctx, `SELECT count(*), count(m.lat), min(m.taken_at_utc), max(m.taken_at_utc),
			min(m.lon), min(m.lat), max(m.lon), max(m.lat)
		FROM media m JOIN library_roots r ON r.id = m.root_id WHERE m.missing = 0 AND `+cond, args...).
		Scan(&x.Items, &x.Located, &start, &end, &b[0], &b[1], &b[2], &b[3])
	if err != nil {
		return err
	}
	if start.Valid {
		x.Start, x.End = &start.Int64, &end.Int64
	}
	if x.Kind == KindTrip { // the trip's own span (it may start before its first photo after edits)
		var a, z int64
		if err := db.QueryRowContext(ctx, `SELECT start_utc, end_utc FROM trips WHERE id = ?`, x.ID).Scan(&a, &z); err == nil {
			x.Start, x.End = &a, &z
		}
	}
	if b[0].Valid {
		x.BBox = &[4]float64{b[0].Float64, b[1].Float64, b[2].Float64, b[3].Float64}
	}
	if x.CoverID == nil && x.Items > 0 {
		var latest int64
		if err := db.QueryRowContext(ctx, `SELECT m.id FROM media m JOIN library_roots r ON r.id = m.root_id
			WHERE m.missing = 0 AND `+cond+` ORDER BY m.taken_at_utc DESC, m.id DESC LIMIT 1`, args...).Scan(&latest); err != nil {
			return err
		}
		x.CoverID = &latest
	}
	return nil
}

// ---- trip shares follow their trip ----

// orphanShare is a share whose trip is about to be deleted by an edit or a
// recompute; reattach gives it to the trip that now covers that time.
type orphanShare struct {
	start, end int64
	users      []int64
	created    []int64
}

type execQuerier interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// takeTripShares collects the shares of trips matching where/args (over
// trips t) before they are deleted.
func takeTripShares(ctx context.Context, q execQuerier, where string, args ...any) ([]orphanShare, error) {
	rows, err := q.QueryContext(ctx, `SELECT t.id, t.start_utc, t.end_utc, s.user_id, s.created_at
		FROM trips t JOIN trip_shares s ON s.trip_id = t.id WHERE `+where+` ORDER BY t.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []orphanShare
	last := int64(-1)
	for rows.Next() {
		var id, a, b, u, c int64
		if err := rows.Scan(&id, &a, &b, &u, &c); err != nil {
			return nil, err
		}
		if id != last {
			out = append(out, orphanShare{start: a, end: b})
			last = id
		}
		o := &out[len(out)-1]
		o.users = append(o.users, u)
		o.created = append(o.created, c)
	}
	return out, rows.Err()
}

// reattachTripShares hands each orphaned share to owner's visible trip that
// overlaps its old span the most (if any).
func reattachTripShares(ctx context.Context, q execQuerier, owner int64, orphans []orphanShare) error {
	for _, o := range orphans {
		rows, err := q.QueryContext(ctx, `SELECT id FROM trips WHERE owner_id = ? AND hidden = 0 AND start_utc <= ? AND end_utc >= ?
			ORDER BY min(end_utc, ?) - max(start_utc, ?) DESC, id LIMIT 1`, owner, o.end, o.start, o.end, o.start)
		if err != nil {
			return err
		}
		var id int64
		found := rows.Next()
		if found {
			err = rows.Scan(&id)
		}
		rows.Close()
		if err != nil {
			return err
		}
		if !found {
			continue // the time span is no longer a trip: the share ends
		}
		for i, u := range o.users {
			if _, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO trip_shares(trip_id, user_id, created_at) VALUES (?,?,?)`, id, u, o.created[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// VisibleTo is the SQL condition (over media m / library_roots r) for items
// a user may view: their own, or shared with them. Args: VisibleArgs(uid).
const VisibleTo = `(r.owner_id = ?
	OR EXISTS (SELECT 1 FROM album_items ai JOIN album_shares s ON s.album_id = ai.album_id JOIN albums a ON a.id = ai.album_id
		WHERE ai.media_id = m.id AND s.user_id = ? AND a.owner_id = r.owner_id)
	OR EXISTS (SELECT 1 FROM trip_shares s JOIN trips t ON t.id = s.trip_id
		WHERE s.user_id = ? AND t.hidden = 0 AND t.owner_id = r.owner_id AND m.taken_at_utc BETWEEN t.start_utc AND t.end_utc))`

// VisibleArgs are the arguments of VisibleTo.
func VisibleArgs(uid int64) []any { return []any{uid, uid, uid} }
