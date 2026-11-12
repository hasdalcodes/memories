package metadata

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
)

// Runs the real ffprobe on a tiny ffmpeg-generated MP4 with location + creation time.
func TestReadVideoWithFFprobe(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	p := filepath.Join(t.TempDir(), "clip.mp4")
	out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=64x48:rate=5:duration=1",
		"-c:v", "mpeg4", "-metadata", "creation_time=2023-05-14T08:22:33Z",
		"-metadata", "location=+48.8577+002.2950/", "-movflags", "use_metadata_tags", p).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	r, err := ReadVideo(context.Background(), p, "video/mp4")
	if err != nil {
		t.Fatal(err)
	}
	if r.Width != 64 || r.Height != 48 || r.Duration < 0.9 {
		t.Errorf("dims: %+v", r)
	}
	if !r.HasUTC || r.UTC.Format("2006-01-02T15:04:05") != "2023-05-14T08:22:33" {
		t.Errorf("creation_time: %+v", r)
	}
	if !r.HasGPS || r.Lat != 48.8577 || r.Lon != 2.295 {
		t.Errorf("location: %+v", r)
	}
}
