// Package pluginapi defines the contract between the memories core and its
// runtime modules (native Go plugins loaded with plugin.Open).
//
// A plugin is a `package main` built with `go build -buildmode=plugin`
// using the SAME Go toolchain, build flags and module versions as the core
// (scripts/build.sh does this), and must export:
//
//	var Module pluginapi.Module = ...
//
// Plugins never change the library directly: they read through Host (and a
// read-only handle on the core database) and change things through Host
// calls, so history, undo and metadata writing keep working.
package pluginapi

import (
	"context"
	"database/sql"
	"image"
	"io/fs"
	"log/slog"
	"net/http"
)

// APIVersion is bumped on any incompatible change to this package. The core
// refuses plugins reporting another version.
const APIVersion = 2

// Module is implemented by every plugin.
type Module interface {
	// Name is a short identifier ([a-z0-9-]); it names the routes
	// (/api/v1/modules/{Name}/), the web page (#/m/{Name}) and the data file.
	Name() string
	Version() string
	APIVersion() int
	Init(ctx context.Context, h Host) error
	// Routes are mounted under /api/v1/modules/{Name}/ (the prefix is
	// stripped) and require a signed-in user. nil for none.
	Routes() http.Handler
	// UI describes the plugin's web page, or nil for none.
	UI() *UI
	Close() error
}

// UI is a page in the web app. The core adds a nav link and, on #/m/{Name},
// imports Entry from Assets (served at /m/{Name}/) and calls its exported
// `render(el, ctx)`, which may return {destroy()}. ctx carries
// {user, parts, params, navigate, api} where api is the plugin's base URL.
type UI struct {
	Label  string // nav link text
	Assets fs.FS
	Entry  string // e.g. "app.js"
}

// JobFunc is a background task; progress takes a fraction in [0,1].
type JobFunc func(ctx context.Context, progress func(float64)) error

// Host is what the core exposes to a module.
type Host interface {
	Logger() *slog.Logger
	// CacheDir is a private, writable directory for this module.
	CacheDir() string
	// Store is the module's own SQLite database (<data>/plugins/<Name>.db);
	// the module creates and migrates its tables.
	Store() *sql.DB
	// CoreDB is a read-only handle on the core database.
	CoreDB() *sql.DB
	// CurrentUser returns the signed-in user of a request routed to the module.
	CurrentUser(r *http.Request) (int64, bool)

	// Media lists the user's items (never other users').
	Media(ctx context.Context, owner int64, q MediaQuery) ([]MediaInfo, error)
	// Thumbnail returns the item's small (256 px) thumbnail, rendering it
	// if needed.
	Thumbnail(ctx context.Context, owner, id int64) (image.Image, error)
	// StartJob runs fn in the background as a job the web app can follow at
	// /api/v1/jobs/{id}. A second job with the same key returns the running
	// job's id and ErrBusy.
	StartJob(owner int64, kind, key string, fn JobFunc) (int64, error)
	// RemoveDuplicates moves the Remove items of each set to the trash after
	// the Keep item takes over their tags, albums and missing details. It is
	// one entry in the user's history. DryRun only reports what would happen.
	RemoveDuplicates(ctx context.Context, owner int64, sets []DuplicateSet, dryRun bool) (RemoveResult, error)
}

// ErrBusy is returned (with the running job's id) by StartJob.
var ErrBusy = errBusy{}

type errBusy struct{}

func (errBusy) Error() string { return "a job with this key is already running" }

// MediaQuery filters Host.Media. Zero values mean "any".
type MediaQuery struct {
	Kind       string  // "photo" or "video"
	IDs        []int64 // only these
	CheckWrite bool    // fill MediaInfo.ReadOnly (one file system check per item)
}

// MediaInfo is one live (not trashed, not missing) item.
type MediaInfo struct {
	ID       int64  `json:"id"`
	RootID   int64  `json:"root_id"`
	RootName string `json:"root_name"`
	Path     string `json:"path"` // relative to the library folder, slash-separated
	Kind     string `json:"kind"`
	Mime     string `json:"mime"`
	Size     int64  `json:"size"`
	Mtime    int64  `json:"mtime"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	// TakenUTC is the capture time (unix seconds); 0 if unknown.
	TakenUTC      int64    `json:"taken_utc"`
	TakenLocal    string   `json:"taken_local"`
	DateSource    string   `json:"date_source"` // exif, filename, mtime, …
	DateUncertain bool     `json:"date_uncertain"`
	Lat           *float64 `json:"lat"`
	Lon           *float64 `json:"lon"`
	GPSSource     string   `json:"gps_source"` // exif, manual, …
	CameraMake    string   `json:"camera_make"`
	CameraModel   string   `json:"camera_model"`
	QuickHash     string   `json:"quick_hash"` // content hash of the file's head/tail and size
	// ReadOnly says why the file can't be moved or deleted ("" if it can);
	// only set with MediaQuery.CheckWrite.
	ReadOnly string `json:"read_only,omitempty"`
}

// DuplicateSet is one group to clean up.
type DuplicateSet struct {
	Keep   int64   `json:"keep"`
	Remove []int64 `json:"remove"`
}

// RemoveResult reports what RemoveDuplicates did (or would do).
type RemoveResult struct {
	Op      int64 `json:"op"` // history entry; 0 on a dry run or when nothing changed
	Removed int   `json:"removed"`
	Bytes   int64 `json:"bytes"`
	// Kept items that took over something, per kind of detail.
	Merged   Merged   `json:"merged"`
	Problems []string `json:"problems"`
}

type Merged struct {
	Tags     int `json:"tags"`
	Albums   int `json:"albums"`
	Location int `json:"location"`
	Date     int `json:"date"`
	Text     int `json:"text"`
}
