package testmedia

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"
)

// SampleLibrary writes a deterministic demo library under dir: a few trips
// along realistic paths, everyday photos at home, files without GPS, a file
// dated only by its name and one dated only by mtime. It returns the number
// of files written. Used by the E2E tests and for manual UI checks.
func SampleLibrary(dir string) (int, error) {
	type trip struct {
		folder     string
		start      time.Time
		offset     string
		from, to   [2]float64
		n          int
		every      time.Duration
		make, cam  string
		noGPSEvery int
	}
	sydney := time.FixedZone("AEST", 10*3600)
	paris := time.FixedZone("CEST", 2*3600)
	berlin := time.FixedZone("CET", 1*3600)
	trips := []trip{
		{"2023/Australia/Sydney", time.Date(2023, 5, 12, 8, 0, 0, 0, sydney), "+10:00", [2]float64{-33.8688, 151.2093}, [2]float64{-33.8915, 151.2767}, 30, 97 * time.Minute, "Apple", "iPhone 13", 0},
		{"2023/Australia/Melbourne", time.Date(2023, 5, 17, 9, 30, 0, 0, sydney), "+10:00", [2]float64{-37.8136, 144.9631}, [2]float64{-37.8183, 144.9671}, 18, 37 * time.Minute, "Apple", "iPhone 13", 7},
		{"2023/France/Paris", time.Date(2023, 9, 2, 10, 0, 0, 0, paris), "+02:00", [2]float64{48.8584, 2.2945}, [2]float64{48.8606, 2.3376}, 25, 53 * time.Minute, "FUJIFILM", "X-T4", 0},
		{"2023/France/Lyon", time.Date(2023, 9, 6, 11, 0, 0, 0, paris), "+02:00", [2]float64{45.7640, 4.8357}, [2]float64{45.7600, 4.8270}, 12, 67 * time.Minute, "FUJIFILM", "X-T4", 0},
		{"2024/Home", time.Date(2024, 1, 3, 15, 0, 0, 0, berlin), "+01:00", [2]float64{52.5200, 13.4050}, [2]float64{52.5070, 13.3900}, 40, 211 * time.Hour, "Google", "Pixel 8", 5},
	}
	sizes := [][2]int{{400, 300}, {300, 400}, {480, 270}, {360, 360}, {400, 300}}
	count := 0
	for _, t := range trips {
		d := filepath.Join(dir, filepath.FromSlash(t.folder))
		if err := os.MkdirAll(d, 0o755); err != nil {
			return count, err
		}
		for i := 0; i < t.n; i++ {
			f := float64(i) / math.Max(1, float64(t.n-1))
			lat := t.from[0] + (t.to[0]-t.from[0])*f + 0.002*math.Sin(float64(i))
			lon := t.from[1] + (t.to[1]-t.from[1])*f + 0.002*math.Cos(float64(i))
			taken := t.start.Add(time.Duration(i) * t.every)
			sz := sizes[(i+count)%len(sizes)]
			e := EXIF{Make: t.make, Model: t.cam, Taken: taken, Offset: t.offset, GPS: true, Lat: lat, Lon: lon}
			if t.noGPSEvery > 0 && i%t.noGPSEvery == t.noGPSEvery-1 {
				e.GPS = false
			}
			name := fmt.Sprintf("IMG_%04d.jpg", count+1)
			if err := WriteJPEG(filepath.Join(d, name), sz[0], sz[1], e, taken); err != nil {
				return count, err
			}
			count++
		}
	}
	misc := filepath.Join(dir, "Unsorted")
	if err := os.MkdirAll(misc, 0o755); err != nil {
		return count, err
	}
	// Date only in the file name.
	if err := WriteJPEG(filepath.Join(misc, "PXL_20220704_181512345.jpg"), 400, 300, EXIF{}, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		return count, err
	}
	// Nothing but mtime.
	if err := WriteJPEG(filepath.Join(misc, "scan.jpg"), 300, 400, EXIF{}, time.Date(2021, 12, 24, 18, 0, 0, 0, time.UTC)); err != nil {
		return count, err
	}
	return count + 2, nil
}
