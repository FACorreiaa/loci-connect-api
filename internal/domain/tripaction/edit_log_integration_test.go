//go:build integration

package tripaction

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestEditLogClaimsOnce(t *testing.T) {
	ctx := context.Background()
	log := NewEditLog(testDB)
	uid, trip := newTestUser(t), uuid.New()

	var claimed atomic.Int32
	var wg sync.WaitGroup
	priors := make(chan *EditRecord, 10)
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			prior, ok, err := log.Claim(ctx, uid, "req-1", trip)
			if err != nil {
				t.Error(err)
				return
			}
			if ok {
				claimed.Add(1)
				return
			}
			priors <- prior
		}()
	}
	wg.Wait()
	close(priors)

	require.EqualValues(t, 1, claimed.Load())
	n := 0
	for prior := range priors {
		n++
		require.NotNil(t, prior)
		require.False(t, prior.Finished)
		require.Equal(t, trip, prior.TripID)
	}
	require.Equal(t, 9, n)
}

func TestEditLogFinishIsReadBack(t *testing.T) {
	ctx := context.Background()
	log := NewEditLog(testDB)
	uid, trip := newTestUser(t), uuid.New()

	_, ok, err := log.Claim(ctx, uid, "req-2", trip)
	require.NoError(t, err)
	require.True(t, ok)

	ids := []uuid.UUID{uuid.New(), uuid.New()}
	require.NoError(t, log.Finish(ctx, uid, "req-2", EditRecord{PriorVersion: 4, AppliedVersion: 5, ProposalIDs: ids}))

	prior, ok, err := log.Claim(ctx, uid, "req-2", trip)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, &EditRecord{TripID: trip, PriorVersion: 4, AppliedVersion: 5, ProposalIDs: ids, Finished: true}, prior)
}

func TestEditLogReleaseAllowsARetry(t *testing.T) {
	ctx := context.Background()
	log := NewEditLog(testDB)
	uid, other, trip := newTestUser(t), newTestUser(t), uuid.New()

	_, ok, err := log.Claim(ctx, uid, "req-3", trip)
	require.NoError(t, err)
	require.True(t, ok)

	// Another user's identical request_id is independent.
	_, ok, err = log.Claim(ctx, other, "req-3", trip)
	require.NoError(t, err)
	require.True(t, ok)

	_, ok, err = log.Claim(ctx, uid, "req-3", trip)
	require.NoError(t, err)
	require.False(t, ok)

	log.Release(ctx, uid, "req-3")
	_, ok, err = log.Claim(ctx, uid, "req-3", trip)
	require.NoError(t, err)
	require.True(t, ok)

	// A row three days old is gone after the next Claim.
	_, err = testDB.Exec(ctx, `INSERT INTO trip_edit_requests (user_id, request_id, trip_id, created_at)
		VALUES ($1, 'req-old', $2, NOW() - INTERVAL '3 days')`, uid, trip)
	require.NoError(t, err)
	_, ok, err = log.Claim(ctx, uid, "req-4", trip)
	require.NoError(t, err)
	require.True(t, ok)
	var n int
	require.NoError(t, testDB.QueryRow(ctx, `SELECT COUNT(*) FROM trip_edit_requests WHERE user_id = $1 AND request_id = 'req-old'`, uid).Scan(&n))
	require.Zero(t, n)
}

// An unfinished claim older than editClaimStale was abandoned (a crash or a
// panic mid-Edit, or a Release that failed): the next Claim takes it over.
// A younger one is still in flight, and a finished one is never taken over.
func TestEditLogTakesOverAnAbandonedClaim(t *testing.T) {
	ctx := context.Background()
	log := NewEditLog(testDB)
	uid, trip, other := newTestUser(t), uuid.New(), uuid.New()
	backdate := func(id string, age time.Duration, finished bool) {
		t.Helper()
		var finishedAt *time.Time
		if finished {
			at := time.Now().Add(-age)
			finishedAt = &at
		}
		_, err := testDB.Exec(ctx, `INSERT INTO trip_edit_requests (user_id, request_id, trip_id, finished_at, created_at)
			VALUES ($1, $2, $3, $4, NOW() - make_interval(secs => $5))`, uid, id, trip, finishedAt, age.Seconds())
		require.NoError(t, err)
	}

	backdate("abandoned", 3*time.Minute, false)
	prior, ok, err := log.Claim(ctx, uid, "abandoned", other)
	require.NoError(t, err)
	require.True(t, ok, "an unfinished claim 3 minutes old is taken over")
	require.Nil(t, prior)
	var tripID uuid.UUID
	var fresh bool
	require.NoError(t, testDB.QueryRow(ctx, `SELECT trip_id, created_at > NOW() - INTERVAL '10 seconds'
		FROM trip_edit_requests WHERE user_id = $1 AND request_id = 'abandoned'`, uid).Scan(&tripID, &fresh))
	require.Equal(t, other, tripID, "the row now belongs to the new attempt")
	require.True(t, fresh, "the claim time moved, so nobody else takes it over")
	_, ok, err = log.Claim(ctx, uid, "abandoned", other)
	require.NoError(t, err)
	require.False(t, ok, "taken over once")

	backdate("running", 30*time.Second, false)
	prior, ok, err = log.Claim(ctx, uid, "running", trip)
	require.NoError(t, err)
	require.False(t, ok, "an unfinished claim 30s old is still in flight")
	require.False(t, prior.Finished)

	backdate("done", 3*time.Minute, true)
	prior, ok, err = log.Claim(ctx, uid, "done", trip)
	require.NoError(t, err)
	require.False(t, ok, "a finished row is never taken over")
	require.True(t, prior.Finished)
}

// Many re-sends racing for one abandoned claim: exactly one takes it over.
func TestEditLogTakesOverOnce(t *testing.T) {
	ctx := context.Background()
	log := NewEditLog(testDB)
	uid, trip := newTestUser(t), uuid.New()
	_, err := testDB.Exec(ctx, `INSERT INTO trip_edit_requests (user_id, request_id, trip_id, created_at)
		VALUES ($1, 'stale', $2, NOW() - INTERVAL '3 minutes')`, uid, trip)
	require.NoError(t, err)

	var claimed atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, ok, err := log.Claim(ctx, uid, "stale", trip)
			if err != nil {
				t.Error(err)
				return
			}
			if ok {
				claimed.Add(1)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 1, claimed.Load())
}
