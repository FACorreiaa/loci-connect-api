package tripaction

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
)

func generatedDays() []trip.TripDay {
	return []trip.TripDay{
		{DayNumber: 1, Stops: []trip.TripStop{{Name: "Alfama Walk"}, {Name: "Tram 28"}}},
		{DayNumber: 2, Stops: []trip.TripStop{{Name: "Belem Tower"}}},
	}
}

func pendingOf(s *memStore, tripID uuid.UUID, kind Kind) []*Proposal {
	var out []*Proposal
	for _, p := range s.byID {
		if p.TripID == tripID && p.Status == StatusPending && p.Action.Kind == kind {
			out = append(out, p)
		}
	}
	return out
}

func TestReplacePlanIsServerMadeOnly(t *testing.T) {
	snap := Snapshot{Days: 3, Cities: []string{"Lisbon"}, EditMode: true, Itinerary: "Day 1: x"}
	raw := []Action{
		{Kind: KindReplacePlan, PlanDays: generatedDays()},
		{Kind: KindAddStop, Day: 1, PlaceQuery: "Time Out Market", PlanDays: generatedDays()},
		{Kind: KindSetDates, StartDate: "2026-11-12", EndDate: "2026-11-17", PlanDays: generatedDays()},
	}
	for _, edit := range []bool{true, false} {
		snap.EditMode = edit
		got := vetActions(raw, snap)
		require.Len(t, got, 2, "replace_plan is dropped (edit=%v)", edit)
		for _, a := range got {
			require.NotEqual(t, KindReplacePlan, a.Kind)
			require.Nil(t, a.PlanDays, "plan_days is server data (kind %s, edit=%v)", a.Kind, edit)
		}
	}

	f := newFixture(t, `{"actions":[{"kind":"replace_plan"}]}`, nil)
	got, err := f.svc.ProposeActions(context.Background(), f.uid, f.tid, uuid.Nil, []Action{{Kind: KindReplacePlan, PlanDays: generatedDays()}})
	require.NoError(t, err)
	require.Empty(t, got)
	require.Empty(t, f.store.byID, "nothing stored")

	got, err = f.svc.Propose(context.Background(), f.uid, f.tid, uuid.Nil, "replace it all")
	require.NoError(t, err)
	require.Empty(t, got)
	require.Empty(t, f.store.byID)
}

func TestProposePlanReplaceSupersedes(t *testing.T) {
	f := newFixture(t, `{"actions":[]}`, nil)
	m := newCountingMeter()
	f.svc.d.Meter = m
	ctx := context.Background()

	first, err := f.svc.ProposePlanReplace(ctx, f.uid, f.tid, uuid.Nil, generatedDays())
	require.NoError(t, err)
	require.NotNil(t, first)
	require.Equal(t, KindReplacePlan, first.Action.Kind)
	require.Equal(t, f.now.Add(proposalTTL), first.ExpiresAt)

	// An unrelated pending card is left alone.
	other := &Proposal{UserID: f.uid, TripID: f.tid, Action: Action{Kind: KindSetDates, StartDate: "2026-11-12", EndDate: "2026-11-17"}, ExpiresAt: f.now.Add(proposalTTL)}
	require.NoError(t, f.store.Create(ctx, other))

	newer := append(generatedDays(), trip.TripDay{DayNumber: 3, Stops: []trip.TripStop{{Name: "Sintra"}}})
	second, err := f.svc.ProposePlanReplace(ctx, f.uid, f.tid, uuid.Nil, newer)
	require.NoError(t, err)
	require.NotNil(t, second)

	pending := pendingOf(f.store, f.tid, KindReplacePlan)
	require.Len(t, pending, 1)
	require.Equal(t, second.ID, pending[0].ID)
	require.Equal(t, StatusDismissed, f.store.byID[first.ID].Status)
	require.Equal(t, StatusPending, f.store.byID[other.ID].Status)

	_, msg, err := f.svc.Apply(ctx, f.uid, second.ID, nil, 3)
	require.NoError(t, err)
	require.NotEmpty(t, msg.Content)
	require.Len(t, f.plans.replaced, 1)
	require.Equal(t, newer, f.plans.replaced[0], "the stored days, not a regeneration")
	require.Zero(t, f.regen.calls)
	require.Empty(t, m.spends, "confirming spends no edit and no re-plan unit")
	require.Empty(t, m.refunds)
}

func TestProposePlanReplaceOwnerOnly(t *testing.T) {
	g := newTogether(t)
	ctx := context.Background()
	p, err := g.svc.ProposePlanReplace(ctx, g.co, g.tid, uuid.Nil, generatedDays())
	require.NoError(t, err)
	require.Nil(t, p, "a co-planner is offered nothing")
	require.Empty(t, g.store.byID)

	p, err = g.svc.ProposePlanReplace(ctx, g.uid, g.tid, uuid.Nil, nil)
	require.NoError(t, err)
	require.Nil(t, p, "no days, no card")
}

func TestReplacePlanIsNotListed(t *testing.T) {
	g := newTogether(t)
	ctx := context.Background()
	replace, err := g.svc.ProposePlanReplace(ctx, g.uid, g.tid, uuid.Nil, generatedDays())
	require.NoError(t, err)
	require.NotNil(t, replace)
	add := &Proposal{UserID: g.uid, TripID: g.tid, Action: g.addStop("Pasteis"), ExpiresAt: g.now.Add(proposalTTL)}
	require.NoError(t, g.store.Create(ctx, add))

	for name, who := range map[string]uuid.UUID{"owner": g.uid, "co-planner": g.co} {
		for _, closed := range []bool{false, true} {
			views, err := g.svc.List(ctx, who, g.tid, closed)
			require.NoError(t, err, name)
			require.Len(t, views, 1, name)
			require.Equal(t, KindAddStop, views[0].Action.Kind, name)
		}
	}
}

func TestReplacePlanToProto(t *testing.T) {
	f := newFixture(t, `{"actions":[]}`, nil)
	p, err := f.svc.ProposePlanReplace(context.Background(), f.uid, f.tid, uuid.Nil, generatedDays())
	require.NoError(t, err)
	msg := ToProto(p)
	rp := msg.GetAction().GetReplacePlan()
	require.NotNil(t, rp)
	require.EqualValues(t, 2, rp.GetDayCount())
	require.EqualValues(t, 3, rp.GetStopCount())
	require.NotContains(t, msg.String(), "Alfama")
	require.NotContains(t, msg.String(), "Belem")
	require.NotContains(t, p.Summary, "Alfama")
}
