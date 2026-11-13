package api

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"memories/internal/edit"
	"memories/internal/library"
	"memories/internal/media"
)

// File operations (move, rename, delete, edited copies), metadata changes,
// the trash and the history. Every change has a preview endpoint that
// changes nothing, and returns an "op" id that /history/{op}/undo reverts.
func (s *Server) fileRoutes(mux *routeMux) {
	authed := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.Auth.Require(h)) }
	authed("POST /api/v1/files/move/preview", s.moveFiles(true))
	authed("POST /api/v1/files/move", s.moveFiles(false))
	authed("POST /api/v1/files/rename/preview", s.renameFiles(true))
	authed("POST /api/v1/files/rename", s.renameFiles(false))
	authed("POST /api/v1/files/delete/preview", s.deleteFiles(true))
	authed("POST /api/v1/files/delete", s.deleteFiles(false))
	authed("GET /api/v1/roots/{id}/folders", s.rootFolders)
	authed("POST /api/v1/media/metadata/preview", s.updateMeta(true))
	authed("POST /api/v1/media/metadata", s.updateMeta(false))
	authed("GET /api/v1/media/{id}/edit/preview", s.editPreview)
	authed("POST /api/v1/media/{id}/edit", s.saveEdit)
	authed("GET /api/v1/history", s.history)
	authed("GET /api/v1/history/{id}/later", s.laterChanges)
	authed("POST /api/v1/history/{id}/undo", s.undo)
	authed("GET /api/v1/trash", s.trash)
	authed("POST /api/v1/trash/restore", s.restoreTrash)
	authed("POST /api/v1/trash/empty", s.emptyTrash)
	authed("GET /api/v1/metadata/status", s.metaStatus)
	authed("POST /api/v1/metadata/retry", s.metaRetry)
}

func (s *Server) files() *library.Files {
	f := &library.Files{DB: s.DB, Trips: s.tripParams(), Writer: s.Meta, OnPurge: s.purgeThumbs}
	if s.Scanner != nil {
		f.Index = s.Scanner.IndexOne
	}
	return f
}

func (s *Server) purgeThumbs(ids []int64) {
	if s.Thumbs == nil {
		return
	}
	for _, id := range ids {
		for _, size := range []string{"s", "m"} {
			if p, ok := s.Thumbs.ThumbPath(id, size); ok {
				os.Remove(p)
			}
		}
	}
}

func (s *Server) fileErr(w http.ResponseWriter, err error) {
	var lost *library.LostError
	switch {
	case errors.Is(err, library.ErrBatch), errors.Is(err, library.ErrBadTarget), errors.Is(err, library.ErrBadMeta),
		errors.Is(err, edit.ErrBadParams), errors.Is(err, library.ErrNotEditable):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, library.ErrNotFound), errors.Is(err, library.ErrOpNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	case errors.Is(err, library.ErrOpUndone), errors.As(err, &lost):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		s.internal(w, err)
	}
}

type planResponse struct {
	Op    int64             `json:"op,omitempty"`
	Items []library.Planned `json:"items"`
	Ready int               `json:"ready"`
}

func (s *Server) moveFiles(preview bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req library.MoveRequest
		if !decode(w, r, &req) {
			return
		}
		var p library.Plan
		var op int64
		var err error
		if preview {
			p, err = s.files().PreviewMove(r.Context(), uid(r), req)
		} else {
			op, p, err = s.files().Move(r.Context(), uid(r), req)
		}
		if err != nil {
			s.fileErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, planResponse{op, p.Items, p.Ready})
	}
}

func (s *Server) renameFiles(preview bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req library.RenameRequest
		if !decode(w, r, &req) {
			return
		}
		var p library.Plan
		var op int64
		var err error
		if preview {
			p, err = s.files().PreviewRename(r.Context(), uid(r), req)
		} else {
			op, p, err = s.files().Rename(r.Context(), uid(r), req)
		}
		if err != nil {
			s.fileErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, planResponse{op, p.Items, p.Ready})
	}
}

func (s *Server) deleteFiles(preview bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			IDs []int64 `json:"ids"`
		}
		if !decode(w, r, &b) {
			return
		}
		var p library.Plan
		var op int64
		var err error
		if preview {
			p, err = s.files().PreviewDelete(r.Context(), uid(r), b.IDs)
		} else {
			op, p, err = s.files().Delete(r.Context(), uid(r), b.IDs)
		}
		if err != nil {
			s.fileErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, planResponse{op, p.Items, p.Ready})
	}
}

// rootFolders lists the folders of a library root (for the move dialog),
// skipping hidden ones; at most 5000.
func (s *Server) rootFolders(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	root, err := s.Roots.Get(r.Context(), uid(r), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	out := []string{}
	filepath.WalkDir(root.Path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if p == root.Path {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") || len(out) >= 5000 {
			return fs.SkipDir
		}
		rel, _ := filepath.Rel(root.Path, p)
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(out)
	writeJSON(w, http.StatusOK, map[string]any{"folders": out, "writable": library.CanWrite(root.Path) == ""})
}

func (s *Server) updateMeta(preview bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req library.MetaRequest
		if !decode(w, r, &req) {
			return
		}
		var items []library.MetaPlanned
		var op int64
		var err error
		if preview {
			items, err = s.files().PreviewMeta(r.Context(), uid(r), req)
		} else {
			op, items, err = s.files().UpdateMeta(r.Context(), uid(r), req)
		}
		if err != nil {
			s.fileErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"op": op, "items": items})
	}
}

// editParams reads an edit from query parameters (for <img src> previews):
// rotate, flip_h, flip_v, straighten, crop=x,y,w,h, exposure, contrast,
// saturation, warmth, preset.
func editParams(r *http.Request) (edit.Params, error) {
	q := r.URL.Query()
	num := func(k string) float64 { v, _ := strconv.ParseFloat(q.Get(k), 64); return v }
	p := edit.Params{
		Rotate: int(num("rotate")), FlipH: q.Get("flip_h") == "1", FlipV: q.Get("flip_v") == "1",
		Straighten: num("straighten"), Exposure: num("exposure"), Contrast: num("contrast"),
		Saturation: num("saturation"), Warmth: num("warmth"), Preset: q.Get("preset"),
	}
	if c := q.Get("crop"); c != "" {
		parts := strings.Split(c, ",")
		if len(parts) != 4 {
			return p, edit.ErrBadParams
		}
		var v [4]float64
		for i, s := range parts {
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				return p, edit.ErrBadParams
			}
			v[i] = f
		}
		p.Crop = &edit.Rect{X: v[0], Y: v[1], W: v[2], H: v[3]}
	}
	return p, p.Validate()
}

// editable loads an owned photo for editing.
func (s *Server) editable(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	id, ok := pathID(w, r)
	if !ok {
		return "", "", false
	}
	var root, rel, kind, mime string
	err := s.DB.QueryRowContext(r.Context(), `SELECT rt.path, m.rel_path, m.kind, COALESCE(m.mime,'') FROM media m
		JOIN library_roots rt ON rt.id = m.root_id WHERE m.id = ? AND rt.owner_id = ? AND m.missing = 0`, id, uid(r)).
		Scan(&root, &rel, &kind, &mime)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not found")
		return "", "", false
	}
	if !edit.Editable(kind, mime) {
		writeErr(w, http.StatusBadRequest, "only photos can be edited")
		return "", "", false
	}
	return filepath.Join(root, filepath.FromSlash(rel)), mime, true
}

func (s *Server) editPreview(w http.ResponseWriter, r *http.Request) {
	p, err := editParams(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	path, mime, ok := s.editable(w, r)
	if !ok {
		return
	}
	size, _ := strconv.Atoi(r.URL.Query().Get("size"))
	if size <= 0 || size > 2048 {
		size = 1024
	}
	s.renderGate()
	defer func() { <-s.renderSem }()
	buf, err := edit.Preview(path, mime, p, size)
	if err != nil {
		s.internal(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Write(buf)
}

func (s *Server) saveEdit(w http.ResponseWriter, r *http.Request) {
	var p edit.Params
	if !decode(w, r, &p) {
		return
	}
	if err := p.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if p.Identity() {
		writeErr(w, http.StatusBadRequest, "nothing to save: the edit changes nothing")
		return
	}
	path, mime, ok := s.editable(w, r)
	if !ok {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	ext, outMime := edit.Output(mime, path)
	s.renderGate()
	op, newID, err := s.files().EditCopy(r.Context(), uid(r), id, ext, func(src, mime, dst string) error {
		return edit.Save(src, mime, p, dst, outMime)
	})
	<-s.renderSem
	if err != nil {
		s.fileErr(w, err)
		return
	}
	if it, err := media.Lookup(r.Context(), s.DB, uid(r), newID); err == nil {
		s.renderNow(r.Context(), it) // thumbnails right away
	}
	writeJSON(w, http.StatusOK, map[string]int64{"op": op, "media_id": newID})
}

// renderGate takes a slot of the shared render limit (release: <-s.renderSem).
func (s *Server) renderGate() {
	s.renderOnce.Do(func() { s.renderSem = make(chan struct{}, runtime.NumCPU()) })
	s.renderSem <- struct{}{}
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	ops, err := library.History(r.Context(), s.DB, uid(r), before, 50)
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ops)
}

func (s *Server) laterChanges(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	ops, err := library.LaterChanges(r.Context(), s.DB, uid(r), id)
	if err != nil {
		s.fileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ops)
}

func (s *Server) undo(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		WithLater bool `json:"with_later"`
	}
	if r.ContentLength != 0 && !decode(w, r, &body) {
		return
	}
	res, err := s.files().Undo(r.Context(), uid(r), id, body.WithLater)
	if errors.Is(err, library.ErrLaterChanges) {
		later, _ := library.LaterChanges(r.Context(), s.DB, uid(r), id)
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "later": later})
		return
	}
	if err != nil {
		s.fileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) trash(w http.ResponseWriter, r *http.Request) {
	items, total, err := library.Trash(r.Context(), s.DB, uid(r))
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "bytes": total})
}

// optionalIDs reads {"ids": [...]}; no body or no ids means "all".
func optionalIDs(w http.ResponseWriter, r *http.Request) ([]int64, bool) {
	if r.ContentLength == 0 {
		return nil, true
	}
	var b struct {
		IDs []int64 `json:"ids"`
	}
	if !decode(w, r, &b) {
		return nil, false
	}
	return b.IDs, true
}

func (s *Server) restoreTrash(w http.ResponseWriter, r *http.Request) {
	ids, ok := optionalIDs(w, r)
	if !ok {
		return
	}
	op, problems, err := s.files().Restore(r.Context(), uid(r), ids)
	if err != nil {
		s.fileErr(w, err)
		return
	}
	if problems == nil {
		problems = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"op": op, "problems": problems})
}

func (s *Server) emptyTrash(w http.ResponseWriter, r *http.Request) {
	ids, ok := optionalIDs(w, r)
	if !ok {
		return
	}
	n, freed, err := s.files().EmptyTrash(r.Context(), uid(r), ids)
	if err != nil {
		s.fileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"deleted": int64(n), "bytes": freed})
}

func (s *Server) metaStatus(w http.ResponseWriter, r *http.Request) {
	pending, failed, err := library.MetaStatus(r.Context(), s.DB, uid(r))
	if err != nil {
		s.internal(w, err)
		return
	}
	resp := map[string]any{"pending": pending, "failed": failed, "failures": []library.MetaFailure{}}
	if failed > 0 {
		if resp["failures"], err = library.MetaFailures(r.Context(), s.DB, uid(r)); err != nil {
			s.internal(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) metaRetry(w http.ResponseWriter, r *http.Request) {
	n, err := s.Meta.Retry(r.Context(), uid(r))
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"queued": n})
}
