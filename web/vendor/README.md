# Vendored third-party files

Fixed versions, committed so the map works offline with no npm and no build step.

| Directory | What | Version / source | License |
|---|---|---|---|
| `maplibre-gl/` | MapLibre GL JS (ES module build + worker + CSS) | maplibre-gl 6.16.0, `dist/` from npm | BSD-3-Clause (`LICENSE.txt`) |
| `protomaps-basemaps/` | Protomaps basemap style layers (`basemaps` global) | @protomaps/basemaps 5.7.2, `dist/basemaps.js` from npm | BSD-3-Clause (`LICENSE.md`) |
| `basemaps-assets/fonts/` | Noto Sans Regular/Medium/Italic glyph PBFs | github.com/protomaps/basemaps-assets @ 028c18f7 | SIL OFL 1.1 (`OFL.txt`) |
| `basemaps-assets/sprites/v4/` | light/dark map icons | same commit | MIT, derived from tangrams/icons (`LICENSE-tangrams-icons.md`) |

To upgrade, replace the files from the same sources and update this table.
