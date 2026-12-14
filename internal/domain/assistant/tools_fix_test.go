package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	assistantv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/assistant"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	"github.com/FACorreiaa/loci-connect-api/pkg/anthropic"
)

type fakeFixer struct {
	mu   sync.Mutex
	reqs []trip.DayFixRequest
	res  *tripaction.EditResult
	err  error
}

func (f *fakeFixer) FixTurn(_ context.Context, req trip.DayFixRequest) (*tripaction.EditResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	return f.res, f.err
}

func newFixDayFixture(t *testing.T, fixFlag, editFlag bool) (*editFixture, *fakeFixer) {
	t.Helper()
	f := newEditFixture(t, editFlag)
	fx := &fakeFixer{}
	f.svc.d.Sources.Fixes = fx
	f.svc.d.Sources.FixDayEnabled = fixFlag
	f.svc = NewService(f.svc.d)
	return f, fx
}

func fixDayInput(tripID, reason string) string {
	raw, err := json.Marshal(map[string]any{"trip_id": tripID, "reason": reason})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func (f *editFixture) fixTurns(reason string) {
	f.model.turns = []scriptedTurn{
		{stop: "tool_use", uses: []anthropic.ToolBlock{use("1", "fix_day", fixDayInput(f.trips.t.ID.String(), reason))}},
		{text: "Done.", stop: "end_turn"},
	}
}

func TestFixDayToolNeedsTheUsersOwnWords(t *testing.T) {
	cases := []struct {
		name, text, reason string
		called             bool
	}{
		{"a question", "what's on today?", "raining", false},
		{"their words", "it's raining, sort my day", "raining", true},
		{"another reason", "it's raining, sort my day", "cut_one", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, fx := newFixDayFixture(t, true, true)
			fx.res = &tripaction.EditResult{TripID: f.trips.t.ID, Fix: true, NothingToDo: true, Summary: "Today already works."}
			f.fixTurns(c.reason)
			f.run(t, editAsk(c.text))

			if !c.called {
				require.Empty(t, fx.reqs)
				res := f.lastToolResult(t)
				require.True(t, res.IsError)
				require.Equal(t, "nothing was changed: the user did not ask for that fix in this message.", res.Result)
				return
			}
			require.Len(t, fx.reqs, 1)
			req := fx.reqs[0]
			require.Equal(t, trip.FixRaining, req.Reason)
			require.Equal(t, c.text, req.Message)
			require.Equal(t, f.user, req.UserID)
			require.Equal(t, f.trips.t.ID, req.TripID)
			require.Nil(t, req.Lat)
			require.Nil(t, req.Lon)
			require.Empty(t, req.Timezone)
			require.Equal(t, uuid.Nil, req.DayID)
		})
	}
}

func TestFixDayToolIsListedOnlyWithBothFlags(t *testing.T) {
	cases := []struct {
		name          string
		fix, edit     bool
		caps, members bool
		listed        bool
	}{
		{"both", true, true, true, true, true},
		{"fix flag off", false, true, true, true, false},
		{"edit flag off", true, false, true, true, false},
		{"no capability", true, true, false, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, fx := newFixDayFixture(t, c.fix, c.edit)
			fx.res = &tripaction.EditResult{TripID: f.trips.t.ID, Fix: true, NothingToDo: true, Summary: "ok"}
			f.fixTurns("raining")
			req := question("it's raining, sort my day")
			if c.caps {
				req = editAsk("it's raining, sort my day")
			}
			f.run(t, req)
			var names []string
			for _, def := range f.model.reqs[0].Tools {
				names = append(names, def.Name)
			}
			if c.listed {
				require.Contains(t, names, "fix_day")
				require.Len(t, fx.reqs, 1)
				return
			}
			require.NotContains(t, names, "fix_day")
			require.Empty(t, fx.reqs)
		})
	}
	require.Empty(t, fixTools(Sources{FixDayEnabled: true, TripEditEnabled: true, Members: &fakeTrips{}}), "no fixer")
	require.Empty(t, fixTools(Sources{FixDayEnabled: true, TripEditEnabled: true, Fixes: &fakeFixer{}}), "no members")
}

func TestFixDayToolSendsTripEdited(t *testing.T) {
	t.Run("a written fix", func(t *testing.T) {
		f, fx := newFixDayFixture(t, true, true)
		stop := uuid.New()
		after := *f.trips.t
		after.Version = 4
		hydrated := &tripv1.TripDraft{Title: "hydrated"}
		f.svc.d.Sources.PresentTrip = func(context.Context, uuid.UUID, *trip.Trip) *tripv1.TripDraft { return hydrated }
		f.svc = NewService(f.svc.d)
		fx.res = &tripaction.EditResult{
			TripID: f.trips.t.ID, Trip: &after, PriorVersion: 3, AppliedVersion: 4, Fix: true,
			ChangedStopIDs: []uuid.UUID{stop}, Summary: "Pushed the Tower back an hour.",
			Changes: []trip.FixChange{{StopID: stop, StopName: "Belém Tower", Why: "running late"}},
		}
		f.fixTurns("running_late")
		events := f.run(t, editAsk("I'm running late"))

		edits := tripEditsIn(events)
		require.Len(t, edits, 1)
		p := edits[0].GetTripEdited()
		require.Equal(t, f.trips.t.ID.String(), p.GetTripId())
		require.Equal(t, int64(3), p.GetPriorVersion())
		require.Equal(t, int64(4), p.GetAppliedVersion())
		require.Equal(t, []string{stop.String()}, p.GetChangedStopIds())
		require.Len(t, p.GetChanges(), 1)
		require.Same(t, hydrated, p.GetTrip())
		require.Equal(t, `"Done, the trip is changed: Pushed the Tower back an hour."`, f.lastToolResult(t).Result)
	})
	t.Run("nothing to do", func(t *testing.T) {
		f, fx := newFixDayFixture(t, true, true)
		fx.res = &tripaction.EditResult{TripID: f.trips.t.ID, PriorVersion: 3, AppliedVersion: 3, Fix: true, NothingToDo: true, Summary: "Nothing needs fixing."}
		f.fixTurns("running_late")
		events := f.run(t, editAsk("I'm running late"))

		require.Empty(t, tripEditsIn(events))
		require.True(t, strings.HasPrefix(f.lastToolResult(t).Result, `"Nothing was changed: `), f.lastToolResult(t).Result)
	})
	t.Run("awaits the owner", func(t *testing.T) {
		f, fx := newFixDayFixture(t, true, true)
		fx.res = &tripaction.EditResult{TripID: f.trips.t.ID, PriorVersion: 3, AppliedVersion: 3, Fix: true, AwaitsOwner: true, Summary: "Sent to the trip's planner."}
		f.fixTurns("running_late")
		events := f.run(t, editAsk("I'm running late"))

		edits := tripEditsIn(events)
		require.Len(t, edits, 1)
		require.True(t, edits[0].GetTripEdited().GetAwaitsOwner())
		require.Nil(t, edits[0].GetTripEdited().GetTrip())
		require.Equal(t, `"Nothing was changed: Sent to the trip's planner."`, f.lastToolResult(t).Result)
	})
}

func TestFixDayToolCapReadsAsTheLimitSentence(t *testing.T) {
	f, fx := newFixDayFixture(t, true, true)
	limit := &tripaction.LimitError{Unit: tripaction.UnitReplan, Limit: 5}
	fx.err = limit
	f.fixTurns("raining")
	events := f.run(t, editAsk("it's raining, sort my day"))

	res := f.lastToolResult(t)
	require.True(t, res.IsError)
	require.Equal(t, limit.Error(), res.Result)
	require.Empty(t, tripEditsIn(events))
}

func TestFixDayToolRunsOncePerAsk(t *testing.T) {
	f, fx := newFixDayFixture(t, true, true)
	fx.res = &tripaction.EditResult{TripID: f.trips.t.ID, Fix: true, NothingToDo: true, Summary: "ok"}
	in := fixDayInput(f.trips.t.ID.String(), "cut_one")
	f.model.turns = []scriptedTurn{
		{stop: "tool_use", uses: []anthropic.ToolBlock{use("1", "fix_day", in)}},
		{stop: "tool_use", uses: []anthropic.ToolBlock{use("2", "fix_day", in)}},
		{text: "Done.", stop: "end_turn"},
	}
	f.run(t, editAsk("too much today, drop one"))

	require.Len(t, fx.reqs, 1, "the fixer ran once")
	res := f.lastToolResult(t)
	require.True(t, res.IsError)
	require.Equal(t, "the day was already fixed in this message.", res.Result)
}

func TestFixDayToolRefusedCallDoesNotCount(t *testing.T) {
	f, fx := newFixDayFixture(t, true, true)
	fx.res = &tripaction.EditResult{TripID: f.trips.t.ID, Fix: true, NothingToDo: true, Summary: "ok"}
	id := f.trips.t.ID.String()
	f.model.turns = []scriptedTurn{
		{stop: "tool_use", uses: []anthropic.ToolBlock{use("1", "fix_day", fixDayInput(id, "raining"))}},
		{stop: "tool_use", uses: []anthropic.ToolBlock{use("2", "fix_day", fixDayInput(id, "cut_one"))}},
		{text: "Done.", stop: "end_turn"},
	}
	f.run(t, editAsk("too much today, drop one"))
	require.Len(t, fx.reqs, 1, "the wrong reason was refused first, the right one ran")
}

// fix_day hands the fixer the ask's own zone (AskAssistantRequest.context.
// timezone), and "" when the ask came with no context.
func TestFixDayToolPassesTheAsksZone(t *testing.T) {
	zoneOf := func(t *testing.T, req *assistantv1.AskAssistantRequest) string {
		t.Helper()
		f, fx := newFixDayFixture(t, true, true)
		fx.res = &tripaction.EditResult{TripID: f.trips.t.ID, PriorVersion: 3, AppliedVersion: 3, Fix: true, NothingToDo: true, Summary: "Nothing needs fixing."}
		f.fixTurns("running_late")
		f.run(t, req)
		fx.mu.Lock()
		defer fx.mu.Unlock()
		require.Len(t, fx.reqs, 1)
		return fx.reqs[0].Timezone
	}

	withZone := editAsk("I'm running late")
	withZone.Context = &assistantv1.ClientContext{Timezone: "Europe/Lisbon"}
	require.Equal(t, "Europe/Lisbon", zoneOf(t, withZone))
	require.Empty(t, zoneOf(t, editAsk("I'm running late")), "no context: no zone")
}
