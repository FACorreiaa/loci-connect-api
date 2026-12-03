//go:build integration

package recap

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// checkOff files a visit under the trip's stop called name, as marking the
// stop done does, in cityName. The stop already has its done mark in
// seedTrip; the visit is the second record of the same event.
func checkOff(t *testing.T, s seeded, name, poiID, cityName string, at time.Time) uuid.UUID {
	t.Helper()
	var stop uuid.UUID
	require.NoError(t, testDB.QueryRow(context.Background(), `
		SELECT st.id FROM trip_stops st JOIN trip_days d ON d.id = st.day_id
		WHERE d.trip_id = $1 AND st.name = $2`, s.trip, name).Scan(&stop))
	exec(t, `INSERT INTO user_visited_pois (user_id, poi_id, poi_name, city_name, trip_id, source, visited_at, trip_stop_id)
		VALUES ($1, $2, $3, $4, $5, 'trip', $6, $7)`, s.user, poiID, name, cityName, s.trip, at, stop)
	return stop
}

// A stop checked off has a done mark and a visit. The trip recap must count
// the place, and the stop, once.
func TestTripFactsCountACheckedOffStopOnce(t *testing.T) {
	ctx := context.Background()
	repo := NewRepository(testDB)
	end := midnightUTC(time.Now().AddDate(0, 0, -2))
	s := seedTrip(t, end)
	start := end.AddDate(0, 0, -4)
	period := func() *TripFacts {
		f, err := repo.LoadTripFacts(ctx, s.user, s.trip, start.AddDate(0, 0, -1), end.AddDate(0, 0, 2))
		require.NoError(t, err)
		return f
	}
	before := period()
	require.Len(t, before.Places, 2)
	require.Equal(t, 2, before.StopsDone)

	// Both stops now have their check-off visits, under a city name that is
	// not the day's own.
	checkOff(t, s, "Jerónimos", s.poiB.String(), "Lisboa", start.AddDate(0, 0, 1).Add(11*time.Hour))
	checkOff(t, s, "Miradouro", s.poiA.String(), "Lisboa", start.Add(10*time.Hour+time.Minute))

	after := period()
	assert.Len(t, after.Places, 2, "a checked-off stop is one place, not a mark and a visit")
	assert.Equal(t, 2, after.StopsDone)
	assert.Equal(t, before.StopsPlanned, after.StopsPlanned)
	assert.Len(t, after.Cities, len(before.Cities), "the visit's city name added a city to the trip")
	for _, p := range after.Places {
		assert.True(t, p.HasCoords, "%s lost its position", p.Name)
	}
}

// In the year recap a checked-off stop is read from its visit alone. Read
// from both, one place is tallied under two cities whenever the visit's city
// name is not the day's: the day was renamed after the stop was checked off,
// say.
func TestYearFactsCountACheckedOffStopOnce(t *testing.T) {
	ctx := context.Background()
	repo := NewRepository(testDB)
	s, lisbon := seedYear(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	total := func(f *YearFacts) (places int, cities map[string]int) {
		cities = map[string]int{}
		for _, c := range f.Cities {
			cities[c.Name] = c.Places
			places += c.Places
		}
		return places, cities
	}

	before, err := repo.LoadYearFacts(ctx, s.user, 2026, now)
	require.NoError(t, err)
	placesBefore, _ := total(before)
	require.Equal(t, 2, placesBefore)

	// Jerónimos, marked done on 12 October, gets its check-off visit, filed
	// under the city's other name.
	checkOff(t, s, "Jerónimos", s.poiB.String(), "Lisboa", time.Date(2026, 10, 12, 11, 0, 0, 0, time.UTC))

	after, err := repo.LoadYearFacts(ctx, s.user, 2026, now)
	require.NoError(t, err)
	places, cities := total(after)
	assert.Equal(t, 2, places, "one place tallied under two cities: %v", cities)
	assert.Len(t, after.Places, 2)
	assert.Equal(t, 1, cities[lisbon], "Miradouro")
	assert.Equal(t, 1, cities["Lisboa"], "Jerónimos, where its visit says it is")

	// Reopened: the visit goes and the mark with it, so the place does too.
	exec(t, `DELETE FROM user_visited_pois WHERE user_id = $1 AND trip_stop_id IS NOT NULL`, s.user)
	exec(t, `DELETE FROM trip_stop_marks m USING trip_stops st WHERE st.id = m.stop_id AND m.trip_id = $1 AND st.name = 'Jerónimos'`, s.trip)
	reopened, err := repo.LoadYearFacts(ctx, s.user, 2026, now)
	require.NoError(t, err)
	places, _ = total(reopened)
	assert.Equal(t, 1, places)

	// A done mark with no visit of its own (a stop with no place, or one
	// marked before visits were recorded) still counts from the mark.
	exec(t, `INSERT INTO trip_stop_marks (stop_id, trip_id, status, marked_at)
		SELECT st.id, $1, 2, '2026-10-12 11:00Z' FROM trip_stops st JOIN trip_days d ON d.id = st.day_id
		WHERE d.trip_id = $1 AND st.name = 'Jerónimos'`, s.trip)
	marked, err := repo.LoadYearFacts(ctx, s.user, 2026, now)
	require.NoError(t, err)
	places, cities = total(marked)
	assert.Equal(t, 2, places)
	assert.Equal(t, 2, cities[lisbon])
}
