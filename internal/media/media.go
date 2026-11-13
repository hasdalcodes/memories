// Package media resolves media items for a user and serves originals and
// browser-friendly transcodes of videos.
package media

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"memories/internal/library"
)

var ErrNotFound = errors.New("not found")

// Item is a media row joined with its root, resolved to an absolute path.
type Item struct {
	ID         int64
	OwnerID    int64
	Path       string
	Kind       string
	Mime       string
	Mtime      int64
	Duration   float64
	Width      int
	VideoCodec string
	AudioCodec string
}

// Lookup returns item id if viewer may see it (their own, or shared with
// them) and it isn't flagged missing. Item.OwnerID tells which.
// The owner also reaches items in their trash (for the trash page).
func Lookup(ctx context.Context, db *sql.DB, viewer, id int64) (Item, error) {
	var it Item
	var root, rel string
	var mime, vc, ac sql.NullString
	var dur sql.NullFloat64
	var w sql.NullInt64
	err := db.QueryRowContext(ctx, `SELECT m.id, r.owner_id, r.path, m.rel_path, m.kind, m.mime, m.mtime,
		m.duration, m.width, m.video_codec, m.audio_codec
		FROM media m JOIN library_roots r ON r.id = m.root_id
		WHERE m.id=? AND (m.missing=0 OR (m.trashed_at IS NOT NULL AND r.owner_id=?)) AND `+library.VisibleTo,
		append([]any{id, viewer}, library.VisibleArgs(viewer)...)...).
		Scan(&it.ID, &it.OwnerID, &root, &rel, &it.Kind, &mime, &it.Mtime, &dur, &w, &vc, &ac)
	if errors.Is(err, sql.ErrNoRows) {
		return it, ErrNotFound
	}
	if err != nil {
		return it, err
	}
	it.Path = filepath.Join(root, filepath.FromSlash(rel))
	it.Mime, it.Duration, it.Width, it.VideoCodec, it.AudioCodec = mime.String, dur.Float64, int(w.Int64), vc.String, ac.String
	return it, nil
}

// ServeFile streams path with Range support (needed for video seeking).
func ServeFile(w http.ResponseWriter, r *http.Request, path, mime string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if mime != "" {
		w.Header().Set("Content-Type", mime)
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")
	if w.Header().Get("Content-Disposition") == "" { // callers may ask for a download
		w.Header().Set("Content-Disposition", "inline")
	}
	http.ServeContent(w, r, "", st.ModTime(), f)
	return nil
}

// Playback says how a browser should play a video.
type Playback string

const (
	Direct    Playback = "direct"    // codecs every modern browser plays
	Try       Playback = "try"       // some browsers play it (e.g. HEVC on Safari): try original, fall back
	Transcode Playback = "transcode" // needs conversion
)

// PlaybackFor classifies a video by its codecs and container.
func PlaybackFor(mime, video, audio string) Playback {
	audioOK := audio == "" || audio == "aac" || audio == "mp3" || audio == "opus" || audio == "vorbis"
	container := mime == "video/mp4" || mime == "video/quicktime" || mime == "video/x-m4v" || mime == "video/webm"
	switch {
	case !container || !audioOK:
		return Transcode
	case video == "h264" || video == "vp8" || video == "vp9" || video == "av1":
		return Direct
	case video == "hevc":
		return Try
	}
	return Transcode
}

// Transcoder converts videos to H.264/AAC MP4 in a cache directory.
type Transcoder struct {
	Dir    string
	FFmpeg string // binary; "ffmpeg" if empty
}

// Path is the cached transcode for it; the file mtime is part of the name so an
// edited original never serves a stale conversion.
func (t *Transcoder) Path(it Item) string {
	return filepath.Join(t.Dir, strconv.FormatInt(it.ID/1000, 10),
		fmt.Sprintf("%d-%d.mp4", it.ID, it.Mtime))
}

// Ready reports whether a transcode is cached.
func (t *Transcoder) Ready(it Item) bool {
	_, err := os.Stat(t.Path(it))
	return err == nil
}

// Run converts it (blocking). Output caps at 1080p, faststart for streaming.
func (t *Transcoder) Run(ctx context.Context, it Item) error {
	dst := t.Path(it)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".part"
	defer os.Remove(tmp)
	bin := t.FFmpeg
	if bin == "" {
		bin = "ffmpeg"
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "-v", "error", "-y", "-i", it.Path,
		"-map", "0:v:0", "-map", "0:a:0?",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "23", "-pix_fmt", "yuv420p",
		"-vf", "scale='min(1920,iw)':'min(1080,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2",
		"-c:a", "aac", "-b:a", "160k", "-movflags", "+faststart", "-f", "mp4", tmp)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("transcode %s: %v: %s", filepath.Base(it.Path), err, bytes.TrimSpace(stderr.Bytes()))
	}
	return os.Rename(tmp, dst)
}
