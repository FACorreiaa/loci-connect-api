//go:build integration

package trip

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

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

// OnlyChatSaves reads the trip's history, not saved_at: a trip edited while
// kept and then un-kept is a draft again, but not an untouched one.
func TestOnlyChatSaves(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	prov := NewProvenance(testTripDB, slog.New(slog.NewTextHandler(io.Discard, nil)))
	uid := newTripUser(t, "kept-provenance-"+uuid.NewString()+"@loci.test")

	only := func(id uuid.UUID) bool {
		t.Helper()
		ok, err := prov.OnlyChatSaves(ctx, id)
		require.NoError(t, err)
		return ok
	}

	d := newDraft(t, repo, uid)
	require.True(t, only(d.ID), "a chat draft")
	d.ChangeSource = "chat"
	d, err := repo.SaveTrip(ctx, d, d.Version)
	require.NoError(t, err)
	require.True(t, only(d.ID), "re-saved by the chat")

	d.ChangeSource = "editor"
	d, err = repo.SaveTrip(ctx, d, d.Version)
	require.NoError(t, err)
	_, err = repo.SetKept(ctx, d.ID, uid, false)
	require.NoError(t, err)
	got, err := repo.GetTrip(ctx, d.ID, uid)
	require.NoError(t, err)
	require.Nil(t, got.SavedAt, "un-kept: a draft again")
	require.False(t, only(d.ID), "but one the traveller edited")

	got.ChangeSource = "chat"
	_, err = repo.SaveTrip(ctx, got, got.Version)
	require.NoError(t, err)
	require.False(t, only(d.ID), "a later chat save does not wash the edit out")

	require.False(t, only(uuid.New()), "no history vouches for nothing")

	// Progress is stored beside the trip, not in its snapshots, and a save
	// that replaces the days loses it: a marked stop, a walked day or a
	// comment makes a chat-only draft the traveller's.
	for name, touch := range map[string]func(tr *Trip){
		"a marked stop": func(tr *Trip) {
			_, err := testTripDB.Exec(ctx, `INSERT INTO trip_stop_marks (stop_id, trip_id, status) VALUES ($1, $2, 2)`,
				tr.Days[0].Stops[0].ID, tr.ID)
			require.NoError(t, err)
		},
		"a completed day": func(tr *Trip) {
			_, err := testTripDB.Exec(ctx, `UPDATE trip_days SET completed_at = NOW() WHERE id = $1`, tr.Days[0].ID)
			require.NoError(t, err)
		},
		"a comment": func(tr *Trip) {
			_, err := testTripDB.Exec(ctx, `INSERT INTO trip_comments (trip_id, stop_id, author_id, body) VALUES ($1, $2, $3, 'book ahead')`,
				tr.ID, tr.Days[0].Stops[0].ID, uid)
			require.NoError(t, err)
		},
		// The journal is written beside the trip too, keyed by day and stop
		// ids a replaced plan no longer has.
		"a day diary": func(tr *Trip) {
			_, err := testTripDB.Exec(ctx, `INSERT INTO trip_day_diaries (day_id, trip_id, body) VALUES ($1, $2, 'sunset at the river')`,
				tr.Days[0].ID, tr.ID)
			require.NoError(t, err)
		},
		"a photo": func(tr *Trip) {
			_, err := testTripDB.Exec(ctx, `
				INSERT INTO trip_photos (user_id, trip_id, day_id, stop_id, object_key, content_type, size_bytes, status)
				VALUES ($1, $2, $3, $4, $5, 'image/jpeg', 1024, 'ready')`,
				uid, tr.ID, tr.Days[0].ID, tr.Days[0].Stops[0].ID, "trips/"+uuid.NewString()+".jpg")
			require.NoError(t, err)
		},
		"a photo still uploading": func(tr *Trip) {
			_, err := testTripDB.Exec(ctx, `
				INSERT INTO trip_photos (user_id, trip_id, day_id, object_key, content_type, size_bytes)
				VALUES ($1, $2, $3, $4, 'image/jpeg', 1024)`,
				uid, tr.ID, tr.Days[0].ID, "trips/"+uuid.NewString()+".jpg")
			require.NoError(t, err)
		},
		// A lock is saved with its own "lock" snapshot, so a locked draft is
		// not a chat-only one.
		"a locked stop": func(tr *Trip) {
			h, _ := trackingHandler()
			p := getDraft(t, h, uid, tr.ID.String())
			lockStop(t, h, uid, p, tr.Days[0].Stops[0].ID.String(), true)
		},
	} {
		t.Run(name, func(t *testing.T) {
			tr := newDraft(t, repo, uid)
			require.NotEqual(t, uuid.Nil, tr.Days[0].ID)
			require.NotEqual(t, uuid.Nil, tr.Days[0].Stops[0].ID)
			require.True(t, only(tr.ID), "chat-only before")
			touch(tr)
			require.False(t, only(tr.ID), "touched: not untouched any more")
		})
	}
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

// TripsForBookmarks inverts KeepForBookmark (R14): a row with a session is
// matched by it alone; a row without one is matched to the user's kept trip in
// its city whose saved_at is nearest its created_at, within 24h either way.
func TestTripsForBookmarks(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "kept-bm-"+uuid.NewString()+"@loci.test")
	cityName := "Bm-" + uuid.NewString()[:8]
	var cityID uuid.UUID
	require.NoError(t, testTripDB.QueryRow(ctx,
		`INSERT INTO cities (name, country) VALUES ($1, 'Test') RETURNING id`, cityName).Scan(&cityID))

	trip := func(city string, cityRef *uuid.UUID, session *string, savedAgo time.Duration) uuid.UUID {
		t.Helper()
		tr, err := repo.SaveTrip(ctx, &Trip{
			UserID: uid, CityName: city, CityID: cityRef, Title: city, SourceSessionID: session, ChangeSource: "chat",
		}, 0)
		require.NoError(t, err)
		if savedAgo >= 0 {
			_, err = testTripDB.Exec(ctx, `UPDATE trips SET saved_at = $2 WHERE id = $1`, tr.ID, time.Now().Add(-savedAgo))
			require.NoError(t, err)
		}
		return tr.ID
	}
	sess := uuid.New()
	sessStr := sess.String()
	near := trip(cityName, nil, nil, 2*time.Hour) // matched by name
	far := trip(cityName, nil, nil, 10*time.Hour) // matched by name
	byID := trip("Elsewhere", &cityID, nil, 100*time.Hour)
	_ = trip(cityName, nil, nil, -1) // a draft: never a city match
	inSession := trip(cityName, nil, &sessStr, 0)
	other := uuid.New()
	now := time.Now()

	refs := []BookmarkRef{
		{CityID: &cityID, CreatedAt: now.Add(-3 * time.Hour)},                     // 0: near (1h) beats far (7h)
		{CityID: &cityID, CreatedAt: now.Add(-9 * time.Hour)},                     // 1: far (1h) beats near (7h)
		{CreatedAt: now.Add(-2 * time.Hour)},                                      // 2: no city, no session
		{SessionID: &sess, CityID: &cityID, CreatedAt: now.Add(-2 * time.Hour)},   // 3: session wins over city
		{SessionID: &other, CityID: &cityID, CreatedAt: now.Add(-2 * time.Hour)},  // 4: unknown session, no city fallback
		{CityID: &cityID, CreatedAt: now.Add(-48 * time.Hour)},                    // 5: nothing within 24h
		{CityID: &cityID, CreatedAt: now.Add(-100*time.Hour - time.Minute)},       // 6: city by id
		{CityID: &cityID, CreatedAt: now.Add(-2*time.Hour - 50*time.Millisecond)}, // 7: row written just before the keep
	}
	got, err := repo.TripsForBookmarks(ctx, uid, refs)
	require.NoError(t, err)
	require.Len(t, got, len(refs))
	want := []*uuid.UUID{&near, &far, nil, &inSession, nil, nil, &byID, &near}
	for i := range refs {
		if want[i] == nil {
			assert.Nil(t, got[i], "ref %d", i)
			continue
		}
		if assert.NotNil(t, got[i], "ref %d", i) {
			assert.Equal(t, *want[i], *got[i], "ref %d", i)
		}
	}

	// Another user's bookmarks match none of these trips.
	stranger := newTripUser(t, "kept-bm2-"+uuid.NewString()+"@loci.test")
	got, err = repo.TripsForBookmarks(ctx, stranger, refs[:1])
	require.NoError(t, err)
	assert.Nil(t, got[0])
}

func TestListTripSummariesSkipsDeletedAndOthers(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	uid := newTripUser(t, "sum-"+uuid.NewString()+"@loci.test")
	other := newTripUser(t, "sum-other-"+uuid.NewString()+"@loci.test")
	save := func(owner uuid.UUID, city string, days int) *Trip {
		t.Helper()
		var ds []TripDay
		for i := 1; i <= days; i++ {
			ds = append(ds, TripDay{DayNumber: int32(i), Stops: []TripStop{{Name: "S"}}})
		}
		tr, err := repo.SaveTrip(ctx, &Trip{UserID: owner, CityName: city, Title: city, Days: ds}, 0)
		require.NoError(t, err)
		return tr
	}
	setSaved := func(id uuid.UUID, ago time.Duration) {
		_, err := testTripDB.Exec(ctx, `UPDATE trips SET saved_at = $2 WHERE id = $1`, id, time.Now().Add(-ago))
		require.NoError(t, err)
	}
	older := save(uid, "Older", 3)
	setSaved(older.ID, 48*time.Hour)
	newer := save(uid, "Newer", 1)
	setSaved(newer.ID, time.Hour)
	draftTrip := newDraft(t, repo, uid) // saved_at NULL: ordered by updated_at, which is now
	gone := save(uid, "Gone", 1)
	require.NoError(t, repo.SoftDelete(ctx, gone.ID, uid))
	save(other, "Theirs", 1)
	member := save(other, "Member", 1)
	_, err := testTripDB.Exec(ctx, `INSERT INTO trip_members (trip_id, user_id, role) VALUES ($1, $2, 'co_planner')`, member.ID, uid)
	require.NoError(t, err)

	got, err := repo.ListTripSummaries(ctx, uid, 10)
	require.NoError(t, err)
	require.Len(t, got, 3)
	assert.Equal(t, []uuid.UUID{draftTrip.ID, newer.ID, older.ID}, []uuid.UUID{got[0].ID, got[1].ID, got[2].ID})
	assert.Equal(t, []int{1, 1, 3}, []int{got[0].Days, got[1].Days, got[2].Days})
	assert.Nil(t, got[0].SavedAt)
	require.NotNil(t, got[2].SavedAt)
	assert.Equal(t, "Older", got[2].CityName)

	limited, err := repo.ListTripSummaries(ctx, uid, 2)
	require.NoError(t, err)
	assert.Len(t, limited, 2)
}
