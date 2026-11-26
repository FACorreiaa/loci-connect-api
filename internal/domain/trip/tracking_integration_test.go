//go:build integration

package trip

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ids(ts []*Trip) []uuid.UUID {
	out := make([]uuid.UUID, len(ts))
	for i, t := range ts {
		out[i] = t.ID
	}
	return out
}

func TestListFilters(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "tr-filters-"+uuid.NewString()+"@loci.test")
	kept, err := repo.SaveTrip(ctx, &Trip{UserID: uid, CityName: "Porto", Title: "kept"}, 0)
	require.NoError(t, err)
	draft := newDraft(t, repo, uid)
	gone := newDraft(t, repo, uid)
	require.NoError(t, repo.SoftDelete(ctx, gone.ID, uid))

	all, total, err := repo.ListTripsFiltered(ctx, uid, ListAll, 50, 0)
	require.NoError(t, err)
	assert.Equal(t, 2, total)
	assert.ElementsMatch(t, []uuid.UUID{kept.ID, draft.ID}, ids(all))

	legacy, _, err := repo.ListTrips(ctx, uid, 50, 0)
	require.NoError(t, err)
	assert.Len(t, legacy, 2)

	got, _, err := repo.ListTripsFiltered(ctx, uid, ListKept, 50, 0)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{kept.ID}, ids(got))
	got, _, err = repo.ListTripsFiltered(ctx, uid, ListDrafts, 50, 0)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{draft.ID}, ids(got))
	got, _, err = repo.ListTripsFiltered(ctx, uid, ListDeleted, 50, 0)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{gone.ID}, ids(got))

	// Older than the retention window: no longer listed, not restorable.
	_, err = testTripDB.Exec(ctx, `UPDATE trips SET deleted_at = NOW() - interval '31 days' WHERE id = $1`, gone.ID)
	require.NoError(t, err)
	got, _, err = repo.ListTripsFiltered(ctx, uid, ListDeleted, 50, 0)
	require.NoError(t, err)
	assert.Empty(t, got)
	_, err = repo.RestoreDeleted(ctx, gone.ID, uid)
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestKeptOrderIsSavedAt(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "tr-order-"+uuid.NewString()+"@loci.test")
	a := newDraft(t, repo, uid)
	b := newDraft(t, repo, uid)
	_, err := repo.SetKept(ctx, a.ID, uid, true)
	require.NoError(t, err)
	time.Sleep(10 * time.Millisecond)
	_, err = repo.SetKept(ctx, b.ID, uid, true)
	require.NoError(t, err)
	time.Sleep(10 * time.Millisecond)
	cur, err := repo.GetTrip(ctx, a.ID, uid)
	require.NoError(t, err)
	cur.ChangeSource = "editor"
	cur.Title = "edited"
	_, err = repo.SaveTrip(ctx, cur, cur.Version)
	require.NoError(t, err)

	got, _, err := repo.ListTripsFiltered(ctx, uid, ListKept, 50, 0)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{b.ID, a.ID}, ids(got))
}

func TestSetKeptNoVersionBump(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "tr-setkept-"+uuid.NewString()+"@loci.test")
	d := newDraft(t, repo, uid)
	k, err := repo.SetKept(ctx, d.ID, uid, true)
	require.NoError(t, err)
	assert.Equal(t, d.Version, k.Version)
	assert.NotNil(t, k.SavedAt)
	u, err := repo.SetKept(ctx, d.ID, uid, false)
	require.NoError(t, err)
	assert.Equal(t, d.Version, u.Version)
	assert.Nil(t, u.SavedAt)
	other := newTripUser(t, "tr-setkept2-"+uuid.NewString()+"@loci.test")
	_, err = repo.SetKept(ctx, d.ID, other, true)
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestSoftDeleteAndRestore(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "tr-del-"+uuid.NewString()+"@loci.test")
	other := newTripUser(t, "tr-del2-"+uuid.NewString()+"@loci.test")
	sess := uuid.New().String()
	tr, err := repo.SaveTrip(ctx, &Trip{UserID: uid, CityName: "Porto", Title: "P", SourceSessionID: &sess}, 0)
	require.NoError(t, err)
	sessions := NewSessionTrips(testTripDB, slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, err = sessions.LatestForSession(ctx, uid, uuid.MustParse(sess))
	require.NoError(t, err)

	assert.ErrorIs(t, repo.SoftDelete(ctx, tr.ID, other), ErrNotFound)
	require.NoError(t, repo.SoftDelete(ctx, tr.ID, uid))
	_, err = repo.GetTrip(ctx, tr.ID, uid)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = sessions.LatestForSession(ctx, uid, uuid.MustParse(sess))
	assert.ErrorIs(t, err, ErrNotFound)
	assert.ErrorIs(t, repo.SoftDelete(ctx, tr.ID, uid), ErrNotFound, "already deleted")
	assert.ErrorIs(t, repo.SoftDelete(ctx, tr.ID, other), ErrNotFound)
	_, _, err = repo.ListVersions(ctx, tr.ID, uid, 10, 0)
	assert.ErrorIs(t, err, ErrNotFound, "deleted trip history is not readable")
	_, err = repo.RestoreDeleted(ctx, tr.ID, other)
	assert.ErrorIs(t, err, ErrNotFound)

	back, err := repo.RestoreDeleted(ctx, tr.ID, uid)
	require.NoError(t, err)
	assert.Nil(t, back.DeletedAt)
	_, err = repo.GetTrip(ctx, tr.ID, uid)
	assert.NoError(t, err)
	_, err = repo.RestoreDeleted(ctx, tr.ID, uid)
	assert.ErrorIs(t, err, ErrNotFound, "not deleted")
}

func TestVersions(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "tr-ver-"+uuid.NewString()+"@loci.test")
	other := newTripUser(t, "tr-ver2-"+uuid.NewString()+"@loci.test")
	cur, err := repo.SaveTrip(ctx, &Trip{
		UserID: uid, CityName: "Porto", Title: "v1", ChangeSource: "editor", ChangeSummary: "first",
		Days: []TripDay{{DayNumber: 1, Stops: []TripStop{{Name: "Ribeira"}}}},
	}, 0)
	require.NoError(t, err)
	for _, title := range []string{"v2", "v3"} {
		cur.Title = title
		cur.Days = append(cur.Days, TripDay{DayNumber: int32(len(cur.Days) + 1)})
		cur.ChangeSource = "editor"
		cur, err = repo.SaveTrip(ctx, cur, cur.Version)
		require.NoError(t, err)
	}

	vs, total, err := repo.ListVersions(ctx, cur.ID, uid, 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 3, total)
	require.Len(t, vs, 3)
	assert.Equal(t, []int64{3, 2, 1}, []int64{vs[0].Version, vs[1].Version, vs[2].Version})
	assert.Equal(t, "editor", vs[2].Source)
	assert.Equal(t, "first", vs[2].Summary)
	assert.False(t, vs[2].CreatedAt.IsZero())

	v1, err := repo.GetVersion(ctx, cur.ID, uid, 1)
	require.NoError(t, err)
	require.Len(t, v1.Days, 1)
	assert.Equal(t, "Ribeira", v1.Days[0].Stops[0].Name)
	assert.Equal(t, "v1", v1.Title)

	_, err = repo.GetVersion(ctx, cur.ID, uid, 99)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = repo.GetVersion(ctx, cur.ID, other, 1)
	assert.ErrorIs(t, err, ErrNotFound)
	_, _, err = repo.ListVersions(ctx, cur.ID, other, 10, 0)
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestAddDayMovesEndDate(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "tr-addday-"+uuid.NewString()+"@loci.test")
	d1 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	d2 := d1.AddDate(0, 0, 1)
	saved, err := repo.SaveTrip(ctx, &Trip{
		UserID: uid, CityName: "Porto", Title: "Porto",
		Days: []TripDay{{DayNumber: 1, Date: &d1}, {DayNumber: 2, Date: &d2}},
	}, 0)
	require.NoError(t, err)
	_, err = testTripDB.Exec(ctx, `UPDATE trips SET start_date = $1, end_date = $2 WHERE id = $3`, d1, d2, saved.ID)
	require.NoError(t, err)

	tr, err := repo.GetTrip(ctx, saved.ID, uid)
	require.NoError(t, err)
	_, err = addDay(tr, nil)
	require.NoError(t, err)
	got, err := repo.SaveTrip(ctx, tr, tr.Version)
	require.NoError(t, err)
	require.NotNil(t, got.EndDate)
	assert.Equal(t, "2026-06-03", got.EndDate.Format("2006-01-02"))

	fresh, err := repo.GetTrip(ctx, saved.ID, uid)
	require.NoError(t, err)
	assert.Equal(t, "2026-06-03", fresh.EndDate.Format("2006-01-02"))
	assert.Len(t, fresh.Days, 3)
}
