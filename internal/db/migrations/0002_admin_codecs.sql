ALTER TABLE users ADD COLUMN is_admin INTEGER NOT NULL DEFAULT 0;
-- An existing install's first account becomes the admin.
UPDATE users SET is_admin = 1 WHERE id = (SELECT min(id) FROM users);

ALTER TABLE media ADD COLUMN video_codec TEXT;
ALTER TABLE media ADD COLUMN audio_codec TEXT;
CREATE INDEX media_thumb_status ON media(thumb_status);
