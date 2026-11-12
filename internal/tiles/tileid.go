package tiles

import "math"

// PMTiles numbers tiles along a Hilbert curve per zoom level, with levels
// stacked: id = (4^z - 1)/3 + hilbert(z, x, y).

// LevelStart is the first tile id of zoom z.
func LevelStart(z uint8) uint64 { return ((uint64(1) << (2 * uint64(z))) - 1) / 3 }

func rotate(s uint32, x, y uint32, rx, ry uint32) (uint32, uint32) {
	if ry == 0 {
		if rx == 1 {
			x = s - 1 - x
			y = s - 1 - y
		}
		return y, x
	}
	return x, y
}

// ZxyToID converts tile coordinates to a PMTiles tile id.
func ZxyToID(z uint8, x, y uint32) uint64 {
	id := LevelStart(z)
	n := uint32(1) << z
	for s := n / 2; s > 0; s /= 2 {
		var rx, ry uint32
		if x&s > 0 {
			rx = 1
		}
		if y&s > 0 {
			ry = 1
		}
		id += uint64(s) * uint64(s) * uint64((3*rx)^ry)
		x, y = rotate(n, x, y, rx, ry)
	}
	return id
}

// IDToZxy is the inverse of ZxyToID.
func IDToZxy(id uint64) (uint8, uint32, uint32) {
	z := uint8(0)
	for z < 31 && LevelStart(z+1) <= id {
		z++
	}
	t := id - LevelStart(z)
	n := uint32(1) << z
	var x, y uint32
	for s := uint32(1); s < n; s *= 2 {
		rx := uint32(1 & (t / 2))
		ry := uint32(1 & (t ^ uint64(rx)))
		x, y = rotate(s, x, y, rx, ry)
		x += s * rx
		y += s * ry
		t /= 4
	}
	return z, x, y
}

// TileRange is an inclusive x/y range of tiles at one zoom.
type TileRange struct{ MinX, MinY, MaxX, MaxY uint32 }

// BBox is a WGS84 bounding box in degrees.
type BBox struct{ MinLon, MinLat, MaxLon, MaxLat float64 }

// lonLatToTile returns the tile containing lon/lat at zoom z (web mercator).
func lonLatToTile(z uint8, lon, lat float64) (uint32, uint32) {
	n := math.Exp2(float64(z))
	lat = math.Max(-85.0511, math.Min(85.0511, lat))
	x := (lon + 180) / 360 * n
	r := lat * math.Pi / 180
	y := (1 - math.Log(math.Tan(r)+1/math.Cos(r))/math.Pi) / 2 * n
	clamp := func(v float64) uint32 { return uint32(math.Max(0, math.Min(n-1, math.Floor(v)))) }
	return clamp(x), clamp(y)
}

// Tiles returns the tile range covering b at zoom z.
func (b BBox) Tiles(z uint8) TileRange {
	x0, y0 := lonLatToTile(z, b.MinLon, b.MaxLat) // north-west
	x1, y1 := lonLatToTile(z, b.MaxLon, b.MinLat) // south-east
	return TileRange{x0, y0, x1, y1}
}

func (r TileRange) Contains(x, y uint32) bool {
	return x >= r.MinX && x <= r.MaxX && y >= r.MinY && y <= r.MaxY
}

// TileBBox returns the lon/lat bounds of a tile.
func TileBBox(z uint8, x, y uint32) BBox {
	n := math.Exp2(float64(z))
	lon := func(x float64) float64 { return x/n*360 - 180 }
	lat := func(y float64) float64 { return math.Atan(math.Sinh(math.Pi*(1-2*y/n))) * 180 / math.Pi }
	return BBox{lon(float64(x)), lat(float64(y + 1)), lon(float64(x + 1)), lat(float64(y))}
}

// Around returns a bbox of radiusKm around lat/lon (clamped to valid ranges).
func Around(lat, lon, radiusKm float64) BBox {
	dLat := radiusKm / 111.32
	c := math.Cos(lat * math.Pi / 180)
	dLon := 180.0
	if c > 1e-6 {
		dLon = math.Min(180, radiusKm/(111.32*c))
	}
	return BBox{
		MinLon: math.Max(-180, lon-dLon), MaxLon: math.Min(180, lon+dLon),
		MinLat: math.Max(-85.0511, lat-dLat), MaxLat: math.Min(85.0511, lat+dLat),
	}
}

// Union returns the smallest bbox containing both.
func (b BBox) Union(o BBox) BBox {
	return BBox{math.Min(b.MinLon, o.MinLon), math.Min(b.MinLat, o.MinLat), math.Max(b.MaxLon, o.MaxLon), math.Max(b.MaxLat, o.MaxLat)}
}

// Intersects reports whether the boxes overlap.
func (b BBox) Intersects(o BBox) bool {
	return b.MinLon <= o.MaxLon && o.MinLon <= b.MaxLon && b.MinLat <= o.MaxLat && o.MinLat <= b.MaxLat
}

// Covers reports whether b fully contains o.
func (b BBox) Covers(o BBox) bool {
	return b.MinLon <= o.MinLon && b.MaxLon >= o.MaxLon && b.MinLat <= o.MinLat && b.MaxLat >= o.MaxLat
}
