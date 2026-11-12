-- The camera's own GPS is kept separately so a hand-placed location can be
-- reverted to it ("Restore camera location").
ALTER TABLE media ADD COLUMN exif_lat REAL;
ALTER TABLE media ADD COLUMN exif_lon REAL;
UPDATE media SET exif_lat = lat, exif_lon = lon WHERE gps_source = 'exif';
CREATE INDEX media_unlocated ON media(root_id, taken_at_utc) WHERE lat IS NULL;
