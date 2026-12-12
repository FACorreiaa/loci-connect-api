package trip

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestDaySlots(t *testing.T) {
	i32 := func(v int32) *int32 { return &v }
	stop := func(start, dur *int32, status int16) FixStop {
		return FixStop{ID: uuid.New(), Start: start, Duration: dur, Status: status}
	}
	type want struct {
		start, end int
		timed      bool
	}
	tests := []struct {
		name  string
		stops []FixStop
		day   *int32
		now   int
		want  []want
	}{
		{
			"two untimed, now 08:00",
			[]FixStop{stop(nil, nil, 0), stop(nil, nil, 0)},
			nil, 480,
			[]want{{540, 630, false}, {645, 735, false}},
		},
		{
			"day start 630",
			[]FixStop{stop(nil, nil, 0)},
			i32(630), 480,
			[]want{{630, 720, false}},
		},
		{
			"now 14:00 pushes cursor",
			[]FixStop{stop(nil, nil, 0)},
			nil, 840,
			[]want{{840, 930, false}},
		},
		{
			"timed short then untimed long, both clamped",
			[]FixStop{stop(i32(840), i32(10), 1), stop(nil, i32(600), 0)},
			nil, 480,
			[]want{{840, 870, true}, {885, 1125, false}},
		},
		{
			"untimed after a past timed stop starts at now",
			[]FixStop{stop(i32(480), nil, 0), stop(nil, nil, 0)},
			nil, 840,
			[]want{{480, 570, true}, {840, 930, false}},
		},
		{
			"timed stop without duration gets 90",
			[]FixStop{stop(i32(600), nil, 0)},
			nil, 480,
			[]want{{600, 690, true}},
		},
		{
			"done and skipped take no time",
			[]FixStop{stop(nil, nil, 0), stop(nil, nil, StopStatusDone), stop(i32(700), nil, StopStatusSkipped), stop(nil, nil, 0)},
			nil, 480,
			[]want{{540, 630, false}, {645, 735, false}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := DaySlots(tc.stops, tc.day, tc.now)
			require.Len(t, got, len(tc.want))
			for i, w := range tc.want {
				require.Equal(t, w.start, got[i].Start)
				require.Equal(t, w.end, got[i].End)
				require.Equal(t, w.timed, got[i].Timed)
			}
		})
	}
	// Slots follow the OPEN stops, in order.
	a, d, b := stop(nil, nil, 0), stop(nil, nil, StopStatusDone), stop(nil, nil, 0)
	got := DaySlots([]FixStop{a, d, b}, nil, 0)
	require.Equal(t, []uuid.UUID{a.ID, b.ID}, []uuid.UUID{got[0].StopID, got[1].StopID})
}
