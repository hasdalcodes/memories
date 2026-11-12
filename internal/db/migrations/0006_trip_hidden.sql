-- A deleted trip is kept as a hidden manual span so automatic suggestions do
-- not bring it back; its photos simply belong to no trip.
ALTER TABLE trips ADD COLUMN hidden INTEGER NOT NULL DEFAULT 0;
