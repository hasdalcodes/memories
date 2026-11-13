package metawrite

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"

	"memories/internal/xmp"
)

var pngSig = []byte("\x89PNG\r\n\x1a\n")

const pngXMPKeyword = "XML:com.adobe.xmp"

type chunk struct {
	typ  string
	data []byte
}

func splitPNG(b []byte) ([]chunk, error) {
	if !bytes.HasPrefix(b, pngSig) {
		return nil, errors.New("not a PNG file")
	}
	var cs []chunk
	p := len(pngSig)
	for p < len(b) {
		if p+12 > len(b) {
			return nil, errors.New("PNG: truncated chunk")
		}
		n := int(binary.BigEndian.Uint32(b[p:]))
		if n < 0 || p+12+n > len(b) {
			return nil, fmt.Errorf("PNG: bad chunk length at %d", p)
		}
		cs = append(cs, chunk{typ: string(b[p+4 : p+8]), data: b[p+8 : p+8+n]})
		p += 12 + n
		if cs[len(cs)-1].typ == "IEND" {
			break
		}
	}
	return cs, nil
}

func isXMPChunk(c chunk) bool {
	return c.typ == "iTXt" && bytes.HasPrefix(c.data, []byte(pngXMPKeyword+"\x00"))
}

// pngXMPText returns the XMP packet from an uncompressed iTXt chunk.
func pngXMPText(c chunk) []byte {
	d := c.data[len(pngXMPKeyword)+1:]
	if len(d) < 2 || d[0] != 0 { // compressed XMP is not used by writers in practice
		return nil
	}
	d = d[2:]
	for i := 0; i < 2; i++ { // language tag, translated keyword
		j := bytes.IndexByte(d, 0)
		if j < 0 {
			return nil
		}
		d = d[j+1:]
	}
	return d
}

func pngXMP(b []byte) []byte {
	cs, err := splitPNG(b)
	if err != nil {
		return nil
	}
	for _, c := range cs {
		if isXMPChunk(c) {
			return pngXMPText(c)
		}
	}
	return nil
}

func writePNG(b []byte, ec exifChange, xc xmp.Change) ([]byte, error) {
	cs, err := splitPNG(b)
	if err != nil {
		return nil, err
	}
	var exif, oldXMP []byte
	var kept []chunk
	for _, c := range cs {
		switch {
		case c.typ == "eXIf" && exif == nil:
			exif = c.data
		case isXMPChunk(c) && oldXMP == nil:
			oldXMP = pngXMPText(c)
		default:
			kept = append(kept, c)
			continue
		}
		kept = append(kept, chunk{typ: c.typ}) // placeholder, filled below
	}
	var partial error
	if !ec.empty() {
		t := newTIFF()
		if exif != nil {
			if t, err = parseTIFF(exif); err != nil {
				return nil, fmt.Errorf("EXIF: %w", err)
			}
		}
		switch nb, err := t.apply(ec); {
		case errors.Is(err, errMakerNote):
			partial = ErrXMPOnly
		case err != nil:
			return nil, fmt.Errorf("EXIF: %w", err)
		default:
			exif = nb
		}
	}
	var xmpData []byte
	if !xc.Empty() {
		packet, err := xmp.Update(oldXMP, xc, xmp.Options{})
		if err != nil {
			return nil, err
		}
		xmpData = append([]byte(pngXMPKeyword+"\x00\x00\x00\x00\x00"), packet...)
	}

	// Rebuild: replaced chunks in their place, new ones before the first IDAT.
	var out []chunk
	putExif, putXMP := exif != nil, xmpData != nil || oldXMP != nil
	for _, c := range kept {
		switch {
		case c.typ == "eXIf" && c.data == nil:
			continue // re-added before IDAT
		case c.typ == "iTXt" && c.data == nil:
			continue
		case c.typ == "IDAT" && (putExif || putXMP):
			if putExif {
				out = append(out, chunk{"eXIf", exif})
				putExif = false
			}
			if putXMP {
				if xmpData == nil {
					xmpData = append([]byte(pngXMPKeyword+"\x00\x00\x00\x00\x00"), oldXMP...)
				}
				out = append(out, chunk{"iTXt", xmpData})
				putXMP = false
			}
		}
		out = append(out, c)
	}
	if putExif || putXMP {
		return nil, errors.New("PNG: no image data")
	}
	var buf bytes.Buffer
	buf.Grow(len(b) + 4096)
	buf.Write(pngSig)
	for _, c := range out {
		binary.Write(&buf, binary.BigEndian, uint32(len(c.data)))
		crc := crc32.NewIEEE()
		crc.Write([]byte(c.typ))
		crc.Write(c.data)
		buf.WriteString(c.typ)
		buf.Write(c.data)
		binary.Write(&buf, binary.BigEndian, crc.Sum32())
	}
	return buf.Bytes(), partial
}
