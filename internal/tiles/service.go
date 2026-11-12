package tiles

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"memories/internal/config"
)

// Service owns the downloaded archives: it serves their tiles, downloads
// the world base map and approved detail regions one at a time, and
// suggests regions around photos.
type Service struct {
	DB     *sql.DB
	Dir    string
	Log    *slog.Logger
	Cfg    config.Tiles
	Client *http.Client // nil = default client with a timeout

	mu       sync.RWMutex
	base     *served
	detail   []*served
	progress map[int64]float64
	current  int64              // region being downloaded (0 = none)
	cancel   context.CancelFunc // cancels the current download

	wake chan struct{}

	remoteMu    sync.Mutex
	remote      *Archive
	remoteBuild string
	remoteURL   string
	remoteAt    time.Time
}

type served struct {
	id         int64
	kind       string
	minZ, maxZ uint8
	bbox       BBox
	build      string
	file       string
	f          *os.File
	a          *Archive
	layers     json.RawMessage
	attrib     string
}

// Region is a base map or detail region as shown to the admin.
type Region struct {
	ID        int64        `json:"id"`
	Kind      string       `json:"kind"`
	Name      string       `json:"name"`
	Status    string       `json:"status"`
	Circles   [][2]float64 `json:"circles,omitempty"`
	RadiusKm  float64      `json:"radius_km,omitempty"`
	MinZoom   int          `json:"min_zoom"`
	MaxZoom   int          `json:"max_zoom"`
	BBox      [4]float64   `json:"bbox"` // min lon, min lat, max lon, max lat
	Build     string       `json:"build,omitempty"`
	Bytes     int64        `json:"bytes"`
	Tiles     int64        `json:"tiles"`
	Error     string       `json:"error,omitempty"`
	Progress  float64      `json:"progress"`
	Served    bool         `json:"served"` // a file is available (maybe older than a pending update)
	UpdatedAt int64        `json:"updated_at"`
}

var (
	ErrNotFound = errors.New("region not found")
	ErrBusy     = errors.New("region is downloading right now")
	ErrInvalid  = errors.New("invalid region")
)

const userAgent = "memories/1 (self-hosted photo library; offline map download)"

// Start opens downloaded archives, queues the base map on first start and
// runs the download worker until ctx ends.
func (s *Service) Start(ctx context.Context) error {
	s.progress = map[int64]float64{}
	s.wake = make(chan struct{}, 1)
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	// Interrupted downloads start over.
	if _, err := s.DB.Exec(`UPDATE tile_regions SET status = 'queued' WHERE status = 'downloading'`); err != nil {
		return err
	}
	rows, err := s.regions(ctx, `WHERE file IS NOT NULL AND status != 'dismissed'`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		sv, err := s.open(ctx, r.ID, r.Kind, r.Build, rowFile(s.DB, r.ID))
		if err != nil {
			s.Log.Warn("tiles: cannot open archive, will download again", "region", r.ID, "err", err)
			s.DB.Exec(`UPDATE tile_regions SET file = NULL, status = 'queued', error = NULL WHERE id = ?`, r.ID)
			continue
		}
		s.install(sv)
	}
	s.removeOrphans()
	if s.Cfg.AutoDownloadBase {
		if err := s.ensureBase(); err != nil {
			return err
		}
	}
	go s.worker(ctx)
	s.poke()
	return nil
}

func rowFile(db *sql.DB, id int64) string {
	var f sql.NullString
	db.QueryRow(`SELECT file FROM tile_regions WHERE id = ?`, id).Scan(&f)
	return f.String
}

// ensureBase queues the world base map if it was never downloaded (or the
// first attempt failed, e.g. offline on first start).
func (s *Service) ensureBase() error {
	now := time.Now().Unix()
	res, err := s.DB.Exec(`INSERT INTO tile_regions(kind, name, status, min_zoom, max_zoom, min_lon, min_lat, max_lon, max_lat, created_at, updated_at)
		SELECT 'base', 'World', 'queued', 0, ?, -180, -85.0511, 180, 85.0511, ?, ?
		WHERE NOT EXISTS (SELECT 1 FROM tile_regions WHERE kind = 'base')`, s.Cfg.BaseMaxZoom, now, now)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_, err = s.DB.Exec(`UPDATE tile_regions SET status = 'queued', error = NULL, updated_at = ? WHERE kind = 'base' AND status = 'failed' AND file IS NULL`, now)
	}
	return err
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) worker(ctx context.Context) {
	for {
		var id int64
		err := s.DB.QueryRowContext(ctx, `SELECT id FROM tile_regions WHERE status = 'queued' ORDER BY kind = 'base' DESC, id LIMIT 1`).Scan(&id)
		if err == nil {
			s.download(ctx, id)
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
			s.Log.Error("tiles: queue", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-time.After(time.Minute):
		}
	}
}

func (s *Service) download(parent context.Context, id int64) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	r, err := s.Get(ctx, id)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.current, s.cancel = id, cancel
	s.progress[id] = 0
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.current, s.cancel = 0, nil
		delete(s.progress, id)
		s.mu.Unlock()
	}()
	s.DB.Exec(`UPDATE tile_regions SET status = 'downloading', error = NULL, updated_at = ? WHERE id = ?`, time.Now().Unix(), id)

	err = s.fetch(ctx, r)
	if err == nil {
		return
	}
	if parent.Err() != nil {
		return // shutting down: stays 'downloading', requeued on next start
	}
	var exists int
	if s.DB.QueryRow(`SELECT 1 FROM tile_regions WHERE id = ?`, id).Scan(&exists) != nil {
		return // deleted while downloading
	}
	s.Log.Error("tiles: download failed", "region", id, "name", r.Name, "err", err)
	s.DB.Exec(`UPDATE tile_regions SET status = 'failed', error = ?, updated_at = ? WHERE id = ?`, err.Error(), time.Now().Unix(), id)
}

func (s *Service) fetch(ctx context.Context, r Region) error {
	t0 := time.Now()
	src, build, url, err := s.source(ctx)
	if err != nil {
		return err
	}
	sel := Selection{MinZoom: uint8(r.MinZoom), MaxZoom: uint8(r.MaxZoom)}
	if r.Kind == "base" {
		sel.All, sel.MaxZoom = true, uint8(s.Cfg.BaseMaxZoom)
	} else {
		sel.RadiusKm = r.RadiusKm
		for _, c := range r.Circles {
			sel.Circles = append(sel.Circles, LatLon{c[0], c[1]})
		}
	}
	plan, err := PlanExtract(ctx, src, sel)
	if err != nil {
		return err
	}
	meta, err := src.Metadata(ctx)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("%s-%d-%s-%d.pmtiles", r.Kind, r.ID, strings.TrimSuffix(build, ".pmtiles"), time.Now().UnixNano())
	s.Log.Info("tiles: downloading", "region", r.ID, "name", r.Name, "build", build, "tiles", plan.Tiles, "mb", plan.Bytes/1e6)
	reader := &HTTPReader{URL: url, Client: s.client(), UA: userAgent}
	err = plan.Write(ctx, reader, meta, filepath.Join(s.Dir, name), func(f float64) {
		s.mu.Lock()
		s.progress[r.ID] = f
		s.mu.Unlock()
	})
	if err != nil {
		return err
	}
	sv, err := s.open(ctx, r.ID, r.Kind, build, name)
	if err != nil {
		os.Remove(filepath.Join(s.Dir, name))
		return err
	}
	st, _ := sv.f.Stat()
	b := sel.BBox()
	res, err := s.DB.Exec(`UPDATE tile_regions SET status = 'ready', file = ?, build = ?, bytes = ?, tiles = ?, error = NULL,
		max_zoom = ?, min_lon = ?, min_lat = ?, max_lon = ?, max_lat = ?, updated_at = ? WHERE id = ?`,
		name, build, st.Size(), plan.Tiles, sel.MaxZoom, b.MinLon, b.MinLat, b.MaxLon, b.MaxLat, time.Now().Unix(), r.ID)
	if n, _ := res.RowsAffected(); err != nil || n == 0 {
		// Deleted meanwhile.
		sv.f.Close()
		os.Remove(filepath.Join(s.Dir, name))
		return err
	}
	s.install(sv)
	s.Log.Info("tiles: ready", "region", r.ID, "name", r.Name, "mb", st.Size()/1e6, "took", time.Since(t0).Round(time.Second))
	return nil
}

func (s *Service) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

// source returns the archive downloads come from: the configured fixed URL,
// or the newest daily build (looked up at most once an hour).
func (s *Service) source(ctx context.Context) (*Archive, string, string, error) {
	s.remoteMu.Lock()
	defer s.remoteMu.Unlock()
	if s.remote != nil && time.Since(s.remoteAt) < time.Hour {
		return s.remote, s.remoteBuild, s.remoteURL, nil
	}
	url, build := s.Cfg.SourceURL, path.Base(s.Cfg.SourceURL)
	if url == "" {
		var err error
		if build, err = s.newestBuild(ctx); err != nil {
			return nil, "", "", err
		}
		url = strings.TrimSuffix(s.Cfg.BuildBaseURL, "/") + "/" + build
	}
	a, err := OpenArchive(ctx, &HTTPReader{URL: url, Client: s.client(), UA: userAgent})
	if err != nil {
		return nil, "", "", fmt.Errorf("open %s: %w", url, err)
	}
	if a.Header.TileType != TypeMVT {
		return nil, "", "", fmt.Errorf("%s: not a vector tile archive", url)
	}
	s.remote, s.remoteBuild, s.remoteURL, s.remoteAt = a, build, url, time.Now()
	return a, build, url, nil
}

func (s *Service) newestBuild(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Cfg.BuildsURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	res, err := s.client().Do(req)
	if err != nil {
		return "", fmt.Errorf("list map builds: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("list map builds: HTTP %d", res.StatusCode)
	}
	var builds []struct {
		Key string `json:"key"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&builds); err != nil {
		return "", fmt.Errorf("list map builds: %w", err)
	}
	newest := ""
	for _, b := range builds {
		if strings.HasSuffix(b.Key, ".pmtiles") && !strings.Contains(b.Key, "/") && b.Key > newest {
			newest = b.Key
		}
	}
	if newest == "" {
		return "", errors.New("list map builds: no builds listed")
	}
	return newest, nil
}

func (s *Service) open(ctx context.Context, id int64, kind, build, file string) (*served, error) {
	if file == "" || strings.ContainsAny(file, `/\`) {
		return nil, errors.New("no file")
	}
	f, err := os.Open(filepath.Join(s.Dir, file))
	if err != nil {
		return nil, err
	}
	a, err := OpenArchive(ctx, FileReader{f})
	if err != nil {
		f.Close()
		return nil, err
	}
	sv := &served{id: id, kind: kind, build: build, file: file, f: f, a: a, minZ: a.Header.MinZoom, maxZ: a.Header.MaxZoom,
		bbox: BBox{float64(a.Header.MinLonE7) / 1e7, float64(a.Header.MinLatE7) / 1e7, float64(a.Header.MaxLonE7) / 1e7, float64(a.Header.MaxLatE7) / 1e7}}
	if m, err := a.Metadata(ctx); err == nil {
		var meta struct {
			VectorLayers json.RawMessage `json:"vector_layers"`
			Attribution  string          `json:"attribution"`
		}
		if json.Unmarshal(m, &meta) == nil {
			sv.layers, sv.attrib = meta.VectorLayers, meta.Attribution
		}
	}
	return sv, nil
}

// install serves sv in place of any archive previously served for its region.
func (s *Service) install(sv *served) {
	s.mu.Lock()
	var old *served
	if sv.kind == "base" {
		old, s.base = s.base, sv
	} else {
		for i, d := range s.detail {
			if d.id == sv.id {
				old = d
				s.detail = slices.Delete(s.detail, i, i+1)
				break
			}
		}
		s.detail = append(s.detail, sv)
	}
	s.mu.Unlock()
	if old != nil && old.file == sv.file {
		go func() { time.Sleep(retireDelay); old.f.Close() }()
		return
	}
	s.retire(old)
}

// retireDelay lets in-flight reads of a replaced archive finish.
var retireDelay = 30 * time.Second

// retire closes and deletes a replaced archive once in-flight reads are done.
func (s *Service) retire(old *served) {
	if old == nil {
		return
	}
	time.AfterFunc(retireDelay, func() {
		old.f.Close()
		if err := os.Remove(filepath.Join(s.Dir, old.file)); err != nil && !os.IsNotExist(err) {
			s.Log.Warn("tiles: remove old archive", "file", old.file, "err", err)
		}
	})
}

// ---- Serving ----

// Tile returns the stored bytes of a tile from source ("base" or
// "detail-<maxzoom>") and their compression. nil means no tile here.
func (s *Service) Tile(ctx context.Context, source string, z uint8, x, y uint32) ([]byte, uint8, error) {
	s.mu.RLock()
	var cands []*served
	if source == "base" {
		if s.base != nil {
			cands = append(cands, s.base)
		}
	} else if mz, ok := strings.CutPrefix(source, "detail-"); ok {
		tb := TileBBox(z, x, y)
		for _, d := range s.detail {
			if strconv.Itoa(int(d.maxZ)) == mz && z >= d.minZ && z <= d.maxZ && d.bbox.Intersects(tb) {
				cands = append(cands, d)
			}
		}
	}
	s.mu.RUnlock()
	for _, c := range cands {
		b, err := c.a.Tile(ctx, z, x, y)
		if err != nil {
			return nil, 0, err
		}
		if b != nil {
			return b, c.a.Header.TileCompression, nil
		}
	}
	return nil, 0, nil
}

// SourceInfo describes one tile source for TileJSON.
type SourceInfo struct {
	ID           string          `json:"id"`
	MinZoom      int             `json:"minzoom"`
	MaxZoom      int             `json:"maxzoom"`
	Bounds       [4]float64      `json:"bounds"`
	Version      string          `json:"version"`
	VectorLayers json.RawMessage `json:"vector_layers,omitempty"`
	Attribution  string          `json:"attribution,omitempty"`
}

// Sources lists what can be drawn right now: the base map (nil until it is
// downloaded) and one source per detail max zoom.
func (s *Service) Sources() (base *SourceInfo, detail []SourceInfo) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.base != nil {
		b := s.base
		base = &SourceInfo{ID: "base", MinZoom: int(b.minZ), MaxZoom: int(b.maxZ), Bounds: [4]float64{-180, -85.0511, 180, 85.0511},
			Version: shortHash(b.file), VectorLayers: b.layers, Attribution: b.attrib}
	}
	groups := map[uint8][]*served{}
	for _, d := range s.detail {
		groups[d.maxZ] = append(groups[d.maxZ], d)
	}
	for mz, ds := range groups {
		info := SourceInfo{ID: fmt.Sprintf("detail-%d", mz), MinZoom: 99, MaxZoom: int(mz)}
		bb := ds[0].bbox
		var files []string
		for _, d := range ds {
			bb = bb.Union(d.bbox)
			info.MinZoom = min(info.MinZoom, int(d.minZ))
			files = append(files, d.file)
			if info.VectorLayers == nil {
				info.VectorLayers, info.Attribution = d.layers, d.attrib
			}
		}
		slices.Sort(files)
		info.Bounds = [4]float64{bb.MinLon, bb.MinLat, bb.MaxLon, bb.MaxLat}
		info.Version = shortHash(strings.Join(files, ","))
		detail = append(detail, info)
	}
	slices.SortFunc(detail, func(a, b SourceInfo) int { return a.MaxZoom - b.MaxZoom })
	return base, detail
}

func shortHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:6])
}

// ---- Regions ----

const regionCols = `id, kind, name, status, circles, radius_km, min_zoom, max_zoom, min_lon, min_lat, max_lon, max_lat,
	COALESCE(build, ''), bytes, tiles, COALESCE(error, ''), file IS NOT NULL, updated_at`

func (s *Service) regions(ctx context.Context, where string, args ...any) ([]Region, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+regionCols+` FROM tile_regions `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Region
	for rows.Next() {
		var r Region
		var circles string
		if err := rows.Scan(&r.ID, &r.Kind, &r.Name, &r.Status, &circles, &r.RadiusKm, &r.MinZoom, &r.MaxZoom,
			&r.BBox[0], &r.BBox[1], &r.BBox[2], &r.BBox[3], &r.Build, &r.Bytes, &r.Tiles, &r.Error, &r.Served, &r.UpdatedAt); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(circles), &r.Circles)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	for i := range out {
		out[i].Progress = s.progress[out[i].ID]
	}
	s.mu.RUnlock()
	return out, nil
}

// List returns the base map first, then detail regions (dismissed last).
func (s *Service) List(ctx context.Context) ([]Region, error) {
	rs, err := s.regions(ctx, `ORDER BY kind = 'base' DESC, status = 'dismissed', name COLLATE NOCASE, id`)
	if rs == nil {
		rs = []Region{}
	}
	return rs, err
}

func (s *Service) Get(ctx context.Context, id int64) (Region, error) {
	rs, err := s.regions(ctx, `WHERE id = ?`, id)
	if err != nil {
		return Region{}, err
	}
	if len(rs) == 0 {
		return Region{}, ErrNotFound
	}
	return rs[0], nil
}

// NewRegion is an admin's approval (or dismissal) of a suggested area.
type NewRegion struct {
	Name     string       `json:"name"`
	Circles  [][2]float64 `json:"circles"`
	RadiusKm float64      `json:"radius_km"`
	MaxZoom  int          `json:"max_zoom"`
}

const maxCircles = 20000

func (s *Service) validate(n *NewRegion, dismiss bool) error {
	n.Name = strings.TrimSpace(n.Name)
	if n.Name == "" || len(n.Name) > 200 {
		return fmt.Errorf("%w: name must be 1-200 characters", ErrInvalid)
	}
	if len(n.Circles) == 0 || len(n.Circles) > maxCircles {
		return fmt.Errorf("%w: 1-%d locations required", ErrInvalid, maxCircles)
	}
	for _, c := range n.Circles {
		if math.IsNaN(c[0]) || math.IsNaN(c[1]) || c[0] < -90 || c[0] > 90 || c[1] < -180 || c[1] > 180 {
			return fmt.Errorf("%w: bad location %v", ErrInvalid, c)
		}
	}
	if n.RadiusKm < 0.5 || n.RadiusKm > 100 {
		return fmt.Errorf("%w: radius must be between 0.5 and 100 km", ErrInvalid)
	}
	if dismiss {
		n.MaxZoom = s.Cfg.DetailMaxZ
	}
	if n.MaxZoom <= s.Cfg.BaseMaxZoom || n.MaxZoom > 15 {
		return fmt.Errorf("%w: max zoom must be %d-15", ErrInvalid, s.Cfg.BaseMaxZoom+1)
	}
	return nil
}

func (n NewRegion) selection(minZ int) Selection {
	sel := Selection{MinZoom: uint8(minZ), MaxZoom: uint8(n.MaxZoom), RadiusKm: n.RadiusKm}
	for _, c := range n.Circles {
		sel.Circles = append(sel.Circles, LatLon{c[0], c[1]})
	}
	return sel
}

func (s *Service) insert(ctx context.Context, n NewRegion, status string) (Region, error) {
	b := n.selection(0).BBox()
	circles, _ := json.Marshal(n.Circles)
	now := time.Now().Unix()
	res, err := s.DB.ExecContext(ctx, `INSERT INTO tile_regions(kind, name, status, circles, radius_km, min_zoom, max_zoom,
		min_lon, min_lat, max_lon, max_lat, created_at, updated_at) VALUES ('detail', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.Name, status, string(circles), n.RadiusKm, s.Cfg.BaseMaxZoom+1, n.MaxZoom, b.MinLon, b.MinLat, b.MaxLon, b.MaxLat, now, now)
	if err != nil {
		return Region{}, err
	}
	id, _ := res.LastInsertId()
	return s.Get(ctx, id)
}

// Approve queues a detail region for download.
func (s *Service) Approve(ctx context.Context, n NewRegion) (Region, error) {
	if err := s.validate(&n, false); err != nil {
		return Region{}, err
	}
	r, err := s.insert(ctx, n, "queued")
	if err == nil {
		s.poke()
	}
	return r, err
}

// Dismiss records that the admin does not want a suggestion; its photos
// stop producing suggestions until the dismissal is deleted.
func (s *Service) Dismiss(ctx context.Context, n NewRegion) (Region, error) {
	if err := s.validate(&n, true); err != nil {
		return Region{}, err
	}
	return s.insert(ctx, n, "dismissed")
}

// Update re-downloads a region (or the base map) from the newest build; the
// current file keeps being served until the new one is ready.
func (s *Service) Update(ctx context.Context, id int64) (Region, error) {
	r, err := s.Get(ctx, id)
	if err != nil {
		return r, err
	}
	if r.Status == "dismissed" {
		return r, fmt.Errorf("%w: dismissed suggestions are not downloaded", ErrInvalid)
	}
	if r.Status == "queued" || r.Status == "downloading" {
		return r, ErrBusy
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE tile_regions SET status = 'queued', error = NULL, updated_at = ? WHERE id = ?`, time.Now().Unix(), id); err != nil {
		return r, err
	}
	s.remoteMu.Lock()
	s.remote = nil // look up the newest build again
	s.remoteMu.Unlock()
	s.poke()
	return s.Get(ctx, id)
}

// Delete removes a detail region (cancelling its download) and its file.
func (s *Service) Delete(ctx context.Context, id int64) error {
	r, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if r.Kind == "base" {
		return fmt.Errorf("%w: the world base map cannot be deleted", ErrInvalid)
	}
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM tile_regions WHERE id = ?`, id); err != nil {
		return err
	}
	s.mu.Lock()
	if s.current == id && s.cancel != nil {
		s.cancel()
	}
	var old *served
	for i, d := range s.detail {
		if d.id == id {
			old = d
			s.detail = slices.Delete(s.detail, i, i+1)
			break
		}
	}
	s.mu.Unlock()
	s.retire(old)
	return nil
}

// Estimate plans a region against the current source without downloading.
type Estimate struct {
	Tiles uint64 `json:"tiles"`
	Bytes uint64 `json:"bytes"`
	Build string `json:"build"`
}

func (s *Service) Estimate(ctx context.Context, n NewRegion) (Estimate, error) {
	n.Name = "estimate"
	if err := s.validate(&n, false); err != nil {
		return Estimate{}, err
	}
	src, build, _, err := s.source(ctx)
	if err != nil {
		return Estimate{}, err
	}
	p, err := PlanExtract(ctx, src, n.selection(s.Cfg.BaseMaxZoom+1))
	if err != nil {
		return Estimate{}, err
	}
	return Estimate{Tiles: p.Tiles, Bytes: p.Bytes, Build: build}, nil
}

// BaseStatus reports the world base map download state (nil if none was
// ever queued, e.g. auto download is off).
func (s *Service) BaseStatus(ctx context.Context) (*Region, error) {
	rs, err := s.regions(ctx, `WHERE kind = 'base'`)
	if err != nil || len(rs) == 0 {
		return nil, err
	}
	return &rs[0], nil
}

// QueueBase queues the world base map download (Settings button when
// automatic download is off or failed).
func (s *Service) QueueBase(ctx context.Context) (*Region, error) {
	if err := s.ensureBase(); err != nil {
		return nil, err
	}
	r, err := s.BaseStatus(ctx)
	if err == nil && r != nil && r.Status == "failed" {
		_, err = s.Update(ctx, r.ID)
	}
	s.poke()
	if err != nil {
		return nil, err
	}
	return s.BaseStatus(ctx)
}

// removeOrphans deletes archives this service wrote that no region refers to
// any more (e.g. the database was reset) and unfinished ".part" downloads.
// Only names of the form base-* / detail-* (*.pmtiles or *.part) are touched.
func (s *Service) removeOrphans() {
	used := map[string]bool{}
	rows, err := s.DB.Query(`SELECT file FROM tile_regions WHERE file IS NOT NULL`)
	if err != nil {
		return
	}
	for rows.Next() {
		var f string
		if rows.Scan(&f) == nil {
			used[f] = true
		}
	}
	rows.Close()
	if rows.Err() != nil {
		return
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		n := e.Name()
		ours := strings.HasPrefix(n, "base-") || strings.HasPrefix(n, "detail-")
		if e.IsDir() || !ours || used[n] || !(strings.HasSuffix(n, ".pmtiles") || strings.HasSuffix(n, ".pmtiles.part")) {
			continue
		}
		if err := os.Remove(filepath.Join(s.Dir, n)); err == nil {
			s.Log.Info("tiles: removed unused archive", "file", n)
		}
	}
}
