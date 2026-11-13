// Package finder finds look-alike photos with a perceptual hash and offers
// them for clean-up.
package finder

import (
	"image"
	"math"
	"math/bits"
	"sort"
)

const side = 32 // the image is reduced to side×side grey values

var cosTab = func() [9][side]float64 {
	var t [9][side]float64
	for u := range 9 {
		for x := range side {
			t[u][x] = math.Cos(float64(2*x+1) * float64(u) * math.Pi / (2 * side))
		}
	}
	return t
}()

// PHash is a 64-bit DCT perceptual hash: the image is reduced to 32×32 grey
// values, and each of the 8×8 lowest frequencies (without the flat DC row
// and column) gives one bit: above or below their median.
func PHash(img image.Image) uint64 {
	g := grey(img)
	// tmp[u][y] = Σx g[y][x]·cos_u(x), then C[u][v] = Σy tmp[u][y]·cos_v(y).
	var tmp [9][side]float64
	for u := 1; u <= 8; u++ {
		for y := range side {
			s := 0.0
			for x := range side {
				s += g[y][x] * cosTab[u][x]
			}
			tmp[u][y] = s
		}
	}
	var c [64]float64
	for u := 1; u <= 8; u++ {
		for v := 1; v <= 8; v++ {
			s := 0.0
			for y := range side {
				s += tmp[u][y] * cosTab[v][y]
			}
			c[(v-1)*8+(u-1)] = s
		}
	}
	sorted := c
	sort.Float64s(sorted[:])
	median := (sorted[31] + sorted[32]) / 2
	var h uint64
	for i, v := range c {
		if v > median {
			h |= 1 << uint(i)
		}
	}
	return h
}

// Distance is the number of differing bits (0 = same look, 64 = opposite).
func Distance(a, b uint64) int { return bits.OnesCount64(a ^ b) }

// grey reduces img to side×side luma values by averaging boxes of pixels.
func grey(img image.Image) *[side][side]float64 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	var sum, n [side][side]float64
	if w == 0 || h == 0 {
		return &sum
	}
	luma := lumaFunc(img)
	for y := range h {
		ty := y * side / h
		for x := range w {
			tx := x * side / w
			sum[ty][tx] += luma(b.Min.X+x, b.Min.Y+y)
			n[ty][tx]++
		}
	}
	// Images smaller than side in a dimension leave gaps: fill from the
	// nearest filled cell above/left.
	for y := range side {
		for x := range side {
			switch {
			case n[y][x] > 0:
				sum[y][x] /= n[y][x]
			case x > 0:
				sum[y][x] = sum[y][x-1]
			case y > 0:
				sum[y][x] = sum[y-1][x]
			}
		}
	}
	return &sum
}

// lumaFunc returns a fast grey-value reader for common image types.
func lumaFunc(img image.Image) func(x, y int) float64 {
	switch m := img.(type) {
	case *image.YCbCr:
		return func(x, y int) float64 { return float64(m.Y[m.YOffset(x, y)]) }
	case *image.NYCbCrA:
		return func(x, y int) float64 { return float64(m.Y[m.YOffset(x, y)]) }
	case *image.Gray:
		return func(x, y int) float64 { return float64(m.Pix[m.PixOffset(x, y)]) }
	case *image.NRGBA:
		return func(x, y int) float64 {
			p := m.Pix[m.PixOffset(x, y):]
			return 0.299*float64(p[0]) + 0.587*float64(p[1]) + 0.114*float64(p[2])
		}
	case *image.RGBA:
		return func(x, y int) float64 {
			p := m.Pix[m.PixOffset(x, y):]
			return 0.299*float64(p[0]) + 0.587*float64(p[1]) + 0.114*float64(p[2])
		}
	}
	return func(x, y int) float64 {
		r, g, b, _ := img.At(x, y).RGBA()
		return (0.299*float64(r) + 0.587*float64(g) + 0.114*float64(b)) / 257
	}
}
