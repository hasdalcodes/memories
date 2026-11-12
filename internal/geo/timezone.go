package geo

import (
	"sync"

	"github.com/ringsaturn/tzf"
)

var (
	tzOnce   sync.Once
	tzFinder tzf.F
	tzErr    error
)

// TimezoneAt returns the IANA timezone name at a coordinate, or "" if unknown.
// The embedded boundary data is loaded lazily on first use.
func TimezoneAt(lat, lon float64) string {
	tzOnce.Do(func() { tzFinder, tzErr = tzf.NewDefaultFinder() })
	if tzErr != nil {
		return ""
	}
	return tzFinder.GetTimezoneName(lon, lat) // tzf takes (lng, lat)
}
