package trip

import (
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/placecheck"
)

const (
	noRainNote   = "No outdoor stop is in the rain. Nothing to fix."
	rainKeptNote = "Kept %s: nowhere drier to put it."
	rainSwapLine = "Swapped %s and %s."
)

// planRain is Raining. Each touchable outdoor stop of today that is in a
// wet hour, in day order, gets one step: a swap with a touchable indoor stop
// in a dry slot, else a move to the nearest later day known to be dry, else
// a request for an indoor place in its slot that keeps it when none is
// found. Rain alone never skips a stop. The cap keeps the first four steps.
//
// A stop whose visit is already over is neither in the rain nor a partner:
// a swap with it would send the other stop to a time that has passed.
//
// Every step is tried on a copy first and taken only when, with it, the
// day is consistent, every outdoor stop swapped so far is still out of the
// rain, and so is every OPEN outdoor stop that was dry when the plan
// started: a move or swap shifts untimed estimates, and could pull a park
// the plan swapped, or one it left alone, into a wet hour. A swap that
// fails this tries the next partner; a move that fails it falls to the
// replacement.
func planRain(in FixInput, w *workingDays) FixPlan {
	wet := rainHours(in)
	var order []uuid.UUID
	var dry []uuid.UUID // OPEN outdoor stops of today out of the rain at the start
	anyWet := false
	for _, s := range w.days[w.today].Stops {
		order = append(order, s.ID)
		anyWet = anyWet || w.inRain(in, wet, s)
		if s.Open() && IsOutdoor(s.Category) && !rainy(wet, w.rainSlot(in, s)) {
			dry = append(dry, s.ID)
		}
	}
	if !anyWet {
		return FixPlan{Note: noRainNote}
	}

	check := fixCheck(in)
	partners := map[uuid.UUID]bool{}
	keepDry := dry // dry, plus each outdoor stop the plan swapped
	var steps []FixStep
	for _, id := range order {
		// The day as the earlier steps left it: a move or a swap can shift
		// an untimed stop's slot into the rain, or out of it.
		s, ok := w.todayStop(id)
		if !ok || !w.inRain(in, wet, s) {
			continue
		}
		accept := func(st FixStep, also uuid.UUID) bool {
			return check(append(steps[:len(steps):len(steps)], st)) && w.staysDry(in, wet, st, append(keepDry[:len(keepDry):len(keepDry)], also))
		}
		st, partner, ok := w.rainSwap(in, wet, s, partners, func(st FixStep) bool { return accept(st, s.ID) })
		switch {
		case ok:
			partners[partner] = true
			keepDry = append(keepDry, s.ID)
		default:
			if st, ok = w.moveStep(w.dryDays(in), s, in.hours(), in.TodayDate, false); !ok || !accept(st, uuid.Nil) {
				st = replaceStep(s, true, nil)
			}
		}
		steps = append(steps, st)
		w.apply(st)
	}

	kept, dropped := capSteps(steps, check)
	p := FixPlan{Steps: kept}
	for _, st := range dropped {
		p.Dropped = append(p.Dropped, st.Line)
	}
	if len(kept) == 0 {
		p.Note = droppedSentence(p.Dropped)
		return p
	}
	// When every step asks for a replacement and none is found, nothing is
	// applied and the summary is this note: the stops stay, and it says so,
	// and it names the steps the cap left out. The orchestrator keeps it.
	var names []string
	for _, st := range kept {
		if st.Replace == nil {
			return p
		}
		names = append(names, st.Changes[0].StopName)
	}
	p.Note = fmt.Sprintf(rainKeptNote, strings.Join(names, ", "))
	if len(p.Dropped) > 0 {
		p.Note += " " + droppedSentence(p.Dropped)
	}
	return p
}

// rainHours is today's 24 wet flags: the forecast's (none when it is
// unknown), with the hour of now and the next one wet, whatever it says.
func rainHours(in FixInput) []bool {
	wet := make([]bool, 24)
	copy(wet, in.WetHours)
	if h := in.NowMinute / 60; h >= 0 && h < 24 {
		wet[h] = true
		if h+1 < 24 {
			wet[h+1] = true
		}
	}
	return wet
}

// rainSlot is when s happens on today as the copy stands: its own start
// and length when timed (90 minutes when it has none), DaySlots' estimate
// when not. s is OPEN.
func (w *workingDays) rainSlot(in FixInput, s FixStop) Slot {
	if s.Start != nil {
		dur := defaultStopMinutes
		if s.Duration != nil {
			dur = max(int(*s.Duration), 1)
		}
		return Slot{StopID: s.ID, Start: int(*s.Start), End: int(*s.Start) + dur, Timed: true}
	}
	for _, sl := range DaySlots(w.days[w.today].Stops, in.DayStartMinute, in.NowMinute) {
		if sl.StopID == s.ID {
			return sl
		}
	}
	return Slot{StopID: s.ID}
}

// rainy reports whether any hour of sl is wet. Minutes past midnight are
// tomorrow's and are not read.
func rainy(wet []bool, sl Slot) bool {
	for h := max(sl.Start/60, 0); h < len(wet) && h*60 < sl.End; h++ {
		if wet[h] {
			return true
		}
	}
	return false
}

// inRain reports whether s is one a rain fix acts on: touchable, outdoor,
// not over yet, and in a wet hour.
func (w *workingDays) inRain(in FixInput, wet []bool, s FixStop) bool {
	if !s.touchable() || !IsOutdoor(s.Category) {
		return false
	}
	sl := w.rainSlot(in, s)
	return sl.End > in.NowMinute && rainy(wet, sl)
}

// staysDry reports whether, with st applied to a copy of w, none of the
// stops in ids that is still on today is in a wet hour. uuid.Nil is
// ignored.
func (w *workingDays) staysDry(in FixInput, wet []bool, st FixStep, ids []uuid.UUID) bool {
	trial := w.clone()
	trial.apply(st)
	for _, id := range ids {
		if s, ok := trial.todayStop(id); ok && id != uuid.Nil && rainy(wet, trial.rainSlot(in, s)) {
			return false
		}
	}
	return true
}

// rainSwap swaps outdoor stop s with the first touchable indoor stop of
// today, in day order, that is not over, has a wholly dry slot, is timed
// when s is and untimed when s is not, and is not already a partner. A
// candidate is refused when, after the swap, either stop is known shut at
// its new time, or accept refuses it (planRain's: a new overlap or order
// break among timed stops, or s, a stop swapped earlier or an outdoor stop
// dry at the start in a wet hour).
// It returns the step and the partner's id.
func (w *workingDays) rainSwap(in FixInput, wet []bool, s FixStop, partners map[uuid.UUID]bool, accept func(FixStep) bool) (FixStep, uuid.UUID, bool) {
	eval := in.hours()
	for _, p := range w.days[w.today].Stops {
		if p.ID == s.ID || partners[p.ID] || !p.touchable() || !IsIndoor(p.Category) || (p.Start == nil) != (s.Start == nil) {
			continue
		}
		if sl := w.rainSlot(in, p); sl.End <= in.NowMinute || rainy(wet, sl) {
			continue
		}
		st := w.swapStep(s, p)
		trial := w.clone()
		trial.apply(st)
		ns, _ := trial.todayStop(s.ID)
		np, _ := trial.todayStop(p.ID)
		if placecheck.KnownShut(eval(w.today, ns.checkStop())) || placecheck.KnownShut(eval(w.today, np.checkStop())) {
			continue
		}
		if !accept(st) {
			continue
		}
		return st, p.ID, true
	}
	return FixStep{}, uuid.Nil, false
}

// swapStep exchanges s and p on today: their list positions, and their
// starts when both are timed (each keeps its own duration). One step, two
// REORDERED changes. Every op is one EditStops accepts: both stops are
// OPEN, and only timed ones are retimed, to a start one of them already
// had. moveStop takes a stop out and then puts it in at the index, so the
// earlier stop going to the later one's index lands right after it, and the
// later one, now one place up, going to the earlier one's index takes its
// place: exactly the exchange.
func (w *workingDays) swapStep(s, p FixStop) FixStep {
	day := w.days[w.today]
	_, i := w.find(s.ID)
	_, j := w.find(p.ID)
	lo, hi := min(i, j), max(i, j)
	line := fmt.Sprintf(rainSwapLine, s.Name, p.Name)
	st := FixStep{
		Line: line,
		Changes: []FixChange{
			{Kind: FixReordered, StopID: s.ID, StopName: s.Name, FromStart: copyI32(s.Start), ToStart: copyI32(p.Start), Why: line},
			{Kind: FixReordered, StopID: p.ID, StopName: p.Name, FromStart: copyI32(p.Start), ToStart: copyI32(s.Start), Why: line},
		},
	}
	if s.Start != nil && p.Start != nil {
		st.Ops = append(st.Ops,
			StopOp{Kind: StopRetime, StopID: s.ID, Start: copyI32(p.Start)},
			StopOp{Kind: StopRetime, StopID: p.ID, Start: copyI32(s.Start)},
		)
	}
	st.Ops = append(st.Ops,
		StopOp{Kind: StopMoveOp, StopID: day.Stops[lo].ID, ToDayID: day.ID, ToIndex: hi},
		StopOp{Kind: StopMoveOp, StopID: day.Stops[hi].ID, ToDayID: day.ID, ToIndex: lo},
	)
	return st
}

// dryDays is the copy as placecheck reads it, with every day not known to
// be dry Fixed, so LaterDay only lands on a dry one. With no forecast for
// today (the weather call failed) no day is known dry, whatever DryDays
// says: nothing moves to a day nobody checked.
func (w *workingDays) dryDays(in FixInput) []placecheck.Day {
	days := w.checkDays()
	for i := range days {
		if in.WetHours == nil || !in.DryDays[i] {
			days[i].Fixed = true
		}
	}
	return days
}

// clone is a copy of w whose stops can be changed without touching w's.
func (w *workingDays) clone() *workingDays {
	days := make([]FixDayInfo, len(w.days))
	for i, d := range w.days {
		d.Stops = append([]FixStop(nil), d.Stops...)
		days[i] = d
	}
	return &workingDays{days: days, today: w.today}
}

// copyI32 is a fresh pointer to *v, or nil.
func copyI32(v *int32) *int32 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}
