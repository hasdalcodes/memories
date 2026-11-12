package geo

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// GeoNamesURL is the official GeoNames dump of places with population >= 1000 (CC BY 4.0).
const GeoNamesURL = "https://download.geonames.org/export/dump/cities1000.zip"

const maxGeoNamesBytes = 200 << 20 // sanity cap (the file is ~10 MB)

// EnsureGeoNames downloads url to path if path doesn't exist yet. The file is
// written to a temp name, verified as a readable zip, then renamed into place,
// so an interrupted download never leaves a corrupt file behind.
func EnsureGeoNames(ctx context.Context, client *http.Client, url, path string) (downloaded bool, err error) {
	if _, err := os.Stat(path); err == nil {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Minute}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", "memories-photo-library")
	resp, err := client.Do(req)
	if err != nil {
		return false, fmt.Errorf("geonames download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("geonames download: HTTP %s", resp.Status)
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".geonames-*.zip")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name()) // no-op after successful rename
	n, err := io.Copy(tmp, io.LimitReader(resp.Body, maxGeoNamesBytes+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return false, fmt.Errorf("geonames download: %w", err)
	}
	if n > maxGeoNamesBytes {
		return false, fmt.Errorf("geonames download: file larger than %d bytes", maxGeoNamesBytes)
	}
	zr, err := zip.OpenReader(tmp.Name())
	if err != nil {
		return false, fmt.Errorf("geonames download: not a valid zip: %w", err)
	}
	zr.Close()
	if err := os.Rename(tmp.Name(), path); err != nil {
		return false, err
	}
	return true, nil
}
