//go:build integration

package travelhistory

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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

// doneStop is a stop of the trip that the traveller has marked done. Only its
// mark is seeded; a test that needs the stop's own row adds it.
func doneStop(t *testing.T, pool *pgxpool.Pool, trip uuid.UUID) uuid.UUID {
	t.Helper()
	stop := uuid.New()
	markDone(t, pool, trip, stop)
	return stop
}

// markDone marks the stop done, as MarkStop does before it records the visit.
func markDone(t *testing.T, pool *pgxpool.Pool, trip, stop uuid.UUID) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO trip_stop_marks (stop_id, trip_id, status) VALUES ($1, $2, 2)
		ON CONFLICT (stop_id) DO UPDATE SET status = 2, marked_at = NOW()`, stop, trip)
	require.NoError(t, err)
}

// reopen clears the stop's mark, as marking it open does.
func reopen(t *testing.T, pool *pgxpool.Pool, stop uuid.UUID) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `DELETE FROM trip_stop_marks WHERE stop_id = $1`, stop)
	require.NoError(t, err)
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
	stop, poi := doneStop(t, pool, trip), uuid.NewString()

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
	other, err := repo.RecordStopVisit(ctx, user, stopVisit(trip, doneStop(t, pool, trip), poi, stopVisitNoon.Add(2*time.Hour)))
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
	stop, poi := doneStop(t, pool, trip), uuid.NewString()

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
	stop, poi := doneStop(t, pool, trip), uuid.NewString()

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
	reopen(t, pool, stop)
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
	assert.Equal(t, cityBefore-1, portoCount(t, pool, user), "taking a check-off back takes its count back")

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
	assert.Equal(t, cityBefore-1, portoCount(t, pool, user), "deleting a visit from history leaves the city as it was")
}

type cityRow struct {
	count       int
	first, last time.Time
}

func portoRow(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) (cityRow, bool) {
	t.Helper()
	var c cityRow
	err := pool.QueryRow(context.Background(), `
		SELECT visit_count, first_visit_at, last_visit_at FROM user_visited_cities
		WHERE user_id = $1 AND city_name = 'Porto'`, userID).Scan(&c.count, &c.first, &c.last)
	if errors.Is(err, pgx.ErrNoRows) {
		return cityRow{}, false
	}
	require.NoError(t, err)
	return c, true
}

// Reopening a stop is an undo: the city roll-up goes back to what it was
// before the check-off, and a city that was only there because of it goes.
func TestDeleteStopVisit_PutsTheCityBack(t *testing.T) {
	ctx := context.Background()
	lastWeek := stopVisitNoon.AddDate(0, 0, -7)
	nextDay := stopVisitNoon.AddDate(0, 0, 1)
	cityOnly := func(at time.Time) VisitInput {
		return VisitInput{CityName: "Porto", Latitude: 41.1496, Longitude: -8.6070, Source: SourceManual, VisitedAt: at}
	}
	tests := []struct {
		name string
		// before and after run either side of the check-off.
		before, after func(t *testing.T, repo Repository, user, trip uuid.UUID)
		want          *cityRow // nil: no city row is left
	}{
		{
			name: "a city only the check-off put there goes",
		},
		{
			name: "a city the traveller added first is put back as it was",
			before: func(t *testing.T, repo Repository, user, _ uuid.UUID) {
				_, _, err := repo.RecordVisit(ctx, user, cityOnly(lastWeek))
				require.NoError(t, err)
			},
			want: &cityRow{count: 1, first: lastWeek, last: lastWeek},
		},
		{
			name: "a city the traveller also added afterwards stays",
			after: func(t *testing.T, repo Repository, user, _ uuid.UUID) {
				_, _, err := repo.RecordVisit(ctx, user, cityOnly(nextDay))
				require.NoError(t, err)
			},
			// The check-off was the first visit; without it the first is the
			// one that is left.
			want: &cityRow{count: 1, first: nextDay, last: nextDay},
		},
		{
			name: "another place visited there later keeps the city, from that visit on",
			after: func(t *testing.T, repo Repository, user, trip uuid.UUID) {
				_, id, err := repo.RecordVisit(ctx, user, VisitInput{
					CityName: "Porto", Latitude: 41.14, Longitude: -8.61, POIID: uuid.NewString(), TripID: &trip, VisitedAt: nextDay,
				})
				require.NoError(t, err)
				require.NotNil(t, id)
			},
			want: &cityRow{count: 1, first: nextDay, last: nextDay},
		},
		{
			name: "visits either side leave the dates alone",
			before: func(t *testing.T, repo Repository, user, _ uuid.UUID) {
				_, _, err := repo.RecordVisit(ctx, user, cityOnly(lastWeek))
				require.NoError(t, err)
			},
			after: func(t *testing.T, repo Repository, user, _ uuid.UUID) {
				_, _, err := repo.RecordVisit(ctx, user, cityOnly(nextDay))
				require.NoError(t, err)
			},
			want: &cityRow{count: 2, first: lastWeek, last: nextDay},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, pool := newTestRepo(t, stopVisitNoon)
			user := seedTraveller(t, pool)
			trip := seedStopTrip(t, pool, user)
			stop, poi := doneStop(t, pool, trip), uuid.NewString()
			if tt.before != nil {
				tt.before(t, repo, user, trip)
			}
			res, err := repo.RecordStopVisit(ctx, user, stopVisit(trip, stop, poi, stopVisitNoon))
			require.NoError(t, err)
			require.NotNil(t, res.VisitID)
			if tt.after != nil {
				tt.after(t, repo, user, trip)
			}

			reopen(t, pool, stop)
			gone, err := repo.DeleteStopVisit(ctx, user, stop)
			require.NoError(t, err)
			require.True(t, gone.Deleted)

			got, ok := portoRow(t, pool, user)
			if tt.want == nil {
				require.False(t, ok, "the city is still on the globe with %d visits", got.count)
				return
			}
			require.True(t, ok, "the city was removed")
			assert.Equal(t, tt.want.count, got.count, "visit_count")
			assert.True(t, tt.want.first.Equal(got.first), "first_visit_at = %v, want %v", got.first.UTC(), tt.want.first)
			assert.True(t, tt.want.last.Equal(got.last), "last_visit_at = %v, want %v", got.last.UTC(), tt.want.last)

			// A second removal has nothing to take back.
			_, err = repo.DeleteStopVisit(ctx, user, stop)
			require.NoError(t, err)
			again, _ := portoRow(t, pool, user)
			assert.Equal(t, tt.want.count, again.count, "a removal with nothing to remove lowered the city")
		})
	}
}

// A check-off that wrote nothing raised nothing, so taking it back lowers
// nothing; and ticking, reopening and ticking again counts once.
func TestDeleteStopVisit_LowersOnlyWhatTheCheckOffRaised(t *testing.T) {
	ctx := context.Background()
	repo, pool := newTestRepo(t, stopVisitNoon)
	user := seedTraveller(t, pool)
	trip := seedStopTrip(t, pool, user)
	stop, poi := doneStop(t, pool, trip), uuid.NewString()

	// The traveller logged the place themselves this morning.
	_, id, err := repo.RecordVisit(ctx, user, VisitInput{
		CityName: "Porto", Latitude: 41.1496, Longitude: -8.6070, POIID: poi, TripID: &trip, VisitedAt: stopVisitNoon.Add(-2 * time.Hour),
	})
	require.NoError(t, err)
	require.NotNil(t, id)
	res, err := repo.RecordStopVisit(ctx, user, stopVisit(trip, stop, poi, stopVisitNoon))
	require.NoError(t, err)
	require.True(t, res.Held)
	require.Nil(t, res.VisitID)
	reopen(t, pool, stop)
	gone, err := repo.DeleteStopVisit(ctx, user, stop)
	require.NoError(t, err)
	assert.False(t, gone.Deleted)
	assert.Equal(t, 1, portoCount(t, pool, user), "a city the check-off never raised was lowered")

	// Another stop, another place: three ticks with two undos are one visit.
	stop2, poi2 := doneStop(t, pool, trip), uuid.NewString()
	for i := 0; i < 3; i++ {
		markDone(t, pool, trip, stop2)
		res, err := repo.RecordStopVisit(ctx, user, stopVisit(trip, stop2, poi2, stopVisitNoon.Add(time.Duration(i)*time.Minute)))
		require.NoError(t, err)
		require.NotNil(t, res.VisitID)
		assert.Equal(t, 2, portoCount(t, pool, user), "tick %d", i+1)
		if i < 2 {
			reopen(t, pool, stop2)
			_, err = repo.DeleteStopVisit(ctx, user, stop2)
			require.NoError(t, err)
			assert.Equal(t, 1, portoCount(t, pool, user), "undo %d", i+1)
		}
	}
}

// RecordVisit after a check-off reads the traveller's day from their stored
// zone, worked out here and not by the database; a zone nobody knows is UTC.
func TestRecordVisit_AfterCheckOffUsesTheTravellersDay(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name      string
		zone      string // "" leaves the traveller with no stored zone at all
		later     time.Duration
		wantAdded bool
	}{
		{"no stored zone, same UTC day", "", -6 * time.Hour, false},
		{"no stored zone, next UTC day", "", 13 * time.Hour, true},
		{"unknown zone is UTC", "Mars/Olympus", -6 * time.Hour, false},
		// Noon UTC is 05:00 in Los Angeles; six hours before is the evening before.
		{"Los Angeles, the evening before", "America/Los_Angeles", -6 * time.Hour, true},
		{"Los Angeles, that evening (next UTC day)", "America/Los_Angeles", 13 * time.Hour, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, pool := newTestRepo(t, stopVisitNoon)
			user := seedTraveller(t, pool)
			trip := seedStopTrip(t, pool, user)
			if tt.zone != "" {
				_, err := pool.Exec(ctx, `INSERT INTO user_progress (user_id, timezone) VALUES ($1, $2)`, user, tt.zone)
				require.NoError(t, err)
			}
			stop, poi := doneStop(t, pool, trip), uuid.NewString()
			at := stopVisitNoon
			v := stopVisit(trip, stop, poi, at)
			v.DayStart, v.DayEnd = LocalDay(at, tt.zone)
			_, err := repo.RecordStopVisit(ctx, user, v)
			require.NoError(t, err)

			_, id, err := repo.RecordVisit(ctx, user, VisitInput{
				CityName: "Porto", Latitude: 41.1496, Longitude: -8.6070, POIID: poi, TripID: &trip,
				Source: SourceVisitEvent, VisitedAt: at.Add(tt.later),
			})
			require.NoError(t, err)
			assert.Equal(t, tt.wantAdded, id != nil)
		})
	}
}

// StopVisits is the port the points layer calls: a recorded visit teaches
// taste once, and taking it back unlearns it.
func TestStopVisits_TasteFollowsTheVisit(t *testing.T) {
	ctx := context.Background()
	repo, pool := newTestRepo(t, stopVisitNoon)
	user := seedTraveller(t, pool)
	trip := seedStopTrip(t, pool, user)
	stop, poi := doneStop(t, pool, trip), uuid.NewString()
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

	reopen(t, pool, stop)
	require.NoError(t, visits.Remove(ctx, user, stop))
	require.NoError(t, visits.Remove(ctx, user, stop))
	require.Len(t, taste.forgotten, 1, "one visit taken back, one signal forgotten")
	assert.Equal(t, taste.recorded[0].Metadata[visitKey], taste.forgotten[0])
	assert.Zero(t, visitCount(t, pool, user, poi))

	// A caller that has gone away does not lose the visit.
	markDone(t, pool, trip, stop)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	held, err = visits.Record(cancelled, user, stopVisit(trip, stop, poi, stopVisitNoon.Add(2*time.Minute)))
	require.NoError(t, err)
	assert.True(t, held)
	assert.Equal(t, 1, visitCount(t, pool, user, poi))
}

// MarkStop writes the mark and then the visit, as two steps, so a Done and
// an Open that overlap can finish in either order. Whichever finishes last,
// the visit follows the mark as it stands, not the call that carried it.
func TestStopVisit_FollowsTheMarkAsItStands(t *testing.T) {
	ctx := context.Background()
	repo, pool := newTestRepo(t, stopVisitNoon)
	user := seedTraveller(t, pool)
	trip := seedStopTrip(t, pool, user)

	t.Run("a late Done finds the stop reopened and records nothing", func(t *testing.T) {
		stop, poi := doneStop(t, pool, trip), uuid.NewString()
		reopen(t, pool, stop)
		res, err := repo.RecordStopVisit(ctx, user, stopVisit(trip, stop, poi, stopVisitNoon))
		require.NoError(t, err)
		assert.False(t, res.Held)
		assert.Nil(t, res.VisitID)
		assert.Zero(t, visitCount(t, pool, user, poi), "an open stop has a visit")
		assert.Zero(t, portoCount(t, pool, user), "an open stop counted towards its city")
	})
	t.Run("a stop skipped is not a visit either", func(t *testing.T) {
		stop, poi := doneStop(t, pool, trip), uuid.NewString()
		_, err := pool.Exec(ctx, `UPDATE trip_stop_marks SET status = 3 WHERE stop_id = $1`, stop)
		require.NoError(t, err)
		res, err := repo.RecordStopVisit(ctx, user, stopVisit(trip, stop, poi, stopVisitNoon))
		require.NoError(t, err)
		assert.False(t, res.Held)
		assert.Zero(t, visitCount(t, pool, user, poi))
	})
	t.Run("a late Open finds the stop done again and keeps the visit", func(t *testing.T) {
		stop, poi := doneStop(t, pool, trip), uuid.NewString()
		res, err := repo.RecordStopVisit(ctx, user, stopVisit(trip, stop, poi, stopVisitNoon))
		require.NoError(t, err)
		require.NotNil(t, res.VisitID)
		gone, err := repo.DeleteStopVisit(ctx, user, stop)
		require.NoError(t, err)
		assert.False(t, gone.Deleted)
		assert.Equal(t, 1, visitCount(t, pool, user, poi), "a done stop lost its visit")
		assert.Equal(t, 1, portoCount(t, pool, user))
	})
}

// The three writers of a traveller's visits take one lock each, so that what
// they read (the mark, the visits held, the city row) is still true when they
// write. Each waits while another holds it, and no other traveller does.
func TestStopVisit_WritersTakeTheTravellersLock(t *testing.T) {
	ctx := context.Background()
	repo, pool := newTestRepo(t, stopVisitNoon)
	user := seedTraveller(t, pool)
	trip := seedStopTrip(t, pool, user)
	other := seedTraveller(t, pool)

	writers := []struct {
		name string
		call func(u uuid.UUID) error
	}{
		{"RecordVisit", func(u uuid.UUID) error {
			_, _, err := repo.RecordVisit(ctx, u, VisitInput{CityName: "Porto", Latitude: 41.1496, Longitude: -8.6070, VisitedAt: stopVisitNoon})
			return err
		}},
		{"RecordStopVisit", func(u uuid.UUID) error {
			_, err := repo.RecordStopVisit(ctx, u, stopVisit(trip, doneStop(t, pool, trip), uuid.NewString(), stopVisitNoon))
			return err
		}},
		{"DeleteStopVisit", func(u uuid.UUID) error {
			_, err := repo.DeleteStopVisit(ctx, u, uuid.New())
			return err
		}},
	}
	for _, w := range writers {
		t.Run(w.name, func(t *testing.T) {
			holder, err := pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = holder.Rollback(ctx) }()
			require.NoError(t, lockTraveller(ctx, holder, user))

			require.NoError(t, w.call(other), "another traveller was held up")

			done := make(chan error, 1)
			go func() { done <- w.call(user) }()
			select {
			case err := <-done:
				t.Fatalf("finished while the lock was held (err = %v)", err)
			case <-time.After(300 * time.Millisecond):
			}
			require.NoError(t, holder.Commit(ctx))
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("still waiting after the lock was released")
			}
		})
	}
}

// Two reopens at once take one visit back once: the city is lowered once and
// goes with its only visit.
func TestDeleteStopVisit_TwoReopensAtOnce(t *testing.T) {
	ctx := context.Background()
	repo, pool := newTestRepo(t, stopVisitNoon)
	user := seedTraveller(t, pool)
	trip := seedStopTrip(t, pool, user)
	_, _, err := repo.RecordVisit(ctx, user, VisitInput{CityName: "Porto", Latitude: 41.1496, Longitude: -8.6070, VisitedAt: stopVisitNoon.AddDate(0, 0, -7)})
	require.NoError(t, err)
	stop, poi := doneStop(t, pool, trip), uuid.NewString()
	_, err = repo.RecordStopVisit(ctx, user, stopVisit(trip, stop, poi, stopVisitNoon))
	require.NoError(t, err)
	require.Equal(t, 2, portoCount(t, pool, user))

	reopen(t, pool, stop)
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		deleted int
	)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gone, err := repo.DeleteStopVisit(ctx, user, stop)
			if assert.NoError(t, err) && gone.Deleted {
				mu.Lock()
				deleted++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, 1, deleted)
	assert.Zero(t, visitCount(t, pool, user, poi))
	assert.Equal(t, 1, portoCount(t, pool, user), "the city was lowered more than once")
}
