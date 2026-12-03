package tripaction

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// Finder looks a place up among the places already stored for a city, with
// no model behind it (poi.Service.FindPOIsInCity). Edit mode finds places only
// through it, so a change written without a confirm is always a place that
// exists, and a turn costs no search.
type Finder interface {
	FindPOIsInCity(ctx context.Context, query, cityName string) ([]locitypes.POIDetailedInfo, error)
}

const (
	// lookupTimeout bounds finding one place, across every city it is
	// looked for in; a slow one only means that place is not added.
	lookupTimeout = 3 * time.Second
	// lookupParallel is how many lookups one turn runs at once.
	lookupParallel = 4
	// editSource is how an auto-applied edit is recorded in the trip's history.
	editSource = "ai_edit"
)

// stopEdit is an edit-mode stop edit resolved against the trip: the action
// with its ids and stop filled in (what a card stores), the op that writes
// it, and a line saying what it does. onDay is the day a new stop lands on
// (an add's day, a replaced stop's day). unsure: the stop it names was not
// matched surely enough to change without a confirm, so it is only ever a
// card.
type stopEdit struct {
	a       Action
	op      trip.StopOp
	summary string
	onDay   uuid.UUID
	unsure  bool
}

// editTarget is a stop edit on its way to being resolved.
type editTarget struct {
	a      Action
	day    *trip.TripDay  // the day named; nil for a day-less add
	stop   *trip.TripStop // the stop removed, replaced or moved
	cities []string       // where to look the place up (add, replace)
	place  *trip.TripStop // the place found
	city   string         // the city it was found in
	unsure bool           // stop matched loosely or ambiguously (see editStop)
}

// editPlan is what an edit turn will do, decided before anything is written.
type editPlan struct {
	edits   []stopEdit // written as one version
	cards   []Proposal // unsaved
	skipped []string   // places already on the trip
}

func (p *editPlan) empty() bool {
	return len(p.edits) == 0 && len(p.cards) == 0 && len(p.skipped) == 0
}

// summary says what the turn wrote and what it left alone.
func (p *editPlan) summary() string {
	lines := make([]string, 0, len(p.edits)+len(p.skipped))
	for _, e := range p.edits {
		lines = append(lines, e.summary)
	}
	for _, name := range p.skipped {
		lines = append(lines, name+" is already on the trip.")
	}
	return strings.Join(lines, " ")
}

// planEdit resolves a turn's actions without writing anything. Outside edit
// mode every action becomes a card, as before. In edit mode stop edits are
// looked up among stored places only; for the trip's owner, with AutoApply,
// they are written as one version, and every other kind (dates, re-plans,
// hotels, flights) stays a card, as does a stop edit whose stop was not
// surely matched. A co-planner's are all suggestions.
func (s *Service) planEdit(ctx context.Context, req EditRequest, t *trip.Trip, owner bool, actions []Action) editPlan {
	if !req.EditMode {
		return editPlan{cards: s.resolveActions(ctx, req.UserID, t, owner, req.SessionID, actions)}
	}
	var stops, others []Action
	for _, a := range actions {
		if a.Kind.IsStopEdit() {
			stops = append(stops, a)
		} else {
			others = append(others, a)
		}
	}
	var p editPlan
	edits, skipped := s.resolveEditStops(ctx, t, stops)
	p.skipped = skipped
	if req.AutoApply && owner {
		var confirm []stopEdit
		for _, e := range edits {
			if e.unsure {
				confirm = append(confirm, e)
			} else {
				p.edits = append(p.edits, e)
			}
		}
		p.cards = s.stopCards(ctx, req.UserID, t, owner, req.SessionID, confirm)
	} else {
		p.cards = s.stopCards(ctx, req.UserID, t, owner, req.SessionID, edits)
	}
	if len(others) > 0 {
		p.cards = append(p.cards, s.resolveActions(ctx, req.UserID, t, owner, req.SessionID, others)...)
	}
	return p
}

// writeEdits writes the plan's stop edits on t as one version and records
// the result in res. Nothing is written when an error comes back.
func (s *Service) writeEdits(ctx context.Context, req EditRequest, t *trip.Trip, p *editPlan, res *EditResult) error {
	if len(p.edits) == 0 {
		return nil
	}
	before := stopIDsOf(t)
	ops := make([]trip.StopOp, len(p.edits))
	lines := make([]string, len(p.edits))
	for i, e := range p.edits {
		ops[i], lines[i] = e.op, e.summary
	}
	meta := trip.EditMeta{Source: editSource, Summary: strings.Join(lines, " "), ActorID: req.UserID}
	saved, err := s.d.Plans.EditStops(ctx, req.UserID, t.ID, t.Version, meta, ops)
	if err != nil {
		return err
	}
	res.Trip, res.AppliedVersion = saved, saved.Version
	res.AddedStopIDs, res.ChangedStopIDs = editedIDs(before, saved, p.edits)
	return nil
}

// stopCards are the cards resolved stop edits become when they are not
// written straight away.
func (s *Service) stopCards(ctx context.Context, userID uuid.UUID, t *trip.Trip, owner bool, sessionID uuid.UUID, edits []stopEdit) []Proposal {
	if len(edits) == 0 {
		return nil
	}
	sessionID = s.ownedSession(ctx, userID, sessionID)
	expires := s.d.Now().Add(cardTTL(owner))
	out := make([]Proposal, len(edits))
	for i, e := range edits {
		out[i] = Proposal{
			UserID: userID, TripID: t.ID, SessionID: sessionID, Action: e.a, Summary: e.summary,
			ExpiresAt: expires, Source: SourceChat,
		}
	}
	return out
}

// resolveEditStops resolves edit-mode stop edits against t. Places are
// looked up in parallel among stored places, a day-less add goes on the
// lightest day, and a place already on the trip is not added but named in
// skipped. An edit that names nothing on the trip, a place that can't be
// found, or a stop another edit of the batch already took is left out.
func (s *Service) resolveEditStops(ctx context.Context, t *trip.Trip, actions []Action) ([]stopEdit, []string) {
	targets := editTargets(t, actions)
	s.findPlaces(ctx, targets)
	return placeEdits(t, targets)
}

// editTargets finds the day and stop each edit names, and the cities its
// place is looked up in: the named day's city, else the add's own city,
// else every trip city in order.
func editTargets(t *trip.Trip, actions []Action) []editTarget {
	out := make([]editTarget, 0, len(actions))
	for _, a := range actions {
		e := editTarget{a: a}
		if a.Day != 0 {
			if e.day = dayNumbered(t, a.Day); e.day == nil {
				continue
			}
		}
		switch {
		case a.Kind == KindAddStop && e.day != nil:
			e.cities = []string{cityOf(t, e.day)}
		case a.Kind == KindAddStop && a.City != "":
			e.cities = []string{a.City}
		case a.Kind == KindAddStop:
			e.cities = tripCities(t)
		case e.day == nil:
			continue // only an add may leave its day out
		default:
			if e.stop, e.unsure = editStop(t, e.day, a.StopName); e.stop == nil {
				continue
			}
			if a.Kind == KindReplaceStop {
				_, on := trip.FindStop(t, e.stop.ID)
				e.cities = []string{cityOf(t, on)}
			}
		}
		out = append(out, e)
	}
	return out
}

// editStop is the stop an edit-mode remove, replace or move names, and
// whether that is unsure, so not to be changed without a confirm. A stop matches when its
// folded name is the asked name, or failing any such, holds it as whole
// words. Exactly one match on the named day, else on the whole trip, is
// sure. Several matches, or only stopNamed's looser match (the asked name
// holding the stop's, say "Café A Brasileira" for a stop "Café"), give a stop
// that is only offered as a card. No match at all gives nil.
func editStop(t *trip.Trip, day *trip.TripDay, name string) (*trip.TripStop, bool) {
	want := FoldName(name)
	if want == "" {
		return nil, false
	}
	onDay := namedStops(stopsOf(day), want)
	if len(onDay) == 1 {
		return onDay[0], false
	}
	var all []*trip.TripStop
	for i := range t.Days {
		all = append(all, stopsOf(&t.Days[i])...)
	}
	switch m := namedStops(all, want); {
	case len(m) == 1:
		return m[0], false
	case len(onDay) > 0:
		return onDay[0], true
	case len(m) > 0:
		return m[0], true
	}
	if st := stopNamed(t, day, name); st != nil {
		return st, true
	}
	return nil, false
}

func stopsOf(d *trip.TripDay) []*trip.TripStop {
	out := make([]*trip.TripStop, len(d.Stops))
	for i := range d.Stops {
		out[i] = &d.Stops[i]
	}
	return out
}

// namedStops are the stops whose folded name is want, or, when none is, the
// ones holding it as whole words.
func namedStops(stops []*trip.TripStop, want string) []*trip.TripStop {
	var exact, holding []*trip.TripStop
	for _, st := range stops {
		got := FoldName(st.Name)
		switch {
		case got == want:
			exact = append(exact, st)
		case holdsWords(got, want):
			holding = append(holding, st)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return holding
}

// findPlaces looks up every target's place, lookupParallel at a time. A
// lookup that fails or times out leaves its place unfound; it never fails
// the turn.
func (s *Service) findPlaces(ctx context.Context, targets []editTarget) {
	if s.d.Finder == nil {
		return
	}
	var g errgroup.Group
	g.SetLimit(lookupParallel)
	for i := range targets {
		e := &targets[i]
		if len(e.cities) == 0 || e.a.PlaceQuery == "" {
			continue
		}
		g.Go(func() error {
			e.place, e.city = s.findPlace(ctx, e.a, e.cities)
			return nil
		})
	}
	_ = g.Wait()
}

// findPlace looks a's place up in each city in turn, within one
// lookupTimeout; the first city whose results hold the place wins.
func (s *Service) findPlace(ctx context.Context, a Action, cities []string) (*trip.TripStop, string) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	for _, city := range cities {
		if ctx.Err() != nil {
			break
		}
		if stop := s.findIn(ctx, a, city); stop != nil {
			return stop, city
		}
	}
	return nil, ""
}

// findIn is the stored place in city that a asks for. A named place must be
// found by its name (pickNamed); a kind of place takes the best result
// (pickSpot). Names are compared folded.
func (s *Service) findIn(ctx context.Context, a Action, city string) *trip.TripStop {
	if city == "" {
		return nil
	}
	found, err := s.d.Finder.FindPOIsInCity(ctx, a.PlaceQuery, city)
	if err != nil {
		s.d.Logger.WarnContext(ctx, "trip edit: place lookup failed",
			slog.String("query", a.PlaceQuery), slog.String("city", city), slog.Any("error", err))
		return nil
	}
	names := make([]string, len(found))
	for i := range found {
		names[i] = found[i].Name
	}
	var i int
	if a.Named {
		i = pickNamed(a.PlaceQuery, names)
	} else {
		for j := range names {
			names[j] = FoldName(names[j])
		}
		i = pickSpot(FoldName(a.PlaceQuery), names)
	}
	if i < 0 {
		return nil
	}
	return placeStop(found[i])
}

// placeEdits turns looked-up targets into edits, in order. A place already
// on the trip is not added or swapped in, but named in skipped; the stops
// this batch surely removes or replaces do not count as on the trip, so
// "remove X, add X to day 3" moves X. A place the batch already writes is
// dropped, a day-less add is placed, and a stop is edited at most once.
func placeEdits(t *trip.Trip, targets []editTarget) ([]stopEdit, []string) {
	leaving, seen := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	for _, e := range targets {
		if e.stop == nil || seen[e.stop.ID] {
			continue
		}
		seen[e.stop.ID] = true
		if !e.unsure && (e.a.Kind == KindRemoveStop || (e.a.Kind == KindReplaceStop && e.place != nil)) {
			leaving[e.stop.ID] = true
		}
	}
	onTrip, adding := newPlaceSet(), newPlaceSet()
	for _, d := range t.Days {
		for i := range d.Stops {
			if !leaving[d.Stops[i].ID] {
				onTrip.add(&d.Stops[i])
			}
		}
	}
	pending := map[uuid.UUID]int{}
	touched := map[uuid.UUID]bool{}
	var (
		edits   []stopEdit
		skipped []string
	)
	// fresh reports whether place may be written: not already written by the
	// batch, and not on the trip (then it is named in skipped, once).
	fresh := func(place *trip.TripStop) bool {
		if place == nil || adding.holds(place) {
			return false
		}
		if onTrip.holds(place) {
			skipped = append(skipped, place.Name)
			adding.add(place)
			return false
		}
		return true
	}
	for _, e := range targets {
		a := e.a
		var (
			op    trip.StopOp
			onDay uuid.UUID
		)
		switch a.Kind {
		case KindAddStop:
			if !fresh(e.place) {
				continue
			}
			day := e.day
			if day == nil {
				city := ""
				if len(t.Cities) > 1 {
					city = e.city
				}
				if day = placeDay(t, city, pending); day == nil {
					continue
				}
			}
			a.DayID, a.Stop = day.ID.String(), e.place
			op, onDay = trip.StopOp{Kind: trip.StopAdd, DayID: day.ID, Stop: *e.place}, day.ID
		default:
			if touched[e.stop.ID] {
				continue
			}
			a.StopID = e.stop.ID.String()
			op = trip.StopOp{StopID: e.stop.ID}
			switch a.Kind {
			case KindRemoveStop:
				op.Kind = trip.StopRemove
			case KindReplaceStop:
				if !fresh(e.place) {
					continue
				}
				_, on := trip.FindStop(t, e.stop.ID)
				a.Stop = e.place
				op.Kind, op.Stop, onDay = trip.StopReplace, *e.place, on.ID
			case KindMoveStop:
				to := dayNumbered(t, a.ToDay)
				if to == nil {
					continue
				}
				a.ToDayID, a.ToIndex = to.ID.String(), len(to.Stops)
				op.Kind, op.ToDayID, op.ToIndex = trip.StopMoveOp, to.ID, a.ToIndex
			}
		}
		summary, err := checkStopEdit(a, t)
		if err != nil {
			continue
		}
		if op.Kind == trip.StopAdd {
			pending[op.DayID]++
		} else {
			touched[op.StopID] = true
		}
		if op.Kind == trip.StopAdd || op.Kind == trip.StopReplace {
			adding.add(e.place)
		}
		edits = append(edits, stopEdit{a: a, op: op, summary: summary, onDay: onDay, unsure: e.unsure})
	}
	return edits, skipped
}

// placeDay is the day a day-less add goes on: the one with the fewest
// stops, counting the adds this batch already put there (pending, by day
// id), the lower day number on a tie. A non-empty city keeps to that city's
// days, as on a multi-city trip. A travel day is chosen only when no other
// day qualifies. Nil when no day does.
func placeDay(t *trip.Trip, city string, pending map[uuid.UUID]int) *trip.TripDay {
	for _, travel := range []bool{false, true} {
		var (
			best     *trip.TripDay
			bestLoad int
		)
		for i := range t.Days {
			d := &t.Days[i]
			if d.TravelDay != travel || (city != "" && !strings.EqualFold(cityOf(t, d), city)) {
				continue
			}
			load := len(d.Stops) + pending[d.ID]
			if best == nil || load < bestLoad || (load == bestLoad && d.DayNumber < best.DayNumber) {
				best, bestLoad = d, load
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}

// placeSet tells whether a place is among some stops: the same POI, or the
// same folded name.
type placeSet struct{ pois, names map[string]bool }

func newPlaceSet() placeSet {
	return placeSet{pois: map[string]bool{}, names: map[string]bool{}}
}

func (p placeSet) add(st *trip.TripStop) {
	if st.POIID != "" {
		p.pois[st.POIID] = true
	}
	if n := FoldName(st.Name); n != "" {
		p.names[n] = true
	}
}

func (p placeSet) holds(st *trip.TripStop) bool {
	return (st.POIID != "" && p.pois[st.POIID]) || p.names[FoldName(st.Name)]
}

func stopIDsOf(t *trip.Trip) map[uuid.UUID]bool {
	ids := map[uuid.UUID]bool{}
	for _, d := range t.Days {
		for _, st := range d.Stops {
			ids[st.ID] = true
		}
	}
	return ids
}

// editedIDs are the stops a write added and the ones it changed (moved, or
// swapped in). The repository picks the ids of new stops when it saves, so
// they are read off the saved trip: a stop that was not there before is
// matched to the add or replace that wrote it by its day, place and name.
func editedIDs(before map[uuid.UUID]bool, after *trip.Trip, edits []stopEdit) (added, changed []uuid.UUID) {
	used := make([]bool, len(edits))
	for _, d := range after.Days {
		for _, st := range d.Stops {
			if before[st.ID] {
				continue
			}
			for i, e := range edits {
				k := e.op.Kind
				if used[i] || (k != trip.StopAdd && k != trip.StopReplace) || e.onDay != d.ID ||
					e.op.Stop.POIID != st.POIID || e.op.Stop.Name != st.Name {
					continue
				}
				used[i] = true
				if k == trip.StopAdd {
					added = append(added, st.ID)
				} else {
					changed = append(changed, st.ID)
				}
				break
			}
		}
	}
	saved := stopIDsOf(after)
	for _, e := range edits {
		if e.op.Kind == trip.StopMoveOp && saved[e.op.StopID] {
			changed = append(changed, e.op.StopID)
		}
	}
	return added, changed
}
