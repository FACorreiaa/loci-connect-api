// Package tripaction is the chat agent's write path into a trip: it turns a
// message into typed actions, offers them as proposals, and applies the one
// the traveller confirms through trip.Service. The agent proposes; nothing
// changes until the traveller says yes.
package tripaction

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/pkg/flights"
)

// Kind names what an action changes.
type Kind string

const (
	KindSetDates       Kind = "set_dates"
	KindSearchHotels   Kind = "search_hotels"
	KindRegenerateDays Kind = "regenerate_days"
	KindSearchFlights  Kind = "search_flights"
	// KindChooseStay offers the hotels a comparison report looked at, to pick
	// one as the stay. It is only ever made by the server from a report
	// (Service.ProposeStayChoice): the extractor cannot ask for it, and
	// normalize refuses it, so a model never gets to name a hotel to save.
	KindChooseStay Kind = "choose_stay"
	// KindReplacePlan offers days the chat already generated as the trip's
	// plan. Like choose_stay it is server-made only (Service.ProposePlanReplace)
	// and normalize refuses it; the days ride in PlanDays, never to a client.
	KindReplacePlan Kind = "replace_plan"

	// Stop edits. From the trip page they name stops and days by id; from
	// chat the extractor names them by day number and stop name, and
	// Service.resolveStopEdit turns those into ids before the card is
	// stored. checkStopEdit vets either against the trip.
	KindAddStop     Kind = "add_stop"
	KindRemoveStop  Kind = "remove_stop"
	KindReplaceStop Kind = "replace_stop"
	KindMoveStop    Kind = "move_stop"

	// KindFixDay is a "Fix my day" asked for in words. The extractor offers it
	// only in edit mode on a trip with a day today (Snapshot.FixToday), and
	// vetActions keeps it alone, with only its Reason and StopName.
	KindFixDay Kind = "fix_day"
)

// IsStopEdit reports whether k is one of the trip-page stop edits.
func (k Kind) IsStopEdit() bool {
	switch k {
	case KindAddStop, KindRemoveStop, KindReplaceStop, KindMoveStop:
		return true
	}
	return false
}

// Place is one end of a flight as the extractor names it.
type Place struct {
	Name string `json:"name"`
	IATA string `json:"iata,omitempty"`
}

// Action is one change the agent proposes. Only the fields its Kind uses
// are set. It is also the JSON shape the extractor is asked for.
type Action struct {
	Kind Kind `json:"kind"`

	StartDate string `json:"start_date,omitempty"` // set_dates
	EndDate   string `json:"end_date,omitempty"`

	City     string `json:"city,omitempty"` // search_hotels, choose_stay
	MinStars int    `json:"min_stars,omitempty"`
	MaxStars int    `json:"max_stars,omitempty"`

	Days int `json:"days,omitempty"` // regenerate_days

	ReportID string `json:"report_id,omitempty"` // choose_stay

	// PlanDays are the days a replace_plan card stores. Server data on a
	// struct a model's output decodes into: vetActions clears it everywhere.
	PlanDays []trip.TripDay `json:"plan_days,omitempty"` // replace_plan

	Origin      Place  `json:"origin,omitzero"` // search_flights
	Destination Place  `json:"destination,omitzero"`
	Depart      string `json:"depart,omitempty"`
	Return      string `json:"return,omitempty"`
	Passengers  int    `json:"passengers,omitempty"`
	Cabin       string `json:"cabin,omitempty"`

	DayID   string         `json:"day_id,omitempty"`    // add_stop
	StopID  string         `json:"stop_id,omitempty"`   // remove_stop, replace_stop, move_stop
	Stop    *trip.TripStop `json:"stop,omitempty"`      // add_stop, replace_stop
	ToDayID string         `json:"to_day_id,omitempty"` // move_stop
	ToIndex int            `json:"to_index,omitempty"`

	// What the extractor says about a stop edit, before it is resolved
	// against the trip: day numbers, a stop's name as listed, and the place
	// to add or swap in, as the traveller said it.
	Day        int    `json:"day,omitempty"`
	StopName   string `json:"stop_name,omitempty"`
	PlaceQuery string `json:"place,omitempty"`
	ToDay      int    `json:"to_day,omitempty"`
	// Named: the message named a specific place, not a kind of place. Set
	// only in edit mode, on add_stop and replace_stop.
	Named bool `json:"named,omitempty"`

	// Reason is a fix_day's: "running_late", "raining", "closed" or
	// "cut_one". A fix_day reuses DayID and StopID (and, from the
	// extractor, StopName for the stop said to be closed).
	Reason string `json:"reason,omitempty"`
}

// maxPlaceQuery bounds the place a chat message asks to add.
const maxPlaceQuery = 120

// normalizeStopEdit checks an extracted stop edit's shape against the trip's
// day count. Whether the stop and place exist is resolveStopEdit's to find.
func normalizeStopEdit(a Action, days int) (Action, error) {
	return normalizeStopEditIn(a, days, false)
}

// normalizeStopEditIn is normalizeStopEdit with edit mode as a choice. In
// edit mode an add_stop may omit its day (Day 0: the server chooses), a day
// that is given must still be in range, and Named is kept on add and replace.
func normalizeStopEditIn(a Action, days int, editMode bool) (Action, error) {
	a.StopName, a.PlaceQuery = strings.TrimSpace(a.StopName), strings.TrimSpace(a.PlaceQuery)
	a.DayID, a.StopID, a.ToDayID, a.Stop = "", "", "", nil // ids come from the trip, never the model
	a.PlanDays = nil
	if !editMode || a.Kind != KindAddStop || a.Day != 0 {
		if a.Day < 1 || a.Day > days {
			return a, bad("day %d of %d", a.Day, days)
		}
	}
	if !editMode || (a.Kind != KindAddStop && a.Kind != KindReplaceStop) {
		a.Named = false
	}
	needsStop := a.Kind != KindAddStop
	needsPlace := a.Kind == KindAddStop || a.Kind == KindReplaceStop
	if needsStop && a.StopName == "" {
		return a, bad("which stop")
	}
	if needsPlace && (a.PlaceQuery == "" || len([]rune(a.PlaceQuery)) > maxPlaceQuery) {
		return a, bad("which place")
	}
	if a.Kind == KindMoveStop && (a.ToDay < 1 || a.ToDay > days || a.ToDay == a.Day) {
		return a, bad("move to day %d", a.ToDay)
	}
	return a, nil
}

// maxStopName bounds a suggested stop's name, as SaveTrip does.
const maxStopName = 300

// checkStopEdit vets a suggested stop edit against the trip as it is: the
// stop and day it names must exist, and a new stop needs a name. It returns
// a line saying what the edit does, for the card and the push.
func checkStopEdit(a Action, t *trip.Trip) (string, error) {
	stopOf := func() (*trip.TripStop, *trip.TripDay, error) {
		id, err := uuid.Parse(a.StopID)
		if err != nil {
			return nil, nil, bad("stop id %q", a.StopID)
		}
		s, d := trip.FindStop(t, id)
		if s == nil {
			return nil, nil, bad("that stop is no longer on the trip")
		}
		return s, d, nil
	}
	dayOf := func(raw string) (*trip.TripDay, error) {
		id, err := uuid.Parse(raw)
		if err != nil {
			return nil, bad("day id %q", raw)
		}
		d := trip.FindDay(t, id)
		if d == nil {
			return nil, bad("that day is no longer on the trip")
		}
		return d, nil
	}
	named := func() error {
		if a.Stop == nil || strings.TrimSpace(a.Stop.Name) == "" {
			return bad("a stop needs a name")
		}
		if len([]rune(a.Stop.Name)) > maxStopName {
			return bad("a stop name is at most %d characters", maxStopName)
		}
		return nil
	}
	switch a.Kind {
	case KindAddStop:
		d, err := dayOf(a.DayID)
		if err != nil {
			return "", err
		}
		if err := named(); err != nil {
			return "", err
		}
		return fmt.Sprintf("Add %s to day %d.", a.Stop.Name, d.DayNumber), nil
	case KindRemoveStop:
		s, d, err := stopOf()
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Remove %s from day %d.", s.Name, d.DayNumber), nil
	case KindReplaceStop:
		s, d, err := stopOf()
		if err != nil {
			return "", err
		}
		if err := named(); err != nil {
			return "", err
		}
		return fmt.Sprintf("Swap %s for %s on day %d.", s.Name, a.Stop.Name, d.DayNumber), nil
	case KindMoveStop:
		s, from, err := stopOf()
		if err != nil {
			return "", err
		}
		to, err := dayOf(a.ToDayID)
		if err != nil {
			return "", err
		}
		if a.ToIndex < 0 {
			return "", bad("position %d", a.ToIndex)
		}
		if from.ID == to.ID {
			return fmt.Sprintf("Move %s to position %d on day %d.", s.Name, a.ToIndex+1, to.DayNumber), nil
		}
		return fmt.Sprintf("Move %s from day %d to day %d.", s.Name, from.DayNumber, to.DayNumber), nil
	}
	return "", bad("%q is not a stop edit", a.Kind)
}

// ErrInvalid: a proposed action does not make sense for the trip.
var ErrInvalid = errors.New("invalid trip action")

func bad(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// cabins are the cabin words the extractor may use.
var cabins = map[string]flights.Cabin{
	"economy":         flights.CabinEconomy,
	"premium_economy": flights.CabinPremiumEconomy,
	"business":        flights.CabinBusiness,
	"first":           flights.CabinFirst,
}

const maxPassengers = 9

// normalize checks an extracted action against the trip and fills what the
// trip makes obvious. An action that fails is dropped, never applied: the
// model's output is a suggestion, and the rules here are the same ones
// trip.Service enforces when the traveller confirms.
func normalize(a Action, cities []string) (Action, error) {
	a.Named = false // only edit-mode add and replace carry it (normalizeStopEditIn)
	a.PlanDays = nil
	switch a.Kind {
	case KindSetDates:
		start, err := time.Parse(time.DateOnly, a.StartDate)
		if err != nil {
			return a, bad("start date %q", a.StartDate)
		}
		end, err := time.Parse(time.DateOnly, a.EndDate)
		if err != nil {
			return a, bad("end date %q", a.EndDate)
		}
		if end.Before(start) {
			return a, bad("end date before start date")
		}
		if span := int(end.Sub(start).Hours()/24) + 1; span > trip.MaxTripSpanDays {
			return a, bad("%d days is longer than a trip", span)
		}
	case KindSearchHotels:
		city, ok := pickCity(a.City, cities)
		if !ok {
			return a, bad("%q is not a city on this trip", a.City)
		}
		a.City = city
		if a.MinStars < 0 || a.MinStars > 5 || a.MaxStars < 0 || a.MaxStars > 5 {
			return a, bad("stars run from 1 to 5")
		}
		if a.MaxStars == 0 {
			a.MaxStars = 5
		}
		if a.MinStars > a.MaxStars {
			return a, bad("min stars above max stars")
		}
	case KindRegenerateDays:
		if a.Days < 1 || a.Days > trip.MaxTripSpanDays {
			return a, bad("a plan has 1 to %d days, not %d", trip.MaxTripSpanDays, a.Days)
		}
	case KindSearchFlights:
		a.Origin.Name = strings.TrimSpace(a.Origin.Name)
		a.Destination.Name = strings.TrimSpace(a.Destination.Name)
		if a.Origin.Name == "" || a.Destination.Name == "" {
			return a, bad("a flight needs an origin and a destination")
		}
		// A wrong code is dropped rather than fatal: Google Flights takes the
		// name, and Skyscanner links are simply not built without codes.
		if !flights.ValidIATA(a.Origin.IATA) {
			a.Origin.IATA = ""
		}
		if !flights.ValidIATA(a.Destination.IATA) {
			a.Destination.IATA = ""
		}
		depart, err := time.Parse(time.DateOnly, a.Depart)
		if err != nil {
			return a, bad("departure date %q", a.Depart)
		}
		if a.Return != "" {
			ret, err := time.Parse(time.DateOnly, a.Return)
			if err != nil || ret.Before(depart) {
				return a, bad("return date %q", a.Return)
			}
		}
		if a.Passengers < 1 {
			a.Passengers = 1
		}
		if a.Passengers > maxPassengers {
			return a, bad("at most %d passengers", maxPassengers)
		}
		if _, ok := cabins[a.Cabin]; !ok {
			a.Cabin = ""
		}
	default:
		return a, bad("unknown kind %q", a.Kind)
	}
	return a, nil
}

// pickCity is the trip's spelling of name. An empty name on a one-city trip
// means that city.
func pickCity(name string, cities []string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" && len(cities) == 1 {
		return cities[0], true
	}
	for _, c := range cities {
		if strings.EqualFold(strings.TrimSpace(c), name) {
			return c, true
		}
	}
	return "", false
}
