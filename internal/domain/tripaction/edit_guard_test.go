package tripaction

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
)

// An auto-applied edit never removes, replaces or moves a locked stop: a
// sure match on one is a card for the owner, and the turn says it kept it.
func TestLockedStopIsNeverChangedWithoutAConfirm(t *testing.T) {
	cases := []struct {
		name  string
		reply string
		kind  Kind
	}{
		{"remove", `{"actions":[{"kind":"remove_stop","day":1,"stop_name":"Alfama"}]}`, KindRemoveStop},
		{"replace", `{"actions":[{"kind":"replace_stop","day":1,"stop_name":"Alfama","place":"LX Factory","named":true}]}`, KindReplaceStop},
		{"move", `{"actions":[{"kind":"move_stop","day":1,"stop_name":"Alfama","to_day":2}]}`, KindMoveStop},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := newApplyFixture(t, c.reply, []string{"Alfama", "Chiado"}, nil)
			a.finder.found["LX Factory"] = places("LX Factory")
			alfama := &a.plans.trips.t.Days[0].Stops[0]
			alfama.Locked = true

			res := a.edit(t)
			require.Empty(t, a.plans.edits, "a locked stop is not changed without a confirm")
			require.Nil(t, res.Trip)
			require.Len(t, res.Proposals, 1, "it is offered to the owner as a card")
			require.Equal(t, c.kind, res.Proposals[0].Action.Kind)
			require.Equal(t, alfama.ID.String(), res.Proposals[0].Action.StopID)
			require.Contains(t, res.Proposals[0].Summary, "It's locked.")
			require.Equal(t, "Kept Alfama: it's locked.", res.Summary)
			require.Equal(t, 1, a.meter.spends[UnitEdit])
			require.Zero(t, a.meter.refunds[UnitEdit])
		})
	}

	t.Run("the rest of the turn is still written", func(t *testing.T) {
		reply := `{"actions":[
			{"kind":"remove_stop","day":1,"stop_name":"Alfama"},
			{"kind":"remove_stop","day":1,"stop_name":"Chiado"}]}`
		a := newApplyFixture(t, reply, []string{"Alfama", "Chiado"})
		a.plans.trips.t.Days[0].Stops[0].Locked = true
		chiado := a.plans.trips.t.Days[0].Stops[1].ID

		res := a.edit(t)
		require.Len(t, a.plans.edits, 1)
		require.Len(t, a.plans.edits[0].ops, 1)
		require.Equal(t, trip.StopRemove, a.plans.edits[0].ops[0].Kind)
		require.Equal(t, chiado, a.plans.edits[0].ops[0].StopID, "only the unlocked stop is removed")
		require.Len(t, res.Proposals, 1)
		require.Equal(t, KindRemoveStop, res.Proposals[0].Action.Kind)
		require.Equal(t, "Remove Chiado from day 1. Kept Alfama: it's locked.", res.Summary)
	})

	t.Run("a retry after a conflict still keeps it", func(t *testing.T) {
		reply := `{"actions":[
			{"kind":"remove_stop","day":1,"stop_name":"Alfama"},
			{"kind":"remove_stop","day":1,"stop_name":"Chiado"}]}`
		a := newApplyFixture(t, reply, []string{"Alfama", "Chiado"})
		a.plans.trips.t.Days[0].Stops[0].Locked = true
		a.race(1, nil)

		res := a.edit(t)
		require.Len(t, a.plans.edits, 2, "the conflict, then the retry")
		require.Len(t, a.plans.edits[1].ops, 1)
		require.Equal(t, a.plans.trips.t.Days[0].Stops[0].Name, "Alfama", "the locked stop is still on the trip")
		require.Len(t, res.Proposals, 1)
	})

	t.Run("without auto-apply it is a card as before", func(t *testing.T) {
		a := newApplyFixture(t, `{"actions":[{"kind":"remove_stop","day":1,"stop_name":"Alfama"}]}`, []string{"Alfama"})
		a.plans.trips.t.Days[0].Stops[0].Locked = true
		res, err := a.svc.Edit(t.Context(), EditRequest{
			UserID: a.uid, TripID: a.tid, Message: "x", RequestID: "r1", EditMode: true,
		})
		require.NoError(t, err)
		require.Empty(t, a.plans.edits)
		require.Len(t, res.Proposals, 1)
		require.Equal(t, "Remove Alfama from day 1.", res.Proposals[0].Summary, "a card turn's copy is unchanged")
		require.Empty(t, res.Summary)
	})
}

// A kind of place ("named" false or left out) is written only when the
// place picked holds every word asked for; a nearest place that does not is
// a card, never a silent write.
func TestLooseAddIsACard(t *testing.T) {
	t.Run("a generic ask that the pick holds is written", func(t *testing.T) {
		a := newApplyFixture(t, addsReply(t, false, "a rooftop bar"), nil, nil)
		a.finder.found["a rooftop bar"] = places("Topo Chiado", "Park Rooftop Bar")
		res := a.edit(t)
		require.Len(t, a.plans.edits, 1)
		require.Equal(t, "Park Rooftop Bar", a.plans.edits[0].ops[0].Stop.Name, "the result holding every word, not the first")
		require.Empty(t, res.Proposals)
	})
	for name, reply := range map[string]string{
		"named false":    addsReply(t, false, "Colosseum"),
		"named left out": `{"actions":[{"kind":"add_stop","place":"Colosseum"}]}`,
	} {
		t.Run("the nearest place is a card: "+name, func(t *testing.T) {
			a := newApplyFixture(t, reply, nil, nil)
			a.finder.found["Colosseum"] = places("Museu Nacional do Azulejo")
			res := a.edit(t)
			require.Empty(t, a.plans.edits, "nothing written")
			require.Nil(t, res.Trip)
			require.Len(t, res.Proposals, 1)
			require.Equal(t, KindAddStop, res.Proposals[0].Action.Kind)
			require.Equal(t, "Museu Nacional do Azulejo", res.Proposals[0].Action.Stop.Name)
			require.Equal(t, 1, a.meter.spends[UnitEdit])
		})
	}
	t.Run("a loose replacement is a card", func(t *testing.T) {
		reply := `{"actions":[{"kind":"replace_stop","day":1,"stop_name":"Alfama","place":"Colosseum"}]}`
		a := newApplyFixture(t, reply, []string{"Alfama"})
		a.finder.found["Colosseum"] = places("Museu Nacional do Azulejo")
		res := a.edit(t)
		require.Empty(t, a.plans.edits)
		require.Len(t, res.Proposals, 1)
		require.Equal(t, KindReplaceStop, res.Proposals[0].Action.Kind)
	})
	t.Run("a retry after a conflict still cards it", func(t *testing.T) {
		reply := `{"actions":[
			{"kind":"add_stop","place":"Colosseum"},
			{"kind":"add_stop","place":"LX Factory","named":true}]}`
		a := newApplyFixture(t, reply, nil, nil)
		a.finder.found["Colosseum"] = places("Museu Nacional do Azulejo")
		a.finder.found["LX Factory"] = places("LX Factory")
		a.race(1, nil)
		res := a.edit(t)
		require.Len(t, a.plans.edits, 2, "the conflict, then the retry")
		require.Len(t, a.plans.edits[1].ops, 1)
		require.Equal(t, "LX Factory", a.plans.edits[1].ops[0].Stop.Name)
		require.Len(t, res.Proposals, 1)
		require.Equal(t, "Museu Nacional do Azulejo", res.Proposals[0].Action.Stop.Name)
	})
	t.Run("a nearest place already on the trip is unresolved, not skipped", func(t *testing.T) {
		a := newApplyFixture(t, addsReply(t, false, "Colosseum"), []string{"Museu Nacional do Azulejo"})
		a.finder.found["Colosseum"] = places("Museu Nacional do Azulejo")
		res := a.edit(t)
		require.Empty(t, a.plans.edits)
		require.Empty(t, res.Proposals)
		require.Empty(t, res.Skipped, "it was never what was asked for")
		require.Equal(t, []Unresolved{{Query: "Colosseum", City: "Lisbon"}}, res.Unresolved)
	})
}
