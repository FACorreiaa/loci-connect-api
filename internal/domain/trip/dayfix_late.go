package trip

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/placecheck"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip/routeorder"
)

const (
	onTimeNote      = "You're on time. Nothing to fix."
	noTimedNote     = "No timed stops left today. Nothing to fix."
	nothingLateNote = "Nothing left today that can be moved."
	// tooLateNote answers an L past maxLateMinutes (ruling R-F4, provisional).
	tooLateNote   = "That's more than two hours behind. Tick off what you've done, then try again."
	shiftLine     = "Moved the rest of today %d min later."
	shortenedLine = "Shortened %s to %d min."
	// With a walk from the traveller's position in L, the lines carry no
	// minutes: the summary and each Why are stored, and no stored wording is
	// built from a position (ruling R12b).
	shiftWalkLine     = "Moved the rest of today later."
	shortenedWalkLine = "Shortened %s."
)

const (
	// walkDetourFactor turns a straight line into a walk; walkSpeedMPS is
	// how fast it is walked.
	walkDetourFactor = 1.3
	walkSpeedMPS     = 1.3
	// lateStepMinutes is what L is rounded up to; an L no bigger is on time.
	lateStepMinutes = 5
	// lastStartMinute is the latest start StopRetime accepts.
	lastStartMinute = 1439
	// midnightMinute is where today ends.
	midnightMinute = 24 * 60
	// shortestVisitMinutes is as short as a fix makes a stop.
	shortestVisitMinutes = 30
	// maxWalkMinutes is the longest walk from the traveller's position to
	// today's first OPEN timed stop a fix believes. Past it the position is
	// stale or a default (a web client with no geolocation sends a city
	// centre), and the fix runs as if it had none (ruling R-F1).
	maxWalkMinutes = 60
	// maxLateMinutes is the most L a fix shifts the day by. L is measured
	// from the first OPEN timed stop, so more than this is most likely
	// stops done but never ticked: the fix asks for the ticks instead of
	// moving the day hours later (ruling R-F4, provisional).
	maxLateMinutes = 120
)

// planLate is Running late: every touchable OPEN timed stop of today moves L
// minutes later in one step, then each shifted stop that now overlaps a
// locked or booked stop, or that the shift made close early or run past
// midnight, is shortened, else moved to a later day at its planned start,
// else skipped, and each one now known shut is moved, else skipped. A stop
// the shift would push past 23:59 is left out of it and moved, else
// skipped. The cap keeps the longest consistent prefix; the shift is always
// its first step, so it is never half applied.
func planLate(in FixInput, w *workingDays) FixPlan {
	timed := timedByStart(w.days[w.today].Stops)
	if len(timed) == 0 {
		return FixPlan{Note: noTimedNote}
	}
	late, walked := lateMinutes(in, timed[0])
	if late <= lateStepMinutes {
		return FixPlan{Note: onTimeNote}
	}
	if late > maxLateMinutes {
		return FixPlan{Note: tooLateNote}
	}

	var shifted, beyond []FixStop
	for _, s := range timed {
		switch {
		case !s.touchable():
		case int(*s.Start)+late > lastStartMinute:
			beyond = append(beyond, s)
		default:
			shifted = append(shifted, s)
		}
	}
	if len(shifted) == 0 && len(beyond) == 0 {
		return FixPlan{Note: nothingLateNote}
	}

	eval := in.hours()
	before := w.clashes(in)
	var steps []FixStep
	add := func(st FixStep) {
		steps = append(steps, st)
		w.apply(st)
	}
	if len(shifted) > 0 {
		add(shiftStep(shifted, late, walked))
	}
	// Until every new clash is fixed no prefix is consistent, so a step that
	// fixes one comes first: a shifted stop that ran into a locked or booked
	// stop, and a stop left out of the shift that a shifted one ran into.
	// Then the other left-out stops, then the hours-only and midnight
	// follow-ups. Start order within each group.
	type lateJob struct {
		s      FixStop
		beyond bool
	}
	var first, mid, rest []lateJob
	for _, s := range shifted {
		if len(w.newClashes(in, s.ID, before, true)) > 0 {
			first = append(first, lateJob{s, false})
		} else {
			rest = append(rest, lateJob{s, false})
		}
	}
	for _, s := range beyond {
		if len(w.newClashes(in, s.ID, before, false)) > 0 {
			first = append(first, lateJob{s, true})
		} else {
			mid = append(mid, lateJob{s, true})
		}
	}
	slices.SortStableFunc(first, func(a, b lateJob) int { return cmp.Compare(*a.s.Start, *b.s.Start) })
	for _, j := range slices.Concat(first, mid, rest) {
		cur, ok := w.todayStop(j.s.ID)
		if !ok {
			continue
		}
		if j.beyond {
			add(w.moveOrSkip(cur, eval, in.TodayDate))
			continue
		}
		if st, ok := w.lateFollowUp(in, cur, j.s, before, walked); ok {
			add(st)
		}
	}

	kept, dropped := capSteps(steps, fixCheck(in))
	p := FixPlan{Steps: kept}
	for _, st := range dropped {
		p.Dropped = append(p.Dropped, st.Line)
	}
	if len(kept) == 0 {
		p.Note = droppedSentence(p.Dropped)
	}
	return p
}

// timedByStart is the OPEN stops with a start, earliest first; a tie keeps
// the day's order.
func timedByStart(stops []FixStop) []FixStop {
	var out []FixStop
	for _, s := range stops {
		if s.Open() && s.Start != nil {
			out = append(out, s)
		}
	}
	slices.SortStableFunc(out, func(a, b FixStop) int { return cmp.Compare(*a.Start, *b.Start) })
	return out
}

// lateMinutes is L: now minus first's start, plus the walk to it when both
// ends have a position, rounded up to lateStepMinutes. walked: the walk
// added minutes to L. in.Position is already UsablePosition (PlanDayFix).
func lateMinutes(in FixInput, first FixStop) (late int, walked bool) {
	gap := in.NowMinute - int(*first.Start)
	if in.Position != nil {
		if walk, ok := walkMinutes(*in.Position, first); ok {
			gap += walk
			walked = walk > 0
		}
	}
	if gap <= 0 {
		return 0, walked
	}
	return (gap + lateStepMinutes - 1) / lateStepMinutes * lateStepMinutes, walked
}

// walkMinutes is the walk from p to s in whole minutes, rounded up; false
// when s has no position.
func walkMinutes(p routeorder.Position, s FixStop) (int, bool) {
	if s.Lat == nil || s.Lon == nil {
		return 0, false
	}
	m := routeorder.HaversineM(p, routeorder.Position{Lat: *s.Lat, Lon: *s.Lon})
	return int(math.Ceil(m * walkDetourFactor / walkSpeedMPS / 60)), true
}

// UsablePosition is in.Position as a fix may use it: for walking time,
// detours and the stop a "closed" means. It is nil when there is none, or
// when the walk from it to today's first OPEN timed stop that has a
// position is longer than maxWalkMinutes (ruling R-F1). With no such stop
// (an untimed day) the walk is to the nearest OPEN stop of today that has
// a position; with no OPEN stop of today that has one, nothing could read
// the position, and it is nil. Every reader of a FixInput's position goes
// through here: PlanDayFix, and the orchestrator's closed-stop pick.
func (in FixInput) UsablePosition() *routeorder.Position {
	if in.Position == nil || in.Today < 0 || in.Today >= len(in.Days) {
		return nil
	}
	stops := in.Days[in.Today].Stops
	for _, s := range timedByStart(stops) {
		if walk, ok := walkMinutes(*in.Position, s); ok {
			if walk > maxWalkMinutes {
				return nil
			}
			return in.Position
		}
	}
	nearest := -1
	for _, s := range stops {
		if !s.Open() {
			continue
		}
		if walk, ok := walkMinutes(*in.Position, s); ok && (nearest < 0 || walk < nearest) {
			nearest = walk
		}
	}
	if nearest < 0 || nearest > maxWalkMinutes {
		return nil
	}
	return in.Position
}

// shiftStep moves each of stops late minutes later: one step, one RETIMED
// change per stop. Every stop is touchable, timed, and stays at or before
// lastStartMinute. walked: late holds a walk, so the line names no minutes.
func shiftStep(stops []FixStop, late int, walked bool) FixStep {
	line := fmt.Sprintf(shiftLine, late)
	if walked {
		line = shiftWalkLine
	}
	st := FixStep{Line: line}
	for _, s := range stops {
		from, to := *s.Start, *s.Start+int32(late)
		st.Changes = append(st.Changes, FixChange{
			Kind: FixRetimed, StopID: s.ID, StopName: s.Name,
			FromStart: &from, ToStart: &to, Why: line,
		})
		at := to
		st.Ops = append(st.Ops, StopOp{Kind: StopRetime, StopID: s.ID, Start: &at})
	}
	return st
}

// shortenStep cuts timed stop s to dur minutes. It keeps its start.
// walked: dur follows from a shift that holds a walk, so the line names no
// minutes.
func shortenStep(s FixStop, dur int, walked bool) FixStep {
	line := fmt.Sprintf(shortenedLine, s.Name, dur)
	if walked {
		line = fmt.Sprintf(shortenedWalkLine, s.Name)
	}
	var from *int32
	if s.Duration != nil {
		v := *s.Duration
		from = &v
	}
	to, op := int32(dur), int32(dur)
	return FixStep{
		Line:    line,
		Changes: []FixChange{{Kind: FixRetimed, StopID: s.ID, StopName: s.Name, FromDuration: from, ToDuration: &to, Why: line}},
		Ops:     []StopOp{{Kind: StopRetime, StopID: s.ID, Duration: &op}},
	}
}

// moveOrSkip moves s to the nearest later day it is not known shut on, else
// skips it.
func (w *workingDays) moveOrSkip(s FixStop, eval HoursFunc, today time.Time) FixStep {
	if st, ok := w.moveStep(w.checkDays(), s, eval, today, false); ok {
		return st
	}
	return skipStep(s)
}

// knownHours reports whether c is an answer a fix may act on: the place was
// found and the day is not a holiday with uncertain hours.
func knownHours(c placecheck.Check) bool {
	return c.Status == placecheck.StatusChecked && !c.HolidayHoursUnknown
}

// lateFollowUp is the one step a shifted stop s may need, as it stands on
// the working copy (orig is the same stop as it was planned): false when it
// needs none. Known shut by its new start: move, else skip. Otherwise, a new
// clash with a locked or booked stop, or known hours that close before it
// ends or an end past midnight that it did not have at its planned start:
// shorten it to fit when that leaves shortestVisitMinutes, else move, else
// skip. A clash shortening cannot cure (the other stop starts first, or s
// now starts after it) goes straight to the move. A move takes the stop
// back to its planned start (see moveBackOrSkip). before is today's clashes
// at the start of the plan, which a fix does not answer for.
func (w *workingDays) lateFollowUp(in FixInput, s, orig FixStop, before map[clash]bool, walked bool) (FixStep, bool) {
	c := in.hours()(w.today, s.checkStop())
	if knownHours(c) && (c.Hours == placecheck.HoursShutByThen || c.Hours == placecheck.HoursShutThatDay) {
		return w.moveBackOrSkip(in, s, orig), true
	}

	// The stop's own length decides midnight and the shortened duration; a
	// clash is the cap's, over DaySlots' slots.
	start := int(*s.Start)
	dur := defaultStopMinutes
	if s.Duration != nil {
		dur = int(*s.Duration)
	}
	end, need, fits := start+dur, false, true
	if end > midnightMinute && int(*orig.Start)+dur <= midnightMinute {
		need, end = true, midnightMinute
	}
	was := in.hours()(w.today, orig.checkStop())
	closedEarly := knownHours(was) && was.Hours == placecheck.HoursClosesEarly
	if knownHours(c) && c.Hours == placecheck.HoursClosesEarly && !closedEarly {
		need = true
		if c.ClosesMinute > start {
			end = min(end, c.ClosesMinute)
		} else {
			fits = false
		}
	}
	if blocks := w.newClashes(in, s.ID, before, true); len(blocks) > 0 {
		need = true
		slots := map[uuid.UUID]Slot{}
		for _, sl := range DaySlots(w.days[w.today].Stops, in.DayStartMinute, in.NowMinute) {
			slots[sl.StopID] = sl
		}
		for _, k := range blocks {
			other, _ := k.partner(s.ID)
			if o := slots[other]; k.order || o.Start <= start {
				fits = false
			} else {
				end = min(end, o.Start)
			}
		}
	}
	if !need {
		return FixStep{}, false
	}
	if left := end - start; fits && left >= shortestVisitMinutes {
		return shortenStep(s, left, walked), true
	}
	return w.moveBackOrSkip(in, s, orig), true
}

// moveBackOrSkip moves shifted stop s to the nearest later day it can take
// at its planned start (orig's), and gives it that start back in the same
// step: the lateness is today's, not that day's. With no such day it skips
// s. The retime is one StopRetime accepts: s is OPEN and timed, and orig's
// start is the one it was saved with.
func (w *workingDays) moveBackOrSkip(in FixInput, s, orig FixStop) FixStep {
	back := s
	back.Start = orig.Start
	to, index, ok := placecheck.LaterDay(w.checkDays(), w.today, back.checkStop(), in.hours(), in.TodayDate, false)
	if !ok {
		return skipStep(s)
	}
	d := w.days[to]
	line := fmt.Sprintf(movedLine, s.Name, d.Number)
	from, planned, op := *s.Start, *orig.Start, *orig.Start
	return FixStep{
		Line: line,
		Changes: []FixChange{{
			Kind: FixMovedDay, StopID: s.ID, StopName: s.Name,
			FromStart: &from, ToStart: &planned,
			ToDayID: d.ID, ToDayNumber: d.Number, Why: line,
		}},
		Ops: []StopOp{
			{Kind: StopRetime, StopID: s.ID, Start: &op},
			{Kind: StopMoveOp, StopID: s.ID, ToDayID: d.ID, ToIndex: index},
		},
	}
}

// partner is the other stop of a clash that involves id.
func (k clash) partner(id uuid.UUID) (uuid.UUID, bool) {
	switch id {
	case k.lo:
		return k.hi, true
	case k.hi:
		return k.lo, true
	}
	return uuid.Nil, false
}

// newClashes is the clashes of stop id on the working copy that were not
// there at the start (before); with untouchable, only those with a locked
// or booked stop.
func (w *workingDays) newClashes(in FixInput, id uuid.UUID, before map[clash]bool, untouchable bool) []clash {
	var out []clash
	for k := range w.clashes(in) {
		other, ok := k.partner(id)
		if !ok || before[k] {
			continue
		}
		if o, ok := w.todayStop(other); ok && (!untouchable || !o.touchable()) {
			out = append(out, k)
		}
	}
	return out
}
