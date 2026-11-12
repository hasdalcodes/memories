package metadata

import (
	"testing"
	"time"
)

func TestDateFromFilename(t *testing.T) {
	cases := map[string]string{
		"IMG_20230514_102233.jpg":            "2023-05-14 10:22:33",
		"PXL_20230514_102233123.jpg":         "2023-05-14 10:22:33",
		"VID_20191231_235959.mp4":            "2019-12-31 23:59:59",
		"2023-05-14 10.22.33.heic":           "2023-05-14 10:22:33",
		"Screenshot_2023-05-14-10-22-33.png": "2023-05-14 10:22:33",
		"IMG-20230514-WA0001.jpg":            "2023-05-14 00:00:00",
		"holiday_2021_07_04.jpg":             "2021-07-04 00:00:00",
	}
	for name, want := range cases {
		got, ok := DateFromFilename(name)
		if !ok || got.Format("2006-01-02 15:04:05") != want {
			t.Errorf("%s: got %v %v, want %s", name, got, ok, want)
		}
	}
	for _, name := range []string{"DSC01234.jpg", "IMG_20231399_000000.jpg", "20230230.jpg", "IMG_12345678.jpg", "photo.jpg"} {
		if got, ok := DateFromFilename(name); ok {
			t.Errorf("%s: unexpected %v", name, got)
		}
	}
}

func TestResolveTimezonePriority(t *testing.T) {
	berlin := func(lat, lon float64) string { return "Europe/Berlin" }
	def := time.UTC
	wall := time.Date(2023, 7, 1, 12, 0, 0, 0, time.UTC) // 12:00 local wall clock
	plus5 := time.FixedZone("", 5*3600)

	// 1. GPS wins over recorded offset: Berlin summer = UTC+2 -> 10:00Z.
	r := Resolve(Raw{HasWall: true, Wall: wall, Offset: plus5, HasGPS: true, Lat: 52.5, Lon: 13.4}, "x.jpg", time.Time{}, berlin, def)
	if r.TZ != "Europe/Berlin" || r.TakenUTC.Hour() != 10 || r.Source != FromExif || r.Uncertain {
		t.Errorf("gps tz: %+v", r)
	}
	// 2. No GPS: EXIF offset (+05:00) -> 07:00Z.
	r = Resolve(Raw{HasWall: true, Wall: wall, Offset: plus5}, "x.jpg", time.Time{}, berlin, def)
	if r.TZ != "+05:00" || r.TakenUTC.Hour() != 7 {
		t.Errorf("offset tz: %+v", r)
	}
	// 3. Neither: default zone.
	ny, _ := time.LoadLocation("America/New_York")
	r = Resolve(Raw{HasWall: true, Wall: wall}, "x.jpg", time.Time{}, berlin, ny)
	if r.TZ != "America/New_York" || r.TakenUTC.Hour() != 16 {
		t.Errorf("default tz: %+v", r)
	}
	// 4. Absolute UTC instant (video creation_time) is kept as-is.
	inst := time.Date(2023, 7, 1, 9, 30, 0, 0, time.UTC)
	r = Resolve(Raw{HasUTC: true, UTC: inst}, "x.mp4", time.Time{}, berlin, def)
	if !r.TakenUTC.Equal(inst) || r.Source != FromExif {
		t.Errorf("utc: %+v", r)
	}
}

func TestResolveFallbacks(t *testing.T) {
	mtime := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	r := Resolve(Raw{}, "/a/IMG_20230514_102233.jpg", mtime, nil, time.UTC)
	if r.Source != FromFilename || !r.Uncertain || r.TakenUTC.Format(time.DateTime) != "2023-05-14 10:22:33" {
		t.Errorf("filename: %+v", r)
	}
	r = Resolve(Raw{}, "/a/DSC0001.jpg", mtime, nil, time.UTC)
	if r.Source != FromMtime || !r.Uncertain || !r.TakenUTC.Equal(mtime) {
		t.Errorf("mtime: %+v", r)
	}
}

func TestParseProbe(t *testing.T) {
	js := `{"streams":[{"codec_type":"audio","codec_name":"aac"},{"codec_type":"video","codec_name":"hevc","width":1920,"height":1080,"side_data_list":[{"rotation":-90}]}],
	 "format":{"duration":"12.5","tags":{"creation_time":"2023-05-14T08:22:33.000000Z",
	 "com.apple.quicktime.location.ISO6709":"+48.8577+002.2950+035.000/",
	 "com.apple.quicktime.creationdate":"2023-05-14T10:22:33+0200","com.apple.quicktime.make":"Apple",
	 "com.apple.quicktime.model":"iPhone 14"}}}`
	r, err := parseProbe([]byte(js), "video/quicktime")
	if err != nil {
		t.Fatal(err)
	}
	if r.Width != 1080 || r.Height != 1920 || r.Duration != 12.5 || r.VideoCodec != "hevc" || r.AudioCodec != "aac" {
		t.Errorf("dims: %+v", r)
	}
	if !r.HasGPS || r.Lat != 48.8577 || r.Lon != 2.295 || r.Alt != 35 {
		t.Errorf("gps: %+v", r)
	}
	if !r.HasWall || r.Wall.Hour() != 10 || !r.HasUTC || r.UTC.Hour() != 8 || r.Make != "Apple" {
		t.Errorf("dates: %+v", r)
	}
	res := Resolve(r, "x.mov", time.Time{}, nil, time.UTC)
	if res.TakenUTC.Hour() != 8 || res.TZ != "+02:00" {
		t.Errorf("resolved: %+v", res)
	}
}

func TestParseISO6709(t *testing.T) {
	if lat, lon, _, ok := ParseISO6709("-33.8688+151.2093/"); !ok || lat != -33.8688 || lon != 151.2093 {
		t.Errorf("got %v %v %v", lat, lon, ok)
	}
	if _, _, _, ok := ParseISO6709("garbage"); ok {
		t.Error("garbage accepted")
	}
}

func TestClassify(t *testing.T) {
	for p, want := range map[string]Kind{"a.JPG": Photo, "b.heic": Photo, "c.NEF": Photo, "d.mov": Video} {
		if k, _, ok := Classify(p); !ok || k != want {
			t.Errorf("%s: %v", p, k)
		}
	}
	if _, _, ok := Classify("notes.txt"); ok {
		t.Error("txt classified as media")
	}
}

func TestLocal(t *testing.T) {
	u := time.Date(2023, 5, 14, 23, 30, 0, 0, time.UTC)
	cases := map[string]string{
		"Australia/Sydney": "2023-05-15T09:30:00", // next day locally
		"+02:00":           "2023-05-15T01:30:00",
		"-05:30":           "2023-05-14T18:00:00",
		"UTC":              "2023-05-14T23:30:00",
		"Not/AZone":        "2023-05-14T23:30:00",
	}
	for tz, want := range cases {
		if got := (Resolved{TakenUTC: u, TZ: tz}).Local(); got != want {
			t.Errorf("%s: got %s want %s", tz, got, want)
		}
	}
}
