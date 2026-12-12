package localcontext

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const hourlyFixture = `{"timezone":"Europe/Lisbon","hourly":{"time":["2026-12-09T14:00","2026-12-09T15:00"],"precipitation_probability":[70,20]}}`

func TestHourlyParsesZoneAndPercent(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		_, _ = w.Write([]byte(hourlyFixture))
	}))
	t.Cleanup(srv.Close)
	a := NewOpenMeteoAdapter(srv.URL, "", testCache(t))

	got, err := a.Hourly(context.Background(), 38.72, -9.14)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Timezone != "Europe/Lisbon" {
		t.Errorf("zone: got %q", got.Timezone)
	}
	if len(got.Hours) != 2 || got.Hours[0].ProbPct != 70 || got.Hours[1].ProbPct != 20 {
		t.Fatalf("hours: %+v", got.Hours)
	}
	at := got.Hours[0].At
	if at.Hour() != 14 || at.Location().String() != "Europe/Lisbon" {
		t.Errorf("at: got %v", at)
	}
	if strings.Contains(query, "apikey") {
		t.Errorf("keyless adapter sent an apikey: %q", query)
	}
	for _, want := range []string{"timezone=auto", "hourly=precipitation_probability", "forecast_days=16"} {
		if !strings.Contains(query, want) {
			t.Errorf("query %q lacks %q", query, want)
		}
	}
}

func TestHourlyIsCachedApartFromDaily(t *testing.T) {
	a, hits := openMeteoServer(t, hourlyFixtureWithDaily, http.StatusOK)
	ctx := context.Background()
	if _, err := a.Forecast(ctx, 38.72, -9.14, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Hourly(ctx, 38.72, -9.14); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt64(hits); got != 2 {
		t.Fatalf("daily then hourly: got %d requests, want 2", got)
	}
	if _, err := a.Hourly(ctx, 38.72, -9.14); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt64(hits); got != 2 {
		t.Fatalf("second hourly hit the network: %d requests", got)
	}
}

const hourlyFixtureWithDaily = `{"timezone":"Europe/Lisbon",
 "daily":{"time":["2026-08-27"],"weather_code":[0],"temperature_2m_max":[28.4],"temperature_2m_min":[18.2],"precipitation_probability_max":[5]},
 "hourly":{"time":["2026-12-09T14:00"],"precipitation_probability":[70]}}`

func TestHourlyErrorHidesTheURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	a := NewOpenMeteoAdapter(url, "", testCache(t))

	_, err := a.Hourly(context.Background(), 38.7223, -9.1393)
	if err == nil {
		t.Fatal("want an error from a closed server")
	}
	for _, bad := range []string{"latitude", "longitude", "38.72", "9.13", "apikey"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("error %q leaks %q", err, bad)
		}
	}
}

func TestHourlyRejectsUnevenArrays(t *testing.T) {
	a, _ := openMeteoServer(t,
		`{"timezone":"Europe/Lisbon","hourly":{"time":["2026-12-09T14:00","2026-12-09T15:00"],"precipitation_probability":[70]}}`,
		http.StatusOK)
	if _, err := a.Hourly(context.Background(), 38.72, -9.14); err == nil {
		t.Fatal("want an error for uneven arrays")
	}
}

func TestHourlyNullChanceIsUnknownNotDry(t *testing.T) {
	a, _ := openMeteoServer(t,
		`{"timezone":"Europe/Lisbon","hourly":{"time":["2026-12-09T14:00","2026-12-09T15:00","2026-12-09T16:00"],"precipitation_probability":[70,null,20]}}`,
		http.StatusOK)
	got, err := a.Hourly(context.Background(), 38.72, -9.14)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Hours) != 2 || got.Hours[0].At.Hour() != 14 || got.Hours[1].At.Hour() != 16 {
		t.Fatalf("want the 14:00 and 16:00 hours only, got %+v", got.Hours)
	}
}
