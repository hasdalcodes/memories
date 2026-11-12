package api

import (
	"errors"
	"net/http"
	"strconv"

	"memories/internal/library"
)

// Sharing albums and trips with other accounts. Owners manage recipients
// under /albums/{id}/shares and /trips/{id}/shares; recipients list what
// they got under /shared and browse it with the usual list endpoints
// (/media/index, /media/days, /map/points ...) plus shared_album=ID or
// shared_trip=ID.
func (s *Server) shareRoutes(mux *routeMux) {
	authed := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.Auth.Require(h)) }
	for _, kind := range []string{library.KindAlbum, library.KindTrip} {
		base := "/api/v1/" + kind + "s/{id}/shares"
		authed("GET "+base, s.listRecipients(kind))
		authed("POST "+base, s.addRecipient(kind))
		authed("DELETE "+base+"/{user}", s.removeRecipient(kind))
	}
	authed("GET /api/v1/shared", s.sharedWithMe)
	authed("GET /api/v1/shared/{kind}/{id}", s.sharedInfo)
	authed("DELETE /api/v1/shared/{kind}/{id}", s.leaveShare)
}

func (s *Server) shareErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, library.ErrShareNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	case errors.Is(err, library.ErrNoSuchUser), errors.Is(err, library.ErrShareSelf):
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		s.internal(w, err)
	}
}

func (s *Server) listRecipients(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		rs, err := library.Recipients(r.Context(), s.DB, uid(r), kind, id)
		if err != nil {
			s.shareErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rs)
	}
}

func (s *Server) addRecipient(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		var body struct {
			Email string `json:"email"`
		}
		if !decode(w, r, &body) {
			return
		}
		rec, err := library.Share(r.Context(), s.DB, uid(r), kind, id, body.Email)
		if err != nil {
			s.shareErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rec)
	}
}

func (s *Server) removeRecipient(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		user, err := strconv.ParseInt(r.PathValue("user"), 10, 64)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid user id")
			return
		}
		if err := library.Unshare(r.Context(), s.DB, uid(r), kind, id, user); err != nil {
			s.shareErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) sharedWithMe(w http.ResponseWriter, r *http.Request) {
	list, err := library.SharedWithMe(r.Context(), s.DB, uid(r))
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// shareKind reads {kind} = album | trip.
func shareKind(w http.ResponseWriter, r *http.Request) (string, bool) {
	k := r.PathValue("kind")
	if k != library.KindAlbum && k != library.KindTrip {
		writeErr(w, http.StatusNotFound, "not found")
		return "", false
	}
	return k, true
}

func (s *Server) sharedInfo(w http.ResponseWriter, r *http.Request) {
	kind, ok := shareKind(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	x, err := library.SharedInfo(r.Context(), s.DB, uid(r), kind, id)
	if err != nil {
		s.shareErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, x)
}

func (s *Server) leaveShare(w http.ResponseWriter, r *http.Request) {
	kind, ok := shareKind(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := library.Leave(r.Context(), s.DB, uid(r), kind, id); err != nil {
		s.shareErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
