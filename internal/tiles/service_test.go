package tiles

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"memories/internal/config"
	"memories/internal/db"
)

type planet struct {
	srv    *httptest.Server
	builds atomic.Int64 // builds.json requests
	down   atomic.Bool  // archive requests fail
}

func newPlanet(t *testing.T, maxZ uint8) *planet {
	src := buildSource(t, maxZ)
	p := &planet{}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/builds.json":
			p.builds.Add(1)
			io.WriteString(w, `[{"key":"20261110.pmtiles"},{"key":"20261111.pmtiles"},{"key":"notes.txt"}]`)
		case "/20261110.pmtiles", "/20261111.pmtiles":
			if p.down.Load() {
				http.Error(w, "down", 503)
				return
			}
			f, _ := os.Open(src)
			defer f.Close()
			st, _ := f.Stat()
			http.ServeContent(w, r, "", st.ModTime(), f)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func testCfg(p *planet) config.Tiles {
	return config.Tiles{BaseMaxZoom: 2, AutoDownloadBase: true, BuildsURL: p.srv.URL + "/builds.json",
		BuildBaseURL: p.srv.URL + "/", DetailRadius: 50, DetailMaxZ: 5}
}

func newService(t *testing.T, d *sql.DB, dir string, cfg config.Tiles) (*Service, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{DB: d, Dir: dir, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Cfg: cfg}
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cancel)
	return s, cancel
}

func waitStatus(t *testing.T, s *Service, id int64, want string) Region {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, err := s.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if r.Status == want {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("region %d: status %q (err %q), want %q", id, r.Status, r.Error, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func addPhotos(t *testing.T, d *sql.DB, pts []struct {
	lat, lon      float64
	city, country string
	missing       int
}) {
	t.Helper()
	d.Exec(`INSERT OR IGNORE INTO users(id, email, pw_hash, created_at) VALUES (1, 'a@x', 'x', 0)`)
	d.Exec(`INSERT OR IGNORE INTO library_roots(id, owner_id, path, name) VALUES (1, 1, '/p', 'p')`)
	for i, p := range pts {
		_, err := d.Exec(`INSERT INTO media(root_id, rel_path, size, mtime, kind, lat, lon, city, country, missing, taken_at_utc)
			VALUES (1, ?, 1, 0, 'photo', ?, ?, ?, ?, ?, ?)`, strings.Repeat("x", i+1), p.lat, p.lon, p.city, p.country, p.missing, 1700000000+i)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestServiceLifecycle(t *testing.T) {
	retireDelay = 0
	p := newPlanet(t, 5)
	d, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	dir := t.TempDir()
	ctx := context.Background()
	s, stop := newService(t, d, dir, testCfg(p))

	// First start: the world base map downloads by itself.
	st, err := s.BaseStatus(ctx)
	if err != nil || st == nil {
		t.Fatalf("base status %v %v", st, err)
	}
	base := waitStatus(t, s, st.ID, "ready")
	if base.Build != "20261111.pmtiles" || base.Tiles != int64(LevelStart(3)) || !base.Served || base.Bytes == 0 {
		t.Fatalf("base %+v", base)
	}
	if b, _, _ := s.Tile(ctx, "base", 2, 1, 1); string(b) != "tile 2/1/1" {
		t.Fatalf("base tile %q", b)
	}
	if b, _, _ := s.Tile(ctx, "base", 3, 1, 1); b != nil {
		t.Fatal("base above its max zoom")
	}
	if bi, det := s.Sources(); bi == nil || bi.MaxZoom != 2 || len(det) != 0 || !strings.Contains(string(bi.VectorLayers), "earth") {
		t.Fatalf("sources %+v %+v", bi, det)
	}

	// Suggestions: two Paris spots merge, Lyon is separate, missing files are ignored.
	addPhotos(t, d, []struct {
		lat, lon      float64
		city, country string
		missing       int
	}{
		{48.8566, 2.3522, "Paris", "France", 0},
		{48.8606, 2.3376, "Paris", "France", 0},
		{48.80, 2.13, "Versailles", "France", 0},
		{45.7640, 4.8357, "Lyon", "France", 0},
		{-33.86, 151.2, "Sydney", "Australia", 1},
	})
	sg, err := s.Suggest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(sg) != 2 || sg[0].Photos != 3 || sg[0].Name != "Paris, France + 1 more" || sg[1].Name != "Lyon, France" {
		t.Fatalf("suggestions %+v", sg)
	}
	if sg[0].MaxZoom != 5 || sg[0].RadiusKm != 50 || sg[0].From != 1700000000 || sg[0].To != 1700000002 {
		t.Fatalf("suggestion %+v", sg[0])
	}

	paris := NewRegion{Name: "Paris", Circles: sg[0].Circles, RadiusKm: 50, MaxZoom: 5}
	est, err := s.Estimate(ctx, paris)
	if err != nil || est.Tiles == 0 || est.Bytes == 0 || est.Build != "20261111.pmtiles" {
		t.Fatalf("estimate %+v %v", est, err)
	}

	// Validation.
	for _, bad := range []NewRegion{
		{Name: "", Circles: paris.Circles, RadiusKm: 5, MaxZoom: 5},
		{Name: "x", RadiusKm: 5, MaxZoom: 5},
		{Name: "x", Circles: [][2]float64{{91, 0}}, RadiusKm: 5, MaxZoom: 5},
		{Name: "x", Circles: paris.Circles, RadiusKm: 0.1, MaxZoom: 5},
		{Name: "x", Circles: paris.Circles, RadiusKm: 5, MaxZoom: 2}, // not above the base
		{Name: "x", Circles: paris.Circles, RadiusKm: 5, MaxZoom: 16},
	} {
		if _, err := s.Approve(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("approve %+v: %v", bad, err)
		}
	}
	if err := s.Delete(ctx, base.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("deleting base: %v", err)
	}

	reg, err := s.Approve(ctx, paris)
	if err != nil {
		t.Fatal(err)
	}
	reg = waitStatus(t, s, reg.ID, "ready")
	if reg.MinZoom != 3 || reg.MaxZoom != 5 || reg.Tiles != int64(est.Tiles) {
		t.Fatalf("region %+v (estimate %+v)", reg, est)
	}
	// Paris at z5 is tile 16/11.
	if b, _, _ := s.Tile(ctx, "detail-5", 5, 16, 11); string(b) != "ocean" && string(b) != "tile 5/16/11" {
		t.Fatalf("detail tile %q", b)
	}
	if b, _, _ := s.Tile(ctx, "detail-5", 5, 1, 1); b != nil {
		t.Fatal("tile outside the region")
	}
	if b, _, _ := s.Tile(ctx, "detail-4", 5, 16, 11); b != nil {
		t.Fatal("wrong source group served")
	}
	_, det := s.Sources()
	if len(det) != 1 || det[0].ID != "detail-5" || det[0].MinZoom != 3 || det[0].Bounds[0] > 2.13 {
		t.Fatalf("detail sources %+v", det)
	}
	v1 := det[0].Version

	// Covered photos no longer produce suggestions; dismiss the rest.
	sg, _ = s.Suggest(ctx)
	if len(sg) != 1 || sg[0].Name != "Lyon, France" {
		t.Fatalf("after approve: %+v", sg)
	}
	if _, err := s.Dismiss(ctx, NewRegion{Name: sg[0].Name, Circles: sg[0].Circles, RadiusKm: sg[0].RadiusKm}); err != nil {
		t.Fatal(err)
	}
	if sg, _ = s.Suggest(ctx); len(sg) != 0 {
		t.Fatalf("after dismiss: %+v", sg)
	}

	// Update swaps in a new file and deletes the old one.
	oldFile := rowFile(d, reg.ID)
	if _, err := s.Update(ctx, reg.ID); err != nil {
		t.Fatal(err)
	}
	waitFile := func(id int64, not string) string {
		deadline := time.Now().Add(10 * time.Second)
		for {
			f := rowFile(d, id)
			r, _ := s.Get(ctx, id)
			if f != not && r.Status == "ready" {
				return f
			}
			if time.Now().After(deadline) {
				t.Fatalf("file not replaced (status %s)", r.Status)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	newFile := waitFile(reg.ID, oldFile)
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, oldFile)); !os.IsNotExist(err) {
		t.Fatalf("old archive kept: %v", err)
	}
	if _, det = s.Sources(); det[0].Version == v1 {
		t.Fatal("version unchanged after update")
	}

	// A failed update keeps serving the previous file.
	p.down.Store(true)
	s.remoteMu.Lock()
	s.remote = nil
	s.remoteMu.Unlock()
	retryBackoff = time.Millisecond
	if _, err := s.Update(ctx, reg.ID); err != nil {
		t.Fatal(err)
	}
	failed := waitStatus(t, s, reg.ID, "failed")
	if failed.Error == "" || !failed.Served || rowFile(d, reg.ID) != newFile {
		t.Fatalf("failed update %+v", failed)
	}
	if b, _, _ := s.Tile(ctx, "detail-5", 5, 16, 11); b == nil {
		t.Fatal("previous file no longer served")
	}
	p.down.Store(false)

	// Restart: archives are reopened, nothing is downloaded again.
	stop()
	time.Sleep(50 * time.Millisecond)
	builds := p.builds.Load()
	s2, _ := newService(t, d, dir, testCfg(p))
	if bi, det := s2.Sources(); bi == nil || len(det) != 1 {
		t.Fatalf("after restart: %+v %+v", bi, det)
	}
	if b, _, _ := s2.Tile(ctx, "base", 1, 0, 0); string(b) != "tile 1/0/0" {
		t.Fatalf("base after restart %q", b)
	}
	time.Sleep(100 * time.Millisecond)
	if p.builds.Load() != builds {
		t.Fatal("restart downloaded again")
	}

	// Delete removes the region and its file.
	if err := s2.Delete(ctx, reg.ID); err != nil {
		t.Fatal(err)
	}
	if b, _, _ := s2.Tile(ctx, "detail-5", 5, 16, 11); b != nil {
		t.Fatal("deleted region still served")
	}
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, newFile)); !os.IsNotExist(err) {
		t.Fatal("deleted region's file kept")
	}
	if _, err := s2.Get(ctx, reg.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestServiceOfflineFirstStart(t *testing.T) {
	retryBackoff = time.Millisecond
	p := newPlanet(t, 3)
	p.down.Store(true)
	d, _ := db.Open(":memory:")
	defer d.Close()
	dir := t.TempDir()
	ctx := context.Background()
	s, stop := newService(t, d, dir, testCfg(p))
	st, _ := s.BaseStatus(ctx)
	st2 := waitStatus(t, s, st.ID, "failed")
	if st2.Served || st2.Error == "" {
		t.Fatalf("%+v", st2)
	}
	if bi, _ := s.Sources(); bi != nil {
		t.Fatal("no base yet")
	}
	// Back online: the next start retries by itself.
	stop()
	p.down.Store(false)
	s2, _ := newService(t, d, dir, testCfg(p))
	waitStatus(t, s2, st.ID, "ready")
	if bi, _ := s2.Sources(); bi == nil {
		t.Fatal("base missing after retry")
	}
	// Auto download off: nothing is queued.
	d2, _ := db.Open(":memory:")
	defer d2.Close()
	cfg := testCfg(p)
	cfg.AutoDownloadBase = false
	s3, _ := newService(t, d2, t.TempDir(), cfg)
	if st, _ := s3.BaseStatus(ctx); st != nil {
		t.Fatal("base queued with auto download off")
	}
	r, err := s3.QueueBase(ctx)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	waitStatus(t, s3, r.ID, "ready")
}

func TestServiceRemovesOrphans(t *testing.T) {
	p := newPlanet(t, 3)
	d, _ := db.Open(":memory:")
	defer d.Close()
	dir := t.TempDir()
	for _, n := range []string{"detail-9-20260101-1.pmtiles", "base-1-x-2.pmtiles.part", "notes.txt", "my-own.pmtiles"} {
		os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644)
	}
	cfg := testCfg(p)
	cfg.AutoDownloadBase = false
	newService(t, d, dir, cfg)
	for n, want := range map[string]bool{"detail-9-20260101-1.pmtiles": false, "base-1-x-2.pmtiles.part": false, "notes.txt": true, "my-own.pmtiles": true} {
		if _, err := os.Stat(filepath.Join(dir, n)); (err == nil) != want {
			t.Errorf("%s exists=%v, want %v", n, err == nil, want)
		}
	}
}
