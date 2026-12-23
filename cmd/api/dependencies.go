package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/hotelcompare"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/linkimport"
	"github.com/FACorreiaa/loci-connect-api/pkg/accessibility"
	"github.com/FACorreiaa/loci-connect-api/pkg/hotelrates"
	"github.com/FACorreiaa/loci-connect-api/pkg/httpx"
	"github.com/FACorreiaa/loci-connect-api/pkg/observability"
	"github.com/FACorreiaa/loci-connect-api/pkg/routing"
	"github.com/FACorreiaa/loci-connect-api/pkg/safefetch"
	"github.com/FACorreiaa/loci-connect-api/pkg/transit"

	generativeAI "github.com/FACorreiaa/go-genai-sdk/v2/lib"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/achievements"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/aicreds"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/apikey"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/assistant"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/handler"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/repository"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/auth/service"
	boardsdomain "github.com/FACorreiaa/loci-connect-api/internal/domain/boards"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/bundle"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/calendar"
	chathandler "github.com/FACorreiaa/loci-connect-api/internal/domain/chat/handler"
	chatrepo "github.com/FACorreiaa/loci-connect-api/internal/domain/chat/repository"
	chatservice "github.com/FACorreiaa/loci-connect-api/internal/domain/chat/service"
	cityrepo "github.com/FACorreiaa/loci-connect-api/internal/domain/city"
	cityhandler "github.com/FACorreiaa/loci-connect-api/internal/domain/city/handler"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/cityphoto"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/compare"
	customauthhandler "github.com/FACorreiaa/loci-connect-api/internal/domain/custom_auth/handler"
	customauthservice "github.com/FACorreiaa/loci-connect-api/internal/domain/custom_auth/service"
	discoverdomain "github.com/FACorreiaa/loci-connect-api/internal/domain/discover"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/entitlement"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/export"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/favorites"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/gamification"
	gastronomydomain "github.com/FACorreiaa/loci-connect-api/internal/domain/gastronomy"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/integrations"
	interestrepo "github.com/FACorreiaa/loci-connect-api/internal/domain/interests"
	interesthandler "github.com/FACorreiaa/loci-connect-api/internal/domain/interests/handler"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/journal"
	itinerarylist "github.com/FACorreiaa/loci-connect-api/internal/domain/list"
	itineraryhandler "github.com/FACorreiaa/loci-connect-api/internal/domain/list/handler"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/localcontext"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/memory"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/messaging"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/messaging/chatbridge"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/messaging/telegram"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/messaging/tripcards"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/mfa"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/payment"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/placecheck"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/placeintel"
	poirepo "github.com/FACorreiaa/loci-connect-api/internal/domain/poi"
	poihandler "github.com/FACorreiaa/loci-connect-api/internal/domain/poi/handler"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/preference"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/pricing"
	profiles "github.com/FACorreiaa/loci-connect-api/internal/domain/profiles"
	profilehandler "github.com/FACorreiaa/loci-connect-api/internal/domain/profiles/handler"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/push"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/ranking"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/recap"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/recents"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/recommendation"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/retrieval"
	reviewdomain "github.com/FACorreiaa/loci-connect-api/internal/domain/review"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/runs"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/share"
	socialdomain "github.com/FACorreiaa/loci-connect-api/internal/domain/social"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/statistics"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/subscription"
	tagrepo "github.com/FACorreiaa/loci-connect-api/internal/domain/tags"
	tagshandler "github.com/FACorreiaa/loci-connect-api/internal/domain/tags/handler"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/travelhistory"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripbrief"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/user"
	userhandler "github.com/FACorreiaa/loci-connect-api/internal/domain/user/handler"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/userdata"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/vocabulary"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/watch"
	locimcp "github.com/FACorreiaa/loci-connect-api/internal/mcp"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/ai"
	"github.com/FACorreiaa/loci-connect-api/pkg/analytics"
	"github.com/FACorreiaa/loci-connect-api/pkg/cachestore"
	"github.com/FACorreiaa/loci-connect-api/pkg/concurrency"
	"github.com/FACorreiaa/loci-connect-api/pkg/config"
	"github.com/FACorreiaa/loci-connect-api/pkg/db"
	"github.com/FACorreiaa/loci-connect-api/pkg/flights"
	"github.com/FACorreiaa/loci-connect-api/pkg/geocode"
	"github.com/FACorreiaa/loci-connect-api/pkg/geoplace"
	"github.com/FACorreiaa/loci-connect-api/pkg/pglock"
	"github.com/FACorreiaa/loci-connect-api/pkg/secret"
	"github.com/FACorreiaa/loci-connect-api/pkg/speech"
	"github.com/FACorreiaa/loci-connect-api/pkg/storage"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/payment/v1/paymentv1connect"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"
)

// Dependencies holds all application dependencies
type Dependencies struct {
	Config   *config.Config
	DB       *db.DB
	Logger   *slog.Logger
	AppCache cachestore.Store

	// Analytics records product events server-side. Nil when no PostHog key is
	// configured, and inert in that case rather than absent, so no call site
	// needs a nil check.
	Analytics *analytics.Recorder

	// Repositories
	AuthRepo          repository.AuthRepository
	InterestRepo      interestrepo.Repository
	TagRepo           tagrepo.Repository
	ProfileRepo       profiles.Repository
	POIRepo           poirepo.Repository
	CityRepo          cityrepo.Repository
	CityResolver      cityrepo.Resolver
	ChatRepo          chatrepo.Repository
	DiscoverRepo      discoverdomain.Repository
	ListRepo          itinerarylist.Repository
	StatisticsRepo    statistics.Repository
	RecentsRepo       recents.Repository
	UserRepo          user.UserRepo
	UsageRepo         subscription.Repository
	PaymentRepo       payment.Repository
	FavoritesRepo     favorites.Repository
	APIKeyRepo        apikey.Repository
	ReviewRepo        reviewdomain.Repository
	ShareRepo         share.Repository
	TripRepo          trip.Repository
	tripSaves         *trip.SaveNotifier
	tripTracking      trip.TrackingRepository
	stopCheckRunner   *trip.StopCheckRunner
	tripPurger        *trip.Purger
	TravelHistoryRepo travelhistory.Repository
	// RunStore backs the cap interceptor and the run-status/notification RPCs.
	RunStore runs.Store
	// PushDevices backs device registration. Rows can be written even with no
	// VAPID key configured; whether anything is ever sent to them is decided
	// by Config.Push.Enabled(), not by whether a device is registered.
	PushDevices push.DeviceStore

	// Services
	TokenManager service.TokenManager
	AuthService  *service.AuthService
	// MFAService is nil when MFA_SECRET_KEY is unset.
	MFAService *mfa.Service
	// AICredentials is nil when ENCRYPTION_KEY is unset, which leaves every
	// account on Loci's own model provider.
	AICredentials *aicreds.Service
	// Integrations is nil when ENCRYPTION_KEY is unset: no access token could
	// be stored, so no external MCP server can be connected.
	Integrations *integrations.Service
	// Messaging is nil when no chat platform is configured.
	Messaging *messaging.Service
	// Speech is never nil, but reports itself disabled when nothing is
	// configured, which is a supported state: the bot answers text and says so
	// when a recording arrives.
	Speech *speech.Client
	// Vocabulary is the place names a speaker is likely to use, which is the
	// difference between "Cais do Sodré" and "Case 2 Soda".
	Vocabulary *vocabulary.Places
	// telegramClient is built once with the service, so the poller and the
	// webhook — whichever mode runs — share one client and one token.
	telegramClient *telegram.Client
	// sealer is shared by everything that stores a user's secret, so a key
	// rotation has one place to take effect.
	sealer              *secret.Sealer
	ChatService         chatservice.LlmInteractiontService
	ProfileSvc          profiles.Service
	POISvc              poirepo.Service
	DiscoverSvc         discoverdomain.Service
	ListSvc             itinerarylist.Service
	StatisticsSvc       statistics.Service
	RecentsSvc          recents.Service
	UserSvc             user.UserService
	InterestSvc         interestrepo.Service
	TagsSvc             tagshandler.Service
	SubscriptionService subscription.Service
	APIKeyService       apikey.Service
	PaymentService      payment.Service
	OAuthService        *customauthservice.OAuthService
	IDTokenVerifier     *customauthservice.IDTokenVerifier
	PhoneService        *customauthservice.PhoneService
	ReviewSvc           reviewdomain.Service

	// Handlers
	AuthHandler     *handler.AuthHandler
	ChatHandler     *chathandler.ChatHandler
	ProfileHandler  *profilehandler.ProfileHandler
	DiscoverHandler *discoverdomain.Handler
	// GastronomyHandler is nil when the chat service cannot generate
	// gastronomy (a test double); the route is then not registered.
	GastronomyHandler *gastronomydomain.Handler
	// SocialHandler is the friends layer; nil without a database.
	SocialHandler *socialdomain.Handler
	// GamificationHandler is points, streaks, badges and friend leaderboards;
	// nil without a database.
	GamificationHandler *gamification.Handler
	// gamification awards points from other domains' handlers.
	gamification *gamification.Service
	// achievements judges what users earn; its interceptor evaluates actions
	// that earn no points. Nil without a database.
	achievements *achievements.Service
	// signups runs after an account is created: its invite code, and who
	// invited it. Nil without a database.
	signups service.SignupHook
	// BoardsHandler is the community boards; nil without a database.
	BoardsHandler     *boardsdomain.Handler
	ItineraryHandler  *itineraryhandler.ItineraryHandler
	ListHandler       *itineraryhandler.ListHandler
	StatisticsHandler *statistics.Handler
	RecentsHandler    *recents.Handler
	UserHandler       *userhandler.UserHandler
	InterestHandler   *interesthandler.InterestHandler
	TagsHandler       *tagshandler.TagsHandler
	PaymentHandler    paymentv1connect.PaymentServiceHandler
	FavoritesHandler  *favorites.Handler
	APIKeyHandler     *apikey.Handler
	// AICredentialsHandler is always built, over a nil service when
	// ENCRYPTION_KEY is unset, so the settings page is told the feature is
	// off rather than shown Unimplemented.
	AICredentialsHandler *aicreds.Handler
	// MessagingHandler and IntegrationsHandler are always built too, for the
	// same reason: each answers "off" over a nil service.
	MessagingHandler    *messaging.Handler
	IntegrationsHandler *integrations.Handler
	ExportHandler       *export.Handler
	ShareHandler        *share.Handler
	TripHandler         *trip.Handler
	// flightAirports and flightLinks are shared by the trip repository (which
	// rebuilds saved flights' links on read), the trip service and the
	// airport RPCs, so every flight link is built one way.
	flightAirports           *flights.Airports
	flightLinks              flights.DeepLinks
	TripService              *trip.Service
	CalendarHandler          *calendar.Handler
	BundleHandler            *bundle.Handler
	POIHandler               *poihandler.POIHandler
	CustomAuthHandler        *customauthhandler.CustomAuthHandler
	ReviewHandler            *reviewdomain.Handler
	EntitlementHandler       *entitlement.Handler
	RecommendationHandler    *recommendation.Handler
	PlaceIntelligenceHandler *placeintel.Handler
	MemoryHandler            *memory.Handler
	AssistantHandler         *assistant.Handler
	// hotelCompare answers pasted hotel links in both chats, and stayChoices
	// offers its hotels as a trip's stay. Nil unless HOTEL_COMPARE_ENABLED.
	hotelCompare *hotelcompare.Service
	stayChoices  *tripaction.Service
	// tripActions is the trip-edit service the chat is wired to. Always set
	// when the chat service is; the e2e suite reads it to prove the edit meter
	// is attached.
	tripActions *tripaction.Service
	// fix is "Fix my day"'s switches, read once at the top of initHandlers.
	fix                  tripaction.FixConfig
	LocalContextHandler  *localcontext.Handler
	CompareHandler       *compare.Handler
	PricingHandler       *pricing.Handler
	CityHandler          *cityhandler.CityHandler
	TravelHistoryHandler *travelhistory.Handler
	// RecapHandler serves trip recaps; RecapImages draws their shared images.
	RecapHandler *recap.Handler
	RecapImages  *recap.ImageHandler
	// RankingHandler serves travellers' per-city place rankings; rankings is
	// its service, which also drops a ranking with the place's last visit.
	RankingHandler *ranking.Handler
	rankings       *ranking.Service
	// recapRunner queues, builds and announces recaps; nil when off.
	recapRunner *recap.Runner

	// JournalHandler serves the trip journal (notes and photos).
	JournalHandler *journal.Handler
	// journalSweeper drops unconfirmed uploads and deleted photos' objects.
	journalSweeper *journal.Sweeper
	// WatchHandler serves standing tasks. Always built: proposing, storing
	// and listing work without a model; only running them needs one.
	WatchHandler *watch.Handler

	// briefSender delivers trip-day briefs (the push notifier); nil with push off.
	briefSender tripbrief.Sender
	// tripBriefRunner sends trip-day briefs; nil unless TRIP_BRIEF_ENABLED.
	tripBriefRunner *tripbrief.Runner
	// watchRunner runs due standing tasks; nil when no model could be built
	// or WATCH_RUNNER_ENABLED=false. watchClient is the model it runs them on.
	watchRunner *watch.Runner
	// fieldRunner closes field seasons and pays kept places; nil when off.
	fieldRunner *gamification.Runner
	// dailyRunner publishes one seasonal editorial post per UTC day.
	dailyRunner *boardsdomain.DailyRunner
	watchClient interface{ Close() error }

	PreferenceRecorder preference.Recorder
	PreferenceVectors  preference.VectorStore
	// TasteRefresher rebuilds a user's taste profile ~20s after an explicit
	// verdict (rating, visit, dismissal) instead of waiting for the rerank pass.
	TasteRefresher *preference.Refresher
	// TasteMatch scores places against a traveller's taste for the "NN% match"
	// shown on every place.
	TasteMatch         *preference.MatchScorer
	RetrievalAssembler *retrieval.Assembler
}

// InitDependencies initializes all application dependencies
func InitDependencies(cfg *config.Config, logger *slog.Logger) (*Dependencies, error) {
	deps := &Dependencies{
		Config: cfg,
		Logger: logger,
	}

	// Product analytics first, so anything built below can be handed the
	// recorder. A missing key is not an error: the recorder is simply inert.
	sink, err := analytics.NewPostHogSink(logger)
	if err != nil {
		return nil, fmt.Errorf("failed to init product analytics: %w", err)
	}
	deps.Analytics = analytics.New(sink, logger)

	// Initialize database
	if err := deps.initDatabase(); err != nil {
		return nil, fmt.Errorf("failed to init database: %w", err)
	}

	// Initialize repositories
	if err := deps.initRepositories(); err != nil {
		return nil, fmt.Errorf("failed to init repositories: %w", err)
	}

	// Initialize handler
	if err := deps.initServices(); err != nil {
		return nil, fmt.Errorf("failed to init services: %w", err)
	}

	// Initialize service
	if err := deps.initHandlers(); err != nil {
		return nil, fmt.Errorf("failed to init handlers: %w", err)
	}

	logger.Info("all dependencies initialized successfully")

	return deps, nil
}

// initDatabase initializes the database connection and runs migrations
func (d *Dependencies) initDatabase() error {
	database, err := db.New(db.Config{
		DSN:             d.Config.Database.DSN(),
		MaxConns:        d.Config.Database.MaxConns,
		MinConns:        d.Config.Database.MinConns,
		MaxConnLifetime: d.Config.Database.MaxConnLifetime,
		MaxConnIdleTime: d.Config.Database.MaxConnIdleTime,
	}, d.Logger)
	if err != nil {
		return err
	}

	d.DB = database

	// Run migrations
	if err := d.DB.RunMigrations(); err != nil {
		return fmt.Errorf("failed to run migrations: %w", err)
	}

	d.Logger.Info("database connected and migrations completed successfully")
	return nil
}

// initRepositories initializes all repository layer dependencies
func (d *Dependencies) initRepositories() error {
	d.AuthRepo = repository.NewPostgresAuthRepository(d.DB.Pool)
	d.InterestRepo = interestrepo.NewRepositoryImpl(d.DB.Pool, d.Logger)
	d.TagRepo = tagrepo.NewRepositoryImpl(d.DB.Pool, d.Logger)
	d.ProfileRepo = profiles.NewPostgresUserRepo(d.DB.Pool, d.Logger)
	d.POIRepo = poirepo.NewRepository(d.DB.Pool, d.Logger)
	d.CityRepo = cityrepo.NewCityRepository(d.DB.Pool, d.Logger)
	d.ChatRepo = chatrepo.NewRepositoryImpl(d.DB.Pool, d.Logger)
	d.DiscoverRepo = discoverdomain.NewRepositoryImpl(d.DB.Pool, d.Logger)
	d.ListRepo = itinerarylist.NewRepository(d.DB.Pool, d.Logger)
	d.StatisticsRepo = statistics.NewRepository(d.Logger, d.DB.Pool)
	d.RecentsRepo = recents.NewRepository(d.DB.Pool, d.Logger)
	d.UserRepo = user.NewPostgresUserRepo(d.DB.Pool, d.Logger)
	d.UsageRepo = subscription.NewRepository(d.DB.Pool)
	d.PaymentRepo = payment.NewRepository(d.DB.Pool)
	d.FavoritesRepo = favorites.NewRepository(d.DB.Pool, d.Logger)
	d.APIKeyRepo = apikey.NewRepository(d.DB.Pool)
	d.ReviewRepo = reviewdomain.NewRepository(d.DB.Pool, d.Logger)
	d.ShareRepo = share.NewRepository(d.DB.Pool, d.Logger)
	d.flightAirports, d.flightLinks = newFlightLinks(d.Logger)
	// Wrapped so the stop checker, built later with the trip handler, hears
	// about trips the chat pipeline saves and has their checks ready by the
	// time someone opens them. With checks off the wrapper does nothing.
	//
	// tripSaves wraps the repository and carries only Repository; the
	// handler's kept, delete and version reads take the repository itself.
	// Edits still go through tripSaves, so the save listener hears them.
	d.tripTracking = trip.NewRepository(d.DB.Pool, d.Logger, trip.WithFlightLinks(d.flightLinks))
	d.tripSaves = trip.NotifyOnSave(d.tripTracking)
	d.TripRepo = d.tripSaves
	d.TravelHistoryRepo = travelhistory.NewRepository(d.DB.Pool, d.Logger)
	d.PreferenceRecorder = preference.NewRecorder(d.DB.Pool, d.Logger)
	d.PreferenceVectors = preference.NewVectorStore(d.DB.Pool, d.Logger)
	d.TasteRefresher = preference.NewRefresher(
		preference.NewReranker(d.DB.Pool, d.PreferenceVectors, d.Logger).RecomputeUser,
		20*time.Second, d.Logger,
	)
	d.TasteMatch = preference.NewMatchScorer(d.DB.Pool, d.Logger)
	d.RunStore = runs.NewPostgresStore(d.DB.Pool)
	d.PushDevices = push.NewPostgresDeviceStore(d.DB.Pool)

	d.Logger.Info("repositories initialized")
	return nil
}

// initServices initializes all service layer dependencies
func (d *Dependencies) initServices() error {
	jwtSecret := []byte(d.Config.Auth.JWTSecret)
	if len(jwtSecret) == 0 {
		return fmt.Errorf("jwt secret is required")
	}

	// Separate signing keys. Sharing one meant an access token also verified as
	// a refresh token, so anything that leaked a short-lived access token handed
	// over a 30-day session. Config falls back to the access secret outside
	// production and rejects the shared setup in it.
	refreshSecret := []byte(d.Config.Auth.JWTRefreshSecret)
	if len(refreshSecret) == 0 {
		refreshSecret = jwtSecret
	}
	if string(refreshSecret) == string(jwtSecret) {
		d.Logger.Warn("JWT_REFRESH_SECRET is unset or equal to JWT_SECRET; access tokens validate as refresh tokens. Set a distinct value before production.")
	}

	// TTLs come from config so JWT_ACCESS_TOKEN_TTL / JWT_REFRESH_TOKEN_TTL
	// actually take effect; they were previously hardcoded here while the env
	// vars sat unread in .env.
	accessTokenTTL := d.Config.Auth.AccessTokenTTL
	refreshTokenTTL := d.Config.Auth.RefreshTokenTTL

	d.TokenManager = service.NewTokenManager(jwtSecret, refreshSecret, accessTokenTTL, refreshTokenTTL)
	emailService := service.NewEmailService()
	d.AuthService = service.NewAuthService(
		d.AuthRepo,
		d.TokenManager,
		emailService,
		d.Logger,
		refreshTokenTTL,
	)

	// MFA is opt-in on the presence of MFA_SECRET_KEY. Without a key there is no
	// safe way to store TOTP secrets, so the feature stays off rather than
	// degrading to plaintext storage.
	if err := d.initMFA(); err != nil {
		return err
	}

	d.ListSvc = itinerarylist.NewServiceImpl(d.ListRepo, d.Logger, nil, nil, nil) // plans wired below after SubscriptionService
	d.ProfileSvc = profiles.NewUserProfilesService(d.ProfileRepo, d.InterestRepo, d.TagRepo, d.Logger)
	llmSem := concurrency.NewLLMSemaphore(d.Config.AI.MaxConcurrentCalls)
	appCache, err := cachestore.New(cachestore.Config{
		RedisURL:   d.Config.Cache.RedisURL,
		KeyPrefix:  d.Config.Cache.KeyPrefix,
		LLMTTL:     d.Config.Cache.LLMTTL,
		GeoTTL:     d.Config.Cache.GeoTTL,
		CleanupTTL: d.Config.Cache.CleanupTTL,
	}, d.Logger)
	if err != nil {
		return fmt.Errorf("failed to initialize cache: %w", err)
	}
	d.AppCache = appCache

	// City resolution. Everything that turns a typed city name into a place on
	// the map goes through this, so /compare and GetGoScore answer for cities
	// nobody has generated content for yet instead of rejecting them.
	forwardGeocoder := newForwardGeocoder(appCache)
	d.CityResolver = cityrepo.NewResolver(d.CityRepo, forwardGeocoder, d.Logger)

	// CityService has existed unregistered while the client already called
	// SearchCities; wire it so the city picker stops failing. It is built here
	// rather than beside the repository because the geocoder behind it needs
	// the shared cache, without which a picker would spend a provider request
	// per keystroke.
	d.CityHandler = cityhandler.NewCityHandler(
		cityrepo.NewCityService(d.CityRepo, d.Logger).WithGeocoder(forwardGeocoder),
	)

	// Bring-your-own-key. Leaves both services on Loci's own provider when
	// ENCRYPTION_KEY is unset, exactly as before.
	if err := d.initAICredentials(); err != nil {
		return err
	}
	byok := d.byokWrapper()

	poiSvc := poirepo.NewServiceImpl(d.POIRepo, nil, d.CityRepo, d.DiscoverRepo, d.Config.AI, llmSem, appCache, d.Logger, byok)
	poiSvc.SetPreferenceVectors(d.PreferenceVectors)
	d.POISvc = poiSvc
	chatSvc, err := chatservice.NewLlmInteractiontService(
		d.InterestRepo,
		d.ProfileRepo,
		d.ProfileSvc,
		d.TagRepo,
		d.ChatRepo,
		d.CityRepo,
		d.POIRepo,
		d.POISvc,
		d.ListSvc,
		d.TripRepo,
		d.Logger,
		d.Config.AI,
		llmSem,
		appCache,
		chatservice.Option(byok),
	)
	if err != nil {
		return fmt.Errorf("failed to initialize chat service: %w", err)
	}
	chatSvc.SetPreferenceVectors(d.PreferenceVectors)
	// Multi-city trips resolve each named city with the same geocoder compare uses.
	chatSvc.SetCityResolver(d.CityResolver)
	// Cities of a multi-city trip generated at once. Each holds three of the
	// pod's AI_MAX_CONCURRENT_CALLS slots while it runs; two keeps a 3-city
	// trip near a minute and a half and leaves room for everyone else. Set 1
	// when the provider is short of capacity (free chain, credits).
	chatSvc.SetMultiCityConcurrency(envInt("MULTICITY_CONCURRENCY", 2))
	// Grounded generation: retrieve real POI rows before prompting, then verify
	// the answer against them. Without this the chat path generates from the
	// city name and preference text alone.
	d.RetrievalAssembler = retrieval.NewAssembler(d.DB.Pool, d.Logger)
	chatSvc.SetRetrievalAssembler(d.RetrievalAssembler)
	// Accessibility evidence for travellers with access needs: open data on
	// places, and step-free walking legs. Both are off unless configured; the
	// traveller then still gets the model's estimates, labelled as such, and
	// straight-line legs marked "route not checked".
	if src := newPlaceAccessibility(appCache); src != nil {
		chatSvc.SetPlaceAccessibility(src)
	}
	if router := newPedestrianRouter(appCache, d.Logger, envInt("ORS_DAILY_BUDGET", 1800)); router != nil {
		chatSvc.SetPedestrianRouter(router)
	}
	// Report which cache layer served each part of each answer, so the hit rate
	// and the tokens it saves are visible next to the rest of the funnel.
	chatSvc.SetAnalytics(d.Analytics)
	// The durable generation cache. Off leaves the in-process store as the only
	// layer, which is the kill-switch for a bad row without a deploy.
	if d.Config.Cache.GenerationsEnabled {
		if generations, ok := d.ChatRepo.(*chatrepo.RepositoryImpl); ok {
			chatSvc.SetGenerationStore(generations)
		} else {
			d.Logger.Warn("chat repository does not implement GenerationStore; durable generation cache stays off")
		}
	}
	d.ChatService = chatSvc

	// Needs the same sealer as the credential store, so it is built after it
	// and is nil for the same reason it is.
	d.initIntegrations()
	d.DiscoverSvc = discoverdomain.NewServiceImpl(d.DiscoverRepo, d.Logger)
	d.StatisticsSvc = statistics.NewService(d.StatisticsRepo, d.Logger)
	d.RecentsSvc = recents.NewService(d.RecentsRepo, d.Logger)
	d.UserSvc = user.NewUserService(d.UserRepo, d.Logger)
	d.InterestSvc = interestrepo.NewService(d.InterestRepo, d.Logger)
	d.UserSvc = user.NewUserService(d.UserRepo, d.Logger)
	d.InterestSvc = interestrepo.NewService(d.InterestRepo, d.Logger)
	d.TagsSvc = tagrepo.NewtagsService(d.TagRepo, d.Logger)
	// Feature gates read this once at boot; off means every plan gets the Pro
	// feature set (docs/pricing.md, "Plan gating").
	subscription.SetGating(d.Config.Subscription.PlanGating)
	d.Logger.Info("plan gating", slog.Bool("enabled", d.Config.Subscription.PlanGating))
	d.SubscriptionService = subscription.NewService(d.UsageRepo, d.Logger, d.Config.Auth.AdminEmail, subscription.Limits{
		FreeDaily: d.Config.Subscription.FreeDailyLLMLimit,
		ProDaily:  d.Config.Subscription.ProDailyLLMLimit,
	}, d.Config.Subscription.ProEmails)
	// Freemium list/place caps need EffectivePlan — rebind with the live service.
	d.ListSvc = itinerarylist.NewServiceImpl(d.ListRepo, d.Logger, d.SubscriptionService, d.FavoritesRepo, d.PreferenceRecorder)
	// After SubscriptionService, not before: a message answered over Telegram
	// now costs the sender a request the same way asking in the app does, and
	// the bridge cannot meter what does not exist yet.
	d.initSpeech()
	d.initMessaging()
	d.APIKeyService = apikey.NewService(d.APIKeyRepo)
	d.PaymentService = payment.NewService(d.PaymentRepo, d.Logger, d.UsageRepo, d.SubscriptionService, payment.StripeConfig{
		APIKey:         d.Config.Stripe.APIKey,
		PriceIDMonthly: d.Config.Stripe.PriceIDMonthly,
		PriceIDAnnual:  d.Config.Stripe.PriceIDAnnual,
		FreeDailyLimit: d.Config.Subscription.FreeDailyLLMLimit,
	})

	// Custom auth (OAuth + phone). Both degrade gracefully when their env vars
	// are absent: OAuth registers no providers, phone reports disabled.
	//
	// An error here means a provider is PARTLY configured, which is a
	// deployment mistake rather than a choice not to offer it — and one whose
	// only other symptom is a sign-in button that fails for every visitor.
	oauthSvc, err := customauthservice.NewOAuthService(
		customauthservice.LoadOAuthConfigFromEnv(), d.Logger,
	)
	if err != nil {
		return fmt.Errorf("oauth: %w", err)
	}
	d.OAuthService = oauthSvc
	// Native iOS sign-in. Off per provider until its audiences are set
	// (GOOGLE_IOS_CLIENT_IDS, APPLE_BUNDLE_IDS). The key refresh runs for the
	// life of the process.
	d.IDTokenVerifier = customauthservice.NewIDTokenVerifier(
		context.Background(), customauthservice.LoadIDTokenConfigFromEnv(),
	)
	d.PhoneService = customauthservice.NewPhoneService(customauthservice.LoadTwilioConfigFromEnv())
	d.ReviewSvc = reviewdomain.NewService(d.ReviewRepo, d.Logger,
		reviewdomain.WithTaste(d.PreferenceRecorder, d.TasteRefresher))

	// Handlers
	d.PaymentHandler = payment.NewPaymentServiceHandler(d.PaymentService, d.UserRepo, d.Logger)

	d.Logger.Info("services initialized")
	return nil
}

// initAICredentials wires bring-your-own-key when an encryption key is
// configured.
//
// Absence of ENCRYPTION_KEY is a supported state: every account runs on Loci's
// own provider, which is what happens today. A key that is present but
// malformed IS an error, the same way a bad MFA_SECRET_KEY is. Booting past it
// would disable the feature silently, so an operator who set the variable
// would see a settings page refusing to store keys, and any account that had
// already brought one would quietly go back to being served by us.
func (d *Dependencies) initAICredentials() error {
	raw := d.Config.Secrets.EncryptionKey
	if raw == "" {
		d.Logger.Warn("ENCRYPTION_KEY not set; bring-your-own-key is disabled")
		return nil
	}

	keys, err := secret.ParseKeys(raw)
	if err != nil {
		// The error names the shape of the problem, never the key material.
		return fmt.Errorf("ENCRYPTION_KEY is malformed: %w", err)
	}

	sealer, err := secret.NewSealer(keys...)
	if err != nil {
		return fmt.Errorf("ENCRYPTION_KEY cannot be used: %w", err)
	}

	d.sealer = sealer
	// The verifier asks the provider about a key before it is sealed, so a
	// typo is refused at the form rather than found through a fallen-back
	// itinerary. Only a rejection blocks a save; see aicreds.KeyVerifier.
	d.AICredentials = aicreds.NewService(aicreds.NewRepository(d.DB.Pool), sealer).
		WithVerifier(aicreds.NewHTTPVerifier(nil), d.Logger)
	d.Logger.Info("bring-your-own-key enabled", slog.Int("encryption_keys", len(keys)))
	return nil
}

// initIntegrations wires external MCP servers.
//
// Shares the credential service's sealer rather than building a second one: two
// sealers over one ENCRYPTION_KEY would be two places for a rotation to go
// wrong. Nil when bring-your-own-key is off, because an access token would then
// have nowhere safe to live.
func (d *Dependencies) initIntegrations() {
	if d.sealer == nil {
		d.Logger.Info("external MCP servers disabled; no encryption key is configured")
		return
	}
	d.Integrations = integrations.NewService(
		integrations.NewRepository(d.DB.Pool),
		integrations.NewClient(),
		d.sealer,
	)
}

// initAssistant builds the press-and-hold assistant when ASSISTANT_ENABLED is on.
// Both of its provider links are Anthropic, direct: tools need it, and the answer
// without tools stays on it, never the chat chain, because these prompts carry a
// person's trips and free endpoints may log them.
func (d *Dependencies) initAssistant(members assistant.TripResolver, friends assistant.FriendLister, mem assistant.MemoryReader, proposals assistant.TripProposer, edits assistant.TripEditor, fixes assistant.TripFixer) error {
	if !d.Config.Assistant.Enabled {
		return nil
	}
	deps := assistant.Deps{
		Store:  assistant.NewStore(d.DB.Pool),
		Logger: d.Logger,
		Sources: assistant.Sources{
			Trips: d.TripRepo, Members: members, Lists: d.ListSvc, POIs: d.POISvc,
			Memory: mem, Friends: friends, Visits: d.TravelHistoryRepo, Activity: d.RecentsSvc,
			Proposals: proposals, Favourites: d.POISvc, ListItems: d.ListSvc,
			// ASSISTANT_TRIP_EDIT_ENABLED (default off) adds edit_trip, for clients
			// that render trip_edited: it adds places the caller typed to their
			// own trip, one edit unit per edit_trip call (up to Limits.Proposals
			// calls an ask).
			Edits: edits, TripEditEnabled: envFlag("ASSISTANT_TRIP_EDIT_ENABLED", false),
			// FIX_MY_DAY_ENABLED (default off) adds fix_day, beside edit_trip:
			// it needs ASSISTANT_TRIP_EDIT_ENABLED on as well.
			Fixes: fixes, FixDayEnabled: d.fix.Enabled,
			// Read at call time: d.TripHandler gains options after this.
			PresentTrip: func(ctx context.Context, viewer uuid.UUID, t *trip.Trip) *tripv1.TripDraft {
				return d.TripHandler.PresentTrip(ctx, viewer, t)
			},
		},
	}
	if d.hotelCompare != nil {
		deps.Hotels, deps.StayChoices, deps.Trips = d.hotelCompare, d.stayChoices, d.TripRepo
	}
	// ASSISTANT_WEB_SEARCH (default off) adds search_web: one Claude call with
	// Anthropic's web search tool, $10 a thousand searches on top of tokens.
	//	ASSISTANT_WEB_SEARCH_MAX_USES       searches behind one search_web (default 2)
	//	ASSISTANT_WEB_SEARCH_PER_USER_DAILY search_web calls per traveller a day (default 5)
	//	ASSISTANT_WEB_SEARCH_DAILY          search_web calls a day, everyone (default 100)
	deps.WebSearch = assistant.WebSearch{
		Enabled:      envFlag("ASSISTANT_WEB_SEARCH", false),
		MaxUses:      envInt("ASSISTANT_WEB_SEARCH_MAX_USES", 2),
		PerUserDaily: envInt("ASSISTANT_WEB_SEARCH_PER_USER_DAILY", 5),
		Daily:        envInt("ASSISTANT_WEB_SEARCH_DAILY", 100),
	}
	model, err := ai.NewToolClient(d.Config.AI, d.Logger)
	if err != nil {
		return err
	}
	if model != nil {
		deps.Model = model
	}
	fallback, err := ai.NewAnthropicClient(d.Config.AI, d.Logger)
	if err != nil {
		return err
	}
	if fallback != nil {
		deps.Fallback = fallback
	}
	d.Logger.Info("assistant: on", slog.Bool("web_search", deps.WebSearch.Enabled && deps.Model != nil))
	d.AssistantHandler = assistant.NewHandler(assistant.NewService(deps), d.Logger)
	return nil
}

// initSpeech wires transcription and synthesis.
//
// Separate from the bridge, and built before it, because they are independent:
// the web app can dictate into its own chat box with no bot configured at all,
// and the bot answers text with no speech credential. Tying the two together
// would make either one silently need the other.
func (d *Dependencies) initSpeech() {
	d.Speech = speech.NewClient(d.Config.Voice, d.Logger)
	d.Vocabulary = vocabulary.New(d.DB.Pool, d.Logger)
}

// initMessaging wires the chat-platform bridge.
//
// Absence of a bot token is a supported state and disables the bridge, so the
// settings page explains it rather than issuing link codes nothing can redeem.
func (d *Dependencies) initMessaging() {
	if d.Config.Messaging.TelegramBotToken == "" {
		d.Logger.Info("telegram bridge disabled; TELEGRAM_BOT_TOKEN is not set")
		return
	}
	// One bridge, used as both: it answers questions and it reads pages of the
	// answers it already gave. Paging is deliberately not metered — see
	// messaging.Service.HandleAction.
	bridge := chatbridge.New(d.ChatService, d.Logger)
	d.Messaging = messaging.NewService(
		messaging.NewRepository(d.DB.Pool),
		bridge,
		d.Config.Messaging.TelegramBotHandle,
		d.Logger,
	).WithQuota(d.SubscriptionService).WithPaginator(bridge)
	d.telegramClient = telegram.NewClient(d.Config.Messaging.TelegramBotToken, nil)
}

// TelegramWebhook is the handler Telegram POSTs updates to, or nil when the
// deployment polls instead — in which case the caller mounts nothing.
//
// Which mode runs follows from TELEGRAM_WEBHOOK_SECRET alone: a secret means
// webhook, none means polling. There is no way to mount this without a secret,
// because NewWebhook refuses to build one.
func (d *Dependencies) TelegramWebhook() http.Handler {
	if d.Messaging == nil || !d.Config.Messaging.UsesWebhook() {
		return nil
	}
	hook := telegram.NewWebhook(d.telegramClient, d.Messaging, d.Config.Messaging.TelegramWebhookSecret,
		d.Config.Voice.MaxConcurrentUpdates, d.Logger)
	if hook == nil {
		return nil
	}
	if d.Speech.Enabled() {
		hook = hook.WithVoice(d.Speech, d.Vocabulary, d.voiceOptions())
	}
	return hook
}

// RunAppleSecretRefresh re-signs Apple's client secret until ctx is cancelled.
//
// Returns nil immediately when Apple sign-in is not configured, so the caller
// can start it unconditionally. Apple caps the secret's lifetime at six months;
// see internal/domain/custom_auth/service.
func (d *Dependencies) RunAppleSecretRefresh(ctx context.Context) error {
	if d.OAuthService == nil {
		return nil
	}
	return d.OAuthService.RunAppleSecretRefresh(ctx)
}

// initWatches builds standing tasks: the WatchService handler, and the
// runner that posts due tasks into their threads.
//
// The runner gets its own client on the operator's provider chain rather
// than the per-user BYOK router: a tick runs outside any request, so there
// is no caller whose key or plan could be looked up. pusher, when APNs is
// configured, announces each posted message on the owner's iPhones.
func (d *Dependencies) initWatches(pusher watch.ProactivePusher) {
	var gen watch.TextGenerator
	if envFlag("WATCH_RUNNER_ENABLED", true) {
		client, err := ai.NewChatClient(context.Background(), d.Config.AI, d.Logger)
		if err != nil {
			d.Logger.Warn("standing tasks will be stored but not run: no model", slog.Any("error", err))
		} else {
			gen = client
			d.watchClient = client
		}
	} else {
		d.Logger.Info("standing-task runner disabled by WATCH_RUNNER_ENABLED")
	}
	svc := watch.NewService(watch.NewPostgresRepository(d.DB.Pool), d.ChatRepo, gen, d.Logger).
		WithNotifier(watch.NewPushNotifier(pusher))
	d.WatchHandler = watch.NewHandler(svc)
	if svc.CanRun() {
		d.watchRunner = watch.NewRunner(svc, watch.NewPgLocker(d.DB.Pool), d.Logger)
	}
}

// RunWatches runs due standing tasks every minute until ctx is cancelled.
//
// Returns nil immediately when there is no runner, so the caller can start it
// unconditionally. Every replica runs the loop; a Postgres advisory lock lets
// only one of them do the work in any tick.
func (d *Dependencies) RunWatches(ctx context.Context) error {
	if d.watchRunner == nil {
		return nil
	}
	return d.watchRunner.Run(ctx)
}

// RunStopChecks renews the map's answers for trips in the coming week until
// ctx is cancelled. Returns nil immediately when it is off. Every replica
// runs the loop; an advisory lock lets one of them work in any tick.
func (d *Dependencies) RunStopChecks(ctx context.Context) error {
	if d.stopCheckRunner == nil {
		return nil
	}
	return d.stopCheckRunner.Run(ctx)
}

// RunTripBriefs sends trip-day briefs until ctx is cancelled. Returns nil
// immediately when they are off. Every replica runs the loop; an advisory
// lock lets one of them work in any tick.
func (d *Dependencies) RunTripBriefs(ctx context.Context) error {
	if d.tripBriefRunner == nil {
		return nil
	}
	return d.tripBriefRunner.Run(ctx)
}

// RunField runs the field score's background work until ctx is cancelled.
// Returns nil immediately when it is switched off. Every replica runs the
// loop; an advisory lock lets one of them work in any tick.
func (d *Dependencies) RunField(ctx context.Context) error {
	if d.fieldRunner == nil {
		return nil
	}
	return d.fieldRunner.Run(ctx)
}

// RunTripPurger removes trips deleted more than 30 days ago until ctx is
// cancelled. Returns immediately when there is no database.
func (d *Dependencies) RunTripPurger(ctx context.Context) error {
	if d.tripPurger == nil {
		return nil
	}
	return d.tripPurger.Run(ctx)
}

// geoPlacesRetry is how long to wait after a failed load of the place names.
const geoPlacesRetry = time.Minute

// RunGeoPlaces fills the town and border tables when this build carries newer
// ones, and returns once they are in. It runs beside the server because the
// first load takes seconds; until then positions have no name.
func (d *Dependencies) RunGeoPlaces(ctx context.Context) error {
	if d.DB == nil {
		return nil
	}
	places := geoplace.New(d.DB.Pool)
	for {
		start := time.Now()
		loaded, err := places.Sync(ctx)
		if err == nil {
			d.Logger.InfoContext(ctx, "place names ready", slog.Bool("loaded", loaded), slog.Duration("took", time.Since(start)))
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		d.Logger.ErrorContext(ctx, "place names not loaded; trying again", slog.Any("error", err))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(geoPlacesRetry):
		}
	}
}

// RunJournalSweeper cleans up journal photos until ctx is cancelled.
// Returns immediately when there is no database.
func (d *Dependencies) RunJournalSweeper(ctx context.Context) error {
	if d.journalSweeper == nil {
		return nil
	}
	return d.journalSweeper.Run(ctx)
}

// The recap service finds its notifier by a type assertion on the progress
// notifier; a method missing here would turn every recap push off silently.
var _ recap.Notifier = (*push.Notifier)(nil)

// RunRecaps queues, builds and announces recaps until ctx is cancelled.
// Returns nil immediately when switched off (RECAP_RUNNER_ENABLED).
func (d *Dependencies) RunRecaps(ctx context.Context) error {
	if d.recapRunner == nil {
		return nil
	}
	return d.recapRunner.Run(ctx)
}

// RunDailyPosts publishes the daily seasonal editorial post. Every replica
// runs the loop; a Postgres advisory lock elects one worker per tick.
func (d *Dependencies) RunDailyPosts(ctx context.Context) error {
	if d.dailyRunner == nil {
		return nil
	}
	return d.dailyRunner.Run(ctx)
}

// RunTelegram receives and answers Telegram messages until ctx is cancelled.
//
// Returns nil immediately when no bot is configured, so the caller can start it
// unconditionally. Also returns nil in webhook mode: Telegram refuses
// getUpdates while a webhook is registered, so a poller started alongside the
// webhook would fail every request and log an error a minute for nothing.
func (d *Dependencies) RunTelegram(ctx context.Context) error {
	if d.Messaging == nil {
		return nil
	}
	if d.Config.Messaging.UsesWebhook() {
		d.Logger.Info("telegram in webhook mode; not polling",
			slog.String("path", "/webhooks/telegram"))
		return nil
	}

	poller := telegram.NewPoller(
		d.telegramClient,
		messaging.NewRepository(d.DB.Pool),
		d.Messaging,
		d.Logger,
	)
	if d.Speech.Enabled() {
		poller = poller.WithVoice(d.Speech, d.Vocabulary, d.voiceOptions())
	}
	return poller.Run(ctx)
}

// voiceOptions are the limits the adapter holds a recording to.
func (d *Dependencies) voiceOptions() telegram.VoiceOptions {
	return telegram.VoiceOptions{
		MaxDuration:       d.Config.Voice.MaxDuration,
		MaxVideoDuration:  d.Config.Voice.MaxVideoDuration,
		MaxBytes:          d.Config.Voice.MaxBytes,
		VideoNotesEnabled: d.Config.Voice.VideoNotesEnabled,
	}
}

// byokWrapper returns the wrapper that lets a request be served by its
// caller's own provider.
//
// One router per service rather than one shared between them, because each
// builds its own provider chain and a router wraps exactly one. They keep
// separate caches; the entries are per user and closed on shutdown.
func (d *Dependencies) byokWrapper() func(generativeAI.ChatClient) generativeAI.ChatClient {
	free := d.freeChatChain()

	// Nothing to route: no stored credentials to prefer and no cheaper chain to
	// send free callers to, so the services keep the client they built.
	if d.AICredentials == nil && free == nil {
		return nil
	}

	return func(shared generativeAI.ChatClient) generativeAI.ChatClient {
		router := aicreds.NewRouter(shared, d.AICredentials, d.Logger)
		if free != nil {
			// lazyPlans, not d.SubscriptionService: that field is populated
			// after the services this wraps are constructed, so a direct
			// reference here would capture nil.
			router = router.WithFreeTier(free, lazyPlans{d: d})
		}
		return router
	}
}

// freeChatChain builds the chain that serves free-tier callers, or nil when the
// deployment has no free floor configured.
//
// Absent is a supported state: without it every caller reaches the operator's
// primary, which is how this ran before the free tier existed.
func (d *Dependencies) freeChatChain() generativeAI.ChatClient {
	free, err := ai.NewFreeChatClient(context.Background(), d.Config.AI, d.Logger)
	if err != nil {
		d.Logger.Info("no free chat chain; every caller will use the configured provider",
			slog.String("reason", err.Error()))
		return nil
	}
	return free
}

// lazyPlans reads the subscription service at call time.
//
// The chat and POI services are constructed before SubscriptionService exists,
// so the wrapper that routes by plan cannot hold it directly. Reading it per
// call also means a nil service early in startup reports an error rather than
// panicking — and the router treats an unreadable plan as free, which is the
// safe direction: serving a cheaper model beats billing somebody who may not
// be paying.
type lazyPlans struct {
	d *Dependencies
}

func (l lazyPlans) EffectivePlan(ctx context.Context, userID uuid.UUID) (string, error) {
	if l.d.SubscriptionService == nil {
		return "", errors.New("subscription service is not initialised yet")
	}
	return l.d.SubscriptionService.EffectivePlan(ctx, userID)
}

// initMFA wires the MFA service when a secret key is configured.
//
// Absence of MFA_SECRET_KEY is a supported state, not an error: it leaves login
// exactly as it was. A key that is present but the wrong size IS an error —
// booting with a broken key would let users enrol into an MFA they can never
// complete.
func (d *Dependencies) initMFA() error {
	key := d.Config.Auth.MFASecretKey
	if key == "" {
		d.Logger.Warn("MFA_SECRET_KEY not set; two-factor authentication is disabled")
		return nil
	}

	cipher, err := mfa.NewCipher([]byte(key))
	if err != nil {
		return fmt.Errorf("MFA is misconfigured: %w", err)
	}

	d.MFAService = mfa.NewService(
		mfa.NewPostgresRepository(d.DB.Pool),
		cipher,
		mfa.ParsePolicy(d.Config.Auth.MFARequiredForRole),
		d.Logger,
	)

	// Login now challenges enrolled users before issuing any token.
	d.AuthService.WithMFA(d.MFAService)

	d.Logger.Info("two-factor authentication enabled",
		"required_for_roles", d.Config.Auth.MFARequiredForRole)
	return nil
}

// initHandlers initializes all handler dependencies
func (d *Dependencies) initHandlers() error {
	d.fix = fixConfig(d.Logger)
	d.AuthHandler = handler.NewAuthHandler(d.AuthService, d.Logger)
	if d.MFAService != nil {
		d.AuthHandler.WithMFA(d.MFAService)
	}
	d.RecommendationHandler = recommendation.NewHandler(d.DB.Pool, d.Logger).WithKicker(d.TasteRefresher)
	// A finished run becomes a web push and an APNs push, each only when its
	// keys are configured. With neither, runs, the cap and in-app toasts
	// still work, and the log lines below are the only sign anything is
	// missing.
	var onRunFinish runs.FinishListener
	var webSender push.Sender
	if d.Config.Push.WebPushEnabled() {
		webSender = push.NewWebPushSender(d.Config.Push, push.NewHTTPClient())
	} else {
		d.Logger.Info("web push disabled: VAPID_PUBLIC_KEY / VAPID_PRIVATE_KEY / VAPID_SUBJECT not all set")
	}
	var apnsSender push.Sender
	if d.Config.Push.APNSEnabled() {
		sender, err := push.NewAPNSSender(d.Config.Push, push.NewHTTPClient())
		if err != nil {
			return fmt.Errorf("apns sender: %w", err)
		}
		apnsSender = sender
		d.Logger.Info("apns enabled", slog.String("key_id", d.Config.Push.APNSKeyID), slog.Any("topics", d.Config.Push.APNSTopics))
	} else {
		d.Logger.Info("apns disabled: APNS_KEY_ID / APNS_TEAM_ID / APNS_KEY_P8 not all set")
	}
	// The same notifier announces a standing task's message on iPhones
	// (APNs only); with APNs off, that message is only in the thread.
	var watchPusher watch.ProactivePusher
	// Friend requests and new friends go to every platform that is on.
	var socialNotifier socialdomain.Notifier
	// Badges and leaderboard passes go the same way, gated by their own switch.
	var progressNotifier gamification.Notifier
	var achievementNotifier achievements.Notifier
	var cheerNotifier socialdomain.CheerNotifier
	// A shared trip's suggestions and applied changes, gated on trip updates.
	var tripNotifier tripaction.TripNotifier
	// New comments on a shared trip, gated on friend activity.
	var commentNotifier trip.CommentNotifier
	if webSender != nil || apnsSender != nil {
		notifier := push.NewNotifier(d.RunStore, d.UserRepo, d.PushDevices, webSender, d.Logger).WithSender(push.PlatformAPNS, apnsSender)
		onRunFinish = notifier.OnRunFinished
		socialNotifier = notifier
		d.briefSender = notifier
		progressNotifier = notifier
		achievementNotifier = notifier
		cheerNotifier = notifier
		tripNotifier = notifier
		commentNotifier = notifier
		if apnsSender != nil {
			watchPusher = notifier
		}
	}
	d.ChatHandler = chathandler.NewChatHandler(d.ChatService, d.Logger, d.RecommendationHandler).
		WithRuns(d.RunStore, onRunFinish).
		WithTasteScorer(d.TasteMatch)
	d.initWatches(watchPusher)
	d.ProfileHandler = profilehandler.NewProfileHandler(d.ProfileSvc)
	d.DiscoverHandler = discoverdomain.NewHandler(d.DiscoverSvc, d.Logger)
	if gen, ok := d.ChatService.(gastronomydomain.Generator); ok {
		d.GastronomyHandler = gastronomydomain.NewHandler(gen, d.Logger)
	}
	d.ItineraryHandler = itineraryhandler.NewItineraryHandler(d.ListSvc, d.ChatService, d.Logger).
		WithItineraries(d.POIRepo).
		WithTrips(d.tripTracking, d.Config.BookmarkShimMode)
	if r, ok := d.ChatService.(itineraryhandler.BookmarkRebuilder); ok {
		d.ItineraryHandler.WithRebuilder(r)
	}
	d.ListHandler = itineraryhandler.NewListHandler(d.ListSvc, d.Logger)
	d.StatisticsHandler = statistics.NewHandler(d.StatisticsSvc, d.Logger)
	d.RecentsHandler = recents.NewHandler(d.RecentsSvc, d.Logger)
	// Memory: the learned profile, the evidence behind it, and the ability to
	// remove either. Forgetting rebuilds the derived vector and traits from the
	// signals that survive, so a deletion cannot leave the rest inconsistent.
	memorySvc := memory.NewService(d.DB.Pool, preference.NewReranker(d.DB.Pool, d.PreferenceVectors, d.Logger).RecomputeUser)
	d.MemoryHandler = memory.NewHandler(
		memorySvc,
		d.Logger,
	)

	d.UserHandler = userhandler.NewUserHandler(d.UserSvc).WithPush(d.PushDevices, d.Config.Push)
	// The self-service export previously returned the profile alone, while the
	// account also held trips, lists, favorites, itineraries, travel history,
	// chat sessions and the learned taste profile.
	d.UserHandler.SetExporter(userdata.NewExporter(d.DB.Pool, d.Logger))
	d.InterestHandler = interesthandler.NewInterestHandler(d.InterestSvc)
	d.TagsHandler = tagshandler.NewTagsHandler(d.TagsSvc)
	d.FavoritesHandler = favorites.NewHandler(d.FavoritesRepo, d.Logger, d.SubscriptionService, d.PreferenceRecorder, d.ListRepo).
		WithPlaces(d.POIRepo).
		WithTaste(d.TasteMatch)
	// The setup writer is handed the endpoint and tool names as data because
	// internal/mcp imports apikey; this is the one place that can see both.
	// The tool lists come from the table that decides scopes, so the prompt's
	// "do not call these" cannot drift from what the server enforces.
	d.APIKeyHandler = apikey.NewHandler(d.APIKeyService, d.Logger).WithSetup(
		apikey.NewSetupWriter(
			d.Config.Server.BaseURL, locimcp.Path,
			locimcp.ReadOnlyToolNames(), locimcp.MutatingToolNames(), locimcp.GeneratingToolNames(),
		),
	)
	d.AICredentialsHandler = aicreds.NewHandler(d.AICredentials, d.Logger)
	d.MessagingHandler = messaging.NewHandler(d.Messaging, d.Logger)
	d.IntegrationsHandler = integrations.NewHandler(d.Integrations, d.Logger)
	d.ExportHandler = export.NewHandler(d.Logger)
	// Share links must land on a page: the web app's origin (FRONTEND_URL, the
	// same one the auth emails use), not the API's own BASE_URL.
	d.ShareHandler = share.NewHandler(shareOrigin(d.Config.Server.BaseURL), d.ShareRepo)
	d.TripHandler = trip.NewHandler(d.TripRepo, d.Config.Server.BaseURL, d.PreferenceRecorder, d.SubscriptionService).
		WithPlaces(d.POIRepo).
		WithSessionTrips(trip.NewSessionTrips(d.DB.Pool, d.Logger)).
		WithTracking(d.tripTracking)
	// One shared cache for every third-party payload, backed by the app's
	// TieredStore — in memory, mirrored to Redis when REDIS_URL is set. The
	// adapters previously each kept a private map, which died with the process
	// and was per-replica. "Fix my day"'s hourly forecast uses it too.
	signalCache := localcontext.NewSignalCacheFromEnv(d.AppCache, d.Logger)
	// Trip progress (TRIP_PROGRESS_ENABLED), read once for the achievements,
	// the gamification RPCs and the entitlement flag below.
	tripProgress := d.Config.Social.TripProgressEnabled
	if d.DB != nil {
		d.tripPurger = trip.NewPurger(d.DB.Pool, pglock.New(d.DB.Pool, trip.PurgerLockKey), d.Logger)
		d.TripHandler = d.TripHandler.WithChecklist(trip.NewChecklistRepository(d.DB.Pool))
		// Every stop with a poi_id shows the POI's first stored picture, so a
		// trip claimed from a City Pack keeps the photos the pack showed.
		d.TripHandler = d.TripHandler.WithStopImages(trip.NewStopImageStore(d.DB.Pool))
		// One planner: the stop checks, and the hours "Fix my day" holds.
		checks := d.newStopChecks()
		if checks != nil {
			d.TripHandler = d.TripHandler.WithStopChecks(checks)
			if d.tripSaves != nil {
				d.tripSaves.OnSave(d.TripHandler.WarmStopChecks)
			}
			// PLACE_CHECK_REFRESH (default off) renews the map's answers for
			// trips in the coming week, so a trip not opened for a month is
			// not read on its first morning with answers that have aged out.
			// PLACE_CHECK_REFRESH_DAILY (default 200) is its own ceiling of
			// visits to the map per UTC day, below PLACE_CHECK_DAILY_BUDGET,
			// which it also draws on: a backlog cannot spend what a reader
			// waiting on a stamp needs.
			if envFlag("PLACE_CHECK_REFRESH", false) {
				d.stopCheckRunner = trip.NewStopCheckRunner(d.TripHandler, checks, trip.NewUpcomingTrips(d.DB.Pool),
					pglock.New(d.DB.Pool, trip.StopCheckRunnerLockKey), envInt("PLACE_CHECK_REFRESH_DAILY", 200), d.Logger)
			}
		}
		// The friends layer, and trip sharing on top of it: one service is
		// both SocialService and the graph trip visibility is checked against.
		socialSvc := socialdomain.NewService(socialdomain.NewRepository(d.DB.Pool), socialNotifier, d.Logger)
		d.SocialHandler = socialdomain.NewHandler(socialSvc, d.Logger)
		// Every new account gets an invite code, and remembers whose link
		// brought it here.
		d.signups = socialSvc
		d.AuthHandler = d.AuthHandler.WithSignupHook(socialSvc)
		sharingRepo, membersRepo := trip.NewSharingRepository(d.DB.Pool, d.Logger), trip.NewMembersRepository(d.DB.Pool, d.Logger)
		d.TripHandler = d.TripHandler.WithSharing(sharingRepo, socialSvc).WithMembers(membersRepo, socialSvc)
		// Trip comments, moderated by ADMIN_EMAILS plus the single ADMIN_EMAIL.
		d.TripHandler = d.TripHandler.WithComments(trip.NewCommentsRepository(d.DB.Pool), commentNotifier,
			append([]string{d.Config.Auth.AdminEmail}, d.Config.Auth.AdminEmails...)...)
		// The following feed: new cities, finished and shared trips and the
		// day's best achievement, read by the people who follow you.
		var feed *socialdomain.Feed
		if d.Config.Social.FeedEnabled {
			feed = socialdomain.NewFeed(socialdomain.NewFeedRepository(d.DB.Pool), socialdomain.NewRepository(d.DB.Pool), cheerNotifier, d.Logger)
			d.SocialHandler = d.SocialHandler.WithFeed(feed)
			d.TripHandler = d.TripHandler.WithFeed(feed)
		}
		// Rankings are friends-only, checked against the same graph.
		d.rankings = ranking.NewService(ranking.NewRepository(d.DB.Pool), socialSvc, d.PreferenceRecorder, d.TasteRefresher, d.Logger)
		d.RankingHandler = ranking.NewHandler(d.rankings, d.Logger)
		// The field score rides on the friends graph for its friends board. It
		// has no source of neighborhoods, so none are looked up; those already
		// stored still count.
		overallRanks, err := gamification.ParseThresholds(d.Config.Social.FieldRanksOverall, gamification.DefaultOverallThresholds)
		if err != nil {
			d.Logger.Warn("FIELD_RANK_THRESHOLDS_OVERALL ignored", slog.Any("error", err))
		}
		cityRanks, err := gamification.ParseThresholds(d.Config.Social.FieldRanksCity, gamification.DefaultCityThresholds)
		if err != nil {
			d.Logger.Warn("FIELD_RANK_THRESHOLDS_CITY ignored", slog.Any("error", err))
		}
		d.gamification = gamification.NewService(
			gamification.NewRepository(d.DB.Pool), socialSvc, progressNotifier, d.Logger,
			d.Config.Social.GamificationEnabled,
		).WithRanks(overallRanks, cityRanks).
			WithPlans(d.SubscriptionService)
		// Achievements are judged after every award and listed through the
		// gamification service; a private account's are its followers' only.
		d.achievements = achievements.NewService(
			achievements.NewRepository(d.DB.Pool), achievementNotifier, socialSvc, d.Logger,
			d.Config.Social.GamificationEnabled && d.Config.Social.AchievementsEnabled,
		).WithCityRanks(cityRanks).WithTripProgress(tripProgress)
		d.gamification = d.gamification.WithAchievements(d.achievements)
		d.SocialHandler = d.SocialHandler.WithShowcase(d.achievements)
		if feed != nil {
			d.gamification = d.gamification.WithFeed(feed)
			d.achievements = d.achievements.WithFeed(feed)
		}
		d.GamificationHandler = gamification.NewHandler(d.gamification, d.Logger).WithTripProgress(tripProgress)
		if d.Config.Social.GamificationEnabled && d.Config.Social.FieldRunnerEnabled {
			d.fieldRunner = gamification.NewRunner(d.gamification, pglock.New(d.DB.Pool, gamification.RunnerLockKey), d.Logger)
		}
		d.FavoritesHandler = d.FavoritesHandler.WithScorer(d.gamification)
		// Dates, stays and flights. The service is kept for the chat agent,
		// which edits a trip's plan through the same rules as the editor.
		d.TripService = trip.NewService(d.TripRepo, trip.NewPlanRepository(d.DB.Pool, d.Logger), d.flightLinks)
		d.TripHandler = d.TripHandler.WithPlan(d.TripService).WithAirports(d.flightAirports)
		// What is near a stay, and the walk from it. Both optional: without
		// the map the answer has no stops, without the router no routed walks.
		stayMap := newStayMap(d.AppCache, d.Logger)
		{
			var around trip.StaySurroundings
			if stayMap != nil {
				around = stayMap
			}
			d.TripHandler = d.TripHandler.WithStayTransport(around,
				newPedestrianRouter(d.AppCache, d.Logger, envInt("TRANSIT_ORS_DAILY_BUDGET", 150)))
		}
		// Boards moderators are ADMIN_EMAILS plus the single ADMIN_EMAIL.
		boardAdmins := append([]string{d.Config.Auth.AdminEmail}, d.Config.Auth.AdminEmails...)
		boardsSvc := boardsdomain.NewService(boardsdomain.NewRepository(d.DB.Pool), boardAdmins, boardsdomain.DefaultLimits)
		d.BoardsHandler = boardsdomain.NewHandler(boardsSvc, socialSvc, d.Logger)
		if chatImpl, ok := d.ChatService.(*chatservice.ServiceImpl); ok {
			d.dailyRunner = boardsdomain.NewDailyRunner(
				boardsdomain.NewRepository(d.DB.Pool),
				pglock.New(d.DB.Pool, boardsdomain.DailyRunnerLockKey),
				chatImpl.ActionLLM(),
				boardsdomain.NewDailyPopularity(d.DB.Pool),
				d.Logger,
			)
		}
		// The chat agent's write path: trip-bound turns propose changes, and
		// ApplyTripAction makes the one the traveller confirms.
		// Planning together: a trip's members see the same proposals, suggest
		// stop edits, react, and the owner applies.
		var assistantProposals assistant.TripProposer
		var assistantEdits assistant.TripEditor
		var assistantFixes assistant.TripFixer
		if chatImpl, ok := d.ChatService.(*chatservice.ServiceImpl); ok {
			// A follow-up in a session that already has a trip keeps it
			// rather than saving another.
			chatImpl.SetSessionTrips(trip.NewSessionTrips(d.DB.Pool, d.Logger))
			store := tripaction.NewStore(d.DB.Pool)
			// PLACE_CHECK_FIXES (default off): a stop whose place is shut
			// all day is offered a move to a day it is open, as a card the
			// owner applies. It rests on the map's hours for a matched
			// place, so it stays off until the matches have been read on
			// real plans, and does nothing without PLACE_CHECK_ENABLED.
			var checkerOffers tripaction.CheckerStore
			if envFlag("PLACE_CHECK_FIXES", false) {
				checkerOffers = store
			}
			tripActions := tripaction.NewService(tripaction.Deps{
				LLM:     chatImpl.ActionLLM(),
				Checker: checkerOffers,
				Meter: tripaction.NewMeter(d.DB.Pool, d.SubscriptionService, tripaction.MeterLimits{
					EditFree:   envCap("TRIP_EDIT_DAILY_LIMIT_FREE", 20),
					EditPro:    envCap("TRIP_EDIT_DAILY_LIMIT_PRO", 100),
					ReplanFree: envCap("TRIP_REPLAN_DAILY_LIMIT_FREE", 3),
					ReplanPro:  envCap("TRIP_REPLAN_DAILY_LIMIT_PRO", 15),
				}, d.Logger),
				EditLog:      tripaction.NewEditLog(d.DB.Pool),
				Store:        store,
				Board:        store,
				Members:      trip.NewMemberAccess(sharingRepo, membersRepo, socialSvc),
				Notify:       tripNotifier,
				Analytics:    d.Analytics,
				Trips:        d.TripRepo,
				Owned:        d.TripRepo,
				SessionTrips: trip.NewSessionTrips(d.DB.Pool, d.Logger),
				Plans:        d.TripService,
				Hotels:       d.POISvc,
				Spots:        d.POISvc,
				Finder:       d.POISvc,
				Places:       newForwardGeocoder(d.AppCache),
				Regen:        chatImpl,
				Sessions:     d.ChatRepo,
				Logger:       d.Logger,
				// "Fix my day", off unless FIX_MY_DAY_ENABLED (fixday_wiring.go).
				// The forecast is asked for the city centre, and only where
				// the weather licence allows (nil on OpenWeather without
				// OPENMETEO_API_KEY); hours come only from stored checks (nil
				// with PLACE_CHECK_ENABLED off).
				Fix:      d.fix,
				FixStore: tripaction.NewFixStore(d.DB.Pool),
				Hourly: newFixForecast(func(baseURL, apiKey string) *localcontext.OpenMeteoAdapter {
					return localcontext.NewOpenMeteoAdapter(baseURL, apiKey, signalCache)
				}, d.Logger),
				Hours:       heldHours(checks),
				PlaceInfo:   d.POIRepo,
				DayFinisher: newDayFinisher(d.gamification),
			})
			d.tripActions = tripActions
			chatImpl.SetTripEditor(tripActions)
			// "Fix my day": the chips (FixDay) and a typed fix in chat. With
			// FIX_MY_DAY_ENABLED off FixDay answers Unimplemented and no
			// turn is routed to a fix.
			d.TripHandler = d.TripHandler.WithDayFixer(tripActions, tripaction.LimitConnectError)
			chatImpl.SetTripFixer(tripActions)
			// Clients that render trip_edit and trip_pick get their turns
			// routed, once the flags say so.
			chatImpl.SetTripRouter(tripActions)
			// A session follow-up that regenerates offers its new plan to a
			// kept trip as a replace_plan card, instead of leaving it stale.
			chatImpl.SetPlanReplacer(tripActions)
			// Only a draft nothing but the chat ever wrote is refreshed
			// without asking.
			chatImpl.SetTripProvenance(trip.NewProvenance(d.DB.Pool, d.Logger))
			chatImpl.SetTripEdit(chatservice.TripEditConfig{
				Routing:          envFlag("TRIP_EDIT_ROUTING_ENABLED", false),
				AutoApply:        envFlag("TRIP_EDIT_AUTO_APPLY_ENABLED", false),
				SessionFollowUps: envFlag("SESSION_FOLLOWUP_EDITS_ENABLED", false),
			})
			// Pasted hotel links, in both chats. Off unless switched on.
			if cmp := d.newHotelCompare(stayMap); cmp != nil {
				d.hotelCompare, d.stayChoices = cmp, tripActions
				chatImpl.SetHotelCompare(cmp, tripActions)
			}
			d.ChatHandler = d.ChatHandler.WithTripActions(tripActions).WithTripProposals(tripActions).
				// Read at call time: d.TripHandler gains options after this.
				WithTripPresenter(func(ctx context.Context, viewer uuid.UUID, t *trip.Trip) *tripv1.TripDraft {
					return d.TripHandler.PresentTrip(ctx, viewer, t)
				})
			if checkerOffers != nil {
				d.TripHandler = d.TripHandler.WithStopFixes(tripActions)
				d.Logger.Info("stop checks: offering moves for shut stops")
			}
			assistantProposals, assistantEdits, assistantFixes = tripActions, tripActions, tripActions
			// Telegram gets the same proposals as buttons. The bridge was built
			// earlier (initMessaging); WithTripPlanner attaches to it in place.
			if d.Messaging != nil {
				d.Messaging.WithTripPlanner(tripcards.New(d.ChatService, trip.NewSessionTrips(d.DB.Pool, d.Logger), tripActions, d.Logger))
			}
		}
		if err := d.initAssistant(trip.NewMemberAccess(sharingRepo, membersRepo, socialSvc), socialdomain.NewRepository(d.DB.Pool), memorySvc, assistantProposals, assistantEdits, assistantFixes); err != nil {
			return fmt.Errorf("assistant: %w", err)
		}
	}
	if d.AssistantHandler == nil {
		// Always registered, so a client gets a clean Unimplemented when it is off.
		d.AssistantHandler = assistant.NewHandler(nil, d.Logger)
	}
	if d.DB != nil && d.TripRepo != nil {
		d.CalendarHandler = calendar.NewHandler(
			d.TripRepo,
			calendar.NewStore(d.DB.Pool),
			d.Config.Server.BaseURL,
		).WithOAuth(calendar.LoadOAuthConfigFromEnv()).WithSealer(d.sealer).WithPlans(d.SubscriptionService)
	}
	d.TravelHistoryHandler = travelhistory.NewHandler(d.TravelHistoryRepo, d.Logger).
		WithTaste(d.PreferenceRecorder, d.TasteRefresher)
	if d.gamification != nil {
		d.TravelHistoryHandler = d.TravelHistoryHandler.WithScorer(d.gamification)
		// A stop marked done is a visit to its place, with the taste signal
		// RecordVisit leaves. It goes in here, after the points service is
		// built, because travel history is what scores through that service.
		d.gamification.WithStopVisits(
			travelhistory.NewStopVisits(d.TravelHistoryRepo, d.Logger).
				WithTaste(d.PreferenceRecorder, d.TasteRefresher),
		)
	}
	if d.rankings != nil {
		d.TravelHistoryHandler = d.TravelHistoryHandler.WithRankings(d.rankings)
	}

	// Trip recaps. Share links land on the web app, like trip shares. The
	// push goes through the same notifier as badges, when push is on.
	if d.DB != nil {
		var recapNotifier recap.Notifier
		if n, ok := progressNotifier.(recap.Notifier); ok {
			recapNotifier = n
		}
		recapCityRanks, err := gamification.ParseThresholds(d.Config.Social.FieldRanksCity, gamification.DefaultCityThresholds)
		if err != nil {
			recapCityRanks = gamification.DefaultCityThresholds
		}
		yearAccess, err := recap.ParseYearAccess(d.Config.Social.RecapYearUnlockDate, d.Config.Social.RecapYearAllowlist)
		if err != nil {
			// A typo in a testing override must not open the year to everyone
			// early: fall back to 1 December.
			d.Logger.Warn("ignoring year in review overrides", slog.Any("error", err))
			yearAccess = recap.YearAccess{}
		}
		recapSvc := recap.NewService(recap.NewRepository(d.DB.Pool), shareOrigin(d.Config.Server.BaseURL), recapNotifier, d.Logger).
			WithBuilder(&recap.Builder{CityRanks: recapCityRanks}).
			WithYearAccess(yearAccess)
		d.RecapHandler = recap.NewHandler(recapSvc, d.Logger)
		d.RecapImages = recap.NewImageHandler(recapSvc, d.Logger)
		if d.Config.Social.RecapRunnerEnabled {
			d.recapRunner = recap.NewRunner(recapSvc, pglock.New(d.DB.Pool, recap.RunnerLockKey), d.Logger)
		}
	}

	// Trip journal. Photos need object storage (STORAGE_*); without it the
	// journal still serves notes and visits and says photos are off. The
	// signer goes in as an untyped nil when off: a nil *storage.S3 inside the
	// interface would read as "on".
	if d.DB != nil {
		var signer storage.Signer
		s3, err := storage.NewS3(d.Config.Storage)
		switch {
		case err != nil:
			d.Logger.Error("journal photo storage unavailable", slog.Any("error", err))
		case s3 != nil:
			signer = s3
		}
		journalRepo := journal.NewRepository(d.DB.Pool)
		d.JournalHandler = journal.NewHandler(journal.NewService(journalRepo, signer, d.Logger), d.Logger)
		d.journalSweeper = journal.NewSweeper(journalRepo, signer, pglock.New(d.DB.Pool, journal.SweeperLockKey), d.Logger)
	}

	// City Packs. The catalog serves whether or not Stripe is configured; an
	// empty STRIPE_PRICE_ID_CITY_PACK leaves checkout refusing rather than
	// charging an amount nobody set.
	bundleRepo := bundle.NewRepository(d.DB.Pool, d.Logger)
	bundleSvc := bundle.NewService(
		bundleRepo,
		trip.TxWriter{},
		bundle.NewCheckoutAdapter(d.PaymentService),
		bundle.NewUserEmailLookup(d.UserRepo),
		bundle.Config{
			PriceID:    d.Config.Stripe.PriceIDCityPack,
			PriceCents: d.Config.Stripe.CityPackPriceCents,
			Currency:   d.Config.Stripe.CityPackCurrency,
		},
		d.Logger,
	)
	d.BundleHandler = bundle.NewHandler(bundleSvc, d.Logger)
	// The webhook grants packs through this. Registered after construction
	// because the fulfiller is built from the payment service it reports to.
	if d.PaymentService != nil {
		d.PaymentService.SetPurchaseFulfiller(bundleSvc)
	}

	// A confirmed visit becomes a travel-history row. Best-effort: the recorder
	// swallows its own failures so recording an event never fails because a
	// derived row could not be written.
	if d.RecommendationHandler != nil {
		d.RecommendationHandler = d.RecommendationHandler.WithTravelHistory(
			travelhistory.NewRecorder(d.TravelHistoryRepo, d.Logger),
		)
	}
	// Give statistics the real visited-city count. Until this line, that field
	// returned hotels+restaurants and was marked "// Placeholder".
	if d.StatisticsHandler != nil {
		d.StatisticsHandler = d.StatisticsHandler.WithVisitedCities(d.TravelHistoryRepo)
	}
	// SuggestPacking is wired below, once the weather adapter exists — a packing
	// list is only worth generating if it knows the forecast.
	d.POIHandler = poihandler.NewPOIHandler(d.POISvc).WithTasteScorer(d.TasteMatch)
	d.CustomAuthHandler = customauthhandler.NewCustomAuthHandler(d.OAuthService, d.IDTokenVerifier, d.PhoneService, d.AuthService).
		WithSignupHook(d.signups)
	if d.DB != nil {
		// Verified phone and Facebook links, which friends are found by.
		d.CustomAuthHandler = d.CustomAuthHandler.WithAccountLinks(customauthservice.NewAccountLinks(d.DB.Pool))
	}
	// Moderators of reported reviews: ADMIN_EMAILS plus the single ADMIN_EMAIL,
	// the same people who moderate trip comments and boards, plus any token
	// with role "admin" (see reviewdomain.Handler.WithAdmins).
	d.ReviewHandler = reviewdomain.NewHandler(d.ReviewSvc, d.Logger).
		WithAdmins(append([]string{d.Config.Auth.AdminEmail}, d.Config.Auth.AdminEmails...)...)
	d.EntitlementHandler = entitlement.NewHandler(d.SubscriptionService, d.ListRepo, d.FavoritesRepo).WithFixMyDay(fixMyDayOn(d.fix, d.tripActions)).WithTripProgress(tripProgressOn(tripProgress, d.GamificationHandler))
	d.PlaceIntelligenceHandler = placeintel.NewHandler(d.DB.Pool, d.Logger).
		WithCityResolver(placeCityResolverAdapter{resolver: d.CityResolver}).
		WithPOIUpserter(placePOIUpserterAdapter{repo: d.POIRepo})
	if d.gamification != nil {
		d.PlaceIntelligenceHandler = d.PlaceIntelligenceHandler.WithScorer(d.gamification)
	}
	// Places from a shared link: fetched through safefetch (never into the
	// cluster), extracted by chat's model chain, matched only to places Loci
	// already has (never generated: a stranger's page must not add rows).
	if chatImpl, ok := d.ChatService.(*chatservice.ServiceImpl); ok {
		d.PlaceIntelligenceHandler = d.PlaceIntelligenceHandler.WithLinkImport(linkimport.NewService(
			safefetch.New(safefetch.Options{}),
			chatImpl.ActionLLM(),
			linkimport.POIResolver{
				FindCity: linkimport.FindCity(d.DB.Pool),
				ByName:   linkimport.ByName(d.DB.Pool),
				Semantic: d.POISvc.SearchPOIsSemanticByCity,
			},
			d.Logger,
		))
	}

	// Local context (weather now; booking/transport stubbed). Open-Meteo is the
	// keyless default, so a deployment that configures nothing still gets real
	// forecasts; see localcontext.NewWeatherAdapterFromEnv for the
	// WEATHER_PROVIDER contract and the OpenWeather back-compat rule.
	//
	// This single adapter feeds three consumers below — the local-context
	// handler, the trip handler's packing suggester and the compare service —
	// so whichever provider is chosen here decides whether the forecast is real
	// everywhere at once. It shares signalCache, built above.
	weather, weatherEst := localcontext.NewWeatherAdapterFromEnv(d.Logger, signalCache)
	// WithScoring lights up GetGoScore ("should I go this weekend?"). Without it
	// the handler still serves weather; with it the score can resolve a city by
	// name and factor in how much there is to do there.
	// Live alert sources (holidays, hazards, air quality). Nil when
	// SIGNALS_ENABLED=false, which every consumer treats as "no alerts" rather
	// than as an error.
	signals := localcontext.NewGathererFromEnv(d.Logger, signalCache, geoplace.New(d.DB.Pool))

	// Exchange rates and the fuel assumptions behind a drive-cost estimate.
	// Shares the signals HTTP client so the same outbound rate limit and
	// metrics cover it.
	fxAdapter, fxBase, litresPer100Km, pricePerLitre := localcontext.NewFXFromEnv(localcontext.NewSignalsHTTPClient(), signalCache)

	// The desk's breaking-news strip. Nil without FEEDS_BASE_URL, which the
	// handler answers as "disabled".
	newsTicker := localcontext.NewNewsTickerFromEnv(d.Logger, signalCache,
		newsHomeAdapter{users: d.UserRepo},
		newsNextTripAdapter{trips: d.TripRepo, cities: d.CityResolver},
		newsVisitedAdapter{history: d.TravelHistoryRepo},
		localcontext.NewPostgresNewsTickerPrefs(d.DB.Pool),
	)

	// Trip-day briefs: the morning brief and the weather turn, for travellers
	// who turned trip reminders on. A stub forecast is left out rather than
	// presented as the day's weather.
	if envFlag("TRIP_BRIEF_ENABLED", false) && d.briefSender != nil {
		briefWeather := weather
		if weatherEst {
			briefWeather = nil
		}
		// TRIP_BRIEF_FIX_LINKS_ENABLED (default off) deep-links a brief into
		// the "Fix my day" chips.
		d.tripBriefRunner = tripbrief.NewRunner(tripbrief.NewRepository(d.DB.Pool), briefWeather, signals, d.briefSender,
			pglock.New(d.DB.Pool, tripbrief.RunnerLockKey), d.Logger).
			WithFixLinks(envFlag("TRIP_BRIEF_FIX_LINKS_ENABLED", false))
	}

	d.LocalContextHandler = localcontext.
		NewHandler(weather, weatherEst, d.Logger).
		WithScoring(d.CityResolver, d.POISvc).
		WithSignals(signals).
		WithFX(fxAdapter, fxBase, litresPer100Km, pricePerLitre, signals.CountryResolver()).
		WithNewsTicker(newsTicker).
		WithPlaces(signals.PlaceResolver())

	// The place hero (GetPlaceBrief), behind PLACE_HERO_ENABLED (default off).
	// Off, WithPlaceHero is never called and the RPC answers Unimplemented.
	// WeatherKit is asked first when its credentials are set; the forecast
	// adapter above is the fallback either way.
	if envFlag("PLACE_HERO_ENABLED", false) {
		// An untyped nil when WeatherKit is off, as the journal's signer is: a
		// nil *WeatherKit inside the interface would read as "on".
		var conditions localcontext.ConditionsProvider
		if wk := d.Config.WeatherKit; wk.Enabled() {
			k, err := localcontext.NewWeatherKit(localcontext.WeatherKitOptions{
				TeamID:        wk.TeamID,
				ServiceID:     wk.ServiceID,
				KeyID:         wk.KeyID,
				PrivateKeyPEM: wk.PrivateKey,
				DailyBudget:   wk.DailyBudget,
			}, signalCache, d.Logger)
			if err != nil {
				d.Logger.Error("weatherkit unavailable; the place hero uses the fallback forecast", slog.String("error", err.Error()))
			} else {
				conditions = k
			}
		} else {
			d.Logger.Info("weatherkit not configured; the place hero uses the fallback forecast")
		}
		cities := localcontext.NewPlaceCityResolver(cityrepo.NewCityRepository(d.DB.Pool, d.Logger),
			newForwardGeocoder(d.AppCache), d.CityResolver, d.Logger)
		// Photos are on only when the public base URL is set. An untyped nil
		// otherwise, for the same reason as conditions above.
		var photos localcontext.CityPhotoSource
		if d.Config.CityPhoto.PublicBaseURL != "" {
			photos = cityphoto.NewRepository(d.DB.Pool)
		}
		d.LocalContextHandler = d.LocalContextHandler.WithPlaceHero(localcontext.PlaceHero{
			Cities: cities, Conditions: conditions, Photos: photos,
			// The concrete repository: d.POIRepo is the interface, which has no
			// highlights method.
			Highlights: poirepo.NewRepository(d.DB.Pool, d.Logger),
		})
	}

	// Give the trip handler the same forecast source, so a packing list can be
	// derived from the trip's actual weather rather than generic advice.
	if d.TripHandler != nil {
		d.TripHandler = d.TripHandler.WithPacking(weather, weatherEst).WithLogger(d.Logger).
			WithAnalytics(d.Analytics)
	}

	bookingDL := localcontext.NewBookingComDeepLinkFromEnv()
	diningDL := localcontext.NewOpenTableDeepLinkFromEnv()
	uberDL := localcontext.NewUberDeepLinkFromEnv()
	transport := localcontext.StubTransportWithDrive{
		Fallback: localcontext.StubTransport{},
		Uber:     uberDL,
	}
	compareSvc := compare.NewService(
		d.CityResolver,
		d.POISvc,
		weather,
		weatherEst,
		transport,
		bookingDL,
		diningDL,
		d.SubscriptionService,
		d.Logger,
	).WithSignals(signals)
	// Filling in a city that has no places costs an LLM call, so it has its own
	// switch, independent of the geocoding that creates such cities.
	if envFlag("COMPARE_DISCOVERY_ENABLED", true) {
		compareSvc = compareSvc.WithDiscovery(d.POISvc)
	}
	d.CompareHandler = compare.NewHandler(compareSvc)
	d.PricingHandler = pricing.NewHandler(newHotelRates(d.AppCache, d.Logger), d.Logger)
	d.Logger.Info("handlers initialized")
	return nil
}

// Cleanup closes all resources
func (d *Dependencies) Cleanup() {
	// Before the pool closes: pending refreshes run now rather than being lost.
	d.TasteRefresher.Close()
	if d.watchClient != nil {
		if err := d.watchClient.Close(); err != nil {
			d.Logger.Warn("failed to close standing-task model client", slog.Any("error", err))
		}
	}
	if closer, ok := d.ChatService.(interface{ Close() }); ok {
		closer.Close()
	}
	if d.AppCache != nil {
		if err := d.AppCache.Close(); err != nil {
			d.Logger.Warn("failed to close cache", slog.Any("error", err))
		}
	}
	if d.DB != nil {
		d.DB.Close()
	}
	// Flush queued product events before the process exits, or the last
	// session's worth of them is lost on every deploy.
	if err := d.Analytics.Close(); err != nil {
		d.Logger.Warn("failed to flush product analytics", slog.Any("error", err))
	}
	d.Logger.Info("cleanup completed")
}

// newForwardGeocoder builds the forward geocoder city resolution falls back on.
//
// Returns nil when disabled, which the resolver supports and treats as
// database-only lookup — the behaviour before there was a geocoder at all.
//
//	GEOCODER_ENABLED=false        disable geocoding entirely
//	OPENMETEO_GEOCODING_BASE_URL  override the endpoint (self-host or test)
//	OPENMETEO_API_KEY             the existing key, shared with air quality
//
// It shares the signals HTTP client so this new host sits under the same
// outbound rate limit and reports the same external-request metrics as every
// other provider.
// newPlaceAccessibility builds the open accessibility-data source, or nil when
// ACCESSIBILITY_CLOUD_TOKEN is unset. It shares the signals client: that
// client's per-host limiter is what keeps us inside free APIs' policies.
//
//	ACCESSIBILITY_CLOUD_TOKEN     app token from accessibility.cloud (enables it)
//	ACCESSIBILITY_CLOUD_BASE_URL  override the host (tests, self-hosting)
func newPlaceAccessibility(cache cachestore.Store) accessibility.PlaceAccessibilitySource {
	token := strings.TrimSpace(os.Getenv("ACCESSIBILITY_CLOUD_TOKEN"))
	if token == "" {
		return nil
	}
	return accessibility.NewAccessibilityCloud(
		os.Getenv("ACCESSIBILITY_CLOUD_BASE_URL"), token, localcontext.NewSignalsHTTPClient(), cache)
}

// newFlightLinks loads the embedded airport dataset and builds the flight
// link builder every flight surface shares.
//
//	FLIGHTS_LINK_TEMPLATE_SKYSCANNER  affiliate wrapper for Skyscanner links,
//	                                  https and containing {url}; unset in
//	                                  phase 1 (links stay plain)
//
// A dataset that fails to load leaves airport search empty and links on
// names only (Google Flights), rather than failing boot.
func newFlightLinks(logger *slog.Logger) (*flights.Airports, flights.DeepLinks) {
	airports, err := flights.LoadAirports()
	if err != nil {
		logger.Error("airport dataset failed to load; flight search falls back to names", slog.Any("error", err))
		return nil, flights.NewDeepLinks(nil, os.Getenv("FLIGHTS_LINK_TEMPLATE_SKYSCANNER"), logger)
	}
	return airports, flights.NewDeepLinks(airports, os.Getenv("FLIGHTS_LINK_TEMPLATE_SKYSCANNER"), logger)
}

// newHotelRates builds the live hotel-rate provider, or nil when
// LITEAPI_API_KEY is unset; every hotel then shows "no live price".
//
//	LITEAPI_API_KEY            LiteAPI key, sandbox or live (enables it)
//	LITEAPI_BASE_URL           override the host (tests)
//	LITEAPI_WHITELABEL_URL     booking site the "check availability" links open
//	LITEAPI_MARGIN             markup in percent (default: the account's)
//	LITEAPI_GUEST_NATIONALITY  ISO-2 code rates are quoted for (default US)
//
// Its own client: the rates call is slow (the provider fans out to
// suppliers) and must not hold the signals client's per-host budget.
func newHotelRates(cache cachestore.Store, logger *slog.Logger) hotelrates.Provider {
	key := strings.TrimSpace(os.Getenv("LITEAPI_API_KEY"))
	if key == "" {
		return nil
	}
	var margin *float64
	if raw := strings.TrimSpace(os.Getenv("LITEAPI_MARGIN")); raw != "" {
		m, err := strconv.ParseFloat(raw, 64)
		if err != nil || m < 0 || m > 50 {
			logger.Warn("ignoring LITEAPI_MARGIN; want a percent between 0 and 50", slog.String("value", raw))
		} else {
			margin = &m
		}
	}
	client := httpx.New(httpx.Config{
		Timeout:       12 * time.Second,
		MaxRetries:    1,
		RatePerSecond: 5,
		Burst:         10,
		UserAgent:     "lugarly/1.0 (+https://lugarly.com)",
	}).WithObserver(func(source, outcome string, d time.Duration) {
		observability.ExternalRequestsTotal.WithLabelValues(source, outcome).Inc()
		observability.ExternalRequestDuration.WithLabelValues(source).Observe(d.Seconds())
	})
	return hotelrates.NewLiteAPI(hotelrates.LiteAPIConfig{
		BaseURL:          os.Getenv("LITEAPI_BASE_URL"),
		APIKey:           key,
		WhitelabelURL:    os.Getenv("LITEAPI_WHITELABEL_URL"),
		Margin:           margin,
		GuestNationality: os.Getenv("LITEAPI_GUEST_NATIONALITY"),
	}, client, cache)
}

// newPedestrianRouter builds the accessible walking router, or nil when
// ROUTING_PROVIDER is "none" (the default) or unconfigured.
//
//	ROUTING_PROVIDER     none | openrouteservice
//	ORS_API_KEY          HeiGIT API key (required for openrouteservice)
//	ORS_BASE_URL         override the host (tests, self-hosting)
//	ORS_DAILY_BUDGET     calls per UTC day before falling back to estimates
//	                     (default 1800, under the free tier's 2,000)
//	ORS_RATE_PER_MINUTE  request rate (default 40, the free tier's limit)
//
// It gets its own client rather than the signals one: the router's per-minute
// limit is far below the 5 req/s the signals client allows.
func newPedestrianRouter(cache cachestore.Store, logger *slog.Logger, dailyBudget int) routing.PedestrianRouter {
	provider := strings.ToLower(strings.TrimSpace(os.Getenv("ROUTING_PROVIDER")))
	if provider == "" || provider == "none" {
		return nil
	}
	if provider != "openrouteservice" {
		logger.Warn("unknown ROUTING_PROVIDER; accessible routing stays off", slog.String("provider", provider))
		return nil
	}
	key := strings.TrimSpace(os.Getenv("ORS_API_KEY"))
	if key == "" {
		// Production refuses to start in this state (config.checkRoutingConfig);
		// elsewhere, run without the router rather than fail every leg.
		logger.Warn("ROUTING_PROVIDER=openrouteservice without ORS_API_KEY; accessible routing stays off")
		return nil
	}
	perMinute := envInt("ORS_RATE_PER_MINUTE", 40)
	client := httpx.New(httpx.Config{
		Timeout:       8 * time.Second,
		MaxRetries:    1,
		RatePerSecond: float64(perMinute) / 60,
		Burst:         min(10, perMinute),
		UserAgent:     "lugarly/1.0 (+https://lugarly.com)",
	}).WithObserver(func(source, outcome string, d time.Duration) {
		observability.ExternalRequestsTotal.WithLabelValues(source, outcome).Inc()
		observability.ExternalRequestDuration.WithLabelValues(source).Observe(d.Seconds())
	})
	return routing.NewOpenRouteService(os.Getenv("ORS_BASE_URL"), key, client, cache,
		routing.NewDailyBudget(dailyBudget))
}

// newStayMap builds the reader of what is around a stay (public transport
// stops with their lines, places to eat, shops), or nil when
// TRANSIT_OVERPASS_URL is unset. A stay then has walking times and maps links
// but no stops, and a hotel comparison has no "what is nearby".
//
//	TRANSIT_OVERPASS_URL           interpreter endpoint of a server that speaks
//	                               the Overpass query language (enables it)
//	TRANSIT_OVERPASS_FALLBACK_URL  tried once when the first fails
//	TRANSIT_OVERPASS_DAILY_BUDGET  queries per UTC day (default 2000)
//	TRANSIT_ORS_DAILY_BUDGET       routed walks a day for stay transport
//	                               (default 150; with ORS_DAILY_BUDGET it must
//	                               stay under the router's own daily quota)
//
// There is deliberately no default address. The public Overpass servers are
// for people at a map, say so, and are often full: production must point at
// an instance Loci runs or pays for.
func newStayMap(cache cachestore.Store, logger *slog.Logger) *transit.Overpass {
	m := newMapClient(cache, envInt("TRANSIT_OVERPASS_DAILY_BUDGET", 2000))
	if m != nil {
		logger.Info("stay transport: map data on", slog.String("server", strings.TrimSpace(os.Getenv("TRANSIT_OVERPASS_URL"))))
	}
	return m
}

// newMapClient builds a client for the map server at TRANSIT_OVERPASS_URL
// with its own daily budget, or nil when no server is configured. Each
// feature takes its own client so one cannot spend another's budget; they
// share the cache, so a question one has asked is free for the other.
func newMapClient(cache cachestore.Store, dailyBudget int) *transit.Overpass {
	base := strings.TrimSpace(os.Getenv("TRANSIT_OVERPASS_URL"))
	if base == "" {
		return nil
	}
	client := httpx.New(httpx.Config{
		Timeout:       15 * time.Second,
		MaxRetries:    1,
		RatePerSecond: 1,
		Burst:         2,
		UserAgent:     "lugarly/1.0 (+https://lugarly.com)",
	}).WithObserver(func(source, outcome string, d time.Duration) {
		observability.ExternalRequestsTotal.WithLabelValues(source, outcome).Inc()
		observability.ExternalRequestDuration.WithLabelValues(source).Observe(d.Seconds())
	})
	return transit.NewOverpass(transit.OverpassConfig{
		BaseURL: base, FallbackURL: os.Getenv("TRANSIT_OVERPASS_FALLBACK_URL"),
	}, client, cache, routing.NewDailyBudget(dailyBudget))
}

// newStopChecks builds what puts a real map's answer on every trip stop
// ("Checked · opens 10:00"), or nil when it is switched off or there is no
// map server to ask.
//
//	PLACE_CHECK_ENABLED       on/off (default off)
//	PLACE_CHECK_DAILY_BUDGET  map queries per UTC day (default 1500)
//	PLACE_CHECK_MOVE_PLACES   also move each matched place to the map's
//	                          position (default off). It overwrites the
//	                          place's stored position and cannot be undone,
//	                          so leave it off until the matches logged as
//	                          "place check: found on the map" have been read
//	                          on real plans and found right.
//
// It asks the same server as stay transport (TRANSIT_OVERPASS_URL) on a
// budget of its own. A city outside the area that server holds comes back
// "not found" for every stop, which a client words as "Couldn't check".
func (d *Dependencies) newStopChecks() *placecheck.Planner {
	if !envFlag("PLACE_CHECK_ENABLED", false) || d.DB == nil {
		return nil
	}
	m := newMapClient(d.AppCache, envInt("PLACE_CHECK_DAILY_BUDGET", 1500))
	if m == nil {
		d.Logger.Warn("stop checks: PLACE_CHECK_ENABLED is on but TRANSIT_OVERPASS_URL is unset; checks stay off")
		return nil
	}
	signals := localcontext.NewSignalCacheFromEnv(d.AppCache, d.Logger)
	client := localcontext.NewSignalsHTTPClient()
	calendar := localcontext.NewHolidayCalendar(
		geoplace.New(d.DB.Pool),
		localcontext.NewHolidaySource(os.Getenv("NAGER_DATE_BASE_URL"), client, signals),
	)
	store := placecheck.NewRepository(d.DB.Pool)
	movePlaces := envFlag("PLACE_CHECK_MOVE_PLACES", false)
	if movePlaces {
		store = store.MovingPlaces()
	}
	d.Logger.Info("stop checks: on", slog.Bool("move_places", movePlaces))
	return placecheck.NewPlanner(
		placecheck.NewService(m, store).WithLogger(d.Logger), calendar, d.Logger)
}

// newHotelCompare builds what answers a chat message with hotel listing
// links in it, or nil when HOTEL_COMPARE_ENABLED is off.
//
//	HOTEL_COMPARE_ENABLED              on/off (default off)
//	HOTEL_COMPARE_DAILY_PER_USER       comparisons a traveller gets a day (default 5)
//	HOTEL_COMPARE_WEB_SEARCH           let the report search the web and cite
//	                                   what it read (default off; switch on only
//	                                   after pkg/anthropic TestLiveWebSearch passes
//	                                   on the model in use)
//	HOTEL_COMPARE_WEB_SEARCH_MAX_USES  searches per report (default 3)
//	HOTEL_COMPARE_WEB_SEARCH_DAILY     reports a day that may search (default 60)
//
// The report is written on Anthropic only, never the chat chain: the message
// carries what a traveller is paying, and free endpoints may log prompts.
// With Anthropic off the report still lists what could be checked, with no
// verdict. Its spend counts against the assistant's daily ceiling.
func (d *Dependencies) newHotelCompare(stayMap *transit.Overpass) *hotelcompare.Service {
	if !envFlag("HOTEL_COMPARE_ENABLED", false) {
		return nil
	}
	deps := hotelcompare.Deps{
		Fetch:  safefetch.New(safefetch.Options{Timeout: 5 * time.Second}),
		Places: newForwardGeocoder(d.AppCache),
		Logger: d.Logger,
		Config: hotelcompare.Config{
			WebSearch:        envFlag("HOTEL_COMPARE_WEB_SEARCH", false),
			WebSearchMaxUses: envInt("HOTEL_COMPARE_WEB_SEARCH_MAX_USES", 3),
			WebSearchDaily:   envInt("HOTEL_COMPARE_WEB_SEARCH_DAILY", 60),
			PerUserDaily:     envInt("HOTEL_COMPARE_DAILY_PER_USER", 5),
		},
	}
	// Each of these is an interface field: assign only what exists, so a
	// missing provider is a nil interface and not a nil pointer inside one.
	if stayMap != nil {
		deps.Map = stayMap
	}
	if rates := newHotelRates(d.AppCache, d.Logger); rates != nil {
		deps.Rates = rates
		if partner, ok := rates.(hotelrates.Identifier); ok {
			deps.Partner = partner
		}
	}
	model, err := ai.NewToolClient(d.Config.AI, d.Logger)
	if err != nil {
		d.Logger.Warn("hotel compare: no model; reports will list facts without a verdict", slog.Any("error", err))
	} else if model != nil {
		deps.LLM = model
		ledger := assistant.NewLedger(assistant.NewStore(d.DB.Pool), 0, d.Logger)
		deps.CanSpend, deps.Spent = ledger.CanSpend, ledger.Spent
	}
	d.Logger.Info("hotel compare: on",
		slog.Bool("model", deps.LLM != nil), slog.Bool("web_search", deps.Config.WebSearch && deps.LLM != nil),
		slog.Bool("partner", deps.Partner != nil), slog.Bool("map", deps.Map != nil))
	return hotelcompare.NewService(deps)
}

func newForwardGeocoder(cache cachestore.Store) geocode.Forward {
	if !envFlag("GEOCODER_ENABLED", true) {
		return nil
	}
	return geocode.NewOpenMeteo(
		os.Getenv("OPENMETEO_GEOCODING_BASE_URL"),
		os.Getenv("OPENMETEO_API_KEY"),
		localcontext.NewSignalsHTTPClient(),
		cache,
	)
}

// envFlag reads a boolean switch, falling back to def when unset or unparseable.
// Unparseable counts as unset on purpose: a typo in a deployment variable should
// not silently disable a feature.
func envFlag(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	parsed, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return parsed
}

// placeCityResolverAdapter narrows cityrepo.Resolver (the interface d.CityResolver
// already satisfies) to the one method placeintel needs, so a user-submitted
// place can be filed against a real, geocoded city row instead of a bare name.
type placeCityResolverAdapter struct{ resolver cityrepo.Resolver }

func (a placeCityResolverAdapter) ResolveCity(ctx context.Context, name, country string) (uuid.UUID, string, error) {
	resolved, err := a.resolver.Resolve(ctx, cityrepo.ResolveQuery{Name: name, CountryCode: country})
	if err != nil {
		return uuid.Nil, "", err
	}
	return resolved.City.ID, resolved.City.Name, nil
}

// placePOIUpserterAdapter narrows poirepo.Repository to the promotion call a
// confirmed place submission needs.
//
// It also owns the decision placeintel's handler cannot make for itself: the
// handler reads NULL latitude/longitude off a submission as 0,0, which is Null
// Island in the Gulf of Guinea, not "unknown". Promoting straight through would
// silently pin a real place in the ocean. This refuses instead, since the
// narrow poiUpserter interface it implements has no way to reach the city's
// centre coordinates as a fallback — only (name, cityID, lat, lng) cross this
// seam.
type placePOIUpserterAdapter struct{ repo poirepo.Repository }

func (a placePOIUpserterAdapter) UpsertPOIByIdentity(ctx context.Context, name string, cityID uuid.UUID, lat, lng float64) (uuid.UUID, error) {
	if lat == 0 && lng == 0 {
		return uuid.Nil, fmt.Errorf("place %q needs coordinates before it can be promoted", name)
	}
	id, _, err := a.repo.UpsertPOIByIdentity(ctx, locitypes.POIDetailedInfo{
		Name:      name,
		Latitude:  lat,
		Longitude: lng,
	}, cityID)
	return id, err
}

// envInt reads a positive integer from the environment, or def.
func envInt(key string, def int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key))); err == nil && v > 0 {
		return v
	}
	return def
}

// envCap reads a daily cap from the environment. Unlike envInt it takes 0 and
// negatives as they are, since a cap of 0 or less refuses every request; only
// an unset or unreadable value is def.
func envCap(key string, def int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key))); err == nil {
		return v
	}
	return def
}

// shareOrigin is FRONTEND_URL when set, else the API base URL (local dev).
func shareOrigin(fallback string) string {
	if origin := strings.TrimRight(os.Getenv("FRONTEND_URL"), "/"); origin != "" {
		return origin
	}
	return fallback
}
