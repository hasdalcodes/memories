package api

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"memories/internal/library"
	"memories/internal/plugins"
)

func (s *Server) pluginRoutes(mux *routeMux) {
	authed := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.Auth.Require(h)) }
	admin := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.Auth.RequireAdmin(h)) }
	authed("GET /api/v1/modules", s.listModules)
	mux.Handle("/api/v1/modules/{name}/", s.Auth.Require(http.HandlerFunc(s.moduleAPI)))
	mux.HandleFunc("GET /m/{name}/{file...}", s.moduleAsset)
	admin("GET /api/v1/admin/plugins", s.listPlugins)
	admin("PUT /api/v1/admin/plugins/{file}", s.setPlugin)
}

// PluginServices are the core parts handed to plugins; coreRO is a
// read-only handle on the database (s.DB when nil).
func (s *Server) PluginServices(coreRO *sql.DB) *plugins.Services {
	if coreRO == nil {
		coreRO = s.DB
	}
	if s.Meta == nil {
		s.Meta = library.NewMetaWriter(s.DB, s.Log)
	}
	return &plugins.Services{
		CoreDB: coreRO, DB: s.DB, Files: s.files(), Thumbs: s.Thumbs, Jobs: s.Jobs,
		RenderGate: func(ctx context.Context) (func(), error) {
			s.renderGate()
			return func() { <-s.renderSem }, nil
		},
	}
}

type moduleInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Label   string `json:"label,omitempty"`
	Entry   string `json:"entry,omitempty"` // URL of the page's ES module
	API     string `json:"api"`
}

func (s *Server) listModules(w http.ResponseWriter, r *http.Request) {
	out := []moduleInfo{}
	if s.Plugins != nil {
		for _, l := range s.Plugins.Running() {
			name := l.Module.Name()
			mi := moduleInfo{Name: name, Version: l.Module.Version(), API: "/api/v1/modules/" + name}
			if l.UI != nil {
				mi.Label, mi.Entry = l.UI.Label, "/m/"+name+"/"+l.UI.Entry
			}
			out = append(out, mi)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) running(name string) (*plugins.Loaded, bool) {
	if s.Plugins == nil {
		return nil, false
	}
	return s.Plugins.Get(name)
}

func (s *Server) moduleAPI(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	l, ok := s.running(name)
	if !ok || l.Routes == nil {
		writeErr(w, http.StatusNotFound, "no such module")
		return
	}
	http.StripPrefix("/api/v1/modules/"+name, l.Routes).ServeHTTP(w, r)
}

func (s *Server) moduleAsset(w http.ResponseWriter, r *http.Request) {
	l, ok := s.running(r.PathValue("name"))
	file := path.Clean("/" + r.PathValue("file"))[1:]
	if !ok || l.UI == nil || file == "" || strings.HasPrefix(file, ".") {
		http.NotFound(w, r)
		return
	}
	if _, err := fs.Stat(l.UI.Assets, file); err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-cache") // revalidate: plugins change on restart
	http.ServeFileFS(w, r, l.UI.Assets, file)
}

func (s *Server) listPlugins(w http.ResponseWriter, r *http.Request) {
	out := []plugins.Status{}
	if s.Plugins != nil {
		out = s.Plugins.List()
	}
	dir := ""
	if s.Plugins != nil {
		dir = s.Plugins.Dir
	}
	writeJSON(w, http.StatusOK, map[string]any{"dir": dir, "plugins": out})
}

func (s *Server) setPlugin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if !decode(w, r, &body) {
		return
	}
	if s.Plugins == nil {
		writeErr(w, http.StatusNotFound, "no such plugin file")
		return
	}
	st, err := s.Plugins.SetEnabled(r.Context(), r.PathValue("file"), body.Enabled)
	if errors.Is(err, plugins.ErrUnknown) {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}
