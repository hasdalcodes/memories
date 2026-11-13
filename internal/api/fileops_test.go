package api

import (
	"fmt"
	"net/http"
	"testing"
)

func TestFileOpsAPI(t *testing.T) {
	fx := galleryFixture(t)
	a, b := fx.ids["2023/paris/a.jpg"], fx.ids["2023/paris/b.jpg"]
	url := func(p string) string { return fx.base + "/api/v1" + p }

	type planned struct {
		ID      int64
		To      string
		Name    string
		Renamed bool
		Problem string
	}
	var plan struct {
		Op    int64
		Ready int
		Items []planned
	}
	move := map[string]any{"ids": []int64{a, b}, "root_id": fx.rootID, "folder": "2023/best"}
	if code := postJSON(t, fx.alice, url("/files/move/preview"), move, &plan); code != 200 || plan.Ready != 2 || plan.Op != 0 {
		t.Fatalf("preview %d %+v", code, plan)
	}
	if got := fx.paths(t, "folder=2023/best&root="+fmt.Sprint(fx.rootID)); len(got) != 0 {
		t.Fatalf("preview changed something: %v", got)
	}
	// Someone else's items or root: nothing happens.
	if code := postJSON(t, fx.bob, url("/files/move"), move, &plan); code != 400 && code != 404 {
		t.Errorf("bob moves alice's files: %d", code)
	}
	if code := postJSON(t, fx.bob, url("/files/delete"), map[string]any{"ids": []int64{a}}, &plan); code != 200 || plan.Ready != 0 {
		t.Errorf("bob deletes alice's file: %d %+v", code, plan)
	}
	if code := postJSON(t, fx.alice, url("/files/move"), move, &plan); code != 200 || plan.Ready != 2 || plan.Op == 0 {
		t.Fatalf("move %d %+v", code, plan)
	}
	moveOp := plan.Op
	if got := fx.paths(t, "folder=2023/best&root="+fmt.Sprint(fx.rootID)); !eq(got, []string{"2023/best/b.jpg", "2023/best/a.jpg"}) { // newest first
		t.Errorf("after move: %v", got)
	}
	var folders struct{ Folders []string }
	getJSON(t, fx.alice, url(fmt.Sprintf("/roots/%d/folders", fx.rootID)), &folders)
	if !eq(folders.Folders, []string{"2023", "2023/best", "2023/paris", "misc"}) {
		t.Errorf("folders %v", folders.Folders)
	}

	// A later title change on a: undoing the move first asks.
	var meta struct {
		Op    int64
		Items []struct{ Old, New string }
	}
	if code := postJSON(t, fx.alice, url("/media/metadata"), map[string]any{"ids": []int64{a}, "title": "Louvre"}, &meta); code != 200 || meta.Op == 0 {
		t.Fatalf("title %d %+v", code, meta)
	}
	var conflict struct {
		Error string
		Later []struct{ ID int64 }
	}
	if code := postJSON(t, fx.alice, url(fmt.Sprintf("/history/%d/undo", moveOp)), map[string]any{}, &conflict); code != 409 || len(conflict.Later) != 1 || conflict.Later[0].ID != meta.Op {
		t.Fatalf("undo conflict %d %+v", code, conflict)
	}
	if code := postJSON(t, fx.bob, url(fmt.Sprintf("/history/%d/undo", moveOp)), map[string]any{"with_later": true}, nil); code != 404 {
		t.Errorf("bob undoes alice's change: %d", code)
	}
	var undone struct{ Undone []int64 }
	if code := postJSON(t, fx.alice, url(fmt.Sprintf("/history/%d/undo", moveOp)), map[string]any{"with_later": true}, &undone); code != 200 || len(undone.Undone) != 2 {
		t.Fatalf("undo %d %+v", code, undone)
	}
	var detail struct{ Title string }
	getJSON(t, fx.alice, url(fmt.Sprintf("/media/%d", a)), &detail)
	if detail.Title != "" {
		t.Errorf("title not undone: %q", detail.Title)
	}
	var hist []struct {
		ID       int64
		Undoable bool
	}
	getJSON(t, fx.alice, url("/history"), &hist)
	if len(hist) != 2 || hist[0].Undoable || hist[1].Undoable {
		t.Errorf("history %+v", hist)
	}

	// Tags answer with an undoable op too.
	var tagged struct{ Op int64 }
	if code := postJSON(t, fx.alice, url("/media/tags"), map[string]any{"media_ids": []int64{b}, "add": []string{"x"}}, &tagged); code != 200 || tagged.Op == 0 {
		t.Errorf("tags %d %+v", code, tagged)
	}

	// Delete, list the trash, restore everything.
	if code := postJSON(t, fx.alice, url("/files/delete"), map[string]any{"ids": []int64{b}}, &plan); code != 200 || plan.Ready != 1 {
		t.Fatalf("delete %d %+v", code, plan)
	}
	var trash struct {
		Items []struct{ ID int64 }
		Bytes int64
	}
	getJSON(t, fx.alice, url("/trash"), &trash)
	if len(trash.Items) != 1 || trash.Bytes == 0 {
		t.Errorf("trash %+v", trash)
	}
	if code := getJSON(t, fx.alice, url(fmt.Sprintf("/media/%d", b)), nil); code != 404 {
		t.Errorf("trashed item still visible: %d", code)
	}
	if code := postJSON(t, fx.alice, url("/trash/restore"), nil, nil); code != 200 {
		t.Errorf("restore %d", code)
	}
	if code := getJSON(t, fx.alice, url(fmt.Sprintf("/media/%d", b)), nil); code != 200 {
		t.Errorf("restored item: %d", code)
	}

	// Edit preview is an image; a no-op edit is refused.
	resp, err := fx.alice.Get(url(fmt.Sprintf("/media/%d/edit/preview?rotate=90&preset=bw&size=64", a)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/jpeg" {
		t.Errorf("edit preview %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if code := postJSON(t, fx.alice, url(fmt.Sprintf("/media/%d/edit", a)), map[string]any{}, nil); code != http.StatusBadRequest {
		t.Errorf("no-op edit: %d", code)
	}
	var saved struct {
		Op      int64
		MediaID int64 `json:"media_id"`
	}
	if code := postJSON(t, fx.alice, url(fmt.Sprintf("/media/%d/edit", a)), map[string]any{"rotate": 90}, &saved); code != 200 || saved.MediaID == 0 {
		t.Fatalf("save edit %d %+v", code, saved)
	}
	if got := fx.paths(t, "folder=2023/paris&root="+fmt.Sprint(fx.rootID)); len(got) != 3 || !contains(got, "2023/paris/a-edit.jpg") {
		t.Errorf("after edit: %v", got)
	}
	var status struct{ Pending, Failed int }
	getJSON(t, fx.alice, url("/metadata/status"), &status)
	if status.Pending == 0 {
		t.Errorf("edited copy's metadata not queued: %+v", status)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
