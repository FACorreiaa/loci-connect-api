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
	shiftLine       = "Moved the rest of today %d min later."
	shortenedLine   = "Shortened %s to %d min."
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
)

// planLate is Running late: every touchable OPEN timed stop of today moves L
// minutes later in one step, then each shifted stop that now overlaps a
// locked or booked stop, closes early or runs past midnight is shortened,
// else moved to a later day, else skipped, and each one now known shut is
// moved, else skipped. A stop the shift would push past 23:59 is left out
// of it and moved, else skipped. The cap keeps the longest consistent
// prefix; the shift is always its first step, so it is never half applied.
func planLate(in FixInput, w *workingDays) FixPlan {
	timed := timedByStart(w.days[w.today].Stops)
	if len(timed) == 0 {
		return FixPlan{Note: noTimedNote}
	}
	late := lateMinutes(in, timed[0])
	if late <= lateStepMinutes {
		return FixPlan{Note: onTimeNote}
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
		add(shiftStep(shifted, late))
	}
	for _, s := range beyond {
		add(w.moveOrSkip(s, eval, in.TodayDate))
	}
	// A stop the shift ran into a locked or booked stop comes first: until
	// it is fixed no prefix is consistent, so an hours-only follow-up ahead
	// of it could cost the cap the whole shift. Start order within each.
	blocked := func(s FixStop) bool { return len(w.newBlocks(in, s.ID, before)) > 0 }
	order := slices.Concat(
		slices.DeleteFunc(slices.Clone(shifted), func(s FixStop) bool { return !blocked(s) }),
		slices.DeleteFunc(slices.Clone(shifted), blocked),
	)
	for _, s := range order {
		cur, ok := w.todayStop(s.ID)
		if !ok {
			continue
		}
		if st, ok := w.lateFollowUp(in, cur, before); ok {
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
// ends have a position, rounded up to lateStepMinutes.
func lateMinutes(in FixInput, first FixStop) int {
	gap := in.NowMinute - int(*first.Start)
	if in.Position != nil && first.Lat != nil && first.Lon != nil {
		m := routeorder.HaversineM(*in.Position, routeorder.Position{Lat: *first.Lat, Lon: *first.Lon})
		gap += int(math.Ceil(m * walkDetourFactor / walkSpeedMPS / 60))
	}
	if gap <= 0 {
		return 0
	}
	return (gap + lateStepMinutes - 1) / lateStepMinutes * lateStepMinutes
}

// shiftStep moves each of stops late minutes later: one step, one RETIMED
// change per stop. Every stop is touchable, timed, and stays at or before
// lastStartMinute.
func shiftStep(stops []FixStop, late int) FixStep {
	line := fmt.Sprintf(shiftLine, late)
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
func shortenStep(s FixStop, dur int) FixStep {
	line := fmt.Sprintf(shortenedLine, s.Name, dur)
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

// lateFollowUp is the one step a shifted stop s may need, as it stands on
// the working copy: false when it needs none. Known shut by its new start:
// move, else skip. Otherwise, a new clash with a locked or booked stop,
// known hours that close before it ends, or an end past midnight: shorten it
// to fit when that leaves shortestVisitMinutes, else move, else skip. A
// clash shortening cannot cure (the other stop starts first, or s now starts
// after it) goes straight to the move. before is today's clashes at the
// start of the plan, which a fix does not answer for.
func (w *workingDays) lateFollowUp(in FixInput, s FixStop, before map[clash]bool) (FixStep, bool) {
	c := in.hours()(w.today, s.checkStop())
	known := c.Status == placecheck.StatusChecked && !c.HolidayHoursUnknown
	if known && (c.Hours == placecheck.HoursShutByThen || c.Hours == placecheck.HoursShutThatDay) {
		return w.moveOrSkip(s, in.hours(), in.TodayDate), true
	}

	// The stop's own length decides midnight and the shortened duration; a
	// clash is the cap's, over DaySlots' slots.
	start := int(*s.Start)
	dur := defaultStopMinutes
	if s.Duration != nil {
		dur = int(*s.Duration)
	}
	end, need, fits := start+dur, false, true
	if end > midnightMinute {
		need, end = true, midnightMinute
	}
	if known && c.Hours == placecheck.HoursClosesEarly {
		need = true
		if c.ClosesMinute > start {
			end = min(end, c.ClosesMinute)
		} else {
			fits = false
		}
	}
	if blocks := w.newBlocks(in, s.ID, before); len(blocks) > 0 {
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
		return shortenStep(s, left), true
	}
	return w.moveOrSkip(s, in.hours(), in.TodayDate), true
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

// newBlocks is the clashes between stop id and a locked or booked stop of
// today on the working copy that were not there at the start (before).
func (w *workingDays) newBlocks(in FixInput, id uuid.UUID, before map[clash]bool) []clash {
	var out []clash
	for k := range w.clashes(in) {
		other, ok := k.partner(id)
		if !ok || before[k] {
			continue
		}
		if o, ok := w.todayStop(other); ok && !o.touchable() {
			out = append(out, k)
		}
	}
	return out
}
