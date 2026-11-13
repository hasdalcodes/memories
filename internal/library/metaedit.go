package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"memories/internal/metadata"
)

// Fields waiting to be written into files (media.meta_dirty bits).
const (
	DirtyDate = 1 << iota
	DirtyLocation
	DirtyText
	DirtyTags
)

var ErrBadMeta = errors.New("invalid metadata")

// markDirty queues fields of one item for the metadata writer.
func markDirty(ctx context.Context, tx *sql.Tx, id int64, mask int) error {
	_, err := tx.ExecContext(ctx, `UPDATE media SET meta_dirty = meta_dirty | ?, meta_seq = meta_seq + 1, meta_error = NULL WHERE id = ?`, mask, id)
	return err
}

// metaState is the before/after state of a metadata change; only the
// groups the change touched are set.
type metaState struct {
	Date *dateState `json:"date,omitempty"`
	Loc  *locState  `json:"loc,omitempty"`
	Text *textState `json:"text,omitempty"`
	Tags *[]string  `json:"tags,omitempty"`
}

type dateState struct {
	UTC       int64  `json:"utc"`
	Local     string `json:"local"`
	TZ        string `json:"tz"`
	Uncertain bool   `json:"uncertain"`
	Edited    bool   `json:"edited"`
}

type locState struct {
	Lat, Lon, Alt           *float64
	Source                  *string
	Confirmed               bool
	City, Country, District *string
}

type textState struct {
	Title, Description *string
}

func (s metaState) mask() int {
	m := 0
	if s.Date != nil {
		m |= DirtyDate
	}
	if s.Loc != nil {
		m |= DirtyLocation
	}
	if s.Text != nil {
		m |= DirtyText
	}
	if s.Tags != nil {
		m |= DirtyTags
	}
	return m
}

func readState(ctx context.Context, q queryer, id int64, mask int) (metaState, error) {
	var s metaState
	if mask&DirtyDate != 0 {
		var d dateState
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(taken_at_utc,0), COALESCE(taken_local,''), COALESCE(taken_tz,'UTC'),
			date_uncertain, date_edited FROM media WHERE id=?`, id).Scan(&d.UTC, &d.Local, &d.TZ, &d.Uncertain, &d.Edited); err != nil {
			return s, err
		}
		s.Date = &d
	}
	if mask&DirtyLocation != 0 {
		var l locState
		if err := q.QueryRowContext(ctx, `SELECT lat, lon, alt, gps_source, gps_confirmed, city, country, district FROM media WHERE id=?`, id).
			Scan(&l.Lat, &l.Lon, &l.Alt, &l.Source, &l.Confirmed, &l.City, &l.Country, &l.District); err != nil {
			return s, err
		}
		s.Loc = &l
	}
	if mask&DirtyText != 0 {
		var t textState
		if err := q.QueryRowContext(ctx, `SELECT title, description FROM media WHERE id=?`, id).Scan(&t.Title, &t.Description); err != nil {
			return s, err
		}
		s.Text = &t
	}
	if mask&DirtyTags != 0 {
		names, err := itemTags(ctx, q, id)
		if err != nil {
			return s, err
		}
		s.Tags = &names
	}
	return s, nil
}

func itemTags(ctx context.Context, q queryer, id int64) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT t.name FROM tags t JOIN media_tags mt ON mt.tag_id = t.id WHERE mt.media_id = ? ORDER BY t.name`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}
	return names, rows.Err()
}

// writeState puts a state back (undo) and queues it for the file.
func writeState(ctx context.Context, tx *sql.Tx, owner, id int64, s metaState) error {
	if d := s.Date; d != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE media SET taken_at_utc=?, taken_local=?, taken_tz=?, date_uncertain=?, date_edited=? WHERE id=?`,
			d.UTC, d.Local, d.TZ, d.Uncertain, d.Edited, id); err != nil {
			return err
		}
	}
	if l := s.Loc; l != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE media SET lat=?, lon=?, alt=?, gps_source=?, gps_confirmed=?, city=?, country=?, district=? WHERE id=?`,
			l.Lat, l.Lon, l.Alt, l.Source, l.Confirmed, l.City, l.Country, l.District, id); err != nil {
			return err
		}
	}
	if t := s.Text; t != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE media SET title=?, description=? WHERE id=?`, t.Title, t.Description, id); err != nil {
			return err
		}
	}
	if s.Tags != nil {
		if err := setTags(ctx, tx, owner, id, *s.Tags); err != nil {
			return err
		}
	}
	return markDirty(ctx, tx, id, s.mask())
}

// setTags makes the item's tags exactly names (creating tags as needed).
func setTags(ctx context.Context, tx *sql.Tx, owner, id int64, names []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM media_tags WHERE media_id=?`, id); err != nil {
		return err
	}
	for _, n := range names {
		tag, err := tagID(ctx, tx, owner, n)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO media_tags(media_id, tag_id) VALUES (?,?)`, id, tag); err != nil {
			return err
		}
	}
	return nil
}

func tagID(ctx context.Context, tx *sql.Tx, owner int64, name string) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM tags WHERE owner_id=? AND name=?`, owner, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		res, err := tx.ExecContext(ctx, `INSERT INTO tags(owner_id, name) VALUES (?,?)`, owner, name)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	return id, err
}

// MetaRequest is a metadata change for many items. Exactly one group is set.
type MetaRequest struct {
	IDs []int64 `json:"ids"`
	// Date: either set a wall-clock time ("2006-01-02T15:04:05", in the
	// item's own time zone unless TZ is given) or shift by seconds.
	SetDate *string `json:"set_date,omitempty"`
	TZ      *string `json:"tz,omitempty"`
	Shift   *int64  `json:"shift_seconds,omitempty"`
	// Text: nil leaves a field alone, "" clears it.
	Title       *string `json:"title,omitempty"`
	Description *string `json:"description,omitempty"`
}

func (r MetaRequest) kind() (string, error) {
	date := r.SetDate != nil || r.Shift != nil || r.TZ != nil
	text := r.Title != nil || r.Description != nil
	switch {
	case date && text:
		return "", fmt.Errorf("%w: change the date or the text, not both", ErrBadMeta)
	case date:
		if r.SetDate != nil && r.Shift != nil {
			return "", fmt.Errorf("%w: set or shift the date, not both", ErrBadMeta)
		}
		return OpDate, nil
	case text:
		return OpText, nil
	}
	return "", fmt.Errorf("%w: nothing to change", ErrBadMeta)
}

// MetaPlanned is one row of a metadata preview.
type MetaPlanned struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Old  string `json:"old"`
	New  string `json:"new"`
	Note string `json:"note,omitempty"` // e.g. read-only: kept in the app only
	next metaState
}

const maxText = 2000

func (r MetaRequest) validate() error {
	for _, s := range []*string{r.Title, r.Description} {
		if s != nil && (utf8.RuneCountInString(*s) > maxText || !utf8.ValidString(*s)) {
			return fmt.Errorf("%w: text longer than %d characters", ErrBadMeta, maxText)
		}
	}
	if r.Shift != nil && (*r.Shift > 200*365*86400 || *r.Shift < -200*365*86400) {
		return fmt.Errorf("%w: shift too large", ErrBadMeta)
	}
	return nil
}

func (f *Files) planMeta(ctx context.Context, owner int64, req MetaRequest) (string, []MetaPlanned, error) {
	kind, err := req.kind()
	if err != nil {
		return "", nil, err
	}
	if err := req.validate(); err != nil {
		return "", nil, err
	}
	var zone *time.Location
	if req.TZ != nil {
		if zone = parseZone(*req.TZ); zone == nil {
			return "", nil, fmt.Errorf("%w: unknown time zone %q", ErrBadMeta, *req.TZ)
		}
	}
	var setWall time.Time
	if req.SetDate != nil {
		if setWall, err = time.Parse("2006-01-02T15:04:05", *req.SetDate); err != nil {
			return "", nil, fmt.Errorf("%w: date must look like 2024-05-03T14:05:09", ErrBadMeta)
		}
	}
	items, err := loadItems(ctx, f.DB, owner, req.IDs, liveItem)
	if err != nil {
		return "", nil, err
	}
	out := make([]MetaPlanned, 0, len(items))
	for _, it := range items {
		mp := MetaPlanned{ID: it.ID, Name: path.Base(it.Rel), Note: writeNote(it)}
		cur, err := readState(ctx, f.DB, it.ID, map[string]int{OpDate: DirtyDate, OpText: DirtyText}[kind])
		if err != nil {
			return "", nil, err
		}
		switch kind {
		case OpDate:
			d := *cur.Date
			loc := metadata.ZoneByName(d.TZ)
			tzName := d.TZ
			if zone != nil {
				loc, tzName = zone, *req.TZ
			}
			wall, err := time.ParseInLocation("2006-01-02T15:04:05", d.Local, loc)
			if err != nil {
				wall = time.Unix(d.UTC, 0).In(loc)
			}
			switch {
			case req.SetDate != nil:
				wall = time.Date(setWall.Year(), setWall.Month(), setWall.Day(), setWall.Hour(), setWall.Minute(), setWall.Second(), 0, loc)
			case req.Shift != nil:
				wall = wall.Add(time.Duration(*req.Shift) * time.Second)
			}
			nd := dateState{UTC: wall.Unix(), Local: wall.Format("2006-01-02T15:04:05"), TZ: tzName, Edited: true}
			mp.Old, mp.New = d.Local+" "+d.TZ, nd.Local+" "+nd.TZ
			mp.next = metaState{Date: &nd}
		case OpText:
			t := *cur.Text
			nt := t
			if req.Title != nil {
				nt.Title = nullable(strings.TrimSpace(*req.Title))
			}
			if req.Description != nil {
				nt.Description = nullable(strings.TrimSpace(*req.Description))
			}
			mp.Old, mp.New = textLabel(t), textLabel(nt)
			mp.next = metaState{Text: &nt}
		}
		out = append(out, mp)
	}
	return kind, out, nil
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func textLabel(t textState) string {
	var parts []string
	if t.Title != nil {
		parts = append(parts, "“"+*t.Title+"”")
	}
	if t.Description != nil {
		d := *t.Description
		if utf8.RuneCountInString(d) > 60 {
			d = string([]rune(d)[:60]) + "…"
		}
		parts = append(parts, d)
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, " · ")
}

// parseZone accepts an IANA name or a fixed offset like "+02:00".
func parseZone(s string) *time.Location {
	if s == "" {
		return nil
	}
	if loc := metadata.ZoneByName(s); loc != time.UTC || s == "UTC" || s == "+00:00" {
		return loc
	}
	return nil
}

// writeNote tells whether changes to it can reach the file.
func writeNote(it fileItem) string {
	if why := CanWrite(it.abs()); why != "" {
		return "read-only (" + why + "): changed in the app only"
	}
	return ""
}

// PreviewMeta shows what UpdateMeta would change.
func (f *Files) PreviewMeta(ctx context.Context, owner int64, req MetaRequest) ([]MetaPlanned, error) {
	_, p, err := f.planMeta(ctx, owner, req)
	return p, err
}

// UpdateMeta changes dates or texts, records the change and queues the file writes.
func (f *Files) UpdateMeta(ctx context.Context, owner int64, req MetaRequest) (int64, []MetaPlanned, error) {
	kind, plan, err := f.planMeta(ctx, owner, req)
	if err != nil {
		return 0, nil, err
	}
	summary := map[string]string{OpDate: "Changed the date of ", OpText: "Changed the title or description of "}[kind] + plural(len(plan), "item", "items")
	if kind == OpDate && req.Shift != nil {
		summary = fmt.Sprintf("Shifted the date of %s by %s", plural(len(plan), "item", "items"), fmtShift(*req.Shift))
	}
	op, err := f.changeMeta(ctx, owner, kind, summary, plan)
	if err == nil && kind == OpDate {
		_, err = RecomputeTrips(ctx, f.DB, owner, f.Trips)
	}
	return op, plan, err
}

func fmtShift(s int64) string {
	sign := "+"
	if s < 0 {
		sign, s = "−", -s
	}
	d := time.Duration(s) * time.Second
	switch {
	case s%86400 == 0:
		return fmt.Sprintf("%s%d d", sign, s/86400)
	case s%3600 == 0:
		return fmt.Sprintf("%s%d h", sign, s/3600)
	}
	return sign + d.String()
}

// changeMeta applies planned states in one transaction with a history entry.
func (f *Files) changeMeta(ctx context.Context, owner int64, kind, summary string, plan []MetaPlanned) (int64, error) {
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	op, err := newOp(ctx, tx, owner, kind, summary)
	if err != nil {
		return 0, err
	}
	for _, mp := range plan {
		before, err := readState(ctx, tx, mp.ID, mp.next.mask())
		if err != nil {
			return 0, err
		}
		if err := writeState(ctx, tx, owner, mp.ID, mp.next); err != nil {
			return 0, err
		}
		if err := op.add(ctx, mp.ID, before, mp.next); err != nil {
			return 0, err
		}
	}
	id, err := op.finish(ctx)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	f.Writer.Kick()
	return id, nil
}

// EditTags adds and removes tags on items, with a history entry.
func (f *Files) EditTags(ctx context.Context, owner int64, ids []int64, add, remove []string) (int64, error) {
	items, err := loadItems(ctx, f.DB, owner, ids, liveItem)
	if err != nil {
		return 0, err
	}
	var plan []MetaPlanned
	for _, it := range items {
		cur, err := itemTags(ctx, f.DB, it.ID)
		if err != nil {
			return 0, err
		}
		set := map[string]bool{}
		for _, n := range cur {
			set[n] = true
		}
		for _, n := range add {
			set[n] = true
		}
		for _, n := range remove {
			delete(set, n)
		}
		next := make([]string, 0, len(set))
		for n := range set {
			next = append(next, n)
		}
		sort.Strings(next)
		if strings.Join(next, "\x00") == strings.Join(cur, "\x00") {
			continue
		}
		plan = append(plan, MetaPlanned{ID: it.ID, next: metaState{Tags: &next}})
	}
	if len(plan) == 0 {
		return 0, nil
	}
	var what []string
	if len(add) > 0 {
		what = append(what, "added "+quoteList(add))
	}
	if len(remove) > 0 {
		what = append(what, "removed "+quoteList(remove))
	}
	summary := fmt.Sprintf("Tags on %s: %s", plural(len(plan), "item", "items"), strings.Join(what, ", "))
	return f.changeMeta(ctx, owner, OpTags, summary, plan)
}

func quoteList(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = "“" + n + "”"
	}
	return strings.Join(q, ", ")
}

// TagChanged queues the keyword rewrite of every item carrying a tag that
// was renamed or is about to be deleted.
func TagChanged(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, tag int64) error {
	_, err := db.ExecContext(ctx, `UPDATE media SET meta_dirty = meta_dirty | ?, meta_seq = meta_seq + 1, meta_error = NULL
		WHERE id IN (SELECT media_id FROM media_tags WHERE tag_id = ?)`, DirtyTags, tag)
	return err
}

// undoMeta writes the "before" states back.
func undoMeta(ctx context.Context, tx *sql.Tx, owner int64, items []opItem) []string {
	var problems []string
	for _, it := range items {
		var before metaState
		if err := json.Unmarshal(it.before, &before); err != nil {
			problems = append(problems, fmt.Sprintf("item %d: %v", it.media, err))
			continue
		}
		var n int
		tx.QueryRowContext(ctx, `SELECT count(*) FROM media m JOIN library_roots r ON r.id = m.root_id WHERE m.id=? AND r.owner_id=?`, it.media, owner).Scan(&n)
		if n == 0 {
			problems = append(problems, fmt.Sprintf("item %d no longer exists", it.media))
			continue
		}
		if err := writeState(ctx, tx, owner, it.media, before); err != nil {
			problems = append(problems, fmt.Sprintf("item %d: %v", it.media, err))
		}
	}
	return problems
}
