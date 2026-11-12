package trips

import (
	"testing"
	"time"
)

var t0 = time.Date(2023, 5, 1, 9, 0, 0, 0, time.UTC)

func at(h float64, lat, lon float64) Point {
	return Point{T: t0.Add(time.Duration(h * float64(time.Hour))), HasGPS: true, Lat: lat, Lon: lon}
}

func TestSuggestTimeAndDistanceGaps(t *testing.T) {
	pts := []Point{
		at(0, 52.5, 13.4), at(1, 52.51, 13.41), at(3, 52.52, 13.39), // Berlin day
		{T: t0.Add(4 * time.Hour)}, // no GPS, same day
		at(5, 48.85, 2.35),         // flew to Paris: >200km jump
		at(6, 48.86, 2.34),
		at(48, 48.86, 2.34), // two days later: time gap
	}
	got := Suggest(pts, DefaultParams)
	if len(got) != 3 {
		t.Fatalf("want 3 trips, got %d: %+v", len(got), got)
	}
	if got[0].Count != 4 || got[1].Count != 2 || got[2].Count != 1 {
		t.Errorf("counts: %+v", got)
	}
	if !got[1].Start.Equal(t0.Add(5 * time.Hour)) {
		t.Errorf("paris start: %v", got[1].Start)
	}
	// After a time split, the first geotagged item of the new trip must not be
	// compared against the previous trip's location.
	g := Suggest([]Point{at(0, 48.85, 2.35), {T: t0.Add(100 * time.Hour)}, at(101, 1.5, 2.5)}, DefaultParams)
	if len(g) != 2 || g[1].Count != 2 {
		t.Errorf("geo carried across time split: %+v", g)
	}
	if Suggest(nil, DefaultParams) != nil {
		t.Error("empty input")
	}
}

func TestMergeManualWins(t *testing.T) {
	var pts []Point
	for h := 0; h < 10; h++ {
		pts = append(pts, at(float64(h), 0, 0))
	}
	auto := Suggest(pts, DefaultParams) // one span 0..9h
	manual := []Span{{Start: t0.Add(3 * time.Hour), End: t0.Add(5 * time.Hour)}}
	got := Merge(manual, auto, pts)
	if len(got) != 2 {
		t.Fatalf("want 2 auto pieces around manual trip, got %+v", got)
	}
	if got[0].Count != 3 || !got[0].End.Equal(t0.Add(2*time.Hour)) {
		t.Errorf("left piece: %+v", got[0])
	}
	if got[1].Count != 4 || !got[1].Start.Equal(t0.Add(6*time.Hour)) {
		t.Errorf("right piece: %+v", got[1])
	}
	// Manual trip covering everything removes all auto suggestions.
	if g := Merge([]Span{{Start: t0, End: t0.Add(9 * time.Hour)}}, auto, pts); len(g) != 0 {
		t.Errorf("fully covered: %+v", g)
	}
}
