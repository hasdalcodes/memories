// Package pluginapi defines the contract between the memories core and its
// runtime modules (native Go plugins, loaded with plugin.Open in a later phase).
//
// A plugin is built with `go build -buildmode=plugin` using the SAME Go
// toolchain and module versions as the core, and must export:
//
//	var Module pluginapi.Module
package pluginapi

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
)

// APIVersion is bumped on any incompatible change to this package.
const APIVersion = 1

// Host is what the core exposes to a module.
type Host interface {
	DB() *sql.DB
	Logger() *slog.Logger
	// CacheDir returns a private, writable directory for this module.
	CacheDir() string
	// CurrentUser returns the authenticated user ID for a request routed to the module.
	CurrentUser(r *http.Request) (int64, bool)
}

// Module is implemented by every plugin.
type Module interface {
	Name() string
	APIVersion() int
	Init(ctx context.Context, h Host) error
	// Routes are mounted under /api/v1/modules/{Name}/ and require login.
	Routes() http.Handler
	Close() error
}
