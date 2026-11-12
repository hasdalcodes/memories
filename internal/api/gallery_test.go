package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"memories/internal/testmedia"
)

type fixture struct {
	base       string
	alice, bob *http.Client
	ids        map[string]int64 // rel path -> id
	rootID     int64
}

// galleryFixture: Alice's library with
//
//	2023/sydney.jpg  23:30Z 14 May = 09:30 15 May in Sydney, Canon, GPS
//	2023/paris/a.jpg 14 May 12:00 Paris (GPS)
//	2023/paris/b.jpg 14 May 13:00 Paris (GPS), Nikon
//	misc/IMG_20220101_101010.jpg no EXIF: date from file name (uncertain)
//	top.jpg          no EXIF/GPS, mtime 2021
func galleryFixture(t *testing.T) fixture {
	t.Helper()
	ts := newTestServer(t)
	fx := fixture{base: ts.URL, alice: loggedIn(t, ts.URL, "alice@x.io"), bob: loggedIn(t, ts.URL, "bob@x.io"), ids: map[string]int64{}}
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "2023", "paris"), 0o755)
	os.MkdirAll(filepath.Join(dir, "misc"), 0o755)
	w := func(rel string, e testmedia.EXIF, mt time.Time) {
		if err := testmedia.WriteJPEG(filepath.Join(dir, rel), 16, 12, e, mt); err != nil {
			t.Fatal(err)
		}
	}
	w("2023/sydney.jpg", testmedia.EXIF{Make: "Canon", Model: "EOS R6", Taken: time.Date(2023, 5, 15, 9, 30, 0, 0, time.UTC),
		GPS: true, Lat: -33.8688, Lon: 151.2093}, time.Time{})
	w("2023/paris/a.jpg", testmedia.EXIF{Taken: time.Date(2023, 5, 14, 12, 0, 0, 0, time.UTC), GPS: true, Lat: 48.8566, Lon: 2.3522}, time.Time{})
	w("2023/paris/b.jpg", testmedia.EXIF{Make: "Nikon", Model: "Z6", Taken: time.Date(2023, 5, 14, 13, 0, 0, 0, time.UTC),
		GPS: true, Lat: 48.8566, Lon: 2.3522}, time.Time{})
	w("misc/IMG_20220101_101010.jpg", testmedia.EXIF{}, time.Time{})
	w("top.jpg", testmedia.EXIF{}, time.Date(2021, 3, 3, 3, 3, 3, 0, time.UTC))

	var root struct{ ID int64 }
	postJSON(t, fx.alice, fx.base+"/api/v1/roots", map[string]string{"path": dir}, &root)
	fx.rootID = root.ID
	var job struct {
		JobID int64 `json:"job_id"`
	}
	postJSON(t, fx.alice, fmt.Sprintf("%s/api/v1/roots/%d/scan", fx.base, root.ID), nil, &job)
	if st := waitJob(t, fx.alice, fx.base, job.JobID); st != "done" {
		t.Fatalf("scan: %s", st)
	}
	var list struct{ Items []mediaItem }
	getJSON(t, fx.alice, fx.base+"/api/v1/media", &list)
	for _, m := range list.Items {
		fx.ids[m.Path] = m.ID
	}
	if len(fx.ids) != 5 {
		t.Fatalf("fixture items: %v", fx.ids)
	}
	return fx
}

func (fx fixture) paths(t *testing.T, query string) []string {
	t.Helper()
	var list struct{ Items []mediaItem }
	if code := getJSON(t, fx.alice, fx.base+"/api/v1/media?"+query, &list); code != 200 {
		t.Fatalf("query %q: %d", query, code)
	}
	var out []string
	for _, m := range list.Items {
		out = append(out, m.Path)
	}
	return out
}

func eq(a, b []string) bool { return fmt.Sprint(a) == fmt.Sprint(b) }

func TestFilters(t *testing.T) {
	fx := galleryFixture(t)
	cases := map[string][]string{
		// Sydney photo is 14 May in UTC but 15 May locally: day filters use local time.
		"from=2023-05-15&to=2023-05-15": {"2023/sydney.jpg"},
		"from=2023-05-14&to=2023-05-14": {"2023/paris/b.jpg", "2023/paris/a.jpg"},
		"to=2022-12-31":                 {"misc/IMG_20220101_101010.jpg", "top.jpg"},
		"camera=Nikon+Z6":               {"2023/paris/b.jpg"},
		"gps=no":                        {"misc/IMG_20220101_101010.jpg", "top.jpg"},
		"uncertain=1":                   {"misc/IMG_20220101_101010.jpg", "top.jpg"},
		"q=paris":                       {"2023/paris/b.jpg", "2023/paris/a.jpg"},
		"q=canon":                       {"2023/sydney.jpg"},
		"q=100%25":                      nil, // literal "%" must not act as a wildcard
		fmt.Sprintf("root=%d&folder=2023", fx.rootID):             {"2023/sydney.jpg", "2023/paris/b.jpg", "2023/paris/a.jpg"},
		fmt.Sprintf("root=%d&folder=2023&recursive=0", fx.rootID): {"2023/sydney.jpg"},
		fmt.Sprintf("root=%d&recursive=0", fx.rootID):             {"top.jpg"},
		fmt.Sprintf("root=%d&folder=2023/par", fx.rootID):         nil, // prefix must match whole segments
	}
	for q, want := range cases {
		if got := fx.paths(t, q); !eq(got, want) {
			t.Errorf("%s:\n got %v\nwant %v", q, got, want)
		}
	}
	for _, bad := range []string{"from=yesterday", "kind=gif", "gps=maybe", "folder=x", "root=abc"} {
		if code := getJSON(t, fx.alice, fx.base+"/api/v1/media?"+bad, nil); code != 400 {
			t.Errorf("%s: %d", bad, code)
		}
	}
}

func TestIndexFacetsFoldersDetail(t *testing.T) {
	fx := galleryFixture(t)

	var idx struct{ Items [][6]int64 }
	getJSON(t, fx.alice, fx.base+"/api/v1/media/index", &idx)
	if len(idx.Items) != 5 || idx.Items[0][0] != fx.ids["2023/sydney.jpg"] || idx.Items[0][1] != 20230515 || idx.Items[0][2] != 640 || idx.Items[3][5] != 1 { // 640: fake renderer dims
		t.Errorf("index newest: %v", idx.Items)
	}
	getJSON(t, fx.alice, fx.base+"/api/v1/media/index?order=asc&gps=yes", &idx)
	if len(idx.Items) != 3 || idx.Items[0][0] != fx.ids["2023/paris/a.jpg"] {
		t.Errorf("index asc+filter: %v", idx.Items)
	}

	// gzip is applied to JSON when the client asks for it.
	req, _ := http.NewRequest("GET", fx.base+"/api/v1/media/index", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	tr := &http.Transport{DisableCompression: true}
	cl := &http.Client{Jar: fx.alice.Jar, Transport: tr}
	if r, err := cl.Do(req); err != nil || r.Header.Get("Content-Encoding") != "gzip" {
		t.Errorf("gzip: %v %v", err, r.Header)
	}

	var facets struct {
		Cameras []facet
		Years   []facet
	}
	getJSON(t, fx.alice, fx.base+"/api/v1/media/facets", &facets)
	if len(facets.Cameras) != 2 || len(facets.Years) != 3 || facets.Years[0].Value != "2023" || facets.Years[0].Count != 3 {
		t.Errorf("facets: %+v", facets)
	}

	var folders struct{ Folders []folderEntry }
	getJSON(t, fx.alice, fmt.Sprintf("%s/api/v1/folders?root=%d", fx.base, fx.rootID), &folders)
	if len(folders.Folders) != 2 || folders.Folders[0].Name != "2023" || folders.Folders[0].Count != 3 ||
		folders.Folders[0].CoverID != fx.ids["2023/sydney.jpg"] || folders.Folders[1].Name != "misc" {
		t.Errorf("top folders: %+v", folders.Folders)
	}
	getJSON(t, fx.alice, fmt.Sprintf("%s/api/v1/folders?root=%d&path=2023", fx.base, fx.rootID), &folders)
	if len(folders.Folders) != 1 || folders.Folders[0].Path != "2023/paris" || folders.Folders[0].Count != 2 {
		t.Errorf("2023 folders: %+v", folders.Folders)
	}
	if code := getJSON(t, fx.bob, fmt.Sprintf("%s/api/v1/folders?root=%d", fx.base, fx.rootID), nil); code != 404 {
		t.Errorf("bob folders: %d", code)
	}

	var d struct {
		Item            mediaItem
		Folder          string
		BrowserViewable bool `json:"browser_viewable"`
	}
	getJSON(t, fx.alice, fmt.Sprintf("%s/api/v1/media/%d", fx.base, fx.ids["2023/paris/b.jpg"]), &d)
	if d.Item.Camera == nil || *d.Item.Camera != "Nikon Z6" || d.Folder != "2023/paris" || !d.BrowserViewable ||
		d.Item.TakenLocal == nil || *d.Item.TakenLocal != "2023-05-14T13:00:00" {
		t.Errorf("detail: %+v", d)
	}
	if code := getJSON(t, fx.bob, fmt.Sprintf("%s/api/v1/media/%d", fx.base, fx.ids["top.jpg"]), nil); code != 404 {
		t.Errorf("bob detail: %d", code)
	}
}

func send(t *testing.T, c *http.Client, method, url string, body any) int {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	r, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	return r.StatusCode
}

func TestAlbumsAndTags(t *testing.T) {
	fx := galleryFixture(t)
	a, b, syd := fx.ids["2023/paris/a.jpg"], fx.ids["2023/paris/b.jpg"], fx.ids["2023/sydney.jpg"]

	var alb album
	if code := postJSON(t, fx.alice, fx.base+"/api/v1/albums", map[string]any{"name": " Paris trip ", "media_ids": []int64{a, b, a}}, &alb); code != 201 {
		t.Fatalf("create: %d", code)
	}
	if alb.Name != "Paris trip" || alb.Count != 2 {
		t.Errorf("created: %+v", alb)
	}
	if code := postJSON(t, fx.alice, fx.base+"/api/v1/albums", map[string]any{"name": "   "}, nil); code != 400 {
		t.Errorf("blank name: %d", code)
	}
	albumURL := fmt.Sprintf("%s/api/v1/albums/%d", fx.base, alb.ID)
	if code := postJSON(t, fx.alice, albumURL+"/items", map[string]any{"media_ids": []int64{syd}}, nil); code != 204 {
		t.Errorf("add: %d", code)
	}
	if got := fx.paths(t, fmt.Sprintf("album=%d", alb.ID)); len(got) != 3 {
		t.Errorf("album filter: %v", got)
	}
	if code := send(t, fx.alice, "PATCH", albumURL, map[string]any{"cover_id": b, "name": "Paris"}); code != 204 {
		t.Errorf("patch: %d", code)
	}
	if code := send(t, fx.alice, "PATCH", albumURL, map[string]any{"cover_id": fx.ids["top.jpg"]}); code != 400 {
		t.Errorf("cover outside album: %d", code)
	}
	if code := postJSON(t, fx.alice, albumURL+"/items/remove", map[string]any{"media_ids": []int64{b}}, nil); code != 204 {
		t.Errorf("remove: %d", code)
	}
	var albums []album
	getJSON(t, fx.alice, fx.base+"/api/v1/albums", &albums)
	if len(albums) != 1 || albums[0].Name != "Paris" || albums[0].Count != 2 || albums[0].CoverID == nil || *albums[0].CoverID != syd {
		t.Errorf("albums (cover should fall back to newest after its item was removed): %+v", albums)
	}

	// Bob can't see, change, or add his (nonexistent) media to Alice's album, nor add her media to his.
	getJSON(t, fx.bob, fx.base+"/api/v1/albums", &albums)
	if len(albums) != 0 {
		t.Errorf("bob sees albums: %+v", albums)
	}
	if code := send(t, fx.bob, "DELETE", albumURL, nil); code != 404 {
		t.Errorf("bob delete album: %d", code)
	}
	if code := postJSON(t, fx.bob, fx.base+"/api/v1/albums", map[string]any{"name": "mine", "media_ids": []int64{a}}, nil); code != 400 {
		t.Errorf("bob adds alice's media: %d", code)
	}

	// Tags.
	if code := postJSON(t, fx.alice, fx.base+"/api/v1/media/tags", map[string]any{"media_ids": []int64{a, b}, "add": []string{"food", "friends"}}, nil); code != 204 {
		t.Fatalf("tag: %d", code)
	}
	postJSON(t, fx.alice, fx.base+"/api/v1/media/tags", map[string]any{"media_ids": []int64{b}, "remove": []string{"friends"}}, nil)
	if got := fx.paths(t, "tag=food&tag=friends"); !eq(got, []string{"2023/paris/a.jpg"}) {
		t.Errorf("tag AND filter: %v", got)
	}
	if got := fx.paths(t, "q=frien"); !eq(got, []string{"2023/paris/a.jpg"}) {
		t.Errorf("text search over tags: %v", got)
	}
	var tags []tagCount
	getJSON(t, fx.alice, fx.base+"/api/v1/tags", &tags)
	if len(tags) != 2 || tags[0].Name != "food" || tags[0].Count != 2 || tags[1].Count != 1 {
		t.Errorf("tags: %+v", tags)
	}
	if code := send(t, fx.alice, "PATCH", fmt.Sprintf("%s/api/v1/tags/%d", fx.base, tags[0].ID), map[string]string{"name": "friends"}); code != 409 {
		t.Errorf("rename to existing: %d", code)
	}
	if code := send(t, fx.bob, "DELETE", fmt.Sprintf("%s/api/v1/tags/%d", fx.base, tags[0].ID), nil); code != 404 {
		t.Errorf("bob deletes alice's tag: %d", code)
	}
	if code := postJSON(t, fx.bob, fx.base+"/api/v1/media/tags", map[string]any{"media_ids": []int64{a}, "add": []string{"x"}}, nil); code != 400 {
		t.Errorf("bob tags alice's media: %d", code)
	}
	if code := send(t, fx.alice, "DELETE", albumURL, nil); code != 204 {
		t.Errorf("delete album: %d", code)
	}
	if got := fx.paths(t, ""); len(got) != 5 {
		t.Errorf("deleting an album must not delete media: %v", got)
	}
}
