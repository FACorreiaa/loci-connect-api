package tripaction

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// fakeFinder answers a lookup by "query@city", else by query alone.
type fakeFinder struct {
	mu    sync.Mutex
	found map[string][]locitypes.POIDetailedInfo
	asked []string
}

func (f *fakeFinder) FindPOIsInCity(_ context.Context, query, city string) ([]locitypes.POIDetailedInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, query+"@"+city)
	if r, ok := f.found[query+"@"+city]; ok {
		return r, nil
	}
	return f.found[query], nil
}

func places(names ...string) []locitypes.POIDetailedInfo {
	out := make([]locitypes.POIDetailedInfo, len(names))
	for i, n := range names {
		out[i] = locitypes.POIDetailedInfo{ID: uuid.New(), Name: n}
	}
	return out
}

// addsReply is an edit-mode extraction of day-less adds.
func addsReply(t *testing.T, named bool, queries ...string) string {
	t.Helper()
	type add struct {
		Kind  Kind   `json:"kind"`
		Place string `json:"place"`
		Named bool   `json:"named"`
	}
	doc := struct {
		Actions []add `json:"actions"`
	}{}
	for _, q := range queries {
		doc.Actions = append(doc.Actions, add{Kind: KindAddStop, Place: q, Named: named})
	}
	b, err := json.Marshal(doc)
	require.NoError(t, err)
	return string(b)
}

type applyFixture struct {
	*fixture
	finder *fakeFinder
	spots  *fakeSpots
	meter  *countingMeter
	log    *memEditLog
	days   []uuid.UUID
}

// newApplyFixture is the owner's one-city Lisbon trip at version 3, a day
// per entry of days holding the stops named there.
func newApplyFixture(t *testing.T, reply string, days ...[]string) *applyFixture {
	t.Helper()
	f := newFixture(t, reply, nil)
	tr := f.plans.trips.t
	tr.Days = nil
	a := &applyFixture{
		fixture: f, finder: &fakeFinder{found: map[string][]locitypes.POIDetailedInfo{}},
		spots: &fakeSpots{}, meter: newCountingMeter(), log: newMemEditLog(),
	}
	for i, names := range days {
		d := trip.TripDay{ID: uuid.New(), DayNumber: int32(i + 1)}
		for _, n := range names {
			d.Stops = append(d.Stops, trip.TripStop{ID: uuid.New(), Name: n})
		}
		tr.Days = append(tr.Days, d)
		a.days = append(a.days, d.ID)
	}
	f.svc.d.Finder, f.svc.d.Spots, f.svc.d.Meter, f.svc.d.EditLog = a.finder, a.spots, a.meter, a.log
	return a
}

func (a *applyFixture) edit(t *testing.T) *EditResult {
	t.Helper()
	res, err := a.svc.Edit(context.Background(), EditRequest{
		UserID: a.uid, TripID: a.tid, Message: "x", RequestID: "r1", EditMode: true, AutoApply: true,
	})
	require.NoError(t, err)
	return res
}

func stopIDs(t *trip.Trip) map[uuid.UUID]bool {
	ids := map[uuid.UUID]bool{}
	for _, d := range t.Days {
		for _, s := range d.Stops {
			ids[s.ID] = true
		}
	}
	return ids
}

func TestThreeAddsAreOneWrite(t *testing.T) {
	a := newApplyFixture(t, addsReply(t, true, "Belém Tower", "Jerónimos Monastery", "Pastéis de Belém"),
		[]string{"Alfama"}, nil, nil)
	for _, q := range []string{"Belém Tower", "Jerónimos Monastery", "Pastéis de Belém"} {
		a.finder.found[q] = places(q)
	}
	before := stopIDs(a.plans.trips.t)

	res := a.edit(t)

	require.Len(t, a.plans.edits, 1)
	call := a.plans.edits[0]
	require.Equal(t, "ai_edit", call.meta.Source)
	require.Equal(t, a.uid, call.meta.ActorID)
	require.NotEmpty(t, call.meta.Summary)
	require.Equal(t, int64(3), call.base)
	require.Len(t, call.ops, 3)
	for _, op := range call.ops {
		require.Equal(t, trip.StopAdd, op.Kind)
	}
	require.Equal(t, []string{"edit_stops:ai_edit:3"}, a.plans.applied, "no AddStop call")
	require.Equal(t, 1, a.meter.spends[UnitEdit])
	require.Zero(t, a.meter.refunds[UnitEdit])

	require.NotNil(t, res.Trip)
	require.Equal(t, res.PriorVersion+1, res.AppliedVersion)
	require.Equal(t, res.Trip.Version, res.AppliedVersion)
	require.Len(t, res.AddedStopIDs, 3)
	after := stopIDs(res.Trip)
	for _, id := range res.AddedStopIDs {
		require.True(t, after[id], "an added id is on the saved trip")
		require.False(t, before[id], "and was not on the loaded one")
	}
	require.Empty(t, res.ChangedStopIDs)
	require.Empty(t, res.Proposals)
	require.Empty(t, a.store.byID)
	require.Empty(t, a.spots.asked, "the legacy search can generate places; edit mode never calls it")
	require.True(t, a.log.rows[a.uid.String()+"r1"].Finished)
	require.Equal(t, res.AppliedVersion, a.log.rows[a.uid.String()+"r1"].AppliedVersion)
}

func TestDaylessAddsSpreadOverTheLightestDays(t *testing.T) {
	a := newApplyFixture(t, addsReply(t, true, "P1", "P2", "P3"),
		[]string{"A", "B", "C"}, []string{"D"}, []string{"E"})
	for _, q := range []string{"P1", "P2", "P3"} {
		a.finder.found[q] = places(q)
	}
	a.edit(t)
	require.Len(t, a.plans.edits, 1)
	var got []uuid.UUID
	for _, op := range a.plans.edits[0].ops {
		got = append(got, op.DayID)
	}
	require.Equal(t, []uuid.UUID{a.days[1], a.days[2], a.days[1]}, got)
}

func TestDaylessAddOnAMultiCityTrip(t *testing.T) {
	reply := `{"actions":[
		{"kind":"add_stop","place":"Livraria Lello","named":true},
		{"kind":"add_stop","place":"Time Out Market","named":true,"city":"Lisbon"}]}`
	a := newApplyFixture(t, reply, nil, []string{"Alfama"}, []string{"Ribeira"}, nil)
	tr := a.plans.trips.t
	tr.Cities = []trip.TripCity{{CityName: "Lisbon"}, {CityName: "Porto"}}
	for i, city := range []string{"Lisbon", "Lisbon", "Porto", "Porto"} {
		tr.Days[i].CityName = city
	}
	a.finder.found["Livraria Lello@Lisbon"] = places("Livraria Bertrand")
	a.finder.found["Livraria Lello@Porto"] = places("Livraria Lello")
	a.finder.found["Time Out Market@Lisbon"] = places("Time Out Market")

	a.edit(t)
	require.Len(t, a.plans.edits, 1)
	ops := a.plans.edits[0].ops
	require.Len(t, ops, 2)
	require.Equal(t, "Livraria Lello", ops[0].Stop.Name)
	require.Equal(t, a.days[3], ops[0].DayID, "a Porto day, the lighter one")
	require.Equal(t, a.days[0], ops[1].DayID, "a Lisbon day, the lighter one")
	require.Contains(t, a.finder.asked, "Livraria Lello@Lisbon", "trip cities are searched in order")
	require.NotContains(t, a.finder.asked, "Time Out Market@Porto", "a named city is the only one searched")
}

func TestNamedPlaceNeedsItsName(t *testing.T) {
	t.Run("a lookalike is not the place", func(t *testing.T) {
		a := newApplyFixture(t, addsReply(t, true, "Time Out Market"), nil, nil)
		a.finder.found["Time Out Market"] = places("Mercado da Ribeira Food Hall")
		res := a.edit(t)
		require.Empty(t, a.plans.edits, "nothing applied")
		require.True(t, res.Empty())
		require.Empty(t, a.spots.asked, "the legacy search was never called")
		require.Equal(t, []string{"Time Out Market@Lisbon"}, a.finder.asked)
	})
	for _, q := range []string{"Belem Tower", "the Belém Tower"} {
		t.Run("folded: "+q, func(t *testing.T) {
			a := newApplyFixture(t, addsReply(t, true, q), nil, nil)
			a.finder.found[q] = places("Padrão dos Descobrimentos", "Belém Tower")
			a.edit(t)
			require.Len(t, a.plans.edits, 1)
			require.Equal(t, "Belém Tower", a.plans.edits[0].ops[0].Stop.Name)
		})
	}
	t.Run("a kind of place takes the first result", func(t *testing.T) {
		a := newApplyFixture(t, addsReply(t, false, "a rooftop bar"), nil, nil)
		a.finder.found["a rooftop bar"] = places("Park Bar", "Topo Chiado")
		a.edit(t)
		require.Len(t, a.plans.edits, 1)
		require.Equal(t, "Park Bar", a.plans.edits[0].ops[0].Stop.Name)
	})
}

func TestPlaceAlreadyOnTheTripIsSkipped(t *testing.T) {
	t.Run("same POI id", func(t *testing.T) {
		a := newApplyFixture(t, addsReply(t, true, "Belém Tower", "LX Factory"), []string{"Torre de Belém"}, nil)
		tower := places("Belém Tower")
		a.plans.trips.t.Days[0].Stops[0].POIID = tower[0].ID.String()
		a.finder.found["Belém Tower"] = tower
		a.finder.found["LX Factory"] = places("LX Factory")

		res := a.edit(t)
		require.Len(t, a.plans.edits, 1)
		require.Len(t, a.plans.edits[0].ops, 1)
		require.Equal(t, "LX Factory", a.plans.edits[0].ops[0].Stop.Name)
		require.Equal(t, []string{"Belém Tower"}, res.Skipped)
		require.Contains(t, res.Summary, "Belém Tower is already on the trip")
		require.Contains(t, res.Summary, "LX Factory")
		require.Len(t, res.AddedStopIDs, 1)
	})
	t.Run("every place skipped", func(t *testing.T) {
		a := newApplyFixture(t, addsReply(t, true, "Belém Tower"), []string{"Belém Tower"}, nil)
		a.finder.found["Belém Tower"] = places("BELEM TOWER")

		res := a.edit(t)
		require.False(t, res.Empty())
		require.Equal(t, []string{"BELEM TOWER"}, res.Skipped, "the same folded name")
		require.Empty(t, a.plans.edits, "nothing written")
		require.Nil(t, res.Trip)
		require.Equal(t, res.PriorVersion, res.AppliedVersion)
		require.Equal(t, 1, a.meter.spends[UnitEdit])
		require.Zero(t, a.meter.refunds[UnitEdit], "the turn keeps its unit")
		require.Zero(t, a.log.releases)
		require.True(t, a.log.rows[a.uid.String()+"r1"].Finished)
	})
}

const addReplanDates = `{"actions":[
	{"kind":"add_stop","place":"LX Factory","named":true},
	{"kind":"regenerate_days","days":4},
	{"kind":"set_dates","start_date":"2026-11-12","end_date":"2026-11-15"}]}`

func TestReplanAndHotelsStayCards(t *testing.T) {
	a := newApplyFixture(t, addReplanDates, nil, nil)
	a.finder.found["LX Factory"] = places("LX Factory")

	res := a.edit(t)
	require.Len(t, a.plans.edits, 1)
	require.Len(t, a.plans.edits[0].ops, 1)
	require.Len(t, res.AddedStopIDs, 1)
	require.Len(t, res.Proposals, 2)
	kinds := []Kind{res.Proposals[0].Action.Kind, res.Proposals[1].Action.Kind}
	require.ElementsMatch(t, []Kind{KindRegenerateDays, KindSetDates}, kinds)
	require.Len(t, a.store.byID, 2)
	require.Equal(t, 1, a.meter.spends[UnitEdit])
	require.Len(t, a.log.rows[a.uid.String()+"r1"].ProposalIDs, 2)
}

func TestCardStoreFailureAfterTheWriteStands(t *testing.T) {
	a := newApplyFixture(t, addReplanDates, nil, nil)
	a.finder.found["LX Factory"] = places("LX Factory")
	a.svc.d.Store = &failNthStore{Store: a.store, n: 1}

	res := a.edit(t)
	require.Len(t, a.plans.edits, 1)
	require.Equal(t, res.PriorVersion+1, res.AppliedVersion)
	require.NotNil(t, res.Trip)
	require.Empty(t, res.Proposals)
	require.True(t, a.log.rows[a.uid.String()+"r1"].Finished, "Finish ran")
	require.Zero(t, a.log.releases)
	require.Zero(t, a.meter.refunds[UnitEdit])
}

func TestAutoApplyWriteErrorRefunds(t *testing.T) {
	a := newApplyFixture(t, addsReply(t, true, "LX Factory"), nil, nil)
	a.finder.found["LX Factory"] = places("LX Factory")
	a.plans.fail = trip.ErrVersionConflict

	_, err := a.svc.Edit(context.Background(), EditRequest{
		UserID: a.uid, TripID: a.tid, Message: "x", RequestID: "r1", EditMode: true, AutoApply: true,
	})
	require.ErrorIs(t, err, trip.ErrVersionConflict)
	require.Equal(t, 1, a.meter.refunds[UnitEdit])
	require.True(t, a.meter.refundCtxOK)
	require.Equal(t, 1, a.log.releases)
	require.Empty(t, a.store.byID)
}

func TestAutoApplyReplaysRepeatedRequest(t *testing.T) {
	a := newApplyFixture(t, addsReply(t, true, "LX Factory"), nil, nil)
	a.finder.found["LX Factory"] = places("LX Factory")
	llm := a.svc.d.LLM.(*scripted)

	first := a.edit(t)
	second := a.edit(t)
	require.True(t, second.Replayed)
	require.False(t, second.Empty())
	require.Equal(t, first.PriorVersion, second.PriorVersion)
	require.Equal(t, first.AppliedVersion, second.AppliedVersion)
	require.NotNil(t, second.Trip, "the trip as it is now")
	require.Equal(t, first.AppliedVersion, second.Trip.Version)
	require.True(t, stopIDs(second.Trip)[first.AddedStopIDs[0]])
	require.False(t, second.AwaitsOwner)
	require.Len(t, a.plans.edits, 1, "EditStops ran once")
	require.Equal(t, 1, a.meter.spends[UnitEdit])
	require.Len(t, llm.prompts, 1)
}

func TestEditModeCoPlannerSuggests(t *testing.T) {
	g := newTogether(t)
	g.chat(addsReply(t, true, "LX Factory"))
	finder := &fakeFinder{found: map[string][]locitypes.POIDetailedInfo{"LX Factory": places("LX Factory")}}
	g.svc.d.Finder, g.svc.d.Meter, g.svc.d.EditLog = finder, newCountingMeter(), newMemEditLog()
	req := EditRequest{UserID: g.co, TripID: g.tid, Message: "x", RequestID: "r1", EditMode: true, AutoApply: true}

	res, err := g.svc.Edit(context.Background(), req)
	require.NoError(t, err)
	require.Empty(t, g.plans.edits, "a co-planner never writes")
	require.True(t, res.AwaitsOwner)
	require.Len(t, res.Proposals, 1)
	p := res.Proposals[0]
	require.Equal(t, KindAddStop, p.Action.Kind)
	require.Equal(t, "LX Factory", p.Action.Stop.Name)
	require.Equal(t, g.plans.trips.t.Days[1].ID.String(), p.Action.DayID, "the lighter day")
	require.Equal(t, "Add LX Factory to day 2.", p.Summary)
	require.Len(t, g.notify.sent, 1)

	again, err := g.svc.Edit(context.Background(), req)
	require.NoError(t, err)
	require.True(t, again.Replayed)
	require.True(t, again.AwaitsOwner, "a replay still says who decides")
	require.Nil(t, again.Trip)
}

func removeReply(day int, name string) string {
	b, _ := json.Marshal(map[string]any{"actions": []map[string]any{{"kind": "remove_stop", "day": day, "stop_name": name}}})
	return string(b)
}

// A remove, replace or move is written without a confirm only when exactly
// one stop surely matches; a loose or ambiguous match is a card the owner
// confirms, and stopNamed's partial match alone never writes.
func TestUnsureStopMatchIsACard(t *testing.T) {
	cases := []struct {
		name string
		days [][]string
		ask  string
		want [2]int // day index, stop index of the stop the card names
	}{
		{"the asked name holds the stop's", [][]string{{"Belém Tower", "Belém Tower Café"}}, "visit the Belém Tower Café now", [2]int{0, 0}},
		{"a stop holding a longer name", [][]string{{"Café"}}, "Café A Brasileira", [2]int{0, 0}},
		{"two museums on the day", [][]string{{"National Tile Museum", "Museum of Art"}}, "the museum", [2]int{0, 0}},
		{"two museums elsewhere", [][]string{{"Alfama"}, {"National Tile Museum"}, {"Museum of Art"}}, "the museum", [2]int{1, 0}},
		{"two on the day", [][]string{{"Belém Tower", "Belém Tower Café"}}, "Belém", [2]int{0, 0}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := newApplyFixture(t, removeReply(1, c.ask), c.days...)
			want := a.plans.trips.t.Days[c.want[0]].Stops[c.want[1]].ID
			res := a.edit(t)
			require.Empty(t, a.plans.edits, "nothing written without a confirm")
			require.Nil(t, res.Trip)
			require.Len(t, res.Proposals, 1)
			require.Equal(t, KindRemoveStop, res.Proposals[0].Action.Kind)
			require.Equal(t, want.String(), res.Proposals[0].Action.StopID)
			require.Equal(t, 1, a.meter.spends[UnitEdit])
			require.Zero(t, a.meter.refunds[UnitEdit])
		})
	}
}

func TestSureStopMatchIsWritten(t *testing.T) {
	cases := []struct {
		name string
		days [][]string
		day  int
		ask  string
		want [2]int
	}{
		{"folded exact", [][]string{{"Belém Tower", "Belém Tower Café"}}, 1, "Belem Tower", [2]int{0, 0}},
		{"one stop holding the name", [][]string{{"Alfama"}, {"National Tile Museum"}}, 1, "tile museum", [2]int{1, 0}},
		{"one on the named day beats others elsewhere", [][]string{{"Museum of Art"}, {"National Tile Museum"}}, 2, "museum", [2]int{1, 0}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := newApplyFixture(t, removeReply(c.day, c.ask), c.days...)
			want := a.plans.trips.t.Days[c.want[0]].Stops[c.want[1]].ID
			res := a.edit(t)
			require.Len(t, a.plans.edits, 1)
			require.Equal(t, trip.StopRemove, a.plans.edits[0].ops[0].Kind)
			require.Equal(t, want, a.plans.edits[0].ops[0].StopID)
			require.Empty(t, res.Proposals)
		})
	}
	t.Run("no match is dropped", func(t *testing.T) {
		a := newApplyFixture(t, removeReply(1, "Oceanário"), []string{"Alfama"})
		res := a.edit(t)
		require.True(t, res.Empty())
		require.Empty(t, a.plans.edits)
	})
}

func TestReplaceAndMoveReportChangedIDs(t *testing.T) {
	reply := `{"actions":[
		{"kind":"replace_stop","day":1,"stop_name":"Alfama","place":"LX Factory","named":true},
		{"kind":"move_stop","day":1,"stop_name":"Chiado","to_day":2}]}`
	a := newApplyFixture(t, reply, []string{"Alfama", "Chiado"}, nil)
	a.finder.found["LX Factory"] = places("LX Factory")
	alfama, chiado := a.plans.trips.t.Days[0].Stops[0].ID, a.plans.trips.t.Days[0].Stops[1].ID

	res := a.edit(t)
	require.Len(t, a.plans.edits, 1)
	require.Len(t, a.plans.edits[0].ops, 2)
	require.Empty(t, res.AddedStopIDs, "a replacement is not an add")
	require.Len(t, res.ChangedStopIDs, 2)
	require.Contains(t, res.ChangedStopIDs, chiado, "a moved stop keeps its id")
	require.NotContains(t, res.ChangedStopIDs, alfama)
	day1 := res.Trip.Days[0].Stops
	require.Len(t, day1, 1)
	require.Equal(t, "LX Factory", day1[0].Name)
	require.Contains(t, res.ChangedStopIDs, day1[0].ID, "the replacement's new id")
}

func TestReplaceWithAPlaceOnTheTripIsSkipped(t *testing.T) {
	reply := `{"actions":[{"kind":"replace_stop","day":1,"stop_name":"Alfama","place":"Belém Tower","named":true}]}`
	a := newApplyFixture(t, reply, []string{"Alfama"}, []string{"Belém Tower"})
	a.finder.found["Belém Tower"] = places("Belém Tower")

	res := a.edit(t)
	require.Empty(t, a.plans.edits)
	require.Equal(t, []string{"Belém Tower"}, res.Skipped)
	require.False(t, res.Empty())
}

func TestAddAndReplaceWithTheSamePlaceWritesItOnce(t *testing.T) {
	for name, reply := range map[string]string{
		"add first": `{"actions":[
			{"kind":"add_stop","place":"LX Factory","named":true},
			{"kind":"replace_stop","day":1,"stop_name":"Alfama","place":"LX Factory","named":true}]}`,
		"replace first": `{"actions":[
			{"kind":"replace_stop","day":1,"stop_name":"Alfama","place":"LX Factory","named":true},
			{"kind":"add_stop","place":"LX Factory","named":true}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			a := newApplyFixture(t, reply, []string{"Alfama"}, nil)
			a.finder.found["LX Factory"] = places("LX Factory")
			res := a.edit(t)
			require.Len(t, a.plans.edits, 1)
			require.Len(t, a.plans.edits[0].ops, 1, "LX Factory is written once")
			require.Empty(t, res.Skipped)
		})
	}
}

func TestRemoveThenAddTheSamePlaceMovesIt(t *testing.T) {
	reply := `{"actions":[
		{"kind":"remove_stop","day":1,"stop_name":"Belém Tower"},
		{"kind":"add_stop","day":3,"place":"Belém Tower","named":true}]}`
	a := newApplyFixture(t, reply, []string{"Belém Tower"}, nil, nil)
	a.finder.found["Belém Tower"] = places("Belém Tower")

	res := a.edit(t)
	require.Empty(t, res.Skipped, "a stop the batch removes is not on the trip")
	require.Len(t, a.plans.edits, 1)
	ops := a.plans.edits[0].ops
	require.Len(t, ops, 2)
	require.Equal(t, trip.StopRemove, ops[0].Kind)
	require.Equal(t, trip.StopAdd, ops[1].Kind)
	require.Equal(t, a.days[2], ops[1].DayID)
}

// Two new stops with the same place and name: each is matched to the op
// that wrote it by the day it landed on.
func TestEditedIDsMatchOnTheDay(t *testing.T) {
	day1, day2 := uuid.New(), uuid.New()
	p := trip.TripStop{Name: "P", POIID: "poi"}
	replacement, added := uuid.New(), uuid.New()
	after := &trip.Trip{Days: []trip.TripDay{
		{ID: day1, Stops: []trip.TripStop{{ID: replacement, Name: "P", POIID: "poi"}}},
		{ID: day2, Stops: []trip.TripStop{{ID: added, Name: "P", POIID: "poi"}}},
	}}
	edits := []stopEdit{
		{op: trip.StopOp{Kind: trip.StopAdd, DayID: day2, Stop: p}, onDay: day2},
		{op: trip.StopOp{Kind: trip.StopReplace, StopID: uuid.New(), Stop: p}, onDay: day1},
	}
	gotAdded, gotChanged := editedIDs(map[uuid.UUID]bool{}, after, edits)
	require.Equal(t, []uuid.UUID{added}, gotAdded)
	require.Equal(t, []uuid.UUID{replacement}, gotChanged)
}

func TestPlaceDayPrefersNonTravelDays(t *testing.T) {
	travel, busy := uuid.New(), uuid.New()
	tr := &trip.Trip{Days: []trip.TripDay{
		{ID: travel, DayNumber: 1, TravelDay: true},
		{ID: busy, DayNumber: 2, Stops: []trip.TripStop{{Name: "A"}, {Name: "B"}}},
	}}
	require.Equal(t, busy, placeDay(tr, "", map[uuid.UUID]int{}).ID, "a busier ordinary day beats an empty travel day")
	tr.Days[1].TravelDay = true
	require.Equal(t, travel, placeDay(tr, "", map[uuid.UUID]int{}).ID, "only travel days: the lightest of them")
	require.Nil(t, placeDay(&trip.Trip{}, "", nil))
}

func moveReply(day int, name string, to int) string {
	b, _ := json.Marshal(map[string]any{"actions": []map[string]any{{"kind": "move_stop", "day": day, "stop_name": name, "to_day": to}}})
	return string(b)
}

// Several matches on the named day are a card: the rest of the trip is
// consulted only when the named day has none, so a lone exact match on
// another day never wins silently.
func TestAmbiguousNamedDayNeverLooksTripWide(t *testing.T) {
	for kind, reply := range map[string]string{
		"remove": removeReply(1, "museum"),
		"move":   moveReply(1, "museum", 3),
	} {
		t.Run(kind, func(t *testing.T) {
			a := newApplyFixture(t, reply, []string{"National Tile Museum", "Museum of Art"}, []string{"Museum"}, nil)
			res := a.edit(t)
			require.Empty(t, a.plans.edits, "nothing written without a confirm")
			require.Len(t, res.Proposals, 1)
			require.Equal(t, a.plans.trips.t.Days[0].Stops[0].ID.String(), res.Proposals[0].Action.StopID,
				"the card is about the named day")
		})
	}
}

// A stop on the named day that only holds the name is not sure when another
// day has a stop of exactly that name: the card names the exact one.
func TestHoldingMatchOnTheDayYieldsToAnExactOneElsewhere(t *testing.T) {
	a := newApplyFixture(t, removeReply(1, "Museum"), []string{"National Tile Museum"}, []string{"Museum"})
	res := a.edit(t)
	require.Empty(t, a.plans.edits)
	require.Len(t, res.Proposals, 1)
	require.Equal(t, a.plans.trips.t.Days[1].Stops[0].ID.String(), res.Proposals[0].Action.StopID)
}

func TestApostropheMakesNoStrayWord(t *testing.T) {
	a := newApplyFixture(t, removeReply(1, "Joe"), []string{"Joe's Bar"})
	a.edit(t)
	require.Empty(t, a.plans.edits, `"Joe" is not "Joe's Bar"`)
}

// A replace that is skipped (its place is already on the trip) leaves its
// stop where it was, so a later add of that stop is skipped too.
func TestSkippedReplaceKeepsItsStopOnTheTrip(t *testing.T) {
	reply := `{"actions":[
		{"kind":"replace_stop","day":1,"stop_name":"Alfama","place":"Belém Tower","named":true},
		{"kind":"add_stop","day":2,"place":"Alfama","named":true}]}`
	a := newApplyFixture(t, reply, []string{"Alfama"}, []string{"Belém Tower"})
	a.finder.found["Belém Tower"] = places("Belém Tower")
	a.finder.found["Alfama"] = places("Alfama")

	res := a.edit(t)
	require.Empty(t, a.plans.edits, "Alfama is written zero times")
	require.ElementsMatch(t, []string{"Belém Tower", "Alfama"}, res.Skipped)
}

// An edit that becomes a card reserves neither its place nor its stop: a
// sure edit of the same place or stop later in the batch still applies.
func TestUnsureEditReservesNothing(t *testing.T) {
	t.Run("its place", func(t *testing.T) {
		reply := `{"actions":[
			{"kind":"replace_stop","day":1,"stop_name":"Belém","place":"LX Factory","named":true},
			{"kind":"add_stop","day":2,"place":"LX Factory","named":true}]}`
		a := newApplyFixture(t, reply, []string{"Belém Tower", "Belém Tower Café"}, nil)
		a.finder.found["LX Factory"] = places("LX Factory")

		res := a.edit(t)
		require.Len(t, a.plans.edits, 1)
		require.Len(t, a.plans.edits[0].ops, 1)
		require.Equal(t, trip.StopAdd, a.plans.edits[0].ops[0].Kind)
		require.Len(t, res.Proposals, 1)
		require.Equal(t, KindReplaceStop, res.Proposals[0].Action.Kind)
	})
	t.Run("its stop", func(t *testing.T) {
		reply := `{"actions":[
			{"kind":"remove_stop","day":1,"stop_name":"Belém"},
			{"kind":"remove_stop","day":1,"stop_name":"Belem Tower"}]}`
		a := newApplyFixture(t, reply, []string{"Belém Tower", "Belém Tower Café"})
		tower := a.plans.trips.t.Days[0].Stops[0].ID

		res := a.edit(t)
		require.Len(t, a.plans.edits, 1)
		require.Equal(t, tower, a.plans.edits[0].ops[0].StopID)
		require.Len(t, res.Proposals, 1)
	})
}
