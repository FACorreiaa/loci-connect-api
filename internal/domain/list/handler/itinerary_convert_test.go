package handler

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	itineraryv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/itinerary"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
)

type fakeAdopter struct {
	TripKeeper
	id      uuid.UUID
	outcome trip.AdoptOutcome
	err     error
	session *uuid.UUID
	rebuilt *trip.Trip
	calls   int
}

func (f *fakeAdopter) AdoptBookmark(_ context.Context, _, _ uuid.UUID, session *uuid.UUID, rebuilt *trip.Trip) (uuid.UUID, trip.AdoptOutcome, error) {
	f.calls++
	f.session, f.rebuilt = session, rebuilt
	return f.id, f.outcome, f.err
}

type fakeRebuilder struct {
	trip *trip.Trip
	err  error
}

func (f fakeRebuilder) TripFromBookmark(_ context.Context, _ uuid.UUID, it *locitypes.UserSavedItinerary) (*trip.Trip, *uuid.UUID, error) {
	return f.trip, it.SessionID, f.err
}

func TestConvertItineraryToTrip(t *testing.T) {
	owner, id, session, tripID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rebuilt := &trip.Trip{Title: "Porto"}
	call := func(who uuid.UUID, itinerary string, a *fakeAdopter, r BookmarkRebuilder, mode string) (*itineraryv1.ConvertItineraryToTripResponse, error) {
		h := NewItineraryHandler(nil, nil, log).
			WithItineraries(fakeItineraries{id: {ID: id, UserID: owner, SessionID: &session}}).
			WithTrips(a, mode).WithRebuilder(r)
		resp, err := h.ConvertItineraryToTrip(context.WithValue(context.Background(), interceptors.UserIDKey, who.String()),
			connect.NewRequest(&itineraryv1.ConvertItineraryToTripRequest{ItineraryId: itinerary}))
		if err != nil {
			return nil, err
		}
		return resp.Msg, nil
	}

	for outcome, want := range map[trip.AdoptOutcome]itineraryv1.ItineraryConversion{
		trip.AdoptConverted: itineraryv1.ItineraryConversion_ITINERARY_CONVERSION_CONVERTED,
		trip.AdoptExisting:  itineraryv1.ItineraryConversion_ITINERARY_CONVERSION_EXISTING,
	} {
		a := &fakeAdopter{id: tripID, outcome: outcome}
		got, err := call(owner, id.String(), a, fakeRebuilder{trip: rebuilt}, shimDual)
		require.NoError(t, err)
		assert.Equal(t, want, got.Outcome)
		assert.Equal(t, tripID.String(), got.TripId)
		assert.Same(t, rebuilt, a.rebuilt)
		assert.Equal(t, session, *a.session)
	}
	for outcome, want := range map[trip.AdoptOutcome]itineraryv1.ItineraryConversion{
		trip.AdoptSourceGone:  itineraryv1.ItineraryConversion_ITINERARY_CONVERSION_SOURCE_GONE,
		trip.AdoptTripDeleted: itineraryv1.ItineraryConversion_ITINERARY_CONVERSION_TRIP_DELETED,
	} {
		got, err := call(owner, id.String(), &fakeAdopter{outcome: outcome}, fakeRebuilder{}, shimTrips)
		require.NoError(t, err)
		assert.Equal(t, want, got.Outcome)
		assert.Empty(t, got.TripId)
	}

	a := &fakeAdopter{}
	for name, c := range map[string]struct {
		who       uuid.UUID
		itinerary string
		rebuilder BookmarkRebuilder
		mode      string
		want      connect.Code
	}{
		"somebody else's":  {uuid.New(), id.String(), fakeRebuilder{}, shimDual, connect.CodeNotFound},
		"bad id":           {owner, "nope", fakeRebuilder{}, shimDual, connect.CodeInvalidArgument},
		"legacy mode":      {owner, id.String(), fakeRebuilder{}, shimLegacy, connect.CodeUnimplemented},
		"no rebuilder":     {owner, id.String(), nil, shimDual, connect.CodeUnimplemented},
		"unreadable chats": {owner, id.String(), fakeRebuilder{err: errors.New("db down")}, shimDual, connect.CodeInternal},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := call(c.who, c.itinerary, a, c.rebuilder, c.mode)
			assert.Equal(t, c.want, connect.CodeOf(err))
		})
	}
	assert.Zero(t, a.calls)
}
