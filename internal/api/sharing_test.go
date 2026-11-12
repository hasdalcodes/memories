package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"memories/internal/library"
)

func TestSharingAccess(t *testing.T) {
	fx := galleryFixture(t)
	carol := loggedIn(t, fx.base, "carol@x.io")
	api := func(f string, a ...any) string { return fx.base + "/api/v1" + fmt.Sprintf(f, a...) }
	pa, pb, syd := fx.ids["2023/paris/a.jpg"], fx.ids["2023/paris/b.jpg"], fx.ids["2023/sydney.jpg"]

	var created struct{ ID int64 }
	postJSON(t, fx.alice, api("/albums"), map[string]any{"name": "Paris", "media_ids": []int64{pa, pb}}, &created)
	albumID := created.ID

	// Sharing: by exact email; not yourself; only your own album.
	for email, want := range map[string]int{"nobody@x.io": 400, "alice@x.io": 400, "BOB@x.io": 200} {
		if code := postJSON(t, fx.alice, api("/albums/%d/shares", albumID), map[string]string{"email": email}, nil); code != want {
			t.Fatalf("share with %s: %d, want %d", email, code, want)
		}
	}
	if code := postJSON(t, fx.bob, api("/albums/%d/shares", albumID), map[string]string{"email": "carol@x.io"}, nil); code != 404 {
		t.Fatalf("bob re-sharing alice's album: %d", code)
	}
	var recips []library.Recipient
	getJSON(t, fx.alice, api("/albums/%d/shares", albumID), &recips)
	if len(recips) != 1 || recips[0].Email != "bob@x.io" {
		t.Fatalf("recipients %+v", recips)
	}
	var albums []album
	getJSON(t, fx.alice, api("/albums"), &albums)
	if len(albums) != 1 || albums[0].Shared != 1 {
		t.Fatalf("albums %+v", albums)
	}

	// Bob sees the share and browses it with the normal list endpoints.
	var shared []library.Shared
	getJSON(t, fx.bob, api("/shared"), &shared)
	if len(shared) != 1 || shared[0].Kind != "album" || shared[0].OwnerEmail != "alice@x.io" || shared[0].Items != 2 || shared[0].CoverID == nil {
		t.Fatalf("shared %+v", shared)
	}
	var list struct{ Items []mediaItem }
	getJSON(t, fx.bob, api("/media?shared_album=%d", albumID), &list)
	if len(list.Items) != 2 {
		t.Fatalf("bob's view of the album: %+v", list.Items)
	}
	var pts struct{ Items [][6]float64 }
	getJSON(t, fx.bob, api("/map/points?shared_album=%d", albumID), &pts)
	if len(pts.Items) != 2 {
		t.Fatalf("bob's map: %+v", pts)
	}
	getJSON(t, carol, api("/media?shared_album=%d", albumID), &list)
	if len(list.Items) != 0 {
		t.Fatalf("carol sees %d items", len(list.Items))
	}
	if code := getJSON(t, fx.bob, api("/map/unlocated?shared_album=%d", albumID), nil); code != 400 {
		t.Fatalf("suggestions on a share: %d", code)
	}
	if code := getJSON(t, fx.bob, api("/media?shared_album=1&shared_trip=1"), nil); code != 400 {
		t.Fatalf("two scopes: %d", code)
	}

	// Item endpoints: shared items yes, others no.
	status := func(c *http.Client, url string) (int, http.Header) {
		r, err := c.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode, r.Header
	}
	if code, _ := status(fx.bob, api("/media/%d/thumb", pa)); code != 200 {
		t.Fatalf("bob thumb of shared item: %d", code)
	}
	code, h := status(fx.bob, api("/media/%d/original?download=1", pa))
	if code != 200 || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || !strings.Contains(h.Get("Content-Disposition"), "a.jpg") {
		t.Fatalf("download: %d %q", code, h.Get("Content-Disposition"))
	}
	for _, u := range []string{"/media/%d/thumb", "/media/%d/original", "/media/%d"} {
		if code, _ := status(fx.bob, api(u, syd)); code != 404 {
			t.Fatalf("bob %s of unshared item: %d", u, code)
		}
		if code, _ := status(carol, api(u, pa)); code != 404 {
			t.Fatalf("carol %s: %d", u, code)
		}
	}
	var detail map[string]any
	getJSON(t, fx.bob, api("/media/%d", pa), &detail)
	item, _ := detail["item"].(map[string]any)
	if detail["owned"] != false || detail["owner_email"] != "alice@x.io" || item["path"] != "a.jpg" || item["lat"] == nil {
		t.Fatalf("bob's detail: %+v", detail)
	}
	getJSON(t, fx.alice, api("/media/%d", pa), &detail)
	if detail["owned"] != true {
		t.Fatalf("alice's detail: %+v", detail)
	}

	// Recipients can't change anything.
	if code := postJSON(t, fx.bob, api("/media/tags"), map[string]any{"media_ids": []int64{pa}, "add": []string{"x"}}, nil); code != 400 {
		t.Fatalf("bob tags alice's photo: %d", code)
	}
	var placed struct{ Changed int }
	postJSON(t, fx.bob, api("/media/location"), map[string]any{"ids": []int64{pa}, "lat": 1.0, "lon": 1.0}, &placed)
	if placed.Changed != 0 {
		t.Fatalf("bob moved alice's photo")
	}
	if code := postJSON(t, fx.bob, api("/albums"), map[string]any{"name": "Mine", "media_ids": []int64{pa}}, nil); code != 400 {
		t.Fatalf("bob added alice's photo to his album: %d", code)
	}

	// A shared trip.
	var trips []library.Trip
	getJSON(t, fx.alice, api("/trips"), &trips)
	sydney := trips[len(trips)-1]
	postJSON(t, fx.alice, api("/trips/%d/shares", sydney.ID), map[string]string{"email": "bob@x.io"}, nil)
	getJSON(t, fx.bob, api("/map/points?shared_trip=%d", sydney.ID), &pts)
	if len(pts.Items) != 1 || int64(pts.Items[0][0]) != syd {
		t.Fatalf("shared trip points: %+v", pts)
	}
	var info library.Shared
	if code := getJSON(t, fx.bob, api("/shared/trip/%d", sydney.ID), &info); code != 200 || info.Name != sydney.Name || info.BBox == nil {
		t.Fatalf("trip info %d %+v", code, info)
	}
	if code := getJSON(t, carol, api("/shared/trip/%d", sydney.ID), nil); code != 404 {
		t.Fatalf("carol trip info: %d", code)
	}

	// Leaving and unsharing.
	if code := send(t, fx.bob, "DELETE", api("/shared/album/%d", albumID), nil); code != 204 {
		t.Fatalf("leave: %d", code)
	}
	getJSON(t, fx.bob, api("/shared"), &shared)
	if len(shared) != 1 || shared[0].Kind != "trip" {
		t.Fatalf("after leave %+v", shared)
	}
	if code := send(t, fx.alice, "DELETE", api("/trips/%d/shares/%d", sydney.ID, recips[0].UserID), nil); code != 204 {
		t.Fatalf("unshare: %d", code)
	}
	if code, _ := status(fx.bob, api("/media/%d/thumb", syd)); code != 404 {
		t.Fatalf("thumb after unshare: %d", code)
	}
}

func TestAPITokensAndPassword(t *testing.T) {
	ts := newTestServer(t)
	alice := loggedIn(t, ts.URL, "alice@x.io") // first account: admin
	api := ts.URL + "/api/v1"
	bearer := func(tok, method, url string) int {
		req, _ := http.NewRequest(method, url, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}

	var app tokenResponse
	if code := postJSON(t, client(t), api+"/auth/token", map[string]string{"email": "alice@x.io", "password": "wrong-password", "device": "Phone"}, &app); code != 401 {
		t.Fatalf("bad app login: %d", code)
	}
	if code := postJSON(t, client(t), api+"/auth/token", map[string]string{"email": "alice@x.io", "password": "longenough1", "device": "Phone"}, &app); code != 201 || app.Token == "" || app.Info.Kind != "app" || app.User == nil {
		t.Fatalf("app login: %d %+v", code, app)
	}
	var manual tokenResponse
	postJSON(t, alice, api+"/tokens", map[string]string{"name": "Backup script"}, &manual)
	if manual.Token == "" || manual.Info.Kind != "manual" {
		t.Fatalf("manual token %+v", manual)
	}
	if code := bearer(app.Token, "GET", api+"/me"); code != 200 {
		t.Fatalf("me with token: %d", code)
	}
	if code := bearer(app.Token, "GET", api+"/admin/users"); code != 403 {
		t.Fatalf("admin with token: %d", code)
	}
	if code := bearer(app.Token, "POST", api+"/roots"); code != 403 {
		t.Fatalf("add root with token: %d", code)
	}
	var list []struct{ ID int64 }
	getJSON(t, alice, api+"/tokens", &list)
	if len(list) != 2 {
		t.Fatalf("tokens %+v", list)
	}
	if code := send(t, alice, "DELETE", fmt.Sprintf("%s/tokens/%d", api, manual.Info.ID), nil); code != 204 {
		t.Fatalf("revoke: %d", code)
	}
	if code := bearer(manual.Token, "GET", api+"/me"); code != 401 {
		t.Fatalf("revoked token: %d", code)
	}

	// Changing the password ends everything, this session included.
	if code := postJSON(t, alice, api+"/auth/password", map[string]string{"current": "nope-nope-nope", "new": "brand new password"}, nil); code != 400 {
		t.Fatalf("wrong current password: %d", code)
	}
	if code := postJSON(t, alice, api+"/auth/password", map[string]string{"current": "longenough1", "new": "brand new password"}, nil); code != 204 {
		t.Fatalf("change password: %d", code)
	}
	if code := getJSON(t, alice, api+"/me", nil); code != 401 {
		t.Fatalf("session after password change: %d", code)
	}
	if code := bearer(app.Token, "GET", api+"/me"); code != 401 {
		t.Fatalf("token after password change: %d", code)
	}
}
