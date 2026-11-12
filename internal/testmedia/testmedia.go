// Package testmedia generates small media files with exact metadata for tests.
package testmedia

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"os"
	"time"
)

// EXIF describes the tags written into a generated JPEG.
type EXIF struct {
	Make, Model string
	Taken       time.Time // wall clock written as DateTimeOriginal (zero = omit)
	Offset      string    // OffsetTimeOriginal like "+02:00" ("" = omit)
	GPS         bool
	Lat, Lon    float64
}

// WriteJPEG writes a w×h JPEG with the given EXIF to path, and sets its mtime.
func WriteJPEG(path string, w, h int, e EXIF, mtime time.Time) error {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 255 / w), uint8(y * 255 / h), 128, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		return err
	}
	b := buf.Bytes()
	app1 := exifSegment(e)
	out := append(append(append([]byte{}, b[:2]...), app1...), b[2:]...) // after SOI
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return err
	}
	if !mtime.IsZero() {
		return os.Chtimes(path, mtime, mtime)
	}
	return nil
}

type entry struct {
	tag, typ uint16
	count    uint32
	data     []byte // value bytes (inlined if <= 4)
	ptr      *int   // if set, value is an offset to fill in later
}

const (
	tASCII    = 2
	tLong     = 4
	tRational = 5
)

func ascii(s string) []byte { return append([]byte(s), 0) }

func rationals(vals ...[2]uint32) []byte {
	b := make([]byte, 8*len(vals))
	for i, v := range vals {
		binary.BigEndian.PutUint32(b[i*8:], v[0])
		binary.BigEndian.PutUint32(b[i*8+4:], v[1])
	}
	return b
}

func dms(deg float64) []byte {
	deg = math.Abs(deg)
	d := math.Floor(deg)
	m := math.Floor((deg - d) * 60)
	s := ((deg-d)*60 - m) * 60
	return rationals([2]uint32{uint32(d), 1}, [2]uint32{uint32(m), 1}, [2]uint32{uint32(math.Round(s * 10000)), 10000})
}

// exifSegment builds a big-endian TIFF/EXIF APP1 segment.
func exifSegment(e EXIF) []byte {
	var ifd0, exifIFD, gpsIFD []entry
	if e.Make != "" {
		ifd0 = append(ifd0, entry{tag: 0x010f, typ: tASCII, data: ascii(e.Make)})
	}
	if e.Model != "" {
		ifd0 = append(ifd0, entry{tag: 0x0110, typ: tASCII, data: ascii(e.Model)})
	}
	if !e.Taken.IsZero() {
		exifIFD = append(exifIFD, entry{tag: 0x9003, typ: tASCII, data: ascii(e.Taken.Format("2006:01:02 15:04:05"))})
	}
	if e.Offset != "" {
		exifIFD = append(exifIFD, entry{tag: 0x9011, typ: tASCII, data: ascii(e.Offset)})
	}
	if e.GPS {
		latRef, lonRef := "N", "E"
		if e.Lat < 0 {
			latRef = "S"
		}
		if e.Lon < 0 {
			lonRef = "W"
		}
		gpsIFD = []entry{
			{tag: 0x0000, typ: 1, count: 4, data: []byte{2, 3, 0, 0}}, // GPSVersionID (BYTE)
			{tag: 0x0001, typ: tASCII, data: ascii(latRef)},
			{tag: 0x0002, typ: tRational, count: 3, data: dms(e.Lat)},
			{tag: 0x0003, typ: tASCII, data: ascii(lonRef)},
			{tag: 0x0004, typ: tRational, count: 3, data: dms(e.Lon)},
		}
	}
	var exifPtr, gpsPtr int
	if len(exifIFD) > 0 {
		ifd0 = append(ifd0, entry{tag: 0x8769, typ: tLong, count: 1, ptr: &exifPtr})
	}
	if len(gpsIFD) > 0 {
		ifd0 = append(ifd0, entry{tag: 0x8825, typ: tLong, count: 1, ptr: &gpsPtr})
	}

	// Layout: header(8) | IFD0 | ExifIFD | GPSIFD, each followed by its out-of-line data.
	size := func(es []entry) int {
		n := 2 + 12*len(es) + 4
		for _, e := range es {
			if len(e.data) > 4 {
				n += len(e.data) + len(e.data)%2
			}
		}
		return n
	}
	off0 := 8
	exifPtr = off0 + size(ifd0)
	gpsPtr = exifPtr + size(exifIFD)

	var t bytes.Buffer
	t.Write([]byte("MM\x00\x2a"))
	binary.Write(&t, binary.BigEndian, uint32(off0))
	writeIFD(&t, ifd0, off0)
	if len(exifIFD) > 0 {
		writeIFD(&t, exifIFD, exifPtr)
	}
	if len(gpsIFD) > 0 {
		writeIFD(&t, gpsIFD, gpsPtr)
	}

	payload := append([]byte("Exif\x00\x00"), t.Bytes()...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(payload)+2))
	return append(seg, payload...)
}

func writeIFD(t *bytes.Buffer, es []entry, start int) {
	binary.Write(t, binary.BigEndian, uint16(len(es)))
	dataOff := start + 2 + 12*len(es) + 4
	var extra bytes.Buffer
	for _, e := range es {
		count := e.count
		if count == 0 {
			count = uint32(len(e.data))
		}
		binary.Write(t, binary.BigEndian, e.tag)
		binary.Write(t, binary.BigEndian, e.typ)
		binary.Write(t, binary.BigEndian, count)
		switch {
		case e.ptr != nil:
			binary.Write(t, binary.BigEndian, uint32(*e.ptr))
		case len(e.data) <= 4:
			v := make([]byte, 4)
			copy(v, e.data)
			t.Write(v)
		default:
			binary.Write(t, binary.BigEndian, uint32(dataOff+extra.Len()))
			extra.Write(e.data)
			if len(e.data)%2 == 1 {
				extra.WriteByte(0)
			}
		}
	}
	binary.Write(t, binary.BigEndian, uint32(0)) // next IFD
	t.Write(extra.Bytes())
}

// JPEGBytes returns an encoded w×h gradient JPEG with no metadata.
func JPEGBytes(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 255 / w), uint8(y * 255 / h), 64, 255})
		}
	}
	var buf bytes.Buffer
	jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85})
	return buf.Bytes()
}

// WriteRawLike writes a TIFF-structured file (as CR2/NEF/ARW/DNG are) whose
// IFD0 strip is an embedded w×h JPEG preview, with the given EXIF orientation.
func WriteRawLike(path string, w, h, orientation int) error {
	preview := JPEGBytes(w, h)
	var ptr int
	ifd0 := []entry{
		{tag: 0x010f, typ: tASCII, data: ascii("Canon")},
		{tag: 0x0111, typ: tLong, count: 1, ptr: &ptr},                        // StripOffsets
		{tag: 0x0112, typ: 3, count: 1, data: []byte{0, byte(orientation)}},   // Orientation (SHORT)
		{tag: 0x0117, typ: tLong, count: 1, data: be32(uint32(len(preview)))}, // StripByteCounts
	}
	var t bytes.Buffer
	t.Write([]byte("MM\x00\x2a"))
	binary.Write(&t, binary.BigEndian, uint32(8))
	size := 2 + 12*len(ifd0) + 4 + len("Canon\x00")
	ptr = 8 + size
	writeIFD(&t, ifd0, 8)
	t.Write(preview)
	return os.WriteFile(path, t.Bytes(), 0o644)
}

func be32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}
