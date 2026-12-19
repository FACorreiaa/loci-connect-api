package localcontext

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	lcv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/localcontext"
	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/cityphoto"
)

// The place hero is behind PLACE_HERO_ENABLED. A handler built without
// WithPlaceHero must answer Unimplemented for both RPCs, so a deploy with the
// switch off exposes nothing new. This pins that off state.
func TestPlaceHeroRPCsAreUnimplementedWhenOff(t *testing.T) {
	h := NewHandler(StubWeather{}, true, quietLogger())

	_, err := h.GetPlaceBrief(context.Background(), connect.NewRequest(&lcv1.GetPlaceBriefRequest{
		Where: &lcv1.GetPlaceBriefRequest_CityName{CityName: "Lisbon"},
	}))
	if got := connect.CodeOf(err); got != connect.CodeUnimplemented {
		t.Fatalf("GetPlaceBrief code = %v, want %v (err %v)", got, connect.CodeUnimplemented, err)
	}

	_, err = h.GetPlaceHighlights(context.Background(), connect.NewRequest(&lcv1.GetPlaceHighlightsRequest{
		Where: &lcv1.GetPlaceHighlightsRequest_CityId{CityId: uuid.NewString()},
	}))
	if got := connect.CodeOf(err); got != connect.CodeUnimplemented {
		t.Fatalf("GetPlaceHighlights code = %v, want %v (err %v)", got, connect.CodeUnimplemented, err)
	}
}

// fakeConditions stands in for WeatherKit. It records the position it saw.
// block makes it wait for its context, like an upstream that never answers.
type fakeConditions struct {
	c              *Conditions
	err            error
	block          bool
	calls          int
	gotLat, gotLon float64
}

func (f *fakeConditions) Conditions(ctx context.Context, lat2, lon2 float64) (*Conditions, error) {
	f.calls++
	f.gotLat, f.gotLon = lat2, lon2
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.c, f.err
}

// fakePlaceCities records what the handler asked. block makes FromDevice wait
// for its context, like a geocoder that never answers.
type fakePlaceCities struct {
	device    *ResolvedPlaceCity
	deviceErr error
	block     bool
	byID      map[uuid.UUID]*ResolvedPlaceCity
	byIDErr   error
	byName    *ResolvedPlaceCity
	byNameErr error

	gotLat, gotLon  float64
	gotPlace        Place
	gotName, gotCC  string
	fromDeviceCalls int
}

func (f *fakePlaceCities) FromDevice(ctx context.Context, lat2, lon2 float64, place Place) (*ResolvedPlaceCity, error) {
	f.fromDeviceCalls++
	f.gotLat, f.gotLon, f.gotPlace = lat2, lon2, place
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.device, f.deviceErr
}

func (f *fakePlaceCities) ByID(_ context.Context, id uuid.UUID) (*ResolvedPlaceCity, error) {
	return f.byID[id], f.byIDErr
}

func (f *fakePlaceCities) ByName(_ context.Context, name, countryCode string) (*ResolvedPlaceCity, error) {
	f.gotName, f.gotCC = name, countryCode
	return f.byName, f.byNameErr
}

// attributedWeather is a fallback adapter that credits a provider, as the
// Open-Meteo and OpenWeather adapters do.
type attributedWeather struct {
	*countingWeather
	attr Attribution
}

func (a attributedWeather) Attribution() Attribution { return a.attr }

var (
	lisbonID   = uuid.MustParse("5b1f4f36-1c55-4c43-8f4e-6d1e2c3a9b70")
	lisbonCity = &ResolvedPlaceCity{
		ID: lisbonID, Name: "Lisbon", CountryCode: "PT",
		Lat: 38.72, Lon: -9.14, HasCentre: true, TimeZone: "Europe/Lisbon", GeoNamesID: 2267057,
	}
	lisbonPlace = Place{Locality: "Lisbon", Region: "Lisbon", CountryCode: "PT", CountryName: "Portugal"}
	wkAttr      = Attribution{Provider: "weatherkit", ServiceName: "Apple Weather", LegalURL: "https://developer.apple.com/weatherkit/data-source-attribution/"}
)

func wkConditions(days int) *Conditions {
	base := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	rise := base.Add(7 * time.Hour)
	c := &Conditions{
		Current:     &CurrentConditions{AsOf: base.Add(10 * time.Hour), TempC: 18.4, FeelsLikeC: 17.9, ConditionCode: "PartlyCloudy", Condition: "Clouds", IsDaylight: true},
		Attribution: wkAttr,
	}
	for i := range days {
		c.Daily = append(c.Daily, ForecastDay{Date: base.AddDate(0, 0, i), HighC: 19, LowC: 11, ConditionCode: "Clear", Condition: "Clear", Sunrise: &rise})
	}
	return c
}

func fallbackDays(n int) []WeatherDay {
	base := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	out := make([]WeatherDay, 0, n)
	for i := range n {
		out = append(out, WeatherDay{Date: base.AddDate(0, 0, i), HighC: 18, LowC: 10, Condition: "Rain", PrecipProb: 0.6})
	}
	return out
}

func deviceReq(lat, lon float64) *lcv1.GetPlaceBriefRequest {
	return &lcv1.GetPlaceBriefRequest{Where: &lcv1.GetPlaceBriefRequest_Device{Device: &lcv1.PlaceCoordinates{Latitude: lat, Longitude: lon}}}
}

func placeBrief(t *testing.T, h *Handler, req *lcv1.GetPlaceBriefRequest) *lcv1.PlaceBrief {
	t.Helper()
	resp, err := h.GetPlaceBrief(context.Background(), connect.NewRequest(req))
	if err != nil {
		t.Fatalf("GetPlaceBrief: %v", err)
	}
	return resp.Msg
}

func TestGetPlaceBriefDeviceHappyPath(t *testing.T) {
	cond := &fakeConditions{c: wkConditions(10)}
	cities := &fakePlaceCities{device: lisbonCity}
	places := &fakePlaces{p: lisbonPlace}
	h := NewHandler(&countingWeather{}, false, quietLogger()).WithPlaces(places).
		WithPlaceHero(PlaceHero{Cities: cities, Conditions: cond})

	m := placeBrief(t, h, deviceReq(38.723456, -9.139876))

	if cond.gotLat != 38.72 || cond.gotLon != -9.14 {
		t.Errorf("conditions saw %v,%v, want 38.72,-9.14", cond.gotLat, cond.gotLon)
	}
	if cities.gotLat != 38.72 || cities.gotLon != -9.14 {
		t.Errorf("FromDevice saw %v,%v, want 38.72,-9.14", cities.gotLat, cities.gotLon)
	}
	if places.gotLat != 38.72 || places.gotLon != -9.14 {
		t.Errorf("reverse geocoder saw %v,%v, want 38.72,-9.14", places.gotLat, places.gotLon)
	}
	if cities.gotPlace != lisbonPlace {
		t.Errorf("FromDevice got place %+v, want the reverse geocode", cities.gotPlace)
	}
	c := m.GetCity()
	if c.GetId() != lisbonID.String() || c.GetName() != "Lisbon" || c.GetCountryCode() != "PT" {
		t.Errorf("city = %+v", c)
	}
	if c.GetLatitude() != 38.72 || c.GetLongitude() != -9.14 || c.GetTimeZone() != "Europe/Lisbon" {
		t.Errorf("city centre/zone = %v,%v %q", c.GetLatitude(), c.GetLongitude(), c.GetTimeZone())
	}
	if m.GetPlace().GetLocality() != "Lisbon" || m.GetPlace().GetCountryName() != "Portugal" {
		t.Errorf("place = %+v", m.GetPlace())
	}
	cur := m.GetCurrent()
	if cur.GetTempC() != 18.4 || cur.GetFeelsLikeC() != 17.9 || cur.GetConditionCode() != "PartlyCloudy" ||
		cur.GetCondition() != "Clouds" || !cur.GetIsDaylight() || cur.GetAsOf() == nil {
		t.Errorf("current = %+v", cur)
	}
	if len(m.GetDaily()) != 10 {
		t.Fatalf("daily = %d, want 10", len(m.GetDaily()))
	}
	d0 := m.GetDaily()[0]
	if d0.GetDate() == nil || d0.GetConditionCode() != "Clear" || d0.GetSunrise() == nil || d0.Sunset != nil {
		t.Errorf("day 0 = %+v (sunset must stay unset when the provider has none)", d0)
	}
	a := m.GetAttribution()
	if a.GetProvider() != "weatherkit" || a.GetServiceName() != "Apple Weather" || a.GetLegalUrl() == "" {
		t.Errorf("attribution = %+v", a)
	}
	if m.GetWeatherIsEstimated() || m.Photo != nil {
		t.Errorf("estimated = %v, photo = %v", m.GetWeatherIsEstimated(), m.Photo)
	}
}

// WeatherKit with no answer (over budget, nothing stale) and WeatherKit
// failing both fall back to the existing forecast, asked for ten days.
func TestGetPlaceBriefFallsBackFromWeatherKit(t *testing.T) {
	for name, cond := range map[string]*fakeConditions{
		"no answer": {},
		"error":     {err: errors.New("weatherkit down")},
	} {
		t.Run(name, func(t *testing.T) {
			w := &countingWeather{days: fallbackDays(5)}
			fb := attributedWeather{countingWeather: w, attr: Attribution{Provider: "openmeteo", ServiceName: "Open-Meteo"}}
			h := NewHandler(fb, false, quietLogger()).
				WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{device: lisbonCity}, Conditions: cond})

			m := placeBrief(t, h, deviceReq(38.72, -9.14))

			if cond.calls != 1 {
				t.Errorf("WeatherKit asked %d times, want 1", cond.calls)
			}
			if w.n != 10 {
				t.Errorf("fallback asked for %d days, want 10", w.n)
			}
			if len(m.GetDaily()) != 5 || m.Current != nil {
				t.Errorf("daily = %d, current = %v; want 5 days and no current", len(m.GetDaily()), m.Current)
			}
			if m.GetDaily()[0].GetCondition() != "Rain" || m.GetDaily()[0].GetPrecipProb() != 0.6 {
				t.Errorf("day 0 = %+v", m.GetDaily()[0])
			}
			if m.GetAttribution().GetProvider() != "openmeteo" {
				t.Errorf("attribution = %+v", m.GetAttribution())
			}
		})
	}
}

func TestGetPlaceBriefStubFallbackIsEstimated(t *testing.T) {
	h := NewHandler(StubWeather{}, true, quietLogger()).
		WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{device: lisbonCity}})

	m := placeBrief(t, h, deviceReq(38.72, -9.14))

	if !m.GetWeatherIsEstimated() {
		t.Error("a stub forecast must be labelled estimated")
	}
	if len(m.GetDaily()) != 10 || m.GetAttribution().GetProvider() != "" {
		t.Errorf("daily = %d, attribution = %+v", len(m.GetDaily()), m.GetAttribution())
	}
}

// F6: the estimated flag describes the fallback. When WeatherKit answers with days, the
// forecast is real even if the fallback configured beside it is a stub.
func TestGetPlaceBriefWeatherKitIsNeverEstimated(t *testing.T) {
	h := NewHandler(StubWeather{}, true, quietLogger()).
		WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{device: lisbonCity}, Conditions: &fakeConditions{c: wkConditions(10)}})

	m := placeBrief(t, h, deviceReq(38.72, -9.14))

	if m.GetWeatherIsEstimated() {
		t.Error("WeatherKit's answer was labelled estimated")
	}
	if m.GetAttribution().GetProvider() != "weatherkit" {
		t.Errorf("attribution = %+v", m.GetAttribution())
	}
}

// WeatherKit's *Conditions is shared between singleflight callers, so the cap
// must not touch it.
func TestGetPlaceBriefCapsDaysAtTen(t *testing.T) {
	cond := &fakeConditions{c: wkConditions(12)}
	h := NewHandler(&countingWeather{}, false, quietLogger()).
		WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{device: lisbonCity}, Conditions: cond})

	m := placeBrief(t, h, deviceReq(38.72, -9.14))

	if len(m.GetDaily()) != 10 {
		t.Errorf("daily = %d, want 10", len(m.GetDaily()))
	}
	if len(cond.c.Daily) != 12 {
		t.Errorf("the shared conditions were trimmed to %d days", len(cond.c.Daily))
	}
}

func TestGetPlaceBriefByID(t *testing.T) {
	centre := &ResolvedPlaceCity{ID: lisbonID, Name: "Lisbon", CountryCode: "PT", Lat: 38.7223, Lon: -9.1393, HasCentre: true, TimeZone: "Europe/Lisbon"}
	noCentre := &ResolvedPlaceCity{ID: uuid.New(), Name: "Nowhere", CountryCode: "PT"}
	cities := &fakePlaceCities{byID: map[uuid.UUID]*ResolvedPlaceCity{lisbonID: centre, noCentre.ID: noCentre}}
	byID := func(id string) *lcv1.GetPlaceBriefRequest {
		return &lcv1.GetPlaceBriefRequest{Where: &lcv1.GetPlaceBriefRequest_CityId{CityId: id}}
	}

	t.Run("unknown", func(t *testing.T) {
		h := NewHandler(&countingWeather{}, false, quietLogger()).WithPlaceHero(PlaceHero{Cities: cities})
		_, err := h.GetPlaceBrief(context.Background(), connect.NewRequest(byID(uuid.NewString())))
		if connect.CodeOf(err) != connect.CodeNotFound {
			t.Errorf("unknown id: %v, want NotFound", err)
		}
	})

	t.Run("not a uuid", func(t *testing.T) {
		h := NewHandler(&countingWeather{}, false, quietLogger()).WithPlaceHero(PlaceHero{Cities: cities})
		_, err := h.GetPlaceBrief(context.Background(), connect.NewRequest(byID("lisbon")))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("bad id: %v, want InvalidArgument", err)
		}
	})

	t.Run("store down", func(t *testing.T) {
		h := NewHandler(&countingWeather{}, false, quietLogger()).
			WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{byIDErr: errors.New("pool closed")}})
		_, err := h.GetPlaceBrief(context.Background(), connect.NewRequest(byID(lisbonID.String())))
		if connect.CodeOf(err) != connect.CodeUnavailable {
			t.Errorf("store error: %v, want Unavailable", err)
		}
		if strings.Contains(err.Error(), "pool closed") {
			t.Errorf("the store's error reached the client: %v", err)
		}
	})

	t.Run("known", func(t *testing.T) {
		cond := &fakeConditions{c: wkConditions(10)}
		h := NewHandler(&countingWeather{}, false, quietLogger()).WithPlaceHero(PlaceHero{Cities: cities, Conditions: cond})
		m := placeBrief(t, h, byID(lisbonID.String()))
		if cond.gotLat != 38.72 || cond.gotLon != -9.14 {
			t.Errorf("weather at %v,%v, want 38.72,-9.14", cond.gotLat, cond.gotLon)
		}
		if p := m.GetPlace(); p.GetLocality() != "Lisbon" || p.GetCountryCode() != "PT" || p.GetCountryName() != "Portugal" {
			t.Errorf("place = %+v", p)
		}
		if c := m.GetCity(); c.GetId() != lisbonID.String() || c.GetLatitude() != 38.72 || c.GetLongitude() != -9.14 {
			t.Errorf("city = %+v", c)
		}
		if len(m.GetDaily()) != 10 {
			t.Errorf("daily = %d", len(m.GetDaily()))
		}
	})

	t.Run("no centre", func(t *testing.T) {
		cond := &fakeConditions{c: wkConditions(10)}
		w := &countingWeather{days: fallbackDays(5)}
		h := NewHandler(w, true, quietLogger()).WithPlaceHero(PlaceHero{Cities: cities, Conditions: cond})
		m := placeBrief(t, h, byID(noCentre.ID.String()))
		if cond.calls != 0 || w.n != 0 {
			t.Errorf("weather asked without a centre: conditions %d, fallback %d", cond.calls, w.n)
		}
		if m.GetCity().GetName() != "Nowhere" || len(m.GetDaily()) != 0 || m.GetWeatherIsEstimated() {
			t.Errorf("brief = %+v", m)
		}
	})
}

func TestGetPlaceBriefByName(t *testing.T) {
	byName := &lcv1.GetPlaceBriefRequest{Where: &lcv1.GetPlaceBriefRequest_CityName{CityName: "Lisbon"}, CountryCode: new("PT")}

	t.Run("unknown", func(t *testing.T) {
		cities := &fakePlaceCities{}
		cond := &fakeConditions{c: wkConditions(10)}
		h := NewHandler(StubWeather{}, true, quietLogger()).WithPlaceHero(PlaceHero{Cities: cities, Conditions: cond})
		m := placeBrief(t, h, byName)
		if cities.gotName != "Lisbon" || cities.gotCC != "PT" {
			t.Errorf("ByName(%q, %q), want (Lisbon, PT)", cities.gotName, cities.gotCC)
		}
		if m.GetPlace().GetLocality() != "Lisbon" || m.GetCity().GetId() != "" || len(m.GetDaily()) != 0 {
			t.Errorf("brief = %+v", m)
		}
		if cond.calls != 0 || m.GetWeatherIsEstimated() {
			t.Errorf("conditions called %d times, estimated %v", cond.calls, m.GetWeatherIsEstimated())
		}
	})

	t.Run("store down degrades to the name", func(t *testing.T) {
		h := NewHandler(StubWeather{}, true, quietLogger()).
			WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{byNameErr: errors.New("pool closed")}})
		m := placeBrief(t, h, byName)
		if m.GetPlace().GetLocality() != "Lisbon" || len(m.GetDaily()) != 0 {
			t.Errorf("brief = %+v", m)
		}
	})

	// A city the geocoder found but the database does not hold is transient:
	// it has no id, and the zero UUID must not reach the client as one.
	t.Run("transient", func(t *testing.T) {
		transient := *lisbonCity
		transient.ID = uuid.Nil
		cond := &fakeConditions{c: wkConditions(10)}
		h := NewHandler(StubWeather{}, true, quietLogger()).
			WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{byName: &transient}, Conditions: cond})
		m := placeBrief(t, h, byName)
		if m.GetCity().GetId() != "" || m.GetCity().GetName() != "Lisbon" {
			t.Errorf("city = %+v", m.GetCity())
		}
		if cond.gotLat != 38.72 || cond.gotLon != -9.14 || len(m.GetDaily()) != 10 {
			t.Errorf("weather at %v,%v with %d days", cond.gotLat, cond.gotLon, len(m.GetDaily()))
		}
	})
}

func TestGetPlaceBriefRejectsAnEmptyWhere(t *testing.T) {
	h := NewHandler(StubWeather{}, true, quietLogger()).WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{}})
	for name, req := range map[string]*lcv1.GetPlaceBriefRequest{
		"unset":      {},
		"nil device": {Where: &lcv1.GetPlaceBriefRequest_Device{}},
		"blank name": {Where: &lcv1.GetPlaceBriefRequest_CityName{CityName: "  "}},
	} {
		if _, err := h.GetPlaceBrief(context.Background(), connect.NewRequest(req)); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v, want InvalidArgument", name, err)
		}
	}
}

// F8: the device's zone fills the clock only on the device branch, and only
// when it is a real IANA zone. A trip city's zone is not the device's.
func TestGetPlaceBriefTimeZone(t *testing.T) {
	noZone := *lisbonCity
	noZone.TimeZone = ""
	cities := &fakePlaceCities{device: &noZone, byID: map[uuid.UUID]*ResolvedPlaceCity{lisbonID: &noZone}}
	h := NewHandler(StubWeather{}, true, quietLogger()).WithPlaceHero(PlaceHero{Cities: cities})

	for zone, want := range map[string]string{"Europe/Lisbon": "Europe/Lisbon", "Not/AZone": "", "Local": "", "": ""} {
		req := deviceReq(38.72, -9.14)
		req.DeviceTimeZone = new(zone)
		if got := placeBrief(t, h, req).GetCity().GetTimeZone(); got != want {
			t.Errorf("device zone %q: time_zone = %q, want %q", zone, got, want)
		}
	}

	req := &lcv1.GetPlaceBriefRequest{Where: &lcv1.GetPlaceBriefRequest_CityId{CityId: lisbonID.String()}, DeviceTimeZone: new("Europe/Lisbon")}
	if got := placeBrief(t, h, req).GetCity().GetTimeZone(); got != "" {
		t.Errorf("city_id branch took the device zone: %q", got)
	}

	// A city that has its own zone keeps it whatever the device says.
	h2 := NewHandler(StubWeather{}, true, quietLogger()).WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{device: lisbonCity}})
	req = deviceReq(38.72, -9.14)
	req.DeviceTimeZone = new("America/New_York")
	if got := placeBrief(t, h2, req).GetCity().GetTimeZone(); got != "Europe/Lisbon" {
		t.Errorf("city zone replaced by the device's: %q", got)
	}
}

// Transport errors carry the request URL, and WeatherKit's URL carries the
// position in its path. None of it may reach the logs, on any failure path.
func TestGetPlaceBriefLogsNoCoordinates(t *testing.T) {
	var buf bytes.Buffer
	// The time attribute is dropped so a timestamp can never match by chance.
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{
		Level: slog.LevelDebug,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))
	wkErr := &url.Error{Op: "Get", URL: "https://weatherkit.apple.com/api/v1/weather/en/38.72/-9.14?dataSets=currentWeather", Err: errors.New("i/o timeout")}
	omErr := fmt.Errorf("open-meteo request: %w", &url.Error{Op: "Get", URL: "https://api.open-meteo.com/v1/forecast?latitude=38.72&longitude=-9.14", Err: errors.New("i/o timeout")})
	placeErr := fmt.Errorf("reverse geocode: %w", &url.Error{Op: "Get", URL: "https://geo.example.test/reverse/38.72/-9.14", Err: errors.New("i/o timeout")})
	cityErr := fmt.Errorf("place city: %w", &url.Error{Op: "Get", URL: "https://geo.example.test/near/38.72/-9.14", Err: errors.New("i/o timeout")})

	h := NewHandler(&countingWeather{err: omErr}, false, logger).
		WithPlaces(&fakePlaces{err: placeErr}).
		WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{deviceErr: cityErr}, Conditions: &fakeConditions{err: wkErr}})
	req := deviceReq(38.723456, -9.139876)
	req.DeviceTimeZone = new("Europe/Lisbon")
	resp, err := h.GetPlaceBrief(context.Background(), connect.NewRequest(req))
	if err != nil {
		t.Fatalf("a failing part must not fail the brief: %v", err)
	}
	if len(resp.Msg.GetDaily()) != 0 || resp.Msg.GetCity().GetId() != "" {
		t.Errorf("brief = %+v", resp.Msg)
	}

	out := buf.String()
	for _, leak := range []string{"38.72", "-9.14", "9.13", "latitude"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q leaked into logs:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "i/o timeout") {
		t.Errorf("the failures themselves should still be logged:\n%s", out)
	}
}

// A rural device has no city: the hero names the region from the reverse
// geocode and still shows the weather where the device is.
func TestGetPlaceBriefRuralDevice(t *testing.T) {
	cond := &fakeConditions{c: wkConditions(10)}
	places := &fakePlaces{p: Place{Region: "Alentejo", CountryCode: "PT", CountryName: "Portugal"}}
	cities := &fakePlaceCities{}
	h := NewHandler(&countingWeather{}, false, quietLogger()).WithPlaces(places).
		WithPlaceHero(PlaceHero{Cities: cities, Conditions: cond})

	m := placeBrief(t, h, deviceReq(38.723456, -9.139876))

	if c := m.GetCity(); c.GetId() != "" || c.GetName() != "" || c.GetLatitude() != 0 || c.GetLongitude() != 0 {
		t.Errorf("city = %+v, want empty (and never the device's position)", c)
	}
	if m.GetPlace().GetRegion() != "Alentejo" {
		t.Errorf("place = %+v", m.GetPlace())
	}
	if len(m.GetDaily()) != 10 || cond.gotLat != 38.72 || cond.gotLon != -9.14 {
		t.Errorf("daily = %d, conditions at %v,%v", len(m.GetDaily()), cond.gotLat, cond.gotLon)
	}
	if cities.fromDeviceCalls != 1 || cities.gotPlace.Region != "Alentejo" {
		t.Errorf("FromDevice calls = %d, place = %+v", cities.fromDeviceCalls, cities.gotPlace)
	}
}

// Whatever the city lookup's own cap, the brief's deadline bounds the whole
// call and still answers the weather.
func TestGetPlaceBriefDeadlineBoundsTheCityLookup(t *testing.T) {
	old := placeBriefTimeout
	placeBriefTimeout = 100 * time.Millisecond
	t.Cleanup(func() { placeBriefTimeout = old })

	h := NewHandler(&countingWeather{}, false, quietLogger()).
		WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{block: true}, Conditions: &fakeConditions{c: wkConditions(10)}})
	started := time.Now()
	m := placeBrief(t, h, deviceReq(38.72, -9.14))
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Errorf("a hanging city lookup held the brief for %v", elapsed)
	}
	if len(m.GetDaily()) != 10 || m.GetCity().GetId() != "" {
		t.Errorf("brief = %+v", m)
	}
}

// T8-M2: the city lookup has its own cap inside the brief's ten seconds, so a
// hung geocoder or Resolve cannot hold back a forecast that is already in.
// The brief's deadline stays at its default here; only the lookup's cap is
// lowered.
func TestGetPlaceBriefCityLookupHasItsOwnCap(t *testing.T) {
	old := placeCityTimeout
	placeCityTimeout = 100 * time.Millisecond
	t.Cleanup(func() { placeCityTimeout = old })

	cities := &fakePlaceCities{block: true}
	h := NewHandler(&countingWeather{}, false, quietLogger()).WithPlaces(&fakePlaces{p: lisbonPlace}).
		WithPlaceHero(PlaceHero{Cities: cities, Conditions: &fakeConditions{c: wkConditions(10)}})
	started := time.Now()
	m := placeBrief(t, h, deviceReq(38.72, -9.14))
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("a hanging city lookup held the brief for %v; its cap is %v", elapsed, placeCityTimeout)
	}
	if cities.fromDeviceCalls != 1 {
		t.Errorf("FromDevice calls = %d, want 1", cities.fromDeviceCalls)
	}
	if len(m.GetDaily()) != 10 || m.GetCurrent() == nil {
		t.Errorf("the forecast was dropped: daily = %d, current = %v", len(m.GetDaily()), m.GetCurrent())
	}
	if c := m.GetCity(); c.GetId() != "" || c.GetName() != "" {
		t.Errorf("city = %+v, want none", c)
	}
	if m.GetPlace().GetLocality() != "Lisbon" {
		t.Errorf("place = %+v, want the reverse geocode", m.GetPlace())
	}
}

// T8-M3: WeatherKit answered the current conditions but no days. The days come
// from the fallback; the current conditions and the credit stay WeatherKit's.
// The fallback goes uncredited, so its days are marked estimated, whatever the
// handler's own flag says (owner's call on loci-client #154).
func TestGetPlaceBriefCurrentOnlyTakesDaysFromTheFallback(t *testing.T) {
	t.Run("fallback answers", func(t *testing.T) {
		w := &countingWeather{days: fallbackDays(5)}
		fb := attributedWeather{countingWeather: w, attr: Attribution{Provider: "openmeteo", ServiceName: "Open-Meteo"}}
		cond := &fakeConditions{c: wkConditions(0)}
		h := NewHandler(fb, false, quietLogger()).
			WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{device: lisbonCity}, Conditions: cond})

		m := placeBrief(t, h, deviceReq(38.72, -9.14))

		if w.n != 10 {
			t.Errorf("fallback asked for %d days, want 10", w.n)
		}
		if cur := m.GetCurrent(); cur.GetTempC() != 18.4 || cur.GetConditionCode() != "PartlyCloudy" {
			t.Errorf("current = %+v, want WeatherKit's", cur)
		}
		if len(m.GetDaily()) != 5 || m.GetDaily()[0].GetCondition() != "Rain" {
			t.Errorf("daily = %+v, want the fallback's five days", m.GetDaily())
		}
		if m.GetAttribution().GetProvider() != "weatherkit" {
			t.Errorf("attribution = %+v, want weatherkit", m.GetAttribution())
		}
		if !m.GetWeatherIsEstimated() {
			t.Error("estimated = false; the fallback's days go uncredited, so they must be marked estimated")
		}
		if cond.c.Daily != nil {
			t.Errorf("the shared conditions were written: %d days", len(cond.c.Daily))
		}
	})

	t.Run("fallback fails", func(t *testing.T) {
		w := &countingWeather{err: errors.New("open-meteo down")}
		h := NewHandler(w, false, quietLogger()).
			WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{device: lisbonCity}, Conditions: &fakeConditions{c: wkConditions(0)}})

		m := placeBrief(t, h, deviceReq(38.72, -9.14))

		if m.GetCurrent().GetTempC() != 18.4 || len(m.GetDaily()) != 0 {
			t.Errorf("current = %+v, daily = %d; want WeatherKit's current and no days", m.GetCurrent(), len(m.GetDaily()))
		}
		if m.GetAttribution().GetProvider() != "weatherkit" {
			t.Errorf("attribution = %+v", m.GetAttribution())
		}
		if m.GetWeatherIsEstimated() {
			t.Error("estimated = true with no days to mark")
		}
	})
}

type fakePhotos struct {
	photo *cityphoto.Photo
	err   error
	got   []uuid.UUID
}

func (f *fakePhotos) ReadyOrQueue(_ context.Context, id uuid.UUID) (*cityphoto.Photo, error) {
	f.got = append(f.got, id)
	return f.photo, f.err
}

func TestGetPlaceBriefCityPhoto(t *testing.T) {
	lisbon := &ResolvedPlaceCity{ID: lisbonID, Name: "Lisbon", CountryCode: "PT", Lat: 38.7223, Lon: -9.1393, HasCentre: true}
	transient := &ResolvedPlaceCity{Name: "Sintra", CountryCode: "PT", Lat: 38.8, Lon: -9.38, HasCentre: true}
	byID := &lcv1.GetPlaceBriefRequest{Where: &lcv1.GetPlaceBriefRequest_CityId{CityId: lisbonID.String()}}
	cities := &fakePlaceCities{byID: map[uuid.UUID]*ResolvedPlaceCity{lisbonID: lisbon}}

	t.Run("ready photo", func(t *testing.T) {
		photos := &fakePhotos{photo: &cityphoto.Photo{
			URL: "https://media.example.test/loci-media/public/city-hero/ab.jpg", DominantColor: "#A1B2C3",
			Width: 640, Height: 480, Author: "Jane Doe", Licence: "CC BY-SA 4.0", SourceURL: "https://commons.example.test/File:Lisbon.jpg",
		}}
		h := NewHandler(&countingWeather{}, false, quietLogger()).WithPlaceHero(PlaceHero{Cities: cities, Photos: photos})
		p := placeBrief(t, h, byID).GetPhoto()
		if p.GetBlurredUrl() != "https://media.example.test/loci-media/public/city-hero/ab.jpg" || !p.GetModified() {
			t.Errorf("photo = %+v", p)
		}
		if p.GetDominantColor() != "#A1B2C3" || p.GetWidth() != 640 || p.GetHeight() != 480 ||
			p.GetAuthor() != "Jane Doe" || p.GetLicence() != "CC BY-SA 4.0" ||
			p.GetSourceUrl() != "https://commons.example.test/File:Lisbon.jpg" {
			t.Errorf("credit not copied: %+v", p)
		}
	})

	t.Run("missing photo is queued", func(t *testing.T) {
		photos := &fakePhotos{}
		h := NewHandler(&countingWeather{}, false, quietLogger()).WithPlaceHero(PlaceHero{Cities: cities, Photos: photos})
		m := placeBrief(t, h, byID)
		if m.Photo != nil {
			t.Errorf("photo = %+v, want unset", m.Photo)
		}
		if len(photos.got) != 1 || photos.got[0] != lisbonID {
			t.Errorf("queued %v, want [%s]", photos.got, lisbonID)
		}
	})

	t.Run("transient city", func(t *testing.T) {
		photos := &fakePhotos{}
		h := NewHandler(&countingWeather{}, false, quietLogger()).
			WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{byName: transient}, Photos: photos})
		req := &lcv1.GetPlaceBriefRequest{Where: &lcv1.GetPlaceBriefRequest_CityName{CityName: "Sintra"}}
		if m := placeBrief(t, h, req); m.Photo != nil {
			t.Errorf("photo = %+v", m.Photo)
		}
		if len(photos.got) != 0 {
			t.Errorf("a transient city was looked up: %v", photos.got)
		}
	})

	// M7: once the brief's deadline has passed the photo is skipped outright:
	// no lookup that can only fail, and no Warn for it.
	t.Run("deadline passed skips the lookup", func(t *testing.T) {
		old := placeBriefTimeout
		placeBriefTimeout = 50 * time.Millisecond
		t.Cleanup(func() { placeBriefTimeout = old })

		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		photos := &fakePhotos{err: context.DeadlineExceeded}
		cond := &fakeConditions{block: true}
		h := NewHandler(&countingWeather{days: fallbackDays(3)}, false, logger).
			WithPlaceHero(PlaceHero{Cities: cities, Conditions: cond, Photos: photos})
		m := placeBrief(t, h, byID)
		if len(photos.got) != 0 {
			t.Errorf("the photo was looked up after the deadline: %v", photos.got)
		}
		if strings.Contains(buf.String(), "city photo failed") {
			t.Errorf("a skipped photo was logged as a failure:\n%s", buf.String())
		}
		if m.Photo != nil || m.GetCity().GetId() != lisbonID.String() {
			t.Errorf("brief = %+v", m)
		}
	})

	t.Run("store failure keeps the brief and logs no coordinates", func(t *testing.T) {
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		photos := &fakePhotos{err: fmt.Errorf("read city photo: %w",
			&url.Error{Op: "Get", URL: "https://db.example.test/q?lat=38.72&lon=-9.14", Err: errors.New("i/o timeout")})}
		cond := &fakeConditions{c: wkConditions(10)}
		h := NewHandler(&countingWeather{}, false, logger).WithPlaceHero(PlaceHero{Cities: cities, Conditions: cond, Photos: photos})
		m := placeBrief(t, h, byID)
		if m.Photo != nil || len(m.GetDaily()) != 10 {
			t.Errorf("brief = %+v", m)
		}
		out := buf.String()
		for _, leak := range []string{"38.72", "-9.14", "lat="} {
			if strings.Contains(out, leak) {
				t.Errorf("%q leaked into logs:\n%s", leak, out)
			}
		}
		if !strings.Contains(out, "i/o timeout") || !strings.Contains(out, lisbonID.String()) {
			t.Errorf("failure and city_id should be logged:\n%s", out)
		}
	})
}
