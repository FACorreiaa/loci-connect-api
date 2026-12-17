//go:build integration

package achievements

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/gamification"
	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
)

// earnedTrips is each of the user's achievements and the trip it is stamped
// with ("" for none).
func earnedTrips(t *testing.T, pool *pgxpool.Pool, u uuid.UUID) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT achievement_id, COALESCE(trip_id::text, '') FROM user_achievements WHERE user_id = $1`, u)
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, trip string
		require.NoError(t, rows.Scan(&id, &trip))
		out[id] = trip
	}
	require.NoError(t, rows.Err())
	return out
}

// A trip achievement is stamped with the trip in the context only when that
// trip earned it itself; one earned by another trip is stamped with none.
// Every other achievement keeps the context's trip.
func TestEvaluateStampsATripAchievementOnTheTripThatEarnedIt(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	s := NewService(NewRepository(pool), nil, nil, nil, true).WithTripProgress(true)
	s.now = func() time.Time { return time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC) }

	// Trip A, walked on 1 and 9 October and finished in January: two visits
	// (Unfinished Business) and 106 days (Slow Burn). The tick lands on B.
	u := newUser(t, pool)
	walkedTrip(t, pool, u, []time.Time{oct(1), oct(9)}, 0, "2027-01-15 12:00Z")
	b, _, _ := walkedTrip(t, pool, u, []time.Time{oct(20)}, 1, "")
	award(t, pool, u, gamification.KindTripCompleted, "trip:"+uuid.NewString(), oct(9))
	_, err := s.Evaluate(gamification.WithTrip(context.Background(), b), u)
	require.NoError(t, err)
	got := earnedTrips(t, pool, u)
	require.Contains(t, got, "unfinished-business")
	require.Contains(t, got, "slow-burn")
	assert.Empty(t, got["unfinished-business"], "earned by trip A, stamped on B")
	assert.Empty(t, got["slow-burn"], "earned by trip A, stamped on B")
	assert.Equal(t, b.String(), got["round-trip"], "any other achievement keeps the context's trip")

	// The same, when the trip in the context is the one that earned them.
	v := newUser(t, pool)
	a, _, _ := walkedTrip(t, pool, v, []time.Time{oct(1), oct(9)}, 0, "2027-01-15 12:00Z")
	_, err = s.Evaluate(gamification.WithTrip(context.Background(), a), v)
	require.NoError(t, err)
	got = earnedTrips(t, pool, v)
	assert.Equal(t, a.String(), got["unfinished-business"])
	assert.Equal(t, a.String(), got["slow-burn"])

	// Completionist on its own trip, and not on another.
	w := newUser(t, pool)
	walkedTrip(t, pool, w, fiveDays(), 0, "2026-10-02 12:00Z")
	other, _, _ := walkedTrip(t, pool, w, []time.Time{oct(3)}, 0, "2026-10-03 12:00Z")
	_, err = s.Evaluate(gamification.WithTrip(context.Background(), other), w)
	require.NoError(t, err)
	got = earnedTrips(t, pool, w)
	require.Contains(t, got, "completionist")
	assert.Empty(t, got["completionist"], "earned by the five-stop trip, stamped on another")
}

// TripEarns is the three trip rules for one trip, at their edges.
func TestTripEarnsOnTheRealSchema(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	repo := NewRepository(pool)
	ctx := context.Background()
	earns := func(u, trip uuid.UUID) map[Counter]bool {
		t.Helper()
		got, err := repo.TripEarns(ctx, u, trip)
		require.NoError(t, err)
		return got
	}
	u := newUser(t, pool)

	four, _, _ := walkedTrip(t, pool, u, []time.Time{oct(1), oct(5)}, 0, "2026-10-06 12:00Z")
	assert.False(t, earns(u, four)[CountComebackTrips], "a gap of four days is one visit")
	five, _, _ := walkedTrip(t, pool, u, []time.Time{oct(1), oct(6)}, 0, "2026-10-07 12:00Z")
	assert.True(t, earns(u, five)[CountComebackTrips], "a gap of five days is a second visit")

	complete, _, stops := walkedTrip(t, pool, u, fiveDays(), 0, "2026-10-02 12:00Z")
	assert.True(t, earns(u, complete)[CountCompleteTrips], "five stops, all walked")
	historyTick(t, pool, stops[0])
	assert.False(t, earns(u, complete)[CountCompleteTrips], "four walked and one from history")
	open, _, _ := walkedTrip(t, pool, u, fiveDays(), 1, "2026-10-02 12:00Z")
	assert.False(t, earns(u, open)[CountCompleteTrips], "a sixth stop open")

	slow, _, _ := walkedTrip(t, pool, u, []time.Time{oct(1)}, 0, "2026-12-30 12:00Z")
	assert.True(t, earns(u, slow)[CountSlowTrips], "90 days")
	nearly, _, _ := walkedTrip(t, pool, u, []time.Time{oct(1)}, 0, "2026-12-29 12:00Z")
	assert.False(t, earns(u, nearly)[CountSlowTrips], "89 days")
	history, _, ticked := walkedTrip(t, pool, u, []time.Time{oct(1)}, 0, "2026-12-30 12:00Z")
	historyTick(t, pool, ticked[0])
	assert.False(t, earns(u, history)[CountSlowTrips], "never walked")

	all, _, _ := walkedTrip(t, pool, u, []time.Time{oct(1), oct(1), oct(9), oct(9), oct(9)}, 0, "2027-01-15 12:00Z")
	assert.Equal(t, map[Counter]bool{CountComebackTrips: true, CountCompleteTrips: true, CountSlowTrips: true}, earns(u, all))
	unfinished, _, _ := walkedTrip(t, pool, u, []time.Time{oct(1), oct(1), oct(9), oct(9), oct(9)}, 0, "")
	assert.Empty(t, trueOnly(earns(u, unfinished)), "not finished")
	assert.Empty(t, trueOnly(earns(newUser(t, pool), all)), "someone else's trip")
	run(t, pool, `UPDATE trips SET deleted_at = NOW() WHERE id = $1`, all)
	assert.Empty(t, trueOnly(earns(u, all)), "soft-deleted")
}

func trueOnly(m map[Counter]bool) map[Counter]bool {
	out := map[Counter]bool{}
	for k, v := range m {
		if v {
			out[k] = true
		}
	}
	return out
}
