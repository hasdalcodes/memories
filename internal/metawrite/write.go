// Package metawrite writes capture date, location, title, description and
// keywords into media files in pure Go: EXIF + XMP inside JPEG and PNG,
// mvhd/©xyz/XMP inside MP4 and QuickTime, and an XMP sidecar
// ("IMG_1234.CR2.xmp") for everything else (HEIC, RAW, other videos).
package metawrite

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"memories/internal/xmp"
)

// Date is a capture time: the wall clock where it was taken, its UTC offset
// ("+02:00", "" if unknown) and the instant.
type Date struct {
	Local  string // "2006-01-02T15:04:05"
	Offset string
	UTC    time.Time
}

// Change lists what to write; nil fields are left as they are in the file.
type Change struct {
	Date               *Date
	GPS                *[2]float64 // lat, lon
	ClearGPS           bool
	Title, Description *string   // "" removes
	Keywords           *[]string // empty removes
}

func (c Change) xmp() xmp.Change {
	x := xmp.Change{Title: c.Title, Description: c.Description, Keywords: c.Keywords, GPS: c.GPS, ClearGPS: c.ClearGPS}
	if c.Date != nil {
		x.Date = &xmp.Date{Local: c.Date.Local, Offset: c.Date.Offset}
	}
	return x
}

func (c Change) exif() exifChange {
	e := exifChange{GPS: c.GPS, ClearGPS: c.ClearGPS}
	if c.Date != nil {
		e.Date = &[2]string{strings.NewReplacer("-", ":", "T", " ").Replace(c.Date.Local), c.Date.Offset}
	}
	return e
}

// Target is where a format's metadata goes.
type Target int

const (
	Sidecar Target = iota
	InJPEG
	InPNG
	InMP4
)

// TargetFor picks the target by MIME type (as set by metadata.Classify).
func TargetFor(mime string) Target {
	switch mime {
	case "image/jpeg":
		return InJPEG
	case "image/png":
		return InPNG
	case "video/mp4", "video/quicktime", "video/x-m4v", "video/3gpp":
		return InMP4
	}
	return Sidecar
}

// ErrXMPOnly reports a write that succeeded except for the EXIF date and
// location, which were left unchanged (they went into the XMP only).
var ErrXMPOnly = errors.New("the camera maker note can't be moved safely, so the date and location were written to XMP only")

// SidecarPath is the XMP sidecar of a media file (darktable/digiKam style).
func SidecarPath(path string) string { return path + ".xmp" }

// Write applies c to the file at path (or its sidecar) and returns the path
// that was written.
func Write(path, mime string, c Change) (string, error) {
	if c.Date != nil {
		if _, err := time.Parse("2006-01-02T15:04:05", c.Date.Local); err != nil {
			return "", fmt.Errorf("metawrite: bad date %q", c.Date.Local)
		}
	}
	switch TargetFor(mime) {
	case InJPEG:
		return path, rewrite(path, func(b []byte) ([]byte, error) { return writeJPEG(b, c.exif(), c.xmp()) })
	case InPNG:
		return path, rewrite(path, func(b []byte) ([]byte, error) { return writePNG(b, c.exif(), c.xmp()) })
	case InMP4:
		vc := videoChange{GPS: c.GPS, ClearGPS: c.ClearGPS}
		if c.Date != nil {
			t := c.Date.UTC
			vc.UTC = &t
			vc.Local = &xmp.Date{Local: c.Date.Local, Offset: c.Date.Offset}
		}
		return path, writeMP4(path, vc, c.xmp())
	}
	sc := SidecarPath(path)
	old, err := os.ReadFile(sc)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	out, err := xmp.Update(old, c.xmp(), xmp.Options{Sidecar: true})
	if err != nil {
		return "", fmt.Errorf("sidecar %s: %w", filepath.Base(sc), err)
	}
	return sc, writeAtomic(sc, out, path)
}

// SetJPEGOrientation rewrites the EXIF orientation of an in-memory JPEG.
func SetJPEGOrientation(b []byte, o int) ([]byte, error) { return jpegOrientation(b, o) }

// rewrite replaces a whole file with fn(contents), atomically.
func rewrite(path string, fn func([]byte) ([]byte, error)) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	out, err := fn(b)
	if err != nil && !errors.Is(err, ErrXMPOnly) {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if werr := writeAtomic(path, out, path); werr != nil {
		return werr
	}
	return err
}

// writeAtomic writes data to path through a hidden temp file in the same
// folder, with the permissions of like (or 0644 when like doesn't exist).
func writeAtomic(path string, data []byte, like string) error {
	mode := os.FileMode(0o644)
	if st, err := os.Stat(like); err == nil {
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".memories-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), mode)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// Read returns the XMP properties of a file: its embedded packet (JPEG, PNG,
// MP4/MOV) overlaid with its sidecar, whose fields win. found is false when
// there is neither.
func Read(path, mime string) (p xmp.Props, found bool, err error) {
	var packet []byte
	switch TargetFor(mime) {
	case InJPEG:
		packet = jpegXMP(readHead(path, 1<<20, func(b []byte) bool { _, _, err := splitJPEG(b); return err == nil }))
	case InPNG:
		if b, err := os.ReadFile(path); err == nil {
			packet = pngXMP(b)
		}
	case InMP4:
		packet = mp4XMP(path)
	}
	if len(packet) > 0 {
		if p, err = xmp.Read(packet); err != nil {
			return p, false, err
		}
		found = true
	}
	sc, rerr := os.ReadFile(SidecarPath(path))
	if rerr != nil {
		return p, found, nil
	}
	s, err := xmp.Read(sc)
	if err != nil {
		return p, found, fmt.Errorf("sidecar: %w", err)
	}
	return overlay(p, s), true, nil
}

func overlay(p, s xmp.Props) xmp.Props {
	if s.HasTitle {
		p.Title, p.HasTitle = s.Title, true
	}
	if s.HasDescription {
		p.Description, p.HasDescription = s.Description, true
	}
	if s.HasKeywords {
		p.Keywords, p.HasKeywords = s.Keywords, true
	}
	if s.Date != nil {
		p.Date = s.Date
	}
	if s.HasGPS {
		p.HasGPS, p.Lat, p.Lon = true, s.Lat, s.Lon
	}
	return p
}

// readHead reads the first n bytes of path, or the whole file if ok() says
// the prefix is not enough.
func readHead(path string, n int, ok func([]byte) bool) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	buf := make([]byte, n)
	m, err := io.ReadFull(f, buf)
	buf = buf[:m]
	if err != nil || ok(buf) { // short file: that was all of it
		return buf
	}
	rest, _ := io.ReadAll(f)
	return append(buf, rest...)
}
