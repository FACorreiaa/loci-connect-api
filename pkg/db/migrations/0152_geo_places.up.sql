-- +goose Up
-- +goose StatementBegin
-- Towns and country borders, to turn a position into a place name without
-- asking anyone. The rows are not written here: the server loads them from the
-- files built into it (pkg/geoplace), and again when those files change.
CREATE TABLE IF NOT EXISTS geo_towns (
    geonames_id  BIGINT PRIMARY KEY,
    name         TEXT NOT NULL,
    country_code TEXT NOT NULL,
    region       TEXT NOT NULL,
    location     GEOGRAPHY(POINT, 4326) NOT NULL,
    -- About how far the town extends. Distance is measured in these.
    reach_km     REAL NOT NULL CHECK (reach_km > 0),
    -- The coarse borders below put this town outside its own country, so near
    -- it the town says which country it is.
    off_border   BOOLEAN NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_geo_towns_location ON geo_towns USING GIST (location);

-- A country is many rows: its borders are cut into small pieces, which is what
-- makes "which country is this point in" fast.
CREATE TABLE IF NOT EXISTS geo_borders (
    country_code TEXT NOT NULL,
    country_name TEXT NOT NULL,
    area         GEOMETRY(POLYGON, 4326) NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_geo_borders_area ON geo_borders USING GIST (area);
CREATE INDEX IF NOT EXISTS idx_geo_borders_country ON geo_borders (country_code);

-- Which files the two tables hold. At most one row.
CREATE TABLE IF NOT EXISTS geo_places_version (
    only_row  BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (only_row),
    version   TEXT NOT NULL,
    loaded_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
-- +goose StatementEnd
-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS geo_places_version;
DROP TABLE IF EXISTS geo_borders;
DROP TABLE IF EXISTS geo_towns;
-- +goose StatementEnd
