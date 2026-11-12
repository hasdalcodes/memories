package metadata

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image/jpeg"
	"io"
	"os"
	"strings"
)

// IsRaw reports whether mime is a camera RAW format.
func IsRaw(mime string) bool {
	return strings.HasPrefix(mime, "image/x-") // all RAW types (incl. DNG) use image/x-* in Classify
}

// Preview is a JPEG embedded in a RAW file, with the RAW's EXIF orientation
// (embedded previews are stored unrotated).
type Preview struct {
	JPEG        []byte
	Width       int
	Orientation int // EXIF orientation 1..8
}

var ErrNoPreview = errors.New("no usable embedded preview")

const (
	maxIFDs      = 32       // bound the walk on malicious files
	maxEntries   = 1024     // per IFD
	maxPreviewSz = 64 << 20 // bytes
)

// EmbeddedPreview returns the largest JPEG preview embedded in a TIFF-based
// RAW (CR2, NEF, ARW, DNG, PEF, ...) that is at least minWidth wide. It walks
// IFD0, the IFD chain and SubIFDs, considering both strip images and
// JPEGInterchangeFormat thumbnails. Decoding a preview is far cheaper than
// demosaicing the RAW itself.
func EmbeddedPreview(path string, minWidth int) (Preview, error) {
	f, err := os.Open(path)
	if err != nil {
		return Preview{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Preview{}, err
	}
	size := st.Size()

	var hdr [8]byte
	if _, err := f.ReadAt(hdr[:], 0); err != nil {
		return Preview{}, ErrNoPreview
	}
	var bo binary.ByteOrder
	switch string(hdr[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return Preview{}, ErrNoPreview
	}
	// 42 = TIFF; CR2/ORF/RW2 use variants of the magic but keep the IFD layout.
	first := int64(bo.Uint32(hdr[4:]))

	type region struct{ off, n int64 }
	var cands []region
	orientation := 1
	queue := []int64{first}
	seen := map[int64]bool{}
	for len(queue) > 0 && len(seen) < maxIFDs {
		off := queue[0]
		queue = queue[1:]
		if off <= 0 || off+2 > size || seen[off] {
			continue
		}
		seen[off] = true
		isIFD0 := off == first

		var nb [2]byte
		if _, err := f.ReadAt(nb[:], off); err != nil {
			continue
		}
		n := int(bo.Uint16(nb[:]))
		if n == 0 || n > maxEntries || off+2+int64(n)*12+4 > size {
			continue
		}
		buf := make([]byte, n*12+4)
		if _, err := f.ReadAt(buf, off+2); err != nil {
			continue
		}
		var stripOff, stripLen, jpgOff, jpgLen int64
		for i := 0; i < n; i++ {
			e := buf[i*12 : i*12+12]
			tag, typ, count := bo.Uint16(e), bo.Uint16(e[2:]), bo.Uint32(e[4:])
			val := func() int64 { // first value of a SHORT/LONG entry
				if typ == 3 {
					return int64(bo.Uint16(e[8:]))
				}
				if count == 1 {
					return int64(bo.Uint32(e[8:]))
				}
				// Multiple LONGs stored out-of-line: take the first.
				var v [4]byte
				if _, err := f.ReadAt(v[:], int64(bo.Uint32(e[8:]))); err != nil {
					return 0
				}
				return int64(bo.Uint32(v[:]))
			}
			switch tag {
			case 0x0111: // StripOffsets
				stripOff = val()
			case 0x0117: // StripByteCounts
				stripLen = val()
			case 0x0201: // JPEGInterchangeFormat
				jpgOff = val()
			case 0x0202: // JPEGInterchangeFormatLength
				jpgLen = val()
			case 0x0112: // Orientation
				if isIFD0 {
					orientation = int(val())
				}
			case 0x014A: // SubIFDs
				if count == 1 {
					queue = append(queue, int64(bo.Uint32(e[8:])))
				} else if count <= 16 {
					sub := make([]byte, 4*count)
					if _, err := f.ReadAt(sub, int64(bo.Uint32(e[8:]))); err == nil {
						for j := uint32(0); j < count; j++ {
							queue = append(queue, int64(bo.Uint32(sub[4*j:])))
						}
					}
				}
			}
		}
		cands = append(cands, region{stripOff, stripLen}, region{jpgOff, jpgLen})
		queue = append(queue, int64(bo.Uint32(buf[n*12:]))) // next IFD in chain
	}

	var best Preview
	for _, c := range cands {
		if c.off <= 0 || c.n < 1024 || c.n > maxPreviewSz || c.off+c.n > size || int(c.n) <= len(best.JPEG) {
			continue
		}
		b := make([]byte, c.n)
		if _, err := f.ReadAt(b, c.off); err != nil && !errors.Is(err, io.EOF) {
			continue
		}
		if b[0] != 0xFF || b[1] != 0xD8 { // raw sensor data, not a JPEG
			continue
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
		if err != nil || cfg.Width < minWidth {
			continue
		}
		best = Preview{JPEG: b, Width: cfg.Width}
	}
	if best.JPEG == nil {
		return Preview{}, ErrNoPreview
	}
	if orientation < 1 || orientation > 8 {
		orientation = 1
	}
	best.Orientation = orientation
	return best, nil
}
