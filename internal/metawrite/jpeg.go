package metawrite

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"memories/internal/xmp"
)

var (
	exifHeader = []byte("Exif\x00\x00")
	xmpHeader  = []byte("http://ns.adobe.com/xap/1.0/\x00")
)

const maxSegment = 65533 // payload bytes in one JPEG marker segment (length field included: 65535)

type segment struct {
	marker byte
	data   []byte // payload after the 2-byte length (nil for standalone markers)
}

// splitJPEG returns the header segments up to (not including) SOS and the
// rest of the file from SOS on, which is kept byte for byte.
func splitJPEG(b []byte) ([]segment, []byte, error) {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return nil, nil, errors.New("not a JPEG file")
	}
	var segs []segment
	p := 2
	for {
		if p+2 > len(b) || b[p] != 0xFF {
			return nil, nil, fmt.Errorf("JPEG: bad marker at %d", p)
		}
		for p+1 < len(b) && b[p+1] == 0xFF { // fill bytes
			p++
		}
		if p+2 > len(b) {
			return nil, nil, errors.New("JPEG: truncated")
		}
		m := b[p+1]
		switch {
		case m == 0xDA || m == 0xD9: // start of scan / end of image
			return segs, b[p:], nil
		case m == 0x01 || (m >= 0xD0 && m <= 0xD7):
			segs = append(segs, segment{marker: m})
			p += 2
			continue
		}
		if p+4 > len(b) {
			return nil, nil, errors.New("JPEG: truncated")
		}
		n := int(binary.BigEndian.Uint16(b[p+2:]))
		if n < 2 || p+2+n > len(b) {
			return nil, nil, fmt.Errorf("JPEG: bad segment length at %d", p)
		}
		segs = append(segs, segment{marker: m, data: b[p+4 : p+2+n]})
		p += 2 + n
	}
}

func (s segment) is(prefix []byte) bool { return s.marker == 0xE1 && bytes.HasPrefix(s.data, prefix) }

// jpegXMP returns the main XMP packet of a JPEG (nil if none).
func jpegXMP(b []byte) []byte {
	segs, _, err := splitJPEG(b)
	if err != nil {
		return nil
	}
	for _, s := range segs {
		if s.is(xmpHeader) {
			return s.data[len(xmpHeader):]
		}
	}
	return nil
}

// writeJPEG returns b with its EXIF block and XMP packet updated.
func writeJPEG(b []byte, ec exifChange, xc xmp.Change) ([]byte, error) {
	segs, rest, err := splitJPEG(b)
	if err != nil {
		return nil, err
	}
	exifAt, xmpAt := -1, -1
	for i, s := range segs {
		if exifAt < 0 && s.is(exifHeader) {
			exifAt = i
		}
		if xmpAt < 0 && s.is(xmpHeader) {
			xmpAt = i
		}
	}
	var partial error
	if !ec.empty() {
		var t *tiff
		if exifAt >= 0 {
			if t, err = parseTIFF(segs[exifAt].data[len(exifHeader):]); err != nil {
				return nil, fmt.Errorf("EXIF: %w", err)
			}
		} else {
			t = newTIFF()
		}
		tb, err := t.apply(ec)
		switch {
		case errors.Is(err, errMakerNote):
			partial = ErrXMPOnly // EXIF left as it was
		case err != nil:
			return nil, fmt.Errorf("EXIF: %w", err)
		case len(exifHeader)+len(tb) > maxSegment:
			return nil, errTiffTooBig
		default:
			seg := segment{marker: 0xE1, data: append(append([]byte{}, exifHeader...), tb...)}
			if exifAt >= 0 {
				segs[exifAt] = seg
			} else {
				exifAt = leadingAPP0(segs)
				segs = insert(segs, exifAt, seg)
				if xmpAt >= exifAt {
					xmpAt++
				}
			}
		}
	}
	if !xc.Empty() {
		var old []byte
		if xmpAt >= 0 {
			old = segs[xmpAt].data[len(xmpHeader):]
		}
		packet, err := xmp.Update(old, xc, xmp.Options{})
		if err != nil {
			return nil, err
		}
		if len(xmpHeader)+len(packet) > maxSegment {
			return nil, errors.New("XMP packet would exceed 64 KB (too many keywords or too long a description)")
		}
		seg := segment{marker: 0xE1, data: append(append([]byte{}, xmpHeader...), packet...)}
		if xmpAt >= 0 {
			segs[xmpAt] = seg
		} else {
			at := leadingAPP0(segs)
			if exifAt >= 0 {
				at = exifAt + 1
			}
			segs = insert(segs, at, seg)
		}
	}
	var out bytes.Buffer
	out.Grow(len(b) + 4096)
	out.Write([]byte{0xFF, 0xD8})
	for _, s := range segs {
		out.Write([]byte{0xFF, s.marker})
		if s.data != nil {
			binary.Write(&out, binary.BigEndian, uint16(len(s.data)+2))
			out.Write(s.data)
		}
	}
	out.Write(rest)
	return out.Bytes(), partial
}

// leadingAPP0 is where EXIF goes in a file without one: after JFIF/JFXX.
func leadingAPP0(segs []segment) int {
	i := 0
	for i < len(segs) && segs[i].marker == 0xE0 {
		i++
	}
	return i
}

func insert(segs []segment, at int, s segment) []segment {
	segs = append(segs, segment{})
	copy(segs[at+1:], segs[at:])
	segs[at] = s
	return segs
}

// jpegOrientation sets the EXIF orientation tag (used after a lossless
// rotation already applied it to the pixels).
func jpegOrientation(b []byte, o int) ([]byte, error) {
	return writeJPEG(b, exifChange{Orientation: o}, xmp.Change{})
}
