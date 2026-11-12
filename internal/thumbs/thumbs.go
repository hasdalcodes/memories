// Package thumbs renders WebP thumbnails for photos (libvips via govips) and
// videos (a poster frame grabbed with ffmpeg, then resized with libvips).
package thumbs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/davidbyttow/govips/v2/vips"

	"memories/internal/metadata"
)

// Size is a thumbnail size name.
type Size string

const (
	Small  Size = "s" // grid, longest edge 256
	Medium Size = "m" // viewer / map popups, longest edge 1024
)

var edge = map[Size]int{Small: 256, Medium: 1024}

// ParseSize validates a size name from a request.
func ParseSize(s string) (Size, bool) {
	_, ok := edge[Size(s)]
	return Size(s), ok
}

// Item is what's needed to render one media file.
type Item struct {
	ID       int64
	Path     string // absolute path of the original
	Kind     metadata.Kind
	Mime     string
	Duration float64
}

// Result reports the original's displayed (orientation-corrected) dimensions.
type Result struct {
	Width, Height int
}

type Service struct {
	Dir string // thumbnail cache root
	Log *slog.Logger

	// FFmpeg is the ffmpeg binary (overridable for tests).
	FFmpeg string
}

var startOnce sync.Once

// Startup initializes libvips once per process; libvips warnings go to log.
func Startup(log *slog.Logger) {
	startOnce.Do(func() {
		vips.LoggingSettings(func(domain string, level vips.LogLevel, msg string) {
			if level <= vips.LogLevelWarning {
				log.Warn("libvips", "domain", domain, "msg", msg)
			}
		}, vips.LogLevelWarning)
		vips.Startup(&vips.Config{ConcurrencyLevel: 1}) // parallelism comes from our worker pool
	})
}

// Path is where a thumbnail lives on disk. Files are sharded by id/1000 so no
// directory grows past ~1000 entries.
func (s *Service) Path(id int64, size Size) string {
	return filepath.Join(s.Dir, string(size), strconv.FormatInt(id/1000, 10), strconv.FormatInt(id, 10)+".webp")
}

// Exists reports whether both sizes are already rendered.
func (s *Service) Exists(id int64) bool {
	for sz := range edge {
		if _, err := os.Stat(s.Path(id, sz)); err != nil {
			return false
		}
	}
	return true
}

// Generate renders all sizes for it, overwriting any previous files.
func (s *Service) Generate(ctx context.Context, it Item) (Result, error) {
	var img *vips.ImageRef
	var res Result
	var err error
	switch it.Kind {
	case metadata.Video:
		img, err = s.videoFrame(ctx, it)
	default:
		img, res, err = s.photo(it)
	}
	if err != nil {
		return res, err
	}
	defer img.Close()

	// The source is opened for sequential access (fast, low memory), so it can
	// be read only once: encode Medium from it, then derive Small from that.
	if err := shrink(img, edge[Medium]); err != nil {
		return res, fmt.Errorf("resize: %w", err)
	}
	medium, err := encode(img)
	if err != nil {
		return res, err
	}
	small, err := vips.NewThumbnailWithSizeFromBuffer(medium, edge[Small], edge[Small], vips.InterestingNone, vips.SizeDown)
	if err != nil {
		return res, fmt.Errorf("resize small: %w", err)
	}
	defer small.Close()
	smallBuf, err := encode(small)
	if err != nil {
		return res, err
	}
	if err := writeAtomic(s.Path(it.ID, Medium), medium); err != nil {
		return res, err
	}
	return res, writeAtomic(s.Path(it.ID, Small), smallBuf)
}

func encode(img *vips.ImageRef) ([]byte, error) {
	p := vips.NewWebpExportParams()
	p.Quality, p.StripMetadata = 78, true
	buf, _, err := img.ExportWebp(p)
	if err != nil {
		return nil, fmt.Errorf("encode webp: %w", err)
	}
	return buf, nil
}

// shrink downsizes img so its longest edge is at most max (never upscales).
func shrink(img *vips.ImageRef, max int) error {
	if img.Width() <= max && img.Height() <= max {
		return nil
	}
	return img.ThumbnailWithSize(max, max, vips.InterestingNone, vips.SizeDown)
}

// photo loads a photo at (at most) Medium size, auto-rotated. RAW files use
// their embedded JPEG preview when it is big enough, falling back to libraw.
func (s *Service) photo(it Item) (*vips.ImageRef, Result, error) {
	max := edge[Medium]
	if metadata.IsRaw(it.Mime) {
		if pv, err := metadata.EmbeddedPreview(it.Path, max); err == nil {
			// Random-access load (rotation can't run on a sequential read); the preview is small.
			img, err := vips.NewImageFromBuffer(pv.JPEG)
			if err == nil {
				if err := shrink(img, max); err != nil {
					img.Close()
					return nil, Result{}, err
				}
				if err := orient(img, pv.Orientation); err != nil {
					img.Close()
					return nil, Result{}, err
				}
				return img, Result{}, nil
			}
		}
	}
	// libvips' thumbnail loader shrinks on load (fast for JPEG/HEIC) and applies EXIF orientation.
	img, err := vips.NewThumbnailWithSizeFromFile(it.Path, max, max, vips.InterestingNone, vips.SizeDown)
	if err != nil {
		return nil, Result{}, fmt.Errorf("decode %s: %w", filepath.Base(it.Path), err)
	}
	return img, Result{}, nil
}

// orient applies an EXIF orientation (1..8) to img.
func orient(img *vips.ImageRef, o int) error {
	var err error
	switch o {
	case 2:
		err = img.Flip(vips.DirectionHorizontal)
	case 3:
		err = img.Rotate(vips.Angle180)
	case 4:
		err = img.Flip(vips.DirectionVertical)
	case 5:
		if err = img.Rotate(vips.Angle90); err == nil {
			err = img.Flip(vips.DirectionHorizontal)
		}
	case 6:
		err = img.Rotate(vips.Angle90)
	case 7:
		if err = img.Rotate(vips.Angle270); err == nil {
			err = img.Flip(vips.DirectionHorizontal)
		}
	case 8:
		err = img.Rotate(vips.Angle270)
	}
	return err
}

// videoFrame grabs one frame (ffmpeg applies the rotation metadata itself).
func (s *Service) videoFrame(ctx context.Context, it Item) (*vips.ImageRef, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	at := math.Min(1, it.Duration/3) // skip black lead-in frames, but stay inside short clips
	bin := s.FFmpeg
	if bin == "" {
		bin = "ffmpeg"
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "-v", "error", "-ss", strconv.FormatFloat(at, 'f', 2, 64),
		"-i", it.Path, "-frames:v", "1",
		"-vf", fmt.Sprintf("scale='min(%d,iw)':'min(%d,ih)':force_original_aspect_ratio=decrease", edge[Medium], edge[Medium]),
		"-f", "image2pipe", "-c:v", "png", "-")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return nil, fmt.Errorf("ffmpeg frame %s: %v %s", filepath.Base(it.Path), err, bytes.TrimSpace(stderr.Bytes()))
	}
	return vips.NewImageFromBuffer(out)
}

func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// Dimensions returns a photo's displayed size (EXIF orientation applied) by
// reading only its header; libvips decodes pixels lazily. Not used for RAW
// files, whose loader would demosaic the whole image.
func Dimensions(path, mime string) (Result, error) {
	if metadata.IsRaw(mime) {
		return Result{}, errors.New("dimensions: RAW not supported")
	}
	img, err := vips.NewImageFromFile(path)
	if err != nil {
		return Result{}, err
	}
	defer img.Close()
	w, h := img.Width(), img.Height()
	if o := img.Orientation(); o >= 5 && o <= 8 {
		w, h = h, w
	}
	return Result{w, h}, nil
}

// Shutdown releases libvips; call once at process exit.
func Shutdown() { vips.Shutdown() }
