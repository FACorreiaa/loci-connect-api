package tripaction

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/flights"
	"github.com/FACorreiaa/loci-connect-api/pkg/geocode"
)

// --- fakes ---

type memStore struct{ byID map[uuid.UUID]*Proposal }

func (m *memStore) Create(_ context.Context, p *Proposal) error {
	p.ID, p.Status, p.CreatedAt = uuid.New(), StatusPending, time.Now()
	cp := *p
	m.byID[p.ID] = &cp
	return nil
}

func (m *memStore) Get(_ context.Context, id, userID uuid.UUID) (*Proposal, error) {
	p, ok := m.byID[id]
	if !ok || p.UserID != userID {
		return nil, ErrNotFound
	}
	cp := *p
	return &cp, nil
}

func (m *memStore) Transition(ctx context.Context, id uuid.UUID, from, to Status) error {
	if err := ctx.Err(); err != nil {
		return err // like pgx on a dead context
	}
	p, ok := m.byID[id]
	if !ok || p.Status != from {
		return ErrNotPending
	}
	p.Status = to
	return nil
}

func (m *memStore) DismissPending(_ context.Context, tripID uuid.UUID, kind Kind) error {
	for _, p := range m.byID {
		if p.TripID == tripID && p.Status == StatusPending && p.Action.Kind == kind {
			p.Status = StatusDismissed
		}
	}
	return nil
}

type fakeTrips struct{ t *trip.Trip }

func (f *fakeTrips) GetTrip(_ context.Context, id, userID uuid.UUID) (*trip.Trip, error) {
	if f.t.ID != id || f.t.UserID != userID {
		return nil, trip.ErrNotFound
	}
	cp := *f.t
	return &cp, nil
}

// fakePlans records what was applied; version moves like the real service.
type fakePlans struct {
	trips    *fakeTrips
	applied  []string
	replaced [][]trip.TripDay // the days each ReplaceDays was given
	edits    []editCall
	fail     error
}

func (f *fakePlans) bump(base int64, what string) (*trip.Trip, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	if f.trips.t.Version != base {
		return nil, trip.ErrVersionConflict
	}
	f.trips.t.Version++
	f.applied = append(f.applied, what)
	cp := *f.trips.t
	return &cp, nil
}

func (f *fakePlans) SetDates(_ context.Context, _, _ uuid.UUID, base int64, _, _ time.Time) (*trip.Trip, error) {
	return f.bump(base, "dates")
}

func (f *fakePlans) SetStay(_ context.Context, _, _ uuid.UUID, base int64, s trip.TripStay) (*trip.Trip, error) {
	return f.bump(base, "stay:"+s.Name)
}

func (f *fakePlans) AddFlight(_ context.Context, _, _ uuid.UUID, base int64, _ trip.TripFlight) (*trip.Trip, error) {
	return f.bump(base, "flight")
}

func (f *fakePlans) ReplaceDays(_ context.Context, _, _ uuid.UUID, base int64, days []trip.TripDay) (*trip.Trip, error) {
	f.replaced = append(f.replaced, days)
	return f.bump(base, "days")
}

func (f *fakePlans) AddStop(_ context.Context, _, _ uuid.UUID, base int64, _ uuid.UUID, stop trip.TripStop) (*trip.Trip, error) {
	return f.bump(base, "add_stop:"+stop.Name)
}

func (f *fakePlans) RemoveStop(_ context.Context, _, _ uuid.UUID, base int64, _ uuid.UUID) (*trip.Trip, error) {
	return f.bump(base, "remove_stop")
}

func (f *fakePlans) ReplaceStop(_ context.Context, _, _ uuid.UUID, base int64, _ uuid.UUID, r trip.TripStop) (*trip.Trip, error) {
	return f.bump(base, "replace_stop:"+r.Name)
}

func (f *fakePlans) MoveStop(_ context.Context, _, _ uuid.UUID, base int64, _, _ uuid.UUID, to int) (*trip.Trip, error) {
	return f.bump(base, fmt.Sprintf("move_stop:%d", to))
}

// editCall is one EditStops the fake saw.
type editCall struct {
	base int64
	meta trip.EditMeta
	ops  []trip.StopOp
}

// EditStops applies ops to a copy of the trip's days, minting a new id for
// every stop it adds or swaps in, as the repository does on save: an id the
// caller put on an op's stop never comes back. A skip or retime of a stop
// that is not open is refused, as the real one does.
func (f *fakePlans) EditStops(_ context.Context, _, _ uuid.UUID, base int64, meta trip.EditMeta, ops []trip.StopOp) (*trip.Trip, error) {
	f.edits = append(f.edits, editCall{base: base, meta: meta, ops: ops})
	if f.fail != nil {
		return nil, f.fail
	}
	if f.trips.t.Version != base {
		return nil, trip.ErrVersionConflict
	}
	days := make([]trip.TripDay, len(f.trips.t.Days))
	for i, d := range f.trips.t.Days {
		d.Stops = append([]trip.TripStop(nil), d.Stops...)
		days[i] = d
	}
	dayAt := func(id uuid.UUID) int {
		for i := range days {
			if days[i].ID == id {
				return i
			}
		}
		return -1
	}
	stopAt := func(id uuid.UUID) (int, int) {
		for di := range days {
			for si := range days[di].Stops {
				if days[di].Stops[si].ID == id {
					return di, si
				}
			}
		}
		return -1, -1
	}
	for _, op := range ops {
		switch op.Kind {
		case trip.StopAdd:
			di := dayAt(op.DayID)
			if di < 0 {
				return nil, trip.ErrDayNotFound
			}
			st := op.Stop
			st.ID = uuid.New()
			days[di].Stops = append(days[di].Stops, st)
		case trip.StopRemove, trip.StopReplace, trip.StopMoveOp:
			di, si := stopAt(op.StopID)
			if di < 0 {
				return nil, trip.ErrStopNotFound
			}
			// As stop_edits.go: a fix never replaces or moves a marked stop.
			if op.Kind != trip.StopRemove && meta.Source == trip.FixSource && !days[di].Stops[si].Open() {
				return nil, trip.ErrStopNotOpen
			}
			switch op.Kind {
			case trip.StopReplace:
				st := op.Stop
				st.ID = uuid.New()
				days[di].Stops[si] = st
			default:
				moved := days[di].Stops[si]
				days[di].Stops = append(days[di].Stops[:si], days[di].Stops[si+1:]...)
				if op.Kind == trip.StopMoveOp {
					to := dayAt(op.ToDayID)
					if to < 0 {
						return nil, trip.ErrDayNotFound
					}
					days[to].Stops = append(days[to].Stops, moved)
				}
			}
		case trip.StopSkip, trip.StopRetime:
			// As stop_edits.go: a stop already marked is refused, so a
			// fix that meets a tick plans again.
			di, si := stopAt(op.StopID)
			if di < 0 {
				return nil, trip.ErrStopNotFound
			}
			st := &days[di].Stops[si]
			if !st.Open() {
				return nil, trip.ErrStopNotOpen
			}
			if op.Kind == trip.StopSkip {
				if meta.Source != trip.FixSource {
					return nil, trip.ErrInvalidEdit
				}
				st.Status = trip.StopStatusSkipped
				continue
			}
			if op.Start != nil {
				v := *op.Start
				st.StartMinute = &v
			}
			if op.Duration != nil {
				v := *op.Duration
				st.DurationMinutes = &v
			}
		}
	}
	f.trips.t.Days = days
	return f.bump(base, fmt.Sprintf("edit_stops:%s:%d", meta.Source, len(ops)))
}

func (f *fakePlans) FlightLinks(q flights.Query) ([]flights.Link, error) {
	return flights.DeepLinks{}.Links(q), nil
}

type fakeHotels struct{ found []locitypes.POIDetailedInfo }

func (f fakeHotels) GetNearbyHotels(context.Context, uuid.UUID, float64, float64, float64, string, string) ([]locitypes.POIDetailedInfo, error) {
	return f.found, nil
}

type fakePlaces struct{}

func (fakePlaces) Search(context.Context, string, int) ([]geocode.Place, error) {
	return []geocode.Place{{Lat: 38.72, Lon: -9.14}}, nil
}

type fakeRegen struct {
	calls  int
	err    error
	parent uuid.UUID
	cancel context.CancelFunc
}

func (f *fakeRegen) GenerateDays(_ context.Context, _, parent uuid.UUID, _ string, _ int) ([]trip.TripDay, error) {
	f.calls++
	f.parent = parent
	if f.cancel != nil {
		f.cancel() // the client went away mid re-plan
		return nil, context.Canceled
	}
	return []trip.TripDay{{DayNumber: 1}}, f.err
}

type fakeSessions struct {
	owner  uuid.UUID
	posted []string
}

func (f *fakeSessions) GetSession(_ context.Context, id uuid.UUID) (*locitypes.ChatSession, error) {
	return &locitypes.ChatSession{ID: id, UserID: f.owner}, nil
}

func (f *fakeSessions) AddMessageToSession(_ context.Context, _ uuid.UUID, m locitypes.ConversationMessage) error {
	f.posted = append(f.posted, m.Content)
	return nil
}

type fixture struct {
	svc      *Service
	store    *memStore
	plans    *fakePlans
	regen    *fakeRegen
	sessions *fakeSessions
	uid, tid uuid.UUID
	now      time.Time
}

func newFixture(t *testing.T, reply string, hotels []locitypes.POIDetailedInfo) *fixture {
	t.Helper()
	uid, tid := uuid.New(), uuid.New()
	trips := &fakeTrips{t: &trip.Trip{ID: tid, UserID: uid, CityName: "Lisbon", Version: 3, Days: make([]trip.TripDay, 3)}}
	f := &fixture{
		store: &memStore{byID: map[uuid.UUID]*Proposal{}}, plans: &fakePlans{trips: trips},
		regen: &fakeRegen{}, sessions: &fakeSessions{owner: uid}, uid: uid, tid: tid,
		now: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC),
	}
	f.svc = NewService(Deps{
		LLM: &scripted{replies: []string{reply, reply, reply}}, Store: f.store, Trips: trips, Plans: f.plans,
		Hotels: fakeHotels{found: hotels}, Places: fakePlaces{}, Regen: f.regen, Sessions: f.sessions,
		Meter:  Unmetered,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return f.now },
	})
	return f
}

const allFour = `{"actions":[
 {"kind":"set_dates","start_date":"2026-11-12","end_date":"2026-11-17"},
 {"kind":"search_hotels","city":"Lisbon","min_stars":4,"max_stars":4},
 {"kind":"regenerate_days","days":6},
 {"kind":"search_flights","origin":{"name":"New York","iata":"JFK"},"destination":{"name":"Lisbon","iata":"LIS"},"depart":"2026-11-12","return":"2026-11-17","passengers":2}]}`

var lisbonHotels = []locitypes.POIDetailedInfo{
	{ID: uuid.New(), Name: "Pestana Palace", StarRating: "5", Rating: 4.8, Website: "https://pestana.example"},
	{ID: uuid.New(), Name: "Hotel Avenida", StarRating: "4 stars", Rating: 4.1, Website: "http://avenida.example"},
	{Name: "Generated Inn", StarRating: "4.5", Rating: 4.6},
	{ID: uuid.New(), Name: "No Stars", Rating: 4.9},
}

// --- Propose ---

func TestPropose_OneProposalPerActionWithOptions(t *testing.T) {
	f := newFixture(t, allFour, lisbonHotels)
	sid := uuid.New()
	got, err := f.svc.Propose(context.Background(), f.uid, f.tid, sid, "the lot")
	require.NoError(t, err)
	require.Len(t, got, 4)
	require.Len(t, f.store.byID, 4, "every proposal is stored")
	require.Equal(t, sid, got[0].SessionID)
	require.Equal(t, f.now.Add(proposalTTL), got[0].ExpiresAt)

	hotels := got[1]
	require.Equal(t, KindSearchHotels, hotels.Action.Kind)
	require.Len(t, hotels.Options, 2, "4..4 keeps the 4.5 and the 4; drops the 5 and the unrated")
	require.Equal(t, "Generated Inn", hotels.Options[0].Stay.Name, "best rated first")
	require.Empty(t, hotels.Options[0].Stay.POIID, "a generated hotel has no POI id")
	require.Equal(t, "4.5", hotels.Options[0].Stay.StarRating)
	require.Nil(t, hotels.Options[1].Stay.BookingURL, "an http site is not a booking link")

	flight := got[3]
	require.Len(t, flight.Options, 1)
	require.NotEmpty(t, flight.Options[0].Flight.Links)
	require.EqualValues(t, 2, flight.Options[0].Flight.Passengers)
}

func TestPropose_NothingAskedIsNoProposals(t *testing.T) {
	f := newFixture(t, `{"actions":[]}`, nil)
	got, err := f.svc.Propose(context.Background(), f.uid, f.tid, uuid.Nil, "what's good for dinner?")
	require.NoError(t, err)
	require.Empty(t, got)
	require.Empty(t, f.store.byID)
}

func TestPropose_SomeoneElsesTripOrSession(t *testing.T) {
	f := newFixture(t, allFour, nil)
	_, err := f.svc.Propose(context.Background(), uuid.New(), f.tid, uuid.Nil, "x")
	require.ErrorIs(t, err, trip.ErrNotFound)

	f.sessions.owner = uuid.New()
	got, err := f.svc.Propose(context.Background(), f.uid, f.tid, uuid.New(), "x")
	require.NoError(t, err)
	require.Equal(t, uuid.Nil, got[0].SessionID, "a session the caller does not own is not used")
}

func TestPropose_NoHotelsFound(t *testing.T) {
	f := newFixture(t, `{"actions":[{"kind":"search_hotels","city":"Lisbon","min_stars":5,"max_stars":5}]}`, lisbonHotels[1:])
	got, err := f.svc.Propose(context.Background(), f.uid, f.tid, uuid.Nil, "5 stars")
	require.NoError(t, err)
	require.Empty(t, got[0].Options)
	require.Contains(t, got[0].Summary, "No 5★ hotels")
}

// --- Apply / Dismiss ---

func proposeAll(t *testing.T, f *fixture) []Proposal {
	t.Helper()
	got, err := f.svc.Propose(context.Background(), f.uid, f.tid, uuid.New(), "the lot")
	require.NoError(t, err)
	return got
}

func intp(i int) *int { return &i }

func TestApply_EachKind(t *testing.T) {
	f := newFixture(t, allFour, lisbonHotels)
	ps := proposeAll(t, f)
	ctx := context.Background()

	tr, msg, err := f.svc.Apply(ctx, f.uid, ps[0].ID, nil, 3)
	require.NoError(t, err)
	require.NotNil(t, msg)
	_, _, err = f.svc.Apply(ctx, f.uid, ps[1].ID, intp(1), tr.Version)
	require.NoError(t, err)
	_, _, err = f.svc.Apply(ctx, f.uid, ps[2].ID, nil, 5)
	require.NoError(t, err)
	_, _, err = f.svc.Apply(ctx, f.uid, ps[3].ID, nil, 6)
	require.NoError(t, err)

	require.Equal(t, []string{"dates", "stay:Hotel Avenida", "days", "flight"}, f.plans.applied)
	require.Len(t, f.sessions.posted, 4, "each confirmation lands in the thread")
}

func TestApply_OnlyOnce(t *testing.T) {
	f := newFixture(t, allFour, lisbonHotels)
	ps := proposeAll(t, f)
	ctx := context.Background()
	_, _, err := f.svc.Apply(ctx, f.uid, ps[0].ID, nil, 3)
	require.NoError(t, err)
	_, _, err = f.svc.Apply(ctx, f.uid, ps[0].ID, nil, 4)
	require.ErrorIs(t, err, ErrNotPending)

	require.NoError(t, f.svc.Dismiss(ctx, f.uid, ps[1].ID))
	_, _, err = f.svc.Apply(ctx, f.uid, ps[1].ID, intp(0), 4)
	require.ErrorIs(t, err, ErrNotPending, "dismissed stays dismissed")
	require.Equal(t, []string{"dates"}, f.plans.applied)
}

func TestApply_Refusals(t *testing.T) {
	f := newFixture(t, allFour, lisbonHotels)
	ps := proposeAll(t, f)
	ctx := context.Background()

	_, _, err := f.svc.Apply(ctx, uuid.New(), ps[0].ID, nil, 3)
	require.ErrorIs(t, err, ErrNotFound, "someone else's proposal")

	_, _, err = f.svc.Apply(ctx, f.uid, ps[1].ID, nil, 3)
	require.ErrorIs(t, err, ErrNoOption, "hotels need a pick")
	_, _, err = f.svc.Apply(ctx, f.uid, ps[1].ID, intp(9), 3)
	require.ErrorIs(t, err, ErrNoOption)

	f.now = f.now.Add(25 * time.Hour)
	_, _, err = f.svc.Apply(ctx, f.uid, ps[0].ID, nil, 3)
	require.ErrorIs(t, err, ErrExpired)
	require.Empty(t, f.plans.applied)
}

func TestApply_StaleRePlanNeverGenerates(t *testing.T) {
	f := newFixture(t, allFour, nil)
	ps := proposeAll(t, f)
	_, _, err := f.svc.Apply(context.Background(), f.uid, ps[2].ID, nil, 2)
	require.ErrorIs(t, err, trip.ErrVersionConflict)
	require.Zero(t, f.regen.calls, "the slow generation never runs on a stale trip")
	_, _, err = f.svc.Apply(context.Background(), f.uid, ps[2].ID, nil, 3)
	require.NoError(t, err, "the refusal gave the proposal back")
}

func TestApply_FailureGivesTheProposalBack(t *testing.T) {
	f := newFixture(t, allFour, nil)
	ps := proposeAll(t, f)
	f.regen.err = errors.New("model down")
	_, _, err := f.svc.Apply(context.Background(), f.uid, ps[2].ID, nil, 3)
	require.Error(t, err)
	require.Equal(t, StatusPending, f.store.byID[ps[2].ID].Status)
}

func TestApply_MultiCityRePlanIsRefused(t *testing.T) {
	f := newFixture(t, `{"actions":[]}`, nil)
	f.plans.trips.t.Cities = []trip.TripCity{{CityName: "Lisbon"}, {CityName: "Porto"}}
	p := &Proposal{UserID: f.uid, TripID: f.tid, Action: Action{Kind: KindRegenerateDays, Days: 4}, ExpiresAt: f.now.Add(time.Hour)}
	require.NoError(t, f.store.Create(context.Background(), p))
	_, _, err := f.svc.Apply(context.Background(), f.uid, p.ID, nil, 3)
	require.ErrorIs(t, err, trip.ErrInvalidEdit)
	require.Zero(t, f.regen.calls)
}

// A multi-city trip is never offered a re-plan card it could only refuse.
func TestPropose_NoRePlanCardOnAMultiCityTrip(t *testing.T) {
	f := newFixture(t, `{"actions":[{"kind":"regenerate_days","days":4},{"kind":"set_dates","start_date":"2026-11-12","end_date":"2026-11-15"}]}`, nil)
	f.plans.trips.t.Cities = []trip.TripCity{{CityName: "Lisbon"}, {CityName: "Porto"}}
	got, err := f.svc.Propose(context.Background(), f.uid, f.tid, uuid.Nil, "4 days, 12 to 15 Nov")
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, KindSetDates, got[0].Action.Kind)
}

// The client going away mid re-plan (or the RPC deadline) must not strand
// the proposal as applied: giving it back cannot share the dead context.
func TestApply_CancelledRePlanGivesTheProposalBack(t *testing.T) {
	f := newFixture(t, allFour, nil)
	ps := proposeAll(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	f.regen.cancel = cancel
	_, _, err := f.svc.Apply(ctx, f.uid, ps[2].ID, nil, 3)
	require.Error(t, err)
	require.Equal(t, StatusPending, f.store.byID[ps[2].ID].Status)
}

// A re-plan's generated session hangs under the trip's own thread, so it
// never shows up as a search of its own in the history.
func TestApply_RePlanHangsUnderTheTripsSession(t *testing.T) {
	f := newFixture(t, allFour, nil)
	src := uuid.New()
	s := src.String()
	f.plans.trips.t.SourceSessionID = &s
	ps := proposeAll(t, f)
	_, _, err := f.svc.Apply(context.Background(), f.uid, ps[2].ID, nil, 3)
	require.NoError(t, err)
	require.Equal(t, src, f.regen.parent)
}

func TestApplyCurrent_UsesTheTripsVersionNow(t *testing.T) {
	f := newFixture(t, allFour, lisbonHotels)
	ps := proposeAll(t, f)
	f.plans.trips.t.Version = 9 // edited elsewhere since the proposal
	tr, msg, err := f.svc.ApplyCurrent(context.Background(), f.uid, ps[0].ID, nil)
	require.NoError(t, err)
	require.EqualValues(t, 10, tr.Version)
	require.NotNil(t, msg)
	_, _, err = f.svc.ApplyCurrent(context.Background(), f.uid, ps[0].ID, nil)
	require.ErrorIs(t, err, ErrNotPending, "still applied once")
	_, _, err = f.svc.ApplyCurrent(context.Background(), uuid.New(), ps[1].ID, intp(0))
	require.ErrorIs(t, err, ErrNotFound)
}

// --- re-plan metering ---

// countingMeter records what was spent and refunded, and refuses a unit on demand.
type countingMeter struct {
	mu          sync.Mutex
	spends      map[Unit]int
	refunds     map[Unit]int
	refuse      map[Unit]*LimitError
	refundCtxOK bool
}

func newCountingMeter() *countingMeter {
	return &countingMeter{spends: map[Unit]int{}, refunds: map[Unit]int{}, refuse: map[Unit]*LimitError{}, refundCtxOK: true}
}

func (m *countingMeter) Spend(_ context.Context, _ uuid.UUID, u Unit) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.spends[u]++
	if le := m.refuse[u]; le != nil {
		return le
	}
	return nil
}

func (m *countingMeter) Refund(ctx context.Context, _ uuid.UUID, u Unit) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refunds[u]++
	if ctx.Err() != nil {
		m.refundCtxOK = false
	}
}

func (m *countingMeter) net(u Unit) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.spends[u] - m.refunds[u]
}

func replanFixture(t *testing.T) (*fixture, *countingMeter, *Proposal) {
	t.Helper()
	f := newFixture(t, `{"actions":[]}`, nil)
	m := newCountingMeter()
	f.svc.d.Meter = m
	p := &Proposal{UserID: f.uid, TripID: f.tid, Action: Action{Kind: KindRegenerateDays, Days: 4}, ExpiresAt: f.now.Add(time.Hour)}
	require.NoError(t, f.store.Create(context.Background(), p))
	return f, m, p
}

func TestReplanAtTheCapIsRefused(t *testing.T) {
	f, m, p := replanFixture(t)
	m.refuse[UnitReplan] = &LimitError{Unit: UnitReplan, Limit: 3}
	_, _, err := f.svc.Apply(context.Background(), f.uid, p.ID, nil, 3)
	var le *LimitError
	require.ErrorAs(t, err, &le)
	require.Equal(t, StatusPending, f.store.byID[p.ID].Status, "a refusal leaves the card pending")
	require.Zero(t, f.regen.calls)
	require.Zero(t, m.refunds[UnitReplan], "nothing was taken, so nothing is given back")
}

func TestFailedReplanIsRefunded(t *testing.T) {
	t.Run("generation error", func(t *testing.T) {
		f, m, p := replanFixture(t)
		f.regen.err = errors.New("model down")
		_, _, err := f.svc.Apply(context.Background(), f.uid, p.ID, nil, 3)
		require.Error(t, err)
		require.Equal(t, 1, m.spends[UnitReplan])
		require.Equal(t, 1, m.refunds[UnitReplan])
		require.Equal(t, StatusPending, f.store.byID[p.ID].Status)
	})
	t.Run("stale base version", func(t *testing.T) {
		f, m, p := replanFixture(t)
		_, _, err := f.svc.Apply(context.Background(), f.uid, p.ID, nil, 2)
		require.ErrorIs(t, err, trip.ErrVersionConflict)
		require.Equal(t, 1, m.spends[UnitReplan])
		require.Equal(t, 1, m.refunds[UnitReplan])
		require.Equal(t, StatusPending, f.store.byID[p.ID].Status)
	})
	t.Run("multi-city trip", func(t *testing.T) {
		f, m, p := replanFixture(t)
		f.plans.trips.t.Cities = []trip.TripCity{{CityName: "Lisbon"}, {CityName: "Porto"}}
		_, _, err := f.svc.Apply(context.Background(), f.uid, p.ID, nil, 3)
		require.ErrorIs(t, err, trip.ErrInvalidEdit)
		require.Zero(t, m.net(UnitReplan))
	})
	t.Run("cancelled request still gets the unit back", func(t *testing.T) {
		f, m, p := replanFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		f.regen.cancel = cancel
		_, _, err := f.svc.Apply(ctx, f.uid, p.ID, nil, 3)
		require.Error(t, err)
		require.Equal(t, 1, m.refunds[UnitReplan])
		require.True(t, m.refundCtxOK, "Refund must not see the cancelled request context")
	})
	t.Run("a success keeps the unit", func(t *testing.T) {
		f, m, p := replanFixture(t)
		_, _, err := f.svc.Apply(context.Background(), f.uid, p.ID, nil, 3)
		require.NoError(t, err)
		require.Equal(t, 1, m.net(UnitReplan))
	})
}

// gatedStore makes concurrent Applies all read the proposal as pending before
// any of them claims it, so exactly one wins the Transition.
type gatedStore struct {
	mu      sync.Mutex
	inner   *memStore
	arrived int
	want    int
	release chan struct{}
}

func (g *gatedStore) Create(ctx context.Context, p *Proposal) error { return g.inner.Create(ctx, p) }

func (g *gatedStore) Get(ctx context.Context, id, userID uuid.UUID) (*Proposal, error) {
	g.mu.Lock()
	p, err := g.inner.Get(ctx, id, userID)
	g.arrived++
	if g.arrived == g.want {
		close(g.release)
	}
	g.mu.Unlock()
	<-g.release
	return p, err
}

func (g *gatedStore) DismissPending(ctx context.Context, tripID uuid.UUID, kind Kind) error {
	return g.inner.DismissPending(ctx, tripID, kind)
}

func (g *gatedStore) Transition(ctx context.Context, id uuid.UUID, from, to Status) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.inner.Transition(ctx, id, from, to)
}

func TestDoubleTappedReplanCostsOne(t *testing.T) {
	f, m, p := replanFixture(t)
	gate := &gatedStore{inner: f.store, want: 2, release: make(chan struct{})}
	f.svc.d.Store = gate
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, errs[i] = f.svc.Apply(context.Background(), f.uid, p.ID, nil, 3)
		}()
	}
	wg.Wait()
	var failed int
	for _, err := range errs {
		if err != nil {
			require.ErrorIs(t, err, ErrNotPending)
			failed++
		}
	}
	require.Equal(t, 1, failed)
	require.Equal(t, 1, f.regen.calls, "the re-plan ran once")
	require.Equal(t, 2, m.spends[UnitReplan])
	require.Equal(t, 1, m.net(UnitReplan), "the loser's unit went back")
}

func TestReplanNilMeterFailsClosed(t *testing.T) {
	f, _, p := replanFixture(t)
	f.svc.d.Meter = nil
	_, _, err := f.svc.Apply(context.Background(), f.uid, p.ID, nil, 3)
	require.ErrorIs(t, err, ErrNoMeter)
	require.Zero(t, f.regen.calls)
	require.Equal(t, StatusPending, f.store.byID[p.ID].Status)

	dayID := uuid.New()
	add := &Proposal{
		UserID: f.uid, TripID: f.tid, ExpiresAt: f.now.Add(time.Hour),
		Action: Action{Kind: KindAddStop, DayID: dayID.String(), Stop: &trip.TripStop{Name: "Alfama"}},
	}
	require.NoError(t, f.store.Create(context.Background(), add))
	_, _, err = f.svc.Apply(context.Background(), f.uid, add.ID, nil, 3)
	require.NoError(t, err, "a card that costs nothing needs no meter")
}

func TestNilMeterFailsClosed(t *testing.T) {
	f := newFixture(t, allFour, nil)
	f.svc.d.Meter = nil
	ps := proposeAll(t, f)
	_, _, err := f.svc.Apply(context.Background(), f.uid, ps[2].ID, nil, 3)
	require.ErrorIs(t, err, ErrNoMeter)
	require.Zero(t, f.regen.calls)
}

func TestOtherCardsConfirmFreeOfReplan(t *testing.T) {
	f := newFixture(t, allFour, nil)
	m := newCountingMeter()
	f.svc.d.Meter = m
	ps := proposeAll(t, f)
	ctx := context.Background()
	add := &Proposal{
		UserID: f.uid, TripID: f.tid, ExpiresAt: f.now.Add(time.Hour),
		Action: Action{Kind: KindAddStop, DayID: uuid.NewString(), Stop: &trip.TripStop{Name: "Alfama"}},
	}
	require.NoError(t, f.store.Create(ctx, add))

	v := int64(3)
	_, _, err := f.svc.Apply(ctx, f.uid, add.ID, nil, v)
	require.NoError(t, err)
	v++
	for _, p := range ps {
		if p.Action.Kind != KindSetDates && p.Action.Kind != KindSearchFlights {
			continue
		}
		_, _, err = f.svc.Apply(ctx, f.uid, p.ID, nil, v)
		require.NoError(t, err, p.Action.Kind)
		v++
	}
	require.Equal(t, []string{"add_stop:Alfama", "dates", "flight"}, f.plans.applied)
	require.Empty(t, m.spends, "only a re-plan spends")
}
