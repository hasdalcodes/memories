package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"net/http"

	"memories/internal/plugins"
	"memories/internal/testmedia"
	"memories/internal/thumbs"
	"memories/pkg/pluginapi"
	"memories/plugins/dupes/finder"
)

// TestDuplicatesPlugin runs the dupes module in-process (no .so) behind the
// real loader, host services, thumbnails and routes.
func TestDuplicatesPlugin(t *testing.T) {
	ts, s := newTestEnv(t)
	s.Thumbs = &thumbs.Service{Dir: t.TempDir(), Log: s.Log}
	pdir, data := t.TempDir(), t.TempDir()
	for _, f := range []string{"dupes.so", "broken.so", "old.so"} {
		os.WriteFile(filepath.Join(pdir, f), nil, 0o644)
	}
	s.DB.Exec(`INSERT INTO plugins(file, enabled) VALUES ('dupes.so', 1), ('broken.so', 1)`)
	pm := &plugins.Manager{Dir: pdir, DataDir: data, CacheDir: t.TempDir(), DB: s.DB, Log: s.Log, Services: s.PluginServices(nil),
		Open: func(path string) (pluginapi.Module, error) {
			if filepath.Base(path) == "broken.so" {
				return nil, errors.New("plugin was built with a different version of package x")
			}
			return finder.New(), nil
		}}
	if err := pm.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.Plugins = pm
	t.Cleanup(pm.Close)
	url := func(p string) string { return ts.URL + "/api/v1" + p }

	alice := loggedIn(t, ts.URL, "alice@x.io")
	bob := loggedIn(t, ts.URL, "bob@x.io")

	// Admin page: one running, one failed, one off.
	var list struct{ Plugins []plugins.Status }
	if code := getJSON(t, alice, url("/admin/plugins"), &list); code != 200 || len(list.Plugins) != 3 {
		t.Fatalf("admin list %d %+v", code, list)
	}
	byFile := map[string]plugins.Status{}
	for _, p := range list.Plugins {
		byFile[p.File] = p
	}
	if p := byFile["dupes.so"]; p.State != "loaded" || p.Name != "dupes" || p.Label != "Duplicates" {
		t.Errorf("dupes %+v", p)
	}
	if p := byFile["broken.so"]; p.State != "failed" || p.Error == "" {
		t.Errorf("broken %+v", p)
	}
	if p := byFile["old.so"]; p.State != "disabled" || p.Enabled {
		t.Errorf("old %+v", p)
	}
	if code := getJSON(t, bob, url("/admin/plugins"), nil); code != 403 {
		t.Errorf("non-admin plugin list: %d", code)
	}
	var st plugins.Status
	if code := sendJSON(t, alice, "PUT", url("/admin/plugins/old.so"), map[string]bool{"enabled": true}, &st); code != 200 || !st.Restart || !st.Enabled {
		t.Errorf("enable %d %+v", code, st)
	}
	var mods []struct{ Name, Label, Entry, API string }
	if getJSON(t, bob, url("/modules"), &mods); len(mods) != 1 || mods[0].Entry != "/m/dupes/app.js" || mods[0].API != "/api/v1/modules/dupes" {
		t.Fatalf("modules %+v", mods)
	}
	if r, err := client(t).Get(ts.URL + "/m/dupes/app.js"); err != nil || r.StatusCode != 200 {
		t.Fatalf("plugin asset: %v %v", err, r)
	}
	if code := getJSON(t, client(t), url("/modules/dupes/status"), nil); code != 401 {
		t.Errorf("anonymous plugin API: %d", code)
	}

	// Alice's library: a photo, a smaller re-saved copy, an edited copy, and
	// an unrelated photo.
	dir := t.TempDir()
	day := time.Date(2024, 6, 1, 9, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(testmedia.WriteScene(filepath.Join(dir, "beach.jpg"), 800, 600, 1, 90, testmedia.EXIF{Make: "Canon", Taken: day, GPS: true, Lat: 38.7, Lon: -9.1}, day))
	must(os.MkdirAll(filepath.Join(dir, "phone"), 0o755))
	must(testmedia.WriteScene(filepath.Join(dir, "phone", "IMG_0001.jpg"), 400, 300, 1, 50, testmedia.EXIF{Taken: day.Add(time.Second)}, day))
	must(testmedia.WriteScene(filepath.Join(dir, "beach-edit.jpg"), 800, 600, 1, 95, testmedia.EXIF{Taken: day}, day))
	must(testmedia.WriteScene(filepath.Join(dir, "forest.jpg"), 800, 600, 7, 90, testmedia.EXIF{Taken: day.Add(time.Hour)}, day))
	var root struct{ ID int64 }
	if code := postJSON(t, alice, url("/roots"), map[string]string{"path": dir}, &root); code != 201 {
		t.Fatalf("add root %d", code)
	}
	var job struct {
		JobID int64 `json:"job_id"`
		Job   int64 `json:"job"`
	}
	postJSON(t, alice, url(fmt.Sprintf("/roots/%d/scan", root.ID)), nil, &job)
	if waitJob(t, alice, ts.URL, job.JobID) != "done" {
		t.Fatal("scan failed")
	}

	var status struct{ Photos, Hashed, Stale, Failed int }
	getJSON(t, alice, url("/modules/dupes/status"), &status)
	if status.Photos != 4 || status.Hashed != 0 || status.Stale != 4 {
		t.Fatalf("status before %+v", status)
	}
	postJSON(t, alice, url("/modules/dupes/scan"), nil, &job)
	if waitJob(t, alice, ts.URL, job.Job) != "done" {
		t.Fatal("hash job failed")
	}
	getJSON(t, alice, url("/modules/dupes/status"), &status)
	if status.Hashed != 4 || status.Stale != 0 || status.Failed != 0 {
		t.Fatalf("status after %+v", status)
	}

	type member struct {
		ID         int64
		Name       string
		Keeper     bool
		EditedCopy bool `json:"edited_copy"`
		ReadOnly   string
	}
	type groupsResp struct {
		Total, Removable int
		Groups           []struct {
			Key, Keep int64
			Badges    []string
			Members   []member
		}
	}
	var g groupsResp
	getJSON(t, alice, url("/modules/dupes/groups?distance=8"), &g)
	if g.Total != 1 || len(g.Groups[0].Members) != 3 || g.Removable != 2 {
		t.Fatalf("groups %+v", g)
	}
	grp := g.Groups[0]
	ids := map[string]int64{}
	for _, m := range grp.Members {
		ids[m.Name] = m.ID
	}
	if grp.Keep != ids["beach.jpg"] || grp.Members[0].Name != "beach.jpg" {
		t.Errorf("keeper should be the original, got %+v", grp.Members)
	}
	// Bob sees nothing of Alice's.
	var bg groupsResp
	getJSON(t, bob, url("/modules/dupes/groups"), &bg)
	if bg.Total != 0 {
		t.Errorf("bob sees groups %+v", bg)
	}
	if code := postJSON(t, bob, url("/modules/dupes/dismiss"), map[string]any{"ids": []int64{ids["beach.jpg"], ids["IMG_0001.jpg"]}}, nil); code != 404 {
		t.Errorf("bob dismisses alice's pair: %d", code)
	}

	// "Not a duplicate" for the edited copy, then bring it back.
	pair := []int64{grp.Keep, ids["beach-edit.jpg"]}
	if code := postJSON(t, alice, url("/modules/dupes/dismiss"), map[string]any{"ids": pair}, nil); code != 200 {
		t.Fatalf("dismiss %d", code)
	}
	getJSON(t, alice, url("/modules/dupes/groups"), &g)
	if g.Total != 1 || len(g.Groups[0].Members) != 2 {
		t.Fatalf("after dismiss %+v", g)
	}
	var dis struct{ Pairs []struct{ A, B int64 } }
	getJSON(t, alice, url("/modules/dupes/dismissed"), &dis)
	if len(dis.Pairs) != 1 {
		t.Fatalf("dismissed %+v", dis)
	}
	postJSON(t, alice, url("/modules/dupes/undismiss"), map[string]any{"pairs": [][2]int64{{dis.Pairs[0].A, dis.Pairs[0].B}}}, nil)
	getJSON(t, alice, url("/modules/dupes/groups"), &g)
	if len(g.Groups[0].Members) != 3 {
		t.Fatalf("after undismiss %+v", g)
	}

	// Remove all suggested, keeping the edited copy by choice.
	key := fmt.Sprint(grp.Key)
	body := map[string]any{"distance": 8, "overrides": map[string]any{key: map[string]any{"keep": grp.Keep, "remove": []int64{ids["IMG_0001.jpg"]}}}}
	var res pluginapi.RemoveResult
	if code := postJSON(t, alice, url("/modules/dupes/remove-all"), map[string]any{"distance": 8, "dry_run": true}, &res); code != 200 || res.Removed != 2 || res.Op != 0 {
		t.Fatalf("dry run all %d %+v", code, res)
	}
	if code := postJSON(t, alice, url("/modules/dupes/remove-all"), body, &res); code != 200 || res.Removed != 1 || res.Op == 0 {
		t.Fatalf("remove all %d %+v", code, res)
	}
	if _, err := os.Stat(filepath.Join(dir, "phone", "IMG_0001.jpg")); err == nil {
		t.Error("removed photo still in place")
	}
	var trash struct{ Items []struct{ ID int64 } }
	getJSON(t, alice, url("/trash"), &trash)
	if len(trash.Items) != 1 || trash.Items[0].ID != ids["IMG_0001.jpg"] {
		t.Errorf("trash %+v", trash)
	}
	var hist []struct {
		ID   int64
		Kind string
	}
	getJSON(t, alice, url("/history"), &hist)
	if len(hist) == 0 || hist[0].Kind != "dedupe" || hist[0].ID != res.Op {
		t.Errorf("history %+v", hist)
	}
	getJSON(t, alice, url("/modules/dupes/groups"), &g)
	if g.Total != 1 || len(g.Groups[0].Members) != 2 {
		t.Errorf("groups after removal %+v", g)
	}
	// Undo brings it back into its group.
	if code := postJSON(t, alice, url(fmt.Sprintf("/history/%d/undo", res.Op)), map[string]any{}, nil); code != 200 {
		t.Fatalf("undo %d", code)
	}
	getJSON(t, alice, url("/modules/dupes/groups"), &g)
	if len(g.Groups[0].Members) != 3 {
		t.Errorf("after undo %+v", g)
	}

	// Someone else's photo in a set is refused.
	if code := postJSON(t, bob, url("/modules/dupes/remove"), map[string]any{"sets": []map[string]any{{"keep": grp.Keep, "remove": []int64{ids["IMG_0001.jpg"]}}}}, &res); code != 200 || res.Removed != 0 {
		t.Errorf("bob removes alice's photos %d %+v", code, res)
	}
}

func sendJSON(t *testing.T, c interface {
	Do(*http.Request) (*http.Response, error)
}, method, url string, body, v any) int {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	r, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if v != nil {
		json.NewDecoder(r.Body).Decode(v)
	}
	return r.StatusCode
}
