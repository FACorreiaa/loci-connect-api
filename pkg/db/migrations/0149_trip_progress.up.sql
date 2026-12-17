-- +goose Up
-- +goose StatementBegin
-- Trip progress. When a trip was first finished: every day with stops
-- finished. Written once and kept through later edits.
ALTER TABLE trips ADD COLUMN finished_at TIMESTAMPTZ;
-- A finished trip is 'trip:<id>' in the ledger. Compared as text: a key that
-- is not a uuid must not stop the migration.
UPDATE trips t SET finished_at = pe.created_at
FROM points_events pe
WHERE pe.kind = 8 AND pe.user_id = t.user_id AND pe.ref_key = 'trip:' || t.id::text;
-- Finished while points were off: every day with stops carries a stamp.
UPDATE trips t SET finished_at = f.last
FROM (
    SELECT d.trip_id, MAX(d.completed_at) AS last
    FROM trip_days d
    WHERE EXISTS (SELECT 1 FROM trip_stops s WHERE s.day_id = d.id)
    GROUP BY d.trip_id
    HAVING bool_and(d.completed_at IS NOT NULL)
) f
WHERE f.trip_id = t.id AND t.finished_at IS NULL;

-- How a stop was marked done: 1 walked on this trip, 2 from the traveller's
-- history. visited_on is their local date of the walk; NULL for a skip and
-- for a mark from history.
ALTER TABLE trip_stop_marks
    ADD COLUMN via SMALLINT NOT NULL DEFAULT 1 CHECK (via IN (1, 2)),
    ADD COLUMN visited_on DATE;
-- A zone Postgres does not know would fail the statement, so it reads as UTC.
UPDATE trip_stop_marks m
SET visited_on = (m.marked_at AT TIME ZONE COALESCE(z.name, 'UTC'))::date
FROM trips t
LEFT JOIN user_progress up ON up.user_id = t.user_id
LEFT JOIN pg_timezone_names z ON z.name = up.timezone
WHERE t.id = m.trip_id AND m.status = 2;

-- The trip whose stop earned an achievement, when one did.
ALTER TABLE user_achievements ADD COLUMN trip_id UUID REFERENCES trips (id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_user_achievements_trip ON user_achievements (trip_id) WHERE trip_id IS NOT NULL;

-- The three trip achievements, for trips already walked. source 'backfill':
-- no push, no feed, revealed once.
INSERT INTO user_achievements (user_id, achievement_id, tier, source)
SELECT DISTINCT t.user_id, 'unfinished-business', 0, 'backfill'
FROM trips t
WHERE t.deleted_at IS NULL AND t.finished_at IS NOT NULL
  AND (SELECT COUNT(*) FROM (
          SELECT o.visited_on, lag(o.visited_on) OVER (ORDER BY o.visited_on) AS prev
          FROM (SELECT DISTINCT m.visited_on FROM trip_stop_marks m
                WHERE m.trip_id = t.id AND m.status = 2 AND m.via = 1 AND m.visited_on IS NOT NULL) o) g
       WHERE g.prev IS NULL OR g.visited_on - g.prev >= 5) >= 2
ON CONFLICT DO NOTHING;

INSERT INTO user_achievements (user_id, achievement_id, tier, source)
SELECT c.user_id, 'completionist', tier.n, 'backfill'
FROM (
    SELECT t.user_id, COUNT(*) AS trips
    FROM trips t
    WHERE t.deleted_at IS NULL AND t.finished_at IS NOT NULL
      AND (SELECT COUNT(*) FROM trip_stops s JOIN trip_days d ON d.id = s.day_id WHERE d.trip_id = t.id) >= 5
      AND NOT EXISTS (
          SELECT 1 FROM trip_stops s JOIN trip_days d ON d.id = s.day_id
          WHERE d.trip_id = t.id
            AND NOT EXISTS (SELECT 1 FROM trip_stop_marks m WHERE m.stop_id = s.id AND m.status = 2))
      AND (SELECT COUNT(*) FROM trip_stop_marks m WHERE m.trip_id = t.id AND m.status = 2 AND m.via = 1) >= 5
    GROUP BY t.user_id
) c
JOIN (VALUES (1, 1), (2, 3), (3, 8), (4, 20)) AS tier (n, need) ON c.trips >= tier.need
ON CONFLICT DO NOTHING;

INSERT INTO user_achievements (user_id, achievement_id, tier, source)
SELECT DISTINCT t.user_id, 'slow-burn', 0, 'backfill'
FROM trips t
WHERE t.deleted_at IS NULL AND t.finished_at IS NOT NULL
  AND (t.finished_at AT TIME ZONE 'UTC')::date
      - (SELECT MIN(m.visited_on) FROM trip_stop_marks m
         WHERE m.trip_id = t.id AND m.status = 2 AND m.via = 1) >= 90
ON CONFLICT DO NOTHING;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DELETE FROM user_achievements WHERE achievement_id IN ('unfinished-business', 'completionist', 'slow-burn');
DROP INDEX IF EXISTS idx_user_achievements_trip;
ALTER TABLE user_achievements DROP COLUMN IF EXISTS trip_id;
ALTER TABLE trip_stop_marks DROP COLUMN IF EXISTS visited_on;
ALTER TABLE trip_stop_marks DROP COLUMN IF EXISTS via;
ALTER TABLE trips DROP COLUMN IF EXISTS finished_at;
-- +goose StatementEnd
