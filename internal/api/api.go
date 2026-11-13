// Package api wires the REST endpoints under /api/v1.
package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"memories/internal/auth"
	"memories/internal/config"
	"memories/internal/jobs"
	"memories/internal/library"
	"memories/internal/media"
	"memories/internal/plugins"
)

type Server struct {
	Cfg        config.Config
	DB         *sql.DB
	Log        *slog.Logger
	Auth       *auth.Service
	Roots      *library.Roots
	Scanner    *library.Scanner
	Jobs       *jobs.Manager
	Thumbs     Thumbnailer
	Transcoder *media.Transcoder
	Tiles      TileService         // offline map; nil disables the map endpoints
	Meta       *library.MetaWriter // writes metadata into files; created by Handler when nil (then not running)
	Plugins    *plugins.Manager    // nil: no plugins
	Web        fs.FS               // static frontend

	routes     *routeMux // set by Handler; for the API docs test
	renderOnce sync.Once
	renderSem  chan struct{}
}

// Handler returns the root HTTP handler (API + static web).
func (s *Server) Handler() http.Handler {
	mux := &routeMux{ServeMux: http.NewServeMux()}
	s.routes = mux
	if s.Meta == nil {
		s.Meta = library.NewMetaWriter(s.DB, s.Log)
	}

	mux.HandleFunc("POST /api/v1/auth/register", s.register)
	mux.HandleFunc("POST /api/v1/auth/login", s.login)
	mux.HandleFunc("POST /api/v1/auth/logout", s.logout)
	mux.Handle("GET /api/v1/me", s.Auth.Require(http.HandlerFunc(s.me)))
	mux.HandleFunc("GET /api/v1/openapi.yaml", serveOpenAPI)
	s.libraryRoutes(mux)
	s.mediaRoutes(mux)
	s.galleryRoutes(mux)
	s.albumRoutes(mux)
	s.tileRoutes(mux)
	s.mapRoutes(mux)
	s.locationRoutes(mux)
	s.shareRoutes(mux)
	s.accountRoutes(mux)
	s.fileRoutes(mux)
	s.pluginRoutes(mux)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "not found")
	})
	if s.Web != nil {
		static := http.FileServerFS(s.Web)
		mux.Handle("/", static)
		// Vendored libraries, fonts and icons change only with an app upgrade.
		mux.Handle("/vendor/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=86400")
			static.ServeHTTP(w, r)
		}))
	}
	return securityHeaders(gzipMiddleware(mux))
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

type credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	if !s.Cfg.AllowSignup {
		writeErr(w, http.StatusForbidden, "signup disabled")
		return
	}
	var c credentials
	if !decode(w, r, &c) {
		return
	}
	u, err := s.Auth.Register(r.Context(), c.Email, c.Password)
	switch {
	case errors.Is(err, auth.ErrEmailTaken):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, auth.ErrInvalidEmail), errors.Is(err, auth.ErrWeakPassword):
		writeErr(w, http.StatusBadRequest, err.Error())
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal error")
	default:
		writeJSON(w, http.StatusCreated, u)
	}
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !decode(w, r, &c) {
		return
	}
	u, tok, err := s.Auth.Login(r.Context(), c.Email, c.Password)
	if errors.Is(err, auth.ErrInvalidCredentials) {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: auth.CookieName, Value: tok, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.Cfg.SecureCookies,
		Expires: time.Now().Add(s.Cfg.SessionTTL),
	})
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.CookieName); err == nil {
		s.Auth.Logout(r.Context(), c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: auth.CookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	writeJSON(w, http.StatusOK, u)
}
