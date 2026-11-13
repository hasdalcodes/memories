package metawrite

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"memories/internal/xmp"
)

// MP4/QuickTime writing never moves media data: changed top-level boxes
// (moov, the XMP uuid box) are appended at the end of the file and the old
// ones are turned into 'free' boxes. Chunk offsets inside moov point into
// mdat, which does not move, so they stay valid.

var xmpUUID = []byte{0xBE, 0x7A, 0xCF, 0xCB, 0x97, 0xA9, 0x42, 0xE8, 0x9C, 0x71, 0x99, 0x94, 0x91, 0xE3, 0xAF, 0xAC}

const maxMoov = 256 << 20 // refuse to load absurd moov boxes

type topBox struct {
	typ       string
	off, size int64 // size includes the header
	hdr       int64 // 8 or 16
	sizeZero  bool  // "extends to end of file"
}

func topBoxes(f *os.File) ([]topBox, int64, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	end := st.Size()
	var out []topBox
	var off int64
	for off+8 <= end {
		var h [16]byte
		if _, err := f.ReadAt(h[:8], off); err != nil {
			return nil, 0, err
		}
		b := topBox{typ: string(h[4:8]), off: off, hdr: 8}
		switch sz := int64(binary.BigEndian.Uint32(h[:4])); sz {
		case 0:
			b.size, b.sizeZero = end-off, true
		case 1:
			if _, err := f.ReadAt(h[8:16], off+8); err != nil {
				return nil, 0, err
			}
			b.size, b.hdr = int64(binary.BigEndian.Uint64(h[8:16])), 16
		default:
			b.size = sz
		}
		if b.size < b.hdr || off+b.size > end {
			return nil, 0, fmt.Errorf("MP4: bad box %q at %d", b.typ, off)
		}
		out = append(out, b)
		off += b.size
	}
	if len(out) == 0 || (out[0].typ != "ftyp" && out[0].typ != "wide" && out[0].typ != "free" && out[0].typ != "mdat" && out[0].typ != "moov") {
		return nil, 0, errors.New("not an MP4/QuickTime file")
	}
	return out, end, nil
}

func readBox(f *os.File, b topBox) ([]byte, error) {
	buf := make([]byte, b.size-b.hdr)
	_, err := f.ReadAt(buf, b.off+b.hdr)
	return buf, err
}

func isXMPBox(f *os.File, b topBox) bool {
	if b.typ != "uuid" || b.size < b.hdr+16 {
		return false
	}
	var u [16]byte
	if _, err := f.ReadAt(u[:], b.off+b.hdr); err != nil {
		return false
	}
	return bytes.Equal(u[:], xmpUUID)
}

// mp4XMP returns the XMP packet of an MP4/MOV file (nil if none).
func mp4XMP(path string) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	boxes, _, err := topBoxes(f)
	if err != nil {
		return nil
	}
	for _, b := range boxes {
		if isXMPBox(f, b) && b.size < 16<<20 {
			if d, err := readBox(f, b); err == nil {
				return d[16:]
			}
		}
	}
	return nil
}

// videoChange is the moov-level part of a change.
type videoChange struct {
	UTC      *time.Time // capture instant
	Local    *xmp.Date  // for Apple's creationdate key, when present
	GPS      *[2]float64
	ClearGPS bool
}

func (c videoChange) empty() bool { return c.UTC == nil && c.GPS == nil && !c.ClearGPS }

func writeMP4(path string, vc videoChange, xc xmp.Change) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	boxes, end, err := topBoxes(f)
	if err != nil {
		return err
	}
	// Appending after a size-0 box would make the new box part of it: give
	// it its real size first (only possible when it fits a 32-bit size).
	last := boxes[len(boxes)-1]
	if last.sizeZero {
		if last.size > math.MaxUint32 {
			return errors.New("MP4: last box has no size and is too large to fix")
		}
		var sz [4]byte
		binary.BigEndian.PutUint32(sz[:], uint32(last.size))
		if _, err := f.WriteAt(sz[:], last.off); err != nil {
			return err
		}
	}

	var appendBufs [][]byte
	var freeAt []int64 // offsets of boxes to turn into 'free'
	if !vc.empty() {
		mi := -1
		for i, b := range boxes {
			if b.typ == "moov" {
				mi = i
				break
			}
		}
		if mi < 0 {
			return errors.New("MP4: no moov box")
		}
		if boxes[mi].size > maxMoov {
			return errors.New("MP4: moov box too large")
		}
		body, err := readBox(f, boxes[mi])
		if err != nil {
			return err
		}
		nb, err := editMoov(body, vc)
		if err != nil {
			return err
		}
		appendBufs = append(appendBufs, boxBytes("moov", nb))
		freeAt = append(freeAt, boxes[mi].off)
	}
	if !xc.Empty() {
		var old []byte
		for _, b := range boxes {
			if isXMPBox(f, b) {
				d, err := readBox(f, b)
				if err != nil {
					return err
				}
				if old == nil {
					old = d[16:]
				}
				freeAt = append(freeAt, b.off)
			}
		}
		packet, err := xmp.Update(old, xc, xmp.Options{})
		if err != nil {
			return err
		}
		appendBufs = append(appendBufs, boxBytes("uuid", append(append([]byte{}, xmpUUID...), packet...)))
	}
	if len(appendBufs) == 0 {
		return nil
	}
	// 1. append the new boxes (the old ones still win while both exist)...
	at := end
	for _, b := range appendBufs {
		if _, err := f.WriteAt(b, at); err != nil {
			f.Truncate(end)
			return err
		}
		at += int64(len(b))
	}
	if err := f.Sync(); err != nil {
		return err
	}
	// 2. ...then retire the old ones.
	for _, off := range freeAt {
		if _, err := f.WriteAt([]byte("free"), off+4); err != nil {
			return err
		}
	}
	return f.Sync()
}

func boxBytes(typ string, body []byte) []byte {
	out := make([]byte, 8, 8+len(body))
	binary.BigEndian.PutUint32(out, uint32(8+len(body)))
	copy(out[4:], typ)
	return append(out, body...)
}

type child struct {
	typ  string
	body []byte
}

// children splits a container body into boxes (8-byte headers only; 64-bit
// sizes do not occur inside moov metadata).
func children(b []byte) ([]child, error) {
	var out []child
	for p := 0; p < len(b); {
		if p+8 > len(b) {
			if allZero(b[p:]) { // some writers pad with zeros
				break
			}
			return nil, errors.New("MP4: truncated child box")
		}
		n := int(binary.BigEndian.Uint32(b[p:]))
		if n == 0 && allZero(b[p:]) {
			break
		}
		if n < 8 || p+n > len(b) {
			return nil, fmt.Errorf("MP4: bad child box size %d", n)
		}
		out = append(out, child{typ: string(b[p+4 : p+8]), body: b[p+8 : p+n]})
		p += n
	}
	return out, nil
}

func allZero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}
	return true
}

func join(cs []child) []byte {
	var out []byte
	for _, c := range cs {
		out = append(out, boxBytes(c.typ, c.body)...)
	}
	return out
}

const xyz = "\xa9xyz"

// 1904-01-01, the MP4 epoch.
var mp4Epoch = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)

func editMoov(body []byte, vc videoChange) ([]byte, error) {
	cs, err := children(body)
	if err != nil {
		return nil, err
	}
	udta := -1
	for i := range cs {
		switch cs[i].typ {
		case "mvhd":
			if vc.UTC != nil {
				cs[i].body = setMvhdTime(cs[i].body, *vc.UTC)
			}
		case "udta":
			udta = i
		case "meta":
			if nb, err := editAppleMeta(cs[i].body, vc); err == nil {
				cs[i].body = nb
			}
		}
	}
	if vc.GPS != nil || vc.ClearGPS {
		var uc []child
		if udta >= 0 {
			if uc, err = children(cs[udta].body); err != nil {
				return nil, err
			}
		}
		var kept []child
		for _, c := range uc {
			if c.typ != xyz && c.typ != "loci" { // 3GPP location (ffmpeg writes it for MP4)
				kept = append(kept, c)
			}
		}
		if vc.GPS != nil {
			s := iso6709(vc.GPS[0], vc.GPS[1])
			v := make([]byte, 4, 4+len(s))
			binary.BigEndian.PutUint16(v, uint16(len(s)))
			binary.BigEndian.PutUint16(v[2:], 0x15C7) // language: "eng" packed
			kept = append(kept, child{xyz, append(v, s...)})
		}
		if udta >= 0 {
			cs[udta].body = join(kept)
		} else if len(kept) > 0 {
			cs = append(cs, child{"udta", join(kept)})
		}
	}
	return join(cs), nil
}

func setMvhdTime(b []byte, t time.Time) []byte {
	b = append([]byte(nil), b...)
	secs := uint64(t.UTC().Sub(mp4Epoch) / time.Second)
	if len(b) >= 4 && b[0] == 1 && len(b) >= 20 {
		binary.BigEndian.PutUint64(b[4:], secs)
		binary.BigEndian.PutUint64(b[12:], secs)
	} else if len(b) >= 12 {
		binary.BigEndian.PutUint32(b[4:], uint32(secs))
		binary.BigEndian.PutUint32(b[8:], uint32(secs))
	}
	return b
}

func iso6709(lat, lon float64) string {
	return fmt.Sprintf("%+08.4f%+09.4f/", lat, lon)
}

// editAppleMeta updates QuickTime metadata keys (moov/meta: keys + ilst)
// that already exist: com.apple.quicktime.creationdate and .location.ISO6709.
// Missing keys are not added (mvhd, ©xyz and XMP carry the values).
func editAppleMeta(body []byte, vc videoChange) ([]byte, error) {
	prefix := 0
	if len(body) >= 12 && string(body[8:12]) == "hdlr" {
		prefix = 4 // ISO full box: version + flags
	}
	cs, err := children(body[prefix:])
	if err != nil {
		return nil, err
	}
	var keys []string
	ilst := -1
	for i, c := range cs {
		switch c.typ {
		case "keys":
			if len(c.body) < 8 {
				return nil, errors.New("bad keys box")
			}
			n := int(binary.BigEndian.Uint32(c.body[4:]))
			p := 8
			for k := 0; k < n && p+8 <= len(c.body); k++ {
				sz := int(binary.BigEndian.Uint32(c.body[p:]))
				if sz < 8 || p+sz > len(c.body) {
					return nil, errors.New("bad key")
				}
				keys = append(keys, string(c.body[p+8:p+sz]))
				p += sz
			}
		case "ilst":
			ilst = i
		}
	}
	if ilst < 0 || len(keys) == 0 {
		return body, nil
	}
	items, err := children(cs[ilst].body)
	if err != nil {
		return nil, err
	}
	var out []child
	for _, it := range items {
		idx := int(binary.BigEndian.Uint32([]byte(it.typ))) - 1
		key := ""
		if idx >= 0 && idx < len(keys) {
			key = strings.ToLower(keys[idx])
		}
		switch {
		case key == "com.apple.quicktime.creationdate" && vc.Local != nil:
			off := vc.Local.Offset
			if off == "" {
				off = "+00:00"
			}
			it.body = appleString(vc.Local.Local + strings.ReplaceAll(off, ":", ""))
		case key == "com.apple.quicktime.location.iso6709" && vc.ClearGPS:
			continue
		case key == "com.apple.quicktime.location.iso6709" && vc.GPS != nil:
			it.body = appleString(iso6709(vc.GPS[0], vc.GPS[1]))
		}
		out = append(out, it)
	}
	cs[ilst].body = join(out)
	return append(append([]byte{}, body[:prefix]...), join(cs)...), nil
}

// appleString is an ilst item body: one 'data' box with a UTF-8 value.
func appleString(s string) []byte {
	d := make([]byte, 8, 8+len(s))
	binary.BigEndian.PutUint32(d, 1) // type: UTF-8
	return boxBytes("data", append(d, s...))
}
