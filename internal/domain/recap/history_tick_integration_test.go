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

// A history tick (trip_stop_marks.via = 2) is a place seen before, not a
// walk: no recap reader may take it for a visit, dated at the tick.

// historyTick adds a stop to day dayNumber of trip, at a place nothing else
// on the trip names, and ticks it from history at markedAt.
func historyTick(t *testing.T, trip uuid.UUID, dayNumber int, markedAt time.Time) uuid.UUID {
	t.Helper()
	var day uuid.UUID
	require.NoError(t, testDB.QueryRow(context.Background(),
		`SELECT id FROM trip_days WHERE trip_id = $1 AND day_number = $2`, trip, dayNumber).Scan(&day))
	stop := uuid.New()
	exec(t, `INSERT INTO trip_stops (id, day_id, poi_id, name, order_index) VALUES ($1, $2, $3, 'Seen before', 9)`,
		stop, day, "seen-"+stop.String())
	exec(t, `INSERT INTO trip_stop_marks (stop_id, trip_id, status, via, marked_at) VALUES ($1, $2, 2, 2, $3)`,
		stop, trip, markedAt)
	return stop
}

func placeNames(ps []Place) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.Name)
	}
	return out
}

func TestTripFactsIgnoreAHistoryTick(t *testing.T) {
	ctx := context.Background()
	repo := NewRepository(testDB)
	end := midnightUTC(time.Now().AddDate(0, 0, -2))
	s := seedTrip(t, end)
	historyTick(t, s.trip, 2, end.AddDate(0, 0, -3).Add(12*time.Hour))

	f, err := repo.LoadTripFacts(ctx, s.user, s.trip, end.AddDate(0, 0, -4), end)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"Miradouro", "Jerónimos"}, placeNames(f.Places), "a history tick is no place of the trip")
	assert.Equal(t, 3, f.StopsDone, "but it still counts as done")
}

func TestYearFactsIgnoreAHistoryTick(t *testing.T) {
	ctx := context.Background()
	repo := NewRepository(testDB)
	s, lisbon := seedYear(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	historyTick(t, s.trip, 2, time.Date(2026, 10, 12, 18, 0, 0, 0, time.UTC))

	f, err := repo.LoadYearFacts(ctx, s.user, 2026, now)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"Miradouro", "Jerónimos"}, placeNames(f.Places), "a history tick is no place of the year")
	for _, c := range f.Cities {
		if c.Name == lisbon {
			assert.Equal(t, 2, c.Places)
		}
	}
}

// seedHistoryTrip is a one-day trip that ended two days ago, finished only
// from history: both stops ticked as seen before, the day and the trip
// stamped.
func seedHistoryTrip(t *testing.T) (user, trip uuid.UUID, stops [2]uuid.UUID) {
	t.Helper()
	user, trip = uuid.New(), uuid.New()
	end := midnightUTC(time.Now().AddDate(0, 0, -2))
	exec(t, `INSERT INTO users (id, email) VALUES ($1, $2)`, user, "recap-"+user.String()+"@example.com")
	exec(t, `INSERT INTO user_progress (user_id, timezone) VALUES ($1, 'UTC')`, user)
	exec(t, `INSERT INTO trips (id, user_id, city_name, title, start_date, end_date, finished_at)
		VALUES ($1, $2, 'Porto', 'Seen it all', $3, $3, NOW() - INTERVAL '1 hour')`, trip, user, end)
	day := uuid.New()
	exec(t, `INSERT INTO trip_days (id, trip_id, day_number, date, city_name, completed_at)
		VALUES ($1, $2, 1, $3, 'Porto', NOW() - INTERVAL '1 hour')`, day, trip, end.Add(9*time.Hour))
	for i := range stops {
		stops[i] = uuid.New()
		exec(t, `INSERT INTO trip_stops (id, day_id, poi_id, name, order_index) VALUES ($1, $2, $3, 'Old haunt', $4)`,
			stops[i], day, "haunt-"+stops[i].String(), i)
		exec(t, `INSERT INTO trip_stop_marks (stop_id, trip_id, status, via, marked_at)
			VALUES ($1, $2, 2, 2, NOW() - INTERVAL '1 hour')`, stops[i], trip)
	}
	return user, trip, stops
}

func dueNow(t *testing.T, repo Repository, user, trip uuid.UUID) bool {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	cands, err := repo.Candidates(ctx, now.AddDate(0, 0, -(LookbackDays+1)), now.AddDate(0, 0, 1), 1000)
	require.NoError(t, err)
	found := false
	for _, c := range cands {
		if c.TripID == trip {
			found = true
			_, _, due := c.Due(now)
			require.Equal(t, c, mustTripCandidate(t, repo, user, trip), "both reads agree")
			return due
		}
	}
	require.True(t, found, "the trip is a candidate")
	return false
}

func mustTripCandidate(t *testing.T, repo Repository, user, trip uuid.UUID) Candidate {
	t.Helper()
	c, err := repo.TripCandidate(context.Background(), user, trip)
	require.NoError(t, err)
	return c
}

// A trip finished only from history is not recap-due, whatever its dates
// say; one walked stop makes it due.
func TestAHistoryOnlyTripIsNotQueued(t *testing.T) {
	repo := NewRepository(testDB)
	user, trip, stops := seedHistoryTrip(t)

	assert.False(t, dueNow(t, repo, user, trip), "finished only from history")

	exec(t, `UPDATE trip_stop_marks SET via = 1, visited_on = CURRENT_DATE WHERE stop_id = $1`, stops[0])
	assert.True(t, dueNow(t, repo, user, trip), "one stop walked")
}

// A built recap is requeued by a walk, not by a history tick nor by the day
// a history tick stamps.
func TestRequeueIgnoresHistoryTicks(t *testing.T) {
	ctx := context.Background()
	repo := NewRepository(testDB)
	now := time.Now()
	since := now.AddDate(0, 0, -(LookbackDays + 1))
	requeued := func(user uuid.UUID, id uuid.UUID) bool {
		t.Helper()
		_, err := repo.Requeue(ctx, since, 1000)
		require.NoError(t, err)
		got, err := repo.ByID(ctx, user, id)
		require.NoError(t, err)
		return got.Status == StatusPending
	}

	// A walked trip: a tick from history after the build does not requeue it.
	end := midnightUTC(now.AddDate(0, 0, -2))
	s := seedTrip(t, end)
	row, err := repo.UpsertTrip(ctx, s.user, s.trip, end.AddDate(0, 0, -4), end, StatusIneligible, nil, ReasonNoActivity)
	require.NoError(t, err)
	historyTick(t, s.trip, 2, time.Now().Add(time.Minute))
	assert.False(t, requeued(s.user, row.ID), "a history tick is no activity")

	// A trip finished only from history: neither the tick nor the day it
	// stamps requeues it, and a walk does.
	user, trip, stops := seedHistoryTrip(t)
	row, err = repo.UpsertTrip(ctx, user, trip, end, end, StatusIneligible, nil, ReasonNoActivity)
	require.NoError(t, err)
	exec(t, `UPDATE trip_stop_marks SET marked_at = NOW() + INTERVAL '1 minute' WHERE trip_id = $1`, trip)
	exec(t, `UPDATE trip_days SET completed_at = NOW() + INTERVAL '1 minute' WHERE trip_id = $1`, trip)
	assert.False(t, requeued(user, row.ID), "the day a history tick stamped is no activity")

	exec(t, `UPDATE trip_stop_marks SET via = 1, visited_on = CURRENT_DATE WHERE stop_id = $1`, stops[0])
	assert.True(t, requeued(user, row.ID), "a walk is")
}
