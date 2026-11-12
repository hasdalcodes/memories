// Package trips suggests trip boundaries from time and distance gaps and
// merges them with trips the user defined by hand.
package trips

import (
	"sort"
	"time"

	"memories/internal/geo"
)

// Point is one media item on the timeline.
type Point struct {
	T        time.Time
	HasGPS   bool
	Lat, Lon float64
}

// Params control auto-splitting.
type Params struct {
	TimeGap time.Duration // a pause longer than this starts a new trip
	DistKm  float64       // a jump between consecutive geotagged items larger than this starts a new trip
}

var DefaultParams = Params{TimeGap: 12 * time.Hour, DistKm: 200}

// Span is a trip's time range (inclusive) and how many items it holds.
type Span struct {
	Start, End time.Time
	Count      int
}

// Suggest splits time-sorted-or-not points into trips.
func Suggest(pts []Point, p Params) []Span {
	if len(pts) == 0 {
		return nil
	}
	s := append([]Point(nil), pts...)
	sort.Slice(s, func(i, j int) bool { return s[i].T.Before(s[j].T) })

	var out []Span
	cur := Span{Start: s[0].T, End: s[0].T, Count: 1}
	var lastGeo *Point
	if s[0].HasGPS {
		lastGeo = &s[0]
	}
	for i := 1; i < len(s); i++ {
		pt := &s[i]
		split := pt.T.Sub(s[i-1].T) > p.TimeGap
		if split {
			lastGeo = nil // a new trip must not compare distance against the previous one
		}
		if !split && pt.HasGPS && lastGeo != nil && p.DistKm > 0 &&
			geo.HaversineKm(lastGeo.Lat, lastGeo.Lon, pt.Lat, pt.Lon) > p.DistKm {
			split = true
		}
		if split {
			out = append(out, cur)
			cur = Span{Start: pt.T, End: pt.T}
		}
		cur.End = pt.T
		cur.Count++
		if pt.HasGPS {
			lastGeo = pt
		}
	}
	return append(out, cur)
}

// Merge returns auto spans with any part overlapping a manual span removed.
// Manual trips always win; auto spans fully inside one are dropped, and auto
// spans straddling a manual boundary are clipped (and dropped if left empty
// of the original points).
func Merge(manual, auto []Span, pts []Point) []Span {
	var out []Span
	for _, a := range auto {
		pieces := []Span{a}
		for _, m := range manual {
			var next []Span
			for _, pc := range pieces {
				next = append(next, subtract(pc, m)...)
			}
			pieces = next
		}
		for _, pc := range pieces {
			if n := countIn(pts, pc); n > 0 {
				out = append(out, tighten(pts, pc, n))
			}
		}
	}
	return out
}

func subtract(a, m Span) []Span {
	if m.End.Before(a.Start) || m.Start.After(a.End) {
		return []Span{a}
	}
	var out []Span
	if a.Start.Before(m.Start) {
		out = append(out, Span{Start: a.Start, End: m.Start.Add(-time.Nanosecond)})
	}
	if a.End.After(m.End) {
		out = append(out, Span{Start: m.End.Add(time.Nanosecond), End: a.End})
	}
	return out
}

func in(t time.Time, s Span) bool { return !t.Before(s.Start) && !t.After(s.End) }

func countIn(pts []Point, s Span) int {
	n := 0
	for _, p := range pts {
		if in(p.T, s) {
			n++
		}
	}
	return n
}

// tighten shrinks s to the first/last point it actually contains.
func tighten(pts []Point, s Span, n int) Span {
	out := Span{Count: n}
	for _, p := range pts {
		if !in(p.T, s) {
			continue
		}
		if out.Start.IsZero() || p.T.Before(out.Start) {
			out.Start = p.T
		}
		if p.T.After(out.End) {
			out.End = p.T
		}
	}
	return out
}
