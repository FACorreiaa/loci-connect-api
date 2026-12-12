package tripaction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Generator is the one LLM call extraction makes. The chat service supplies
// it, on its own model chain and LLM slots.
type Generator interface {
	GenerateText(ctx context.Context, prompt string) (string, error)
}

// Snapshot is what extraction is told about the trip the message is about.
type Snapshot struct {
	Cities    []string
	StartDate string
	EndDate   string
	Days      int
	Today     time.Time
	// Itinerary lists each day's stops by name ("Day 1: Belém Tower; LX
	// Factory"); empty leaves stop edits out of the prompt.
	Itinerary string
	// EditMode is the trip-edit path's opt-in: stop kinds are always offered,
	// add_stop may omit its day, stop edits carry "named", and up to
	// maxEditActions come back. Off, nothing differs from the default.
	EditMode bool
	// FixToday offers the fix_day kind (edit mode only): the trip has a day
	// dated today and "Fix my day" is on.
	FixToday bool
}

// fixDayKind is the edit prompt's fix_day line, shown only with FixToday.
const fixDayKind = `- {"kind":"fix_day","reason":"running_late|raining|closed|cut_one","stop_name":"<the stop they say is closed, as listed; omit otherwise>"}  (the traveller says today is going wrong: "ugh, it's bucketing down")
`

// maxFixStopName bounds the stop name a fix_day carries.
const maxFixStopName = 120

// stopKinds is the prompt's part on stop edits, shown only when the trip
// has stops to name.
const stopKinds = `- {"kind":"add_stop","day":N,"place":"<the place or kind of place to add, in the traveller's words>"}  ("add a rooftop bar on day 3")
- {"kind":"remove_stop","day":N,"stop_name":"<a stop of that day, as listed>"}
- {"kind":"replace_stop","day":N,"stop_name":"<a stop of that day, as listed>","place":"<what to have instead>"}  ("swap Belém Tower for a fado bar")
- {"kind":"move_stop","day":N,"stop_name":"<a stop of that day, as listed>","to_day":M}
Day numbers and stop names come from the itinerary:
%s
`

// maxItineraryStops bounds the itinerary the prompt lists; a long trip's
// tail is left out rather than the prompt growing without end.
const maxItineraryStops = 60

// maxActions caps one message's cards; a reply listing more is a model
// rambling, not a traveller asking.
const maxActions = 4

// maxEditActions is maxActions in edit mode, where one message may add
// several named places.
const maxEditActions = 8

const extractPrompt = `You turn a traveller's chat message into changes to the trip they are editing.
Reply with JSON only: {"other_city": "", "actions": [...]}. An empty list means the message asks for no change.
Set "other_city" to the city when the message is about planning somewhere that is not one of the trip's cities ("4 days in Rome" on a Lisbon trip); then give no actions. Flight origins and destinations do not count.

The trip: cities %s; dates %s; %d days planned. Today is %s; a date without a year is its next occurrence.

Action kinds. Use only these, and only for what the message asks:
- {"kind":"set_dates","start_date":"YYYY-MM-DD","end_date":"YYYY-MM-DD"}  ("5 days from 12 Nov" ends 16 Nov)
- {"kind":"search_hotels","city":"<a city of the trip>","min_stars":N,"max_stars":M}  ("4-star" is 4..4; "4 stars or more" is 4..5; no stars mentioned is 0..0)
- {"kind":"regenerate_days","days":N}  (re-plan the itinerary as N days)
- {"kind":"search_flights","origin":{"name":"...","iata":"XXX"},"destination":{"name":"...","iata":"XXX"},"depart":"YYYY-MM-DD","return":"YYYY-MM-DD","passengers":N,"cabin":"economy|premium_economy|business|first"}  (omit return for one way; omit iata when unsure)
%s
Example message: "4-star hotels in Lisbon from 12 to 17 November, and make it 6 days"
Example reply: {"other_city":"","actions":[{"kind":"set_dates","start_date":"2026-11-12","end_date":"2026-11-17"},{"kind":"search_hotels","city":"Lisbon","min_stars":4,"max_stars":4},{"kind":"regenerate_days","days":6}]}

Message: %s`

// editExtractPrompt is the prompt in edit mode. It stands apart from
// extractPrompt so the default prompt, shared with Telegram and the
// assistant, cannot drift. The stop kinds are always here, even when the
// trip has no stops to list.
const editExtractPrompt = `You turn a traveller's chat message into changes to the trip they are editing.
Reply with JSON only: {"other_city": "", "actions": [...]}. An empty list means the message asks for no change.
Set "other_city" to the city when the message is about planning somewhere that is not one of the trip's cities ("4 days in Rome" on a Lisbon trip); then give no actions. Flight origins and destinations do not count.

The trip: cities %s; dates %s; %d days planned. Today is %s; a date without a year is its next occurrence.

Action kinds. Use only these, and only for what the message asks:
- {"kind":"set_dates","start_date":"YYYY-MM-DD","end_date":"YYYY-MM-DD"}  ("5 days from 12 Nov" ends 16 Nov)
- {"kind":"search_hotels","city":"<a city of the trip>","min_stars":N,"max_stars":M}  ("4-star" is 4..4; "4 stars or more" is 4..5; no stars mentioned is 0..0)
- {"kind":"regenerate_days","days":N}  (re-plan the itinerary as N days)
- {"kind":"search_flights","origin":{"name":"...","iata":"XXX"},"destination":{"name":"...","iata":"XXX"},"depart":"YYYY-MM-DD","return":"YYYY-MM-DD","passengers":N,"cabin":"economy|premium_economy|business|first"}  (omit return for one way; omit iata when unsure)
- {"kind":"add_stop","day":N,"place":"<the place or kind of place to add, in the traveller's words>","named":true|false,"city":"<a city of the trip>"}  ("add a rooftop bar on day 3"; omit "day" when the traveller names none; "named" is true for a specific place such as "Belém Tower" and false for a kind of place such as "a rooftop bar"; give "city" only on a trip with several cities)
- {"kind":"remove_stop","day":N,"stop_name":"<a stop of that day, as listed>"}
- {"kind":"replace_stop","day":N,"stop_name":"<a stop of that day, as listed>","place":"<what to have instead>","named":true|false}  ("swap Belém Tower for a fado bar")
- {"kind":"move_stop","day":N,"stop_name":"<a stop of that day, as listed>","to_day":M}
%sDay numbers and stop names come from the itinerary:
%s

Example message: "add the Belém Tower and Pastéis de Belém"
Example reply: {"other_city":"","actions":[{"kind":"add_stop","place":"Belém Tower","named":true},{"kind":"add_stop","place":"Pastéis de Belém","named":true}]}

Message: %s`

// Extract asks the model which changes message wants, retrying once when the
// reply is not JSON, and keeps only actions that pass normalize. An error
// means the model could not be asked or never answered in JSON; the caller
// answers the message as usual.
func Extract(ctx context.Context, gen Generator, message string, snap Snapshot) ([]Action, error) {
	dates := "not set"
	if snap.StartDate != "" {
		dates = snap.StartDate + " to " + snap.EndDate
	}
	var prompt string
	if snap.EditMode {
		itinerary := snap.Itinerary
		if itinerary == "" {
			itinerary = "(no stops yet: every day is empty)"
		}
		fix := ""
		if snap.FixToday {
			fix = fixDayKind
		}
		prompt = fmt.Sprintf(editExtractPrompt, strings.Join(snap.Cities, ", "), dates, snap.Days,
			snap.Today.Format(time.DateOnly), fix, itinerary, message)
	} else {
		stops := ""
		if snap.Itinerary != "" {
			stops = fmt.Sprintf(stopKinds, snap.Itinerary)
		}
		prompt = fmt.Sprintf(extractPrompt, strings.Join(snap.Cities, ", "), dates, snap.Days,
			snap.Today.Format(time.DateOnly), stops, message)
	}

	var (
		raw   []Action
		other string
		err   error
	)
	for attempt := 0; attempt < 2; attempt++ {
		var text string
		if text, err = gen.GenerateText(ctx, prompt); err != nil {
			return nil, fmt.Errorf("extract trip actions: %w", err)
		}
		if raw, other, err = parseActions(text); err == nil {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	// A message about another city is a new trip, whatever the model also
	// listed: proposing nothing lets the chat answer it as one.
	if other = strings.TrimSpace(other); other != "" && !onTrip(other, snap.Cities) {
		return nil, nil
	}

	return vetActions(raw, snap), nil
}

// vetActions keeps the actions that pass normalize against the trip, up to
// maxActions (maxEditActions in edit mode). What comes out of here is safe to resolve and store, whoever
// wrote what went in.
//
// A fix_day is kept only in edit mode with FixToday and one of the four
// reasons; then it is the only action returned, rebuilt from its reason and
// stop name alone (a model never names an id).
func vetActions(raw []Action, snap Snapshot) []Action {
	if fix, ok := vetFix(raw, snap); ok {
		return []Action{fix}
	}
	limit := maxActions
	if snap.EditMode {
		limit = maxEditActions
	}
	out := make([]Action, 0, len(raw))
	for _, a := range raw {
		var (
			n    Action
			verr error
		)
		switch {
		case a.Kind == KindFixDay:
			continue
		case a.Kind.IsStopEdit() && snap.EditMode:
			n, verr = normalizeStopEditIn(a, snap.Days, true)
			if verr == nil {
				n.City, verr = vetEditCity(n, snap.Cities)
			}
		case a.Kind.IsStopEdit() && snap.Itinerary != "":
			n, verr = normalizeStopEdit(a, snap.Days)
		default:
			n, verr = normalize(a, snap.Cities)
		}
		if verr == nil {
			n.PlanDays = nil // only ProposePlanReplace sets it
			out = append(out, n)
		}
		if len(out) == limit {
			break
		}
	}
	return out
}

// parseActions reads the first JSON object in text, fenced or not: the
// actions, and the other city the message is about, if any.
func parseActions(text string) ([]Action, string, error) {
	start, end := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if start < 0 || end < start {
		return nil, "", errors.New("no JSON object in the reply")
	}
	var doc struct {
		OtherCity string   `json:"other_city"`
		Actions   []Action `json:"actions"`
	}
	if err := json.Unmarshal([]byte(text[start:end+1]), &doc); err != nil {
		return nil, "", fmt.Errorf("parse trip actions: %w", err)
	}
	return doc.Actions, doc.OtherCity, nil
}

// onTrip reports whether city is one of the trip's, ignoring case.
func onTrip(city string, cities []string) bool {
	for _, c := range cities {
		if strings.EqualFold(strings.TrimSpace(c), city) {
			return true
		}
	}
	return false
}

// vetEditCity is the city an edit-mode add_stop may carry: the trip's spelling
// of one of its cities, and only on a multi-city trip. Anywhere else the model's
// city is dropped. A city the trip does not have refuses the action.
func vetEditCity(a Action, cities []string) (string, error) {
	if a.Kind != KindAddStop || strings.TrimSpace(a.City) == "" || len(cities) < 2 {
		return "", nil
	}
	city, ok := pickCity(a.City, cities)
	if !ok {
		return "", bad("%q is not a city on this trip", a.City)
	}
	return city, nil
}

// vetFix is the first acceptable fix_day of raw, if any.
func vetFix(raw []Action, snap Snapshot) (Action, bool) {
	if !snap.EditMode || !snap.FixToday {
		return Action{}, false
	}
	for _, a := range raw {
		if a.Kind != KindFixDay {
			continue
		}
		if _, ok := fixReasons[a.Reason]; !ok {
			continue
		}
		name := strings.TrimSpace(a.StopName)
		if len(name) > maxFixStopName {
			name = ""
		}
		return Action{Kind: KindFixDay, Reason: a.Reason, StopName: name}, true
	}
	return Action{}, false
}
