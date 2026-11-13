package api

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"memories/internal/library"
)

// filter is a parsed set of media query parameters, shared by every list-style
// endpoint (index, list, facets, map later). All conditions are ANDed and
// always scoped to the owner's non-missing media.
//
//	from, to     date (YYYY-MM-DD, local day where taken) or RFC3339 instant; to is inclusive
//	root         library root id
//	folder       folder path inside the root (requires root); recursive=0 for direct children only
//	kind         photo | video
//	camera       exact "Make Model"
//	country,city exact place name
//	album        album id
//	tag          tag name (repeatable; all must match)
//	gps          yes | no
//	uncertain    1 = only items with a guessed date
//	q            free text over path, place, camera, title, description and tags
//	shared_album, shared_trip  instead of the user's own media: the items of an
//	             album / trip shared with them (nothing if they aren't a member)
type filter struct {
	where  []string
	args   []any
	shared bool // scoped to a share instead of the user's own media
}

const mediaFrom = `FROM media m JOIN library_roots r ON r.id = m.root_id`

func parseFilter(q url.Values, owner int64) (filter, error) {
	f := filter{where: []string{"r.owner_id = ?", "m.missing = 0"}, args: []any{owner}}
	add := func(cond string, args ...any) { f.where = append(f.where, cond); f.args = append(f.args, args...) }

	for _, kind := range []string{library.KindAlbum, library.KindTrip} {
		v := q.Get("shared_" + kind)
		if v == "" {
			continue
		}
		if f.shared {
			return f, fmt.Errorf("use one of shared_album or shared_trip")
		}
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return f, fmt.Errorf("shared_%s: invalid id", kind)
		}
		cond, args, _ := library.SharedScope(kind, id, owner)
		f.where[0], f.args, f.shared = cond, args, true
	}

	// A plain date means a calendar day *where the photo was taken* (local
	// capture time); an RFC3339 value is an exact instant.
	if v := q.Get("from"); v != "" {
		t, day, err := parseWhen(v)
		if err != nil {
			return f, fmt.Errorf("from: %w", err)
		}
		if day {
			add("m.taken_local >= ?", t.Format(time.DateOnly))
		} else {
			add("m.taken_at_utc >= ?", t.Unix())
		}
	}
	if v := q.Get("to"); v != "" {
		t, day, err := parseWhen(v)
		if err != nil {
			return f, fmt.Errorf("to: %w", err)
		}
		if day {
			add("m.taken_local < ?", t.AddDate(0, 0, 1).Format(time.DateOnly))
		} else {
			add("m.taken_at_utc <= ?", t.Unix())
		}
	}
	if v := q.Get("root"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return f, fmt.Errorf("root: invalid id")
		}
		add("m.root_id = ?", id)
		if folder := strings.Trim(q.Get("folder"), "/"); folder != "" {
			// Range scan on the (root_id, rel_path) unique index; '0' is the byte after '/'.
			lo, hi := folder+"/", folder+"0"
			add("m.rel_path >= ? AND m.rel_path < ?", lo, hi)
			if q.Get("recursive") == "0" {
				add("instr(substr(m.rel_path, ?), '/') = 0", len(lo)+1)
			}
		} else if q.Get("recursive") == "0" {
			add("instr(m.rel_path, '/') = 0")
		}
	} else if q.Get("folder") != "" {
		return f, fmt.Errorf("folder requires root")
	}
	switch k := q.Get("kind"); k {
	case "":
	case "photo", "video":
		add("m.kind = ?", k)
	default:
		return f, fmt.Errorf("kind must be photo or video")
	}
	if v := q.Get("camera"); v != "" {
		add("TRIM(COALESCE(m.camera_make,'') || ' ' || COALESCE(m.camera_model,'')) = ?", v)
	}
	if v := q.Get("country"); v != "" {
		add("m.country = ?", v)
	}
	if v := q.Get("city"); v != "" {
		add("m.city = ?", v)
	}
	if v := q.Get("album"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return f, fmt.Errorf("album: invalid id")
		}
		add("m.id IN (SELECT ai.media_id FROM album_items ai JOIN albums a ON a.id = ai.album_id WHERE a.id = ? AND a.owner_id = ?)", id, owner)
	}
	for _, t := range q["tag"] {
		add("m.id IN (SELECT mt.media_id FROM media_tags mt JOIN tags t ON t.id = mt.tag_id WHERE t.owner_id = ? AND t.name = ?)", owner, t)
	}
	switch q.Get("gps") {
	case "":
	case "yes":
		add("m.lat IS NOT NULL")
	case "no":
		add("m.lat IS NULL")
	default:
		return f, fmt.Errorf("gps must be yes or no")
	}
	if q.Get("uncertain") == "1" {
		add("m.date_uncertain = 1")
	}
	if text := strings.TrimSpace(q.Get("q")); text != "" {
		for _, word := range strings.Fields(text) {
			like := "%" + escapeLike(word) + "%"
			add(`(m.rel_path LIKE ? ESCAPE '\' OR m.city LIKE ? ESCAPE '\' OR m.district LIKE ? ESCAPE '\' OR m.country LIKE ? ESCAPE '\'
				OR m.camera_make LIKE ? ESCAPE '\' OR m.camera_model LIKE ? ESCAPE '\'
				OR m.title LIKE ? ESCAPE '\' OR m.description LIKE ? ESCAPE '\'
				OR m.id IN (SELECT mt.media_id FROM media_tags mt JOIN tags t ON t.id = mt.tag_id
					WHERE t.owner_id = ? AND t.name LIKE ? ESCAPE '\'))`,
				like, like, like, like, like, like, like, like, owner, like)
		}
	}
	return f, nil
}

func (f filter) sql() string { return " WHERE " + strings.Join(f.where, " AND ") }

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// parseWhen accepts YYYY-MM-DD (day=true) or RFC3339.
func parseWhen(v string) (time.Time, bool, error) {
	if t, err := time.Parse(time.DateOnly, v); err == nil {
		return t, true, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return t, false, fmt.Errorf("want YYYY-MM-DD or RFC3339, got %q", v)
	}
	return t, false, nil
}
