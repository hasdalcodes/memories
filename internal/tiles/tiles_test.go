package tiles

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestZxyToID(t *testing.T) {
	cases := []struct {
		z    uint8
		x, y uint32
		id   uint64
	}{
		{0, 0, 0, 0},
		{1, 0, 0, 1}, {1, 0, 1, 2}, {1, 1, 1, 3}, {1, 1, 0, 4},
		{2, 0, 0, 5},
		{12, 3423, 1763, 19078479}, // from the PMTiles spec test vectors
	}
	for _, c := range cases {
		if got := ZxyToID(c.z, c.x, c.y); got != c.id {
			t.Errorf("ZxyToID(%d,%d,%d) = %d, want %d", c.z, c.x, c.y, got, c.id)
		}
	}
	for z := uint8(0); z <= 8; z++ {
		n := uint32(1) << z
		for x := uint32(0); x < n; x += max(1, n/16) {
			for y := uint32(0); y < n; y += max(1, n/16) {
				id := ZxyToID(z, x, y)
				if gz, gx, gy := IDToZxy(id); gz != z || gx != x || gy != y {
					t.Fatalf("roundtrip %d/%d/%d -> %d -> %d/%d/%d", z, x, y, id, gz, gx, gy)
				}
			}
		}
	}
	// ids are dense per level
	if LevelStart(1) != 1 || LevelStart(2) != 5 || LevelStart(3) != 21 {
		t.Fatal("LevelStart")
	}
}

func TestDirectoryRoundtrip(t *testing.T) {
	es := []Entry{
		{TileID: 0, Offset: 0, Length: 10, RunLength: 1},
		{TileID: 1, Offset: 10, Length: 5, RunLength: 3},
		{TileID: 7, Offset: 0, Length: 10, RunLength: 1}, // dedup back-reference
		{TileID: 9, Offset: 400, Length: 99, RunLength: 0},
	}
	got, err := ParseDirectory(SerializeDirectory(es))
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != fmt.Sprint(es) {
		t.Fatalf("got %v want %v", got, es)
	}
	for id, want := range map[uint64]bool{0: true, 1: true, 3: true, 4: false, 7: true, 8: false, 500: true} {
		if _, ok := findTile(es, id); ok != want {
			t.Errorf("findTile(%d) = %v", id, ok)
		}
	}
	if _, err := ParseDirectory([]byte{0xff}); err == nil {
		t.Error("garbage parsed")
	}
}

func TestHeaderRoundtrip(t *testing.T) {
	h := Header{RootOffset: 127, RootLength: 50, DataOffset: 1000, Clustered: true, InternalCompression: CompGzip,
		TileCompression: CompGzip, TileType: TypeMVT, MaxZoom: 7, MinLonE7: -1800000000, MaxLatE7: 850511287, CenterLatE7: -5}
	got, err := ParseHeader(h.Bytes())
	if err != nil || got != h {
		t.Fatalf("got %+v err %v", got, err)
	}
	if _, err := ParseHeader([]byte("nope")); !errors.Is(err, ErrNotPMTiles) {
		t.Fatal(err)
	}
}

// tileBody is the fake content of a source tile. Ocean tiles (x even at z>=3)
// share one body, to exercise deduplication and run lengths.
func tileBody(z uint8, x, y uint32) []byte {
	if z >= 3 && x%2 == 0 {
		return []byte("ocean")
	}
	return []byte(fmt.Sprintf("tile %d/%d/%d", z, x, y))
}

// buildSource writes a clustered source archive with every tile of z0..maxZ
// (gzip directories, "gzip" tiles that are really just bytes — Write never
// looks inside tiles).
func buildSource(t testing.TB, maxZ uint8) string {
	t.Helper()
	var ids []uint64
	for id := uint64(0); id < LevelStart(maxZ+1); id++ {
		ids = append(ids, id)
	}
	var data bytes.Buffer
	offs := map[string]uint64{}
	var entries []Entry
	for _, id := range ids {
		z, x, y := IDToZxy(id)
		b := tileBody(z, x, y)
		off, ok := offs[string(b)]
		if !ok {
			off = uint64(data.Len())
			offs[string(b)] = off
			data.Write(b)
		}
		if n := len(entries); n > 0 && entries[n-1].Offset == off && entries[n-1].TileID+uint64(entries[n-1].RunLength) == id {
			entries[n-1].RunLength++
			continue
		}
		entries = append(entries, Entry{TileID: id, Offset: off, Length: uint32(len(b)), RunLength: 1})
	}
	root, leaves, err := buildDirectories(entries, CompGzip)
	if err != nil {
		t.Fatal(err)
	}
	meta, _ := compress([]byte(`{"vector_layers":[{"id":"earth"}]}`), CompGzip)
	h := Header{RootOffset: HeaderLen, RootLength: uint64(len(root)), Clustered: true, InternalCompression: CompGzip,
		TileCompression: CompGzip, TileType: TypeMVT, MaxZoom: maxZ, MinLonE7: -1800000000, MinLatE7: -850511287,
		MaxLonE7: 1800000000, MaxLatE7: 850511287, TileEntries: uint64(len(entries)), AddressedTiles: uint64(len(ids))}
	h.MetadataOffset = h.RootOffset + h.RootLength
	h.MetadataLength = uint64(len(meta))
	h.LeafOffset = h.MetadataOffset + h.MetadataLength
	h.LeafLength = uint64(len(leaves))
	h.DataOffset = h.LeafOffset + h.LeafLength
	h.DataLength = uint64(data.Len())
	var out bytes.Buffer
	for _, p := range [][]byte{h.Bytes(), root, meta, leaves, data.Bytes()} {
		out.Write(p)
	}
	path := filepath.Join(t.TempDir(), "source.pmtiles")
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// serveRanges serves path over HTTP with Range support; requests counts hits.
func serveRanges(t testing.TB, path string, requests *atomic.Int64) *httptest.Server {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests != nil {
			requests.Add(1)
		}
		f, err := os.Open(path)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer f.Close()
		st, _ := f.Stat()
		w.Header().Set("ETag", fmt.Sprintf(`"%d"`, st.ModTime().UnixNano()))
		http.ServeContent(w, r, "", st.ModTime(), f)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func openFile(t testing.TB, path string) *Archive {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	a, err := OpenArchive(context.Background(), FileReader{f})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// checkTiles asserts that a has exactly the wanted tiles with source bodies.
func checkTiles(t *testing.T, a *Archive, maxZ uint8, want func(z uint8, x, y uint32) bool) {
	t.Helper()
	ctx := context.Background()
	for z := uint8(0); z <= maxZ; z++ {
		n := uint32(1) << z
		for x := uint32(0); x < n; x++ {
			for y := uint32(0); y < n; y++ {
				got, err := a.Tile(ctx, z, x, y)
				if err != nil {
					t.Fatal(err)
				}
				if want(z, x, y) {
					if !bytes.Equal(got, tileBody(z, x, y)) {
						t.Fatalf("tile %d/%d/%d = %q", z, x, y, got)
					}
				} else if got != nil {
					t.Fatalf("unexpected tile %d/%d/%d", z, x, y)
				}
			}
		}
	}
}

func TestExtractAllWithLeaves(t *testing.T) {
	old := rootLimit
	rootLimit = 200 // force leaf directories in source and output
	t.Cleanup(func() { rootLimit = old })

	src := buildSource(t, 6)
	if a := openFile(t, src); a.Header.LeafLength == 0 {
		t.Fatal("source should have leaves")
	}
	var hits atomic.Int64
	ts := serveRanges(t, src, &hits)
	ctx := context.Background()
	remote, err := OpenArchive(ctx, &HTTPReader{URL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	p, err := PlanExtract(ctx, remote, Selection{MinZoom: 0, MaxZoom: 4, All: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Tiles != LevelStart(5) {
		t.Fatalf("planned %d tiles", p.Tiles)
	}
	meta, _ := remote.Metadata(ctx)
	out := filepath.Join(t.TempDir(), "base.pmtiles")
	var last float64
	if err := p.Write(ctx, &HTTPReader{URL: ts.URL}, meta, out, func(f float64) { last = f }); err != nil {
		t.Fatal(err)
	}
	if last != 1 {
		t.Fatalf("progress ended at %v", last)
	}
	a := openFile(t, out)
	h := a.Header
	if h.MinZoom != 0 || h.MaxZoom != 4 || !h.Clustered || h.LeafLength == 0 || h.AddressedTiles != LevelStart(5) {
		t.Fatalf("header %+v", h)
	}
	if h.TileContents >= h.AddressedTiles {
		t.Fatalf("ocean tiles not deduplicated: %+v", h)
	}
	checkTiles(t, a, 6, func(z uint8, x, y uint32) bool { return z <= 4 })
	if m, _ := a.Metadata(ctx); !strings.Contains(string(m), "vector_layers") {
		t.Fatalf("metadata %s", m)
	}
	if _, err := os.Stat(out + ".part"); !os.IsNotExist(err) {
		t.Fatal("temp file left behind")
	}
}

func TestExtractCircles(t *testing.T) {
	src := buildSource(t, 7)
	ts := serveRanges(t, src, nil)
	ctx := context.Background()
	remote, err := OpenArchive(ctx, &HTTPReader{URL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	sel := Selection{MinZoom: 5, MaxZoom: 7, Circles: []LatLon{{48.8566, 2.3522}, {-33.8688, 151.2093}}, RadiusKm: 30}
	p, err := PlanExtract(ctx, remote, sel)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "r.pmtiles")
	if err := p.Write(ctx, &HTTPReader{URL: ts.URL}, []byte("{}"), out, nil); err != nil {
		t.Fatal(err)
	}
	a := openFile(t, out)
	want := map[[3]uint32]bool{}
	for z := uint8(5); z <= 7; z++ {
		for _, c := range sel.Circles {
			r := Around(c.Lat, c.Lon, 30).Tiles(z)
			for x := r.MinX; x <= r.MaxX; x++ {
				for y := r.MinY; y <= r.MaxY; y++ {
					want[[3]uint32{uint32(z), x, y}] = true
				}
			}
		}
	}
	if uint64(len(want)) != p.Tiles {
		t.Fatalf("planned %d tiles, want %d", p.Tiles, len(want))
	}
	checkTiles(t, a, 7, func(z uint8, x, y uint32) bool { return want[[3]uint32{uint32(z), x, y}] })
	// Paris at z7 is tile 64/44.
	if b, _ := a.Tile(ctx, 7, 64, 44); string(b) != "tile 7/64/44" && string(b) != "ocean" {
		t.Fatalf("paris tile %q", b)
	}
	bb := a.Header
	if bb.MinLonE7 > e7(2.3522) || bb.MaxLonE7 < e7(151.2093) {
		t.Fatalf("bounds %+v", bb)
	}
}

func TestExtractRetriesAndFails(t *testing.T) {
	retryBackoff = time.Millisecond
	src := buildSource(t, 4)
	var n atomic.Int64
	var tried sync.Map
	inner := serveRanges(t, src, nil)
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// the first attempt at every range fails
		n.Add(1)
		if _, loaded := tried.LoadOrStore(r.Header.Get("Range"), true); !loaded {
			http.Error(w, "boom", 503)
			return
		}
		req, _ := http.NewRequest("GET", inner.URL, nil)
		req.Header = r.Header
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer res.Body.Close()
		for k, v := range res.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(res.StatusCode)
		buf := new(bytes.Buffer)
		buf.ReadFrom(res.Body)
		w.Write(buf.Bytes())
	}))
	defer flaky.Close()
	ctx := context.Background()
	remote, err := OpenArchive(ctx, &HTTPReader{URL: inner.URL})
	if err != nil {
		t.Fatal(err)
	}
	p, err := PlanExtract(ctx, remote, Selection{MaxZoom: 4, All: true})
	if err != nil {
		t.Fatal(err)
	}
	old := rangeMax
	rangeMax = 64 // many small requests
	defer func() { rangeMax = old }()
	out := filepath.Join(t.TempDir(), "x.pmtiles")
	if err := p.Write(ctx, &HTTPReader{URL: flaky.URL}, nil, out, nil); err != nil {
		t.Fatalf("retries should hide flaky errors: %v", err)
	}
	checkTiles(t, openFile(t, out), 4, func(uint8, uint32, uint32) bool { return true })
	if n.Load() < 4 {
		t.Fatalf("flaky server barely used: %d requests", n.Load())
	}

	// A source that always fails leaves no file behind.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", 500) }))
	defer dead.Close()
	out2 := filepath.Join(t.TempDir(), "y.pmtiles")
	if err := p.Write(ctx, &HTTPReader{URL: dead.URL}, nil, out2, nil); err == nil {
		t.Fatal("expected error")
	}
	if _, err := os.Stat(out2); !os.IsNotExist(err) {
		t.Fatal("file created on failure")
	}
	if _, err := os.Stat(out2 + ".part"); !os.IsNotExist(err) {
		t.Fatal("part file left on failure")
	}
}

func TestHTTPReaderDetectsChange(t *testing.T) {
	etag := `"a"`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", etag)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader("0123456789"))
	}))
	defer ts.Close()
	r := &HTTPReader{URL: ts.URL}
	ctx := context.Background()
	if b, err := r.ReadRange(ctx, 2, 3); err != nil || string(b) != "234" {
		t.Fatalf("%q %v", b, err)
	}
	etag = `"b"`
	if _, err := r.ReadRange(ctx, 0, 1); !errors.Is(err, ErrChanged) {
		t.Fatalf("want ErrChanged, got %v", err)
	}
}

func TestPlanTooBig(t *testing.T) {
	src := buildSource(t, 3)
	a := openFile(t, src)
	a.Header.MaxZoom = 15 // pretend
	_, err := PlanExtract(context.Background(), a, Selection{MinZoom: 15, MaxZoom: 15, Circles: []LatLon{{0, 0}}, RadiusKm: 2000})
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err %v", err)
	}
}

func TestBBoxHelpers(t *testing.T) {
	b := Around(48.8566, 2.3522, 5)
	if b.MaxLat-b.MinLat < 0.089 || b.MaxLat-b.MinLat > 0.091 {
		t.Fatalf("lat span %v", b.MaxLat-b.MinLat)
	}
	if b.MaxLon-b.MinLon < 0.13 || b.MaxLon-b.MinLon > 0.14 { // wider at 49°N
		t.Fatalf("lon span %v", b.MaxLon-b.MinLon)
	}
	tb := TileBBox(7, 64, 44)
	if !tb.Intersects(b) || tb.Covers(b) == false {
		t.Fatalf("tile %v vs %v", tb, b)
	}
	if r := b.Tiles(7); r.MinX != 64 || r.MinY != 44 || r.MaxX != 64 || r.MaxY != 44 {
		t.Fatalf("tiles %+v", r)
	}
}
