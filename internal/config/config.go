// Package config loads the memories YAML configuration.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"
)

type Tiles struct {
	Dir string `yaml:"dir"` // downloaded .pmtiles archives live here
	// BaseMaxZoom is the top zoom of the world base map (z0..N); N=7 is ~190 MB.
	BaseMaxZoom int `yaml:"base_max_zoom"`
	// AutoDownloadBase fetches the world base map on first start.
	AutoDownloadBase bool `yaml:"auto_download_base"`
	// BuildsURL lists the Protomaps daily planet builds; the newest is used
	// for each download, at BuildBaseURL + key.
	BuildsURL    string `yaml:"builds_url"`
	BuildBaseURL string `yaml:"build_base_url"`
	// SourceURL, if set, is a fixed PMTiles archive used instead of the
	// newest daily build (e.g. a self-hosted planet).
	SourceURL string `yaml:"source_url"`
	// Defaults for suggested detail regions around photos.
	DetailRadius float64 `yaml:"detail_radius"`   // km around each photo
	DetailMaxZ   int     `yaml:"detail_max_zoom"` // max zoom of detail extracts
}

type Config struct {
	Listen        string        `yaml:"listen"`
	DataDir       string        `yaml:"data_dir"`  // SQLite DB lives here
	CacheDir      string        `yaml:"cache_dir"` // thumbnails / transcodes
	DefaultTZ     string        `yaml:"default_tz"`
	SessionTTL    time.Duration `yaml:"session_ttl"`
	AllowSignup   bool          `yaml:"allow_signup"`
	SecureCookies bool          `yaml:"secure_cookies"`
	// AllowedRoots, if set, restricts library folders to these directories (and below).
	AllowedRoots []string `yaml:"allowed_roots"`
	// GeoNamesFile is a GeoNames cities dump (cities1000.zip/.txt) for offline place names.
	GeoNamesFile string `yaml:"geonames_file"`
	// TripTimeGap / TripDistKm control automatic trip splitting.
	TripTimeGap time.Duration `yaml:"trip_time_gap"`
	TripDistKm  float64       `yaml:"trip_distance_km"`
	// LocationGuessWindow: photos without GPS get a suggested spot only from
	// located photos taken at most this long before or after them.
	LocationGuessWindow time.Duration `yaml:"location_guess_window"`
	// PluginsDir holds plugin .so files (built by scripts/build.sh); the
	// admin enables them in Settings.
	PluginsDir string `yaml:"plugins_dir"`
	Tiles      Tiles  `yaml:"tiles"`
}

// Default returns a config with sensible defaults rooted in dir.
func Default(dir string) Config {
	return Config{
		Listen:              "127.0.0.1:8080",
		DataDir:             filepath.Join(dir, "data"),
		CacheDir:            filepath.Join(dir, "cache"),
		DefaultTZ:           "UTC",
		SessionTTL:          30 * 24 * time.Hour,
		AllowSignup:         true,
		GeoNamesFile:        filepath.Join(dir, "data", "cities1000.zip"),
		TripTimeGap:         12 * time.Hour,
		TripDistKm:          200,
		LocationGuessWindow: time.Hour,
		PluginsDir:          filepath.Join(dir, "plugins"),
		Tiles: Tiles{
			Dir:              filepath.Join(dir, "tiles"),
			BaseMaxZoom:      7,
			AutoDownloadBase: true,
			BuildsURL:        "https://build-metadata.protomaps.dev/builds.json",
			BuildBaseURL:     "https://build.protomaps.com/",
			DetailRadius:     5,
			DetailMaxZ:       14,
		},
	}
}

// Load reads path (if non-empty) over the defaults and validates the result.
func Load(path string) (Config, error) {
	base := "."
	if path != "" {
		base = filepath.Dir(path)
	}
	c := Default(base)
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return c, fmt.Errorf("read config: %w", err)
		}
		if err := yaml.Unmarshal(b, &c); err != nil {
			return c, fmt.Errorf("parse config: %w", err)
		}
		// plugins_dir is relative to the config file.
		if c.PluginsDir != "" && !filepath.IsAbs(c.PluginsDir) {
			c.PluginsDir = filepath.Join(base, c.PluginsDir)
		}
	}
	return c, c.Validate()
}

func (c Config) Validate() error {
	if c.Listen == "" {
		return fmt.Errorf("config: listen is required")
	}
	if c.DataDir == "" || c.CacheDir == "" {
		return fmt.Errorf("config: data_dir and cache_dir are required")
	}
	if _, err := time.LoadLocation(c.DefaultTZ); err != nil {
		return fmt.Errorf("config: default_tz %q: %w", c.DefaultTZ, err)
	}
	if c.LocationGuessWindow <= 0 || c.LocationGuessWindow > 7*24*time.Hour {
		return fmt.Errorf("config: location_guess_window must be between 1s and 168h")
	}
	if c.TripTimeGap <= 0 || c.TripDistKm < 0 {
		return fmt.Errorf("config: trip_time_gap must be positive and trip_distance_km >= 0")
	}
	for _, r := range c.AllowedRoots {
		if !filepath.IsAbs(r) {
			return fmt.Errorf("config: allowed_roots entry %q must be absolute", r)
		}
	}
	if c.SessionTTL <= 0 {
		return fmt.Errorf("config: session_ttl must be positive")
	}
	t := c.Tiles
	if t.Dir == "" {
		return fmt.Errorf("config: tiles.dir is required")
	}
	if t.BaseMaxZoom < 0 || t.BaseMaxZoom > 10 {
		return fmt.Errorf("config: tiles.base_max_zoom must be in 0..10")
	}
	if t.DetailRadius < 0.5 || t.DetailRadius > 100 {
		return fmt.Errorf("config: tiles.detail_radius must be between 0.5 and 100 km")
	}
	if t.DetailMaxZ <= t.BaseMaxZoom || t.DetailMaxZ > 15 {
		return fmt.Errorf("config: tiles.detail_max_zoom must be above base_max_zoom and at most 15")
	}
	if t.SourceURL == "" && (t.BuildsURL == "" || t.BuildBaseURL == "") {
		return fmt.Errorf("config: tiles needs source_url or builds_url + build_base_url")
	}
	return nil
}
