package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"testing"
	"time"

	"io"
	"log/slog"

	"memories/internal/auth"
	"memories/internal/config"
	"memories/internal/db"
	"memories/internal/geo"
	"memories/internal/jobs"
	"memories/internal/library"
	"memories/internal/media"
	"memories/web"
)

func newTestServer(t *testing.T) *httptest.Server {
	ts, _ := newTestEnv(t)
	return ts
}

func newTestEnv(t *testing.T) (*httptest.Server, *Server) {
	t.Helper()
	d, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	cfg := config.Default(t.TempDir())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	jm, err := jobs.NewManager(d, log)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		Cfg: cfg, DB: d, Log: log, Jobs: jm, Web: web.FS(),
		Auth:       auth.New(d, cfg.SessionTTL),
		Roots:      &library.Roots{DB: d},
		Scanner:    &library.Scanner{DB: d, Log: log, TZLookup: geo.TimezoneAt, DefaultTZ: time.UTC, Workers: 2},
		Thumbs:     &fakeThumbs{dir: t.TempDir()},
		Transcoder: &media.Transcoder{Dir: t.TempDir()},
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() { ts.Close(); jm.Close() })
	return ts, s
}

func client(t *testing.T) *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}

func post(t *testing.T, c *http.Client, url string, body any) *http.Response {
	t.Helper()
	b, _ := json.Marshal(body)
	r, err := c.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	return r
}

func TestAuthFlow(t *testing.T) {
	ts := newTestServer(t)
	c := client(t)
	creds := map[string]string{"email": "me@x.io", "password": "longenough1"}

	if r, _ := c.Get(ts.URL + "/api/v1/me"); r.StatusCode != 401 {
		t.Fatalf("me before login: %d", r.StatusCode)
	}
	if r := post(t, c, ts.URL+"/api/v1/auth/register", creds); r.StatusCode != 201 {
		t.Fatalf("register: %d", r.StatusCode)
	}
	if r := post(t, c, ts.URL+"/api/v1/auth/register", creds); r.StatusCode != 409 {
		t.Fatalf("duplicate register: %d", r.StatusCode)
	}
	if r := post(t, c, ts.URL+"/api/v1/auth/login", map[string]string{"email": "me@x.io", "password": "nopenopenope"}); r.StatusCode != 401 {
		t.Fatalf("bad login: %d", r.StatusCode)
	}
	r := post(t, c, ts.URL+"/api/v1/auth/login", creds)
	if r.StatusCode != 200 {
		t.Fatalf("login: %d", r.StatusCode)
	}
	ck := r.Cookies()
	if len(ck) != 1 || !ck[0].HttpOnly || ck[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie flags wrong: %+v", ck)
	}

	me, _ := c.Get(ts.URL + "/api/v1/me")
	var u auth.User
	json.NewDecoder(me.Body).Decode(&u)
	me.Body.Close()
	if me.StatusCode != 200 || u.Email != "me@x.io" {
		t.Fatalf("me: %d %+v", me.StatusCode, u)
	}

	if r := post(t, c, ts.URL+"/api/v1/auth/logout", nil); r.StatusCode != 204 {
		t.Fatalf("logout: %d", r.StatusCode)
	}
	if r, _ := c.Get(ts.URL + "/api/v1/me"); r.StatusCode != 401 {
		t.Fatalf("me after logout: %d", r.StatusCode)
	}
}

func TestRejectsBadJSONAndServesWeb(t *testing.T) {
	ts := newTestServer(t)
	c := client(t)
	r, _ := c.Post(ts.URL+"/api/v1/auth/login", "application/json", bytes.NewReader([]byte(`{"email":1,"extra":true}`)))
	if r.StatusCode != 400 {
		t.Fatalf("bad json: %d", r.StatusCode)
	}
	if r, _ := c.Get(ts.URL + "/api/v1/nope"); r.StatusCode != 404 {
		t.Fatalf("unknown api route: %d", r.StatusCode)
	}
	r, _ = c.Get(ts.URL + "/")
	if r.StatusCode != 200 || r.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("index: %d %v", r.StatusCode, r.Header)
	}
	r, _ = c.Get(ts.URL + "/js/app.js")
	if r.StatusCode != 200 {
		t.Fatalf("app.js: %d", r.StatusCode)
	}
}
