-- Places now store the city people would name ("Paris") plus the nearest
-- district or suburb ("Paris 07 Palais-Bourbon"). Clearing city/country makes
-- the startup backfill re-geocode every located item with the new rules.
ALTER TABLE media ADD COLUMN district TEXT;
UPDATE media SET city = NULL, country = NULL WHERE lat IS NOT NULL AND lon IS NOT NULL;
