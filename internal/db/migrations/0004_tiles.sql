-- Map tile archives: the world base map and detail regions around photos.
-- The step-1 placeholder table was never used.
DROP TABLE tile_regions;

CREATE TABLE tile_regions (
    id         INTEGER PRIMARY KEY,
    kind       TEXT    NOT NULL CHECK (kind IN ('base', 'detail')),
    name       TEXT    NOT NULL,
    -- queued/downloading: work pending (an older file may still be served);
    -- ready: file is current; failed: last download failed (see error);
    -- dismissed: a suggestion the admin does not want (never downloaded).
    status     TEXT    NOT NULL CHECK (status IN ('queued', 'downloading', 'ready', 'failed', 'dismissed')),
    circles    TEXT    NOT NULL DEFAULT '[]', -- JSON [[lat, lon], ...] (detail only)
    radius_km  REAL    NOT NULL DEFAULT 0,
    min_zoom   INTEGER NOT NULL,
    max_zoom   INTEGER NOT NULL,
    min_lon    REAL    NOT NULL,
    min_lat    REAL    NOT NULL,
    max_lon    REAL    NOT NULL,
    max_lat    REAL    NOT NULL,
    file       TEXT,                 -- served archive (relative to tiles dir)
    build      TEXT,                 -- planet build the file came from
    bytes      INTEGER NOT NULL DEFAULT 0,
    tiles      INTEGER NOT NULL DEFAULT 0,
    error      TEXT,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX tile_regions_one_base ON tile_regions(kind) WHERE kind = 'base';
