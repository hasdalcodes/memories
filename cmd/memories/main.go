// Command memories runs the photo/video library server.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"memories/internal/api"
	"memories/internal/auth"
	"memories/internal/config"
	"memories/internal/db"
	"memories/internal/geo"
	"memories/internal/jobs"
	"memories/internal/library"
	"memories/internal/media"
	"memories/internal/plugins"
	"memories/internal/thumbs"
	"memories/internal/tiles"
	"memories/internal/trips"
	"memories/web"
)

func main() {
	cfgPath := flag.String("config", "", "path to YAML config (optional)")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(1)
	}
	checkTools(log)

	for _, d := range []string{cfg.DataDir, cfg.CacheDir, cfg.Tiles.Dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			log.Error("mkdir", "dir", d, "err", err)
			os.Exit(1)
		}
	}
	database, err := db.Open(filepath.Join(cfg.DataDir, "memories.db"))
	if err != nil {
		log.Error("db", "err", err)
		os.Exit(1)
	}
	defer database.Close()

	jm, err := jobs.NewManager(database, log)
	if err != nil {
		log.Error("jobs", "err", err)
		os.Exit(1)
	}
	defer jm.Close()

	defTZ, _ := time.LoadLocation(cfg.DefaultTZ) // validated by config.Load
	thumbs.Startup(log)
	defer thumbs.Shutdown()

	scanner := &library.Scanner{DB: database, Log: log, TZLookup: geo.TimezoneAt, DefaultTZ: defTZ}
	srv := &api.Server{
		Cfg: cfg, DB: database, Log: log, Jobs: jm, Web: web.FS(),
		Auth:       auth.New(database, cfg.SessionTTL),
		Roots:      &library.Roots{DB: database, Allowed: cfg.AllowedRoots},
		Scanner:    scanner,
		Thumbs:     &thumbs.Service{Dir: filepath.Join(cfg.CacheDir, "thumbs"), Log: log},
		Transcoder: &media.Transcoder{Dir: filepath.Join(cfg.CacheDir, "transcode")},
		Meta:       library.NewMetaWriter(database, log),
	}
	tileSvc := &tiles.Service{DB: database, Dir: cfg.Tiles.Dir, Log: log, Cfg: cfg.Tiles}
	srv.Tiles = tileSvc
	handler := srv.Handler()
	srv.Plugins = loadPlugins(cfg, database, srv, log)
	if srv.Plugins != nil {
		defer srv.Plugins.Close()
	}
	hs := &http.Server{Addr: cfg.Listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go srv.Meta.Run(ctx) // writes metadata changes into the files
	go loadPlaces(ctx, log, cfg.GeoNamesFile, scanner, database, trips.Params{TimeGap: cfg.TripTimeGap, DistKm: cfg.TripDistKm})
	if err := tileSvc.Start(ctx); err != nil {
		log.Error("offline maps disabled", "err", err)
		srv.Tiles = nil
	}
	if n, err := library.BackfillLocal(ctx, database); err != nil {
		log.Warn("local-time backfill failed", "err", err)
	} else if n > 0 {
		log.Info("filled local capture times", "rows", n)
	}
	go func() {
		log.Info("listening", "addr", "http://"+cfg.Listen)
		if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("serve", "err", err)
			stop()
		}
	}()
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	hs.Shutdown(shutdown)
}

// loadPlaces downloads the GeoNames cities file on first start (in the
// background, so the server is usable immediately), installs the geocoder,
// and fills place names for anything scanned before it was ready.
func loadPlaces(ctx context.Context, log *slog.Logger, path string, sc *library.Scanner, database *sql.DB, tp trips.Params) {
	// Trip names use place names: refresh them once places are settled (also on upgrades).
	defer func() {
		if err := library.RecomputeAllTrips(ctx, database, tp); err != nil && ctx.Err() == nil {
			log.Warn("trip refresh failed", "err", err)
		}
	}()
	downloaded, err := geo.EnsureGeoNames(ctx, nil, geo.GeoNamesURL, path)
	if err != nil {
		log.Warn("place names unavailable: GeoNames download failed; will retry on next start",
			"url", geo.GeoNamesURL, "err", err)
		return
	}
	if downloaded {
		log.Info("downloaded GeoNames place data", "file", path)
	}
	gc, err := geo.LoadGeoNames(path, 50)
	if err != nil {
		log.Warn("place names unavailable: GeoNames file unreadable (delete it to re-download)", "file", path, "err", err)
		return
	}
	sc.SetGeocoder(gc)
	n, err := library.BackfillPlaces(ctx, database, gc)
	if err != nil {
		log.Warn("place backfill failed", "err", err)
		return
	}
	log.Info("place names ready", "backfilled", n)
}

// checkTools warns about missing external tools needed for scanning and media.
func checkTools(log *slog.Logger) {
	for _, t := range []string{"ffmpeg", "ffprobe", "vips"} {
		if _, err := exec.LookPath(t); err != nil {
			log.Warn("external tool not found in PATH; scanning/media features will fail", "tool", t)
		}
	}
}

// loadPlugins starts the enabled plugins of cfg.PluginsDir. Failures are
// logged and shown on the admin page; the server runs without them.
func loadPlugins(cfg config.Config, database *sql.DB, srv *api.Server, log *slog.Logger) *plugins.Manager {
	ro, err := db.OpenReadOnly(filepath.Join(cfg.DataDir, "memories.db"))
	if err != nil {
		log.Error("plugins disabled: no read-only database handle", "err", err)
		return nil
	}
	pm := &plugins.Manager{
		Dir: cfg.PluginsDir, DataDir: cfg.DataDir, CacheDir: cfg.CacheDir,
		DB: database, Log: log, Services: srv.PluginServices(ro),
	}
	if err := pm.Load(context.Background()); err != nil {
		log.Error("plugins", "dir", cfg.PluginsDir, "err", err)
	}
	return pm
}
