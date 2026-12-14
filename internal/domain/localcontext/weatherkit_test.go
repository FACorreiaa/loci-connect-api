package localcontext

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	wkTestTeamID    = "TEAM123456"
	wkTestServiceID = "fyi.example.weatherkit"
	wkTestKeyID     = "KEY1234567"
)

// wkClock is a settable clock. The stub's handler goroutines read it to stamp
// expireTime, so it is guarded.
type wkClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *wkClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *wkClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// wkStub stands in for weatherkit.apple.com: the weather endpoint serves the
// Lisbon fixture with expireTime taken from the test clock, and the
// attribution endpoint serves its fixture. Weather and attribution hits are
// counted apart, because only the first is billed.
type wkStub struct {
	srv   *httptest.Server
	clock *wkClock
	pem   []byte
	key   *ecdsa.PrivateKey

	mu          sync.Mutex
	weatherHits int
	attrHits    int
	auths       []string
	paths       []string
	rawQueries  []string

	// Knobs, set before the calls they affect.
	currentTTL, dailyTTL time.Duration
	extraDays            int
	failAfter            int    // > 0: weather answers 500 once it has served this many
	attrStatus           int    // 0 = 200
	legalURL             string // non-empty: replaces currentWeather.metadata.attributionURL
	arrived              chan struct{}
	release              chan struct{} // non-nil: weather blocks until it is closed
}

func newWKStub(t *testing.T) *wkStub {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	weather, err := os.ReadFile("testdata/weatherkit_lisbon.json")
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	attribution, err := os.ReadFile("testdata/weatherkit_attribution.json")
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}

	s := &wkStub{
		clock:      &wkClock{t: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)},
		pem:        pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}),
		key:        key,
		currentTTL: 5 * time.Minute,
		dailyTTL:   time.Hour,
	}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/weather/"):
			s.serveWeather(t, w, r, weather)
		case r.URL.Path == "/attribution/en":
			s.mu.Lock()
			s.attrHits++
			status := s.attrStatus
			s.mu.Unlock()
			if status != 0 {
				w.WriteHeader(status)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(attribution)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *wkStub) serveWeather(t *testing.T, w http.ResponseWriter, r *http.Request, fixture []byte) {
	s.mu.Lock()
	s.weatherHits++
	hits := s.weatherHits
	s.auths = append(s.auths, r.Header.Get("Authorization"))
	s.paths = append(s.paths, r.URL.Path)
	s.rawQueries = append(s.rawQueries, r.URL.RawQuery)
	failAfter, extraDays, legalURL := s.failAfter, s.extraDays, s.legalURL
	currentTTL, dailyTTL := s.currentTTL, s.dailyTTL
	arrived, release := s.arrived, s.release
	s.mu.Unlock()

	if release != nil {
		if arrived != nil {
			arrived <- struct{}{}
		}
		<-release
	}
	if failAfter > 0 && hits > failAfter {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	var doc map[string]any
	if err := json.Unmarshal(fixture, &doc); err != nil {
		t.Errorf("fixture: %v", err)
		return
	}
	now := s.clock.Now()
	current := doc["currentWeather"].(map[string]any)
	daily := doc["forecastDaily"].(map[string]any)
	current["metadata"].(map[string]any)["expireTime"] = now.Add(currentTTL).Format(time.RFC3339)
	if legalURL != "" {
		current["metadata"].(map[string]any)["attributionURL"] = legalURL
	}
	daily["metadata"].(map[string]any)["expireTime"] = now.Add(dailyTTL).Format(time.RFC3339)
	days := daily["days"].([]any)
	for range extraDays {
		days = append(days, days[len(days)-1])
	}
	daily["days"] = days

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(doc)
}

func (s *wkStub) client(t *testing.T, budget int) *WeatherKit {
	t.Helper()
	w, err := NewWeatherKit(WeatherKitOptions{
		TeamID:        wkTestTeamID,
		ServiceID:     wkTestServiceID,
		KeyID:         wkTestKeyID,
		PrivateKeyPEM: s.pem,
		DailyBudget:   budget,
		BaseURL:       s.srv.URL,
		HTTPClient:    s.srv.Client(),
		Now:           s.clock.Now,
	}, newSignalCache(newTestStore(t), nil), slog.New(slog.NewTextHandler(discard{}, nil)))
	if err != nil {
		t.Fatalf("NewWeatherKit: %v", err)
	}
	return w
}

func (s *wkStub) counts() (weather, attr int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.weatherHits, s.attrHits
}

func (s *wkStub) auth(i int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.auths[i]
}

func (s *wkStub) advance(d time.Duration) { s.clock.Set(s.clock.Now().Add(d)) }

func mustConditions(t *testing.T, w *WeatherKit, lat2, lon2 float64) *Conditions {
	t.Helper()
	c, err := w.Conditions(context.Background(), lat2, lon2)
	if err != nil {
		t.Fatalf("Conditions: %v", err)
	}
	if c == nil {
		t.Fatal("Conditions: got nil, want an answer")
	}
	return c
}

func TestWeatherKitTokenClaims(t *testing.T) {
	s := newWKStub(t)
	mustConditions(t, s.client(t, 100), 38.72, -9.14)

	bearer, ok := strings.CutPrefix(s.auth(0), "Bearer ")
	if !ok {
		t.Fatalf("Authorization = %q, want a bearer token", s.auth(0))
	}
	tok, err := jwt.Parse(bearer, func(*jwt.Token) (any, error) { return &s.key.PublicKey, nil },
		jwt.WithValidMethods([]string{"ES256"}), jwt.WithTimeFunc(s.clock.Now))
	if err != nil {
		t.Fatalf("token does not verify with the public key: %v", err)
	}
	for k, want := range map[string]string{"alg": "ES256", "kid": wkTestKeyID, "id": wkTestTeamID + "." + wkTestServiceID} {
		if got := tok.Header[k]; got != want {
			t.Errorf("header %s = %v, want %q", k, got, want)
		}
	}
	claims := tok.Claims.(jwt.MapClaims)
	if claims["iss"] != wkTestTeamID || claims["sub"] != wkTestServiceID {
		t.Errorf("iss/sub = %v/%v, want %s/%s", claims["iss"], claims["sub"], wkTestTeamID, wkTestServiceID)
	}
	iat, _ := claims["iat"].(float64)
	exp, _ := claims["exp"].(float64)
	if exp-iat != 1800 {
		t.Errorf("exp-iat = %v, want 1800", exp-iat)
	}
	if int64(iat) != s.clock.Now().Unix() {
		t.Errorf("iat = %v, want %d (Unix seconds)", iat, s.clock.Now().Unix())
	}
	if len(claims) != 4 {
		t.Errorf("claims = %v, want exactly iss, sub, iat, exp", claims)
	}
}

func TestWeatherKitTokenReminted25Minutes(t *testing.T) {
	s := newWKStub(t)
	w := s.client(t, 100)

	mustConditions(t, w, 38.72, -9.14)
	s.advance(24*time.Minute + 59*time.Second)
	mustConditions(t, w, 41.15, -8.61)
	s.advance(time.Second)
	mustConditions(t, w, 40.42, -3.70)

	if s.auth(0) != s.auth(1) {
		t.Error("a token 24m59s old was re-minted; it should be reused")
	}
	if s.auth(1) == s.auth(2) {
		t.Error("a token 25m old was reused; it should be re-minted")
	}
}

func TestWeatherKitRequestShape(t *testing.T) {
	s := newWKStub(t)
	mustConditions(t, s.client(t, 100), 38.72, -9.14)

	s.mu.Lock()
	path, raw := s.paths[0], s.rawQueries[0]
	s.mu.Unlock()
	if path != "/api/v1/weather/en/38.72/-9.14" {
		t.Errorf("path = %q", path)
	}
	// A wrong or explicit zone shifts the daily buckets; asking for no zone
	// gives the place's own local midnight.
	if raw != "dataSets=currentWeather,forecastDaily" {
		t.Errorf("query = %q, want exactly dataSets=currentWeather,forecastDaily", raw)
	}
	for _, banned := range []string{"timezone", "dailyStart", "dailyEnd"} {
		if strings.Contains(raw, banned) {
			t.Errorf("query carries %s", banned)
		}
	}
}

func TestWeatherKitMapsFixture(t *testing.T) {
	s := newWKStub(t)
	c := mustConditions(t, s.client(t, 100), 38.72, -9.14)

	cur := c.Current
	if cur == nil {
		t.Fatal("no current conditions")
	}
	if cur.TempC != 18.4 || cur.FeelsLikeC != 16.2 {
		t.Errorf("temps = %v/%v, want 18.4/16.2", cur.TempC, cur.FeelsLikeC)
	}
	if cur.ConditionCode != "PartlyCloudy" || cur.Condition != "Clouds" || !cur.IsDaylight {
		t.Errorf("current = %+v", cur)
	}
	if want := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC); !cur.AsOf.Equal(want) {
		t.Errorf("AsOf = %v, want %v", cur.AsOf, want)
	}

	if len(c.Daily) != 10 {
		t.Fatalf("days = %d, want 10", len(c.Daily))
	}
	d0 := c.Daily[0]
	if want := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC); !d0.Date.Equal(want) {
		t.Errorf("Daily[0].Date = %v, want %v", d0.Date, want)
	}
	if d0.PrecipProb != 0.35 || d0.HighC != 17.5 || d0.LowC != 10.2 {
		t.Errorf("Daily[0] = %+v", d0)
	}
	if d0.ConditionCode != "PartlyCloudy" || d0.Condition != "Clouds" {
		t.Errorf("Daily[0] condition = %q/%q", d0.ConditionCode, d0.Condition)
	}
	if d0.Sunrise == nil || d0.Sunset == nil {
		t.Error("Daily[0] sun times missing")
	}

	want := Attribution{
		Provider:     "weatherkit",
		ServiceName:  "Apple Weather",
		LogoLightURL: s.srv.URL + "/assets/branding/light@2x.png",
		LogoDarkURL:  s.srv.URL + "/assets/branding/dark@2x.png",
		LegalURL:     "https://developer.apple.com/weatherkit/data-source-attribution/",
	}
	if c.Attribution != want {
		t.Errorf("attribution = %+v, want %+v", c.Attribution, want)
	}
}

// The legal URL is whatever the response names, not the constant.
func TestWeatherKitLegalURLFromResponse(t *testing.T) {
	s := newWKStub(t)
	s.legalURL = "https://example.test/attribution"
	c := mustConditions(t, s.client(t, 100), 38.72, -9.14)
	if c.Attribution.LegalURL != "https://example.test/attribution" {
		t.Errorf("LegalURL = %q, want the response's attributionURL", c.Attribution.LegalURL)
	}
}

func TestWeatherKitMapsFixtureKeepsTenDays(t *testing.T) {
	s := newWKStub(t)
	s.extraDays = 1
	c := mustConditions(t, s.client(t, 100), 38.72, -9.14)
	if len(c.Daily) != placeBriefMaxDays {
		t.Errorf("days = %d, want %d", len(c.Daily), placeBriefMaxDays)
	}
}

// Sun times are absent in polar day and night; the day must still map.
func TestWeatherKitMissingSunTimesAreNil(t *testing.T) {
	var day wkDay
	if err := json.Unmarshal([]byte(`{"forecastStart":"2026-12-14T00:00:00Z","precipitationChance":1.4}`), &day); err != nil {
		t.Fatal(err)
	}
	got := day.toForecastDay()
	if got.Sunrise != nil || got.Sunset != nil {
		t.Errorf("sun times = %v/%v, want nil", got.Sunrise, got.Sunset)
	}
	if got.PrecipProb != 1 {
		t.Errorf("PrecipProb = %v, want clamped to 1", got.PrecipProb)
	}
}

func TestWeatherKitCachesUntilExpireWithFloor(t *testing.T) {
	s := newWKStub(t) // current expires in 5 m, daily in 1 h
	w := s.client(t, 100)

	mustConditions(t, w, 38.72, -9.14)
	s.advance(14 * time.Minute)
	mustConditions(t, w, 38.72, -9.14)
	if n, _ := s.counts(); n != 1 {
		t.Fatalf("at +14m: %d upstream requests, want 1 (the 15 m floor keeps it fresh)", n)
	}
	s.advance(2 * time.Minute)
	mustConditions(t, w, 38.72, -9.14)
	if n, _ := s.counts(); n != 2 {
		t.Fatalf("at +16m: %d upstream requests, want 2", n)
	}
}

func TestWeatherKitSingleflight(t *testing.T) {
	s := newWKStub(t)
	s.arrived = make(chan struct{}, 8)
	s.release = make(chan struct{})
	w := s.client(t, 100)

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := w.Conditions(context.Background(), 38.72, -9.14); err != nil {
				errs <- err
			}
		}()
	}
	select {
	case <-s.arrived:
		// Give the other seven time to join the flight before it lands. Those
		// that arrive later find the cache filled; either way there is one
		// request.
		time.Sleep(50 * time.Millisecond)
	case <-time.After(5 * time.Second):
		t.Error("no upstream request arrived")
	}
	close(s.release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("Conditions: %v", err)
	}
	if n, _ := s.counts(); n != 1 {
		t.Errorf("%d upstream requests, want 1", n)
	}
}

// Eight places at once contend the budget and the token: exactly the budget is
// spent, the rest fall back, and one token serves every request.
func TestWeatherKitBudgetAndTokenUnderContention(t *testing.T) {
	s := newWKStub(t)
	w := s.client(t, 5)

	var wg sync.WaitGroup
	var mu sync.Mutex
	answered, fellBack := 0, 0
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := w.Conditions(context.Background(), 10+float64(i), 20)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				t.Errorf("Conditions: %v", err)
			case c == nil:
				fellBack++
			default:
				answered++
			}
		}()
	}
	wg.Wait()

	if answered != 5 || fellBack != 3 {
		t.Errorf("answered %d, fell back %d; want 5 and 3", answered, fellBack)
	}
	if n, _ := s.counts(); n != 5 {
		t.Errorf("%d upstream requests, want 5", n)
	}
	for i := range 5 {
		if s.auth(i) != s.auth(0) {
			t.Errorf("request %d carried a different token", i)
		}
	}
}

func TestWeatherKitBudgetServesStaleThenFallsBack(t *testing.T) {
	s := newWKStub(t) // t0 is 10:00Z, so +3h15m stays on the same UTC day
	w := s.client(t, 1)
	t0 := s.clock.Now()

	first := mustConditions(t, w, 38.72, -9.14)

	s.clock.Set(t0.Add(20 * time.Minute))
	stale := mustConditions(t, w, 38.72, -9.14)
	if !reflect.DeepEqual(stale, first) {
		t.Errorf("over budget: got %+v, want the stale %+v", stale, first)
	}
	if n, _ := s.counts(); n != 1 {
		t.Fatalf("over budget: %d upstream requests, want 1", n)
	}

	freshUntil := t0.Add(15 * time.Minute)
	s.clock.Set(freshUntil.Add(3*time.Hour + time.Second))
	c, err := w.Conditions(context.Background(), 38.72, -9.14)
	if err != nil || c != nil {
		t.Fatalf("past the stale window: got (%v, %v), want (nil, nil)", c, err)
	}

	s.clock.Set(time.Date(2026, 12, 15, 0, 0, 1, 0, time.UTC))
	mustConditions(t, w, 38.72, -9.14)
	if n, _ := s.counts(); n != 2 {
		t.Errorf("next UTC day: %d upstream requests, want 2", n)
	}
}

func TestWeatherKitUpstreamErrorServesStale(t *testing.T) {
	s := newWKStub(t)
	s.failAfter = 1
	w := s.client(t, 100)
	t0 := s.clock.Now()

	first := mustConditions(t, w, 38.72, -9.14)

	s.clock.Set(t0.Add(20 * time.Minute))
	stale := mustConditions(t, w, 38.72, -9.14)
	if !reflect.DeepEqual(stale, first) {
		t.Errorf("upstream 500: got %+v, want the stale %+v", stale, first)
	}
	if n, _ := s.counts(); n != 2 {
		t.Fatalf("%d upstream requests, want 2 (the refetch was attempted)", n)
	}

	s.clock.Set(t0.Add(15*time.Minute + 3*time.Hour + time.Second))
	c, err := w.Conditions(context.Background(), 38.72, -9.14)
	if err == nil || c != nil {
		t.Fatalf("past the stale window: got (%v, %v), want an error", c, err)
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("error %q should carry the status", err)
	}
}

func TestWeatherKitErrorsCarryNoCoordinates(t *testing.T) {
	s := newWKStub(t)
	w := s.client(t, 100)
	s.srv.Close()

	c, err := w.Conditions(context.Background(), 38.72, -9.14)
	if err == nil || c != nil {
		t.Fatalf("closed upstream: got (%v, %v), want an error", c, err)
	}
	// redactErr only cuts the URL out of a *url.Error, so the client must
	// never quote it any other way.
	var ue *url.Error
	if !errors.As(err, &ue) {
		t.Errorf("error %T is not a *url.Error, so redactErr cannot cut its URL", err)
	}
	msg := redactErr(err)
	for _, coord := range []string{"38.72", "-9.14"} {
		if strings.Contains(msg, coord) {
			t.Errorf("redacted error %q carries %s", msg, coord)
		}
	}
}

func TestWeatherKitAttribution(t *testing.T) {
	t.Run("cached for 24 hours", func(t *testing.T) {
		s := newWKStub(t)
		w := s.client(t, 100)

		mustConditions(t, w, 38.72, -9.14)
		s.advance(time.Minute)
		mustConditions(t, w, 41.15, -8.61)
		if _, n := s.counts(); n != 1 {
			t.Fatalf("within 24 h: %d attribution fetches, want 1", n)
		}

		s.advance(24*time.Hour - time.Minute + time.Second)
		mustConditions(t, w, 40.42, -3.70)
		if _, n := s.counts(); n != 2 {
			t.Fatalf("after 24 h + 1 s: %d attribution fetches, want 2", n)
		}
	})

	t.Run("a failed fetch keeps the conditions", func(t *testing.T) {
		s := newWKStub(t)
		s.attrStatus = http.StatusInternalServerError
		c := mustConditions(t, s.client(t, 100), 38.72, -9.14)

		a := c.Attribution
		if a.Provider != "weatherkit" || a.ServiceName != "Apple Weather" {
			t.Errorf("attribution = %+v", a)
		}
		if a.LogoLightURL != "" || a.LogoDarkURL != "" {
			t.Errorf("logos = %q/%q, want none", a.LogoLightURL, a.LogoDarkURL)
		}
		if c.Current == nil || len(c.Daily) == 0 {
			t.Error("conditions dropped with the attribution")
		}
	})
}

func TestNewWeatherKitRejectsBadKey(t *testing.T) {
	_, err := NewWeatherKit(WeatherKitOptions{
		TeamID: wkTestTeamID, ServiceID: wkTestServiceID, KeyID: wkTestKeyID,
		PrivateKeyPEM: []byte("x"), DailyBudget: 1,
	}, nil, nil)
	if err == nil {
		t.Error("a key that does not parse must be refused")
	}
}
