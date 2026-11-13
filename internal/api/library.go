package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"memories/internal/auth"
	"memories/internal/jobs"
	"memories/internal/library"
	"memories/internal/trips"
)

func (s *Server) libraryRoutes(mux *routeMux) {
	authed := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.Auth.Require(h)) }
	admin := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.Auth.RequireAdmin(h)) }
	authed("GET /api/v1/roots", s.listRoots)
	admin("POST /api/v1/roots", s.addRoot)
	admin("DELETE /api/v1/roots/{id}", s.removeRoot)
	admin("GET /api/v1/admin/users", s.listUsers)
	authed("POST /api/v1/roots/{id}/scan", s.scanRoot)
	authed("GET /api/v1/jobs/{id}", s.getJob)
}

func uid(r *http.Request) int64 {
	u, _ := auth.UserFrom(r.Context())
	return u.ID
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return 0, false
	}
	return id, true
}

// isAdmin: an admin in a browser session (API tokens never get admin rights).
func isAdmin(r *http.Request) bool {
	u, _ := auth.UserFrom(r.Context())
	return u.IsAdmin && !u.ViaToken
}

// rootFor returns a root the requester may act on: their own, or any for an admin.
func (s *Server) rootFor(r *http.Request, id int64) (library.Root, error) {
	if isAdmin(r) {
		return s.Roots.GetAny(r.Context(), id)
	}
	return s.Roots.Get(r.Context(), uid(r), id)
}

// listRoots: admins see every root (with owner); others see their own.
func (s *Server) listRoots(w http.ResponseWriter, r *http.Request) {
	var roots []library.Root
	var err error
	if isAdmin(r) {
		roots, err = s.Roots.ListAll(r.Context())
	} else {
		roots, err = s.Roots.List(r.Context(), uid(r))
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	for i := range roots {
		roots[i].Writable = library.CanWrite(roots[i].Path) == ""
	}
	writeJSON(w, http.StatusOK, roots)
}

func (s *Server) addRoot(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path    string `json:"path"`
		Name    string `json:"name"`
		OwnerID int64  `json:"owner_id"` // optional: assign to another user; defaults to the admin
	}
	if !decode(w, r, &body) {
		return
	}
	owner := uid(r)
	if body.OwnerID != 0 {
		ok, err := s.Auth.UserExists(r.Context(), body.OwnerID)
		if err != nil {
			s.internal(w, err)
			return
		}
		if !ok {
			writeErr(w, http.StatusBadRequest, "owner_id: no such user")
			return
		}
		owner = body.OwnerID
	}
	root, err := s.Roots.Add(r.Context(), owner, body.Path, body.Name)
	switch {
	case errors.Is(err, library.ErrRootExists), errors.Is(err, library.ErrRootOverlap):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, library.ErrNotAllowed):
		writeErr(w, http.StatusForbidden, err.Error())
	case err != nil:
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		writeJSON(w, http.StatusCreated, root)
	}
}

func (s *Server) removeRoot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.Roots.RemoveAny(r.Context(), id); errors.Is(err, library.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	} else if err != nil {
		s.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) scanRoot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	root, err := s.rootFor(r, id)
	owner := root.OwnerID // trips are recomputed for the root's owner
	if errors.Is(err, library.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	} else if err != nil {
		s.internal(w, err)
		return
	}
	params := trips.Params{TimeGap: s.Cfg.TripTimeGap, DistKm: s.Cfg.TripDistKm}
	jobID, err := s.Jobs.Start(uid(r), "scan", fmt.Sprintf("scan:root:%d", root.ID),
		func(ctx context.Context, progress jobs.Progress) error {
			// Progress: indexing is the first half, thumbnails the second.
			st, err := s.Scanner.Scan(ctx, root, func(f float64) { progress(f * 0.5) })
			if err != nil {
				return err
			}
			s.Log.Info("scan done", "root", root.Path, "seen", st.Seen, "added", st.Added,
				"updated", st.Updated, "missing", st.Missing, "errors", st.Errors)
			if _, err := library.RecomputeTrips(ctx, s.DB, owner, params); err != nil {
				return err
			}
			if s.Thumbs == nil {
				return nil
			}
			ok, failed, err := library.RenderPending(ctx, s.DB, owner, s.Thumbs, 0,
				func(f float64) { progress(0.5 + f*0.5) })
			s.Log.Info("thumbnails done", "root", root.Path, "ok", ok, "failed", failed)
			return err
		})
	if errors.Is(err, jobs.ErrBusy) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "scan already running", "job_id": jobID})
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]int64{"job_id": jobID})
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	j, err := s.Jobs.Get(uid(r), id)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	} else if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *Server) internal(w http.ResponseWriter, err error) {
	if s.Log != nil {
		s.Log.Error("internal error", "err", err)
	}
	writeErr(w, http.StatusInternalServerError, "internal error")
}

// listUsers (admin): needed to assign a library folder to a user.
func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	rows, err := s.DB.QueryContext(r.Context(), `SELECT id, email, is_admin FROM users ORDER BY email`)
	if err != nil {
		s.internal(w, err)
		return
	}
	defer rows.Close()
	out := []auth.User{}
	for rows.Next() {
		var u auth.User
		if err := rows.Scan(&u.ID, &u.Email, &u.IsAdmin); err != nil {
			s.internal(w, err)
			return
		}
		out = append(out, u)
	}
	writeJSON(w, http.StatusOK, out)
}
