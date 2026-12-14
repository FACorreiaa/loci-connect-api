package localcontext

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"
)

// M10: the privacy rule held end to end, not only per part. The real city
// resolver (its store failing) and the real WeatherKit client (its upstream
// gone, so the transport error quotes a URL with the rounded position in its
// path) run behind GetPlaceBrief's device branch, with the reverse geocoder
// and the fallback forecast failing too. Every component logs to one buffer,
// and none of it may carry a coordinate.
func TestGetPlaceBriefDeviceBranchLogsNoCoordinatesEndToEnd(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	// The time attribute is dropped so a timestamp can never match by chance.
	logger := slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, &slog.HandlerOptions{
		Level: slog.LevelDebug,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))

	stub := newWKStub(t)
	wk := stub.clientLogging(t, 100, logger)
	stub.srv.Close()

	store := &fakePlaceStore{err: errors.New("nearest city: pool closed")}
	cities := NewPlaceCityResolver(store, &fakeForward{}, &fakeCityResolver{}, logger)

	placeErr := fmt.Errorf("reverse geocode: %w",
		&url.Error{Op: "Get", URL: "https://geo.example.test/reverse?lat=38.72&lon=-9.14", Err: errors.New("i/o timeout")})
	omErr := fmt.Errorf("open-meteo request: %w",
		&url.Error{Op: "Get", URL: "https://api.open-meteo.com/v1/forecast?latitude=38.72&longitude=-9.14", Err: errors.New("i/o timeout")})
	h := NewHandler(&countingWeather{err: omErr}, false, logger).
		WithPlaces(&fakePlaces{err: placeErr}).
		WithPlaceHero(PlaceHero{Cities: cities, Conditions: wk})

	resp, err := h.GetPlaceBrief(context.Background(), connect.NewRequest(deviceReq(38.723456, -9.139876)))
	if err != nil {
		t.Fatalf("failing parts must not fail the brief: %v", err)
	}
	if len(resp.Msg.GetDaily()) != 0 || resp.Msg.GetCity().GetId() != "" {
		t.Errorf("brief = %+v", resp.Msg)
	}

	mu.Lock()
	out := buf.String()
	mu.Unlock()
	// Each failure is logged, so the absence below is not vacuous.
	for _, want := range []string{"weatherkit failed", "nearest city lookup failed", "forecast failed", "pool closed"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in the logs:\n%s", want, out)
		}
	}
	for _, leak := range []string{"38.7", "-9.1", "9.13", "lat=", "lon=", "latitude", "longitude", "/api/v1/weather"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q leaked into logs:\n%s", leak, out)
		}
	}
}
