package e2e

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/binary"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"memories/internal/tiles"
)

// The fake planet: land boxes over Europe and Australia, z0..fakeMaxZoom.
// Enough for MapLibre to draw land where the sample photos are, without
// downloading anything.
const fakeMaxZoom = 8

type lonLatBox struct{ minLon, minLat, maxLon, maxLat float64 }

var land = []lonLatBox{
	{-10, 36, 30, 60},    // Europe (Paris, Lyon, Berlin)
	{113, -39, 154, -11}, // Australia (Sydney, Melbourne)
}

// mercX/mercY map lon/lat to 0..1 world coordinates (y down).
func mercX(lon float64) float64 { return (lon + 180) / 360 }
func mercY(lat float64) float64 {
	r := lat * math.Pi / 180
	return (1 - math.Log(math.Tan(r)+1/math.Cos(r))/math.Pi) / 2
}

// fakePlanet returns a PMTiles v3 archive (gzip tiles and directories,
// clustered) with one "earth" polygon layer.
func fakePlanet(t *testing.T) []byte {
	type tile struct {
		id   uint64
		data []byte
	}
	var ts []tile
	for z := uint8(0); z <= fakeMaxZoom; z++ {
		n := float64(uint32(1) << z)
		for x := uint32(0); x < 1<<z; x++ {
			for y := uint32(0); y < 1<<z; y++ {
				var polys [][4]int64
				for _, b := range land {
					const ext, buf = 4096, 64
					x0 := int64(math.Round((mercX(b.minLon)*n - float64(x)) * ext))
					x1 := int64(math.Round((mercX(b.maxLon)*n - float64(x)) * ext))
					y0 := int64(math.Round((mercY(b.maxLat)*n - float64(y)) * ext))
					y1 := int64(math.Round((mercY(b.minLat)*n - float64(y)) * ext))
					x0, x1 = max(x0, -buf), min(x1, ext+buf)
					y0, y1 = max(y0, -buf), min(y1, ext+buf)
					if x0 < x1 && y0 < y1 {
						polys = append(polys, [4]int64{x0, y0, x1, y1})
					}
				}
				if len(polys) == 0 {
					continue
				}
				ts = append(ts, tile{tiles.ZxyToID(z, x, y), gz(t, mvtEarth(polys))})
			}
		}
	}
	// Clustered: data in tile id order.
	slices.SortFunc(ts, func(a, b tile) int { return cmp.Compare(a.id, b.id) })
	var data bytes.Buffer
	entries := make([]tiles.Entry, len(ts))
	for i, tl := range ts {
		entries[i] = tiles.Entry{TileID: tl.id, Offset: uint64(data.Len()), Length: uint32(len(tl.data)), RunLength: 1}
		data.Write(tl.data)
	}
	root := gz(t, tiles.SerializeDirectory(entries))
	meta := gz(t, []byte(`{"name":"e2e fake planet","vector_layers":[{"id":"earth","fields":{}}]}`))
	h := tiles.Header{
		RootOffset: tiles.HeaderLen, RootLength: uint64(len(root)),
		MetadataOffset: tiles.HeaderLen + uint64(len(root)), MetadataLength: uint64(len(meta)),
		AddressedTiles: uint64(len(ts)), TileEntries: uint64(len(ts)), TileContents: uint64(len(ts)),
		Clustered: true, InternalCompression: tiles.CompGzip, TileCompression: tiles.CompGzip, TileType: tiles.TypeMVT,
		MinZoom: 0, MaxZoom: fakeMaxZoom,
		MinLonE7: -1800000000, MinLatE7: -850000000, MaxLonE7: 1800000000, MaxLatE7: 850000000,
	}
	h.LeafOffset = h.MetadataOffset + h.MetadataLength
	h.DataOffset = h.LeafOffset
	h.DataLength = uint64(data.Len())
	if h.RootLength > 16384-tiles.HeaderLen {
		t.Fatalf("fake planet root directory too big: %d bytes", h.RootLength)
	}
	out := append(h.Bytes(), root...)
	out = append(out, meta...)
	return append(out, data.Bytes()...)
}

func gz(t *testing.T, b []byte) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Minimal Mapbox Vector Tile protobuf encoding.
func pbKey(field, wire int) []byte { return binary.AppendUvarint(nil, uint64(field<<3|wire)) }
func pbBytes(field int, b []byte) []byte {
	out := append(pbKey(field, 2), binary.AppendUvarint(nil, uint64(len(b)))...)
	return append(out, b...)
}
func pbVarint(field int, v uint64) []byte {
	return append(pbKey(field, 0), binary.AppendUvarint(nil, v)...)
}
func zigzag(v int64) uint64 { return uint64((v << 1) ^ (v >> 63)) }

// mvtEarth encodes one "earth" layer holding a rectangle polygon per box
// (x0, y0, x1, y1 in tile units; clockwise exterior rings).
func mvtEarth(boxes [][4]int64) []byte {
	var layer []byte
	layer = append(layer, pbVarint(15, 2)...)
	layer = append(layer, pbBytes(1, []byte("earth"))...)
	for i, b := range boxes {
		pts := [][2]int64{{b[0], b[1]}, {b[2], b[1]}, {b[2], b[3]}, {b[0], b[3]}}
		var geom []byte
		cx, cy := int64(0), int64(0)
		for k, p := range pts {
			switch k {
			case 0:
				geom = binary.AppendUvarint(geom, 1|1<<3) // MoveTo x1
			case 1:
				geom = binary.AppendUvarint(geom, 2|3<<3) // LineTo x3
			}
			geom = binary.AppendUvarint(geom, zigzag(p[0]-cx))
			geom = binary.AppendUvarint(geom, zigzag(p[1]-cy))
			cx, cy = p[0], p[1]
		}
		geom = binary.AppendUvarint(geom, 7|1<<3) // ClosePath
		var f []byte
		f = append(f, pbVarint(1, uint64(i+1))...)
		f = append(f, pbVarint(3, 3)...) // POLYGON
		f = append(f, pbBytes(4, geom)...)
		layer = append(layer, pbBytes(2, f)...)
	}
	layer = append(layer, pbVarint(5, 4096)...)
	return pbBytes(3, layer)
}

// fakeBuildServer stands in for the Protomaps build listing and download
// host: builds.json lists one daily build, served with Range support.
func fakeBuildServer(t *testing.T) *httptest.Server {
	planet := fakePlanet(t)
	mod := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /builds.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[{"key":"20261101.pmtiles","size":` + strconv.Itoa(len(planet)) + `}]`))
	})
	mux.HandleFunc("GET /20261101.pmtiles", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"e2e-20261101"`)
		http.ServeContent(w, r, "20261101.pmtiles", mod, bytes.NewReader(planet))
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// places is a tiny GeoNames extract covering the sample library.
const places = "2147714\tSydney\tSydney\t\t-33.86785\t151.20732\tP\tPPLA\tAU\t\t02\t\t\t\t4627345\n" +
	"2158177\tMelbourne\tMelbourne\t\t-37.814\t144.96332\tP\tPPLA\tAU\t\t07\t\t\t\t4246375\n" +
	"2988507\tParis\tParis\t\t48.85341\t2.3488\tP\tPPLC\tFR\t\t11\t\t\t\t2138551\n" +
	"2996944\tLyon\tLyon\t\t45.74846\t4.84671\tP\tPPLA\tFR\t\t84\t\t\t\t522969\n" +
	"2950159\tBerlin\tBerlin\t\t52.52437\t13.41053\tP\tPPLC\tDE\t\t16\t\t\t\t3426354\n" +
	"2147357\tBondi Beach\tBondi Beach\t\t-33.8915\t151.27666\tP\tPPL\tAU\t\t02\t\t\t\t11656\n"

func writePlaces(t *testing.T, path string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(places), 0o644); err != nil {
		t.Fatal(err)
	}
}
