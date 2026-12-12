package localcontext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// HourlyPrecip is one hour's chance of rain.
type HourlyPrecip struct {
	At      time.Time // wall clock in the forecast's zone
	ProbPct int       // 0..100
}

// HourlyForecast is the next hours of rain chance for one place.
type HourlyForecast struct {
	Timezone string // IANA, as Open-Meteo resolved it
	Hours    []HourlyPrecip
}

type openMeteoHourlyResponse struct {
	Timezone string `json:"timezone"`
	Hourly   struct {
		Time          []string `json:"time"`
		Precipitation []*int   `json:"precipitation_probability"`
	} `json:"hourly"`
}

// Hourly returns the hourly rain chance for lat/lon, and the IANA zone the
// provider resolved for it.
//
// Unlike Forecast, probability stays a percentage: the fix-my-day threshold
// (FIX_DAY_RAIN_THRESHOLD) is a percentage and compares against it directly.
//
// Errors never carry the request URL: it holds the coordinates, and
// coordinates must not reach logs.
func (a *OpenMeteoAdapter) Hourly(ctx context.Context, lat, lon float64) (HourlyForecast, error) {
	key := "hourly:" + a.cacheKey(lat, lon)
	if cached, ok := cacheGet[HourlyForecast](a.cache, SourceOpenMeteo, key); ok {
		return cached, nil
	}

	q := url.Values{}
	q.Set("latitude", fmt.Sprintf("%f", lat))
	q.Set("longitude", fmt.Sprintf("%f", lon))
	q.Set("hourly", "precipitation_probability")
	q.Set("timezone", "auto")
	q.Set("forecast_days", fmt.Sprintf("%d", openMeteoFetchDays))
	if a.apiKey != "" {
		q.Set("apikey", a.apiKey)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/v1/forecast?"+q.Encode(), nil)
	if err != nil {
		return HourlyForecast{}, errors.New("open-meteo hourly: build request")
	}
	resp, err := a.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return HourlyForecast{}, fmt.Errorf("open-meteo hourly: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return HourlyForecast{}, fmt.Errorf("open-meteo hourly status %d", resp.StatusCode)
	}

	var body openMeteoHourlyResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return HourlyForecast{}, fmt.Errorf("open-meteo hourly decode: %w", err)
	}
	out, err := body.toHourly()
	if err != nil {
		return HourlyForecast{}, err
	}

	cacheSet(a.cache, SourceOpenMeteo, key, out, ttlForecast)
	return out, nil
}

func (r openMeteoHourlyResponse) toHourly() (HourlyForecast, error) {
	loc, err := time.LoadLocation(r.Timezone)
	if err != nil || r.Timezone == "" {
		return HourlyForecast{}, errors.New("open-meteo hourly: missing or unknown timezone")
	}
	if len(r.Hourly.Time) != len(r.Hourly.Precipitation) {
		return HourlyForecast{}, fmt.Errorf("open-meteo hourly: %d times but %d probabilities",
			len(r.Hourly.Time), len(r.Hourly.Precipitation))
	}
	hours := make([]HourlyPrecip, 0, len(r.Hourly.Time))
	for i, s := range r.Hourly.Time {
		at, err := time.ParseInLocation("2006-01-02T15:04", s, loc)
		if err != nil {
			return HourlyForecast{}, fmt.Errorf("open-meteo hourly: bad time %q", s)
		}
		// A null hour is unknown, not dry: leave it out rather than read it as 0%.
		if r.Hourly.Precipitation[i] == nil {
			continue
		}
		hours = append(hours, HourlyPrecip{At: at, ProbPct: min(max(*r.Hourly.Precipitation[i], 0), 100)})
	}
	return HourlyForecast{Timezone: r.Timezone, Hours: hours}, nil
}
