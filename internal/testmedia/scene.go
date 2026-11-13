package testmedia

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"math/rand/v2"
	"os"
	"time"
)

// Scene draws a deterministic "photo" for look-alike tests: gradients and
// soft blobs that depend on seed. The same seed at another size looks alike.
func Scene(w, h int, seed uint64) *image.RGBA {
	r := rand.New(rand.NewPCG(seed, seed*7+1))
	type blob struct{ x, y, rad, v float64 }
	var bs []blob
	for range 6 {
		bs = append(bs, blob{r.Float64(), r.Float64(), 0.05 + r.Float64()*0.25, r.Float64()*200 - 100})
	}
	gx, gy := r.Float64()*120, r.Float64()*120
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			fx, fy := float64(x)/float64(w), float64(y)/float64(h)
			v := 60 + gx*fx + gy*fy
			for _, b := range bs {
				if d := math.Hypot(fx-b.x, fy-b.y); d < b.rad {
					v += b.v * (1 - d/b.rad)
				}
			}
			c := uint8(min(max(v, 0), 255))
			img.Set(x, y, color.RGBA{c, uint8(min(int(c)+20, 255)), c / 2, 255})
		}
	}
	return img
}

// WriteScene writes Scene(w, h, seed) as a JPEG of the given quality with
// the given EXIF, and sets its mtime.
func WriteScene(path string, w, h int, seed uint64, quality int, e EXIF, mtime time.Time) error {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, Scene(w, h, seed), &jpeg.Options{Quality: quality}); err != nil {
		return err
	}
	b := buf.Bytes()
	out := append(append(append([]byte{}, b[:2]...), exifSegment(e)...), b[2:]...)
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return err
	}
	if !mtime.IsZero() {
		return os.Chtimes(path, mtime, mtime)
	}
	return nil
}
