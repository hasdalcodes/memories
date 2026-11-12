package metadata

import (
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

type DateSource string

const (
	FromExif     DateSource = "exif"
	FromFilename DateSource = "filename"
	FromMtime    DateSource = "mtime"
)

// TZLookup returns the IANA timezone name at a coordinate ("" if unknown).
type TZLookup func(lat, lon float64) string

// Resolved is the final capture instant and how it was determined.
type Resolved struct {
	TakenUTC  time.Time
	TZ        string // IANA name or fixed offset like "+02:00"
	Source    DateSource
	Uncertain bool
}

// Resolve determines the capture time. Timezone priority: GPS location, then
// the offset recorded in metadata, then defaultTZ. Without a metadata date it
// falls back to a date parsed from the file name, then the file mtime; both
// fallbacks are flagged uncertain.
func Resolve(raw Raw, path string, mtime time.Time, lookup TZLookup, defaultTZ *time.Location) Resolved {
	zone, zoneName := pickZone(raw, lookup, defaultTZ)

	switch {
	case raw.HasWall:
		return Resolved{TakenUTC: inZone(raw.Wall, zone).UTC(), TZ: zoneName, Source: FromExif}
	case raw.HasUTC:
		return Resolved{TakenUTC: raw.UTC.UTC(), TZ: zoneName, Source: FromExif}
	}
	if wall, ok := DateFromFilename(filepath.Base(path)); ok {
		return Resolved{TakenUTC: inZone(wall, zone).UTC(), TZ: zoneName, Source: FromFilename, Uncertain: true}
	}
	return Resolved{TakenUTC: mtime.UTC(), TZ: zoneName, Source: FromMtime, Uncertain: true}
}

func pickZone(raw Raw, lookup TZLookup, def *time.Location) (*time.Location, string) {
	if raw.HasGPS && lookup != nil {
		if name := lookup(raw.Lat, raw.Lon); name != "" {
			if loc, err := time.LoadLocation(name); err == nil {
				return loc, name
			}
		}
	}
	if raw.Offset != nil {
		_, off := time.Date(2000, 1, 1, 0, 0, 0, 0, raw.Offset).Zone()
		return raw.Offset, formatOffset(off)
	}
	return def, def.String()
}

func formatOffset(sec int) string {
	sign := "+"
	if sec < 0 {
		sign, sec = "-", -sec
	}
	return sign + pad2(sec/3600) + ":" + pad2(sec%3600/60)
}

func pad2(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

// inZone reinterprets t's wall-clock fields in loc.
func inZone(t time.Time, loc *time.Location) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), loc)
}

// Matches e.g. IMG_20230514_102233, PXL_20230514_102233123, 2023-05-14 10.22.33,
// Screenshot_2023-05-14-10-22-33, IMG-20230514-WA0001 (date only).
var fnDate = regexp.MustCompile(`(?:^|\D)((?:19|20)\d{2})[-_.]?(\d{2})[-_.]?(\d{2})(?:[ _T.-]?(\d{2})[-_.:h]?(\d{2})[-_.:m]?(\d{2})\d{0,3}(?:\D|$)|(?:\D|$))`)

// DateFromFilename extracts a wall-clock date from a file name.
func DateFromFilename(name string) (time.Time, bool) {
	for _, m := range fnDate.FindAllStringSubmatch(name, -1) {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		var h, mi, s int
		if m[4] != "" {
			h, _ = strconv.Atoi(m[4])
			mi, _ = strconv.Atoi(m[5])
			s, _ = strconv.Atoi(m[6])
		}
		if mo < 1 || mo > 12 || d < 1 || d > 31 || h > 23 || mi > 59 || s > 59 {
			continue
		}
		t := time.Date(y, time.Month(mo), d, h, mi, s, 0, time.UTC)
		if t.Day() != d || !plausible(t) { // rejects Feb 30 etc.
			continue
		}
		return t, true
	}
	return time.Time{}, false
}

// LocalLayout is the stored form of a local capture time (sorts as text).
const LocalLayout = "2006-01-02T15:04:05"

// ZoneByName resolves a stored zone name: an IANA name or a fixed offset "+02:00".
func ZoneByName(name string) *time.Location {
	if len(name) == 6 && (name[0] == '+' || name[0] == '-') && name[3] == ':' {
		h, err1 := strconv.Atoi(name[1:3])
		m, err2 := strconv.Atoi(name[4:6])
		if err1 == nil && err2 == nil {
			off := h*3600 + m*60
			if name[0] == '-' {
				off = -off
			}
			return time.FixedZone(name, off)
		}
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.UTC
}

// Local returns the capture wall-clock time at the place it was taken.
func (r Resolved) Local() string {
	return r.TakenUTC.In(ZoneByName(r.TZ)).Format(LocalLayout)
}
