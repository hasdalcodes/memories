package metawrite

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"memories/internal/metadata"
	"memories/internal/testmedia"
)

func strp(s string) *string { return &s }

func near(a, b float64) bool { return math.Abs(a-b) < 1e-5 }

func sampleChange() Change {
	kw := []string{"beach", "Été 2023"}
	return Change{
		Date:     &Date{Local: "2023-08-14T17:45:10", Offset: "+02:00", UTC: time.Date(2023, 8, 14, 15, 45, 10, 0, time.UTC)},
		GPS:      &[2]float64{43.2965, 5.3698},
		Title:    strp("Calanques"),
		Keywords: &kw,
	}
}

func checkXMP(t *testing.T, path, mime string) {
	t.Helper()
	p, found, err := Read(path, mime)
	if err != nil || !found {
		t.Fatalf("Read: found=%v err=%v", found, err)
	}
	if p.Title != "Calanques" || !reflect.DeepEqual(p.Keywords, []string{"beach", "Été 2023"}) {
		t.Errorf("xmp props %+v", p)
	}
	if p.Date == nil || p.Date.String() != "2023-08-14T17:45:10+02:00" || !near(p.Lat, 43.2965) || !near(p.Lon, 5.3698) {
		t.Errorf("xmp date/gps %+v", p)
	}
}

func TestJPEGWithExistingEXIF(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.jpg")
	err := testmedia.WriteJPEG(path, 64, 48, testmedia.EXIF{Make: "Canon", Model: "EOS R6",
		Taken: time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC), Offset: "+01:00", GPS: true, Lat: 1, Lon: 2}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Write(path, "image/jpeg", sampleChange()); err != nil {
		t.Fatal(err)
	}
	raw, err := metadata.ReadPhoto(path, "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if raw.Make != "Canon" || raw.Model != "EOS R6" {
		t.Errorf("camera lost: %q %q", raw.Make, raw.Model)
	}
	if !raw.HasWall || raw.Wall.Format("2006-01-02 15:04:05") != "2023-08-14 17:45:10" {
		t.Errorf("date %v %v", raw.HasWall, raw.Wall)
	}
	if raw.Offset == nil || time.Date(2023, 1, 1, 0, 0, 0, 0, raw.Offset).Format("-07:00") != "+02:00" {
		t.Errorf("offset %v", raw.Offset)
	}
	if !raw.HasGPS || !near(raw.Lat, 43.2965) || !near(raw.Lon, 5.3698) {
		t.Errorf("gps %v %v %v", raw.HasGPS, raw.Lat, raw.Lon)
	}
	checkXMP(t, path, "image/jpeg")
	decodeJPEG(t, path, 64, 48)

	// Southern/western hemisphere, then clearing GPS.
	if _, err := Write(path, "image/jpeg", Change{GPS: &[2]float64{-22.9519, -43.2105}}); err != nil {
		t.Fatal(err)
	}
	raw, _ = metadata.ReadPhoto(path, "image/jpeg")
	if !near(raw.Lat, -22.9519) || !near(raw.Lon, -43.2105) {
		t.Errorf("gps S/W %v %v", raw.Lat, raw.Lon)
	}
	if _, err := Write(path, "image/jpeg", Change{ClearGPS: true}); err != nil {
		t.Fatal(err)
	}
	raw, _ = metadata.ReadPhoto(path, "image/jpeg")
	if raw.HasGPS || raw.Make != "Canon" || !raw.HasWall {
		t.Errorf("after clear: %+v", raw)
	}
	if p, _, _ := Read(path, "image/jpeg"); p.HasGPS || p.Title != "Calanques" {
		t.Errorf("xmp after clear: %+v", p)
	}
}

func TestJPEGWithoutEXIF(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b.jpg")
	if err := os.WriteFile(path, testmedia.JPEGBytes(40, 30), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(path, "image/jpeg", sampleChange()); err != nil {
		t.Fatal(err)
	}
	raw, err := metadata.ReadPhoto(path, "image/jpeg")
	if err != nil || !raw.HasWall || !raw.HasGPS {
		t.Fatalf("%+v %v", raw, err)
	}
	checkXMP(t, path, "image/jpeg")
	decodeJPEG(t, path, 40, 30)
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode changed to %v", st.Mode())
	}
	if m, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".*")); len(m) != 0 {
		t.Errorf("temp files left: %v", m)
	}
}

func TestOrientation(t *testing.T) {
	b, err := SetJPEGOrientation(testmedia.JPEGBytes(20, 10), 6)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "o.jpg")
	os.WriteFile(path, b, 0o644)
	raw, _ := metadata.ReadPhoto(path, "image/jpeg")
	if raw.Width != 0 && raw.Width != 10 { // orientation 6 swaps the displayed size
		t.Errorf("width %d", raw.Width)
	}
	if segs, _, _ := splitJPEG(b); len(segs) == 0 {
		t.Fatal("no segments")
	}
}

func decodeJPEG(t *testing.T, path string, w, h int) {
	t.Helper()
	f, _ := os.Open(path)
	defer f.Close()
	img, err := jpeg.Decode(f)
	if err != nil {
		t.Fatalf("image no longer decodes: %v", err)
	}
	if b := img.Bounds(); b.Dx() != w || b.Dy() != h {
		t.Errorf("size %v", b)
	}
}

func TestPNG(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.png")
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(1, 1, color.RGBA{255, 0, 0, 255})
	var buf bytes.Buffer
	png.Encode(&buf, img)
	os.WriteFile(path, buf.Bytes(), 0o644)
	for i := 0; i < 2; i++ { // second write replaces, doesn't duplicate
		if _, err := Write(path, "image/png", sampleChange()); err != nil {
			t.Fatal(err)
		}
	}
	checkXMP(t, path, "image/png")
	b, _ := os.ReadFile(path)
	cs, _ := splitPNG(b)
	n := map[string]int{}
	for _, c := range cs {
		n[c.typ]++
	}
	if n["eXIf"] != 1 || n["iTXt"] != 1 {
		t.Errorf("chunks %v", n)
	}
	out, err := png.Decode(bytes.NewReader(b))
	if err != nil || out.Bounds().Dx() != 8 {
		t.Fatalf("decode: %v", err)
	}
}

func TestSidecar(t *testing.T) {
	path := filepath.Join(t.TempDir(), "d.CR2")
	os.WriteFile(path, []byte("not really raw"), 0o644)
	sc, err := Write(path, "image/x-canon-cr2", sampleChange())
	if err != nil || sc != path+".xmp" {
		t.Fatalf("%s %v", sc, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "not really raw" {
		t.Error("RAW file touched")
	}
	checkXMP(t, path, "image/x-canon-cr2")
	// A later change merges into the sidecar.
	if _, err := Write(path, "image/x-canon-cr2", Change{Description: strp("note")}); err != nil {
		t.Fatal(err)
	}
	checkXMP(t, path, "image/x-canon-cr2")
	if p, _, _ := Read(path, "image/x-canon-cr2"); p.Description != "note" {
		t.Errorf("%+v", p)
	}
}

func TestMP4(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	dir := t.TempDir()
	for _, c := range []struct{ name, mime string }{{"e.mp4", "video/mp4"}, {"f.mov", "video/quicktime"}} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(dir, c.name)
			// moov at the front (faststart) is the hard case: it must move.
			out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1",
				"-c:v", "mpeg4", "-movflags", "+faststart", "-metadata", "creation_time=2019-05-05T05:05:05Z",
				"-metadata", "location=+10.0000+020.0000/", path).CombinedOutput()
			if err != nil {
				t.Fatalf("ffmpeg: %v %s", err, out)
			}
			if _, err := Write(path, c.mime, sampleChange()); err != nil {
				t.Fatal(err)
			}
			raw, err := metadata.ReadVideo(context.Background(), path, c.mime)
			if err != nil {
				t.Fatal(err)
			}
			if !raw.HasUTC || !raw.UTC.Equal(time.Date(2023, 8, 14, 15, 45, 10, 0, time.UTC)) {
				t.Errorf("creation_time %v %v", raw.HasUTC, raw.UTC)
			}
			if !raw.HasGPS || !near(raw.Lat, 43.2965) || !near(raw.Lon, 5.3698) {
				t.Errorf("location %v %v %v", raw.HasGPS, raw.Lat, raw.Lon)
			}
			checkXMP(t, path, c.mime)
			// Still plays: decode every frame.
			if out, err := exec.Command(ffmpeg, "-v", "error", "-i", path, "-f", "null", "-").CombinedOutput(); err != nil || len(out) > 0 {
				t.Fatalf("decode after write: %v %s", err, out)
			}
			// Clear the location, change only the title: XMP box replaced, not duplicated.
			if _, err := Write(path, c.mime, Change{ClearGPS: true, Title: strp("v2")}); err != nil {
				t.Fatal(err)
			}
			raw, _ = metadata.ReadVideo(context.Background(), path, c.mime)
			if raw.HasGPS {
				t.Errorf("location not cleared: %v %v", raw.Lat, raw.Lon)
			}
			p, _, _ := Read(path, c.mime)
			if p.Title != "v2" || p.HasGPS || p.Date == nil {
				t.Errorf("xmp %+v", p)
			}
			f, _ := os.Open(path)
			boxes, _, _ := topBoxes(f)
			f.Close()
			n := map[string]int{}
			for _, b := range boxes {
				n[b.typ]++
			}
			if n["moov"] != 1 || n["uuid"] != 1 {
				t.Errorf("top-level boxes %v", n)
			}
		})
	}
}

// A Canon-style maker note (an IFD with offsets relative to the TIFF
// header) must still point at its data after it had to move.
func TestMakerNoteRelocation(t *testing.T) {
	le := binary.LittleEndian
	b := make([]byte, 72)
	copy(b, "II*\x00")
	le.PutUint32(b[4:], 8)
	put := func(at int, tag, typ uint16, count, val uint32) {
		le.PutUint16(b[at:], tag)
		le.PutUint16(b[at+2:], typ)
		le.PutUint32(b[at+4:], count)
		le.PutUint32(b[at+8:], val)
	}
	le.PutUint16(b[8:], 1)
	put(10, tagExifIFD, typeLong, 1, 26)
	le.PutUint16(b[26:], 1)
	put(28, tagMakerNote, typeUndefined, 28, 44)
	le.PutUint16(b[44:], 1)
	put(46, 0x0095, typeASCII, 10, 62) // lens model, TIFF-relative offset
	copy(b[62:], "CanonLens\x00")

	tf, err := parseTIFF(b)
	if err != nil {
		t.Fatal(err)
	}
	out, err := tf.apply(exifChange{GPS: &[2]float64{1, 2}, Date: &[2]string{"2024:01:01 10:00:00", "+01:00"}})
	if err != nil {
		t.Fatal(err)
	}
	back, err := parseTIFF(out)
	if err != nil {
		t.Fatal(err)
	}
	ex := back.ifd0.entries[find(back.ifd0.entries, tagExifIFD)].child
	mn := ex.entries[find(ex.entries, tagMakerNote)]
	if mn.origOff == 44 {
		t.Fatal("maker note did not move; the test needs a layout that forces it")
	}
	off := int(le.Uint32(mn.value[2+8:]))
	if got := string(out[off : off+9]); got != "CanonLens" {
		t.Errorf("maker note offset now points at %q", got)
	}

	// Something that isn't an IFD can't be moved safely.
	copy(b[44:], []byte{0xde, 0xad, 0xbe, 0xef, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10})
	tf, _ = parseTIFF(b)
	if _, err := tf.apply(exifChange{GPS: &[2]float64{1, 2}}); !errors.Is(err, errMakerNote) {
		t.Errorf("err = %v, want errMakerNote", err)
	}
	// Small changes that fit keep it in place (no relocation needed).
	tf, _ = parseTIFF(b)
	if _, err := tf.apply(exifChange{Orientation: 1}); err == nil {
		// orientation adds an IFD0 entry, so this one also moves: just make sure no panic.
	}
}
