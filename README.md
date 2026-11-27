# memories

A self-hosted photo and video library that runs on your own machine. It
indexes your folders and shows your photos in a gallery and on an offline
map, with a time-ordered trail of where you have been.

- **Gallery**: date grid, folder view, albums, tags, search and filters, and a
  viewer that plays videos (transcoded on demand when the browser can't play
  the file).
- **Map**: offline vector map (Protomaps/PMTiles + MapLibre). Photos are shown
  as clusters, and a trail connects them in time order. Trips are split
  automatically and can be renamed, merged or split. Trips can be played back.
- **Timeline**: a histogram with a range brush, linked to the map and the
  gallery.
- **Locations**: for photos without GPS, the app suggests a spot from nearby
  photos, and you can drag photos onto the map or search for a place. Place
  names come from an offline geocoder (GeoNames).
- **Editing**: move, rename, delete (with a trash), edit date, location, title,
  description and tags. Changes are written into the files (EXIF/XMP, MP4
  boxes or XMP sidecars) in pure Go. Photo edits are saved as a new copy.
  Everything goes into a history with undo.
- **Accounts**: email and password. Each user has their own folders. Albums
  and trips can be shared with other accounts. There are API tokens for apps,
  and an OpenAPI description at `/api/v1/openapi.yaml`.
- **Plugins**: native Go plugins. The bundled `dupes` plugin finds look-alike
  photos (perceptual hash) and removes duplicates, keeping the best copy.

Formats: JPEG, PNG, HEIC/HEIF, RAW (CR2, NEF, ARW, DNG, …), MP4, MOV and
other ffmpeg-readable video.

## Requirements

- Linux or FreeBSD
- Go 1.26 or newer, with cgo (a C compiler)
- [libvips](https://www.libvips.org/) 8.x (with HEIC and RAW support for those
  formats)
- `ffmpeg` and `ffprobe`

```sh
# FreeBSD
pkg install go vips ffmpeg
# Debian/Ubuntu
apt install golang libvips-dev ffmpeg
```

## Build

```sh
scripts/build.sh
```

This builds `bin/memories` and every plugin in `plugins/*/` as
`bin/plugins/<name>.so`. Plugins must be built with the same toolchain and
`go.mod` as the server, so always build them together with this script.

## Configure

All settings are optional. Create a YAML file, for example `dev.yaml`:

```yaml
listen: 127.0.0.1:8080       # use 0.0.0.0:8080 to reach it from other devices
default_tz: Europe/Paris     # for photos with no GPS and no time offset
plugins_dir: bin/plugins     # relative to this file
# allowed_roots: [/srv/photos]   # limit which folders users can add
# allow_signup: false            # after creating your accounts
```

The database, thumbnail cache and map tiles are stored in `data/`, `cache/`
and `tiles/` next to the config file. See `internal/config/config.go` for every
option.

## Run

```sh
bin/memories -config dev.yaml
```

Open http://127.0.0.1:8080.

1. Register. The first account becomes the admin.
2. In **Settings → Library**, add a folder and press **Rescan**.
3. On first start, the world map (about 190 MB) and the GeoNames place list
   download in the background. After that the map works offline. An admin can
   approve more detailed map regions around your photos in Settings.
4. To use the duplicate finder, enable `dupes` in **Settings → Plugins** and
   restart the server. A **Duplicates** link then appears in the menu.

## Tests

```sh
go test ./...                 # unit and API tests
cd e2e && go test ./...       # browser tests (needs Chromium; skipped with -short)
```

## Layout

```
cmd/memories/     server entry point
internal/         config, db, auth, library, metadata, thumbs, geo, trips,
                  tiles, media, api, plugins, xmp, metawrite, edit
pkg/pluginapi/    interface for plugins
plugins/dupes/    duplicate finder plugin
web/              frontend (plain ES modules, no build step)
e2e/              chromedp browser tests
```

## License

MIT, see [LICENSE](LICENSE). Files in `web/vendor/` keep their own licenses
(see [web/vendor/README.md](web/vendor/README.md)).
