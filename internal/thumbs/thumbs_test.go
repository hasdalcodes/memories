package thumbs

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/davidbyttow/govips/v2/vips"

	"memories/internal/library"
	"memories/internal/metadata"
	"memories/internal/testmedia"
)

func TestMain(m *testing.M) {
	Startup(slog.New(slog.NewTextHandler(io.Discard, nil)))
	code := m.Run()
	Shutdown()
	os.Exit(code)
}

func dims(t *testing.T, p string) (int, int) {
	t.Helper()
	img, err := vips.NewImageFromFile(p)
	if err != nil {
		t.Fatalf("%s: %v", p, err)
	}
	defer img.Close()
	if img.Format() != vips.ImageTypeWEBP {
		t.Errorf("%s: format %v, want webp", p, img.Format())
	}
	return img.Width(), img.Height()
}

func TestPhotoSizes(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "big.jpg")
	if err := testmedia.WriteJPEG(src, 2000, 1000, testmedia.EXIF{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	s := &Service{Dir: filepath.Join(dir, "cache")}
	if _, err := s.Generate(context.Background(), Item{ID: 1, Path: src, Kind: metadata.Photo, Mime: "image/jpeg"}); err != nil {
		t.Fatal(err)
	}
	if w, h := dims(t, s.Path(1, Medium)); w != 1024 || h != 512 {
		t.Errorf("medium: %dx%d", w, h)
	}
	if w, h := dims(t, s.Path(1, Small)); w != 256 || h != 128 {
		t.Errorf("small: %dx%d", w, h)
	}
	if !s.Exists(1) || s.Exists(2) {
		t.Error("Exists")
	}
	if r, err := Dimensions(src, "image/jpeg"); err != nil || r.Width != 2000 || r.Height != 1000 {
		t.Errorf("Dimensions: %+v %v", r, err)
	}
}

func TestSmallPhotoNotUpscaled(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "tiny.jpg")
	testmedia.WriteJPEG(src, 100, 50, testmedia.EXIF{}, time.Time{})
	s := &Service{Dir: dir}
	if _, err := s.Generate(context.Background(), Item{ID: 7, Path: src, Kind: metadata.Photo, Mime: "image/jpeg"}); err != nil {
		t.Fatal(err)
	}
	if w, h := dims(t, s.Path(7, Medium)); w != 100 || h != 50 {
		t.Errorf("upscaled: %dx%d", w, h)
	}
}

// A RAW whose embedded preview is stored unrotated with EXIF orientation 6
// (camera held vertically) must come out portrait.
func TestRawPreviewRotated(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "x.cr2")
	if err := testmedia.WriteRawLike(src, 1600, 1200, 6); err != nil {
		t.Fatal(err)
	}
	s := &Service{Dir: dir}
	if _, err := s.Generate(context.Background(), Item{ID: 3, Path: src, Kind: metadata.Photo, Mime: "image/x-canon-cr2"}); err != nil {
		t.Fatal(err)
	}
	if w, h := dims(t, s.Path(3, Medium)); w != 768 || h != 1024 {
		t.Errorf("rotated preview: %dx%d, want 768x1024", w, h)
	}
}

func TestVideoPoster(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "clip.mp4")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=640x360:rate=10:duration=2",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", src).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	s := &Service{Dir: dir}
	if _, err := s.Generate(context.Background(), Item{ID: 4, Path: src, Kind: metadata.Video, Duration: 2}); err != nil {
		t.Fatal(err)
	}
	if w, h := dims(t, s.Path(4, Small)); w != 256 || h != 144 {
		t.Errorf("poster small: %dx%d", w, h)
	}
	if w, h := dims(t, s.Path(4, Medium)); w != 640 || h != 360 {
		t.Errorf("poster medium: %dx%d", w, h)
	}
}

func TestBrokenInputsFailCleanly(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.jpg")
	os.WriteFile(bad, []byte("not a jpeg"), 0o644)
	s := &Service{Dir: filepath.Join(dir, "cache"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()
	if err := s.Render(ctx, library.ThumbItem{ID: 9, Path: bad, Kind: "photo", Mime: "image/jpeg"}); err == nil {
		t.Error("garbage photo rendered")
	}
	if err := s.Render(ctx, library.ThumbItem{ID: 10, Path: bad, Kind: "video", Mime: "video/mp4", Duration: 1}); err == nil {
		t.Error("garbage video rendered")
	}
	if s.Exists(9) || s.Exists(10) {
		t.Error("partial thumbnails left behind")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "cache", "*", "*", ".tmp-*")); len(left) != 0 {
		t.Errorf("temp files: %v", left)
	}
}
