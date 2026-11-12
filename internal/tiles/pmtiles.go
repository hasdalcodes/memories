// Package tiles reads, serves and extracts PMTiles v3 vector map archives.
//
// Format: https://github.com/protomaps/PMTiles/blob/main/spec/v3/spec.md
package tiles

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const HeaderLen = 127

// Compression values from the spec.
const (
	CompUnknown = 0
	CompNone    = 1
	CompGzip    = 2
	CompBrotli  = 3
	CompZstd    = 4
)

// Tile types.
const (
	TypeUnknown = 0
	TypeMVT     = 1
)

// Header is the fixed 127-byte PMTiles v3 header.
type Header struct {
	RootOffset, RootLength         uint64
	MetadataOffset, MetadataLength uint64
	LeafOffset, LeafLength         uint64
	DataOffset, DataLength         uint64
	AddressedTiles, TileEntries    uint64
	TileContents                   uint64
	Clustered                      bool
	InternalCompression            uint8
	TileCompression                uint8
	TileType                       uint8
	MinZoom, MaxZoom               uint8
	MinLonE7, MinLatE7             int32
	MaxLonE7, MaxLatE7             int32
	CenterZoom                     uint8
	CenterLonE7, CenterLatE7       int32
}

var ErrNotPMTiles = errors.New("tiles: not a PMTiles v3 archive")

func ParseHeader(b []byte) (Header, error) {
	var h Header
	if len(b) < HeaderLen || string(b[:7]) != "PMTiles" || b[7] != 3 {
		return h, ErrNotPMTiles
	}
	u := func(o int) uint64 { return binary.LittleEndian.Uint64(b[o:]) }
	i := func(o int) int32 { return int32(binary.LittleEndian.Uint32(b[o:])) }
	h = Header{
		RootOffset: u(8), RootLength: u(16), MetadataOffset: u(24), MetadataLength: u(32),
		LeafOffset: u(40), LeafLength: u(48), DataOffset: u(56), DataLength: u(64),
		AddressedTiles: u(72), TileEntries: u(80), TileContents: u(88),
		Clustered: b[96] == 1, InternalCompression: b[97], TileCompression: b[98], TileType: b[99],
		MinZoom: b[100], MaxZoom: b[101],
		MinLonE7: i(102), MinLatE7: i(106), MaxLonE7: i(110), MaxLatE7: i(114),
		CenterZoom: b[118], CenterLonE7: i(119), CenterLatE7: i(123),
	}
	return h, nil
}

func (h Header) Bytes() []byte {
	b := make([]byte, HeaderLen)
	copy(b, "PMTiles")
	b[7] = 3
	u := func(o int, v uint64) { binary.LittleEndian.PutUint64(b[o:], v) }
	i := func(o int, v int32) { binary.LittleEndian.PutUint32(b[o:], uint32(v)) }
	u(8, h.RootOffset)
	u(16, h.RootLength)
	u(24, h.MetadataOffset)
	u(32, h.MetadataLength)
	u(40, h.LeafOffset)
	u(48, h.LeafLength)
	u(56, h.DataOffset)
	u(64, h.DataLength)
	u(72, h.AddressedTiles)
	u(80, h.TileEntries)
	u(88, h.TileContents)
	if h.Clustered {
		b[96] = 1
	}
	b[97], b[98], b[99], b[100], b[101] = h.InternalCompression, h.TileCompression, h.TileType, h.MinZoom, h.MaxZoom
	i(102, h.MinLonE7)
	i(106, h.MinLatE7)
	i(110, h.MaxLonE7)
	i(114, h.MaxLatE7)
	b[118] = h.CenterZoom
	i(119, h.CenterLonE7)
	i(123, h.CenterLatE7)
	return b
}

// Entry is one directory entry. RunLength 0 means Offset/Length point at a
// leaf directory (relative to LeafOffset); otherwise at tile data (relative
// to DataOffset) shared by RunLength consecutive tile ids.
type Entry struct {
	TileID    uint64
	Offset    uint64
	Length    uint32
	RunLength uint32
}

// ParseDirectory decodes an uncompressed directory.
func ParseDirectory(b []byte) ([]Entry, error) {
	r := bytes.NewReader(b)
	n, err := binary.ReadUvarint(r)
	if err != nil {
		return nil, fmt.Errorf("tiles: directory: %w", err)
	}
	if n > uint64(len(b)) { // every entry takes at least one byte per field
		return nil, errors.New("tiles: directory: bad entry count")
	}
	es := make([]Entry, n)
	var last uint64
	for k := range es {
		d, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, err
		}
		last += d
		es[k].TileID = last
	}
	for k := range es {
		v, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, err
		}
		es[k].RunLength = uint32(v)
	}
	for k := range es {
		v, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, err
		}
		es[k].Length = uint32(v)
	}
	for k := range es {
		v, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, err
		}
		if v == 0 && k > 0 {
			es[k].Offset = es[k-1].Offset + uint64(es[k-1].Length)
		} else {
			es[k].Offset = v - 1
		}
	}
	return es, nil
}

// SerializeDirectory encodes entries (sorted by TileID), uncompressed.
func SerializeDirectory(es []Entry) []byte {
	var b []byte
	b = binary.AppendUvarint(b, uint64(len(es)))
	var last uint64
	for _, e := range es {
		b = binary.AppendUvarint(b, e.TileID-last)
		last = e.TileID
	}
	for _, e := range es {
		b = binary.AppendUvarint(b, uint64(e.RunLength))
	}
	for _, e := range es {
		b = binary.AppendUvarint(b, uint64(e.Length))
	}
	for k, e := range es {
		if k > 0 && e.Offset == es[k-1].Offset+uint64(es[k-1].Length) {
			b = binary.AppendUvarint(b, 0)
		} else {
			b = binary.AppendUvarint(b, e.Offset+1)
		}
	}
	return b
}

// findTile returns the entry covering id (binary search), if any.
func findTile(es []Entry, id uint64) (Entry, bool) {
	lo, hi := 0, len(es)-1
	for lo <= hi {
		m := (lo + hi) / 2
		switch {
		case id > es[m].TileID:
			lo = m + 1
		case id < es[m].TileID:
			hi = m - 1
		default:
			return es[m], true
		}
	}
	// hi is the last entry with TileID < id.
	if hi >= 0 {
		e := es[hi]
		if e.RunLength == 0 || id-e.TileID < uint64(e.RunLength) {
			return e, true
		}
	}
	return Entry{}, false
}

// Decompress undoes a PMTiles compression (directories, metadata or tiles).
func Decompress(b []byte, comp uint8) ([]byte, error) { return decompress(b, comp) }

func decompress(b []byte, comp uint8) ([]byte, error) {
	switch comp {
	case CompNone, CompUnknown:
		return b, nil
	case CompGzip:
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		return io.ReadAll(io.LimitReader(zr, 64<<20))
	}
	return nil, fmt.Errorf("tiles: unsupported compression %d", comp)
}

func compress(b []byte, comp uint8) ([]byte, error) {
	switch comp {
	case CompNone, CompUnknown:
		return b, nil
	case CompGzip:
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		if _, err := zw.Write(b); err != nil {
			return nil, err
		}
		if err := zw.Close(); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	return nil, fmt.Errorf("tiles: unsupported compression %d", comp)
}

// RangeReader reads byte ranges from a local or remote archive.
type RangeReader interface {
	ReadRange(ctx context.Context, off, n uint64) ([]byte, error)
}
