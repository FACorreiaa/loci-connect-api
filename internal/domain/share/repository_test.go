//go:build integration

package share

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	testsupport.MustPool()
	m.Run()
}

func TestShareRepo_PersistAndIncrement_Integration(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	testsupport.Truncate(t, pool, "shares")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo := NewRepository(pool, logger)
	ctx := context.Background()

	s := &Share{Code: "abc123code", ContentType: 1, ContentID: "poi-1", Title: "Cool Place", Description: "Nice"}
	require.NoError(t, repo.Create(ctx, s))

	// A fresh repo instance (simulating a server restart) still resolves the code.
	repo2 := NewRepository(pool, logger)
	got, err := repo2.GetByCode(ctx, "abc123code")
	require.NoError(t, err)
	assert.Equal(t, "Cool Place", got.Title)
	assert.Equal(t, int32(0), got.ViewCount)

	bumped, err := repo2.IncrementView(ctx, "abc123code")
	require.NoError(t, err)
	assert.Equal(t, int32(1), bumped.ViewCount)

	_, err = repo2.GetByCode(ctx, "does-not-exist")
	require.ErrorIs(t, err, ErrNotFound)
}

// A share of a trip stops resolving when the trip is soft-deleted or purged,
// and no new one can be made for it; other content types are unaffected.
func TestShareRepo_DeletedTrip_Integration(t *testing.T) {
	pool, _ := testsupport.StartPostgres(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo := NewRepository(pool, logger)
	ctx := context.Background()

	uid, tripID := uuid.New(), uuid.New()
	_, err := pool.Exec(ctx, `INSERT INTO users (id, email) VALUES ($1, $2)`, uid, "share-del-"+uid.String()+"@loci.test")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO trips (id, user_id, city_name, title) VALUES ($1, $2, 'Porto', 'Porto')`, tripID, uid)
	require.NoError(t, err)

	code := "trip-" + tripID.String()[:8]
	require.NoError(t, repo.Create(ctx, &Share{Code: code, ContentType: 7, ContentID: tripID.String(), Title: "Porto"}))
	poiCode := "poi-" + tripID.String()[:8]
	require.NoError(t, repo.Create(ctx, &Share{Code: poiCode, ContentType: 1, ContentID: tripID.String(), Title: "A place"}))

	owner := repo.(OwnershipChecker)
	owned, err := owner.OwnsContent(ctx, uid, 7, tripID.String())
	require.NoError(t, err)
	require.True(t, owned)
	_, err = repo.GetByCode(ctx, code)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `UPDATE trips SET deleted_at = NOW() WHERE id = $1`, tripID)
	require.NoError(t, err)

	owned, err = owner.OwnsContent(ctx, uid, 7, tripID.String())
	require.NoError(t, err)
	assert.False(t, owned, "no new link for a deleted trip")
	_, err = repo.GetByCode(ctx, code)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = repo.IncrementView(ctx, code)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = repo.GetByCode(ctx, poiCode)
	assert.NoError(t, err, "other content types are unaffected")

	// Purged: the link stays dead.
	_, err = pool.Exec(ctx, `DELETE FROM trips WHERE id = $1`, tripID)
	require.NoError(t, err)
	_, err = repo.GetByCode(ctx, code)
	assert.ErrorIs(t, err, ErrNotFound)
}
