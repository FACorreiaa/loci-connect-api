package trip

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/placecheck"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip/routeorder"
)

// fixTestDate is "today" in every fix test, in the city, at UTC midnight.
var fixTestDate = time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

// fixStop is a touchable OPEN stop. Its POIID is its own id, so a test's
// hours can find it.
func fixStop(name, category string) FixStop {
	id := uuid.New()
	return FixStop{ID: id, POIID: id.String(), Name: name, Category: category}
}

func fixTimed(s FixStop, start, dur int32) FixStop {
	s.Start, s.Duration = &start, &dur
	return s
}

// fixAt places a stop on the 38.7° parallel, x hundredths of a degree east.
func fixAt(s FixStop, x float64) FixStop {
	lat, lon := 38.7, -9.15+x/100
	s.Lat, s.Lon = &lat, &lon
	return s
}

func fixDay(stops ...FixStop) FixDayInfo {
	return FixDayInfo{ID: uuid.New(), City: "Lisbon", Stops: stops}
}

// fixIn numbers the days from 1 and dates each one relative to today.
func fixIn(reason FixReason, today int, days ...FixDayInfo) FixInput {
	for i := range days {
		days[i].Number = int32(i + 1)
		d := fixTestDate.AddDate(0, 0, i-today)
		days[i].Date = &d
	}
	return FixInput{Reason: reason, Days: days, Today: today, NowMinute: 9 * 60, TodayDate: fixTestDate}
}

func fixChecked(h placecheck.Hours) placecheck.Check {
	return placecheck.Check{Status: placecheck.StatusChecked, Hours: h}
}

// fixHours answers from m by stop, the same on every day; anything else is
// unknown.
func fixHours(m map[uuid.UUID]placecheck.Check) HoursFunc {
	return func(_ int, s placecheck.Stop) placecheck.Check {
		id, _ := uuid.Parse(s.POIID)
		return m[id]
	}
}

// fixHoursByDay answers from m[day][stop].
func fixHoursByDay(m map[int]map[uuid.UUID]placecheck.Check) HoursFunc {
	return func(day int, s placecheck.Stop) placecheck.Check {
		id, _ := uuid.Parse(s.POIID)
		return m[day][id]
	}
}

// fixOpen is known open for the visit, timed or not.
func fixOpen(s FixStop) placecheck.Check {
	if s.Start != nil {
		return fixChecked(placecheck.HoursOpen)
	}
	return fixChecked(placecheck.HoursOpenThatDay)
}

// fixTouched is every stop a plan names: in ops, changes, Else steps and
// replacement needs.
func fixTouched(p FixPlan) []uuid.UUID {
	var out []uuid.UUID
	var walk func(st *FixStep)
	walk = func(st *FixStep) {
		if st == nil {
			return
		}
		for _, op := range st.Ops {
			out = append(out, op.StopID)
		}
		for _, c := range st.Changes {
			out = append(out, c.StopID)
		}
		if st.Replace != nil {
			out = append(out, st.Replace.StopID)
		}
		walk(st.Else)
	}
	for i := range p.Steps {
		walk(&p.Steps[i])
	}
	return out
}

// fixOps is every op of a plan, Else steps included.
func fixOps(p FixPlan) []StopOp {
	var out []StopOp
	for _, st := range p.Steps {
		out = append(out, st.Ops...)
		for e := st.Else; e != nil; e = e.Else {
			out = append(out, e.Ops...)
		}
	}
	return out
}

func requireSkipOf(t *testing.T, p FixPlan, s FixStop) {
	t.Helper()
	require.Len(t, p.Steps, 1)
	st := p.Steps[0]
	line := "Skipped " + s.Name + "."
	assert.Equal(t, line, st.Line)
	assert.Equal(t, []StopOp{{Kind: StopSkip, StopID: s.ID}}, st.Ops)
	assert.Equal(t, []FixChange{{Kind: FixSkipped, StopID: s.ID, StopName: s.Name, Why: line}}, st.Changes)
	assert.Nil(t, st.Replace)
	assert.Nil(t, st.Else)
}

func TestNeverTouched(t *testing.T) {
	target := fixAt(fixTimed(fixStop("Jardim", "Park"), 600, 60), 0)
	booked := fixAt(fixTimed(fixStop("Booked", "Museum"), 720, 60), 1)
	booked.Pinned = true
	locked := fixAt(fixTimed(fixStop("Locked", "Museum"), 840, 60), 2)
	locked.Locked = true
	done := fixAt(fixTimed(fixStop("Done", "Museum"), 480, 60), 3)
	done.Status = StopStatusDone
	skipped := fixAt(fixStop("Skipped", "Museum"), 50)
	skipped.Status = StopStatusSkipped
	elsewhere := fixAt(fixTimed(fixStop("Elsewhere", "Park"), 600, 60), 4)

	shut := map[uuid.UUID]placecheck.Check{}
	for _, s := range []FixStop{target, booked, locked, done, skipped, elsewhere} {
		shut[s.ID] = fixChecked(placecheck.HoursShutThatDay)
	}
	wet := make([]bool, 24)
	for h := range wet {
		wet[h] = true
	}
	pos := routeorder.Position{Lat: 38.7, Lon: -9.15}

	type row struct {
		name   string
		reason FixReason
		stopID uuid.UUID
		hours  HoursFunc
	}
	var rows []row
	for _, h := range []struct {
		name  string
		hours HoursFunc
	}{{"no hours", nil}, {"all known shut", fixHours(shut)}} {
		rows = append(rows,
			row{"running late, " + h.name, FixRunningLate, uuid.Nil, h.hours},
			row{"raining, " + h.name, FixRaining, uuid.Nil, h.hours},
			row{"cut one, " + h.name, FixCutOne, uuid.Nil, h.hours},
			row{"closed, " + h.name, FixClosed, target.ID, h.hours},
		)
		for _, s := range []FixStop{booked, locked, done, skipped, elsewhere} {
			rows = append(rows, row{"closed names " + s.Name + ", " + h.name, FixClosed, s.ID, h.hours})
		}
	}

	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			in := fixIn(r.reason, 0,
				fixDay(done, target, booked, skipped, locked),
				fixDay(elsewhere),
			)
			in.StopID, in.Hours = r.stopID, r.hours
			in.NowMinute = 10*60 + 30
			in.WetHours = wet
			if r.reason == FixRaining {
				// Only the tapped hour and the next are wet, so Booked
				// (12:00) and Locked (14:00) sit in dry hours: only their
				// being untouchable keeps them from being Jardim's partner.
				in.WetHours = make([]bool, 24)
			}
			in.DryDays = map[int]bool{1: true}
			in.Position = &pos

			p := PlanDayFix(in)
			for _, id := range fixTouched(p) {
				assert.Equal(t, target.ID, id, "only the touchable stop of today may be named")
			}
			if r.reason == FixClosed && r.stopID != target.ID {
				assert.Empty(t, p.Steps)
			}
			if r.reason == FixRaining {
				// Jardim is in the rain: no untouchable partner, no move
				// past Elsewhere's overlap, so a replacement is asked for.
				require.NotEmpty(t, p.Steps)
			}
			if r.reason == FixRunningLate {
				// 10:30 against Jardim's 10:00: a real shift, and with
				// every place shut a skip of Jardim after it.
				require.NotEmpty(t, p.Steps)
			}
		})
	}
}

func TestTravelDayIsNothingToDo(t *testing.T) {
	s := fixAt(fixTimed(fixStop("Jardim", "Park"), 600, 60), 0)
	for _, reason := range []FixReason{FixRunningLate, FixRaining, FixClosed, FixCutOne} {
		t.Run(fmt.Sprint(reason), func(t *testing.T) {
			in := fixIn(reason, 0, fixDay(s), fixDay())
			in.Days[0].Travel = true
			in.StopID = s.ID
			in.NowMinute = 11 * 60
			in.Hours = fixHours(map[uuid.UUID]placecheck.Check{s.ID: fixChecked(placecheck.HoursShutThatDay)})

			p := PlanDayFix(in)
			assert.Empty(t, p.Steps)
			assert.Equal(t, "Today is a travel day. Nothing to fix.", p.Note)
			assert.Equal(t, "Today is a travel day. Nothing to fix.", FixSummary(p, nil))
		})
	}
}

func TestClosedMovesToTheNearestLaterOpenDay(t *testing.T) {
	x := fixStop("Museu X", "Museum")
	other := fixStop("Other", "Cafe")
	days := []FixDayInfo{fixDay(), fixDay(x), fixDay(), fixDay(other), fixDay()}
	in := fixIn(FixClosed, 1, days...)
	in.StopID = x.ID
	// Open on the past day and on days 4 and 5; day 3's hours are unknown.
	in.Hours = fixHoursByDay(map[int]map[uuid.UUID]placecheck.Check{
		0: {x.ID: fixOpen(x)},
		3: {x.ID: fixOpen(x)},
		4: {x.ID: fixOpen(x)},
	})

	p := PlanDayFix(in)
	require.Len(t, p.Steps, 1)
	st := p.Steps[0]
	assert.Equal(t, "Moved Museu X to day 4.", st.Line)
	assert.Equal(t, []StopOp{{Kind: StopMoveOp, StopID: x.ID, ToDayID: days[3].ID, ToIndex: 1}}, st.Ops)
	assert.Equal(t, []FixChange{{
		Kind: FixMovedDay, StopID: x.ID, StopName: "Museu X",
		ToDayID: days[3].ID, ToDayNumber: 4, Why: "Moved Museu X to day 4.",
	}}, st.Changes)
	assert.Nil(t, st.Replace)
	assert.Nil(t, st.Else)
	assert.Equal(t, "Moved Museu X to day 4.", FixSummary(p, p.Steps))
}

func TestClosedReplacesWhenNoDayIsOpen(t *testing.T) {
	x := fixTimed(fixStop("Museu X", "Museum"), 600, 90)
	in := fixIn(FixClosed, 0, fixDay(x), fixDay(), fixDay())
	in.StopID = x.ID // Hours nil: no day is known open

	p := PlanDayFix(in)
	require.Len(t, p.Steps, 1)
	st := p.Steps[0]
	assert.Equal(t, &ReplaceNeed{StopID: x.ID, Indoor: false, Category: "Museum"}, st.Replace)
	assert.Empty(t, st.Ops, "the orchestrator fills the replace op")
	require.Len(t, st.Changes, 1)
	assert.Equal(t, FixReplaced, st.Changes[0].Kind)
	assert.Equal(t, x.ID, st.Changes[0].StopID)
	assert.Equal(t, "Museu X", st.Changes[0].StopName)
	assert.Equal(t, "Swapped Museu X for another place.", st.Line)
	assert.Equal(t, st.Line, st.Changes[0].Why)

	require.NotNil(t, st.Else)
	assert.Equal(t, "Skipped Museu X.", st.Else.Line)
	assert.Equal(t, []StopOp{{Kind: StopSkip, StopID: x.ID}}, st.Else.Ops)
	assert.Equal(t, []FixChange{{Kind: FixSkipped, StopID: x.ID, StopName: "Museu X", Why: "Skipped Museu X."}}, st.Else.Changes)
	assert.Nil(t, st.Else.Replace)
	assert.Nil(t, st.Else.Else)
}

func TestClosedSkipsAStopWithNoCategory(t *testing.T) {
	for _, category := range []string{"", "   "} {
		x := fixStop("Pin", category)
		in := fixIn(FixClosed, 0, fixDay(x), fixDay())
		in.StopID = x.ID
		requireSkipOf(t, PlanDayFix(in), x)
	}
}

func TestClosedLeavesALockedStop(t *testing.T) {
	tests := []struct {
		name string
		edit func(*FixStop)
		note string
	}{
		{"locked", func(s *FixStop) { s.Locked = true }, "Museu X is locked, so it stays."},
		{"pinned", func(s *FixStop) { s.Pinned = true }, "Museu X has a booking, so it stays."},
		{"done", func(s *FixStop) { s.Status = StopStatusDone }, "Museu X is already done."},
		{"skipped", func(s *FixStop) { s.Status = StopStatusSkipped }, "Museu X is already skipped."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x := fixStop("Museu X", "Museum")
			tt.edit(&x)
			in := fixIn(FixClosed, 0, fixDay(x), fixDay())
			in.StopID = x.ID
			in.Hours = fixHours(map[uuid.UUID]placecheck.Check{x.ID: fixOpen(x)})

			p := PlanDayFix(in)
			assert.Empty(t, p.Steps)
			assert.Equal(t, tt.note, p.Note)
			assert.Equal(t, tt.note, FixSummary(p, nil))
		})
	}
}

func TestClosedNeverTargetsABadDay(t *testing.T) {
	x := fixTimed(fixStop("Museu X", "Museum"), 600, 60)
	open := fixHours(map[uuid.UUID]placecheck.Check{x.ID: fixOpen(x)})
	bad := func() []FixDayInfo {
		days := []FixDayInfo{fixDay(), fixDay(x), fixDay(), fixDay(), fixDay()}
		days[2].Travel = true
		days[3].Completed = true
		days[4].City = "Porto"
		return days
	}

	t.Run("only bad days", func(t *testing.T) {
		days := bad()
		in := fixIn(FixClosed, 1, days...)
		in.StopID, in.Hours = x.ID, open

		p := PlanDayFix(in)
		require.Len(t, p.Steps, 1)
		assert.NotNil(t, p.Steps[0].Replace, "with no usable day it is a replacement")
		for _, op := range fixOps(p) {
			assert.NotEqual(t, StopMoveOp, op.Kind)
		}
	})

	t.Run("a good day after the bad ones", func(t *testing.T) {
		days := append(bad(), fixDay())
		in := fixIn(FixClosed, 1, days...)
		in.StopID, in.Hours = x.ID, open

		p := PlanDayFix(in)
		require.Len(t, p.Steps, 1)
		require.Len(t, p.Steps[0].Changes, 1)
		c := p.Steps[0].Changes[0]
		assert.Equal(t, FixMovedDay, c.Kind)
		assert.Equal(t, days[5].ID, c.ToDayID)
		assert.Equal(t, int32(6), c.ToDayNumber)
	})

	t.Run("an undated later day", func(t *testing.T) {
		in := fixIn(FixClosed, 0, fixDay(x), fixDay())
		in.Days[1].Date = nil
		in.StopID, in.Hours = x.ID, open
		p := PlanDayFix(in)
		require.Len(t, p.Steps, 1)
		assert.NotNil(t, p.Steps[0].Replace)
	})
}

func TestCutOnePrefersAKnownShutStop(t *testing.T) {
	a := fixAt(fixStop("A", "Museum"), 0)
	far := fixAt(fixStop("Far", "Museum"), 90) // the detour pick
	b := fixAt(fixStop("B", "Museum"), 1)
	c := fixAt(fixStop("C", "Museum"), 2)
	lockedA := a
	lockedA.Locked = true
	doneA := a
	doneA.Status = StopStatusDone

	ck := fixChecked
	tests := []struct {
		name  string
		stops []FixStop
		hours map[uuid.UUID]placecheck.Check
		want  FixStop
	}{
		{
			"shut that day beats closing early and the detour",
			[]FixStop{a, far, b, c},
			map[uuid.UUID]placecheck.Check{a.ID: ck(placecheck.HoursClosesEarly), c.ID: ck(placecheck.HoursShutThatDay)},
			c,
		},
		{
			"shut that day beats shut by then, though later",
			[]FixStop{a, far, b, c},
			map[uuid.UUID]placecheck.Check{a.ID: ck(placecheck.HoursShutByThen), c.ID: ck(placecheck.HoursShutThatDay)},
			c,
		},
		{
			"shut by then beats closing early",
			[]FixStop{a, far, b, c},
			map[uuid.UUID]placecheck.Check{a.ID: ck(placecheck.HoursClosesEarly), b.ID: ck(placecheck.HoursShutByThen)},
			b,
		},
		{
			"closing early beats opening later",
			[]FixStop{a, far, b, c},
			map[uuid.UUID]placecheck.Check{a.ID: ck(placecheck.HoursOpensLater), c.ID: ck(placecheck.HoursClosesEarly)},
			c,
		},
		{
			"a tie goes to the earlier stop",
			[]FixStop{a, far, b, c},
			map[uuid.UUID]placecheck.Check{b.ID: ck(placecheck.HoursOpensLater), c.ID: ck(placecheck.HoursOpensLater)},
			b,
		},
		{
			"a locked stop is never the pick",
			[]FixStop{lockedA, far, b, c},
			map[uuid.UUID]placecheck.Check{a.ID: ck(placecheck.HoursShutThatDay), b.ID: ck(placecheck.HoursOpensLater)},
			b,
		},
		{
			"a done stop is never the pick",
			[]FixStop{doneA, far, b, c},
			map[uuid.UUID]placecheck.Check{a.ID: ck(placecheck.HoursShutThatDay)},
			b, // Far now starts the route and, with no position, is no detour
		},
		{
			"open hours are no problem",
			[]FixStop{a, far, b, c},
			map[uuid.UUID]placecheck.Check{a.ID: ck(placecheck.HoursOpen), b.ID: ck(placecheck.HoursOpenThatDay)},
			far,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := fixIn(FixCutOne, 0, fixDay(tt.stops...))
			in.Hours = fixHours(tt.hours)
			requireSkipOf(t, PlanDayFix(in), tt.want)
		})
	}
}

func TestCutOneFallsBackToTheBiggestDetour(t *testing.T) {
	// Three stops in a line and one far off it, second in the day.
	a := fixAt(fixStop("A", "Museum"), 0)
	far := fixStop("Far", "Museum")
	lat, lon := 38.9, -9.15
	far.Lat, far.Lon = &lat, &lon
	b := fixAt(fixStop("B", "Museum"), 1)
	c := fixAt(fixStop("C", "Museum"), 2)

	in := fixIn(FixCutOne, 0, fixDay(a, far, b, c))
	requireSkipOf(t, PlanDayFix(in), far)

	// Far off and last: its detour is the whole leg to it.
	in = fixIn(FixCutOne, 0, fixDay(a, b, c, far))
	requireSkipOf(t, PlanDayFix(in), far)
}

func TestCutOneStartsTheDetourAtThePosition(t *testing.T) {
	a := fixAt(fixStop("A", "Museum"), 0)
	b := fixAt(fixStop("B", "Museum"), 1)
	c := fixAt(fixStop("C", "Museum"), 2)

	// No position: A has no prev and is no candidate; B is on the way; the
	// last stop saves its leg from B.
	in := fixIn(FixCutOne, 0, fixDay(a, b, c))
	requireSkipOf(t, PlanDayFix(in), c)

	// Standing past C, going back to A and on to B is the detour.
	in = fixIn(FixCutOne, 0, fixDay(a, b, c))
	in.Position = &routeorder.Position{Lat: *c.Lat, Lon: *c.Lon + 0.005}
	requireSkipOf(t, PlanDayFix(in), a)
}

// fixAtXY places a stop on the equator grid, x and y in hundredths of a
// degree, where a degree is the same length both ways.
func fixAtXY(s FixStop, x, y float64) FixStop {
	lat, lon := y/100, x/100
	s.Lat, s.Lon = &lat, &lon
	return s
}

func TestCutOneScoresTheRouteEnds(t *testing.T) {
	// A(0,0) B(1,0) C(2,0.5) D(3,0), no position. A has no prev: no
	// candidate. B adds 1 + 1.118 - 2.062 = 0.056, C adds 2*1.118 - 2 =
	// 0.236, and D, last, saves its leg from C: 1.118. D is still the cut.
	a := fixAtXY(fixStop("A", "Museum"), 0, 0)
	b := fixAtXY(fixStop("B", "Museum"), 1, 0)
	c := fixAtXY(fixStop("C", "Museum"), 2, 0.5)
	d := fixAtXY(fixStop("D", "Museum"), 3, 0)
	requireSkipOf(t, PlanDayFix(fixIn(FixCutOne, 0, fixDay(a, b, c, d))), d)

	// A first stop far off is not cut without a position: its single leg is
	// not a detour. The far middle stop of the rest is.
	farA := fixAtXY(fixStop("FarA", "Museum"), -50, 0)
	bump := fixAtXY(fixStop("Bump", "Museum"), 2, 3)
	requireSkipOf(t, PlanDayFix(fixIn(FixCutOne, 0, fixDay(farA, b, bump, d))), bump)

	// With a position beside B, going out to FarA and back is the detour.
	in := fixIn(FixCutOne, 0, fixDay(farA, b, bump, d))
	in.Position = &routeorder.Position{Lat: 0, Lon: 0.01}
	requireSkipOf(t, PlanDayFix(in), farA)
}

func TestCutOneTakesTheLastWithoutPositions(t *testing.T) {
	a, b, c := fixStop("A", "Museum"), fixStop("B", "Museum"), fixStop("C", "Museum")
	lockedC := c
	lockedC.Locked = true
	bookedB := b
	bookedB.Pinned = true
	placedA := fixAt(a, 0)

	tests := []struct {
		name  string
		stops []FixStop
		want  FixStop
	}{
		{"no positions", []FixStop{a, b, c}, c},
		{"the last is locked", []FixStop{a, b, lockedC}, b},
		{"the last two are kept", []FixStop{a, bookedB, lockedC}, a},
		{"one position has no neighbour to measure against", []FixStop{placedA, b, c}, c},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := fixIn(FixCutOne, 0, fixDay(tt.stops...))
			requireSkipOf(t, PlanDayFix(in), tt.want)
		})
	}
}

func TestCutOneWithNothingTouchable(t *testing.T) {
	a, b, c := fixStop("A", "Museum"), fixStop("B", "Museum"), fixStop("C", "Museum")
	a.Locked, b.Pinned, c.Status = true, true, StopStatusDone
	in := fixIn(FixCutOne, 0, fixDay(a, b, c), fixDay(fixStop("D", "Museum")))

	p := PlanDayFix(in)
	assert.Empty(t, p.Steps)
	assert.Equal(t, "Nothing left today that can be cut.", p.Note)
}

func TestUnknownHoursChangeNothing(t *testing.T) {
	a := fixAt(fixStop("A", "Museum"), 0)
	far := fixAt(fixStop("Far", "Museum"), 90)
	b := fixAt(fixStop("B", "Museum"), 1)
	c := fixAt(fixStop("C", "Museum"), 2)

	holiday := func(h placecheck.Hours) placecheck.Check {
		return placecheck.Check{Status: placecheck.StatusChecked, Hours: h, Holiday: "Natal", HolidayHoursUnknown: true}
	}
	tests := []struct {
		name  string
		hours HoursFunc
	}{
		{"no hours at all", nil},
		{"every answer unknown", fixHours(nil)},
		{"a holiday with uncertain hours", fixHours(map[uuid.UUID]placecheck.Check{
			a.ID: holiday(placecheck.HoursShutThatDay),
			b.ID: holiday(placecheck.HoursClosesEarly),
			c.ID: holiday(placecheck.HoursShutByThen),
		})},
		{"hours not from a found place", fixHours(map[uuid.UUID]placecheck.Check{
			a.ID: {Status: placecheck.StatusNotFound, Hours: placecheck.HoursShutThatDay},
			b.ID: {Status: placecheck.StatusUnchecked, Hours: placecheck.HoursOpensLater},
		})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := fixIn(FixCutOne, 0, fixDay(a, far, b, c))
			in.Hours = tt.hours
			p := PlanDayFix(in)
			requireSkipOf(t, p, far)
			assert.NotContains(t, FixSummary(p, p.Steps), "hours")
			assert.False(t, p.Steps[0].Changes[0].HoursUnverified)
		})
	}
}

func TestCutOneOnUntimedAndMixedDays(t *testing.T) {
	a := fixAt(fixStop("A", "Museum"), 0)
	far := fixAt(fixStop("Far", "Museum"), 90)
	b := fixAt(fixStop("B", "Museum"), 1)
	c := fixAt(fixStop("C", "Museum"), 2)
	ta, tb := fixTimed(a, 600, 60), fixTimed(b, 900, 60)

	shutB := fixHours(map[uuid.UUID]placecheck.Check{b.ID: fixChecked(placecheck.HoursShutThatDay)})
	tests := []struct {
		name  string
		stops []FixStop
		hours HoursFunc
		want  FixStop
	}{
		{"untimed, by detour", []FixStop{a, far, b, c}, nil, far},
		{"mixed, by detour", []FixStop{ta, far, tb, c}, nil, far},
		{"untimed, by hours", []FixStop{a, far, b, c}, shutB, b},
		{"mixed, by hours", []FixStop{ta, far, tb, c}, shutB, tb},
		{"untimed, no positions", []FixStop{fixStop("P", ""), fixStop("Q", "")}, nil, FixStop{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := fixIn(FixCutOne, 0, fixDay(tt.stops...))
			in.Hours = tt.hours
			in.NowMinute = 11 * 60
			p := PlanDayFix(in)
			want := tt.want
			if want.ID == uuid.Nil {
				want = tt.stops[len(tt.stops)-1]
			}
			requireSkipOf(t, p, want)
			for _, op := range fixOps(p) {
				assert.NotEqual(t, StopRetime, op.Kind)
			}
		})
	}
}

func TestCapKeepsTheLongestConsistentPrefix(t *testing.T) {
	steps := make([]FixStep, 6)
	for i := range steps {
		steps[i] = FixStep{Line: fmt.Sprintf("Step %d.", i+1)}
	}
	tests := []struct {
		name          string
		check         func([]FixStep) bool
		kept, dropped int
	}{
		{"fails at three and four", func(a []FixStep) bool { return len(a) != 3 && len(a) != 4 }, 2, 4},
		{"always holds", func([]FixStep) bool { return true }, 4, 2},
		{"never holds", func([]FixStep) bool { return false }, 0, 6},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kept, dropped := capSteps(steps, tt.check)
			require.Len(t, kept, tt.kept)
			require.Len(t, dropped, tt.dropped)
			assert.Equal(t, steps[:tt.kept], kept)
			assert.Equal(t, steps[tt.kept:], dropped)

			// A planner may add to kept without writing over dropped.
			first := dropped[0]
			_ = append(kept, FixStep{Line: "Added."})
			assert.Equal(t, first, dropped[0])
		})
	}

	kept, dropped := capSteps(steps[:2], func([]FixStep) bool { return true })
	assert.Len(t, kept, 2)
	assert.Empty(t, dropped)
}

func TestCapCheckIsOverlapAndOrder(t *testing.T) {
	a := fixTimed(fixStop("A", "Museum"), 600, 60)
	long := fixTimed(fixStop("Long", "Museum"), 600, 90)
	b := fixTimed(fixStop("B", "Museum"), 660, 60)
	late := fixTimed(fixStop("Late", "Museum"), 720, 60)
	u := fixStop("U", "Museum")
	doneLong := long
	doneLong.Status = StopStatusDone
	skipLong := FixStep{Ops: []StopOp{{Kind: StopSkip, StopID: long.ID}}}
	bookedLate := late
	bookedLate.Pinned = true
	doneLate := late
	doneLate.Status = StopStatusDone
	retime := func(s FixStop, start int32) FixStep {
		return FixStep{Ops: []StopOp{{Kind: StopRetime, StopID: s.ID, Start: dfI32(start)}}}
	}

	tests := []struct {
		name    string
		stops   []FixStop
		applied []FixStep
		want    bool
	}{
		{"back to back", []FixStop{a, b}, nil, true},
		{"an untimed stop between", []FixStop{a, u, b}, nil, true},
		{"an overlap already there", []FixStop{long, b}, nil, true},
		{"an order break already there", []FixStop{late, a}, nil, true},
		{"overlap skipped away", []FixStop{long, b}, []FixStep{skipLong}, true},
		{"retimed into an overlap", []FixStop{a, late}, []FixStep{retime(a, 700)}, false},
		{"retimed into an overlap with a booked stop", []FixStop{a, bookedLate}, []FixStep{retime(a, 700)}, false},
		{"retimed over a done stop", []FixStop{a, doneLate}, []FixStep{retime(a, 700)}, true},
		{"retimed out of start order", []FixStop{a, late}, []FixStep{retime(a, 800)}, false},
		{"an overlap with a done stop", []FixStop{doneLong, b}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := fixIn(FixCutOne, 0, fixDay(tt.stops...))
			assert.Equal(t, tt.want, fixCheck(in)(tt.applied))
		})
	}
}

func dfI32(v int32) *int32 { return &v }

func TestCapCheckKeysClashesByPairAndKind(t *testing.T) {
	x := fixTimed(fixStop("X", "Park"), 600, 90)
	y := fixTimed(fixStop("Y", "Museum"), 660, 60) // overlaps X from the start
	in := fixIn(FixCutOne, 0, fixDay(x, y))
	today := in.Days[0].ID

	// A same-day reorder: Y moves ahead of X and both are retimed, Y to
	// 10:20-11:20 and X to 10:40-12:10. They still overlap, as they did, now
	// in the reversed list order, and are in start order.
	swap := FixStep{Ops: []StopOp{
		{Kind: StopRetime, StopID: x.ID, Start: dfI32(640)},
		{Kind: StopRetime, StopID: y.ID, Start: dfI32(620)},
		{Kind: StopMoveOp, StopID: x.ID, ToDayID: today, ToIndex: 1},
	}}
	assert.True(t, fixCheck(in)([]FixStep{swap}), "a reorder does not make an old overlap new")

	// Only out of order at the start; retimed into an overlap as well.
	late := fixTimed(fixStop("Late", "Museum"), 720, 60)
	a := fixTimed(fixStop("A", "Museum"), 600, 60)
	in = fixIn(FixCutOne, 0, fixDay(late, a))
	check := fixCheck(in)
	assert.True(t, check(nil))
	assert.False(t, check([]FixStep{{Ops: []StopOp{{Kind: StopRetime, StopID: a.ID, Start: dfI32(700)}}}}),
		"an order break that becomes an overlap is a new clash")
}

func TestCapCheckIgnoresOldOverlaps(t *testing.T) {
	long := fixTimed(fixStop("Long", "Museum"), 600, 90)
	b := fixTimed(fixStop("B", "Museum"), 660, 60) // overlaps Long from the start
	d := fixStop("D", "Museum")                    // timed with no duration: 780 to 870
	d.Start = dfI32(780)
	c := fixTimed(fixStop("C", "Museum"), 900, 60)
	in := fixIn(FixCutOne, 0, fixDay(long, b, d, c))
	check := fixCheck(in)

	assert.True(t, check(nil), "the overlap was already there")
	assert.True(t, check([]FixStep{skipStep(c)}), "a step that touches neither overlapping stop")
	assert.True(t, check([]FixStep{{Ops: []StopOp{{Kind: StopRetime, StopID: c.ID, Start: dfI32(960)}}}}))
	assert.False(t, check([]FixStep{{Ops: []StopOp{{Kind: StopRetime, StopID: c.ID, Start: dfI32(700)}}}}),
		"a new overlap is still cut")
	assert.False(t, check([]FixStep{{Ops: []StopOp{{Kind: StopRetime, StopID: c.ID, Start: dfI32(860)}}}}),
		"a stop with no duration still takes 90 minutes")

	p := PlanDayFix(in)
	require.Len(t, p.Steps, 1, "cut one works on a day that already overlaps")
	kept, dropped := capSteps(p.Steps, check)
	assert.Len(t, kept, 1)
	assert.Empty(t, dropped)
}

func TestFixStepFillReplace(t *testing.T) {
	x := fixStop("Museu X", "Museum")
	for _, tt := range []struct {
		unverified bool
		line       string
	}{
		{false, "Swapped Museu X for Museu Y."},
		{true, "Swapped Museu X for Museu Y. Its hours are not verified."},
	} {
		in := fixIn(FixClosed, 0, fixDay(x))
		in.StopID = x.ID
		p := PlanDayFix(in)
		require.Len(t, p.Steps, 1)
		st := p.Steps[0]
		require.NotNil(t, st.Replace)

		op := StopOp{Kind: StopReplace, StopID: x.ID, Stop: TripStop{Name: "Museu Y"}}
		st.FillReplace(op, "Museu Y", tt.unverified)
		assert.Equal(t, []StopOp{op}, st.Ops)
		require.Len(t, st.Changes, 1)
		c := st.Changes[0]
		assert.Equal(t, "Museu Y", c.NewStopName)
		assert.Equal(t, tt.unverified, c.HoursUnverified)
		assert.Equal(t, tt.line, st.Line)
		assert.Equal(t, tt.line, c.Why)
		assert.Equal(t, tt.line, FixSummary(p, []FixStep{st}))
		assert.Equal(t, "Swapped Museu X for another place.", p.Steps[0].Line, "the plan's own step is not changed")
		assert.Equal(t, "Swapped Museu X for another place.", p.Steps[0].Changes[0].Why, "the plan's change is not written through the copy")
		assert.Empty(t, p.Steps[0].Changes[0].NewStopName, "the plan's change is not written through the copy")
	}
}

func TestClosedAsksWhichStop(t *testing.T) {
	x := fixStop("Museu X", "Museum")
	other := fixStop("Other", "Museum")
	for name, id := range map[string]uuid.UUID{"no stop": uuid.Nil, "a stop on another day": other.ID, "an unknown id": uuid.New()} {
		t.Run(name, func(t *testing.T) {
			in := fixIn(FixClosed, 0, fixDay(x), fixDay(other))
			in.StopID = id
			p := PlanDayFix(in)
			assert.Empty(t, p.Steps)
			assert.Equal(t, "Which stop is closed?", p.Note)
		})
	}
}

// LaterDay keeps no record of what it already placed: the working copy is
// what makes a second move see the first.
func TestWorkingDaysSeeEarlierMoves(t *testing.T) {
	x := fixTimed(fixStop("X", "Museum"), 600, 60)
	y := fixTimed(fixStop("Y", "Museum"), 630, 60)
	days := []FixDayInfo{fixDay(x, y), fixDay(), fixDay()}
	in := fixIn(FixClosed, 0, days...)
	eval := func(int, placecheck.Stop) placecheck.Check { return placecheck.Check{} }
	w := newWorkingDays(in)

	to, idx, ok := placecheck.LaterDay(w.checkDays(), 0, x.checkStop(), eval, fixTestDate, false)
	require.True(t, ok)
	require.Equal(t, 1, to)
	w.apply(FixStep{Ops: []StopOp{{Kind: StopMoveOp, StopID: x.ID, ToDayID: days[to].ID, ToIndex: idx}}})

	to, _, ok = placecheck.LaterDay(w.checkDays(), 0, y.checkStop(), eval, fixTestDate, false)
	require.True(t, ok)
	assert.Equal(t, 2, to, "day 2 now holds X, which Y would overlap")

	// The input is not changed by the working copy.
	assert.Len(t, in.Days[0].Stops, 2)
	assert.Empty(t, in.Days[1].Stops)
}

func TestWorkingDaysTwoMovesIntoOneDay(t *testing.T) {
	x := fixTimed(fixStop("X", "Museum"), 600, 60)
	y := fixTimed(fixStop("Y", "Museum"), 720, 60)
	z := fixTimed(fixStop("Z", "Museum"), 630, 60) // overlaps X
	days := []FixDayInfo{fixDay(x, y, z), fixDay(), fixDay()}
	in := fixIn(FixClosed, 0, days...)
	w := newWorkingDays(in)
	move := func(s FixStop) FixStep {
		t.Helper()
		st, ok := w.moveStep(w.checkDays(), s, in.hours(), fixTestDate, false)
		require.True(t, ok)
		w.apply(st)
		return st
	}

	// Y first, then X, which starts earlier: X goes in before Y.
	sy, sx := move(y), move(x)
	assert.Equal(t, StopOp{Kind: StopMoveOp, StopID: y.ID, ToDayID: days[1].ID, ToIndex: 0}, sy.Ops[0])
	assert.Equal(t, StopOp{Kind: StopMoveOp, StopID: x.ID, ToDayID: days[1].ID, ToIndex: 0}, sx.Ops[0])
	// Z would overlap X there, so it goes a day further.
	sz := move(z)
	assert.Equal(t, days[2].ID, sz.Ops[0].ToDayID)

	var got []string
	for _, s := range w.days[1].Stops {
		got = append(got, s.Name)
	}
	assert.Equal(t, []string{"X", "Y"}, got, "in start order, with no overlap")
	assert.Empty(t, w.days[0].Stops)
}

func TestFixSummaryCopy(t *testing.T) {
	a := fixAt(fixStop("A", "Museum"), 0)
	b := fixStop("Museu X", "Museum")
	cut := PlanDayFix(fixIn(FixCutOne, 0, fixDay(a)))
	moveIn := fixIn(FixClosed, 0, fixDay(b), fixDay(), fixDay())
	moveIn.StopID = b.ID
	moveIn.Hours = fixHoursByDay(map[int]map[uuid.UUID]placecheck.Check{2: {b.ID: fixOpen(b)}})
	move := PlanDayFix(moveIn)
	require.Len(t, cut.Steps, 1)
	require.Len(t, move.Steps, 1)

	unfilled := FixStep{
		Line:    "Swapped Museu X for another place.",
		Replace: &ReplaceNeed{StopID: b.ID, Category: "Museum"},
		Changes: []FixChange{{Kind: FixReplaced, StopID: b.ID, StopName: "Museu X", Why: "Swapped Museu X for another place."}},
	}
	replaced := func(unverified bool) FixStep {
		st := unfilled
		st.Changes = append([]FixChange(nil), unfilled.Changes...)
		st.FillReplace(StopOp{Kind: StopReplace, StopID: b.ID}, "Museu Y", unverified)
		return st
	}

	tests := []struct {
		name    string
		plan    FixPlan
		applied []FixStep
		want    string
	}{
		{"skip", cut, cut.Steps, "Skipped A."},
		{"move", move, move.Steps, "Moved Museu X to day 3."},
		{"replace", FixPlan{}, []FixStep{replaced(false)}, "Swapped Museu X for Museu Y."},
		{"replace, unverified", FixPlan{}, []FixStep{replaced(true)}, "Swapped Museu X for Museu Y. Its hours are not verified."},
		{"two steps", FixPlan{}, []FixStep{cut.Steps[0], move.Steps[0]}, "Skipped A. Moved Museu X to day 3."},
		{"kept", FixPlan{Kept: []string{"B", "C"}}, cut.Steps, "Skipped A. Left as is: B, C."},
		{
			"dropped",
			FixPlan{Dropped: []string{"Moved B to day 3.", "Skipped C."}},
			cut.Steps,
			"Skipped A. Not done, to keep the changes few: Moved B to day 3; Skipped C.",
		},
		{
			"a dropped replacement",
			FixPlan{Dropped: []string{unfilled.Line}},
			cut.Steps,
			"Skipped A. Not done, to keep the changes few: Swapped Museu X for another place.",
		},
		{"an unfilled replacement", FixPlan{}, []FixStep{unfilled}, "Swapped Museu X for another place."},
		{
			"kept and dropped",
			FixPlan{Kept: []string{"B"}, Dropped: []string{"Skipped C."}},
			cut.Steps,
			"Skipped A. Left as is: B. Not done, to keep the changes few: Skipped C.",
		},
		{"nothing applied", FixPlan{Note: "Nothing left today that can be cut."}, nil, "Nothing left today that can be cut."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, FixSummary(tt.plan, tt.applied))
		})
	}

	// Each change's Why is its step's line.
	assert.Equal(t, cut.Steps[0].Line, cut.Steps[0].Changes[0].Why)
	assert.Equal(t, move.Steps[0].Line, move.Steps[0].Changes[0].Why)
}
