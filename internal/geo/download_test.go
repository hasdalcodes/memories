package geo

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func zipOf(t *testing.T, name, body string) []byte {
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, _ := zw.Create(name)
	w.Write([]byte(body))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestEnsureGeoNames(t *testing.T) {
	hits := 0
	good := zipOf(t, "cities1000.txt", sample)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch r.URL.Path {
		case "/ok.zip":
			w.Write(good)
		case "/garbage.zip":
			w.Write([]byte("<html>not a zip</html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	dir := t.TempDir()

	p := filepath.Join(dir, "sub", "cities1000.zip")
	got, err := EnsureGeoNames(ctx, nil, srv.URL+"/ok.zip", p)
	if err != nil || !got {
		t.Fatalf("download: %v %v", got, err)
	}
	g, err := LoadGeoNames(p, 50)
	if err != nil {
		t.Fatal(err)
	}
	if pl, ok := g.Lookup(48.85, 2.35); !ok || pl.City != "Paris" {
		t.Errorf("lookup after download: %+v", pl)
	}
	if got, _ := EnsureGeoNames(ctx, nil, srv.URL+"/ok.zip", p); got || hits != 1 {
		t.Errorf("second call must not re-download (hits=%d)", hits)
	}

	for _, u := range []string{"/garbage.zip", "/missing.zip"} {
		bad := filepath.Join(dir, "bad"+filepath.Base(u))
		if _, err := EnsureGeoNames(ctx, nil, srv.URL+u, bad); err == nil {
			t.Errorf("%s: expected error", u)
		}
		if _, err := os.Stat(bad); err == nil {
			t.Errorf("%s: failed download left a file behind", u)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".geonames-*")); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
}
