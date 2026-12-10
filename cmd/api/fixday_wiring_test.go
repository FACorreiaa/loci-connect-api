package api

import (
	"context"
	"io"
	"log/slog"
	"testing"

	achievementv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/achievement"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/gamification"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
)

// A day a fix's skip finished pays as MarkStop pays (gamification
// field.go): the points, finished only when they were paid, the trip's
// completion and what unlocked.
func TestDayFinisherMapsLikeMarkStop(t *testing.T) {
	unlocked := []*achievementv1.Achievement{{Id: "day-walker"}}
	cases := []struct {
		name string
		in   gamification.DayResult
		want trip.DayFinish
	}{
		{
			"paid, trip done",
			gamification.DayResult{Result: gamification.Result{Points: 40, Unlocked: unlocked}, TripCompleted: true},
			trip.DayFinish{PointsAwarded: 40, DayFinished: true, TripFinished: true, Unlocked: unlocked},
		},
		{
			"paid",
			gamification.DayResult{Result: gamification.Result{Points: 25}},
			trip.DayFinish{PointsAwarded: 25, DayFinished: true},
		},
		{"paid before, or not finished", gamification.DayResult{}, trip.DayFinish{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, c.want, dayFinishOf(c.in))
		})
	}

	// Points off: FinishDayIfDone answers zero without reading anything.
	var f tripaction.DayFinisher = dayFinisher{g: gamification.NewService(nil, nil, nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)), false)}
	got, err := f.FinishDayIfDone(context.Background(), uuid.New(), uuid.New(), uuid.New())
	require.NoError(t, err)
	require.Equal(t, trip.DayFinish{}, got)
}

// A dependency that is not built is a nil interface, never a nil pointer
// inside one: the fix checks != nil.
func TestFixDepsAreNilWhenNotBuilt(t *testing.T) {
	require.Nil(t, newDayFinisher(nil))
	require.NotNil(t, newDayFinisher(gamification.NewService(nil, nil, nil, nil, false)))
	require.Nil(t, heldHours(nil))
}
