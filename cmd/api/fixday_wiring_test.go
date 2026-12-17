package api

import (
	"testing"

	achievementv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/achievement"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/gamification"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/localcontext"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
)

// A day a fix's skip finished maps as MarkStop reports (gamification
// field.go): the points, the day and the trip finished only on the call that
// stamped them, whatever was paid, and what unlocked.
func TestDayFinisherMapsLikeMarkStop(t *testing.T) {
	unlocked := []*achievementv1.Achievement{{Id: "day-walker"}}
	cases := []struct {
		name string
		in   gamification.DayResult
		want trip.DayFinish
	}{
		{
			"paid, trip done",
			gamification.DayResult{Result: gamification.Result{Points: 40, Unlocked: unlocked}, DayFinished: true, TripCompleted: true},
			trip.DayFinish{PointsAwarded: 40, DayFinished: true, TripFinished: true, Unlocked: unlocked},
		},
		{
			"paid",
			gamification.DayResult{Result: gamification.Result{Points: 25}, DayFinished: true},
			trip.DayFinish{PointsAwarded: 25, DayFinished: true},
		},
		{
			"points off",
			gamification.DayResult{DayFinished: true},
			trip.DayFinish{DayFinished: true},
		},
		{
			"paid late",
			gamification.DayResult{Result: gamification.Result{Points: 15}},
			trip.DayFinish{PointsAwarded: 15},
		},
		{"paid before, or not finished", gamification.DayResult{}, trip.DayFinish{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, c.want, dayFinishOf(c.in))
		})
	}
}

// A dependency that is not built is a nil interface, never a nil pointer
// inside one: the fix checks != nil. Compared with == nil, because testify's
// Nil also passes a typed nil.
func TestFixDepsAreNilWhenNotBuilt(t *testing.T) {
	require.True(t, newDayFinisher(nil) == nil)
	require.True(t, newDayFinisher(gamification.NewService(nil, nil, nil, nil, false)) != nil)
	require.True(t, heldHours(nil) == nil)
	require.True(t, newFixForecast(func(string, string) *localcontext.OpenMeteoAdapter { return nil }, nil) == nil,
		"a nil adapter is a nil interface")
}

// The fix's forecast follows the weather licence, as air quality does: on
// OpenWeather, Open-Meteo is asked only with a paid key.
func TestFixForecastFollowsTheWeatherLicence(t *testing.T) {
	cases := []struct {
		name                   string
		provider, owKey, omKey string
		wantForecast           bool
	}{
		{"openweather, no Open-Meteo key", "openweather", "ow-key", "", false},
		{"openweather by its key alone, no Open-Meteo key", "", "ow-key", "", false},
		{"openweather with an Open-Meteo key", "openweather", "ow-key", "om-key", true},
		{"openmeteo", "openmeteo", "", "", true},
		{"nothing set: open-meteo", "", "", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("WEATHER_PROVIDER", c.provider)
			t.Setenv("OPENWEATHER_API_KEY", c.owKey)
			t.Setenv("OPENMETEO_API_KEY", c.omKey)
			t.Setenv("OPENMETEO_BASE_URL", "http://open-meteo.test")
			var gotKey, gotBase string
			got := newFixForecast(func(base, key string) *localcontext.OpenMeteoAdapter {
				gotBase, gotKey = base, key
				return localcontext.NewOpenMeteoAdapter(base, key, nil)
			}, nil)
			if !c.wantForecast {
				require.True(t, got == nil, "no forecast: a nil interface")
				return
			}
			require.True(t, got != nil)
			require.Equal(t, c.omKey, gotKey)
			require.Equal(t, "http://open-meteo.test", gotBase)
		})
	}
}

func TestRainThresholdIsAPercentage(t *testing.T) {
	for in, want := range map[int]int{-5: 1, 0: 1, 1: 1, 60: 60, 100: 100, 101: 100, 250: 100} {
		require.Equal(t, want, rainThreshold(in, nil), "%d", in)
	}
	t.Setenv("FIX_DAY_RAIN_THRESHOLD", "250")
	require.Equal(t, 100, fixConfig(nil).RainThreshold)
	t.Setenv("FIX_DAY_RAIN_THRESHOLD", "")
	require.Equal(t, 60, fixConfig(nil).RainThreshold, "the default")
}

// fix_my_day is reported from the value that gates FixDay: the flag, and a
// fixer to answer it.
func TestFixMyDayOnIsTheFixersSwitch(t *testing.T) {
	built := tripaction.NewService(tripaction.Deps{})
	for _, tc := range []struct {
		name    string
		enabled bool
		fixer   *tripaction.Service
		want    bool
	}{
		{"enabled and built", true, built, true},
		{"enabled, no fixer", true, nil, false},
		{"disabled, built", false, built, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, fixMyDayOn(tripaction.FixConfig{Enabled: tc.enabled}, tc.fixer))
		})
	}
}

// trip_progress is reported from the value that gates GetTripProgress and
// MarkSeenStops: the flag, and a handler to answer them.
func TestTripProgressOn(t *testing.T) {
	h := &gamification.Handler{}
	require.False(t, tripProgressOn(true, nil), "no handler to answer")
	require.False(t, tripProgressOn(false, h), "flag off")
	require.True(t, tripProgressOn(true, h))
}
