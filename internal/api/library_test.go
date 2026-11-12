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

func loggedIn(t *testing.T, base, email string) *http.Client {
	t.Helper()
	c := client(t)
	creds := map[string]string{"email": email, "password": "longenough1"}
	post(t, c, base+"/api/v1/auth/register", creds)
	if r := post(t, c, base+"/api/v1/auth/login", creds); r.StatusCode != 200 {
		t.Fatalf("login %s: %d", email, r.StatusCode)
	}
	return c
}

func getJSON(t *testing.T, c *http.Client, url string, v any) int {
	t.Helper()
	r, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if v != nil {
		json.NewDecoder(r.Body).Decode(v)
	}
	return r.StatusCode
}

func postJSON(t *testing.T, c *http.Client, url string, body, v any) int {
	t.Helper()
	b, _ := json.Marshal(body)
	r, err := c.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if v != nil {
		json.NewDecoder(r.Body).Decode(v)
	}
	return r.StatusCode
}

func TestLibraryScanFlow(t *testing.T) {
	ts := newTestServer(t)
	alice := loggedIn(t, ts.URL, "alice@x.io")
	bob := loggedIn(t, ts.URL, "bob@x.io")

	dir := t.TempDir()
	for i := 0; i < 5; i++ {
		err := testmedia.WriteJPEG(filepath.Join(dir, fmt.Sprintf("p%d.jpg", i)), 8, 8, testmedia.EXIF{
			Taken: time.Date(2023, 7, 1, 12, i, 0, 0, time.UTC), GPS: true, Lat: 52.52, Lon: 13.405}, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "readme.txt"), []byte("x"), 0o644)

	if code := getJSON(t, client(t), ts.URL+"/api/v1/roots", nil); code != 401 {
		t.Fatalf("anonymous roots: %d", code)
	}
	var root struct{ ID int64 }
	if code := postJSON(t, alice, ts.URL+"/api/v1/roots", map[string]string{"path": dir}, &root); code != 201 {
		t.Fatalf("add root: %d", code)
	}
	if code := postJSON(t, alice, ts.URL+"/api/v1/roots", map[string]string{"path": "rel"}, nil); code != 400 {
		t.Fatalf("bad root: %d", code)
	}

	// Alice registered first, so she is the admin. Bob (non-admin) can't add folders,
	// and can't scan or see Alice's.
	if code := postJSON(t, bob, ts.URL+"/api/v1/roots", map[string]string{"path": t.TempDir()}, nil); code != 403 {
		t.Fatalf("non-admin add root: %d", code)
	}
	if code := postJSON(t, bob, fmt.Sprintf("%s/api/v1/roots/%d/scan", ts.URL, root.ID), nil, nil); code != 404 {
		t.Fatalf("bob scan: %d", code)
	}
	var bobRoots []map[string]any
	getJSON(t, bob, ts.URL+"/api/v1/roots", &bobRoots)
	if len(bobRoots) != 0 {
		t.Fatalf("bob sees roots: %v", bobRoots)
	}

	// Admin assigns a folder to Bob; Bob can then see and scan it.
	var me struct{ ID int64 }
	getJSON(t, bob, ts.URL+"/api/v1/me", &me)
	var bobRoot struct{ ID, OwnerID int64 }
	if code := postJSON(t, alice, ts.URL+"/api/v1/roots",
		map[string]any{"path": t.TempDir(), "owner_id": me.ID}, &bobRoot); code != 201 {
		t.Fatalf("admin assigns root: %d", code)
	}
	if code := postJSON(t, alice, ts.URL+"/api/v1/roots",
		map[string]any{"path": t.TempDir(), "owner_id": 9999}, nil); code != 400 {
		t.Fatalf("unknown owner: %d", code)
	}
	getJSON(t, bob, ts.URL+"/api/v1/roots", &bobRoots)
	if len(bobRoots) != 1 {
		t.Fatalf("bob roots after assignment: %v", bobRoots)
	}
	if code := postJSON(t, bob, fmt.Sprintf("%s/api/v1/roots/%d/scan", ts.URL, bobRoot.ID), nil, nil); code != 202 {
		t.Fatalf("bob scans own root: %d", code)
	}
	var adminRoots []map[string]any
	getJSON(t, alice, ts.URL+"/api/v1/roots", &adminRoots)
	if len(adminRoots) != 2 {
		t.Fatalf("admin should see all roots: %v", adminRoots)
	}

	var job struct {
		JobID int64 `json:"job_id"`
	}
	if code := postJSON(t, alice, fmt.Sprintf("%s/api/v1/roots/%d/scan", ts.URL, root.ID), nil, &job); code != 202 {
		t.Fatalf("scan: %d", code)
	}
	if code := getJSON(t, bob, fmt.Sprintf("%s/api/v1/jobs/%d", ts.URL, job.JobID), nil); code != 404 {
		t.Fatalf("bob job: %d", code)
	}
	var j struct {
		Status string
		Error  string
	}
	deadline := time.Now().Add(10 * time.Second)
	for j.Status != "done" && j.Status != "failed" && time.Now().Before(deadline) {
		getJSON(t, alice, fmt.Sprintf("%s/api/v1/jobs/%d", ts.URL, job.JobID), &j)
		time.Sleep(20 * time.Millisecond)
	}
	if j.Status != "done" {
		t.Fatalf("job: %+v", j)
	}

	// Page through media 2 at a time, newest first.
	var all []mediaItem
	cursor := ""
	for pages := 0; pages < 10; pages++ {
		var page struct {
			Items      []mediaItem `json:"items"`
			NextCursor string      `json:"next_cursor"`
		}
		getJSON(t, alice, ts.URL+"/api/v1/media?limit=2&cursor="+cursor, &page)
		all = append(all, page.Items...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if len(all) != 5 {
		t.Fatalf("media count: %d", len(all))
	}
	if all[0].Path != "p4.jpg" || all[4].Path != "p0.jpg" || all[0].TakenAt != "2023-07-01T10:04:00Z" ||
		all[0].TZ == nil || *all[0].TZ != "Europe/Berlin" || all[0].Lat == nil {
		t.Errorf("first item: %+v", all[0])
	}

	var bobMedia struct{ Items []mediaItem }
	getJSON(t, bob, ts.URL+"/api/v1/media", &bobMedia)
	if len(bobMedia.Items) != 0 {
		t.Errorf("bob sees alice's media: %d", len(bobMedia.Items))
	}

	req, _ := http.NewRequest("DELETE", fmt.Sprintf("%s/api/v1/roots/%d", ts.URL, root.ID), nil)
	if r, _ := bob.Do(req); r.StatusCode != 403 {
		t.Errorf("non-admin delete: %d", r.StatusCode)
	}
	req, _ = http.NewRequest("DELETE", fmt.Sprintf("%s/api/v1/roots/%d", ts.URL, root.ID), nil)
	if r, _ := alice.Do(req); r.StatusCode != 204 {
		t.Errorf("alice delete: %d", r.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(dir, "p0.jpg")); err != nil {
		t.Error("removing a root must not delete files on disk")
	}
}
