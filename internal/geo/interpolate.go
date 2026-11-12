package geo

import (
	"math"
	"sort"
	"time"
)

// Fix is a known location at a moment in time.
type Fix struct {
	T        time.Time
	Lat, Lon float64
}

// Guess is an estimated location for an item without GPS.
type Guess struct {
	Lat, Lon   float64
	Confidence float64 // 0..1; lower when neighbors are far apart in time/space
	Before     *Fix
	After      *Fix
}

// Interpolator estimates locations from time-sorted fixes.
type Interpolator struct {
	fixes  []Fix
	Window time.Duration // max time gap to a neighbor for it to be used
}

// NewInterpolator sorts fixes by time. Fixes are copied.
func NewInterpolator(fixes []Fix, window time.Duration) *Interpolator {
	f := append([]Fix(nil), fixes...)
	sort.Slice(f, func(i, j int) bool { return f[i].T.Before(f[j].T) })
	return &Interpolator{fixes: f, Window: window}
}

// Estimate returns a guessed location at t, or ok=false if no fix is within Window.
func (ip *Interpolator) Estimate(t time.Time) (Guess, bool) {
	i := sort.Search(len(ip.fixes), func(i int) bool { return !ip.fixes[i].T.Before(t) })
	var before, after *Fix
	if i > 0 && t.Sub(ip.fixes[i-1].T) <= ip.Window {
		before = &ip.fixes[i-1]
	}
	if i < len(ip.fixes) && ip.fixes[i].T.Sub(t) <= ip.Window {
		after = &ip.fixes[i]
	}
	timeConf := func(d time.Duration) float64 { return 1 - math.Min(1, float64(d)/float64(ip.Window)) }

	switch {
	case before != nil && after != nil:
		span := after.T.Sub(before.T)
		frac := 0.0
		if span > 0 {
			frac = float64(t.Sub(before.T)) / float64(span)
		}
		lat := before.Lat + (after.Lat-before.Lat)*frac
		lon := lerpLon(before.Lon, after.Lon, frac)
		// Confidence drops with time to the nearer neighbor and with distance travelled.
		near := min(t.Sub(before.T), after.T.Sub(t))
		km := HaversineKm(before.Lat, before.Lon, after.Lat, after.Lon)
		conf := timeConf(near) * (1 / (1 + km/10))
		return Guess{Lat: lat, Lon: lon, Confidence: conf, Before: before, After: after}, true
	case before != nil:
		return Guess{Lat: before.Lat, Lon: before.Lon, Confidence: 0.5 * timeConf(t.Sub(before.T)), Before: before}, true
	case after != nil:
		return Guess{Lat: after.Lat, Lon: after.Lon, Confidence: 0.5 * timeConf(after.T.Sub(t)), After: after}, true
	}
	return Guess{}, false
}

// lerpLon interpolates longitude along the shorter way around the antimeridian.
func lerpLon(a, b, frac float64) float64 {
	d := b - a
	if d > 180 {
		d -= 360
	} else if d < -180 {
		d += 360
	}
	v := a + d*frac
	if v > 180 {
		v -= 360
	} else if v < -180 {
		v += 360
	}
	return v
}
