package api

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"memories/internal/library"
	"memories/internal/media"
)

func (s *Server) galleryRoutes(mux *routeMux) {
	authed := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.Auth.Require(h)) }
	authed("GET /api/v1/media", s.listMedia)
	authed("GET /api/v1/media/index", s.mediaIndex)
	authed("GET /api/v1/media/facets", s.facets)
	authed("GET /api/v1/media/{id}", s.mediaDetail)
	authed("GET /api/v1/folders", s.folders)
}

type mediaItem struct {
	ID            int64    `json:"id"`
	RootID        int64    `json:"root_id"`
	Path          string   `json:"path"`
	Kind          string   `json:"kind"`
	Mime          *string  `json:"mime"`
	Width         *int     `json:"width"`
	Height        *int     `json:"height"`
	Duration      *float64 `json:"duration"`
	TakenAt       string   `json:"taken_at"`    // RFC3339 UTC
	TakenLocal    *string  `json:"taken_local"` // wall clock where taken
	TZ            *string  `json:"tz"`
	DateSource    *string  `json:"date_source"`
	DateUncertain bool     `json:"date_uncertain"`
	Lat           *float64 `json:"lat"`
	Lon           *float64 `json:"lon"`
	GPSSource     *string  `json:"gps_source"`
	Camera        *string  `json:"camera"`
	City          *string  `json:"city"`
	Country       *string  `json:"country"`
	District      *string  `json:"district"`
}

const itemCols = `m.id, m.root_id, m.rel_path, m.kind, m.mime, m.width, m.height, m.duration, m.taken_at_utc,
	m.taken_local, m.taken_tz, m.date_source, m.date_uncertain, m.lat, m.lon, m.gps_source,
	TRIM(COALESCE(m.camera_make,'') || ' ' || COALESCE(m.camera_model,'')), m.city, m.country, m.district`

func scanItem(sc interface{ Scan(...any) error }) (mediaItem, int64, error) {
	var m mediaItem
	var t int64
	var cam string
	err := sc.Scan(&m.ID, &m.RootID, &m.Path, &m.Kind, &m.Mime, &m.Width, &m.Height, &m.Duration, &t,
		&m.TakenLocal, &m.TZ, &m.DateSource, &m.DateUncertain, &m.Lat, &m.Lon, &m.GPSSource, &cam, &m.City, &m.Country, &m.District)
	if cam != "" {
		m.Camera = &cam
	}
	m.TakenAt = time.Unix(t, 0).UTC().Format(time.RFC3339)
	return m, t, err
}

func (s *Server) filterOr400(w http.ResponseWriter, r *http.Request) (filter, bool) {
	f, err := parseFilter(r.URL.Query(), uid(r))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return f, false
	}
	return f, true
}

// listMedia pages through filtered media, newest first (cursor = "<t>.<id>").
// Intended for API clients (e.g. a future mobile app); the web grid uses /media/index.
func (s *Server) listMedia(w http.ResponseWriter, r *http.Request) {
	f, ok := s.filterOr400(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if c := q.Get("cursor"); c != "" {
		var ct, cid int64
		if _, err := fmt.Sscanf(c, "%d.%d", &ct, &cid); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid cursor")
			return
		}
		f.where = append(f.where, "(m.taken_at_utc < ? OR (m.taken_at_utc = ? AND m.id < ?))")
		f.args = append(f.args, ct, ct, cid)
	}
	rows, err := s.DB.QueryContext(r.Context(), "SELECT "+itemCols+" "+mediaFrom+f.sql()+
		" ORDER BY m.taken_at_utc DESC, m.id DESC LIMIT ?", append(f.args, limit)...)
	if err != nil {
		s.internal(w, err)
		return
	}
	defer rows.Close()
	items := []mediaItem{}
	var lastT int64
	for rows.Next() {
		m, t, err := scanItem(rows)
		if err != nil {
			s.internal(w, err)
			return
		}
		lastT = t
		items = append(items, m)
	}
	if err := rows.Err(); err != nil {
		s.internal(w, err)
		return
	}
	resp := map[string]any{"items": items}
	if len(items) == limit {
		resp["next_cursor"] = fmt.Sprintf("%d.%d", lastT, items[len(items)-1].ID)
	}
	writeJSON(w, http.StatusOK, resp)
}

// mediaIndex returns every matching item in compact form so the browser can
// lay out and virtualize the whole grid at once:
//
//	{"items": [[id, local_day(yyyymmdd), width, height, kind(0 photo/1 video), uncertain(0/1)], ...]}
//
// Newest first (order=asc for oldest first). ~25 bytes/item before gzip.
func (s *Server) mediaIndex(w http.ResponseWriter, r *http.Request) {
	f, ok := s.filterOr400(w, r)
	if !ok {
		return
	}
	dir := "DESC"
	if r.URL.Query().Get("order") == "asc" {
		dir = "ASC"
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT m.id, COALESCE(m.taken_local, ''), COALESCE(m.width,0),
		COALESCE(m.height,0), m.kind = 'video', m.date_uncertain `+mediaFrom+f.sql()+
		" ORDER BY m.taken_at_utc "+dir+", m.id "+dir, f.args...)
	if err != nil {
		s.internal(w, err)
		return
	}
	defer rows.Close()
	items := [][6]int64{}
	for rows.Next() {
		var id, wd, ht int64
		var local string
		var video, unc bool
		if err := rows.Scan(&id, &local, &wd, &ht, &video, &unc); err != nil {
			s.internal(w, err)
			return
		}
		day := int64(0)
		if len(local) >= 10 {
			day, _ = strconv.ParseInt(strings.ReplaceAll(local[:10], "-", ""), 10, 64)
		}
		items = append(items, [6]int64{id, day, wd, ht, b2i(video), b2i(unc)})
	}
	if err := rows.Err(); err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

type facet struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

// facets returns the distinct values (with counts) available for filter
// dropdowns, computed over the current filter.
func (s *Server) facets(w http.ResponseWriter, r *http.Request) {
	f, ok := s.filterOr400(w, r)
	if !ok {
		return
	}
	out := map[string]any{}
	queries := map[string]string{
		"cameras":   `TRIM(COALESCE(m.camera_make,'') || ' ' || COALESCE(m.camera_model,''))`,
		"countries": `m.country`,
		"cities":    `m.city`,
		"years":     `substr(m.taken_local, 1, 4)`,
		"kinds":     `m.kind`,
	}
	for name, expr := range queries {
		rows, err := s.DB.QueryContext(r.Context(), "SELECT "+expr+" AS v, count(*) "+mediaFrom+f.sql()+
			" GROUP BY v HAVING v IS NOT NULL AND v != '' ORDER BY count(*) DESC LIMIT 200", f.args...)
		if err != nil {
			s.internal(w, err)
			return
		}
		list := []facet{}
		for rows.Next() {
			var fc facet
			if err := rows.Scan(&fc.Value, &fc.Count); err != nil {
				rows.Close()
				s.internal(w, err)
				return
			}
			list = append(list, fc)
		}
		rows.Close()
		if name == "years" {
			sort.Slice(list, func(i, j int) bool { return list[i].Value > list[j].Value })
		}
		out[name] = list
	}
	tags, err := s.tagCounts(r, uid(r))
	if err != nil {
		s.internal(w, err)
		return
	}
	out["tags"] = tags
	writeJSON(w, http.StatusOK, out)
}

type tagRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type albumRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// mediaDetail returns one item plus its tags, albums and file info.
func (s *Server) mediaDetail(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	owner := uid(r)
	// Own items, or items shared with the user (see library.VisibleTo).
	row := s.DB.QueryRowContext(r.Context(), "SELECT "+itemCols+", m.size, r.name, r.owner_id, u.email "+mediaFrom+
		" JOIN users u ON u.id = r.owner_id WHERE m.id = ? AND m.missing = 0 AND "+library.VisibleTo,
		append([]any{id}, library.VisibleArgs(owner)...)...)
	var m mediaItem
	var t, size, itemOwner int64
	var rootName, cam, ownerEmail string
	err := row.Scan(&m.ID, &m.RootID, &m.Path, &m.Kind, &m.Mime, &m.Width, &m.Height, &m.Duration, &t,
		&m.TakenLocal, &m.TZ, &m.DateSource, &m.DateUncertain, &m.Lat, &m.Lon, &m.GPSSource, &cam, &m.City, &m.Country, &m.District,
		&size, &rootName, &itemOwner, &ownerEmail)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	if cam != "" {
		m.Camera = &cam
	}
	m.TakenAt = time.Unix(t, 0).UTC().Format(time.RFC3339)
	var title, desc, metaErr sql.NullString
	var dateEdited bool
	var dirty int
	var absPath string
	s.DB.QueryRowContext(r.Context(), `SELECT m.title, m.description, m.date_edited, m.meta_dirty, m.meta_error, rt.path || '/' || m.rel_path
		FROM media m JOIN library_roots rt ON rt.id = m.root_id WHERE m.id = ?`, id).Scan(&title, &desc, &dateEdited, &dirty, &metaErr, &absPath)
	text := map[string]any{"title": title.String, "description": desc.String, "date_edited": dateEdited}
	if itemOwner != owner {
		// Shared with this user: no owner's tags, albums or folder layout.
		m.Path = path.Base(m.Path)
		m.RootID = 0
		resp := map[string]any{
			"item": m, "tags": []tagRef{}, "albums": []albumRef{},
			"owned": false, "owner_email": ownerEmail,
			"camera_location": false, "size": size,
			"browser_viewable": m.Kind == "photo" && m.Mime != nil && browserImage(*m.Mime),
		}
		for k, v := range text {
			resp[k] = v
		}
		if m.Kind == "video" {
			if it, err := media.Lookup(r.Context(), s.DB, owner, id); err == nil {
				resp["playback"] = media.PlaybackFor(it.Mime, it.VideoCodec, it.AudioCodec)
			}
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}

	tags := []tagRef{}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT t.id, t.name FROM tags t JOIN media_tags mt ON mt.tag_id = t.id
		WHERE mt.media_id = ? AND t.owner_id = ? ORDER BY t.name`, id, owner)
	if err != nil {
		s.internal(w, err)
		return
	}
	for rows.Next() {
		var x tagRef
		rows.Scan(&x.ID, &x.Name)
		tags = append(tags, x)
	}
	rows.Close()
	albums := []albumRef{}
	rows, err = s.DB.QueryContext(r.Context(), `SELECT a.id, a.name FROM albums a JOIN album_items ai ON ai.album_id = a.id
		WHERE ai.media_id = ? AND a.owner_id = ? ORDER BY a.name`, id, owner)
	if err != nil {
		s.internal(w, err)
		return
	}
	for rows.Next() {
		var x albumRef
		rows.Scan(&x.ID, &x.Name)
		albums = append(albums, x)
	}
	rows.Close()

	var cameraGPS bool
	s.DB.QueryRowContext(r.Context(), `SELECT exif_lat IS NOT NULL FROM media WHERE id = ?`, id).Scan(&cameraGPS)
	resp := map[string]any{
		"item": m, "tags": tags, "albums": albums, "owned": true,
		"camera_location": cameraGPS,
		"size":            size, "root_name": rootName, "folder": path.Dir(m.Path),
		"browser_viewable": m.Kind == "photo" && m.Mime != nil && browserImage(*m.Mime),
	}
	for k, v := range text {
		resp[k] = v
	}
	// Whether file changes are possible, and how the metadata write went.
	ro := library.CanWrite(absPath)
	if ro == "" {
		if ro = library.CanWrite(filepath.Dir(absPath)); ro != "" {
			ro = "folder: " + ro
		}
	}
	resp["read_only"] = ro
	resp["editable"] = m.Kind == "photo"
	resp["meta_pending"] = dirty != 0 && !metaErr.Valid
	resp["meta_error"] = metaErr.String
	if m.Kind == "video" {
		it, err := media.Lookup(r.Context(), s.DB, owner, id)
		if err == nil {
			resp["playback"] = media.PlaybackFor(it.Mime, it.VideoCodec, it.AudioCodec)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// browserImage: formats every modern browser can display directly.
func browserImage(mime string) bool {
	switch mime {
	case "image/jpeg", "image/png", "image/avif", "image/webp", "image/gif":
		return true
	}
	return false
}

type folderEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Count   int    `json:"count"`    // items in this folder and below
	CoverID int64  `json:"cover_id"` // newest item, for a preview thumbnail
}

// folders lists the subfolders of ?root=&path= with recursive item counts.
// The media directly in the folder come from /media?root=&folder=&recursive=0.
func (s *Server) folders(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rootID, err := strconv.ParseInt(q.Get("root"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "root is required")
		return
	}
	if _, err := s.Roots.Get(r.Context(), uid(r), rootID); err != nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	prefix := strings.Trim(q.Get("path"), "/")
	lo, hi := "", "\U0010FFFF"
	if prefix != "" {
		lo, hi = prefix+"/", prefix+"0"
	}
	// Group by the next path segment below prefix; rows with no further '/' are files, not folders.
	rows, err := s.DB.QueryContext(r.Context(), `
		WITH rest AS (
			SELECT m.id, m.taken_at_utc, substr(m.rel_path, ?) AS tail FROM media m
			WHERE m.root_id = ? AND m.missing = 0 AND m.rel_path >= ? AND m.rel_path < ?
		)
		-- With max(), SQLite takes bare columns (id) from the row holding the max: the newest item.
		SELECT substr(tail, 1, instr(tail, '/') - 1) AS seg, count(*), id, max(taken_at_utc)
		FROM rest WHERE instr(tail, '/') > 0 GROUP BY seg ORDER BY seg`,
		len(lo)+1, rootID, lo, hi)
	if err != nil {
		s.internal(w, err)
		return
	}
	defer rows.Close()
	out := []folderEntry{}
	for rows.Next() {
		var fe folderEntry
		var newest int64
		if err := rows.Scan(&fe.Name, &fe.Count, &fe.CoverID, &newest); err != nil {
			s.internal(w, err)
			return
		}
		fe.Path = strings.TrimPrefix(prefix+"/"+fe.Name, "/")
		out = append(out, fe)
	}
	if err := rows.Err(); err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"root": rootID, "path": prefix, "folders": out})
}
