package metadata

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"memories/internal/testmedia"
)

func TestReadPhotoGeneratedJPEG(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.jpg")
	err := testmedia.WriteJPEG(p, 64, 48, testmedia.EXIF{
		Make: "Canon", Model: "EOS R6",
		Taken: time.Date(2023, 5, 14, 10, 22, 33, 0, time.UTC), Offset: "+02:00",
		GPS: true, Lat: -33.8688, Lon: 151.2093,
	}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := ReadPhoto(p, "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if r.Make != "Canon" || r.Model != "EOS R6" {
		t.Errorf("camera: %q %q", r.Make, r.Model)
	}
	if !r.HasWall || r.Wall.Format(time.DateTime) != "2023-05-14 10:22:33" || r.Offset == nil {
		t.Errorf("date: %v %v %v", r.HasWall, r.Wall, r.Offset)
	}
	if !r.HasGPS || math.Abs(r.Lat+33.8688) > 1e-4 || math.Abs(r.Lon-151.2093) > 1e-4 {
		t.Errorf("gps: %v %v %v", r.HasGPS, r.Lat, r.Lon)
	}
}

func TestReadPhotoNoExifAndGarbage(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "plain.jpg")
	if err := testmedia.WriteJPEG(p, 8, 8, testmedia.EXIF{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	r, err := ReadPhoto(p, "image/jpeg")
	if err != nil || r.HasWall || r.HasGPS {
		t.Errorf("empty exif: %+v %v", r, err)
	}

	g := filepath.Join(dir, "garbage.jpg")
	os.WriteFile(g, []byte("this is not an image at all"), 0o644)
	if _, err := ReadPhoto(g, "image/jpeg"); err == nil {
		t.Error("expected error for garbage file")
	}
}

func TestEmbeddedPreview(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.cr2")
	if err := testmedia.WriteRawLike(p, 800, 600, 6); err != nil {
		t.Fatal(err)
	}
	pv, err := EmbeddedPreview(p, 640)
	if err != nil || pv.Width != 800 || pv.Orientation != 6 || pv.JPEG[0] != 0xFF {
		t.Fatalf("preview: w=%d o=%d err=%v", pv.Width, pv.Orientation, err)
	}
	if _, err := EmbeddedPreview(p, 1000); err != ErrNoPreview {
		t.Errorf("too-small preview accepted: %v", err)
	}
	if !IsRaw("image/x-canon-cr2") || !IsRaw("image/x-adobe-dng") || IsRaw("image/jpeg") {
		t.Error("IsRaw")
	}
}
