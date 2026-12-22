//go:build integration

package trip

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// oldSave is a legacy bookmark on a chat session, both in the database.
type oldSave struct {
	uid, id, session uuid.UUID
	at               time.Time
}

func newOldSave(t *testing.T, name string) oldSave {
	t.Helper()
	s := oldSave{
		uid: newTripUser(t, "adopt-"+name+"-"+uuid.NewString()+"@loci.test"), session: uuid.New(),
		at: time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC),
	}
	_, err := testTripDB.Exec(context.Background(),
		`INSERT INTO chat_sessions (id, user_id, created_at, updated_at, expires_at, status) VALUES ($1, $2, NOW(), NOW(), NOW(), 'active')`, s.session, s.uid)
	require.NoError(t, err)
	s.id = s.bookmark(t, &s.session)
	return s
}

func (s oldSave) bookmark(t *testing.T, session *uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, testTripDB.QueryRow(context.Background(), `
		INSERT INTO user_saved_itineraries (user_id, title, markdown_content, session_id, created_at)
		VALUES ($1, 'Porto Itinerary', '#', $2, $3) RETURNING id`, s.uid, session, s.at).Scan(&id))
	return id
}

func (s oldSave) rebuilt() *Trip {
	src := s.session.String()
	return &Trip{
		UserID: s.uid, CityName: "Porto", Title: "Porto · 1 day", SourceSessionID: &src, ChangeSource: "bookmark",
		Days: []TripDay{{DayNumber: 1, Stops: []TripStop{{Name: "Ribeira"}, {Name: "Serralves", OrderIndex: 1}}}},
	}
}

func (s oldSave) trips(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, testTripDB.QueryRow(context.Background(),
		`SELECT count(*) FROM trips WHERE user_id = $1`, s.uid).Scan(&n))
	return n
}

func TestAdoptBookmarkConvertsOnce(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	s := newOldSave(t, "once")

	id, outcome, err := repo.AdoptBookmark(ctx, s.uid, s.id, &s.session, s.rebuilt())
	require.NoError(t, err)
	assert.Equal(t, AdoptConverted, outcome)
	got, err := repo.GetTrip(ctx, id, s.uid)
	require.NoError(t, err)
	require.NotNil(t, got.SavedAt, "a converted save is a kept trip")
	assert.True(t, s.at.Equal(*got.SavedAt), "it keeps the bookmark's place in the list")
	require.Len(t, got.Days, 1)
	assert.Len(t, got.Days[0].Stops, 2)

	// The delete and list shims see the bookmark as this trip's twin.
	twins, err := repo.TripsForBookmarks(ctx, s.uid, []BookmarkRef{{SessionID: &s.session, CreatedAt: s.at}})
	require.NoError(t, err)
	require.NotNil(t, twins[0])
	assert.Equal(t, id, *twins[0])

	again, outcome, err := repo.AdoptBookmark(ctx, s.uid, s.id, &s.session, s.rebuilt())
	require.NoError(t, err)
	assert.Equal(t, AdoptExisting, outcome)
	assert.Equal(t, id, again)
	assert.Equal(t, 1, s.trips(t))
}

// Two devices, and two bookmarks of one chat, must still make one trip.
func TestAdoptBookmarkConcurrently(t *testing.T) {
	repo := keptRepo()
	s := newOldSave(t, "race")
	twin := s.bookmark(t, &s.session)

	const n = 6
	ids := make([]uuid.UUID, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			ids[i], _, errs[i] = repo.AdoptBookmark(context.Background(), s.uid, []uuid.UUID{s.id, twin}[i%2], &s.session, s.rebuilt())
		})
	}
	wg.Wait()
	for i := range n {
		require.NoError(t, errs[i])
		assert.Equal(t, ids[0], ids[i])
	}
	assert.Equal(t, 1, s.trips(t))
}

func TestAdoptBookmarkKeepsTheSessionsDraft(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	s := newOldSave(t, "draft")
	draft := s.rebuilt()
	draft.ChangeSource, draft.Title = "chat", "The chat's own"
	saved, err := repo.SaveTrip(ctx, draft, 0)
	require.NoError(t, err)
	require.Nil(t, saved.SavedAt)

	id, outcome, err := repo.AdoptBookmark(ctx, s.uid, s.id, &s.session, s.rebuilt())
	require.NoError(t, err)
	assert.Equal(t, AdoptExisting, outcome)
	assert.Equal(t, saved.ID, id)
	got, err := repo.GetTrip(ctx, id, s.uid)
	require.NoError(t, err)
	assert.NotNil(t, got.SavedAt)
	assert.Equal(t, "The chat's own", got.Title)
	assert.Equal(t, 1, s.trips(t))
}

// A multi-city trip belongs to each of its cities' chats.
func TestAdoptBookmarkFindsAMultiCityTrip(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	s := newOldSave(t, "route")
	route, err := repo.SaveTrip(ctx, &Trip{UserID: s.uid, CityName: "Porto", Title: "Porto and Braga"}, 0)
	require.NoError(t, err)
	_, err = testTripDB.Exec(ctx,
		`INSERT INTO trip_cities (trip_id, order_index, city_name, session_id) VALUES ($1, 1, 'Braga', $2)`, route.ID, s.session)
	require.NoError(t, err)

	id, outcome, err := repo.AdoptBookmark(ctx, s.uid, s.id, &s.session, s.rebuilt())
	require.NoError(t, err)
	assert.Equal(t, AdoptExisting, outcome)
	assert.Equal(t, route.ID, id)
}

func TestAdoptBookmarkRespectsADeletedTrip(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	s := newOldSave(t, "deleted")
	id, _, err := repo.AdoptBookmark(ctx, s.uid, s.id, &s.session, s.rebuilt())
	require.NoError(t, err)
	require.NoError(t, repo.SoftDelete(ctx, id, s.uid))

	got, outcome, err := repo.AdoptBookmark(ctx, s.uid, s.id, &s.session, s.rebuilt())
	require.NoError(t, err)
	assert.Equal(t, AdoptTripDeleted, outcome)
	assert.Equal(t, uuid.Nil, got)
	assert.Equal(t, 1, s.trips(t))

	// A live trip on the same session wins over the deleted one.
	live, err := repo.SaveTrip(ctx, s.rebuilt(), 0)
	require.NoError(t, err)
	got, outcome, err = repo.AdoptBookmark(ctx, s.uid, s.id, &s.session, s.rebuilt())
	require.NoError(t, err)
	assert.Equal(t, AdoptExisting, outcome)
	assert.Equal(t, live.ID, got)
}

func TestAdoptBookmarkLinksASaveMadeWithoutItsSession(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	s := newOldSave(t, "link")
	loose := s.bookmark(t, nil)
	_, _, err := repo.AdoptBookmark(ctx, s.uid, loose, &s.session, s.rebuilt())
	require.NoError(t, err)
	var linked *uuid.UUID
	require.NoError(t, testTripDB.QueryRow(ctx, `SELECT session_id FROM user_saved_itineraries WHERE id = $1`, loose).Scan(&linked))
	require.NotNil(t, linked)
	assert.Equal(t, s.session, *linked)
}

func TestAdoptBookmarkWithoutASource(t *testing.T) {
	ctx := context.Background()
	repo := keptRepo()
	s := newOldSave(t, "gone")
	for name, session := range map[string]*uuid.UUID{"no session": nil, "empty session": &s.session} {
		id, outcome, err := repo.AdoptBookmark(ctx, s.uid, s.id, session, nil)
		require.NoError(t, err, name)
		assert.Equal(t, AdoptSourceGone, outcome, name)
		assert.Equal(t, uuid.Nil, id, name)
	}
	assert.Zero(t, s.trips(t))

	stranger := newTripUser(t, "adopt-stranger-"+uuid.NewString()+"@loci.test")
	_, _, err := repo.AdoptBookmark(ctx, stranger, s.id, &s.session, s.rebuilt())
	assert.ErrorIs(t, err, ErrNotFound)
	assert.Zero(t, s.trips(t))
}
