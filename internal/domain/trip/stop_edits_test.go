package trip

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func editTrip() (*Trip, []uuid.UUID, []uuid.UUID) {
	days := []uuid.UUID{uuid.New(), uuid.New()}
	stops := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	return &Trip{Days: []TripDay{
		{ID: days[0], DayNumber: 1, Stops: []TripStop{{ID: stops[0], Name: "A"}, {ID: stops[1], Name: "B", OrderIndex: 1}}},
		{ID: days[1], DayNumber: 2, Stops: []TripStop{{ID: stops[2], Name: "C"}}},
	}}, days, stops
}

func names(d TripDay) []string {
	out := []string{}
	for i, s := range d.Stops {
		if int(s.OrderIndex) != i {
			return []string{"bad order index"}
		}
		out = append(out, s.Name)
	}
	return out
}

func TestStopEdits(t *testing.T) {
	tr, days, _ := editTrip()
	require.NoError(t, addStop(tr, days[1], TripStop{Name: "D"}))
	require.Equal(t, []string{"C", "D"}, names(tr.Days[1]))
	require.ErrorIs(t, addStop(tr, uuid.New(), TripStop{Name: "X"}), ErrDayNotFound)

	tr, _, stops := editTrip()
	got, err := removeStop(tr, stops[0])
	require.NoError(t, err)
	require.Equal(t, "A", got.Name)
	require.Equal(t, []string{"B"}, names(tr.Days[0]))
	_, err = removeStop(tr, stops[0])
	require.ErrorIs(t, err, ErrStopNotFound)
	require.ErrorIs(t, err, ErrInvalidEdit)

	tr, _, stops = editTrip()
	require.NoError(t, replaceStop(tr, stops[1], TripStop{Name: "B2"}))
	require.Equal(t, []string{"A", "B2"}, names(tr.Days[0]))

	tr, days, stops = editTrip()
	require.NoError(t, moveStop(tr, stops[0], days[1], 1))
	require.Equal(t, []string{"B"}, names(tr.Days[0]))
	require.Equal(t, []string{"C", "A"}, names(tr.Days[1]))
	require.Equal(t, stops[0], tr.Days[1].Stops[1].ID, "a moved stop keeps its id")

	tr, days, stops = editTrip()
	require.NoError(t, moveStop(tr, stops[1], days[0], 0), "within a day")
	require.Equal(t, []string{"B", "A"}, names(tr.Days[0]))
	require.NoError(t, moveStop(tr, stops[1], days[1], 99), "past the end appends")
	require.Equal(t, []string{"C", "B"}, names(tr.Days[1]))
	require.ErrorIs(t, moveStop(tr, stops[1], uuid.New(), 0), ErrDayNotFound)

	s, d := FindStop(tr, stops[2])
	require.Equal(t, "C", s.Name)
	require.Equal(t, int32(2), d.DayNumber)
	require.Nil(t, FindDay(tr, uuid.New()))
}

func TestAddStopAfter(t *testing.T) {
	tr, days, stops := editTrip()
	require.NoError(t, addStopAfter(tr, days[0], stops[0], TripStop{Name: "Lunch"}))
	require.Equal(t, []string{"A", "Lunch", "B"}, names(tr.Days[0]), "lands directly after the anchor")

	tr, days, stops = editTrip()
	require.NoError(t, addStopAfter(tr, days[0], stops[1], TripStop{Name: "Dinner"}))
	require.Equal(t, []string{"A", "B", "Dinner"}, names(tr.Days[0]), "after the last stop is the end of the day")

	// The anchor has to be on the day named: a stale client that still shows a
	// stop on the day it was moved off must not add somewhere unexpected.
	tr, days, stops = editTrip()
	err := addStopAfter(tr, days[1], stops[0], TripStop{Name: "X"})
	require.ErrorIs(t, err, ErrStopNotFound)
	require.ErrorIs(t, err, ErrInvalidEdit)
	require.Equal(t, []string{"C"}, names(tr.Days[1]), "a refused edit changes nothing")

	require.ErrorIs(t, addStopAfter(tr, uuid.New(), stops[0], TripStop{Name: "X"}), ErrDayNotFound)
}

func datedTrip(n int) (*Trip, []uuid.UUID) {
	tr := &Trip{CityName: "Porto"}
	var ids []uuid.UUID
	for i := 0; i < n; i++ {
		d := time.Date(2026, 6, 1+i, 0, 0, 0, 0, time.UTC)
		id := uuid.New()
		ids = append(ids, id)
		tr.Days = append(tr.Days, TripDay{ID: id, DayNumber: int32(i + 1), Date: &d, CityName: "Porto"})
	}
	return tr, ids
}

func dayDates(tr *Trip) []string {
	out := []string{}
	for _, d := range tr.Days {
		if d.Date == nil {
			out = append(out, "-")
			continue
		}
		out = append(out, d.Date.Format("2006-01-02"))
	}
	return out
}

func TestAddDayAppends(t *testing.T) {
	tr, _ := datedTrip(2)
	d, err := addDay(tr, nil)
	require.NoError(t, err)
	require.Len(t, tr.Days, 3)
	for i, day := range tr.Days {
		require.Equal(t, int32(i+1), day.DayNumber)
	}
	require.Equal(t, "2026-06-03", d.Date.Format("2006-01-02"))
	require.Equal(t, uuid.Nil, d.ID)
	require.Equal(t, "Porto", d.CityName)
	require.Empty(t, d.Stops)
	require.Equal(t, 1, tr.dayDelta)
}

func TestAddDayAfterShiftsDates(t *testing.T) {
	tr, ids := datedTrip(2)
	_, err := addDay(tr, &ids[0])
	require.NoError(t, err)
	require.Equal(t, []string{"2026-06-01", "2026-06-02", "2026-06-03"}, dayDates(tr))
	require.Equal(t, ids[1], tr.Days[2].ID)
	require.Equal(t, int32(3), tr.Days[2].DayNumber)
	_, err = addDay(tr, ptr(uuid.New()))
	require.ErrorIs(t, err, ErrDayNotFound)
}

func ptr[T any](v T) *T { return &v }

func TestRemoveDayRenumbers(t *testing.T) {
	tr, ids := datedTrip(3)
	require.NoError(t, removeDay(tr, ids[1]))
	require.Len(t, tr.Days, 2)
	require.Equal(t, int32(1), tr.Days[0].DayNumber)
	require.Equal(t, int32(2), tr.Days[1].DayNumber)
	require.Equal(t, []string{"2026-06-01", "2026-06-02"}, dayDates(tr))
	require.Equal(t, -1, tr.dayDelta)
	require.ErrorIs(t, removeDay(tr, uuid.New()), ErrDayNotFound)
}

func TestRemoveLastDayRefused(t *testing.T) {
	tr, ids := datedTrip(1)
	require.ErrorIs(t, removeDay(tr, ids[0]), ErrInvalidEdit)
	require.Len(t, tr.Days, 1)
}

func TestDayOpsRefuseMultiCity(t *testing.T) {
	tr, ids := datedTrip(2)
	tr.Cities = []TripCity{{CityName: "Porto"}, {CityName: "Lisbon"}}
	_, err := addDay(tr, nil)
	require.ErrorIs(t, err, ErrInvalidEdit)
	require.ErrorIs(t, removeDay(tr, ids[0]), ErrInvalidEdit)
	require.Len(t, tr.Days, 2)
}

func TestSetStopNote(t *testing.T) {
	tr, _, stops := editTrip()
	require.NoError(t, setStopNote(tr, stops[0], "  ask for the window seat \n"))
	s, _ := FindStop(tr, stops[0])
	require.Equal(t, "ask for the window seat", s.UserNote)
	require.Equal(t, "note", tr.ChangeSource)

	tr, _, stops = editTrip()
	require.ErrorIs(t, setStopNote(tr, stops[0], strings.Repeat("é", 2001)), ErrInvalidEdit)
	require.NoError(t, setStopNote(tr, stops[0], strings.Repeat("é", 2000)))
	require.ErrorIs(t, setStopNote(tr, uuid.New(), "x"), ErrStopNotFound)
}

func TestSetStopLocked(t *testing.T) {
	tests := []struct {
		name   string
		before bool
		locked bool
	}{
		{"lock", false, true},
		{"unlock", true, false},
		{"lock a locked stop", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr, _, stops := editTrip()
			tr.Days[0].Stops[0].Locked = tt.before
			require.NoError(t, setStopLocked(tr, stops[0], tt.locked))
			s, _ := FindStop(tr, stops[0])
			require.Equal(t, tt.locked, s.Locked)
			require.Equal(t, "lock", tr.ChangeSource)
			other, _ := FindStop(tr, stops[1])
			require.False(t, other.Locked, "another stop changed")
		})
	}
	tr, _, _ := editTrip()
	require.ErrorIs(t, setStopLocked(tr, uuid.New(), true), ErrStopNotFound)
}

// A replacement is another place: it takes the old stop's position in the
// day, not its note or its lock.
func TestReplaceStopDropsNoteAndLock(t *testing.T) {
	tr, _, stops := editTrip()
	tr.Days[0].Stops[0].UserNote = "book ahead"
	tr.Days[0].Stops[0].Locked = true
	require.NoError(t, replaceStop(tr, stops[0], TripStop{Name: "Z"}))
	got := tr.Days[0].Stops[0]
	require.Equal(t, "Z", got.Name)
	require.Empty(t, got.UserNote)
	require.False(t, got.Locked)
}

func TestMoveStopKeepsLock(t *testing.T) {
	tr, days, stops := editTrip()
	tr.Days[0].Stops[0].Locked = true
	require.NoError(t, moveStop(tr, stops[0], days[1], 1))
	s, d := FindStop(tr, stops[0])
	require.Equal(t, days[1], d.ID)
	require.True(t, s.Locked, "a lock does not stop the traveller moving the stop, and moving does not unlock it")
}

func TestEditStopsIsAllOrNothing(t *testing.T) {
	svc, mem, uid, tid := newServiceFixture()
	day1 := uuid.New()
	mem.trip.Days = []TripDay{{ID: day1, DayNumber: 1, Stops: []TripStop{{ID: uuid.New(), Name: "A"}}}}
	ops := []StopOp{
		{Kind: StopAdd, DayID: day1, Stop: TripStop{Name: "B"}},
		{Kind: StopAdd, DayID: day1, Stop: TripStop{Name: "C"}},
		{Kind: StopRemove, StopID: uuid.New()},
	}
	_, err := svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: "ai_edit"}, ops)
	require.ErrorIs(t, err, ErrStopNotFound)
	require.Zero(t, mem.saves)

	_, err = svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: "ai_edit"}, nil)
	require.ErrorIs(t, err, ErrInvalidEdit)
	require.Zero(t, mem.saves)

	_, err = svc.EditStops(context.Background(), uid, tid, 3, EditMeta{}, []StopOp{{Kind: 99}})
	require.ErrorIs(t, err, ErrInvalidEdit)
	require.Zero(t, mem.saves)
}

func TestEditStopsLaterOpsSeeEarlierOnes(t *testing.T) {
	svc, mem, uid, tid := newServiceFixture()
	day1, day2 := uuid.New(), uuid.New()
	mem.trip.Days = []TripDay{{ID: day1, DayNumber: 1}, {ID: day2, DayNumber: 2}}
	added := uuid.New()
	actor := uid
	got, err := svc.EditStops(context.Background(), uid, tid, 3,
		EditMeta{Source: "ai_edit", Summary: "Added X", ActorID: actor},
		[]StopOp{
			{Kind: StopAdd, DayID: day1, Stop: TripStop{ID: added, Name: "X"}},
			{Kind: StopMoveOp, StopID: added, ToDayID: day2, ToIndex: 0},
		})
	require.NoError(t, err)
	require.Equal(t, 1, mem.saves)
	require.Empty(t, got.Days[0].Stops)
	require.Equal(t, []string{"X"}, names(got.Days[1]))
	require.Equal(t, "ai_edit", got.ChangeSource)
	require.Equal(t, "Added X", got.ChangeSummary)
	require.NotNil(t, got.ActorID)
	require.Equal(t, actor, *got.ActorID)
}

// A nil stop id names no stop the trip has, but it does name a stop added
// earlier in the same batch, whose id is nil until it is saved.
func TestEditStopsRefusesANilStopID(t *testing.T) {
	for _, kind := range []StopOpKind{StopRemove, StopReplace, StopMoveOp} {
		svc, mem, uid, tid := newServiceFixture()
		day1 := uuid.New()
		mem.trip.Days = []TripDay{{ID: day1, DayNumber: 1}}
		ops := []StopOp{
			{Kind: StopAdd, DayID: day1, Stop: TripStop{Name: "B"}},
			{Kind: kind, Stop: TripStop{Name: "C"}, ToDayID: day1},
		}
		_, err := svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: "ai_edit"}, ops)
		require.ErrorIs(t, err, ErrInvalidEdit, "kind %d", kind)
		require.Zero(t, mem.saves)
	}
}

func retimeFixture() (*Service, *memTrips, uuid.UUID, uuid.UUID, uuid.UUID) {
	svc, mem, uid, tid := newServiceFixture()
	stop := uuid.New()
	mem.trip.Days = []TripDay{{ID: uuid.New(), DayNumber: 1, Stops: []TripStop{
		{ID: stop, Name: "A", StartMinute: ptr[int32](600), DurationMinutes: ptr[int32](90)},
	}}}
	return svc, mem, uid, tid, stop
}

func TestStopRetimeKeepsWhatIsNil(t *testing.T) {
	svc, _, uid, tid, stop := retimeFixture()
	got, err := svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: FixSource},
		[]StopOp{{Kind: StopRetime, StopID: stop, Start: ptr[int32](660)}})
	require.NoError(t, err)
	s, _ := FindStop(got, stop)
	require.Equal(t, int32(660), *s.StartMinute)
	require.Equal(t, int32(90), *s.DurationMinutes, "a nil duration keeps the current one")

	svc, _, uid, tid, stop = retimeFixture()
	got, err = svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: FixSource},
		[]StopOp{{Kind: StopRetime, StopID: stop, Duration: ptr[int32](45)}})
	require.NoError(t, err)
	s, _ = FindStop(got, stop)
	require.Equal(t, int32(600), *s.StartMinute, "a nil start keeps the current one")
	require.Equal(t, int32(45), *s.DurationMinutes)
}

func TestStopRetimeRefusesOutOfRange(t *testing.T) {
	for name, op := range map[string]StopOp{
		"start 1440": {Kind: StopRetime, Start: ptr[int32](1440)},
		"start -1":   {Kind: StopRetime, Start: ptr[int32](-1)},
		"duration 0": {Kind: StopRetime, Duration: ptr[int32](0)},
		"duration 1441, start in range": {
			Kind: StopRetime, Start: ptr[int32](700), Duration: ptr[int32](1441),
		},
	} {
		svc, mem, uid, tid, stop := retimeFixture()
		op.StopID = stop
		_, err := svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: FixSource}, []StopOp{op})
		require.ErrorIs(t, err, ErrInvalidEdit, name)
		require.Zero(t, mem.saves, name)
	}

	svc, _, uid, tid, stop := retimeFixture()
	got, err := svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: FixSource},
		[]StopOp{{Kind: StopRetime, StopID: stop, Start: ptr[int32](1439), Duration: ptr[int32](1440)}})
	require.NoError(t, err, "the bounds themselves are allowed")
	s, _ := FindStop(got, stop)
	require.Equal(t, int32(1439), *s.StartMinute)
	require.Equal(t, int32(1440), *s.DurationMinutes)
}

func TestStopSkipNeedsAnOpenStop(t *testing.T) {
	for _, status := range []int16{StopStatusDone, StopStatusSkipped} {
		svc, mem, uid, tid := newServiceFixture()
		stop := uuid.New()
		mem.trip.Days = []TripDay{{ID: uuid.New(), DayNumber: 1, Stops: []TripStop{{ID: stop, Name: "A", Status: status}}}}
		_, err := svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: FixSource},
			[]StopOp{{Kind: StopSkip, StopID: stop}})
		require.ErrorIs(t, err, ErrStopNotOpen, "status %d", status)
		require.ErrorIs(t, err, ErrInvalidEdit, "status %d", status)
		require.Zero(t, mem.saves)
	}

	for _, status := range []int16{0, 1} {
		svc, mem, uid, tid := newServiceFixture()
		day, stop := uuid.New(), uuid.New()
		mem.trip.Days = []TripDay{{ID: day, DayNumber: 1, Stops: []TripStop{{ID: stop, Name: "A", Status: status}}}}
		got, err := svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: FixSource},
			[]StopOp{{Kind: StopSkip, StopID: stop}})
		require.NoError(t, err, "status %d is open", status)
		s, d := FindStop(got, stop)
		require.Equal(t, day, d.ID, "a skipped stop stays on its day")
		require.Equal(t, StopStatusSkipped, s.Status)
		require.Equal(t, []uuid.UUID{stop}, got.skipIDs)
	}
}

func TestStopSkipOnlyInAFix(t *testing.T) {
	svc, mem, uid, tid := newServiceFixture()
	stop := uuid.New()
	mem.trip.Days = []TripDay{{ID: uuid.New(), DayNumber: 1, Stops: []TripStop{{ID: stop, Name: "A"}}}}
	_, err := svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: "ai_edit"},
		[]StopOp{{Kind: StopSkip, StopID: stop}})
	require.ErrorIs(t, err, ErrInvalidEdit)
	require.Zero(t, mem.saves)
}

// A retime between the fix's plan and its write meets a stop the traveller
// has since ticked: it is refused, and the fix plans again.
func TestStopRetimeNeedsAnOpenStop(t *testing.T) {
	for _, status := range []int16{StopStatusDone, StopStatusSkipped} {
		svc, mem, uid, tid, stop := retimeFixture()
		mem.trip.Days[0].Stops[0].Status = status
		_, err := svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: FixSource},
			[]StopOp{{Kind: StopRetime, StopID: stop, Start: ptr[int32](660)}})
		require.ErrorIs(t, err, ErrStopNotOpen, "status %d", status)
		require.Zero(t, mem.saves)
		require.Equal(t, int32(600), *mem.trip.Days[0].Stops[0].StartMinute, "nothing changed")
	}

	// A stop the same batch skipped is no longer open either.
	svc, mem, uid, tid, stop := retimeFixture()
	_, err := svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: FixSource},
		[]StopOp{{Kind: StopSkip, StopID: stop}, {Kind: StopRetime, StopID: stop, Duration: ptr[int32](30)}})
	require.ErrorIs(t, err, ErrStopNotOpen)
	require.Zero(t, mem.saves)
}

// Untimed stops never get a time; their duration may still change.
func TestStopRetimeNeverTimesAnUntimedStop(t *testing.T) {
	untimed := func() (*Service, *memTrips, uuid.UUID, uuid.UUID, uuid.UUID) {
		svc, mem, uid, tid, stop := retimeFixture()
		mem.trip.Days[0].Stops[0].StartMinute = nil
		return svc, mem, uid, tid, stop
	}

	svc, mem, uid, tid, stop := untimed()
	_, err := svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: FixSource},
		[]StopOp{{Kind: StopRetime, StopID: stop, Start: ptr[int32](660), Duration: ptr[int32](45)}})
	require.ErrorIs(t, err, ErrInvalidEdit)
	require.NotErrorIs(t, err, ErrStopNotOpen)
	require.Zero(t, mem.saves)
	require.Nil(t, mem.trip.Days[0].Stops[0].StartMinute)
	require.Equal(t, int32(90), *mem.trip.Days[0].Stops[0].DurationMinutes, "nothing changed")

	svc, _, uid, tid, stop = untimed()
	got, err := svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: FixSource},
		[]StopOp{{Kind: StopRetime, StopID: stop, Duration: ptr[int32](45)}})
	require.NoError(t, err)
	s, _ := FindStop(got, stop)
	require.Nil(t, s.StartMinute, "still untimed")
	require.Equal(t, int32(45), *s.DurationMinutes)
}

// R12d: a fix never moves or replaces a stop the traveller has marked since
// it planned; other edits still may.
func TestFixReplaceAndMoveNeedAnOpenStop(t *testing.T) {
	run := func(status int16, source, kind string) (int, error) {
		svc, mem, uid, tid := newServiceFixture()
		stop, other := uuid.New(), uuid.New()
		mem.trip.Days = []TripDay{
			{ID: uuid.New(), DayNumber: 1, Stops: []TripStop{{ID: stop, Name: "A", Status: status}}},
			{ID: other, DayNumber: 2},
		}
		op := StopOp{Kind: StopReplace, StopID: stop, Stop: TripStop{Name: "B"}}
		if kind == "move" {
			op = StopOp{Kind: StopMoveOp, StopID: stop, ToDayID: other}
		}
		_, err := svc.EditStops(context.Background(), uid, tid, 3, EditMeta{Source: source}, []StopOp{op})
		return mem.saves, err
	}
	for _, kind := range []string{"replace", "move"} {
		for _, status := range []int16{StopStatusDone, StopStatusSkipped} {
			saves, err := run(status, FixSource, kind)
			require.ErrorIs(t, err, ErrStopNotOpen, "a fix's %s of status %d", kind, status)
			require.Zero(t, saves)

			saves, err = run(status, "ai_edit", kind)
			require.NoError(t, err, "an ai_edit %s of status %d", kind, status)
			require.Equal(t, 1, saves)
		}
		for _, status := range []int16{0, 1} {
			_, err := run(status, FixSource, kind)
			require.NoError(t, err, "a fix's %s of an open stop (%d)", kind, status)
		}
	}
}
