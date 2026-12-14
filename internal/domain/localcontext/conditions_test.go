package localcontext

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

var conditionWordTable = map[string]string{
	"Clear": "Clear", "MostlyClear": "Clear", "Hot": "Clear", "Frigid": "Clear",
	"PartlyCloudy": "Clouds", "MostlyCloudy": "Clouds", "Cloudy": "Clouds", "Breezy": "Clouds", "Windy": "Clouds",
	"Foggy": "Fog",
	"Haze":  "Haze", "Smoky": "Haze", "BlowingDust": "Haze",
	"Drizzle": "Drizzle", "FreezingDrizzle": "Drizzle",
	"Rain": "Rain", "HeavyRain": "Rain", "SunShowers": "Rain", "FreezingRain": "Rain", "Hail": "Rain",
	"IsolatedThunderstorms": "Thunderstorm", "ScatteredThunderstorms": "Thunderstorm", "Thunderstorms": "Thunderstorm",
	"StrongStorms": "Thunderstorm", "TropicalStorm": "Thunderstorm", "Hurricane": "Thunderstorm",
	"Snow": "Snow", "HeavySnow": "Snow", "Flurries": "Snow", "SunFlurries": "Snow", "Sleet": "Snow",
	"WintryMix": "Snow", "Blizzard": "Snow", "BlowingSnow": "Snow",
	// MixedRainAndSleet is in Apple's documented set but not in the word table.
	"MixedRainAndSleet": "",
	// Unknown codes map to an empty word and must not panic.
	"SomethingNew": "", "": "",
}

func TestConditionWord(t *testing.T) {
	for code, want := range conditionWordTable {
		if got := conditionWord(code); got != want {
			t.Errorf("conditionWord(%q) = %q, want %q", code, got, want)
		}
	}
}

func TestConditionWordsKeepTheirReaders(t *testing.T) {
	wet := []string{"Rain", "HeavyRain", "ScatteredThunderstorms", "Thunderstorms", "StrongStorms", "Snow", "Blizzard"}
	for _, code := range wet {
		if w := conditionWord(code); !isWet(WeatherDay{Condition: w}) {
			t.Errorf("%s -> %q is not wet", code, w)
		}
	}
	web := []string{"clear", "cloud", "rain", "drizzle", "snow", "thunder", "fog", "haze"}
	for code, w := range conditionWordTable {
		if w == "" {
			continue
		}
		lw := strings.ToLower(w)
		ok := false
		for _, s := range web {
			if strings.Contains(lw, s) {
				ok = true
			}
		}
		if !ok {
			t.Errorf("%s -> %q matches no web icon substring", code, w)
		}
	}
}

func TestRedactErrDropsPathCoordinates(t *testing.T) {
	err := fmt.Errorf("weatherkit request: %w", &url.Error{
		Op:  "Get",
		URL: "https://weatherkit.apple.com/api/v1/weather/en/38.72/-9.14?dataSets=currentWeather",
		Err: errors.New("i/o timeout"),
	})
	got := redactErr(err)
	for _, want := range []string{"weatherkit.apple.com", "i/o timeout"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing %q", got, want)
		}
	}
	for _, bad := range []string{"38.72", "-9.14", "dataSets"} {
		if strings.Contains(got, bad) {
			t.Errorf("%q leaks %q", got, bad)
		}
	}
}

func TestFallbackAttribution(t *testing.T) {
	if p := NewOpenMeteoAdapter("", "", nil).Attribution().Provider; p != "openmeteo" {
		t.Errorf("open-meteo provider = %q", p)
	}
	if p := NewOpenWeatherAdapter("k").Attribution().Provider; p != "openweather" {
		t.Errorf("openweather provider = %q", p)
	}
	var _ attributed = (*OpenMeteoAdapter)(nil)
	var _ attributed = (*OpenWeatherAdapter)(nil)
	var _ ConditionsProvider = conditionsFunc(nil)
}

type conditionsFunc func(ctx context.Context, lat2, lon2 float64) (*Conditions, error)

func (f conditionsFunc) Conditions(ctx context.Context, lat2, lon2 float64) (*Conditions, error) {
	return f(ctx, lat2, lon2)
}

func TestForecastDaysFrom(t *testing.T) {
	d := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	got := forecastDaysFrom([]WeatherDay{{Date: d, HighC: 12, LowC: 4, Condition: "Rain", PrecipProb: 0.7}})
	if len(got) != 1 {
		t.Fatalf("len = %d", len(got))
	}
	g := got[0]
	if !g.Date.Equal(d) || g.HighC != 12 || g.LowC != 4 || g.Condition != "Rain" || g.PrecipProb != 0.7 {
		t.Errorf("copied fields wrong: %+v", g)
	}
	if g.ConditionCode != "" || g.Sunrise != nil || g.Sunset != nil {
		t.Errorf("code/sun times should be empty: %+v", g)
	}
}

// The brief builder (a later task) trims forecasts to this; until it exists the
// test is the only reader, which keeps the constant from being flagged unused.
func TestPlaceBriefMaxDays(t *testing.T) {
	if placeBriefMaxDays != 10 {
		t.Errorf("placeBriefMaxDays = %d, want 10", placeBriefMaxDays)
	}
}
