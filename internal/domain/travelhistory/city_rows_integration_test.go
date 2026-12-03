//go:build integration

package travelhistory

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	bcnLat, bcnLon = 41.3874, 2.1686
)

// seedCityRow adds a shared city and returns its id.
func seedCityRow(t *testing.T, pool *pgxpool.Pool, name, country string, lat, lon float64) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, pool.QueryRow(context.Background(),
		`INSERT INTO cities (name, country, center_location)
		 VALUES ($1, $2, ST_SetSRID(ST_MakePoint($3, $4), 4326)) RETURNING id`, name, country, lon, lat).Scan(&id))
	return id
}

type globeRow struct {
	name, country string
	cityID        *uuid.UUID
	count         int
}

func globe(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) []globeRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT city_name, country, city_id, visit_count FROM user_visited_cities
		WHERE user_id = $1 ORDER BY first_visit_at, id`, userID)
	require.NoError(t, err)
	defer rows.Close()
	var out []globeRow
	for rows.Next() {
		var g globeRow
		require.NoError(t, rows.Scan(&g.name, &g.country, &g.cityID, &g.count))
		out = append(out, g)
	}
	require.NoError(t, rows.Err())
	return out
}

// A check-off names its city by id; the apps send RecordVisit with a name
// only. Either way round, one city is one row on the globe.
func TestVisitedCity_ACheckOffAndAnAppVisitShareOneRow(t *testing.T) {
	ctx := context.Background()
	for _, tickFirst := range []bool{true, false} {
		name := "the app's visit first"
		if tickFirst {
			name = "the check-off first"
		}
		t.Run(name, func(t *testing.T) {
			repo, pool := newTestRepo(t, stopVisitNoon)
			user := seedTraveller(t, pool)
			trip := seedStopTrip(t, pool, user)
			city := "Barcelona-" + uuid.NewString()[:6]
			cityID := seedCityRow(t, pool, city, "Spain", bcnLat, bcnLon)

			tick := func() {
				v := stopVisit(trip, doneStop(t, pool, trip), uuid.NewString(), stopVisitNoon)
				v.Visit.CityID, v.Visit.CityName = &cityID, city
				v.Visit.Latitude, v.Visit.Longitude = bcnLat, bcnLon
				res, err := repo.RecordStopVisit(ctx, user, v)
				require.NoError(t, err)
				require.NotNil(t, res.VisitID)
			}
			// As the apps call it: a name and a position, another place,
			// another day, no city id.
			app := func() {
				_, id, err := repo.RecordVisit(ctx, user, VisitInput{
					CityName: "  " + city + " ", Latitude: 41.4036, Longitude: 2.1744,
					POIID: uuid.NewString(), Source: SourceVisitEvent, VisitedAt: stopVisitNoon.AddDate(0, 0, 1),
				})
				require.NoError(t, err)
				require.NotNil(t, id)
			}
			if tickFirst {
				tick()
				app()
			} else {
				app()
				tick()
			}

			rows := globe(t, pool, user)
			require.Len(t, rows, 1, "one city, %d rows: %+v", len(rows), rows)
			assert.Equal(t, 2, rows[0].count)
			require.NotNil(t, rows[0].cityID, "the row never learnt which city it is")
			assert.Equal(t, cityID, *rows[0].cityID)
			assert.Equal(t, "Spain", rows[0].country)
		})
	}
}

// The same name is not always the same city.
func TestVisitedCity_SameNameIsNotAlwaysTheSameCity(t *testing.T) {
	ctx := context.Background()
	visit := func(repo *repository, user uuid.UUID, name, country string, lat, lon float64, cityID *uuid.UUID) {
		_, _, err := repo.RecordVisit(ctx, user, VisitInput{
			CityID: cityID, CityName: name, Country: country, Latitude: lat, Longitude: lon,
			VisitedAt: stopVisitNoon.Add(time.Duration(lat*1000) * time.Second),
		})
		require.NoError(t, err)
	}
	const (
		parisLat, parisLon = 48.8566, 2.3522
		texasLat, texasLon = 33.6609, -95.5555
	)

	t.Run("Paris in France and Paris in Texas", func(t *testing.T) {
		repo, pool := newTestRepo(t, stopVisitNoon)
		user := seedTraveller(t, pool)
		name := "Paris-" + uuid.NewString()[:6]
		visit(repo, user, name, "France", parisLat, parisLon, nil)
		visit(repo, user, name, "United States", texasLat, texasLon, nil)
		require.Len(t, globe(t, pool, user), 2)
	})
	t.Run("no country on either, an ocean apart", func(t *testing.T) {
		repo, pool := newTestRepo(t, stopVisitNoon)
		user := seedTraveller(t, pool)
		name := "Paris-" + uuid.NewString()[:6]
		france := seedCityRow(t, pool, name, "", parisLat, parisLon)
		visit(repo, user, name, "", parisLat, parisLon, &france)
		visit(repo, user, name, "", texasLat, texasLon, nil)
		require.Len(t, globe(t, pool, user), 2)
	})
	t.Run("a blank country on one side, the same place", func(t *testing.T) {
		repo, pool := newTestRepo(t, stopVisitNoon)
		user := seedTraveller(t, pool)
		name := "Paris-" + uuid.NewString()[:6]
		visit(repo, user, name, "", parisLat, parisLon, nil)
		visit(repo, user, name, "France", parisLat+0.01, parisLon, nil)
		rows := globe(t, pool, user)
		require.Len(t, rows, 1)
		assert.Equal(t, 2, rows[0].count)
		assert.Equal(t, "France", rows[0].country, "the country was not filled in")
	})
	t.Run("two different city ids with one name", func(t *testing.T) {
		repo, pool := newTestRepo(t, stopVisitNoon)
		user := seedTraveller(t, pool)
		name := "Springfield-" + uuid.NewString()[:6]
		a := seedCityRow(t, pool, name, "United States", 39.78, -89.65)
		b := seedCityRow(t, pool, name, "United States", 39.80, -89.60)
		visit(repo, user, name, "United States", 39.78, -89.65, &a)
		visit(repo, user, name, "United States", 39.80, -89.60, &b)
		require.Len(t, globe(t, pool, user), 2)
	})
}

// Duplicates from before stay as they are: a visit is counted on one of them
// and nothing is merged, and filling in a row never collides with its twin.
func TestVisitedCity_ExistingDuplicatesAreLeftAlone(t *testing.T) {
	ctx := context.Background()
	repo, pool := newTestRepo(t, stopVisitNoon)
	user := seedTraveller(t, pool)
	trip := seedStopTrip(t, pool, user)
	city := "Barcelona-" + uuid.NewString()[:6]
	cityID := seedCityRow(t, pool, city, "Spain", bcnLat, bcnLon)
	_, err := pool.Exec(ctx, `
		INSERT INTO user_visited_cities (user_id, city_id, city_name, country, latitude, longitude, first_visit_at, last_visit_at) VALUES
		($1, $2,   $3, 'Spain', $4, $5, '2026-01-01Z', '2026-01-01Z'),
		($1, NULL, $3, 'Spain', $4, $5, '2026-02-01Z', '2026-02-01Z'),
		($1, NULL, $3, '',      $4, $5, '2026-03-01Z', '2026-03-01Z')`, user, cityID, city, bcnLat, bcnLon)
	require.NoError(t, err)

	// The app's call, with no country (the shared city supplies it).
	for i := 0; i < 2; i++ {
		_, _, err = repo.RecordVisit(ctx, user, VisitInput{
			CityName: city, Latitude: bcnLat, Longitude: bcnLon, POIID: uuid.NewString(),
			VisitedAt: stopVisitNoon.Add(time.Duration(i) * time.Hour),
		})
		require.NoError(t, err)
	}
	// And a check-off, by id.
	v := stopVisit(trip, doneStop(t, pool, trip), uuid.NewString(), stopVisitNoon)
	v.Visit.CityID, v.Visit.CityName = &cityID, city
	v.Visit.Latitude, v.Visit.Longitude = bcnLat, bcnLon
	_, err = repo.RecordStopVisit(ctx, user, v)
	require.NoError(t, err)

	rows := globe(t, pool, user)
	require.Len(t, rows, 3, "duplicates were merged or added to")
	total := 0
	for _, r := range rows {
		total += r.count
	}
	assert.Equal(t, 6, total, "three rows of one visit each, and three more visits")
	require.NotNil(t, rows[0].cityID)
	assert.Equal(t, 4, rows[0].count, "every visit goes to the row that knows which city it is")
	assert.Equal(t, 1, rows[1].count)
	assert.Equal(t, 1, rows[2].count)
	assert.Empty(t, rows[2].country, "a country was filled in on the twin of another row")
}

// Taking a check-off back may not leave the city's dates out of order, which
// the table refuses: the write would fail, and fail again on every retry.
func TestDeleteStopVisit_KeepsTheCityDatesInOrder(t *testing.T) {
	ctx := context.Background()
	repo, pool := newTestRepo(t, time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC))
	user := seedTraveller(t, pool)
	trip := seedStopTrip(t, pool, user)
	city := "Porto-" + uuid.NewString()[:6]
	cityID := seedCityRow(t, pool, city, "Portugal", 41.1496, -8.6110)
	sept := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	oct1 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	oct3 := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	dec3 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	// A name-only visit in September, on a row of its own (as rows were made
	// before a city's two spellings shared one), and a backfilled row for
	// 1 to 3 October that has the city's id and no place visits.
	_, err := pool.Exec(ctx, `
		INSERT INTO user_visited_cities (user_id, city_id, city_name, country, latitude, longitude, source, first_visit_at, last_visit_at, visit_count) VALUES
		($1, NULL, $3, '',         41.1496, -8.6110, 'manual',   $4, $4, 1),
		($1, $2,   $3, 'Portugal', 41.1496, -8.6110, 'backfill', $5, $6, 1)`, user, cityID, city, sept, oct1, oct3)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO user_visited_pois (user_id, poi_id, city_name, latitude, longitude, source, visited_at)
		VALUES ($1, $2, $3, 41.1496, -8.6110, 'manual', $4)`, user, uuid.NewString(), city, sept)
	require.NoError(t, err)

	stop := doneStop(t, pool, trip)
	v := stopVisit(trip, stop, uuid.NewString(), dec3)
	v.Visit.CityID, v.Visit.CityName = &cityID, city
	res, err := repo.RecordStopVisit(ctx, user, v)
	require.NoError(t, err)
	require.NotNil(t, res.VisitID)

	reopen(t, pool, stop)
	gone, err := repo.DeleteStopVisit(ctx, user, stop)
	require.NoError(t, err, "the reopen failed, and would fail on every retry")
	require.True(t, gone.Deleted)

	var (
		count       int
		first, last time.Time
	)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT visit_count, first_visit_at, last_visit_at FROM user_visited_cities
		WHERE user_id = $1 AND city_id = $2`, user, cityID).Scan(&count, &first, &last))
	assert.Equal(t, 1, count)
	assert.True(t, first.Equal(oct1), "first_visit_at = %v, want 1 October as before the check-off", first.UTC())
	assert.True(t, last.Equal(oct3), "last_visit_at = %v, want 3 October as before the check-off", last.UTC())
}

// The one-time backfill does not add a place visit that a check-off already
// recorded for the same place on the same day.
func TestBackfill_SkipsAVisitACheckOffRecorded(t *testing.T) {
	t.Run("filed under the stop", func(t *testing.T) { testBackfillSkipsCheckOff(t, false) })
	// The app recorded the arrival after the tick, so the visit is its own
	// now and only the stop's mark says it was checked off.
	t.Run("taken over by the app", func(t *testing.T) { testBackfillSkipsCheckOff(t, true) })
}

func testBackfillSkipsCheckOff(t *testing.T, takenOver bool) {
	t.Helper()
	ctx := context.Background()
	repo, pool := newTestRepo(t, stopVisitNoon)
	user := seedTraveller(t, pool)
	trip := seedStopTrip(t, pool, user)
	city := "Porto-" + uuid.NewString()[:6]
	cityID := seedCityRow(t, pool, city, "Portugal", 41.1496, -8.6110)
	place := func(name string) string {
		var id uuid.UUID
		require.NoError(t, pool.QueryRow(ctx, `
			INSERT INTO points_of_interest (name, location, city_id, description)
			VALUES ($1, ST_SetSRID(ST_MakePoint(-8.6110, 41.1496), 4326), $2, 'A place.') RETURNING id`, name, cityID).Scan(&id))
		return id.String()
	}
	ticked, other := place("Bolhão"), place("Lello")

	stop := doneStop(t, pool, trip)
	_, err := pool.Exec(ctx, `
		WITH d AS (INSERT INTO trip_days (trip_id, day_number, city_name) VALUES ($1, 1, '') RETURNING id)
		INSERT INTO trip_stops (id, day_id, name, poi_id, order_index) SELECT $2, d.id, 'Bolhão', $3, 0 FROM d`, trip, stop, ticked)
	require.NoError(t, err)
	v := stopVisit(trip, stop, ticked, stopVisitNoon)
	v.Visit.CityID, v.Visit.CityName = &cityID, city
	_, err = repo.RecordStopVisit(ctx, user, v)
	require.NoError(t, err)
	if takenOver {
		in := v.Visit
		in.Source, in.VisitedAt = SourceVisitEvent, stopVisitNoon.Add(time.Minute)
		_, _, err = repo.RecordVisit(ctx, user, in)
		require.NoError(t, err)
	}

	// The same morning the traveller confirmed both places in the old way,
	// and the ticked one again the next day.
	for _, e := range []struct {
		poi string
		at  time.Time
	}{
		{ticked, stopVisitNoon.Add(-2 * time.Hour)},
		{other, stopVisitNoon.Add(-time.Hour)},
		{ticked, stopVisitNoon.AddDate(0, 0, 1)},
	} {
		_, err := pool.Exec(ctx, `
			INSERT INTO recommendation_events (
				client_event_id, user_id, event_type, run_id, item_id, poi_id, rank,
				algorithm_version, experiment_variant, surface, channel, occurred_at, event_fingerprint)
			VALUES (gen_random_uuid(), $1, 'visit_confirmed', 'run', $2, $2, 0, 'v', 'a', 'trip', 'app', $3, decode(md5(random()::text), 'hex'))`, user, e.poi, e.at)
		require.NoError(t, err)
	}

	done, err := repo.EnsureBackfilled(ctx, user)
	require.NoError(t, err)
	require.True(t, done)

	assert.Equal(t, 2, visitCount(t, pool, user, ticked), "the check-off's day was added again; the next day's is a visit of its own")
	assert.Equal(t, 1, visitCount(t, pool, user, other))
	rows := globe(t, pool, user)
	require.Len(t, rows, 1)
	assert.Equal(t, 3, rows[0].count, "the city was counted for a visit that was skipped")
}
