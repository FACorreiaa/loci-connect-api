package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/common"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

type fakeSessionTrips struct {
	trip  *trip.Trip
	err   error
	calls int
}

func (f *fakeSessionTrips) LatestForSession(context.Context, uuid.UUID, uuid.UUID) (*trip.Trip, error) {
	f.calls++
	return f.trip, f.err
}

func TestSessionTripToKeep(t *testing.T) {
	session, tripID := uuid.New(), uuid.New()
	lisbon := &trip.Trip{ID: tripID, CityName: "Lisbon"}
	resumed := common.ChatContext{UserID: uuid.New(), SessionID: session, RequestedSessionID: session, CityName: "lisbon "}
	svc := func(f *fakeSessionTrips) *ServiceImpl {
		l := &ServiceImpl{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
		if f != nil {
			l.SetSessionTrips(f)
		}
		return l
	}

	t.Run("a follow-up in a session with a trip keeps that trip", func(t *testing.T) {
		require.Equal(t, tripID, svc(&fakeSessionTrips{trip: lisbon}).sessionTripToKeep(context.Background(), resumed))
	})

	t.Run("a first generation has nothing to keep and is not looked up", func(t *testing.T) {
		f := &fakeSessionTrips{trip: lisbon}
		fresh := resumed
		fresh.RequestedSessionID = uuid.Nil
		require.Equal(t, uuid.Nil, svc(f).sessionTripToKeep(context.Background(), fresh))
		require.Zero(t, f.calls)
	})

	t.Run("a requested session that could not be resumed is a new session", func(t *testing.T) {
		f := &fakeSessionTrips{trip: lisbon}
		other := resumed
		other.SessionID = uuid.New()
		require.Equal(t, uuid.Nil, svc(f).sessionTripToKeep(context.Background(), other))
		require.Zero(t, f.calls)
	})

	t.Run("another city in the same session still gets its own trip", func(t *testing.T) {
		warsaw := resumed
		warsaw.CityName = "Warsaw"
		require.Equal(t, uuid.Nil, svc(&fakeSessionTrips{trip: lisbon}).sessionTripToKeep(context.Background(), warsaw))
	})

	t.Run("no trip yet, or a failed lookup, saves as before", func(t *testing.T) {
		require.Equal(t, uuid.Nil, svc(&fakeSessionTrips{err: trip.ErrNotFound}).sessionTripToKeep(context.Background(), resumed))
		require.Equal(t, uuid.Nil, svc(&fakeSessionTrips{err: errors.New("db down")}).sessionTripToKeep(context.Background(), resumed))
	})

	t.Run("a turn bound to a trip, or told not to save, is left alone", func(t *testing.T) {
		f := &fakeSessionTrips{trip: lisbon}
		bound := resumed
		bound.TripID = uuid.New()
		require.Equal(t, uuid.Nil, svc(f).sessionTripToKeep(context.Background(), bound))
		quiet := resumed
		quiet.SuppressTripSave = true
		require.Equal(t, uuid.Nil, svc(f).sessionTripToKeep(context.Background(), quiet))
		require.Zero(t, f.calls)
	})

	t.Run("without the lookup wired nothing changes", func(t *testing.T) {
		require.Equal(t, uuid.Nil, svc(nil).sessionTripToKeep(context.Background(), resumed))
	})
}

// fakeTripStore is trip.Repository as far as a turn's save goes, with the
// rules the SQL enforces: an update needs the stored version and an owned,
// live trip, and only a "chat" save leaves a draft a draft.
type fakeTripStore struct {
	trip.Repository
	trips   map[uuid.UUID]*trip.Trip
	saves   []tripSave
	saveErr error // every save fails with it, after being recorded
}

type tripSave struct {
	id     uuid.UUID // uuid.Nil: a new trip
	base   int64
	source string
}

func newFakeTripStore(ts ...*trip.Trip) *fakeTripStore {
	f := &fakeTripStore{trips: map[uuid.UUID]*trip.Trip{}}
	for _, t := range ts {
		c := *t
		f.trips[t.ID] = &c
	}
	return f
}

func (f *fakeTripStore) GetTrip(_ context.Context, id, userID uuid.UUID) (*trip.Trip, error) {
	t, ok := f.trips[id]
	if !ok || t.UserID != userID || t.DeletedAt != nil {
		return nil, trip.ErrNotFound
	}
	c := *t
	return &c, nil
}

func (f *fakeTripStore) SaveTrip(_ context.Context, t *trip.Trip, base int64) (*trip.Trip, error) {
	f.saves = append(f.saves, tripSave{id: t.ID, base: base, source: t.ChangeSource})
	if f.saveErr != nil {
		return nil, f.saveErr
	}
	now := time.Now()
	if t.ID == uuid.Nil {
		t.ID, t.Version, t.SavedAt = uuid.New(), 1, nil
	} else {
		stored, ok := f.trips[t.ID]
		if !ok || stored.UserID != t.UserID || stored.DeletedAt != nil {
			return nil, trip.ErrNotFound
		}
		if stored.Version != base {
			return nil, trip.ErrVersionConflict
		}
		t.Version, t.SavedAt = base+1, stored.SavedAt
	}
	if t.ChangeSource != "chat" && t.SavedAt == nil {
		t.SavedAt = &now
	}
	c := *t
	f.trips[t.ID] = &c
	return t, nil
}

// fakeProvenance answers OnlyChatSaves from a trip's snapshot sources.
type fakeProvenance struct {
	sources map[uuid.UUID][]string
	err     error
	calls   int
}

func (f *fakeProvenance) OnlyChatSaves(_ context.Context, tripID uuid.UUID) (bool, error) {
	f.calls++
	if f.err != nil {
		return false, f.err
	}
	srcs := f.sources[tripID]
	for _, s := range srcs {
		if s != "chat" {
			return false, nil
		}
	}
	return len(srcs) > 0, nil
}

type replaceCall struct {
	userID, tripID, sessionID uuid.UUID
	days                      []trip.TripDay
}

type fakePlanReplacer struct {
	calls []replaceCall
	err   error
	none  bool // answer nil, nil, as for a co-planner
}

func (f *fakePlanReplacer) ProposePlanReplace(_ context.Context, userID, tripID, sessionID uuid.UUID, days []trip.TripDay) (*tripaction.Proposal, error) {
	f.calls = append(f.calls, replaceCall{userID, tripID, sessionID, days})
	if f.err != nil || f.none {
		return nil, f.err
	}
	return &tripaction.Proposal{
		ID: uuid.New(), UserID: userID, TripID: tripID, SessionID: sessionID,
		Action:  tripaction.Action{Kind: tripaction.KindReplacePlan, PlanDays: days},
		Summary: "Replace your plan with this: 2 days, 4 stops.", Status: tripaction.StatusPending,
	}, nil
}

// followUp is a resumed Lisbon session whose trip the edit path left alone:
// the generation that follows has a new two-day plan.
type followUp struct {
	l          *ServiceImpl
	store      *fakeTripStore
	replacer   *fakePlanReplacer
	provenance *fakeProvenance
	cc         *common.ChatContext
	ch         chan locitypes.StreamEvent
	lisbon     trip.Trip
	data       *locitypes.AiCityResponse
}

func newFollowUp(t *testing.T, kept bool) *followUp {
	t.Helper()
	userID, session := uuid.New(), uuid.New()
	sessionStr := session.String()
	lisbon := trip.Trip{
		ID: uuid.New(), UserID: userID, CityName: "Lisbon", Title: "Lisbon · 1 day",
		Version: 3, SourceSessionID: &sessionStr,
		Days: []trip.TripDay{{ID: uuid.New(), DayNumber: 1, Stops: []trip.TripStop{{ID: uuid.New(), Name: "Old stop"}}}},
	}
	if kept {
		at := time.Now().Add(-time.Hour)
		lisbon.SavedAt = &at
	}
	f := &followUp{
		store:    newFakeTripStore(&lisbon),
		replacer: &fakePlanReplacer{},
		// Only the chat ever wrote it: the draft a search saved.
		provenance: &fakeProvenance{sources: map[uuid.UUID][]string{lisbon.ID: {"chat", "chat", "chat"}}},
		ch:         make(chan locitypes.StreamEvent, 10),
		lisbon:     lisbon,
	}
	f.l = &ServiceImpl{logger: slog.New(slog.NewTextHandler(io.Discard, nil)), tripRepo: f.store}
	f.l.SetSessionTrips(&fakeSessionTrips{trip: &lisbon})
	f.l.SetPlanReplacer(f.replacer)
	f.l.SetTripProvenance(f.provenance)
	f.cc = &common.ChatContext{
		Ctx: context.Background(), UserID: userID, SessionID: session, RequestedSessionID: session,
		CityName: "lisbon", Domain: locitypes.DomainItinerary, TripDays: 2, EventCh: f.ch,
		FollowUpTripID: lisbon.ID,
	}
	var pois []locitypes.POIDetailedInfo
	for i, name := range []string{"Belém Tower", "Jerónimos", "Alfama", "LX Factory"} {
		pois = append(pois, locitypes.POIDetailedInfo{ID: uuid.New(), Name: name, Day: i/2 + 1})
	}
	f.data = &locitypes.AiCityResponse{AIItineraryResponse: locitypes.AIItineraryResponse{PointsOfInterest: pois}}
	return f
}

// run is the end of a generated turn as runSingleCity runs it: the results
// are persisted (saveTurnTrip, inside persistResults), then completion.
func (f *followUp) run() []locitypes.StreamEvent {
	f.l.saveTurnTrip(context.Background(), context.Background(), f.cc, f.data, "run-1", uuid.Nil)
	f.l.sendCompletionEvent(f.cc)
	return drainEvents(f.ch)
}

func eventTypes(evs []locitypes.StreamEvent) []string {
	out := make([]string, len(evs))
	for i, ev := range evs {
		out[i] = ev.Type
	}
	return out
}

func stopNames(days []trip.TripDay) [][]string {
	var out [][]string
	for _, d := range days {
		var names []string
		for _, st := range d.Stops {
			names = append(names, st.Name)
		}
		out = append(out, names)
	}
	return out
}

var newPlanStops = [][]string{{"Belém Tower", "Jerónimos"}, {"Alfama", "LX Factory"}}

func TestFollowUpReplacesADraft(t *testing.T) {
	f := newFollowUp(t, false)
	evs := f.run()

	require.Equal(t, []tripSave{{id: f.lisbon.ID, base: 3, source: "chat"}}, f.store.saves,
		"one save, on the same trip, from the version it read, as a chat save")
	require.Len(t, f.store.trips, 1, "no second trip")
	got := f.store.trips[f.lisbon.ID]
	require.Equal(t, newPlanStops, stopNames(got.Days))
	require.Nil(t, got.SavedAt, "still a draft")
	require.Equal(t, int64(4), got.Version)
	require.Equal(t, "Lisbon · 2 days", got.Title, "the auto title follows the new plan")
	require.Equal(t, f.lisbon.ID, f.cc.TripID, "completion deep-links to the refreshed trip")
	require.Empty(t, f.replacer.calls, "no proposal")
	require.Equal(t, 1, f.provenance.calls, "only after its history shows nothing but chat saves")
	require.Equal(t, []string{locitypes.EventTypeComplete}, eventTypes(evs))
}

func TestFollowUpOffersToReplaceAKeptTrip(t *testing.T) {
	t.Run("one replace_plan card, before complete", func(t *testing.T) {
		f := newFollowUp(t, true)
		evs := f.run()

		require.Empty(t, f.store.saves, "the kept trip is not written")
		require.Equal(t, f.lisbon, *f.store.trips[f.lisbon.ID], "the kept trip is unchanged")
		require.Equal(t, f.lisbon.ID, f.cc.TripID)

		require.Len(t, f.replacer.calls, 1)
		call := f.replacer.calls[0]
		require.Equal(t, replaceCall{userID: f.cc.UserID, tripID: f.lisbon.ID, sessionID: f.cc.SessionID, days: call.days}, call)
		require.Equal(t, newPlanStops, stopNames(call.days), "the card carries the generated days")

		require.Equal(t, []string{locitypes.EventTypeActionProposal, locitypes.EventTypeComplete}, eventTypes(evs))
		p, ok := evs[0].Data.(tripaction.Proposal)
		require.True(t, ok, "the event carries the proposal, as the card branch's do")
		require.Equal(t, tripaction.KindReplacePlan, p.Action.Kind)
		require.Equal(t, f.lisbon.ID, p.TripID)
		require.Equal(t, p.Summary, evs[0].Message)
	})

	for name, r := range map[string]*fakePlanReplacer{
		"the offer fails":                  {err: errors.New("db down")},
		"no offer is made (not the owner)": {none: true},
		"no replacer is wired (stays nil)": nil,
	} {
		t.Run(name+": no card, the turn still completes", func(t *testing.T) {
			f := newFollowUp(t, true)
			if r == nil {
				f.l.SetPlanReplacer(nil)
			} else {
				f.l.SetPlanReplacer(r)
			}
			evs := f.run()
			require.Empty(t, f.store.saves)
			require.Equal(t, f.lisbon, *f.store.trips[f.lisbon.ID])
			require.Equal(t, f.lisbon.ID, f.cc.TripID)
			require.Equal(t, []string{locitypes.EventTypeComplete}, eventTypes(evs))
		})
	}
}

func TestFollowUpOtherCitySavesItsOwnTrip(t *testing.T) {
	for name, kept := range map[string]bool{"draft": false, "kept": true} {
		t.Run(name, func(t *testing.T) {
			f := newFollowUp(t, kept)
			f.cc.CityName = "Warsaw"
			evs := f.run()

			require.Equal(t, f.lisbon, *f.store.trips[f.lisbon.ID], "the Lisbon trip is left alone")
			require.Len(t, f.store.saves, 1)
			require.Equal(t, tripSave{id: uuid.Nil, base: 0, source: "chat"}, f.store.saves[0], "a new trip, saved as today")
			require.Len(t, f.store.trips, 2)
			require.NotEqual(t, f.lisbon.ID, f.cc.TripID)
			require.Equal(t, "Warsaw", f.store.trips[f.cc.TripID].CityName)
			require.Empty(t, f.replacer.calls)
			require.Equal(t, []string{locitypes.EventTypeComplete}, eventTypes(evs))
		})
	}
}

// With FollowUpTripID unset the save is today's: TestSessionTripToKeep holds
// unchanged, a follow-up keeps the session's trip without writing it, a new
// session saves a new trip, and the replacer is never asked.
func TestFollowUpUnsetIsToday(t *testing.T) {
	for name, kept := range map[string]bool{"draft": false, "kept": true} {
		t.Run(name+": the session's trip is kept as is", func(t *testing.T) {
			f := newFollowUp(t, kept)
			f.cc.FollowUpTripID = uuid.Nil
			evs := f.run()
			require.Empty(t, f.store.saves)
			require.Equal(t, f.lisbon, *f.store.trips[f.lisbon.ID])
			require.Equal(t, f.lisbon.ID, f.cc.TripID)
			require.True(t, f.cc.SuppressTripSave)
			require.Empty(t, f.replacer.calls)
			require.Equal(t, []string{locitypes.EventTypeComplete}, eventTypes(evs))
		})
	}
	t.Run("a new session saves a new trip", func(t *testing.T) {
		f := newFollowUp(t, false)
		f.cc.FollowUpTripID = uuid.Nil
		f.cc.RequestedSessionID = uuid.Nil
		f.run()
		require.Equal(t, []tripSave{{id: uuid.Nil, base: 0, source: "chat"}}, f.store.saves)
		require.Len(t, f.store.trips, 2)
		require.Empty(t, f.replacer.calls)
	})
}

// Where a follow-up's refresh does not apply, the turn saves as it would
// have without one.
func TestFollowUpThatDoesNotApplySavesAsToday(t *testing.T) {
	t.Run("the trip is gone", func(t *testing.T) {
		f := newFollowUp(t, false)
		f.store.trips[f.lisbon.ID].DeletedAt = new(time.Time)
		f.l.SetSessionTrips(&fakeSessionTrips{err: trip.ErrNotFound})
		f.run()
		require.Equal(t, []tripSave{{id: uuid.Nil, base: 0, source: "chat"}}, f.store.saves)
		require.NotEqual(t, f.lisbon.ID, f.cc.TripID)
		require.Empty(t, f.replacer.calls)
	})
	t.Run("the answer is not a plan", func(t *testing.T) {
		f := newFollowUp(t, true)
		f.cc.Domain = locitypes.DomainDining
		f.run()
		require.Empty(t, f.store.saves)
		require.Equal(t, f.lisbon.ID, f.cc.TripID, "kept by sessionTripToKeep, as today")
		require.Empty(t, f.replacer.calls)
	})
	t.Run("a multi-city child run never saves", func(t *testing.T) {
		f := newFollowUp(t, false)
		f.cc.SuppressTripSave = true
		f.run()
		require.Empty(t, f.store.saves)
		require.Equal(t, f.lisbon, *f.store.trips[f.lisbon.ID])
		require.Empty(t, f.replacer.calls)
	})
	t.Run("a multi-city trip is not refreshed with one city's plan", func(t *testing.T) {
		f := newFollowUp(t, false)
		f.store.trips[f.lisbon.ID].Cities = []trip.TripCity{{CityName: "Lisbon"}, {CityName: "Porto"}}
		f.l.SetSessionTrips(&fakeSessionTrips{err: trip.ErrNotFound})
		f.run()
		require.Equal(t, []tripSave{{id: uuid.Nil, base: 0, source: "chat"}}, f.store.saves)
		require.Empty(t, f.replacer.calls)
	})
}

// A draft whose refresh cannot be saved (an edit landed in between) stays
// as it was, and the turn still points at it: never a second trip.
func TestFollowUpDraftSaveFailureKeepsTheDraft(t *testing.T) {
	f := newFollowUp(t, false)
	f.store.saveErr = trip.ErrVersionConflict
	evs := f.run()
	require.Equal(t, []tripSave{{id: f.lisbon.ID, base: 3, source: "chat"}}, f.store.saves, "one attempt, no new trip")
	require.Equal(t, f.lisbon, *f.store.trips[f.lisbon.ID])
	require.Len(t, f.store.trips, 1)
	require.Equal(t, f.lisbon.ID, f.cc.TripID)
	require.Empty(t, f.replacer.calls)
	require.Equal(t, []string{locitypes.EventTypeComplete}, eventTypes(evs))
}

// The handler's FollowUpTripID reaches the city run that persists the plan.
func TestFollowUpTripReachesTheCityRun(t *testing.T) {
	l := newStreamService(t, &TestLLMClient{})
	var ran common.ChatContext
	l.runCityFn = func(cc common.ChatContext) (*locitypes.AiCityResponse, error) {
		ran = cc
		return &locitypes.AiCityResponse{}, nil
	}
	ch := make(chan locitypes.StreamEvent, 10)
	session, tripID := uuid.New(), uuid.New()
	cc := common.ChatContext{
		Ctx: context.Background(), UserID: uuid.New(), Message: "make it more relaxed", CityName: "Lisbon",
		EventCh: ch, SessionID: session, RequestedSessionID: session, FollowUpTripID: tripID,
	}
	require.NoError(t, l.ProcessUnifiedChatMessageStream(cc))
	drainEvents(ch)
	require.Equal(t, tripID, ran.FollowUpTripID)
}

func TestSameTripCity(t *testing.T) {
	lisbonID, portoID := uuid.New(), uuid.New()
	for name, tc := range map[string]struct {
		trip     trip.Trip
		cityName string
		cityID   uuid.UUID
		want     bool
	}{
		"equal ids, whatever the names":     {trip.Trip{CityID: &lisbonID, CityName: "Lisboa"}, "Lisbon", lisbonID, true},
		"different ids, though names match": {trip.Trip{CityID: &portoID, CityName: "Lisbon"}, "Lisbon", lisbonID, false},
		"no trip id: folded names":          {trip.Trip{CityName: "Kraków"}, " krakow ", lisbonID, true},
		"no generated id: folded names":     {trip.Trip{CityID: &lisbonID, CityName: "Lisbon"}, "LISBON", uuid.Nil, true},
		"no ids, other city":                {trip.Trip{CityName: "Lisbon"}, "Warsaw", uuid.Nil, false},
		"an empty name never matches":       {trip.Trip{CityName: ""}, "  ", uuid.Nil, false},
		"a multi-city trip never matches":   {trip.Trip{CityID: &lisbonID, CityName: "Lisbon", Cities: []trip.TripCity{{CityName: "Lisbon"}, {CityName: "Porto"}}}, "Lisbon", lisbonID, false},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.want, sameTripCity(&tc.trip, tc.cityName, tc.cityID))
		})
	}
}

// saved_at alone does not make a draft untouched: un-keeping a trip sets it
// back to NULL. A trip anything but the chat ever wrote is the traveller's,
// and gets the card with its days left alone; so does one whose history
// cannot be read, or with no history check wired.
func TestFollowUpEditedThenUnkeptTripGetsTheCard(t *testing.T) {
	cases := map[string]func(f *followUp){
		"edited, then un-kept": func(f *followUp) {
			f.provenance.sources[f.lisbon.ID] = []string{"chat", "editor", "chat"}
		},
		"the history lookup fails": func(f *followUp) {
			f.provenance.err = errors.New("db down")
		},
		"no history check wired": func(f *followUp) {
			f.l.SetTripProvenance(nil)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFollowUp(t, false)
			setup(f)
			evs := f.run()

			require.Empty(t, f.store.saves, "no silent replace")
			require.Equal(t, f.lisbon, *f.store.trips[f.lisbon.ID], "the trip's days are unchanged")
			require.Equal(t, f.lisbon.ID, f.cc.TripID)
			require.Len(t, f.replacer.calls, 1)
			require.Equal(t, newPlanStops, stopNames(f.replacer.calls[0].days))
			require.Equal(t, []string{locitypes.EventTypeActionProposal, locitypes.EventTypeComplete}, eventTypes(evs))
		})
	}
}
