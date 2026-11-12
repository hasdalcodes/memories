// Package geo provides offline reverse geocoding, timezone lookup and
// location interpolation for media without GPS.
package geo

import (
	"archive/zip"
	"bufio"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

const earthRadiusKm = 6371.0

// Place is a reverse-geocoding result. City is the place people would name
// (the big city a district or suburb belongs to); District is the nearest
// populated place when that is something else ("Paris 07 Palais-Bourbon").
type Place struct {
	City        string
	District    string
	CountryCode string
	Country     string
	DistanceKm  float64
}

type city struct {
	name  string
	cc    string
	pop   int
	lower string // lower-case name and ASCII name, for search
	xyz   [3]float64
}

// Geocoder answers nearest-city queries from a GeoNames dump, fully offline.
type Geocoder struct {
	nodes []city // implicit k-d tree (median-split, stored in-order)
	maxKm float64
}

// LoadGeoNames reads a GeoNames cities file (cities1000.txt, or the .zip as
// downloaded from download.geonames.org). Matches farther than maxKm return no city.
func LoadGeoNames(path string, maxKm float64) (*Geocoder, error) {
	var r io.Reader
	if strings.EqualFold(filepath.Ext(path), ".zip") {
		zr, err := zip.OpenReader(path)
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		if len(zr.File) == 0 {
			return nil, fmt.Errorf("geonames: empty zip %s", path)
		}
		f, err := zr.File[0].Open()
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	} else {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	return ParseGeoNames(r, maxKm)
}

// ParseGeoNames parses GeoNames tab-separated rows (geonameid, name, asciiname,
// alternatenames, latitude, longitude, class, code, country code, ...).
func ParseGeoNames(r io.Reader, maxKm float64) (*Geocoder, error) {
	var cities []city
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) < 9 {
			continue
		}
		lat, err1 := strconv.ParseFloat(f[4], 64)
		lon, err2 := strconv.ParseFloat(f[5], 64)
		if err1 != nil || err2 != nil {
			continue
		}
		pop := 0
		if len(f) > 14 {
			pop, _ = strconv.Atoi(f[14])
		}
		cities = append(cities, city{name: f[1], cc: f[8], pop: pop, xyz: toXYZ(lat, lon), lower: strings.ToLower(f[1] + "\x00" + f[2])})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(cities) == 0 {
		return nil, fmt.Errorf("geonames: no rows parsed")
	}
	build(cities, 0)
	return &Geocoder{nodes: cities, maxKm: maxKm}, nil
}

func toXYZ(lat, lon float64) [3]float64 {
	la, lo := lat*math.Pi/180, lon*math.Pi/180
	return [3]float64{math.Cos(la) * math.Cos(lo), math.Cos(la) * math.Sin(lo), math.Sin(la)}
}

// build arranges s in place as a balanced k-d tree: median at the middle.
func build(s []city, depth int) {
	if len(s) <= 1 {
		return
	}
	ax := depth % 3
	sort.Slice(s, func(i, j int) bool { return s[i].xyz[ax] < s[j].xyz[ax] })
	m := len(s) / 2
	build(s[:m], depth+1)
	build(s[m+1:], depth+1)
}

func dist2(a, b [3]float64) float64 {
	dx, dy, dz := a[0]-b[0], a[1]-b[1], a[2]-b[2]
	return dx*dx + dy*dy + dz*dz
}

func (g *Geocoder) nearest(q [3]float64) (best int, bestD float64) {
	best, bestD = -1, math.Inf(1)
	var walk func(lo, hi, depth int)
	walk = func(lo, hi, depth int) {
		if lo >= hi {
			return
		}
		m := lo + (hi-lo)/2
		if d := dist2(q, g.nodes[m].xyz); d < bestD {
			best, bestD = m, d
		}
		diff := q[depth%3] - g.nodes[m].xyz[depth%3]
		near, far := [2]int{lo, m}, [2]int{m + 1, hi}
		if diff > 0 {
			near, far = far, near
		}
		walk(near[0], near[1], depth+1)
		if diff*diff < bestD {
			walk(far[0], far[1], depth+1)
		}
	}
	walk(0, len(g.nodes), 0)
	return best, bestD
}

// within calls fn for every place within chord distance sqrt(maxD2) of q.
func (g *Geocoder) within(q [3]float64, maxD2 float64, fn func(c *city, d2 float64)) {
	var walk func(lo, hi, depth int)
	walk = func(lo, hi, depth int) {
		if lo >= hi {
			return
		}
		m := lo + (hi-lo)/2
		if d := dist2(q, g.nodes[m].xyz); d <= maxD2 {
			fn(&g.nodes[m], d)
		}
		diff := q[depth%3] - g.nodes[m].xyz[depth%3]
		if diff <= 0 || diff*diff <= maxD2 {
			walk(lo, m, depth+1)
		}
		if diff >= 0 || diff*diff <= maxD2 {
			walk(m+1, hi, depth+1)
		}
	}
	walk(0, len(g.nodes), 0)
}

const maxCityReachKm = 25

// reachKm is how far from its center a place still "is" that place: about
// 14 km for Paris (2.1M people), 7 km for Lyon, 2 km for small towns.
func reachKm(pop int) float64 {
	return math.Max(2, math.Min(maxCityReachKm, math.Sqrt(float64(pop))/100))
}

func chordToKm(d2 float64) float64 {
	return 2 * earthRadiusKm * math.Asin(math.Min(1, math.Sqrt(d2)/2))
}

func kmToChord2(km float64) float64 {
	c := 2 * math.Sin(km/(2*earthRadiusKm))
	return c * c
}

// Lookup returns the place for (lat, lon), or ok=false if no populated place
// is within maxKm. City is the most populous place whose reach covers the
// point (so arrondissements and suburbs report their city); otherwise the
// nearest place. District is the nearest place when it differs from City.
func (g *Geocoder) Lookup(lat, lon float64) (Place, bool) {
	if g == nil || len(g.nodes) == 0 {
		return Place{}, false
	}
	q := toXYZ(lat, lon)
	i, d2 := g.nearest(q)
	km := chordToKm(d2)
	if i < 0 || km > g.maxKm {
		return Place{}, false
	}
	near := &g.nodes[i]
	var best *city
	g.within(q, kmToChord2(maxCityReachKm), func(c *city, cd2 float64) {
		if chordToKm(cd2) <= reachKm(c.pop) && (best == nil || c.pop > best.pop) {
			best = c
		}
	})
	if best == nil {
		best = near
	}
	p := Place{City: best.name, CountryCode: best.cc, Country: CountryName(best.cc), DistanceKm: km}
	if near.name != best.name {
		p.District = near.name
	}
	return p, true
}

var regionNamer = display.English.Regions()

// CountryName maps an ISO 3166 alpha-2 code to an English name.
func CountryName(cc string) string {
	r, err := language.ParseRegion(cc)
	if err != nil {
		return cc
	}
	if n := regionNamer.Name(r); n != "" {
		return n
	}
	return cc
}

// HaversineKm returns the great-circle distance between two points.
func HaversineKm(lat1, lon1, lat2, lon2 float64) float64 {
	r := math.Pi / 180
	dLat, dLon := (lat2-lat1)*r, (lon2-lon1)*r
	a := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1*r)*math.Cos(lat2*r)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * earthRadiusKm * math.Asin(math.Sqrt(a))
}

// Match is a place found by name.
type Match struct {
	Name       string  `json:"name"`
	Country    string  `json:"country"`
	Lat        float64 `json:"lat"`
	Lon        float64 `json:"lon"`
	Population int     `json:"population"`
}

// Search finds places whose name (or ASCII spelling) starts with q, most
// populous first.
func (g *Geocoder) Search(q string, limit int) []Match {
	q = strings.ToLower(strings.TrimSpace(q))
	if g == nil || q == "" {
		return nil
	}
	var hits []*city
	for i := range g.nodes {
		c := &g.nodes[i]
		name, ascii, _ := strings.Cut(c.lower, "\x00")
		if strings.HasPrefix(name, q) || strings.HasPrefix(ascii, q) {
			hits = append(hits, c)
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].pop != hits[j].pop {
			return hits[i].pop > hits[j].pop
		}
		return hits[i].name < hits[j].name
	})
	out := []Match{}
	for _, c := range hits[:min(limit, len(hits))] {
		lat := math.Asin(c.xyz[2]) * 180 / math.Pi
		lon := math.Atan2(c.xyz[1], c.xyz[0]) * 180 / math.Pi
		out = append(out, Match{Name: c.name, Country: CountryName(c.cc), Lat: math.Round(lat*1e5) / 1e5, Lon: math.Round(lon*1e5) / 1e5, Population: c.pop})
	}
	return out
}
