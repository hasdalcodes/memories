// Package plugins finds, loads and serves native Go plugins (pkg/pluginapi).
// Go cannot unload a plugin, so enabling or disabling one takes effect at
// the next start.
package plugins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"plugin"
	"regexp"
	"sort"
	"strings"
	"sync"

	"memories/internal/db"
	"memories/pkg/pluginapi"
)

// Plugin states shown on the admin page.
const (
	StateLoaded   = "loaded"
	StateDisabled = "disabled"
	StateFailed   = "failed"
)

// Status is one .so file on the admin page.
type Status struct {
	File    string `json:"file"`
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
	Label   string `json:"label,omitempty"`
	Enabled bool   `json:"enabled"`
	State   string `json:"state"`
	Error   string `json:"error,omitempty"`
	// Restart: the switch was changed since the server started.
	Restart bool `json:"restart"`
}

// Loaded is a running plugin.
type Loaded struct {
	File   string
	Module pluginapi.Module
	Routes http.Handler
	UI     *pluginapi.UI
	store  *sql.DB
}

// Manager loads the enabled plugins of Dir at start.
type Manager struct {
	Dir      string
	DataDir  string // plugin stores go to DataDir/plugins/<name>.db
	CacheDir string // plugin caches go to CacheDir/plugins/<name>/
	DB       *sql.DB
	Log      *slog.Logger
	Services *Services
	// Open loads one file (plugin.Open by default; replaced in tests).
	Open func(path string) (pluginapi.Module, error)

	mu       sync.Mutex
	statuses map[string]*Status // by file
	loaded   map[string]*Loaded // by module name
	started  map[string]bool    // enabled state at start, by file
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// OpenPlugin opens a .so and returns its exported Module.
func OpenPlugin(path string) (mod pluginapi.Module, err error) {
	p, err := plugin.Open(path)
	if err != nil {
		return nil, err
	}
	sym, err := p.Lookup("Module")
	if err != nil {
		return nil, errors.New("no exported Module variable")
	}
	m, ok := sym.(*pluginapi.Module)
	if !ok || *m == nil {
		return nil, fmt.Errorf("Module has type %T, want pluginapi.Module", sym)
	}
	return *m, nil
}

// Load finds the .so files, records new ones (disabled), and initialises
// the enabled ones. A plugin that fails is reported and skipped.
func (m *Manager) Load(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.statuses, m.loaded, m.started = map[string]*Status{}, map[string]*Loaded{}, map[string]bool{}
	if m.Open == nil {
		m.Open = OpenPlugin
	}
	files, err := filepath.Glob(filepath.Join(m.Dir, "*.so"))
	if err != nil {
		return err
	}
	sort.Strings(files)
	for _, path := range files {
		file := filepath.Base(path)
		if _, err := m.DB.ExecContext(ctx, `INSERT OR IGNORE INTO plugins(file) VALUES (?)`, file); err != nil {
			return err
		}
		st := &Status{File: file, State: StateDisabled}
		var name, version sql.NullString
		if err := m.DB.QueryRowContext(ctx, `SELECT enabled, name, version FROM plugins WHERE file=?`, file).
			Scan(&st.Enabled, &name, &version); err != nil {
			return err
		}
		st.Name, st.Version = name.String, version.String
		m.statuses[file] = st
		m.started[file] = st.Enabled
		if !st.Enabled {
			continue
		}
		l, err := m.start(ctx, path)
		if err != nil {
			st.State, st.Error = StateFailed, err.Error()
			m.Log.Error("plugin failed to load", "file", file, "err", err)
			continue
		}
		st.State, st.Name, st.Version = StateLoaded, l.Module.Name(), l.Module.Version()
		if l.UI != nil {
			st.Label = l.UI.Label
		}
		m.DB.ExecContext(ctx, `UPDATE plugins SET name=?, version=? WHERE file=?`, st.Name, st.Version, file)
		m.loaded[st.Name] = l
		m.Log.Info("plugin loaded", "file", file, "name", st.Name, "version", st.Version)
	}
	return nil
}

func (m *Manager) start(ctx context.Context, path string) (l *Loaded, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	mod, err := m.Open(path)
	if err != nil {
		return nil, err
	}
	if v := mod.APIVersion(); v != pluginapi.APIVersion {
		return nil, fmt.Errorf("built for plugin API %d, this server has %d; rebuild it with scripts/build.sh", v, pluginapi.APIVersion)
	}
	name := mod.Name()
	if !nameRE.MatchString(name) {
		return nil, fmt.Errorf("invalid name %q", name)
	}
	if _, dup := m.loaded[name]; dup {
		return nil, fmt.Errorf("another plugin is already called %q", name)
	}
	store, err := db.OpenPlain(filepath.Join(m.DataDir, "plugins", name+".db"))
	if err != nil {
		return nil, err
	}
	cache := filepath.Join(m.CacheDir, "plugins", name)
	if err := os.MkdirAll(cache, 0o755); err != nil {
		store.Close()
		return nil, err
	}
	h := &host{s: m.Services, log: m.Log.With("plugin", name), cache: cache, store: store}
	if err := mod.Init(ctx, h); err != nil {
		store.Close()
		return nil, fmt.Errorf("init: %w", err)
	}
	l = &Loaded{File: filepath.Base(path), Module: mod, Routes: mod.Routes(), UI: mod.UI(), store: store}
	if l.UI != nil && (l.UI.Assets == nil || l.UI.Entry == "" || strings.Contains(l.UI.Entry, "..")) {
		l.UI = nil
	}
	return l, nil
}

// List returns every plugin file with its state.
func (m *Manager) List() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Status, 0, len(m.statuses))
	for _, st := range m.statuses {
		s := *st
		s.Restart = s.Enabled != m.started[s.File]
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].File < out[j].File })
	return out
}

var ErrUnknown = errors.New("no such plugin file")

// SetEnabled switches a plugin on or off for the next start.
func (m *Manager) SetEnabled(ctx context.Context, file string, on bool) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.statuses[file]
	if !ok {
		return Status{}, ErrUnknown
	}
	if _, err := m.DB.ExecContext(ctx, `UPDATE plugins SET enabled=? WHERE file=?`, on, file); err != nil {
		return Status{}, err
	}
	st.Enabled = on
	s := *st
	s.Restart = on != m.started[file]
	return s, nil
}

// Get returns a running plugin by name.
func (m *Manager) Get(name string) (*Loaded, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.loaded[name]
	return l, ok
}

// Running lists the running plugins by name.
func (m *Manager) Running() []*Loaded {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Loaded, 0, len(m.loaded))
	for _, l := range m.loaded {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Module.Name() < out[j].Module.Name() })
	return out
}

// Close stops every plugin.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, l := range m.loaded {
		if err := l.Module.Close(); err != nil {
			m.Log.Warn("plugin close", "name", l.Module.Name(), "err", err)
		}
		l.store.Close()
	}
	m.loaded = map[string]*Loaded{}
}
