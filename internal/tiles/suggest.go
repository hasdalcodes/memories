package tiles

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"

	"memories/internal/geo"
)

// Suggestion is an area with photos that no region covers yet.
type Suggestion struct {
	Name     string       `json:"name"`
	Places   []string     `json:"places"` // most photographed places first
	Photos   int          `json:"photos"`
	Circles  [][2]float64 `json:"circles"` // [lat, lon] centers, each RadiusKm wide
	RadiusKm float64      `json:"radius_km"`
	MaxZoom  int          `json:"max_zoom"`
	BBox     [4]float64   `json:"bbox"`
	From     int64        `json:"from,omitempty"` // capture time range (unix)
	To       int64        `json:"to,omitempty"`
}

type coverage struct {
	bbox    BBox
	circles [][2]float64
	radius  float64
}

func (c coverage) covers(lat, lon float64) bool {
	if lat < c.bbox.MinLat || lat > c.bbox.MaxLat || lon < c.bbox.MinLon || lon > c.bbox.MaxLon {
		return false
	}
	for _, p := range c.circles {
		if geo.HaversineKm(lat, lon, p[0], p[1]) <= c.radius {
			return true
		}
	}
	return false
}

type spot struct {
	sumLat, sumLon float64
	n              int
	places         map[string]int
	from, to       int64
}

func (s *spot) lat() float64 { return s.sumLat / float64(s.n) }
func (s *spot) lon() float64 { return s.sumLon / float64(s.n) }

// project maps lat/lon to an approximate km plane (equirectangular).
func project(lat, lon float64) (x, y float64) {
	return lon * 111.32 * math.Cos(lat*math.Pi/180), lat * 111.32
}

// Suggest groups every located photo (all users) that no region covers into
// suggested regions: photos whose RadiusKm circles overlap end up together.
func (s *Service) Suggest(ctx context.Context) ([]Suggestion, error) {
	radius := s.Cfg.DetailRadius
	var cov []coverage
	regs, err := s.regions(ctx, `WHERE kind = 'detail' AND (status != 'failed' OR file IS NOT NULL)`)
	if err != nil {
		return nil, err
	}
	for _, r := range regs {
		cov = append(cov, coverage{
			bbox:    BBox{r.BBox[0], r.BBox[1], r.BBox[2], r.BBox[3]},
			circles: r.Circles, radius: r.RadiusKm,
		})
	}

	rows, err := s.DB.QueryContext(ctx, `SELECT lat, lon, COALESCE(city, ''), COALESCE(country, ''), COALESCE(taken_at_utc, 0)
		FROM media WHERE lat IS NOT NULL AND lon IS NOT NULL AND missing = 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// Snap photos to a grid of radius/2 so dense shoots become one circle.
	snap := radius / 2
	spots := map[[2]int64]*spot{}
	for rows.Next() {
		var lat, lon float64
		var city, country string
		var t int64
		if err := rows.Scan(&lat, &lon, &city, &country, &t); err != nil {
			return nil, err
		}
		covered := false
		for _, c := range cov {
			if c.covers(lat, lon) {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		x, y := project(lat, lon)
		k := [2]int64{int64(math.Floor(x / snap)), int64(math.Floor(y / snap))}
		sp := spots[k]
		if sp == nil {
			sp = &spot{places: map[string]int{}, from: t, to: t}
			spots[k] = sp
		}
		sp.sumLat += lat
		sp.sumLon += lon
		sp.n++
		if city != "" {
			place := city
			if country != "" {
				place += ", " + country
			}
			sp.places[place]++
		}
		if t != 0 && (sp.from == 0 || t < sp.from) {
			sp.from = t
		}
		sp.to = max(sp.to, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Union spots whose circles overlap (centers closer than 2 radii).
	list := make([]*spot, 0, len(spots))
	keys := make([][2]int64, 0, len(spots))
	for k := range spots {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b [2]int64) int {
		if a[0] != b[0] {
			return int(a[0] - b[0])
		}
		return int(a[1] - b[1])
	})
	for _, k := range keys {
		list = append(list, spots[k])
	}
	parent := make([]int, len(list))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	cell := 2 * radius
	grid := map[[2]int64][]int{}
	for i, sp := range list {
		x, y := project(sp.lat(), sp.lon())
		k := [2]int64{int64(math.Floor(x / cell)), int64(math.Floor(y / cell))}
		for dx := int64(-1); dx <= 1; dx++ {
			for dy := int64(-1); dy <= 1; dy++ {
				for _, j := range grid[[2]int64{k[0] + dx, k[1] + dy}] {
					o := list[j]
					if geo.HaversineKm(sp.lat(), sp.lon(), o.lat(), o.lon()) < 2*radius {
						parent[find(i)] = find(j)
					}
				}
			}
		}
		grid[k] = append(grid[k], i)
	}

	groups := map[int][]*spot{}
	var order []int
	for i, sp := range list {
		r := find(i)
		if _, ok := groups[r]; !ok {
			order = append(order, r)
		}
		groups[r] = append(groups[r], sp)
	}
	out := []Suggestion{}
	for _, r := range order {
		g := groups[r]
		sg := Suggestion{RadiusKm: radius, MaxZoom: s.Cfg.DetailMaxZ}
		places := map[string]int{}
		var bb BBox
		for i, sp := range g {
			sg.Photos += sp.n
			sg.Circles = append(sg.Circles, [2]float64{round6(sp.lat()), round6(sp.lon())})
			b := Around(sp.lat(), sp.lon(), radius)
			if i == 0 {
				bb = b
			} else {
				bb = bb.Union(b)
			}
			for p, n := range sp.places {
				places[p] += n
			}
			if sp.from != 0 && (sg.From == 0 || sp.from < sg.From) {
				sg.From = sp.from
			}
			sg.To = max(sg.To, sp.to)
		}
		sg.BBox = [4]float64{bb.MinLon, bb.MinLat, bb.MaxLon, bb.MaxLat}
		for p := range places {
			sg.Places = append(sg.Places, p)
		}
		sort.Slice(sg.Places, func(i, j int) bool {
			a, b := sg.Places[i], sg.Places[j]
			if places[a] != places[b] {
				return places[a] > places[b]
			}
			return a < b
		})
		switch {
		case len(sg.Places) == 0:
			sg.Name = fmt.Sprintf("Area near %.3f, %.3f", sg.Circles[0][0], sg.Circles[0][1])
		case len(sg.Places) == 1:
			sg.Name = sg.Places[0]
		default:
			sg.Name = fmt.Sprintf("%s + %d more", sg.Places[0], len(sg.Places)-1)
		}
		if len(sg.Places) > 10 {
			sg.Places = sg.Places[:10]
		}
		out = append(out, sg)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Photos > out[j].Photos })
	return out, nil
}

func round6(v float64) float64 { return math.Round(v*1e6) / 1e6 }
