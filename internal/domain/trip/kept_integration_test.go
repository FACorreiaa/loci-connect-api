//go:build integration

package trip

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func keptRepo() TrackingRepository {
	return NewRepository(testTripDB, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func newDraft(t *testing.T, repo Repository, uid uuid.UUID) *Trip {
	t.Helper()
	tr, err := repo.SaveTrip(context.Background(), &Trip{
		UserID: uid, CityName: "Porto", Title: "Porto", ChangeSource: "chat",
		Days: []TripDay{{DayNumber: 1, Stops: []TripStop{{Name: "Ribeira"}}}},
	}, 0)
	require.NoError(t, err)
	require.Nil(t, tr.SavedAt)
	return tr
}

func TestNewTripIsKeptUnlessChat(t *testing.T) {
	repo := keptRepo()
	uid := newTripUser(t, "kept-new-"+uuid.NewString()+"@loci.test")
	kept, err := repo.SaveTrip(context.Background(), &Trip{UserID: uid, CityName: "Porto", Title: "Porto"}, 0)
	require.NoError(t, err)
	assert.NotNil(t, kept.SavedAt)
	newDraft(t, repo, uid)
}

func TestEditKeepsDraft(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "kept-edit-"+uuid.NewString()+"@loci.test")
	d := newDraft(t, repo, uid)
	d.ChangeSource = "editor"
	k, err := repo.SaveTrip(ctx, d, d.Version)
	require.NoError(t, err)
	require.NotNil(t, k.SavedAt)
	first := *k.SavedAt
	k.ChangeSource = ""
	k2, err := repo.SaveTrip(ctx, k, k.Version)
	require.NoError(t, err)
	require.NotNil(t, k2.SavedAt)
	assert.True(t, first.Equal(*k2.SavedAt))
}

func TestChatResaveStaysDraft(t *testing.T) {
	repo := keptRepo()
	uid := newTripUser(t, "kept-chat-"+uuid.NewString()+"@loci.test")
	d := newDraft(t, repo, uid)
	d.ChangeSource = "chat"
	d2, err := repo.SaveTrip(context.Background(), d, d.Version)
	require.NoError(t, err)
	assert.Nil(t, d2.SavedAt)
}

func TestUserNoteRoundTrips(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "kept-note-"+uuid.NewString()+"@loci.test")
	tr, err := repo.SaveTrip(ctx, &Trip{
		UserID: uid, CityName: "Porto", Title: "Porto", ChangeSource: "note",
		Days: []TripDay{{DayNumber: 1, Stops: []TripStop{{Name: "Ribeira", UserNote: "book ahead"}}}},
	}, 0)
	require.NoError(t, err)
	got, err := repo.GetTrip(ctx, tr.ID, uid)
	require.NoError(t, err)
	assert.Equal(t, "book ahead", got.Days[0].Stops[0].UserNote)
}

func TestPlanWriteKeepsDraft(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	plans := NewPlanRepository(testTripDB, slog.New(slog.NewTextHandler(io.Discard, nil)))
	uid := newTripUser(t, "kept-plan-"+uuid.NewString()+"@loci.test")
	d := newDraft(t, repo, uid)
	require.NoError(t, upsertStay(d, TripStay{CityName: "Porto", Name: "Hotel"}))
	saved, err := plans.SavePlan(ctx, d, d.Version)
	require.NoError(t, err)
	assert.NotNil(t, saved.SavedAt)
}

func TestShareKeepsDraft(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo := keptRepo()
	uid := newTripUser(t, "kept-share-"+uuid.NewString()+"@loci.test")
	d := newDraft(t, repo, uid)
	got, err := NewSharingRepository(testTripDB, log).SetVisibility(ctx, d.ID, uid, VisibilityLink, false, "code"+uuid.NewString()[:8])
	require.NoError(t, err)
	assert.NotNil(t, got.SavedAt)

	d2 := newDraft(t, repo, uid)
	got2, err := repo.SetShare(ctx, d2.ID, uid, true, "c"+uuid.NewString()[:8])
	require.NoError(t, err)
	assert.NotNil(t, got2.SavedAt)

	d3 := newDraft(t, repo, uid)
	got3, err := NewSharingRepository(testTripDB, log).SetVisibility(ctx, d3.ID, uid, VisibilityPrivate, false, "x")
	require.NoError(t, err)
	assert.Nil(t, got3.SavedAt, "staying private is not a keep")
}

func TestOldClientSaveKeepsUserNote(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "kept-old-"+uuid.NewString()+"@loci.test")
	tr, err := repo.SaveTrip(ctx, &Trip{
		UserID: uid, CityName: "Porto", Title: "Porto",
		Days: []TripDay{{DayNumber: 1, Stops: []TripStop{{Name: "Ribeira"}}}},
	}, 0)
	require.NoError(t, err)
	tr.Days[0].Stops[0].UserNote = "bring cash"
	tr.ChangeSource = "note"
	tr, err = repo.SaveTrip(ctx, tr, tr.Version)
	require.NoError(t, err)

	tr.Days[0].Stops[0].UserNote = ""
	tr.ChangeSource = ""
	_, err = repo.SaveTrip(ctx, tr, tr.Version)
	require.NoError(t, err)
	got, err := repo.GetTrip(ctx, tr.ID, uid)
	require.NoError(t, err)
	assert.Equal(t, "bring cash", got.Days[0].Stops[0].UserNote)
}

func TestSaveDeletedTripNotFound(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	plans := NewPlanRepository(testTripDB, slog.New(slog.NewTextHandler(io.Discard, nil)))
	uid := newTripUser(t, "kept-del-"+uuid.NewString()+"@loci.test")
	tr := newDraft(t, repo, uid)
	_, err := testTripDB.Exec(ctx, `UPDATE trips SET deleted_at = NOW() WHERE id = $1`, tr.ID)
	require.NoError(t, err)
	_, err = repo.SaveTrip(ctx, tr, tr.Version)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = plans.SavePlan(ctx, tr, tr.Version)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestSnapshotMetaAndPrune(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "kept-snap-"+uuid.NewString()+"@loci.test")
	tr := newDraft(t, repo, uid)
	actor := uid
	for i := 0; i < 54; i++ {
		tr.ChangeSource, tr.ChangeSummary, tr.ActorID = "editor", "edit", &actor
		var err error
		tr, err = repo.SaveTrip(ctx, tr, tr.Version)
		require.NoError(t, err)
	}
	var n int
	require.NoError(t, testTripDB.QueryRow(ctx, `SELECT count(*) FROM trip_snapshots WHERE trip_id=$1`, tr.ID).Scan(&n))
	assert.Equal(t, 50, n)
	var src, sum string
	var act *uuid.UUID
	require.NoError(t, testTripDB.QueryRow(ctx,
		`SELECT source, summary, actor_id FROM trip_snapshots WHERE trip_id=$1 ORDER BY version DESC LIMIT 1`, tr.ID).Scan(&src, &sum, &act))
	assert.Equal(t, "editor", src)
	assert.Equal(t, "edit", sum)
	require.NotNil(t, act)
	assert.Equal(t, actor, *act)
}

func TestCopyTripDropsOwnersUserNotes(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	owner := newTripUser(t, "kept-copy-o-"+uuid.NewString()+"@loci.test")
	viewer := newTripUser(t, "kept-copy-v-"+uuid.NewString()+"@loci.test")
	src, err := repo.SaveTrip(ctx, &Trip{
		UserID: owner, CityName: "Porto", Title: "Porto", ChangeSource: "note",
		Days: []TripDay{{DayNumber: 1, Stops: []TripStop{{Name: "Ribeira", UserNote: "secret"}}}},
	}, 0)
	require.NoError(t, err)
	src.ShareDetails = true // even with details shared, user notes stay private

	saved, err := repo.SaveTrip(ctx, copyOf(src, viewer), 0)
	require.NoError(t, err)
	got, err := repo.GetTrip(ctx, saved.ID, viewer)
	require.NoError(t, err)
	assert.Equal(t, "", got.Days[0].Stops[0].UserNote)

	own, err := repo.SaveTrip(ctx, copyOf(src, owner), 0)
	require.NoError(t, err)
	got, err = repo.GetTrip(ctx, own.ID, owner)
	require.NoError(t, err)
	assert.Equal(t, "secret", got.Days[0].Stops[0].UserNote)
}

func TestBackfillKeepsWalkedTrip(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "kept-bf-"+uuid.NewString()+"@loci.test")
	mk := func() *Trip {
		sid := uuid.NewString()
		tr, err := repo.SaveTrip(ctx, &Trip{
			UserID: uid, CityName: "Porto", Title: "Porto", ChangeSource: "chat", SourceSessionID: &sid,
			Days: []TripDay{{DayNumber: 1, Stops: []TripStop{{Name: "Ribeira"}}}},
		}, 0)
		require.NoError(t, err)
		require.Nil(t, tr.SavedAt)
		return tr
	}
	untouched, marked, finished := mk(), mk(), mk()
	_, err := testTripDB.Exec(ctx, `INSERT INTO trip_stop_marks (stop_id, trip_id, status) VALUES ($1, $2, 2)`,
		marked.Days[0].Stops[0].ID, marked.ID)
	require.NoError(t, err)
	_, err = testTripDB.Exec(ctx, `UPDATE trip_days SET completed_at = NOW() WHERE trip_id = $1`, finished.ID)
	require.NoError(t, err)

	raw, err := os.ReadFile("../../../pkg/db/migrations/0142_trip_kept_backfill.up.sql")
	require.NoError(t, err)
	sql := string(raw)
	sql = sql[strings.Index(sql, "UPDATE trips"):strings.Index(sql, "-- +goose StatementEnd")]
	_, err = testTripDB.Exec(ctx, sql)
	require.NoError(t, err)

	saved := func(id uuid.UUID) bool {
		var ok bool
		require.NoError(t, testTripDB.QueryRow(ctx, `SELECT saved_at IS NOT NULL FROM trips WHERE id = $1`, id).Scan(&ok))
		return ok
	}
	assert.False(t, saved(untouched.ID), "untouched chat draft stays a draft")
	assert.True(t, saved(marked.ID), "trip with a stop mark is kept")
	assert.True(t, saved(finished.ID), "trip with a finished day is kept")
}

// A deleted trip takes no writes: sharing it, link-sharing it or changing its
// planning rules answers NotFound and changes nothing, so a restore brings it
// back exactly as it was deleted, private and still a draft.
func TestDeletedTripTakesNoSharingWrites(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo := keptRepo()
	members := NewMembersRepository(testTripDB, log)
	uid := newTripUser(t, "kept-delwrite-"+uuid.NewString()+"@loci.test")
	d := newDraft(t, repo, uid)
	mayBefore, err := members.CoPlannersMayApply(ctx, d.ID)
	require.NoError(t, err)

	require.NoError(t, repo.SoftDelete(ctx, d.ID, uid))

	_, err = NewSharingRepository(testTripDB, log).SetVisibility(ctx, d.ID, uid, VisibilityLink, true, "c"+uuid.NewString()[:8])
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = repo.SetShare(ctx, d.ID, uid, true, "s"+uuid.NewString()[:8])
	assert.ErrorIs(t, err, ErrNotFound)
	assert.ErrorIs(t, members.SetCoPlannersMayApply(ctx, d.ID, !mayBefore), ErrNotFound)

	got, err := repo.RestoreDeleted(ctx, d.ID, uid)
	require.NoError(t, err)
	assert.Equal(t, VisibilityPrivate, got.Visibility, "a write to the deleted trip shared it")
	assert.False(t, got.ShareDetails)
	assert.False(t, got.IsPublic)
	assert.Nil(t, got.ShareCode)
	assert.Nil(t, got.SavedAt, "a write to the deleted trip kept it")
	mayAfter, err := members.CoPlannersMayApply(ctx, d.ID)
	require.NoError(t, err)
	assert.Equal(t, mayBefore, mayAfter, "a write to the deleted trip changed its planning rules")
}
