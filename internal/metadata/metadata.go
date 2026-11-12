// Package metadata extracts capture time, GPS and camera info from photos
// (pure Go, via imagemeta) and videos (via ffprobe).
package metadata

import (
	"path/filepath"
	"strings"
	"time"
)

type Kind string

const (
	Photo Kind = "photo"
	Video Kind = "video"
)

// Raw is what a reader extracts, before date/timezone resolution.
type Raw struct {
	Kind          Kind
	Mime          string
	Width, Height int
	Duration      float64 // seconds, videos only
	VideoCodec    string  // ffprobe codec_name, videos only
	AudioCodec    string

	// Wall is the capture wall-clock time (fields only; its Location is ignored).
	Wall    time.Time
	HasWall bool
	// Offset is the UTC offset recorded alongside Wall, if any.
	Offset *time.Location
	// UTC is set when the source records an absolute instant (e.g. MP4 creation_time).
	UTC    time.Time
	HasUTC bool

	HasGPS        bool
	Lat, Lon, Alt float64
	Make, Model   string
}

var photoExt = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png",
	".heic": "image/heic", ".heif": "image/heif", ".avif": "image/avif",
	".tif": "image/tiff", ".tiff": "image/tiff", ".dng": "image/x-adobe-dng",
	".cr2": "image/x-canon-cr2", ".cr3": "image/x-canon-cr3", ".crw": "image/x-canon-crw",
	".nef": "image/x-nikon-nef", ".nrw": "image/x-nikon-nrw", ".arw": "image/x-sony-arw",
	".srf": "image/x-sony-srf", ".sr2": "image/x-sony-sr2", ".orf": "image/x-olympus-orf",
	".rw2": "image/x-panasonic-rw2", ".raf": "image/x-fuji-raf", ".pef": "image/x-pentax-pef",
}

var videoExt = map[string]string{
	".mp4": "video/mp4", ".m4v": "video/x-m4v", ".mov": "video/quicktime",
	".3gp": "video/3gpp", ".mkv": "video/x-matroska", ".avi": "video/x-msvideo",
	".mts": "video/mp2t", ".m2ts": "video/mp2t", ".webm": "video/webm",
}

// Classify returns the media kind and MIME type for a path by extension.
func Classify(path string) (Kind, string, bool) {
	ext := strings.ToLower(filepath.Ext(path))
	if m, ok := photoExt[ext]; ok {
		return Photo, m, true
	}
	if m, ok := videoExt[ext]; ok {
		return Video, m, true
	}
	return "", "", false
}

// validGPS rejects missing/null-island/out-of-range coordinates.
func validGPS(lat, lon float64) bool {
	if lat == 0 && lon == 0 {
		return false
	}
	return lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180
}

// plausible rejects obviously bogus camera clocks (unset clocks report 1970/2000/etc.).
func plausible(t time.Time) bool {
	return !t.IsZero() && t.Year() >= 1990 && t.Before(time.Now().Add(48*time.Hour))
}
