package tiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
)

// Archive reads tiles from a PMTiles v3 archive.
type Archive struct {
	rr     RangeReader
	Header Header
	root   []Entry

	mu     sync.Mutex
	leaves map[uint64][]Entry // leaf directory cache by offset
	order  []uint64
}

const maxCachedLeaves = 64

// OpenArchive reads the header and root directory.
func OpenArchive(ctx context.Context, rr RangeReader) (*Archive, error) {
	// The spec keeps header + root directory within the first 16 KiB.
	b, err := rr.ReadRange(ctx, 0, 16384)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	h, err := ParseHeader(b)
	if err != nil {
		return nil, err
	}
	if h.RootOffset+h.RootLength > uint64(len(b)) {
		return nil, fmt.Errorf("tiles: root directory outside the first 16 KiB")
	}
	raw, err := decompress(b[h.RootOffset:h.RootOffset+h.RootLength], h.InternalCompression)
	if err != nil {
		return nil, err
	}
	root, err := ParseDirectory(raw)
	if err != nil {
		return nil, err
	}
	return &Archive{rr: rr, Header: h, root: root, leaves: map[uint64][]Entry{}}, nil
}

func (a *Archive) leaf(ctx context.Context, off uint64, n uint32) ([]Entry, error) {
	a.mu.Lock()
	es, ok := a.leaves[off]
	a.mu.Unlock()
	if ok {
		return es, nil
	}
	b, err := a.rr.ReadRange(ctx, a.Header.LeafOffset+off, uint64(n))
	if err != nil {
		return nil, err
	}
	raw, err := decompress(b, a.Header.InternalCompression)
	if err != nil {
		return nil, err
	}
	if es, err = ParseDirectory(raw); err != nil {
		return nil, err
	}
	a.mu.Lock()
	if _, ok := a.leaves[off]; !ok {
		a.leaves[off] = es
		a.order = append(a.order, off)
		if len(a.order) > maxCachedLeaves {
			delete(a.leaves, a.order[0])
			a.order = a.order[1:]
		}
	}
	a.mu.Unlock()
	return es, nil
}

// Locate returns the data entry for a tile id (Offset relative to DataOffset).
func (a *Archive) Locate(ctx context.Context, id uint64) (Entry, bool, error) {
	dir := a.root
	for depth := 0; depth < 4; depth++ {
		e, ok := findTile(dir, id)
		if !ok {
			return Entry{}, false, nil
		}
		if e.RunLength > 0 {
			return e, true, nil
		}
		var err error
		if dir, err = a.leaf(ctx, e.Offset, e.Length); err != nil {
			return Entry{}, false, err
		}
	}
	return Entry{}, false, errors.New("tiles: directory nesting too deep")
}

// Tile returns the raw (still compressed, see Header.TileCompression) tile
// bytes, or nil if the archive has no such tile.
func (a *Archive) Tile(ctx context.Context, z uint8, x, y uint32) ([]byte, error) {
	if z < a.Header.MinZoom || z > a.Header.MaxZoom || x >= 1<<z || y >= 1<<z {
		return nil, nil
	}
	e, ok, err := a.Locate(ctx, ZxyToID(z, x, y))
	if err != nil || !ok {
		return nil, err
	}
	return a.rr.ReadRange(ctx, a.Header.DataOffset+e.Offset, uint64(e.Length))
}

// Metadata returns the decompressed JSON metadata.
func (a *Archive) Metadata(ctx context.Context) ([]byte, error) {
	if a.Header.MetadataLength == 0 {
		return []byte("{}"), nil
	}
	b, err := a.rr.ReadRange(ctx, a.Header.MetadataOffset, a.Header.MetadataLength)
	if err != nil {
		return nil, err
	}
	return decompress(b, a.Header.InternalCompression)
}

// Walk calls fn for every tile entry with lo <= TileID < hi, in id order.
// Leaf directories that cannot contain such ids are skipped. Entries whose
// run straddles the bounds are passed whole; callers clip if needed.
func (a *Archive) Walk(ctx context.Context, lo, hi uint64, fn func(Entry) error) error {
	return a.walk(ctx, a.root, lo, hi, fn, 0)
}

func (a *Archive) walk(ctx context.Context, dir []Entry, lo, hi uint64, fn func(Entry) error, depth int) error {
	if depth > 3 {
		return errors.New("tiles: directory nesting too deep")
	}
	for k, e := range dir {
		if e.TileID >= hi {
			break
		}
		// Upper bound of ids this entry can cover.
		end := uint64(1<<63 - 1)
		if k+1 < len(dir) {
			end = dir[k+1].TileID
		}
		if e.RunLength > 0 {
			end = min(end, e.TileID+uint64(e.RunLength))
		}
		if end <= lo {
			continue
		}
		if e.RunLength > 0 {
			if err := fn(e); err != nil {
				return err
			}
			continue
		}
		sub, err := a.leaf(ctx, e.Offset, e.Length)
		if err != nil {
			return err
		}
		if err := a.walk(ctx, sub, lo, hi, fn, depth+1); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// FileReader reads ranges from a local file.
type FileReader struct{ F *os.File }

func (r FileReader) ReadRange(_ context.Context, off, n uint64) ([]byte, error) {
	b := make([]byte, n)
	k, err := r.F.ReadAt(b, int64(off))
	if err == io.EOF && k > 0 {
		return b[:k], io.ErrUnexpectedEOF
	}
	return b[:k], err
}

// HTTPReader reads ranges from a remote archive with HTTP Range requests. It
// pins the first ETag it sees so a file replaced mid-read is detected.
type HTTPReader struct {
	URL    string
	Client *http.Client
	UA     string

	mu   sync.Mutex
	etag string
}

var ErrChanged = errors.New("tiles: remote archive changed while reading")

func (r *HTTPReader) ReadRange(ctx context.Context, off, n uint64) ([]byte, error) {
	if n == 0 {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+n-1))
	if r.UA != "" {
		req.Header.Set("User-Agent", r.UA)
	}
	c := r.Client
	if c == nil {
		c = http.DefaultClient
	}
	res, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusPartialContent {
		return nil, fmt.Errorf("tiles: %s: range request got HTTP %d", r.URL, res.StatusCode)
	}
	if et := strings.TrimPrefix(res.Header.Get("ETag"), "W/"); et != "" {
		r.mu.Lock()
		if r.etag == "" {
			r.etag = et
		}
		changed := r.etag != et
		r.mu.Unlock()
		if changed {
			return nil, ErrChanged
		}
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, int64(n)+1))
	if err != nil {
		return nil, err
	}
	if uint64(len(b)) != n {
		if uint64(len(b)) < n {
			return b, io.ErrUnexpectedEOF
		}
		return nil, fmt.Errorf("tiles: range request returned %d bytes, want %d", len(b), n)
	}
	return b, nil
}
