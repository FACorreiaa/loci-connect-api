//go:build integration

package travelhistory

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/preference"
)

// stopTaste is the taste profile as stop visits reach it.
type stopTaste struct {
	recorded  []preference.RecordOpts
	forgotten []string
}

func (f *stopTaste) Record(_ context.Context, _ uuid.UUID, _ string, opts preference.RecordOpts) {
	f.recorded = append(f.recorded, opts)
}

func (f *stopTaste) Replace(context.Context, uuid.UUID, string, string, string, preference.RecordOpts) {
}

func (f *stopTaste) Forget(_ context.Context, _ uuid.UUID, key, value string) {
	if key == visitKey {
		f.forgotten = append(f.forgotten, value)
	}
}

func (f *stopTaste) Kick(uuid.UUID) {}

var stopVisitNoon = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

// seedStopTrip gives the traveller a trip. Stops need no rows of their own:
// a visit names its stop without a foreign key.
func seedStopTrip(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) uuid.UUID {
	t.Helper()
	var trip uuid.UUID
	require.NoError(t, pool.QueryRow(context.Background(),
		`INSERT INTO trips (user_id, city_name, title) VALUES ($1, 'Porto', 'Porto') RETURNING id`, userID).Scan(&trip))
	return trip
}

func stopVisit(trip, stop uuid.UUID, poi string, at time.Time) StopVisit {
	day := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
	return StopVisit{
		StopID: stop,
		Visit: VisitInput{
			CityName: "Porto", Latitude: 41.1496, Longitude: -8.6070,
			POIID: poi, POIName: "Bolhão", TripID: &trip, Source: SourceTrip, VisitedAt: at,
		},
		DayStart: day, DayEnd: day.AddDate(0, 0, 1),
	}
}

func visitCount(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID, poi string) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM user_visited_pois WHERE user_id = $1 AND poi_id = $2`, userID, poi).Scan(&n))
	return n
}

func portoCount(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT COALESCE(SUM(visit_count), 0) FROM user_visited_cities WHERE user_id = $1 AND city_name = 'Porto'`, userID).Scan(&n))
	return n
}

func TestRecordStopVisit_OncePerStop(t *testing.T) {
	ctx := context.Background()
	repo, pool := newTestRepo(t, stopVisitNoon)
	user := seedTraveller(t, pool)
	trip := seedStopTrip(t, pool, user)
	stop, poi := uuid.New(), uuid.NewString()

	first, err := repo.RecordStopVisit(ctx, user, stopVisit(trip, stop, poi, stopVisitNoon))
	require.NoError(t, err)
	require.True(t, first.Held)
	require.NotNil(t, first.VisitID, "the first check-off inserts the visit")

	// Again, later the same day: held, nothing inserted, the city not counted twice.
	again, err := repo.RecordStopVisit(ctx, user, stopVisit(trip, stop, poi, stopVisitNoon.Add(time.Hour)))
	require.NoError(t, err)
	assert.True(t, again.Held)
	assert.Nil(t, again.VisitID)
	// And on a later day: the stop still has its visit.
	later, err := repo.RecordStopVisit(ctx, user, stopVisit(trip, stop, poi, stopVisitNoon.AddDate(0, 0, 3)))
	require.NoError(t, err)
	assert.True(t, later.Held)
	assert.Nil(t, later.VisitID, "a stop has one visit, whenever it is checked off again")

	assert.Equal(t, 1, visitCount(t, pool, user, poi))
	assert.Equal(t, 1, portoCount(t, pool, user))

	// Another stop at the same place the same day is the same visit.
	other, err := repo.RecordStopVisit(ctx, user, stopVisit(trip, uuid.New(), poi, stopVisitNoon.Add(2*time.Hour)))
	require.NoError(t, err)
	assert.True(t, other.Held)
	assert.Nil(t, other.VisitID)
	assert.Equal(t, 1, visitCount(t, pool, user, poi))

	// Another traveller's check-off of a stop with the same id is their own.
	stranger := seedTraveller(t, pool)
	theirs, err := repo.RecordStopVisit(ctx, stranger, stopVisit(seedStopTrip(t, pool, stranger), stop, poi, stopVisitNoon))
	require.NoError(t, err)
	assert.NotNil(t, theirs.VisitID)
	assert.Equal(t, 1, visitCount(t, pool, user, poi))
}

func TestRecordStopVisit_Rejects(t *testing.T) {
	ctx := context.Background()
	repo, pool := newTestRepo(t, stopVisitNoon)
	user := seedTraveller(t, pool)
	trip := seedStopTrip(t, pool, user)
	tests := []struct {
		name string
		edit func(v *StopVisit)
	}{
		{"no stop", func(v *StopVisit) { v.StopID = uuid.Nil }},
		{"no place", func(v *StopVisit) { v.Visit.POIID = "" }},
		{"no trip", func(v *StopVisit) { v.Visit.TripID = nil }},
		{"no city", func(v *StopVisit) { v.Visit.CityName = " " }},
		{"no position", func(v *StopVisit) { v.Visit.Latitude, v.Visit.Longitude = 0, 0 }},
		{"no day", func(v *StopVisit) { v.DayStart, v.DayEnd = time.Time{}, time.Time{} }},
		{"a day that ends before it starts", func(v *StopVisit) { v.DayEnd = v.DayStart }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := stopVisit(trip, uuid.New(), uuid.NewString(), stopVisitNoon)
			tt.edit(&v)
			_, err := repo.RecordStopVisit(ctx, user, v)
			require.ErrorIs(t, err, ErrInvalidInput)
		})
	}
	assert.Zero(t, portoCount(t, pool, user), "a refused visit counted towards its city")
}

// Two check-offs of one stop at once (a double tap, a retry) leave one visit
// and count its city once.
func TestRecordStopVisit_ConcurrentCheckOffs(t *testing.T) {
	ctx := context.Background()
	repo, pool := newTestRepo(t, stopVisitNoon)
	user := seedTraveller(t, pool)
	trip := seedStopTrip(t, pool, user)
	stop, poi := uuid.New(), uuid.NewString()

	const n = 8
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		inserted int
	)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Different instants, so only the stop's own index can stop a
			// second row.
			res, err := repo.RecordStopVisit(ctx, user, stopVisit(trip, stop, poi, stopVisitNoon.Add(time.Duration(i)*time.Second)))
			if !assert.NoError(t, err) || !assert.True(t, res.Held) {
				return
			}
			if res.VisitID != nil {
				mu.Lock()
				inserted++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	assert.Equal(t, 1, inserted, "check-offs that inserted a visit")
	assert.Equal(t, 1, visitCount(t, pool, user, poi))
	assert.Equal(t, 1, portoCount(t, pool, user), "the city was counted for check-offs that inserted nothing")
}

func TestDeleteStopVisit_RemovesOnlyTheStopsVisit(t *testing.T) {
	ctx := context.Background()
	repo, pool := newTestRepo(t, stopVisitNoon)
	user := seedTraveller(t, pool)
	trip := seedStopTrip(t, pool, user)
	stop, poi := uuid.New(), uuid.NewString()

	// A visit from last week, logged another way, and today's check-off.
	_, older, err := repo.RecordVisit(ctx, user, VisitInput{
		CityName: "Porto", Latitude: 41.1496, Longitude: -8.6070, POIID: poi, TripID: &trip,
		VisitedAt: stopVisitNoon.AddDate(0, 0, -7),
	})
	require.NoError(t, err)
	require.NotNil(t, older)
	res, err := repo.RecordStopVisit(ctx, user, stopVisit(trip, stop, poi, stopVisitNoon))
	require.NoError(t, err)
	require.NotNil(t, res.VisitID)
	cityBefore := portoCount(t, pool, user)

	// Someone else cannot remove it.
	gone, err := repo.DeleteStopVisit(ctx, seedTraveller(t, pool), stop)
	require.NoError(t, err)
	assert.False(t, gone.Deleted)

	gone, err = repo.DeleteStopVisit(ctx, user, stop)
	require.NoError(t, err)
	assert.True(t, gone.Deleted)
	assert.Equal(t, *res.VisitID, gone.ID, "the visit that carries the taste signal to forget")
	assert.Equal(t, poi, gone.POIID)
	assert.False(t, gone.LastOfPOI, "last week's visit remains")
	assert.Equal(t, 1, visitCount(t, pool, user, poi))
	assert.Equal(t, cityBefore, portoCount(t, pool, user), "removing a visit never touches the city row")

	// Nothing left under the stop: a second removal is a no-op.
	gone, err = repo.DeleteStopVisit(ctx, user, stop)
	require.NoError(t, err)
	assert.False(t, gone.Deleted)
	assert.Equal(t, 1, visitCount(t, pool, user, poi), "a removal with nothing to remove deleted another visit")

	// DeleteVisitedPOI still reports the last visit of a place.
	last, err := repo.DeleteVisitedPOI(ctx, user, *older)
	require.NoError(t, err)
	assert.True(t, last.Deleted)
	assert.True(t, last.LastOfPOI)
	assert.Equal(t, *older, last.ID)
}

// StopVisits is the port the points layer calls: a recorded visit teaches
// taste once, and taking it back unlearns it.
func TestStopVisits_TasteFollowsTheVisit(t *testing.T) {
	ctx := context.Background()
	repo, pool := newTestRepo(t, stopVisitNoon)
	user := seedTraveller(t, pool)
	trip := seedStopTrip(t, pool, user)
	stop, poi := uuid.New(), uuid.NewString()
	taste := &stopTaste{}
	visits := NewStopVisits(repo, nil).WithTaste(taste, taste)

	held, err := visits.Record(ctx, user, stopVisit(trip, stop, poi, stopVisitNoon))
	require.NoError(t, err)
	require.True(t, held)
	held, err = visits.Record(ctx, user, stopVisit(trip, stop, poi, stopVisitNoon.Add(time.Minute)))
	require.NoError(t, err)
	require.True(t, held)
	require.Len(t, taste.recorded, 1, "one visit, one signal")
	assert.Equal(t, poi, taste.recorded[0].POIID)
	assert.Equal(t, "trip", taste.recorded[0].Metadata["source"])

	require.NoError(t, visits.Remove(ctx, user, stop))
	require.NoError(t, visits.Remove(ctx, user, stop))
	require.Len(t, taste.forgotten, 1, "one visit taken back, one signal forgotten")
	assert.Equal(t, taste.recorded[0].Metadata[visitKey], taste.forgotten[0])
	assert.Zero(t, visitCount(t, pool, user, poi))

	// A caller that has gone away does not lose the visit.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	held, err = visits.Record(cancelled, user, stopVisit(trip, stop, poi, stopVisitNoon.Add(2*time.Minute)))
	require.NoError(t, err)
	assert.True(t, held)
	assert.Equal(t, 1, visitCount(t, pool, user, poi))
}
