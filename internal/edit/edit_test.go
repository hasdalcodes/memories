package edit

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"memories/internal/metawrite"
	"memories/internal/thumbs"
)

func TestMain(m *testing.M) {
	thumbs.Startup(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

// A 64×32 JPEG stored sideways: red on the left half, blue on the right,
// with EXIF orientation 6 (display rotated 90° clockwise: red on top).
func sideways(t *testing.T, dir string) string {
	img := image.NewRGBA(image.Rect(0, 0, 64, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 64; x++ {
			c := color.RGBA{220, 20, 20, 255}
			if x >= 32 {
				c = color.RGBA{20, 20, 220, 255}
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95})
	b, err := metawrite.SetJPEGOrientation(buf.Bytes(), 6)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "s.jpg")
	os.WriteFile(p, b, 0o644)
	return p
}

func decode(t *testing.T, p string) image.Image {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func reddish(c color.Color) bool { r, _, b, _ := c.RGBA(); return r > b*2 }
func bluish(c color.Color) bool  { r, _, b, _ := c.RGBA(); return b > r*2 }

func TestTurnsLosslessAndReencodedAgree(t *testing.T) {
	dir := t.TempDir()
	src := sideways(t, dir)
	// Upright it is 32 wide, 64 tall, red on top. Rotating 90° more puts
	// red on the right (and makes it 64×32).
	p := Params{Rotate: 90}
	check := func(name string) {
		img := decode(t, filepath.Join(dir, name))
		if b := img.Bounds(); b.Dx() != 64 || b.Dy() != 32 {
			t.Fatalf("%s: size %v", name, b)
		}
		if !reddish(img.At(56, 16)) || !bluish(img.At(8, 16)) {
			t.Errorf("%s: red should be right, blue left: %v %v", name, img.At(56, 16), img.At(8, 16))
		}
	}
	if _, err := exec.LookPath("jpegtran"); err == nil {
		if err := Save(src, "image/jpeg", p, filepath.Join(dir, "lossless.jpg"), "image/jpeg"); err != nil {
			t.Fatal(err)
		}
		check("lossless.jpg")
	}
	old := Jpegtran
	Jpegtran = ""
	defer func() { Jpegtran = old }()
	if err := Save(src, "image/jpeg", p, filepath.Join(dir, "vips.jpg"), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	check("vips.jpg")

	// Flip of the upright image: red stays on top.
	if err := Save(src, "image/jpeg", Params{FlipH: true}, filepath.Join(dir, "flip.jpg"), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	img := decode(t, filepath.Join(dir, "flip.jpg"))
	if b := img.Bounds(); b.Dx() != 32 || !reddish(img.At(16, 8)) {
		t.Errorf("flip: %v %v", b, img.At(16, 8))
	}
}

func TestComposeTurns(t *testing.T) {
	if rot90.then(rot90).then(rot90).then(rot90) != identity || flipH.then(flipH) != identity {
		t.Fatal("group laws")
	}
	// Every orientation followed by its inverse is upright.
	for o, tr := range orientationTurn {
		found := false
		for _, u := range orientationTurn {
			if tr.then(u) == identity {
				found = true
			}
		}
		if !found {
			t.Errorf("orientation %d has no inverse", o)
		}
	}
}

func TestCropStraightenColour(t *testing.T) {
	dir := t.TempDir()
	src := sideways(t, dir) // upright 32×64
	p := Params{Crop: &Rect{X: 0, Y: 0, W: 1, H: 0.5}, Preset: "bw"}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := Save(src, "image/jpeg", p, filepath.Join(dir, "c.jpg"), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	img := decode(t, filepath.Join(dir, "c.jpg"))
	if b := img.Bounds(); b.Dx() != 32 || b.Dy() != 32 {
		t.Errorf("crop size %v", b)
	}
	r, g, b, _ := img.At(16, 16).RGBA()
	if d := int(r) - int(b); d > 3000 || d < -3000 || int(r)-int(g) > 3000 {
		t.Errorf("not grey: %d %d %d", r, g, b)
	}
	// Straighten keeps the shape and leaves no black corners.
	if err := Save(src, "image/jpeg", Params{Straighten: 10}, filepath.Join(dir, "st.jpg"), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	img = decode(t, filepath.Join(dir, "st.jpg"))
	bd := img.Bounds()
	if bd.Dx() >= 32 || bd.Dy() >= 64 || bd.Dx() < 20 {
		t.Errorf("straighten size %v", bd)
	}
	if r, g, b, _ := img.At(1, 1).RGBA(); r < 0x4000 && g < 0x4000 && b < 0x4000 {
		t.Errorf("black corner %d %d %d", r, g, b)
	}
	// Brighter really is brighter.
	pv0, err := Preview(src, "image/jpeg", Params{}, 64)
	if err != nil {
		t.Fatal(err)
	}
	pv1, err := Preview(src, "image/jpeg", Params{Exposure: 1}, 64)
	if err != nil {
		t.Fatal(err)
	}
	i0, _ := jpeg.Decode(bytes.NewReader(pv0))
	i1, _ := jpeg.Decode(bytes.NewReader(pv1))
	g0, _, _, _ := i0.At(16, 50).RGBA()
	g1, _, _, _ := i1.At(16, 50).RGBA()
	_, gg0, _, _ := i0.At(16, 50).RGBA()
	_, gg1, _, _ := i1.At(16, 50).RGBA()
	if g1 < g0 || gg1 <= gg0 {
		t.Errorf("exposure +1 not brighter: %d->%d %d->%d", g0, g1, gg0, gg1)
	}
}

func TestPNGStaysPNG(t *testing.T) {
	dir := t.TempDir()
	img := image.NewNRGBA(image.Rect(0, 0, 10, 20))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	src := filepath.Join(dir, "a.png")
	os.WriteFile(src, buf.Bytes(), 0o644)
	ext, mime := Output("image/png", "a.png")
	if ext != ".png" || mime != "image/png" {
		t.Fatal(ext, mime)
	}
	if err := Save(src, "image/png", Params{Rotate: 90, Warmth: 0.5}, filepath.Join(dir, "b.png"), mime); err != nil {
		t.Fatal(err)
	}
	out := decode(t, filepath.Join(dir, "b.png"))
	if b := out.Bounds(); b.Dx() != 20 || b.Dy() != 10 {
		t.Errorf("size %v", b)
	}
	if ext, mime := Output("image/x-canon-cr2", "x.CR2"); ext != ".jpg" || mime != "image/jpeg" {
		t.Errorf("RAW output %s %s", ext, mime)
	}
	bad := Params{Rotate: 45}
	if bad.Validate() == nil {
		t.Error("45° rotate accepted")
	}
}
