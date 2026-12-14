package localcontext

import (
	"context"
	"time"
)

// placeBriefMaxDays caps the daily forecast a place brief carries.
const placeBriefMaxDays = 10

// CurrentConditions is the weather right now at a place.
type CurrentConditions struct {
	AsOf          time.Time
	TempC         float64
	FeelsLikeC    float64
	ConditionCode string // provider code, e.g. "PartlyCloudy"
	Condition     string // WeatherDay vocabulary, e.g. "Clouds"
	IsDaylight    bool
}

// ForecastDay is one day of a forecast.
type ForecastDay struct {
	Date          time.Time // local midnight at the place for WeatherKit; UTC day for the fallbacks
	HighC, LowC   float64
	ConditionCode string
	Condition     string
	PrecipProb    float64 // 0..1
	Sunrise       *time.Time
	Sunset        *time.Time
}

// Attribution names the provider a forecast came from, for display.
type Attribution struct {
	Provider, ServiceName, LogoLightURL, LogoDarkURL, LegalURL string
}

// Conditions is current weather plus a daily forecast and who supplied it.
type Conditions struct {
	Current     *CurrentConditions
	Daily       []ForecastDay
	Attribution Attribution
}

// ConditionsProvider answers current weather plus daily forecast for a rounded
// position. (nil, nil) means "no answer, fall back" (over budget, nothing stale).
type ConditionsProvider interface {
	Conditions(ctx context.Context, lat2, lon2 float64) (*Conditions, error)
}

// attributed is implemented by the fallback WeatherAdapters so the brief can
// credit whichever provider answered.
type attributed interface{ Attribution() Attribution }

// Attribution credits OpenWeather. The legal URL is unverified against the
// provider's attribution terms; the owner confirms it.
func (a *OpenWeatherAdapter) Attribution() Attribution {
	return Attribution{Provider: "openweather", ServiceName: "OpenWeather", LegalURL: "https://openweathermap.org/"}
}

// Attribution credits Open-Meteo. The legal URL is unverified against the
// provider's attribution terms; the owner confirms it.
func (a *OpenMeteoAdapter) Attribution() Attribution {
	return Attribution{Provider: "openmeteo", ServiceName: "Open-Meteo", LegalURL: "https://open-meteo.com/"}
}

// conditionWord maps a WeatherKit conditionCode onto the WeatherDay
// vocabulary that isWet and the web conditionIcon read. Thunder maps to
// "Thunderstorm" because it contains both "thunder" and "storm". Every code in
// Apple's documented set gets a word; a code outside it (or "") gives "" so the
// caller can tell it is unknown and not guess.
func conditionWord(weatherKitCode string) string {
	switch weatherKitCode {
	case "Clear", "MostlyClear", "Hot", "Frigid":
		return "Clear"
	case "PartlyCloudy", "MostlyCloudy", "Cloudy", "Breezy", "Windy":
		return "Clouds"
	case "Foggy":
		return "Fog"
	case "Haze", "Smoky", "BlowingDust":
		return "Haze"
	case "Drizzle", "FreezingDrizzle":
		return "Drizzle"
	case "Rain", "HeavyRain", "SunShowers", "FreezingRain", "Hail":
		return "Rain"
	case "IsolatedThunderstorms", "ScatteredThunderstorms", "Thunderstorms", "StrongStorms", "TropicalStorm", "Hurricane":
		return "Thunderstorm"
	case "Snow", "HeavySnow", "Flurries", "SunFlurries", "Sleet", "WintryMix", "Blizzard", "BlowingSnow", "MixedRainAndSleet":
		return "Snow"
	default:
		return ""
	}
}

// forecastDaysFrom lifts a fallback adapter's days into ForecastDay. Those
// providers have no provider code and no sun times.
func forecastDaysFrom(days []WeatherDay) []ForecastDay {
	out := make([]ForecastDay, 0, len(days))
	for _, d := range days {
		out = append(out, ForecastDay{Date: d.Date, HighC: d.HighC, LowC: d.LowC, Condition: d.Condition, PrecipProb: d.PrecipProb})
	}
	return out
}
