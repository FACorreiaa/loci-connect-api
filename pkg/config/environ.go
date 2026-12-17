package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/Netflix/go-env"
)

// rawEnv is every variable Load reads, as text and exactly as written. The
// numbers, booleans and durations stay text here too: the parsers in config.go
// decide what an empty, padded or unreadable value means, and go-env's own
// conversions would decide differently.
//
// A misspelled tag leaves its field empty without a word, and go-env skips an
// unexported field without a word. The characterization test catches both.
type rawEnv struct {
	ServerHost                      string `env:"SERVER_HOST"`
	ServerPort                      string `env:"SERVER_PORT"`
	BaseURL                         string `env:"BASE_URL"`
	ServerRateLimitPerSecond        string `env:"SERVER_RATE_LIMIT_PER_SECOND"`
	ServerRateLimitBurst            string `env:"SERVER_RATE_LIMIT_BURST"`
	TrustedProxies                  string `env:"TRUSTED_PROXIES"`
	ServerIPRateLimitPerSecond      string `env:"SERVER_IP_RATE_LIMIT_PER_SECOND"`
	ServerIPRateLimitBurst          string `env:"SERVER_IP_RATE_LIMIT_BURST"`
	ServerIPRateLimitMaxEntries     string `env:"SERVER_IP_RATE_LIMIT_MAX_ENTRIES"`
	ServerUserRateLimitPerSecond    string `env:"SERVER_USER_RATE_LIMIT_PER_SECOND"`
	ServerUserRateLimitBurst        string `env:"SERVER_USER_RATE_LIMIT_BURST"`
	ServerUserRateLimitMaxEntries   string `env:"SERVER_USER_RATE_LIMIT_MAX_ENTRIES"`
	DefaultRPCTimeoutSec            string `env:"DEFAULT_RPC_TIMEOUT_SEC"`
	ChatRPCTimeoutSec               string `env:"CHAT_RPC_TIMEOUT_SEC"`
	ChatStreamMaxTimeoutSec         string `env:"CHAT_STREAM_MAX_TIMEOUT_SEC"`
	AllowedOrigins                  string `env:"ALLOWED_ORIGINS"`
	MetricsSecret                   string `env:"METRICS_SECRET"`
	DBHost                          string `env:"DB_HOST"`
	DBPort                          string `env:"DB_PORT"`
	DBUser                          string `env:"DB_USER"`
	DBPassword                      string `env:"DB_PASSWORD"`
	DBName                          string `env:"DB_NAME"`
	DBSSLMode                       string `env:"DB_SSLMODE"`
	DBMaxConns                      string `env:"DB_MAX_CONNS"`
	DBMinConns                      string `env:"DB_MIN_CONNS"`
	DBMaxConnLifetimeSec            string `env:"DB_MAX_CONN_LIFETIME_SEC"`
	DBMaxConnIdleSec                string `env:"DB_MAX_CONN_IDLE_SEC"`
	JWTSecret                       string `env:"JWT_SECRET"`
	JWTRefreshSecret                string `env:"JWT_REFRESH_SECRET"`
	JWTAccessTokenTTL               string `env:"JWT_ACCESS_TOKEN_TTL"`
	JWTRefreshTokenTTL              string `env:"JWT_REFRESH_TOKEN_TTL"`
	AdminEmail                      string `env:"ADMIN_EMAIL"`
	AdminEmails                     string `env:"ADMIN_EMAILS"`
	MFASecretKey                    string `env:"MFA_SECRET_KEY"`
	MFARequiredForRole              string `env:"MFA_REQUIRED_FOR_ROLE"`
	FreeDailyLLMLimit               string `env:"FREE_DAILY_LLM_LIMIT"`
	ProDailyLLMLimit                string `env:"PRO_DAILY_LLM_LIMIT"`
	ProEmails                       string `env:"PRO_EMAILS"`
	PlanGating                      string `env:"PLAN_GATING"`
	EncryptionKey                   string `env:"ENCRYPTION_KEY"`
	BookmarkShimMode                string `env:"BOOKMARK_SHIM_MODE"`
	GamificationEnabled             string `env:"GAMIFICATION_ENABLED"`
	FacebookAppID                   string `env:"FACEBOOK_APP_ID"`
	FieldRankThresholdsOverall      string `env:"FIELD_RANK_THRESHOLDS_OVERALL"`
	FieldRankThresholdsCity         string `env:"FIELD_RANK_THRESHOLDS_CITY"`
	FieldRunnerEnabled              string `env:"FIELD_RUNNER_ENABLED"`
	AchievementsEnabled             string `env:"ACHIEVEMENTS_ENABLED"`
	TripProgressEnabled             string `env:"TRIP_PROGRESS_ENABLED"`
	FeedEnabled                     string `env:"FEED_ENABLED"`
	RecapRunnerEnabled              string `env:"RECAP_RUNNER_ENABLED"`
	RecapYearUnlockDate             string `env:"RECAP_YEAR_UNLOCK_DATE"`
	RecapYearAllowlist              string `env:"RECAP_YEAR_ALLOWLIST"`
	StorageEndpoint                 string `env:"STORAGE_ENDPOINT"`
	StorageRegion                   string `env:"STORAGE_REGION"`
	StorageBucket                   string `env:"STORAGE_BUCKET"`
	StorageAccessKey                string `env:"STORAGE_ACCESS_KEY"`
	StorageSecretKey                string `env:"STORAGE_SECRET_KEY"`
	StorageUsePathStyle             string `env:"STORAGE_USE_PATH_STYLE"`
	CityPhotoPublicBaseURL          string `env:"CITY_PHOTO_PUBLIC_BASE_URL"`
	TelegramBotToken                string `env:"TELEGRAM_BOT_TOKEN"`
	TelegramBotHandle               string `env:"TELEGRAM_BOT_HANDLE"`
	TelegramWebhookSecret           string `env:"TELEGRAM_WEBHOOK_SECRET"`
	AssistantEnabled                string `env:"ASSISTANT_ENABLED"`
	TranscribeProvider              string `env:"TRANSCRIBE_PROVIDER"`
	TranscribeProviderOpenAIBaseURL string `env:"TRANSCRIBE_PROVIDER_OPENAI_BASEURL"`
	TranscribeProviderOpenAIModel   string `env:"TRANSCRIBE_PROVIDER_OPENAI_MODEL"`
	TranscribeProviderOpenAIAPIKey  string `env:"TRANSCRIBE_PROVIDER_OPENAI_APIKEY"`
	TranscribeMaxSeconds            string `env:"TRANSCRIBE_MAX_SECONDS"`
	TranscribeMaxVideoNoteSeconds   string `env:"TRANSCRIBE_MAX_VIDEO_NOTE_SECONDS"`
	TranscribeMaxBytes              string `env:"TRANSCRIBE_MAX_BYTES"`
	TranscribeVideoNotesEnabled     string `env:"TRANSCRIBE_VIDEO_NOTES_ENABLED"`
	TranscribeMaxConcurrentUpdates  string `env:"TRANSCRIBE_MAX_CONCURRENT_UPDATES"`
	StripeAPIKey                    string `env:"STRIPE_API_KEY"`
	StripeWebhookSecret             string `env:"STRIPE_WEBHOOK_SECRET"`
	StripePriceIDMonthly            string `env:"STRIPE_PRICE_ID_MONTHLY"`
	StripePriceIDAnnual             string `env:"STRIPE_PRICE_ID_ANNUAL"`
	StripePriceIDCityPack           string `env:"STRIPE_PRICE_ID_CITY_PACK"`
	CityPackPriceCents              string `env:"CITY_PACK_PRICE_CENTS"`
	CityPackCurrency                string `env:"CITY_PACK_CURRENCY"`
	VAPIDPublicKey                  string `env:"VAPID_PUBLIC_KEY"`
	VAPIDPrivateKey                 string `env:"VAPID_PRIVATE_KEY"`
	VAPIDSubject                    string `env:"VAPID_SUBJECT"`
	APNSKeyID                       string `env:"APNS_KEY_ID"`
	APNSTeamID                      string `env:"APNS_TEAM_ID"`
	APNSKeyP8                       string `env:"APNS_KEY_P8"`
	APNSKeyPath                     string `env:"APNS_KEY_PATH"`
	APNSTopicProd                   string `env:"APNS_TOPIC_PROD"`
	APNSTopicBeta                   string `env:"APNS_TOPIC_BETA"`
	WeatherKitTeamID                string `env:"WEATHERKIT_TEAM_ID"`
	WeatherKitServiceID             string `env:"WEATHERKIT_SERVICE_ID"`
	WeatherKitKeyID                 string `env:"WEATHERKIT_KEY_ID"`
	WeatherKitPrivateKey            string `env:"WEATHERKIT_PRIVATE_KEY"`
	WeatherKitDailyBudget           string `env:"WEATHERKIT_DAILY_BUDGET"`
	RedisURL                        string `env:"REDIS_URL"`
	CacheKeyPrefix                  string `env:"CACHE_KEY_PREFIX"`
	CacheLLMTTLSec                  string `env:"CACHE_LLM_TTL_SEC"`
	CacheGeoTTLSec                  string `env:"CACHE_GEO_TTL_SEC"`
	CacheCleanupTTLSec              string `env:"CACHE_CLEANUP_TTL_SEC"`
	CacheGenerationsEnabled         string `env:"CACHE_GENERATIONS_ENABLED"`
	MetricsEnabled                  string `env:"METRICS_ENABLED"`
	MetricsPort                     string `env:"METRICS_PORT"`
	PprofEnabled                    string `env:"PPROF_ENABLED"`
	PprofPort                       string `env:"PPROF_PORT"`
	AIFallbackOpenRouterAPIKey      string `env:"AI_FALLBACK_OPENROUTER_API_KEY"`
	AppEnv                          string `env:"APP_ENV"`
	AIProvider                      string `env:"AI_PROVIDER"`
	AIEmbeddingDimension            string `env:"AI_EMBEDDING_DIMENSION"`
	AIMaxConcurrentCalls            string `env:"AI_MAX_CONCURRENT_CALLS"`
	GeminiMaxConcurrentCalls        string `env:"GEMINI_MAX_CONCURRENT_CALLS"`
	AIMaxRetries                    string `env:"AI_MAX_RETRIES"`
	GeminiMaxRetries                string `env:"GEMINI_MAX_RETRIES"`
	AIRetryBaseDelayMs              string `env:"AI_RETRY_BASE_DELAY_MS"`
	GeminiRetryBaseDelayMs          string `env:"GEMINI_RETRY_BASE_DELAY_MS"`
	AIRetryMaxDelayMs               string `env:"AI_RETRY_MAX_DELAY_MS"`
	GeminiRetryMaxDelayMs           string `env:"GEMINI_RETRY_MAX_DELAY_MS"`
	AIGenerateTimeoutSec            string `env:"AI_GENERATE_TIMEOUT_SEC"`
	GeminiGenerateTimeoutSec        string `env:"GEMINI_GENERATE_TIMEOUT_SEC"`
	AIStreamTimeoutSec              string `env:"AI_STREAM_TIMEOUT_SEC"`
	GeminiStreamTimeoutSec          string `env:"GEMINI_STREAM_TIMEOUT_SEC"`
	GeminiAPIKey                    string `env:"GEMINI_API_KEY"`
	GeminiModel                     string `env:"GEMINI_MODEL"`
	GeminiEmbeddingModel            string `env:"GEMINI_EMBEDDING_MODEL"`
	OpenRouterAPIKey                string `env:"OPENROUTER_API_KEY"`
	OpenRouterModel                 string `env:"OPENROUTER_MODEL"`
	OpenRouterEmbeddingModel        string `env:"OPENROUTER_EMBEDDING_MODEL"`
	AIFallbackEnabled               string `env:"AI_FALLBACK_ENABLED"`
	AIFallbackCooldownSec           string `env:"AI_FALLBACK_COOLDOWN_SEC"`
	AIStreamFirstChunkTimeoutSec    string `env:"AI_STREAM_FIRST_CHUNK_TIMEOUT_SEC"`
	AIStreamIdleTimeoutSec          string `env:"AI_STREAM_IDLE_TIMEOUT_SEC"`
	AnthropicAPIKey                 string `env:"ANTHROPIC_API_KEY"`
	AnthropicFirst                  string `env:"ANTHROPIC_FIRST"`
	AnthropicModel                  string `env:"ANTHROPIC_MODEL"`
	AnthropicEffort                 string `env:"ANTHROPIC_EFFORT"`
	AnthropicThinking               string `env:"ANTHROPIC_THINKING"`
	AnthropicScope                  string `env:"ANTHROPIC_SCOPE"`
	AIFallbackModels                string `env:"AI_FALLBACK_MODELS"`
	RoutingProvider                 string `env:"ROUTING_PROVIDER"`
	ORSAPIKey                       string `env:"ORS_API_KEY"`
	OpenMeteoAPIKey                 string `env:"OPENMETEO_API_KEY"`
	OpenWeatherAPIKey               string `env:"OPENWEATHER_API_KEY"`
	WeatherProvider                 string `env:"WEATHER_PROVIDER"`
	AirQualityEnabled               string `env:"AIR_QUALITY_ENABLED"`
}

// readEnviron takes a snapshot of the environment. Each Load calls it and
// nothing caches it, because the binaries read .env into the environment
// first.
//
// The set is built by hand because go-env's own reader refuses an entry
// without "=", which os.Getenv never minded. Where a name is there twice the
// first wins, as it does for os.Getenv.
func readEnviron() (*rawEnv, error) {
	vars := env.EnvSet{}
	for _, entry := range os.Environ() {
		if k, v, ok := strings.Cut(entry, "="); ok {
			if _, seen := vars[k]; !seen {
				vars[k] = v
			}
		}
	}

	var raw rawEnv
	if err := env.Unmarshal(vars, &raw); err != nil {
		return nil, fmt.Errorf("config: read environment: %w", err)
	}
	return &raw, nil
}
