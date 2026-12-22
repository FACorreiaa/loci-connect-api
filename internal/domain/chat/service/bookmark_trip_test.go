package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/repository"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// bookmarkRepoStub answers the two reads a rebuild makes; any other call
// panics on the nil interface.
type bookmarkRepoStub struct {
	repository.Repository
	session       *locitypes.ChatSession
	sessionErr    error
	interactionOf uuid.UUID // the interaction's owner
}

func (s bookmarkRepoStub) GetSession(context.Context, uuid.UUID) (*locitypes.ChatSession, error) {
	return s.session, s.sessionErr
}

func (s bookmarkRepoStub) SessionForInteraction(_ context.Context, userID, _ uuid.UUID) (*uuid.UUID, error) {
	if userID != s.interactionOf || s.session == nil {
		return nil, nil
	}
	return &s.session.ID, nil
}

func bookmarkService(r bookmarkRepoStub) *ServiceImpl {
	return &ServiceImpl{llmInteractionRepo: r, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func portoSession(owner uuid.UUID, days int, pois []locitypes.POIDetailedInfo) *locitypes.ChatSession {
	return &locitypes.ChatSession{
		ID: uuid.New(), UserID: owner, CityName: "Porto",
		CurrentItinerary: &locitypes.AiCityResponse{
			AIItineraryResponse: locitypes.AIItineraryResponse{PointsOfInterest: pois, PlannedDays: days},
		},
	}
}

func TestTripFromBookmarkRebuildsTheItinerary(t *testing.T) {
	owner, city := uuid.New(), uuid.New()
	pois := namedPOIs(5)
	for i, day := range []int{1, 1, 2, 3, 3} {
		pois[i].Day = day
	}
	session := portoSession(owner, 3, pois)
	it := &locitypes.UserSavedItinerary{ID: uuid.New(), SessionID: &session.ID, PrimaryCityID: &city, Title: "Porto Itinerary"}

	got, sessionID, err := bookmarkService(bookmarkRepoStub{session: session}).TripFromBookmark(context.Background(), owner, it)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, session.ID, *sessionID)
	assert.Equal(t, session.ID.String(), *got.SourceSessionID)
	assert.Equal(t, &city, got.CityID)
	assert.Equal(t, "Porto", got.CityName)
	assert.Equal(t, "Porto · 3 days", got.Title, "the default save name is not a name the traveller chose")
	assert.NotEqual(t, "chat", got.ChangeSource, "a chat save would leave it a draft")

	var stops [][]string
	for _, d := range got.Days {
		var names []string
		for _, s := range d.Stops {
			names = append(names, s.Name)
			assert.NotEqual(t, uuid.Nil.String(), s.POIID)
		}
		stops = append(stops, names)
	}
	assert.Equal(t, [][]string{{"A", "B"}, {"C"}, {"D", "E"}}, stops)
}

func TestTripFromBookmarkKeepsAChosenTitle(t *testing.T) {
	owner := uuid.New()
	session := portoSession(owner, 1, namedPOIs(2))
	it := &locitypes.UserSavedItinerary{SessionID: &session.ID, Title: "Mum's birthday"}
	got, _, err := bookmarkService(bookmarkRepoStub{session: session}).TripFromBookmark(context.Background(), owner, it)
	require.NoError(t, err)
	assert.Equal(t, "Mum's birthday", got.Title)
}

func TestTripFromBookmarkFindsTheSessionThroughItsInteraction(t *testing.T) {
	owner, interaction := uuid.New(), uuid.New()
	session := portoSession(owner, 1, namedPOIs(2))
	svc := bookmarkService(bookmarkRepoStub{session: session, interactionOf: owner})
	it := &locitypes.UserSavedItinerary{SourceLlmInteractionID: &interaction}

	got, sessionID, err := svc.TripFromBookmark(context.Background(), owner, it)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, session.ID, *sessionID)

	got, sessionID, err = svc.TripFromBookmark(context.Background(), uuid.New(), it)
	require.NoError(t, err)
	assert.Nil(t, got)
	assert.Nil(t, sessionID)
}

// Each of these is an ordinary old bookmark, not a failure.
func TestTripFromBookmarkWithNothingToRebuild(t *testing.T) {
	owner, id := uuid.New(), uuid.New()
	noItinerary := portoSession(owner, 0, nil)
	noItinerary.CurrentItinerary = nil
	for name, r := range map[string]bookmarkRepoStub{
		"session gone or unreadable": {sessionErr: errors.New("session not found")},
		"somebody else's session":    {session: portoSession(uuid.New(), 1, namedPOIs(2))},
		"no itinerary":               {session: noItinerary},
		"no stops":                   {session: portoSession(owner, 2, nil)},
	} {
		t.Run(name, func(t *testing.T) {
			got, sessionID, err := bookmarkService(r).TripFromBookmark(context.Background(), owner, &locitypes.UserSavedItinerary{SessionID: &id})
			require.NoError(t, err)
			assert.Nil(t, got)
			assert.Equal(t, &id, sessionID, "a trip the session already has can still be found")
		})
	}

	got, sessionID, err := bookmarkService(bookmarkRepoStub{}).TripFromBookmark(context.Background(), owner, &locitypes.UserSavedItinerary{})
	require.NoError(t, err)
	assert.Nil(t, got)
	assert.Nil(t, sessionID)
}
