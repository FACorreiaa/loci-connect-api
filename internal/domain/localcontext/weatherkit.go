package localcontext

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/sync/singleflight"
)

const (
	weatherKitBaseURL = "https://weatherkit.apple.com"
	// weatherKitLegalURL is where Apple's data-source attribution lives; every
	// response names it in its metadata, and this covers one that does not.
	weatherKitLegalURL    = "https://developer.apple.com/weatherkit/data-source-attribution/"
	weatherKitServiceName = "Apple Weather"

	sourceWeatherKit     = "wk"
	sourceWeatherKitAttr = "wk-attr"
	sourceWeatherKitFail = "wk-fail"

	// A token is signed for 30 minutes and replaced after 25, so one in
	// flight never reaches Apple already expired.
	weatherKitTokenLifetime = 30 * time.Minute
	weatherKitTokenReuse    = 25 * time.Minute

	// Apple marks current weather stale after about 5 minutes. A hero shown a
	// few times an hour does not need it fresher than this, and every refetch
	// is billed.
	weatherKitFreshFloor = 15 * time.Minute
	// A stale answer outlives freshness by this much, so an exhausted budget
	// or an Apple outage still shows recent weather rather than none.
	weatherKitStaleWindow = 3 * time.Hour
	// After a failed fetch a place is not asked again for this long: a stale
	// copy is served meanwhile, or with none the caller is sent to the
	// fallback at once, so an outage costs neither a 6 s wait per request nor
	// a budget unit per request.
	weatherKitCoolOff = 2 * time.Minute
	// weatherKitFetchTimeout bounds one refresh: the weather call and, when
	// its cache has run out, the attribution call.
	weatherKitFetchTimeout = 6 * time.Second
	weatherKitAttrTTL      = 24 * time.Hour
	weatherKitMaxBody      = 2 << 20
)

// WeatherKitOptions configures NewWeatherKit.
type WeatherKitOptions struct {
	TeamID, ServiceID, KeyID string
	PrivateKeyPEM            []byte
	// DailyBudget is how many billed weather calls a UTC day may make. Zero or
	// less allows none: every hero falls back to the forecast adapter, which
	// turns WeatherKit off without unsetting its keys. That is the opposite of
	// routing.NewDailyBudget, where zero means no limit; a paid API fails
	// closed.
	DailyBudget int
	BaseURL     string           // "" = https://weatherkit.apple.com
	HTTPClient  *http.Client     // nil = &http.Client{Timeout: 6 * time.Second}
	Now         func() time.Time // nil = time.Now
}

// WeatherKit answers place-hero conditions from Apple WeatherKit's REST API.
//
// Every request is billed, so it is wrapped in three layers that each save a
// call: a cache fresh for at least 15 minutes, a singleflight that collapses
// concurrent misses for one place, and a daily budget. When the budget is spent
// or Apple fails, a stale answer up to three hours old is served instead, and
// a failure is not retried for that place for two minutes.
//
// It uses a plain http.Client rather than httpx on purpose: httpx retries, and
// every retry here would be another billed call.
type WeatherKit struct {
	teamID, serviceID, keyID string
	key                      *ecdsa.PrivateKey
	baseURL                  string
	http                     *http.Client
	now                      func() time.Time
	cache                    *signalCache
	logger                   *slog.Logger
	group                    singleflight.Group

	tokenMu  sync.Mutex
	token    string
	issuedAt time.Time

	budget wkBudget
}

var _ ConditionsProvider = (*WeatherKit)(nil)

// NewWeatherKit builds the client. It fails when the key does not parse, so a
// bad WEATHERKIT_PRIVATE_KEY stops the boot rather than every request.
func NewWeatherKit(o WeatherKitOptions, cache *signalCache, logger *slog.Logger) (*WeatherKit, error) {
	key, err := jwt.ParseECPrivateKeyFromPEM(o.PrivateKeyPEM)
	if err != nil {
		return nil, fmt.Errorf("weatherkit: parse private key: %w", err)
	}
	w := &WeatherKit{
		teamID:    o.TeamID,
		serviceID: o.ServiceID,
		keyID:     o.KeyID,
		key:       key,
		baseURL:   strings.TrimRight(o.BaseURL, "/"),
		http:      o.HTTPClient,
		now:       o.Now,
		cache:     cache,
		logger:    logger,
		budget:    wkBudget{limit: o.DailyBudget},
	}
	if w.baseURL == "" {
		w.baseURL = weatherKitBaseURL
	}
	if w.http == nil {
		w.http = &http.Client{Timeout: weatherKitFetchTimeout}
	}
	if w.now == nil {
		w.now = time.Now
	}
	if w.logger == nil {
		w.logger = slog.Default()
	}
	return w, nil
}

// wkEntry is one cached answer. FreshUntil and StaleUntil are checked against
// the client's clock; the store's own TTL only evicts the entry once it can no
// longer be served. StaleUntil is fixed when the answer is fetched, so a
// cool-off that moves FreshUntil never stretches the stale window.
type wkEntry struct {
	C          Conditions
	FreshUntil time.Time
	StaleUntil time.Time
}

// wkFailEntry marks a place whose last fetch failed with nothing stale to
// serve. Until it runs out, the place answers (nil, nil) without a fetch.
type wkFailEntry struct {
	Until time.Time
}

// wkAttrEntry caches Apple's branding. The legal URL is not part of it: each
// weather response names its own.
type wkAttrEntry struct {
	ServiceName, LogoLightURL, LogoDarkURL string
	FreshUntil                             time.Time
}

// Conditions answers current weather and the daily forecast for a rounded
// position. (nil, nil) means there is nothing to serve: over budget, or in the
// cool-off after a failure, with nothing recent enough to fall back on.
func (w *WeatherKit) Conditions(ctx context.Context, lat2, lon2 float64) (*Conditions, error) {
	key := fmt.Sprintf("%.2f,%.2f", lat2, lon2)
	now := w.now()
	if e, ok := cacheGet[wkEntry](w.cache, sourceWeatherKit, key); ok && now.Before(e.FreshUntil) {
		return &e.C, nil
	}
	if w.coolingOff(key, now) {
		return nil, nil
	}
	out, err, _ := w.group.Do(key, func() (any, error) {
		// The flight answers every waiter, so it must not die with the caller
		// that happened to start it: it runs detached, under its own timeout.
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), weatherKitFetchTimeout)
		defer cancel()
		return w.refresh(fctx, key, lat2, lon2)
	})
	if err != nil {
		return nil, err
	}
	// Every waiter on the flight gets the same pointer; callers only read it.
	c, _ := out.(*Conditions)
	return c, nil
}

// refresh runs once per flight, so the whole stale-or-fetch decision is made
// here and every waiter gets the same answer.
func (w *WeatherKit) refresh(ctx context.Context, key string, lat2, lon2 float64) (*Conditions, error) {
	now := w.now()
	prev, have := cacheGet[wkEntry](w.cache, sourceWeatherKit, key)
	if have && now.Before(prev.FreshUntil) {
		return &prev.C, nil
	}
	if w.coolingOff(key, now) {
		return nil, nil
	}
	staleOK := have && now.Before(prev.StaleUntil)

	ok, firstRefusal := w.budget.take(now)
	if !ok {
		if firstRefusal {
			// Once a UTC day, and never with the key: it is the position.
			w.logger.Warn("weatherkit: daily budget spent; serving stale or fallback weather until 00:00 UTC",
				slog.Int("daily_budget", w.budget.limit))
		}
		if staleOK {
			return &prev.C, nil
		}
		return nil, nil
	}

	c, freshUntil, err := w.fetch(ctx, lat2, lon2, now)
	if err != nil {
		if staleOK {
			w.logger.Warn("weatherkit: serving stale conditions", slog.String("error", redactErr(err)))
			// Cool-off: the stale copy is served as if fresh for a while, and
			// keeps its own stale deadline.
			prev.FreshUntil = now.Add(weatherKitCoolOff)
			if prev.StaleUntil.Before(prev.FreshUntil) {
				prev.FreshUntil = prev.StaleUntil
			}
			cacheSet(w.cache, sourceWeatherKit, key, prev, prev.StaleUntil.Sub(now))
			return &prev.C, nil
		}
		cacheSet(w.cache, sourceWeatherKitFail, key, wkFailEntry{Until: now.Add(weatherKitCoolOff)}, weatherKitCoolOff)
		return nil, err
	}
	staleUntil := freshUntil.Add(weatherKitStaleWindow)
	cacheSet(w.cache, sourceWeatherKit, key, wkEntry{C: *c, FreshUntil: freshUntil, StaleUntil: staleUntil},
		staleUntil.Sub(now))
	return c, nil
}

// coolingOff reports whether the place's last fetch failed less than
// weatherKitCoolOff ago with nothing stale to serve.
func (w *WeatherKit) coolingOff(key string, now time.Time) bool {
	e, ok := cacheGet[wkFailEntry](w.cache, sourceWeatherKitFail, key)
	return ok && now.Before(e.Until)
}

// fetch makes the one billed request and maps it. The URL carries the
// coordinates in its path, so errors quote it only inside the *url.Error that
// net/http builds, which redactErr knows how to cut.
func (w *WeatherKit) fetch(ctx context.Context, lat2, lon2 float64, now time.Time) (*Conditions, time.Time, error) {
	token, err := w.providerToken()
	if err != nil {
		return nil, time.Time{}, err
	}
	// No timezone, dailyStart or dailyEnd: without a zone WeatherKit starts
	// each day at the place's own local midnight, and a wrong one shifts them.
	endpoint := fmt.Sprintf("%s/api/v1/weather/en/%.2f/%.2f?dataSets=currentWeather,forecastDaily", w.baseURL, lat2, lon2)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("weatherkit request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := w.http.Do(req)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("weatherkit request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, time.Time{}, fmt.Errorf("weatherkit: status %d", resp.StatusCode)
	}
	var body wkResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, weatherKitMaxBody)).Decode(&body); err != nil {
		return nil, time.Time{}, fmt.Errorf("weatherkit decode: %w", err)
	}
	if body.CurrentWeather == nil && body.ForecastDaily == nil {
		return nil, time.Time{}, errors.New("weatherkit: response has no datasets")
	}

	c := body.toConditions()
	c.Attribution = w.attribution(ctx, now)
	if body.CurrentWeather != nil && body.CurrentWeather.Metadata.AttributionURL != "" {
		c.Attribution.LegalURL = body.CurrentWeather.Metadata.AttributionURL
	}
	return c, body.freshUntil(now), nil
}

// providerToken returns a cached ES256 JWT, minting a new one once the old is
// 25 minutes into its 30. Same shape as APNSSender.providerToken.
func (w *WeatherKit) providerToken() (string, error) {
	w.tokenMu.Lock()
	defer w.tokenMu.Unlock()
	now := w.now()
	if w.token != "" && now.Sub(w.issuedAt) < weatherKitTokenReuse {
		return w.token, nil
	}
	// sub must be the Services ID, not the bundle or team: Apple answers 401
	// otherwise.
	claims := jwt.MapClaims{
		"iss": w.teamID,
		"sub": w.serviceID,
		"iat": now.Unix(),
		"exp": now.Add(weatherKitTokenLifetime).Unix(),
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	tok.Header["kid"] = w.keyID
	tok.Header["id"] = w.teamID + "." + w.serviceID
	signed, err := tok.SignedString(w.key)
	if err != nil {
		return "", fmt.Errorf("weatherkit: sign token: %w", err)
	}
	w.token, w.issuedAt = signed, now
	return signed, nil
}

// attribution returns Apple's branding, cached for a day. It is free and
// unauthenticated, so it is not budgeted; when it fails the conditions still
// go out, credited by name without logos.
func (w *WeatherKit) attribution(ctx context.Context, now time.Time) Attribution {
	out := Attribution{Provider: "weatherkit", ServiceName: weatherKitServiceName, LegalURL: weatherKitLegalURL}
	e, ok := cacheGet[wkAttrEntry](w.cache, sourceWeatherKitAttr, "en")
	if !ok || !now.Before(e.FreshUntil) {
		fetched, err := w.fetchAttribution(ctx)
		if err != nil {
			w.logger.Warn("weatherkit: attribution unavailable", slog.String("error", redactErr(err)))
			return out
		}
		e = fetched
		e.FreshUntil = now.Add(weatherKitAttrTTL)
		cacheSet(w.cache, sourceWeatherKitAttr, "en", e, weatherKitAttrTTL)
	}
	if e.ServiceName != "" {
		out.ServiceName = e.ServiceName
	}
	out.LogoLightURL, out.LogoDarkURL = e.LogoLightURL, e.LogoDarkURL
	return out
}

func (w *WeatherKit) fetchAttribution(ctx context.Context) (wkAttrEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.baseURL+"/attribution/en", nil)
	if err != nil {
		return wkAttrEntry{}, fmt.Errorf("weatherkit attribution request: %w", err)
	}
	resp, err := w.http.Do(req)
	if err != nil {
		return wkAttrEntry{}, fmt.Errorf("weatherkit attribution request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return wkAttrEntry{}, fmt.Errorf("weatherkit attribution: status %d", resp.StatusCode)
	}
	var body struct {
		ServiceName string `json:"serviceName"`
		LogoLight   string `json:"logoLight@2x"`
		LogoDark    string `json:"logoDark@2x"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, weatherKitMaxBody)).Decode(&body); err != nil {
		return wkAttrEntry{}, fmt.Errorf("weatherkit attribution decode: %w", err)
	}
	return wkAttrEntry{
		ServiceName:  body.ServiceName,
		LogoLightURL: w.absolute(body.LogoLight),
		LogoDarkURL:  w.absolute(body.LogoDark),
	}, nil
}

// absolute resolves Apple's host-relative logo paths against the base URL.
func (w *WeatherKit) absolute(path string) string {
	if strings.HasPrefix(path, "/") {
		return w.baseURL + path
	}
	return path
}

// wkBudget caps billed calls per UTC day, in process. It resets on restart and
// each replica keeps its own; both are accepted while production runs one
// replica, because cachestore.Store has no atomic increment to share it. A
// limit of zero or less allows no calls at all (see WeatherKitOptions).
type wkBudget struct {
	mu      sync.Mutex
	limit   int
	day     string
	used    int
	refused bool // a call has been refused today
}

// take spends one call. When it refuses, firstRefusal says whether this is
// the day's first refusal, so the caller can log the exhaustion once a day.
func (b *wkBudget) take(now time.Time) (ok, firstRefusal bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if day := now.UTC().Format("2006-01-02"); day != b.day {
		b.day, b.used, b.refused = day, 0, false
	}
	if b.used >= b.limit {
		firstRefusal = !b.refused
		b.refused = true
		return false, firstRefusal
	}
	b.used++
	return true, false
}

// --- WeatherKit wire types ---

type wkResponse struct {
	CurrentWeather *struct {
		Metadata            wkMetadata `json:"metadata"`
		AsOf                time.Time  `json:"asOf"`
		Temperature         float64    `json:"temperature"`
		TemperatureApparent float64    `json:"temperatureApparent"`
		ConditionCode       string     `json:"conditionCode"`
		Daylight            bool       `json:"daylight"`
	} `json:"currentWeather"`
	ForecastDaily *struct {
		Metadata wkMetadata `json:"metadata"`
		Days     []wkDay    `json:"days"`
	} `json:"forecastDaily"`
}

type wkMetadata struct {
	AttributionURL string    `json:"attributionURL"`
	ExpireTime     time.Time `json:"expireTime"`
}

type wkDay struct {
	ForecastStart       time.Time  `json:"forecastStart"`
	TemperatureMax      float64    `json:"temperatureMax"`
	TemperatureMin      float64    `json:"temperatureMin"`
	ConditionCode       string     `json:"conditionCode"`
	PrecipitationChance float64    `json:"precipitationChance"`
	Sunrise             *time.Time `json:"sunrise"` // absent in polar day and night
	Sunset              *time.Time `json:"sunset"`
}

func (r wkResponse) toConditions() *Conditions {
	c := &Conditions{}
	if cw := r.CurrentWeather; cw != nil {
		c.Current = &CurrentConditions{
			AsOf:          cw.AsOf,
			TempC:         cw.Temperature,
			FeelsLikeC:    cw.TemperatureApparent,
			ConditionCode: cw.ConditionCode,
			Condition:     conditionWord(cw.ConditionCode),
			IsDaylight:    cw.Daylight,
		}
	}
	if fd := r.ForecastDaily; fd != nil {
		days := fd.Days
		if len(days) > placeBriefMaxDays {
			days = days[:placeBriefMaxDays]
		}
		c.Daily = make([]ForecastDay, 0, len(days))
		for _, d := range days {
			c.Daily = append(c.Daily, d.toForecastDay())
		}
	}
	return c
}

func (d wkDay) toForecastDay() ForecastDay {
	return ForecastDay{
		Date:          d.ForecastStart,
		HighC:         d.TemperatureMax,
		LowC:          d.TemperatureMin,
		ConditionCode: d.ConditionCode,
		Condition:     conditionWord(d.ConditionCode),
		PrecipProb:    min(max(d.PrecipitationChance, 0), 1),
		Sunrise:       d.Sunrise,
		Sunset:        d.Sunset,
	}
}

// freshUntil is the earliest dataset expiry, floored at weatherKitFreshFloor.
// An answer missing a dataset, or with no days, is held for the floor only, so
// the missing half is asked for again soon rather than when the other expires.
func (r wkResponse) freshUntil(now time.Time) time.Time {
	if r.CurrentWeather == nil || r.ForecastDaily == nil || len(r.ForecastDaily.Days) == 0 {
		return now.Add(weatherKitFreshFloor)
	}
	var earliest time.Time
	for _, m := range []*wkMetadata{r.currentMetadata(), r.dailyMetadata()} {
		if m != nil && !m.ExpireTime.IsZero() && (earliest.IsZero() || m.ExpireTime.Before(earliest)) {
			earliest = m.ExpireTime
		}
	}
	return now.Add(max(weatherKitFreshFloor, earliest.Sub(now)))
}

func (r wkResponse) currentMetadata() *wkMetadata {
	if r.CurrentWeather == nil {
		return nil
	}
	return &r.CurrentWeather.Metadata
}

func (r wkResponse) dailyMetadata() *wkMetadata {
	if r.ForecastDaily == nil {
		return nil
	}
	return &r.ForecastDaily.Metadata
}
