package tripaction

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func editSnap() Snapshot {
	s := snap
	s.EditMode = true
	return s
}

func TestEditModeAllowsADaylessAdd(t *testing.T) {
	reply := `{"actions":[{"kind":"add_stop","place":"Belém Tower","named":true}]}`

	got, err := Extract(context.Background(), &scripted{replies: []string{reply}}, "add Belém Tower", editSnap())
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, 0, got[0].Day)
	require.True(t, got[0].Named)
	require.Equal(t, "Belém Tower", got[0].PlaceQuery)

	def := snap
	def.Itinerary = "Day 1: Alfama"
	got, err = Extract(context.Background(), &scripted{replies: []string{reply}}, "add Belém Tower", def)
	require.NoError(t, err)
	require.Empty(t, got, "default mode still needs a day")

	_, err = normalizeStopEdit(Action{Kind: KindAddStop, PlaceQuery: "x"}, 3)
	require.ErrorIs(t, err, ErrInvalid)

	_, err = normalizeStopEditIn(Action{Kind: KindAddStop, Day: 9, PlaceQuery: "x"}, 3, true)
	require.ErrorIs(t, err, ErrInvalid, "a given day must be in range")
	_, err = normalizeStopEditIn(Action{Kind: KindRemoveStop, StopName: "x"}, 3, true)
	require.ErrorIs(t, err, ErrInvalid, "only add_stop may omit the day")
}

func TestDefaultModeDropsNamed(t *testing.T) {
	a, err := normalizeStopEdit(Action{Kind: KindAddStop, Day: 1, PlaceQuery: "x", Named: true}, 3)
	require.NoError(t, err)
	require.False(t, a.Named)
}

func tenAdds() string {
	var b strings.Builder
	b.WriteString(`{"actions":[`)
	for i := 0; i < 10; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"kind":"add_stop","day":1,"place":"Place"}`)
	}
	b.WriteString(`]}`)
	return b.String()
}

func TestEditModeTakesEightActions(t *testing.T) {
	got, err := Extract(context.Background(), &scripted{replies: []string{tenAdds()}}, "lots", editSnap())
	require.NoError(t, err)
	require.Len(t, got, maxEditActions)
	require.Equal(t, 8, maxEditActions)

	def := snap
	def.Itinerary = "Day 1: Alfama"
	got, err = Extract(context.Background(), &scripted{replies: []string{tenAdds()}}, "lots", def)
	require.NoError(t, err)
	require.Len(t, got, maxActions)
}

func TestEditModeOffersStopKindsOnAnEmptyTrip(t *testing.T) {
	edit, def := &scripted{replies: []string{`{"actions":[]}`}}, &scripted{replies: []string{`{"actions":[]}`}}
	s := editSnap()
	require.Empty(t, s.Itinerary)
	_, err := Extract(context.Background(), edit, "add the Belém Tower and Pastéis de Belém", s)
	require.NoError(t, err)
	require.Contains(t, edit.prompts[0], "add_stop")
	require.Contains(t, edit.prompts[0], "Pastéis de Belém")

	_, err = Extract(context.Background(), def, "add the Belém Tower", snap)
	require.NoError(t, err)
	require.NotContains(t, def.prompts[0], "add_stop")
}

func TestEditModeStillRefusesOtherCity(t *testing.T) {
	reply := `{"other_city":"Rome","actions":[{"kind":"add_stop","place":"Colosseum","named":true}]}`
	got, err := Extract(context.Background(), &scripted{replies: []string{reply}}, "Colosseum", editSnap())
	require.NoError(t, err)
	require.Empty(t, got)
	got, err = Extract(context.Background(), &scripted{replies: []string{reply}}, "Colosseum", snap)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestEditModeVetsTheCityOfAnAdd(t *testing.T) {
	s := editSnap()
	s.Cities = []string{"Lisbon", "Porto"}
	reply := `{"actions":[{"kind":"add_stop","place":"Ribeira","city":"porto"},{"kind":"add_stop","place":"Rome thing","city":"Rome"},{"kind":"add_stop","place":"Anywhere"}]}`
	got, err := Extract(context.Background(), &scripted{replies: []string{reply}}, "x", s)
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, "Porto", got[0].City)
	require.Equal(t, "", got[1].City)
}

// A session follow-up routes to the session's trip with no edit verb and no
// trip named ("now do Rome" in a Lisbon session). other_city is the only
// guard that it is not an edit: the edit prompt asks for it, a reply naming
// another city is no change, and Edit answers it as empty, at no cost, so
// the chat falls through to a search.
func TestEditModeOtherCityIsAnEmptyEdit(t *testing.T) {
	gen := &scripted{replies: []string{`{"other_city":"Rome","actions":[]}`}}
	_, err := Extract(context.Background(), gen, "now plan 3 days in Rome", editSnap())
	require.NoError(t, err)
	require.Contains(t, gen.prompts[0], `Set "other_city" to the city when the message is about planning somewhere that is not one of the trip's cities`)
	require.Contains(t, gen.prompts[0], "Message: now plan 3 days in Rome")

	a := newApplyFixture(t, `{"other_city":"Rome","actions":[{"kind":"add_stop","place":"Colosseum","named":true}]}`, []string{"Alfama"})
	res, err := a.svc.Edit(context.Background(), EditRequest{
		UserID: a.uid, TripID: a.tid, Message: "now plan 3 days in Rome", RequestID: "r1", EditMode: true, AutoApply: true,
	})
	require.NoError(t, err)
	require.True(t, res.Empty(), "another city is no edit")
	require.Equal(t, res.PriorVersion, res.AppliedVersion)
	require.Zero(t, a.meter.spends[UnitEdit], "and costs no edit unit")
	require.Empty(t, a.log.rows, "the claim is released, so a re-send runs again")
}

// fixDayLine is the kind line the edit prompt gains when the trip has a day today.
const fixDayLine = `- {"kind":"fix_day","reason":"running_late|raining|closed|cut_one","stop_name":"<the stop they say is closed, as listed; omit otherwise>"}  (the traveller says today is going wrong: "ugh, it's bucketing down")` + "\n"

func TestExtractOffersFixDayOnlyToday(t *testing.T) {
	prompt := func(s Snapshot) string {
		gen := &scripted{replies: []string{`{"actions":[]}`}}
		_, err := Extract(context.Background(), gen, "ugh, it's bucketing down", s)
		require.NoError(t, err)
		return gen.prompts[0]
	}
	edit := editSnap()
	edit.Itinerary = "Day 1: Belém Tower; LX Factory"
	plainEdit := prompt(edit)
	require.NotContains(t, plainEdit, "fix_day", "edit mode without a day today")

	fix := edit
	fix.FixToday = true
	withFix := prompt(fix)
	require.Contains(t, withFix, fixDayLine)
	require.Equal(t, plainEdit, strings.Replace(withFix, fixDayLine, "", 1),
		"the fix line is the only difference: the edit prompt is otherwise byte-identical")
	moveLine := `"to_day":M}` + "\n"
	require.Contains(t, withFix, moveLine+fixDayLine, "the fix kind follows the stop kinds")

	def := snap
	def.FixToday = true
	def.Itinerary = "Day 1: Alfama"
	require.NotContains(t, prompt(def), "fix_day", "the default prompt never offers a fix")
	for _, p := range []string{plainEdit, withFix} {
		require.NotRegexp(t, `-?\d+\.\d{3,}`, p, "no coordinates")
	}
}

func TestVetActionsKeepsAFixAlone(t *testing.T) {
	fix := editSnap()
	fix.FixToday = true
	fix.Itinerary = "Day 1: Belém Tower"

	got := vetActions([]Action{
		{Kind: KindAddStop, Day: 1, PlaceQuery: "a rooftop bar"},
		{Kind: KindFixDay, Reason: "closed", StopName: "  Belém Tower ", StopID: uuid.NewString(), DayID: uuid.NewString()},
	}, fix)
	require.Equal(t, []Action{{Kind: KindFixDay, Reason: "closed", StopName: "Belém Tower"}}, got,
		"the fix alone, with only its reason and stop name")

	many := make([]Action, 0, maxEditActions+1)
	for i := 0; i < maxEditActions; i++ {
		many = append(many, Action{Kind: KindAddStop, PlaceQuery: "bar"})
	}
	many = append(many, Action{Kind: KindFixDay, Reason: "raining"})
	require.Equal(t, []Action{{Kind: KindFixDay, Reason: "raining"}}, vetActions(many, fix), "a fix past the cap still wins")

	for _, reason := range []string{"running_late", "raining", "closed", "cut_one"} {
		require.Len(t, vetActions([]Action{{Kind: KindFixDay, Reason: reason}}, fix), 1, reason)
	}
	require.Empty(t, vetActions([]Action{{Kind: KindFixDay, Reason: "hungry"}}, fix), "an unknown reason")
	require.Empty(t, vetActions([]Action{{Kind: KindFixDay}}, fix), "no reason")

	noDay := fix
	noDay.FixToday = false
	require.Equal(t, []Action{{Kind: KindAddStop, Day: 1, PlaceQuery: "a rooftop bar"}},
		vetActions([]Action{{Kind: KindFixDay, Reason: "raining"}, {Kind: KindAddStop, Day: 1, PlaceQuery: "a rooftop bar"}}, noDay),
		"no day today: the fix is dropped, the rest stands")
	notEdit := fix
	notEdit.EditMode = false
	require.Empty(t, vetActions([]Action{{Kind: KindFixDay, Reason: "raining"}}, notEdit), "outside edit mode")
}
