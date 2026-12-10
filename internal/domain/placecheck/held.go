package placecheck

import (
	"context"
	"time"
)

// Held answers for a stop as if it were on a day, from verifications
// already stored. It never asks the map. Safe on a nil Planner: every
// answer is then the zero Check (hours unknown).
func (p *Planner) Held(ctx context.Context, days []Day) func(day int, s Stop) Check {
	if p == nil {
		return func(int, Stop) Check { return Check{} }
	}
	_, eval := p.plan(ctx, days, false)
	if eval == nil {
		return func(int, Stop) Check { return Check{} }
	}
	return eval
}

// KnownShut: the place was found, its hours read, they contradict the
// visit, and the day is not a holiday with uncertain hours.
func KnownShut(c Check) bool {
	return c.Status == StatusChecked && c.Hours == HoursShutThatDay && !c.HolidayHoursUnknown
}

// KnownOpen: found, not a holiday, and open for the whole visit (timed) or
// opening that day (untimed). The rule openDay already applies.
func KnownOpen(c Check, timed bool) bool {
	if c.Status != StatusChecked || c.Holiday != "" || c.HolidayHoursUnknown {
		return false
	}
	if timed {
		return c.Hours == HoursOpen
	}
	return c.Hours == HoursOpenThatDay
}

// LaterDay is the nearest day after today that s could move to from
// days[from]: dated after today, not Fixed, same City, and no overlap
// with a timed stop already on it. needOpen: the place must be KnownOpen
// there; otherwise only a day it is KnownShut on is refused. index is
// indexFor.
func LaterDay(days []Day, from int, s Stop, eval func(int, Stop) Check, today time.Time, needOpen bool) (to, index int, ok bool) {
	if from < 0 || from >= len(days) {
		return 0, 0, false
	}
	sp, timed := spanOf(s)
	for _, k := range nearestFirst(len(days), from) {
		d := days[k]
		if d.Date == nil || d.Fixed || !d.Date.After(today) || d.City != days[from].City {
			continue
		}
		on := eval(k, s)
		if needOpen && !KnownOpen(on, timed) || !needOpen && KnownShut(on) {
			continue
		}
		if timed && overlaps(sp, spansOf(d)) {
			continue
		}
		return k, indexFor(d, s), true
	}
	return 0, 0, false
}

// spansOf is the visits already timed on d.
func spansOf(d Day) []span {
	var out []span
	for _, s := range d.Stops {
		if sp, ok := spanOf(s); ok {
			out = append(out, sp)
		}
	}
	return out
}
