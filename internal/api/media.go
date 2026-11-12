package api

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"runtime"

	"memories/internal/jobs"
	"memories/internal/library"
	"memories/internal/media"
)

// Thumbnailer renders and locates thumbnails (thumbs.Service; faked in tests).
type Thumbnailer interface {
	library.Renderer
	ThumbPath(id int64, size string) (string, bool)
}

func (s *Server) mediaRoutes(mux *routeMux) {
	authed := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.Auth.Require(h)) }
	authed("GET /api/v1/media/{id}/thumb", s.thumb)
	authed("GET /api/v1/media/{id}/original", s.original)
	authed("GET /api/v1/media/{id}/play", s.play)
	authed("POST /api/v1/media/{id}/transcode", s.startTranscode)
	authed("GET /api/v1/media/{id}/transcoded", s.transcoded)
}

// item resolves {id} for the current user, writing 404/500 itself on failure.
func (s *Server) item(w http.ResponseWriter, r *http.Request) (media.Item, bool) {
	id, ok := pathID(w, r)
	if !ok {
		return media.Item{}, false
	}
	it, err := media.Lookup(r.Context(), s.DB, uid(r), id)
	if errors.Is(err, media.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not found")
		return it, false
	}
	if err != nil {
		s.internal(w, err)
		return it, false
	}
	return it, true
}

func (s *Server) thumb(w http.ResponseWriter, r *http.Request) {
	it, ok := s.item(w, r)
	if !ok {
		return
	}
	size := r.URL.Query().Get("size")
	if size == "" {
		size = "s"
	}
	p, ok := s.Thumbs.ThumbPath(it.ID, size)
	if !ok {
		writeErr(w, http.StatusBadRequest, "size must be s or m")
		return
	}
	etag := fmt.Sprintf(`"%d-%d-%s"`, it.ID, it.Mtime, size)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if _, err := os.Stat(p); err != nil {
		var status string
		s.DB.QueryRowContext(r.Context(), `SELECT thumb_status FROM media WHERE id=?`, it.ID).Scan(&status)
		if status == "error" { // known-bad file: don't re-run an expensive failing render per request
			writeErr(w, http.StatusNotFound, "no thumbnail")
			return
		}
		if err := s.renderNow(r.Context(), it); err != nil {
			writeErr(w, http.StatusNotFound, "no thumbnail")
			return
		}
	}
	w.Header().Set("Content-Type", "image/webp")
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, p)
}

// renderNow renders on demand (e.g. a thumbnail requested before the
// background job reached it), bounded so a burst of requests can't fork
// unlimited ffmpeg/libvips work.
func (s *Server) renderNow(ctx context.Context, it media.Item) error {
	s.renderOnce.Do(func() { s.renderSem = make(chan struct{}, runtime.NumCPU()) })
	select {
	case s.renderSem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.renderSem }()
	err := s.Thumbs.Render(ctx, library.ThumbItem{ID: it.ID, Path: it.Path, Kind: it.Kind, Mime: it.Mime, Duration: it.Duration})
	status := "ok"
	if err != nil {
		status = "error"
	}
	s.DB.ExecContext(ctx, `UPDATE media SET thumb_status=? WHERE id=?`, status, it.ID)
	return err
}

func (s *Server) original(w http.ResponseWriter, r *http.Request) {
	it, ok := s.item(w, r)
	if !ok {
		return
	}
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filepath.Base(it.Path)}))
	}
	if err := media.ServeFile(w, r, it.Path, it.Mime); err != nil {
		writeErr(w, http.StatusNotFound, "original file not accessible")
	}
}

// play tells the client how to play a video: "direct" (use the original),
// "try" (original may not play in every browser: fall back to transcode on
// error), or "transcode".
func (s *Server) play(w http.ResponseWriter, r *http.Request) {
	it, ok := s.item(w, r)
	if !ok {
		return
	}
	if it.Kind != "video" {
		writeErr(w, http.StatusBadRequest, "not a video")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":            media.PlaybackFor(it.Mime, it.VideoCodec, it.AudioCodec),
		"original_url":    fmt.Sprintf("/api/v1/media/%d/original", it.ID),
		"transcoded_url":  fmt.Sprintf("/api/v1/media/%d/transcoded", it.ID),
		"transcode_ready": s.Transcoder.Ready(it),
	})
}

func (s *Server) startTranscode(w http.ResponseWriter, r *http.Request) {
	it, ok := s.item(w, r)
	if !ok {
		return
	}
	if it.Kind != "video" {
		writeErr(w, http.StatusBadRequest, "not a video")
		return
	}
	if s.Transcoder.Ready(it) {
		writeJSON(w, http.StatusOK, map[string]any{"ready": true})
		return
	}
	jobID, err := s.Jobs.Start(uid(r), "transcode", fmt.Sprintf("transcode:%d:%d", it.ID, it.Mtime),
		func(ctx context.Context, _ jobs.Progress) error { return s.Transcoder.Run(ctx, it) })
	if err != nil && !errors.Is(err, jobs.ErrBusy) {
		s.internal(w, err)
		return
	}
	// ErrBusy: someone already started it; hand back the same job to poll.
	writeJSON(w, http.StatusAccepted, map[string]any{"ready": false, "job_id": jobID})
}

func (s *Server) transcoded(w http.ResponseWriter, r *http.Request) {
	it, ok := s.item(w, r)
	if !ok {
		return
	}
	if !s.Transcoder.Ready(it) {
		writeErr(w, http.StatusNotFound, "not transcoded yet; POST .../transcode first")
		return
	}
	if err := media.ServeFile(w, r, s.Transcoder.Path(it), "video/mp4"); err != nil {
		s.internal(w, err)
	}
}
