// Package edit renders photo edits (rotate, flip, straighten, crop, light
// and colour, presets) with libvips. Edits never change the original: the
// result is saved as a new file. JPEG rotations and flips are done
// losslessly with jpegtran when it is installed.
package edit

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/davidbyttow/govips/v2/vips"

	"memories/internal/metadata"
	"memories/internal/metawrite"
)

// Rect is a crop in fractions (0..1) of the rotated, straightened image.
type Rect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// Params describe an edit. The zero value changes nothing.
type Params struct {
	Rotate     int     `json:"rotate"` // clockwise: 0, 90, 180, 270
	FlipH      bool    `json:"flip_h"`
	FlipV      bool    `json:"flip_v"`
	Straighten float64 `json:"straighten"` // degrees, -45..45
	Crop       *Rect   `json:"crop,omitempty"`
	Exposure   float64 `json:"exposure"`   // EV, -2..2
	Contrast   float64 `json:"contrast"`   // -1..1
	Saturation float64 `json:"saturation"` // -1..1
	Warmth     float64 `json:"warmth"`     // -1..1
	Preset     string  `json:"preset"`     // "", bw, sepia, vivid, faded
}

var Presets = []string{"bw", "sepia", "vivid", "faded"}

var ErrBadParams = errors.New("invalid edit")

// Validate checks ranges and normalizes the rotation.
func (p *Params) Validate() error {
	p.Rotate = ((p.Rotate % 360) + 360) % 360
	bad := func(what string) error { return fmt.Errorf("%w: %s", ErrBadParams, what) }
	switch {
	case p.Rotate%90 != 0:
		return bad("rotate in steps of 90°")
	case math.IsNaN(p.Straighten) || math.Abs(p.Straighten) > 45:
		return bad("straighten between -45° and 45°")
	case !in(p.Exposure, 2) || !in(p.Contrast, 1) || !in(p.Saturation, 1) || !in(p.Warmth, 1):
		return bad("slider out of range")
	}
	if p.Preset != "" && !contains(Presets, p.Preset) {
		return bad("unknown preset " + p.Preset)
	}
	if c := p.Crop; c != nil {
		if !(c.X >= 0 && c.Y >= 0 && c.W > 0 && c.H > 0 && c.X+c.W <= 1.0001 && c.Y+c.H <= 1.0001) {
			return bad("crop outside the image")
		}
		if c.X == 0 && c.Y == 0 && c.W >= 0.9999 && c.H >= 0.9999 {
			p.Crop = nil
		}
	}
	return nil
}

func in(v, lim float64) bool { return !math.IsNaN(v) && v >= -lim && v <= lim }

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Identity reports whether p changes nothing.
func (p Params) Identity() bool {
	return p.Rotate == 0 && !p.FlipH && !p.FlipV && p.Straighten == 0 && p.Crop == nil && p.pixelsUnchanged()
}

func (p Params) pixelsUnchanged() bool {
	return p.Exposure == 0 && p.Contrast == 0 && p.Saturation == 0 && p.Warmth == 0 && p.Preset == ""
}

// onlyTurns: just rotation and flips (lossless for JPEG).
func (p Params) onlyTurns() bool {
	return p.Straighten == 0 && p.Crop == nil && p.pixelsUnchanged()
}

// Output picks the edited copy's extension and MIME type: the original's
// format, except RAW (and other formats libvips can't write) become JPEG.
func Output(mime, name string) (ext, outMime string) {
	ext = filepath.Ext(name)
	switch mime {
	case "image/jpeg", "image/png", "image/heic", "image/heif", "image/avif", "image/tiff":
		return ext, mime
	}
	return ".jpg", "image/jpeg"
}

// Editable reports whether a photo of this type can be edited.
func Editable(kind, mime string) bool {
	return kind == string(metadata.Photo) && mime != ""
}

// load opens the photo, upright. For a preview (edge > 0) it is shrunk on
// load; RAW previews use the embedded JPEG.
func load(path, mime string, edge int) (*vips.ImageRef, error) {
	if edge > 0 {
		if metadata.IsRaw(mime) {
			if pv, err := metadata.EmbeddedPreview(path, edge); err == nil {
				img, err := vips.NewImageFromBuffer(pv.JPEG)
				if err == nil {
					if err := img.SetOrientation(pv.Orientation); err == nil {
						if err := img.AutoRotate(); err == nil {
							return img, shrink(img, edge)
						}
					}
					img.Close()
				}
			}
		}
		return vips.NewThumbnailWithSizeFromFile(path, edge, edge, vips.InterestingNone, vips.SizeDown)
	}
	img, err := vips.LoadImageFromFile(path, vips.NewImportParams())
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w", filepath.Base(path), err)
	}
	if err := img.AutoRotate(); err != nil {
		img.Close()
		return nil, err
	}
	return img, nil
}

func shrink(img *vips.ImageRef, edge int) error {
	if img.Width() <= edge && img.Height() <= edge {
		return nil
	}
	return img.Thumbnail(edge, edge, vips.InterestingNone)
}

// apply runs the edit on an upright image.
func apply(img *vips.ImageRef, p Params) error {
	steps := []func() error{
		func() error {
			switch p.Rotate {
			case 90:
				return img.Rotate(vips.Angle90)
			case 180:
				return img.Rotate(vips.Angle180)
			case 270:
				return img.Rotate(vips.Angle270)
			}
			return nil
		},
		func() error {
			if p.FlipH {
				return img.Flip(vips.DirectionHorizontal)
			}
			return nil
		},
		func() error {
			if p.FlipV {
				return img.Flip(vips.DirectionVertical)
			}
			return nil
		},
		func() error { return straighten(img, p.Straighten) },
		func() error { return crop(img, p.Crop) },
		func() error { return colour(img, p) },
	}
	for _, s := range steps {
		if err := s(); err != nil {
			return err
		}
	}
	return nil
}

// straighten rotates by a small angle and crops to the largest rectangle
// of the same shape that has no empty corners.
func straighten(img *vips.ImageRef, deg float64) error {
	if deg == 0 {
		return nil
	}
	w, h := float64(img.Width()), float64(img.Height())
	if err := img.Similarity(1, deg, &vips.ColorRGBA{R: 0, G: 0, B: 0, A: 255}, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("straighten: %w", err)
	}
	a := math.Abs(deg) * math.Pi / 180
	sin, cos := math.Sin(a), math.Cos(a)
	s := math.Min(w/(w*cos+h*sin), h/(w*sin+h*cos))
	cw, ch := int(math.Floor(w*s)), int(math.Floor(h*s))
	left := (img.Width() - cw) / 2
	top := (img.Height() - ch) / 2
	return img.ExtractArea(left, top, max(1, cw), max(1, ch))
}

func crop(img *vips.ImageRef, c *Rect) error {
	if c == nil {
		return nil
	}
	w, h := float64(img.Width()), float64(img.Height())
	left, top := int(math.Round(c.X*w)), int(math.Round(c.Y*h))
	cw, ch := int(math.Round(c.W*w)), int(math.Round(c.H*h))
	cw, ch = max(1, min(cw, img.Width()-left)), max(1, min(ch, img.Height()-top))
	return img.ExtractArea(left, top, cw, ch)
}

// colour applies sliders, then the preset.
func colour(img *vips.ImageRef, p Params) error {
	if p.pixelsUnchanged() {
		return nil
	}
	if img.Interpretation() != vips.InterpretationSRGB {
		if err := img.ToColorSpace(vips.InterpretationSRGB); err != nil {
			return err
		}
	}
	gain := math.Pow(2, p.Exposure)
	ca := 1 + p.Contrast*0.5 // contrast around mid grey
	cb := 128 * (1 - ca)
	warm := p.Warmth * 0.12
	a := []float64{gain * ca * (1 + warm), gain * ca, gain * ca * (1 - warm)}
	b := []float64{cb, cb, cb}
	if err := linear(img, a, b); err != nil {
		return err
	}
	if p.Saturation != 0 {
		if err := img.Modulate(1, 1+p.Saturation, 0); err != nil {
			return err
		}
	}
	switch p.Preset {
	case "bw":
		if err := img.Modulate(1, 0, 0); err != nil {
			return err
		}
	case "sepia":
		if err := img.Modulate(1, 0, 0); err != nil {
			return err
		}
		if err := img.Recomb([][]float64{{0.393, 0.769, 0.189}, {0.349, 0.686, 0.168}, {0.272, 0.534, 0.131}}); err != nil {
			return err
		}
	case "vivid":
		if err := img.Modulate(1, 1.35, 0); err != nil {
			return err
		}
		if err := linear(img, []float64{1.12, 1.12, 1.12}, []float64{-15, -15, -15}); err != nil {
			return err
		}
	case "faded":
		if err := linear(img, []float64{0.82, 0.82, 0.82}, []float64{30, 30, 30}); err != nil {
			return err
		}
		if err := img.Modulate(1, 0.7, 0); err != nil {
			return err
		}
	}
	return img.Cast(vips.BandFormatUchar)
}

// linear scales and offsets the colour bands, leaving alpha alone.
func linear(img *vips.ImageRef, a, b []float64) error {
	if img.Bands() == 4 {
		a, b = append(a, 1), append(b, 0)
	} else if img.Bands() == 1 || img.Bands() == 2 {
		a, b = a[:1], b[:1]
		if img.Bands() == 2 {
			a, b = append(a, 1), append(b, 0)
		}
	}
	if err := img.Linear(a, b); err != nil {
		return err
	}
	return img.Cast(vips.BandFormatUchar)
}

// Preview renders the edit at most edge pixels wide as a JPEG.
func Preview(path, mime string, p Params, edge int) ([]byte, error) {
	img, err := load(path, mime, edge)
	if err != nil {
		return nil, err
	}
	defer img.Close()
	if err := apply(img, p); err != nil {
		return nil, err
	}
	if img.HasAlpha() {
		if err := img.Flatten(&vips.Color{R: 255, G: 255, B: 255}); err != nil {
			return nil, err
		}
	}
	ep := vips.NewJpegExportParams()
	ep.Quality, ep.StripMetadata = 82, true
	buf, _, err := img.ExportJpeg(ep)
	return buf, err
}

// Jpegtran is the jpegtran binary ("" disables the lossless path).
var Jpegtran = "jpegtran"

// Save renders the edit of path at full size into dst (a new file) in
// outMime's format. Camera metadata (EXIF, XMP, colour profile) is kept;
// the orientation is reset since the pixels are now upright.
func Save(path, mime string, p Params, dst, outMime string) error {
	if mime == "image/jpeg" && outMime == "image/jpeg" && p.onlyTurns() {
		if err := losslessTurn(path, p, dst); err == nil {
			return nil
		}
		os.Remove(dst) // fall back to re-encoding
	}
	img, err := load(path, mime, 0)
	if err != nil {
		return err
	}
	defer img.Close()
	if err := apply(img, p); err != nil {
		return err
	}
	keep := vips.ForeignKeepExif | vips.ForeignKeepXmp | vips.ForeignKeepIcc
	var buf []byte
	switch outMime {
	case "image/png":
		ep := vips.NewPngExportParams()
		ep.Keep = keep
		buf, _, err = img.ExportPng(ep)
	case "image/heic", "image/heif":
		ep := vips.NewHeifExportParams()
		ep.Quality, ep.Keep = 90, keep
		buf, _, err = img.ExportHeif(ep)
	case "image/avif":
		ep := vips.NewAvifExportParams()
		ep.Quality, ep.Keep = 80, keep
		buf, _, err = img.ExportAvif(ep)
	case "image/tiff":
		ep := vips.NewTiffExportParams()
		ep.Keep = keep
		buf, _, err = img.ExportTiff(ep)
	default:
		if img.HasAlpha() {
			if err := img.Flatten(&vips.Color{R: 255, G: 255, B: 255}); err != nil {
				return err
			}
		}
		ep := vips.NewJpegExportParams()
		ep.Quality, ep.Keep = 92, keep
		buf, _, err = img.ExportJpeg(ep)
	}
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	return os.WriteFile(dst, buf, 0o644)
}

// The 8 ways to turn an image (EXIF orientations), as 2×2 matrices acting
// on (x, y) with y pointing down.
type turn [4]int

var (
	identity   = turn{1, 0, 0, 1}
	rot90      = turn{0, -1, 1, 0}
	rot180     = turn{-1, 0, 0, -1}
	rot270     = turn{0, 1, -1, 0}
	flipH      = turn{-1, 0, 0, 1}
	flipV      = turn{1, 0, 0, -1}
	transpose  = turn{0, 1, 1, 0}
	transverse = turn{0, -1, -1, 0}
)

// orientationTurn: how EXIF orientation o turns stored pixels upright.
var orientationTurn = map[int]turn{1: identity, 2: flipH, 3: rot180, 4: flipV, 5: transpose, 6: rot90, 7: transverse, 8: rot270}

var jpegtranArgs = map[turn][]string{
	rot90: {"-rotate", "90"}, rot180: {"-rotate", "180"}, rot270: {"-rotate", "270"},
	flipH: {"-flip", "horizontal"}, flipV: {"-flip", "vertical"},
	transpose: {"-transpose"}, transverse: {"-transverse"},
}

// then returns "t, then u".
func (t turn) then(u turn) turn {
	return turn{
		u[0]*t[0] + u[1]*t[2], u[0]*t[1] + u[1]*t[3],
		u[2]*t[0] + u[3]*t[2], u[2]*t[1] + u[3]*t[3],
	}
}

func (p Params) turn() turn {
	t := identity
	for i := 0; i < p.Rotate/90; i++ {
		t = t.then(rot90)
	}
	if p.FlipH {
		t = t.then(flipH)
	}
	if p.FlipV {
		t = t.then(flipV)
	}
	return t
}

// losslessTurn applies the stored orientation plus the user's turn to the
// JPEG's DCT blocks, then marks the result upright.
func losslessTurn(path string, p Params, dst string) error {
	if Jpegtran == "" {
		return errors.New("jpegtran disabled")
	}
	bin, err := exec.LookPath(Jpegtran)
	if err != nil {
		return err
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	o := 1
	if img, err := vips.NewImageFromBuffer(src); err == nil {
		o = img.Orientation()
		img.Close()
	}
	t := orientationTurn[o]
	if t == (turn{}) {
		t = identity
	}
	t = t.then(p.turn())
	var out []byte
	if t == identity {
		out = src
	} else {
		args := append([]string{"-copy", "all", "-perfect"}, jpegtranArgs[t]...)
		cmd := exec.Command(bin, args...)
		cmd.Stdin = bytes.NewReader(src)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if out, err = cmd.Output(); err != nil {
			return fmt.Errorf("jpegtran: %v %s", err, strings.TrimSpace(stderr.String()))
		}
	}
	if out, err = metawrite.SetJPEGOrientation(out, 1); err != nil {
		return err
	}
	return os.WriteFile(dst, out, 0o644)
}
