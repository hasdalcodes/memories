package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"memories/internal/tiles"
)

// TileService is what the API needs from the offline map (tiles.Service).
type TileService interface {
	Tile(ctx context.Context, source string, z uint8, x, y uint32) ([]byte, uint8, error)
	Sources() (*tiles.SourceInfo, []tiles.SourceInfo)
	BaseStatus(ctx context.Context) (*tiles.Region, error)
	QueueBase(ctx context.Context) (*tiles.Region, error)
	List(ctx context.Context) ([]tiles.Region, error)
	Suggest(ctx context.Context) ([]tiles.Suggestion, error)
	Estimate(ctx context.Context, n tiles.NewRegion) (tiles.Estimate, error)
	Approve(ctx context.Context, n tiles.NewRegion) (tiles.Region, error)
	Dismiss(ctx context.Context, n tiles.NewRegion) (tiles.Region, error)
	Update(ctx context.Context, id int64) (tiles.Region, error)
	Delete(ctx context.Context, id int64) error
}

func (s *Server) tileRoutes(mux *http.ServeMux) {
	authed := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.Auth.Require(s.needTiles(h))) }
	admin := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.Auth.RequireAdmin(s.needTiles(h))) }
	// Tiles reveal where photos were taken, so even they need a session.
	authed("GET /api/v1/tiles/sources", s.tileSources)
	authed("GET /api/v1/tiles/{source}/{z}/{x}/{y}", s.tile)
	admin("GET /api/v1/admin/tiles/regions", s.listRegions)
	admin("POST /api/v1/admin/tiles/regions", s.approveRegion)
	admin("POST /api/v1/admin/tiles/regions/{id}/update", s.updateRegion)
	admin("DELETE /api/v1/admin/tiles/regions/{id}", s.deleteRegion)
	admin("POST /api/v1/admin/tiles/dismissals", s.dismissRegion)
	admin("GET /api/v1/admin/tiles/suggestions", s.suggestRegions)
	admin("POST /api/v1/admin/tiles/estimate", s.estimateRegion)
	admin("POST /api/v1/admin/tiles/base", s.queueBase)
}

func (s *Server) needTiles(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Tiles == nil {
			writeErr(w, http.StatusServiceUnavailable, "maps are not available")
			return
		}
		h(w, r)
	}
}

// tileJSON is a TileJSON 3.0 document for MapLibre (and future clients).
type tileJSON struct {
	TileJSON     string     `json:"tilejson"`
	ID           string     `json:"id"`
	Tiles        []string   `json:"tiles"`
	MinZoom      int        `json:"minzoom"`
	MaxZoom      int        `json:"maxzoom"`
	Bounds       [4]float64 `json:"bounds"`
	VectorLayers any        `json:"vector_layers,omitempty"`
	Attribution  string     `json:"attribution,omitempty"`
}

func (s *Server) origin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || s.Cfg.SecureCookies {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *Server) toTileJSON(r *http.Request, in tiles.SourceInfo) tileJSON {
	tj := tileJSON{
		TileJSON: "3.0.0", ID: in.ID, MinZoom: in.MinZoom, MaxZoom: in.MaxZoom, Bounds: in.Bounds, Attribution: in.Attribution,
		Tiles: []string{fmt.Sprintf("%s/api/v1/tiles/%s/{z}/{x}/{y}.mvt?v=%s", s.origin(r), in.ID, in.Version)},
	}
	if len(in.VectorLayers) > 0 {
		tj.VectorLayers = in.VectorLayers
	}
	return tj
}

func (s *Server) tileSources(w http.ResponseWriter, r *http.Request) {
	base, detail := s.Tiles.Sources()
	out := struct {
		Base       *tileJSON     `json:"base"`
		Detail     []tileJSON    `json:"detail"`
		BaseStatus *tiles.Region `json:"base_status"`
	}{Detail: []tileJSON{}}
	if base != nil {
		tj := s.toTileJSON(r, *base)
		out.Base = &tj
	}
	for _, d := range detail {
		out.Detail = append(out.Detail, s.toTileJSON(r, d))
	}
	st, err := s.Tiles.BaseStatus(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	if st != nil {
		st.Circles = nil
	}
	out.BaseStatus = st
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) tile(w http.ResponseWriter, r *http.Request) {
	z, err1 := strconv.ParseUint(r.PathValue("z"), 10, 8)
	x, err2 := strconv.ParseUint(r.PathValue("x"), 10, 32)
	y, err3 := strconv.ParseUint(strings.TrimSuffix(r.PathValue("y"), ".mvt"), 10, 32)
	if err1 != nil || err2 != nil || err3 != nil || z > 22 {
		writeErr(w, http.StatusBadRequest, "invalid tile coordinates")
		return
	}
	data, comp, err := s.Tiles.Tile(r.Context(), r.PathValue("source"), uint8(z), uint32(x), uint32(y))
	if err != nil {
		s.internal(w, err)
		return
	}
	h := w.Header()
	if r.URL.Query().Has("v") {
		// The version in the URL changes whenever the archive does.
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "private, no-cache")
	}
	if data == nil {
		w.WriteHeader(http.StatusNoContent) // empty tile: nothing mapped here
		return
	}
	h.Set("Content-Type", "application/vnd.mapbox-vector-tile")
	if comp == tiles.CompGzip && acceptsGzip(r) {
		h.Set("Content-Encoding", "gzip")
	} else if comp != tiles.CompNone && comp != tiles.CompUnknown {
		if data, err = tiles.Decompress(data, comp); err != nil {
			s.internal(w, err)
			return
		}
	}
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.Write(data)
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		enc, q, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(enc), "gzip") && strings.ReplaceAll(q, " ", "") != "q=0" {
			return true
		}
	}
	return false
}

func (s *Server) listRegions(w http.ResponseWriter, r *http.Request) {
	rs, err := s.Tiles.List(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rs)
}

func (s *Server) suggestRegions(w http.ResponseWriter, r *http.Request) {
	sg, err := s.Tiles.Suggest(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sg)
}

// regionErr maps service errors to HTTP statuses.
func (s *Server) regionErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, tiles.ErrInvalid), errors.Is(err, tiles.ErrTooBig):
		writeErr(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), "tiles: "))
	case errors.Is(err, tiles.ErrNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, tiles.ErrBusy):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		s.internal(w, err)
	}
}

func (s *Server) estimateRegion(w http.ResponseWriter, r *http.Request) {
	var n tiles.NewRegion
	if !decode(w, r, &n) {
		return
	}
	est, err := s.Tiles.Estimate(r.Context(), n)
	if err != nil && !errors.Is(err, tiles.ErrInvalid) && !errors.Is(err, tiles.ErrTooBig) {
		s.Log.Warn("tiles: estimate", "err", err)
		writeErr(w, http.StatusBadGateway, "could not reach the map server: "+err.Error())
		return
	}
	if err != nil {
		s.regionErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, est)
}

func (s *Server) approveRegion(w http.ResponseWriter, r *http.Request) {
	var n tiles.NewRegion
	if !decode(w, r, &n) {
		return
	}
	reg, err := s.Tiles.Approve(r.Context(), n)
	if err != nil {
		s.regionErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, reg)
}

func (s *Server) dismissRegion(w http.ResponseWriter, r *http.Request) {
	var n tiles.NewRegion
	if !decode(w, r, &n) {
		return
	}
	reg, err := s.Tiles.Dismiss(r.Context(), n)
	if err != nil {
		s.regionErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, reg)
}

func (s *Server) updateRegion(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	reg, err := s.Tiles.Update(r.Context(), id)
	if err != nil {
		s.regionErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, reg)
}

func (s *Server) deleteRegion(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.Tiles.Delete(r.Context(), id); err != nil {
		s.regionErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) queueBase(w http.ResponseWriter, r *http.Request) {
	reg, err := s.Tiles.QueueBase(r.Context())
	if err != nil {
		s.regionErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, reg)
}
