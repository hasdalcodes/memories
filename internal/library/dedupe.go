package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// OpDedupe: duplicates moved to the trash, the kept items took over their
// details. Items are places (removed ones) or metadata states (kept ones).
const OpDedupe = "dedupe"

// DupSet is one group of duplicates to clean up.
type DupSet struct {
	Keep   int64
	Remove []int64
}

// DedupeMerged counts kept items that took over something.
type DedupeMerged struct {
	Tags, Albums, Location, Date, Text int
}

// DedupeResult reports what Dedupe did (or would do on a dry run).
type DedupeResult struct {
	Op       int64
	Removed  int
	Bytes    int64
	Merged   DedupeMerged
	Problems []string
}

var ErrBadSets = errors.New("invalid duplicate groups")

// dedupeState is a kept item's "after": the merged details plus the albums
// it was added to (removed again on undo).
type dedupeState struct {
	metaState
	AddedAlbums []int64 `json:"added_albums,omitempty"`
}

type dupDetails struct {
	size        int64
	lat         *float64
	gpsSource   sql.NullString
	uncertain   bool
	title, desc *string
	tags        []string
	albums      []int64
}

func loadDupDetails(ctx context.Context, q queryer, owner, id int64) (dupDetails, error) {
	var d dupDetails
	if err := q.QueryRowContext(ctx, `SELECT m.size, m.lat, m.gps_source, m.date_uncertain, m.title, m.description
		FROM media m JOIN library_roots r ON r.id = m.root_id WHERE m.id = ? AND r.owner_id = ?`, id, owner).
		Scan(&d.size, &d.lat, &d.gpsSource, &d.uncertain, &d.title, &d.desc); err != nil {
		return d, err
	}
	var err error
	if d.tags, err = itemTags(ctx, q, id); err != nil {
		return d, err
	}
	rows, err := q.QueryContext(ctx, `SELECT a.id FROM album_items ai JOIN albums a ON a.id = ai.album_id
		WHERE ai.media_id = ? AND a.owner_id = ? ORDER BY a.id`, id, owner)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var a int64
		if err := rows.Scan(&a); err != nil {
			return d, err
		}
		d.albums = append(d.albums, a)
	}
	return d, rows.Err()
}

// Dedupe moves each set's Remove items to the trash; before that the Keep
// item takes over their tags and albums, and a location, a camera date, a
// title or a description it lacks. Items that can't be moved stay and are
// reported. Everything is one history entry.
func (f *Files) Dedupe(ctx context.Context, owner int64, sets []DupSet, dryRun bool) (DedupeResult, error) {
	res := DedupeResult{Problems: []string{}}
	seen := map[int64]bool{}
	var all []int64
	for _, s := range sets {
		for _, id := range append([]int64{s.Keep}, s.Remove...) {
			if seen[id] {
				return res, fmt.Errorf("%w: item %d appears twice", ErrBadSets, id)
			}
			seen[id] = true
			all = append(all, id)
		}
	}
	if len(all) > MaxBatch {
		return res, ErrBatch
	}
	if len(all) == 0 {
		return res, nil
	}
	fileMu.Lock()
	defer fileMu.Unlock()
	items, err := loadItems(ctx, f.DB, owner, all, liveItem)
	if err != nil {
		return res, err
	}
	byID := map[int64]fileItem{}
	for _, it := range items {
		byID[it.ID] = it
	}

	type planned struct {
		keep    fileItem
		remove  []fileItem
		next    dedupeState
		changed bool
	}
	var plan []planned
	for _, s := range sets {
		k, ok := byID[s.Keep]
		if !ok {
			res.Problems = append(res.Problems, fmt.Sprintf("item %d is gone or not yours; its group was skipped", s.Keep))
			continue
		}
		p := planned{keep: k}
		kd, err := loadDupDetails(ctx, f.DB, owner, k.ID)
		if err != nil {
			return res, err
		}
		cur, err := readState(ctx, f.DB, k.ID, DirtyDate|DirtyLocation|DirtyText)
		if err != nil {
			return res, err
		}
		tags := map[string]bool{}
		for _, t := range kd.tags {
			tags[t] = true
		}
		albums := map[int64]bool{}
		for _, a := range kd.albums {
			albums[a] = true
		}
		var newTags []string
		var newAlbums []int64
		var loc *locState
		var date *dateState
		text := *cur.Text
		textChanged := false
		for _, id := range s.Remove {
			it, ok := byID[id]
			if !ok {
				res.Problems = append(res.Problems, fmt.Sprintf("item %d is gone or not yours", id))
				continue
			}
			if why := canMove(it.abs()); why != "" {
				res.Problems = append(res.Problems, it.label()+": "+why)
				continue
			}
			d, err := loadDupDetails(ctx, f.DB, owner, id)
			if err != nil {
				return res, err
			}
			p.remove = append(p.remove, it)
			res.Bytes += d.size
			for _, t := range d.tags {
				if !tags[t] {
					tags[t] = true
					newTags = append(newTags, t)
				}
			}
			for _, a := range d.albums {
				if !albums[a] {
					albums[a] = true
					newAlbums = append(newAlbums, a)
				}
			}
			// A camera location beats one placed by hand or guessed.
			if kd.lat == nil && d.lat != nil && (loc == nil || (d.gpsSource.String == "exif" && (loc.Source == nil || *loc.Source != "exif"))) {
				st, err := readState(ctx, f.DB, id, DirtyLocation)
				if err != nil {
					return res, err
				}
				loc = st.Loc
			}
			if kd.uncertain && !d.uncertain && date == nil {
				st, err := readState(ctx, f.DB, id, DirtyDate)
				if err != nil {
					return res, err
				}
				date = st.Date
				date.Edited = true
			}
			if text.Title == nil && d.title != nil {
				text.Title, textChanged = d.title, true
			}
			if text.Description == nil && d.desc != nil {
				text.Description, textChanged = d.desc, true
			}
		}
		if len(newTags) > 0 {
			all := append(append([]string{}, kd.tags...), newTags...)
			sort.Strings(all)
			p.next.Tags = &all
			res.Merged.Tags++
		}
		if len(newAlbums) > 0 {
			p.next.AddedAlbums = newAlbums
			res.Merged.Albums++
		}
		if loc != nil {
			p.next.Loc = loc
			res.Merged.Location++
		}
		if date != nil {
			p.next.Date = date
			res.Merged.Date++
		}
		if textChanged {
			p.next.Text = &text
			res.Merged.Text++
		}
		p.changed = p.next.mask() != 0 || len(newAlbums) > 0
		res.Removed += len(p.remove)
		if len(p.remove) > 0 {
			plan = append(plan, p)
		}
	}
	if dryRun || res.Removed == 0 {
		if res.Removed == 0 {
			res.Merged = DedupeMerged{}
		}
		return res, nil
	}

	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	op, err := newOp(ctx, tx, owner, OpDedupe, fmt.Sprintf("Removed %s, kept %s",
		plural(res.Removed, "duplicate", "duplicates"), plural(len(plan), "photo", "photos")))
	if err != nil {
		return res, err
	}
	removed := 0
	for _, p := range plan {
		got := 0
		for _, it := range p.remove {
			if why := trashOne(ctx, tx, it); why != "" {
				res.Problems = append(res.Problems, it.label()+": "+why)
				continue
			}
			got++
			if err := op.add(ctx, it.ID, place{it.RootID, it.Rel}, place{it.RootID, trashRel(it.ID, it.Rel)}); err != nil {
				return res, err
			}
		}
		removed += got
		if got == 0 || !p.changed {
			continue
		}
		before, err := readState(ctx, tx, p.keep.ID, p.next.mask())
		if err != nil {
			return res, err
		}
		if p.next.mask() != 0 {
			if err := writeState(ctx, tx, owner, p.keep.ID, p.next.metaState); err != nil {
				return res, err
			}
		}
		for _, a := range p.next.AddedAlbums {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO album_items(album_id, media_id, added_at) VALUES (?,?,?)`,
				a, p.keep.ID, time.Now().Unix()); err != nil {
				return res, err
			}
		}
		if err := op.add(ctx, p.keep.ID, before, p.next); err != nil {
			return res, err
		}
	}
	res.Removed = removed
	if res.Op, err = op.finish(ctx); err != nil {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, err
	}
	RecomputeTrips(ctx, f.DB, owner, f.Trips)
	f.Writer.Kick()
	return res, nil
}

// undoDedupe brings the removed items back and restores the kept items'
// details (and takes them out of the albums they were added to).
func (f *Files) undoDedupe(ctx context.Context, tx *sql.Tx, owner int64, items []opItem) []string {
	var places, metas []opItem
	for _, it := range items {
		var probe map[string]json.RawMessage
		json.Unmarshal(it.before, &probe)
		if _, ok := probe["rel"]; ok {
			places = append(places, it)
		} else {
			metas = append(metas, it)
		}
	}
	problems := f.undoPlaces(ctx, tx, owner, places)
	problems = append(problems, undoMeta(ctx, tx, owner, metas)...)
	for _, it := range metas {
		var after dedupeState
		if json.Unmarshal(it.after, &after) != nil || len(after.AddedAlbums) == 0 {
			continue
		}
		args := []any{it.media, owner}
		for _, a := range after.AddedAlbums {
			args = append(args, a)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM album_items WHERE media_id = ? AND album_id IN
			(SELECT id FROM albums WHERE owner_id = ? AND id IN (?`+strings.Repeat(",?", len(after.AddedAlbums)-1)+`))`, args...); err != nil {
			problems = append(problems, fmt.Sprintf("item %d: %v", it.media, err))
		}
	}
	return problems
}
