package metadata

import (
	"fmt"
	"os"
	"strings"

	"github.com/evanoberholster/imagemeta"
	"github.com/evanoberholster/imagemeta/meta/exif"
)

// ReadPhoto extracts metadata from an image file. A file with no EXIF at all
// is not an error: it returns a Raw with only Kind/Mime set.
func ReadPhoto(path, mime string) (raw Raw, err error) {
	raw = Raw{Kind: Photo, Mime: mime}
	f, err := os.Open(path)
	if err != nil {
		return raw, err
	}
	defer f.Close()

	// The decoder parses untrusted bytes; never let a malformed file crash a scan.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("metadata: decoder panic on %s: %v", path, r)
		}
	}()

	x, derr := imagemeta.Decode(f)
	fill(&raw, x)
	if derr != nil && !raw.HasWall && !raw.HasGPS {
		if derr == imagemeta.ErrNoExif || strings.Contains(derr.Error(), "no exif") {
			return raw, nil
		}
		return raw, fmt.Errorf("metadata: %s: %w", path, derr)
	}
	return raw, nil // partial data with a trailing decode error is still useful
}

func fill(raw *Raw, x exif.Exif) {
	raw.Make = strings.TrimSpace(x.IFD0.Make)
	raw.Model = strings.TrimSpace(x.IFD0.Model)

	raw.Width, raw.Height = int(x.ExifIFD.PixelXDimension), int(x.ExifIFD.PixelYDimension)
	if raw.Width == 0 || raw.Height == 0 {
		raw.Width, raw.Height = int(x.IFD0.ImageWidth), int(x.IFD0.ImageHeight)
	}
	if o := x.IFD0.Orientation; o >= 5 && o <= 8 { // rotated 90/270: swap displayed dimensions
		raw.Width, raw.Height = raw.Height, raw.Width
	}

	// Prefer DateTimeOriginal, then CreateDate (digitized), then ModifyDate.
	t := x.ExifIFD.DateTimeOriginal
	off := x.ExifIFD.OffsetTimeOriginal
	if !plausible(t) {
		t, off = x.ExifIFD.CreateDate, x.ExifIFD.OffsetTimeDigitized
	}
	if !plausible(t) {
		t, off = x.IFD0.ModifyDate, x.IFD0.OffsetTime
	}
	if plausible(t) {
		raw.Wall, raw.HasWall, raw.Offset = t, true, off
	}

	if lat, lon := x.GPS.Latitude(), x.GPS.Longitude(); validGPS(lat, lon) {
		raw.HasGPS, raw.Lat, raw.Lon, raw.Alt = true, lat, lon, float64(x.GPS.Altitude())
	}
	// No EXIF date but a GPS timestamp (always UTC): use it as an absolute instant.
	if !raw.HasWall {
		if g := x.GPS.GPSTimestamp(); plausible(g) {
			raw.UTC, raw.HasUTC = g.UTC(), true
		}
	}
}
