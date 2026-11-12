package api

import (
	_ "embed"
	"net/http"
	"strings"
)

// routeMux is an http.ServeMux that remembers its patterns, so tests can
// check that every API route is documented in openapi.yaml.
type routeMux struct {
	*http.ServeMux
	patterns []string
}

func (m *routeMux) Handle(pattern string, h http.Handler) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.Handle(pattern, h)
}

func (m *routeMux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	m.Handle(pattern, http.HandlerFunc(h))
}

// apiRoutes returns the "METHOD /api/v1/..." patterns registered on m.
func (m *routeMux) apiRoutes() []string {
	var out []string
	for _, p := range m.patterns {
		if method, path, ok := strings.Cut(p, " "); ok && method != "" && strings.HasPrefix(path, "/api/v1/") {
			out = append(out, p)
		}
	}
	return out
}

//go:embed openapi.yaml
var openAPISpec []byte

func serveOpenAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.Write(openAPISpec)
}
