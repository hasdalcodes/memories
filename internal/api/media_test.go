package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"memories/internal/library"
	"memories/internal/testmedia"
)

// fakeThumbs writes a marker file instead of running libvips.
type fakeThumbs struct {
	dir   string
	calls atomic.Int32
}

func (f *fakeThumbs) Render(ctx context.Context, it library.ThumbItem) error {
	f.calls.Add(1)
	if strings.Contains(it.Path, "broken") {
		return errors.New("cannot decode")
	}
	for _, sz := range []string{"s", "m"} {
		p, _ := f.ThumbPath(it.ID, sz)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("webp-"+sz), 0o644)
	}
	return nil
}

func (f *fakeThumbs) Dimensions(path, mime string) (int, int, error) { return 640, 480, nil }

func (f *fakeThumbs) ThumbPath(id int64, size string) (string, bool) {
	if size != "s" && size != "m" {
		return "", false
	}
	return filepath.Join(f.dir, size, fmt.Sprintf("%d.webp", id)), true
}

func TestMediaEndpoints(t *testing.T) {
	ts, srv := newTestEnv(t)
	alice := loggedIn(t, ts.URL, "alice@x.io")
	bob := loggedIn(t, ts.URL, "bob@x.io")

	dir := t.TempDir()
	if err := testmedia.WriteJPEG(filepath.Join(dir, "a.jpg"), 32, 16, testmedia.EXIF{
		Taken: time.Date(2023, 7, 1, 12, 0, 0, 0, time.UTC)}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "broken.jpg"), []byte("not an image"), 0o644)

	var root struct{ ID int64 }
	postJSON(t, alice, ts.URL+"/api/v1/roots", map[string]string{"path": dir}, &root)
	var job struct {
		JobID int64 `json:"job_id"`
	}
	postJSON(t, alice, fmt.Sprintf("%s/api/v1/roots/%d/scan", ts.URL, root.ID), nil, &job)
	waitJob(t, alice, ts.URL, job.JobID)

	var list struct{ Items []mediaItem }
	getJSON(t, alice, ts.URL+"/api/v1/media", &list)
	ids := map[string]int64{}
	for _, m := range list.Items {
		ids[m.Path] = m.ID
		if m.Path == "a.jpg" && (m.Width == nil || *m.Width != 640) {
			t.Errorf("dimensions not filled from renderer: %+v", m.Width)
		}
	}
	a, broken := ids["a.jpg"], ids["broken.jpg"]
	if a == 0 || broken == 0 {
		t.Fatalf("items: %v", ids)
	}

	// Thumbnail served with caching headers; conditional request -> 304.
	r, _ := alice.Get(fmt.Sprintf("%s/api/v1/media/%d/thumb?size=m", ts.URL, a))
	body, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 200 || string(body) != "webp-m" || r.Header.Get("Content-Type") != "image/webp" {
		t.Fatalf("thumb: %d %q %v", r.StatusCode, body, r.Header)
	}
	req, _ := http.NewRequest("GET", fmt.Sprintf("%s/api/v1/media/%d/thumb?size=m", ts.URL, a), nil)
	req.Header.Set("If-None-Match", r.Header.Get("ETag"))
	if r2, _ := alice.Do(req); r2.StatusCode != 304 {
		t.Errorf("etag: %d", r2.StatusCode)
	}
	if code := getJSON(t, alice, fmt.Sprintf("%s/api/v1/media/%d/thumb?size=xl", ts.URL, a), nil); code != 400 {
		t.Errorf("bad size: %d", code)
	}
	// Known-broken file: 404 without re-rendering on every request.
	ft := srv.Thumbs.(*fakeThumbs)
	calls := ft.calls.Load()
	for i := 0; i < 3; i++ {
		if code := getJSON(t, alice, fmt.Sprintf("%s/api/v1/media/%d/thumb", ts.URL, broken), nil); code != 404 {
			t.Errorf("broken thumb: %d", code)
		}
	}
	if ft.calls.Load() != calls {
		t.Errorf("broken file re-rendered per request: %d -> %d", calls, ft.calls.Load())
	}

	// Original with Range support.
	req, _ = http.NewRequest("GET", fmt.Sprintf("%s/api/v1/media/%d/original", ts.URL, a), nil)
	req.Header.Set("Range", "bytes=0-1")
	r, _ = alice.Do(req)
	body, _ = io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 206 || len(body) != 2 || body[0] != 0xFF || body[1] != 0xD8 {
		t.Errorf("range: %d %x", r.StatusCode, body)
	}

	// Another user can't fetch thumbnails or originals.
	for _, p := range []string{"thumb", "original", "play"} {
		if code := getJSON(t, bob, fmt.Sprintf("%s/api/v1/media/%d/%s", ts.URL, a, p), nil); code != 404 {
			t.Errorf("bob %s: %d", p, code)
		}
	}
	if code := getJSON(t, alice, fmt.Sprintf("%s/api/v1/media/%d/play", ts.URL, a), nil); code != 400 {
		t.Errorf("play on photo: %d", code)
	}
}

func TestOnDemandThumbAndTranscodeFlow(t *testing.T) {
	ts, srv := newTestEnv(t)
	alice := loggedIn(t, ts.URL, "alice@x.io")
	dir := t.TempDir()
	testmedia.WriteJPEG(filepath.Join(dir, "a.jpg"), 8, 8, testmedia.EXIF{}, time.Time{})
	os.WriteFile(filepath.Join(dir, "clip.avi"), []byte("not really a video"), 0o644)

	var root struct{ ID int64 }
	postJSON(t, alice, ts.URL+"/api/v1/roots", map[string]string{"path": dir}, &root)
	var job struct {
		JobID int64 `json:"job_id"`
	}
	postJSON(t, alice, fmt.Sprintf("%s/api/v1/roots/%d/scan", ts.URL, root.ID), nil, &job)
	waitJob(t, alice, ts.URL, job.JobID)

	var list struct{ Items []mediaItem }
	getJSON(t, alice, ts.URL+"/api/v1/media", &list)
	var photo, video int64
	for _, m := range list.Items {
		if m.Kind == "video" {
			video = m.ID
		} else {
			photo = m.ID
		}
	}

	// Delete the rendered thumbnail: the endpoint re-renders on demand.
	ft := srv.Thumbs.(*fakeThumbs)
	p, _ := ft.ThumbPath(photo, "s")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	calls := ft.calls.Load()
	if code := getJSON(t, alice, fmt.Sprintf("%s/api/v1/media/%d/thumb", ts.URL, photo), nil); code != 200 || ft.calls.Load() != calls+1 {
		t.Errorf("on-demand render: %d (renders %d -> %d)", code, calls, ft.calls.Load())
	}

	var play struct {
		Mode           string `json:"mode"`
		TranscodeReady bool   `json:"transcode_ready"`
	}
	getJSON(t, alice, fmt.Sprintf("%s/api/v1/media/%d/play", ts.URL, video), &play)
	if play.Mode != "transcode" || play.TranscodeReady {
		t.Errorf("play: %+v", play)
	}
	if code := getJSON(t, alice, fmt.Sprintf("%s/api/v1/media/%d/transcoded", ts.URL, video), nil); code != 404 {
		t.Errorf("transcoded before ready: %d", code)
	}
	var tj struct {
		Ready bool  `json:"ready"`
		JobID int64 `json:"job_id"`
	}
	if code := postJSON(t, alice, fmt.Sprintf("%s/api/v1/media/%d/transcode", ts.URL, video), nil, &tj); code != 202 || tj.JobID == 0 {
		t.Fatalf("start transcode: %d %+v", code, tj)
	}
	// The fake "video" can't be decoded, so the job must end failed, not hang.
	if st := waitJob(t, alice, ts.URL, tj.JobID); st != "failed" {
		t.Errorf("transcode of garbage: %s", st)
	}
}

func waitJob(t *testing.T, c *http.Client, base string, id int64) string {
	t.Helper()
	var j struct{ Status string }
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		getJSON(t, c, fmt.Sprintf("%s/api/v1/jobs/%d", base, id), &j)
		if j.Status == "done" || j.Status == "failed" {
			return j.Status
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("job %d did not finish (status %q)", id, j.Status)
	return ""
}
