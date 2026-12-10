package placecheck

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/pkg/transit"
)

// failingFinder fails the test if the map is asked anything.
type failingFinder struct{ t *testing.T }

func (f failingFinder) FindPlaces(context.Context, []transit.PlaceQuery, transit.LatLon) ([]transit.PlaceMatch, error) {
	f.t.Error("the map was asked, Held must never ask it")
	return nil, nil
}

func TestHeldNeverAsksTheMap(t *testing.T) {
	store := held(map[string]string{"cafe": always})
	p := NewPlanner(NewService(failingFinder{t}, store), nil, nil)
	days := planFrom(tuesday, []Stop{visit("cafe", 540, 60), visit("unheld", 600, 30)})

	check := p.Held(context.Background(), days)
	p.Wait()

	require.Equal(t, StatusChecked, check(0, days[0].Stops[0]).Status)
	require.Equal(t, StatusUnchecked, check(0, days[0].Stops[1]).Status)
}

func TestHeldWithNothingHeldIsNeverNil(t *testing.T) {
	p := newPlanner(&fakeStore{}, &fakeFinder{}, nil)
	check := p.Held(context.Background(), planFrom(tuesday, []Stop{{Name: "a note"}}))
	require.NotNil(t, check)
	require.Equal(t, Check{}, check(0, Stop{Name: "a note"}))
}

func TestHeldOnANilPlannerKnowsNothing(t *testing.T) {
	var p *Planner
	days := planFrom(tuesday, []Stop{visit("cafe", 540, 60)})

	c := p.Held(context.Background(), days)(0, days[0].Stops[0])

	require.Equal(t, Check{}, c)
	require.False(t, KnownShut(c))
	require.False(t, KnownOpen(c, true))
	require.False(t, KnownOpen(c, false))
}

func TestKnownShutIgnoresUncertainHolidays(t *testing.T) {
	shut := Check{Status: StatusChecked, Hours: HoursShutThatDay}
	require.True(t, KnownShut(shut))

	shut.HolidayHoursUnknown = true
	require.False(t, KnownShut(shut))
}

func TestKnownShutIsAnyHoursThatContradictTheVisit(t *testing.T) {
	for _, h := range []Hours{HoursShutThatDay, HoursOpensLater, HoursClosesEarly, HoursShutByThen} {
		require.True(t, KnownShut(Check{Status: StatusChecked, Hours: h}), "hours %d", h)
		require.False(t, KnownShut(Check{Status: StatusChecked, Hours: h, HolidayHoursUnknown: true}), "uncertain holiday, hours %d", h)
		require.False(t, KnownShut(Check{Status: StatusNotFound, Hours: h}), "not found, hours %d", h)
	}
	for _, h := range []Hours{HoursOpen, HoursOpenThatDay, HoursNotListed, HoursUnreadable, HoursListed} {
		require.False(t, KnownShut(Check{Status: StatusChecked, Hours: h}), "hours %d", h)
	}
}

func TestKnownOpen(t *testing.T) {
	require.True(t, KnownOpen(Check{Status: StatusChecked, Hours: HoursOpen}, true))
	require.False(t, KnownOpen(Check{Status: StatusChecked, Hours: HoursOpenThatDay}, true))
	require.True(t, KnownOpen(Check{Status: StatusChecked, Hours: HoursOpenThatDay}, false))
	require.False(t, KnownOpen(Check{Status: StatusChecked, Hours: HoursOpen}, false))
	require.False(t, KnownOpen(Check{Status: StatusChecked, Hours: HoursOpen, Holiday: "Easter"}, true))
	require.False(t, KnownOpen(Check{Status: StatusChecked, Hours: HoursOpen, HolidayHoursUnknown: true}, true))
	require.False(t, KnownOpen(Check{Status: StatusNotFound, Hours: HoursOpen}, true))
}

func TestLaterDay(t *testing.T) {
	// Monday 13 .. Sunday 19 April; today is Tuesday the 14th.
	stop := visit("museum", 660, 90)
	timed := func(id string) Stop { return visit(id, 600, 120) }

	// evalOn answers by day index: openOn open, shutOn known shut, the rest
	// unverified.
	evalOn := func(openOn, shutOn []int) func(int, Stop) Check {
		return func(day int, _ Stop) Check {
			for _, d := range openOn {
				if d == day {
					return Check{Status: StatusChecked, Hours: HoursOpen}
				}
			}
			for _, d := range shutOn {
				if d == day {
					return Check{Status: StatusChecked, Hours: HoursShutThatDay}
				}
			}
			return Check{}
		}
	}

	tests := []struct {
		name      string
		from      int // the day the stop is on; 1 (today) when left zero
		mutate    func(days []Day)
		eval      func(int, Stop) Check
		needOpen  bool
		wantTo    int
		wantIndex int
		wantOK    bool
	}{
		{
			name:     "skips a fixed day nearer than the next open one",
			mutate:   func(d []Day) { d[2].Fixed = true },
			eval:     evalOn([]int{2, 3}, nil),
			needOpen: true, wantTo: 3, wantIndex: 0, wantOK: true,
		},
		{
			name:     "skips a past day even when it is the only one open",
			eval:     evalOn([]int{0}, nil),
			needOpen: true, wantOK: false,
		},
		{
			name: "skips a day dated today even when it is the only one open",
			from: 2,
			eval: evalOn([]int{1}, nil), needOpen: true, wantOK: false,
		},
		{
			name: "skips a day dated today without needOpen too",
			from: 2,
			eval: evalOn(nil, []int{3, 4, 5, 6}), needOpen: false, wantOK: false,
		},
		{
			name:     "skips another city",
			mutate:   func(d []Day) { d[2].City = "porto" },
			eval:     evalOn([]int{2, 3}, nil),
			needOpen: true, wantTo: 3, wantIndex: 0, wantOK: true,
		},
		{
			name:     "refuses a day where the visit overlaps a timed stop",
			mutate:   func(d []Day) { d[2].Stops = []Stop{timed("tower")} },
			eval:     evalOn([]int{2, 3}, nil),
			needOpen: true, wantTo: 3, wantIndex: 0, wantOK: true,
		},
		{
			name:     "takes the nearer of two candidates",
			eval:     evalOn([]int{2, 4}, nil),
			needOpen: true, wantTo: 2, wantIndex: 0, wantOK: true,
		},
		{
			name:     "needOpen skips an unverified nearer day",
			eval:     evalOn([]int{3}, nil),
			needOpen: true, wantTo: 3, wantIndex: 0, wantOK: true,
		},
		{
			name:     "without needOpen the unverified day is taken",
			eval:     evalOn([]int{3}, nil),
			needOpen: false, wantTo: 2, wantIndex: 0, wantOK: true,
		},
		{
			name:     "without needOpen a known-shut day is still refused",
			eval:     evalOn(nil, []int{2}),
			needOpen: false, wantTo: 3, wantIndex: 0, wantOK: true,
		},
		{
			name: "without needOpen a day shut by then is still refused",
			eval: func(day int, _ Stop) Check {
				return map[bool]Check{true: {Status: StatusChecked, Hours: HoursShutByThen}, false: {}}[day == 2]
			},
			needOpen: false, wantTo: 3, wantIndex: 0, wantOK: true,
		},
		{
			name:   "index is where the start time falls among the day's stops",
			mutate: func(d []Day) { d[2].Stops = []Stop{visit("a", 480, 30), visit("b", 900, 30)} },
			eval:   evalOn([]int{2}, nil), needOpen: true, wantTo: 2, wantIndex: 1, wantOK: true,
		},
		{
			name:     "nothing qualifies",
			eval:     evalOn(nil, []int{2, 3, 4, 5, 6}),
			needOpen: true, wantOK: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			days := planFrom(tuesday.AddDate(0, 0, -1), make([][]Stop, 7)...)
			from := tc.from
			if from == 0 {
				from = 1
			}
			days[from].Stops = []Stop{stop}
			if tc.mutate != nil {
				tc.mutate(days)
			}
			to, index, ok := LaterDay(days, from, stop, tc.eval, tuesday, tc.needOpen)
			require.Equal(t, tc.wantOK, ok)
			if ok {
				require.Equal(t, tc.wantTo, to)
				require.Equal(t, tc.wantIndex, index)
			}
		})
	}
}

func TestLaterDayWithoutADateIsRefused(t *testing.T) {
	days := planFrom(tuesday, []Stop{visit("a", 600, 30)}, nil)
	days[1].Date = nil
	_, _, ok := LaterDay(days, 0, days[0].Stops[0], func(int, Stop) Check { return Check{} }, tuesday, false)
	require.False(t, ok)
}
