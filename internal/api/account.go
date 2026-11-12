package api

import (
	"errors"
	"net/http"
	"strings"

	"memories/internal/auth"
)

// Account: API tokens and password changes.
//
// Apps log in with POST /auth/token (email + password + device name) and
// send "Authorization: Bearer <token>" afterwards. Tokens can also be made
// by hand (POST /tokens). Tokens have full access except admin actions and
// expire after 90 days without use.
func (s *Server) accountRoutes(mux *routeMux) {
	authed := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.Auth.Require(h)) }
	mux.HandleFunc("POST /api/v1/auth/token", s.appLogin)
	authed("POST /api/v1/auth/password", s.changePassword)
	authed("GET /api/v1/tokens", s.listTokens)
	authed("POST /api/v1/tokens", s.createToken)
	authed("DELETE /api/v1/tokens/{id}", s.revokeToken)
}

type tokenResponse struct {
	Token string     `json:"token"` // shown once
	Info  auth.Token `json:"info"`
	User  *auth.User `json:"user,omitempty"`
}

func (s *Server) appLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		Device   string `json:"device"` // e.g. "Anna's phone"; shown in Settings
	}
	if !decode(w, r, &body) {
		return
	}
	u, err := s.Auth.CheckPassword(r.Context(), body.Email, body.Password)
	if errors.Is(err, auth.ErrInvalidCredentials) {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	device := strings.TrimSpace(body.Device)
	if device == "" {
		device = "App"
	}
	info, tok, err := s.Auth.CreateToken(r.Context(), u.ID, device, "app")
	if s.tokenErr(w, err) {
		return
	}
	writeJSON(w, http.StatusCreated, tokenResponse{Token: tok, Info: info, User: &u})
}

func (s *Server) tokenErr(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, auth.ErrTokenName), errors.Is(err, auth.ErrTooManyTokens):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, auth.ErrTokenNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	default:
		s.internal(w, err)
	}
	return true
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	list, err := s.Auth.ListTokens(r.Context(), uid(r))
	if s.tokenErr(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &body) {
		return
	}
	info, tok, err := s.Auth.CreateToken(r.Context(), uid(r), body.Name, "manual")
	if s.tokenErr(w, err) {
		return
	}
	writeJSON(w, http.StatusCreated, tokenResponse{Token: tok, Info: info})
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if s.tokenErr(w, s.Auth.RevokeToken(r.Context(), uid(r), id)) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// changePassword ends every session (this one too) and revokes all tokens.
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !decode(w, r, &body) {
		return
	}
	err := s.Auth.ChangePassword(r.Context(), uid(r), body.Current, body.New)
	switch {
	case errors.Is(err, auth.ErrInvalidCredentials):
		writeErr(w, http.StatusBadRequest, "current password is wrong")
		return
	case errors.Is(err, auth.ErrWeakPassword):
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		s.internal(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: auth.CookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	w.WriteHeader(http.StatusNoContent)
}
