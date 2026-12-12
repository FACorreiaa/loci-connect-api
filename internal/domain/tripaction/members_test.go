package tripaction

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"testing"
	"time"

	socialv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/social"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/localcontext"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// --- planning-together fakes ---

type memBoard struct {
	*memStore
	reactions map[uuid.UUID]map[uuid.UUID]int
	appliedBy map[uuid.UUID]uuid.UUID
}

func (m *memBoard) GetByID(_ context.Context, id uuid.UUID) (*Proposal, error) {
	p, ok := m.byID[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *p
	return &cp, nil
}

func (m *memBoard) ListForTrip(_ context.Context, tripID uuid.UUID, closedSince *time.Time) ([]Proposal, error) {
	var out []Proposal
	for _, p := range m.byID {
		if p.TripID == tripID && (p.Status == StatusPending || closedSince != nil) {
			out = append(out, *p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *memBoard) React(_ context.Context, proposalID, userID uuid.UUID, value int) error {
	if m.reactions[proposalID] == nil {
		m.reactions[proposalID] = map[uuid.UUID]int{}
	}
	if value == 0 {
		delete(m.reactions[proposalID], userID)
		return nil
	}
	m.reactions[proposalID][userID] = value
	return nil
}

func (m *memBoard) Tallies(_ context.Context, ids []uuid.UUID, viewer uuid.UUID) (map[uuid.UUID]Tally, error) {
	out := map[uuid.UUID]Tally{}
	for _, id := range ids {
		var t Tally
		for who, v := range m.reactions[id] {
			if v > 0 {
				t.Up++
			} else {
				t.Down++
			}
			if who == viewer {
				t.Mine = v
			}
		}
		out[id] = t
	}
	return out, nil
}

func (m *memBoard) MarkApplied(_ context.Context, id, by uuid.UUID) error {
	m.appliedBy[id] = by
	return nil
}

type fakeMembers struct {
	trips    *fakeTrips
	roles    map[uuid.UUID]trip.Role
	mayApply bool
}

func (f *fakeMembers) CoPlannersMayApply(context.Context, uuid.UUID) (bool, error) {
	return f.mayApply, nil
}

func (f *fakeMembers) Resolve(_ context.Context, viewer, tripID uuid.UUID) (*trip.Trip, trip.Role, error) {
	t := f.trips.t
	if t.ID != tripID {
		return nil, trip.RoleNone, trip.ErrNotFound
	}
	role := f.roles[viewer]
	if viewer == t.UserID {
		role = trip.RoleOwner
	}
	if role == trip.RoleNone {
		return nil, trip.RoleNone, trip.ErrNotFound
	}
	cp := *t
	return &cp, role, nil
}

func (f *fakeMembers) Everyone(_ context.Context, t *trip.Trip) ([]uuid.UUID, error) {
	out := []uuid.UUID{t.UserID}
	for id := range f.roles {
		out = append(out, id)
	}
	return out, nil
}

func (f *fakeMembers) PublicUsers(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]*socialv1.PublicUser, error) {
	out := map[uuid.UUID]*socialv1.PublicUser{}
	for _, id := range ids {
		name := "Owner"
		if f.roles[id] == trip.RoleCoPlanner {
			name = "Ana"
		}
		out[id] = &socialv1.PublicUser{Id: id.String(), DisplayName: name}
	}
	return out, nil
}

type sentPush struct {
	to   []uuid.UUID
	body string
}

type fakeNotify struct{ sent []sentPush }

func (f *fakeNotify) TripChanged(_ context.Context, to []uuid.UUID, _ uuid.UUID, _, body string) {
	f.sent = append(f.sent, sentPush{to: to, body: body})
}

type fakeAnalytics struct{ events []string }

func (f *fakeAnalytics) Capture(_, event string, _ map[string]any) {
	f.events = append(f.events, event)
}

type together struct {
	*fixture
	board            *memBoard
	members          *fakeMembers
	notify           *fakeNotify
	events           *fakeAnalytics
	co, viewer, nope uuid.UUID
	day, stop        uuid.UUID
}

func newTogether(t *testing.T) *together {
	t.Helper()
	f := newFixture(t, `{"actions":[]}`, nil)
	day, stop := uuid.New(), uuid.New()
	f.plans.trips.t.Days = []trip.TripDay{
		{ID: day, DayNumber: 1, Stops: []trip.TripStop{{ID: stop, Name: "Belém Tower"}}},
		{ID: uuid.New(), DayNumber: 2},
	}
	g := &together{
		fixture: f, notify: &fakeNotify{}, events: &fakeAnalytics{},
		board: &memBoard{memStore: f.store, reactions: map[uuid.UUID]map[uuid.UUID]int{}, appliedBy: map[uuid.UUID]uuid.UUID{}},
		co:    uuid.New(), viewer: uuid.New(), nope: uuid.New(), day: day, stop: stop,
	}
	members := &fakeMembers{trips: f.plans.trips, roles: map[uuid.UUID]trip.Role{g.co: trip.RoleCoPlanner, g.viewer: trip.RoleViewer}}
	g.members = members
	d := f.svc.d
	d.Members, d.Board, d.Notify, d.Analytics = members, g.board, g.notify, g.events
	f.svc = NewService(d)
	return g
}

func (g *together) addStop(name string) Action {
	return Action{Kind: KindAddStop, DayID: g.day.String(), Stop: &trip.TripStop{ID: g.stop, Name: name}}
}

// --- tests ---

func TestProposeEdit_CoPlannerSuggestsAndOwnerHears(t *testing.T) {
	g := newTogether(t)
	ctx := context.Background()

	v, err := g.svc.ProposeEdit(ctx, g.co, g.tid, g.addStop("Pastéis de Belém"), 3)
	require.NoError(t, err)
	require.Equal(t, "Add Pastéis de Belém to day 1.", v.Summary)
	require.Equal(t, SourceEditor, v.Source)
	require.Equal(t, int64(3), v.BaseVersion)
	require.Equal(t, g.now.Add(memberProposalTTL), v.ExpiresAt)
	require.Equal(t, uuid.Nil, v.Action.Stop.ID, "a suggested stop never carries an existing stop's id")
	require.Equal(t, "Ana", v.Proposer.GetDisplayName())

	require.Len(t, g.notify.sent, 1)
	require.Equal(t, []uuid.UUID{g.uid}, g.notify.sent[0].to)
	require.Equal(t, "Ana suggested: Add Pastéis de Belém to day 1.", g.notify.sent[0].body)
	require.Equal(t, []string{"trip_proposal_created"}, g.events.events)
}

func TestProposeEdit_Refusals(t *testing.T) {
	g := newTogether(t)
	ctx := context.Background()

	_, err := g.svc.ProposeEdit(ctx, g.viewer, g.tid, g.addStop("X"), 3)
	require.ErrorIs(t, err, ErrForbidden, "a viewer only looks")
	_, err = g.svc.ProposeEdit(ctx, g.nope, g.tid, g.addStop("X"), 3)
	require.ErrorIs(t, err, trip.ErrNotFound, "a stranger does not learn the trip exists")
	_, err = g.svc.ProposeEdit(ctx, g.co, g.tid, Action{Kind: KindRemoveStop, StopID: uuid.NewString()}, 3)
	require.ErrorIs(t, err, ErrInvalid, "a stop the trip does not have")
	_, err = g.svc.ProposeEdit(ctx, g.co, g.tid, Action{Kind: KindSetDates, StartDate: "2026-11-01", EndDate: "2026-11-02"}, 3)
	require.ErrorIs(t, err, ErrInvalid, "only stop edits come from the editor")
	require.Empty(t, g.store.byID)
	require.Empty(t, g.notify.sent)
}

func TestReactAndList(t *testing.T) {
	g := newTogether(t)
	ctx := context.Background()
	v, err := g.svc.ProposeEdit(ctx, g.co, g.tid, g.addStop("Pastéis de Belém"), 3)
	require.NoError(t, err)

	_, err = g.svc.React(ctx, g.viewer, v.ID, 1)
	require.NoError(t, err)
	got, err := g.svc.React(ctx, g.uid, v.ID, -1)
	require.NoError(t, err)
	require.Equal(t, Tally{Up: 1, Down: 1, Mine: -1}, got.Tally)

	_, err = g.svc.React(ctx, g.nope, v.ID, 1)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = g.svc.React(ctx, g.viewer, v.ID, 2)
	require.ErrorIs(t, err, ErrInvalid)

	// An expired card drops off the list.
	stale := Proposal{UserID: g.uid, TripID: g.tid, Action: Action{Kind: KindRegenerateDays, Days: 4}, ExpiresAt: g.now.Add(-time.Minute)}
	require.NoError(t, g.store.Create(ctx, &stale))

	list, err := g.svc.List(ctx, g.viewer, g.tid, false)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, v.ID, list[0].ID)
	require.Equal(t, 1, list[0].Tally.Mine)
	_, err = g.svc.List(ctx, g.nope, g.tid, false)
	require.ErrorIs(t, err, trip.ErrNotFound)
}

func TestApply_OnlyOwnerAndEveryoneElseHears(t *testing.T) {
	g := newTogether(t)
	ctx := context.Background()
	v, err := g.svc.ProposeEdit(ctx, g.co, g.tid, g.addStop("Pastéis de Belém"), 3)
	require.NoError(t, err)
	g.notify.sent = nil

	_, _, err = g.svc.Apply(ctx, g.co, v.ID, nil, 3)
	require.ErrorIs(t, err, ErrForbidden, "a co-planner suggests; the owner applies")
	_, _, err = g.svc.Apply(ctx, g.nope, v.ID, nil, 3)
	require.ErrorIs(t, err, ErrNotFound)

	tr, msg, err := g.svc.Apply(ctx, g.uid, v.ID, nil, 3)
	require.NoError(t, err)
	require.Equal(t, int64(4), tr.Version)
	require.Equal(t, []string{"add_stop:Pastéis de Belém"}, g.plans.applied)
	require.Equal(t, "Add Pastéis de Belém to day 1.", msg.Content)
	require.Equal(t, StatusApplied, g.store.byID[v.ID].Status)
	require.Equal(t, g.uid, g.board.appliedBy[v.ID])

	require.Len(t, g.notify.sent, 1)
	require.ElementsMatch(t, []uuid.UUID{g.co, g.viewer}, g.notify.sent[0].to, "everyone but the owner who applied it")
	require.Equal(t, "Owner took Ana's suggestion: Add Pastéis de Belém to day 1.", g.notify.sent[0].body)
	require.Contains(t, g.events.events, "trip_proposal_applied")

	_, _, err = g.svc.Apply(ctx, g.uid, v.ID, nil, 4)
	require.ErrorIs(t, err, ErrNotPending, "a second tap applies nothing")
}

func TestApply_CoPlannerWhenTheOwnerLetsThem(t *testing.T) {
	g := newTogether(t)
	g.members.mayApply = true
	ctx := context.Background()
	v, err := g.svc.ProposeEdit(ctx, g.co, g.tid, g.addStop("Pastéis de Belém"), 3)
	require.NoError(t, err)
	g.notify.sent = nil

	_, _, err = g.svc.Apply(ctx, g.viewer, v.ID, nil, 3)
	require.ErrorIs(t, err, ErrForbidden, "a viewer never applies")

	tr, _, err := g.svc.Apply(ctx, g.co, v.ID, nil, 3)
	require.NoError(t, err)
	require.Equal(t, int64(4), tr.Version)
	require.Equal(t, g.co, g.board.appliedBy[v.ID])
	require.Len(t, g.notify.sent, 1)
	require.ElementsMatch(t, []uuid.UUID{g.uid, g.viewer}, g.notify.sent[0].to, "the owner hears too")
}

func TestApplyCurrent_CoPlannerWhenTheOwnerLetsThem(t *testing.T) {
	g := newTogether(t)
	g.members.mayApply = true
	ctx := context.Background()
	v, err := g.svc.ProposeEdit(ctx, g.co, g.tid, g.addStop("Pastéis de Belém"), 3)
	require.NoError(t, err)

	tr, msg, err := g.svc.ApplyCurrent(ctx, g.co, v.ID, nil)
	require.NoError(t, err, "a co-planner reads the trip through their membership, not as its owner")
	require.Equal(t, int64(4), tr.Version)
	require.NotNil(t, msg)
}

func TestDismiss_CoPlannerWhoMayApplyStillOnlyTakesBackTheirOwn(t *testing.T) {
	g := newTogether(t)
	g.members.mayApply = true
	ctx := context.Background()
	mine, err := g.svc.ProposeEdit(ctx, g.uid, g.tid, g.addStop("A"), 3)
	require.NoError(t, err)

	require.ErrorIs(t, g.svc.Dismiss(ctx, g.co, mine.ID), ErrForbidden, "waving away the owner's card is the owner's call")
}

func TestApply_StopGoneKeepsProposalOpen(t *testing.T) {
	g := newTogether(t)
	ctx := context.Background()
	v, err := g.svc.ProposeEdit(ctx, g.co, g.tid, Action{Kind: KindRemoveStop, StopID: g.stop.String()}, 3)
	require.NoError(t, err)
	g.plans.fail = trip.ErrStopNotFound // the owner removed it by hand meanwhile

	_, _, err = g.svc.Apply(ctx, g.uid, v.ID, nil, 3)
	require.ErrorIs(t, err, trip.ErrInvalidEdit)
	require.Equal(t, StatusPending, g.store.byID[v.ID].Status, "given back, for the owner to dismiss")
}

func TestDismiss_OwnerOrProposer(t *testing.T) {
	g := newTogether(t)
	ctx := context.Background()
	a, err := g.svc.ProposeEdit(ctx, g.co, g.tid, g.addStop("A"), 3)
	require.NoError(t, err)
	b, err := g.svc.ProposeEdit(ctx, g.co, g.tid, g.addStop("B"), 3)
	require.NoError(t, err)

	require.ErrorIs(t, g.svc.Dismiss(ctx, g.viewer, a.ID), ErrForbidden)
	require.NoError(t, g.svc.Dismiss(ctx, g.co, a.ID), "the proposer takes theirs back")
	require.NoError(t, g.svc.Dismiss(ctx, g.uid, b.ID), "the owner turns any down")
	require.Equal(t, StatusDismissed, g.store.byID[a.ID].Status)
	require.Equal(t, StatusDismissed, g.store.byID[b.ID].Status)
}

func TestApply_SoloTripTellsNoOne(t *testing.T) {
	g := newTogether(t)
	g.svc.d.Members.(*fakeMembers).roles = map[uuid.UUID]trip.Role{}
	ctx := context.Background()
	v, err := g.svc.ProposeEdit(ctx, g.uid, g.tid, g.addStop("A"), 3)
	require.NoError(t, err)
	_, _, err = g.svc.Apply(ctx, g.uid, v.ID, nil, 3)
	require.NoError(t, err)
	require.Empty(t, g.notify.sent, "the owner's own suggestion to themselves pushes no one")
	require.NotContains(t, g.events.events, "trip_proposal_applied", "a trip planned alone is not a together event")
}

type fakeSpots struct {
	found []locitypes.POIDetailedInfo
	asked []string
}

func (f *fakeSpots) SearchPOIsByQueryAndCity(_ context.Context, query, city string) ([]locitypes.POIDetailedInfo, error) {
	f.asked = append(f.asked, query+"@"+city)
	return f.found, nil
}

// chat makes the next extraction reply `reply`, with a place search that
// finds Pastéis de Belém.
func (g *together) chat(reply string) (*scripted, *fakeSpots) {
	llm := &scripted{replies: []string{reply, reply}}
	spots := &fakeSpots{found: []locitypes.POIDetailedInfo{{ID: uuid.New(), Name: "Pastéis de Belém", Description: "Custard tarts"}}}
	g.svc.d.LLM, g.svc.d.Spots = llm, spots
	return llm, spots
}

func TestPropose_CoPlannerChatSuggestsToTheOwner(t *testing.T) {
	g := newTogether(t)
	_, spots := g.chat(`{"actions":[{"kind":"add_stop","day":1,"place":"custard tarts"},{"kind":"search_hotels","city":"Lisbon","min_stars":4,"max_stars":4}]}`)
	ctx := context.Background()

	got, err := g.svc.Propose(ctx, g.co, g.tid, uuid.Nil, "add custard tarts on day 1 and find 4-star hotels")
	require.NoError(t, err)
	require.Len(t, got, 1, "a hotel pick is the owner's to make in their own chat")
	p := got[0]
	require.Equal(t, "Add Pastéis de Belém to day 1.", p.Summary)
	require.Equal(t, g.day.String(), p.Action.DayID)
	require.Equal(t, "Custard tarts", p.Action.Stop.Notes)
	require.Equal(t, SourceChat, p.Source)
	require.Equal(t, g.co, p.UserID)
	require.Equal(t, g.now.Add(memberProposalTTL), p.ExpiresAt)
	require.Equal(t, []string{"custard tarts@Lisbon"}, spots.asked)

	require.Len(t, g.notify.sent, 1)
	require.Equal(t, []uuid.UUID{g.uid}, g.notify.sent[0].to)
	require.Equal(t, "Ana suggested: Add Pastéis de Belém to day 1.", g.notify.sent[0].body)
	require.Equal(t, []string{"trip_proposal_created"}, g.events.events)

	// The owner applies it like any other suggestion.
	_, _, err = g.svc.Apply(ctx, g.uid, p.ID, nil, 3)
	require.NoError(t, err)
	require.Equal(t, []string{"add_stop:Pastéis de Belém"}, g.plans.applied)
}

func TestPropose_StopsByNameAndWhatCannotBeFound(t *testing.T) {
	g := newTogether(t)
	g.chat(`{"actions":[
		{"kind":"remove_stop","day":2,"stop_name":"belém"},
		{"kind":"move_stop","day":1,"stop_name":"Belém Tower","to_day":2},
		{"kind":"remove_stop","day":1,"stop_name":"Sintra Palace"}]}`)
	got, err := g.svc.Propose(context.Background(), g.uid, g.tid, uuid.Nil, "drop belém, or move it to day 2, and drop Sintra")
	require.NoError(t, err)
	require.Len(t, got, 2, "a stop the trip doesn't have is no card")
	require.Equal(t, g.stop.String(), got[0].Action.StopID, "the model had the day wrong; the name still finds it")
	require.Equal(t, "Remove Belém Tower from day 1.", got[0].Summary)
	require.Equal(t, "Move Belém Tower from day 1 to day 2.", got[1].Summary)
	require.Equal(t, proposalTTL, got[0].ExpiresAt.Sub(g.now), "the owner's own cards keep the chat TTL")
	require.Empty(t, g.notify.sent, "the owner's own cards push no one")
	require.Equal(t, []string{"trip_proposal_created", "trip_proposal_created"}, g.events.events, "the trip has members")
}

func TestPropose_PlaceNotFoundIsNoCard(t *testing.T) {
	g := newTogether(t)
	_, spots := g.chat(`{"actions":[{"kind":"add_stop","day":1,"place":"unicorn bar"}]}`)
	spots.found = nil
	got, err := g.svc.Propose(context.Background(), g.co, g.tid, uuid.Nil, "add a unicorn bar")
	require.NoError(t, err)
	require.Empty(t, got)
	require.Empty(t, g.notify.sent)
}

func TestPropose_ViewerProposesNothing(t *testing.T) {
	g := newTogether(t)
	llm, _ := g.chat(`{"actions":[{"kind":"remove_stop","day":1,"stop_name":"Belém Tower"}]}`)
	got, err := g.svc.Propose(context.Background(), g.viewer, g.tid, uuid.Nil, "remove the tower")
	require.NoError(t, err)
	require.Empty(t, got)
	require.Empty(t, llm.prompts, "no model call for someone who can't suggest")
	_, err = g.svc.Propose(context.Background(), g.nope, g.tid, uuid.Nil, "remove the tower")
	require.ErrorIs(t, err, trip.ErrNotFound)
}

// ProposeActions takes actions it did not extract, from a caller that may have
// been fed anything, so nothing in them is believed: ids are the trip's, every
// action is vetted, and the rules on who may propose what still apply.
func TestProposeActions_AsksTheModelNothingAndTrustsNothing(t *testing.T) {
	g := newTogether(t)
	llm, _ := g.chat(`{"actions":[]}`)
	ctx := context.Background()
	planted := uuid.New().String()

	got, err := g.svc.ProposeActions(ctx, g.uid, g.tid, uuid.Nil, []Action{
		// Ids from outside must not survive: only the stop's name finds it.
		{Kind: KindRemoveStop, Day: 1, StopName: "Belém Tower", DayID: planted, StopID: planted},
		// These fail vetting: no such day, no such city.
		{Kind: KindRemoveStop, Day: 99, StopName: "Belém Tower"},
		{Kind: KindSearchHotels, City: "Atlantis"},
	})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, g.stop.String(), got[0].Action.StopID)
	require.NotEqual(t, planted, got[0].Action.DayID)
	require.Empty(t, g.plans.applied, "proposing changes nothing")
	require.Equal(t, StatusPending, g.store.byID[got[0].ID].Status)
	require.Empty(t, llm.prompts, "the actions are already decided")
}

func TestProposeActions_FollowsTheRulesOnWhoMayPropose(t *testing.T) {
	g := newTogether(t)
	g.chat(`{"actions":[]}`)
	ctx := context.Background()
	remove := []Action{{Kind: KindRemoveStop, Day: 1, StopName: "Belém Tower"}}

	got, err := g.svc.ProposeActions(ctx, g.viewer, g.tid, uuid.Nil, remove)
	require.NoError(t, err)
	require.Empty(t, got, "a viewer proposes nothing")

	_, err = g.svc.ProposeActions(ctx, uuid.New(), g.tid, uuid.Nil, remove)
	require.ErrorIs(t, err, trip.ErrNotFound, "a stranger's request does not find the trip")

	got, err = g.svc.ProposeActions(ctx, g.co, g.tid, uuid.Nil, remove)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, g.now.Add(memberProposalTTL), got[0].ExpiresAt, "a co-planner's card waits for the owner")
	require.Len(t, g.notify.sent, 1, "and the owner hears about it")
}

func TestProposeActions_NothingLeftAfterVettingIsNoProposals(t *testing.T) {
	g := newTogether(t)
	g.chat(`{"actions":[]}`)
	got, err := g.svc.ProposeActions(context.Background(), g.uid, g.tid, uuid.Nil, []Action{{Kind: "drop_database"}})
	require.NoError(t, err)
	require.Empty(t, got)
	require.Empty(t, g.notify.sent)
}

// --- a co-planner's fix (decision 4) ---

// fixTogether is fixFixture's Lisbon trip planned together: co is a
// co-planner, viewer a viewer, and cards are stored on board.
type fixTogether struct {
	*fixFixture
	board      *memBoard
	members    *fakeMembers
	notify     *fakeNotify
	co, viewer uuid.UUID
}

func newFixTogether(t *testing.T, days ...[]trip.TripStop) *fixTogether {
	t.Helper()
	f := newFixFixture(t, days...)
	store := &memStore{byID: map[uuid.UUID]*Proposal{}}
	g := &fixTogether{
		fixFixture: f, notify: &fakeNotify{}, co: uuid.New(), viewer: uuid.New(),
		board: &memBoard{memStore: store, reactions: map[uuid.UUID]map[uuid.UUID]int{}, appliedBy: map[uuid.UUID]uuid.UUID{}},
	}
	g.members = &fakeMembers{trips: f.trips, roles: map[uuid.UUID]trip.Role{g.co: trip.RoleCoPlanner, g.viewer: trip.RoleViewer}}
	d := f.svc.d
	d.Store, d.Members, d.Board, d.Notify, d.Analytics = store, g.members, g.board, g.notify, &fakeAnalytics{}
	f.svc = NewService(d)
	return g
}

// fixCard is a fix_day on the trip's day i, naming stop (closed) when set.
func (g *fixTogether) fixCard(i int, reason string, stop uuid.UUID) Action {
	a := Action{Kind: KindFixDay, Reason: reason, DayID: g.days[i].String()}
	if stop != uuid.Nil {
		a.StopID = stop.String()
	}
	return a
}

func (g *fixTogether) propose(t *testing.T, a Action) *View {
	t.Helper()
	v, err := g.svc.ProposeEdit(context.Background(), g.co, g.tid, a, g.trips.t.Version)
	require.NoError(t, err)
	return v
}

func TestProposeFixStoresACardThatExpiresAtLocalMidnight(t *testing.T) {
	for _, c := range []struct {
		zone      string
		now, date time.Time
		want      [3]int // the local midnight it expires at
	}{
		{"Europe/Lisbon", time.Date(2026, 12, 9, 21, 0, 0, 0, time.UTC), time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), [3]int{2026, 12, 10}},
		// 00:30 on the 10th in Tokyo while it is still the 9th in UTC.
		{"Asia/Tokyo", time.Date(2026, 12, 9, 15, 30, 0, 0, time.UTC), time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), [3]int{2026, 12, 11}},
		// 23:00 on the 9th in Honolulu while it is already the 10th in UTC.
		{"Pacific/Honolulu", time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), [3]int{2026, 12, 10}},
	} {
		t.Run(c.zone, func(t *testing.T) {
			g := newFixTogether(t, threeStops())
			g.now = c.now
			g.trips.t.Days[0].Date = &c.date
			g.store.zones[g.city] = c.zone
			b := g.trips.t.Days[0].Stops[1]
			a := g.fixCard(0, "closed", b.ID)
			// Whatever else rides on the action is not stored.
			a.StopName, a.PlaceQuery, a.Stop, a.Day = "Somewhere else", "a bar", &trip.TripStop{Name: "X"}, 2

			v := g.propose(t, a)

			loc, err := time.LoadLocation(c.zone)
			require.NoError(t, err)
			want := time.Date(c.want[0], time.Month(c.want[1]), c.want[2], 0, 0, 0, 0, loc)
			require.True(t, v.ExpiresAt.Equal(want), "expires %s, want %s", v.ExpiresAt, want)
			require.Equal(t, "Fix today: B is closed.", v.Summary)
			require.Equal(t, SourceEditor, v.Source)
			require.Equal(t, StatusPending, v.Status)

			stored := g.board.byID[v.ID]
			require.NotNil(t, stored)
			raw, err := json.Marshal(stored.Action)
			require.NoError(t, err)
			var fields map[string]any
			require.NoError(t, json.Unmarshal(raw, &fields))
			require.Equal(t, map[string]any{
				"kind": "fix_day", "reason": "closed", "day_id": g.days[0].String(), "stop_id": b.ID.String(),
			}, fields)
			require.NotContains(t, string(raw), "lat")

			require.Len(t, g.notify.sent, 1)
			require.Equal(t, []uuid.UUID{g.uid}, g.notify.sent[0].to)
			require.Equal(t, "Ana suggested: Fix today: B is closed.", g.notify.sent[0].body)
			require.Empty(t, g.plans.edits, "a card changes nothing")
			require.Zero(t, g.meter.spends[UnitEdit], "and costs nothing")
		})
	}
}

func TestProposeFixSummaries(t *testing.T) {
	g := newFixTogether(t, threeStops())
	for reason, want := range map[string]string{
		"running_late": "Fix today: running late.",
		"raining":      "Fix today: it's raining.",
		"cut_one":      "Fix today: cut one stop.",
	} {
		v := g.propose(t, g.fixCard(0, reason, uuid.Nil))
		require.Equal(t, want, v.Summary)
	}
}

func TestProposeFixRefusesAnotherDay(t *testing.T) {
	g := newFixTogether(t, threeStops(), threeStops())
	ctx := context.Background()
	tomorrow := g.trips.t.Days[1].Stops[0].ID

	for name, a := range map[string]Action{
		"tomorrow":              g.fixCard(1, "cut_one", uuid.Nil),
		"a stop on another day": g.fixCard(0, "closed", tomorrow),
		"closed names no stop":  g.fixCard(0, "closed", uuid.Nil),
		"a day not on the trip": {Kind: KindFixDay, Reason: "cut_one", DayID: uuid.NewString()},
		"an unknown reason":     g.fixCard(0, "bored", uuid.Nil),
		"a stop with a bad id":  {Kind: KindFixDay, Reason: "closed", DayID: g.days[0].String(), StopID: "nope"},
	} {
		_, err := g.svc.ProposeEdit(ctx, g.co, g.tid, a, 3)
		require.ErrorIs(t, err, ErrInvalid, name)
	}
	_, err := g.svc.ProposeEdit(ctx, g.co, g.tid, g.fixCard(1, "cut_one", uuid.Nil), 3)
	require.ErrorContains(t, err, "fixes are for today only")

	_, err = g.svc.ProposeEdit(ctx, g.viewer, g.tid, g.fixCard(0, "cut_one", uuid.Nil), 3)
	require.ErrorIs(t, err, ErrForbidden, "a viewer suggests nothing")

	require.Empty(t, g.board.byID)
	require.Empty(t, g.notify.sent)
}

func TestProposeFixIsOffWithTheFlag(t *testing.T) {
	g := newFixTogether(t, threeStops())
	g.svc.d.Fix.Enabled = false

	_, err := g.svc.ProposeEdit(context.Background(), g.co, g.tid, g.fixCard(0, "cut_one", uuid.Nil), 3)

	require.ErrorIs(t, err, trip.ErrFixOff)
	require.Empty(t, g.board.byID)
	require.Empty(t, g.notify.sent)
}

func TestConfirmFixRunsAgainstTheCurrentDay(t *testing.T) {
	g := newFixTogether(t, threeStops())
	b, c := g.trips.t.Days[0].Stops[1].ID, g.trips.t.Days[0].Stops[2].ID
	v := g.propose(t, g.fixCard(0, "cut_one", uuid.Nil))
	require.Zero(t, g.meter.spends[UnitEdit], "proposing spends nothing")

	// After the card, C is ticked done (a tick does not move the version).
	g.trips.t.Days[0].Stops[2].Status = trip.StopStatusDone

	tr, msg, err := g.svc.Apply(context.Background(), g.uid, v.ID, nil, 3)

	require.NoError(t, err)
	require.Len(t, g.plans.edits, 1, "one write")
	call := g.plans.edits[0]
	require.Equal(t, int64(3), call.base)
	require.Equal(t, g.uid, call.meta.ActorID, "the owner's fix")
	require.Equal(t, trip.FixSource, call.meta.Source)
	require.Equal(t, 1, g.meter.spends[UnitEdit], "one unit, at confirm")
	require.Zero(t, g.meter.refunds[UnitEdit])
	require.Equal(t, trip.StopStatusSkipped, savedStop(tr, b).Status, "planned on the day as it is now")
	require.Equal(t, trip.StopStatusDone, savedStop(tr, c).Status)
	require.Equal(t, int64(4), tr.Version)
	require.Equal(t, "Skipped B.", msg.Content, "the confirmation is the fix's summary")
	require.Equal(t, StatusApplied, g.board.byID[v.ID].Status)
	require.Equal(t, g.uid, g.board.appliedBy[v.ID])
}

func TestConfirmFixWithNothingToDoClosesTheCard(t *testing.T) {
	g := newFixTogether(t, []trip.TripStop{timedStop(plain("A"), 600, 60), timedStop(plain("B"), 720, 60)})
	v := g.propose(t, g.fixCard(0, "running_late", uuid.Nil))

	tr, msg, err := g.svc.Apply(context.Background(), g.uid, v.ID, nil, 3)

	require.NoError(t, err)
	require.NotNil(t, tr)
	require.Equal(t, int64(3), tr.Version, "the trip unchanged")
	require.Empty(t, g.plans.edits)
	require.Zero(t, g.meter.spends[UnitEdit]-g.meter.refunds[UnitEdit], "a no-op is free")
	require.Equal(t, "You're on time. Nothing to fix.", msg.Content)
	require.Equal(t, StatusApplied, g.board.byID[v.ID].Status, "the card is closed")
}

func TestConfirmFixIsTheOwnersOnly(t *testing.T) {
	g := newFixTogether(t, threeStops())
	g.members.mayApply = true
	v := g.propose(t, g.fixCard(0, "cut_one", uuid.Nil))

	_, _, err := g.svc.Apply(context.Background(), g.co, v.ID, nil, 3)
	require.ErrorIs(t, err, ErrForbidden)
	_, _, err = g.svc.ApplyCurrent(context.Background(), g.co, v.ID, nil)
	require.ErrorIs(t, err, ErrForbidden)

	require.Equal(t, StatusPending, g.board.byID[v.ID].Status, "the card stays pending")
	require.Empty(t, g.plans.edits)
	require.Zero(t, g.meter.spends[UnitEdit])
}

func TestExpiredFixCardIsRefused(t *testing.T) {
	g := newFixTogether(t, threeStops(), threeStops())
	v := g.propose(t, g.fixCard(0, "cut_one", uuid.Nil))
	g.now = time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC) // midnight in Lisbon

	_, _, err := g.svc.Apply(context.Background(), g.uid, v.ID, nil, 3)

	require.ErrorIs(t, err, ErrExpired)
	require.Empty(t, g.plans.edits)
	require.Zero(t, g.meter.spends[UnitEdit])
}

// R15a / Review Focus 4: a card judges today in the city's zone, filled from
// the forecast as a fix does when it is not stored, never in the proposer's.
func TestFixCardJudgesTodayInTheCitysZone(t *testing.T) {
	setup := func(t *testing.T) *fixTogether {
		g := newFixTogether(t, threeStops(), threeStops())
		// Days 12-09 and 12-10; it is 18:30 on the 9th in New York and
		// 08:30 on the 10th in Tokyo. The city's zone is not stored yet.
		for i := range g.trips.t.Days {
			d := time.Date(2026, 12, 9+i, 0, 0, 0, 0, time.UTC)
			g.trips.t.Days[i].Date = &d
		}
		g.now = time.Date(2026, 12, 9, 23, 30, 0, 0, time.UTC)
		delete(g.store.zones, g.city)
		g.svc.d.Hourly = &hourlyStub{fc: localcontext.HourlyForecast{Timezone: "Asia/Tokyo"}}
		return g
	}
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	require.NoError(t, err)
	midnight := time.Date(2026, 12, 11, 0, 0, 0, 0, tokyo)

	t.Run("typed", func(t *testing.T) {
		g := setup(t)
		res, err := g.svc.FixTurn(context.Background(), trip.DayFixRequest{UserID: g.co, TripID: g.tid, Reason: trip.FixCutOne})
		require.NoError(t, err)
		require.Len(t, res.Proposals, 1)
		p := res.Proposals[0]
		require.Equal(t, g.days[1].String(), p.Action.DayID, "the 10th: today in Tokyo")
		require.True(t, p.ExpiresAt.Equal(midnight), "expires %s, want %s", p.ExpiresAt, midnight)
		require.Equal(t, []string{"Asia/Tokyo"}, g.store.sets, "the city's zone is stored once")
	})
	t.Run("from the editor", func(t *testing.T) {
		g := setup(t)
		v := g.propose(t, g.fixCard(1, "cut_one", uuid.Nil))
		require.True(t, v.ExpiresAt.Equal(midnight))
		require.Equal(t, []string{"Asia/Tokyo"}, g.store.sets)

		_, err := g.svc.ProposeEdit(context.Background(), g.co, g.tid, g.fixCard(0, "cut_one", uuid.Nil), 3)
		require.ErrorContains(t, err, "fixes are for today only", "the 9th was New York's today, never Tokyo's")
		require.Equal(t, []string{"Asia/Tokyo"}, g.store.sets)
	})
}

// R15b: a travel day makes no card.
func TestFixCardOnATravelDayIsNothingToFix(t *testing.T) {
	g := newFixTogether(t, threeStops())
	g.trips.t.Days[0].TravelDay = true
	g.svc.d.Meter = failMeter{t}

	res, err := g.svc.FixTurn(context.Background(), trip.DayFixRequest{UserID: g.co, TripID: g.tid, Reason: trip.FixClosed, Message: "b is closed"})
	require.NoError(t, err)
	require.True(t, res.Fix)
	require.True(t, res.NothingToDo)
	require.Equal(t, "Today is a travel day. Nothing to fix.", res.Summary)
	require.Empty(t, res.Proposals)

	_, err = g.svc.ProposeEdit(context.Background(), g.co, g.tid, g.fixCard(0, "cut_one", uuid.Nil), 3)
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, "Today is a travel day. Nothing to fix.")

	require.Empty(t, g.board.byID)
	require.Empty(t, g.notify.sent, "the owner hears nothing")
}

// R15c: Applicable agrees with Apply on a fix card.
func TestFixCardIsApplicableOnlyToTheOwner(t *testing.T) {
	g := newFixTogether(t, threeStops())
	g.members.mayApply = true
	v := g.propose(t, g.fixCard(0, "cut_one", uuid.Nil))

	_, err := g.svc.Applicable(context.Background(), g.co, v.ID)
	require.ErrorIs(t, err, ErrForbidden)
	p, err := g.svc.Applicable(context.Background(), g.uid, v.ID)
	require.NoError(t, err)
	require.Equal(t, v.ID, p.ID)
}

func TestConfirmFixThatFailsGivesTheCardBack(t *testing.T) {
	g := newFixTogether(t, threeStops())
	v := g.propose(t, g.fixCard(0, "cut_one", uuid.Nil))
	boom := errors.New("database down")
	g.plans.fail = boom

	_, _, err := g.svc.Apply(context.Background(), g.uid, v.ID, nil, 3)

	require.ErrorIs(t, err, boom)
	require.Len(t, g.plans.edits, 1)
	require.Equal(t, StatusPending, g.board.byID[v.ID].Status, "the card is given back")
	require.Equal(t, 1, g.meter.spends[UnitEdit])
	require.Equal(t, 1, g.meter.refunds[UnitEdit], "net spend zero")
}

// R-F2: with no city zone (none stored, no forecast: Hourly is nil without
// an Open-Meteo key) and no request zone, no path guesses today from the
// home zone or UTC. Each answers the sentence, free: no spend, no write, no
// card, no push.
func TestFixWithNoZoneDoesNotGuess(t *testing.T) {
	const sentence = "I can't tell the local time in Lisbon yet."
	setup := func(t *testing.T) *fixTogether {
		g := newFixTogether(t, threeStops())
		delete(g.store.zones, g.city)
		g.svc.d.Hourly = nil
		g.svc.d.Meter = failMeter{t}
		return g
	}
	untouched := func(t *testing.T, g *fixTogether) {
		t.Helper()
		require.Empty(t, g.plans.edits, "nothing written")
		require.Empty(t, g.board.byID, "no card")
		require.Empty(t, g.notify.sent, "no push")
		require.Empty(t, g.store.sets, "no zone stored")
	}
	turn := func(t *testing.T, g *fixTogether, req trip.DayFixRequest) {
		t.Helper()
		res, err := g.svc.FixTurn(context.Background(), req)
		require.NoError(t, err)
		require.True(t, res.Fix)
		require.True(t, res.NothingToDo)
		require.Equal(t, sentence, res.Summary)
		require.Empty(t, res.Proposals)
		require.False(t, res.AwaitsOwner)
		require.Equal(t, res.PriorVersion, res.AppliedVersion)
		untouched(t, g)
	}

	t.Run("the RPC", func(t *testing.T) {
		g := setup(t)
		res := g.mustFix(t, trip.DayFixRequest{Reason: trip.FixRunningLate, Lat: f64(38.71), Lon: f64(-9.14)})
		require.True(t, res.NothingToDo)
		require.Equal(t, sentence, res.Summary)
		require.Empty(t, g.log.rows, "the request id is released")
		untouched(t, g)
	})
	t.Run("the RPC on a named day", func(t *testing.T) {
		g := setup(t)
		res := g.mustFix(t, trip.DayFixRequest{DayID: g.days[0], Reason: trip.FixCutOne})
		require.True(t, res.NothingToDo, "not 'fixes are for today only': the day may well be today")
		require.Equal(t, sentence, res.Summary)
		untouched(t, g)
	})
	t.Run("chat's RouteFix", func(t *testing.T) {
		g := setup(t)
		turn(t, g, trip.DayFixRequest{UserID: g.uid, TripID: g.tid, Reason: trip.FixCutOne, Message: "too much today, drop one", RequestID: "chat-1"})
		require.Empty(t, g.log.rows, "the request id is released")
	})
	t.Run("Ask Loci", func(t *testing.T) {
		g := setup(t)
		turn(t, g, trip.DayFixRequest{UserID: g.uid, TripID: g.tid, Reason: trip.FixRaining, Message: "it's raining"})
	})
	t.Run("a co-planner's card", func(t *testing.T) {
		g := setup(t)
		turn(t, g, trip.DayFixRequest{UserID: g.co, TripID: g.tid, Reason: trip.FixCutOne, Message: "drop one"})
	})
	t.Run("a co-planner's card from the editor", func(t *testing.T) {
		g := setup(t)
		_, err := g.svc.ProposeEdit(context.Background(), g.co, g.tid, g.fixCard(0, "cut_one", uuid.Nil), 3)
		require.ErrorIs(t, err, ErrInvalid)
		require.ErrorContains(t, err, sentence)
		untouched(t, g)
	})
	t.Run("a trip with no city", func(t *testing.T) {
		g := setup(t)
		g.trips.t.CityID, g.trips.t.CityName = nil, ""
		res := g.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})
		require.True(t, res.NothingToDo)
		require.Equal(t, "I can't tell the local time there yet.", res.Summary)
		untouched(t, g)
	})
	t.Run("the edit offers no fix_day", func(t *testing.T) {
		g := setup(t)
		g.svc.d.Meter = g.meter
		gen := &scripted{replies: []string{`{"actions":[]}`}}
		g.svc.d.LLM = gen
		_, err := g.svc.Edit(context.Background(), EditRequest{
			UserID: g.uid, TripID: g.tid, Message: "too much today", RequestID: "e1", EditMode: true, AutoApply: true,
		})
		require.NoError(t, err)
		require.NotContains(t, gen.prompts[0], `"kind":"fix_day"`, "dayToday reads no zone: no fix is offered")
		untouched(t, g)
	})

	t.Run("with a request zone the fix runs", func(t *testing.T) {
		g := setup(t)
		g.svc.d.Meter = g.meter
		res := g.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne, Timezone: "Europe/Lisbon"})
		require.False(t, res.NothingToDo)
		require.Equal(t, []uuid.UUID{g.trips.t.Days[0].Stops[2].ID}, res.ChangedStopIDs)
		require.Equal(t, 1, g.meter.spends[UnitEdit])
	})
	t.Run("a forecast fills the zone and the fix runs", func(t *testing.T) {
		g := setup(t)
		g.svc.d.Meter = g.meter
		g.svc.d.Hourly = &hourlyStub{fc: lisbonHours(0, nil)}
		res := g.mustFix(t, trip.DayFixRequest{Reason: trip.FixCutOne})
		require.False(t, res.NothingToDo)
		require.Equal(t, []string{"Europe/Lisbon"}, g.store.sets)
	})
}

// F5: Ask Loci calls FixTurn directly, with no request id to dedupe on, so
// a repeated ask reuses the proposer's pending fix_day card for the same
// trip, day, reason (and stop): no second card, no second push.
func TestFixCardIsReusedWhileItIsPending(t *testing.T) {
	ask := func(t *testing.T, g *fixTogether, reason trip.FixReason, msg string) *EditResult {
		t.Helper()
		res, err := g.svc.FixTurn(context.Background(), trip.DayFixRequest{UserID: g.co, TripID: g.tid, Reason: reason, Message: msg})
		require.NoError(t, err)
		require.Len(t, res.Proposals, 1)
		require.True(t, res.AwaitsOwner)
		return res
	}
	t.Run("the same ask twice is one card", func(t *testing.T) {
		g := newFixTogether(t, threeStops())
		first := ask(t, g, trip.FixCutOne, "drop one")
		second := ask(t, g, trip.FixCutOne, "drop one")
		require.Equal(t, first.Proposals[0].ID, second.Proposals[0].ID)
		require.Len(t, g.board.byID, 1)
		require.Len(t, g.notify.sent, 1, "the owner is told once")
		require.Equal(t, "Sent to the trip's planner.", second.Summary)

		// From the editor too.
		v := g.propose(t, g.fixCard(0, "cut_one", uuid.Nil))
		require.Equal(t, first.Proposals[0].ID, v.ID)
		require.Len(t, g.board.byID, 1)
		require.Len(t, g.notify.sent, 1)
	})
	t.Run("another reason or stop is another card", func(t *testing.T) {
		g := newFixTogether(t, threeStops())
		ask(t, g, trip.FixCutOne, "drop one")
		ask(t, g, trip.FixRaining, "it's raining")
		ask(t, g, trip.FixClosed, "b is closed")
		ask(t, g, trip.FixClosed, "c is closed")
		require.Len(t, g.board.byID, 4)
		require.Len(t, g.notify.sent, 4)
	})
	t.Run("a card no longer pending is not reused", func(t *testing.T) {
		g := newFixTogether(t, threeStops())
		first := ask(t, g, trip.FixCutOne, "drop one")
		g.board.byID[first.Proposals[0].ID].Status = StatusDismissed
		second := ask(t, g, trip.FixCutOne, "drop one")
		require.NotEqual(t, first.Proposals[0].ID, second.Proposals[0].ID)
		require.Len(t, g.notify.sent, 2)
	})
	t.Run("another proposer's card is not reused", func(t *testing.T) {
		g := newFixTogether(t, threeStops())
		other := uuid.New()
		g.members.roles[other] = trip.RoleCoPlanner
		first := ask(t, g, trip.FixCutOne, "drop one")
		res, err := g.svc.FixTurn(context.Background(), trip.DayFixRequest{UserID: other, TripID: g.tid, Reason: trip.FixCutOne})
		require.NoError(t, err)
		require.NotEqual(t, first.Proposals[0].ID, res.Proposals[0].ID)
		require.Len(t, g.board.byID, 2)
	})
}
