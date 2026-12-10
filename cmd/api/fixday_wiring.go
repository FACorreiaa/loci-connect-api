package api

import (
	"context"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/gamification"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/placecheck"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
)

// The trip handler's FixDay is answered by the trip action service.
var _ trip.DayFixer = (*tripaction.Service)(nil)

// fixConfig is "Fix my day"'s switches, all off by default:
//
//	FIX_MY_DAY_ENABLED        the fix: chips (FixDay), typed fixes in chat,
//	                          fix_day cards and Ask Loci's fix_day (default off)
//	FIX_DAY_LLM_PICK_ENABLED  a model picks a replacement among the finder's
//	                          (default off)
//	FIX_DAY_RAIN_THRESHOLD    chance of rain, in percent, from which an hour
//	                          is wet (default 60)
func fixConfig() tripaction.FixConfig {
	return tripaction.FixConfig{
		Enabled:       envFlag("FIX_MY_DAY_ENABLED", false),
		LLMPick:       envFlag("FIX_DAY_LLM_PICK_ENABLED", false),
		RainThreshold: envInt("FIX_DAY_RAIN_THRESHOLD", 60),
	}
}

// dayFinisher pays for a day a fix's skip finished. gamification and trip do
// not import each other, so the mapping lives here.
type dayFinisher struct{ g *gamification.Service }

func (f dayFinisher) FinishDayIfDone(ctx context.Context, userID, tripID, dayID uuid.UUID) (trip.DayFinish, error) {
	res, err := f.g.FinishDayIfDone(ctx, userID, tripID, dayID)
	if err != nil {
		return trip.DayFinish{}, err
	}
	return dayFinishOf(res), nil
}

// dayFinishOf maps a day's result as MarkStop does (gamification field.go):
// the day counts as finished only when it paid.
func dayFinishOf(res gamification.DayResult) trip.DayFinish {
	return trip.DayFinish{
		PointsAwarded: res.Points,
		DayFinished:   res.Points > 0,
		TripFinished:  res.TripCompleted,
		Unlocked:      res.Unlocked,
	}
}

// newDayFinisher is the fix's DayFinisher, or a nil interface when points
// are not built.
func newDayFinisher(g *gamification.Service) tripaction.DayFinisher {
	if g == nil {
		return nil
	}
	return dayFinisher{g: g}
}

// heldHours is the fix's opening hours: the stop checks' planner, or a nil
// interface when PLACE_CHECK_ENABLED is off (hours unknown).
func heldHours(p *placecheck.Planner) tripaction.HeldHours {
	if p == nil {
		return nil
	}
	return p
}
