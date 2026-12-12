package service

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/FACorreiaa/loci-connect-api/pkg/accessibility"
	"github.com/FACorreiaa/loci-connect-api/pkg/routing"

	"github.com/google/uuid"
	"google.golang.org/genai"

	chatv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat"
	commonpb "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/common"

	generativeAI "github.com/FACorreiaa/go-genai-sdk/v2/lib"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/common"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/repository"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/city"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/interests"
	itinerarylist "github.com/FACorreiaa/loci-connect-api/internal/domain/list"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/poi"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/preference"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/profiles"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/retrieval"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/subscription"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tags"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/ai"
	"github.com/FACorreiaa/loci-connect-api/pkg/analytics"
	"github.com/FACorreiaa/loci-connect-api/pkg/cachestore"
	"github.com/FACorreiaa/loci-connect-api/pkg/concurrency"
	"github.com/FACorreiaa/loci-connect-api/pkg/config"
)

func (l *ServiceImpl) acquireLLMSlot(ctx context.Context) (func(), error) {
	if l == nil {
		return func() {}, nil
	}
	return l.llmSem.Acquire(ctx)
}

const (
	defaultTemperature = 0.5
)

type ChatSession struct {
	History []genai.Chat
}

// Mutex for thread-safe access

// Ensure implementation satisfies the interface
var _ LlmInteractiontService = (*ServiceImpl)(nil)

// LlmInteractiontService defines the business logic contract for user operations.
type LlmInteractiontService interface {
	StartChat(ctx context.Context, userID, profileID uuid.UUID, cityName, message string, userLocation *locitypes.UserLocation) (*locitypes.ChatResponse, error)
	ContinueChat(ctx context.Context, userID, sessionID uuid.UUID, message, cityName string) (*locitypes.ChatResponse, error)
	SaveItineraryFromInteraction(ctx context.Context, userID uuid.UUID, req locitypes.BookmarkRequest) (uuid.UUID, error)
	GetBookmarkedItineraries(ctx context.Context, userID uuid.UUID, page, limit int) (*locitypes.PaginatedUserItinerariesResponse, error)
	GetBookmarkedPOIs(ctx context.Context, userID uuid.UUID, page, limit int) (*locitypes.PaginatedUserPOIsResponse, error)
	BookmarkPOI(ctx context.Context, userID uuid.UUID, req locitypes.BookmarkRequest) (uuid.UUID, error)
	RemoveItinerary(ctx context.Context, userID, itineraryID uuid.UUID) error
	RemovePOI(ctx context.Context, userID, poiID uuid.UUID) error
	GetPOIDetailedInfosResponse(ctx context.Context, userID uuid.UUID, city string, lat, lon float64) (*locitypes.POIDetailedInfo, error)

	ContinueSessionStreamed(
		ctx context.Context,
		sessionID uuid.UUID,
		message string,
		userLocation *locitypes.UserLocation, // For distance sorting context
		eventCh chan<- locitypes.StreamEvent, // Channel to send events back
	) error

	ProcessUnifiedChatMessageStream(cc common.ChatContext) error
	// RouteTripTurn decides whether a turn is answered as an edit of its
	// bound trip, before the handler charges anything for it.
	RouteTripTurn(cc common.ChatContext) (common.TripTurn, error)

	// GetUserChatSessions Chat session management
	GetUserChatSessions(ctx context.Context, userID uuid.UUID, page, limit int) (*locitypes.ChatSessionsResponse, error)
	GetChatSession(ctx context.Context, userID, sessionID uuid.UUID) (*locitypes.ChatSession, error)
	// GetSessionPOIs reads a page of an answer that was already generated. It
	// is shared by the Connect handler and the Telegram bridge, so both read
	// the same list in the same order.
	GetSessionPOIs(ctx context.Context, userID, sessionID uuid.UUID, section locitypes.SessionPOISection, page, pageSize int) (*locitypes.SessionPOIPage, error)
	EndSession(ctx context.Context, userID, sessionID uuid.UUID) error
	GetRecentInteractions(ctx context.Context, userID uuid.UUID, pagination *commonpb.PaginationRequest) (*chatv1.GetRecentInteractionsResponse, error)
}

type IntentClassifier interface {
	Classify(ctx context.Context, message string) (locitypes.IntentType, error) // e.g., "start_trip", "modify_itinerary"
}

// ServiceImpl provides the implementation for LlmInteractiontService.
//
//revive:disable-next-line:exported
type ServiceImpl struct {
	logger             *slog.Logger
	interestRepo       interests.Repository
	searchProfileRepo  profiles.Repository
	searchProfileSvc   profiles.Service // Add service for enhanced methods
	tagsRepo           tags.Repository
	aiClient           generativeAI.ChatClient
	embeddingService   generativeAI.EmbeddingClient
	llmInteractionRepo repository.Repository
	cityRepo           city.Repository
	// cityResolver geocodes the cities of a multi-city trip. Nil: every
	// multi-city request is planned as its first city.
	cityResolver CityResolver
	// cityConcurrency is how many cities of a multi-city trip generate at once.
	cityConcurrency int
	// runCityFn replaces runSingleCity in tests of the multi-city orchestrator.
	runCityFn func(common.ChatContext) (*locitypes.AiCityResponse, error)
	poiRepo   poi.Repository
	poiSvc    poi.Service // POI service for nearby queries with cache + DB + LLM fallback
	listSvc   itinerarylist.Service
	tripRepo  trip.Repository // auto-persist generated itineraries as editable trips
	// Optional, attached with SetTripEditor: RouteTripTurn answers a turn
	// bound to a trip with changes to it (dates, hotels, re-plan, flights)
	// instead of a search.
	tripEditor TripEditor
	// tripRouter and tripEdit route the turns of clients that render
	// trip_edit and trip_pick (SetTripRouter, SetTripEdit). Without a router,
	// or with routing off, every bound turn is answered as cards.
	tripRouter TripRouter
	tripEdit   TripEditConfig
	// tripFixer answers a routed turn the router calls a fix (SetTripFixer).
	// Without it such a turn is a search.
	tripFixer TripFixer
	// Optional, attached with SetHotelCompare: a message with hotel listing
	// links in it is answered with a comparison report instead of a plan.
	hotelCompare HotelComparer
	stayChoices  StayChoiceProposer
	// sessionTrips finds the trip a resumed session already produced, so a
	// follow-up does not save a second one. Nil keeps the old behaviour.
	sessionTrips trip.SessionTrips
	// planReplacer offers a session follow-up's new plan to a kept trip as a
	// replace_plan card (SetPlanReplacer). Nil sends no card.
	planReplacer PlanReplacer
	// tripProvenance says whether a follow-up's draft is untouched, so its
	// days may be replaced without a card (SetTripProvenance). Nil: every
	// trip gets the card.
	tripProvenance trip.Provenance
	cache          cachestore.Store
	model          string
	// provider is the configured upstream, used to attribute an interaction
	// whose model id does not name its vendor.
	provider    string
	prefVectors preference.VectorReader
	// assembler grounds generation in retrieved rows. Optional: when nil the
	// chat path behaves exactly as it did before evidence packets existed.
	assembler *retrieval.Assembler

	// crowdAccess reads crowd-verified accessibility facts for the places in
	// an answer; set together with assembler. placeAccessibility looks places
	// up in open accessibility data, and pedestrianRouter computes walking
	// legs. All optional: nil skips that source, and the traveller still gets
	// the model's (labelled) estimates and straight-line legs.
	crowdAccess        crowdAccessibility
	placeAccessibility accessibility.PlaceAccessibilitySource
	pedestrianRouter   routing.PedestrianRouter
	// assembleEvidence overrides how a turn retrieves its evidence. Nil in
	// production; tests set it to observe that a fully cached turn retrieves
	// nothing at all.
	assembleEvidence func(cc *common.ChatContext)

	// generations is the durable layer of the generation cache. Optional: nil
	// means the in-process store is the only layer, which is the state under
	// the CACHE_GENERATIONS_ENABLED kill-switch and in every unit test.
	generations repository.GenerationStore

	// analytics records product events server-side. Nil records nothing, which
	// is the normal state wherever no PostHog key is configured.
	analytics *analytics.Recorder

	// events
	deadLetterCh     chan locitypes.StreamEvent
	deadLetterCancel context.CancelFunc
	intentClassifier IntentClassifier
	llmSem           *concurrency.LLMSemaphore
}

// Option adjusts how the service reaches its model provider.
type Option func(generativeAI.ChatClient) generativeAI.ChatClient

// WithClientWrapper wraps the provider chain this service was built with.
//
// It exists so a request can be served by the caller's own provider without
// this package knowing that per-user credentials exist: the wrapper decides,
// and the dozen call sites that reach for the client are unchanged. See
// aicreds.Router.
func WithClientWrapper(wrap func(generativeAI.ChatClient) generativeAI.ChatClient) Option {
	return Option(wrap)
}

// modelResolver is what a client wrapper that routes per request exposes, so
// the service can learn which model a given context will be answered by
// without importing the router. aicreds.Router satisfies it.
type modelResolver interface {
	ModelFor(ctx context.Context) string
}

// modelFor names the model this request is planned to run on. It asks the
// client when the client routes per request, falls back to the client's
// process-wide model, and finally to the configured one, so the answer is
// never empty for a service that has a model at all.
//
// It is the planned model, not necessarily the one that answers: a chain may
// fail over mid-request. Cache keys use this value; the answered model is
// recorded from the stream (streamResult.ModelVersion).
func (l *ServiceImpl) modelFor(ctx context.Context) string {
	if l == nil {
		return ""
	}
	if r, ok := l.aiClient.(modelResolver); ok {
		if m := r.ModelFor(ctx); m != "" {
			return m
		}
	}
	if l.aiClient != nil {
		if m := l.aiClient.Model(); m != "" {
			return m
		}
	}
	return l.model
}

// planResolver is what a client wrapper that routes per request exposes, so the
// service can learn which plan this request is billed under without importing
// the router. aicreds.Router satisfies it.
type planResolver interface {
	PlanFor(ctx context.Context) string
}

// planFor names the plan this request is billed under. It decides how many
// places the answer asks for, and that number goes into the generation cache
// key, so it is read from the same place — and the same short-lived cache — the
// model routing uses.
//
// A wrapper that does not route per request means there is no per-user plan to
// read, and free is the right answer: it is what the router itself falls back
// to, and a slightly shorter list is the cheaper mistake.
func (l *ServiceImpl) planFor(ctx context.Context) string {
	if l == nil {
		return subscription.PlanFree
	}
	if r, ok := l.aiClient.(planResolver); ok {
		if plan := r.PlanFor(ctx); plan != "" {
			return plan
		}
	}
	return subscription.PlanFree
}

func applyOptions(client generativeAI.ChatClient, opts []Option) generativeAI.ChatClient {
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if wrapped := opt(client); wrapped != nil {
			client = wrapped
		}
	}
	return client
}

// NewLlmInteractiontService creates a new user service instance.
func NewLlmInteractiontService(interestRepo interests.Repository,
	searchProfileRepo profiles.Repository,
	searchProfileSvc profiles.Service,
	tagsRepo tags.Repository,
	llmInteractionRepo repository.Repository,
	cityRepo city.Repository,
	poiRepo poi.Repository,
	poiSvc poi.Service,
	listSvc itinerarylist.Service,
	tripRepo trip.Repository,
	logger *slog.Logger,
	aiCfg config.AIConfig,
	llmSem *concurrency.LLMSemaphore,
	appCache cachestore.Store,
	opts ...Option,
) (*ServiceImpl, error) {
	ctx := context.Background()
	aiClient, err := ai.NewChatClient(ctx, aiCfg, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to create AI chat client: %w", err)
	}
	aiClient = applyOptions(aiClient, opts)

	// Initialize embedding service
	embeddingService, err := ai.NewEmbeddingClient(ctx, aiCfg, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to create embedding service: %w", err)
	}

	deadLetterCtx, deadLetterCancel := context.WithCancel(context.Background())

	// Initialize RAG service
	service := &ServiceImpl{
		logger:             logger,
		tagsRepo:           tagsRepo,
		interestRepo:       interestRepo,
		searchProfileRepo:  searchProfileRepo,
		searchProfileSvc:   searchProfileSvc,
		aiClient:           aiClient,
		embeddingService:   embeddingService,
		llmInteractionRepo: llmInteractionRepo,
		cityRepo:           cityRepo,
		poiRepo:            poiRepo,
		poiSvc:             poiSvc,
		listSvc:            listSvc,
		tripRepo:           tripRepo,
		cache:              appCache,
		model:              aiCfg.Model,
		provider:           aiCfg.Provider,
		deadLetterCh:       make(chan locitypes.StreamEvent, 100),
		deadLetterCancel:   deadLetterCancel,
		intentClassifier:   &locitypes.SimpleIntentClassifier{},
		llmSem:             llmSem,
	}
	go service.processDeadLetterQueue(deadLetterCtx)
	return service, nil
}

// SetLogger replaces the logger. For tests: a zero-value service built in
// another package has none.
func (l *ServiceImpl) SetLogger(logger *slog.Logger) { l.logger = logger }

// SetPreferenceVectors enables preference-aware semantic POI ranking in chat.
func (l *ServiceImpl) SetPreferenceVectors(r preference.VectorReader) {
	if l != nil {
		l.prefVectors = r
	}
}

// SetRetrievalAssembler enables grounded generation: retrieved POI rows are
// rendered into the prompt and the answer is checked against them afterwards.
// Without it the service keeps its previous behaviour of generating from the
// city name and preference text alone.
func (l *ServiceImpl) SetRetrievalAssembler(a *retrieval.Assembler) {
	if l != nil {
		l.assembler = a
		// A nil *Assembler in an interface would not compare equal to nil.
		if a != nil {
			l.crowdAccess = a
		}
	}
}

// SetPlaceAccessibility enables open-data accessibility notes on places.
func (l *ServiceImpl) SetPlaceAccessibility(src accessibility.PlaceAccessibilitySource) {
	if l != nil {
		l.placeAccessibility = src
	}
}

// SetPedestrianRouter enables routed walking legs for travellers with access
// needs. Without one, legs are straight-line estimates labelled as such.
func (l *ServiceImpl) SetPedestrianRouter(r routing.PedestrianRouter) {
	if l != nil {
		l.pedestrianRouter = r
	}
}

// SetAnalytics attaches the product-event recorder, so every part of every
// answer reports which cache layer served it and what that saved.
func (l *ServiceImpl) SetAnalytics(r *analytics.Recorder) {
	if l != nil {
		l.analytics = r
	}
}

// expiredGenerationSweep is how often expired rows are swept out of
// llm_generations. Expired rows are already invisible to reads (the lookup
// filters on expires_at), so this is housekeeping for the table's size, not
// for correctness — daily is plenty.
const expiredGenerationSweep = 24 * time.Hour

// SetGenerationStore turns on the durable layer of the generation cache and
// starts the sweep that keeps its table from growing forever.
//
// Without it the service still caches in memory, which is what every unit test
// and any deployment with CACHE_GENERATIONS_ENABLED=false does.
func (l *ServiceImpl) SetGenerationStore(s repository.GenerationStore) {
	if l == nil || s == nil {
		return
	}
	// Second and later calls only swap the store. The sweep is a process-wide
	// ticker with no stop channel, so starting one per call would leak a
	// goroutine every time — which a test that builds two services, or any
	// future re-wiring, would do silently.
	alreadyRunning := l.generations != nil
	l.generations = s
	if alreadyRunning {
		return
	}

	logger := l.logger
	concurrency.Run(logger, func() {
		ticker := time.NewTicker(expiredGenerationSweep)
		defer ticker.Stop()
		for range ticker.C {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			deleted, err := s.DeleteExpiredGenerations(ctx)
			cancel()
			if err != nil {
				logger.Warn("failed to sweep expired generations", "error", err)
				continue
			}
			logger.Info("swept expired generations", "deleted", deleted)
		}
	})
}

// SetCityResolver gives the service the geocoder multi-city trips resolve
// their cities with.
func (l *ServiceImpl) SetCityResolver(r CityResolver) { l.cityResolver = r }
