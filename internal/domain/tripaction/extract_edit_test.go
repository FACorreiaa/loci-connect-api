package tripaction

import (
	"context"
	"strings"
	"testing"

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
