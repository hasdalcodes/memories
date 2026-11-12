package api

import (
	"fmt"
	"testing"

	"memories/internal/library"
)

func TestMapPointsAndTrips(t *testing.T) {
	fx := galleryFixture(t)
	var pts struct {
		Items           [][4]float64 `json:"items"`
		WithoutLocation int          `json:"without_location"`
	}
	if code := getJSON(t, fx.alice, fx.base+"/api/v1/map/points", &pts); code != 200 {
		t.Fatalf("points: %d", code)
	}
	// Oldest first: paris a, paris b, sydney; two items have no location.
	if len(pts.Items) != 3 || pts.WithoutLocation != 2 ||
		int64(pts.Items[0][0]) != fx.ids["2023/paris/a.jpg"] || int64(pts.Items[2][0]) != fx.ids["2023/sydney.jpg"] ||
		pts.Items[2][1] != -33.8688 || pts.Items[2][2] != 151.2093 || pts.Items[0][3] >= pts.Items[1][3] {
		t.Fatalf("points %+v", pts)
	}
	// Gallery filters apply.
	getJSON(t, fx.alice, fx.base+"/api/v1/map/points?camera=Nikon+Z6", &pts)
	if len(pts.Items) != 1 || pts.WithoutLocation != 0 {
		t.Fatalf("filtered %+v", pts)
	}
	// Bob sees nothing of Alice's.
	getJSON(t, fx.bob, fx.base+"/api/v1/map/points", &pts)
	if len(pts.Items) != 0 || pts.WithoutLocation != 0 {
		t.Fatalf("bob %+v", pts)
	}

	// Scan computed trips: 2021, 2022, Paris (14 May), Sydney (jump > 200 km).
	var ts []library.Trip
	if code := getJSON(t, fx.alice, fx.base+"/api/v1/trips", &ts); code != 200 || len(ts) != 4 {
		t.Fatalf("trips %d %+v", code, ts)
	}
	paris, sydney := ts[2], ts[3]
	if paris.Items != 2 || paris.Located != 2 || paris.BBox == nil || sydney.Items != 1 {
		t.Fatalf("trips %+v", ts)
	}
	var bobTrips []library.Trip
	getJSON(t, fx.bob, fx.base+"/api/v1/trips", &bobTrips)
	if len(bobTrips) != 0 {
		t.Fatalf("bob trips %+v", bobTrips)
	}
	url := func(f string, a ...any) string { return fx.base + "/api/v1/trips" + fmt.Sprintf(f, a...) }
	if code := send(t, fx.bob, "PATCH", url("/%d", paris.ID), map[string]string{"name": "mine"}); code != 404 {
		t.Fatalf("bob rename: %d", code)
	}
	if code := send(t, fx.alice, "PATCH", url("/%d", paris.ID), map[string]string{"name": ""}); code != 400 {
		t.Fatalf("empty rename: %d", code)
	}
	if code := send(t, fx.alice, "PATCH", url("/%d", paris.ID), map[string]string{"name": "Weekend"}); code != 204 {
		t.Fatalf("rename: %d", code)
	}
	var merged struct{ ID int64 }
	if code := postJSON(t, fx.alice, url("/merge"), map[string][]int64{"ids": {paris.ID, sydney.ID}}, &merged); code != 200 {
		t.Fatalf("merge: %d", code)
	}
	getJSON(t, fx.alice, url(""), &ts)
	if len(ts) != 3 || ts[2].Name != "Weekend" || ts[2].Items != 3 || ts[2].Auto {
		t.Fatalf("after merge %+v", ts)
	}
	if code := postJSON(t, fx.alice, url("/%d/split", ts[2].ID), map[string]int64{"media_id": fx.ids["2023/sydney.jpg"]}, nil); code != 200 {
		t.Fatalf("split: %d", code)
	}
	if code := postJSON(t, fx.alice, url("/%d/split", ts[2].ID), map[string]int64{"media_id": fx.ids["top.jpg"]}, nil); code != 400 {
		t.Fatalf("split outside: %d", code)
	}
	getJSON(t, fx.alice, url(""), &ts) // automatic trips get new ids after every edit
	if code := send(t, fx.alice, "DELETE", url("/%d", ts[0].ID), nil); code != 204 {
		t.Fatalf("hide: %d", code)
	}
	getJSON(t, fx.alice, url(""), &ts)
	if len(ts) != 3 || ts[0].Items != 1 || ts[1].Name != "Weekend" || ts[2].Name != "Weekend (2)" {
		t.Fatalf("after split+hide %+v", ts)
	}
	if code := send(t, fx.alice, "POST", url("/reset"), nil); code != 204 {
		t.Fatalf("reset: %d", code)
	}
	getJSON(t, fx.alice, url(""), &ts)
	if len(ts) != 4 || !ts[2].Auto {
		t.Fatalf("after reset %+v", ts)
	}
}
