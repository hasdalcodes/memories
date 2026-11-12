package media

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlaybackFor(t *testing.T) {
	cases := []struct {
		mime, v, a string
		want       Playback
	}{
		{"video/mp4", "h264", "aac", Direct},
		{"video/quicktime", "h264", "", Direct},
		{"video/webm", "vp9", "opus", Direct},
		{"video/quicktime", "hevc", "aac", Try},
		{"video/mp4", "mpeg4", "aac", Transcode},
		{"video/mp4", "h264", "pcm_s16le", Transcode},
		{"video/x-msvideo", "h264", "mp3", Transcode},
		{"video/mp2t", "h264", "ac3", Transcode},
	}
	for _, c := range cases {
		if got := PlaybackFor(c.mime, c.v, c.a); got != c.want {
			t.Errorf("%v: got %s want %s", c, got, c.want)
		}
	}
}

func TestTranscode(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "in.avi")
	out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=duration=1", "-c:v", "mpeg4", "-c:a", "pcm_s16le", src).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	tr := &Transcoder{Dir: filepath.Join(dir, "cache")}
	it := Item{ID: 1234, Path: src, Mtime: 99}
	if tr.Ready(it) {
		t.Fatal("ready before run")
	}
	if err := tr.Run(context.Background(), it); err != nil {
		t.Fatal(err)
	}
	if !tr.Ready(it) || !strings.HasSuffix(tr.Path(it), "1/1234-99.mp4") {
		t.Fatalf("not cached at %s", tr.Path(it))
	}
	probe, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name", "-of", "csv=p=0", tr.Path(it)).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(probe)); len(got) != 2 || got[0] != "h264" || got[1] != "aac" {
		t.Errorf("codecs: %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "cache", "*", "*.part")); len(left) != 0 {
		t.Errorf("partial files left: %v", left)
	}

	// A broken input fails cleanly, leaving nothing cached.
	bad := Item{ID: 5, Path: filepath.Join(dir, "missing.mov"), Mtime: 1}
	if err := tr.Run(context.Background(), bad); err == nil || tr.Ready(bad) {
		t.Errorf("broken input: err=%v ready=%v", err, tr.Ready(bad))
	}
}
