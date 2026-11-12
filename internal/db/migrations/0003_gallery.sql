ALTER TABLE albums ADD COLUMN cover_media_id INTEGER REFERENCES media(id) ON DELETE SET NULL;
ALTER TABLE albums ADD COLUMN created_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE album_items ADD COLUMN added_at INTEGER NOT NULL DEFAULT 0;
CREATE INDEX album_items_media ON album_items(media_id);
CREATE INDEX media_tags_tag ON media_tags(tag_id);
ALTER TABLE media ADD COLUMN taken_local TEXT; -- capture wall-clock time where taken, 'YYYY-MM-DDTHH:MM:SS'
CREATE INDEX media_local ON media(taken_local);
