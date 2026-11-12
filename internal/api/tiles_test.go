package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"memories/internal/tiles"
)

type fakeTiles struct {
	approved []tiles.NewRegion
	deleted  []int64
}

func gz(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	io.WriteString(w, s)
	w.Close()
	return b.Bytes()
}

func (f *fakeTiles) Tile(_ context.Context, source string, z uint8, x, y uint32) ([]byte, uint8, error) {
	if source == "base" && z == 1 {
		return gz(fmt.Sprintf("mvt %d/%d/%d", z, x, y)), tiles.CompGzip, nil
	}
	return nil, 0, nil
}

func (f *fakeTiles) Sources() (*tiles.SourceInfo, []tiles.SourceInfo) {
	return &tiles.SourceInfo{ID: "base", MaxZoom: 7, Version: "abc", VectorLayers: json.RawMessage(`[{"id":"water"}]`), Attribution: "© OSM"},
		[]tiles.SourceInfo{{ID: "detail-14", MinZoom: 8, MaxZoom: 14, Version: "def", Bounds: [4]float64{2, 48, 3, 49}}}
}

func (f *fakeTiles) BaseStatus(context.Context) (*tiles.Region, error) {
	return &tiles.Region{ID: 1, Kind: "base", Status: "downloading", Progress: 0.5}, nil
}

func (f *fakeTiles) QueueBase(context.Context) (*tiles.Region, error) {
	return &tiles.Region{ID: 1, Kind: "base", Status: "queued"}, nil
}

func (f *fakeTiles) List(context.Context) ([]tiles.Region, error) {
	return []tiles.Region{{ID: 1, Kind: "base"}, {ID: 2, Kind: "detail", Name: "Paris"}}, nil
}

func (f *fakeTiles) Suggest(context.Context) ([]tiles.Suggestion, error) {
	return []tiles.Suggestion{{Name: "Lyon, France", Photos: 3}}, nil
}

func (f *fakeTiles) Estimate(_ context.Context, n tiles.NewRegion) (tiles.Estimate, error) {
	switch n.Name {
	case "huge":
		return tiles.Estimate{}, tiles.ErrTooBig
	case "offline":
		return tiles.Estimate{}, fmt.Errorf("dial tcp: no route to host")
	}
	return tiles.Estimate{Tiles: 10, Bytes: 1234, Build: "20261111.pmtiles"}, nil
}

func (f *fakeTiles) Approve(_ context.Context, n tiles.NewRegion) (tiles.Region, error) {
	if n.RadiusKm == 0 {
		return tiles.Region{}, fmt.Errorf("%w: radius", tiles.ErrInvalid)
	}
	f.approved = append(f.approved, n)
	return tiles.Region{ID: 3, Name: n.Name, Status: "queued"}, nil
}

func (f *fakeTiles) Dismiss(_ context.Context, n tiles.NewRegion) (tiles.Region, error) {
	return tiles.Region{ID: 4, Name: n.Name, Status: "dismissed"}, nil
}

func (f *fakeTiles) Update(_ context.Context, id int64) (tiles.Region, error) {
	if id == 2 {
		return tiles.Region{}, tiles.ErrBusy
	}
	return tiles.Region{}, tiles.ErrNotFound
}

func (f *fakeTiles) Delete(_ context.Context, id int64) error {
	if id == 1 {
		return fmt.Errorf("%w: base", tiles.ErrInvalid)
	}
	f.deleted = append(f.deleted, id)
	return nil
}

func TestTileEndpoints(t *testing.T) {
	ts, s := newTestEnv(t)
	ft := &fakeTiles{}
	s.Tiles = ft
	admin := loggedIn(t, ts.URL, "admin@x.io") // first user = admin
	user := loggedIn(t, ts.URL, "user@x.io")
	anon := client(t)

	// Tiles need a session.
	if code := getJSON(t, anon, ts.URL+"/api/v1/tiles/base/1/0/1.mvt", nil); code != 401 {
		t.Fatalf("anonymous tile: %d", code)
	}

	// gzip tiles pass through untouched for clients that accept gzip.
	req, _ := http.NewRequest("GET", ts.URL+"/api/v1/tiles/base/1/0/1.mvt?v=abc", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	res, err := user.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Encoding") != "gzip" || !bytes.Equal(raw, gz("mvt 1/0/1")) ||
		res.Header.Get("Content-Type") != "application/vnd.mapbox-vector-tile" || !strings.Contains(res.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("tile: %d %v", res.StatusCode, res.Header)
	}
	// ...and are decompressed for clients that do not.
	req.Header.Set("Accept-Encoding", "identity")
	res, _ = user.Do(req)
	raw, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.Header.Get("Content-Encoding") != "" || string(raw) != "mvt 1/0/1" {
		t.Fatalf("identity tile: %v %q", res.Header, raw)
	}
	// Empty areas are 204, bad coordinates 400.
	res, _ = user.Get(ts.URL + "/api/v1/tiles/base/5/0/1.mvt")
	res.Body.Close()
	if res.StatusCode != 204 || res.Header.Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("empty tile: %d %v", res.StatusCode, res.Header)
	}
	for _, p := range []string{"base/x/0/1.mvt", "base/99/0/1.mvt", "base/1/0/-1.mvt"} {
		if code := getJSON(t, user, ts.URL+"/api/v1/tiles/"+p, nil); code != 400 {
			t.Errorf("%s: %d", p, code)
		}
	}

	// TileJSON with absolute, versioned tile URLs.
	var src struct {
		Base       tileJSON      `json:"base"`
		Detail     []tileJSON    `json:"detail"`
		BaseStatus *tiles.Region `json:"base_status"`
	}
	if code := getJSON(t, user, ts.URL+"/api/v1/tiles/sources", &src); code != 200 {
		t.Fatalf("sources: %d", code)
	}
	if src.Base.Tiles[0] != ts.URL+"/api/v1/tiles/base/{z}/{x}/{y}.mvt?v=abc" || src.Base.MaxZoom != 7 || src.Base.TileJSON != "3.0.0" ||
		src.Base.Attribution != "© OSM" || fmt.Sprint(src.Base.VectorLayers) != "[map[id:water]]" {
		t.Fatalf("base tilejson %+v", src.Base)
	}
	if len(src.Detail) != 1 || src.Detail[0].ID != "detail-14" || src.Detail[0].MinZoom != 8 || src.BaseStatus.Progress != 0.5 {
		t.Fatalf("sources %+v", src)
	}

	// Region management is admin-only.
	admins := []struct{ method, path string }{
		{"GET", "/api/v1/admin/tiles/regions"}, {"GET", "/api/v1/admin/tiles/suggestions"},
		{"POST", "/api/v1/admin/tiles/regions"}, {"POST", "/api/v1/admin/tiles/estimate"},
		{"POST", "/api/v1/admin/tiles/dismissals"}, {"POST", "/api/v1/admin/tiles/regions/2/update"},
		{"DELETE", "/api/v1/admin/tiles/regions/2"}, {"POST", "/api/v1/admin/tiles/base"},
	}
	for _, a := range admins {
		if code := send(t, user, a.method, ts.URL+a.path, map[string]any{}); code != 403 {
			t.Errorf("user %s %s: %d", a.method, a.path, code)
		}
	}
	if len(ft.deleted) != 0 || len(ft.approved) != 0 {
		t.Fatal("non-admin changed regions")
	}

	var regs []tiles.Region
	if code := getJSON(t, admin, ts.URL+"/api/v1/admin/tiles/regions", &regs); code != 200 || len(regs) != 2 {
		t.Fatalf("regions %d %+v", code, regs)
	}
	var sg []tiles.Suggestion
	if code := getJSON(t, admin, ts.URL+"/api/v1/admin/tiles/suggestions", &sg); code != 200 || sg[0].Name != "Lyon, France" {
		t.Fatalf("suggestions %d %+v", code, sg)
	}
	body := map[string]any{"name": "Paris", "circles": [][2]float64{{48.85, 2.35}}, "radius_km": 5, "max_zoom": 14}
	var est tiles.Estimate
	if code := postJSON(t, admin, ts.URL+"/api/v1/admin/tiles/estimate", body, &est); code != 200 || est.Bytes != 1234 {
		t.Fatalf("estimate %d %+v", code, est)
	}
	for name, want := range map[string]int{"huge": 400, "offline": 502} {
		b := map[string]any{"name": name, "circles": [][2]float64{{0, 0}}, "radius_km": 5, "max_zoom": 14}
		if code := postJSON(t, admin, ts.URL+"/api/v1/admin/tiles/estimate", b, nil); code != want {
			t.Errorf("estimate %s: %d, want %d", name, code, want)
		}
	}
	var reg tiles.Region
	if code := postJSON(t, admin, ts.URL+"/api/v1/admin/tiles/regions", body, &reg); code != 201 || reg.Status != "queued" {
		t.Fatalf("approve %d %+v", code, reg)
	}
	if len(ft.approved) != 1 || ft.approved[0].Circles[0][0] != 48.85 || ft.approved[0].MaxZoom != 14 {
		t.Fatalf("approved %+v", ft.approved)
	}
	if code := postJSON(t, admin, ts.URL+"/api/v1/admin/tiles/regions", map[string]any{"name": "x"}, nil); code != 400 {
		t.Fatalf("invalid approve: %d", code)
	}
	if code := postJSON(t, admin, ts.URL+"/api/v1/admin/tiles/regions", map[string]any{"bogus": 1}, nil); code != 400 {
		t.Fatalf("unknown field: %d", code)
	}
	if code := postJSON(t, admin, ts.URL+"/api/v1/admin/tiles/dismissals", body, &reg); code != 201 || reg.Status != "dismissed" {
		t.Fatalf("dismiss %d %+v", code, reg)
	}
	if code := send(t, admin, "POST", ts.URL+"/api/v1/admin/tiles/regions/2/update", nil); code != 409 {
		t.Fatalf("busy update: %d", code)
	}
	if code := send(t, admin, "POST", ts.URL+"/api/v1/admin/tiles/regions/9/update", nil); code != 404 {
		t.Fatalf("missing update: %d", code)
	}
	if code := send(t, admin, "DELETE", ts.URL+"/api/v1/admin/tiles/regions/1", nil); code != 400 {
		t.Fatalf("delete base: %d", code)
	}
	if code := send(t, admin, "DELETE", ts.URL+"/api/v1/admin/tiles/regions/2", nil); code != 204 || len(ft.deleted) != 1 {
		t.Fatalf("delete: %d", code)
	}
	if code := send(t, admin, "POST", ts.URL+"/api/v1/admin/tiles/base", nil); code != 200 {
		t.Fatalf("queue base: %d", code)
	}

	// Without a tile service the endpoints say so instead of crashing.
	s.Tiles = nil
	if code := getJSON(t, user, ts.URL+"/api/v1/tiles/sources", nil); code != 503 {
		t.Fatalf("no tiles: %d", code)
	}
}
