package trip

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/placecheck"
)

// rainWet is a forecast with exactly the given hours wet.
func rainWet(hours ...int) []bool {
	out := make([]bool, 24)
	for _, h := range hours {
		out[h] = true
	}
	return out
}

// rainOpensAt is a place that opens at opens[stop] on every day, answered
// at the stop's own start, as placecheck does: a planner that asks at the
// old start gets the old answer. An untimed visit, or any other stop, is
// unknown.
func rainOpensAt(opens map[uuid.UUID]int) HoursFunc {
	return func(_ int, s placecheck.Stop) placecheck.Check {
		id, _ := uuid.Parse(s.POIID)
		at, ok := opens[id]
		if !ok || s.StartMinute == nil {
			return placecheck.Check{}
		}
		c := placecheck.Check{Status: placecheck.StatusChecked, OpensMinute: at, ClosesMinute: 22 * 60, Hours: placecheck.HoursOpen}
		if int(*s.StartMinute) < at {
			c.Hours = placecheck.HoursOpensLater
		}
		return c
	}
}

// rainCase is one Raining input and what its plan must look like.
type rainCase struct {
	name  string
	in    FixInput
	check func(t *testing.T, in FixInput, p FixPlan)
}

// rainCases is the TestRaining table. TestRainNeverSkips runs every row.
func rainCases() []rainCase {
	var cases []rainCase
	add := func(name string, in FixInput, check func(t *testing.T, in FixInput, p FixPlan)) {
		cases = append(cases, rainCase{name, in, check})
	}

	{
		park := fixTimed(fixStop("Jardim", "Park"), 14*60, 60)
		museum := fixTimed(fixStop("Gulbenkian", "Art Museum"), 17*60, 60)
		in := fixIn(FixRaining, 0, fixDay(park, museum), fixDay())
		in.NowMinute, in.WetHours = 13*60+50, rainWet(14, 15)
		add("timed park swaps with a dry timed museum", in, func(t *testing.T, in FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			st := p.Steps[0]
			line := "Swapped Jardim and Gulbenkian."
			assert.Equal(t, line, st.Line)
			assert.Equal(t, []FixChange{
				{Kind: FixReordered, StopID: park.ID, StopName: park.Name, FromStart: dfI32(14 * 60), ToStart: dfI32(17 * 60), Why: line},
				{Kind: FixReordered, StopID: museum.ID, StopName: museum.Name, FromStart: dfI32(17 * 60), ToStart: dfI32(14 * 60), Why: line},
			}, st.Changes)
			assert.Nil(t, st.Replace)
			got := rainReplay(t, in, p)
			assert.Equal(t, []rainPlace{{museum.ID, dfI32(14 * 60), dfI32(60)}, {park.ID, dfI32(17 * 60), dfI32(60)}}, got)
			assert.Empty(t, p.Kept)
			assert.Empty(t, p.Dropped)
		})
	}
	{
		// Exchanged with a stop between them: the middle one stays put.
		park := fixTimed(fixStop("Jardim", "Park"), 14*60, 60)
		cafe := fixTimed(fixStop("Pasteis", "Experience"), 15*60+30, 60)
		museum := fixTimed(fixStop("Gulbenkian", "Museum"), 17*60, 60)
		in := fixIn(FixRaining, 0, fixDay(park, cafe, museum))
		in.NowMinute, in.WetHours = 13*60+50, rainWet(14, 15, 16)
		add("a timed swap leaves the stops between in place", in, func(t *testing.T, in FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			assert.Equal(t, "Swapped Jardim and Gulbenkian.", p.Steps[0].Line)
			assert.Equal(t, []rainPlace{
				{museum.ID, dfI32(14 * 60), dfI32(60)},
				{cafe.ID, dfI32(15*60 + 30), dfI32(60)},
				{park.ID, dfI32(17 * 60), dfI32(60)},
			}, rainReplay(t, in, p))
		})
	}
	{
		park := fixStop("Jardim", "Park")
		museum := fixStop("Gulbenkian", "Museum")
		in := fixIn(FixRaining, 0, fixDay(park, museum), fixDay())
		in.NowMinute, in.WetHours = 13*60+50, rainWet()
		add("untimed park swaps positions with an untimed museum", in, func(t *testing.T, in FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			st := p.Steps[0]
			line := "Swapped Jardim and Gulbenkian."
			assert.Equal(t, line, st.Line)
			assert.Equal(t, []FixChange{
				{Kind: FixReordered, StopID: park.ID, StopName: park.Name, Why: line},
				{Kind: FixReordered, StopID: museum.ID, StopName: museum.Name, Why: line},
			}, st.Changes)
			for _, op := range st.Ops {
				assert.NotEqual(t, StopRetime, op.Kind, "an untimed swap never retimes")
			}
			assert.Equal(t, []rainPlace{{museum.ID, nil, nil}, {park.ID, nil, nil}}, rainReplay(t, in, p))
		})
	}
	{
		// The museum's estimate, 15:15 to 16:45, is dry.
		park := fixTimed(fixStop("Jardim", "Park"), 14*60, 60)
		museum := fixStop("Gulbenkian", "Museum")
		in := fixIn(FixRaining, 0, fixDay(park, museum), fixDay())
		in.NowMinute, in.WetHours = 13*60+50, rainWet(14)
		add("a timed park never swaps with an untimed museum", in, func(t *testing.T, _ FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			requireRainReplace(t, p.Steps[0], park)
			assert.NotContains(t, fixTouched(p), museum.ID)
		})
	}
	{
		// Behind the museum the park's estimate would be 18:15, dry.
		park := fixStop("Jardim", "Park")
		museum := fixTimed(fixStop("Gulbenkian", "Museum"), 17*60, 60)
		in := fixIn(FixRaining, 0, fixDay(park, museum), fixDay())
		in.NowMinute, in.WetHours = 13*60+50, rainWet()
		add("an untimed park never swaps with a timed museum", in, func(t *testing.T, _ FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			requireRainReplace(t, p.Steps[0], park)
			assert.NotContains(t, fixTouched(p), museum.ID)
		})
	}
	{
		// After the first swap the museum sits at 15:00, still dry and
		// still ahead: only the partner-once rule keeps it from a second.
		first := fixTimed(fixStop("Jardim", "Park"), 15*60, 90)
		museum := fixTimed(fixStop("Gulbenkian", "Museum"), 18*60, 60)
		second := fixTimed(fixStop("Miradouro", "Viewpoint"), 19*60+30, 60)
		in := fixIn(FixRaining, 0, fixDay(first, museum, second), fixDay())
		in.NowMinute, in.WetHours = 11*60+50, rainWet(16, 20)
		add("a stop is a partner once", in, func(t *testing.T, in FixInput, p FixPlan) {
			require.Len(t, p.Steps, 2)
			assert.Equal(t, "Swapped Jardim and Gulbenkian.", p.Steps[0].Line)
			requireRainReplace(t, p.Steps[1], second)
			assert.Equal(t, []rainPlace{
				{museum.ID, dfI32(15 * 60), dfI32(60)},
				{first.ID, dfI32(18 * 60), dfI32(90)},
				{second.ID, dfI32(19*60 + 30), dfI32(60)},
			}, rainReplay(t, in, p))
		})
	}
	{
		park := fixTimed(fixStop("Jardim", "Park"), 14*60, 60)
		museum := fixTimed(fixStop("Gulbenkian", "Museum"), 17*60, 60)
		days := []FixDayInfo{fixDay(park, museum), fixDay()}
		in := fixIn(FixRaining, 0, days...)
		in.NowMinute, in.WetHours = 13*60+50, rainWet(14, 15)
		in.DryDays = map[int]bool{1: true}
		in.Hours = rainOpensAt(map[uuid.UUID]int{museum.ID: 15 * 60})
		add("a swap that puts the museum where it is known shut falls to the move", in, func(t *testing.T, in FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			requireMoved(t, p.Steps[0], park, in.Days, 1, 0, nil)
		})
	}
	{
		park := fixTimed(fixStop("Jardim", "Park"), 14*60, 60)
		museum := fixTimed(fixStop("Gulbenkian", "Museum"), 17*60, 30)
		lunch := fixTimed(fixStop("Tasca", "Restaurant"), 17*60+30, 60)
		lunch.Locked = true
		in := fixIn(FixRaining, 0, fixDay(park, museum, lunch), fixDay())
		in.NowMinute, in.WetHours = 13*60+50, rainWet(14, 15)
		add("a swap that overlaps a locked stop is refused", in, func(t *testing.T, _ FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			requireRainReplace(t, p.Steps[0], park)
		})
	}
	{
		// A long park in the museum's short slot would still be in the rain.
		park := fixTimed(fixStop("Jardim", "Park"), 14*60, 180)
		museum := fixTimed(fixStop("Gulbenkian", "Museum"), 17*60, 60)
		in := fixIn(FixRaining, 0, fixDay(park, museum), fixDay())
		in.NowMinute, in.WetHours = 13*60+50, rainWet(14, 15, 18, 19)
		add("a swap that leaves the park in the rain is refused", in, func(t *testing.T, _ FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			requireRainReplace(t, p.Steps[0], park)
		})
	}
	{
		park := fixTimed(fixStop("Jardim", "Park"), 14*60, 60)
		days := []FixDayInfo{fixDay(park), fixDay(), fixDay()}
		in := fixIn(FixRaining, 0, days...)
		in.NowMinute, in.WetHours = 13*60+50, rainWet(14, 15)
		in.DryDays = map[int]bool{2: true}
		add("no partner moves to the nearest dry day, unverified hours", in, func(t *testing.T, in FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			requireMoved(t, p.Steps[0], park, in.Days, 2, 0, nil)
		})
	}
	{
		park := fixTimed(fixStop("Jardim", "Park"), 14*60, 60)
		days := []FixDayInfo{fixDay(park), fixDay(), fixDay()}
		in := fixIn(FixRaining, 0, days...)
		in.NowMinute, in.WetHours = 13*60+50, rainWet(14, 15)
		in.DryDays = map[int]bool{2: true}
		in.Hours = fixHoursByDay(map[int]map[uuid.UUID]placecheck.Check{
			2: {park.ID: fixChecked(placecheck.HoursShutThatDay)},
		})
		add("no move to a dry day the park is known shut on", in, func(t *testing.T, _ FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			requireRainReplace(t, p.Steps[0], park)
		})
	}
	{
		park := fixTimed(fixStop("Jardim", "Park"), 14*60, 60)
		in := fixIn(FixRaining, 0, fixDay(park), fixDay())
		in.NowMinute, in.WetHours = 13*60+50, rainWet(14, 15)
		add("no partner and no dry day replaces it with an indoor place", in, func(t *testing.T, _ FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			requireRainReplace(t, p.Steps[0], park)
			assert.Equal(t, "Kept Jardim: nowhere drier to put it.", p.Note,
				"the summary when no replacement is found")
		})
	}
	{
		park := fixTimed(fixStop("Jardim", "Park"), 14*60, 60)
		wetThing := fixTimed(fixStop("Fado Show", "Experience"), 15*60+30, 60)
		dryThing := fixTimed(fixStop("Tuk Tuk", "Experience"), 18*60, 60)
		days := []FixDayInfo{fixDay(park, wetThing, dryThing), fixDay()}
		in := fixIn(FixRaining, 0, days...)
		in.NowMinute, in.WetHours = 13*60+50, rainWet(14, 15)
		in.DryDays = map[int]bool{1: true}
		add("a stop that is neither is never moved and never a partner", in, func(t *testing.T, in FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			requireMoved(t, p.Steps[0], park, in.Days, 1, 0, nil)
			assert.NotContains(t, fixTouched(p), wetThing.ID)
			assert.NotContains(t, fixTouched(p), dryThing.ID)
		})
	}
	{
		early := fixTimed(fixStop("Jardim", "Park"), 14*60, 60)
		later := fixTimed(fixStop("Miradouro", "Viewpoint"), 15*60+30, 60)
		evening := fixTimed(fixStop("Praça", "Square"), 18*60, 60)
		in := fixIn(FixRaining, 0, fixDay(early, later, evening), fixDay())
		in.NowMinute, in.WetHours = 14*60+10, rainWet()
		add("the tap makes now and the next hour wet on a dry forecast", in, func(t *testing.T, _ FixInput, p FixPlan) {
			require.Len(t, p.Steps, 2)
			requireRainReplace(t, p.Steps[0], early)
			requireRainReplace(t, p.Steps[1], later)
			assert.NotContains(t, fixTouched(p), evening.ID)
		})
	}
	{
		early := fixTimed(fixStop("Jardim", "Park"), 14*60, 60)
		later := fixTimed(fixStop("Miradouro", "Viewpoint"), 15*60+30, 60)
		evening := fixTimed(fixStop("Praça", "Square"), 18*60, 60)
		in := fixIn(FixRaining, 0, fixDay(early, later, evening), fixDay(), fixDay())
		in.NowMinute = 14*60 + 10
		// No forecast, so no day is known dry, whatever DryDays says: day 2
		// is empty and would take either park.
		in.DryDays = map[int]bool{1: true}
		add("with no forecast only the tapped hour and the next are wet", in, func(t *testing.T, _ FixInput, p FixPlan) {
			require.Len(t, p.Steps, 2)
			requireRainReplace(t, p.Steps[0], early)
			requireRainReplace(t, p.Steps[1], later)
			assert.NotContains(t, fixTouched(p), evening.ID)
			assert.Empty(t, fixOps(p), "no stop is moved to a day nobody checked")
		})
	}
	{
		park := fixTimed(fixStop("Jardim", "Park"), 18*60, 60)
		in := fixIn(FixRaining, 0, fixDay(park), fixDay())
		in.NowMinute, in.WetHours = 13*60+50, rainWet(14, 15)
		in.DryDays = map[int]bool{1: true}
		add("no outdoor stop in the rain is nothing to fix", in, func(t *testing.T, _ FixInput, p FixPlan) {
			assert.Empty(t, p.Steps)
			assert.Equal(t, "No outdoor stop is in the rain. Nothing to fix.", p.Note)
		})
	}
	{
		// A museum whose visit is already over is not a partner: the park
		// would go to a time that has passed.
		museum := fixTimed(fixStop("Gulbenkian", "Museum"), 9*60, 60)
		park := fixTimed(fixStop("Jardim", "Park"), 14*60, 60)
		in := fixIn(FixRaining, 0, fixDay(museum, park), fixDay())
		in.NowMinute, in.WetHours = 13*60+50, rainWet(14, 15)
		add("a stop already over is never a partner", in, func(t *testing.T, _ FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			requireRainReplace(t, p.Steps[0], park)
		})
	}
	{
		// A park whose visit is over is not in the rain, even in a wet hour.
		park := fixTimed(fixStop("Jardim", "Park"), 9*60, 60)
		in := fixIn(FixRaining, 0, fixDay(park), fixDay())
		in.NowMinute, in.WetHours = 13*60+50, rainWet(9, 14, 15)
		add("a stop already over is not in the rain", in, func(t *testing.T, _ FixInput, p FixPlan) {
			assert.Empty(t, p.Steps)
			assert.Equal(t, "No outdoor stop is in the rain. Nothing to fix.", p.Note)
		})
	}
	{
		// Only the touchable park is a target, and no untouchable museum is
		// its partner, dry and ahead as they are.
		locked := fixTimed(fixStop("Locked Park", "Park"), 14*60, 30)
		locked.Locked = true
		pinned := fixTimed(fixStop("Pinned View", "Viewpoint"), 14*60+30, 30)
		pinned.Pinned = true
		donePark := fixTimed(fixStop("Done Park", "Park"), 15*60, 30)
		donePark.Status = StopStatusDone
		park := fixTimed(fixStop("Jardim", "Park"), 15*60+30, 60)
		doneMuseum := fixTimed(fixStop("Done Museum", "Museum"), 17*60, 60)
		doneMuseum.Status = StopStatusDone
		skippedMuseum := fixTimed(fixStop("Skipped Museum", "Museum"), 18*60, 60)
		skippedMuseum.Status = StopStatusSkipped
		in := fixIn(FixRaining, 0, fixDay(locked, pinned, donePark, park, doneMuseum, skippedMuseum), fixDay())
		in.NowMinute, in.WetHours = 13*60+50, rainWet(14, 15)
		add("untouchable stops are never targets or partners", in, func(t *testing.T, _ FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			requireRainReplace(t, p.Steps[0], park)
			for _, id := range fixTouched(p) {
				assert.Equal(t, park.ID, id)
			}
		})
	}
	{
		// Moving Park B off today pulls Park A, swapped to 17:20, back to
		// 15:35, into the rain: the move is refused and B is replaced.
		parkA := fixStop("Park A", "Park")
		parkB := fixStop("Park B", "Park")
		museum := fixStop("Museum M", "Museum")
		in := fixIn(FixRaining, 0, fixDay(parkA, parkB, museum), fixDay())
		in.NowMinute, in.WetHours = 13*60+50, rainWet(13, 14, 15, 16)
		in.DryDays = map[int]bool{1: true}
		add("a later step never puts a swapped stop back in the rain", in, func(t *testing.T, in FixInput, p FixPlan) {
			require.Len(t, p.Steps, 2)
			assert.Equal(t, "Swapped Park A and Museum M.", p.Steps[0].Line)
			requireRainReplace(t, p.Steps[1], parkB)
			assert.Equal(t, []rainPlace{{museum.ID, nil, nil}, {parkB.ID, nil, nil}, {parkA.ID, nil, nil}}, rainReplay(t, in, p))
		})
	}
	{
		// A park under way hands its begun start to the museum.
		park := fixTimed(fixStop("Jardim", "Park"), 14*60, 60)
		museum := fixTimed(fixStop("Gulbenkian", "Museum"), 17*60, 60)
		in := fixIn(FixRaining, 0, fixDay(park, museum), fixDay())
		in.NowMinute, in.WetHours = 14*60+10, rainWet()
		add("a park under way swaps its start with the museum", in, func(t *testing.T, in FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			assert.Equal(t, "Swapped Jardim and Gulbenkian.", p.Steps[0].Line)
			assert.Equal(t, []rainPlace{{museum.ID, dfI32(14 * 60), dfI32(60)}, {park.ID, dfI32(17 * 60), dfI32(60)}}, rainReplay(t, in, p))
		})
	}
	{
		// The park shuts at 16:00: open at its own 14:00, known shut at the
		// museum's 17:00.
		park := fixTimed(fixStop("Jardim", "Park"), 14*60, 60)
		museum := fixTimed(fixStop("Gulbenkian", "Museum"), 17*60, 60)
		in := fixIn(FixRaining, 0, fixDay(park, museum), fixDay())
		in.NowMinute, in.WetHours = 13*60+50, rainWet(14, 15)
		in.Hours = lateCloses(map[uuid.UUID]int{park.ID: 16 * 60})
		add("a swap that puts the park where it is known shut is refused", in, func(t *testing.T, _ FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			requireRainReplace(t, p.Steps[0], park)
		})
	}
	{
		var stops []FixStop
		for i := range 5 {
			stops = append(stops, fixTimed(fixStop(fmt.Sprintf("Park %d", i+1), "Park"), int32(9*60+i*30), 30))
		}
		in := fixIn(FixRaining, 0, fixDay(stops...), fixDay())
		in.NowMinute, in.WetHours = 8*60+50, rainWet(8, 9, 10, 11)
		add("five parks and nowhere drier: the note names the dropped one", in, func(t *testing.T, _ FixInput, p FixPlan) {
			require.Len(t, p.Steps, 4)
			for i, st := range p.Steps {
				requireRainReplace(t, st, stops[i])
			}
			assert.Equal(t, []string{"Swapped Park 5 for another place."}, p.Dropped)
			assert.Equal(t, "Kept Park 1, Park 2, Park 3, Park 4: nowhere drier to put it. "+
				"Not done, to keep the changes few: Swapped Park 5 for another place.", p.Note)
		})
	}
	{
		// Swapping Y and M would push X, dry at 13:00, to 14:00-15:30.
		museum := fixTimed(fixStop("T", "Museum"), 9*60, 180)
		m := rainDur(fixStop("M", "Museum"), 30)
		x := fixStop("X", "Park")
		y := fixStop("Y", "Park")
		in := fixIn(FixRaining, 0, fixDay(museum, m, x, y), fixDay())
		in.NowMinute, in.WetHours = 9*60, rainWet(15)
		add("a swap never pushes a park it left alone into the rain", in, func(t *testing.T, in FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			requireRainReplace(t, p.Steps[0], y)
			assert.NotContains(t, fixTouched(p), x.ID)
		})
	}
	{
		// A, B, Q, X, P untimed after a 9:00-12:00 museum: A 12:15, B 14:00
		// (dry), Q 15:15, X 16:30, P 18:00. Swapping A and Q would pull B
		// to 13:30, into the rain; P, the next dry partner, wets nothing.
		museum := fixTimed(fixStop("T", "Museum"), 9*60, 180)
		a := fixStop("A", "Park")
		b := rainDur(fixStop("B", "Park"), 60)
		q := rainDur(fixStop("Q", "Museum"), 60)
		x := rainDur(fixStop("X", "Museum"), 75)
		pm := rainDur(fixStop("P", "Museum"), 180)
		in := fixIn(FixRaining, 0, fixDay(museum, a, b, q, x, pm), fixDay())
		in.NowMinute, in.WetHours = 9*60, rainWet(12, 13, 17)
		add("a swap that wets a park dry at the start takes the next partner", in, func(t *testing.T, in FixInput, p FixPlan) {
			require.Len(t, p.Steps, 1)
			assert.Equal(t, "Swapped A and P.", p.Steps[0].Line)
			assert.NotContains(t, fixTouched(p), b.ID)
		})
	}
	{
		// A, B, Q, X, P untimed after a 9:00-12:00 museum; A and B start in
		// the rain. A swaps with Q (as long, so B stays put). B with P would
		// push A to 17:15, into the rain again: refused, B is replaced.
		museum := fixTimed(fixStop("T", "Museum"), 9*60, 180)
		a := fixStop("A", "Park")
		b := rainDur(fixStop("B", "Park"), 60)
		q := fixStop("Q", "Museum")
		x := rainDur(fixStop("X", "Museum"), 75)
		pm := rainDur(fixStop("P", "Museum"), 180)
		in := fixIn(FixRaining, 0, fixDay(museum, a, b, q, x, pm), fixDay())
		in.NowMinute, in.WetHours = 9*60, rainWet(12, 13, 14, 17)
		add("a later swap never puts an earlier swapped park back in the rain", in, func(t *testing.T, in FixInput, p FixPlan) {
			require.Len(t, p.Steps, 2)
			assert.Equal(t, "Swapped A and Q.", p.Steps[0].Line)
			requireRainReplace(t, p.Steps[1], b)
			assert.NotContains(t, fixTouched(p), pm.ID)
		})
	}
	{
		var stops []FixStop
		var parks, museums []FixStop
		for i := range 6 {
			p := fixTimed(fixStop(fmt.Sprintf("Park %d", i+1), "Park"), int32(9+i)*60, 30)
			parks = append(parks, p)
			stops = append(stops, p)
		}
		for i := range 6 {
			m := fixTimed(fixStop(fmt.Sprintf("Museum %d", i+1), "Museum"), int32(16+i)*60, 30)
			museums = append(museums, m)
			stops = append(stops, m)
		}
		in := fixIn(FixRaining, 0, fixDay(stops...), fixDay())
		in.NowMinute, in.WetHours = 8*60+50, rainWet(8, 9, 10, 11, 12, 13, 14)
		add("six parks in the rain with six partners: four steps", in, func(t *testing.T, in FixInput, p FixPlan) {
			require.Len(t, p.Steps, 4)
			for i, st := range p.Steps {
				assert.Equal(t, fmt.Sprintf("Swapped %s and %s.", parks[i].Name, museums[i].Name), st.Line)
			}
			assert.Equal(t, []string{"Swapped Park 5 and Museum 5.", "Swapped Park 6 and Museum 6."}, p.Dropped)
			var want []rainPlace
			for i := range 4 {
				want = append(want, rainPlace{museums[i].ID, parks[i].Start, dfI32(30)})
			}
			want = append(want, rainPlace{parks[4].ID, parks[4].Start, dfI32(30)}, rainPlace{parks[5].ID, parks[5].Start, dfI32(30)})
			for i := range 4 {
				want = append(want, rainPlace{parks[i].ID, museums[i].Start, dfI32(30)})
			}
			want = append(want, rainPlace{museums[4].ID, museums[4].Start, dfI32(30)}, rainPlace{museums[5].ID, museums[5].Start, dfI32(30)})
			assert.Equal(t, want, rainReplay(t, in, p))
		})
	}
	return cases
}

func TestRaining(t *testing.T) {
	for _, c := range rainCases() {
		t.Run(c.name, func(t *testing.T) {
			p := PlanDayFix(c.in)
			rainInvariants(t, c.in, p)
			rainStaysDry(t, c.in, p)
			c.check(t, c.in, p)
		})
	}
}

func TestRainNeverSkips(t *testing.T) {
	for _, c := range rainCases() {
		t.Run(c.name, func(t *testing.T) {
			p := PlanDayFix(c.in)
			for _, op := range fixOps(p) {
				assert.NotEqual(t, StopSkip, op.Kind)
				assert.NotEqual(t, StopRemove, op.Kind)
			}
			for _, st := range p.Steps {
				assert.Nil(t, st.Else, "rain alone never skips")
			}
		})
	}
}

func TestOutdoorIndoorWords(t *testing.T) {
	for _, c := range []struct {
		category        string
		outdoor, indoor bool
	}{
		{"Park", true, false},
		{"Art Museum", false, true},
		{"Rooftop Bar", false, false},
		{"", false, false},
		{"Experience", false, false},
		{"Praça", true, false},
		{"Botanical Gardens", true, false},
		{"Coffee Shop", false, true},
	} {
		t.Run(c.category, func(t *testing.T) {
			assert.Equal(t, c.outdoor, IsOutdoor(c.category), "outdoor")
			assert.Equal(t, c.indoor, IsIndoor(c.category), "indoor")
		})
	}
}

// requireRainReplace checks a step asks for an indoor place in s's slot and
// keeps s when none is found.
func requireRainReplace(t *testing.T, st FixStep, s FixStop) {
	t.Helper()
	line := "Swapped " + s.Name + " for another place."
	assert.Equal(t, line, st.Line)
	assert.Empty(t, st.Ops)
	assert.Equal(t, []FixChange{{Kind: FixReplaced, StopID: s.ID, StopName: s.Name, Why: line}}, st.Changes)
	require.NotNil(t, st.Replace)
	assert.Equal(t, ReplaceNeed{StopID: s.ID, Indoor: true, Category: s.Category}, *st.Replace)
	assert.Nil(t, st.Else)
}

// rainInvariants hold for every Raining plan: at most 4 steps, the cap's
// check holds for them, every op names a touchable stop of today, a retime
// names only a timed one and gives it a start StopRetime accepts, and each
// change's Why is its step's line.
func rainInvariants(t *testing.T, in FixInput, p FixPlan) {
	t.Helper()
	assert.LessOrEqual(t, len(p.Steps), 4)
	assert.True(t, fixCheck(in)(p.Steps), "the day is consistent after the kept steps")
	today := map[uuid.UUID]FixStop{}
	for _, s := range in.Days[in.Today].Stops {
		today[s.ID] = s
	}
	for _, op := range fixOps(p) {
		s, ok := today[op.StopID]
		require.True(t, ok, "an op names a stop of today")
		assert.True(t, s.touchable(), "an op names a touchable stop")
		if op.Kind == StopRetime {
			assert.NotNil(t, s.Start, "an untimed stop is never retimed")
			require.NotNil(t, op.Start)
			assert.GreaterOrEqual(t, *op.Start, int32(0))
			assert.LessOrEqual(t, *op.Start, int32(1439))
			assert.Nil(t, op.Duration, "a swap keeps each stop's duration")
		}
	}
	for _, st := range p.Steps {
		for _, c := range st.Changes {
			assert.Equal(t, st.Line, c.Why)
		}
	}
}

// rainPlace is a stop of today as the saved trip holds it.
type rainPlace struct {
	ID         uuid.UUID
	Start, Dur *int32
}

// rainReplay plays the plan's ops through EditStops' own edits on a trip
// built from in, requires every one to be accepted, and returns today's
// stops in their new order.
func rainReplay(t *testing.T, in FixInput, p FixPlan) []rainPlace {
	t.Helper()
	var out []rainPlace
	for _, s := range rainReplayTrip(t, in, p).Days[in.Today].Stops {
		out = append(out, rainPlace{s.ID, s.StartMinute, s.DurationMinutes})
	}
	return out
}

// rainStaysDry replays the plan and checks, on the saved trip, that no
// outdoor stop it swapped is in a wet hour of today, and that no OPEN
// outdoor stop of today that was dry before the plan is wet after it.
// Slots are a stop's own times when timed, DaySlots' estimate when not. A
// stop moved off today is not checked. The wet hours are the forecast's
// with the hour of now and the next forced.
func rainStaysDry(t *testing.T, in FixInput, p FixPlan) {
	t.Helper()
	wet := make([]bool, 24)
	copy(wet, in.WetHours)
	for _, h := range []int{in.NowMinute / 60, in.NowMinute/60 + 1} {
		if h < 24 {
			wet[h] = true
		}
	}
	rained := func(sl Slot) []int {
		var out []int
		for h := max(sl.Start/60, 0); h < 24 && h*60 < sl.End; h++ {
			if wet[h] {
				out = append(out, h)
			}
		}
		return out
	}
	before := rainTestSlots(in, in.Days[in.Today].Stops)

	tr := rainReplayTrip(t, in, p)
	byID := map[uuid.UUID]FixStop{}
	for _, s := range in.Days[in.Today].Stops {
		byID[s.ID] = s
	}
	var today []FixStop
	for _, s := range tr.Days[in.Today].Stops {
		f := byID[s.ID]
		f.Start, f.Duration = s.StartMinute, s.DurationMinutes
		today = append(today, f)
	}
	after := rainTestSlots(in, today)

	for _, s := range in.Days[in.Today].Stops {
		sl, ok := before[s.ID]
		if !ok || !IsOutdoor(s.Category) || len(rained(sl)) > 0 {
			continue
		}
		if now, ok := after[s.ID]; ok {
			assert.Empty(t, rained(now), "%s was dry before the plan and is in the rain after it", s.Name)
		}
	}
	for _, st := range p.Steps {
		for _, c := range st.Changes {
			s := byID[c.StopID]
			if c.Kind != FixReordered || !IsOutdoor(s.Category) {
				continue
			}
			sl, ok := after[s.ID]
			require.True(t, ok, "a swapped stop stays on today")
			assert.Empty(t, rained(sl), "%s is in the rain after the plan", s.Name)
		}
	}
}

// rainTestSlots is when each OPEN stop happens: its own start and length
// (90 when it has none) when timed, DaySlots' estimate when not.
func rainTestSlots(in FixInput, stops []FixStop) map[uuid.UUID]Slot {
	slots := map[uuid.UUID]Slot{}
	for _, sl := range DaySlots(stops, in.DayStartMinute, in.NowMinute) {
		slots[sl.StopID] = sl
	}
	for _, s := range stops {
		if s.Open() && s.Start != nil {
			dur := int32(90)
			if s.Duration != nil {
				dur = *s.Duration
			}
			slots[s.ID] = Slot{StopID: s.ID, Start: int(*s.Start), End: int(*s.Start + dur)}
		}
	}
	return slots
}

// rainDur gives untimed s a length of its own.
func rainDur(s FixStop, dur int32) FixStop {
	s.Duration = &dur
	return s
}

// rainReplayTrip is the trip after rainReplay's edits.
func rainReplayTrip(t *testing.T, in FixInput, p FixPlan) *Trip {
	t.Helper()
	tr := &Trip{}
	for _, d := range in.Days {
		td := TripDay{ID: d.ID, DayNumber: d.Number, Date: d.Date}
		for _, s := range d.Stops {
			td.Stops = append(td.Stops, TripStop{ID: s.ID, Name: s.Name, StartMinute: s.Start, DurationMinutes: s.Duration, Status: s.Status})
		}
		renumber(td.Stops)
		tr.Days = append(tr.Days, td)
	}
	for _, op := range fixOps(p) {
		var err error
		switch op.Kind {
		case StopMoveOp:
			err = moveStop(tr, op.StopID, op.ToDayID, op.ToIndex)
		case StopRetime:
			err = retimeStop(tr, op.StopID, op.Start, op.Duration)
		default:
			t.Fatalf("unexpected op %v", op.Kind)
		}
		require.NoError(t, err)
	}
	return tr
}
