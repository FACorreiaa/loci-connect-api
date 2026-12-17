package trip

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"time"

	achievementv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/achievement"
	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/placecheck"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip/routeorder"
)

// FixReason is the chip the traveller tapped. The values are the proto's.
type FixReason int

const (
	FixRunningLate FixReason = 1
	FixRaining     FixReason = 2
	FixClosed      FixReason = 3
	FixCutOne      FixReason = 4
)

// FixChangeKind is what a fix did to one stop. The values are the proto's.
type FixChangeKind int

const (
	FixRetimed   FixChangeKind = 1
	FixMovedDay  FixChangeKind = 2
	FixReplaced  FixChangeKind = 3
	FixSkipped   FixChangeKind = 4
	FixReordered FixChangeKind = 5
)

// FixChange is one stop a fix touched, as the traveller is told about it.
type FixChange struct {
	Kind                                         FixChangeKind
	StopID                                       uuid.UUID
	StopName                                     string
	FromStart, ToStart, FromDuration, ToDuration *int32
	ToDayID                                      uuid.UUID
	ToDayNumber                                  int32
	NewStopID                                    uuid.UUID // filled by the orchestrator after the save
	NewStopName                                  string
	HoursUnverified                              bool
	Why                                          string
}

// ErrFixOff is what a fix answers while FIX_MY_DAY_ENABLED is off.
var ErrFixOff = errors.New("fix my day is not enabled")

// DayFinish is what a fix's skip finished and paid: the finish signals follow
// the stamps, the points the awards. A finish can pay nothing (points off, or
// history-only), and a payment can come with no new finish (paid late).
type DayFinish struct {
	PointsAwarded             int
	DayFinished, TripFinished bool
	Unlocked                  []*achievementv1.Achievement
}

// DayFixRequest asks to fix the owner's day.
type DayFixRequest struct {
	UserID, TripID uuid.UUID
	DayID          uuid.UUID // Nil: the trip's day dated today
	Reason         FixReason
	StopID         uuid.UUID // optional
	Message        string    // chat only: may name the closed stop
	// Lat and Lon are the traveller's position, used only for walking time,
	// detours and "the stop I am at". Never stored, logged or traced. Only
	// the FixDay RPC sets them (R-F1); the planner believes them only within
	// an hour's walk of today (FixInput.UsablePosition).
	Lat, Lon    *float64 `json:"-"`
	Timezone    string
	BaseVersion int64 // 0: whatever the trip is at
	RequestID   string
}

// DayFixResult is what a fix did.
type DayFixResult struct {
	Trip                         *Trip // after a write; the loaded trip otherwise
	Changes                      []FixChange
	Summary                      string
	PriorVersion, AppliedVersion int64
	NothingToDo                  bool
	Finish                       *DayFinish
	AddedStopIDs, ChangedStopIDs []uuid.UUID
	Replayed                     bool
}

// FixStop is one stop of today as the "Fix my day" planner sees it: just
// what it reasons over, nothing it could write back by accident.
type FixStop struct {
	ID                    uuid.UUID
	POIID, Name, Category string
	// Start and Duration are minutes from local midnight and minutes long;
	// nil means the stop has none of its own.
	Start, Duration *int32
	// Status uses the trip_stop_marks values (see StopStatusDone).
	Status int16
	// Locked and Pinned stops are never touched by a fix.
	Locked, Pinned bool
	// Lat and Lon are used only for walking time and detours.
	Lat, Lon *float64
}

// Open reports whether the traveller has not marked the stop done or skipped,
// the same rule as TripStop.Open.
func (s FixStop) Open() bool { return s.Status == 0 || s.Status == 1 }

// touchable reports whether a fix may change the stop: OPEN, not locked and
// not pinned (booked).
func (s FixStop) touchable() bool { return s.Open() && !s.Locked && !s.Pinned }

// checkStop is the stop as placecheck reads it.
func (s FixStop) checkStop() placecheck.Stop {
	return placecheck.Stop{POIID: s.POIID, Name: s.Name, Category: s.Category, StartMinute: s.Start, DurationMinutes: s.Duration}
}

// FixDayInfo is one day of the trip as the planner sees it.
type FixDayInfo struct {
	ID                uuid.UUID
	Number            int32
	Date              *time.Time
	City              string // compared only with another day's
	Travel, Completed bool
	Stops             []FixStop
}

// HoursFunc answers for a stop as if it were on days[day]: the evaluator
// placecheck.Planner.Held returns, holidays included.
type HoursFunc func(day int, s placecheck.Stop) placecheck.Check

// FixInput is everything PlanDayFix reasons over. It is built by the caller;
// the planner does no I/O.
type FixInput struct {
	Reason         FixReason
	Days           []FixDayInfo
	Today          int       // index into Days
	StopID         uuid.UUID // FixClosed: the stop named
	NowMinute      int       // minutes from midnight, city zone
	TodayDate      time.Time // the city's date, at UTC midnight
	DayStartMinute *int32
	WetHours       []bool       // 24 flags for today; nil when the forecast is unknown
	DryDays        map[int]bool // by day index; a missing day is unknown, not dry
	// Position is the traveller's, as sent; read it through UsablePosition.
	Position *routeorder.Position
	Hours    HoursFunc // nil: every hour is unknown
}

// hours is in.Hours, or an evaluator that knows nothing.
func (in FixInput) hours() HoursFunc {
	if in.Hours == nil {
		return func(int, placecheck.Stop) placecheck.Check { return placecheck.Check{} }
	}
	return in.Hours
}

// ReplaceNeed asks the orchestrator for a place to put in a stop's slot.
type ReplaceNeed struct {
	StopID   uuid.UUID
	Indoor   bool   // rain: the place must be indoor; closed: same kind
	Category string // the old stop's category
}

// FixStep is one whole change to the day, written all or nothing.
type FixStep struct {
	Line    string      // one sentence; also each change's Why
	Changes []FixChange // one row per stop the step touches
	Ops     []StopOp
	Replace *ReplaceNeed // set: Ops are filled by the orchestrator once a place is found
	Else    *FixStep     // taken when no replacement is found; nil keeps the stop
}

// FixPlan is what PlanDayFix proposes.
type FixPlan struct {
	Steps   []FixStep
	Kept    []string // names of stops left as they are, for the summary
	Dropped []string // step lines the 4-change cap left out
	// Note is the sentence for a plan with no steps. Raining also sets it on
	// a plan whose steps are all replacements, for when none is found and
	// nothing is applied; the orchestrator must keep it.
	Note string
}

// maxFixSteps is the cap on one fix: what the traveller has to absorb.
const maxFixSteps = 4

const (
	travelDayNote    = "Today is a travel day. Nothing to fix."
	whichStopNote    = "Which stop is closed?"
	nothingToCutNote = "Nothing left today that can be cut."
	lockedNote       = "%s is locked, so it stays."
	bookedNote       = "%s has a booking, so it stays."
	doneNote         = "%s is already done."
	skippedNote      = "%s is already skipped."
	skippedLine      = "Skipped %s."
	movedLine        = "Moved %s to day %d."
	swappedLine      = "Swapped %s for %s."
	swapPendingLine  = "Swapped %s for another place."
	unverifiedLine   = " Its hours are not verified."
	keptLine         = "Left as is: %s."
	droppedLine      = "Not done, to keep the changes few: %s."
)

// PlanDayFix turns today's stops and a reason into steps. It is pure: no I/O
// and no model. It never names a stop that is not OPEN, is locked or pinned,
// or is on another day, and unknown hours never drive a change.
func PlanDayFix(in FixInput) FixPlan {
	if in.Today < 0 || in.Today >= len(in.Days) {
		return FixPlan{}
	}
	if in.Days[in.Today].Travel {
		return FixPlan{Note: travelDayNote}
	}
	// A stale or default position is no position (R-F1).
	in.Position = in.UsablePosition()
	w := newWorkingDays(in)
	switch in.Reason {
	case FixRunningLate:
		return planLate(in, w)
	case FixRaining:
		return planRain(in, w)
	case FixClosed:
		return planClosed(in, w)
	case FixCutOne:
		return planCutOne(in, w)
	}
	return FixPlan{}
}

// planClosed is "This is closed": move the named stop to the nearest later
// day it is known open on, else replace it with a place of the same kind,
// else skip it. "Closed" is the traveller's word, so it needs no hours.
func planClosed(in FixInput, w *workingDays) FixPlan {
	s, ok := w.todayStop(in.StopID)
	if !ok || in.StopID == uuid.Nil {
		return FixPlan{Note: whichStopNote}
	}
	if note := keptNote(s); note != "" {
		return FixPlan{Note: note}
	}
	if st, ok := w.moveStep(w.checkDays(), s, in.hours(), in.TodayDate, true); ok {
		return FixPlan{Steps: []FixStep{st}}
	}
	skip := skipStep(s)
	if strings.TrimSpace(s.Category) == "" {
		return FixPlan{Steps: []FixStep{skip}}
	}
	return FixPlan{Steps: []FixStep{replaceStep(s, false, &skip)}}
}

// replaceStep asks for a place in s's slot. Until FillReplace names it, the
// line says only that s is swapped for another place.
func replaceStep(s FixStop, indoor bool, otherwise *FixStep) FixStep {
	line := fmt.Sprintf(swapPendingLine, s.Name)
	return FixStep{
		Line:    line,
		Changes: []FixChange{{Kind: FixReplaced, StopID: s.ID, StopName: s.Name, Why: line}},
		Replace: &ReplaceNeed{StopID: s.ID, Indoor: indoor, Category: s.Category},
		Else:    otherwise,
	}
}

// FillReplace puts the place the orchestrator found into a Replace step:
// op becomes the step's only op, its REPLACED change gets the new name and
// whether the new place's hours are verified, and the step's line (and
// that change's Why) names both places.
func (s *FixStep) FillReplace(op StopOp, newName string, unverified bool) {
	s.Ops = []StopOp{op}
	s.Changes = append([]FixChange(nil), s.Changes...)
	for i := range s.Changes {
		c := &s.Changes[i]
		if c.Kind != FixReplaced {
			continue
		}
		c.NewStopName, c.HoursUnverified = newName, unverified
		s.Line = fmt.Sprintf(swappedLine, c.StopName, newName)
		if unverified {
			s.Line += unverifiedLine
		}
		c.Why = s.Line
	}
}

// keptNote says why a fix leaves s alone, or "" when it may touch it.
func keptNote(s FixStop) string {
	switch {
	case s.Status == StopStatusSkipped:
		return fmt.Sprintf(skippedNote, s.Name)
	case !s.Open():
		return fmt.Sprintf(doneNote, s.Name)
	case s.Locked:
		return fmt.Sprintf(lockedNote, s.Name)
	case s.Pinned:
		return fmt.Sprintf(bookedNote, s.Name)
	}
	return ""
}

// planCutOne skips one touchable stop of today: the one with the worst known
// hours problem, else the one with the biggest detour, else the last.
func planCutOne(in FixInput, w *workingDays) FixPlan {
	stops := w.days[w.today].Stops
	pick := worstHours(stops, func(s FixStop) placecheck.Check { return in.hours()(w.today, s.checkStop()) })
	if pick < 0 {
		pick = biggestDetour(stops, in.Position)
	}
	if pick < 0 {
		for i, s := range stops {
			if s.touchable() {
				pick = i
			}
		}
	}
	if pick < 0 {
		return FixPlan{Note: nothingToCutNote}
	}
	return FixPlan{Steps: []FixStep{skipStep(stops[pick])}}
}

// hoursProblems ranks known hours problems, worst first.
var hoursProblems = []placecheck.Hours{
	placecheck.HoursShutThatDay,
	placecheck.HoursShutByThen,
	placecheck.HoursClosesEarly,
	placecheck.HoursOpensLater,
}

// hoursProblem is c's rank in hoursProblems, when the problem is known: the
// place was found, its hours contradict the visit, and the day is not a
// holiday with uncertain hours (placecheck.KnownShut).
func hoursProblem(c placecheck.Check) (int, bool) {
	if !placecheck.KnownShut(c) {
		return 0, false
	}
	for r, h := range hoursProblems {
		if c.Hours == h {
			return r, true
		}
	}
	return 0, false
}

// worstHours is the touchable stop with the worst known hours problem, the
// earlier one on a tie; -1 when none has one.
func worstHours(stops []FixStop, check func(FixStop) placecheck.Check) int {
	pick, best := -1, len(hoursProblems)
	for i, s := range stops {
		if !s.touchable() {
			continue
		}
		if r, ok := hoursProblem(check(s)); ok && r < best {
			pick, best = i, r
		}
	}
	return pick
}

// biggestDetour is the touchable stop whose visit adds the most walking:
// d(prev,s) + d(s,next) − d(prev,next) along today's OPEN stops that have a
// position, starting from start when given. The last stop scores d(prev,s),
// the walking it saves. The first stop has start as its prev; with no start
// it has no prev and is not scored, nor is a stop with no neighbour at all.
// -1 when no stop is scored.
func biggestDetour(stops []FixStop, start *routeorder.Position) int {
	type point struct {
		i int
		p routeorder.Position
	}
	var route []point
	for i, s := range stops {
		if s.Open() && s.Lat != nil && s.Lon != nil {
			route = append(route, point{i, routeorder.Position{Lat: *s.Lat, Lon: *s.Lon}})
		}
	}
	pick, best := -1, -1.0
	for k, r := range route {
		if !stops[r.i].touchable() {
			continue
		}
		prev, next := start, (*routeorder.Position)(nil)
		if k > 0 {
			prev = &route[k-1].p
		}
		if k+1 < len(route) {
			next = &route[k+1].p
		}
		var d float64
		switch {
		case prev != nil && next != nil:
			d = routeorder.HaversineM(*prev, r.p) + routeorder.HaversineM(r.p, *next) - routeorder.HaversineM(*prev, *next)
		case prev != nil:
			d = routeorder.HaversineM(*prev, r.p)
		default:
			continue
		}
		if d > best {
			pick, best = r.i, d
		}
	}
	return pick
}

// skipStep marks s SKIPPED. It stays on its day.
func skipStep(s FixStop) FixStep {
	line := fmt.Sprintf(skippedLine, s.Name)
	return FixStep{
		Line:    line,
		Changes: []FixChange{{Kind: FixSkipped, StopID: s.ID, StopName: s.Name, Why: line}},
		Ops:     []StopOp{{Kind: StopSkip, StopID: s.ID}},
	}
}

// workingDays is the planner's copy of the trip. Each step is applied to it
// before the next is planned, so a second move sees the first.
type workingDays struct {
	days  []FixDayInfo
	today int
}

func newWorkingDays(in FixInput) *workingDays {
	days := make([]FixDayInfo, len(in.Days))
	for i, d := range in.Days {
		d.Stops = append([]FixStop(nil), d.Stops...)
		days[i] = d
	}
	return &workingDays{days: days, today: in.Today}
}

// todayStop finds a stop of today by id.
func (w *workingDays) todayStop(id uuid.UUID) (FixStop, bool) {
	for _, s := range w.days[w.today].Stops {
		if s.ID == id {
			return s, true
		}
	}
	return FixStop{}, false
}

// apply plays a step's skip, retime and move ops on the copy, as EditStops
// would. Replace, add and remove ops are never planned (a replacement is
// filled in by the orchestrator and takes the old stop's slot), so they
// are not played.
func (w *workingDays) apply(step FixStep) {
	for _, op := range step.Ops {
		di, si := w.find(op.StopID)
		if di < 0 {
			continue
		}
		s := &w.days[di].Stops[si]
		switch op.Kind {
		case StopSkip:
			s.Status = StopStatusSkipped
		case StopRetime:
			if op.Start != nil {
				v := *op.Start
				s.Start = &v
			}
			if op.Duration != nil {
				v := *op.Duration
				s.Duration = &v
			}
		case StopMoveOp:
			to := w.dayIndex(op.ToDayID)
			if to < 0 {
				continue
			}
			moved := *s
			from := w.days[di].Stops
			w.days[di].Stops = append(from[:si:si], from[si+1:]...)
			stops := w.days[to].Stops
			at := min(max(op.ToIndex, 0), len(stops))
			w.days[to].Stops = append(stops[:at:at], append([]FixStop{moved}, stops[at:]...)...)
		}
	}
}

func (w *workingDays) find(id uuid.UUID) (day, index int) {
	for d := range w.days {
		for k := range w.days[d].Stops {
			if w.days[d].Stops[k].ID == id {
				return d, k
			}
		}
	}
	return -1, -1
}

func (w *workingDays) dayIndex(id uuid.UUID) int {
	for d := range w.days {
		if w.days[d].ID == id {
			return d
		}
	}
	return -1
}

// checkDays is the copy as placecheck reads it. Every stop is kept, in
// order, so an index LaterDay returns is an index into the day's stops.
func (w *workingDays) checkDays() []placecheck.Day {
	out := make([]placecheck.Day, len(w.days))
	for i, d := range w.days {
		stops := make([]placecheck.Stop, len(d.Stops))
		for k, s := range d.Stops {
			stops[k] = s.checkStop()
		}
		out[i] = placecheck.Day{Date: d.Date, City: d.City, Fixed: d.Travel || d.Completed, Stops: stops}
	}
	return out
}

// moveStep moves s from today to the nearest later day placecheck allows
// over days (see placecheck.LaterDay); false when there is none.
func (w *workingDays) moveStep(days []placecheck.Day, s FixStop, eval HoursFunc, today time.Time, needOpen bool) (FixStep, bool) {
	to, index, ok := placecheck.LaterDay(days, w.today, s.checkStop(), eval, today, needOpen)
	if !ok {
		return FixStep{}, false
	}
	d := w.days[to]
	line := fmt.Sprintf(movedLine, s.Name, d.Number)
	return FixStep{
		Line:    line,
		Changes: []FixChange{{Kind: FixMovedDay, StopID: s.ID, StopName: s.Name, ToDayID: d.ID, ToDayNumber: d.Number, Why: line}},
		Ops:     []StopOp{{Kind: StopMoveOp, StopID: s.ID, ToDayID: d.ID, ToIndex: index}},
	}, true
}

// fixCheck is the cap's check: with the steps applied, no two timed OPEN
// stops of today overlap and today's timed stops are in start order, except
// for pairs that already overlapped or were out of order when the plan
// started. A fix answers for what it does, not for how the traveller laid the
// day out. Slots are DaySlots', so a timed stop with no duration counts as 90
// minutes.
func fixCheck(in FixInput) func(applied []FixStep) bool {
	before := newWorkingDays(in).clashes(in)
	return func(applied []FixStep) bool {
		w := newWorkingDays(in)
		for _, st := range applied {
			w.apply(st)
		}
		for pair := range w.clashes(in) {
			if !before[pair] {
				return false
			}
		}
		return true
	}
}

// clash is two timed stops that overlap, or that are out of start order,
// keyed by the pair whatever its order in the list.
type clash struct {
	lo, hi uuid.UUID
	order  bool // false: an overlap
}

func newClash(a, b uuid.UUID, order bool) clash {
	if bytes.Compare(a[:], b[:]) > 0 {
		a, b = b, a
	}
	return clash{lo: a, hi: b, order: order}
}

// clashes is every overlap and start-order break between timed OPEN stops
// of today. A pair can hold both.
func (w *workingDays) clashes(in FixInput) map[clash]bool {
	var timed []Slot
	for _, sl := range DaySlots(w.days[w.today].Stops, in.DayStartMinute, in.NowMinute) {
		if sl.Timed {
			timed = append(timed, sl)
		}
	}
	out := map[clash]bool{}
	for i, a := range timed {
		for _, b := range timed[i+1:] {
			if a.Start < b.End && b.Start < a.End {
				out[newClash(a.StopID, b.StopID, false)] = true
			}
			if a.Start > b.Start {
				out[newClash(a.StopID, b.StopID, true)] = true
			}
		}
	}
	return out
}

// capSteps keeps the longest prefix of at most maxFixSteps steps for which
// check holds; the prefix may be empty. The rest is dropped.
func capSteps(steps []FixStep, check func(applied []FixStep) bool) (kept, dropped []FixStep) {
	for n := min(len(steps), maxFixSteps); n > 0; n-- {
		if check(steps[:n]) {
			return steps[:n:n], steps[n:]
		}
	}
	return steps[:0:0], steps
}

// FixSummary is the sentence for a fix: the applied steps' lines, then the
// stops it left as they are, then the steps the cap left out. With no
// applied step it is the plan's note.
func FixSummary(p FixPlan, applied []FixStep) string {
	if len(applied) == 0 {
		return p.Note
	}
	parts := make([]string, 0, len(applied)+2)
	for _, st := range applied {
		if l := st.Line; l != "" {
			parts = append(parts, l)
		}
	}
	if len(p.Kept) > 0 {
		parts = append(parts, fmt.Sprintf(keptLine, strings.Join(p.Kept, ", ")))
	}
	if len(p.Dropped) > 0 {
		parts = append(parts, droppedSentence(p.Dropped))
	}
	return strings.Join(parts, " ")
}

// droppedSentence names the step lines the cap left out.
func droppedSentence(dropped []string) string {
	lines := make([]string, len(dropped))
	for i, l := range dropped {
		lines[i] = strings.TrimSuffix(l, ".")
	}
	return fmt.Sprintf(droppedLine, strings.Join(lines, "; "))
}
