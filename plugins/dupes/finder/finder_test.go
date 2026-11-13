package finder

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"math/rand/v2"
	"testing"

	"memories/pkg/pluginapi"
)

// scene draws a deterministic "photo": smooth gradients plus a few blobs.
func scene(w, h int, seed uint64) *image.RGBA {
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

func reencode(t *testing.T, img image.Image, q int) image.Image {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
		t.Fatal(err)
	}
	out, err := jpeg.Decode(&buf)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func brighten(img *image.RGBA, by int) *image.RGBA {
	out := image.NewRGBA(img.Bounds())
	for i, p := range img.Pix {
		if i%4 == 3 {
			out.Pix[i] = p
			continue
		}
		out.Pix[i] = uint8(min(int(p)+by, 255))
	}
	return out
}

func TestPHash(t *testing.T) {
	orig := scene(256, 192, 1)
	h := PHash(orig)
	similar := map[string]image.Image{
		"smaller":    scene(128, 96, 1),
		"recompress": reencode(t, orig, 40),
		"brighter":   brighten(orig, 25),
	}
	for name, img := range similar {
		if d := Distance(h, PHash(img)); d > DefaultDistance {
			t.Errorf("%s: distance %d, want ≤ %d", name, d, DefaultDistance)
		}
	}
	for seed := uint64(2); seed < 12; seed++ {
		if d := Distance(h, PHash(scene(256, 192, seed))); d <= DefaultDistance {
			t.Errorf("different scene %d: distance %d", seed, d)
		}
	}
	if PHash(image.NewGray(image.Rect(0, 0, 8, 8))) != PHash(image.NewGray(image.Rect(0, 0, 8, 8))) {
		t.Error("not deterministic")
	}
}

func photo(id int64, hash uint64, w, h int, path string, size int64) Photo {
	return Photo{MediaInfo: pluginapi.MediaInfo{ID: id, Path: path, Width: w, Height: h, Size: size, Mime: "image/jpeg", Mtime: 100 + id}, Hash: hash}
}

func TestBuildGroups(t *testing.T) {
	lat, lon := 48.85, 2.35
	big := photo(1, 0, 4000, 3000, "a/IMG_1.jpg", 5e6)
	small := photo(2, 0b1, 2000, 1500, "b/IMG_1.jpg", 1e6)
	edit := photo(3, 0b11, 4000, 3000, "a/IMG_1-edit.jpg", 6e6) // same size, but an edited copy
	raw := photo(4, 0b111, 4000, 3000, "a/IMG_1.CR2", 2e6)
	raw.Mime = "image/x-canon-cr2"
	// A chain: 5 is 5 bits from the RAW, 6 is 5 bits from 5 but 10 from the RAW.
	chain1 := photo(5, 0b111|0b11111<<20, 1000, 1000, "c/x.jpg", 1)
	chain2 := photo(6, 0b111|0b11111<<20|0b11111<<40, 900, 900, "c/y.jpg", 1)
	other := photo(7, ^uint64(0), 4000, 3000, "d/z.jpg", 1)
	for _, p := range []*Photo{&big, &small} {
		p.Lat, p.Lon, p.TakenUTC = &lat, &lon, 1000
	}
	small.TakenUTC = 1001

	groups := BuildGroups([]Photo{big, small, edit, raw, chain1, chain2, other}, 8, nil)
	if len(groups) != 1 {
		t.Fatalf("groups %+v", groups)
	}
	g := groups[0]
	// RAW wins the tie on resolution with the JPEG original; edit copy loses.
	if g.Keep != 4 {
		t.Errorf("keeper %d, want the RAW", g.Keep)
	}
	ids := map[int64]bool{}
	for _, m := range g.Members {
		ids[m.ID] = true
	}
	if !ids[1] || !ids[2] || !ids[3] || !ids[5] || ids[6] || ids[7] {
		t.Errorf("members %v (6 is only close to 5, a chain)", ids)
	}

	// Dismissing RAW–small keeps small out of the RAW's group.
	groups = BuildGroups([]Photo{big, small, raw}, 8, map[pair]bool{mkPair(4, 2): true})
	if len(groups) != 1 || len(groups[0].Members) != 2 || groups[0].Members[1].ID != 1 {
		t.Fatalf("after dismiss %+v", groups)
	}
	// Without the RAW, big keeps small: same moment, same place.
	groups = BuildGroups([]Photo{big, small}, 8, nil)
	if g := groups[0]; g.Keep != 1 || len(g.Badges) != 2 || g.Badges[0] != "same moment" || g.Badges[1] != "same place" {
		t.Errorf("badges %+v", g)
	}
	if s := groups[0].Suggested(); s.Keep != 1 || len(s.Remove) != 1 || s.Remove[0] != 2 {
		t.Errorf("suggested %+v", s)
	}
	groups[0].Members[1].ReadOnly = "folder: read-only"
	if s := groups[0].Suggested(); len(s.Remove) != 0 {
		t.Errorf("read-only member suggested for removal %+v", s)
	}
	if !isEditedCopy("x/IMG-edit (2).jpg") || isEditedCopy("x/credit.jpg") {
		t.Error("isEditedCopy")
	}
}

func BenchmarkNeighbours50k(b *testing.B) {
	r := rand.New(rand.NewPCG(1, 2))
	ps := make([]Photo, 50000)
	for i := range ps {
		ps[i] = Photo{MediaInfo: pluginapi.MediaInfo{ID: int64(i)}, Hash: r.Uint64()}
	}
	for b.Loop() {
		neighbours(ps, MaxDistance)
	}
}
