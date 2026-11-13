package metawrite

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
)

// EXIF editing rebuilds the TIFF block in the usual forward order (IFD0,
// its values, Exif IFD, values, maker note, Interop, GPS, IFD1, thumbnail):
// streaming readers (including the scanner's) only follow offsets forward.
//
// Maker notes are opaque and often hold offsets relative to the TIFF header,
// so they are put back at their original offset whenever the rebuilt data
// before them fits; otherwise they move and, when they are a plain
// TIFF-relative IFD, their offsets are adjusted. A maker note that can't be
// moved safely stops the EXIF write (the XMP is still written).

const (
	tagExifIFD     = 0x8769
	tagGPSIFD      = 0x8825
	tagInteropIFD  = 0xA005
	tagMakerNote   = 0x927C
	tagThumbOffset = 0x0201
	tagThumbLength = 0x0202
	tagOrientation = 0x0112
	tagDTO         = 0x9003 // DateTimeOriginal
	tagCreateDate  = 0x9004 // DateTimeDigitized
	tagOffsetOrig  = 0x9011
	tagOffsetDigit = 0x9012
	tagGPSVersion  = 0x0000
	tagGPSLatRef   = 0x0001
	tagGPSLat      = 0x0002
	tagGPSLonRef   = 0x0003
	tagGPSLon      = 0x0004
	tagGPSAltRef   = 0x0005
	tagGPSAlt      = 0x0006
	typeByte       = 1
	typeASCII      = 2
	typeShort      = 3
	typeLong       = 4
	typeRational   = 5
	typeUndefined  = 7
	maxIFDEntries  = 1000
	maxIFDDepth    = 4
)

var (
	errNotTIFF     = errors.New("not a TIFF/EXIF block")
	errMakerNote   = errors.New("the camera maker note can't be moved safely")
	errTiffTooBig  = errors.New("metadata block would exceed 64 KB")
	errUnsupported = errors.New("unsupported EXIF layout")
)

var typeSize = map[uint16]int{1: 1, 2: 1, 3: 2, 4: 4, 5: 8, 6: 1, 7: 1, 8: 2, 9: 4, 10: 8, 11: 4, 12: 8, 13: 4}

type entry struct {
	tag, typ uint16
	count    uint32
	value    []byte // the value bytes (inline or not)
	child    *ifd   // sub-IFD for pointer tags
	origOff  int    // original offset of an out-of-line value (maker note)
}

type ifd struct {
	entries []entry
	next    *ifd // IFD1 after IFD0
}

type tiff struct {
	bo   binary.ByteOrder
	ifd0 *ifd
}

func parseTIFF(b []byte) (*tiff, error) {
	if len(b) < 8 {
		return nil, errNotTIFF
	}
	t := &tiff{}
	switch string(b[:2]) {
	case "II":
		t.bo = binary.LittleEndian
	case "MM":
		t.bo = binary.BigEndian
	default:
		return nil, errNotTIFF
	}
	if t.bo.Uint16(b[2:]) != 42 {
		return nil, errNotTIFF
	}
	p := &parser{b: b, bo: t.bo, seen: map[uint32]bool{}}
	root, err := p.ifd(t.bo.Uint32(b[4:]), 0, true)
	if err != nil {
		return nil, err
	}
	t.ifd0 = root
	return t, nil
}

func newTIFF() *tiff { return &tiff{bo: binary.LittleEndian, ifd0: &ifd{}} }

type parser struct {
	b    []byte
	bo   binary.ByteOrder
	seen map[uint32]bool
}

func (p *parser) ifd(off uint32, depth int, chain bool) (*ifd, error) {
	if depth > maxIFDDepth || p.seen[off] {
		return nil, errUnsupported
	}
	p.seen[off] = true
	if off < 8 || int(off)+2 > len(p.b) {
		return nil, fmt.Errorf("IFD offset %d out of range", off)
	}
	n := int(p.bo.Uint16(p.b[off:]))
	end := int(off) + 2 + n*12
	if n > maxIFDEntries || end+4 > len(p.b) {
		return nil, fmt.Errorf("IFD at %d truncated", off)
	}
	d := &ifd{}
	var thumbOff, thumbLen = -1, -1
	for i := 0; i < n; i++ {
		q := int(off) + 2 + i*12
		e := entry{tag: p.bo.Uint16(p.b[q:]), typ: p.bo.Uint16(p.b[q+2:]), count: p.bo.Uint32(p.b[q+4:])}
		sz, ok := typeSize[e.typ]
		if !ok || uint64(sz)*uint64(e.count) > uint64(len(p.b)) {
			continue // unknown type or nonsense count: drop the entry
		}
		n := sz * int(e.count)
		if n <= 4 {
			e.value = append([]byte(nil), p.b[q+8:q+8+n]...)
		} else {
			vo := int(p.bo.Uint32(p.b[q+8:]))
			if vo < 0 || vo+n > len(p.b) {
				continue // dangling value
			}
			e.value = append([]byte(nil), p.b[vo:vo+n]...)
			e.origOff = vo
		}
		switch e.tag {
		case tagExifIFD, tagGPSIFD, tagInteropIFD:
			if (e.typ != typeLong && e.typ != 13) || e.count != 1 {
				continue
			}
			child, err := p.ifd(p.bo.Uint32(e.value), depth+1, false)
			if err != nil {
				continue // a broken sub-IFD is dropped rather than copied blindly
			}
			e.child = child
		case tagThumbOffset:
			if e.count == 1 {
				thumbOff = int(p.u32(e))
			}
		case tagThumbLength:
			if e.count == 1 {
				thumbLen = int(p.u32(e))
			}
		}
		d.entries = append(d.entries, e)
	}
	// The thumbnail is a blob referenced by offset + length: keep its bytes.
	if i := find(d.entries, tagThumbOffset); i >= 0 {
		if thumbOff < 0 || thumbLen <= 0 || thumbOff+thumbLen > len(p.b) {
			d.entries = remove(d.entries, tagThumbOffset, tagThumbLength)
		} else {
			d.entries[i].value = append([]byte(nil), p.b[thumbOff:thumbOff+thumbLen]...)
		}
	}
	if chain {
		if next := p.bo.Uint32(p.b[end:]); next != 0 {
			if d.next, _ = p.ifd(next, depth+1, false); d.next != nil {
				d.next.next = nil
			}
		}
	}
	return d, nil
}

func (p *parser) u32(e entry) uint32 {
	if e.typ == typeShort {
		return uint32(p.bo.Uint16(e.value))
	}
	return p.bo.Uint32(e.value)
}

func find(es []entry, tag uint16) int {
	for i, e := range es {
		if e.tag == tag {
			return i
		}
	}
	return -1
}

func set(es []entry, e entry) []entry {
	if i := find(es, e.tag); i >= 0 {
		es[i] = e
		return es
	}
	return append(es, e)
}

func remove(es []entry, tags ...uint16) []entry {
	out := es[:0]
	for _, e := range es {
		keep := true
		for _, t := range tags {
			if e.tag == t {
				keep = false
			}
		}
		if keep {
			out = append(out, e)
		}
	}
	return out
}

func ascii(tag uint16, s string) entry {
	d := append([]byte(s), 0)
	return entry{tag: tag, typ: typeASCII, count: uint32(len(d)), value: d}
}

func (t *tiff) rationals(tag uint16, v ...[2]uint32) entry {
	d := make([]byte, 8*len(v))
	for i, r := range v {
		t.bo.PutUint32(d[i*8:], r[0])
		t.bo.PutUint32(d[i*8+4:], r[1])
	}
	return entry{tag: tag, typ: typeRational, count: uint32(len(v)), value: d}
}

func (t *tiff) child(parent *ifd, tag uint16) *ifd {
	if i := find(parent.entries, tag); i >= 0 && parent.entries[i].child != nil {
		return parent.entries[i].child
	}
	c := &ifd{}
	parent.entries = append(parent.entries, entry{tag: tag, typ: typeLong, count: 1, value: make([]byte, 4), child: c})
	return c
}

// exifChange is what the EXIF block should say; nil fields are untouched.
type exifChange struct {
	Date        *[2]string // "2006:01:02 15:04:05", offset "+02:00" ("" = none)
	GPS         *[2]float64
	ClearGPS    bool
	Orientation int // 1..8, 0 = untouched
}

func (c exifChange) empty() bool {
	return c.Date == nil && c.GPS == nil && !c.ClearGPS && c.Orientation == 0
}

// apply edits the block and returns the new bytes.
func (t *tiff) apply(c exifChange) ([]byte, error) {
	d0 := t.ifd0
	if c.Orientation != 0 {
		v := make([]byte, 2)
		t.bo.PutUint16(v, uint16(c.Orientation))
		d0.entries = set(d0.entries, entry{tag: tagOrientation, typ: typeShort, count: 1, value: v})
	}
	if c.Date != nil {
		ex := t.child(d0, tagExifIFD)
		ex.entries = set(ex.entries, ascii(tagDTO, c.Date[0]))
		ex.entries = set(ex.entries, ascii(tagCreateDate, c.Date[0]))
		if c.Date[1] != "" {
			ex.entries = set(ex.entries, ascii(tagOffsetOrig, c.Date[1]))
			ex.entries = set(ex.entries, ascii(tagOffsetDigit, c.Date[1]))
		} else {
			ex.entries = remove(ex.entries, tagOffsetOrig, tagOffsetDigit)
		}
	}
	switch {
	case c.ClearGPS:
		d0.entries = remove(d0.entries, tagGPSIFD)
	case c.GPS != nil:
		gps := t.child(d0, tagGPSIFD)
		gps.entries = remove(gps.entries, tagGPSLatRef, tagGPSLat, tagGPSLonRef, tagGPSLon, tagGPSAltRef, tagGPSAlt)
		if find(gps.entries, tagGPSVersion) < 0 {
			gps.entries = append(gps.entries, entry{tag: tagGPSVersion, typ: typeByte, count: 4, value: []byte{2, 3, 0, 0}})
		}
		lat, lon := c.GPS[0], c.GPS[1]
		latRef, lonRef := "N", "E"
		if lat < 0 {
			latRef, lat = "S", -lat
		}
		if lon < 0 {
			lonRef, lon = "W", -lon
		}
		gps.entries = append(gps.entries, ascii(tagGPSLatRef, latRef), t.rationals(tagGPSLat, dms(lat)...),
			ascii(tagGPSLonRef, lonRef), t.rationals(tagGPSLon, dms(lon)...))
	}
	return t.encode()
}

// encode lays the block out in forward order.
func (t *tiff) encode() ([]byte, error) {
	w := &writer{bo: t.bo, b: make([]byte, 8)}
	copy(w.b, map[bool]string{true: "II", false: "MM"}[t.bo == binary.LittleEndian])
	t.bo.PutUint16(w.b[2:], 42)
	off, err := w.ifd(t.ifd0, true)
	if err != nil {
		return nil, err
	}
	t.bo.PutUint32(w.b[4:], off)
	return w.b, nil
}

type writer struct {
	bo binary.ByteOrder
	b  []byte
}

func (w *writer) align() {
	if len(w.b)%2 == 1 {
		w.b = append(w.b, 0)
	}
}

// ifd writes d (and everything it references after it); returns its offset.
func (w *writer) ifd(d *ifd, root bool) (uint32, error) {
	es := d.entries
	sort.SliceStable(es, func(i, j int) bool { return es[i].tag < es[j].tag })
	w.align()
	start := len(w.b)
	w.b = append(w.b, make([]byte, 2+12*len(es)+4)...)
	w.bo.PutUint16(w.b[start:], uint16(len(es)))
	slot := func(i int) []byte { return w.b[start+2+12*i : start+2+12*i+12] }
	for i, e := range es {
		s := slot(i)
		w.bo.PutUint16(s, e.tag)
		w.bo.PutUint16(s[2:], e.typ)
		w.bo.PutUint32(s[4:], e.count)
	}
	// Plain values first, in tag order.
	for i, e := range es {
		if e.child != nil || e.tag == tagMakerNote || e.tag == tagThumbOffset {
			continue
		}
		if len(e.value) <= 4 {
			copy(slot(i)[8:], e.value)
			continue
		}
		w.align()
		w.bo.PutUint32(slot(i)[8:], uint32(len(w.b)))
		w.b = append(w.b, e.value...)
	}
	// Maker note: back at its original offset when the data so far fits.
	if i := find(es, tagMakerNote); i >= 0 {
		e := es[i]
		if len(e.value) <= 4 {
			copy(slot(i)[8:], e.value)
		} else {
			if e.origOff >= len(w.b) && e.origOff%2 == 0 {
				w.b = append(w.b, make([]byte, e.origOff-len(w.b))...)
			} else {
				w.align()
				moved, err := relocateMakerNote(e.value, e.origOff, len(w.b), w.bo)
				if err != nil {
					return 0, err
				}
				e.value = moved
			}
			w.bo.PutUint32(slot(i)[8:], uint32(len(w.b)))
			w.b = append(w.b, e.value...)
		}
	}
	for i, e := range es {
		if e.child == nil {
			continue
		}
		off, err := w.ifd(e.child, false)
		if err != nil {
			return 0, err
		}
		w.bo.PutUint32(slot(i)[8:], off)
	}
	if root && d.next != nil {
		next, err := w.ifd(d.next, false)
		if err != nil {
			return 0, err
		}
		w.bo.PutUint32(w.b[start+2+12*len(es):], next)
	}
	// Thumbnail last (it is the largest blob).
	if i := find(es, tagThumbOffset); i >= 0 {
		w.align()
		v := make([]byte, 4)
		w.bo.PutUint32(v, uint32(len(w.b)))
		if es[i].typ == typeShort {
			return 0, errUnsupported // a SHORT offset can't address the block
		}
		copy(slot(i)[8:], v)
		w.b = append(w.b, es[i].value...)
	}
	if len(w.b) > maxSegment-len(exifHeader)-2 {
		return 0, errTiffTooBig
	}
	return uint32(start), nil
}

// relocateMakerNote moves a maker note from offset from to offset to. Notes
// that are an IFD whose value offsets are relative to the TIFF header get
// those offsets shifted; notes with offsets relative to themselves need
// nothing; anything else is refused.
func relocateMakerNote(mn []byte, from, to int, bo binary.ByteOrder) ([]byte, error) {
	out := append([]byte(nil), mn...)
	// Self-contained formats (own TIFF header or offsets from the note start).
	for _, h := range []string{"Nikon\x00\x02", "OLYMPUS\x00", "OM SYSTEM\x00", "FUJIFILM", "Apple iOS\x00", "SIGMA\x00", "LEICA\x00"} {
		if len(mn) >= len(h) && string(mn[:len(h)]) == h {
			return out, nil
		}
	}
	// Header-prefixed IFDs (Sony, Panasonic, Pentax AOC) or bare IFDs (Canon,
	// Samsung, ...): try the usual starts.
	for _, start := range []int{0, 12, 6} {
		if fixIFDOffsets(out, start, from, to, bo) {
			return out, nil
		}
	}
	return nil, errMakerNote
}

// fixIFDOffsets checks that mn[start:] is an IFD whose out-of-line values
// all point inside the note (TIFF-relative), then shifts them. Offsets that
// are all relative to the note itself need no change.
func fixIFDOffsets(mn []byte, start, from, to int, bo binary.ByteOrder) bool {
	if start+2 > len(mn) {
		return false
	}
	n := int(bo.Uint16(mn[start:]))
	if n == 0 || n > 512 || start+2+12*n > len(mn) {
		return false
	}
	type ref struct{ at, off int }
	var refs []ref
	absolute, relative := true, true
	for i := 0; i < n; i++ {
		q := start + 2 + 12*i
		typ := bo.Uint16(mn[q+2:])
		sz, ok := typeSize[typ]
		if !ok {
			return false
		}
		size := sz * int(bo.Uint32(mn[q+4:]))
		if size <= 4 {
			continue
		}
		off := int(bo.Uint32(mn[q+8:]))
		if off < from || off+size > from+len(mn) {
			absolute = false
		}
		if off+size > len(mn) {
			relative = false
		}
		refs = append(refs, ref{q + 8, off})
	}
	switch {
	case len(refs) == 0 || (relative && !absolute):
		return true
	case absolute:
		for _, r := range refs {
			bo.PutUint32(mn[r.at:], uint32(r.off-from+to))
		}
		return true
	}
	return false
}

// dms splits decimal degrees into degree, minute and second rationals
// (seconds to 1/10000).
func dms(v float64) [][2]uint32 {
	d := math.Floor(v)
	m := math.Floor((v - d) * 60)
	s := math.Round(((v-d)*60 - m) * 60 * 10000)
	if s >= 600000 { // rounding carried into the next minute
		s -= 600000
		m++
	}
	if m >= 60 {
		m -= 60
		d++
	}
	return [][2]uint32{{uint32(d), 1}, {uint32(m), 1}, {uint32(s), 10000}}
}
