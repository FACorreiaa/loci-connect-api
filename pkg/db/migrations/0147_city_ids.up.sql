-- +goose Up
-- +goose StatementBegin
-- GeoNames and Wikidata ids: what the place hero's photo lookup keys on, and
-- what tells two same-named cities apart. NULL until first filled.
ALTER TABLE cities ADD COLUMN geonames_id BIGINT;
ALTER TABLE cities ADD COLUMN wikidata_id TEXT;
CREATE INDEX IF NOT EXISTS idx_cities_geonames_id ON cities (geonames_id) WHERE geonames_id IS NOT NULL;
-- +goose StatementEnd
-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_cities_geonames_id;
ALTER TABLE cities DROP COLUMN IF EXISTS wikidata_id;
ALTER TABLE cities DROP COLUMN IF EXISTS geonames_id;
-- +goose StatementEnd
