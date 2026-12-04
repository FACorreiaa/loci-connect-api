package tripaction

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// goldenDefaultPrompt is the default (non-edit) prompt for goldenSnap and
// goldenMessage, captured before edit mode existed. Telegram, the assistant
// and ProposeEdit share it: it must not change.
const goldenDefaultPrompt = `
You turn a traveller's chat message into changes to the trip they are editing.
Reply with JSON only: {"other_city": "", "actions": [...]}. An empty list means the message asks for no change.
Set "other_city" to the city when the message is about planning somewhere that is not one of the trip's cities ("4 days in Rome" on a Lisbon trip); then give no actions. Flight origins and destinations do not count.

The trip: cities Lisbon; dates 2026-11-12 to 2026-11-14; 3 days planned. Today is 2026-10-01; a date without a year is its next occurrence.

Action kinds. Use only these, and only for what the message asks:
- {"kind":"set_dates","start_date":"YYYY-MM-DD","end_date":"YYYY-MM-DD"}  ("5 days from 12 Nov" ends 16 Nov)
- {"kind":"search_hotels","city":"<a city of the trip>","min_stars":N,"max_stars":M}  ("4-star" is 4..4; "4 stars or more" is 4..5; no stars mentioned is 0..0)
- {"kind":"regenerate_days","days":N}  (re-plan the itinerary as N days)
- {"kind":"search_flights","origin":{"name":"...","iata":"XXX"},"destination":{"name":"...","iata":"XXX"},"depart":"YYYY-MM-DD","return":"YYYY-MM-DD","passengers":N,"cabin":"economy|premium_economy|business|first"}  (omit return for one way; omit iata when unsure)
- {"kind":"add_stop","day":N,"place":"<the place or kind of place to add, in the traveller's words>"}  ("add a rooftop bar on day 3")
- {"kind":"remove_stop","day":N,"stop_name":"<a stop of that day, as listed>"}
- {"kind":"replace_stop","day":N,"stop_name":"<a stop of that day, as listed>","place":"<what to have instead>"}  ("swap Belém Tower for a fado bar")
- {"kind":"move_stop","day":N,"stop_name":"<a stop of that day, as listed>","to_day":M}
Day numbers and stop names come from the itinerary:
Day 1: Belém Tower; LX Factory
Day 2: Alfama

Example message: "4-star hotels in Lisbon from 12 to 17 November, and make it 6 days"
Example reply: {"other_city":"","actions":[{"kind":"set_dates","start_date":"2026-11-12","end_date":"2026-11-17"},{"kind":"search_hotels","city":"Lisbon","min_stars":4,"max_stars":4},{"kind":"regenerate_days","days":6}]}

Message: add a rooftop bar on day 3`

func TestDefaultPromptUnchanged(t *testing.T) {
	gen := &scripted{replies: []string{`{"actions":[]}`}}
	s := Snapshot{
		Cities: []string{"Lisbon"}, StartDate: "2026-11-12", EndDate: "2026-11-14", Days: 3,
		Today:     time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
		Itinerary: "Day 1: Belém Tower; LX Factory\nDay 2: Alfama",
	}
	_, err := Extract(context.Background(), gen, "add a rooftop bar on day 3", s)
	require.NoError(t, err)
	want := strings.TrimSuffix(strings.TrimPrefix(goldenDefaultPrompt, "\n"), "\n")
	require.Equal(t, want, gen.prompts[0])
}
