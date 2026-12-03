//revive:disable-next-line:var-naming
package locitypes

import (
	"context"
	"time"

	"github.com/google/uuid"
)

const (
	SendEventTimeout     = 2 * time.Second
	ContinueEventTimeout = 3 * time.Second
)

type SearchType string

const (
	SearchTypeDiscover   SearchType = "discover"
	SearchTypeItinerary  SearchType = "itinerary"
	SearchTypeRestaurant SearchType = "restaurant"
	SearchTypeHotel      SearchType = "hotel"
	SearchTypeActivity   SearchType = "activity"
)

type ChatSession struct {
	ID                  uuid.UUID             `json:"id"`
	UserID              uuid.UUID             `json:"user_id"`
	ProfileID           uuid.UUID             `json:"profile_id"`
	CityName            string                `json:"city_name"`
	CurrentItinerary    *AiCityResponse       `json:"current_itinerary,omitempty"`
	ConversationHistory []ConversationMessage `json:"conversation_history"`
	SessionContext      SessionContext        `json:"session_context"` // cigty_name: Barcelona
	CreatedAt           time.Time             `json:"created_at"`
	UpdatedAt           time.Time             `json:"updated_at"`
	ExpiresAt           time.Time             `json:"expires_at"`
	Status              SessionStatus         `json:"status"` // "active", "expired", etc.
	SearchType          SearchType            `json:"search_type"`
	// ParentSessionID is set on the child sessions of a multi-city trip: the
	// first city's session is the trip's own, the rest point at it, and the
	// sessions list shows the trip once.
	ParentSessionID *uuid.UUID `json:"parent_session_id,omitempty"`
	// Enriched fields for better chat history display
	PerformanceMetrics SessionPerformanceMetrics `json:"performance_metrics"`
	ContentMetrics     SessionContentMetrics     `json:"content_metrics"`
	EngagementMetrics  SessionEngagementMetrics  `json:"engagement_metrics"`
}

type ConversationMessage struct {
	ID          uuid.UUID       `json:"id"`
	Role        MessageRole     `json:"role"` // user, assistant, system
	Content     string          `json:"content"`
	MessageType MessageType     `json:"message_type"` // initial_request, modification_request, response
	Timestamp   time.Time       `json:"timestamp"`
	Metadata    MessageMetadata `json:"metadata"`
	// Origin is empty for every message stored before proactive messages
	// existed; empty reads as OriginReply.
	Origin MessageOrigin `json:"origin,omitempty"`
	// SourceLabel captions a proactive bubble, e.g. "Standing task".
	SourceLabel string `json:"source_label,omitempty"`
}

// MessageOrigin says why a message is in the thread: an answer to the user,
// or something the agent posted on its own.
type MessageOrigin string

const (
	OriginReply     MessageOrigin = "reply"
	OriginProactive MessageOrigin = "proactive"
)

type MessageRole string

const (
	RoleUser      MessageRole = "user"
	RoleAssistant MessageRole = "assistant"
	RoleSystem    MessageRole = "system"
)

type MessageType string

const (
	TypeInitialRequest      MessageType = "initial_request"
	TypeModificationRequest MessageType = "modification_request"
	TypeResponse            MessageType = "response"
	TypeClarification       MessageType = "clarification"
	TypeItineraryResponse               = "itinerary_response"
	TypeError               MessageType = "error" // For errors or unhandled cases
)

type MessageMetadata struct {
	LlmInteractionID *uuid.UUID `json:"llm_interaction_id,omitempty"`
	ModifiedPOICount int        `json:"modified_poi_count,omitempty"`
	RequestType      string     `json:"request_type,omitempty"` // add_poi, remove_poi, modify_preferences, etc.
}

type SessionContext struct {
	CityName            string                         `json:"city_name"` // e.g., "Barcelona"
	LastCityID          uuid.UUID                      `json:"last_city_id"`
	UserPreferences     *UserPreferenceProfileResponse `json:"user_preferences"`
	ActiveInterests     []string                       `json:"active_interests"`
	ActiveTags          []string                       `json:"active_tags"`
	ConversationSummary string                         `json:"conversation_summary"`
	ModificationHistory []ModificationRecord           `json:"modification_history"`
}

type ModificationRecord struct {
	Type        string    `json:"type"` // add_poi, remove_poi, change_preferences
	Description string    `json:"description"`
	Timestamp   time.Time `json:"timestamp"`
	Applied     bool      `json:"applied"`
}

type SessionStatus string

const (
	StatusActive  SessionStatus = "active"
	StatusExpired SessionStatus = "expired"
	StatusClosed  SessionStatus = "closed"
)

// Request/Response types for chat API
type ChatRequest struct {
	SessionID *uuid.UUID `json:"session_id,omitempty"` // nil for new session
	Message   string     `json:"message"`
	CityName  string     `json:"city_name,omitempty"` // required for new session
}

type ChatResponse struct {
	SessionID             uuid.UUID       `json:"session_id"`
	Message               string          `json:"message"`
	UpdatedItinerary      *AiCityResponse `json:"updated_itinerary,omitempty"`
	IsNewSession          bool            `json:"is_new_session"`
	RequiresClarification bool            `json:"requires_clarification"`
	SuggestedActions      []string        `json:"suggested_actions,omitempty"`
	// Cities is every city's plan of a multi-city turn, in route order;
	// UpdatedItinerary is then the first of them. Empty for one city.
	Cities []AiCityResponse `json:"cities,omitempty"`
	// RouteOutline is the one-line route of a multi-city turn.
	RouteOutline string `json:"route_outline,omitempty"`
}

// Session Repository Interface
type ChatSessionRepository interface {
	CreateSession(ctx context.Context, session ChatSession) error
	GetSession(ctx context.Context, sessionID uuid.UUID) (*ChatSession, error)
	UpdateSession(ctx context.Context, session ChatSession) error
	AddMessageToSession(ctx context.Context, sessionID uuid.UUID, message ConversationMessage) error
	GetActiveSessionsForUser(ctx context.Context, userID uuid.UUID) ([]ChatSession, error)
	ExpireSession(ctx context.Context, sessionID uuid.UUID) error
	CleanupExpiredSessions(ctx context.Context) error
}

// Chat Service Interface
type ChatService interface {
	StartNewSession(ctx context.Context, userID, profileID uuid.UUID, cityName, initialMessage string) (*ChatResponse, error)
	ContinueSession(ctx context.Context, sessionID uuid.UUID, message string) (*ChatResponse, error)
	GetSessionHistory(ctx context.Context, sessionID uuid.UUID) (*ChatSession, error)
	EndSession(ctx context.Context, sessionID uuid.UUID) error
}

type Intent struct {
	Type           IntentType     `json:"type"`
	Confidence     float64        `json:"confidence"`
	Entities       map[string]any `json:"entities"` // Good for flexibility
	RequiredAction ActionType     `json:"required_action"`
}

type IntentType string

const (
	IntentInitialRequest    IntentType = "initial_request" // Might not be needed if StartNewSession is distinct
	IntentAddPOI            IntentType = "add_poi"
	IntentRemovePOI         IntentType = "remove_poi"
	IntentModifyItinerary   IntentType = "modify_itinerary" // General modification
	IntentChangePreferences IntentType = "change_preferences"
	IntentAskQuestion       IntentType = "ask_question"
	IntentClarification     IntentType = "clarification"    // Bot asks user for clarification
	IntentProvideFeedback   IntentType = "provide_feedback" // User gives feedback
	IntentChitChat          IntentType = "chit_chat"        // Non-task oriented conversation
	// Add more specific intents as your bot's capabilities grow
	IntentGetPOIDetails   IntentType = "get_poi_details"
	IntentFindHotels      IntentType = "find_hotels"
	IntentFindRestaurants IntentType = "find_restaurants"
	IntentReplacePOI      IntentType = "replace_poi" // More specific than general modify
	IntentChangeDate      IntentType = "change_date"
	IntentChangeLocation  IntentType = "change_location" // For the whole trip or part of it
	IntentSortItinerary   IntentType = "sort_itinerary"  // e.g., "sort by distance", "optimize for morning"
)

type ActionType string

const (
	ActionGenerateNew          ActionType = "generate_new"          // e.g., new itinerary, new POI details from scratch
	ActionUpdateExisting       ActionType = "update_existing"       // e.g., modify current itinerary, update preferences
	ActionProvideInfo          ActionType = "provide_info"          // e.g., answer a question, get POI details
	ActionRequestClarification ActionType = "request_clarification" // Bot needs more info from user
	ActionStoreFeedback        ActionType = "store_feedback"
	ActionNoOp                 ActionType = "no_op"             // For chit-chat or unhandled
	ActionExecuteDBQuery       ActionType = "execute_db_query"  // For simple info retrieval
	ActionCallExternalAPI      ActionType = "call_external_api" // e.g., weather, flight status
)

// StreamEvent represents different types of streaming events
type StreamEvent struct {
	Type       string          `json:"type"`
	Message    string          `json:"message"`
	Data       any             `json:"data,omitempty"`
	Error      string          `json:"error,omitempty"`
	Timestamp  time.Time       `json:"timestamp"`
	EventID    string          `json:"event_id"`
	IsFinal    bool            `json:"is_final,omitempty"`
	Navigation *NavigationData `json:"navigation,omitempty"`
	// ErrorCode carries the producer's classification of Error so
	// transports do not have to re-derive it by matching on the
	// user-facing prose. Empty on events produced before classification
	// existed; transports fall back to text matching in that case.
	ErrorCode StreamErrorCode `json:"error_code,omitempty"`
	// StopIndex is set on every per-city event of a multi-city stream: the
	// index of the city it belongs to. An error carrying it failed that city
	// only; the stream goes on to the next one.
	StopIndex *int `json:"stop_index,omitempty"`
}

// IsTerminal reports whether this event ends the stream: COMPLETE, or an
// ERROR that is not about one city of a multi-city trip.
func (e StreamEvent) IsTerminal() bool {
	switch e.Type {
	case EventTypeComplete:
		return true
	case EventTypeError:
		return e.StopIndex == nil
	}
	return false
}

// StreamErrorCode classifies a streaming failure for transports.
type StreamErrorCode string

const (
	// StreamErrorCapacity means the request was shed under load and the
	// same request is likely to succeed shortly.
	StreamErrorCapacity StreamErrorCode = "capacity"
	// StreamErrorQuotaExceeded means the provider rate-limited the call.
	StreamErrorQuotaExceeded StreamErrorCode = "quota_exceeded"
	// StreamErrorProviderUnavailable means the upstream provider failed
	// or every provider in the fallback chain was exhausted. Retryable,
	// but it usually needs an operator, not the user.
	StreamErrorProviderUnavailable StreamErrorCode = "provider_unavailable"
	// StreamErrorNoResults means the request ran but produced nothing to
	// show (for example no nearby places). Retrying, typically with a
	// wider radius, is reasonable.
	StreamErrorNoResults StreamErrorCode = "no_results"
)

// NavigationData contains information for URL navigation
type NavigationData struct {
	URL         string            `json:"url"`
	RouteType   string            `json:"route_type"`   // "itinerary", "restaurants", "activities", "hotels"
	QueryParams map[string]string `json:"query_params"` // sessionId, cityName, domain, etc.
}

// StreamEventType constants
const (
	EventTypeStart           = "start"
	EventTypeProgress        = "progress"
	EventTypeCityData        = "city_data"
	EventTypeGeneralPOI      = "general_poi"
	EventTypePersonalizedPOI = "personalized_poi"
	EventTypeItinerary       = "itinerary"
	EventTypeMessage         = "message"
	EventTypeError           = "error"
	EventTypeComplete        = "complete"
	// EventTypeRoute opens a multi-city stream (StreamRouteData).
	EventTypeRoute           = "route"
	EventTypeDomainDetected  = "domain_detected"
	EventTypePromptGenerated = "prompt_generated"
	EventTypeParsingResponse = "parsing_response"
	EventTypeUnifiedChat     = "unified_chat"
	EventTypeHotels          = "hotels"
	EventTypeRestaurants     = "restaurants"
	// EventTypeGastronomy carries the city's typical gastronomy
	// (StreamGastronomyData), sent as soon as that part is parsed.
	EventTypeGastronomy = "gastronomy"
	// EventTypeActionProposal carries a tripaction.Proposal: a change to the
	// turn's trip the traveller can confirm with ApplyTripAction.
	EventTypeActionProposal = "action_proposal"
	// EventTypeTripEdit carries a *tripaction.EditResult: an edit to the
	// turn's trip that was applied, or sent on to its owner.
	EventTypeTripEdit = "trip_edit"
	// EventTypeTripPick carries a []trip.TripSummary: the server asks which
	// trip the message is about.
	EventTypeTripPick = "trip_pick"
	// EventTypeAccessibleRoute carries one day's walking legs for a traveller
	// with access needs (StreamAccessibleRouteData), sent after the itinerary.
	EventTypeAccessibleRoute = "accessible_route"
	// EventTypeHotelComparison carries a hotelcompare.Event: the answer to a
	// message with hotel listing links in it. Only sent to a client that says
	// it can render one.
	EventTypeHotelComparison = "hotel_comparison"
	EventTypeChunk           = "chunk" // For immediate text chunks (Google GenAI pattern)
)

// --- Typed stream payloads (Slice 1) ---
// These give StreamEvent.Data a concrete shape per event type so the RPC handler
// can map it onto the typed proto oneof instead of a JSON blob. Producers may set
// Data to one of these structs; the handler also tolerates the legacy map shapes
// via a JSON round-trip, so older emit sites keep working.

// StreamStartData is the payload for EventTypeStart.
type StreamStartData struct {
	SessionID string `json:"session_id"`
	Domain    string `json:"domain"`
	City      string `json:"city"`
}

// StreamDomainListData is the payload for domain list events (hotels,
// restaurants, activities, nearby). Hotels/restaurants are POI-adapted before
// emit so the client renders a single POI card shape.
type StreamDomainListData struct {
	GeneralCityData GeneralCityData   `json:"general_city_data"`
	POIs            []POIDetailedInfo `json:"points_of_interest"`
	SessionID       string            `json:"session_id"`
}

// StreamGastronomyData is the payload for EventTypeGastronomy.
type StreamGastronomyData struct {
	Gastronomy CityGastronomy `json:"gastronomy"`
	SessionID  string         `json:"session_id"`
}

// StreamAccessibleRouteData is the payload for EventTypeAccessibleRoute.
type StreamAccessibleRouteData struct {
	Day              int          `json:"day"`
	Legs             []WalkingLeg `json:"legs"`
	TotalWalkMinutes int          `json:"total_walk_minutes"`
	Warnings         []string     `json:"warnings,omitempty"`
}

// WalkingLeg is the walk (or roll) between two consecutive stops of a day.
type WalkingLeg struct {
	FromPOIID   string `json:"from_poi_id"`
	ToPOIID     string `json:"to_poi_id"`
	DistanceM   int    `json:"distance_m"`
	DurationMin int    `json:"duration_min"`
	AscentM     int    `json:"ascent_m"`
	// Routed is true when an accessible router computed the leg; false means a
	// straight-line estimate the client must label "route not checked".
	Routed      bool                `json:"routed"`
	Notes       []AccessibilityNote `json:"notes,omitempty"`
	SuggestMode string              `json:"suggest_mode,omitempty"`
}

// StreamChunkData is the payload for EventTypeChunk (incremental text token).
type StreamChunkData struct {
	Text string `json:"chunk"`
}

// StreamingResponse wraps the streaming channel and metadata
type StreamingResponse struct {
	SessionID uuid.UUID
	Stream    <-chan StreamEvent
	Cancel    context.CancelFunc
}

// SessionPerformanceMetrics contains performance-related metrics for chat sessions
type SessionPerformanceMetrics struct {
	AvgResponseTimeMs int      `json:"avg_response_time_ms"`
	TotalTokens       int      `json:"total_tokens"`
	PromptTokens      int      `json:"prompt_tokens"`
	CompletionTokens  int      `json:"completion_tokens"`
	ModelsUsed        []string `json:"models_used"`
	TotalLatencyMs    int      `json:"total_latency_ms"`
}

// SessionContentMetrics contains content-related metrics for chat sessions
type SessionContentMetrics struct {
	TotalPOIs          int      `json:"total_pois"`
	TotalHotels        int      `json:"total_hotels"`
	TotalRestaurants   int      `json:"total_restaurants"`
	CitiesCovered      []string `json:"cities_covered"`
	HasItinerary       bool     `json:"has_itinerary"`
	ComplexityScore    int      `json:"complexity_score"` // 1-10 based on content richness
	DominantCategories []string `json:"dominant_categories"`
}

// SessionEngagementMetrics contains engagement-related metrics for chat sessions
type SessionEngagementMetrics struct {
	MessageCount          int           `json:"message_count"`
	ConversationDuration  time.Duration `json:"conversation_duration"`
	UserMessageCount      int           `json:"user_message_count"`
	AssistantMessageCount int           `json:"assistant_message_count"`
	AvgMessageLength      int           `json:"avg_message_length"`
	PeakActivityTime      *time.Time    `json:"peak_activity_time,omitempty"`
	EngagementLevel       string        `json:"engagement_level"` // "low", "medium", "high"
}

// ChatSessionsResponse represents paginated chat sessions response
type ChatSessionsResponse struct {
	Sessions []ChatSession `json:"sessions"`
	Total    int           `json:"total"`
	Page     int           `json:"page"`
	Limit    int           `json:"limit"`
	HasMore  bool          `json:"has_more"`
}

// SessionPOISection names which list of a stored answer a page is read from.
//
// It is a string rather than the proto enum so the service layer never imports
// generated code; the handler translates.
type SessionPOISection string

const (
	// SectionItinerary is the plan itself, falling back to the general list
	// when a turn produced no itinerary — the same rule the trip builder uses.
	SectionItinerary   SessionPOISection = "itinerary"
	SectionGeneral     SessionPOISection = "general"
	SectionRestaurants SessionPOISection = "restaurants"
	SectionHotels      SessionPOISection = "hotels"
	SectionActivities  SessionPOISection = "activities"
)

// SessionPOIPage is one page of an answer that was already generated.
type SessionPOIPage struct {
	POIs []POIDetailedInfo
	// Section is what was actually read, so a caller that asked for the
	// default learns which list it got.
	Section SessionPOISection
	// Total is the length of the whole list, not of this page.
	Total       int
	Page        int
	PageSize    int
	HasMore     bool
	PlannedDays int
}

// StreamDroppedStop is a city a multi-city request named that the route left
// out, and why.
type StreamDroppedStop struct {
	CityName string `json:"city_name"`
	Reason   string `json:"reason"`
}

// StreamRouteData opens a multi-city stream (chat.proto RoutePayload), and is
// sent again with TripID once the parent trip is saved.
type StreamRouteData struct {
	Stops           []StreamRouteStop   `json:"stops"`
	Legs            []StreamRouteLeg    `json:"legs"`
	Outline         string              `json:"outline"`
	Warnings        []string            `json:"warnings,omitempty"`
	Dropped         []StreamDroppedStop `json:"dropped,omitempty"`
	TotalTravelMins int                 `json:"total_travel_mins"`
	TripID          string              `json:"trip_id,omitempty"`
}

// StreamRouteStop is one city of a multi-city stream.
type StreamRouteStop struct {
	Index      int    `json:"index"`
	CityName   string `json:"city_name"`
	CityID     string `json:"city_id,omitempty"`
	SessionID  string `json:"session_id"`
	DayNumbers []int  `json:"day_numbers"`
}

// StreamRouteLeg is travel between two cities of a multi-city stream.
type StreamRouteLeg struct {
	AfterDay     int     `json:"after_day"`
	FromName     string  `json:"from_name"`
	ToName       string  `json:"to_name"`
	FromLat      float64 `json:"from_lat"`
	FromLon      float64 `json:"from_lon"`
	ToLat        float64 `json:"to_lat"`
	ToLon        float64 `json:"to_lon"`
	DistanceKm   float64 `json:"distance_km"`
	DurationMins int     `json:"duration_mins"`
	Mode         string  `json:"mode"`
}
