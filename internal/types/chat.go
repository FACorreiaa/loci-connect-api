package locitypes

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unicode"

	a "github.com/petar-dambovaliev/aho-corasick"

	"github.com/google/uuid"

	"google.golang.org/genai"
)

type LlmInteraction struct {
	ID                 uuid.UUID       `json:"id"`
	SessionID          uuid.UUID       `json:"session_id"`
	UserID             uuid.UUID       `json:"user_id"`
	ProfileID          uuid.UUID       `json:"profile_id"`
	CityName           string          `json:"city_name,omitempty"` // The city context for this interaction
	Prompt             string          `json:"prompt"`
	RequestPayload     json.RawMessage `json:"request_payload"`
	ResponseText       string          `json:"response"`
	ResponsePayload    json.RawMessage `json:"response_payload"`
	ModelUsed          string          `json:"model_name"`
	PromptTokens       int             `json:"prompt_tokens"`
	CompletionTokens   int             `json:"completion_tokens"`
	TotalTokens        int             `json:"total_tokens"`
	LatencyMs          int             `json:"latency_ms"`
	Timestamp          time.Time       `json:"timestamp"`
	ModelName          string          `json:"model"`
	Response           string          `json:"response_content"`
	Latitude           *float64        `json:"latitude"`
	Longitude          *float64        `json:"longitude"`
	Distance           *float64        `json:"distance"`
	PromptTokenCount   int             `json:"prompt_token_count"`
	ResponseTokenCount int             `json:"response_token_count"`

	// Cache and provenance columns (migration 0043). CacheKey is the short
	// hash over every part key of the request; CacheHit is true only when
	// every part was served from a cache. PromptHash is sha256 of the
	// rendered prompt(s) and Provider the upstream that answered.
	CacheKey    string `json:"cache_key,omitempty"`
	CacheHit    bool   `json:"cache_hit"`
	PromptHash  string `json:"prompt_hash,omitempty"`
	Provider    string `json:"provider,omitempty"`
	IsStreaming bool   `json:"is_streaming"`

	// Intent and SearchType are the intent columns from migration 0043. Intent
	// is the DomainType the request was routed as (general, itinerary,
	// activities, ...); SearchType names the answer parts that were planned for
	// it. Both had existed unwritten since 0043, which left the recents feed
	// with no way to tell a chat from a hotel search except by re-parsing the
	// prompt string. Only the user-facing chat stream sets them: an internal
	// POI lookup is not an activity anybody did.
	Intent     string `json:"intent,omitempty"`
	SearchType string `json:"search_type,omitempty"`

	// CityID is the resolved city for this turn. The column has existed since
	// the table was created and was never written, so every chat row carried a
	// city name and a NULL city id, and anything joining on the id found
	// nothing. Nil when the city could not be resolved.
	CityID *uuid.UUID `json:"city_id,omitempty"`
}

// LLMGeneration is one row of llm_generations: a single cached part of an
// answer (city summary, POI list, itinerary, ...) keyed by the inputs that
// produced it. See migration 0084 for the column semantics.
type LLMGeneration struct {
	CacheKey        string     `json:"cache_key"`
	TemplateVersion string     `json:"template_version"`
	Part            string     `json:"part"`
	Domain          string     `json:"domain"`
	ModelID         string     `json:"model_id"`
	ModelVersion    string     `json:"model_version"`
	PromptHash      string     `json:"prompt_hash"`
	City            string     `json:"city"`
	CityID          *uuid.UUID `json:"city_id,omitempty"`
	Response        string     `json:"response"`
	PacketID        string     `json:"packet_id"`
	TokensIn        int        `json:"tokens_in"`
	TokensOut       int        `json:"tokens_out"`
	CreatedAt       time.Time  `json:"created_at"`
	ExpiresAt       time.Time  `json:"expires_at"`
	HitCount        int        `json:"hit_count"`
	LastHitAt       *time.Time `json:"last_hit_at,omitempty"`
}

type AIItineraryResponse struct {
	ItineraryName      string            `json:"itinerary_name"`
	OverallDescription string            `json:"overall_description"`
	PointsOfInterest   []POIDetailedInfo `json:"points_of_interest"`
	Restaurants        []POIDetailedInfo `json:"restaurants,omitempty"`
	Bars               []POIDetailedInfo `json:"bars,omitempty"`

	// PlannedDays is how many days this itinerary covers. Set from the
	// duration parsed out of the request, never from whatever the model wrote
	// in its day numbers.
	PlannedDays int `json:"planned_days,omitempty"`
}

type GeneralCityData struct {
	City            string  `json:"city"`
	Country         string  `json:"country"`
	StateProvince   string  `json:"state_province,omitempty"`
	Description     string  `json:"description"`
	CenterLatitude  float64 `json:"center_latitude,omitempty"`
	CenterLongitude float64 `json:"center_longitude,omitempty"`
	Population      string  `json:"population"`
	Area            string  `json:"area"`
	Timezone        string  `json:"timezone"`
	Language        string  `json:"language"`
	Weather         string  `json:"weather"`
	Attractions     string  `json:"attractions"`
	History         string  `json:"history"`
}

type AiCityResponse struct {
	GeneralCityData     GeneralCityData          `json:"general_city_data"`
	PointsOfInterest    []POIDetailedInfo        `json:"points_of_interest,omitempty"` // omitempty: don't send null/empty for incremental updates
	AIItineraryResponse AIItineraryResponse      `json:"itinerary_response"`
	Hotels              []HotelDetailedInfo      `json:"hotels,omitempty"`
	Restaurants         []RestaurantDetailedInfo `json:"restaurants,omitempty"`
	Activities          []POIDetailedInfo        `json:"activities,omitempty"`
	// Gastronomy is the city's typical gastronomy, generated alongside
	// itinerary and general answers. Nil for other domains and when its
	// generation failed; it never fails the answer it rides on.
	Gastronomy *CityGastronomy `json:"gastronomy,omitempty"`
	SessionID  uuid.UUID       `json:"session_id"`
}

type GenAIResponse struct {
	SessionID            string            `json:"session_id"`
	LlmInteractionID     uuid.UUID         `json:"llm_interaction_id"`
	City                 string            `json:"city,omitempty"`
	Country              string            `json:"country,omitempty"`
	StateProvince        string            `json:"state_province,omitempty"` // New
	CityDescription      string            `json:"city_description,omitempty"`
	Latitude             float64           `json:"latitude,omitempty"`  // New: for city center
	Longitude            float64           `json:"longitude,omitempty"` // New: for city center
	ItineraryName        string            `json:"itinerary_name,omitempty"`
	ItineraryDescription string            `json:"itinerary_description,omitempty"`
	GeneralPOI           []POIDetailedInfo `json:"general_poi,omitempty"`
	PersonalisedPOI      []POIDetailedInfo `json:"personalised_poi,omitempty"` // Consider changing to []PersonalizedPOIDetail
	POIDetailedInfo      []POIDetailedInfo `json:"poi_detailed_info,omitempty"`
	Err                  error             `json:"-"`
	ModelName            string            `json:"model_name"`
	Prompt               string            `json:"prompt"`
	Response             string            `json:"response"`
}

type AIRequestPayloadForLog struct {
	ModelName        string                       `json:"model_name"`
	GenerationConfig *genai.GenerateContentConfig `json:"generation_config,omitempty"`
	Content          *genai.Content               `json:"content"` // The actual content sent (prompt)
	// You could add other things like "tools" if you use function calling
}

type ChatTurn struct { // You might not need this explicit struct if directly using []*genai.Content
	Role  string       `json:"role"` // "user" or "model"
	Parts []genai.Part `json:"parts"`
}

type UserLocation struct {
	UserLat        float64 `json:"user_lat"`
	UserLon        float64 `json:"user_lon"`
	SearchRadiusKm float64 // Radius in kilometers for searching nearby POIs
}

type UserSavedItinerary struct {
	ID                     uuid.UUID  `json:"id"`
	UserID                 uuid.UUID  `json:"user_id"`
	SourceLlmInteractionID *uuid.UUID `json:"source_llm_interaction_id,omitempty"` // Nullable UUID for source LLM
	SessionID              *uuid.UUID `json:"session_id,omitempty"`                // Nullable UUID for chat session
	PrimaryCityID          *uuid.UUID `json:"primary_city_id,omitempty"`           // Nullable UUID for primary city
	Title                  string     `json:"title"`
	Description            *string    `json:"description"`             // Nullable text
	MarkdownContent        string     `json:"markdown_content"`        // Markdown content
	Tags                   []string   `json:"tags"`                    // Tags
	EstimatedDurationDays  *int32     `json:"estimated_duration_days"` // Nullable int32
	EstimatedCostLevel     *int32     `json:"estimated_cost_level"`    // Nullable int32
	IsPublic               bool       `json:"is_public"`               // Indicates if public
	CreatedAt              time.Time  `json:"created_at"`
	UpdatedAt              time.Time  `json:"updated_at"`
}

type UpdateItineraryRequest struct {
	Title                 *string  `json:"title,omitempty"`
	Description           *string  `json:"description,omitempty"` // If nil, means no change. If empty string, means clear description.
	Tags                  []string `json:"tags,omitempty"`        // If nil, no change. If empty slice, clear tags.
	EstimatedDurationDays *int32   `json:"estimated_duration_days,omitempty"`
	EstimatedCostLevel    *int32   `json:"estimated_cost_level,omitempty"`
	IsPublic              *bool    `json:"is_public,omitempty"`
	MarkdownContent       *string  `json:"markdown_content,omitempty"`
}

type PaginatedUserItinerariesResponse struct {
	Itineraries  []UserSavedItinerary `json:"itineraries"`
	TotalRecords int                  `json:"total_records"`
	Page         int                  `json:"page"`
	PageSize     int                  `json:"page_size"`
}

type PaginatedUserPOIsResponse struct {
	POIs         []POIDetailedInfo `json:"pois"`
	TotalRecords int               `json:"total_records"`
	Page         int               `json:"page"`
	PageSize     int               `json:"page_size"`
}

type BookmarkRequest struct {
	LlmInteractionID *uuid.UUID `json:"llm_interaction_id,omitempty"` // Optional - if provided, use this specific interaction
	SessionID        *uuid.UUID `json:"session_id,omitempty"`         // Optional - if provided, use latest interaction from this session
	PrimaryCityID    *uuid.UUID `json:"primary_city_id,omitempty"`    // Optional - if provided, use this
	PrimaryCityName  string     `json:"primary_city_name"`            // City name to look up if PrimaryCityID not provided
	Title            string     `json:"title"`
	Description      *string    `json:"description"` // Optional
	Tags             []string   `json:"tags"`        // Optional
	IsPublic         *bool      `json:"is_public"`   // Optional
	POIID            *uuid.UUID `json:"poi_id,omitempty"`
	ItineraryID      *uuid.UUID `json:"itinerary_id,omitempty"`
}

type ChatMessage struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	Timestamp time.Time
	Role      string
	Content   string
}

type POIDetailrequest struct {
	CityName  string  `json:"city_name"` // e.g., "New York"
	Latitude  float64 `json:"latitude"`  // e.g., 40.7128
	Longitude float64 `json:"longitude"` // e.g., -74.0060
}

type POIFilter struct {
	Location GeoPoint `json:"location"` // e.g., "restaurant", "hotel", "bar"
	Radius   float64  `json:"radius"`   // Radius in kilometers for filtering POIs
	Category string   `json:"category"` // e.g., "restaurant", "hotel", "bar"
	// Categories narrows to places whose category is any of these, ignoring
	// case. Callers pass them lowercased. It is what "somewhere to eat" needs:
	// categories are free text written at generation time, so one meal spot
	// is a "restaurant", the next a "Cafe". Combined with Category by AND.
	Categories []string `json:"categories,omitempty"`
	// Limit caps how many of the nearest matches are returned, applied in SQL
	// after ordering by distance. Zero means no cap.
	Limit int `json:"limit,omitempty"`
}

type GeoPoint struct {
	Latitude  float64 `json:"latitude"`  // Latitude of the point
	Longitude float64 `json:"longitude"` // Longitude of the point
}
type SearchPOIRequest struct {
	Query      string   `json:"query"` // The search query text
	CityName   string   `json:"city"`
	Latitude   float64  `json:"lat"`
	Longitude  float64  `json:"lon"`
	RadiusKm   float64  `json:"radius_km"`   // Optional, for filtering POIs within a certain radius
	SearchText string   `json:"search_text"` // Optional, for searching by name or description
	SearchTags []string `json:"search_tags"` // Optional, for filtering by tags
	SearchType string   `json:"search_type"` // Optional, e.g., "restaurant", "hotel", "bar"
	SortBy     string   `json:"sort_by"`     // Optional, e.g., "rating", "distance"
	SortOrder  string   `json:"sort_order"`  // Optional, e.g., "asc", "desc"
	MinRating  float64  `json:"min_rating"`  // Optional, for filtering by minimum rating
	MinPrice   string   `json:"min_price"`   // Optional, for filtering by minimum price range
	MinGuests  int32    `json:"min_guests"`  // Optional, for filtering by minimum number of guests (for restaurants)
}

type HotelUserPreferences struct {
	NumberOfGuests      int32     `json:"number_of_guests"`
	PreferredCategories string    `json:"preferred_category"`    // e.g., "budget", "luxury"
	PreferredTags       []string  `json:"preferredTags"`         // e.g., ["pet-friendly", "free wifi"]
	MaxPriceRange       string    `json:"preferred_price_range"` // e.g., "$", "$$"
	MinRating           float64   `json:"preferred_rating"`      // e.g., 4.0
	NumberOfNights      int64     `json:"number_of_nights"`
	NumberOfRooms       int32     `json:"number_of_rooms"`
	PreferredCheckIn    time.Time `json:"preferred_check_in"`
	PreferredCheckOut   time.Time `json:"preferred_check_out"`
	SearchRadiusKm      float64   `json:"search_radius_km"` // Optional, for filtering hotels within a certain radius
}

type HotelDetailedInfo struct {
	ID               uuid.UUID `json:"id"`
	City             string    `json:"city"`
	Name             string    `json:"name"`
	Latitude         float64   `json:"latitude"`
	Longitude        float64   `json:"longitude"`
	Category         string    `json:"category"` // e.g., "Hotel", "Hostel"
	Description      string    `json:"description"`
	Address          string    `json:"address"`
	PhoneNumber      *string   `json:"phone_number"`
	Website          *string   `json:"website"`
	OpeningHours     *string   `json:"opening_hours"`
	PriceRange       *string   `json:"price_range"`
	Rating           float64   `json:"rating"`
	Tags             []string  `json:"tags"`
	Images           []string  `json:"images"`
	LlmInteractionID uuid.UUID `json:"llm_interaction_id"`
	Err              error     `json:"-"` // Not serialized

	// Grounded reports whether this hotel was cited from an evidence packet
	// rather than recalled by the model. See POIDetailedInfo.Grounded.
	Grounded bool `json:"grounded,omitempty"`
}

// UnmarshalJSON implements custom JSON unmarshaling for HotelDetailedInfo
// to handle fields that can be either string or number from LLM responses
func (h *HotelDetailedInfo) UnmarshalJSON(data []byte) error {
	type Alias HotelDetailedInfo
	aux := &struct {
		PriceRange   json.RawMessage `json:"price_range"`
		Rating       json.RawMessage `json:"rating"`
		OpeningHours json.RawMessage `json:"opening_hours"`
		*Alias
	}{
		Alias: (*Alias)(h),
	}

	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}

	// Handle PriceRange field (can be string or number)
	if len(aux.PriceRange) > 0 && string(aux.PriceRange) != "null" {
		var prStr string
		if err := json.Unmarshal(aux.PriceRange, &prStr); err == nil {
			h.PriceRange = &prStr
		} else {
			var prNum json.Number
			if err := json.Unmarshal(aux.PriceRange, &prNum); err == nil {
				s := prNum.String()
				h.PriceRange = &s
			}
		}
	}

	// Handle Rating field (can be string or number)
	if len(aux.Rating) > 0 && string(aux.Rating) != "null" {
		var rFloat float64
		if err := json.Unmarshal(aux.Rating, &rFloat); err == nil {
			h.Rating = rFloat
		} else {
			var rStr string
			if err := json.Unmarshal(aux.Rating, &rStr); err == nil {
				// Try to parse as float, ignore error
				var parsed float64
				if _, scanErr := json.Number(rStr).Float64(); scanErr == nil {
					parsed, _ = json.Number(rStr).Float64()
					h.Rating = parsed
				}
			}
		}
	}

	// Handle OpeningHours field (can be string or object)
	if len(aux.OpeningHours) > 0 && string(aux.OpeningHours) != "null" {
		var ohStr string
		if err := json.Unmarshal(aux.OpeningHours, &ohStr); err == nil {
			h.OpeningHours = &ohStr
		} else {
			// If it's an object, just stringify it
			h.OpeningHours = nil
		}
	}

	return nil
}

type HotelPreferenceRequest struct {
	City        string               `json:"city"`
	Lat         float64              `json:"lat"`
	Lon         float64              `json:"lon"`
	Preferences HotelUserPreferences `json:"preferences"`
	Distance    float64              `json:"distance"` // Optional, for filtering hotels within a certain radius
}

type RestaurantUserPreferences struct {
	PreferredCuisine    string
	PreferredPriceRange string
	DietaryRestrictions string
	Ambiance            string
	SpecialFeatures     string
}

type RestaurantDetailedInfo struct {
	ID               uuid.UUID `json:"id"`
	City             string    `json:"city"`
	Name             string    `json:"name"`
	Latitude         float64   `json:"latitude"`
	Longitude        float64   `json:"longitude"`
	Category         string    `json:"category"`
	Description      string    `json:"description"`
	Address          *string   `json:"address"`
	Website          *string   `json:"website"`
	PhoneNumber      *string   `json:"phone_number"`
	OpeningHours     *string   `json:"opening_hours"`
	PriceLevel       *string   `json:"price_level"`  // Changed to *string
	CuisineType      *string   `json:"cuisine_type"` // Changed to *string
	Tags             []string  `json:"tags"`
	Images           []string  `json:"images"`
	Rating           float64   `json:"rating"`
	LlmInteractionID uuid.UUID `json:"llm_interaction_id"`
	Err              error     `json:"-"`

	// Grounded reports whether this restaurant was cited from an evidence packet
	// rather than recalled by the model. See POIDetailedInfo.Grounded.
	Grounded bool `json:"grounded,omitempty"`
}

// Context-aware chat types
type ChatContextType string

const (
	ContextHotels      ChatContextType = "hotels"
	ContextRestaurants ChatContextType = "restaurants"
	ContextItineraries ChatContextType = "itineraries"
	ContextGeneral     ChatContextType = "general"
)

type StartChatRequest struct {
	CityName       string          `json:"city_name"`
	ContextType    ChatContextType `json:"context_type"`
	InitialMessage string          `json:"initial_message,omitempty"`
}

type ContinueChatRequest struct {
	Message     string          `json:"message"`
	CityName    string          `json:"city_name,omitempty"`
	ContextType ChatContextType `json:"context_type"`
}

//

// Aho-Corasick matchers for intent classification
var (
	intentAddBuilder = a.NewAhoCorasickBuilder(a.Opts{
		AsciiCaseInsensitive: true,
		MatchOnlyWholeWords:  true,
	})
	intentAddMatcher = intentAddBuilder.Build([]string{"add", "include", "visit"})

	intentRemoveBuilder = a.NewAhoCorasickBuilder(a.Opts{
		AsciiCaseInsensitive: true,
		MatchOnlyWholeWords:  true,
	})
	intentRemoveMatcher = intentRemoveBuilder.Build([]string{"remove", "delete", "skip"})

	intentQuestionBuilder = a.NewAhoCorasickBuilder(a.Opts{
		AsciiCaseInsensitive: true,
		MatchOnlyWholeWords:  true,
	})
	intentQuestionMatcher = intentQuestionBuilder.Build([]string{"what", "where", "how", "why", "when"})
)

// Aho-Corasick single matcher for domain detection
var (
	domainMatcherBuilder = a.NewAhoCorasickBuilder(a.Opts{
		AsciiCaseInsensitive: true,
		MatchOnlyWholeWords:  true,
	})

	domainMatcher = domainMatcherBuilder.Build([]string{
		// Nearby/Proximity keywords (highest priority)
		"nearby", "near", "close", "around", "nearme", "kilometer", "kilometers", "km", "mile", "miles", "radius", "distance",
		// Accommodation keywords
		"hotel", "hotels", "hostel", "hostels", "accommodation", "stay", "sleep", "room", "rooms",
		"booking", "bookings", "airbnb", "lodge", "resort", "resorts", "guesthouse", "guesthouses",
		// Dining keywords
		"restaurant", "restaurants", "eat", "dine", "meal", "meals",
		"drink", "drinks", "cafe", "cafes", "bar", "bars", "lunch", "dinner", "breakfast", "brunch",
		// Gastronomy keywords
		"gastronomy", "gastronomic", "food", "foods", "cuisine", "cuisines", "dish", "dishes",
		"specialty", "specialties", "speciality", "specialities", "delicacy", "delicacies", "foodie",
		// Activities keywords
		"activity", "activities", "museum", "museums", "park", "parks", "attraction", "attractions", "tour", "tours", "visit",
		"see", "do", "experience", "experiences", "adventure", "adventures", "shopping", "nightlife",
		// Itinerary keywords
		"itinerary", "itineraries", "plan", "plans", "schedule", "trip", "trips", "day", "week",
		"journey", "journeys", "route", "routes", "organize", "arrange",
	})

	// Map keywords to their respective domains
	keywordToDomain = map[string]DomainType{
		// Nearby/Proximity
		"nearby": DomainNearby, "near": DomainNearby, "close": DomainNearby, "around": DomainNearby,
		"nearme": DomainNearby, "kilometer": DomainNearby, "kilometers": DomainNearby, "km": DomainNearby,
		"mile": DomainNearby, "miles": DomainNearby, "radius": DomainNearby, "distance": DomainNearby,
		// Accommodation
		"hotel": DomainAccommodation, "hotels": DomainAccommodation,
		"hostel": DomainAccommodation, "hostels": DomainAccommodation,
		"accommodation": DomainAccommodation, "stay": DomainAccommodation,
		"sleep": DomainAccommodation, "room": DomainAccommodation, "rooms": DomainAccommodation,
		"booking": DomainAccommodation, "bookings": DomainAccommodation, "airbnb": DomainAccommodation,
		"lodge": DomainAccommodation, "resort": DomainAccommodation, "resorts": DomainAccommodation,
		"guesthouse": DomainAccommodation, "guesthouses": DomainAccommodation,
		// Dining
		"restaurant": DomainDining, "restaurants": DomainDining,
		"eat": DomainDining, "dine": DomainDining,
		"meal": DomainDining, "meals": DomainDining,
		"drink": DomainDining, "drinks": DomainDining, "cafe": DomainDining, "cafes": DomainDining,
		"bar": DomainDining, "bars": DomainDining, "lunch": DomainDining,
		"dinner": DomainDining, "breakfast": DomainDining,
		"brunch": DomainDining,
		// Gastronomy: what a place eats, not where to book a table. "food in
		// Madeira" and "gastronomy in Madeira" are the same request.
		"gastronomy": DomainGastronomy, "gastronomic": DomainGastronomy,
		"food": DomainGastronomy, "foods": DomainGastronomy, "foodie": DomainGastronomy,
		"cuisine": DomainGastronomy, "cuisines": DomainGastronomy,
		"dish": DomainGastronomy, "dishes": DomainGastronomy,
		"specialty": DomainGastronomy, "specialties": DomainGastronomy,
		"speciality": DomainGastronomy, "specialities": DomainGastronomy,
		"delicacy": DomainGastronomy, "delicacies": DomainGastronomy,
		// Activities
		"activity": DomainActivities, "activities": DomainActivities, "museum": DomainActivities, "museums": DomainActivities,
		"park": DomainActivities, "parks": DomainActivities, "attraction": DomainActivities, "attractions": DomainActivities,
		"tour": DomainActivities, "tours": DomainActivities, "visit": DomainActivities,
		"see": DomainActivities, "do": DomainActivities,
		"experience": DomainActivities, "experiences": DomainActivities, "adventure": DomainActivities, "adventures": DomainActivities,
		"shopping": DomainActivities, "nightlife": DomainActivities,
		// Itinerary
		"itinerary": DomainItinerary, "itineraries": DomainItinerary, "plan": DomainItinerary, "plans": DomainItinerary,
		"schedule": DomainItinerary, "trip": DomainItinerary, "trips": DomainItinerary,
		"day": DomainItinerary, "week": DomainItinerary,
		"journey": DomainItinerary, "journeys": DomainItinerary, "route": DomainItinerary, "routes": DomainItinerary,
		"organize": DomainItinerary, "arrange": DomainItinerary,
	}

	// Priority order for domain selection when multiple domains match
	domainPriority = map[DomainType]int{
		DomainNearby:        0, // Highest priority - location-based queries
		DomainItinerary:     1,
		DomainAccommodation: 2,
		DomainDining:        3, // "food restaurants" is a restaurant search
		DomainGastronomy:    4,
		DomainActivities:    5,
		DomainGeneral:       6, // Lowest priority
	}
)

type SimpleIntentClassifier struct{}

func (c *SimpleIntentClassifier) Classify(_ context.Context, message string) (IntentType, error) {
	message = strings.ToLower(message)

	// Check for add/include/visit intent
	iter := intentAddMatcher.Iter(message)
	if iter.Next() != nil {
		return IntentAddPOI, nil
	}

	// Check for remove/delete/skip intent
	iter = intentRemoveMatcher.Iter(message)
	if iter.Next() != nil {
		return IntentRemovePOI, nil
	}

	// Check for question intent
	iter = intentQuestionMatcher.Iter(message)
	if iter.Next() != nil {
		return IntentAskQuestion, nil
	}

	return IntentModifyItinerary, nil // Default intent
}

// DomainDetector detects the primary domain from user queries
type DomainDetector struct{}

// whatToEatRE catches the one gastronomy phrasing that is built from a
// dining keyword: "what to eat in Porto" asks what the food is, not where to
// book, while "where to eat" stays a restaurant search.
var whatToEatRE = regexp.MustCompile(`\bwhat (?:to|should (?:i|we)|do (?:people|locals)) eat\b`)

func (d *DomainDetector) DetectDomain(_ context.Context, message string) DomainType {
	message = strings.ToLower(message)
	if whatToEatRE.MatchString(message) {
		if d := tokenScanDomain(message); d == DomainDining || domainPriority[d] >= domainPriority[DomainGastronomy] {
			return DomainGastronomy
		}
	}

	// Scan the message ONCE with the single matcher
	matches := domainMatcher.FindAll(message)

	if len(matches) == 0 {
		return tokenScanDomain(message)
	}

	// If multiple matches found, select the highest priority domain
	bestDomain := DomainGeneral
	bestPriority := 999

	seen := make(map[DomainType]bool)
	for _, match := range matches {
		matchedWord := message[match.Start():match.End()]
		domain := keywordToDomain[matchedWord]

		// Skip if we've already processed this domain
		if seen[domain] {
			continue
		}
		seen[domain] = true

		priority := domainPriority[domain]
		if priority < bestPriority {
			bestPriority = priority
			bestDomain = domain
		}
	}

	if bestDomain == DomainGastronomy {
		return tokenScanDomain(message)
	}
	return bestDomain
}

// RecentInteraction represents a recent user interaction with cities and POIs
type RecentInteraction struct {
	ID           uuid.UUID                `json:"id"`
	UserID       uuid.UUID                `json:"user_id"`
	CityName     string                   `json:"city_name"`
	CityID       *uuid.UUID               `json:"city_id,omitempty"`
	Prompt       string                   `json:"prompt"`
	ResponseText string                   `json:"response,omitempty"`
	ModelUsed    string                   `json:"model_name"`
	LatencyMs    int                      `json:"latency_ms"`
	CreatedAt    time.Time                `json:"created_at"`
	POIs         []POIDetailedInfo        `json:"pois,omitempty"`
	Hotels       []HotelDetailedInfo      `json:"hotels,omitempty"`
	Restaurants  []RestaurantDetailedInfo `json:"restaurants,omitempty"`
}

// RecentInteractionsResponse groups interactions by city
type RecentInteractionsResponse struct {
	Cities  []CityInteractions `json:"cities"`
	Total   int                `json:"total"`
	Page    int                `json:"page"`
	Limit   int                `json:"limit"`
	HasMore bool               `json:"has_more"`
}

// CityInteractions groups interactions for a specific city
type CityInteractions struct {
	CityName         string              `json:"city_name"`
	SessionID        uuid.UUID           `json:"session_id"`
	Interactions     []RecentInteraction `json:"interactions"`
	POICount         int                 `json:"poi_count"`
	LastActivity     time.Time           `json:"last_activity"`
	SessionIDs       []uuid.UUID         `json:"session_ids"` // Changed from SessionID
	Title            string              `json:"title"`
	TotalFavorites   *int                `json:"total_favorites,omitempty"`
	TotalItineraries *int                `json:"total_itineraries,omitempty"`
}

// RecentInteractionsFilter defines filters for recent interactions
type RecentInteractionsFilter struct {
	SortBy          string `json:"sort_by"`          // last_activity, city_name, interaction_count, poi_count
	SortOrder       string `json:"sort_order"`       // asc, desc
	Search          string `json:"search"`           // Search term for city name
	MinInteractions int    `json:"min_interactions"` // Minimum number of interactions
	MaxInteractions int    `json:"max_interactions"` // Maximum number of interactions
}

// ActivityKind is what produced one row of the recents activity feed.
type ActivityKind string

const (
	// ActivityKindPrompt is one thing the user asked for: a chat turn, a
	// discover search, an itinerary or activity request. One row of
	// llm_interactions, written by the unified chat stream.
	ActivityKindPrompt ActivityKind = "prompt"
	// ActivityKindSavedItinerary is a row of user_saved_itineraries.
	ActivityKindSavedItinerary ActivityKind = "saved_itinerary"
	// ActivityKindFavourite is a row of user_favorites.
	ActivityKindFavourite ActivityKind = "favourite"
	// ActivityKindTripEdit is a trip with an auto-applied AI edit: one row per
	// trip, dated by its newest edit. It comes from trip_snapshots, not from
	// llm_interactions, and only when the request asks for it.
	ActivityKindTripEdit ActivityKind = "trip_edit"
)

// ActivityEntry is one entry of the recents feed, whichever table it came from.
//
// The feed exists because grouping by city — what the recents repository did
// and still does for the city view — cannot answer "what did I do", only "where
// have I been". Every field here is what a feed row needs to render itself and
// link back to the thing it describes; nothing more is read.
type ActivityEntry struct {
	Kind ActivityKind `json:"kind"`
	ID   string       `json:"id"`
	// RefID is what the client navigates with: the chat session id for a prompt
	// or a saved itinerary, the item id for a favourite.
	RefID string `json:"ref_id,omitempty"`
	// Detail narrows the kind. For a prompt it is the DomainType it was routed
	// as; for a favourite it is the content type (poi, hotel, restaurant,
	// itinerary); for a saved itinerary it is always "itinerary".
	Detail     string    `json:"detail,omitempty"`
	CityName   string    `json:"city_name,omitempty"`
	CityID     string    `json:"city_id,omitempty"`
	Label      string    `json:"label"`
	OccurredAt time.Time `json:"occurred_at"`
}

// ActivityFeedFilter narrows the feed. Every field is optional; the zero value
// asks for everything.
type ActivityFeedFilter struct {
	// Kinds limits to feed kinds ("prompt", "saved_itinerary", "favourite", "trip_edit").
	Kinds []string `json:"kinds,omitempty"`
	// Details limits to detail values — the domain of a prompt, the content
	// type of a favourite. Applied after Kinds, and independently of it.
	Details []string `json:"details,omitempty"`
	// Search matches the label, case-insensitively.
	Search string `json:"search,omitempty"`
	// Since and Until bound OccurredAt. Zero means unbounded.
	Since time.Time `json:"since,omitempty"`
	Until time.Time `json:"until,omitempty"`
	// CityName matches exactly, case-insensitively.
	CityName string `json:"city_name,omitempty"`
	// Ascending flips the default newest-first ordering.
	Ascending bool `json:"ascending,omitempty"`
	// IncludeTripEdits adds the trip_edit branch. Off, the feed is what it was
	// before auto-applied edits existed.
	IncludeTripEdits bool `json:"include_trip_edits,omitempty"`
}

// tokenScanDomain picks the domain by splitting the message into words, with
// a naive singular fallback. It is the detector's fallback when the matcher
// finds nothing, and the check behind a gastronomy verdict: the matcher can
// miss a keyword that directly follows another ("food restaurants" reports
// only "food"), which would turn a restaurant search into a gastronomy one.
func tokenScanDomain(message string) DomainType {
	// Fallback: lightweight token scan with simple singularization to catch forms
	bestDomain := DomainGeneral
	bestPriority := 999
	seen := make(map[DomainType]bool)
	for _, token := range strings.FieldsFunc(message, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if token == "" {
			continue
		}
		candidates := []string{token}
		if before, ok := strings.CutSuffix(token, "s"); ok {
			candidates = append(candidates, before)
		}
		for _, c := range candidates {
			if domain, ok := keywordToDomain[c]; ok {
				if seen[domain] {
					continue
				}
				seen[domain] = true
				priority := domainPriority[domain]
				if priority < bestPriority {
					bestPriority = priority
					bestDomain = domain
				}
			}
		}
	}
	return bestDomain
}
