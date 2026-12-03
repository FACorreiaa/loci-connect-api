-- +goose Up
-- +goose StatementBegin
-- A stop the traveller wants kept in its place when an order is suggested.
-- Server-owned, like user_note: a whole-trip save never changes it.
ALTER TABLE trip_stops ADD COLUMN locked BOOLEAN NOT NULL DEFAULT FALSE;

-- The stop whose check-off recorded this visit. Marking a stop done records
-- the visit to its place; reopening the stop removes that visit and no other,
-- and this is how it is found.
--
-- No foreign key: saving a trip deletes and re-inserts its trip_stops rows
-- under the same ids, so ON DELETE SET NULL would cut the link on every save
-- and ON DELETE CASCADE would delete the traveller's history with it. A value
-- here may therefore name a stop that is gone.
ALTER TABLE user_visited_pois ADD COLUMN trip_stop_id UUID;

-- The user_visited_cities row this visit's check-off counted towards
-- (visit_count + 1, or the row itself). Reopening the stop is an undo, so it
-- lowers that row again, and removes it when nothing else counted towards it.
-- Set only for visits a check-off inserted: a visit recorded any other way
-- leaves the city as it is when it is deleted.
--
-- No foreign key, for the price of the lookup on every city delete. A value
-- may name a city row that is gone, and then there is nothing to lower.
ALTER TABLE user_visited_pois ADD COLUMN visited_city_id UUID;

-- One visit per traveller and stop, however often the stop is checked off.
CREATE UNIQUE INDEX uq_user_visited_pois_trip_stop
    ON user_visited_pois (user_id, trip_stop_id)
    WHERE trip_stop_id IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS uq_user_visited_pois_trip_stop;
ALTER TABLE user_visited_pois DROP COLUMN IF EXISTS visited_city_id;
ALTER TABLE user_visited_pois DROP COLUMN IF EXISTS trip_stop_id;
ALTER TABLE trip_stops DROP COLUMN IF EXISTS locked;
-- +goose StatementEnd
