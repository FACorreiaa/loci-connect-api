//go:build integration

package achievements

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
)

// Migration 0149 grants the trip achievements already earned, quietly: as a
// backfill, with no push and no feed post.
func TestMigration0149BackfillsTripAchievementsQuietly(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	ctx := context.Background()
	raw, err := os.ReadFile("../../../pkg/db/migrations/0149_trip_progress.up.sql")
	require.NoError(t, err)
	up, down, ok := strings.Cut(string(raw), "-- +goose Down")
	require.True(t, ok, "no Down section")
	columnsPresent := func() int {
		t.Helper()
		var n int
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM information_schema.columns
			WHERE (table_name = 'trips' AND column_name = 'finished_at')
			   OR (table_name = 'trip_stop_marks' AND column_name IN ('via', 'visited_on'))
			   OR (table_name = 'user_achievements' AND column_name = 'trip_id')`).Scan(&n))
		return n
	}
	// A failed assertion must not leave the shared database without the schema.
	t.Cleanup(func() {
		if columnsPresent() < 4 {
			if _, err := pool.Exec(ctx, up); err != nil {
				t.Errorf("restore up: %v", err)
			}
		}
	})
	run(t, pool, down)

	// seed makes a trip of five stops, two walked on 1 October and three on 9
	// October, its one day stamped when finished.
	seed := func(u uuid.UUID, finished bool) {
		t.Helper()
		trip, day := tripWithStops(t, pool, u, 5, true)
		if finished {
			run(t, pool, `UPDATE trip_days SET completed_at = '2026-10-09 18:00Z' WHERE id = $1`, day)
		}
		run(t, pool, `
			UPDATE trip_stop_marks m SET marked_at = CASE WHEN s.order_index < 2
			    THEN '2026-10-01 12:00Z'::timestamptz ELSE '2026-10-09 12:00Z'::timestamptz END
			FROM trip_stops s WHERE s.id = m.stop_id AND m.trip_id = $1`, trip)
	}
	walker := newUser(t, pool)
	seed(walker, true)
	other := newUser(t, pool)
	seed(other, false)

	run(t, pool, up)

	type row struct {
		ID     string
		Tier   int16
		Source string
		Trip   bool
		Seen   bool
	}
	rowsOf := func(u uuid.UUID) []row {
		t.Helper()
		rows, err := pool.Query(ctx, `
			SELECT achievement_id, tier, source, trip_id IS NOT NULL, seen_at IS NOT NULL
			FROM user_achievements WHERE user_id = $1 ORDER BY achievement_id`, u)
		require.NoError(t, err)
		defer rows.Close()
		var out []row
		for rows.Next() {
			var r row
			require.NoError(t, rows.Scan(&r.ID, &r.Tier, &r.Source, &r.Trip, &r.Seen))
			out = append(out, r)
		}
		require.NoError(t, rows.Err())
		return out
	}
	assert.Equal(t, []row{
		{ID: "completionist", Tier: 1, Source: "backfill"},
		{ID: "unfinished-business", Tier: 0, Source: "backfill"},
	}, rowsOf(walker))
	assert.Empty(t, rowsOf(other), "an unfinished trip earns nothing")

	p := &pushes{}
	f := &feedPosts{}
	s := NewService(NewRepository(pool), p, nil, nil, true).WithFeed(f).WithTripProgress(true)
	s.now = func() time.Time { return noon }
	list, err := s.List(ctx, walker, walker)
	require.NoError(t, err)
	assert.Equal(t, int32(2), list.GetUnseenBackfillCount())
	got, err := s.Evaluate(ctx, walker)
	require.NoError(t, err)
	assert.Nil(t, got)
	assert.Empty(t, p.titles, "the backfill pushed")
	assert.Empty(t, f.posts, "the backfill reached the feed")
}
