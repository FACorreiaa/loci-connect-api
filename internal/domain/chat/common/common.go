//revive:disable-next-line:var-naming
package common

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/retrieval"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

var (
	ErrChatNotFound      = errors.New("chat not found")
	ErrSessionNotFound   = errors.New("session not found")
	ErrInvalidInput      = errors.New("invalid input")
	ErrUnauthorized      = errors.New("unauthorized")
	ErrInternal          = errors.New("internal server error")
	ErrUserNotFound      = errors.New("user not found")
	ErrInvalidUUID       = errors.New("invalid UUID")
	ErrItineraryNotFound = errors.New("itinerary not found")
)

// ContentCounts represents counts of different content types found in responses
type ContentCounts struct {
	POIs         int
	Hotels       int
	Restaurants  int
	HasItinerary bool
	Categories   []string
}

// CountContentFromResponse analyzes a response to count different content types
func CountContentFromResponse(response string) ContentCounts {
	counts := ContentCounts{
		Categories: make([]string, 0),
	}

	// Try to parse as JSON first
	var jsonData map[string]any
	if err := json.Unmarshal([]byte(response), &jsonData); err == nil {
		// Handle JSON response
		if pois, ok := jsonData["points_of_interest"].([]any); ok {
			counts.POIs = len(pois)
			counts.Categories = append(counts.Categories, "attractions")
		}
		if hotels, ok := jsonData["hotels"].([]any); ok {
			counts.Hotels = len(hotels)
			counts.Categories = append(counts.Categories, "accommodation")
		}
		if restaurants, ok := jsonData["restaurants"].([]any); ok {
			counts.Restaurants = len(restaurants)
			counts.Categories = append(counts.Categories, "dining")
		}
		if _, ok := jsonData["itinerary_response"]; ok {
			counts.HasItinerary = true
			counts.Categories = append(counts.Categories, "itinerary")
		}
		if _, ok := jsonData["itinerary_name"]; ok {
			counts.HasItinerary = true
			counts.Categories = append(counts.Categories, "itinerary")
		}
	} else {
		// Handle text response with pattern matching
		lowerResponse := strings.ToLower(response)

		// Count mentions of different content types
		if strings.Contains(lowerResponse, "hotel") || strings.Contains(lowerResponse, "accommodation") {
			counts.Hotels = 1
			counts.Categories = append(counts.Categories, "accommodation")
		}
		if strings.Contains(lowerResponse, "restaurant") || strings.Contains(lowerResponse, "dining") {
			counts.Restaurants = 1
			counts.Categories = append(counts.Categories, "dining")
		}
		if strings.Contains(lowerResponse, "attraction") || strings.Contains(lowerResponse, "visit") || strings.Contains(lowerResponse, "see") {
			counts.POIs = 1
			counts.Categories = append(counts.Categories, "attractions")
		}
		if strings.Contains(lowerResponse, "itinerary") || strings.Contains(lowerResponse, "plan") || strings.Contains(lowerResponse, "schedule") {
			counts.HasItinerary = true
			counts.Categories = append(counts.Categories, "itinerary")
		}
	}

	return counts
}

// CalculateComplexityScore calculates a complexity score from 1-10 based on session content
func CalculateComplexityScore(pois, hotels, restaurants, messageCount int, hasItinerary bool) int {
	score := 1

	// Base score from content count
	totalContent := pois + hotels + restaurants
	if totalContent > 20 {
		score += 3
	} else if totalContent > 10 {
		score += 2
	} else if totalContent > 5 {
		score++
	}

	// Bonus for having itinerary
	if hasItinerary {
		score += 2
	}

	// Bonus for message count (engagement)
	if messageCount > 20 {
		score += 2
	} else if messageCount > 10 {
		score++
	}

	// Bonus for content diversity
	contentTypes := 0
	if pois > 0 {
		contentTypes++
	}
	if hotels > 0 {
		contentTypes++
	}
	if restaurants > 0 {
		contentTypes++
	}
	if contentTypes >= 3 {
		score += 2
	} else if contentTypes >= 2 {
		score++
	}

	// Cap at 10
	if score > 10 {
		score = 10
	}

	return score
}

// CountMessagesByRole counts messages by user and assistant roles
func CountMessagesByRole(messages []locitypes.ConversationMessage) (userCount, assistantCount int) {
	for _, msg := range messages {
		switch msg.Role {
		case "user":
			userCount++
		case "assistant":
			assistantCount++
		}
	}
	return userCount, assistantCount
}

// CalculateAverageMessageLength calculates the average length of all messages
func CalculateAverageMessageLength(messages []locitypes.ConversationMessage) int {
	if len(messages) == 0 {
		return 0
	}

	totalLength := 0
	for _, msg := range messages {
		totalLength += len(msg.Content)
	}

	return totalLength / len(messages)
}

// CalculateEngagementLevel determines engagement level based on metrics
func CalculateEngagementLevel(messageCount int, duration time.Duration, complexityScore int) string {
	score := 0

	// Message count factor
	if messageCount > 15 {
		score += 3
	} else if messageCount > 8 {
		score += 2
	} else if messageCount > 3 {
		score++
	}

	// Duration factor (more than 10 minutes indicates engagement)
	if duration > 30*time.Minute {
		score += 3
	} else if duration > 10*time.Minute {
		score += 2
	} else if duration > 2*time.Minute {
		score++
	}

	// Complexity factor
	if complexityScore >= 8 {
		score += 2
	} else if complexityScore >= 5 {
		score++
	}

	// Determine level
	if score >= 6 {
		return "high"
	} else if score >= 3 {
		return "medium"
	}
	return "low"
}

// UniqueStringSlice removes duplicates from a string slice
func UniqueStringSlice(slice []string) []string {
	unique := make(map[string]bool)
	result := make([]string, 0)

	for _, item := range slice {
		if !unique[item] && item != "" {
			unique[item] = true
			result = append(result, item)
		}
	}

	return result
}

// TripStopRequest is one city of a multi-city request.
type TripStopRequest struct {
	CityName string
	Nights   int
	CityID   string
}

// TripTurn is how a trip-bound turn was routed before anything was charged.
type TripTurn struct {
	// Handled: the turn was answered as an edit. The handler sends Events,
	// charges no search and claims no run.
	Handled bool
	// Events go out in order; the last is terminal.
	Events []locitypes.StreamEvent
	// SessionTripID is the trip the turn's session already holds. Zero
	// until session follow-ups are routed.
	SessionTripID uuid.UUID
}

// ChatContext carries one chat turn through the pipeline.
type ChatContext struct {
	// Context for cancellation and timeouts
	Ctx context.Context

	// Input parameters
	UserID       uuid.UUID
	ProfileID    uuid.UUID
	CityName     string
	Message      string
	UserLocation *locitypes.UserLocation
	EventCh      chan<- locitypes.StreamEvent

	// RequestedSessionID, when non-nil, asks the stream to resume/continue an
	// existing session instead of minting a new one (client sends ChatRequest.session_id).
	RequestedSessionID uuid.UUID
	// ResumeToken, when set, requests replay of an interrupted stream; the client
	// dedups by event_id so replays never double-emit.
	ResumeToken string
	// TripID binds this stream to a persisted TripDraft (Slice 2). Optional.
	TripID uuid.UUID
	// HotelComparisonCapable says the caller renders hotel comparison reports
	// (ChatRequest.capabilities). A message with hotel links in it is only
	// answered with one for such a caller; an older one gets the answer it
	// always got.
	HotelComparisonCapable bool
	// TripEditCapable says the caller renders trip_edit and trip_pick events
	// (ChatRequest.capabilities lists CLIENT_CAPABILITY_TRIP_EDIT).
	TripEditCapable bool
	// SearchOnly is ChatRequest.intent == CHAT_INTENT_SEARCH: the user asked
	// for a search, never an edit of the bound trip.
	SearchOnly bool
	// RequestID is ChatRequest.request_id, the client's idempotency key for
	// replaying an edit turn.
	RequestID string
	// Timezone is ChatRequest.timezone, the device's IANA zone, "" when none.
	// Only a routed turn reads it, for "today" on a trip whose city has no
	// zone stored. Never stored or logged.
	Timezone string
	// FollowUpTripID is the session's trip this generation should refresh: a
	// session follow-up the edit path found nothing to change in. Set only by
	// the handler, from TripTurn.SessionTripID.
	FollowUpTripID uuid.UUID

	// Stops is a multi-city trip from the stop builder (ChatRequest.stops).
	// Two or more skip city extraction.
	Stops []TripStopRequest
	// SuggestOrder lets the planner reorder Stops.
	SuggestOrder bool
	// MultiCityCapable says the caller renders multi-city streams (ROUTE and
	// stop_index). Free text naming several cities only becomes a multi-city
	// trip for such a caller; an older one keeps its single-city answer.
	// Stops from the builder imply it.
	MultiCityCapable bool
	// CityFixed keeps CityName as set: a request that named several cities
	// and kept one is about that one, whatever the extractor reads first.
	CityFixed bool

	// The fields below are set by the multi-city orchestrator on the child run
	// it makes for each city; a request never sets them.

	// StopRun marks a child run: it never dispatches to multi-city again.
	StopRun bool
	// ParentSessionID is the trip's own session (the first city's) on every
	// later city's child run, so their sessions are filed under the trip.
	// Nil on the first city and on single-city turns.
	ParentSessionID uuid.UUID
	// PresetSessionID is the session id the child run creates (the route
	// named it before the city started generating).
	PresetSessionID uuid.UUID
	// PresetTripDays replaces the day count read from the message.
	PresetTripDays int
	// SuppressTripSave stops the child saving its own Trip: the parent trip
	// holds every city.
	SuppressTripSave bool

	// Derived/Generated fields populated during preparation
	SessionID       uuid.UUID
	CityID          uuid.UUID
	Domain          locitypes.DomainType
	CacheKey        string
	BasePreferences string

	// TripDays is how long this request is planned over, read from the
	// traveller's own words before the city extractor rewrote them. Never
	// zero: an unparseable request is planned over tripspan.DefaultDays,
	// because refusing to plan is a worse answer than planning a sample.
	TripDays int

	// TripDaysSource records how TripDays was decided (see tripspan.Source), so
	// a rising share of "default" reads as a parser gap rather than a shrug.
	TripDaysSource string

	// POITarget is how many places this turn asks the model for. It is in the
	// generation cache key, because it depends on the caller's plan: without
	// it, a free caller's forty places would be replayed to somebody paying
	// for fifty.
	POITarget int

	// Packet is the evidence this turn is allowed to speak from: real POI rows
	// retrieved before generation, enriched with crowd-verified facts and the
	// user's visit history. It is rendered into the prompt and kept afterwards
	// so the answer can be checked against it. Nil when retrieval is unavailable
	// or the city could not be resolved, in which case generation falls back to
	// its previous ungrounded behaviour.
	Packet *retrieval.ContextPacket

	// Verification is the result of checking the generated answer against
	// Packet. Populated during parsing, persisted once the interaction row
	// exists to attach it to.
	Verification retrieval.Verification

	// Profile is the preference profile this turn's prompts are rendered from.
	// Nil when personalisation is off for this user (BasePreferences then
	// carries at most the accessibility needs) — kept as the structured value because the
	// generation cache hashes the fields each part actually renders, not the
	// rendered text.
	Profile *locitypes.UserPreferenceProfileResponse
	// AccessibilityNeeds are the traveller's access needs, kept apart from
	// Profile because they are requirements, not personalisation: a traveller
	// with personalisation off (or in the control arm) still uses a
	// wheelchair. Nil when no needs are stored.
	AccessibilityNeeds *locitypes.AccessibilityNeeds

	// Cacheable says whether this turn's answers may be stored and replayed.
	// False for requests pinned to the present moment ("open now") and for the
	// nearby domain, which reads live rows from PostGIS rather than generating.
	Cacheable bool

	// PartOutcomes records, per answer part, where the text came from and what
	// it cost. Filled while the parts are streamed and read by the write path,
	// which persists only what the provider actually produced this turn.
	PartOutcomes map[string]PartOutcome
}

// PartOutcome is what one answer part cost and where it came from.
//
// ServedFrom is the cache layer that answered ("memory", "db") or "llm" when
// the provider did. ModelID is the model the request was planned on and
// ModelVersion the one the provider says answered; they differ when a chain
// fails over mid-request. PromptHash and the token counts are empty on a cache
// hit — nothing was rendered and nothing was spent.
type PartOutcome struct {
	ServedFrom   string
	CacheKey     string
	ModelID      string
	ModelVersion string
	PromptHash   string
	TokensIn     int
	TokensOut    int
}
