CREATE TABLE users (
    id         INTEGER PRIMARY KEY,
    email      TEXT    NOT NULL UNIQUE COLLATE NOCASE,
    pw_hash    TEXT    NOT NULL,
    created_at INTEGER NOT NULL
);

CREATE TABLE sessions (
    token_hash BLOB    PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at INTEGER NOT NULL
);
CREATE INDEX sessions_user ON sessions(user_id);

CREATE TABLE library_roots (
    id           INTEGER PRIMARY KEY,
    owner_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    path         TEXT    NOT NULL,
    name         TEXT    NOT NULL,
    last_scan_at INTEGER,
    UNIQUE(owner_id, path)
);

CREATE TABLE media (
    id             INTEGER PRIMARY KEY,
    root_id        INTEGER NOT NULL REFERENCES library_roots(id) ON DELETE CASCADE,
    rel_path       TEXT    NOT NULL,
    size           INTEGER NOT NULL,
    mtime          INTEGER NOT NULL,
    sha256_quick   BLOB,
    kind           TEXT    NOT NULL CHECK (kind IN ('photo','video')),
    mime           TEXT,
    width          INTEGER,
    height         INTEGER,
    duration       REAL,
    taken_at_utc   INTEGER,
    taken_tz       TEXT,
    date_source    TEXT CHECK (date_source IN ('exif','filename','mtime')),
    date_uncertain INTEGER NOT NULL DEFAULT 0,
    lat            REAL,
    lon            REAL,
    alt            REAL,
    gps_source     TEXT CHECK (gps_source IN ('exif','interpolated','manual')),
    gps_confirmed  INTEGER NOT NULL DEFAULT 0,
    camera_make    TEXT,
    camera_model   TEXT,
    city           TEXT,
    country        TEXT,
    thumb_status   TEXT NOT NULL DEFAULT 'pending',
    missing        INTEGER NOT NULL DEFAULT 0,
    UNIQUE(root_id, rel_path)
);
CREATE INDEX media_root_time ON media(root_id, taken_at_utc);
CREATE INDEX media_geo ON media(lat, lon);

CREATE TABLE albums (
    id       INTEGER PRIMARY KEY,
    owner_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name     TEXT    NOT NULL
);
CREATE TABLE album_items (
    album_id INTEGER NOT NULL REFERENCES albums(id) ON DELETE CASCADE,
    media_id INTEGER NOT NULL REFERENCES media(id) ON DELETE CASCADE,
    PRIMARY KEY (album_id, media_id)
);
CREATE TABLE tags (
    id       INTEGER PRIMARY KEY,
    owner_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name     TEXT    NOT NULL,
    UNIQUE(owner_id, name)
);
CREATE TABLE media_tags (
    media_id INTEGER NOT NULL REFERENCES media(id) ON DELETE CASCADE,
    tag_id   INTEGER NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
    PRIMARY KEY (media_id, tag_id)
);

CREATE TABLE trips (
    id        INTEGER PRIMARY KEY,
    owner_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name      TEXT    NOT NULL,
    start_utc INTEGER NOT NULL,
    end_utc   INTEGER NOT NULL,
    auto      INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX trips_owner_time ON trips(owner_id, start_utc);

CREATE TABLE tile_regions (
    id       INTEGER PRIMARY KEY,
    min_lon  REAL NOT NULL,
    min_lat  REAL NOT NULL,
    max_lon  REAL NOT NULL,
    max_lat  REAL NOT NULL,
    maxzoom  INTEGER NOT NULL,
    status   TEXT NOT NULL DEFAULT 'suggested',
    file     TEXT,
    bytes    INTEGER
);

CREATE TABLE jobs (
    id       INTEGER PRIMARY KEY,
    owner_id INTEGER REFERENCES users(id) ON DELETE CASCADE,
    type     TEXT NOT NULL,
    status   TEXT NOT NULL DEFAULT 'queued',
    progress REAL NOT NULL DEFAULT 0,
    error    TEXT,
    created_at INTEGER NOT NULL
);
