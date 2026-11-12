package tiles

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// LatLon is a point in degrees.
type LatLon struct{ Lat, Lon float64 }

// Selection describes which tiles to extract.
type Selection struct {
	MinZoom, MaxZoom uint8
	All              bool     // every tile in the zoom range (the world base map)
	Circles          []LatLon // otherwise: tiles touching these circles
	RadiusKm         float64
}

// BBox returns the area covered by the selection.
func (s Selection) BBox() BBox {
	if s.All || len(s.Circles) == 0 {
		return BBox{-180, -85.0511, 180, 85.0511}
	}
	b := Around(s.Circles[0].Lat, s.Circles[0].Lon, s.RadiusKm)
	for _, c := range s.Circles[1:] {
		b = b.Union(Around(c.Lat, c.Lon, s.RadiusKm))
	}
	return b
}

// Plan lists the tiles of an extract and where their bytes come from.
type Plan struct {
	Selection Selection
	Tiles     uint64 // addressed tiles
	Bytes     uint64 // unique tile data bytes to download
	Header    Header // source header
	ids       []uint64
	src       map[uint64]srcRef // tile id -> source data
}

type srcRef struct {
	off uint64 // relative to source DataOffset
	n   uint32
}

// MaxPlanTiles bounds a single extract (about a 400×400 km box at z14).
const MaxPlanTiles = 2_000_000

// PlanExtract resolves a selection against a source archive (no tile data
// is read, only directories).
func PlanExtract(ctx context.Context, a *Archive, sel Selection) (*Plan, error) {
	if sel.MinZoom > sel.MaxZoom {
		return nil, errors.New("tiles: min zoom above max zoom")
	}
	sel.MinZoom = max(sel.MinZoom, a.Header.MinZoom)
	sel.MaxZoom = min(sel.MaxZoom, a.Header.MaxZoom)
	p := &Plan{Selection: sel, Header: a.Header, src: map[uint64]srcRef{}}
	add := func(id uint64, e Entry) {
		if _, ok := p.src[id]; !ok {
			p.src[id] = srcRef{e.Offset, e.Length}
			p.ids = append(p.ids, id)
		}
	}
	if sel.All {
		lo, hi := LevelStart(sel.MinZoom), LevelStart(sel.MaxZoom+1)
		err := a.Walk(ctx, lo, hi, func(e Entry) error {
			for id := max(e.TileID, lo); id < e.TileID+uint64(e.RunLength) && id < hi; id++ {
				add(id, e)
			}
			if len(p.ids) > MaxPlanTiles {
				return ErrTooBig
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	} else {
		if len(sel.Circles) == 0 || sel.RadiusKm <= 0 {
			return nil, errors.New("tiles: empty selection")
		}
		seen := map[uint64]bool{}
		for z := sel.MinZoom; z <= sel.MaxZoom; z++ {
			for _, c := range sel.Circles {
				r := Around(c.Lat, c.Lon, sel.RadiusKm).Tiles(z)
				if uint64(r.MaxX-r.MinX+1)*uint64(r.MaxY-r.MinY+1) > MaxPlanTiles {
					return nil, ErrTooBig
				}
				for x := r.MinX; x <= r.MaxX; x++ {
					for y := r.MinY; y <= r.MaxY; y++ {
						id := ZxyToID(z, x, y)
						if seen[id] {
							continue
						}
						seen[id] = true
						if len(seen) > MaxPlanTiles {
							return nil, ErrTooBig
						}
						e, ok, err := a.Locate(ctx, id)
						if err != nil {
							return nil, err
						}
						if ok {
							add(id, e)
						}
					}
				}
			}
		}
	}
	slices.Sort(p.ids)
	p.Tiles = uint64(len(p.ids))
	uniq := map[uint64]bool{}
	for _, id := range p.ids {
		r := p.src[id]
		if !uniq[r.off] {
			uniq[r.off] = true
			p.Bytes += uint64(r.n)
		}
	}
	return p, nil
}

var ErrTooBig = fmt.Errorf("tiles: area too large (more than %d tiles); use a smaller radius or max zoom", MaxPlanTiles)

// copyRange is one contiguous source range and where its pieces go.
type copyRange struct {
	srcOff uint64 // relative to source DataOffset
	n      uint64
	pieces []piece
}

type piece struct {
	srcOff, dstOff uint64 // srcOff relative to source DataOffset, dstOff to output DataOffset
	n              uint32
}

// Download tuning.
var (
	rangeGap      uint64 = 32 << 10 // merge ranges separated by less than this
	rangeMax      uint64 = 4 << 20  // but never fetch more than this at once
	fetchWorkers         = 4
	fetchAttempts        = 4
	retryBackoff         = time.Second
)

// Write downloads the planned tiles from src and writes a clustered PMTiles
// archive to path (atomically, via path+".part"). progress gets the fraction
// of tile bytes written so far.
func (p *Plan) Write(ctx context.Context, src RangeReader, metadata []byte, path string, progress func(float64)) error {
	if len(p.ids) == 0 {
		return errors.New("tiles: nothing to extract here")
	}
	// Output contents in order of first use, so the archive is clustered.
	dstOf := map[uint64]uint64{} // source offset -> output offset
	var entries []Entry
	var pieces []piece
	var dataLen uint64
	for _, id := range p.ids {
		r := p.src[id]
		dst, ok := dstOf[r.off]
		if !ok {
			dst = dataLen
			dstOf[r.off] = dst
			dataLen += uint64(r.n)
			pieces = append(pieces, piece{r.off, dst, r.n})
		}
		if n := len(entries); n > 0 {
			last := &entries[n-1]
			if last.Offset == dst && last.TileID+uint64(last.RunLength) == id {
				last.RunLength++
				continue
			}
		}
		entries = append(entries, Entry{TileID: id, Offset: dst, Length: r.n, RunLength: 1})
	}

	h := p.Header
	root, leaves, err := buildDirectories(entries, h.InternalCompression)
	if err != nil {
		return err
	}
	meta, err := compress(metadata, h.InternalCompression)
	if err != nil {
		return err
	}
	b := p.Selection.BBox()
	out := Header{
		RootOffset: HeaderLen, RootLength: uint64(len(root)),
		Clustered:           true,
		InternalCompression: h.InternalCompression, TileCompression: h.TileCompression, TileType: h.TileType,
		MinZoom: p.Selection.MinZoom, MaxZoom: p.Selection.MaxZoom,
		MinLonE7: e7(b.MinLon), MinLatE7: e7(b.MinLat), MaxLonE7: e7(b.MaxLon), MaxLatE7: e7(b.MaxLat),
		CenterZoom:  p.Selection.MinZoom,
		CenterLonE7: e7((b.MinLon + b.MaxLon) / 2), CenterLatE7: e7((b.MinLat + b.MaxLat) / 2),
		AddressedTiles: p.Tiles, TileEntries: uint64(len(entries)), TileContents: uint64(len(pieces)),
	}
	out.MetadataOffset = out.RootOffset + out.RootLength
	out.MetadataLength = uint64(len(meta))
	out.LeafOffset = out.MetadataOffset + out.MetadataLength
	out.LeafLength = uint64(len(leaves))
	out.DataOffset = out.LeafOffset + out.LeafLength
	out.DataLength = dataLen

	tmp := path + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	for _, part := range [][]byte{out.Bytes(), root, meta, leaves} {
		if _, err := f.Write(part); err != nil {
			return err
		}
	}
	if err := f.Truncate(int64(out.DataOffset + dataLen)); err != nil {
		return err
	}

	// Fetch contents in source order, merging nearby ranges.
	slices.SortFunc(pieces, func(a, b piece) int { return cmpU64(a.srcOff, b.srcOff) })
	var ranges []copyRange
	for _, pc := range pieces {
		if n := len(ranges); n > 0 {
			r := &ranges[n-1]
			end := r.srcOff + r.n
			if pc.srcOff >= end && pc.srcOff-end <= rangeGap && pc.srcOff+uint64(pc.n)-r.srcOff <= rangeMax {
				r.n = pc.srcOff + uint64(pc.n) - r.srcOff
				r.pieces = append(r.pieces, pc)
				continue
			}
		}
		ranges = append(ranges, copyRange{srcOff: pc.srcOff, n: uint64(pc.n), pieces: []piece{pc}})
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var done atomic.Uint64
	var firstErr error
	var errOnce sync.Once
	fail := func(err error) { errOnce.Do(func() { firstErr = err; cancel() }) }
	work := make(chan copyRange)
	var wg sync.WaitGroup
	for range fetchWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range work {
				buf, err := fetchRetry(ctx, src, h.DataOffset+r.srcOff, r.n)
				if err != nil {
					fail(err)
					continue
				}
				for _, pc := range r.pieces {
					lo := pc.srcOff - r.srcOff
					if _, err := f.WriteAt(buf[lo:lo+uint64(pc.n)], int64(out.DataOffset+pc.dstOff)); err != nil {
						fail(err)
						break
					}
					d := done.Add(uint64(pc.n))
					if progress != nil {
						progress(float64(d) / float64(dataLen))
					}
				}
			}
		}()
	}
feed:
	for _, r := range ranges {
		select {
		case work <- r:
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

func fetchRetry(ctx context.Context, src RangeReader, off, n uint64) ([]byte, error) {
	var err error
	for attempt := 0; attempt < fetchAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(retryBackoff * time.Duration(1<<(attempt-1))):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		var b []byte
		b, err = src.ReadRange(ctx, off, n)
		if err == nil && uint64(len(b)) == n {
			return b, nil
		}
		if err == nil {
			err = fmt.Errorf("tiles: short read (%d of %d bytes)", len(b), n)
		}
		if errors.Is(err, ErrChanged) || ctx.Err() != nil {
			return nil, err
		}
	}
	return nil, err
}

func cmpU64(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func e7(deg float64) int32 { return int32(math.Round(deg * 1e7)) }

// rootLimit is the spec's budget for header + root directory.
var rootLimit = 16384 - HeaderLen

// buildDirectories serializes entries into a root directory, splitting them
// into leaf directories when the root alone would exceed rootLimit.
func buildDirectories(entries []Entry, comp uint8) (root, leaves []byte, err error) {
	root, err = compress(SerializeDirectory(entries), comp)
	if err != nil || len(root) <= rootLimit {
		return root, nil, err
	}
	for leafSize := 4096.0; ; leafSize *= 1.2 {
		n := int(leafSize)
		var rootEntries []Entry
		leaves = leaves[:0]
		for i := 0; i < len(entries); i += n {
			chunk := entries[i:min(i+n, len(entries))]
			lb, err := compress(SerializeDirectory(chunk), comp)
			if err != nil {
				return nil, nil, err
			}
			rootEntries = append(rootEntries, Entry{TileID: chunk[0].TileID, Offset: uint64(len(leaves)), Length: uint32(len(lb))})
			leaves = append(leaves, lb...)
		}
		if root, err = compress(SerializeDirectory(rootEntries), comp); err != nil {
			return nil, nil, err
		}
		if len(root) <= rootLimit {
			return root, leaves, nil
		}
		if n >= len(entries) {
			return nil, nil, errors.New("tiles: directory too large")
		}
	}
}
