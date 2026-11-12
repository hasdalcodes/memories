package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type probeOut struct {
	Streams []struct {
		CodecType    string            `json:"codec_type"`
		CodecName    string            `json:"codec_name"`
		Width        int               `json:"width"`
		Height       int               `json:"height"`
		Tags         map[string]string `json:"tags"`
		SideDataList []struct {
			Rotation float64 `json:"rotation"`
		} `json:"side_data_list"`
	} `json:"streams"`
	Format struct {
		Duration string            `json:"duration"`
		Tags     map[string]string `json:"tags"`
	} `json:"format"`
}

// ReadVideo runs ffprobe on path and extracts metadata.
func ReadVideo(ctx context.Context, path, mime string) (Raw, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "quiet", "-print_format", "json",
		"-show_format", "-show_streams", "--", path).Output()
	if err != nil {
		return Raw{Kind: Video, Mime: mime}, fmt.Errorf("ffprobe %s: %w", path, err)
	}
	return parseProbe(out, mime)
}

func parseProbe(b []byte, mime string) (Raw, error) {
	raw := Raw{Kind: Video, Mime: mime}
	var p probeOut
	if err := json.Unmarshal(b, &p); err != nil {
		return raw, fmt.Errorf("ffprobe json: %w", err)
	}
	raw.Duration, _ = strconv.ParseFloat(p.Format.Duration, 64)

	tags := lowerKeys(p.Format.Tags)
	for _, s := range p.Streams {
		if s.CodecType == "audio" && raw.AudioCodec == "" {
			raw.AudioCodec = s.CodecName
		}
		if s.CodecType != "video" || raw.Width != 0 {
			continue
		}
		raw.VideoCodec = s.CodecName
		raw.Width, raw.Height = s.Width, s.Height
		rot := 0.0
		if r, err := strconv.ParseFloat(s.Tags["rotate"], 64); err == nil {
			rot = r
		}
		for _, sd := range s.SideDataList {
			if sd.Rotation != 0 {
				rot = sd.Rotation
			}
		}
		if int(math.Abs(rot))%180 == 90 {
			raw.Width, raw.Height = raw.Height, raw.Width
		}
		for k, v := range lowerKeys(s.Tags) { // stream tags fill gaps in format tags
			if _, ok := tags[k]; !ok {
				tags[k] = v
			}
		}
	}

	raw.Make = firstNonEmpty(tags["com.apple.quicktime.make"], tags["make"])
	raw.Model = firstNonEmpty(tags["com.apple.quicktime.model"], tags["model"])

	// Apple's creationdate carries local wall time AND offset: best source.
	if s, _, _ := strings.Cut(tags["com.apple.quicktime.creationdate"], ";"); s != "" {
		if t, err := parseISOWithOffset(s); err == nil && plausible(t) {
			raw.Wall, raw.HasWall, raw.Offset = t, true, t.Location()
		}
	}
	// creation_time is UTC by spec (QuickTime/MP4 mvhd).
	// ffprobe joins duplicate tags with ';' (e.g. mvhd + udta both set): take the first valid one.
	for _, s := range strings.Split(tags["creation_time"], ";") {
		if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s)); err == nil && plausible(t) {
			raw.UTC, raw.HasUTC = t.UTC(), true
			break
		}
	}

	loc, _, _ := strings.Cut(firstNonEmpty(tags["com.apple.quicktime.location.iso6709"], tags["location"], tags["location-eng"]), ";")
	if lat, lon, alt, ok := ParseISO6709(loc); ok && validGPS(lat, lon) {
		raw.HasGPS, raw.Lat, raw.Lon, raw.Alt = true, lat, lon, alt
	}
	return raw, nil
}

var iso6709 = regexp.MustCompile(`^([+-]\d+(?:\.\d+)?)([+-]\d+(?:\.\d+)?)([+-]\d+(?:\.\d+)?)?(?:CRS[^/]*)?/?$`)

// ParseISO6709 parses decimal-degree ISO 6709 strings like "+48.8577+002.2950+035.000/".
func ParseISO6709(s string) (lat, lon, alt float64, ok bool) {
	m := iso6709.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, 0, 0, false
	}
	lat, err1 := strconv.ParseFloat(m[1], 64)
	lon, err2 := strconv.ParseFloat(m[2], 64)
	if err1 != nil || err2 != nil {
		return 0, 0, 0, false
	}
	if m[3] != "" {
		alt, _ = strconv.ParseFloat(m[3], 64)
	}
	return lat, lon, alt, true
}

func parseISOWithOffset(s string) (time.Time, error) {
	for _, layout := range []string{"2006-01-02T15:04:05-0700", time.RFC3339, "2006-01-02T15:04:05.000-0700"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized date %q", s)
}

func lowerKeys(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[strings.ToLower(k)] = v
	}
	return out
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return ""
}
