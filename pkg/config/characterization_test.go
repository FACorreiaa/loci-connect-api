package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These tests pin what Load does with the environment today, variable by
// variable, so that the way the environment is read can change underneath
// without the configuration changing. They go through Load and the process
// environment only, never a helper, so they do not care how Load reads.

// How a variable's text becomes a value. The rules are spelled out in wantFor.
type kind int

const (
	text    kind = iota // taken as written, spaces and all
	trimmed             // spaces around it dropped
	lowered             // trimmed and lower-cased
	integer             // strconv.Atoi, which does not trim
	boolean             // strconv.ParseBool, which does not trim
	span                // time.ParseDuration after trimming; must be positive
	seconds             // whole seconds, not trimmed; must be positive
	millis              // whole milliseconds, not trimmed; must not be negative
	list                // comma separated, each entry trimmed, empties dropped
)

// variable is one environment variable: where it lands in Config, what it is
// when unset, and one valid non-default setting.
type variable struct {
	key  string
	path string // field in Config, such as "Server.Port" or "Push.APNSTopics[0]"
	kind kind
	def  any
	set  string
	want any

	// base is extra environment the variable needs before it is read at all.
	base map[string]string
	// shadowed marks a variable another one outranks when everything is set.
	shadowed bool
	// conv turns the value the kind produced into what the field holds, for
	// the two variables that fill a list of structs.
	conv func(any) any
	// errs is the Load error for a state in which the value is refused.
	errs map[string]string
}

func (v variable) field(value any) any {
	if v.conv != nil {
		return v.conv(value)
	}
	return value
}

const (
	baseSecret = "characterization-secret-0123456789"
	baseKey    = "base-openrouter-key"
)

// baseEnvironment is the least that lets Load succeed.
func baseEnvironment() map[string]string {
	return map[string]string{"JWT_SECRET": baseSecret, "OPENROUTER_API_KEY": baseKey}
}

func fallbackSpecs(key string, models []string) []AIProviderSpec {
	specs := make([]AIProviderSpec, 0, len(models))
	for _, m := range models {
		specs = append(specs, AIProviderSpec{Provider: AIProviderOpenRouter, APIKey: key, Model: m})
	}
	return specs
}

func txt(key, path, def, set string) variable {
	return variable{key: key, path: path, kind: text, def: def, set: set, want: set}
}

func trim(key, path, def, set string) variable {
	return variable{key: key, path: path, kind: trimmed, def: def, set: set, want: set}
}

func lower(key, path, def, set string) variable {
	return variable{key: key, path: path, kind: lowered, def: def, set: set, want: strings.ToLower(set)}
}

func num(key, path string, def, set int) variable {
	return variable{key: key, path: path, kind: integer, def: def, set: strconv.Itoa(set), want: set}
}

func flag(key, path string, def bool) variable {
	return variable{key: key, path: path, kind: boolean, def: def, set: strconv.FormatBool(!def), want: !def}
}

func dur(key, path string, def time.Duration, set string, want time.Duration) variable {
	return variable{key: key, path: path, kind: span, def: def, set: set, want: want}
}

func secs(key, path string, def time.Duration, set int) variable {
	return variable{
		key: key, path: path, kind: seconds, def: def,
		set: strconv.Itoa(set), want: time.Duration(set) * time.Second,
	}
}

func ms(key, path string, def time.Duration, set int) variable {
	return variable{
		key: key, path: path, kind: millis, def: def,
		set: strconv.Itoa(set), want: time.Duration(set) * time.Millisecond,
	}
}

func csv(key, path string, def []string, set string, want ...string) variable {
	return variable{key: key, path: path, kind: list, def: def, set: set, want: want}
}

func (v variable) with(base map[string]string) variable { v.base = base; return v }
func (v variable) hidden() variable                     { v.shadowed = true; return v }
func (v variable) refusing(errs map[string]string) variable {
	v.errs = errs
	return v
}

var fullFallbackModels = []string{"vendor/one:free", "vendor/two:free"}

// variables is every variable that fills a field of Config. The ones that only
// decide whether Load succeeds are in special, below.
func variables() []variable {
	gemini := map[string]string{"AI_PROVIDER": AIProviderGemini}
	return []variable{
		txt("SERVER_HOST", "Server.Host", "localhost", "api.internal"),
		num("SERVER_PORT", "Server.Port", 8080, 9443),
		txt("BASE_URL", "Server.BaseURL", "http://localhost:8080", "https://api.example.test"),
		num("SERVER_RATE_LIMIT_PER_SECOND", "Server.RateLimitPerSecond", 100, 111),
		num("SERVER_RATE_LIMIT_BURST", "Server.RateLimitBurst", 200, 222),
		csv("TRUSTED_PROXIES", "Server.TrustedProxies", nil, "10.0.0.1, 10.1.0.0/16", "10.0.0.1", "10.1.0.0/16"),
		num("SERVER_IP_RATE_LIMIT_PER_SECOND", "Server.IPRateLimitPerSecond", 30, 31),
		num("SERVER_IP_RATE_LIMIT_BURST", "Server.IPRateLimitBurst", 60, 61),
		num("SERVER_IP_RATE_LIMIT_MAX_ENTRIES", "Server.IPRateLimitMaxEntries", 10_000, 10_001),
		num("SERVER_USER_RATE_LIMIT_PER_SECOND", "Server.UserRateLimitPerSecond", 20, 21),
		num("SERVER_USER_RATE_LIMIT_BURST", "Server.UserRateLimitBurst", 40, 41),
		num("SERVER_USER_RATE_LIMIT_MAX_ENTRIES", "Server.UserRateLimitMaxEntries", 10_000, 10_002),
		secs("DEFAULT_RPC_TIMEOUT_SEC", "Server.DefaultRPCTimeout", 30*time.Second, 31),
		secs("CHAT_RPC_TIMEOUT_SEC", "Server.ChatRPCTimeout", 3*time.Minute, 181),
		secs("CHAT_STREAM_MAX_TIMEOUT_SEC", "Server.ChatStreamMaxTimeout", 10*time.Minute, 601),
		csv("ALLOWED_ORIGINS", "Server.AllowedOrigins", []string{"http://localhost:3000"},
			"https://a.example.test, https://b.example.test", "https://a.example.test", "https://b.example.test"),
		txt("METRICS_SECRET", "Server.MetricsSecret", "", "metrics-secret"),

		txt("DB_HOST", "Database.Host", "localhost", "db.internal"),
		num("DB_PORT", "Database.Port", 5439, 6543),
		txt("DB_USER", "Database.User", "postgres", "loci_app"),
		txt("DB_PASSWORD", "Database.Password", "postgres", "db-password"),
		txt("DB_NAME", "Database.Database", "loci", "loci_other"),
		txt("DB_SSLMODE", "Database.SSLMode", "disable", "require"),
		num("DB_MAX_CONNS", "Database.MaxConns", 25, 26),
		num("DB_MIN_CONNS", "Database.MinConns", 5, 6),
		secs("DB_MAX_CONN_LIFETIME_SEC", "Database.MaxConnLifetime", 5*time.Minute, 301),
		secs("DB_MAX_CONN_IDLE_SEC", "Database.MaxConnIdleTime", 10*time.Minute, 602),

		txt("JWT_SECRET", "Auth.JWTSecret", "", "another-characterization-secret-0123456789").refusing(map[string]string{
			"unset": "JWT_SECRET must not be a default/placeholder value",
			"empty": "JWT_SECRET must not be a default/placeholder value",
			"blank": "JWT_SECRET must be at least 32 characters",
		}),
		// Unset, the refresh secret is the access secret.
		txt("JWT_REFRESH_SECRET", "Auth.JWTRefreshSecret", baseSecret, "refresh-characterization-secret-0123456789").
			refusing(map[string]string{"blank": "JWT_REFRESH_SECRET must be at least 32 characters"}),
		dur("JWT_ACCESS_TOKEN_TTL", "Auth.AccessTokenTTL", time.Hour, "2h", 2*time.Hour),
		dur("JWT_REFRESH_TOKEN_TTL", "Auth.RefreshTokenTTL", 30*24*time.Hour, "48h", 48*time.Hour),
		txt("ADMIN_EMAIL", "Auth.AdminEmail", "", "admin@example.test"),
		csv("ADMIN_EMAILS", "Auth.AdminEmails", nil, "a@example.test, b@example.test", "a@example.test", "b@example.test"),
		txt("MFA_SECRET_KEY", "Auth.MFASecretKey", "", "mfa-secret"),
		txt("MFA_REQUIRED_FOR_ROLE", "Auth.MFARequiredForRole", "", "admin"),

		num("FREE_DAILY_LLM_LIMIT", "Subscription.FreeDailyLLMLimit", 10, 11),
		num("PRO_DAILY_LLM_LIMIT", "Subscription.ProDailyLLMLimit", 100, 101),
		csv("PRO_EMAILS", "Subscription.ProEmails", nil, "p@example.test, q@example.test", "p@example.test", "q@example.test"),
		flag("PLAN_GATING", "Subscription.PlanGating", false),

		txt("ENCRYPTION_KEY", "Secrets.EncryptionKey", "", "encryption-key"),
		lower("BOOKMARK_SHIM_MODE", "BookmarkShimMode", "legacy", "DUAL").
			refusing(map[string]string{"blank": "BOOKMARK_SHIM_MODE must be legacy, dual or trips"}),

		flag("GAMIFICATION_ENABLED", "Social.GamificationEnabled", true),
		txt("FACEBOOK_APP_ID", "Social.FacebookAppID", "", "fb-app"),
		txt("FIELD_RANK_THRESHOLDS_OVERALL", "Social.FieldRanksOverall", "", "1,2,3"),
		txt("FIELD_RANK_THRESHOLDS_CITY", "Social.FieldRanksCity", "", "4,5,6"),
		flag("FIELD_RUNNER_ENABLED", "Social.FieldRunnerEnabled", true),
		flag("ACHIEVEMENTS_ENABLED", "Social.AchievementsEnabled", true),
		flag("TRIP_PROGRESS_ENABLED", "Social.TripProgressEnabled", false),
		flag("FEED_ENABLED", "Social.FeedEnabled", true),
		flag("RECAP_RUNNER_ENABLED", "Social.RecapRunnerEnabled", false),
		txt("RECAP_YEAR_UNLOCK_DATE", "Social.RecapYearUnlockDate", "", "2026-12-01"),
		csv("RECAP_YEAR_ALLOWLIST", "Social.RecapYearAllowlist", nil, "u1, u2", "u1", "u2"),

		trim("STORAGE_ENDPOINT", "Storage.Endpoint", "", "https://s3.example.test"),
		txt("STORAGE_REGION", "Storage.Region", "us-east-1", "eu-west-1"),
		txt("STORAGE_BUCKET", "Storage.Bucket", "", "bucket"),
		trim("STORAGE_ACCESS_KEY", "Storage.AccessKey", "", "storage-access"),
		trim("STORAGE_SECRET_KEY", "Storage.SecretKey", "", "storage-secret"),
		flag("STORAGE_USE_PATH_STYLE", "Storage.UsePathStyle", true),
		trim("CITY_PHOTO_PUBLIC_BASE_URL", "CityPhoto.PublicBaseURL", "", "https://media.example.test/loci-media"),

		txt("TELEGRAM_BOT_TOKEN", "Messaging.TelegramBotToken", "", "bot-token"),
		txt("TELEGRAM_BOT_HANDLE", "Messaging.TelegramBotHandle", "", "loci_bot"),
		trim("TELEGRAM_WEBHOOK_SECRET", "Messaging.TelegramWebhookSecret", "", "webhook-secret"),

		flag("ASSISTANT_ENABLED", "Assistant.Enabled", false),

		txt("TRANSCRIBE_PROVIDER", "Voice.Provider", "openai_compatible", "other_provider"),
		trim("TRANSCRIBE_PROVIDER_OPENAI_BASEURL", "Voice.BaseURL", "", "http://whisper.example.test/v1"),
		txt("TRANSCRIBE_PROVIDER_OPENAI_MODEL", "Voice.Model", "", "whisper-large"),
		trim("TRANSCRIBE_PROVIDER_OPENAI_APIKEY", "Voice.APIKey", "", "voice-key"),
		secs("TRANSCRIBE_MAX_SECONDS", "Voice.MaxDuration", 45*time.Second, 46),
		secs("TRANSCRIBE_MAX_VIDEO_NOTE_SECONDS", "Voice.MaxVideoDuration", 20*time.Second, 21),
		num("TRANSCRIBE_MAX_BYTES", "Voice.MaxBytes", 20<<20, 1234),
		flag("TRANSCRIBE_VIDEO_NOTES_ENABLED", "Voice.VideoNotesEnabled", true),
		num("TRANSCRIBE_MAX_CONCURRENT_UPDATES", "Voice.MaxConcurrentUpdates", 2, 3),

		trim("STRIPE_API_KEY", "Stripe.APIKey", "", "stripe-key"),
		trim("STRIPE_WEBHOOK_SECRET", "Stripe.WebhookSecret", "", "stripe-webhook"),
		trim("STRIPE_PRICE_ID_MONTHLY", "Stripe.PriceIDMonthly", "", "price_monthly"),
		trim("STRIPE_PRICE_ID_ANNUAL", "Stripe.PriceIDAnnual", "", "price_annual"),
		trim("STRIPE_PRICE_ID_CITY_PACK", "Stripe.PriceIDCityPack", "", "price_city"),
		num("CITY_PACK_PRICE_CENTS", "Stripe.CityPackPriceCents", 499, 599),
		txt("CITY_PACK_CURRENCY", "Stripe.CityPackCurrency", "usd", "eur"),

		trim("VAPID_PUBLIC_KEY", "Push.VAPIDPublicKey", "", "vapid-public"),
		trim("VAPID_PRIVATE_KEY", "Push.VAPIDPrivateKey", "", "vapid-private"),
		trim("VAPID_SUBJECT", "Push.VAPIDSubject", "", "mailto:push@example.test"),
		trim("APNS_KEY_ID", "Push.APNSKeyID", "", "KEYID12345"),
		trim("APNS_TEAM_ID", "Push.APNSTeamID", "", "TEAMID1234"),
		trim("APNS_TOPIC_PROD", "Push.APNSTopics[0]", "", "com.example.app"),
		trim("APNS_TOPIC_BETA", "Push.APNSTopics[1]", "", "com.example.app.beta"),
		trim("WEATHERKIT_TEAM_ID", "WeatherKit.TeamID", "", "TEAM123456"),
		trim("WEATHERKIT_SERVICE_ID", "WeatherKit.ServiceID", "", "fyi.example.weatherkit"),
		trim("WEATHERKIT_KEY_ID", "WeatherKit.KeyID", "", "KEY1234567"),
		num("WEATHERKIT_DAILY_BUDGET", "WeatherKit.DailyBudget", 12000, 500),

		txt("REDIS_URL", "Cache.RedisURL", "", "redis://cache.internal:6379/0"),
		txt("CACHE_KEY_PREFIX", "Cache.KeyPrefix", "loci:", "other:"),
		secs("CACHE_LLM_TTL_SEC", "Cache.LLMTTL", 5*time.Minute, 302),
		secs("CACHE_GEO_TTL_SEC", "Cache.GeoTTL", 20*time.Minute, 1201),
		secs("CACHE_CLEANUP_TTL_SEC", "Cache.CleanupTTL", 10*time.Minute, 603),
		flag("CACHE_GENERATIONS_ENABLED", "Cache.GenerationsEnabled", true),

		flag("METRICS_ENABLED", "Observability.MetricsEnabled", true),
		num("METRICS_PORT", "Observability.MetricsPort", 9090, 9191),
		flag("PPROF_ENABLED", "Profiling.Enabled", false),
		num("PPROF_PORT", "Profiling.Port", 6060, 6161),

		lower("AI_PROVIDER", "AI.Provider", AIProviderOpenRouter, "GEMINI").
			refusing(map[string]string{"blank": `unsupported AI_PROVIDER ""`}),
		num("AI_EMBEDDING_DIMENSION", "AI.EmbeddingDimension", 768, 1024),
		num("AI_MAX_CONCURRENT_CALLS", "AI.MaxConcurrentCalls", 10, 4),
		num("AI_MAX_RETRIES", "AI.MaxRetries", 3, 5),
		ms("AI_RETRY_BASE_DELAY_MS", "AI.RetryBaseDelay", 500*time.Millisecond, 250),
		ms("AI_RETRY_MAX_DELAY_MS", "AI.RetryMaxDelay", 8*time.Second, 9000),
		secs("AI_GENERATE_TIMEOUT_SEC", "AI.GenerateTimeout", 30*time.Second, 45),
		secs("AI_STREAM_TIMEOUT_SEC", "AI.StreamTimeout", 2*time.Minute, 90),
		// The old names for the six above. They count only when the new name
		// is unset or empty; TestLegacyNames has the rest.
		num("GEMINI_MAX_CONCURRENT_CALLS", "AI.MaxConcurrentCalls", 10, 6).hidden(),
		num("GEMINI_MAX_RETRIES", "AI.MaxRetries", 3, 7).hidden(),
		ms("GEMINI_RETRY_BASE_DELAY_MS", "AI.RetryBaseDelay", 500*time.Millisecond, 300).hidden(),
		ms("GEMINI_RETRY_MAX_DELAY_MS", "AI.RetryMaxDelay", 8*time.Second, 9500).hidden(),
		secs("GEMINI_GENERATE_TIMEOUT_SEC", "AI.GenerateTimeout", 30*time.Second, 50).hidden(),
		secs("GEMINI_STREAM_TIMEOUT_SEC", "AI.StreamTimeout", 2*time.Minute, 100).hidden(),

		txt("GEMINI_API_KEY", "AI.APIKey", "", "gemini-key").
			with(map[string]string{"AI_PROVIDER": AIProviderGemini, "GEMINI_MODEL": "gemini-base"}),
		txt("GEMINI_MODEL", "AI.Model", "", "gemini-test").with(gemini),
		txt("GEMINI_EMBEDDING_MODEL", "AI.EmbeddingModel", "gemini-embedding-001", "gemini-embedding-test").with(gemini),
		// With no key of its own the provider is only usable through the
		// fallback chain, so the chain gets a key here.
		txt("OPENROUTER_API_KEY", "AI.APIKey", "", "openrouter-key").
			with(map[string]string{"AI_FALLBACK_OPENROUTER_API_KEY": "floor-key"}).hidden(),
		txt("OPENROUTER_MODEL", "AI.Model", DefaultOpenRouterModel, "vendor/model").hidden(),
		txt("OPENROUTER_EMBEDDING_MODEL", "AI.EmbeddingModel", "google/gemini-embedding-001", "vendor/embedding").hidden(),

		// Off when everything is set, so the two below it reach nothing there.
		flag("AI_FALLBACK_ENABLED", "AI.FallbackEnabled", true),
		{
			key: "AI_FALLBACK_OPENROUTER_API_KEY", path: "AI.Fallbacks", kind: text,
			def: baseKey, set: "floor-key", want: "floor-key", shadowed: true,
			conv: func(key any) any { return fallbackSpecs(key.(string), defaultFallbackModels) },
		},
		{
			key: "AI_FALLBACK_MODELS", path: "AI.Fallbacks", kind: list,
			def: defaultFallbackModels, set: strings.Join(fullFallbackModels, " , "), want: fullFallbackModels, shadowed: true,
			conv: func(models any) any { return fallbackSpecs(baseKey, models.([]string)) },
		},
		secs("AI_FALLBACK_COOLDOWN_SEC", "AI.FallbackCooldown", 5*time.Minute, 303),
		secs("AI_STREAM_FIRST_CHUNK_TIMEOUT_SEC", "AI.StreamFirstChunkTimeout", 25*time.Second, 26),
		secs("AI_STREAM_IDLE_TIMEOUT_SEC", "AI.StreamIdleTimeout", 30*time.Second, 32),

		trim("ANTHROPIC_API_KEY", "AI.Anthropic.APIKey", "", "anthropic-key"),
		flag("ANTHROPIC_FIRST", "AI.Anthropic.First", false),
		trim("ANTHROPIC_MODEL", "AI.Anthropic.Model", DefaultAnthropicModel, "claude-test"),
		lower("ANTHROPIC_EFFORT", "AI.Anthropic.Effort", "", "HIGH"),
		lower("ANTHROPIC_THINKING", "AI.Anthropic.Thinking", AnthropicThinkingAdaptive, "DISABLED"),
		lower("ANTHROPIC_SCOPE", "AI.Anthropic.Scope", AnthropicScopeAll, "PAID"),
	}
}

// apnsKeyBytes is what the inline push key below decodes to.
const apnsKeyBytes = "characterization push key"

// special is the variables that fill no field of their own, or fill one by a
// rule of their own. Each has tests further down; the value is what the full
// environment sets it to.
func special() map[string]string {
	return map[string]string{
		"APP_ENV":       "staging",
		"APNS_KEY_P8":   base64.StdEncoding.EncodeToString([]byte(apnsKeyBytes)),
		"APNS_KEY_PATH": "/nonexistent/characterization.p8",
		// A placeholder: APP_ENV above is staging, so the production key check never runs.
		"WEATHERKIT_PRIVATE_KEY": base64.StdEncoding.EncodeToString([]byte(apnsKeyBytes)),
		"ROUTING_PROVIDER":       "openrouteservice",
		"ORS_API_KEY":            "ors-key",
		"WEATHER_PROVIDER":       "openweather",
		"OPENWEATHER_API_KEY":    "openweather-key",
		"OPENMETEO_API_KEY":      "openmeteo-key",
		"AIR_QUALITY_ENABLED":    "false",
	}
}

// fullEnv sets every variable Load reads to a valid value that is not its default.
func fullEnv() map[string]string {
	full := special()
	for _, v := range variables() {
		full[v.key] = v.set
	}
	return full
}

// onlyEnv removes every variable Load knows, then sets vars, so that neither a
// developer's shell nor CI's can decide an assertion.
func onlyEnv(t *testing.T, vars ...map[string]string) {
	t.Helper()
	for k := range fullEnv() {
		t.Setenv(k, "") // so the test restores it
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	for _, set := range vars {
		for k, v := range set {
			t.Setenv(k, v)
		}
	}
}

// fieldAt walks a path such as "Push.APNSTopics[1]", growing a slice to reach
// an index.
func fieldAt(t *testing.T, cfg *Config, path string) reflect.Value {
	t.Helper()
	v := reflect.ValueOf(cfg).Elem()
	for part := range strings.SplitSeq(path, ".") {
		name, index, indexed := strings.Cut(part, "[")
		v = v.FieldByName(name)
		if !v.IsValid() {
			t.Fatalf("no field %q in Config (path %q)", name, path)
		}
		if indexed {
			i, err := strconv.Atoi(strings.TrimSuffix(index, "]"))
			if err != nil {
				t.Fatalf("bad index in path %q", path)
			}
			if v.Len() <= i {
				grown := reflect.MakeSlice(v.Type(), i+1, i+1)
				reflect.Copy(grown, v)
				v.Set(grown)
			}
			v = v.Index(i)
		}
	}
	return v
}

func put(t *testing.T, cfg *Config, path string, value any) {
	t.Helper()
	f := fieldAt(t, cfg, path)
	f.Set(reflect.ValueOf(value).Convert(f.Type()))
}

func assertField(t *testing.T, cfg *Config, path string, want any) {
	t.Helper()
	f := fieldAt(t, cfg, path)
	if w := reflect.ValueOf(want).Convert(f.Type()).Interface(); !reflect.DeepEqual(f.Interface(), w) {
		t.Errorf("%s:\n got  %#v\n want %#v", path, f.Interface(), w)
	}
}

func assertConfig(t *testing.T, got, want *Config) {
	t.Helper()
	if reflect.DeepEqual(got, want) {
		return
	}
	// Section by section, and with %#v: one line of every field is unreadable,
	// and %+v prints a nil slice and an empty one alike.
	g, w := reflect.ValueOf(*got), reflect.ValueOf(*want)
	for i := range g.NumField() {
		if !reflect.DeepEqual(g.Field(i).Interface(), w.Field(i).Interface()) {
			t.Errorf("%s:\n got  %#v\n want %#v", g.Type().Field(i).Name, g.Field(i).Interface(), w.Field(i).Interface())
		}
	}
}

func assertLoadError(t *testing.T, want string) {
	t.Helper()
	cfg, err := Load()
	if err == nil {
		t.Fatalf("Load succeeded, want error %q", want)
	}
	if cfg != nil {
		t.Errorf("Load returned a config beside its error")
	}
	if err.Error() != want {
		t.Errorf("error:\n got  %q\n want %q", err.Error(), want)
	}
}

func mustLoad(t *testing.T) *Config {
	t.Helper()
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func TestNothingSetIsRefused(t *testing.T) {
	onlyEnv(t)
	assertLoadError(t, "OPENROUTER_API_KEY is required")
}

// With only the two variables Load cannot do without, every field is its default.
func TestTheLeastEnvironmentGivesTheDefaults(t *testing.T) {
	onlyEnv(t, baseEnvironment())

	want := &Config{}
	for _, v := range variables() {
		if v.base != nil {
			continue // its default belongs to another setup
		}
		put(t, want, v.path, v.field(v.def))
	}
	want.Auth.JWTSecret = baseSecret
	want.AI.APIKey = baseKey

	assertConfig(t, mustLoad(t), want)
}

func TestEveryVariableReachesItsField(t *testing.T) {
	onlyEnv(t, fullEnv())

	want := &Config{}
	for _, v := range variables() {
		if !v.shadowed {
			put(t, want, v.path, v.field(v.want))
		}
	}
	want.Push.APNSKey = []byte(apnsKeyBytes)
	want.WeatherKit.PrivateKey = []byte(apnsKeyBytes)

	assertConfig(t, mustLoad(t), want)
}

// The test above is only as good as fullEnv is complete. This reads the
// package's own source for names that look like variables and insists each one
// is in fullEnv, so a variable added to the loader has to be added here too.
func TestEveryVariableInTheSourceIsCharacterized(t *testing.T) {
	known := fullEnv()
	name := regexp.MustCompile(`"([A-Z][A-Z0-9_]+)"`)

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, readErr := os.ReadFile(file)
		if readErr != nil {
			t.Fatal(readErr)
		}
		for line := range strings.SplitSeq(string(src), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			for _, m := range name.FindAllStringSubmatch(line, -1) {
				found[m[1]] = true
			}
		}
	}
	if len(found) == 0 {
		t.Fatal("found no variable names in the source")
	}

	for k := range found {
		if _, ok := known[k]; !ok {
			t.Errorf("%s appears in the source but not in fullEnv", k)
		}
	}
	for k := range known {
		if !found[k] {
			t.Errorf("%s is in fullEnv but the source no longer mentions it", k)
		}
	}

	seen := map[string]bool{}
	for _, v := range variables() {
		if seen[v.key] {
			t.Errorf("%s is listed twice", v.key)
		}
		seen[v.key] = true
		if _, both := special()[v.key]; both {
			t.Errorf("%s is both a plain variable and a special one", v.key)
		}
	}
}

const blank = "   "

// wantFor is the rule for each kind, written out rather than computed by the
// loader's own helpers. ok is false where the state does not apply.
func wantFor(v variable, state string) (want any, ok bool) {
	padded := " " + v.set + " "
	switch state {
	case "unset", "empty":
		return v.def, true
	case "blank":
		switch v.kind {
		case text:
			return blank, true // spaces are a value like any other
		case trimmed, lowered:
			return "", true // and not the default, where there is one
		default:
			return v.def, true
		}
	case "padded":
		switch v.kind {
		case text:
			return padded, true
		case trimmed, lowered, span, list:
			return v.want, true
		default:
			return v.def, true // the number and boolean parsers do not trim
		}
	}
	return nil, false
}

func TestEachVariableUnsetEmptyBlankAndPadded(t *testing.T) {
	for _, v := range variables() {
		states := map[string]*string{"unset": nil, "empty": new(""), "blank": new(blank), "padded": new(" " + v.set + " "), "set": new(v.set)}
		for state, raw := range states {
			t.Run(v.key+"/"+state, func(t *testing.T) {
				onlyEnv(t, baseEnvironment(), v.base)
				if raw == nil {
					t.Setenv(v.key, "")
					if err := os.Unsetenv(v.key); err != nil {
						t.Fatal(err)
					}
				} else {
					t.Setenv(v.key, *raw)
				}

				if msg, refused := v.errs[state]; refused {
					assertLoadError(t, msg)
					return
				}
				want, ok := wantFor(v, state)
				if state == "set" {
					want, ok = v.want, true
				}
				if !ok {
					t.Fatalf("no rule for state %q", state)
				}
				assertField(t, mustLoad(t), v.path, v.field(want))
			})
		}
	}
}

// A value that cannot be read is never an error: the default is used.
func TestAnUnreadableValueFallsBackToTheDefault(t *testing.T) {
	unreadable := map[kind][]string{
		integer: {"12x", "1.5", "ten"},
		boolean: {"yes", "maybe", "2"},
		span:    {"soon", "90", "-1h", "0s"},
		seconds: {"soon", "1.5", "30s", "0", "-5"},
		millis:  {"soon", "1.5", "250ms", "-1"},
	}
	covered := map[kind]bool{}
	for _, v := range variables() {
		for _, raw := range unreadable[v.kind] {
			covered[v.kind] = true
			t.Run(v.key+"/"+raw, func(t *testing.T) {
				onlyEnv(t, baseEnvironment(), v.base, map[string]string{v.key: raw})
				assertField(t, mustLoad(t), v.path, v.field(v.def))
			})
		}
	}
	for k := range unreadable {
		if !covered[k] {
			t.Errorf("no variable of kind %d was tried", k)
		}
	}
}

// Zero is a valid delay, unlike a zero timeout.
func TestAZeroRetryDelayIsKept(t *testing.T) {
	for _, key := range []string{"AI_RETRY_BASE_DELAY_MS", "GEMINI_RETRY_BASE_DELAY_MS"} {
		t.Run(key, func(t *testing.T) {
			onlyEnv(t, baseEnvironment(), map[string]string{key: "0"})
			assertField(t, mustLoad(t), "AI.RetryBaseDelay", time.Duration(0))
		})
	}
}

// The old name is read only when the new one is unset or empty. A new name
// holding something unreadable, or only spaces, gives the default and does not
// fall through to the old name.
func TestLegacyNames(t *testing.T) {
	pairs := []struct {
		key, legacy, path     string
		def, fromNew, fromOld any
		newRaw, oldRaw        string
	}{
		{"AI_MAX_CONCURRENT_CALLS", "GEMINI_MAX_CONCURRENT_CALLS", "AI.MaxConcurrentCalls", 10, 7, 9, "7", "9"},
		{"AI_MAX_RETRIES", "GEMINI_MAX_RETRIES", "AI.MaxRetries", 3, 7, 9, "7", "9"},
		{"AI_RETRY_BASE_DELAY_MS", "GEMINI_RETRY_BASE_DELAY_MS", "AI.RetryBaseDelay", 500 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond, "100", "200"},
		{"AI_RETRY_MAX_DELAY_MS", "GEMINI_RETRY_MAX_DELAY_MS", "AI.RetryMaxDelay", 8 * time.Second, 9 * time.Second, 10 * time.Second, "9000", "10000"},
		{"AI_GENERATE_TIMEOUT_SEC", "GEMINI_GENERATE_TIMEOUT_SEC", "AI.GenerateTimeout", 30 * time.Second, 40 * time.Second, 50 * time.Second, "40", "50"},
		{"AI_STREAM_TIMEOUT_SEC", "GEMINI_STREAM_TIMEOUT_SEC", "AI.StreamTimeout", 2 * time.Minute, 100 * time.Second, 110 * time.Second, "100", "110"},
	}
	for _, p := range pairs {
		cases := []struct {
			name string
			env  map[string]string
			want any
		}{
			{"old name alone", map[string]string{p.legacy: p.oldRaw}, p.fromOld},
			{"new name empty", map[string]string{p.key: "", p.legacy: p.oldRaw}, p.fromOld},
			{"both set", map[string]string{p.key: p.newRaw, p.legacy: p.oldRaw}, p.fromNew},
			{"new name unreadable", map[string]string{p.key: "soon", p.legacy: p.oldRaw}, p.def},
			{"new name blank", map[string]string{p.key: blank, p.legacy: p.oldRaw}, p.def},
			{"new name padded", map[string]string{p.key: " " + p.newRaw + " ", p.legacy: p.oldRaw}, p.def},
			{"old name unreadable", map[string]string{p.legacy: "soon"}, p.def},
		}
		for _, c := range cases {
			t.Run(p.key+"/"+c.name, func(t *testing.T) {
				onlyEnv(t, baseEnvironment(), c.env)
				assertField(t, mustLoad(t), p.path, c.want)
			})
		}
	}
}

func TestValuesThatAreReadButRefused(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"proxy", map[string]string{"TRUSTED_PROXIES": "10.0.0.1, not-an-address"}, `TRUSTED_PROXIES entry "not-an-address" is not a valid address or CIDR`},
		{"provider", map[string]string{"AI_PROVIDER": "claude"}, `unsupported AI_PROVIDER "claude"`},
		{"gemini model", map[string]string{"AI_PROVIDER": "gemini", "GEMINI_API_KEY": "k"}, "GEMINI_MODEL is required"},
		{"dimension", map[string]string{"AI_EMBEDDING_DIMENSION": "0"}, "AI_EMBEDDING_DIMENSION must be positive"},
		{"retries", map[string]string{"AI_MAX_RETRIES": "-1"}, "AI_MAX_RETRIES must be >= 0"},
		{"delays", map[string]string{"AI_RETRY_BASE_DELAY_MS": "9000"}, "AI_RETRY_BASE_DELAY must not exceed AI_RETRY_MAX_DELAY"},
		{"shim mode", map[string]string{"BOOKMARK_SHIM_MODE": "both"}, "BOOKMARK_SHIM_MODE must be legacy, dual or trips"},
		{"short secret", map[string]string{"JWT_SECRET": "short"}, "JWT_SECRET must be at least 32 characters"},
		{"ttl order", map[string]string{"JWT_ACCESS_TOKEN_TTL": "48h", "JWT_REFRESH_TOKEN_TTL": "2h"}, "JWT_REFRESH_TOKEN_TTL must be longer than JWT_ACCESS_TOKEN_TTL"},
		{
			"anthropic effort",
			map[string]string{"ANTHROPIC_API_KEY": "k", "ANTHROPIC_FIRST": "true", "ANTHROPIC_EFFORT": "extreme"},
			`ANTHROPIC_EFFORT "extreme" is not one of low, medium, high, xhigh, max`,
		},
		{
			"anthropic model",
			map[string]string{"ANTHROPIC_API_KEY": "k", "ANTHROPIC_FIRST": "true", "ANTHROPIC_MODEL": blank},
			"ANTHROPIC_MODEL must not be empty when ANTHROPIC_FIRST is on",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			onlyEnv(t, baseEnvironment(), c.env)
			assertLoadError(t, c.want)
		})
	}
}

// The fallback chain's key is its own variable, or failing that the primary's.
func TestFallbackKey(t *testing.T) {
	onlyEnv(t, baseEnvironment(), map[string]string{"AI_FALLBACK_OPENROUTER_API_KEY": "floor-key", "AI_FALLBACK_MODELS": "a:free"})
	assertField(t, mustLoad(t), "AI.Fallbacks", fallbackSpecs("floor-key", []string{"a:free"}))

	onlyEnv(t, baseEnvironment(), map[string]string{"AI_FALLBACK_ENABLED": "false", "AI_FALLBACK_OPENROUTER_API_KEY": "floor-key"})
	assertField(t, mustLoad(t), "AI.Fallbacks", []AIProviderSpec(nil))
}

func TestAPNSKeyVariables(t *testing.T) {
	file := filepath.Join(t.TempDir(), "key.p8")
	if err := os.WriteFile(file, []byte("\n-----BEGIN FROM FILE-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	inline := base64.StdEncoding.EncodeToString([]byte(apnsKeyBytes))

	cases := []struct {
		name string
		env  map[string]string
		want []byte
	}{
		{"neither", nil, nil},
		{"inline base64", map[string]string{"APNS_KEY_P8": inline}, []byte(apnsKeyBytes)},
		{"inline padded", map[string]string{"APNS_KEY_P8": " " + inline + " "}, []byte(apnsKeyBytes)},
		{"inline PEM", map[string]string{"APNS_KEY_P8": " -----BEGIN INLINE-----\n"}, []byte("-----BEGIN INLINE-----")},
		{"inline neither", map[string]string{"APNS_KEY_P8": "not base64!"}, []byte("not base64!")},
		{"inline wins", map[string]string{"APNS_KEY_P8": inline, "APNS_KEY_PATH": file}, []byte(apnsKeyBytes)},
		{"path", map[string]string{"APNS_KEY_PATH": file}, []byte("-----BEGIN FROM FILE-----")},
		{"path padded", map[string]string{"APNS_KEY_PATH": " " + file + " "}, []byte("-----BEGIN FROM FILE-----")},
		{"inline empty", map[string]string{"APNS_KEY_P8": "", "APNS_KEY_PATH": file}, []byte("-----BEGIN FROM FILE-----")},
		{"inline blank", map[string]string{"APNS_KEY_P8": blank, "APNS_KEY_PATH": file}, []byte("-----BEGIN FROM FILE-----")},
		{"path blank", map[string]string{"APNS_KEY_PATH": blank}, nil},
		{"path unreadable", map[string]string{"APNS_KEY_PATH": file + ".missing"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			onlyEnv(t, baseEnvironment(), c.env)
			assertField(t, mustLoad(t), "Push.APNSKey", c.want)
		})
	}
}

// productionEnvironment is the least that lets Load succeed in production.
func productionEnvironment() map[string]string {
	return map[string]string{
		"APP_ENV":            "production",
		"JWT_SECRET":         baseSecret,
		"JWT_REFRESH_SECRET": "refresh-characterization-secret-0123456789",
		"OPENROUTER_API_KEY": baseKey,
		"OPENMETEO_API_KEY":  "openmeteo-key",
	}
}

// weatherKitKeyPEM builds a PKCS#8 PEM on the given curve, generated here so no
// test ever holds a real Apple key.
func weatherKitKeyPEM(t *testing.T, curve elliptic.Curve) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// APP_ENV is matched whole and without regard to case; it is not trimmed.
func TestAppEnv(t *testing.T) {
	cases := map[string]bool{
		"production": true, "PRODUCTION": true, "Production": true,
		"": false, blank: false, " production ": false, "prod": false, "staging": false,
	}
	for raw, production := range cases {
		t.Run(strconv.Quote(raw), func(t *testing.T) {
			onlyEnv(t, productionEnvironment(), map[string]string{"APP_ENV": raw})
			cfg := mustLoad(t)
			assertField(t, cfg, "Server.WarnNoTrustedProxies", production)
			assertField(t, cfg, "AI.FallbackEnabled", !production)
		})
	}

	t.Run("unset", func(t *testing.T) {
		env := productionEnvironment()
		delete(env, "APP_ENV")
		onlyEnv(t, env)
		assertField(t, mustLoad(t), "Server.WarnNoTrustedProxies", false)
	})
	t.Run("trusted proxies set", func(t *testing.T) {
		onlyEnv(t, productionEnvironment(), map[string]string{"TRUSTED_PROXIES": "10.0.0.1"})
		assertField(t, mustLoad(t), "Server.WarnNoTrustedProxies", false)
	})
}

// The variables that are only looked at in production, and decide nothing but
// whether Load succeeds. unset names what to take out of productionEnvironment.
func TestProductionOnlyVariables(t *testing.T) {
	const stripeErr = "STRIPE_WEBHOOK_SECRET must be set in production when STRIPE_API_KEY is set"
	const refreshErr = "JWT_REFRESH_SECRET must be set and must differ from JWT_SECRET in production"
	noMeteo := []string{"OPENMETEO_API_KEY"}
	p256 := weatherKitKeyPEM(t, elliptic.P256())
	p384 := weatherKitKeyPEM(t, elliptic.P384())
	three := map[string]string{"WEATHERKIT_TEAM_ID": "T", "WEATHERKIT_SERVICE_ID": "S", "WEATHERKIT_KEY_ID": "K"}
	withKey := func(key string) map[string]string {
		env := map[string]string{"WEATHERKIT_PRIVATE_KEY": key}
		for k, v := range three {
			env[k] = v
		}
		return env
	}

	cases := []struct {
		name  string
		unset []string
		env   map[string]string
		want  string // "" for success
	}{
		{"weatherkit none", nil, nil, ""},
		{"weatherkit all four, P-256", nil, withKey(p256), ""},
		{"weatherkit all four, base64 PEM", nil, withKey(base64.StdEncoding.EncodeToString([]byte(p256))), ""},
		{"weatherkit team only", nil, map[string]string{"WEATHERKIT_TEAM_ID": "T"}, weatherKitPartialErr},
		{"weatherkit no key", nil, three, weatherKitPartialErr},
		{"weatherkit blank key", nil, withKey(blank), weatherKitPartialErr},
		{"weatherkit key not PEM", nil, withKey("not a key"), weatherKitKeyErr},
		{"weatherkit P-384 key", nil, withKey(p384), weatherKitKeyErr},
		{"weatherkit partial beside paid open-meteo", nil, map[string]string{"OPENMETEO_API_KEY": "openmeteo-key", "WEATHERKIT_TEAM_ID": "T"}, weatherKitPartialErr},
		{"provider weatherkit", noMeteo, map[string]string{"WEATHER_PROVIDER": "weatherkit"}, weatherKitProviderErr},

		{"as it stands", nil, nil, ""},
		{"upper case is production too", noMeteo, map[string]string{"APP_ENV": "PRODUCTION"}, openMeteoLicenceErr},
		{"padded is not production", noMeteo, map[string]string{"APP_ENV": " production "}, ""},

		{"no refresh secret", []string{"JWT_REFRESH_SECRET"}, nil, refreshErr},
		{"refresh secret same as access", nil, map[string]string{"JWT_REFRESH_SECRET": baseSecret}, refreshErr},
		{"upper case, no refresh secret", []string{"JWT_REFRESH_SECRET"}, map[string]string{"APP_ENV": "PRODUCTION"}, refreshErr},
		{"padded, no refresh secret", []string{"JWT_REFRESH_SECRET"}, map[string]string{"APP_ENV": " production "}, ""},

		{"stripe without webhook secret", nil, map[string]string{"STRIPE_API_KEY": "sk"}, stripeErr},
		{"stripe with blank webhook secret", nil, map[string]string{"STRIPE_API_KEY": "sk", "STRIPE_WEBHOOK_SECRET": blank}, stripeErr},
		{"stripe with webhook secret", nil, map[string]string{"STRIPE_API_KEY": "sk", "STRIPE_WEBHOOK_SECRET": "wh"}, ""},
		{"blank stripe key", nil, map[string]string{"STRIPE_API_KEY": blank}, ""},

		{"free primary model", nil, map[string]string{"OPENROUTER_MODEL": "vendor/model:free"}, `OPENROUTER_MODEL must not be a :free model in production, got "vendor/model:free"`},
		{
			"paid model on the free floor", nil,
			map[string]string{"AI_FALLBACK_ENABLED": "true", "AI_FALLBACK_OPENROUTER_API_KEY": "floor-key", "AI_FALLBACK_MODELS": "vendor/paid"},
			`AI_FALLBACK_MODELS entry "vendor/paid" must be a :free model: AI_FALLBACK_OPENROUTER_API_KEY funds the shared free floor`,
		},
		{
			"paid model on the primary's own key", nil,
			map[string]string{"AI_FALLBACK_ENABLED": "true", "AI_FALLBACK_MODELS": "vendor/paid"},
			"",
		},

		{"no weather key", noMeteo, nil, openMeteoLicenceErr},
		{"blank open-meteo key", nil, map[string]string{"OPENMETEO_API_KEY": blank}, openMeteoLicenceErr},
		{"padded open-meteo key", nil, map[string]string{"OPENMETEO_API_KEY": " k "}, ""},
		{"openweather key alone", noMeteo, map[string]string{"OPENWEATHER_API_KEY": "ow"}, ""},
		{"blank openweather key", noMeteo, map[string]string{"OPENWEATHER_API_KEY": blank}, openMeteoLicenceErr},
		{"openweather named, no key", noMeteo, map[string]string{"WEATHER_PROVIDER": " OpenWeather "}, openWeatherKeyErr},
		{"openweather named, with key", noMeteo, map[string]string{"WEATHER_PROVIDER": " OpenWeather ", "OPENWEATHER_API_KEY": "ow"}, ""},
		{"blank provider", noMeteo, map[string]string{"WEATHER_PROVIDER": blank}, openMeteoLicenceErr},
		{"openmeteo named, openweather key", noMeteo, map[string]string{"WEATHER_PROVIDER": "openmeteo", "OPENWEATHER_API_KEY": "ow"}, openMeteoLicenceErr},
		{"stub", noMeteo, map[string]string{"WEATHER_PROVIDER": "stub"}, airQualityLicenceErr},
		{"stub, air quality off", noMeteo, map[string]string{"WEATHER_PROVIDER": "stub", "AIR_QUALITY_ENABLED": "false"}, ""},
		{"stub, air quality empty", noMeteo, map[string]string{"WEATHER_PROVIDER": "stub", "AIR_QUALITY_ENABLED": ""}, airQualityLicenceErr},
		{"stub, air quality blank", noMeteo, map[string]string{"WEATHER_PROVIDER": "stub", "AIR_QUALITY_ENABLED": blank}, airQualityLicenceErr},
		{"stub, air quality padded", noMeteo, map[string]string{"WEATHER_PROVIDER": "stub", "AIR_QUALITY_ENABLED": " false "}, airQualityLicenceErr},
		{"stub, air quality unreadable", noMeteo, map[string]string{"WEATHER_PROVIDER": "stub", "AIR_QUALITY_ENABLED": "maybe"}, airQualityLicenceErr},

		{"routing none", nil, map[string]string{"ROUTING_PROVIDER": "none"}, ""},
		{"routing blank", nil, map[string]string{"ROUTING_PROVIDER": blank}, ""},
		{"routing without key", nil, map[string]string{"ROUTING_PROVIDER": "openrouteservice"}, routingKeyErr},
		{"routing with blank key", nil, map[string]string{"ROUTING_PROVIDER": "openrouteservice", "ORS_API_KEY": blank}, routingKeyErr},
		{"routing padded, with key", nil, map[string]string{"ROUTING_PROVIDER": " OpenRouteService ", "ORS_API_KEY": " k "}, ""},
		{"routing unknown", nil, map[string]string{"ROUTING_PROVIDER": "valhalla"}, routingProviderErr},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := productionEnvironment()
			for _, k := range c.unset {
				delete(env, k)
			}
			onlyEnv(t, env, c.env)
			if c.want == "" {
				mustLoad(t)
				return
			}
			assertLoadError(t, c.want)
		})
	}
}

// Outside production none of those variables is looked at.
func TestProductionOnlyVariablesAreIgnoredElsewhere(t *testing.T) {
	onlyEnv(t, baseEnvironment(), map[string]string{
		"ROUTING_PROVIDER": "valhalla", "WEATHER_PROVIDER": "stub", "STRIPE_API_KEY": "sk",
		"OPENROUTER_MODEL":   "vendor/model:free",
		"WEATHERKIT_TEAM_ID": "T",
	})
	mustLoad(t)
}

// Load reads the environment each time it is called: the binaries read .env
// into it first, and a value cached at start-up would miss that.
func TestLoadReadsTheEnvironmentAfresh(t *testing.T) {
	onlyEnv(t, baseEnvironment(), map[string]string{"SERVER_PORT": "9001"})
	assertField(t, mustLoad(t), "Server.Port", 9001)

	t.Setenv("SERVER_PORT", "9002")
	assertField(t, mustLoad(t), "Server.Port", 9002)

	if err := os.Unsetenv("SERVER_PORT"); err != nil {
		t.Fatal(err)
	}
	assertField(t, mustLoad(t), "Server.Port", 8080)
}
