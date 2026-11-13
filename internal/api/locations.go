package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"memories/internal/library"
)

func (s *Server) locationRoutes(mux *routeMux) {
	authed := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.Auth.Require(h)) }
	authed("GET /api/v1/media/days", s.mediaDays)
	authed("GET /api/v1/map/unlocated", s.unlocated)
	authed("POST /api/v1/media/location", s.placeMedia)
	authed("POST /api/v1/media/location/accept", s.acceptLocations)
	authed("POST /api/v1/media/location/restore", s.restoreLocations)
	authed("GET /api/v1/places", s.searchPlaces)
}

func (s *Server) locator() *library.Locator {
	l := &library.Locator{DB: s.DB, Window: s.Cfg.LocationGuessWindow, Trips: s.tripParams(), Writer: s.Meta}
	if s.Scanner != nil {
		l.Geocoder = s.Scanner.Geocoder
	}
	return l
}

// mediaDays is the timeline histogram: items per local day (where taken)
// matching the filters: {"days": [[20230512, 12], ...]} in date order.
func (s *Server) mediaDays(w http.ResponseWriter, r *http.Request) {
	f, ok := s.filterOr400(w, r)
	if !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT substr(m.taken_local, 1, 10) AS d, count(*) `+mediaFrom+f.sql()+
		` AND m.taken_local IS NOT NULL GROUP BY d ORDER BY d`, f.args...)
	if err != nil {
		s.internal(w, err)
		return
	}
	defer rows.Close()
	days := [][2]int64{}
	for rows.Next() {
		var d string
		var n int64
		if err := rows.Scan(&d, &n); err != nil {
			s.internal(w, err)
			return
		}
		if k, err := strconv.ParseInt(strings.ReplaceAll(d, "-", ""), 10, 64); err == nil {
			days = append(days, [2]int64{k, n})
		}
	}
	if err := rows.Err(); err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days})
}

func (s *Server) unlocated(w http.ResponseWriter, r *http.Request) {
	f, ok := s.filterOr400(w, r)
	if !ok {
		return
	}
	if f.shared { // suggestions would reveal where the owner's other photos are
		writeErr(w, http.StatusBadRequest, "not available for shared items")
		return
	}
	items, total, err := s.locator().ListUnlocated(r.Context(), uid(r), mediaFrom, f.sql(), f.args)
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
}

type locationBody struct {
	IDs []int64  `json:"ids"`
	Lat *float64 `json:"lat,omitempty"`
	Lon *float64 `json:"lon,omitempty"`
}

func (s *Server) locationResult(w http.ResponseWriter, l *library.Locator, n int, err error) {
	if errors.Is(err, library.ErrBadLocation) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"changed": int64(n), "op": l.Op})
}

func (s *Server) placeMedia(w http.ResponseWriter, r *http.Request) {
	var b locationBody
	if !decode(w, r, &b) {
		return
	}
	if b.Lat == nil || b.Lon == nil {
		writeErr(w, http.StatusBadRequest, "lat and lon are required")
		return
	}
	l := s.locator()
	n, err := l.Place(r.Context(), uid(r), b.IDs, *b.Lat, *b.Lon)
	s.locationResult(w, l, n, err)
}

func (s *Server) acceptLocations(w http.ResponseWriter, r *http.Request) {
	var b locationBody
	if !decode(w, r, &b) {
		return
	}
	l := s.locator()
	n, err := l.Accept(r.Context(), uid(r), b.IDs)
	s.locationResult(w, l, n, err)
}

func (s *Server) restoreLocations(w http.ResponseWriter, r *http.Request) {
	var b locationBody
	if !decode(w, r, &b) {
		return
	}
	l := s.locator()
	n, err := l.Restore(r.Context(), uid(r), b.IDs)
	s.locationResult(w, l, n, err)
}

func (s *Server) searchPlaces(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if s.Scanner == nil || s.Scanner.Geocoder() == nil {
		writeErr(w, http.StatusServiceUnavailable, "place names are still loading")
		return
	}
	if len(q) > 100 {
		writeErr(w, http.StatusBadRequest, "query too long")
		return
	}
	writeJSON(w, http.StatusOK, s.Scanner.Geocoder().Search(q, 10))
}
