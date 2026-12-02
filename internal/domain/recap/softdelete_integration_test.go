//go:build integration

package recap

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A soft-deleted trip's recap is not served: not by its public link, not in
// the owner's list, not by trip, and no "recap ready" push is sent for it.
func TestDeletedTripRecapIsHidden(t *testing.T) {
	ctx := context.Background()
	repo := NewRepository(testDB)
	now := time.Now()
	s := seedTrip(t, now.AddDate(0, 0, -10))
	start, stop := now.AddDate(0, 0, -14), now.AddDate(0, 0, -10)

	row, err := repo.UpsertTrip(ctx, s.user, s.trip, start, stop, StatusReady, []byte(`{}`), "")
	require.NoError(t, err)
	exec(t, `UPDATE recaps SET notified_at = NULL WHERE id = $1`, row.ID)
	code, err := repo.Share(ctx, s.user, row.ID, "del-"+row.ID.String()[:8])
	require.NoError(t, err)

	hasNotice := func() bool {
		notices, err := repo.Unnotified(ctx, 100000)
		require.NoError(t, err)
		for _, n := range notices {
			if n.RecapID == row.ID {
				return true
			}
		}
		return false
	}
	listed := func() bool {
		rows, err := repo.List(ctx, s.user, 50, time.Time{})
		require.NoError(t, err)
		for _, r := range rows {
			if r.ID == row.ID {
				return true
			}
		}
		return false
	}
	// Visible before the delete.
	_, err = repo.ByShareCode(ctx, code, false)
	require.NoError(t, err)
	_, err = repo.ByTrip(ctx, s.user, s.trip)
	require.NoError(t, err)
	require.True(t, listed())
	require.True(t, hasNotice())

	exec(t, `UPDATE trips SET deleted_at = NOW() WHERE id = $1`, s.trip)

	_, err = repo.ByShareCode(ctx, code, false)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = repo.ByShareCode(ctx, code, true)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = repo.ByTrip(ctx, s.user, s.trip)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = repo.ByID(ctx, s.user, row.ID)
	assert.ErrorIs(t, err, ErrNotFound)
	assert.False(t, listed())
	assert.False(t, hasNotice())

	// Restored: back again.
	exec(t, `UPDATE trips SET deleted_at = NULL WHERE id = $1`, s.trip)
	_, err = repo.ByShareCode(ctx, code, false)
	assert.NoError(t, err)
}
