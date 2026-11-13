-- File operations: metadata written into files, trash, history (undo).
ALTER TABLE media ADD COLUMN title TEXT;
ALTER TABLE media ADD COLUMN description TEXT;
ALTER TABLE media ADD COLUMN date_edited INTEGER NOT NULL DEFAULT 0; -- capture time set by hand
-- Fields waiting to be written into the file: 1 date, 2 location,
-- 4 title/description, 8 keywords. meta_seq changes with every edit so the
-- writer only clears what it actually wrote.
ALTER TABLE media ADD COLUMN meta_dirty INTEGER NOT NULL DEFAULT 0;
ALTER TABLE media ADD COLUMN meta_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE media ADD COLUMN meta_error TEXT; -- last write problem (or warning)
ALTER TABLE media ADD COLUMN xmp_mtime INTEGER; -- sidecar mtime at the last scan
-- In the trash: the file sits under <root>/.memories-trash/ (rel_path points
-- there, missing = 1) and trash_from is where it came from.
ALTER TABLE media ADD COLUMN trashed_at INTEGER;
ALTER TABLE media ADD COLUMN trash_from TEXT;
CREATE INDEX media_meta_dirty ON media(meta_dirty) WHERE meta_dirty != 0;
CREATE INDEX media_trashed ON media(root_id) WHERE trashed_at IS NOT NULL;
-- A tag that came from, or was written to, the file's keywords: removed
-- when a rescan finds the keyword gone.
ALTER TABLE media_tags ADD COLUMN in_file INTEGER NOT NULL DEFAULT 0;

CREATE TABLE operations (
    id         INTEGER PRIMARY KEY,
    owner_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind       TEXT    NOT NULL, -- move, rename, delete, restore, edit, date, location, text, tags
    summary    TEXT    NOT NULL,
    created_at INTEGER NOT NULL,
    undone_at  INTEGER,
    lost       TEXT -- why it can no longer be undone (e.g. the trash was emptied)
);
CREATE INDEX operations_owner ON operations(owner_id, id);

CREATE TABLE operation_items (
    op_id    INTEGER NOT NULL REFERENCES operations(id) ON DELETE CASCADE,
    media_id INTEGER NOT NULL, -- no foreign key: history outlives an emptied trash
    before   TEXT    NOT NULL, -- JSON state to go back to
    after    TEXT    NOT NULL, -- JSON state the change produced
    PRIMARY KEY (op_id, media_id)
);
CREATE INDEX operation_items_media ON operation_items(media_id, op_id);
