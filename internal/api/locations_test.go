package api

import (
	"strconv"
	"testing"
)

func TestLocationEndpoints(t *testing.T) {
	fx := galleryFixture(t)
	// Histogram by local day (Sydney's 23:30Z is already 15 May there).
	var days struct{ Days [][2]int64 }
	if code := getJSON(t, fx.alice, fx.base+"/api/v1/media/days", &days); code != 200 {
		t.Fatalf("days: %d", code)
	}
	want := map[int64]int64{20230514: 2, 20230515: 1, 20220101: 1, 20210303: 1}
	if len(days.Days) != len(want) {
		t.Fatalf("days %v", days.Days)
	}
	for _, d := range days.Days {
		if want[d[0]] != d[1] {
			t.Fatalf("days %v", days.Days)
		}
	}
	getJSON(t, fx.alice, fx.base+"/api/v1/media/days?camera=Nikon+Z6", &days)
	if len(days.Days) != 1 || days.Days[0] != [2]int64{20230514, 1} {
		t.Fatalf("filtered days %v", days.Days)
	}
	getJSON(t, fx.bob, fx.base+"/api/v1/media/days", &days)
	if len(days.Days) != 0 {
		t.Fatal("bob sees alice's days")
	}

	// Without location: top.jpg and the file-name-dated one (no suggestions: no
	// located photo within an hour).
	var un struct {
		Items []struct {
			ID    int64
			Guess *struct{ Lat float64 }
		}
		Total int
	}
	if code := getJSON(t, fx.alice, fx.base+"/api/v1/map/unlocated", &un); code != 200 || un.Total != 2 || len(un.Items) != 2 || un.Items[0].Guess != nil {
		t.Fatalf("unlocated %d %+v", code, un)
	}
	top := fx.ids["top.jpg"]
	var res struct{ Changed int }
	if code := postJSON(t, fx.bob, fx.base+"/api/v1/media/location", map[string]any{"ids": []int64{top}, "lat": 1.5, "lon": 2.5}, &res); code != 200 || res.Changed != 0 {
		t.Fatalf("bob placed alice's photo: %d %+v", code, res)
	}
	if code := postJSON(t, fx.alice, fx.base+"/api/v1/media/location", map[string]any{"ids": []int64{top}, "lat": 91, "lon": 0}, nil); code != 400 {
		t.Fatalf("bad lat: %d", code)
	}
	if code := postJSON(t, fx.alice, fx.base+"/api/v1/media/location", map[string]any{"ids": []int64{top}}, nil); code != 400 {
		t.Fatalf("missing lat: %d", code)
	}
	if code := postJSON(t, fx.alice, fx.base+"/api/v1/media/location", map[string]any{"ids": []int64{top}, "lat": 1.5, "lon": 2.5}, &res); code != 200 || res.Changed != 1 {
		t.Fatalf("place: %d %+v", code, res)
	}
	var pts struct{ Items [][6]float64 }
	getJSON(t, fx.alice, fx.base+"/api/v1/map/points", &pts)
	if len(pts.Items) != 4 || int64(pts.Items[0][0]) != top || pts.Items[0][4] != 20210303 || pts.Items[0][5] != 2 || pts.Items[1][5] != 0 {
		t.Fatalf("points %v", pts.Items)
	}
	var detail struct {
		CameraLocation bool `json:"camera_location"`
	}
	getJSON(t, fx.alice, fx.base+"/api/v1/media/"+itoa(top), &detail)
	if detail.CameraLocation {
		t.Fatal("top.jpg has no camera location")
	}
	getJSON(t, fx.alice, fx.base+"/api/v1/media/"+itoa(fx.ids["2023/sydney.jpg"]), &detail)
	if !detail.CameraLocation {
		t.Fatal("sydney.jpg has a camera location")
	}
	if code := postJSON(t, fx.alice, fx.base+"/api/v1/media/location/accept", map[string]any{"ids": []int64{fx.ids["misc/IMG_20220101_101010.jpg"]}}, &res); code != 200 || res.Changed != 0 {
		t.Fatalf("accept without suggestion: %d %+v", code, res)
	}
	if code := postJSON(t, fx.alice, fx.base+"/api/v1/media/location/restore", map[string]any{"ids": []int64{top}}, &res); code != 200 || res.Changed != 1 {
		t.Fatalf("restore: %d %+v", code, res)
	}
	getJSON(t, fx.alice, fx.base+"/api/v1/map/points", &pts)
	if len(pts.Items) != 3 {
		t.Fatalf("after restore %v", pts.Items)
	}
	// No geocoder loaded in tests: place search says so.
	if code := getJSON(t, fx.alice, fx.base+"/api/v1/places?q=par", nil); code != 503 {
		t.Fatalf("places: %d", code)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
