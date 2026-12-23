package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	// Load environment variables from .env files when present.
	_ "github.com/joho/godotenv"

	"github.com/FACorreiaa/loci-connect-api/pkg/storage"
)

// Config holds all application configuration
type Config struct {
	Server        ServerConfig
	Database      DatabaseConfig
	Auth          AuthConfig
	Subscription  SubscriptionConfig
	Stripe        StripeConfig
	Cache         CacheConfig
	Observability ObservabilityConfig
	Profiling     ProfilingConfig
	AI            AIConfig
	Secrets       SecretsConfig
	Messaging     MessagingConfig
	Voice         VoiceConfig
	Assistant     AssistantConfig
	Push          PushConfig
	WeatherKit    WeatherKitConfig
	Social        SocialConfig
	// Storage is the bucket for trip journal photos; unset turns photos off.
	Storage storage.Config
	// CityPhoto is where the place hero photos are served from.
	CityPhoto CityPhotoConfig
	// BookmarkShimMode is how the legacy bookmark RPCs relate to kept trips:
	// "legacy" (untouched), "dual" (legacy writes plus keeping the trip) or
	// "trips" (served from kept trips only).
	BookmarkShimMode string
}

// CityPhotoConfig is the public side of the city hero photos.
type CityPhotoConfig struct {
	// PublicBaseURL is the anonymous-read prefix of the bucket, for example
	// https://<storage host>/<bucket>; the infra grants anonymous read on
	// public/city-hero/ only. Empty turns the photo batch off.
	PublicBaseURL string
}

// SocialConfig switches the friends-and-points layer's moving parts.
type SocialConfig struct {
	// GamificationEnabled awards points and serves progress and leaderboards.
	// On by default: it is a kill switch, not a launch gate. Off, every award
	// is a no-op and the reads return empty progress.
	GamificationEnabled bool
	// FacebookAppID is the Meta app the iOS SDK signs Limited Login tokens
	// for; empty turns LinkFacebook off.
	FacebookAppID string
	// FieldRanksOverall and FieldRanksCity are the lifetime field scores each
	// rank starts at, Scout to Keeper ("0,60,200,500,1200"); empty keeps the
	// defaults in the gamification package.
	FieldRanksOverall string
	FieldRanksCity    string
	// FieldRunnerEnabled runs the field score's background work: closing
	// finished weeks, paying places kept a week, neighborhood lookups,
	// achievement backfill and rarity.
	FieldRunnerEnabled bool
	// AchievementsEnabled grants and lists achievements. On by default, a
	// kill switch like GamificationEnabled; achievements also need that on.
	AchievementsEnabled bool
	// TripProgressEnabled turns on trip progress: Entitlements.trip_progress,
	// GetTripProgress, MarkSeenStops and the three trip achievements. Off by default.
	TripProgressEnabled bool
	// FeedEnabled records and serves the following feed and its cheers. On
	// by default; off, the feed RPCs answer Unimplemented and nothing is
	// recorded.
	FeedEnabled bool
	// RecapRunnerEnabled queues a recap when a trip ends, builds it and
	// pushes it. Off by default: recaps still build when someone opens one.
	RecapRunnerEnabled bool
	// RecapYearUnlockDate (YYYY-MM-DD) opens that year's year in review on
	// that date instead of 1 December, and RecapYearAllowlist (user ids)
	// limits the early opening to those travellers. Both are for trying it
	// in production; leave them empty otherwise.
	RecapYearUnlockDate string
	RecapYearAllowlist  []string
}

type CacheConfig struct {
	RedisURL   string
	KeyPrefix  string
	LLMTTL     time.Duration
	GeoTTL     time.Duration
	CleanupTTL time.Duration
	// GenerationsEnabled turns the durable generation cache (llm_generations)
	// on. Off means the chat service neither reads nor writes the table and
	// the in-memory store is the only cache — the kill-switch if a bad row
	// ever has to be stopped from being served without a deploy.
	GenerationsEnabled bool
}

const (
	AIProviderGemini     = "gemini"
	AIProviderOpenRouter = "openrouter"
)

// defaultFallbackModels are OpenRouter's zero-cost models, ordered by what
// they did on Loci's own prompts (city_data, general_pois, itinerary),
// streamed one at a time on 2026-09-24:
//
//   - nemotron-3-super answered 7 of 9, twelve places in 16-22s.
//   - nemotron-3-ultra answered 3 of 9; the rest were "Service temporarily
//     overloaded", and one list of twelve places took 123s. Kept as the
//     second model for its capacity, not its speed.
//   - gemma-4-31b and qwen3.8-27b answered 429 to every call that day. Both
//     are cheap to keep: a refusal costs well under a second, and they are
//     live on other days.
//
// No caller asks for response_format, so a model's JSON-mode support does not
// matter here; the JSON contract lives in the prompts, and every one of these
// followed it when it answered at all.
//
// z-ai/glm-5.2:free was the head here until OpenRouter retired it. Asking for
// it returns 404 "This model is unavailable for free. The paid version is
// available now". llmerrors now fails a 404 over, but a single free slug is
// still one retirement away from nothing, so the list stays long.
var defaultFallbackModels = []string{
	"nvidia/nemotron-3-super-120b-a12b:free",
	"nvidia/nemotron-3-ultra-550b-a55b:free",
	"google/gemma-4-31b-it:free",
	"qwen/qwen3.8-27b:free",
}

// AIProviderSpec identifies one link in the chat fallback chain.
type AIProviderSpec struct {
	Provider string
	APIKey   string
	Model    string
}

// AIConfig holds provider-neutral chat and embedding configuration.
//
// Provider/APIKey/Model describe the primary chat provider. When
// FallbackEnabled is set, Fallbacks lists additional providers tried in
// order after the primary fails with a provider-side error, so the app
// keeps working without a funded key. Embeddings never fall back: no
// free embedding model exists, so retrieval degrades to lexical search
// instead.
type AIConfig struct {
	Provider           string
	APIKey             string
	Model              string
	FallbackEnabled    bool
	Fallbacks          []AIProviderSpec
	FallbackCooldown   time.Duration
	EmbeddingModel     string
	EmbeddingDimension int
	MaxConcurrentCalls int
	MaxRetries         int
	RetryBaseDelay     time.Duration
	RetryMaxDelay      time.Duration
	// GenerateTimeout caps a single non-streaming LLM call (including retries).
	GenerateTimeout time.Duration
	// StreamTimeout caps a full streaming LLM call from start to last chunk.
	StreamTimeout time.Duration
	// StreamFirstChunkTimeout bounds the wait for a stream's first content
	// and StreamIdleTimeout the gap between chunks after it. They catch a
	// provider that accepts a request and then says nothing, which the
	// whole-stream cap alone turns into two minutes of "is writing". Zero
	// means the chain's default; negative disables the check.
	StreamFirstChunkTimeout time.Duration
	StreamIdleTimeout       time.Duration

	// Anthropic is an optional link put ahead of the primary. It is not a
	// value of Provider on purpose: Provider also picks the embedding client,
	// and Anthropic has no embeddings API.
	Anthropic AnthropicConfig
}

// Anthropic trial settings. ANTHROPIC_THINKING and ANTHROPIC_SCOPE values.
const (
	AnthropicThinkingAdaptive = "adaptive"
	AnthropicThinkingDisabled = "disabled"

	AnthropicScopeAll  = "all"
	AnthropicScopePaid = "paid"
)

// DefaultAnthropicModel is what ANTHROPIC_MODEL falls back to.
const DefaultAnthropicModel = "claude-haiku-5-5"

// AnthropicConfig describes Claude over Anthropic's own Messages API, tried
// before the primary while a trial is on.
//
// Two switches, so the trial is reversible without touching a secret: the
// key (ANTHROPIC_API_KEY) makes the link possible, and First
// (ANTHROPIC_FIRST) puts it in the chain. With either one unset nothing
// is built and the chains are exactly what they were without it.
type AnthropicConfig struct {
	APIKey string
	First  bool
	Model  string
	// Effort is sent as output_config.effort. Empty sends nothing and
	// leaves the model's default.
	Effort string
	// Thinking is AnthropicThinkingAdaptive or AnthropicThinkingDisabled.
	Thinking string
	// Scope is AnthropicScopeAll, which also puts the link ahead of the free
	// tier's chain, or AnthropicScopePaid, which keeps it to paying callers.
	Scope string
}

// AssistantConfig is the press-and-hold assistant's switch. Off, its RPCs answer
// Unimplemented and the clients hide it.
type AssistantConfig struct {
	Enabled bool
}

// Enabled reports whether the link is built at all.
func (a AnthropicConfig) Enabled() bool {
	return a.APIKey != "" && a.First
}

// ServesFreeTier reports whether the free tier's chain gets the link too.
func (a AnthropicConfig) ServesFreeTier() bool {
	return a.Enabled() && a.Scope != AnthropicScopePaid
}

type ServerConfig struct {
	Host                 string
	Port                 int
	BaseURL              string
	RateLimitPerSecond   int
	RateLimitBurst       int
	IPRateLimitPerSecond int
	IPRateLimitBurst     int

	// TrustedProxies are the hops whose X-Forwarded-For may be believed, as
	// CIDRs or bare addresses (TRUSTED_PROXIES).
	//
	// Empty is safe but wrong behind an ingress: the per-IP limiter then keys
	// every request on the proxy's own address, so all callers share one bucket
	// and the first few to arrive spend the budget for everybody. Set it to the
	// pod network when running behind Traefik.
	//
	// Do NOT add a hop that does not overwrite the header — trusting one that
	// merely passes it through means accepting a rate-limit key from the caller.
	TrustedProxies []string

	// WarnNoTrustedProxies is set when production is configured with none, so
	// the router can say so once at boot instead of every request.
	WarnNoTrustedProxies    bool
	IPRateLimitMaxEntries   int
	UserRateLimitPerSecond  int
	UserRateLimitBurst      int
	UserRateLimitMaxEntries int
	DefaultRPCTimeout       time.Duration
	ChatRPCTimeout          time.Duration
	// ChatStreamMaxTimeout caps client-requested deadlines on streaming RPCs.
	ChatStreamMaxTimeout time.Duration
	// AllowedOrigins are the CORS origins permitted for browser clients.
	AllowedOrigins []string

	// MetricsSecret guards the /internal/metrics endpoint used by the
	// portfolio dashboard at facorreia.com/apps. Empty disables the route.
	MetricsSecret string
}

type DatabaseConfig struct {
	Host            string
	Port            int
	User            string
	Password        string
	Database        string
	SSLMode         string
	MaxConns        int32
	MinConns        int32
	MaxConnLifetime time.Duration
	MaxConnIdleTime time.Duration
}

type AuthConfig struct {
	JWTSecret string
	// JWTRefreshSecret signs refresh tokens. It must differ from JWTSecret:
	// with one shared key an access token verifies as a refresh token, so a
	// leaked access token could be exchanged for a fresh pair. Defaults to
	// JWTSecret so existing deployments keep booting, but production refuses
	// to start when the two are equal.
	JWTRefreshSecret string
	// Token lifetimes. These used to be hardcoded in dependencies.go while the
	// env vars sat in .env doing nothing, so the running config did not match
	// what the file claimed.
	AccessTokenTTL  time.Duration
	RefreshTokenTTL time.Duration
	AdminEmail      string
	// AdminEmails are the accounts that moderate community boards: they may
	// delete any board, post or comment and mute or ban users. Comma-separated,
	// matched case-insensitively against the session's email; AdminEmail counts
	// too.
	AdminEmails []string

	// MFASecretKey encrypts TOTP secrets at rest. Must be exactly 32 bytes.
	// Empty disables MFA entirely rather than storing secrets in plaintext —
	// see internal/domain/mfa.
	MFASecretKey string
	// MFARequiredForRole is a comma-separated list of roles that cannot turn MFA
	// off, e.g. "admin,owner". Empty means MFA is optional for everyone.
	MFARequiredForRole string
}

// SecretsConfig holds the key material that seals user-supplied secrets at
// rest: bring-your-own-key provider credentials and external MCP access
// tokens. Distinct from AuthConfig.MFASecretKey, which seals one thing Loci
// generates itself.
type SecretsConfig struct {
	// EncryptionKey is ENCRYPTION_KEY in pkg/secret's format: comma-separated
	// "<id>:<base64 of 32 bytes>" entries with the active key first, or a bare
	// base64 key meaning id 1. Two entries is what rotation looks like.
	//
	// Empty is a supported state. It disables every feature that would
	// otherwise have to store a user's secret, which is the only honest
	// alternative to storing one in the clear.
	EncryptionKey string
}

// MessagingConfig holds the chat-platform bridge settings.
type MessagingConfig struct {
	// TelegramBotToken is the credential from BotFather. Empty disables the
	// bridge entirely — no poller starts and the settings page says so rather
	// than issuing link codes nothing can redeem.
	//
	// It travels in the Bot API's URL path, which is why nothing on that path
	// wraps an error that could carry it; see internal/domain/messaging/telegram.
	TelegramBotToken string

	// TelegramBotHandle is the "@name" people send their link code to. Shown in
	// settings; the bridge itself resolves the bot from the token.
	TelegramBotHandle string

	// TelegramWebhookSecret is the value given to Telegram's setWebhook, which
	// it echoes back in X-Telegram-Bot-Api-Secret-Token on every delivery.
	//
	// Its presence is what selects webhook mode; see UsesWebhook. Empty means
	// long polling, which needs no public address and is right for a laptop.
	// There is no separate "mode" variable on purpose: a mode switch with an
	// empty secret would be an unauthenticated endpoint, and no combination
	// of settings should be able to produce one.
	TelegramWebhookSecret string
}

// UsesWebhook reports whether Telegram delivers updates by POSTing to
// {BASE_URL}/webhooks/telegram rather than being polled.
//
// Derived from the secret alone. The two modes are mutually exclusive at
// Telegram's end — getUpdates is refused while a webhook is registered — so
// the poller does not start in this mode; see Dependencies.RunTelegram.
func (c MessagingConfig) UsesWebhook() bool { return c.TelegramWebhookSecret != "" }

// VoiceConfig holds transcription.
//
// Named for the wire format rather than for a vendor, and the variable names
// match Norviq's so the two apps stay greppable together. The cluster runs its
// own transcription service — free per request, no key, and no audio leaving
// the cluster — so the default provider is the self-hosted one and a hosted
// API is the exception rather than the assumption.
type VoiceConfig struct {
	// Provider selects the implementation. "openai_compatible" is anything
	// serving OpenAI's POST /v1/audio/transcriptions, which is the cluster's
	// own service and most hosted ones.
	Provider string

	// BaseURL is what to call. Empty disables transcription, and there is no
	// guessed default on purpose: a guess would point at a vendor nobody asked
	// for, and billing somebody by accident is worse than the feature being
	// off.
	BaseURL string

	// Model is which model to ask for. The cluster preloads its models and
	// exits if one is missing, so a typo here is a 404 per request rather than
	// a silent fallback.
	Model string

	// APIKey is empty for the cluster's own service, which is guarded by
	// NetworkPolicy rather than by a credential.
	APIKey string

	// MaxDuration bounds a voice note, MaxVideoDuration a round video message.
	// Both are checked against the Telegram update before anything is
	// downloaded.
	//
	// These are tighter than they look because transcription runs on CPU at
	// roughly two and a half times the length of the clip, on a single replica
	// shared with other apps. A minute of audio is minutes of somebody else's
	// queue.
	MaxDuration      time.Duration
	MaxVideoDuration time.Duration

	// MaxBytes bounds what is downloaded. Telegram refuses getFile past 20 MB,
	// so this matches rather than exceeds it.
	MaxBytes int64

	// VideoNotesEnabled turns round video messages on. Separate from voice
	// notes because a video message is the same words for several times the
	// work: the audio has to be pulled out of a video container.
	VideoNotesEnabled bool

	// MaxConcurrentUpdates bounds how many updates are answered at once in
	// webhook mode, which is otherwise one unbounded goroutine per delivery.
	// It is also what this app can hold open against a shared, single-replica
	// transcription service without starving anything else on it.
	MaxConcurrentUpdates int
}

// Enabled reports whether recordings can be understood at all.
func (c VoiceConfig) Enabled() bool { return c.BaseURL != "" && c.Model != "" }

// SubscriptionConfig holds daily LLM request quotas per plan tier.
// ProDailyLLMLimit is a hidden fair-use cap; Pro is marketed as unlimited.
type SubscriptionConfig struct {
	FreeDailyLLMLimit int
	ProDailyLLMLimit  int
	// ProEmails are accounts treated as Pro without a Stripe subscription —
	// the founder, testers, anyone comped. Comma-separated, matched
	// case-insensitively against users.email. Applied where the plan is
	// resolved, so quota, entitlements, model routing and the client all agree.
	ProEmails []string
	// PlanGating holds free accounts to the free feature set. Off until the
	// product has users to gate (subscription.Entitled); the daily LLM quota
	// and model routing are cost controls and ignore it.
	PlanGating bool
}

// StripeConfig holds Stripe API credentials, the two Pro price IDs, and the
// single price every City Pack is sold at.
type StripeConfig struct {
	APIKey         string
	WebhookSecret  string
	PriceIDMonthly string
	PriceIDAnnual  string

	// PriceIDCityPack is the one-time price shared by every City Pack. Empty
	// means packs cannot be bought: the catalog still serves and checkout
	// refuses, which is the right behaviour before Stripe is set up. The
	// amount below is for display only and must agree with the price above —
	// the charge always comes from Stripe, never from this number.
	PriceIDCityPack    string
	CityPackPriceCents int
	CityPackCurrency   string
}

// PushConfig holds what each push transport is signed with: the VAPID key
// pair for web push and the team's APNs auth key for iPhones. A transport
// with nothing configured is off; with both off, runs, the cap and in-app
// toasts still work.
type PushConfig struct {
	VAPIDPublicKey  string
	VAPIDPrivateKey string
	VAPIDSubject    string // mailto: address push services can reach

	APNSKeyID  string
	APNSTeamID string
	// APNSKey is the .p8 contents (PEM). APNS_KEY_P8 carries it inline
	// (base64 or PEM); APNS_KEY_PATH names a file holding it instead.
	APNSKey []byte
	// APNSTopics are the bundle ids a device may register for; anything else
	// is refused at registration, so a client cannot aim us at another app.
	APNSTopics []string
}

// WeatherKitConfig holds the Apple WeatherKit credentials the place hero signs
// its requests with. WeatherKit feeds the hero only; it is not a
// WEATHER_PROVIDER value.
type WeatherKitConfig struct {
	TeamID, ServiceID, KeyID string
	// PrivateKey is the .p8 (PKCS#8 PEM). WEATHERKIT_PRIVATE_KEY carries it
	// inline as PEM or base64, read with apnsKeyFromEnv like APNS_KEY_P8.
	PrivateKey []byte
	// DailyBudget is WEATHERKIT_DAILY_BUDGET, default 12000: billed weather
	// calls per UTC day. Zero or less allows none, so every hero falls back
	// to the forecast provider; unlike the routing budgets, zero is not "no
	// limit".
	DailyBudget int
}

// Enabled says whether all four credentials are present.
func (c WeatherKitConfig) Enabled() bool {
	return c.TeamID != "" && c.ServiceID != "" && c.KeyID != "" && len(c.PrivateKey) > 0
}

// WebPushEnabled says whether browsers can be sent to.
func (c PushConfig) WebPushEnabled() bool {
	return c.VAPIDPublicKey != "" && c.VAPIDPrivateKey != "" && c.VAPIDSubject != ""
}

// APNSEnabled says whether iPhones can be sent to.
func (c PushConfig) APNSEnabled() bool {
	return c.APNSKeyID != "" && c.APNSTeamID != "" && len(c.APNSKey) > 0
}

// Enabled says whether any transport can deliver a finished run.
func (c PushConfig) Enabled() bool {
	return c.WebPushEnabled() || c.APNSEnabled()
}

// APNSTopicAllowed says whether a bundle id is one of ours.
func (c PushConfig) APNSTopicAllowed(topic string) bool {
	for _, t := range c.APNSTopics {
		if t != "" && t == topic {
			return true
		}
	}
	return false
}

// apnsKeyFromEnv accepts the .p8 either base64-encoded (how a sealed secret
// carries a multi-line file) or as the raw PEM.
func apnsKeyFromEnv(raw string) []byte {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "-----BEGIN") {
		return []byte(raw)
	}
	if decoded, err := base64.StdEncoding.DecodeString(raw); err == nil {
		return decoded
	}
	return []byte(raw)
}

// apnsKey reads the push key from APNS_KEY_P8 (inline, base64 or PEM) or,
// when that is empty, from the file APNS_KEY_PATH names (a mounted secret,
// or the .p8 on a laptop). A path that cannot be read leaves APNs off; the
// boot log then says so rather than the first push failing.
func apnsKey(inline, path string) []byte {
	if key := apnsKeyFromEnv(inline); key != nil {
		return key
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path) //nolint:gosec // operator-supplied path to the push key
	if err != nil {
		return nil
	}
	return apnsKeyFromEnv(string(raw))
}

type ObservabilityConfig struct {
	MetricsEnabled bool
	MetricsPort    int
}

type ProfilingConfig struct {
	Enabled bool
	Port    int
}

// Load reads configuration from environment variables
func Load() (*Config, error) {
	raw, err := readEnviron()
	if err != nil {
		return nil, err
	}
	cfg := &Config{
		Server: ServerConfig{
			Host:                    orDefault(raw.ServerHost, "localhost"),
			Port:                    asInt(raw.ServerPort, 8080),
			BaseURL:                 orDefault(raw.BaseURL, "http://localhost:8080"),
			RateLimitPerSecond:      asInt(raw.ServerRateLimitPerSecond, 100),
			RateLimitBurst:          asInt(raw.ServerRateLimitBurst, 200),
			TrustedProxies:          asSlice(raw.TrustedProxies, nil),
			IPRateLimitPerSecond:    asInt(raw.ServerIPRateLimitPerSecond, 30),
			IPRateLimitBurst:        asInt(raw.ServerIPRateLimitBurst, 60),
			IPRateLimitMaxEntries:   asInt(raw.ServerIPRateLimitMaxEntries, 10_000),
			UserRateLimitPerSecond:  asInt(raw.ServerUserRateLimitPerSecond, 20),
			UserRateLimitBurst:      asInt(raw.ServerUserRateLimitBurst, 40),
			UserRateLimitMaxEntries: asInt(raw.ServerUserRateLimitMaxEntries, 10_000),
			DefaultRPCTimeout:       asSeconds(raw.DefaultRPCTimeoutSec, 30*time.Second),
			ChatRPCTimeout:          asSeconds(raw.ChatRPCTimeoutSec, 3*time.Minute),
			ChatStreamMaxTimeout:    asSeconds(raw.ChatStreamMaxTimeoutSec, 10*time.Minute),
			AllowedOrigins:          asSlice(raw.AllowedOrigins, []string{"http://localhost:3000"}),
			MetricsSecret:           orDefault(raw.MetricsSecret, ""),
		},
		Database: DatabaseConfig{
			Host:            orDefault(raw.DBHost, "localhost"),
			Port:            asInt(raw.DBPort, 5439),
			User:            orDefault(raw.DBUser, "postgres"),
			Password:        orDefault(raw.DBPassword, "postgres"),
			Database:        orDefault(raw.DBName, "loci"),
			SSLMode:         orDefault(raw.DBSSLMode, "disable"),
			MaxConns:        int32(asInt(raw.DBMaxConns, 25)),
			MinConns:        int32(asInt(raw.DBMinConns, 5)),
			MaxConnLifetime: asSeconds(raw.DBMaxConnLifetimeSec, 5*time.Minute),
			MaxConnIdleTime: asSeconds(raw.DBMaxConnIdleSec, 10*time.Minute),
		},
		Auth: AuthConfig{
			JWTSecret:        orDefault(raw.JWTSecret, "changeme"),
			JWTRefreshSecret: orDefault(raw.JWTRefreshSecret, ""),
			AccessTokenTTL:   asDuration(raw.JWTAccessTokenTTL, time.Hour),
			RefreshTokenTTL:  asDuration(raw.JWTRefreshTokenTTL, 30*24*time.Hour),
			AdminEmail:       orDefault(raw.AdminEmail, ""),
			AdminEmails:      asSlice(raw.AdminEmails, nil),

			MFASecretKey:       orDefault(raw.MFASecretKey, ""),
			MFARequiredForRole: orDefault(raw.MFARequiredForRole, ""),
		},
		Subscription: SubscriptionConfig{
			FreeDailyLLMLimit: asInt(raw.FreeDailyLLMLimit, 10),
			ProDailyLLMLimit:  asInt(raw.ProDailyLLMLimit, 100),
			ProEmails:         asSlice(raw.ProEmails, nil),
			PlanGating:        asBool(raw.PlanGating, false),
		},
		Secrets: SecretsConfig{
			EncryptionKey: orDefault(raw.EncryptionKey, ""),
		},
		BookmarkShimMode: strings.ToLower(strings.TrimSpace(orDefault(raw.BookmarkShimMode, "legacy"))),
		Social: SocialConfig{
			GamificationEnabled: asBool(raw.GamificationEnabled, true),
			FacebookAppID:       orDefault(raw.FacebookAppID, ""),
			FieldRanksOverall:   orDefault(raw.FieldRankThresholdsOverall, ""),
			FieldRanksCity:      orDefault(raw.FieldRankThresholdsCity, ""),
			FieldRunnerEnabled:  asBool(raw.FieldRunnerEnabled, true),
			AchievementsEnabled: asBool(raw.AchievementsEnabled, true),
			TripProgressEnabled: asBool(raw.TripProgressEnabled, false),
			FeedEnabled:         asBool(raw.FeedEnabled, true),
			RecapRunnerEnabled:  asBool(raw.RecapRunnerEnabled, false),
			RecapYearUnlockDate: orDefault(raw.RecapYearUnlockDate, ""),
			RecapYearAllowlist:  asSlice(raw.RecapYearAllowlist, nil),
		},
		Storage: storage.Config{
			Endpoint:     strings.TrimSpace(orDefault(raw.StorageEndpoint, "")),
			Region:       orDefault(raw.StorageRegion, "us-east-1"),
			Bucket:       orDefault(raw.StorageBucket, ""),
			AccessKey:    strings.TrimSpace(orDefault(raw.StorageAccessKey, "")),
			SecretKey:    strings.TrimSpace(orDefault(raw.StorageSecretKey, "")),
			UsePathStyle: asBool(raw.StorageUsePathStyle, true),
		},
		CityPhoto: CityPhotoConfig{
			PublicBaseURL: strings.TrimSpace(orDefault(raw.CityPhotoPublicBaseURL, "")),
		},
		Messaging: MessagingConfig{
			TelegramBotToken:      orDefault(raw.TelegramBotToken, ""),
			TelegramBotHandle:     orDefault(raw.TelegramBotHandle, ""),
			TelegramWebhookSecret: strings.TrimSpace(orDefault(raw.TelegramWebhookSecret, "")),
		},
		Assistant: AssistantConfig{Enabled: asBool(raw.AssistantEnabled, false)},
		Voice: VoiceConfig{
			Provider:             orDefault(raw.TranscribeProvider, "openai_compatible"),
			BaseURL:              strings.TrimSpace(orDefault(raw.TranscribeProviderOpenAIBaseURL, "")),
			Model:                orDefault(raw.TranscribeProviderOpenAIModel, ""),
			APIKey:               strings.TrimSpace(orDefault(raw.TranscribeProviderOpenAIAPIKey, "")),
			MaxDuration:          asSeconds(raw.TranscribeMaxSeconds, 45*time.Second),
			MaxVideoDuration:     asSeconds(raw.TranscribeMaxVideoNoteSeconds, 20*time.Second),
			MaxBytes:             int64(asInt(raw.TranscribeMaxBytes, 20<<20)),
			VideoNotesEnabled:    asBool(raw.TranscribeVideoNotesEnabled, true),
			MaxConcurrentUpdates: asInt(raw.TranscribeMaxConcurrentUpdates, 2),
		},
		Stripe: StripeConfig{
			APIKey:         strings.TrimSpace(orDefault(raw.StripeAPIKey, "")),
			WebhookSecret:  strings.TrimSpace(orDefault(raw.StripeWebhookSecret, "")),
			PriceIDMonthly: strings.TrimSpace(orDefault(raw.StripePriceIDMonthly, "")),
			PriceIDAnnual:  strings.TrimSpace(orDefault(raw.StripePriceIDAnnual, "")),

			PriceIDCityPack:    strings.TrimSpace(orDefault(raw.StripePriceIDCityPack, "")),
			CityPackPriceCents: asInt(raw.CityPackPriceCents, 499),
			CityPackCurrency:   orDefault(raw.CityPackCurrency, "usd"),
		},
		WeatherKit: WeatherKitConfig{
			TeamID:      strings.TrimSpace(orDefault(raw.WeatherKitTeamID, "")),
			ServiceID:   strings.TrimSpace(orDefault(raw.WeatherKitServiceID, "")),
			KeyID:       strings.TrimSpace(orDefault(raw.WeatherKitKeyID, "")),
			PrivateKey:  apnsKeyFromEnv(orDefault(raw.WeatherKitPrivateKey, "")),
			DailyBudget: asInt(raw.WeatherKitDailyBudget, 12000),
		},
		Push: PushConfig{
			VAPIDPublicKey:  strings.TrimSpace(orDefault(raw.VAPIDPublicKey, "")),
			VAPIDPrivateKey: strings.TrimSpace(orDefault(raw.VAPIDPrivateKey, "")),
			VAPIDSubject:    strings.TrimSpace(orDefault(raw.VAPIDSubject, "")),
			APNSKeyID:       strings.TrimSpace(orDefault(raw.APNSKeyID, "")),
			APNSTeamID:      strings.TrimSpace(orDefault(raw.APNSTeamID, "")),
			APNSKey:         apnsKey(orDefault(raw.APNSKeyP8, ""), orDefault(raw.APNSKeyPath, "")),
			APNSTopics: []string{
				strings.TrimSpace(orDefault(raw.APNSTopicProd, "")),
				strings.TrimSpace(orDefault(raw.APNSTopicBeta, "")),
			},
		},
		Cache: CacheConfig{
			RedisURL:   orDefault(raw.RedisURL, ""),
			KeyPrefix:  orDefault(raw.CacheKeyPrefix, "loci:"),
			LLMTTL:     asSeconds(raw.CacheLLMTTLSec, 5*time.Minute),
			GeoTTL:     asSeconds(raw.CacheGeoTTLSec, 20*time.Minute),
			CleanupTTL: asSeconds(raw.CacheCleanupTTLSec, 10*time.Minute),

			GenerationsEnabled: asBool(raw.CacheGenerationsEnabled, true),
		},
		Observability: ObservabilityConfig{
			MetricsEnabled: asBool(raw.MetricsEnabled, true),
			MetricsPort:    asInt(raw.MetricsPort, 9090),
		},
		Profiling: ProfilingConfig{
			Enabled: asBool(raw.PprofEnabled, false),
			Port:    asInt(raw.PprofPort, 6060),
		},
		AI: loadAIConfig(raw),
	}

	// TRUSTED_PROXIES decides which hops may set the address the per-IP rate
	// limiter keys on, so a typo silently disables that limiter's fairness.
	// Refused at boot rather than dropped.
	for _, entry := range cfg.Server.TrustedProxies {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		var parseErr error
		if strings.Contains(entry, "/") {
			_, parseErr = netip.ParsePrefix(entry)
		} else {
			_, parseErr = netip.ParseAddr(entry)
		}
		if parseErr != nil {
			return nil, fmt.Errorf("TRUSTED_PROXIES entry %q is not a valid address or CIDR", entry)
		}
	}
	cfg.Server.WarnNoTrustedProxies = IsProduction() && len(cfg.Server.TrustedProxies) == 0

	if cfg.AI.Provider != AIProviderGemini && cfg.AI.Provider != AIProviderOpenRouter {
		return nil, fmt.Errorf("unsupported AI_PROVIDER %q", cfg.AI.Provider)
	}
	// A missing primary key is survivable only when the fallback chain can
	// answer in its place. That is the whole point of the chain: the app
	// must stay testable with no provider account configured at all.
	if cfg.AI.APIKey == "" && len(cfg.AI.Fallbacks) == 0 {
		return nil, fmt.Errorf("%s is required", providerAPIKeyEnv(cfg.AI.Provider))
	}

	if cfg.AI.Model == "" && cfg.AI.APIKey != "" {
		return nil, fmt.Errorf("%s is required", providerModelEnv(cfg.AI.Provider))
	}

	// Guard against a dev default silently becoming the production model.
	//
	// This used to forbid the fallback chain outright in production, on the
	// grounds that free models are rate-limited and shared and so "a local
	// testing floor, never a production serving path". The rate-limit point
	// stands and is the reason for the shape below; the blanket ban went
	// further than it needed to, and also forbade using those models as a
	// floor for callers who have no provider of their own — which is the one
	// place a shared, throttled model is the right answer, because the
	// alternative is no answer.
	//
	// So the narrower rule: a free model must not be the PRIMARY, where its
	// shared bucket becomes every paying request's problem. Behind the
	// primary, and as the free tier's own chain, it is allowed.
	if IsProduction() {
		if strings.HasSuffix(cfg.AI.Model, ":free") {
			return nil, fmt.Errorf("%s must not be a :free model in production, got %q",
				providerModelEnv(cfg.AI.Provider), cfg.AI.Model)
		}

		// The opposite failure: a model that can cost anything. "openrouter/auto"
		// hands the choice to OpenRouter per request, and its catalogue runs
		// up to Claude Opus at about sixty times the default's price. Refused
		// rather than warned about, because the bill is the only other symptom
		// and it arrives a month later.
		if cfg.AI.Provider == AIProviderOpenRouter && strings.EqualFold(cfg.AI.Model, openRouterAutoModel) {
			return nil, fmt.Errorf("%s must name a model in production, not %q: "+
				"the router can pick any model, Claude Opus included; the default is %q",
				providerModelEnv(cfg.AI.Provider), openRouterAutoModel, DefaultOpenRouterModel)
		}

		// The spend ceiling, and the reason a dedicated key exists at all.
		//
		// AI_FALLBACK_OPENROUTER_API_KEY names the account that funds the free
		// floor — one bucket shared by every free-tier caller. Everything on it
		// must be zero-cost, or a single non-free entry bills the operator for
		// traffic the tier promises is free.
		//
		// Without that key the fallbacks run on the operator's own paid
		// account, which is a deliberate paid backstop rather than a floor, so
		// no ceiling applies.
		if orDefault(raw.AIFallbackOpenRouterAPIKey, "") != "" {
			for _, spec := range cfg.AI.Fallbacks {
				if spec.Provider == AIProviderOpenRouter && !strings.HasSuffix(spec.Model, ":free") {
					return nil, fmt.Errorf("AI_FALLBACK_MODELS entry %q must be a :free model: "+
						"AI_FALLBACK_OPENROUTER_API_KEY funds the shared free floor", spec.Model)
				}
			}
		}

		// Same shape of guard, for a licence rather than a rate limit.
		//
		// Open-Meteo's free tier is non-commercial by their terms, and they
		// name "apps that have subscriptions" as an example of commercial use.
		// Loci sells a Pro plan, so a production deployment on the free tier is
		// a licence breach — and a silent one, because the API keeps answering.
		// Refusing to boot is the only thing that reliably surfaces it.
		//
		// Ways to satisfy this: set OPENMETEO_API_KEY (a paid subscription
		// grants a commercial licence), or use WEATHER_PROVIDER=openweather
		// with OPENWEATHER_API_KEY, which serves air quality too. See
		// deploy/OPS.md.
		// WeatherKit feeds the place hero only, so this runs first: a paid
		// OPENMETEO_API_KEY makes checkWeatherLicence return early and must not
		// hide a half-set WeatherKit.
		if err := checkWeatherKit(raw); err != nil {
			return nil, err
		}
		if err := checkWeatherLicence(raw); err != nil {
			return nil, err
		}
		if err := checkRoutingConfig(raw); err != nil {
			return nil, err
		}
	}
	if cfg.AI.EmbeddingModel == "" {
		return nil, fmt.Errorf("%s is required", providerEmbeddingModelEnv(cfg.AI.Provider))
	}
	if cfg.AI.EmbeddingDimension <= 0 {
		return nil, errors.New("AI_EMBEDDING_DIMENSION must be positive")
	}
	if cfg.AI.MaxRetries < 0 {
		return nil, errors.New("AI_MAX_RETRIES must be >= 0")
	}
	if cfg.AI.RetryBaseDelay < 0 || cfg.AI.RetryMaxDelay < 0 {
		return nil, errors.New("AI retry delays must be non-negative")
	}
	if cfg.AI.RetryMaxDelay > 0 && cfg.AI.RetryBaseDelay > cfg.AI.RetryMaxDelay {
		return nil, errors.New("AI_RETRY_BASE_DELAY must not exceed AI_RETRY_MAX_DELAY")
	}
	if cfg.Server.DefaultRPCTimeout <= 0 || cfg.Server.ChatRPCTimeout <= 0 {
		return nil, errors.New("RPC timeout values must be positive")
	}
	if cfg.AI.GenerateTimeout <= 0 || cfg.AI.StreamTimeout <= 0 {
		return nil, errors.New("AI timeout values must be positive")
	}
	if err := validateAnthropic(cfg.AI.Anthropic); err != nil {
		return nil, err
	}
	switch cfg.BookmarkShimMode {
	case "legacy", "dual", "trips":
	default:
		return nil, errors.New("BOOKMARK_SHIM_MODE must be legacy, dual or trips")
	}

	if cfg.Auth.JWTSecret == "" {
		return nil, errors.New("JWT_SECRET is required")
	}
	// Refuse to boot with a known-insecure placeholder secret in ANY environment.
	// A weak secret in dev leaks into shared/staging deployments and forged tokens
	// are indistinguishable from real ones, so this is not production-only.
	switch cfg.Auth.JWTSecret {
	case "changeme", "replace-with-secure-env-var", "replace-with-secure-refresh-env-var":
		return nil, errors.New("JWT_SECRET must not be a default/placeholder value")
	}
	if len(cfg.Auth.JWTSecret) < 32 {
		return nil, errors.New("JWT_SECRET must be at least 32 characters")
	}

	// Fall back to the access secret so existing deployments keep working, but
	// say so, and refuse the shared-key setup outright in production.
	if cfg.Auth.JWTRefreshSecret == "" {
		cfg.Auth.JWTRefreshSecret = cfg.Auth.JWTSecret
	}
	if cfg.Auth.JWTRefreshSecret == cfg.Auth.JWTSecret && strings.EqualFold(orDefault(raw.AppEnv, "development"), "production") {
		return nil, errors.New("JWT_REFRESH_SECRET must be set and must differ from JWT_SECRET in production")
	}
	// Without a webhook secret anyone can sign an event, because the signature is
	// an HMAC under the empty key, and an event can grant a plan. The key's format
	// is deliberately not checked: a bad key breaks checkout, and refusing to boot
	// over it would take the whole API down with it.
	if cfg.Stripe.APIKey != "" && cfg.Stripe.WebhookSecret == "" && strings.EqualFold(orDefault(raw.AppEnv, "development"), "production") {
		return nil, errors.New("STRIPE_WEBHOOK_SECRET must be set in production when STRIPE_API_KEY is set")
	}
	if len(cfg.Auth.JWTRefreshSecret) < 32 {
		return nil, errors.New("JWT_REFRESH_SECRET must be at least 32 characters")
	}

	if cfg.Auth.AccessTokenTTL <= 0 || cfg.Auth.RefreshTokenTTL <= 0 {
		return nil, errors.New("JWT token TTLs must be positive")
	}
	if cfg.Auth.RefreshTokenTTL <= cfg.Auth.AccessTokenTTL {
		return nil, errors.New("JWT_REFRESH_TOKEN_TTL must be longer than JWT_ACCESS_TOKEN_TTL")
	}

	return cfg, nil
}

func loadAIConfig(raw *rawEnv) AIConfig {
	provider := strings.ToLower(strings.TrimSpace(orDefault(raw.AIProvider, AIProviderOpenRouter)))
	cfg := AIConfig{
		Provider:           provider,
		EmbeddingDimension: asInt(raw.AIEmbeddingDimension, 768),
		MaxConcurrentCalls: asIntFallback(raw.AIMaxConcurrentCalls, raw.GeminiMaxConcurrentCalls, 10),
		MaxRetries:         asIntFallback(raw.AIMaxRetries, raw.GeminiMaxRetries, 3),
		RetryBaseDelay:     asMillisFallback(raw.AIRetryBaseDelayMs, raw.GeminiRetryBaseDelayMs, 500*time.Millisecond),
		RetryMaxDelay:      asMillisFallback(raw.AIRetryMaxDelayMs, raw.GeminiRetryMaxDelayMs, 8*time.Second),
		GenerateTimeout:    asSecondsFallback(raw.AIGenerateTimeoutSec, raw.GeminiGenerateTimeoutSec, 30*time.Second),
		StreamTimeout:      asSecondsFallback(raw.AIStreamTimeoutSec, raw.GeminiStreamTimeoutSec, 2*time.Minute),
	}

	switch provider {
	case AIProviderGemini:
		cfg.APIKey = orDefault(raw.GeminiAPIKey, "")
		cfg.Model = orDefault(raw.GeminiModel, "")
		cfg.EmbeddingModel = orDefault(raw.GeminiEmbeddingModel, "gemini-embedding-001")
	case AIProviderOpenRouter:
		cfg.APIKey = orDefault(raw.OpenRouterAPIKey, "")
		cfg.Model = orDefault(raw.OpenRouterModel, DefaultOpenRouterModel)
		cfg.EmbeddingModel = orDefault(raw.OpenRouterEmbeddingModel, "google/gemini-embedding-001")
	default:
		cfg.Provider = provider
	}

	cfg.FallbackEnabled = asBool(raw.AIFallbackEnabled, !IsProduction())
	cfg.FallbackCooldown = asSeconds(raw.AIFallbackCooldownSec, 5*time.Minute)
	cfg.StreamFirstChunkTimeout = asSeconds(raw.AIStreamFirstChunkTimeoutSec, 25*time.Second)
	cfg.StreamIdleTimeout = asSeconds(raw.AIStreamIdleTimeoutSec, 30*time.Second)
	if cfg.FallbackEnabled {
		cfg.Fallbacks = loadFallbacks(raw)
	}
	cfg.Anthropic = loadAnthropicConfig(raw)

	return cfg
}

func loadAnthropicConfig(raw *rawEnv) AnthropicConfig {
	return AnthropicConfig{
		APIKey:   strings.TrimSpace(orDefault(raw.AnthropicAPIKey, "")),
		First:    asBool(raw.AnthropicFirst, false),
		Model:    strings.TrimSpace(orDefault(raw.AnthropicModel, DefaultAnthropicModel)),
		Effort:   strings.ToLower(strings.TrimSpace(orDefault(raw.AnthropicEffort, ""))),
		Thinking: strings.ToLower(strings.TrimSpace(orDefault(raw.AnthropicThinking, AnthropicThinkingAdaptive))),
		Scope:    strings.ToLower(strings.TrimSpace(orDefault(raw.AnthropicScope, AnthropicScopeAll))),
	}
}

// validateAnthropic rejects a value the trial would otherwise misread.
//
// Checked only once the link is on. A typo in a variable that changes
// nothing must not stop a deployment that is not running the trial.
func validateAnthropic(a AnthropicConfig) error {
	if !a.Enabled() {
		return nil
	}
	if a.Model == "" {
		return errors.New("ANTHROPIC_MODEL must not be empty when ANTHROPIC_FIRST is on")
	}
	switch a.Effort {
	case "", "low", "medium", "high", "xhigh", "max":
	default:
		return fmt.Errorf("ANTHROPIC_EFFORT %q is not one of low, medium, high, xhigh, max", a.Effort)
	}
	switch a.Thinking {
	case AnthropicThinkingAdaptive, AnthropicThinkingDisabled:
	default:
		return fmt.Errorf("ANTHROPIC_THINKING %q is not %q or %q",
			a.Thinking, AnthropicThinkingAdaptive, AnthropicThinkingDisabled)
	}
	switch a.Scope {
	case AnthropicScopeAll, AnthropicScopePaid:
	default:
		return fmt.Errorf("ANTHROPIC_SCOPE %q is not %q or %q", a.Scope, AnthropicScopeAll, AnthropicScopePaid)
	}
	return nil
}

// loadFallbacks builds the ordered fallback chain. Every entry is an
// OpenRouter model: the free tier is the only zero-cost provider wired
// into the app, and its key is read separately so it can be a spend-
// capped key distinct from the primary one.
func loadFallbacks(raw *rawEnv) []AIProviderSpec {
	key := orDefault(raw.AIFallbackOpenRouterAPIKey, orDefault(raw.OpenRouterAPIKey, ""))
	if key == "" {
		return nil
	}

	models := asSlice(raw.AIFallbackModels, defaultFallbackModels)
	specs := make([]AIProviderSpec, 0, len(models))
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model == "" {
			continue
		}
		specs = append(specs, AIProviderSpec{
			Provider: AIProviderOpenRouter,
			APIKey:   key,
			Model:    model,
		})
	}
	return specs
}

// DefaultOpenRouterModel is what OPENROUTER_MODEL falls back to.
//
// A named, cheap model rather than OpenRouter's own router. The default used
// to be "openrouter/auto", which lets OpenRouter pick per request from its
// whole catalogue — Claude Opus included, at roughly sixty times this model's
// price — so an unset variable could quietly bill every itinerary at premium
// rates. DeepSeek V4 Flash is $0.084/$0.168 per million tokens with a one
// million token context and structured outputs, which is enough for a plan.
//
// Also the catalogue default for a user's own OpenRouter key; see
// pkg/ai/providers. Same footgun, their money.
const DefaultOpenRouterModel = "deepseek/deepseek-v4-flash"

// openRouterAutoModel is OpenRouter's per-request router. Refused as the
// production primary; see the check in Load.
const openRouterAutoModel = "openrouter/auto"

// IsProduction reports whether the process is running as production.
func IsProduction() bool {
	return strings.EqualFold(orDefault(os.Getenv("APP_ENV"), "development"), "production")
}

func providerAPIKeyEnv(provider string) string {
	if provider == AIProviderOpenRouter {
		return "OPENROUTER_API_KEY"
	}
	return "GEMINI_API_KEY"
}

// checkRoutingConfig refuses a production boot whose accessible routing is
// misconfigured. Without the check, ROUTING_PROVIDER=openrouteservice with no
// key (or a misspelt provider) would start fine and quietly give every
// wheelchair user straight-line estimates instead of step-free routes. "none"
// (the default) is a deliberate choice and passes.
func checkRoutingConfig(raw *rawEnv) error {
	switch strings.ToLower(strings.TrimSpace(raw.RoutingProvider)) {
	case "", "none":
		return nil
	case "openrouteservice":
		if strings.TrimSpace(raw.ORSAPIKey) == "" {
			return errors.New(routingKeyErr)
		}
		return nil
	default:
		return errors.New(routingProviderErr)
	}
}

const (
	routingKeyErr      = "ROUTING_PROVIDER=openrouteservice needs ORS_API_KEY in production"
	routingProviderErr = "ROUTING_PROVIDER must be none or openrouteservice"
)

// checkWeatherLicence refuses a production boot that would use Open-Meteo's
// non-commercial free tier.
//
// Read straight from the environment rather than from Config: these are
// localcontext's variables, and threading them through the config struct just
// to check them here would put weather-provider knowledge in two places.
func checkWeatherLicence(raw *rawEnv) error {
	if strings.TrimSpace(raw.OpenMeteoAPIKey) != "" {
		return nil // paid plan; commercially licensed for both forecast and air quality
	}

	owKey := strings.TrimSpace(raw.OpenWeatherAPIKey)
	provider := strings.ToLower(strings.TrimSpace(raw.WeatherProvider))
	if provider == "" {
		// Matches NewWeatherAdapterFromEnv: an existing OpenWeather key wins
		// when no provider is named, otherwise Open-Meteo is the default.
		if owKey != "" {
			provider = "openweather"
		} else {
			provider = "openmeteo"
		}
	}

	switch provider {
	case "openweather":
		// The adapter falls back to Open-Meteo when the key is missing, which
		// would put us back on the free tier while the config still reads
		// "openweather". That fallback is right for a dev box and wrong here.
		if owKey == "" {
			return errors.New(openWeatherKeyErr)
		}
		// Air quality follows the weather provider, so this covers both.
		return nil

	case "stub":
		// The stub makes no external call, but air quality would still go to
		// Open-Meteo because it only follows *openweather*.
		if asBool(raw.AirQualityEnabled, true) {
			return errors.New(airQualityLicenceErr)
		}
		return nil

	case "weatherkit":
		return errors.New(weatherKitProviderErr)

	default:
		return errors.New(openMeteoLicenceErr)
	}
}

const (
	weatherKitPartialErr  = "WEATHERKIT_TEAM_ID, WEATHERKIT_SERVICE_ID, WEATHERKIT_KEY_ID and WEATHERKIT_PRIVATE_KEY must be set together in production"
	weatherKitKeyErr      = "WEATHERKIT_PRIVATE_KEY must be the ES256 .p8 key (PKCS#8 PEM, P-256) from the Apple Developer portal"
	weatherKitProviderErr = "WEATHER_PROVIDER=weatherkit is not a forecast provider: WeatherKit serves the place hero only; use openweather or a paid openmeteo"
)

// checkWeatherKit refuses a production boot where WeatherKit is half set up or
// its key cannot sign. None set is fine: the hero falls back to the existing
// weather adapter. A partial set would do the same without saying so.
func checkWeatherKit(raw *rawEnv) error {
	team := strings.TrimSpace(raw.WeatherKitTeamID)
	service := strings.TrimSpace(raw.WeatherKitServiceID)
	keyID := strings.TrimSpace(raw.WeatherKitKeyID)
	key := apnsKeyFromEnv(raw.WeatherKitPrivateKey)

	set := 0
	for _, present := range []bool{team != "", service != "", keyID != "", len(key) > 0} {
		if present {
			set++
		}
	}
	switch set {
	case 0:
		return nil
	case 4:
	default:
		return errors.New(weatherKitPartialErr)
	}

	block, _ := pem.Decode(key)
	if block == nil {
		return errors.New(weatherKitKeyErr)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return errors.New(weatherKitKeyErr)
	}
	ec, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || ec.Curve != elliptic.P256() {
		return errors.New(weatherKitKeyErr)
	}
	return nil
}

const (
	openMeteoLicenceErr = "WEATHER_PROVIDER=openmeteo needs OPENMETEO_API_KEY in production: " +
		"Open-Meteo's free tier is non-commercial and Lugarly sells subscriptions"
	openWeatherKeyErr = "WEATHER_PROVIDER=openweather needs OPENWEATHER_API_KEY in production: " +
		"without it the adapter falls back to Open-Meteo, whose free tier is non-commercial"
	airQualityLicenceErr = "AIR_QUALITY_ENABLED must be false in production with this weather " +
		"provider: air quality would be served by Open-Meteo, whose free tier is non-commercial"
)

func providerModelEnv(provider string) string {
	if provider == AIProviderOpenRouter {
		return "OPENROUTER_MODEL"
	}
	return "GEMINI_MODEL"
}

func providerEmbeddingModelEnv(provider string) string {
	if provider == AIProviderOpenRouter {
		return "OPENROUTER_EMBEDDING_MODEL"
	}
	return "GEMINI_EMBEDDING_MODEL"
}

func (c *DatabaseConfig) DSN() string {
	return fmt.Sprintf(
		"host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		c.Host, c.Port, c.User, c.Password, c.Database, c.SSLMode,
	)
}

// The parsers below take a variable's text as readEnviron found it. None of
// them reports an error: a value that cannot be read means the default.

func asSlice(raw string, defaultValue []string) []string {
	if raw == "" {
		return defaultValue
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		return defaultValue
	}
	return out
}

func orDefault(value, defaultValue string) string {
	if value != "" {
		return value
	}
	return defaultValue
}

func asInt(valueStr string, defaultValue int) int {
	if value, err := strconv.Atoi(valueStr); err == nil {
		return value
	}
	return defaultValue
}

// The Fallback parsers read the legacy variable only when the new one is
// unset or empty; a new one that cannot be read still means the default.
func asIntFallback(valueStr, legacyStr string, defaultValue int) int {
	if valueStr != "" {
		return asInt(valueStr, defaultValue)
	}
	return asInt(legacyStr, defaultValue)
}

func asBool(valueStr string, defaultValue bool) bool {
	if value, err := strconv.ParseBool(valueStr); err == nil {
		return value
	}
	return defaultValue
}

func asDuration(valueStr string, defaultValue time.Duration) time.Duration {
	valueStr = strings.TrimSpace(valueStr)
	if valueStr == "" {
		return defaultValue
	}
	d, err := time.ParseDuration(valueStr)
	if err != nil || d <= 0 {
		return defaultValue
	}
	return d
}

func asSeconds(valueStr string, defaultValue time.Duration) time.Duration {
	if valueStr == "" {
		return defaultValue
	}
	seconds, err := strconv.Atoi(valueStr)
	if err != nil || seconds <= 0 {
		return defaultValue
	}
	return time.Duration(seconds) * time.Second
}

func asSecondsFallback(valueStr, legacyStr string, defaultValue time.Duration) time.Duration {
	if valueStr != "" {
		return asSeconds(valueStr, defaultValue)
	}
	return asSeconds(legacyStr, defaultValue)
}

func asMillis(valueStr string, defaultValue time.Duration) time.Duration {
	if valueStr == "" {
		return defaultValue
	}
	millis, err := strconv.Atoi(valueStr)
	if err != nil || millis < 0 {
		return defaultValue
	}
	return time.Duration(millis) * time.Millisecond
}

func asMillisFallback(valueStr, legacyStr string, defaultValue time.Duration) time.Duration {
	if valueStr != "" {
		return asMillis(valueStr, defaultValue)
	}
	return asMillis(legacyStr, defaultValue)
}
