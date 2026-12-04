package assistant

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	assistantv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/assistant"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	"github.com/FACorreiaa/loci-connect-api/pkg/anthropic"
)

// fakeEditor stands in for the trip action service's Edit and records what
// reached it.
type fakeEditor struct {
	mu   sync.Mutex
	reqs []tripaction.EditRequest
	res  *tripaction.EditResult
	err  error
}

func (f *fakeEditor) Edit(_ context.Context, req tripaction.EditRequest) (*tripaction.EditResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	return f.res, f.err
}

type editFixture struct {
	*fixture
	editor *fakeEditor
}

// newEditFixture has the caller own a one-day Lisbon trip with Belém Tower on
// it, and edit_trip switched on when enabled.
func newEditFixture(t *testing.T, enabled bool) *editFixture {
	t.Helper()
	base := newFixture(t)
	base.trips.t.UserID = base.user
	base.trips.t.Version = 3
	base.trips.t.Days = []trip.TripDay{{ID: uuid.New(), DayNumber: 1, Stops: []trip.TripStop{{ID: uuid.New(), Name: "Belém Tower"}}}}
	f := &editFixture{fixture: base, editor: &fakeEditor{}}
	f.svc = NewService(Deps{
		Model: f.model, Fallback: f.fall, Store: f.store,
		Sources: Sources{Trips: f.trips, Members: f.trips, Edits: f.editor, TripEditEnabled: enabled},
		Now:     func() time.Time { return time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC) },
	})
	return f
}

// editAsk is a request from a client that renders trip_edited.
func editAsk(text string) *assistantv1.AskAssistantRequest {
	return &assistantv1.AskAssistantRequest{
		Text:         text,
		Capabilities: []assistantv1.AssistantCapability{assistantv1.AssistantCapability_ASSISTANT_CAPABILITY_TRIP_EDIT},
	}
}

func (f *editFixture) run(t *testing.T, req *assistantv1.AskAssistantRequest) []*assistantv1.AssistantEvent {
	t.Helper()
	var events []*assistantv1.AssistantEvent
	require.NoError(t, f.svc.Ask(context.Background(), f.user, req, func(e *assistantv1.AssistantEvent) error {
		events = append(events, e)
		return nil
	}))
	return events
}

// lastToolResult is what the model was told about its last tool call.
func (f *editFixture) lastToolResult(t *testing.T) anthropic.ToolBlock {
	t.Helper()
	req := f.model.reqs[len(f.model.reqs)-1]
	last := req.Messages[len(req.Messages)-1]
	require.Equal(t, anthropic.BlockToolResult, last.Blocks[0].Type)
	return last.Blocks[0]
}

func editTripInput(tripID string, places ...string) string {
	raw, err := json.Marshal(map[string]any{"trip_id": tripID, "places": places})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func tripEditsIn(events []*assistantv1.AssistantEvent) []*assistantv1.AssistantEvent {
	var out []*assistantv1.AssistantEvent
	for _, e := range events {
		if e.GetTripEdited() != nil {
			out = append(out, e)
		}
	}
	return out
}

func TestTypedPlace(t *testing.T) {
	const text = "add Pastéis de Belém and the Belém Tower to my Lisbon trip"
	for _, place := range []string{"Pasteis de Belem", "pastéis de belém", "Belém Tower", "Belem"} {
		require.True(t, typedPlace(text, place), place)
	}
	for _, place := range []string{"a", "to", "my", "", "Bel", "Tower of London"} {
		require.False(t, typedPlace(text, place), place)
	}
}

func TestEditTripNeedsThePlaceInTheUsersText(t *testing.T) {
	cases := map[string][]string{
		"a place only history and a tool result name": {"Belém Tower"},
		"one typed place and one untyped":             {"something nice", "Belém Tower"},
		"a word too short to be a place":              {"to"},
	}
	for name, places := range cases {
		t.Run(name, func(t *testing.T) {
			f := newEditFixture(t, true)
			conv := uuid.New()
			f.store.convs[conv] = memConv{user: f.user, expires: time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC), turns: []Turn{
				{Role: anthropic.RoleUser, Text: "what's on day 1?"},
				{Role: anthropic.RoleAssistant, Text: "Belém Tower is on day 1."},
			}}
			f.model.turns = []scriptedTurn{
				{stop: "tool_use", uses: []anthropic.ToolBlock{use("1", "get_trip", `{"id":"`+f.trips.t.ID.String()+`"}`)}},
				{stop: "tool_use", uses: []anthropic.ToolBlock{use("2", "edit_trip", editTripInput(f.trips.t.ID.String(), places...))}},
				{text: "I can offer that as a card.", stop: "end_turn"},
			}
			req := editAsk("add something nice near there")
			id := conv.String()
			req.ConversationId = &id
			events := f.run(t, req)

			require.Contains(t, f.model.reqs[1].Messages[len(f.model.reqs[1].Messages)-1].Blocks[0].Result, "Belém Tower",
				"the place is in a tool result the model read")
			require.Empty(t, f.editor.reqs, "nothing is applied")
			result := f.lastToolResult(t)
			require.True(t, result.IsError)
			require.Contains(t, result.Result, "propose_trip_change")
			require.Empty(t, tripEditsIn(events))
		})
	}
}

func TestEditTripOwnTripOnly(t *testing.T) {
	f := newEditFixture(t, true)
	f.trips.t.UserID = uuid.New()
	f.trips.role = trip.RoleCoPlanner
	f.model.turns = []scriptedTurn{
		{stop: "tool_use", uses: []anthropic.ToolBlock{use("1", "edit_trip", editTripInput(f.trips.t.ID.String(), "Belém Tower"))}},
		{text: "I'll suggest it to the owner.", stop: "end_turn"},
	}
	events := f.run(t, editAsk("add Belém Tower to our trip"))

	require.Empty(t, f.editor.reqs, "a co-planner's trip is refused before the editor")
	result := f.lastToolResult(t)
	require.True(t, result.IsError)
	require.Contains(t, result.Result, "propose_trip_change")
	require.Empty(t, tripEditsIn(events))
}

func TestEditTripAppliesAndEmits(t *testing.T) {
	f := newEditFixture(t, true)
	added := []uuid.UUID{uuid.New(), uuid.New()}
	after := *f.trips.t
	after.Version = 4
	after.Days = []trip.TripDay{{ID: f.trips.t.Days[0].ID, DayNumber: 1, Stops: []trip.TripStop{
		{ID: uuid.New(), Name: "Belém Tower"},
		{ID: added[0], Name: "Pastéis de Belém"},
		{ID: added[1], Name: "MAAT"},
	}}}
	f.editor.res = &tripaction.EditResult{
		TripID: f.trips.t.ID, Trip: &after, PriorVersion: 3, AppliedVersion: 4, AddedStopIDs: added,
		Summary:    "Added Pastéis de Belém to day 1. Added MAAT to day 1.",
		Skipped:    []string{"Belém Tower"},
		Unresolved: []tripaction.Unresolved{{Query: "Jerónimos cloister cafe", City: "Lisbon"}},
	}
	hydrated := &tripv1.TripDraft{Title: "hydrated"}
	f.svc.d.Sources.PresentTrip = func(_ context.Context, viewer uuid.UUID, tr *trip.Trip) *tripv1.TripDraft {
		if viewer != tr.UserID {
			return nil
		}
		return hydrated
	}
	f.svc = NewService(f.svc.d)

	text := "add Pastéis de Belém, MAAT, the Belém Tower and Jerónimos cloister cafe to my Lisbon trip"
	f.model.turns = []scriptedTurn{
		{stop: "tool_use", uses: []anthropic.ToolBlock{use("1", "edit_trip", editTripInput(f.trips.t.ID.String(),
			"Pastéis de Belém", "MAAT", "Belém Tower", "pasteis de belem", "Jerónimos cloister cafe"))}},
		{text: "Added them.", stop: "end_turn"},
	}
	events := f.run(t, editAsk(text))

	require.Len(t, f.editor.reqs, 1, "one call, one edit unit")
	req := f.editor.reqs[0]
	require.Equal(t, f.user, req.UserID)
	require.Equal(t, f.trips.t.ID, req.TripID)
	require.Equal(t, uuid.Nil, req.SessionID, "an assistant edit belongs to no chat")
	require.Equal(t, text, req.Message)
	require.True(t, req.EditMode)
	require.True(t, req.AutoApply)
	require.True(t, req.StrictNames)
	var queries []string
	for _, a := range req.Actions {
		require.Equal(t, tripaction.KindAddStop, a.Kind)
		require.True(t, a.Named)
		require.Zero(t, a.Day, "the server chooses the day")
		queries = append(queries, a.PlaceQuery)
	}
	require.Equal(t, []string{"Pastéis de Belém", "MAAT", "Belém Tower", "Jerónimos cloister cafe"}, queries,
		"a place given twice is asked for once")

	edits := tripEditsIn(events)
	require.Len(t, edits, 1)
	p := edits[0].GetTripEdited()
	require.Equal(t, f.trips.t.ID.String(), p.GetTripId())
	require.Equal(t, int64(3), p.GetPriorVersion())
	require.Equal(t, int64(4), p.GetAppliedVersion())
	require.Equal(t, []string{added[0].String(), added[1].String()}, p.GetAddedStopIds())
	require.Same(t, hydrated, p.GetTrip(), "the owner's trip is hydrated like the trip API's")

	result := f.lastToolResult(t)
	require.False(t, result.IsError)
	require.Contains(t, result.Result, "Pastéis de Belém")
	require.Contains(t, result.Result, "MAAT")
	require.Contains(t, result.Result, "Belém Tower", "what was skipped")
	require.Contains(t, result.Result, "Jerónimos cloister cafe", "what was not found")
}

func TestEditTripIsHiddenWithoutCapabilityOrFlag(t *testing.T) {
	cases := []struct {
		name       string
		flag, caps bool
		listed     bool
	}{
		{"flag off", false, true, false},
		{"no capability", true, false, false},
		{"both", true, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newEditFixture(t, c.flag)
			f.model.turns = []scriptedTurn{
				{stop: "tool_use", uses: []anthropic.ToolBlock{use("1", "edit_trip", editTripInput(f.trips.t.ID.String(), "Belém Tower"))}},
				{text: "Done.", stop: "end_turn"},
			}
			f.editor.res = &tripaction.EditResult{TripID: f.trips.t.ID, PriorVersion: 3, AppliedVersion: 3, Skipped: []string{"Belém Tower"}}
			req := question("add Belém Tower to my trip")
			if c.caps {
				req = editAsk("add Belém Tower to my trip")
			}
			events := f.run(t, req)

			var names []string
			for _, def := range f.model.reqs[0].Tools {
				names = append(names, def.Name)
			}
			require.Contains(t, names, "get_trip")
			if c.listed {
				require.Contains(t, names, "edit_trip")
				require.Len(t, f.editor.reqs, 1)
				return
			}
			require.NotContains(t, names, "edit_trip")
			require.Empty(t, f.editor.reqs, "a tool the model was not offered does not run")
			require.Equal(t, "no such tool", f.lastToolResult(t).Result)
			for _, e := range events {
				require.NotEqual(t, "Adding that to your trip", e.GetToolStatus().GetLabel(), "turned away before it starts")
			}
		})
	}
}

func TestEditTripAtTheCap(t *testing.T) {
	f := newEditFixture(t, true)
	f.editor.err = &tripaction.LimitError{Unit: tripaction.UnitEdit, Plan: "free", Limit: 20}
	f.model.turns = []scriptedTurn{
		{stop: "tool_use", uses: []anthropic.ToolBlock{use("1", "edit_trip", editTripInput(f.trips.t.ID.String(), "Belém Tower"))}},
		{text: "You've used today's AI edits.", stop: "end_turn"},
	}
	events := f.run(t, editAsk("add Belém Tower to my trip"))

	require.Len(t, f.editor.reqs, 1)
	result := f.lastToolResult(t)
	require.True(t, result.IsError)
	require.Contains(t, result.Result, "You've used today's 20 AI edits. Edit the trip by hand, or try again tomorrow.")
	require.Empty(t, tripEditsIn(events))
}

// The reviewer's probe: a common word of the user's text passes typedPlace
// and reaches the editor, so the editor must only take an exact name.
func TestEditTripAsksForExactNames(t *testing.T) {
	for _, place := range []string{"Lisbon", "nice", "the", "and"} {
		t.Run(place, func(t *testing.T) {
			f := newEditFixture(t, true)
			f.editor.res = &tripaction.EditResult{
				TripID: f.trips.t.ID, PriorVersion: 3, AppliedVersion: 3,
				Unresolved: []tripaction.Unresolved{{Query: place, City: "Lisbon"}},
			}
			f.model.turns = []scriptedTurn{
				{stop: "tool_use", uses: []anthropic.ToolBlock{use("1", "edit_trip", editTripInput(f.trips.t.ID.String(), place))}},
				{text: "ok", stop: "end_turn"},
			}
			f.run(t, editAsk("add MAAT and the Belém Tower, something nice, to my Lisbon trip"))
			require.Len(t, f.editor.reqs, 1)
			require.True(t, f.editor.reqs[0].AutoApply)
			require.True(t, f.editor.reqs[0].StrictNames, "a fragment never writes a longer stored name")
		})
	}
}

func TestEditTripSendsTheUnresolvedToACard(t *testing.T) {
	t.Run("unresolved only", func(t *testing.T) {
		f := newEditFixture(t, true)
		f.editor.res = &tripaction.EditResult{
			TripID: f.trips.t.ID, PriorVersion: 3, AppliedVersion: 3,
			Unresolved: []tripaction.Unresolved{{Query: "pastees de belem", City: "Lisbon"}},
		}
		f.model.turns = []scriptedTurn{
			{stop: "tool_use", uses: []anthropic.ToolBlock{use("1", "edit_trip", editTripInput(f.trips.t.ID.String(), "pastees de belem"))}},
			{text: "I'll offer it as a card.", stop: "end_turn"},
		}
		events := f.run(t, editAsk("add pastees de belem to my trip"))

		require.Empty(t, tripEditsIn(events), "nothing written or skipped: no trip_edited")
		result := f.lastToolResult(t)
		require.Contains(t, result.Result, "propose_trip_change")
		require.Contains(t, result.Result, "pastees de belem")
	})
	t.Run("one added, one unresolved", func(t *testing.T) {
		f := newEditFixture(t, true)
		added := uuid.New()
		after := *f.trips.t
		after.Version = 4
		after.Days = []trip.TripDay{{ID: f.trips.t.Days[0].ID, DayNumber: 1, Stops: []trip.TripStop{{ID: added, Name: "MAAT"}}}}
		f.editor.res = &tripaction.EditResult{
			TripID: f.trips.t.ID, Trip: &after, PriorVersion: 3, AppliedVersion: 4,
			AddedStopIDs: []uuid.UUID{added}, Unresolved: []tripaction.Unresolved{{Query: "pastees de belem", City: "Lisbon"}},
		}
		f.model.turns = []scriptedTurn{
			{stop: "tool_use", uses: []anthropic.ToolBlock{use("1", "edit_trip", editTripInput(f.trips.t.ID.String(), "MAAT", "pastees de belem"))}},
			{text: "Added MAAT.", stop: "end_turn"},
		}
		events := f.run(t, editAsk("add MAAT and pastees de belem to my trip"))

		require.Len(t, tripEditsIn(events), 1)
		result := f.lastToolResult(t)
		require.Contains(t, result.Result, "MAAT")
		require.Regexp(t, `propose_trip_change[^.]*pastees de belem|pastees de belem[^.]*propose_trip_change`, result.Result,
			"the instruction names the place to offer as a card")
	})
}

func TestEditTripSystemPrompt(t *testing.T) {
	cases := []struct {
		name       string
		flag, caps bool
		suffix     bool
	}{
		{"flag off", false, true, false},
		{"no capability", true, false, false},
		{"both", true, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newEditFixture(t, c.flag)
			f.model.turns = []scriptedTurn{{text: "Hi.", stop: "end_turn"}}
			req := question("hello")
			if c.caps {
				req = editAsk("hello")
			}
			f.run(t, req)
			got := f.model.reqs[0].System
			if !c.suffix {
				require.Equal(t, systemPrompt, got, "today's prompt, byte for byte")
				return
			}
			require.Equal(t, systemPrompt+editTripPrompt, got)
			require.Contains(t, got, "edit_trip")
			require.Contains(t, got, "propose_trip_change")
		})
	}
}
