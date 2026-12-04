package tripaction

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
)

type fakeOwned struct {
	trips []trip.TripSummary
	calls int
	err   error
}

func (f *fakeOwned) ListTripSummaries(_ context.Context, _ uuid.UUID, limit int) ([]trip.TripSummary, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	if limit > 0 && len(f.trips) > limit {
		return f.trips[:limit], nil
	}
	return f.trips, nil
}

type fakeSessionTrips struct {
	t   *trip.Trip
	err error
}

func (f fakeSessionTrips) LatestForSession(context.Context, uuid.UUID, uuid.UUID) (*trip.Trip, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.t == nil {
		return nil, trip.ErrNotFound
	}
	return f.t, nil
}

var routeNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func kept(title, city string, ageDays int) trip.TripSummary {
	at := routeNow.Add(-time.Duration(ageDays) * 24 * time.Hour)
	return trip.TripSummary{ID: uuid.New(), Title: title, CityName: city, Days: 3, SavedAt: &at, UpdatedAt: at}
}

func draft(title, city string, ageDays int) trip.TripSummary {
	return trip.TripSummary{ID: uuid.New(), Title: title, CityName: city, Days: 2, UpdatedAt: routeNow.Add(-time.Duration(ageDays) * 24 * time.Hour)}
}

func TestRoute(t *testing.T) {
	user := uuid.New()
	sess := uuid.New()
	lisbonNew, lisbonOld := kept("Lisbon · 3 days", "Lisbon", 1), kept("Lisbon weekend", "Lisbon", 5)
	porto := kept("Porto", "Porto", 2)
	rome := kept("Rome", "Rome", 3)
	sessionTrip := &trip.Trip{ID: uuid.New(), UserID: user, UpdatedAt: routeNow}
	sessionTripOther := &trip.Trip{ID: uuid.New(), UserID: uuid.New()}
	var seven []trip.TripSummary
	for i := 0; i < 7; i++ {
		seven = append(seven, kept("Trip", "City", i+1))
	}
	boundID := uuid.New()
	draftA, draftB := draft("A", "A", 1), draft("B", "B", 2)
	belem := kept("Belém", "Lisbon", 1)
	draftFaro := draft("Faro", "Faro", 0)
	portoSession := &trip.Trip{ID: uuid.New(), UserID: user, CityName: "Porto", Title: "Porto", UpdatedAt: routeNow.Add(-72 * time.Hour)}
	lisbonDraft := draft("Lisbon", "Lisbon", 0)

	tests := []struct {
		name    string
		msg     string
		owned   []trip.TripSummary
		session *trip.Trip
		follow  bool
		tripID  uuid.UUID
		kind    RouteKind
		edit    uuid.UUID
		cands   []uuid.UUID
		fromSes bool
	}{
		{
			name: "latest saved of two kept", msg: "add the Belém tower and Pastéis de Belém to my latest saved itinerary",
			owned: []trip.TripSummary{porto, lisbonNew}, kind: RouteEdit, edit: lisbonNew.ID,
		},
		{name: "plan a trip is a search", msg: "plan a trip to Rome", owned: []trip.TripSummary{rome}, kind: RouteSearch},
		{name: "owns none", msg: "add more museums", kind: RouteSearch},
		{name: "owns trips, no reference", msg: "add more museums", owned: []trip.TripSummary{porto}, kind: RouteSearch},
		{name: "city picks one", msg: "add a museum to my Lisbon trip", owned: []trip.TripSummary{lisbonNew, porto}, kind: RouteEdit, edit: lisbonNew.ID},
		{name: "default title matches city word", msg: "add a museum to my Lisbon trip", owned: []trip.TripSummary{porto, lisbonNew}, kind: RouteEdit, edit: lisbonNew.ID},
		{
			name: "two Lisbon trips pick", msg: "add a museum to my Lisbon trip", owned: []trip.TripSummary{lisbonNew, porto, lisbonOld},
			kind: RoutePick, cands: []uuid.UUID{lisbonNew.ID, lisbonOld.ID},
		},
		{name: "only kept trip", msg: "remove the castle from my itinerary", owned: []trip.TripSummary{porto, draft("Faro", "Faro", 0)}, kind: RouteEdit, edit: porto.ID},
		{
			name: "seven kept pick five", msg: "remove the castle from my itinerary", owned: seven, kind: RoutePick,
			cands: []uuid.UUID{seven[0].ID, seven[1].ID, seven[2].ID, seven[3].ID, seven[4].ID},
		},
		{
			name: "no kept: pick over all", msg: "remove the castle from my trip", owned: []trip.TripSummary{draftA, draftB},
			kind: RoutePick, cands: []uuid.UUID{draftA.ID, draftB.ID},
		},
		{name: "trip id set", msg: "what's the weather", tripID: boundID, kind: RouteEdit, edit: boundID},
		{name: "session follow-up on", msg: "make it more relaxed", session: sessionTrip, follow: true, kind: RouteEdit, edit: sessionTrip.ID, fromSes: true},
		{name: "session follow-up off", msg: "make it more relaxed", session: sessionTrip, kind: RouteSearch},
		{name: "session trip not owned", msg: "make it more relaxed", session: sessionTripOther, follow: true, kind: RouteSearch},
		{
			name: "latest saved beats session", msg: "add X to my latest saved itinerary", owned: []trip.TripSummary{lisbonNew},
			session: sessionTrip, follow: true, kind: RouteEdit, edit: lisbonNew.ID,
		},
		{name: "latest saved, none kept: pick", msg: "add X to my latest saved itinerary", owned: []trip.TripSummary{draftA}, kind: RoutePick, cands: []uuid.UUID{draftA.ID}},
		{name: "no edit verb", msg: "Plan my trip to Rome", owned: []trip.TripSummary{rome}, kind: RouteSearch},
		{name: "known false positive", msg: "put together a 3-day Lisbon trip", owned: []trip.TripSummary{lisbonNew}, kind: RouteEdit, edit: lisbonNew.ID},
		{name: "unowned city named: search", msg: "add the Colosseum to my Rome trip", owned: []trip.TripSummary{lisbonNew}, kind: RouteSearch},
		{name: "unowned city named, drafts too", msg: "add the Colosseum to my Rome trip", owned: []trip.TripSummary{lisbonNew, draft("Faro", "Faro", 0)}, kind: RouteSearch},
		{name: "unowned city, session follow-ups on", msg: "add the Colosseum to my Rome trip", owned: []trip.TripSummary{lisbonNew}, session: sessionTrip, follow: true, kind: RouteSearch},
		{name: "plan the trip to Rome, include", msg: "can you plan the trip to Rome and include the Vatican", owned: []trip.TripSummary{lisbonNew}, kind: RouteSearch},
		{name: "trip to a named owned city", msg: "add the Belém Tower to my trip to Lisbon", owned: []trip.TripSummary{porto, lisbonNew}, kind: RouteEdit, edit: lisbonNew.ID},
		// "my" after "for" is no destination, so this edits the only kept trip.
		{name: "trip for someone", msg: "add a museum to the trip for my parents", owned: []trip.TripSummary{lisbonNew}, kind: RouteEdit, edit: lisbonNew.ID},
		{name: "latest saved, unowned city", msg: "add the Colosseum to my latest saved Rome trip", owned: []trip.TripSummary{lisbonNew}, kind: RouteSearch},
		{name: "last saved, unowned city itinerary", msg: "add the Colosseum to my last saved Rome itinerary", owned: []trip.TripSummary{lisbonNew, porto}, kind: RouteSearch},
		{name: "latest saved, city only a draft", msg: "add a bar to my latest saved Faro trip", owned: []trip.TripSummary{porto, draftFaro}, kind: RoutePick, cands: []uuid.UUID{draftFaro.ID}},
		{name: "I last saved is no latest", msg: "add the spot I last saved to my trip", owned: []trip.TripSummary{porto}, session: sessionTrip, follow: true, kind: RouteEdit, edit: sessionTrip.ID},
		{name: "this itinerary", msg: "add the castle to this itinerary", owned: []trip.TripSummary{porto}, session: sessionTrip, follow: true, kind: RouteEdit, edit: sessionTrip.ID},
		{name: "day 2 plan", msg: "add a museum to the day 2 plan", owned: []trip.TripSummary{porto}, session: sessionTrip, follow: true, kind: RouteEdit, edit: sessionTrip.ID},
		{name: "plan for tonight", msg: "add dinner to the plan for tonight", owned: []trip.TripSummary{lisbonNew}, session: sessionTrip, follow: true, kind: RouteEdit, edit: sessionTrip.ID},
		{name: "trip for a park", msg: "swap the museum in my trip for a park", owned: []trip.TripSummary{lisbonNew}, kind: RouteEdit, edit: lisbonNew.ID},
		{name: "city elsewhere conflicts with the session", msg: "add Porto wine tasting to the trip", owned: []trip.TripSummary{porto}, session: sessionTrip, follow: true, kind: RoutePick, cands: []uuid.UUID{sessionTrip.ID, porto.ID}},
		{name: "city without a noun", msg: "add a museum to Lisbon", owned: []trip.TripSummary{lisbonNew, porto}, kind: RouteEdit, edit: lisbonNew.ID},
		{name: "city in the gap", msg: "add the Belém Tower to my Lisbon trip", owned: []trip.TripSummary{porto, lisbonNew}, session: sessionTrip, follow: true, kind: RouteEdit, edit: lisbonNew.ID},
		{name: "preposition never in the gap", msg: "put the bar in my trip", owned: []trip.TripSummary{porto}, kind: RouteEdit, edit: porto.ID},
		{name: "filler word stays bare", msg: "add a museum to my upcoming trip", owned: []trip.TripSummary{porto}, kind: RouteEdit, edit: porto.ID},
		{name: "default title Trip is no name", msg: "add a museum to my trip", owned: []trip.TripSummary{lisbonNew, draft("Trip", "", 0)}, kind: RouteEdit, edit: lisbonNew.ID},
		{name: "default title Trip, city named", msg: "add a museum to my Lisbon trip", owned: []trip.TripSummary{lisbonNew, draft("Trip", "", 0)}, kind: RouteEdit, edit: lisbonNew.ID},
		{name: "title segment stop word", msg: "add one more museum on day 2", owned: []trip.TripSummary{lisbonNew, kept("One-day Sintra", "Sintra", 4)}, kind: RouteSearch},
		{name: "stop-list title", msg: "add one more museum on day 2", owned: []trip.TripSummary{kept("One · 2 days", "", 1)}, kind: RouteSearch},
		{name: "bare beats session, follow on", msg: "add the Belém Tower to the trip", owned: []trip.TripSummary{porto}, session: sessionTrip, follow: true, kind: RouteEdit, edit: sessionTrip.ID},
		{name: "bare beats session, follow off", msg: "add the Belém Tower to the trip", owned: []trip.TripSummary{porto}, session: sessionTrip, kind: RouteEdit, edit: sessionTrip.ID},
		{name: "latest saved with city", msg: "add a bar to my latest saved Lisbon trip", owned: []trip.TripSummary{porto, lisbonOld}, kind: RouteEdit, edit: lisbonOld.ID},
		{name: "last saved elsewhere, city named", msg: "add the spot I last saved to my Lisbon trip", owned: []trip.TripSummary{porto, lisbonOld}, kind: RouteEdit, edit: lisbonOld.ID},
		{name: "last saved without noun is no latest", msg: "add the spot I last saved to Lisbon", owned: []trip.TripSummary{porto, lisbonOld}, kind: RouteEdit, edit: lisbonOld.ID},
		{name: "city match without reference skips drafts", msg: "add a nice rooftop bar", owned: []trip.TripSummary{draft("Nice", "Nice", 1)}, kind: RouteSearch},
		{name: "city match with reference reaches drafts", msg: "add a rooftop bar to my Nice trip", owned: []trip.TripSummary{draft("Nice", "Nice", 1)}, kind: RouteEdit},
		{name: "conflict, session Porto vs Lisbon in message", msg: "add the Belém Tower in Lisbon to the trip", owned: []trip.TripSummary{lisbonNew, porto}, session: portoSession, follow: true, kind: RoutePick, cands: []uuid.UUID{lisbonNew.ID, portoSession.ID}},
		{name: "conflict, kept Porto vs Lisbon draft", msg: "add the Belém Tower in Lisbon to the trip", owned: []trip.TripSummary{porto, lisbonDraft}, kind: RoutePick, cands: []uuid.UUID{lisbonDraft.ID, porto.ID}},
		{name: "gap name beats the session", msg: "add the Belém Tower to my Lisbon trip", owned: []trip.TripSummary{lisbonNew, porto}, session: portoSession, follow: true, kind: RouteEdit, edit: lisbonNew.ID},
		{name: "conflict on step 3", msg: "add Porto wine tasting", owned: []trip.TripSummary{draft("Porto", "Porto", 2)}, session: sessionTrip, follow: true, kind: RoutePick},
		{name: "kept name without noun beats the session", msg: "add Porto wine tasting", owned: []trip.TripSummary{porto}, session: sessionTrip, follow: true, kind: RouteEdit, edit: porto.ID},
		{name: "destination tail stops at a stop word", msg: "move the castle to my trip to Sintra after lunch in Porto", owned: []trip.TripSummary{porto}, kind: RouteSearch},
		{name: "weekday is no destination", msg: "add a bar to my trip for Saturday", owned: []trip.TripSummary{porto}, kind: RouteEdit, edit: porto.ID},
		{name: "number word is no destination", msg: "add a museum to the trip in two days", owned: []trip.TripSummary{porto}, kind: RouteEdit, edit: porto.ID},
		// Pinned, not endorsed: the downstream backstop is Task 12's city-scoped
		// lookup, which never generates, so a place outside the trip's city comes
		// back unresolved and nothing is written.
		{name: "place in another city still routes to the trip", msg: "add the Colosseum in Rome to my trip", owned: []trip.TripSummary{lisbonNew}, kind: RouteEdit, edit: lisbonNew.ID},
		{name: "verb is a whole word", msg: "address my Lisbon trip", owned: []trip.TripSummary{lisbonNew}, kind: RouteSearch},
		{name: "accent folded", msg: "remove the zoo from my Belem trip", owned: []trip.TripSummary{belem, porto}, kind: RouteEdit, edit: belem.ID},
		{name: "short fragment never matches", msg: "add a bar in Li", owned: []trip.TripSummary{kept("Li", "Li", 1), porto}, kind: RouteSearch},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			own := &fakeOwned{trips: tc.owned}
			s := NewService(Deps{Owned: own, SessionTrips: fakeSessionTrips{t: tc.session}})
			got, err := s.Route(context.Background(), RouteInput{
				UserID: user, TripID: tc.tripID, SessionID: sess, Message: tc.msg, SessionFollowUps: tc.follow,
			})
			require.NoError(t, err)
			assert.Equal(t, tc.kind, got.Kind)
			assert.Equal(t, tc.fromSes, got.FromSession)
			if tc.kind == RouteEdit && tc.edit != uuid.Nil {
				assert.Equal(t, tc.edit, got.TripID)
			}
			if tc.cands != nil {
				var ids []uuid.UUID
				for _, c := range got.Candidates {
					ids = append(ids, c.ID)
				}
				assert.Equal(t, tc.cands, ids)
			}
			assert.LessOrEqual(t, len(got.Candidates), 5)
		})
	}
}

func TestRouteWithoutDeps(t *testing.T) {
	s := NewService(Deps{})
	id := uuid.New()
	got, err := s.Route(context.Background(), RouteInput{TripID: id, Message: "add a bar to my trip"})
	require.NoError(t, err)
	assert.Equal(t, Route{Kind: RouteEdit, TripID: id}, got)
	got, err = s.Route(context.Background(), RouteInput{Message: "add a bar to my trip"})
	require.NoError(t, err)
	assert.Equal(t, RouteSearch, got.Kind)
}

func TestRouteDoesNotListTripsWithoutAVerb(t *testing.T) {
	own := &fakeOwned{trips: []trip.TripSummary{kept("Rome", "Rome", 1)}}
	s := NewService(Deps{Owned: own, SessionTrips: fakeSessionTrips{}})
	got, err := s.Route(context.Background(), RouteInput{UserID: uuid.New(), Message: "plan a trip to Rome"})
	require.NoError(t, err)
	assert.Equal(t, RouteSearch, got.Kind)
	assert.Zero(t, own.calls, "no edit verb: the trip list is never read")
}

// sessionTripsFailingAfter answers the first n lookups, then fails.
type sessionTripsFailingAfter struct {
	t     *trip.Trip
	n     int
	calls int
}

func (f *sessionTripsFailingAfter) LatestForSession(context.Context, uuid.UUID, uuid.UUID) (*trip.Trip, error) {
	f.calls++
	if f.calls > f.n {
		return nil, errors.New("db down")
	}
	return f.t, nil
}

// An error from the conflict check is the whole answer: never a target
// alongside it.
func TestRouteErrorCarriesNoRoute(t *testing.T) {
	user := uuid.New()
	session := &trip.Trip{ID: uuid.New(), UserID: user, CityName: "Lisbon", Title: "Lisbon"}
	own := &fakeOwned{trips: []trip.TripSummary{draft("Faro", "Faro", 0)}}
	st := &sessionTripsFailingAfter{t: session, n: 1}
	s := NewService(Deps{Owned: own, SessionTrips: st})
	got, err := s.Route(context.Background(), RouteInput{
		UserID: user, SessionID: uuid.New(), Message: "add the Faro beach", SessionFollowUps: true,
	})
	require.Error(t, err)
	assert.Equal(t, 2, st.calls, "the second lookup is the conflict check's")
	assert.Equal(t, Route{}, got)
}
