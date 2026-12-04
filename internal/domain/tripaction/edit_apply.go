package tripaction

import (
	"context"
	"errors"
	"log/slog"
	"slices"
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

// lookupTimeout bounds finding one place, across every city it is looked
// for in; a slow one only means that place is unresolved. A var so a test
// can shorten it.
var lookupTimeout = 3 * time.Second

const (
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
// card. kept is the name of the locked stop it would change: set, the edit
// is a card and the turn says the stop was kept.
type stopEdit struct {
	a       Action
	op      trip.StopOp
	summary string
	onDay   uuid.UUID
	unsure  bool
	kept    string
}

// editTarget is a stop edit on its way to being resolved.
type editTarget struct {
	a       Action
	at      int            // its index among the turn's stop edits
	day     *trip.TripDay  // the day named; nil for a day-less add
	stop    *trip.TripStop // the stop removed, replaced or moved
	cities  []string       // where to look the place up (add, replace)
	place   *trip.TripStop // the place found
	city    string         // the city it was found in
	unsure  bool           // stop matched loosely or ambiguously (see editStop), or locked
	locked  bool           // the stop is locked, so the edit is only ever a card
	loose   bool           // the place is a guess, not what was asked for (see findIn)
	missing *Unresolved    // what it names that is not there; set, it is left out
}

// foundPlace is a lookup's outcome: the place, the city it was found in, and
// whether it is only a guess (see findIn). It is kept for a retry, so a guess
// stays a guess on the reloaded trip.
type foundPlace struct {
	place *trip.TripStop
	city  string
	loose bool
}

// editPlan is what an edit turn will do, decided before anything is written.
type editPlan struct {
	edits      []stopEdit // written as one version
	stopCards  []Proposal // unsaved: stop edits not written straight away
	otherCards []Proposal // unsaved: every other kind
	skipped    []string   // places already on the trip
	dropped    []string   // lines naming edits another edit of the turn overruled
	kept       []string   // lines naming locked stops an edit would have changed
	unresolved []Unresolved
	// stops are the turn's edit-mode stop edits, and found their places by
	// index in stops: looked up once a turn, so a retry places the edits on
	// a reloaded trip without looking anything up again.
	stops []Action
	found []foundPlace
}

func (p *editPlan) empty() bool {
	return len(p.edits) == 0 && len(p.stopCards) == 0 && len(p.otherCards) == 0 &&
		len(p.skipped) == 0 && len(p.unresolved) == 0
}

// cards are the plan's cards, stop edits first.
func (p *editPlan) cards() []Proposal {
	return append(slices.Clip(p.stopCards), p.otherCards...)
}

// summary says what the turn wrote and what it left alone.
func (p *editPlan) summary() string {
	lines := make([]string, 0, len(p.edits)+len(p.dropped)+len(p.kept)+len(p.skipped))
	for _, e := range p.edits {
		lines = append(lines, e.summary)
	}
	lines = append(lines, p.dropped...)
	lines = append(lines, p.kept...)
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
// surely matched. A co-planner's are all suggestions. What a stop edit names
// that is not there is listed as unresolved.
func (s *Service) planEdit(ctx context.Context, req EditRequest, t *trip.Trip, owner bool, actions []Action) editPlan {
	if !req.EditMode {
		return editPlan{otherCards: s.resolveActions(ctx, req.UserID, t, owner, req.SessionID, actions)}
	}
	var p editPlan
	var others []Action
	for _, a := range actions {
		if a.Kind.IsStopEdit() {
			p.stops = append(p.stops, a)
		} else {
			others = append(others, a)
		}
	}
	s.placeStops(ctx, req, t, owner, &p)
	if len(others) > 0 {
		p.otherCards = s.resolveActions(ctx, req.UserID, t, owner, req.SessionID, others)
	}
	return p
}

// placeStops decides p's stop edits against t: what is written, what
// becomes a card, what is skipped and what is unresolved. Their places are
// looked up the first time only; a second call, on a reloaded trip, reuses
// what was found, except a place found in a city the edit no longer looks
// in (another writer moved its day to another city): that is unresolved.
//
// When the turn may write (the owner, with AutoApply), two more things are
// only ever cards: an edit of a locked stop, and a place that is only a
// guess at what was asked for.
func (s *Service) placeStops(ctx context.Context, req EditRequest, t *trip.Trip, owner bool, p *editPlan) {
	writes := req.AutoApply && owner
	targets := editTargets(t, p.stops, writes)
	if p.found == nil {
		p.found = make([]foundPlace, len(p.stops))
		s.findPlaces(ctx, targets, p.found, req.StrictNames)
	}
	for i := range targets {
		f := p.found[targets[i].at]
		if f.place != nil && !slices.ContainsFunc(targets[i].cities, func(c string) bool { return strings.EqualFold(c, f.city) }) {
			f = foundPlace{}
		}
		targets[i].place, targets[i].city, targets[i].loose = f.place, f.city, f.loose && writes
	}
	r := placeEdits(t, targets)
	p.edits, p.skipped, p.dropped, p.kept, p.unresolved = nil, r.skipped, nil, nil, r.unresolved
	confirm := r.edits
	if writes {
		// Only a turn that writes says what it overruled; a card turn
		// simply offers no card for the losing edit.
		p.dropped = r.dropped
		confirm = nil
		for _, e := range r.edits {
			if e.kept != "" {
				p.kept = append(p.kept, "Kept "+e.kept+": it's locked.")
			}
			if e.unsure {
				confirm = append(confirm, e)
			} else {
				p.edits = append(p.edits, e)
			}
		}
	}
	p.stopCards = s.stopCards(ctx, req.UserID, t, owner, req.SessionID, confirm)
}

// writeEdits writes the plan's stop edits on t as one version and records
// the result in res. When another write got there first (a version
// conflict), it loads the trip again, places the edits on it again with the
// places already found, and writes once more; the trip it returns is then
// the reloaded one, and res's versions are counted from it. A second
// conflict is returned. Nothing is written when an error comes back.
func (s *Service) writeEdits(ctx context.Context, req EditRequest, t *trip.Trip, p *editPlan, res *EditResult) (*trip.Trip, error) {
	err := s.editStops(ctx, req, t, p, res)
	if !errors.Is(err, trip.ErrVersionConflict) {
		return t, err
	}
	reloaded, owner, lerr := s.proposer(ctx, req.UserID, req.TripID)
	if lerr != nil {
		return t, lerr
	}
	if reloaded == nil || !owner {
		return t, err
	}
	s.placeStops(ctx, req, reloaded, owner, p)
	res.PriorVersion, res.AppliedVersion = reloaded.Version, reloaded.Version
	return reloaded, s.editStops(ctx, req, reloaded, p, res)
}

// editStops is one EditStops call for the plan's edits on t, at t's version.
func (s *Service) editStops(ctx context.Context, req EditRequest, t *trip.Trip, p *editPlan, res *EditResult) error {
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

// editTargets finds the day and stop each edit names, and the cities its
// place is looked up in: the named day's city, else the add's own city,
// else every trip city in order. A stop or day the trip does not have, or
// an add on a trip with no days, is missing. With guardLocks, a locked stop
// is unsure however surely it matched, so its edit is only ever a card.
func editTargets(t *trip.Trip, actions []Action, guardLocks bool) []editTarget {
	out := make([]editTarget, 0, len(actions))
	for i, a := range actions {
		e := editTarget{a: a, at: i}
		if a.Day != 0 {
			if e.day = dayNumbered(t, a.Day); e.day == nil {
				// Vetting checks the day; only a reloaded trip can lose it.
				q := a.StopName
				if a.Kind == KindAddStop {
					q = a.PlaceQuery
				}
				e.missing = &Unresolved{Query: q, City: oneCity(tripCities(t)), Day: a.Day}
				out = append(out, e)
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
				e.missing = &Unresolved{Query: a.StopName, City: cityOf(t, e.day), Day: a.Day}
				break
			}
			if guardLocks && e.stop.Locked {
				e.unsure, e.locked = true, true
			}
			if a.Kind == KindReplaceStop {
				_, on := trip.FindStop(t, e.stop.ID)
				e.cities = []string{cityOf(t, on)}
			}
		}
		if a.Kind == KindAddStop && len(t.Days) == 0 {
			e.missing = e.placeMissing(oneCity(e.cities))
		}
		out = append(out, e)
	}
	return out
}

// placeMissing is e's place, unresolved in city.
func (e *editTarget) placeMissing(city string) *Unresolved {
	return &Unresolved{Query: e.a.PlaceQuery, City: city, Day: e.a.Day}
}

// oneCity is the city when there is exactly one, else empty.
func oneCity(cities []string) string {
	if len(cities) == 1 {
		return cities[0]
	}
	return ""
}

// editStop is the stop an edit-mode remove, replace or move names, and
// whether that is unsure, so not to be changed without a confirm. A stop
// matches when its folded name is the asked name (exact), or holds it as
// whole words (holding).
//
// The named day decides when it has any match:
//   - one exact match is sure;
//   - one holding match is sure, unless another day has an exact match,
//     which the card then names (as stopNamed would);
//   - several matches are a card about the day's first, and the rest of
//     the trip is never consulted.
//
// Only a named day with no match looks trip-wide: one match there (exact
// first, else holding) is sure, several are a card. Failing all that,
// stopNamed's looser match (the asked name holding the stop's, say "Café A
// Brasileira" for a stop "Café") is a card. No match at all gives nil.
func editStop(t *trip.Trip, day *trip.TripDay, name string) (*trip.TripStop, bool) {
	want := FoldName(name)
	if want == "" {
		return nil, false
	}
	var all []*trip.TripStop
	for i := range t.Days {
		all = append(all, stopsOf(&t.Days[i])...)
	}
	dayExact, dayHolding := matchStops(stopsOf(day), want)
	tripExact, tripHolding := matchStops(all, want)
	switch {
	case len(dayExact) == 1:
		return dayExact[0], false
	case len(dayExact) > 1:
		return dayExact[0], true
	case len(dayHolding) == 1 && len(tripExact) > 0:
		return tripExact[0], true
	case len(dayHolding) == 1:
		return dayHolding[0], false
	case len(dayHolding) > 1:
		return dayHolding[0], true
	}
	m := tripExact
	if len(m) == 0 {
		m = tripHolding
	}
	switch {
	case len(m) == 1:
		return m[0], false
	case len(m) > 1:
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

// matchStops splits stops into those whose folded name is want and those
// that only hold it as whole words.
func matchStops(stops []*trip.TripStop, want string) (exact, holding []*trip.TripStop) {
	for _, st := range stops {
		got := FoldName(st.Name)
		switch {
		case got == want:
			exact = append(exact, st)
		case holdsWords(got, want):
			holding = append(holding, st)
		}
	}
	return exact, holding
}

// findPlaces looks up every target's place, lookupParallel at a time, into
// found by the target's index. A lookup that fails or times out leaves its
// place unfound; it never fails the turn.
func (s *Service) findPlaces(ctx context.Context, targets []editTarget, found []foundPlace, strict bool) {
	if s.d.Finder == nil {
		return
	}
	var g errgroup.Group
	g.SetLimit(lookupParallel)
	for _, e := range targets {
		if e.missing != nil || len(e.cities) == 0 || e.a.PlaceQuery == "" {
			continue
		}
		g.Go(func() error {
			found[e.at] = s.findPlace(ctx, e.a, e.cities, strict)
			return nil
		})
	}
	_ = g.Wait()
}

// findPlace looks a's place up in each city in turn, within one
// lookupTimeout; the first city whose results hold the place wins. strict
// is EditRequest.StrictNames.
func (s *Service) findPlace(ctx context.Context, a Action, cities []string, strict bool) foundPlace {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	for _, city := range cities {
		if ctx.Err() != nil {
			break
		}
		if stop, loose := s.findIn(ctx, a, city, strict); stop != nil {
			return foundPlace{place: stop, city: city, loose: loose}
		}
	}
	return foundPlace{}
}

// findIn is the stored place in city that a asks for, and whether it is only
// a guess. A named place must be found by its name (pickNamed); with strict,
// any place only by exactly its name (pickExact). A kind of place ("named"
// false, or left out by the model) takes the best result (pickSpot), which
// may be nothing like the ask: the semantic lane always has a nearest place.
// So that pick is sure only when its name holds every word asked for ("a
// rooftop bar" in "Park Rooftop Bar"), else the first result that does is;
// failing both, the pick is loose ("Colosseum" finding a Lisbon museum), and
// a loose place is never written without a confirm. Names are compared
// folded.
func (s *Service) findIn(ctx context.Context, a Action, city string, strict bool) (*trip.TripStop, bool) {
	if city == "" {
		return nil, false
	}
	found, err := s.d.Finder.FindPOIsInCity(ctx, a.PlaceQuery, city)
	if err != nil {
		s.d.Logger.WarnContext(ctx, "trip edit: place lookup failed",
			slog.String("query", a.PlaceQuery), slog.String("city", city), slog.Any("error", err))
		return nil, false
	}
	names := make([]string, len(found))
	for i := range found {
		names[i] = found[i].Name
	}
	var (
		i     int
		loose bool
	)
	switch {
	case strict:
		// Named or not: a strict lookup never takes a best guess.
		i = pickExact(a.PlaceQuery, names)
	case a.Named:
		i = pickNamed(a.PlaceQuery, names)
	default:
		want := FoldName(a.PlaceQuery)
		for j := range names {
			names[j] = FoldName(names[j])
		}
		i = pickSpot(want, names)
		if i >= 0 && !holdsEveryWord(names[i], want) {
			if j := slices.IndexFunc(names, func(n string) bool { return holdsEveryWord(n, want) }); j >= 0 {
				i = j
			} else {
				loose = true
			}
		}
	}
	if i < 0 {
		return nil, false
	}
	return placeStop(found[i]), loose
}

// placed is what placeEdits decided.
type placed struct {
	edits      []stopEdit
	skipped    []string // places already on the trip
	dropped    []string // lines naming edits another edit overruled
	unresolved []Unresolved
}

// editPasses are the order placeEdits decides a batch in. A remove always
// goes ahead once its stop is found, so the stops removed are known before
// anything asks what is on the trip, and a replace may then swap in a place
// the batch removes elsewhere. The exception is a remove of a stop a sure
// replace swaps out: the replace goes first and absorbs it, and the remove
// goes ahead only if the replace does not. Replaces and moves come before
// adds, so an add knows which stops really leave: "remove X, add X to day 3"
// moves X, while a replace that is skipped leaves its stop on the trip.
func editPasses(targets []editTarget) []func(*editTarget) bool {
	swapping := map[uuid.UUID]bool{}
	for _, e := range targets {
		if e.a.Kind == KindReplaceStop && e.missing == nil && !e.unsure && !e.loose && e.place != nil {
			swapping[e.stop.ID] = true
		}
	}
	absorbed := func(e *editTarget) bool { return e.a.Kind == KindRemoveStop && swapping[e.stop.ID] }
	return []func(*editTarget) bool{
		func(e *editTarget) bool { return e.a.Kind == KindRemoveStop && !absorbed(e) },
		func(e *editTarget) bool { return e.a.Kind == KindReplaceStop || e.a.Kind == KindMoveStop },
		absorbed,
		func(e *editTarget) bool { return e.a.Kind == KindAddStop },
	}
}

// placeEdits turns looked-up targets into edits, kept in the order asked,
// along with the places skipped, the edits overruled and what is
// unresolved. A place already on the trip is not added or swapped in but
// named in skipped; a place the batch already writes is dropped; a stop is
// changed at most once, and a sure edit of a stop another edit already
// changed another way is named in dropped. An unsure edit (a card) reserves
// neither its place nor its stop, and its card is dropped when a sure edit
// of the batch changes that stop or writes that place: it would ask for
// what is already done.
func placeEdits(t *trip.Trip, targets []editTarget) placed {
	b := &editBatch{
		t: t, adding: newPlaceSet(), pending: map[uuid.UUID]int{},
		touched: map[uuid.UUID]Kind{}, carded: map[uuid.UUID]bool{},
	}
	decided := make([]*stopEdit, len(targets))
	leaving := map[uuid.UUID]bool{}
	for _, pass := range editPasses(targets) {
		b.onTripExcept(leaving)
		for i := range targets {
			e := &targets[i]
			if e.missing != nil || !pass(e) {
				continue
			}
			if e.a.Kind == KindAddStop {
				decided[i] = b.add(e)
			} else {
				decided[i] = b.change(e)
			}
			if d := decided[i]; d != nil && !d.unsure && (d.op.Kind == trip.StopRemove || d.op.Kind == trip.StopReplace) {
				leaving[d.op.StopID] = true
			}
		}
	}
	edits := make([]stopEdit, 0, len(targets))
	for _, e := range decided {
		if e != nil && !b.stale(e) {
			edits = append(edits, *e)
		}
	}
	return placed{edits: edits, skipped: b.skipped, dropped: b.dropped, unresolved: unresolvedOf(targets)}
}

// unresolvedOf lists the targets' missing places and stops in the order
// asked, each once.
func unresolvedOf(targets []editTarget) []Unresolved {
	var out []Unresolved
	seen := map[Unresolved]bool{}
	for _, e := range targets {
		if e.missing == nil {
			continue
		}
		key := *e.missing
		key.Query = FoldName(key.Query)
		if !seen[key] {
			seen[key] = true
			out = append(out, *e.missing)
		}
	}
	return out
}

// editBatch is placeEdits' state while it decides a batch.
type editBatch struct {
	t       *trip.Trip
	onTrip  placeSet           // places on the trip, less what the batch takes off so far
	adding  placeSet           // places the batch writes
	pending map[uuid.UUID]int  // adds placed per day
	touched map[uuid.UUID]Kind // stops a sure edit changes, and how
	carded  map[uuid.UUID]bool // stops an unsure edit already offers a card on
	skipped []string
	dropped []string
}

// doneAs says how an edit of kind leaves its stop.
var doneAs = map[Kind]string{KindRemoveStop: "removed", KindReplaceStop: "swapped out", KindMoveStop: "moved"}

func (b *editBatch) onTripExcept(leaving map[uuid.UUID]bool) {
	b.onTrip = newPlaceSet()
	for _, d := range b.t.Days {
		for i := range d.Stops {
			if !leaving[d.Stops[i].ID] {
				b.onTrip.add(&d.Stops[i])
			}
		}
	}
}

// guessFits reports whether a loose place can be offered: not already on
// the trip or written by the batch. A guess that is there was never what was
// asked for, so it is not named in skipped.
func (b *editBatch) guessFits(place *trip.TripStop) bool {
	return !b.adding.holds(place) && !b.onTrip.holds(place)
}

// fresh reports whether place may be written: not already written by the
// batch, and not on the trip (then it is named in skipped, once).
func (b *editBatch) fresh(place *trip.TripStop) bool {
	if b.adding.holds(place) {
		return false
	}
	if b.onTrip.holds(place) {
		b.skipped = append(b.skipped, place.Name)
		b.adding.add(place)
		return false
	}
	return true
}

// stale reports whether e is a card for a stop the batch surely changes,
// or for adding or swapping in a place the batch writes.
func (b *editBatch) stale(e *stopEdit) bool {
	brings := e.op.Kind == trip.StopReplace || e.op.Kind == trip.StopAdd
	return e.unsure && (b.touched[e.op.StopID] != "" || (brings && b.adding.holds(&e.op.Stop)))
}

// change decides a remove, replace or move. A replace whose place was not
// found, or a move whose day is gone, is missing. A sure edit of a stop the
// batch already changes another way is named in dropped. A replace with a
// loose place is unsure, as is any edit of a locked stop.
func (b *editBatch) change(e *editTarget) *stopEdit {
	id := e.stop.ID
	unsure := e.unsure || (e.a.Kind == KindReplaceStop && e.loose)
	if won := b.touched[id]; won != "" {
		if !unsure && won != e.a.Kind {
			b.dropped = append(b.dropped, e.stop.Name+" is "+doneAs[won]+", not "+doneAs[e.a.Kind]+".")
		}
		return nil
	}
	if unsure && b.carded[id] {
		return nil
	}
	a := e.a
	a.StopID = id.String()
	op := trip.StopOp{StopID: id}
	var onDay uuid.UUID
	switch a.Kind {
	case KindRemoveStop:
		op.Kind = trip.StopRemove
	case KindReplaceStop:
		if e.place == nil || (e.loose && !b.guessFits(e.place)) {
			e.missing = e.placeMissing(oneCity(e.cities))
			return nil
		}
		if !e.loose && !b.fresh(e.place) {
			return nil
		}
		_, on := trip.FindStop(b.t, id)
		a.Stop = e.place
		op.Kind, op.Stop, onDay = trip.StopReplace, *e.place, on.ID
	case KindMoveStop:
		to := dayNumbered(b.t, a.ToDay)
		if to == nil {
			// Vetting checks the day; only a reloaded trip can lose it.
			e.missing = &Unresolved{Query: a.StopName, City: cityOf(b.t, e.day), Day: a.Day}
			return nil
		}
		a.ToDayID, a.ToIndex = to.ID.String(), len(to.Stops)
		op.Kind, op.ToDayID, op.ToIndex = trip.StopMoveOp, to.ID, a.ToIndex
	default:
		return nil
	}
	summary, err := checkStopEdit(a, b.t)
	if err != nil {
		return nil
	}
	var kept string
	if e.locked {
		kept, summary = e.stop.Name, summary+" It's locked."
	}
	if unsure {
		b.carded[id] = true
	} else {
		b.touched[id] = a.Kind
		if op.Kind == trip.StopReplace {
			b.adding.add(e.place)
		}
	}
	return &stopEdit{a: a, op: op, summary: summary, onDay: onDay, unsure: unsure, kept: kept}
}

// add decides an add, placing a day-less one. A place not found, or with
// no day to go on, is missing. An add of a loose place is a card: like any
// unsure edit it reserves neither its place nor a day's room, and a guess
// already on the trip is missing rather than skipped.
func (b *editBatch) add(e *editTarget) *stopEdit {
	if e.place == nil || (e.loose && !b.guessFits(e.place)) {
		e.missing = e.placeMissing(oneCity(e.cities))
		return nil
	}
	if !e.loose && !b.fresh(e.place) {
		return nil
	}
	day := e.day
	if day == nil {
		city := ""
		if len(b.t.Cities) > 1 {
			city = e.city
		}
		if day = placeDay(b.t, city, b.pending); day == nil {
			e.missing = e.placeMissing(e.city)
			return nil
		}
	}
	a := e.a
	a.DayID, a.Stop = day.ID.String(), e.place
	summary, err := checkStopEdit(a, b.t)
	if err != nil {
		return nil
	}
	op := trip.StopOp{Kind: trip.StopAdd, DayID: day.ID, Stop: *e.place}
	if e.loose {
		return &stopEdit{a: a, op: op, summary: summary, onDay: day.ID, unsure: true}
	}
	b.pending[day.ID]++
	b.adding.add(e.place)
	return &stopEdit{a: a, op: op, summary: summary, onDay: day.ID}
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
