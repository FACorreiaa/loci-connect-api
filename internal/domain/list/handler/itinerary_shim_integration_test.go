//go:build integration

package handler

import (
	"context"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	itineraryv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/itinerary"

	chatservice "github.com/FACorreiaa/loci-connect-api/internal/domain/chat/service"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
)

var shimDB *pgxpool.Pool

func TestMain(m *testing.M) {
	shimDB = testsupport.MustPool()
	os.Exit(m.Run())
}

// fakeChat records the legacy calls; the rest of the interface is nil.
type fakeChat struct {
	chatservice.LlmInteractiontService
	saved   []locitypes.BookmarkRequest
	removed []uuid.UUID
	listed  int
	legacy  []locitypes.UserSavedItinerary
}

// SaveItineraryFromInteraction records the legacy row the real insert would
// write, created now: in dual mode that is just before the trip is kept.
func (f *fakeChat) SaveItineraryFromInteraction(_ context.Context, uid uuid.UUID, req locitypes.BookmarkRequest) (uuid.UUID, error) {
	f.saved = append(f.saved, req)
	id := uuid.New()
	now := time.Now()
	f.legacy = append([]locitypes.UserSavedItinerary{{
		ID: id, UserID: uid, Title: req.Title, SessionID: req.SessionID, PrimaryCityID: req.PrimaryCityID,
		CreatedAt: now, UpdatedAt: now,
	}}, f.legacy...)
	return id, nil
}

func (f *fakeChat) RemoveItinerary(_ context.Context, _, id uuid.UUID) error {
	f.removed = append(f.removed, id)
	for i := range f.legacy {
		if f.legacy[i].ID == id {
			f.legacy = append(f.legacy[:i], f.legacy[i+1:]...)
			break
		}
	}
	return nil
}

// GetItinerary is the legacy reader (ItineraryReader).
func (f *fakeChat) GetItinerary(_ context.Context, _, id uuid.UUID) (*locitypes.UserSavedItinerary, error) {
	for i := range f.legacy {
		if f.legacy[i].ID == id {
			return &f.legacy[i], nil
		}
	}
	return nil, pgx.ErrNoRows
}

func (f *fakeChat) GetBookmarkedItineraries(context.Context, uuid.UUID, int, int) (*locitypes.PaginatedUserItinerariesResponse, error) {
	f.listed++
	return &locitypes.PaginatedUserItinerariesResponse{Itineraries: f.legacy}, nil
}

type shimEnv struct {
	repo trip.TrackingRepository
	chat *fakeChat
	h    *ItineraryHandler
	uid  uuid.UUID
	ctx  context.Context
}

func newShimEnv(t *testing.T, mode string) *shimEnv {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	uid := uuid.New()
	_, err := shimDB.Exec(context.Background(), "INSERT INTO users (id, email) VALUES ($1, $2)", uid, "shim-"+uid.String()+"@loci.test")
	require.NoError(t, err)
	repo := trip.NewRepository(shimDB, log)
	chat := &fakeChat{}
	h := NewItineraryHandler(nil, chat, log).WithItineraries(chat).WithTrips(repo, mode)
	return &shimEnv{
		repo: repo, chat: chat, h: h, uid: uid,
		ctx: context.WithValue(context.Background(), interceptors.UserIDKey, uid.String()),
	}
}

func (e *shimEnv) draft(t *testing.T, city, session string, stops int) *trip.Trip {
	t.Helper()
	var s []trip.TripStop
	for i := 0; i < stops; i++ {
		s = append(s, trip.TripStop{Name: "Stop", OrderIndex: int32(i)})
	}
	src := &session
	if session == "" {
		src = nil
	}
	got, err := e.repo.SaveTrip(e.ctx, &trip.Trip{
		UserID: e.uid, CityName: city, Title: city + " trip", SourceSessionID: src,
		ChangeSource: "chat",
		Days:         []trip.TripDay{{DayNumber: 1, CityName: city, Stops: s}, {DayNumber: 2, CityName: city}},
	}, 0)
	require.NoError(t, err)
	require.Nil(t, got.SavedAt)
	return got
}

// city writes a cities row, for bookmarks that name their city by id.
func (e *shimEnv) city(t *testing.T, name string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, shimDB.QueryRow(e.ctx, `INSERT INTO cities (name, country) VALUES ($1, 'Test') RETURNING id`, name).Scan(&id))
	return id
}

// as is a handler in another shim mode over the same trips and bookmarks.
func (e *shimEnv) as(mode string) *ItineraryHandler {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewItineraryHandler(nil, e.chat, log).WithItineraries(e.chat).WithTrips(e.repo, mode)
}

func (e *shimEnv) lastLegacyID(t *testing.T) uuid.UUID {
	t.Helper()
	require.NotEmpty(t, e.chat.legacy)
	return e.chat.legacy[0].ID
}

func (e *shimEnv) listedIDs(t *testing.T, h *ItineraryHandler) []string {
	t.Helper()
	resp, err := h.GetUserItineraries(e.ctx, connect.NewRequest(&itineraryv1.GetUserItinerariesRequest{}))
	require.NoError(t, err)
	out := make([]string, 0, len(resp.Msg.Itineraries))
	for _, it := range resp.Msg.Itineraries {
		out = append(out, it.Id)
	}
	return out
}

func (e *shimEnv) del(t *testing.T, h *ItineraryHandler, id uuid.UUID) {
	t.Helper()
	_, err := h.DeleteBookmark(e.ctx, connect.NewRequest(&itineraryv1.DeleteBookmarkRequest{ItineraryId: id.String()}))
	require.NoError(t, err)
}

func (e *shimEnv) savedAt(t *testing.T, id uuid.UUID) *time.Time {
	t.Helper()
	got, err := e.repo.GetTrip(e.ctx, id, e.uid)
	require.NoError(t, err)
	return got.SavedAt
}

func (e *shimEnv) bookmark(t *testing.T, req *itineraryv1.BookmarkRequest) error {
	t.Helper()
	_, err := e.h.BookmarkItinerary(e.ctx, connect.NewRequest(req))
	return err
}

func TestDualWriteKeepsSessionTrip(t *testing.T) {
	e := newShimEnv(t, "dual")
	session := uuid.NewString()
	d := e.draft(t, "Lisbon", session, 2)

	require.NoError(t, e.bookmark(t, &itineraryv1.BookmarkRequest{Title: "x", PrimaryCityName: "Lisbon", SessionId: &session}))

	got, err := e.repo.GetTrip(e.ctx, d.ID, e.uid)
	require.NoError(t, err)
	assert.NotNil(t, got.SavedAt)
	assert.Len(t, e.chat.saved, 1, "the legacy write still happens")
}

func TestDualWriteCityFallback(t *testing.T) {
	e := newShimEnv(t, "dual")
	recent := e.draft(t, "Porto", "", 1)
	old := e.draft(t, "Madrid", "", 1)
	_, err := shimDB.Exec(e.ctx, `UPDATE trips SET updated_at = $2 WHERE id = $1`, recent.ID, time.Now().Add(-time.Hour))
	require.NoError(t, err)
	_, err = shimDB.Exec(e.ctx, `UPDATE trips SET updated_at = $2 WHERE id = $1`, old.ID, time.Now().Add(-48*time.Hour))
	require.NoError(t, err)

	require.NoError(t, e.bookmark(t, &itineraryv1.BookmarkRequest{Title: "x", PrimaryCityName: "porto"}))
	require.NoError(t, e.bookmark(t, &itineraryv1.BookmarkRequest{Title: "x", PrimaryCityName: "Madrid"}))

	got, err := e.repo.GetTrip(e.ctx, recent.ID, e.uid)
	require.NoError(t, err)
	assert.NotNil(t, got.SavedAt, "a draft from 1h ago is kept, case-insensitively")
	got, err = e.repo.GetTrip(e.ctx, old.ID, e.uid)
	require.NoError(t, err)
	assert.Nil(t, got.SavedAt, "a draft from 48h ago is not")
	assert.Len(t, e.chat.saved, 2, "no match never fails the legacy bookmark")
}

func TestTripsModeLists(t *testing.T) {
	e := newShimEnv(t, "trips")
	session := uuid.NewString()
	kept := e.draft(t, "Lisbon", session, 3)
	_, err := e.repo.SetKept(e.ctx, kept.ID, e.uid, true)
	require.NoError(t, err)
	e.draft(t, "Porto", "", 1) // stays a draft

	resp, err := e.h.GetUserItineraries(e.ctx, connect.NewRequest(&itineraryv1.GetUserItinerariesRequest{}))
	require.NoError(t, err)
	require.Len(t, resp.Msg.Itineraries, 1)
	it := resp.Msg.Itineraries[0]
	assert.Equal(t, kept.ID.String(), it.Id)
	assert.Equal(t, "Lisbon trip", it.Title)
	assert.Equal(t, session, it.GetSessionId())
	assert.Equal(t, int32(2), it.GetEstimatedDurationDays())
	assert.Equal(t, "3 stops", it.GetDescription())
	assert.Empty(t, it.MarkdownContent)

	one, err := e.h.GetItinerary(e.ctx, connect.NewRequest(&itineraryv1.GetItineraryRequest{ItineraryId: kept.ID.String()}))
	require.NoError(t, err)
	assert.Equal(t, "Lisbon trip", one.Msg.Itinerary.Title)

	draft := e.draft(t, "Faro", "", 1)
	_, err = e.h.GetItinerary(e.ctx, connect.NewRequest(&itineraryv1.GetItineraryRequest{ItineraryId: draft.ID.String()}))
	assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
	_, err = e.h.GetItinerary(e.ctx, connect.NewRequest(&itineraryv1.GetItineraryRequest{ItineraryId: uuid.NewString()}))
	assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
}

func TestTripsModeBookmarkKeepsWithoutLegacyInsert(t *testing.T) {
	e := newShimEnv(t, "trips")
	session := uuid.NewString()
	d := e.draft(t, "Lisbon", session, 1)

	require.NoError(t, e.bookmark(t, &itineraryv1.BookmarkRequest{Title: "x", PrimaryCityName: "Lisbon", SessionId: &session}))

	got, err := e.repo.GetTrip(e.ctx, d.ID, e.uid)
	require.NoError(t, err)
	assert.NotNil(t, got.SavedAt)
	assert.Empty(t, e.chat.saved)
}

func TestTripsModeDeleteUnkeeps(t *testing.T) {
	e := newShimEnv(t, "trips")
	d := e.draft(t, "Lisbon", "", 1)
	_, err := e.repo.SetKept(e.ctx, d.ID, e.uid, true)
	require.NoError(t, err)

	_, err = e.h.DeleteBookmark(e.ctx, connect.NewRequest(&itineraryv1.DeleteBookmarkRequest{ItineraryId: d.ID.String()}))
	require.NoError(t, err)

	got, err := e.repo.GetTrip(e.ctx, d.ID, e.uid)
	require.NoError(t, err, "the trip is not deleted")
	assert.Nil(t, got.SavedAt)
	assert.Empty(t, e.chat.removed)

	// Like the legacy delete, an unknown id is a quiet success.
	_, err = e.h.DeleteBookmark(e.ctx, connect.NewRequest(&itineraryv1.DeleteBookmarkRequest{ItineraryId: uuid.NewString()}))
	assert.NoError(t, err)
}

func TestLegacyModeUnchanged(t *testing.T) {
	e := newShimEnv(t, "legacy")
	session := uuid.NewString()
	d := e.draft(t, "Lisbon", session, 1)

	require.NoError(t, e.bookmark(t, &itineraryv1.BookmarkRequest{Title: "x", PrimaryCityName: "Lisbon", SessionId: &session}))
	_, err := e.h.GetUserItineraries(e.ctx, connect.NewRequest(&itineraryv1.GetUserItinerariesRequest{}))
	require.NoError(t, err)
	_, err = e.h.DeleteBookmark(e.ctx, connect.NewRequest(&itineraryv1.DeleteBookmarkRequest{ItineraryId: uuid.NewString()}))
	require.NoError(t, err)

	got, err := e.repo.GetTrip(e.ctx, d.ID, e.uid)
	require.NoError(t, err)
	assert.Nil(t, got.SavedAt, "legacy mode never touches trips")
	assert.Len(t, e.chat.saved, 1)
	assert.Equal(t, 1, e.chat.listed)
	assert.Len(t, e.chat.removed, 1)
}

func TestTripsModeNoMatchFallsBackToLegacy(t *testing.T) {
	e := newShimEnv(t, "trips")
	session := uuid.NewString()

	require.NoError(t, e.bookmark(t, &itineraryv1.BookmarkRequest{Title: "x", PrimaryCityName: "Nowhere", SessionId: &session}))
	assert.Len(t, e.chat.saved, 1, "an unmatched bookmark still reaches the legacy insert")

	// A matched one does not.
	d := e.draft(t, "Lisbon", "", 1)
	require.NoError(t, e.bookmark(t, &itineraryv1.BookmarkRequest{Title: "x", PrimaryCityName: "Lisbon"}))
	assert.Len(t, e.chat.saved, 1)
	got, err := e.repo.GetTrip(e.ctx, d.ID, e.uid)
	require.NoError(t, err)
	assert.NotNil(t, got.SavedAt)
}

func TestTripsModeListIncludesUnmatchedLegacy(t *testing.T) {
	e := newShimEnv(t, "trips")
	session := uuid.New()
	kept := e.draft(t, "Lisbon", session.String(), 1)
	_, err := e.repo.SetKept(e.ctx, kept.ID, e.uid, true)
	require.NoError(t, err)
	orphan := locitypes.UserSavedItinerary{ID: uuid.New(), UserID: e.uid, Title: "Orphan", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	dup := locitypes.UserSavedItinerary{ID: uuid.New(), UserID: e.uid, Title: "Dup", SessionID: &session, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	e.chat.legacy = []locitypes.UserSavedItinerary{orphan, dup}

	resp, err := e.h.GetUserItineraries(e.ctx, connect.NewRequest(&itineraryv1.GetUserItinerariesRequest{}))
	require.NoError(t, err)
	require.Len(t, resp.Msg.Itineraries, 2)
	assert.Equal(t, kept.ID.String(), resp.Msg.Itineraries[0].Id, "kept trips come first")
	assert.Equal(t, orphan.ID.String(), resp.Msg.Itineraries[1].Id)
}

func TestTripsModeGetLegacyItinerary(t *testing.T) {
	e := newShimEnv(t, "trips")
	orphan := locitypes.UserSavedItinerary{ID: uuid.New(), UserID: e.uid, Title: "Orphan", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	e.chat.legacy = []locitypes.UserSavedItinerary{orphan}

	got, err := e.h.GetItinerary(e.ctx, connect.NewRequest(&itineraryv1.GetItineraryRequest{ItineraryId: orphan.ID.String()}))
	require.NoError(t, err)
	assert.Equal(t, "Orphan", got.Msg.Itinerary.Title)
}

func TestTripsModeDeleteLegacyBookmark(t *testing.T) {
	e := newShimEnv(t, "trips")
	orphan := locitypes.UserSavedItinerary{ID: uuid.New(), UserID: e.uid, Title: "Orphan", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	e.chat.legacy = []locitypes.UserSavedItinerary{orphan}

	_, err := e.h.DeleteBookmark(e.ctx, connect.NewRequest(&itineraryv1.DeleteBookmarkRequest{ItineraryId: orphan.ID.String()}))
	require.NoError(t, err)

	resp, err := e.h.GetUserItineraries(e.ctx, connect.NewRequest(&itineraryv1.GetUserItinerariesRequest{}))
	require.NoError(t, err)
	assert.Empty(t, resp.Msg.Itineraries)
}

// Dual mode: removing a bookmark removes its legacy row and un-keeps the trip
// it kept, found by session or, with no session, by the city rule. The legacy
// row is written just before the trip is kept, as the real dual write does.
func TestDualDeleteUnkeepsTheTripItKept(t *testing.T) {
	e := newShimEnv(t, "dual")
	session := uuid.NewString()
	bySession := e.draft(t, "Lisbon", session, 1)
	cityName := "Porto-" + uuid.NewString()[:6]
	cityID := e.city(t, cityName)
	byCity := e.draft(t, cityName, "", 1)

	require.NoError(t, e.bookmark(t, &itineraryv1.BookmarkRequest{Title: "s", PrimaryCityName: "Lisbon", SessionId: &session}))
	sessionRow := e.lastLegacyID(t)
	cid := cityID.String()
	require.NoError(t, e.bookmark(t, &itineraryv1.BookmarkRequest{Title: "c", PrimaryCityName: cityName, PrimaryCityId: &cid}))
	cityRow := e.lastLegacyID(t)
	require.NotNil(t, e.savedAt(t, bySession.ID))
	require.NotNil(t, e.savedAt(t, byCity.ID))

	e.del(t, e.h, sessionRow)
	assert.Nil(t, e.savedAt(t, bySession.ID), "the session's trip is a draft again")
	assert.NotNil(t, e.savedAt(t, byCity.ID), "only the bookmark's own trip is un-kept")
	e.del(t, e.h, cityRow)
	assert.Nil(t, e.savedAt(t, byCity.ID), "the city-fallback trip is a draft again")
	assert.ElementsMatch(t, []uuid.UUID{sessionRow, cityRow}, e.chat.removed)
	assert.Empty(t, e.chat.legacy, "the legacy rows are gone")
}

// Trips mode: a kept trip's legacy twins (written in dual mode) are listed
// once, as the trip, and deleting the trip once un-keeps it and removes them,
// so nothing reappears. An unrelated bookmark is untouched.
func TestTripsModeDeleteRemovesTwins(t *testing.T) {
	e := newShimEnv(t, "dual")
	session := uuid.NewString()
	bySession := e.draft(t, "Lisbon", session, 1)
	cityName := "Porto-" + uuid.NewString()[:6]
	cityID := e.city(t, cityName)
	byCity := e.draft(t, cityName, "", 1)
	cid := cityID.String()
	require.NoError(t, e.bookmark(t, &itineraryv1.BookmarkRequest{Title: "s", PrimaryCityName: "Lisbon", SessionId: &session}))
	require.NoError(t, e.bookmark(t, &itineraryv1.BookmarkRequest{Title: "c", PrimaryCityName: cityName, PrimaryCityId: &cid}))
	orphan := locitypes.UserSavedItinerary{ID: uuid.New(), UserID: e.uid, Title: "Orphan", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	e.chat.legacy = append(e.chat.legacy, orphan)

	trips := e.as("trips")
	assert.ElementsMatch(t, []string{bySession.ID.String(), byCity.ID.String(), orphan.ID.String()}, e.listedIDs(t, trips),
		"each twin is shown once, as its trip")

	e.del(t, trips, byCity.ID)
	assert.Nil(t, e.savedAt(t, byCity.ID))
	assert.ElementsMatch(t, []string{bySession.ID.String(), orphan.ID.String()}, e.listedIDs(t, trips),
		"one delete: the city twin does not reappear")
	e.del(t, trips, bySession.ID)
	assert.Nil(t, e.savedAt(t, bySession.ID))
	assert.Equal(t, []string{orphan.ID.String()}, e.listedIDs(t, trips), "one delete: the session twin does not reappear")
	require.Len(t, e.chat.legacy, 1)
	assert.Equal(t, orphan.ID, e.chat.legacy[0].ID)
}

// Trips mode: deleting a legacy id removes the row and un-keeps its trip.
func TestTripsModeDeleteLegacyIDUnkeepsItsTrip(t *testing.T) {
	e := newShimEnv(t, "dual")
	session := uuid.NewString()
	d := e.draft(t, "Lisbon", session, 1)
	require.NoError(t, e.bookmark(t, &itineraryv1.BookmarkRequest{Title: "s", PrimaryCityName: "Lisbon", SessionId: &session}))
	row := e.lastLegacyID(t)

	trips := e.as("trips")
	e.del(t, trips, row)
	assert.Nil(t, e.savedAt(t, d.ID))
	assert.Empty(t, e.chat.legacy)
	assert.Empty(t, e.listedIDs(t, trips))
}

// A sessionless bookmark with no city id matches no trip: it is listed on its
// own, and deleting either one leaves the other.
func TestBookmarkWithoutCityMatchesNothing(t *testing.T) {
	e := newShimEnv(t, "dual")
	cityName := "Porto-" + uuid.NewString()[:6]
	e.city(t, cityName)
	d := e.draft(t, cityName, "", 1)
	require.NoError(t, e.bookmark(t, &itineraryv1.BookmarkRequest{Title: "c", PrimaryCityName: cityName}))
	row := e.lastLegacyID(t)
	require.NotNil(t, e.savedAt(t, d.ID), "KeepForBookmark matched the draft by name")

	trips := e.as("trips")
	assert.ElementsMatch(t, []string{d.ID.String(), row.String()}, e.listedIDs(t, trips))
	e.del(t, e.h, row) // dual
	assert.NotNil(t, e.savedAt(t, d.ID), "a row with no city un-keeps nothing")

	e.chat.legacy = append(e.chat.legacy, locitypes.UserSavedItinerary{ID: row, UserID: e.uid, Title: "c", CreatedAt: time.Now(), UpdatedAt: time.Now()})
	e.del(t, trips, d.ID)
	assert.Nil(t, e.savedAt(t, d.ID))
	assert.Equal(t, []string{row.String()}, e.listedIDs(t, trips), "the unmatched row is not a twin")
}
