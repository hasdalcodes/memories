package plugins

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	_ "golang.org/x/image/webp"

	"memories/internal/auth"
	"memories/internal/jobs"
	"memories/internal/library"
	"memories/pkg/pluginapi"
)

// Thumbnailer renders and locates thumbnails (thumbs.Service).
type Thumbnailer interface {
	Render(ctx context.Context, it library.ThumbItem) error
	ThumbPath(id int64, size string) (string, bool)
}

// Services are the core parts plugins reach through their Host.
type Services struct {
	CoreDB *sql.DB // read-only handle (given to plugins)
	DB     *sql.DB // read-write; only used by the core's own calls
	Files  *library.Files
	Thumbs Thumbnailer
	Jobs   *jobs.Manager
	// RenderGate bounds on-demand thumbnail renders (may be nil).
	RenderGate func(ctx context.Context) (release func(), err error)
}

type host struct {
	s     *Services
	log   *slog.Logger
	cache string
	store *sql.DB
}

var _ pluginapi.Host = (*host)(nil)

func (h *host) Logger() *slog.Logger { return h.log }
func (h *host) CacheDir() string     { return h.cache }
func (h *host) Store() *sql.DB       { return h.store }
func (h *host) CoreDB() *sql.DB      { return h.s.CoreDB }

func (h *host) CurrentUser(r *http.Request) (int64, bool) {
	u, ok := auth.UserFrom(r.Context())
	return u.ID, ok && u.ID > 0
}

const mediaCols = `m.id, m.root_id, r.name, r.path, m.rel_path, m.kind, COALESCE(m.mime,''), m.size, m.mtime,
	COALESCE(m.width,0), COALESCE(m.height,0), COALESCE(m.taken_at_utc,0), COALESCE(m.taken_local,''),
	COALESCE(m.date_source,''), m.date_uncertain, m.lat, m.lon, COALESCE(m.gps_source,''),
	COALESCE(m.camera_make,''), COALESCE(m.camera_model,''), m.sha256_quick`

func (h *host) Media(ctx context.Context, owner int64, q pluginapi.MediaQuery) ([]pluginapi.MediaInfo, error) {
	where := `r.owner_id = ? AND m.missing = 0 AND m.trashed_at IS NULL`
	args := []any{owner}
	if q.Kind != "" {
		where += ` AND m.kind = ?`
		args = append(args, q.Kind)
	}
	var out []pluginapi.MediaInfo
	run := func(where string, args []any) error {
		rows, err := h.s.DB.QueryContext(ctx, `SELECT `+mediaCols+` FROM media m JOIN library_roots r ON r.id = m.root_id WHERE `+where+` ORDER BY m.id`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var mi pluginapi.MediaInfo
			var rootPath string
			var quick []byte
			if err := rows.Scan(&mi.ID, &mi.RootID, &mi.RootName, &rootPath, &mi.Path, &mi.Kind, &mi.Mime, &mi.Size, &mi.Mtime,
				&mi.Width, &mi.Height, &mi.TakenUTC, &mi.TakenLocal, &mi.DateSource, &mi.DateUncertain, &mi.Lat, &mi.Lon,
				&mi.GPSSource, &mi.CameraMake, &mi.CameraModel, &quick); err != nil {
				return err
			}
			mi.QuickHash = hex.EncodeToString(quick)
			if q.CheckWrite {
				mi.ReadOnly = library.CanRemove(filepath.Join(rootPath, filepath.FromSlash(mi.Path)))
			}
			out = append(out, mi)
		}
		return rows.Err()
	}
	if q.IDs == nil {
		return out, run(where, args)
	}
	for start := 0; start < len(q.IDs); start += 500 {
		chunk := q.IDs[start:min(start+500, len(q.IDs))]
		a := append([]any{}, args...)
		for _, id := range chunk {
			a = append(a, id)
		}
		if err := run(where+` AND m.id IN (?`+strings.Repeat(",?", len(chunk)-1)+`)`, a); err != nil {
			return nil, err
		}
	}
	return out, nil
}

var ErrNoThumb = errors.New("no thumbnail")

func (h *host) Thumbnail(ctx context.Context, owner, id int64) (image.Image, error) {
	var it library.ThumbItem
	var rootPath, rel, status string
	var dur sql.NullFloat64
	err := h.s.DB.QueryRowContext(ctx, `SELECT r.path, m.rel_path, m.kind, COALESCE(m.mime,''), m.duration, COALESCE(m.thumb_status,'')
		FROM media m JOIN library_roots r ON r.id = m.root_id
		WHERE m.id = ? AND r.owner_id = ? AND m.missing = 0 AND m.trashed_at IS NULL`, id, owner).
		Scan(&rootPath, &rel, &it.Kind, &it.Mime, &dur, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("item %d: %w", id, ErrNoThumb)
	}
	if err != nil {
		return nil, err
	}
	it.ID, it.Path, it.Duration = id, filepath.Join(rootPath, filepath.FromSlash(rel)), dur.Float64
	p, _ := h.s.Thumbs.ThumbPath(id, "s")
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		if status == "error" {
			return nil, fmt.Errorf("item %d: %w", id, ErrNoThumb)
		}
		if h.s.RenderGate != nil {
			release, err := h.s.RenderGate(ctx)
			if err != nil {
				return nil, err
			}
			defer release()
		}
		if err := h.s.Thumbs.Render(ctx, it); err != nil {
			return nil, fmt.Errorf("item %d: %w: %v", id, ErrNoThumb, err)
		}
		f, err = os.Open(p)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("item %d: decode thumbnail: %w", id, err)
	}
	return img, nil
}

func (h *host) StartJob(owner int64, kind, key string, fn pluginapi.JobFunc) (int64, error) {
	id, err := h.s.Jobs.Start(owner, kind, key, func(ctx context.Context, p jobs.Progress) error {
		return fn(ctx, func(f float64) { p(f) })
	})
	if errors.Is(err, jobs.ErrBusy) {
		return id, pluginapi.ErrBusy
	}
	return id, err
}

func (h *host) RemoveDuplicates(ctx context.Context, owner int64, sets []pluginapi.DuplicateSet, dryRun bool) (pluginapi.RemoveResult, error) {
	in := make([]library.DupSet, len(sets))
	for i, s := range sets {
		in[i] = library.DupSet{Keep: s.Keep, Remove: s.Remove}
	}
	r, err := h.s.Files.Dedupe(ctx, owner, in, dryRun)
	return pluginapi.RemoveResult{
		Op: r.Op, Removed: r.Removed, Bytes: r.Bytes, Problems: r.Problems,
		Merged: pluginapi.Merged{Tags: r.Merged.Tags, Albums: r.Merged.Albums, Location: r.Merged.Location, Date: r.Merged.Date, Text: r.Merged.Text},
	}, err
}
