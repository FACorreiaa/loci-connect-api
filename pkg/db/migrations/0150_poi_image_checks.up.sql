-- +goose Up
-- +goose StatementBegin
-- When each place's photo was last looked up on Wikimedia Commons, and how that
-- went. Without it the nightly job took the oldest places that had no photo and
-- asked about the same ones every night.
--
-- It starts empty on purpose. Photos stored before this table were searched for
-- by the place's name without its city, so every one is due a second look:
-- "Castelo de São Jorge" in Lisbon had been given a castle in Ghana.
CREATE TABLE IF NOT EXISTS poi_image_checks (
    poi_id     UUID PRIMARY KEY REFERENCES points_of_interest(id) ON DELETE CASCADE,
    checked_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- found: a credited photo was stored. none: Commons has none; asked again
    -- after some months. failed: no answer; asked again the next night.
    outcome    TEXT NOT NULL CHECK (outcome IN ('found', 'none', 'failed'))
);
-- +goose StatementEnd
-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS poi_image_checks;
-- +goose StatementEnd
