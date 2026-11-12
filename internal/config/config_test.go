package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDefaultsAndOverrides(t *testing.T) {
	c, err := Load("")
	if err != nil {
		t.Fatalf("defaults invalid: %v", err)
	}
	if c.Listen != "127.0.0.1:8080" {
		t.Errorf("listen = %q", c.Listen)
	}

	dir := t.TempDir()
	p := filepath.Join(dir, "c.yaml")
	os.WriteFile(p, []byte("listen: 127.0.0.1:9999\ndefault_tz: Europe/Berlin\ntiles:\n  detail_radius: 2.5\n"), 0o644)
	c, err = Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:9999" || c.DefaultTZ != "Europe/Berlin" || c.Tiles.DetailRadius != 2.5 {
		t.Errorf("overrides not applied: %+v", c)
	}
	if c.Tiles.DetailMaxZ != 14 {
		t.Errorf("unset nested default lost: %d", c.Tiles.DetailMaxZ)
	}
	if c.DataDir != filepath.Join(dir, "data") {
		t.Errorf("data dir not relative to config: %s", c.DataDir)
	}
}

func TestValidate(t *testing.T) {
	bad := []func(*Config){
		func(c *Config) { c.Listen = "" },
		func(c *Config) { c.DefaultTZ = "Mars/Olympus" },
		func(c *Config) { c.SessionTTL = 0 },
		func(c *Config) { c.Tiles.DetailMaxZ = 20 },
		func(c *Config) { c.Tiles.DetailMaxZ = c.Tiles.BaseMaxZoom },
		func(c *Config) { c.Tiles.DetailRadius = 0.1 },
		func(c *Config) { c.Tiles.SourceURL, c.Tiles.BuildsURL = "", "" },
	}
	for i, mut := range bad {
		c := Default(".")
		mut(&c)
		if c.Validate() == nil {
			t.Errorf("case %d: expected error", i)
		}
	}
}
