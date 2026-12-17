package api

import (
	"context"
	"log/slog"
	"os"
	"strings"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/gamification"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/localcontext"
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
//	                          is wet (default 60, held to 1..100)
func fixConfig(logger *slog.Logger) tripaction.FixConfig {
	return tripaction.FixConfig{
		Enabled:       envFlag("FIX_MY_DAY_ENABLED", false),
		LLMPick:       envFlag("FIX_DAY_LLM_PICK_ENABLED", false),
		RainThreshold: rainThreshold(envInt("FIX_DAY_RAIN_THRESHOLD", 60), logger),
	}
}

// fixMyDayOn is the switch that gates FixDay, and what GetEntitlements reports
// as fix_my_day: the flag, and a fixer to answer it.
func fixMyDayOn(fix tripaction.FixConfig, fixer *tripaction.Service) bool {
	return fix.Enabled && fixer != nil
}

// tripProgressOn is the switch that gates GetTripProgress and MarkSeenStops,
// and what GetEntitlements reports as trip_progress: the flag, and a handler
// to answer them.
func tripProgressOn(on bool, h *gamification.Handler) bool {
	return on && h != nil
}

// rainThreshold holds a percentage to 1..100, warning when it had to.
func rainThreshold(v int, logger *slog.Logger) int {
	clamped := min(max(v, 1), 100)
	if clamped != v && logger != nil {
		logger.Warn("FIX_DAY_RAIN_THRESHOLD is a percentage; clamped",
			slog.Int("value", v), slog.Int("using", clamped))
	}
	return clamped
}

// newFixForecast is the hourly rain chance a fix asks for, or a nil
// interface when asking Open-Meteo would break the weather licence.
//
// It follows the weather provider, as air quality does
// (localcontext.newAirQualitySourceFromEnv): Open-Meteo's free tier is
// non-commercial, so a deployment on OpenWeather (WEATHER_PROVIDER=openweather,
// or unset with OPENWEATHER_API_KEY) asks Open-Meteo only with a paid
// OPENMETEO_API_KEY. Without one the fix has no forecast: Raining wets the
// tapped hour and the next only, no stop moves to a dry day, and city zones
// are not filled from the forecast.
//
// build makes the adapter from OPENMETEO_BASE_URL and the key (the signal
// cache it shares is localcontext's own type, so the caller closes over it).
func newFixForecast(build func(baseURL, apiKey string) *localcontext.OpenMeteoAdapter, logger *slog.Logger) tripaction.HourlyWeather {
	provider := strings.ToLower(strings.TrimSpace(os.Getenv("WEATHER_PROVIDER")))
	if provider == "" && strings.TrimSpace(os.Getenv("OPENWEATHER_API_KEY")) != "" {
		provider = localcontext.WeatherProviderOpenWeather
	}
	omKey := strings.TrimSpace(os.Getenv("OPENMETEO_API_KEY"))
	if provider == localcontext.WeatherProviderOpenWeather && omKey == "" {
		if logger != nil {
			logger.Info("fix my day: no hourly forecast (OpenWeather without OPENMETEO_API_KEY)")
		}
		return nil
	}
	a := build(os.Getenv("OPENMETEO_BASE_URL"), omKey)
	if a == nil {
		return nil
	}
	return a
}

// dayFinisher finishes, and pays for, a day a fix's skip finished. gamification and trip do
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
// the day and the trip are finished on the call that stamped them, with
// points off too, and apart from what was paid.
func dayFinishOf(res gamification.DayResult) trip.DayFinish {
	return trip.DayFinish{
		PointsAwarded: res.Points,
		DayFinished:   res.DayFinished,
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
