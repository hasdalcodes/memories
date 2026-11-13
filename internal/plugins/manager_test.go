package plugins

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"memories/internal/db"
	"memories/pkg/pluginapi"
)

type fakeMod struct {
	name    string
	api     int
	initErr bool
	panics  bool
	closed  bool
}

func (f *fakeMod) Name() string         { return f.name }
func (f *fakeMod) Version() string      { return "0.1" }
func (f *fakeMod) APIVersion() int      { return f.api }
func (f *fakeMod) Routes() http.Handler { return nil }
func (f *fakeMod) UI() *pluginapi.UI    { return nil }
func (f *fakeMod) Close() error         { f.closed = true; return nil }
func (f *fakeMod) Init(ctx context.Context, h pluginapi.Host) error {
	if f.panics {
		panic("boom")
	}
	if f.initErr {
		return io.ErrUnexpectedEOF
	}
	// The store is usable.
	_, err := h.Store().Exec(`CREATE TABLE IF NOT EXISTS x (a)`)
	return err
}

func TestLoad(t *testing.T) {
	d, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	dir := t.TempDir()
	mods := map[string]*fakeMod{
		"a.so":     {name: "alpha", api: pluginapi.APIVersion},
		"b.so":     {name: "beta", api: 1},
		"c.so":     {name: "Bad Name", api: pluginapi.APIVersion},
		"d.so":     {name: "delta", api: pluginapi.APIVersion, panics: true},
		"e.so":     {name: "alpha", api: pluginapi.APIVersion},
		"f.so":     {name: "phi", api: pluginapi.APIVersion, initErr: true},
		"off.so":   {name: "off", api: pluginapi.APIVersion},
		"note.txt": nil,
	}
	for f := range mods {
		os.WriteFile(filepath.Join(dir, f), nil, 0o644)
		if f != "off.so" {
			d.Exec(`INSERT INTO plugins(file, enabled) VALUES (?, 1)`, f)
		}
	}
	m := &Manager{Dir: dir, DataDir: t.TempDir(), CacheDir: t.TempDir(), DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Services: &Services{}, Open: func(p string) (pluginapi.Module, error) { return mods[filepath.Base(p)], nil }}
	if err := m.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"a.so": "loaded", "b.so": "failed:plugin API 1", "c.so": "failed:invalid name", "d.so": "failed:panic: boom",
		"e.so": "failed:already called", "f.so": "failed:init", "off.so": "disabled",
	}
	got := m.List()
	if len(got) != len(want) {
		t.Fatalf("list %+v", got)
	}
	for _, s := range got {
		w := want[s.File]
		state, msg, _ := strings.Cut(w, ":")
		if s.State != state || !strings.Contains(s.Error, msg) {
			t.Errorf("%s: %s %q, want %s", s.File, s.State, s.Error, w)
		}
	}
	if l, ok := m.Get("alpha"); !ok || l.File != "a.so" {
		t.Errorf("alpha %+v", l)
	}
	if _, err := os.Stat(filepath.Join(m.DataDir, "plugins", "alpha.db")); err != nil {
		t.Errorf("store: %v", err)
	}
	s, err := m.SetEnabled(context.Background(), "off.so", true)
	if err != nil || !s.Restart {
		t.Errorf("enable %+v %v", s, err)
	}
	if _, err := m.SetEnabled(context.Background(), "../x.so", true); err != ErrUnknown {
		t.Errorf("unknown file: %v", err)
	}
	m.Close()
	if !mods["a.so"].closed {
		t.Error("not closed")
	}
}
