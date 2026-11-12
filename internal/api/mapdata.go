package api

import (
	"errors"
	"math"
	"net/http"

	"memories/internal/library"
	"memories/internal/trips"
)

func (s *Server) mapRoutes(mux *http.ServeMux) {
	authed := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.Auth.Require(h)) }
	authed("GET /api/v1/map/points", s.mapPoints)
	authed("GET /api/v1/trips", s.listTrips)
	authed("PATCH /api/v1/trips/{id}", s.renameTrip)
	authed("DELETE /api/v1/trips/{id}", s.hideTrip)
	authed("POST /api/v1/trips/{id}/split", s.splitTrip)
	authed("POST /api/v1/trips/merge", s.mergeTrips)
	authed("POST /api/v1/trips/reset", s.resetTrips)
}

func (s *Server) tripParams() trips.Params {
	return trips.Params{TimeGap: s.Cfg.TripTimeGap, DistKm: s.Cfg.TripDistKm}
}

// mapPoints returns located items matching the gallery filters, oldest first
// (the trail order): items = [[id, lat, lon, taken_unix, local_day yyyymmdd,
// source 0=camera 1=estimate 2=by hand], ...]. without_location
// counts matching items that have no location.
func (s *Server) mapPoints(w http.ResponseWriter, r *http.Request) {
	f, ok := s.filterOr400(w, r)
	if !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT m.id, m.lat, m.lon, COALESCE(m.taken_at_utc, 0),
		CAST(replace(substr(COALESCE(m.taken_local, ''), 1, 10), '-', '') AS INTEGER),
		CASE m.gps_source WHEN 'interpolated' THEN 1 WHEN 'manual' THEN 2 ELSE 0 END `+mediaFrom+f.sql()+
		` AND m.lat IS NOT NULL AND m.lon IS NOT NULL ORDER BY m.taken_at_utc, m.id`, f.args...)
	if err != nil {
		s.internal(w, err)
		return
	}
	defer rows.Close()
	items := [][6]float64{}
	for rows.Next() {
		var id, t, day, src int64
		var lat, lon float64
		if err := rows.Scan(&id, &lat, &lon, &t, &day, &src); err != nil {
			s.internal(w, err)
			return
		}
		items = append(items, [6]float64{float64(id), round6(lat), round6(lon), float64(t), float64(day), float64(src)})
	}
	if err := rows.Err(); err != nil {
		s.internal(w, err)
		return
	}
	var without int
	if err := s.DB.QueryRowContext(r.Context(), `SELECT count(*) `+mediaFrom+f.sql()+` AND (m.lat IS NULL OR m.lon IS NULL)`, f.args...).Scan(&without); err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "without_location": without})
}

func round6(v float64) float64 { return math.Round(v*1e6) / 1e6 }

func (s *Server) tripErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, library.ErrTripNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, library.ErrTripInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		s.internal(w, err)
	}
}

func (s *Server) listTrips(w http.ResponseWriter, r *http.Request) {
	ts, err := library.ListTrips(r.Context(), s.DB, uid(r))
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ts)
}

func (s *Server) renameTrip(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := library.RenameTrip(r.Context(), s.DB, uid(r), id, body.Name); err != nil {
		s.tripErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) hideTrip(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := library.HideTrip(r.Context(), s.DB, uid(r), id); err != nil {
		s.tripErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) splitTrip(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		MediaID int64 `json:"media_id"`
	}
	if !decode(w, r, &body) {
		return
	}
	nid, err := library.SplitTrip(r.Context(), s.DB, uid(r), id, body.MediaID, s.tripParams())
	if err != nil {
		s.tripErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"id": nid})
}

func (s *Server) mergeTrips(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs []int64 `json:"ids"`
	}
	if !decode(w, r, &body) {
		return
	}
	if len(body.IDs) > 1000 {
		writeErr(w, http.StatusBadRequest, "too many trips")
		return
	}
	nid, err := library.MergeTrips(r.Context(), s.DB, uid(r), body.IDs, s.tripParams())
	if err != nil {
		s.tripErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"id": nid})
}

func (s *Server) resetTrips(w http.ResponseWriter, r *http.Request) {
	if err := library.ResetTrips(r.Context(), s.DB, uid(r), s.tripParams()); err != nil {
		s.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
