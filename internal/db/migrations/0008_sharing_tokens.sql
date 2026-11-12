-- Albums and trips shared with other accounts (view + download).
CREATE TABLE album_shares (
    album_id   INTEGER NOT NULL REFERENCES albums(id) ON DELETE CASCADE,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (album_id, user_id)
);
CREATE INDEX album_shares_user ON album_shares(user_id);

-- A trip share follows the trip (edits, rescans); removing the trip ends it.
CREATE TABLE trip_shares (
    trip_id    INTEGER NOT NULL REFERENCES trips(id) ON DELETE CASCADE,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (trip_id, user_id)
);
CREATE INDEX trip_shares_user ON trip_shares(user_id);

-- API tokens: "app" from an app login, "manual" created in Settings.
-- Valid while used at least every 90 days.
CREATE TABLE api_tokens (
    id           INTEGER PRIMARY KEY,
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name         TEXT    NOT NULL,
    kind         TEXT    NOT NULL CHECK (kind IN ('app', 'manual')),
    token_hash   BLOB    NOT NULL UNIQUE,
    created_at   INTEGER NOT NULL,
    last_used_at INTEGER NOT NULL
);
CREATE INDEX api_tokens_user ON api_tokens(user_id);
