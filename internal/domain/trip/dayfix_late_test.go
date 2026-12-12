package trip

import (
	"fmt"
	"math"
	"regexp"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/placecheck"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip/routeorder"
)

// lateCloses is a place that shuts at closes[stop] on today (day 0), as
// placecheck answers for a visit at the stop's own start, so a planner that
// reads the old start gets the old answer. Every other day, and every other
// stop, is unknown.
func lateCloses(closes map[uuid.UUID]int) HoursFunc { return lateClosesOn(closes, false) }

// lateClosesEveryDay is lateCloses with the same hours on every day.
func lateClosesEveryDay(closes map[uuid.UUID]int) HoursFunc { return lateClosesOn(closes, true) }

func lateClosesOn(closes map[uuid.UUID]int, everyDay bool) HoursFunc {
	return func(day int, s placecheck.Stop) placecheck.Check {
		id, _ := uuid.Parse(s.POIID)
		shut, ok := closes[id]
		if !ok || day != 0 && !everyDay || s.StartMinute == nil {
			return placecheck.Check{}
		}
		start := int(*s.StartMinute)
		end := start
		if s.DurationMinutes != nil {
			end += int(*s.DurationMinutes)
		}
		c := placecheck.Check{Status: placecheck.StatusChecked, OpensMinute: 9 * 60, ClosesMinute: shut}
		switch {
		case start >= shut:
			c.Hours = placecheck.HoursShutByThen
		case end > shut:
			c.Hours = placecheck.HoursClosesEarly
		default:
			c.Hours = placecheck.HoursOpen
		}
		return c
	}
}

// lateStops are the stops most rows use: 10:00, 12:00 and 15:00, an hour each.
func lateStops() (a, b, c FixStop) {
	return fixTimed(fixStop("A", "Museum"), 600, 60),
		fixTimed(fixStop("B", "Museum"), 720, 60),
		fixTimed(fixStop("C", "Museum"), 900, 60)
}

// requireShift checks a step is the shift by late minutes of exactly the
// stops in want, in that order, to the starts given.
func requireShift(t *testing.T, st FixStep, late int, want []FixStop, to []int32) {
	t.Helper()
	requireShiftLine(t, st, fmt.Sprintf("Moved the rest of today %d min later.", late), want, to)
}

// requireShiftLine is requireShift with the step's line given.
func requireShiftLine(t *testing.T, st FixStep, line string, want []FixStop, to []int32) {
	t.Helper()
	assert.Equal(t, line, st.Line)
	require.Len(t, st.Ops, len(want))
	require.Len(t, st.Changes, len(want))
	for i, s := range want {
		assert.Equal(t, StopOp{Kind: StopRetime, StopID: s.ID, Start: dfI32(to[i])}, st.Ops[i])
		assert.Equal(t, FixChange{
			Kind: FixRetimed, StopID: s.ID, StopName: s.Name,
			FromStart: dfI32(*s.Start), ToStart: dfI32(to[i]), Why: line,
		}, st.Changes[i])
	}
	assert.Nil(t, st.Replace)
	assert.Nil(t, st.Else)
}

// requireShortened checks a step shortens s to dur minutes and nothing else.
func requireShortened(t *testing.T, st FixStep, s FixStop, dur int32) {
	t.Helper()
	line := fmt.Sprintf("Shortened %s to %d min.", s.Name, dur)
	assert.Equal(t, line, st.Line)
	assert.Equal(t, []StopOp{{Kind: StopRetime, StopID: s.ID, Duration: dfI32(dur)}}, st.Ops)
	assert.Equal(t, []FixChange{{
		Kind: FixRetimed, StopID: s.ID, StopName: s.Name,
		FromDuration: s.Duration, ToDuration: dfI32(dur), Why: line,
	}}, st.Changes)
}

// requireMoved checks a step moves s to days[to] at index. shiftedFrom is
// where the shift put s; when set, the step first gives s back its planned
// start (s's own), so it lands there at the time it was planned for.
func requireMoved(t *testing.T, st FixStep, s FixStop, days []FixDayInfo, to, index int, shiftedFrom *int32) {
	t.Helper()
	line := fmt.Sprintf("Moved %s to day %d.", s.Name, days[to].Number)
	assert.Equal(t, line, st.Line)
	want := FixChange{
		Kind: FixMovedDay, StopID: s.ID, StopName: s.Name,
		ToDayID: days[to].ID, ToDayNumber: days[to].Number, Why: line,
	}
	move := StopOp{Kind: StopMoveOp, StopID: s.ID, ToDayID: days[to].ID, ToIndex: index}
	ops := []StopOp{move}
	if shiftedFrom != nil {
		want.FromStart, want.ToStart = shiftedFrom, dfI32(*s.Start)
		ops = []StopOp{{Kind: StopRetime, StopID: s.ID, Start: dfI32(*s.Start)}, move}
	}
	assert.Equal(t, []FixChange{want}, st.Changes)
	assert.Equal(t, ops, st.Ops)
}

// lateInvariants hold for every Running late plan: at most 4 steps, the cap's
// check holds for them, a retime only ever names a touchable timed OPEN stop
// of today with a start EditStops accepts, and each change's Why is its
// step's line.
func lateInvariants(t *testing.T, in FixInput, p FixPlan) {
	t.Helper()
	assert.LessOrEqual(t, len(p.Steps), 4)
	assert.True(t, fixCheck(in)(p.Steps), "the day is consistent after the kept steps")
	today := map[uuid.UUID]FixStop{}
	for _, s := range in.Days[in.Today].Stops {
		today[s.ID] = s
	}
	for _, op := range fixOps(p) {
		if op.Kind != StopRetime {
			continue
		}
		s, ok := today[op.StopID]
		require.True(t, ok, "a retime names a stop of today")
		assert.True(t, s.touchable(), "a retime names a touchable stop")
		assert.NotNil(t, s.Start, "an untimed stop is never retimed")
		if op.Start != nil {
			assert.LessOrEqual(t, *op.Start, int32(1439))
		}
		if op.Duration != nil {
			assert.GreaterOrEqual(t, *op.Duration, int32(30))
		}
	}
	for _, st := range p.Steps {
		for _, c := range st.Changes {
			assert.Equal(t, st.Line, c.Why)
		}
	}
}

func TestRunningLate(t *testing.T) {
	tests := []struct {
		name string
		run  func(t *testing.T) (FixInput, FixPlan)
	}{
		{"late with no position shifts every timed stop", func(t *testing.T) (FixInput, FixPlan) {
			a, b, c := lateStops()
			in := fixIn(FixRunningLate, 0, fixDay(a, b, c))
			in.NowMinute = 10*60 + 25
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 1)
			requireShift(t, p.Steps[0], 25, []FixStop{a, b, c}, []int32{625, 745, 925})
			assert.Equal(t, "Moved the rest of today 25 min later.", FixSummary(p, p.Steps))
			assert.Empty(t, p.Dropped)
			return in, p
		}},
		{"on time", func(t *testing.T) (FixInput, FixPlan) {
			a, b, c := lateStops()
			in := fixIn(FixRunningLate, 0, fixDay(a, b, c))
			in.NowMinute = 10*60 + 4
			p := PlanDayFix(in)
			assert.Empty(t, p.Steps)
			assert.Equal(t, "You're on time. Nothing to fix.", p.Note)
			assert.Equal(t, "You're on time. Nothing to fix.", FixSummary(p, nil))
			return in, p
		}},
		{"walking time to the first stop is added", func(t *testing.T) (FixInput, FixPlan) {
			a, b, c := lateStops()
			a = fixAt(a, 0)
			// 650 m due north of A: 650 × 1.3 / 1.3 m/s is 10.8 min, so 11.
			pos := routeorder.Position{Lat: *a.Lat + 650/(6371000*math.Pi/180), Lon: *a.Lon}
			require.InDelta(t, 650, routeorder.HaversineM(pos, routeorder.Position{Lat: *a.Lat, Lon: *a.Lon}), 1)
			in := fixIn(FixRunningLate, 0, fixDay(a, b, c))
			in.NowMinute = 10*60 + 22
			in.Position = &pos
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 1)
			// L is 35, but the line names no minutes: they hold the walk (R12b).
			requireShiftLine(t, p.Steps[0], "Moved the rest of today later.", []FixStop{a, b, c}, []int32{635, 755, 935})
			return in, p
		}},
		{"no timed stops", func(t *testing.T) (FixInput, FixPlan) {
			in := fixIn(FixRunningLate, 0, fixDay(fixStop("A", "Museum"), fixStop("B", "Museum")))
			in.NowMinute = 15 * 60
			p := PlanDayFix(in)
			assert.Empty(t, p.Steps)
			assert.Equal(t, "No timed stops left today. Nothing to fix.", p.Note)
			return in, p
		}},
		{"a done first stop does not count", func(t *testing.T) (FixInput, FixPlan) {
			a, b, c := lateStops()
			a.Status = StopStatusDone
			in := fixIn(FixRunningLate, 0, fixDay(a, b, c))
			in.NowMinute = 12*60 + 25
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 1)
			requireShift(t, p.Steps[0], 25, []FixStop{b, c}, []int32{745, 925})
			return in, p
		}},
		{"a locked stop is not shifted, and the stop before it is shortened", func(t *testing.T) (FixInput, FixPlan) {
			a, b, c := lateStops()
			b.Locked = true
			in := fixIn(FixRunningLate, 0, fixDay(a, b, c), fixDay())
			in.NowMinute = 11*60 + 30
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 2)
			requireShift(t, p.Steps[0], 90, []FixStop{a, c}, []int32{690, 990})
			requireShortened(t, p.Steps[1], a, 30)
			assert.NotContains(t, fixTouched(p), b.ID)
			assert.Equal(t, "Moved the rest of today 90 min later. Shortened A to 30 min.", FixSummary(p, p.Steps))
			return in, p
		}},
		{"a booked stop is an obstacle too", func(t *testing.T) (FixInput, FixPlan) {
			a, b, c := lateStops()
			b.Pinned = true
			in := fixIn(FixRunningLate, 0, fixDay(a, b, c), fixDay())
			in.NowMinute = 11*60 + 30
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 2)
			requireShift(t, p.Steps[0], 90, []FixStop{a, c}, []int32{690, 990})
			requireShortened(t, p.Steps[1], a, 30)
			assert.NotContains(t, fixTouched(p), b.ID)
			return in, p
		}},
		{"a timed stop with no duration counts as 90 min", func(t *testing.T) (FixInput, FixPlan) {
			// N at 10:00 with no duration takes 10:00-11:30. An hour late it
			// runs 11:00-12:30 into locked LK at 12:00: shortened to 60.
			n := fixStop("N", "Museum")
			n.Start = dfI32(600)
			lk := fixTimed(fixStop("LK", "Museum"), 720, 30)
			lk.Locked = true
			in := fixIn(FixRunningLate, 0, fixDay(n, lk))
			in.NowMinute = 11 * 60
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 2)
			requireShift(t, p.Steps[0], 60, []FixStop{n}, []int32{660})
			requireShortened(t, p.Steps[1], n, 60)
			assert.Nil(t, p.Steps[1].Changes[0].FromDuration)
			return in, p
		}},
		{"a move lands at the planned start, judged by that day's hours there", func(t *testing.T) (FixInput, FixPlan) {
			// M closes at 18:00 every day. 90 min late it would start at 18:30,
			// shut on every day; at its planned 17:00 day 2 has it open.
			a := fixTimed(fixStop("A", "Museum"), 600, 60)
			m := fixTimed(fixStop("M", "Museum"), 17*60, 60)
			days := []FixDayInfo{fixDay(a, m), fixDay()}
			in := fixIn(FixRunningLate, 0, days...)
			in.NowMinute = 11*60 + 30
			in.Hours = lateClosesEveryDay(map[uuid.UUID]int{m.ID: 18 * 60})
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 2)
			requireShift(t, p.Steps[0], 90, []FixStop{a, m}, []int32{690, 1110})
			requireMoved(t, p.Steps[1], m, days, 1, 0, dfI32(1110))

			w := newWorkingDays(in)
			for _, st := range p.Steps {
				w.apply(st)
			}
			require.Len(t, w.days[1].Stops, 1)
			assert.Equal(t, int32(17*60), *w.days[1].Stops[0].Start, "on day 2 at its planned start")
			return in, p
		}},
		{"a midnight overrun moves to a day free at the planned start", func(t *testing.T) (FixInput, FixPlan) {
			// Z 22:00-23:30, 110 min late: 23:50, too little left before
			// midnight. Day 2's Y at 23:40 would overlap the late time, not
			// the planned one.
			a := fixTimed(fixStop("A", "Museum"), 600, 60)
			z := fixTimed(fixStop("Z", "Bar"), 22*60, 90)
			y := fixTimed(fixStop("Y", "Bar"), 23*60+40, 15)
			days := []FixDayInfo{fixDay(a, z), fixDay(y)}
			in := fixIn(FixRunningLate, 0, days...)
			in.NowMinute = 11*60 + 50
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 2)
			requireShift(t, p.Steps[0], 110, []FixStop{a, z}, []int32{710, 1430})
			requireMoved(t, p.Steps[1], z, days, 1, 0, dfI32(1430))
			assert.NotContains(t, fixTouched(p), y.ID)
			return in, p
		}},
		{"a closing time or midnight overrun the stop already had is left alone", func(t *testing.T) (FixInput, FixPlan) {
			// C 15:00-16:00 already closes early at 15:50; Late 23:00 for 90
			// already runs past midnight. The shift made neither.
			a, _, c := lateStops()
			late := fixTimed(fixStop("Late", "Bar"), 23*60, 90)
			in := fixIn(FixRunningLate, 0, fixDay(a, c, late), fixDay())
			in.NowMinute = 10*60 + 25
			in.Hours = lateCloses(map[uuid.UUID]int{c.ID: 15*60 + 50})
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 1)
			requireShift(t, p.Steps[0], 25, []FixStop{a, c, late}, []int32{625, 925, 1405})
			return in, p
		}},
		{"stops left out of the shift come after locked-stop fixes", func(t *testing.T) (FixInput, FixPlan) {
			// A and B each run into a locked stop once 45 min late; Z1 and Z2
			// would start past 23:59. Fixing A and B is what makes the day
			// consistent, so the cap keeps them and drops Z2's skip.
			a := fixTimed(fixStop("A", "Museum"), 600, 60)
			la := fixTimed(fixStop("LA", "Museum"), 690, 30)
			b := fixTimed(fixStop("B", "Museum"), 800, 60)
			lb := fixTimed(fixStop("LB", "Museum"), 890, 30)
			la.Locked, lb.Locked = true, true
			z1 := fixTimed(fixStop("Z1", "Bar"), 1400, 15)
			z2 := fixTimed(fixStop("Z2", "Bar"), 1420, 15)
			in := fixIn(FixRunningLate, 0, fixDay(a, la, b, lb, z1, z2))
			in.NowMinute = 10*60 + 45
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 4)
			requireShift(t, p.Steps[0], 45, []FixStop{a, b}, []int32{645, 845})
			requireShortened(t, p.Steps[1], a, 45)
			requireShortened(t, p.Steps[2], b, 45)
			assert.Equal(t, skipStep(z1), p.Steps[3])
			assert.Equal(t, []string{"Skipped Z2."}, p.Dropped)
			return in, p
		}},
		{"too little left to shorten: moved, hours unknown there", func(t *testing.T) (FixInput, FixPlan) {
			a, b, c := lateStops()
			b.Locked = true
			days := []FixDayInfo{fixDay(a, b, c), fixDay(), fixDay()}
			in := fixIn(FixRunningLate, 0, days...)
			in.NowMinute = 11*60 + 50
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 2)
			requireShift(t, p.Steps[0], 110, []FixStop{a, c}, []int32{710, 1010})
			requireMoved(t, p.Steps[1], a, days, 1, 0, dfI32(710))
			assert.NotContains(t, fixTouched(p), b.ID)
			return in, p
		}},
		{"too little left to shorten and no usable later day: skipped", func(t *testing.T) (FixInput, FixPlan) {
			a, b, c := lateStops()
			b.Locked = true
			days := []FixDayInfo{fixDay(a, b, c), fixDay()}
			days[1].Travel = true
			in := fixIn(FixRunningLate, 0, days...)
			in.NowMinute = 11*60 + 50
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 2)
			requireShift(t, p.Steps[0], 110, []FixStop{a, c}, []int32{710, 1010})
			assert.Equal(t, skipStep(a), p.Steps[1])
			return in, p
		}},
		{"shifted past a locked stop it no longer overlaps: moved", func(t *testing.T) (FixInput, FixPlan) {
			// A at 10:00 for 30 min, locked B at 10:40 for 30 min. 90 min late,
			// A starts at 11:30, after B: no overlap, but out of start order.
			a := fixTimed(fixStop("A", "Museum"), 600, 30)
			b := fixTimed(fixStop("B", "Museum"), 640, 30)
			b.Locked = true
			days := []FixDayInfo{fixDay(a, b), fixDay()}
			in := fixIn(FixRunningLate, 0, days...)
			in.NowMinute = 11*60 + 30
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 2)
			requireShift(t, p.Steps[0], 90, []FixStop{a}, []int32{690})
			requireMoved(t, p.Steps[1], a, days, 1, 0, dfI32(690))
			return in, p
		}},
		{"closes early at its new time: shortened", func(t *testing.T) (FixInput, FixPlan) {
			a, b, c := lateStops()
			in := fixIn(FixRunningLate, 0, fixDay(a, b, c))
			in.NowMinute = 10*60 + 25
			in.Hours = lateCloses(map[uuid.UUID]int{c.ID: 16 * 60})
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 2)
			requireShift(t, p.Steps[0], 25, []FixStop{a, b, c}, []int32{625, 745, 925})
			requireShortened(t, p.Steps[1], c, 35)
			return in, p
		}},
		{"runs past midnight: shortened", func(t *testing.T) (FixInput, FixPlan) {
			a := fixTimed(fixStop("A", "Museum"), 600, 60)
			late := fixTimed(fixStop("Late", "Bar"), 23*60, 60)
			in := fixIn(FixRunningLate, 0, fixDay(a, late))
			in.NowMinute = 10*60 + 25
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 2)
			requireShift(t, p.Steps[0], 25, []FixStop{a, late}, []int32{625, 1405})
			requireShortened(t, p.Steps[1], late, 35)
			return in, p
		}},
		{"a short stop that still ends by midnight is only shifted", func(t *testing.T) (FixInput, FixPlan) {
			// 23:10 for 20 min, 25 min late: 23:35 to 23:55. Its estimated slot
			// (30 min at least) would run past midnight; the stop does not.
			a := fixTimed(fixStop("A", "Museum"), 600, 60)
			late := fixTimed(fixStop("Late", "Bar"), 23*60+10, 20)
			in := fixIn(FixRunningLate, 0, fixDay(a, late), fixDay())
			in.NowMinute = 10*60 + 25
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 1)
			requireShift(t, p.Steps[0], 25, []FixStop{a, late}, []int32{625, 1415})
			return in, p
		}},
		{"a stop run into a locked one is fixed before hours-only follow-ups", func(t *testing.T) (FixInput, FixPlan) {
			// H1-H3 each close 10 min after their old end, so they close early
			// once shifted; T4 runs into locked LK. Only T4's fix is needed for
			// a consistent day, so it comes first and H3's is what the cap drops.
			var stops, hs []FixStop
			closes := map[uuid.UUID]int{}
			for i, name := range []string{"H1", "H2", "H3"} {
				h := fixTimed(fixStop(name, "Museum"), int32(600+120*i), 60)
				closes[h.ID] = 600 + 120*i + 70
				stops, hs = append(stops, h), append(hs, h)
			}
			t4 := fixTimed(fixStop("T4", "Museum"), 960, 60)
			lk := fixTimed(fixStop("LK", "Museum"), 1030, 30)
			lk.Locked = true
			stops = append(stops, t4, lk)
			in := fixIn(FixRunningLate, 0, fixDay(stops...))
			in.NowMinute = 10*60 + 25
			in.Hours = lateCloses(closes)
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 4)
			requireShift(t, p.Steps[0], 25, []FixStop{hs[0], hs[1], hs[2], t4}, []int32{625, 745, 865, 985})
			requireShortened(t, p.Steps[1], t4, 45)
			requireShortened(t, p.Steps[2], hs[0], 45)
			requireShortened(t, p.Steps[3], hs[1], 45)
			assert.Equal(t, []string{"Shortened H3 to 45 min."}, p.Dropped)
			return in, p
		}},
		{"shut by its new start: moved", func(t *testing.T) (FixInput, FixPlan) {
			a, b, c := lateStops()
			days := []FixDayInfo{fixDay(a, b, c), fixDay()}
			in := fixIn(FixRunningLate, 0, days...)
			in.NowMinute = 10*60 + 25
			in.Hours = lateCloses(map[uuid.UUID]int{c.ID: 15*60 + 10})
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 2)
			requireShift(t, p.Steps[0], 25, []FixStop{a, b, c}, []int32{625, 745, 925})
			requireMoved(t, p.Steps[1], c, days, 1, 0, dfI32(925))
			return in, p
		}},
		{"shut by its new start, nowhere to move: skipped", func(t *testing.T) (FixInput, FixPlan) {
			a, b, c := lateStops()
			in := fixIn(FixRunningLate, 0, fixDay(a, b, c))
			in.NowMinute = 10*60 + 25
			in.Hours = lateCloses(map[uuid.UUID]int{c.ID: 15*60 + 10})
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 2)
			requireShift(t, p.Steps[0], 25, []FixStop{a, b, c}, []int32{625, 745, 925})
			assert.Equal(t, skipStep(c), p.Steps[1])
			return in, p
		}},
		{"unknown hours: shifted only", func(t *testing.T) (FixInput, FixPlan) {
			a, b, c := lateStops()
			holiday := placecheck.Check{
				Status: placecheck.StatusChecked, Hours: placecheck.HoursClosesEarly, ClosesMinute: 930,
				Holiday: "Natal", HolidayHoursUnknown: true,
			}
			for _, hours := range []HoursFunc{nil, fixHours(nil), fixHours(map[uuid.UUID]placecheck.Check{
				a.ID: {Status: placecheck.StatusNotFound, Hours: placecheck.HoursShutThatDay},
				b.ID: {Status: placecheck.StatusChecked, Hours: placecheck.HoursShutByThen, HolidayHoursUnknown: true},
				c.ID: holiday,
			})} {
				in := fixIn(FixRunningLate, 0, fixDay(a, b, c), fixDay())
				in.NowMinute = 10*60 + 25
				in.Hours = hours
				p := PlanDayFix(in)
				require.Len(t, p.Steps, 1)
				requireShift(t, p.Steps[0], 25, []FixStop{a, b, c}, []int32{625, 745, 925})
				lateInvariants(t, in, p)
			}
			in := fixIn(FixRunningLate, 0, fixDay(a, b, c))
			in.NowMinute = 10*60 + 25
			return in, PlanDayFix(in)
		}},
		{"a stop pushed past midnight is left out of the shift and moved", func(t *testing.T) (FixInput, FixPlan) {
			a := fixTimed(fixStop("A", "Museum"), 600, 60)
			z := fixTimed(fixStop("Z", "Bar"), 23*60+30, 20)
			days := []FixDayInfo{fixDay(a, z), fixDay()}
			in := fixIn(FixRunningLate, 0, days...)
			in.NowMinute = 10*60 + 45
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 2)
			requireShift(t, p.Steps[0], 45, []FixStop{a}, []int32{645})
			requireMoved(t, p.Steps[1], z, days, 1, 0, nil)
			assert.Equal(t, int32(23*60+30), *in.Days[0].Stops[1].Start, "the input is not changed")
			return in, p
		}},
		{"a stop pushed past midnight with nowhere to move is skipped", func(t *testing.T) (FixInput, FixPlan) {
			a := fixTimed(fixStop("A", "Museum"), 600, 60)
			z := fixTimed(fixStop("Z", "Bar"), 23*60+30, 20)
			in := fixIn(FixRunningLate, 0, fixDay(a, z))
			in.NowMinute = 10*60 + 45
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 2)
			requireShift(t, p.Steps[0], 45, []FixStop{a}, []int32{645})
			assert.Equal(t, skipStep(z), p.Steps[1])
			return in, p
		}},
		{"a mixed day: untimed stops get no time", func(t *testing.T) (FixInput, FixPlan) {
			a, b, c := lateStops()
			u1, u2 := fixStop("U1", "Park"), fixStop("U2", "Park")
			in := fixIn(FixRunningLate, 0, fixDay(a, u1, b, u2, c))
			in.NowMinute = 10*60 + 25
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 1)
			requireShift(t, p.Steps[0], 25, []FixStop{a, b, c}, []int32{625, 745, 925})
			for _, id := range fixTouched(p) {
				assert.NotEqual(t, u1.ID, id)
				assert.NotEqual(t, u2.ID, id)
			}
			return in, p
		}},
		{"nothing touchable to shift", func(t *testing.T) (FixInput, FixPlan) {
			a, _, _ := lateStops()
			a.Locked = true
			in := fixIn(FixRunningLate, 0, fixDay(a, fixStop("U", "Park")))
			in.NowMinute = 10*60 + 25
			p := PlanDayFix(in)
			assert.Empty(t, p.Steps)
			assert.Equal(t, "Nothing left today that can be moved.", p.Note)
			return in, p
		}},
		{"five follow-ups: four steps, the rest dropped", func(t *testing.T) (FixInput, FixPlan) {
			var stops []FixStop
			shut := map[uuid.UUID]placecheck.Check{}
			for i, name := range []string{"S1", "S2", "S3", "S4", "S5"} {
				s := fixTimed(fixStop(name, "Museum"), int32(600+90*i), 60)
				shut[s.ID] = fixChecked(placecheck.HoursShutThatDay)
				stops = append(stops, s)
			}
			in := fixIn(FixRunningLate, 0, fixDay(stops...), fixDay())
			in.NowMinute = 10*60 + 25
			in.Hours = fixHours(shut) // shut on every day: nowhere to move
			p := PlanDayFix(in)
			require.Len(t, p.Steps, 4)
			requireShift(t, p.Steps[0], 25, stops, []int32{625, 715, 805, 895, 985})
			for i := 1; i < 4; i++ {
				assert.Equal(t, skipStep(stops[i-1]), p.Steps[i])
			}
			assert.Equal(t, []string{"Skipped S4.", "Skipped S5."}, p.Dropped)
			assert.Equal(t,
				"Moved the rest of today 25 min later. Skipped S1. Skipped S2. Skipped S3. "+
					"Not done, to keep the changes few: Skipped S4; Skipped S5.",
				FixSummary(p, p.Steps))
			return in, p
		}},
		{"a shift that cannot be made consistent in four steps: no steps", func(t *testing.T) (FixInput, FixPlan) {
			// Five stops, each followed by a locked one it runs into once shifted.
			var stops []FixStop
			for i, name := range []string{"T1", "T2", "T3", "T4", "T5"} {
				s := fixTimed(fixStop(name, "Museum"), int32(600+120*i), 60)
				lock := fixTimed(fixStop("L"+name, "Museum"), int32(675+120*i), 30)
				lock.Locked = true
				stops = append(stops, s, lock)
			}
			in := fixIn(FixRunningLate, 0, fixDay(stops...), fixDay())
			in.NowMinute = 10*60 + 30
			p := PlanDayFix(in)
			assert.Empty(t, p.Steps, "never half a shift")
			assert.Equal(t, []string{
				"Moved the rest of today 30 min later.",
				"Shortened T1 to 45 min.", "Shortened T2 to 45 min.", "Shortened T3 to 45 min.",
				"Shortened T4 to 45 min.", "Shortened T5 to 45 min.",
			}, p.Dropped)
			assert.Equal(t,
				"Not done, to keep the changes few: Moved the rest of today 30 min later; "+
					"Shortened T1 to 45 min; Shortened T2 to 45 min; Shortened T3 to 45 min; "+
					"Shortened T4 to 45 min; Shortened T5 to 45 min.",
				FixSummary(p, nil))
			return in, p
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in, p := tt.run(t)
			lateInvariants(t, in, p)
		})
	}
}

// R12b: with a walk from the position in L, no stored wording (the summary,
// each Why) carries minutes, since they would be built from the position.
func TestRunningLateWordingHoldsNoWalk(t *testing.T) {
	a := fixAt(fixTimed(fixStop("A", "Museum"), 600, 60), 0)
	b := fixTimed(fixStop("B", "Museum"), 720, 60)
	lunch := fixTimed(fixStop("Lunch", "Restaurant"), 810, 60)
	lunch.Locked = true
	// 650 m due north of A: an 11-minute walk on top of 24 minutes late.
	pos := routeorder.Position{Lat: *a.Lat + 650/(6371000*math.Pi/180), Lon: *a.Lon}

	in := fixIn(FixRunningLate, 0, fixDay(a, b, lunch))
	in.NowMinute = 10*60 + 24
	in.Position = &pos
	p := PlanDayFix(in)
	require.Len(t, p.Steps, 2, "the shift, then B shortened before the locked lunch")
	require.Equal(t, int32(635), *p.Steps[0].Ops[0].Start, "L is still 35 in the times")
	require.Equal(t, int32(55), *p.Steps[1].Ops[0].Duration)
	summary := FixSummary(p, p.Steps)
	assert.Equal(t, "Moved the rest of today later. Shortened B.", summary)
	digit := regexp.MustCompile(`[0-9]`)
	texts := []string{summary}
	for _, st := range p.Steps {
		for _, c := range st.Changes {
			texts = append(texts, c.Why)
		}
	}
	for _, x := range texts {
		assert.NotContains(t, x, "min", x)
		assert.False(t, digit.MatchString(x), x)
	}

	// The same lateness with no position keeps its minutes.
	in = fixIn(FixRunningLate, 0, fixDay(a, b, lunch))
	in.NowMinute = 10*60 + 35
	p = PlanDayFix(in)
	assert.Equal(t, "Moved the rest of today 35 min later. Shortened B to 55 min.", FixSummary(p, p.Steps))

	// A position at the stop walks 0 minutes: the minutes stay.
	at := routeorder.Position{Lat: *a.Lat, Lon: *a.Lon}
	in = fixIn(FixRunningLate, 0, fixDay(a, b, lunch))
	in.NowMinute = 10*60 + 35
	in.Position = &at
	p = PlanDayFix(in)
	assert.Equal(t, "Moved the rest of today 35 min later. Shortened B to 55 min.", FixSummary(p, p.Steps))
}

// R-F1: a position more than maxWalkMinutes from today's first OPEN timed
// stop is stale or a default (a web client with no geolocation sends a
// city centre): the plan is the one with no position, for every reason
// that reads one.
func TestAFarPositionIsNoPosition(t *testing.T) {
	// Porto, about 275 km north of the Lisbon stops.
	porto := routeorder.Position{Lat: 41.15, Lon: -8.61}
	a := fixAt(fixTimed(fixStop("A", "Museum"), 600, 60), 0)
	b := fixAt(fixTimed(fixStop("B", "Museum"), 720, 60), 1)
	c := fixAt(fixTimed(fixStop("C", "Museum"), 900, 60), 3)
	far := fixStop("Far", "Museum")
	farLat, farLon := 38.9, -9.15
	far.Lat, far.Lon = &farLat, &farLon
	ua, ub, uc := fixAt(fixStop("A", "Museum"), 0), fixAt(fixStop("B", "Museum"), 1), fixAt(fixStop("C", "Museum"), 2)

	cases := map[string]func() FixInput{
		"running late": func() FixInput {
			in := fixIn(FixRunningLate, 0, fixDay(a, b, c), fixDay())
			in.NowMinute = 10*60 + 20
			return in
		},
		"cut one, timed": func() FixInput { return fixIn(FixCutOne, 0, fixDay(a, b, c, far)) },
		"cut one, untimed": func() FixInput {
			return fixIn(FixCutOne, 0, fixDay(ua, ub, uc))
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			want := PlanDayFix(build())
			in := build()
			in.Position = &porto
			assert.Nil(t, in.UsablePosition())
			assert.Equal(t, want, PlanDayFix(in))
		})
	}
	t.Run("running late keeps its minutes", func(t *testing.T) {
		in := fixIn(FixRunningLate, 0, fixDay(a, b, c), fixDay())
		in.NowMinute = 10*60 + 20
		in.Position = &porto
		assert.Equal(t, "Moved the rest of today 20 min later.", PlanDayFix(in).Steps[0].Line)
	})
}

// R-F1: the bound is maxWalkMinutes of walking to the first OPEN timed stop.
func TestThePositionBoundIsAnHoursWalk(t *testing.T) {
	a := fixAt(fixTimed(fixStop("A", "Museum"), 600, 60), 0)
	b := fixAt(fixTimed(fixStop("B", "Museum"), 720, 60), 1)
	// metres due north of A: a walk of metres*walkDetourFactor/walkSpeedMPS s.
	north := func(metres float64) *routeorder.Position {
		return &routeorder.Position{Lat: *a.Lat + metres/(6371000*math.Pi/180), Lon: *a.Lon}
	}
	perMinute := 60 * walkSpeedMPS / walkDetourFactor

	in := fixIn(FixRunningLate, 0, fixDay(a, b))
	in.NowMinute = 10 * 60
	in.Position = north(perMinute*maxWalkMinutes - 5)
	require.NotNil(t, in.UsablePosition(), "an hour's walk is believed")
	p := PlanDayFix(in)
	require.Len(t, p.Steps, 1)
	assert.Equal(t, "Moved the rest of today later.", p.Steps[0].Line, "the walk is in L")
	assert.Equal(t, int32(660), *p.Steps[0].Ops[0].Start)

	in.Position = north(perMinute*maxWalkMinutes + 60)
	assert.Nil(t, in.UsablePosition(), "past an hour it is not")
	assert.Equal(t, FixPlan{Note: onTimeNote}, PlanDayFix(in), "no walk: on time")

	// A done first stop does not count: the walk is to the first OPEN one.
	done := a
	done.Status = StopStatusDone
	in = fixIn(FixRunningLate, 0, fixDay(done, b))
	in.Position = &routeorder.Position{Lat: *b.Lat, Lon: *b.Lon}
	assert.NotNil(t, in.UsablePosition())
}

// R-F4 (provisional): more than maxLateMinutes behind is most likely stops
// left unticked, so the day is not shifted: the traveller is asked to tick
// off what is done. Nothing changes, so nothing is charged.
func TestRunningLateMoreThanTwoHoursIsANote(t *testing.T) {
	a, b, c := lateStops()
	in := fixIn(FixRunningLate, 0, fixDay(a, b, c), fixDay())
	in.NowMinute = 12 * 60 // L = 120
	p := PlanDayFix(in)
	require.Len(t, p.Steps, 1)
	requireShift(t, p.Steps[0], 120, []FixStop{a, b, c}, []int32{720, 840, 1020})
	lateInvariants(t, in, p)

	in = fixIn(FixRunningLate, 0, fixDay(a, b, c), fixDay())
	in.NowMinute = 12*60 + 5 // L = 125
	assert.Equal(t, FixPlan{Note: "That's more than two hours behind. Tick off what you've done, then try again."}, PlanDayFix(in))
	assert.Equal(t, "That's more than two hours behind. Tick off what you've done, then try again.", FixSummary(PlanDayFix(in), nil))
}
