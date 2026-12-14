# Place hero, server half: implementation plan

> **For agentic workers:** use superpowers:subagent-driven-development or superpowers:executing-plans, one task at a time and in order. Each task is TDD: write the failing test, watch it fail, write the code, watch it pass, commit.

## Spec

`/Users/fernandocorreia/.claude/plans/memoized-wiggling-thunder.md`. The sections this plan follows are "Owner decisions", "Data / RPC", "Server", "Phases" (including the Phase 0 WeatherKit results) and "Verification". The proto is `loci-connect-proto` PR #69, tagged **v5.63.0**. The spec says v5.62.0, but that tag already exists (`git tag` in the proto worktree) and is what `go.mod` pins today.

**Goal:** `GetPlaceBrief` answers the landing hero from WeatherKit, falling back to the existing forecast, with the resolved city and a pre-blurred city photo. `GetPlaceHighlights` lists credited POIs from the database. `GetCityGastronomy` gains `cached_only`.

**Architecture:** Everything sits in `internal/domain/localcontext` beside `GetHereBrief`, behind `Handler.WithPlaceHero`. If `WithPlaceHero` is never called, both RPCs answer `Unimplemented`. WeatherKit is a new `ConditionsProvider`, and the existing `WeatherAdapter` remains the fallback. City photos are baked by the existing `cmd/preference-rerank` job into a new `city_photos` table. The request path only queues a `pending` row.

## Global Constraints

- **Privacy.**
  - Device coordinates are rounded to 2 dp at the handler edge with `roundCoord` (`internal/domain/localcontext/here_brief_handler.go`). Nothing downstream ever sees the raw value.
  - Coordinates never appear in logs, error strings, span attributes or metric labels. Log errors only through `redactErr` (`log_redact.go`).
  - Never pass device coordinates to:
    - `city.RepositoryImpl.GetCity`: it logs them and puts them on span attributes (`city_repository.go:570`).
    - `FindCityNear`: it formats them into its errors (`city_repository_resolve.go:135`).
    - `Resolver.Resolve` with `Lat`/`Lon` set: `resolveFromCoordinates` logs them (`city_resolver.go:211`).
    - Any helper in `internal/domain/poi/poi_nearby.go`, or the distance query in `poi_repository.go` (~2595, which logs `lat`/`lon` at Debug).
  - WeatherKit puts coordinates in the URL **path**, and `httpx` and `net/http` wrap the URL into errors. Task 3 makes `redactErr` drop the path as well as the query.
- **Config.** Every new variable goes through `pkg/config`: a `rawEnv` field in `environ.go`, a `Config` field, and a `variables()` or `special()` entry in `characterization_test.go`. `TestEveryVariableInTheSourceIsCharacterized` fails otherwise. The one exception is `PLACE_HERO_ENABLED`, which is read with `envFlag("PLACE_HERO_ENABLED", false)` in `cmd/api/dependencies.go:1948`, as the spec says and as every other feature switch there does.
- **Tests never use a real key or a real upstream.** WeatherKit, Wikidata, Commons and S3 are `httptest` stub servers. The ES256 key is generated in-test, as `internal/domain/push/apns_test.go:27-29` does (`ecdsa.GenerateKey(elliptic.P256(), …)` + `x509.MarshalPKCS8PrivateKey`). The owner makes the one live WeatherKit call by hand. It is not a test.
- **Goroutines.** `localcontext` already runs `testsupport.Main` (`main_test.go`). Any new package that starts a goroutine, or whose tests do, gets a `main_test.go` calling `testsupport.Main(m, nil)` (`internal/testsupport/leakcheck.go`). Fix a leak by closing what started it. Do not add `automaxprocs` and do not call `runtime.GOMAXPROCS`; `.golangci.yml` rejects both.
- **Switch.** `PLACE_HERO_ENABLED`, default **false**. When it is off, `WithPlaceHero` is not called and both RPCs return `connect.CodeUnimplemented`.
- **Migrations.** goose files live in `pkg/db/migrations/NNNN_name.up.sql`, with Up and Down in the same file, as `0146_fix_my_day.up.sql` does. The last number on `origin/main` today is **0146**. This plan uses 0147 and 0148; take the next free numbers at execution time and run `make check-migrations`.
- **No LLM calls** anywhere in this feature. `cached_only` must never reach `aiClient.Generate`.
- **Commits.** Subject: `type(scope): a lower-case sentence`, as the git log does (`feat(tripaction): a fix reads the request's zone when the city has none`, `chore(proto): adopt v5.61.0`). Body: why, in full sentences. Last line: `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. `git add` explicit paths only, never `-A`, because other sessions share these checkouts.
- **Pre-commit hook** (`.githooks/pre-commit`). It runs gofumpt v0.11.0 and golangci-lint through `go run`. When the module cache lacks something, the hook fails with `not a git repository` in `~/go/pkg/mod/cache/vcs`. Prefetch outside the hook: `GOPRIVATE=github.com/FACorreiaa/loci-connect-proto go mod download`; `go run mvdan.cc/gofumpt@v0.11.0 -l <file>`; `make lint`.
- **Commands** (all in `Makefile`): `make test`: `go test -v -race -coverprofile=coverage.out ./...`; `make test-integration`: `-tags=integration -p 1`, needs Docker. `make lint`, `make nilaway`, `make check-fmt`, `make check-migrations`. `make generate`: `buf generate` from the go.mod proto tag, then `go mod tidy` and `go mod vendor`. `vendor/` and `go.work` are gitignored. There is no `go.work` today.
- **House style.** Comments say why, in full sentences, like the surrounding code. Small files, each doing one job.
- **Order.** Task 1 depends on the v5.63.0 tag. Tasks 2–7, 11–12 and 14–15 do not need the new proto and can start first.
- **Reconciling the spec with the code.** The code wins in these places: `cities` has **no population column**, so DB matches are ordered by coordinates, then GeoNames id, then age. `cities.country` is free text ("Portugal", "PT", "Unknown"). The ISO code is derived with `countryCodeFromName` (`localcontext/news_countries.go:45`). `poi` imports `city`, so the Commons parsing moves to a new `pkg/commons` (Task 10), and the photo pipeline lives in a new `internal/domain/cityphoto` rather than `city/city_photo.go`. A second reason: `city` has an integration-only `TestMain` (`city_integration_test.go:26`), so it cannot take a plain goleak `TestMain`. The spec uses `device_time_zone` whenever the city's zone is unfilled; this plan uses it on the **device** branch only (Task 8), because on the trip and home branches the device is usually somewhere else.

### Task 1: Adopt loci-connect-proto v5.63.0

The controller dispatches this only after the tag exists. Today `git ls-remote --tags https://github.com/FACorreiaa/loci-connect-proto.git v5.63.0` prints nothing.

**Files:**
- Modify: `go.mod`, `go.sum`
- Regenerate (committed): `gen/github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/localcontext/localcontext.pb.go`; `…/localcontext/localcontextconnect/localcontext.connect.go`; `…/loci/gastronomy/gastronomy.pb.go`; any other file the tag diff touches.
- Create: `internal/domain/localcontext/place_brief_handler_test.go`, the off-switch pin. Tasks 8, 13 and 18 add to it.

**Interfaces:**
- Produces, from `lcv1` (`…/gen/go/loci/localcontext`): `GetPlaceBriefRequest`, with the oneof `Where` (`GetDevice()`, `GetCityId()`, `GetCityName()`), plus `GetDeviceTimeZone()` and `GetCountryCode()`. `PlaceCoordinates`, `PlaceBrief`, `ResolvedCity`, `CurrentConditions`, `ForecastDay`, `WeatherAttribution`, `CityPhoto`. `GetPlaceHighlightsRequest` (device | city_id, `limit` 0..12), `GetPlaceHighlightsResponse`, `PlaceHighlight`.
- `gastronomyv1.GetCityGastronomyRequest.GetCachedOnly()`.
- `Handler` already embeds `localcontextconnect.UnimplementedLocalContextServiceHandler` (`handler.go:18`), so the two new RPCs compile and answer `Unimplemented` with no code.

**Steps:**
1. Confirm the tag contains this change. Tags are cut for several branches at once. `git -C ../proto-place-hero fetch --tags`; `git -C ../proto-place-hero show v5.63.0:proto/loci/localcontext/localcontext.proto | grep -c 'rpc GetPlaceBrief'` → `1`; `git -C ../proto-place-hero show v5.63.0:proto/loci/gastronomy/gastronomy.proto | grep -c 'cached_only = 3'` → `1`.
2. `rm -f go.work go.work.sum` (none present today).
3. `GOPROXY=direct go get github.com/FACorreiaa/loci-connect-proto/v5@v5.63.0`. Or use the form the module-cache note prefers: `GOPRIVATE=github.com/FACorreiaa/loci-connect-proto go get …@v5.63.0`.
4. `make generate`. It regenerates `gen/` from the tag with the plugins pinned in `buf.gen.yaml` (`protocolbuffers/go:v1.36.10`, `connectrpc/go:v1.16.2`), then runs `go mod tidy` and `go mod vendor`. `vendor/` is ignored.
5. Check the generated headers. If one names a different `protoc-gen-go` than v1.36.10, it came from a local toolchain; revert that churn.
6. Write `TestPlaceHeroRPCsAreUnimplementedWhenOff`: `NewHandler(StubWeather{}, true, quietLogger())`; `GetPlaceBrief` with `Where: &lcv1.GetPlaceBriefRequest_CityName{CityName: "Lisbon"}` → `connect.CodeUnimplemented`; `GetPlaceHighlights` with `Where: &lcv1.GetPlaceHighlightsRequest_CityId{CityId: uuid.NewString()}` → `connect.CodeUnimplemented`.

   This test pins behaviour. It passes at once and must keep passing.

**Verification:** `go build ./... && go test -race -count=1 ./internal/domain/localcontext/ ./internal/domain/gastronomy/`

**Commit:** `chore(proto): adopt v5.63.0`. Body: "Adds GetPlaceBrief, GetPlaceHighlights and GetCityGastronomy cached_only. Both new RPCs answer Unimplemented until the place hero is wired."

### Task 2: WeatherKit credentials in pkg/config and their production guard

**Files:**
- Modify: `pkg/config/environ.go`, `pkg/config/config.go`
- Test: `pkg/config/characterization_test.go`

**Interfaces:**
```go
// pkg/config/config.go
type WeatherKitConfig struct {
	TeamID, ServiceID, KeyID string
	// PrivateKey is the .p8 (PKCS#8 PEM). WEATHERKIT_PRIVATE_KEY carries it
	// inline as PEM or base64, read with apnsKeyFromEnv like APNS_KEY_P8.
	PrivateKey  []byte
	DailyBudget int // WEATHERKIT_DAILY_BUDGET, default 12000
}
func (c WeatherKitConfig) Enabled() bool // all four credentials present
// Config gains: WeatherKit WeatherKitConfig
func checkWeatherKit(raw *rawEnv) error
```
- `rawEnv` gains `WeatherKitTeamID` (`env:"WEATHERKIT_TEAM_ID"`), `WeatherKitServiceID`, `WeatherKitKeyID`, `WeatherKitPrivateKey` and `WeatherKitDailyBudget`.
- Values are trimmed with `orDefault`/`strings.TrimSpace`, as the APNs fields are (`config.go` ~446–520). The budget is `asInt(raw.WeatherKitDailyBudget, 12000)`.

**Guard decision.** WeatherKit feeds the hero only. It does not replace `WEATHER_PROVIDER`, and `NewWeatherAdapterFromEnv` (`localcontext/weather_env.go`) has no `weatherkit` value.
- `checkWeatherKit` runs in the production block (`config.go:765`), **before** `checkWeatherLicence`. `checkWeatherLicence` returns early when `OPENMETEO_API_KEY` is set, so the WeatherKit check must not depend on it. **None of the four set:** OK. The hero falls back to the existing adapter. **One to three set** (blank counts as unset): refuse to boot with `weatherKitPartialErr`. A partial set would leave the hero on the fallback without saying so. **All four set:** the PEM must decode with `pem.Decode` + `x509.ParsePKCS8PrivateKey` to an `*ecdsa.PrivateKey` on `elliptic.P256()`. Otherwise refuse with `weatherKitKeyErr`.
- `checkWeatherLicence` gains `case "weatherkit": return errors.New(weatherKitProviderErr)`. Without it, that value fell to `default` and showed the misleading Open-Meteo error.
- The spec's "plus either an OpenWeather key or air quality off" is already enforced. The fallback is the existing adapter, which the `openweather` and `stub` cases already guard, so no new rule is needed. The spec words this as a provider case, which contradicts "hero only"; this decision resolves that.
- Outside production, a partial set just leaves `Enabled()` false. Task 8 logs that at boot.

```go
const (
	weatherKitPartialErr = "WEATHERKIT_TEAM_ID, WEATHERKIT_SERVICE_ID, WEATHERKIT_KEY_ID and WEATHERKIT_PRIVATE_KEY must be set together in production"
	weatherKitKeyErr     = "WEATHERKIT_PRIVATE_KEY must be the ES256 .p8 key (PKCS#8 PEM, P-256) from the Apple Developer portal"
	weatherKitProviderErr = "WEATHER_PROVIDER=weatherkit is not a forecast provider: WeatherKit serves the place hero only; use openweather or a paid openmeteo"
)
```

**Steps (TDD):**
1. In `characterization_test.go`:
   - `variables()` gains:
     - `trim("WEATHERKIT_TEAM_ID", "WeatherKit.TeamID", "", "TEAM123456")`
     - `trim("WEATHERKIT_SERVICE_ID", "WeatherKit.ServiceID", "", "fyi.example.weatherkit")`
     - `trim("WEATHERKIT_KEY_ID", "WeatherKit.KeyID", "", "KEY1234567")`
     - `num("WEATHERKIT_DAILY_BUDGET", "WeatherKit.DailyBudget", 12000, 500)`
   - `special()` gains `"WEATHERKIT_PRIVATE_KEY": base64(apnsKeyBytes)`. A placeholder is fine: `special()` sets `APP_ENV=staging` (`characterization_test.go:316`), so `fullEnv()` never reaches `checkWeatherKit`.
   - `TestEveryVariableReachesItsField` sets `want.WeatherKit.PrivateKey`.
   - Run it and watch it fail.
2. Add a package-level test helper that builds a valid P-256 PKCS#8 PEM, plus a P-384 one, generated in-test. Add rows to the `TestProductionOnlyVariables` table, using `productionEnvironment()`:

   | case | env | want |
   |---|---|---|
   | weatherkit none | — | `""` |
   | weatherkit all four, P-256 | TEAM/SERVICE/KEY + valid PEM | `""` |
   | weatherkit all four, base64 PEM | key base64-encoded | `""` |
   | weatherkit team only | `WEATHERKIT_TEAM_ID=T` | `weatherKitPartialErr` |
   | weatherkit no key | team, service, key id | `weatherKitPartialErr` |
   | weatherkit blank key | three + `WEATHERKIT_PRIVATE_KEY=blank` | `weatherKitPartialErr` |
   | weatherkit key not PEM | four, key `"not a key"` | `weatherKitKeyErr` |
   | weatherkit P-384 key | four, P-384 PEM | `weatherKitKeyErr` |
   | weatherkit partial beside paid open-meteo | `OPENMETEO_API_KEY` kept + team only | `weatherKitPartialErr` |
   | provider weatherkit | noMeteo + `WEATHER_PROVIDER=weatherkit` | `weatherKitProviderErr` |
3. Add `"WEATHERKIT_TEAM_ID": "T"` to `TestProductionOnlyVariablesAreIgnoredElsewhere`, so a partial set boots outside production.
4. Implement, then run.

**Verification:** `go test -race -count=1 ./pkg/config/`

**Commit:** `feat(config): WeatherKit credentials, refused in production when only partly set`

### Task 3: Conditions types, WeatherKit condition words, fallback attribution and path redaction

**Files:**
- Create: `internal/domain/localcontext/conditions.go`, `internal/domain/localcontext/conditions_test.go`
- Modify: `internal/domain/localcontext/log_redact.go`, `openweather.go`, `openmeteo.go`

**Interfaces:**
```go
type CurrentConditions struct {
	AsOf                 time.Time
	TempC, FeelsLikeC    float64
	ConditionCode        string // provider code, e.g. "PartlyCloudy"
	Condition            string // WeatherDay vocabulary, e.g. "Clouds"
	IsDaylight           bool
}
type ForecastDay struct {
	Date            time.Time // local midnight at the place for WeatherKit; UTC day for the fallbacks
	HighC, LowC     float64
	ConditionCode   string
	Condition       string
	PrecipProb      float64 // 0..1
	Sunrise, Sunset *time.Time
}
type Attribution struct{ Provider, ServiceName, LogoLightURL, LogoDarkURL, LegalURL string }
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
func (a *OpenWeatherAdapter) Attribution() Attribution // {"openweather", "OpenWeather", "", "", "https://openweathermap.org/"}
func (a *OpenMeteoAdapter) Attribution() Attribution   // {"openmeteo", "Open-Meteo", "", "", "https://open-meteo.com/"}
func conditionWord(weatherKitCode string) string
func forecastDaysFrom(days []WeatherDay) []ForecastDay // ConditionCode "", no sun times
const placeBriefMaxDays = 10
```
- The provider strings match the proto comment on `WeatherAttribution.provider`.
- The legal URLs are UNVERIFIED against each provider's attribution terms; the owner confirms them.
- `StubWeather` gets no `Attribution`, so the brief sends an empty attribution plus `weather_is_estimated`.

**Condition words.** The existing vocabulary:
- `conditionForWMOCode` (`openmeteo.go:187`) emits Clear, Clouds, Fog, Drizzle, Rain, Snow and Storm.
- OpenWeather emits `weather[0].main` (`openweather.go:185`): Clear, Clouds, Rain, Drizzle, Thunderstorm, Snow, Mist, Haze and others.
- Two readers depend on it: Web `conditionIcon` (`fixday-read-web/src/components/LocalWeather.tsx:17`) substring-matches clear, cloud, rain|drizzle, snow, thunder and mist|fog|haze. `isWet` (`score.go:180`) matches rain, storm and snow.
- So thunder must map to **"Thunderstorm"**, which contains both "thunder" and "storm". Open-Meteo's "Storm" already misses the web icon; that is out of scope here, so flag it to the web PR.

| WeatherKit `conditionCode` | word |
|---|---|
| Clear, MostlyClear, Hot, Frigid | Clear |
| PartlyCloudy, MostlyCloudy, Cloudy, Breezy, Windy | Clouds |
| Foggy | Fog |
| Haze, Smoky, BlowingDust | Haze |
| Drizzle, FreezingDrizzle | Drizzle |
| Rain, HeavyRain, SunShowers, FreezingRain, Hail | Rain |
| IsolatedThunderstorms, ScatteredThunderstorms, Thunderstorms, StrongStorms, TropicalStorm, Hurricane | Thunderstorm |
| Snow, HeavySnow, Flurries, SunFlurries, Sleet, WintryMix, Blizzard, BlowingSnow | Snow |
| anything else, including "" | Clouds (`conditionForWMOCode`'s default) |

Phase 0 verified only "Clear" and "Rain". The rest of the list is Apple's documented enum, UNVERIFIED against live REST output, which is why the default branch is required.

**Redaction.** `redactErr` cuts `u.Path`, `u.RawPath` and `u.RawQuery`, leaving `scheme://host`. Its doc comment says why: WeatherKit carries the position in the path.

**Steps (TDD):** write each test first, then the code.
1. `TestConditionWord`: table, every row above plus `"SomethingNew"` → `"Clouds"`.
2. `TestConditionWordsKeepTheirReaders`: every word for a rain, thunder or snow code satisfies `isWet(WeatherDay{Condition: w})`; every word in the table contains one of the web substrings `clear, cloud, rain, drizzle, snow, thunder, fog, haze`.
3. `TestRedactErrDropsPathCoordinates`: `fmt.Errorf("weatherkit request: %w", &url.Error{Op: "Get", URL: "https://weatherkit.apple.com/api/v1/weather/en/38.72/-9.14?dataSets=currentWeather", Err: errors.New("i/o timeout")})`. The redacted text: contains `weatherkit.apple.com` and `i/o timeout`; does not contain `38.72`, `-9.14` or `dataSets`.

   `TestGetHereBriefLogsNoCoordinates` must still pass.
4. `TestFallbackAttribution`: `NewOpenMeteoAdapter("", "", nil).Attribution().Provider == "openmeteo"`, and the OpenWeather adapter gives `"openweather"`.
5. `TestForecastDaysFrom` copies Date, HighC, LowC, Condition and PrecipProb, and leaves ConditionCode and sun times empty.

**Verification:** `go test -race -count=1 ./internal/domain/localcontext/ -run 'ConditionWord|RedactErr|FallbackAttribution|ForecastDaysFrom|HereBrief'`

**Commit:** `feat(localcontext): conditions types and WeatherKit condition words; redaction drops URL paths`

### Task 4: WeatherKit client

**Files:**
- Create: `internal/domain/localcontext/weatherkit.go`, `internal/domain/localcontext/weatherkit_test.go`
- Create fixtures: `internal/domain/localcontext/testdata/weatherkit_lisbon.json`: Phase 0 field names. `currentWeather{metadata{expireTime,attributionURL}, asOf, temperature: 18.4, temperatureApparent: 16.2, conditionCode: "PartlyCloudy", daylight: true}` and `forecastDaily{metadata{expireTime}, days[10]{forecastStart, temperatureMax, temperatureMin, conditionCode, precipitationChance, sunrise, sunset}}`, with day 0 `forecastStart` `"2026-12-14T00:00:00Z"` and `precipitationChance` 0.35. `internal/domain/localcontext/testdata/weatherkit_attribution.json`: `{"serviceName":"Apple Weather","logoLight@2x":"/assets/branding/light@2x.png","logoDark@2x":"/assets/branding/dark@2x.png", …}`. The stub replaces `expireTime` with values from the test clock.

**Interfaces:**
```go
type WeatherKitOptions struct {
	TeamID, ServiceID, KeyID string
	PrivateKeyPEM            []byte
	DailyBudget              int
	BaseURL                  string           // "" = https://weatherkit.apple.com
	HTTPClient               *http.Client     // nil = &http.Client{Timeout: 6 * time.Second}
	Now                      func() time.Time // nil = time.Now
}
func NewWeatherKit(o WeatherKitOptions, cache *signalCache, logger *slog.Logger) (*WeatherKit, error) // error when the key does not parse
func (w *WeatherKit) Conditions(ctx context.Context, lat2, lon2 float64) (*Conditions, error)
var _ ConditionsProvider = (*WeatherKit)(nil)
```

**Behaviour:**
- **Token.** Copy the shape of `APNSSender.providerToken` (`internal/domain/push/apns.go:240`). `jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"iss": TeamID, "iat": now, "exp": now+30m, "sub": ServiceID})`, with header `kid=KeyID` and `id=TeamID+"."+ServiceID`. Parse the key with `jwt.ParseECPrivateKeyFromPEM` (`golang-jwt/jwt/v5 v5.4.0` is in `go.mod`). Reuse the token while `now-issuedAt < 25m`. Guard it with a mutex. Phase 0 found that `sub` must be the Services ID.
- **Request.** `GET {base}/api/v1/weather/en/{lat2:%.2f}/{lon2:%.2f}?dataSets=currentWeather,forecastDaily`, with `Authorization: Bearer <jwt>`. **No `timezone`, no `dailyStart`/`dailyEnd`**, per Phase 0. Use a plain `*http.Client`, **not** `httpx`. `httpx.Config.withDefaults` turns `MaxRetries: 0` into the default (`pkg/httpx/client.go:63-66`), and every retry would be a billed call. Body cap: `io.LimitReader` 2 MB. Errors must quote the URL only through a `*url.Error`, so `redactErr` can cut it. Never `fmt.Errorf("…%f…", lat)`.
- **Mapping.** Current: `temperature`→TempC, `temperatureApparent`→FeelsLikeC, `daylight`→IsDaylight, `asOf`→AsOf, and `conditionCode` → ConditionCode plus `conditionWord`. Days: `forecastStart`→Date, `temperatureMax`/`temperatureMin`, `precipitationChance` clamped to 0..1, `sunrise`/`sunset` (nil when absent). Keep at most `placeBriefMaxDays`.
- **Attribution.** Fetch `GET {base}/attribution/en` (no auth), cached 24 h in `signalCache` under source `"wk-attr"`, key `"en"`. `ServiceName` comes from `serviceName`. The logo URLs are `logoLight@2x` and `logoDark@2x`, made absolute against `base` when they start with `/`. `LegalURL` is `currentWeather.metadata.attributionURL`, defaulting to `https://developer.apple.com/weatherkit/data-source-attribution/`. `Provider` is `"weatherkit"`. If the attribution fetch fails, keep the conditions with `ServiceName: "Apple Weather"` and no logos, and log `redactErr`. The attribution fetch does not count against the budget.
- **Cache.** Entry `wkEntry{C Conditions; FreshUntil time.Time}` goes in `signalCache` under source `"wk"`, key `"%.2f,%.2f"`, which gives `signal:wk:38.72,-9.14` (`cacheKeyFor`, `signals_cache.go`). `FreshUntil = now + max(15m, min(current.expireTime, daily.expireTime) − now)`. The earliest dataset governs, floored at 15 min. Phase 0 saw ~5 min for current, so in practice the floor applies. Store TTL = `FreshUntil − now + 3h`, so a stale copy outlives freshness.
- **Singleflight** (`golang.org/x/sync/singleflight`, already used in `city_resolver.go:137`), keyed by the cache key. Re-check the cache inside.
- **Budget.** An in-process counter `{day string (UTC YYYY-MM-DD); used int}` under a mutex. `take()` fails when `used >= DailyBudget`. Production runs `replicaCount: 1` (`platform/infra/apps/loci/api/values-production.yaml:36`). The counter resets on restart, and each replica would get its own budget. Both are accepted: `cachestore.Store` has no atomic increment (`pkg/cachestore/store.go:31`). Over budget: return the stale entry if `now < FreshUntil+3h`, else `(nil, nil)`. Upstream error: return the stale entry within the same window, with nil error, logging `redactErr`. Past the window, return the error.

**Steps (TDD):** use a stub server, `newTestStore(t)` from `signals_cache_test.go:11`, and a fake clock. Each test first, then code.
1. `TestWeatherKitTokenClaims`: parse the stub's bearer token with the public key. Header `alg` ES256, `kid` `KEY1234567`, `id` `TEAM123456.fyi.example.weatherkit`; claims `iss` TEAM123456, `sub` fyi.example.weatherkit, `exp−iat == 1800`.
2. `TestWeatherKitTokenReminted25Minutes`: calls at t0 and t0+24m59s (different coordinates, so both miss the cache) carry the same token; t0+25m carries a new one.
3. `TestWeatherKitRequestShape`: path `/api/v1/weather/en/38.72/-9.14`; query has exactly `dataSets=currentWeather,forecastDaily`; there is no `timezone`, `dailyStart` or `dailyEnd`.
4. `TestWeatherKitMapsFixture`: Current: TempC 18.4, FeelsLikeC 16.2, ConditionCode PartlyCloudy, Condition Clouds, IsDaylight true. Daily: `len == 10`; `Daily[0].Date == 2026-12-14T00:00:00Z`; PrecipProb 0.35; Sunrise not nil. Attribution: Provider weatherkit, ServiceName Apple Weather, `LogoLightURL == stubURL+"/assets/branding/light@2x.png"`, LegalURL as in the fixture. An 11-day variant returns 10 days.
5. `TestWeatherKitCachesUntilExpireWithFloor`: `expireTime` is +5 m current and +1 h daily. A second call at +14 m is a hit (1 upstream request); a call at +16 m refetches (2 requests).
6. `TestWeatherKitSingleflight`: 8 goroutines on the same coordinates, while the stub blocks on a channel, make 1 upstream request.
7. `TestWeatherKitBudgetServesStaleThenFallsBack`, with budget 1: First call: fetched. +20 m: equals the first result; upstream count is still 1. FreshUntil+3h+1s: `(nil, nil)`. Next UTC day: fetches again.
8. `TestWeatherKitUpstreamErrorServesStale`: the stub answers 500 after the first request. Stale data comes back with nil error inside the window, and an error past it.
9. `TestWeatherKitErrorsCarryNoCoordinates`: the stub server is closed. The returned error is non-nil, and `redactErr(err)` contains neither `38.72` nor `-9.14`.
10. `TestWeatherKitAttribution`:
    - fetched once across two coordinates within 24 h, and again after 24 h + 1 s;
    - when the endpoint answers 500, ServiceName is Apple Weather and the logos are empty.
11. `TestNewWeatherKitRejectsBadKey`: `PrivateKeyPEM: []byte("x")` → error.

**Verification:** `go test -race -count=1 ./internal/domain/localcontext/ -run WeatherKit` (goleak runs through `main_test.go`).

**Commit:** `feat(localcontext): WeatherKit conditions with a token cache, a daily budget and stale serving`

### Task 5: Forward geocoder decodes GeoNames id and time zone

**Files:**
- Modify: `pkg/geocode/geocode.go`, `pkg/geocode/openmeteo.go`
- Test: `pkg/geocode/openmeteo_test.go`

**Interfaces:**
- `geocode.Place` gains `GeoNamesID int64` and `Timezone string` (IANA).
- `searchResponse` decodes `id` (int64) and `timezone`.
- `cacheKey` becomes `fmt.Sprintf("geocode:fwd:v2:%d:%s", …)`. Cached `[]Place` JSON lives 30 days (`ttlHit`), so without the version bump, Lisbon would keep returning `GeoNamesID` 0 for a month.

That Open-Meteo's `id` *is* the GeoNames id is UNVERIFIED in this repo. Lisbon's GeoNames id is 2267057; check one live response once.

**Steps (TDD):**
1. `TestSearchDecodesGeoNamesIDAndTimezone`: a stub returns `{"results":[{"id":2267057,"name":"Lisbon","latitude":38.71667,"longitude":-9.13333,"feature_code":"PPLC","country_code":"PT","country":"Portugal","admin1":"Lisbon","timezone":"Europe/Lisbon","population":517802}]}`. Expect `GeoNamesID == 2267057` and `Timezone == "Europe/Lisbon"`.
2. `TestSearchIgnoresUnversionedCache`: pre-seed the store with `"geocode:fwd:5:lisbon"` holding an old `[]Place` without an id. Search hits the stub (count 1) and returns the id.
3. Implement.

**Verification:** `go test -race -count=1 ./pkg/geocode/ ./internal/domain/city/`

**Commit:** `feat(geocode): forward results carry the GeoNames id and time zone`

### Task 6: City id columns and non-logging place-city queries

**Files:**
- Create: `pkg/db/migrations/0147_city_ids.up.sql` (next free number)
- Create: `internal/domain/city/city_place_repository.go`
- Test: `internal/domain/city/city_place_repository_test.go` (pgxmock, untagged) and `internal/domain/city/city_place_repository_integration_test.go` (`//go:build integration`)

**DDL.** `cities.timezone` already exists (`0146_fix_my_day.up.sql:5`).
```sql
-- +goose Up
-- +goose StatementBegin
-- GeoNames and Wikidata ids: what the place hero's photo lookup keys on, and
-- what tells two same-named cities apart. NULL until first filled.
ALTER TABLE cities ADD COLUMN geonames_id BIGINT;
ALTER TABLE cities ADD COLUMN wikidata_id TEXT;
CREATE INDEX IF NOT EXISTS idx_cities_geonames_id ON cities (geonames_id) WHERE geonames_id IS NOT NULL;
-- +goose StatementEnd
-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_cities_geonames_id;
ALTER TABLE cities DROP COLUMN IF EXISTS wikidata_id;
ALTER TABLE cities DROP COLUMN IF EXISTS geonames_id;
-- +goose StatementEnd
```

**Interfaces:** these are methods on `*RepositoryImpl`, **not** added to the `Repository` interface (`city_repository.go:23`), whose fakes would break. They use a new struct, not `locitypes.CityDetail`, which 8 `RowToStructByName` scans depend on.
```go
type PlaceCity struct {
	ID         uuid.UUID
	Name       string
	Country    string   // free text as stored
	Lat, Lon   *float64 // NULL center_location → nil
	TimeZone   string   // "" when NULL
	GeoNamesID int64    // 0 when NULL
	WikidataID string
}
// NearestCity: the closest row with coordinates within maxKm, or nil.
func (r *RepositoryImpl) NearestCity(ctx context.Context, lat2, lon2, maxKm float64) (*PlaceCity, error)
func (r *RepositoryImpl) PlaceCityByID(ctx context.Context, id uuid.UUID) (*PlaceCity, error) // nil when absent
// PlaceCitiesByName: LOWER(name) = LOWER($1), ordered by
// (center_location IS NOT NULL) DESC, (geonames_id IS NOT NULL) DESC, created_at.
func (r *RepositoryImpl) PlaceCitiesByName(ctx context.Context, name string, limit int) ([]PlaceCity, error)
// FillCityGeo never overwrites: COALESCE(geonames_id, $2), COALESCE(timezone, NULLIF($3, '')).
func (r *RepositoryImpl) FillCityGeo(ctx context.Context, id uuid.UUID, geonamesID int64, timeZone string) error
```
- **Non-logging:** no `r.logger` calls, no spans, and error strings never format the arguments (`fmt.Errorf("nearest city: %w", err)`).
- `NearestCity` uses the same `ST_DWithin` + `<->` shape as `FindCityNear` (`city_repository_resolve.go:135`), passing `lon2, lat2` in that order as it does, with `COALESCE(timezone,'')`, `COALESCE(geonames_id,0)` and `COALESCE(wikidata_id,'')`.

**Steps (TDD):**
1. `TestNearestCityErrorsCarryNoCoordinates` (pgxmock from `go.mod`): the query returns `errors.New("boom")` for `NearestCity(ctx, 38.71, -9.13, 15)`. The error contains `boom` but neither `38.71` nor `-9.13`. Do the same for `PlaceCityByID`.
2. Integration tests, inserting rows named `PlaceHeroTestCity…` and cleaning up as `clearCityTables` does: **Nearest:** a row at (38.7223, -9.1393). `NearestCity(38.71,-9.13,15)` returns it with `GeoNamesID 0`; `NearestCity(40.00,-9.14,15)` returns nil. **Fill:** `FillCityGeo(id, 2267057, "Europe/Lisbon")` sets both. A second `FillCityGeo(id, 1, "Europe/Madrid")` changes nothing. A row whose `timezone` was set by `tripaction` keeps it. **Names:** two `"PlaceHeroTestCity Porto"` rows, one without coordinates. `PlaceCitiesByName` lists the one with coordinates first.
3. Implement, then `make check-migrations`.

**Verification:** `go test -race -count=1 ./internal/domain/city/ && go test -tags=integration -p 1 -count=1 ./internal/domain/city/ -run PlaceCity && make check-migrations`

**Commit:** `feat(city): GeoNames and Wikidata ids, and place-city queries that never log a position`

### Task 7: Place-city resolution for the hero

**Files:**
- Create: `internal/domain/localcontext/place_city.go`, `internal/domain/localcontext/place_city_test.go`

**Interfaces:**
```go
type PlaceCityStore interface {
	NearestCity(ctx context.Context, lat2, lon2, maxKm float64) (*cityrepo.PlaceCity, error)
	PlaceCityByID(ctx context.Context, id uuid.UUID) (*cityrepo.PlaceCity, error)
	PlaceCitiesByName(ctx context.Context, name string, limit int) ([]cityrepo.PlaceCity, error)
	FillCityGeo(ctx context.Context, id uuid.UUID, geonamesID int64, timeZone string) error
}
type ResolvedPlaceCity struct {
	ID          uuid.UUID // uuid.Nil: transient, never written
	Name        string
	CountryCode string    // ISO alpha-2 or ""
	Lat, Lon    float64   // city centre, 2 dp
	HasCentre   bool
	TimeZone    string
	GeoNamesID  int64
}
// PlaceCities is what the handler consumes (faked in Task 8).
type PlaceCities interface {
	FromDevice(ctx context.Context, lat2, lon2 float64, place Place) (*ResolvedPlaceCity, error)
	ByID(ctx context.Context, id uuid.UUID) (*ResolvedPlaceCity, error)
	ByName(ctx context.Context, name, countryCode string) (*ResolvedPlaceCity, error)
}
func NewPlaceCityResolver(store PlaceCityStore, fwd geocode.Forward, resolver CityResolver, logger *slog.Logger) *PlaceCityResolver
```
`CityResolver` is the existing interface in `score_handler.go:32` (`Resolve(ctx, cityrepo.ResolveQuery)`). A nil `fwd` or `resolver` is supported and means DB only.

**Rules:**
- **Usable place.** `FeatureCode` starts with `PPL` and is not `PPLX` (section), `PPLH` (historical), `PPLQ` (abandoned) or `PPLW` (destroyed). `rankPlaces` (`city_resolver.go:359`) keeps every `PPL*`, so this filter is new.
- **FromDevice** (the steps run in this order):
  1. `NearestCity(lat2, lon2, 15)`. On a hit, `ensureGeo(row)` and return. Lisbon and Barcelona land here.
  2. If `place.Locality != ""`:
     - `fwd.Search(place.Locality, 10)`; keep usable places whose `CountryCode` equals `place.CountryCode` (when known) and that lie within `geo.HaversineKm` 30 km of (lat2, lon2); take the highest `Population`.
     - Then call `resolver.Resolve(ctx, cityrepo.ResolveQuery{Name: p.Name, CountryCode: p.CountryCode, NearLat: p.Lat, NearLon: p.Lon})`. The name is the geocoder's canonical spelling, and `NearLat`/`NearLon` are the city centre, never the device. **Never set `Lat`/`Lon`.**
     - If the `Resolved` row lies more than 30 km from `p`, discard it and return `p` as transient. `FindCityCandidates` is fuzzy (`similarity > 0.3`).
     - Else `FillCityGeo(row.ID, p.GeoNamesID, p.Timezone)`.
  3. Otherwise return nil. The hero shows the region only.
- **ensureGeo(row).** When `GeoNamesID == 0 || TimeZone == ""` and the row has a centre: `fwd.Search(row.Name, 10)`, keeping usable places within 30 km of the centre; take the nearest; `FillCityGeo`; use the values in this response. Bounded by `herePlaceTimeout` (2 s). Failures are logged with `city_id` only.
- **ByID.** `PlaceCityByID`; nil → nil. Then `ensureGeo`.
- **ByName(name, cc).** This branch never calls `Resolve`, `SaveCity` or anything else that writes a row.
  1. `PlaceCitiesByName(name, 20)`, filtered by country when `cc != ""`: `countryCodeFromName(row.Country) == strings.ToUpper(cc)` (`news_countries.go:45`). Take the first; `ensureGeo`.
  2. If `cc == ""` and the rows span more than one non-empty country code → nil (ambiguous).
  3. If there is no row: `fwd.Search(name, 10)`, keeping usable places whose name `strings.EqualFold`s `name` and, when `cc != ""`, whose `CountryCode == cc`. If `cc == ""` and the matches span more than one country → nil. Else take the top by `Population` as transient (`ID = uuid.Nil`), with `GeoNamesID`/`Timezone` from the geocoder.
- **Country code** for a DB row: `countryCodeFromName(row.Country)`. When that is "", use the hint (`place.CountryCode` on the device branch, `cc` by name).
- **Rounding.** All coordinates in `ResolvedPlaceCity` go through `roundCoord`.

**Steps (TDD):** use fakes for the store, the geocoder (`geocode.Forward`) and the resolver.
1. **Suburb.** Device (38.75, -9.23) (Amadora); `NearestCity` returns the Lisbon row 12 km away, with ids empty. Expect `ID == lisbonID`. `FillCityGeo` is called with (2267057, "Europe/Lisbon") from the fake geocoder, and the result carries both.
2. **Geocoded city.** No nearest row; `place.Locality "Sintra"`, CountryCode PT; the geocoder returns Sintra PPLA2 at 6 km. `Resolve` gets `Name "Sintra", CountryCode "PT", Lat 0, Lon 0` and returns a row; the result has that id.
3. **PPLX rejected.** The geocoder returns only `"Baixa" FeatureCode PPLX` → nil, and `Resolve` is not called.
4. **More than 30 km rejected.** The geocoder's only match is 31 km away → nil.
5. **Fuzzy DB row too far.** `Resolve` returns a row 200 km away → transient (`ID == uuid.Nil`), Name `Sintra`.
6. **By id.** Unknown → nil. Known → `ensureGeo` fills the ids.
7. **By name.** `("Porto","PT")` with rows `Porto/Portugal` and `Porto/Brazil` returns the Portugal row. `("Porto","")` with the same rows → nil (ambiguous). `("Évora","PT")` with no row and the geocoder returning Évora PT → transient (`ID == uuid.Nil`); `FillCityGeo` and the fake resolver were never called. `("Springfield","")` with the geocoder returning US and GB → nil.
8. **Never logs coordinates.** The fake store returns `errors.New("boom")` and the logger writes to a buffer; `FromDevice(38.72,-9.14,…)` leaves no `38.72` or `-9.14` in it.

**Verification:** `go test -race -count=1 ./internal/domain/localcontext/ -run PlaceCity`

**Commit:** `feat(localcontext): resolve the hero's city from a position, a trip city or a home city name`

### Task 8: GetPlaceBrief without photo, and its wiring

**Files:**
- Create: `internal/domain/localcontext/place_brief_handler.go`
- Modify: `internal/domain/localcontext/handler.go` (field `hero *PlaceHero`); `internal/domain/localcontext/place_brief_handler_test.go`; `cmd/api/dependencies.go` (~1584, after `d.LocalContextHandler = …`).

**Interfaces:**
```go
type PlaceHero struct {
	Cities     PlaceCities
	Conditions ConditionsProvider // nil: fallback adapter only
}
func (h *Handler) WithPlaceHero(p PlaceHero) *Handler
func (h *Handler) GetPlaceBrief(ctx context.Context, req *connect.Request[lcv1.GetPlaceBriefRequest]) (*connect.Response[lcv1.PlaceBrief], error)
func (h *Handler) placeWeather(ctx context.Context, lat2, lon2 float64) (cur *CurrentConditions, days []ForecastDay, attr Attribution)
```

**Behaviour:**
- `h.hero == nil` → `connect.NewError(connect.CodeUnimplemented, errors.New("place hero is off"))`.
- The auth interceptor already covers this RPC: it is not in `publicProcedures` (`cmd/api/router.go:99`), and registration is automatic through `NewLocalContextServiceHandler` (`router.go:561`).
- **device:** `lat2, lon2 := roundCoord(…)`. In parallel (`sync.WaitGroup.Go`, as `GetHereBrief` does): `placeWeather(lat2, lon2)`, and `place := h.lookupPlace(ctx, lat2, lon2)` followed by `Cities.FromDevice(ctx, lat2, lon2, place)`. `lookupPlace` is in `here_brief_handler.go`. `HerePlace` comes from `place`.
- **city_id:** `uuid.Parse`; a failure → InvalidArgument. Handlers are called without protovalidate in tests. `ByID` nil → `CodeNotFound`. Weather at `roundCoord(city centre)`, only when it has one. `HerePlace{Locality: city.Name, CountryCode: cc, CountryName: countryName(cc)}`.
- **device, no city** (`FromDevice` nil or error): weather is still served at (lat2, lon2); `ResolvedCity` is empty except `TimeZone` (device zone rule below); `HerePlace` comes from the reverse geocode, so the hero names the region; no photo lookup.
- **city_name:** `ByName(name, country_code)`. nil → a brief with only `Place.Locality = name`, and no weather call.
- **placeWeather:** If `Conditions != nil`, call it. An error → log `redactErr`. A non-nil result → use it. Otherwise (or on nil/error): `h.weather.Forecast(ctx, lat2, lon2, placeBriefMaxDays)` → `forecastDaysFrom`. `Current` is nil. The attribution comes from `h.weather.(attributed)`, empty when absent. A fallback error → no days and empty attribution, logged with `redactErr`. Cap the days at 10. `weather_is_estimated` is `h.estimated`, but only when the fallback answered. Fallback days are UTC buckets (`openmeteo.go` sets `timezone=UTC`), not local midnight. That is accepted for v1.
- **Time zone.** `ResolvedCity.time_zone = city.TimeZone`. Only on the **device** branch, when that is "", use `device_time_zone` if `time.LoadLocation` accepts it and it is not "" or "Local", the same rule as `tripaction.validZone` (`fix_store.go:104`). It is never stored. On the trip and home branches the device may be elsewhere, so its zone is not the city's.
- **Mapping.** `ResolvedCity{Id: city.ID.String() or "", Name, CountryCode, Latitude/Longitude: 2 dp, TimeZone}`. `CurrentConditions.AsOf` and the day dates use `timestamppb`; `Sunrise`/`Sunset` are set only when non-nil. `Photo` stays unset (Task 13).
- **Wiring** (`cmd/api/dependencies.go`, inside `initHandlers`):
```go
if envFlag("PLACE_HERO_ENABLED", false) {
	var conditions localcontext.ConditionsProvider // untyped nil when off, as journal storage does (~1448)
	if wk := d.Config.WeatherKit; wk.Enabled() {
		k, err := localcontext.NewWeatherKit(localcontext.WeatherKitOptions{TeamID: wk.TeamID, ServiceID: wk.ServiceID, KeyID: wk.KeyID, PrivateKeyPEM: wk.PrivateKey, DailyBudget: wk.DailyBudget}, signalCache, d.Logger)
		if err != nil { d.Logger.Error("weatherkit unavailable; the place hero uses the fallback forecast", slog.String("error", err.Error())) } else { conditions = k }
	} else { d.Logger.Info("weatherkit not configured; the place hero uses the fallback forecast") }
	cities := localcontext.NewPlaceCityResolver(cityrepo.NewCityRepository(d.DB.Pool, d.Logger), newForwardGeocoder(d.AppCache), d.CityResolver, d.Logger)
	d.LocalContextHandler = d.LocalContextHandler.WithPlaceHero(localcontext.PlaceHero{Cities: cities, Conditions: conditions})
}
```
`newForwardGeocoder` is at `dependencies.go:1933`. The `forwardGeocoder` local at line 489 belongs to `initServices` and is not in scope here.

**Steps (TDD):** add to `place_brief_handler_test.go`, reusing `fakePlaces`, `countingWeather` and `quietLogger` from `here_brief_handler_test.go`.
1. **Device happy path.** `Device{38.723456, -9.139876}`. `fakeConditions` and `fakePlaceCities` both saw (38.72, -9.14). City id is set; `Latitude == 38.72`; `Current.TempC == 18.4`; `len(Daily) == 10`; `Attribution.Provider == "weatherkit"`.
2. **WeatherKit gives (nil, nil).** The fallback is asked for 10 days (`countingWeather.n == 10`) and returns 5. `Daily` has 5, `Current` is nil, `Attribution.Provider` comes from a fake `attributed` adapter (`"openmeteo"`).
3. **WeatherKit errors.** Same fallback result.
4. **No conditions, stub fallback.** `NewHandler(StubWeather{}, true, …)` → `WeatherIsEstimated` true.
5. **Day cap.** `fakeConditions` returns 12 days → 10.
6. **By id.** Unknown id → `NotFound`. Known: weather at (38.72, -9.14) for a centre of (38.7223, -9.1393); `Place.Locality == "Lisbon"`, `CountryName == "Portugal"`.
7. **By name.** `CityName "Lisbon"` + `CountryCode "PT"` → `ByName("Lisbon","PT")`. When that returns nil: `Place.Locality == "Lisbon"`, `City.Id == ""`, `Daily` empty, and Conditions not called.
8. **Time zone.** Device + city zone "" + device zone `"Europe/Lisbon"` → `"Europe/Lisbon"`. Device zone `"Not/AZone"` → "". The city_id branch with device zone `"Europe/Lisbon"` and city zone "" → "".
9. **`TestGetPlaceBriefLogsNoCoordinates`.** The logger writes to a buffer. `fakeConditions` errors with `&url.Error{URL: "https://weatherkit.apple.com/api/v1/weather/en/38.72/-9.14?dataSets=currentWeather", Err: errors.New("i/o timeout")}`. The fallback errors with the Open-Meteo query URL. `fakePlaces` and `FromDevice` error with path URLs. The buffer contains none of `38.72`, `-9.14` or `latitude`, and does contain `i/o timeout`.
10. **Rural device.** `FromDevice` returns nil, `fakePlaces` gives `Region: "Alentejo"`: `City.Id == ""`, `Place.Region == "Alentejo"`, `len(Daily) == 10`, and `fakeConditions` saw (38.72, -9.14).
11. Keep `TestPlaceHeroRPCsAreUnimplementedWhenOff` from Task 1.

**Verification:** `go test -race -count=1 ./internal/domain/localcontext/ ./cmd/api/ && go build ./...`

**Commit:** `feat(localcontext): GetPlaceBrief, WeatherKit first and the existing forecast as fallback, behind PLACE_HERO_ENABLED`

### Task 9: GetCityGastronomy cached_only

**Files:**
- Modify: `internal/domain/chat/service/gastronomy.go`, `internal/domain/gastronomy/gastronomy_handler.go`
- Test: `internal/domain/chat/service/gastronomy_test.go`, `internal/domain/gastronomy/gastronomy_handler_test.go`

**Interfaces:**
```go
// chat/service
var ErrGastronomyNotCached = errors.New("gastronomy not cached for this city")
func (l *ServiceImpl) GetCityGastronomy(ctx context.Context, cityID uuid.UUID, cityName string, cachedOnly bool) (*locitypes.CityGastronomy, bool, error)
// gastronomy
type Generator interface {
	GetCityGastronomy(ctx context.Context, cityID uuid.UUID, cityName string, cachedOnly bool) (g *locitypes.CityGastronomy, cached bool, err error)
}
```

**Behaviour.**
- Generation happens in `gastronomy.go:35` after `cachedGastronomy(ctx, key)` misses: `acquireLLMSlot`, then `aiClient.Generate`.
- With `cachedOnly`, return `ErrGastronomyNotCached` straight after the miss, before `acquireLLMSlot`.
- The handler passes `req.Msg.GetCachedOnly()` and maps `ErrGastronomyNotCached` → `connect.CodeNotFound`, without the Error-level log.
- The cache key includes `modelFor(ctx)` (`gastronomyCacheKey`). A model change therefore reads as a miss, which is correct: the dashboard then shows "See what {city} eats".
- `GetCityGastronomy` has no other callers (grep).

**Steps (TDD):**
1. Service, `TestGetCityGastronomyCachedOnlyNeverGenerates`, using `newPlanService(t, newFakeGenerationStore())`: `ai.On("Generate"…)` is never set up, so a call would fail the mock. `GetCityGastronomy(ctx, uuid.Nil, "Porto", true)` → `errors.Is(err, ErrGastronomyNotCached)`, and `len(store.puts) == 0`. Then generate with `false` (with `Generate` mocked `.Once()`); `cachedOnly=true` now returns `cached == true`.
2. Update the existing calls in `gastronomy_test.go` (lines 145–205) to pass `false`.
3. Handler: `fakeGenerator` records `gotCachedOnly`. `CachedOnly: true` is passed through. The error table gains `{ErrGastronomyNotCached, connect.CodeNotFound}`.
4. Implement.

**Verification:** `go test -race -count=1 ./internal/domain/chat/service/ -run Gastronomy ./internal/domain/gastronomy/`

**Commit:** `feat(gastronomy): cached_only answers NotFound on a miss instead of generating`

### Task 10: Shared Commons parsing in pkg/commons

Split out because `poi` imports `city` (`poi_service.go`), so city-photo code cannot reach `poi`'s unexported Commons types.

**Files:**
- Create: `pkg/commons/commons.go`, `pkg/commons/commons_test.go`
- Modify: `internal/domain/poi/poi_images.go` (use the shared types; behaviour unchanged)

**Interfaces:**
```go
package commons
const UserAgent = "LociBot/1.0 (https://lociai.fyi; contact via https://lociai.fyi) Go-http-client" // moved from poi.commonsUserAgent
const Endpoint = "https://commons.wikimedia.org/w/api.php"
type ImageInfo struct {
	URL, ThumbURL, DescriptionURL string
	ThumbWidth, ThumbHeight       int
	ExtMetadata struct{ LicenseShortName, Artist, Credit struct{ Value string } } // json tags as poi_images.go:78
}
type Response struct{ Query struct{ Pages map[string]struct{ Title string; ImageInfo []ImageInfo; Missing *struct{} } } } // formatversion=1
func CleanHTML(s string) string
type Credit struct{ Author, Licence, SourceURL string }
// CreditFor applies "no credit, no image" (poi_images.go:170): licence and author both required.
func CreditFor(info ImageInfo) (Credit, bool)
// AllowsBlurredDerivative: exact allowlist, so "CC BY-NC…" and "…-ND…" never pass on a prefix.
func AllowsBlurredDerivative(licence string) bool
```
- Allowlist regexp: `^(CC0( 1\.0)?|Public domain|CC BY(-SA)? (1\.0|2\.0|2\.5|3\.0|4\.0))$`.
- The exact `LicenseShortName` strings Commons emits for CC0 and public domain are UNVERIFIED. "CC BY-SA 4.0" is the form the spec quotes. Ported variants such as "CC BY-SA 3.0 de" are rejected for now; that is a safe miss.

**Steps (TDD):**
1. `TestAllowsBlurredDerivative`. true: `CC0`, `CC0 1.0`, `Public domain`, `CC BY 2.0`, `CC BY 4.0`, `CC BY-SA 3.0`, `CC BY-SA 4.0`. false: `CC BY-NC 4.0`, `CC BY-NC-SA 4.0`, `CC BY-ND 4.0`, `CC BY-SA 4.0 NC`, `GFDL`, `""`, `cc by-sa 4.0`.
2. `TestCreditFor`. Artist `<a href="//commons.wikimedia.org/wiki/User:J">Jane Doe</a>` + licence → Author `Jane Doe`. Artist empty, Credit `Own work` → Author `Own work`. Both empty → false. Licence empty → false.
3. Move the code; `poi_images.go` keeps its own acceptance (any credited licence) and calls `commons.CleanHTML`/`CreditFor`.

**Verification:** `go test -race -count=1 ./pkg/commons/ ./internal/domain/poi/ -run 'Image|Commons|Allows|Credit'`

**Commit:** `refactor(poi): Commons parsing and the credit rule move to pkg/commons for city photos`

### Task 11: S3.Put and the public photo base URL

**Files:**
- Modify: `pkg/storage/s3.go`, `pkg/storage/s3_test.go`, `pkg/config/environ.go`, `pkg/config/config.go`
- Test: `pkg/config/characterization_test.go`

**Interfaces:**
```go
// Putter uploads bytes the server produced itself. Separate from Signer, whose
// fakes (journal) would otherwise all need a Put.
type Putter interface {
	Put(ctx context.Context, key, contentType, cacheControl string, body []byte) error
}
func (s *S3) Put(ctx context.Context, key, contentType, cacheControl string, body []byte) error // s3.PutObject with ContentLength and CacheControl
// config: Config.CityPhoto CityPhotoConfig{PublicBaseURL string}  // CITY_PHOTO_PUBLIC_BASE_URL, trimmed; "" turns the photo batch off
```
The base URL is the anonymous-read prefix the infra phase grants on `public/city-hero/` only, for example `https://<STORAGE_ENDPOINT host>/<bucket>`.

**Steps (TDD):**
1. `TestPut_SendsCacheControlAndType`: `httptest` server; `NewS3(Config{Endpoint: srv.URL, Bucket: "loci-media", AccessKey: "k", SecretKey: "s", UsePathStyle: true})`. `Put(ctx, "public/city-hero/abc.jpg", "image/jpeg", "public, max-age=31536000, immutable", []byte{1,2,3})`. The server saw `PUT /loci-media/public/city-hero/abc.jpg` with exactly those `Content-Type` and `Cache-Control` headers and that body. When the server answers 500, `Put` returns an error.
2. Characterization: `trim("CITY_PHOTO_PUBLIC_BASE_URL", "CityPhoto.PublicBaseURL", "", "https://media.example.test/loci-media")`.
3. Implement.

**Verification:** `go test -race -count=1 ./pkg/storage/ ./pkg/config/`

**Commit:** `feat(storage): Put for server-made objects, and the city photo public base URL`

### Task 12: city_photos table and repository

**Files:**
- Create: `pkg/db/migrations/0148_city_photos.up.sql` (next free number)
- Create: `internal/domain/cityphoto/repository.go`, `internal/domain/cityphoto/repository_integration_test.go` (`//go:build integration`), `internal/domain/cityphoto/main_test.go` (untagged, `testsupport.Main(m, nil)`: it also closes the shared Postgres under `-tags=integration`, and Tasks 15–16 start `httptest` servers here)
- Modify: `internal/domain/health/runs.go` (`RunCityPhotos RunKind = "city_photos"`)

**DDL:**
```sql
-- +goose Up
-- +goose StatementBegin
-- One pre-blurred hero photo per city. pending: queued by GetPlaceBrief, baked
-- by the preference-rerank batch. none: no usable, credited picture; retried
-- after retry_after. A ready row must carry its credit: the licence requires it.
CREATE TABLE IF NOT EXISTS city_photos (
    city_id        UUID PRIMARY KEY REFERENCES cities(id) ON DELETE CASCADE,
    status         TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'ready', 'none')),
    retry_after    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    attempts       INT NOT NULL DEFAULT 0,
    url            TEXT,
    object_key     TEXT,
    dominant_color TEXT CHECK (dominant_color IS NULL OR dominant_color ~ '^#[0-9A-F]{6}$'),
    width          INT,
    height         INT,
    author         TEXT,
    licence        TEXT,
    source_url     TEXT,
    wikidata_id    TEXT,
    commons_file   TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT city_photos_ready_is_credited CHECK (
        status <> 'ready' OR (url IS NOT NULL AND btrim(author) <> '' AND btrim(licence) <> ''
                              AND dominant_color IS NOT NULL AND width > 0 AND height > 0))
);
CREATE INDEX IF NOT EXISTS idx_city_photos_due ON city_photos (retry_after) WHERE status <> 'ready';
-- The batch records its runs; enrichment_runs.kind is constrained (see 0085).
ALTER TABLE enrichment_runs DROP CONSTRAINT IF EXISTS enrichment_runs_kind_check;
ALTER TABLE enrichment_runs ADD CONSTRAINT enrichment_runs_kind_check
    CHECK (kind IN ('poi_embeddings', 'city_embeddings', 'preference_rerank', 'poi_images', 'city_photos'));
-- +goose StatementEnd
-- +goose Down
-- +goose StatementBegin
DELETE FROM enrichment_runs WHERE kind = 'city_photos';
ALTER TABLE enrichment_runs DROP CONSTRAINT IF EXISTS enrichment_runs_kind_check;
ALTER TABLE enrichment_runs ADD CONSTRAINT enrichment_runs_kind_check
    CHECK (kind IN ('poi_embeddings', 'city_embeddings', 'preference_rerank', 'poi_images'));
DROP TABLE IF EXISTS city_photos;
-- +goose StatementEnd
```

**Interfaces:**
```go
package cityphoto
type Photo struct{ URL, DominantColor string; Width, Height int; Author, Licence, SourceURL string }
type Due struct{ CityID uuid.UUID; Name string; GeoNamesID int64; WikidataID string; Attempts int }
type Repository struct{ pool *pgxpool.Pool }
func NewRepository(pool *pgxpool.Pool) *Repository
// ReadyOrQueue inserts a pending row when none exists (ON CONFLICT DO NOTHING) and returns the photo only when ready.
func (r *Repository) ReadyOrQueue(ctx context.Context, cityID uuid.UUID) (*Photo, error)
// ClaimDue selects status <> 'ready' AND retry_after <= now AND cities.geonames_id IS NOT NULL,
// ORDER BY retry_after LIMIT n FOR UPDATE OF city_photos SKIP LOCKED, and in the same
// transaction sets retry_after = now + lease, attempts = attempts + 1 (watch/repository.go:91 ClaimDue).
func (r *Repository) ClaimDue(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]Due, error)
func (r *Repository) MarkReady(ctx context.Context, cityID uuid.UUID, p Photo, objectKey, wikidataID, commonsFile string) error
func (r *Repository) MarkNone(ctx context.Context, cityID uuid.UUID, retryAfter time.Time) error // status 'none'
func (r *Repository) SetCityWikidataID(ctx context.Context, cityID uuid.UUID, qid string) error // COALESCE, never overwrite
```
- `ClaimDue` uses `db.WithTx` (`pkg/db/tx.go:29`). HTTP and S3 work happens **outside** the transaction (Task 16).
- Rows whose city has no `geonames_id` wait: `ensureGeo` (Task 7) fills it on the next brief.

**Steps (TDD), integration:**
1. `ReadyOrQueue` twice on a new city → `nil`, and exactly one `pending` row.
2. `MarkReady` → `ReadyOrQueue` returns the photo. `MarkReady` with an empty author fails on the CHECK.
3. `ClaimDue`: `limit 2` over three due rows (geonames set) and one without `geonames_id` → 2 rows. Their `retry_after` is now + lease and `attempts` is 1. A second claim at the same `now` returns the third row only. Two concurrent claimers (two goroutines, `limit 10`) never return the same city.
4. `MarkNone(now+30d)`: not claimable before that, claimable after (`now` passed in).
5. `make check-migrations`.

**Verification:** `go test -tags=integration -p 1 -count=1 ./internal/domain/cityphoto/ && make check-migrations && go build ./...`

**Commit:** `feat(cityphoto): the city_photos queue, claimed with SKIP LOCKED`

### Task 13: GetPlaceBrief returns the photo and queues a missing one

**Files:**
- Modify: `internal/domain/localcontext/place_brief_handler.go`, `place_brief_handler_test.go`, `cmd/api/dependencies.go`

**Interfaces:**
```go
type CityPhotoSource interface {
	ReadyOrQueue(ctx context.Context, cityID uuid.UUID) (*cityphoto.Photo, error)
}
// PlaceHero gains: Photos CityPhotoSource // nil: no photos
```

**Behaviour.**
- Only when `city.ID != uuid.Nil`. Transient cities never queue: a `city_photos` row needs a `cities` row.
- An error is logged with `city_id` only, and the brief is sent without a photo.
- Mapping: `CityPhoto{BlurredUrl, DominantColor, Width, Height, Author, Licence, SourceUrl, Modified: true}`.
- **Wiring:** `Photos: cityphoto.NewRepository(d.DB.Pool)`, but only when `d.Config.CityPhoto.PublicBaseURL != ""`. Otherwise leave an untyped nil.

**Steps (TDD):**
1. A ready photo → `Photo.BlurredUrl == "https://media.example.test/loci-media/public/city-hero/ab.jpg"`, `Modified == true`, and the credit is copied.
2. `nil` → `Photo` unset, and the fake saw the city id (so the row was queued).
3. A transient city → the fake is not called.
4. A fake error → the brief still has its weather, and the log has no coordinates.

**Verification:** `go test -race -count=1 ./internal/domain/localcontext/ -run PlaceBrief && go build ./...`

**Commit:** `feat(localcontext): the place brief carries a ready city photo and queues a missing one`

### Task 14: Bake a blurred 640w JPEG and its dominant colour

**Files:**
- Create: `internal/domain/cityphoto/bake.go`, `internal/domain/cityphoto/bake_test.go`

**Interfaces:**
```go
type Baked struct {
	JPEG          []byte
	Width, Height int
	DominantColor string // "#RRGGBB", upper case
	SHA256        string // hex of JPEG
}
var ErrTooLarge = errors.New("baked photo over 15 KB")
func Bake(src image.Image) (Baked, error)
```

**Behaviour.**
- Centre-crop to an aspect of at least 4:3. A portrait source becomes 4:3; a wider one keeps its width.
- Resize to 640 wide with `golang.org/x/image/draw.ApproxBiLinear`. `golang.org/x/image v0.49.0` is already a direct dependency (`go.mod`; used by `recap/render`), so no new module.
- Three passes of a separable box blur, radius 10, on an `*image.RGBA`.
- `image/jpeg` at quality 60. If the result is over 15 KB (`15*1024`), retry at 50, then 40; then `ErrTooLarge`.
- The dominant colour is the mean RGB of the blurred image.
- Pure, with no I/O and no goroutines.

**Steps (TDD):**
1. **Size.** A seeded-noise 1600×1200 source → 640×480; `len(JPEG) <= 15360`; `jpeg.Decode` works.
2. **Portrait.** 1000×2000 → 640×480.
3. **Colour.** Solid `#FF0000` 800×600 → the colour parses with R ≥ 0xF0 and G, B ≤ 0x10, and matches `^#[0-9A-F]{6}$`.
4. **Blur.** A 2 px checkerboard: the standard deviation of output luminance is under 5% of the input's.
5. **Determinism.** The same input twice gives an identical `SHA256`.

**Verification:** `go test -race -count=1 ./internal/domain/cityphoto/ -run Bake`

**Commit:** `feat(cityphoto): bake a blurred 640w JPEG under 15 KB with its dominant colour`

### Task 15: Wikidata and Commons lookup

**Files:**
- Create: `internal/domain/cityphoto/source.go`, `internal/domain/cityphoto/source_test.go` (goleak already runs through Task 12's `main_test.go`)
- Create: `internal/domain/cityphoto/testdata/{wikidata_search.json, wikidata_claims.json, commons_imageinfo.json}`

**Interfaces:**
```go
type Source struct{ /* http *http.Client; wikidata, commons string; uploadHost string; limiter ratelimit.Limiter */ }
func NewSource(client *http.Client) *Source // nil → 15 s timeout, like poi.NewImageFetcher
func (s *Source) WithEndpoints(wikidata, commons, uploadHost string) *Source // test seam
type Candidate struct{ WikidataID, File, ThumbURL string; Credit commons.Credit }
// Find returns nil, nil when the city has no item, no P18 or no acceptable licence.
func (s *Source) Find(ctx context.Context, geonamesID int64, knownQID string) (*Candidate, error)
// Download fetches ThumbURL only from uploadHost (default upload.wikimedia.org), capped at 8 MB.
func (s *Source) Download(ctx context.Context, thumbURL string) (image.Image, error)
var ErrPermanent = errors.New("permanent") // wrapped for 404s and undecodable images
```

**Calls.** The Wikidata shapes are UNVERIFIED: there is no Wikidata client in the repo. Check each once against the live API before writing the fixtures.
1. When `knownQID == ""`: `GET https://www.wikidata.org/w/api.php?action=query&list=search&srsearch=haswbstatement:P1566=<id>&srlimit=1&format=json` → `query.search[0].title` (`"Q597"`).
2. `GET …?action=wbgetclaims&entity=Q597&property=P18&format=json` → `claims.P18[]`. Prefer `rank:"preferred"`, then the first `normal`, and skip `deprecated`. The value is `mainsnak.datavalue.value`, a file name.
3. Commons `GET commons.Endpoint?action=query&format=json&formatversion=1&titles=File:<name>&prop=imageinfo&iiprop=url|extmetadata&iiurlwidth=1280&iiextmetadatafilter=LicenseShortName|Artist|Credit` → `commons.Response`. Then `CreditFor` and `AllowsBlurredDerivative`; otherwise nil.

Every request sends `User-Agent: commons.UserAgent`. Requests are paced at 200 ms with `go.uber.org/ratelimit`, as `poi.NewImageFetcher` does (`poi_images.go:55`).

**Steps (TDD):** use one stub server for all three hosts.
1. **Lisbon.** GeoNames id 2267057 → `Candidate{WikidataID: "Q597", File: "Lisbon_view.jpg", ThumbURL: <stub>/thumb/Lisbon_view.jpg, Credit{Author: "Jane Doe", Licence: "CC BY-SA 4.0", SourceURL: "https://commons.wikimedia.org/wiki/File:Lisbon_view.jpg"}}`.
2. **Known QID.** The search endpoint is not called.
3. **Licence `CC BY-NC-SA 4.0`** → nil, nil.
4. **No P18** → nil, nil. **Search empty** → nil, nil.
5. **Preferred rank.** The `preferred` file wins over the first `normal`.
6. **Wikidata 503** → an error that is not `ErrPermanent`.
7. **Download.** A PNG from the stub upload host decodes. A URL on another host → an `ErrPermanent` error, and no request is made. A 404 → `ErrPermanent`. A 9 MB body → an error.

**Verification:** `go test -race -count=1 ./internal/domain/cityphoto/ -run 'Source|Find|Download'`

**Commit:** `feat(cityphoto): find a city's credited picture through Wikidata P1566 and P18`

### Task 16: The photo pipeline

**Files:**
- Create: `internal/domain/cityphoto/pipeline.go`, `internal/domain/cityphoto/pipeline_test.go`

**Interfaces:**
```go
type queue interface { // *Repository satisfies it
	ClaimDue(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]Due, error)
	MarkReady(ctx context.Context, cityID uuid.UUID, p Photo, objectKey, wikidataID, commonsFile string) error
	MarkNone(ctx context.Context, cityID uuid.UUID, retryAfter time.Time) error
	SetCityWikidataID(ctx context.Context, cityID uuid.UUID, qid string) error
}
type finder interface { // *Source satisfies it
	Find(ctx context.Context, geonamesID int64, knownQID string) (*Candidate, error)
	Download(ctx context.Context, thumbURL string) (image.Image, error)
}
type Pipeline struct{ /* q queue; src finder; store storage.Putter; publicBase string; logger *slog.Logger; now func() time.Time */ }
func NewPipeline(q queue, src finder, store storage.Putter, publicBaseURL string, logger *slog.Logger) *Pipeline
type BatchStats struct{ Claimed, Ready, None, Failed int }
func (p *Pipeline) RunBatch(ctx context.Context, limit int) (BatchStats, error)
const (
	claimLease  = time.Hour
	noneRetry   = 30 * 24 * time.Hour
	maxAttempts = 5
	cacheControl = "public, max-age=31536000, immutable"
)
```

**Behaviour.** For each claimed `Due`, sequentially (no goroutines):
1. `Find`, then `SetCityWikidataID` when the QID is new.
2. `Download`, then `Bake`.
3. The key is `"public/city-hero/" + baked.SHA256 + ".jpg"`. Call `Put(ctx, key, "image/jpeg", cacheControl, baked.JPEG)`.
4. `MarkReady` with `URL = strings.TrimRight(publicBase, "/") + "/" + key`.

Outcomes:
- **None** (`MarkNone(now+30d)`): `Find` returns nil, an `ErrPermanent` error, or `ErrTooLarge`.
- **Transient error**: leave the row; the lease delays the retry by 1 h. Once `Due.Attempts >= maxAttempts` (attempts already counts this claim), `MarkNone(now+30d)`.
- Logs carry `city_id` and the outcome only.

**Steps (TDD):** use a fake queue, finder and putter.
1. **Lisbon ready.** `Put` is called once with key prefix `public/city-hero/`, suffix `.jpg` and the exact `cacheControl`. `MarkReady` gets `Photo{URL: "https://media.example.test/loci-media/public/city-hero/<sha>.jpg", Author: "Jane Doe", Licence: "CC BY-SA 4.0", Width: 640, Height: 480, DominantColor ~ ^#[0-9A-F]{6}$}`. `SetCityWikidataID("Q597")`. Stats `{1,1,0,0}`.
2. **No candidate** → `MarkNone(now+30d)`; `Put` is not called.
3. **Transient Find error, attempts 2** → no `Mark*`; Failed 1.
4. **Same error, attempts 5** → `MarkNone(now+30d)`.
5. **Putter error** → no `MarkReady`; Failed 1.
6. **Trailing slash.** A public base URL with a trailing `/` gives no `//` in the URL.

**Verification:** `go test -race -count=1 ./internal/domain/cityphoto/`

**Commit:** `feat(cityphoto): bake, upload and record city photos, giving up for 30 days when none is usable`

### Task 17: The -city-photo-batch flag on preference-rerank

**Files:**
- Modify: `cmd/preference-rerank/main.go`
- Create: `cmd/preference-rerank/cityphoto.go`, `cmd/preference-rerank/cityphoto_test.go`

**Interfaces:**
- Flag `cityPhotoBatch := flag.Int("city-photo-batch", 0, "bake hero photos for this many queued cities (0 = disabled)")`. The default is 0, so the existing CronJob is unchanged until infra sets it.
```go
// cityphoto.go
type photoBatch interface { // *cityphoto.Pipeline satisfies it; nil = off
	RunBatch(ctx context.Context, limit int) (cityphoto.BatchStats, error)
}
// runCityPhotoBatch returns the run it recorded so tests can read the counts:
// health.Recorder is nil-safe (Start/Finish return early on a nil db, runs.go:97,124).
func runCityPhotoBatch(ctx context.Context, p photoBatch, limit int, recorder *health.Recorder, logger *slog.Logger) (*health.Run, error)
```
- It mirrors the `-image-batch` block (`main.go` ~118–142): `recorder.Start(ctx, health.RunCityPhotos)`, then `ItemsSeen = Claimed`, `ItemsUpdated = Ready`, `ItemsFailed = Failed`, then `Finish`.
- The pipeline is built only when both of these hold: `storage.NewS3(cfg.Storage)` returns non-nil; `cfg.CityPhoto.PublicBaseURL != ""`.

  Otherwise log `city photo batch skipped: storage or CITY_PHOTO_PUBLIC_BASE_URL not configured` and run nothing.
- **No advisory lock.** `SKIP LOCKED` already makes overlapping runs safe, unlike `backfillPOIImages`.
- It runs inside `run` before the rerank, so `runWithDatabaseRetry` and `-interval` cover it.

**Steps (TDD):**
1. `TestRunCityPhotoBatchSkipsWhenOff`: a nil `photoBatch` or `limit 0` → `(nil, nil)` and no `RunBatch` call.
2. `TestRunCityPhotoBatchRecordsStats`: `health.NewRecorder(nil)` and a fake returning `BatchStats{Claimed: 3, Ready: 2, None: 1}` → the run has `Kind == health.RunCityPhotos`, `ItemsSeen == 3`, `ItemsUpdated == 2`, `ItemsFailed == 0`. A fake error is returned and logged.
3. Wire the flag and build.

**Verification:** `go build ./cmd/preference-rerank/ && go test -race -count=1 ./cmd/preference-rerank/ && go run ./cmd/preference-rerank -h 2>&1 | grep city-photo-batch`

**Commit:** `feat(preference-rerank): -city-photo-batch bakes queued city hero photos`

### Task 18: GetPlaceHighlights

**Files:**
- Create: `internal/domain/poi/poi_highlights.go`, `internal/domain/poi/poi_highlights_integration_test.go` (`//go:build integration`)
- Create: `internal/domain/localcontext/place_highlights_handler.go`, `internal/domain/localcontext/place_highlights_handler_test.go`
- Modify: `internal/domain/localcontext/place_brief_handler.go` (the `PlaceHero.Highlights` field) and `cmd/api/dependencies.go`

That is five files, kept as one task because the repository and the RPC are only useful together.

**Interfaces:**
```go
// poi
type Highlight struct {
	POIID                                          uuid.UUID
	Name, Category                                 string
	Lat, Lon                                       float64
	ImageURL, ImageAuthor, ImageLicence, ImageSourceURL string
}
func (r *RepositoryImpl) HighlightsByCity(ctx context.Context, cityID uuid.UUID, limit int) ([]Highlight, error)
func (r *RepositoryImpl) HighlightsNear(ctx context.Context, lat2, lon2, radiusKm float64, limit int) ([]Highlight, error)
// localcontext
type HighlightSource interface { HighlightsByCity(...); HighlightsNear(...) } // signatures as above
// PlaceHero gains: Highlights HighlightSource
func (h *Handler) GetPlaceHighlights(ctx context.Context, req *connect.Request[lcv1.GetPlaceHighlightsRequest]) (*connect.Response[lcv1.GetPlaceHighlightsResponse], error)
```

**SQL.** The quality columns that exist on `points_of_interest` (`0003_create_point_of_interest.up.sql`) are `is_verified`, `rating_count` and `average_rating`. There is no closure or quality score column. The category is `poiKindSQL` (`poi_kind.go:12`). Both methods share this shape; only the `WHERE` differs: `p.city_id = $1`, or `ST_DWithin(p.location::geography, ST_SetSRID(ST_MakePoint($1,$2),4326)::geography, $3)`, with $3 in metres and **`$1 = lon, $2 = lat`** (`ST_MakePoint(x, y)`; migration 0099 repaired swapped locations once).
```sql
WITH c AS (
  SELECT p.id, p.name, <poiKindSQL> AS category, ST_Y(p.location) AS lat, ST_X(p.location) AS lon,
         img.url, img.attribution, img.licence, img.source_page_url,
         p.is_verified, COALESCE(p.rating_count, 0) AS rating_count, COALESCE(p.average_rating, 0) AS rating
  FROM points_of_interest p
  JOIN LATERAL (SELECT url, attribution, licence, source_page_url FROM poi_images pi
                WHERE pi.poi_id = p.id ORDER BY pi.position, pi.fetched_at LIMIT 1) img ON TRUE
  WHERE <filter>
), r AS (
  SELECT *, ROW_NUMBER() OVER (PARTITION BY lower(category)
            ORDER BY is_verified DESC, rating_count DESC, rating DESC, name) AS per_cat FROM c
)
SELECT … FROM r WHERE per_cat <= 3
ORDER BY is_verified DESC, rating_count DESC, rating DESC, name LIMIT $n
```
- **Non-logging:** no logger, no span, and errors without arguments.
- **Handler:** `h.hero == nil` → Unimplemented. `limit` 0 → 8; anything above 12 is clamped to 12 (protovalidate already rejects it on the wire). device → `HighlightsNear(roundCoord(lat), roundCoord(lon), 8, limit)`. city_id → `HighlightsByCity`. A source error → log `redactErr` and return an empty list. The section hides; the dashboard never fails over it.
- **Wiring:** `Highlights: poirepo.NewRepository(d.DB.Pool, d.Logger)`, the concrete type. `d.POIRepo` is the `poirepo.Repository` interface (`dependencies.go:130`).

**Steps (TDD):**
1. Integration: A city with 5 POIs: four category `museum` with images and rating_count 50/40/30/20, plus one `park` without an image. `HighlightsByCity(limit 12)` → the 3 museums, ordered 50, 40, 30, with no park; each carries its image credit. An `is_verified` museum with rating_count 0 ranks first. `HighlightsNear(38.72,-9.14,8,12)` includes a POI 7 km away and excludes one 9 km away. An empty city → an empty slice and nil error.
2. Handler, with a fake source: limit 0 → the fake saw 8; limit 12 → 12. Device (38.723, -9.139) → the fake saw (38.72, -9.14, 8). Off → Unimplemented. A source error → empty highlights, nil error, and a log buffer free of `38.72`. The response maps every field, including lat/lon.

**Verification:** `go test -race -count=1 ./internal/domain/localcontext/ -run Highlights && go test -tags=integration -p 1 -count=1 ./internal/domain/poi/ -run Highlights && make lint && make nilaway`

**Commit:** `feat(localcontext): GetPlaceHighlights, credited catalogue places ranked by verification and ratings`
