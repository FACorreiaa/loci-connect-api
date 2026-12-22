package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/FACorreiaa/go-utils/pkg/util"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	generativeAI "github.com/FACorreiaa/go-genai-sdk/v2/lib"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/common"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/db"
)

var (
	_ Repository = (*RepositoryImpl)(nil)

	responsePrefixPatterns = []string{
		`\[itinerary\]\s*`,
		`\[city_data\]\s*`,
		`\[restaurants\]\s*`,
		`\[hotels\]\s*`,
		`\[activities\]\s*`,
		`\[pois\]\s*`,
		`\[general_pois\]\s*`,
		`\[personalized_pois\]\s*`,
	}
	responsePrefixREs = compileResponsePrefixREs()
	jsonMarkdownRE    = regexp.MustCompile("(?s)```json\\s*(.*)\\s*```")

	// promptWrapperRE matches the prompt the unified stream persists
	// ("Unified Chat Stream - Domain: itinerary, Message: ...") so history
	// shows the user's own words rather than the wrapper.
	promptWrapperRE = regexp.MustCompile(`(?is)^Unified Chat Stream - Domain:\s*[a-z_]+,\s*Message:\s*(.+)$`)

	// responseSectionRE matches a section header line ("[itinerary]") in a
	// multi-part response blob persisted by the unified stream. Sections are
	// written from a map range, so their order is not stable.
	responseSectionRE = regexp.MustCompile(`(?m)^\[([a-z_]+)\]\s*$`)

	// responseSectionOrder is the preference order for which section of a
	// multi-part response is rendered in the chat history.
	responseSectionOrder = []string{
		"itinerary",
		"general_pois",
		"personalized_pois",
		"pois",
		"city_data",
		"hotels",
		"restaurants",
		"activities",
	}
)

// stripPromptWrapper returns the user's message from a persisted unified
// stream prompt, or the prompt unchanged when it is not wrapped.
func stripPromptWrapper(prompt string) string {
	if m := promptWrapperRE.FindStringSubmatch(prompt); m != nil {
		return strings.TrimSpace(m[1])
	}
	return prompt
}

// splitResponseSections splits a multi-part response blob into tag -> body.
// It returns nil when the response holds no section header lines.
func splitResponseSections(response string) map[string]string {
	matches := responseSectionRE.FindAllStringSubmatchIndex(response, -1)
	if len(matches) == 0 {
		return nil
	}
	sections := make(map[string]string, len(matches))
	for i, m := range matches {
		tag := response[m[2]:m[3]]
		bodyStart := m[1]
		bodyEnd := len(response)
		if i+1 < len(matches) {
			bodyEnd = matches[i+1][0]
		}
		sections[tag] = strings.TrimSpace(response[bodyStart:bodyEnd])
	}
	return sections
}

func compileResponsePrefixREs() []*regexp.Regexp {
	res := make([]*regexp.Regexp, len(responsePrefixPatterns))
	for i, pattern := range responsePrefixPatterns {
		res[i] = regexp.MustCompile(`(?i)^` + pattern)
	}
	return res
}

// PgxPool abstracts pgxpool.Pool for testing.
type PgxPool interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

var _ PgxPool = (*pgxpool.Pool)(nil)

type Repository interface {
	SaveInteraction(ctx context.Context, interaction locitypes.LlmInteraction) (uuid.UUID, error)
	SaveLlmSuggestedPOIsBatch(ctx context.Context, pois []locitypes.POIDetailedInfo, userID, searchProfileID, llmInteractionID, cityID uuid.UUID) error
	GetLlmSuggestedPOIsByInteractionSortedByDistance(ctx context.Context, llmInteractionID, cityID uuid.UUID, userLocation locitypes.UserLocation) ([]locitypes.POIDetailedInfo, error)
	AddChatToBookmark(ctx context.Context, itinerary *locitypes.UserSavedItinerary) (uuid.UUID, error)
	GetBookmarkedItineraries(ctx context.Context, userID uuid.UUID, page, limit int) (*locitypes.PaginatedUserItinerariesResponse, error)
	RemoveChatFromBookmark(ctx context.Context, userID, itineraryID uuid.UUID) error
	GetInteractionByID(ctx context.Context, interactionID uuid.UUID) (*locitypes.LlmInteraction, error)
	GetLatestInteractionBySessionID(ctx context.Context, sessionID uuid.UUID) (*locitypes.LlmInteraction, error)
	SessionForInteraction(ctx context.Context, userID, interactionID uuid.UUID) (*uuid.UUID, error)

	// Session methods
	CreateSession(ctx context.Context, session locitypes.ChatSession) error
	GetSession(ctx context.Context, sessionID uuid.UUID) (*locitypes.ChatSession, error)
	GetUserChatSessions(ctx context.Context, userID uuid.UUID, page, limit int) (*locitypes.ChatSessionsResponse, error)
	UpdateSession(ctx context.Context, session locitypes.ChatSession) error
	AddMessageToSession(ctx context.Context, sessionID uuid.UUID, message locitypes.ConversationMessage) error

	//
	SaveSinglePOI(ctx context.Context, poi locitypes.POIDetailedInfo, userID, cityID, llmInteractionID uuid.UUID) (uuid.UUID, error)
	GetPOIsBySessionSortedByDistance(ctx context.Context, userID, sessionID, cityID uuid.UUID, userLocation locitypes.UserLocation) ([]locitypes.POIDetailedInfo, error)
	GetOrCreatePOI(ctx context.Context, tx pgx.Tx, POIDetailedInfo locitypes.POIDetailedInfo, cityID, sourceInteractionID uuid.UUID) (uuid.UUID, error)
	SaveItineraryPOIs(ctx context.Context, itineraryID uuid.UUID, pois []locitypes.POIDetailedInfo) error

	// RAG
	// SaveInteractionWithEmbedding(ctx context.Context, interaction locitypes.LlmInteraction, embedding []float32) (uuid.UUID, error)
	// FindSimilarInteractions(ctx context.Context, queryEmbedding []float32, limit int, threshold float32) ([]locitypes.LlmInteraction, error)
}

//revive:disable-next-line:exported
type RepositoryImpl struct {
	logger *slog.Logger
	pgpool PgxPool
}

type llmSuggestedPOIRow struct {
	ID          uuid.UUID `db:"id"`
	Name        string    `db:"name"`
	Description *string   `db:"description_poi"`
	Longitude   float64   `db:"longitude"`
	Latitude    float64   `db:"latitude"`
	Distance    float64   `db:"distance"`
}

type sessionPOIRow struct {
	ID             uuid.UUID `db:"id"`
	Name           string    `db:"name"`
	Latitude       *float64  `db:"latitude"`
	Longitude      *float64  `db:"longitude"`
	Category       *string   `db:"category"`
	DescriptionPOI *string   `db:"description_poi"`
	Distance       *float64  `db:"distance"`
}

type llmInteractionRow struct {
	ID               uuid.UUID `db:"id"`
	UserID           uuid.UUID `db:"user_id"`
	Prompt           string    `db:"prompt"`
	Response         string    `db:"response"`
	ModelName        string    `db:"model_name"`
	LatencyMs        int       `db:"latency_ms"`
	PromptTokens     int32     `db:"prompt_tokens"`
	CompletionTokens int32     `db:"completion_tokens"`
	TotalTokens      int32     `db:"total_tokens"`
	RequestPayload   []byte    `db:"request_payload"`
	ResponsePayload  []byte    `db:"response_payload"`
}

type llmInteractionSessionRow struct {
	ID               uuid.UUID  `db:"id"`
	UserID           uuid.UUID  `db:"user_id"`
	SessionID        *uuid.UUID `db:"session_id"`
	Prompt           string     `db:"prompt"`
	Response         string     `db:"response"`
	ModelName        string     `db:"model_name"`
	LatencyMs        int        `db:"latency_ms"`
	PromptTokens     int32      `db:"prompt_tokens"`
	CompletionTokens int32      `db:"completion_tokens"`
	TotalTokens      int32      `db:"total_tokens"`
	RequestPayload   []byte     `db:"request_payload"`
	ResponsePayload  []byte     `db:"response_payload"`
	CityName         *string    `db:"city_name"`
	CreatedAt        time.Time  `db:"created_at"`
}

type userSavedItineraryRow struct {
	ID                     uuid.UUID  `db:"id"`
	UserID                 uuid.UUID  `db:"user_id"`
	SourceLlmInteractionID *uuid.UUID `db:"source_llm_interaction_id"`
	SessionID              *uuid.UUID `db:"session_id"`
	PrimaryCityID          *uuid.UUID `db:"primary_city_id"`
	Title                  string     `db:"title"`
	Description            *string    `db:"description"`
	MarkdownContent        string     `db:"markdown_content"`
	Tags                   []string   `db:"tags"`
	EstimatedDurationDays  *int32     `db:"estimated_duration_days"`
	EstimatedCostLevel     *int32     `db:"estimated_cost_level"`
	IsPublic               bool       `db:"is_public"`
	CreatedAt              time.Time  `db:"created_at"`
	UpdatedAt              time.Time  `db:"updated_at"`
}

type chatSessionRow struct {
	ID                  uuid.UUID `db:"id"`
	UserID              uuid.UUID `db:"user_id"`
	ProfileID           uuid.UUID `db:"profile_id"`
	CityName            string    `db:"city_name"`
	CurrentItinerary    []byte    `db:"current_itinerary"`
	ConversationHistory []byte    `db:"conversation_history"`
	SessionContext      []byte    `db:"session_context"`
	CreatedAt           time.Time `db:"created_at"`
	UpdatedAt           time.Time `db:"updated_at"`
	ExpiresAt           time.Time `db:"expires_at"`
	Status              string    `db:"status"`
}

type chatSessionAggRow struct {
	SessionKey            string    `db:"session_key"`
	UserID                uuid.UUID `db:"user_id"`
	CityName              string    `db:"city_name"`
	FirstInteraction      time.Time `db:"first_interaction"`
	LastInteraction       time.Time `db:"last_interaction"`
	InteractionCount      int       `db:"interaction_count"`
	AvgLatencyMs          *int64    `db:"avg_latency_ms"`
	TotalTokens           *int64    `db:"total_tokens"`
	TotalPromptTokens     *int64    `db:"total_prompt_tokens"`
	TotalCompletionTokens *int64    `db:"total_completion_tokens"`
	TotalLatencyMs        *int64    `db:"total_latency_ms"`
	ModelsUsed            []string  `db:"models_used"`
	InteractionsJSON      string    `db:"interactions"`
}

func NewRepositoryImpl(pgxpool PgxPool, logger *slog.Logger) *RepositoryImpl {
	return &RepositoryImpl{
		logger: logger,
		pgpool: pgxpool,
	}
}

// saveInteractionQuery writes the audit row for one request. The cache and
// provenance columns have existed since migration 0043 but were never
// written; with a durable generation cache the row has to say what was shown
// and where it came from, or the cost attribution is a guess.
//
// provider has a column default ('google'), so an empty string is sent as
// NULL to let the default apply rather than recording a blank provider.
//
// intent and search_type are written only by the user-facing chat stream. A
// NULL intent is how the recents feed tells an internal POI lookup apart from
// something a person actually asked for.
const saveInteractionQuery = `
        INSERT INTO llm_interactions (
            user_id, session_id, prompt, response, model_name, latency_ms, city_name,
            cache_key, cache_hit, prompt_hash, provider,
            prompt_tokens, completion_tokens, total_tokens,
            is_streaming, response_payload,
            intent, search_type, city_id
        ) VALUES (
            $1, $2, $3, $4, $5, $6, $7,
            $8, $9, $10, COALESCE($11, 'google'),
            $12, $13, $14,
            $15, $16,
            $17, $18, $19
        )
        RETURNING id
    `

// nullIfEmptyJSON maps an empty payload to NULL: an empty json.RawMessage is
// not valid JSON and would be rejected by a JSONB column.
func nullIfEmptyJSON(raw json.RawMessage) []byte {
	if len(raw) == 0 {
		return nil
	}
	return []byte(raw)
}

func (r *RepositoryImpl) SaveInteraction(ctx context.Context, interaction locitypes.LlmInteraction) (uuid.UUID, error) {
	ctx, span := otel.Tracer("LlmInteractionRepo").Start(ctx, "SaveInteraction", trace.WithAttributes(
		semconv.DBSystemKey.String(semconv.DBSystemPostgreSQL.Value.AsString()),
		attribute.String("db.operation", "INSERT_COMPLEX"),
		attribute.String("db.sql.table", "llm_interactions,itineraries,itinerary_pois"),
		attribute.String("user.id", interaction.UserID.String()),
		attribute.String("model.used", interaction.ModelUsed),
		attribute.Int("latency.ms", interaction.LatencyMs),
		attribute.String("city.name_from_interaction", interaction.CityName),
	))
	defer span.End()

	var interactionID uuid.UUID
	err := db.WithTx(ctx, r.pgpool, func(tx pgx.Tx) error {
		var err error
		err = tx.QueryRow(ctx, saveInteractionQuery,
			interaction.UserID,
			interaction.SessionID,
			interaction.Prompt,
			interaction.ResponseText,
			interaction.ModelUsed,
			interaction.LatencyMs,
			interaction.CityName,
			util.StrZeroPtr(interaction.CacheKey),
			interaction.CacheHit,
			util.StrZeroPtr(interaction.PromptHash),
			util.StrZeroPtr(interaction.Provider),
			interaction.PromptTokens,
			interaction.CompletionTokens,
			interaction.TotalTokens,
			interaction.IsStreaming,
			nullIfEmptyJSON(interaction.ResponsePayload),
			util.StrZeroPtr(interaction.Intent),
			util.StrZeroPtr(interaction.SearchType),
			interaction.CityID,
		).Scan(&interactionID)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "Failed to insert llm_interaction")
			return fmt.Errorf("failed to insert llm_interaction: %w", err)
		}
		span.SetAttributes(attribute.String("llm_interaction.id", interactionID.String()))

		var cityID uuid.UUID
		if interaction.CityName != "" {
			cityQuery := `SELECT id FROM cities WHERE name = $1 LIMIT 1`
			err = tx.QueryRow(ctx, cityQuery, interaction.CityName).Scan(&cityID)
			if err != nil {
				if err == pgx.ErrNoRows {
					r.logger.WarnContext(ctx, "City not found in database, itinerary creation will be skipped", "city_name", interaction.CityName, "interaction_id", interactionID.String())
					span.AddEvent("City not found in database", trace.WithAttributes(attribute.String("city.name", interaction.CityName)))
					// err is pgx.ErrNoRows, so cityID remains uuid.Nil and
					// processing continues correctly; err is overwritten by the
					// next query before it is read again.
				} else {
					span.RecordError(err)
					span.SetStatus(codes.Error, "Failed to get city_id")
					return fmt.Errorf("failed to get city_id for city '%s': %w", interaction.CityName, err)
				}
			} else {
				span.SetAttributes(attribute.String("city.id", cityID.String()))
			}
		} else {
			r.logger.InfoContext(ctx, "interaction.CityName is empty, cannot determine city_id. Itinerary creation will be skipped.", "interaction_id", interactionID.String())
			span.AddEvent("interaction.CityName is empty")
		}

		var itineraryID uuid.UUID
		if cityID != uuid.Nil {
			itineraryQuery := `
	        INSERT INTO itineraries (user_id, city_id, source_llm_interaction_id)
	        VALUES ($1, $2, $3)
	        ON CONFLICT (user_id, city_id) DO UPDATE SET
	            updated_at = NOW(),
	            source_llm_interaction_id = EXCLUDED.source_llm_interaction_id
	        RETURNING id
	    `
			err = tx.QueryRow(ctx, itineraryQuery, interaction.UserID, cityID, interactionID).Scan(&itineraryID)
			if err != nil {
				span.RecordError(err)
				span.SetStatus(codes.Error, "Failed to insert or update itinerary")
				return fmt.Errorf("failed to insert or update itinerary: %w", err)
			}
			span.SetAttributes(attribute.String("itinerary.id", itineraryID.String()))
		}

		if itineraryID != uuid.Nil {
			var pois []locitypes.POIDetailedInfo
			// Only parse POIs for itinerary/general responses, skip for domain-specific responses
			if domainListPromptRE.MatchString(interaction.Prompt) {
				// Skip POI parsing for domain-specific responses that don't contain POIs
				r.logger.DebugContext(ctx, "Skipping POI parsing for domain-specific response", "interaction_id", interactionID.String())
				span.AddEvent("Skipped POI parsing for domain-specific response")
			} else {
				pois, err = parsePOIsFromResponse(interaction.ResponseText, r.logger)
				if err != nil {
					span.RecordError(err)
					span.SetStatus(codes.Error, "Failed to parse POIs from response")
					return fmt.Errorf("failed to parse POIs from response: %w", err)
				}
			}
			span.SetAttributes(attribute.Int("parsed_pois.count", len(pois)))

			if len(pois) > 0 {
				poiBatch := &pgx.Batch{}
				itineraryPoiInsertQuery := `
	            INSERT INTO itinerary_pois (itinerary_id, poi_id, order_index, ai_description)
	            VALUES ($1, $2, $3, $4)
	            ON CONFLICT (itinerary_id, poi_id) DO UPDATE SET
	                order_index = EXCLUDED.order_index,
	                ai_description = EXCLUDED.ai_description,
	                updated_at = NOW()
	        `
				for i, POIDetailedInfoFromLlm := range pois {
					var poiDBID uuid.UUID
					poiDBID, err = r.GetOrCreatePOI(ctx, tx, POIDetailedInfoFromLlm, cityID, interactionID)
					if err != nil {
						span.RecordError(err)
						span.SetStatus(codes.Error, "Failed to get or create POI")
						return fmt.Errorf("failed to get or create POI '%s': %w", POIDetailedInfoFromLlm.Name, err)
					}
					poiBatch.Queue(itineraryPoiInsertQuery, itineraryID, poiDBID, i, POIDetailedInfoFromLlm.DescriptionPOI) // Assumes locitypes.POIDetailedInfo has DescriptionPOI
				}

				if poiBatch.Len() > 0 {
					br := tx.SendBatch(ctx, poiBatch)
					for i := 0; i < poiBatch.Len(); i++ {
						_, execErr := br.Exec()
						if execErr != nil {
							// Consider how to handle partial failures. Log and continue, or return error?
							err = fmt.Errorf("failed to insert itinerary_poi in batch (operation %d of %d for itinerary %s): %w", i+1, poiBatch.Len(), itineraryID.String(), execErr)
							if closeErr := br.Close(); closeErr != nil {
								r.logger.ErrorContext(ctx, "Failed to close batch for itinerary_pois after an exec error", "close_error", closeErr, "original_batch_error", err)
							}
							span.RecordError(err)
							span.SetStatus(codes.Error, "Failed to insert itinerary_poi in batch")
							return err
						}
					}
					err = br.Close()
					if err != nil {
						span.RecordError(err)
						span.SetStatus(codes.Error, "Failed to close batch for itinerary_pois")
						return fmt.Errorf("failed to close batch for itinerary_pois: %w", err)
					}
					span.SetAttributes(attribute.Int("itinerary_pois.inserted_or_updated.count", poiBatch.Len()))
				}
			}
		} else {
			if cityID != uuid.Nil {
				r.logger.WarnContext(ctx, "ItineraryID is Nil despite valid CityID, indicating itinerary insert/update issue.", "city_id", cityID.String(), "interaction_id", interactionID.String())
				span.AddEvent("ItineraryID is Nil despite valid CityID.")
			} else {
				r.logger.InfoContext(ctx, "Skipping itinerary_pois: itineraryID is Nil (likely city not found or CityName empty).", "interaction_id", interactionID.String())
				span.AddEvent("Skipping itinerary_pois: itineraryID is Nil.")
			}
		}

		return nil
	})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to save interaction")
		return uuid.Nil, err
	}

	span.SetStatus(codes.Ok, "Interaction and related entities saved successfully")
	return interactionID, nil
}

func (r *RepositoryImpl) SaveLlmSuggestedPOIsBatch(ctx context.Context, pois []locitypes.POIDetailedInfo, userID, searchProfileID, llmInteractionID, cityID uuid.UUID) error {
	ctx, span := otel.Tracer("LlmInteractionRepo").Start(ctx, "SaveLlmSuggestedPOIsBatch", trace.WithAttributes(
		semconv.DBSystemPostgreSQL,
		attribute.String("db.operation", "INSERT"),
		attribute.String("db.sql.table", "llm_suggested_pois"),
		attribute.String("user.id", userID.String()),
		attribute.String("search_profile.id", searchProfileID.String()),
		attribute.String("llm_interaction.id", llmInteractionID.String()),
		attribute.String("city.id", cityID.String()),
		attribute.Int("pois.count", len(pois)),
	))
	defer span.End()

	r.logger.InfoContext(ctx, "SaveLlmSuggestedPOIsBatch - About to save batch",
		slog.String("llm_interaction_id", llmInteractionID.String()),
		slog.String("user_id", userID.String()),
		slog.String("city_id", cityID.String()),
		slog.Int("poi_count", len(pois)))

	// Verify the llm_interaction_id exists before trying to insert POIs
	var exists bool
	checkQuery := `SELECT EXISTS(SELECT 1 FROM llm_interactions WHERE id = $1)`
	err := r.pgpool.QueryRow(ctx, checkQuery, llmInteractionID).Scan(&exists)
	if err != nil {
		r.logger.ErrorContext(ctx, "Failed to check if llm_interaction exists", slog.Any("error", err))
		return fmt.Errorf("failed to check if llm_interaction exists: %w", err)
	}
	if !exists {
		r.logger.ErrorContext(ctx, "llm_interaction_id does not exist in database",
			slog.String("llm_interaction_id", llmInteractionID.String()))
		return fmt.Errorf("llm_interaction_id %s does not exist in database", llmInteractionID.String())
	}
	r.logger.InfoContext(ctx, "llm_interaction_id exists, proceeding with POI batch insert")

	batch := &pgx.Batch{}
	query := `
        INSERT INTO llm_suggested_pois
            (user_id, search_profile_id, llm_interaction_id, city_id,
             name, description_poi, location)
        VALUES
            ($1, $2, $3, $4, $5, $6, ST_SetSRID(ST_MakePoint($7, $8), 4326))
    `

	for _, poi := range pois {
		batch.Queue(query,
			userID, searchProfileID, llmInteractionID, cityID,
			poi.Name, poi.DescriptionPOI, poi.Longitude, poi.Latitude, // Lon, Lat order for ST_MakePoint
		)
	}

	br := r.pgpool.SendBatch(ctx, batch)
	defer br.Close()

	for i := range pois {
		_, err := br.Exec()
		if err != nil {
			// Consider how to handle partial failures. Log and continue, or return error?
			span.RecordError(err)
			span.SetStatus(codes.Error, fmt.Sprintf("Failed to execute batch insert for POI %d", i))
			return fmt.Errorf("failed to execute batch insert for llm_suggested_poi %d: %w", i, err)
		}
	}

	span.SetStatus(codes.Ok, "POIs batch saved successfully")
	return nil
}

func (r *RepositoryImpl) GetLlmSuggestedPOIsByInteractionSortedByDistance(
	ctx context.Context, llmInteractionID, cityID uuid.UUID, userLocation locitypes.UserLocation,
) ([]locitypes.POIDetailedInfo, error) {
	ctx, span := otel.Tracer("LlmInteractionRepo").Start(ctx, "GetLlmSuggestedPOIsByInteractionSortedByDistance", trace.WithAttributes(
		semconv.DBSystemPostgreSQL,
		attribute.String("db.operation", "SELECT"),
		attribute.String("db.sql.table", "llm_suggested_pois"),
		attribute.String("llm_interaction.id", llmInteractionID.String()),
		attribute.String("city.id", cityID.String()),
		attribute.Float64("user.latitude", userLocation.UserLat),
		attribute.Float64("user.longitude", userLocation.UserLon),
	))
	defer span.End()

	userPoint := fmt.Sprintf("SRID=4326;POINT(%f %f)", userLocation.UserLon, userLocation.UserLat)

	// Ensure cityID filter is applied if cityID is not Nil
	// We filter by llm_interaction_id, so city_id might be redundant if interaction is specific to a city context
	// But adding it for robustness if an interaction could span POIs from different "requested" cities (unlikely for current setup).
	query := `
        SELECT
            id,
            name,
            description_poi,
            ST_X(location::geometry) AS longitude,
            ST_Y(location::geometry) AS latitude,
            ST_Distance(location::geography, ST_GeomFromText($1, 4326)::geography) AS distance
        FROM llm_suggested_pois
        WHERE llm_interaction_id = $2 `

	args := []any{userPoint, llmInteractionID}
	argCounter := 3

	if cityID != uuid.Nil {
		query += fmt.Sprintf("AND city_id = $%d ", argCounter)
		args = append(args, cityID)
		_ = argCounter + 1 // argCounter incremented but not used after this point
	}

	query += "ORDER BY distance ASC"

	rows, err := r.pgpool.Query(ctx, query, args...)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to query sorted POIs")
		return nil, fmt.Errorf("failed to query sorted llm_suggested_pois: %w", err)
	}
	dbRows, err := pgx.CollectRows(rows, pgx.RowToStructByName[llmSuggestedPOIRow])
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to read POI rows")
		return nil, fmt.Errorf("failed to read llm_suggested_poi rows: %w", err)
	}

	resultPois := make([]locitypes.POIDetailedInfo, 0, len(dbRows))
	for _, row := range dbRows {
		resultPois = append(resultPois, locitypes.POIDetailedInfo{
			ID:   row.ID,
			Name: row.Name,
			DescriptionPOI: func() string {
				if row.Description != nil {
					return *row.Description
				}
				return ""
			}(),
			Longitude: row.Longitude,
			Latitude:  row.Latitude,
			Distance:  row.Distance,
		})
	}

	span.SetAttributes(attribute.Int("pois.count", len(resultPois)))
	span.SetStatus(codes.Ok, "POIs retrieved successfully")
	return resultPois, nil
}

func (r *RepositoryImpl) AddChatToBookmark(ctx context.Context, itinerary *locitypes.UserSavedItinerary) (uuid.UUID, error) {
	ctx, span := otel.Tracer("LlmInteractionRepo").Start(ctx, "AddChatToBookmark", trace.WithAttributes(
		semconv.DBSystemPostgreSQL,
		attribute.String("db.operation", "INSERT"),
		attribute.String("db.sql.table", "user_saved_itineraries"),
		attribute.String("user.id", itinerary.UserID.String()),
		attribute.String("title", itinerary.Title),
	))
	defer span.End()

	var savedItineraryID uuid.UUID
	err := db.WithTx(ctx, r.pgpool, func(tx pgx.Tx) error {
		query := `
		INSERT INTO user_saved_itineraries (
			user_id, source_llm_interaction_id, session_id, primary_city_id, title, description,
			markdown_content, tags, estimated_duration_days, estimated_cost_level, is_public
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING id
	`
		if err := tx.QueryRow(ctx, query,
			itinerary.UserID,
			itinerary.SourceLlmInteractionID,
			itinerary.SessionID,
			itinerary.PrimaryCityID,
			itinerary.Title,
			itinerary.Description,
			itinerary.MarkdownContent,
			itinerary.Tags,
			itinerary.EstimatedDurationDays,
			itinerary.EstimatedCostLevel,
			itinerary.IsPublic,
		).Scan(&savedItineraryID); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "Failed to insert itinerary")
			return fmt.Errorf("failed to insert user_saved_itineraries: %w", err)
		}
		return nil
	})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to save bookmark")
		return uuid.Nil, err
	}

	// Debug: Log what was saved for debugging bookmark removal issues
	r.logger.InfoContext(ctx, "Successfully saved bookmark to database",
		slog.String("saved_itinerary_id", savedItineraryID.String()),
		slog.String("user_id", itinerary.UserID.String()),
		slog.String("title", itinerary.Title),
		slog.String("session_id", func() string {
			if itinerary.SessionID != nil {
				return itinerary.SessionID.String()
			}
			return "null"
		}()),
		slog.String("source_llm_interaction_id", func() string {
			if itinerary.SourceLlmInteractionID != nil {
				return itinerary.SourceLlmInteractionID.String()
			}
			return "null"
		}()))

	span.SetAttributes(attribute.String("saved_itinerary.id", savedItineraryID.String()))
	span.SetStatus(codes.Ok, "Itinerary saved successfully")
	return savedItineraryID, nil
}

func (r *RepositoryImpl) GetInteractionByID(ctx context.Context, interactionID uuid.UUID) (*locitypes.LlmInteraction, error) {
	ctx, span := otel.Tracer("LlmInteractionRepo").Start(ctx, "GetInteractionByID", trace.WithAttributes(
		semconv.DBSystemPostgreSQL,
		attribute.String("db.operation", "SELECT"),
		attribute.String("db.sql.table", "llm_interactions"),
		attribute.String("interaction.id", interactionID.String()),
	))
	defer span.End()

	query := `
		SELECT
			id, user_id, prompt, response, model_name, latency_ms,
			prompt_tokens, completion_tokens, total_tokens,
			request_payload, response_payload
		FROM llm_interactions
		WHERE id = $1
	`
	rows, err := r.pgpool.Query(ctx, query, interactionID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to query interaction")
		return nil, fmt.Errorf("failed to query interaction: %w", err)
	}
	dbRowPtr, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByName[llmInteractionRow])
	if err != nil {
		if err == pgx.ErrNoRows {
			span.SetStatus(codes.Error, "Interaction not found")
			return nil, fmt.Errorf("no interaction found with ID %s", interactionID)
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to read interaction row")
		return nil, fmt.Errorf("failed to read llm_interaction row: %w", err)
	}
	dbRow := *dbRowPtr

	interaction := locitypes.LlmInteraction{
		ID:           dbRow.ID,
		UserID:       dbRow.UserID,
		Prompt:       dbRow.Prompt,
		ResponseText: dbRow.Response,
		ModelUsed:    dbRow.ModelName,
		LatencyMs:    dbRow.LatencyMs,
	}
	interaction.PromptTokens = int(dbRow.PromptTokens)
	interaction.CompletionTokens = int(dbRow.CompletionTokens)
	interaction.TotalTokens = int(dbRow.TotalTokens)
	if len(dbRow.RequestPayload) > 0 {
		interaction.RequestPayload = json.RawMessage(dbRow.RequestPayload)
	}
	if len(dbRow.ResponsePayload) > 0 {
		interaction.ResponsePayload = json.RawMessage(dbRow.ResponsePayload)
	}

	span.SetAttributes(
		attribute.String("user.id", interaction.UserID.String()),
		attribute.String("model.used", interaction.ModelUsed),
		attribute.Int("latency.ms", interaction.LatencyMs),
	)
	span.SetStatus(codes.Ok, "Interaction retrieved successfully")
	return &interaction, nil
}

// SessionForInteraction is the chat session one of the user's interactions
// belongs to. A missing or foreign interaction, or one with no session, is
// nil, nil.
func (r *RepositoryImpl) SessionForInteraction(ctx context.Context, userID, interactionID uuid.UUID) (*uuid.UUID, error) {
	var sessionID *uuid.UUID
	err := r.pgpool.QueryRow(ctx,
		`SELECT session_id FROM llm_interactions WHERE id = $1 AND user_id = $2`, interactionID, userID).Scan(&sessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("session for interaction: %w", err)
	}
	return sessionID, nil
}

func (r *RepositoryImpl) GetLatestInteractionBySessionID(ctx context.Context, sessionID uuid.UUID) (*locitypes.LlmInteraction, error) {
	ctx, span := otel.Tracer("LlmInteractionRepo").Start(ctx, "GetLatestInteractionBySessionID", trace.WithAttributes(
		semconv.DBSystemPostgreSQL,
		attribute.String("db.operation", "SELECT"),
		attribute.String("db.sql.table", "llm_interactions"),
		attribute.String("session.id", sessionID.String()),
	))
	defer span.End()

	query := `
		SELECT
			id, user_id, session_id, prompt, response, model_name, latency_ms,
			prompt_tokens, completion_tokens, total_tokens,
			request_payload, response_payload, city_name, created_at
		FROM llm_interactions
		WHERE session_id = $1
		ORDER BY created_at DESC
		LIMIT 1
	`
	rows, err := r.pgpool.Query(ctx, query, sessionID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to query interaction by session")
		return nil, fmt.Errorf("failed to query interaction by session: %w", err)
	}
	dbRowPtr, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByName[llmInteractionSessionRow])
	if err != nil {
		if err == pgx.ErrNoRows {
			span.SetStatus(codes.Error, "No interactions found for session")
			return nil, fmt.Errorf("no interactions found for session ID %s", sessionID)
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to read interaction row")
		return nil, fmt.Errorf("failed to read llm_interaction row: %w", err)
	}
	dbRow := *dbRowPtr

	interaction := locitypes.LlmInteraction{
		ID:           dbRow.ID,
		UserID:       dbRow.UserID,
		Prompt:       dbRow.Prompt,
		ResponseText: dbRow.Response,
		ModelUsed:    dbRow.ModelName,
		LatencyMs:    dbRow.LatencyMs,
		Timestamp:    dbRow.CreatedAt,
	}
	if dbRow.SessionID != nil {
		interaction.SessionID = *dbRow.SessionID
	}
	if dbRow.CityName != nil {
		interaction.CityName = *dbRow.CityName
	}
	interaction.PromptTokens = int(dbRow.PromptTokens)
	interaction.CompletionTokens = int(dbRow.CompletionTokens)
	interaction.TotalTokens = int(dbRow.TotalTokens)
	if len(dbRow.RequestPayload) > 0 {
		interaction.RequestPayload = json.RawMessage(dbRow.RequestPayload)
	}
	if len(dbRow.ResponsePayload) > 0 {
		interaction.ResponsePayload = json.RawMessage(dbRow.ResponsePayload)
	}

	span.SetAttributes(
		attribute.String("user.id", interaction.UserID.String()),
		attribute.String("session.id", interaction.SessionID.String()),
		attribute.String("model.used", interaction.ModelUsed),
		attribute.Int("latency.ms", interaction.LatencyMs),
	)
	span.SetStatus(codes.Ok, "Latest interaction retrieved successfully")
	return &interaction, nil
}

func (r *RepositoryImpl) RemoveChatFromBookmark(ctx context.Context, userID, itineraryID uuid.UUID) error {
	ctx, span := otel.Tracer("LlmInteractionRepo").Start(ctx, "RemoveChatFromBookmark", trace.WithAttributes(
		semconv.DBSystemPostgreSQL,
		attribute.String("db.operation", "DELETE"),
		attribute.String("db.sql.table", "user_saved_itineraries"),
		attribute.String("user.id", userID.String()),
		attribute.String("itinerary.id", itineraryID.String()),
	))
	defer span.End()

	err := db.WithTx(ctx, r.pgpool, func(tx pgx.Tx) error {
		query := `
		DELETE FROM user_saved_itineraries
		WHERE id = $1 AND user_id = $2
	`
		if _, err := tx.Exec(ctx, query, itineraryID, userID); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "Failed to delete itinerary")
			return fmt.Errorf("failed to delete user_saved_itinerary with ID %s: %w", itineraryID, err)
		}
		return nil
	})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to remove bookmark")
		return err
	}

	span.SetStatus(codes.Ok, "Itinerary removed successfully")
	return nil
}

func (r *RepositoryImpl) GetBookmarkedItineraries(ctx context.Context, userID uuid.UUID, page, limit int) (*locitypes.PaginatedUserItinerariesResponse, error) {
	ctx, span := otel.Tracer("LlmInteractionRepo").Start(ctx, "GetBookmarkedItineraries", trace.WithAttributes(
		semconv.DBSystemPostgreSQL,
		attribute.String("db.operation", "SELECT"),
		attribute.String("db.sql.table", "user_saved_itineraries"),
		attribute.String("user.id", userID.String()),
		attribute.Int("page", page),
		attribute.Int("limit", limit),
	))
	defer span.End()

	// Calculate offset
	offset := (page - 1) * limit

	// Get total count
	var totalCount int
	countQuery := `SELECT COUNT(*) FROM user_saved_itineraries WHERE user_id = $1`
	err := r.pgpool.QueryRow(ctx, countQuery, userID).Scan(&totalCount)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to count bookmarked itineraries")
		return nil, fmt.Errorf("failed to count bookmarked itineraries: %w", err)
	}

	// Get paginated results
	query := `
		SELECT
			id, user_id, source_llm_interaction_id, session_id, primary_city_id,
			title, description, markdown_content, tags, estimated_duration_days,
			estimated_cost_level, is_public, created_at, updated_at
		FROM user_saved_itineraries
		WHERE user_id = $1
		ORDER BY created_at DESC
		LIMIT $2 OFFSET $3
	`

	rows, err := r.pgpool.Query(ctx, query, userID, limit, offset)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to query bookmarked itineraries")
		return nil, fmt.Errorf("failed to query bookmarked itineraries: %w", err)
	}
	dbRows, err := pgx.CollectRows(rows, pgx.RowToStructByName[userSavedItineraryRow])
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to read itinerary rows")
		return nil, fmt.Errorf("failed to read itinerary rows: %w", err)
	}

	itineraries := make([]locitypes.UserSavedItinerary, 0, len(dbRows))
	for _, row := range dbRows {
		itinerary := locitypes.UserSavedItinerary{
			ID:                     row.ID,
			UserID:                 row.UserID,
			Title:                  row.Title,
			MarkdownContent:        row.MarkdownContent,
			Tags:                   row.Tags,
			IsPublic:               row.IsPublic,
			CreatedAt:              row.CreatedAt,
			UpdatedAt:              row.UpdatedAt,
			SourceLlmInteractionID: row.SourceLlmInteractionID,
			SessionID:              row.SessionID,
			PrimaryCityID:          row.PrimaryCityID,
			Description:            row.Description,
			EstimatedDurationDays:  row.EstimatedDurationDays,
			EstimatedCostLevel:     row.EstimatedCostLevel,
		}

		itineraries = append(itineraries, itinerary)
	}

	response := &locitypes.PaginatedUserItinerariesResponse{
		Itineraries:  itineraries,
		TotalRecords: totalCount,
		Page:         page,
		PageSize:     limit,
	}

	span.SetStatus(codes.Ok, "Bookmarked itineraries retrieved successfully")
	return response, nil
}

// sessions
func (r *RepositoryImpl) CreateSession(ctx context.Context, session locitypes.ChatSession) error {
	query := `
        INSERT INTO chat_sessions (
            id, user_id, profile_id, city_name, current_itinerary, conversation_history, session_context,
            created_at, updated_at, expires_at, status, parent_session_id
        ) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
    `
	itineraryJSON, err := json.Marshal(session.CurrentItinerary)
	if err != nil {
		r.logger.ErrorContext(ctx, "Failed to marshal itinerary", slog.Any("error", err))
		return fmt.Errorf("failed to marshal itinerary: %w", err)
	}
	historyJSON, err := json.Marshal(session.ConversationHistory)
	if err != nil {
		r.logger.ErrorContext(ctx, "Failed to marshal history", slog.Any("error", err))
		return fmt.Errorf("failed to marshal history: %w", err)
	}
	contextJSON, err := json.Marshal(session.SessionContext)
	if err != nil {
		r.logger.ErrorContext(ctx, "Failed to marshal context", slog.Any("error", err))
		return fmt.Errorf("failed to marshal context: %w", err)
	}

	if err := db.WithTxBegin(ctx, r.pgpool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, query, session.ID, session.UserID, session.ProfileID, session.CityName,
			itineraryJSON, historyJSON, contextJSON, session.CreatedAt, session.UpdatedAt, session.ExpiresAt, session.Status,
			session.ParentSessionID); err != nil {
			r.logger.ErrorContext(ctx, "Failed to create session", slog.Any("error", err))
			return fmt.Errorf("failed to create session: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}

	return nil
}

// GetSession retrieves a session by ID
func (r *RepositoryImpl) GetSession(ctx context.Context, sessionID uuid.UUID) (*locitypes.ChatSession, error) {
	query := `
        SELECT id, user_id, profile_id, city_name, current_itinerary, conversation_history, session_context,
               created_at, updated_at, expires_at, status
        FROM chat_sessions WHERE id = $1
    `
	rows, err := r.pgpool.Query(ctx, query, sessionID)
	if err != nil {
		r.logger.ErrorContext(ctx, "Failed to get session", slog.Any("error", err))
		return nil, fmt.Errorf("failed to get session: %w", err)
	}
	dbRow, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[chatSessionRow])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("session %s not found", sessionID)
		}
		r.logger.ErrorContext(ctx, "Failed to read session row", slog.Any("error", err))
		return nil, fmt.Errorf("failed to read session: %w", err)
	}

	session := locitypes.ChatSession{
		ID:        dbRow.ID,
		UserID:    dbRow.UserID,
		ProfileID: dbRow.ProfileID,
		CityName:  dbRow.CityName,
		CreatedAt: dbRow.CreatedAt,
		UpdatedAt: dbRow.UpdatedAt,
		ExpiresAt: dbRow.ExpiresAt,
		Status:    locitypes.SessionStatus(dbRow.Status),
	}

	err = json.Unmarshal(dbRow.CurrentItinerary, &session.CurrentItinerary)
	if err != nil {
		return nil, err
	}
	err = json.Unmarshal(dbRow.ConversationHistory, &session.ConversationHistory)
	if err != nil {
		return nil, err
	}
	err = json.Unmarshal(dbRow.SessionContext, &session.SessionContext)
	if err != nil {
		return nil, err
	}
	return &session, nil
}

// GetUserChatSessions retrieves paginated chat history from LLM interactions grouped by session/city, ordered by most recent first
func (r *RepositoryImpl) GetUserChatSessions(ctx context.Context, userID uuid.UUID, page, limit int) (*locitypes.ChatSessionsResponse, error) {
	ctx, span := otel.Tracer("LlmInteractionRepo").Start(ctx, "GetUserChatSessions", trace.WithAttributes(
		semconv.DBSystemKey.String(semconv.DBSystemPostgreSQL.Value.AsString()),
		attribute.String("db.operation", "SELECT"),
		attribute.String("db.sql.table", "llm_interactions"),
		attribute.String("user.id", userID.String()),
		attribute.Int("page", page),
		attribute.Int("limit", limit),
	))
	defer span.End()

	r.logger.InfoContext(ctx, "Getting paginated user chat sessions",
		slog.String("user_id", userID.String()),
		slog.Int("page", page),
		slog.Int("limit", limit))

	// Calculate offset
	offset := (page - 1) * limit

	// Main query with pagination
	query := `
        WITH grouped_interactions AS (
            SELECT
                -- COALESCE alone is not enough: when session_id is NULL the
                -- fallback concat is itself NULL if city_name is NULL (SQL
                -- concat propagates NULL), so session_key came back NULL and
                -- the row scan failed with "cannot scan NULL into *string",
                -- 500-ing the whole chat history. Guard the inner operand too.
                COALESCE(
                    session_id::text,
                    COALESCE(city_name, 'unknown') || '_' || DATE(created_at)::text
                ) as session_key,
                user_id,
                city_name,
                MIN(created_at) as first_interaction,
                MAX(created_at) as last_interaction,
                COUNT(*) as interaction_count,
                -- Performance metrics aggregation
                AVG(latency_ms)::int as avg_latency_ms,
                SUM(total_tokens) as total_tokens,
                SUM(prompt_tokens) as total_prompt_tokens,
                SUM(completion_tokens) as total_completion_tokens,
                SUM(latency_ms) as total_latency_ms,
                array_agg(DISTINCT model_name) FILTER (WHERE model_name IS NOT NULL) as models_used,
                json_agg(
                    json_build_object(
                        'id', id,
                        'prompt', prompt,
                        'response', response,
                        'created_at', created_at,
                        'city_name', city_name,
                        'session_id', session_id,
                        'model_name', model_name,
                        'latency_ms', latency_ms,
                        'total_tokens', total_tokens,
                        'prompt_tokens', prompt_tokens,
                        'completion_tokens', completion_tokens
                    ) ORDER BY created_at
                ) as interactions
            FROM llm_interactions
            WHERE user_id = $1 AND prompt IS NOT NULL
              -- A multi-city trip's later cities are child sessions of its
              -- first city's session; the trip is listed once, under that one.
              AND NOT EXISTS (
                  SELECT 1 FROM chat_sessions cs
                  WHERE cs.id = llm_interactions.session_id AND cs.parent_session_id IS NOT NULL
              )
            GROUP BY session_key, user_id, city_name
        )
        SELECT
            session_key,
            user_id,
            -- city_name is nullable in llm_interactions but scans into a plain
            -- string; coalesce so a NULL city cannot fail the row scan the same
            -- way session_key did.
            COALESCE(city_name, '') as city_name,
            first_interaction,
            last_interaction,
            interaction_count,
            avg_latency_ms,
            total_tokens,
            total_prompt_tokens,
            total_completion_tokens,
            total_latency_ms,
            models_used,
            interactions
        FROM grouped_interactions
        ORDER BY last_interaction DESC
        LIMIT $2 OFFSET $3
    `

	// Count query for total records
	countQuery := `
        WITH grouped_interactions AS (
            SELECT
                -- COALESCE alone is not enough: when session_id is NULL the
                -- fallback concat is itself NULL if city_name is NULL (SQL
                -- concat propagates NULL), so session_key came back NULL and
                -- the row scan failed with "cannot scan NULL into *string",
                -- 500-ing the whole chat history. Guard the inner operand too.
                COALESCE(
                    session_id::text,
                    COALESCE(city_name, 'unknown') || '_' || DATE(created_at)::text
                ) as session_key,
                user_id,
                city_name
            FROM llm_interactions
            WHERE user_id = $1 AND prompt IS NOT NULL
              -- A multi-city trip's later cities are child sessions of its
              -- first city's session; the trip is listed once, under that one.
              AND NOT EXISTS (
                  SELECT 1 FROM chat_sessions cs
                  WHERE cs.id = llm_interactions.session_id AND cs.parent_session_id IS NOT NULL
              )
            GROUP BY session_key, user_id, city_name
        )
        SELECT COUNT(*) FROM grouped_interactions
    `

	// Execute count query first
	var total int
	err := r.pgpool.QueryRow(ctx, countQuery, userID).Scan(&total)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to get total count")
		r.logger.ErrorContext(ctx, "Failed to get total chat sessions count", slog.Any("error", err))
		return nil, fmt.Errorf("failed to get total count: %w", err)
	}

	rows, err := r.pgpool.Query(ctx, query, userID, limit, offset)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to query LLM interactions")
		r.logger.ErrorContext(ctx, "Failed to get user chat sessions from LLM interactions", slog.Any("error", err), slog.String("user_id", userID.String()))
		return nil, fmt.Errorf("failed to get user chat sessions: %w", err)
	}
	dbRows, err := pgx.CollectRows(rows, pgx.RowToStructByName[chatSessionAggRow])
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Failed to read chat session rows")
		r.logger.ErrorContext(ctx, "Failed to collect chat session rows", slog.Any("error", err), slog.String("user_id", userID.String()))
		return nil, fmt.Errorf("failed to read chat session rows: %w", err)
	}

	var sessions []locitypes.ChatSession
	for _, row := range dbRows {
		var interactions []map[string]any
		if err := json.Unmarshal([]byte(row.InteractionsJSON), &interactions); err != nil {
			r.logger.WarnContext(ctx, "Failed to parse interactions JSON", slog.Any("error", err))
			continue
		}

		var conversationHistory []locitypes.ConversationMessage
		var totalPOIs, totalHotels, totalRestaurants int

		var hasItinerary bool
		var dominantCategories []string

		for _, interaction := range interactions {
			if prompt, ok := interaction["prompt"].(string); ok && prompt != "" {
				conversationHistory = append(conversationHistory, locitypes.ConversationMessage{
					Role:      "user",
					Content:   stripPromptWrapper(prompt),
					Timestamp: parseTimeFromInterface(interaction["created_at"]),
				})
			}
			if response, ok := interaction["response"].(string); ok {
				if response == "" {
					response = fmt.Sprintf("I provided recommendations for %s", row.CityName)
				} else {
					// Count content items from response for metrics
					contentCounts := common.CountContentFromResponse(response)
					totalPOIs += contentCounts.POIs
					totalHotels += contentCounts.Hotels
					totalRestaurants += contentCounts.Restaurants
					if contentCounts.HasItinerary {
						hasItinerary = true
					}
					dominantCategories = append(dominantCategories, contentCounts.Categories...)

					// Convert JSON response to human-readable format
					response = formatResponseForDisplay(response, row.CityName)
				}
				conversationHistory = append(conversationHistory, locitypes.ConversationMessage{
					Role:      "assistant",
					Content:   response,
					Timestamp: parseTimeFromInterface(interaction["created_at"]),
				})
			}
		}

		// Calculate enriched metrics
		performanceMetrics := locitypes.SessionPerformanceMetrics{
			AvgResponseTimeMs: int(util.Val(row.AvgLatencyMs)),
			TotalTokens:       int(util.Val(row.TotalTokens)),
			PromptTokens:      int(util.Val(row.TotalPromptTokens)),
			CompletionTokens:  int(util.Val(row.TotalCompletionTokens)),
			ModelsUsed:        row.ModelsUsed,
			TotalLatencyMs:    int(util.Val(row.TotalLatencyMs)),
		}

		// Calculate unique cities covered
		uniqueCities := []string{row.CityName}

		// Calculate complexity score (1-10)
		complexityScore := common.CalculateComplexityScore(totalPOIs, totalHotels, totalRestaurants, len(conversationHistory), hasItinerary)

		contentMetrics := locitypes.SessionContentMetrics{
			TotalPOIs:          totalPOIs,
			TotalHotels:        totalHotels,
			TotalRestaurants:   totalRestaurants,
			CitiesCovered:      uniqueCities,
			HasItinerary:       hasItinerary,
			ComplexityScore:    complexityScore,
			DominantCategories: common.UniqueStringSlice(dominantCategories),
		}

		// Calculate engagement metrics
		userMsgCount, assistantMsgCount := common.CountMessagesByRole(conversationHistory)
		conversationDuration := row.LastInteraction.Sub(row.FirstInteraction)
		avgMsgLength := common.CalculateAverageMessageLength(conversationHistory)
		engagementLevel := common.CalculateEngagementLevel(len(conversationHistory), conversationDuration, complexityScore)

		engagementMetrics := locitypes.SessionEngagementMetrics{
			MessageCount:          len(conversationHistory),
			ConversationDuration:  conversationDuration,
			UserMessageCount:      userMsgCount,
			AssistantMessageCount: assistantMsgCount,
			AvgMessageLength:      avgMsgLength,
			EngagementLevel:       engagementLevel,
		}

		sessionID := sessionIDForKey(row.SessionKey)
		session := locitypes.ChatSession{
			ID:                  sessionID,
			UserID:              row.UserID,
			CityName:            row.CityName,
			ConversationHistory: conversationHistory,
			CreatedAt:           row.FirstInteraction,
			UpdatedAt:           row.LastInteraction,
			Status:              "active",
			PerformanceMetrics:  performanceMetrics,
			ContentMetrics:      contentMetrics,
			EngagementMetrics:   engagementMetrics,
		}
		sessions = append(sessions, session)
	}

	if err = rows.Err(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "Error iterating through LLM interaction rows")
		r.logger.ErrorContext(ctx, "Error iterating through LLM interaction rows", slog.Any("error", err))
		return nil, fmt.Errorf("error iterating through LLM interaction rows: %w", err)
	}

	// Calculate hasMore
	hasMore := (page * limit) < total

	response := &locitypes.ChatSessionsResponse{
		Sessions: sessions,
		Total:    total,
		Page:     page,
		Limit:    limit,
		HasMore:  hasMore,
	}

	r.logger.InfoContext(ctx, "Successfully retrieved paginated chat sessions",
		slog.String("user_id", userID.String()),
		slog.Int("sessions_count", len(sessions)),
		slog.Int("total", total),
		slog.Int("page", page),
		slog.Int("limit", limit),
		slog.Bool("has_more", hasMore))

	span.SetAttributes(
		attribute.Int("sessions.count", len(sessions)),
		attribute.Int("sessions.total", total),
		attribute.Int("response.page", page),
		attribute.Int("response.limit", limit),
		attribute.Bool("response.has_more", hasMore),
	)
	span.SetStatus(codes.Ok, "Chat sessions retrieved successfully")
	return response, nil
}

// Helper function to parse time from interface{}
func parseTimeFromInterface(timeInterface any) time.Time {
	switch t := timeInterface.(type) {
	case time.Time:
		return t
	case string:
		if parsed, err := time.Parse(time.RFC3339, t); err == nil {
			return parsed
		}
	}
	return time.Now()
}

// formatResponseForDisplay turns a persisted LLM response into a short
// human-readable sentence for the chat history. It handles the multi-part
// blob written by the unified stream ("[city_data]\n{...}\n\n[itinerary]\n{...}")
// in any section order, the legacy single-tag form ("[itinerary]{...}"), and
// plain text. It never returns raw JSON.
func formatResponseForDisplay(response, cityName string) string {
	if sections := splitResponseSections(response); len(sections) > 0 {
		for _, tag := range responseSectionOrder {
			body, ok := sections[tag]
			if !ok || body == "" {
				continue
			}
			if text, ok := formatSingleResponse(cleanResponseBody(body), cityName); ok {
				return text
			}
		}
		// Nothing rendered as prose: fall back to the keyword sentences over
		// the section bodies (never the raw payload).
		bodies := make([]string, 0, len(sections))
		for _, tag := range responseSectionOrder {
			if body := sections[tag]; body != "" {
				bodies = append(bodies, body)
			}
		}
		return formatFallbackSentence(strings.Join(bodies, "\n"), cityName)
	}

	cleanedResponse := cleanResponseBody(response)

	// Not JSON: return as-is (might be already formatted text).
	if !json.Valid([]byte(cleanedResponse)) {
		return response
	}

	if text, ok := formatSingleResponse(cleanedResponse, cityName); ok {
		return text
	}
	return formatFallbackSentence(cleanedResponse, cityName)
}

// cleanResponseBody strips a leading section tag and markdown code fences.
func cleanResponseBody(body string) string {
	cleaned := body
	for _, re := range responsePrefixREs {
		cleaned = re.ReplaceAllString(cleaned, "")
	}
	cleaned = jsonMarkdownRE.ReplaceAllString(cleaned, "$1")
	return strings.TrimSpace(cleaned)
}

// formatSingleResponse renders one JSON payload as prose. ok is false when
// the payload is not JSON or holds nothing that can be described.
func formatSingleResponse(cleaned, cityName string) (string, bool) {
	if !json.Valid([]byte(cleaned)) {
		return "", false
	}

	// [city_data] responses.
	var generalCity locitypes.GeneralCityData
	if err := json.Unmarshal([]byte(cleaned), &generalCity); err == nil && generalCity.City != "" {
		return formatCityDataResponse(generalCity), true
	}

	// [itinerary] responses are persisted as a bare AIItineraryResponse
	// ({"itinerary_name": ..., "points_of_interest": [...]}).
	var itinerary locitypes.AIItineraryResponse
	if err := json.Unmarshal([]byte(cleaned), &itinerary); err == nil && itinerary.ItineraryName != "" {
		return formatItineraryResponse(locitypes.AiCityResponse{AIItineraryResponse: itinerary}, cityName), true
	}

	// AiCityResponse, which also covers the nested {"points_of_interest": [...]}
	// shape of [general_pois] sections.
	var cityResponse locitypes.AiCityResponse
	if err := json.Unmarshal([]byte(cleaned), &cityResponse); err == nil {
		if len(cityResponse.PointsOfInterest) > 0 || cityResponse.AIItineraryResponse.ItineraryName != "" || len(cityResponse.AIItineraryResponse.PointsOfInterest) > 0 {
			return formatItineraryResponse(cityResponse, cityName), true
		}
		// Wrapped lists — {"hotels": [...]} and friends — are the same object
		// shape; render them with the list formatters rather than dropping to
		// the keyword guess.
		if len(cityResponse.Hotels) > 0 {
			return formatHotelResponse(cityResponse.Hotels, cityName), true
		}
		if len(cityResponse.Restaurants) > 0 {
			return formatRestaurantResponse(cityResponse.Restaurants, cityName), true
		}
		if len(cityResponse.Activities) > 0 {
			return formatPOIResponse(cityResponse.Activities, cityName), true
		}
	}

	var hotels []locitypes.HotelDetailedInfo
	if err := json.Unmarshal([]byte(cleaned), &hotels); err == nil && len(hotels) > 0 {
		return formatHotelResponse(hotels, cityName), true
	}

	var restaurants []locitypes.RestaurantDetailedInfo
	if err := json.Unmarshal([]byte(cleaned), &restaurants); err == nil && len(restaurants) > 0 {
		return formatRestaurantResponse(restaurants, cityName), true
	}

	var pois []locitypes.POIDetailedInfo
	if err := json.Unmarshal([]byte(cleaned), &pois); err == nil && len(pois) > 0 {
		return formatPOIResponse(pois, cityName), true
	}

	return "", false
}

// formatFallbackSentence guesses a sentence from keywords in text that could
// not be rendered as structured prose.
func formatFallbackSentence(text, cityName string) string {
	cleanedLower := strings.ToLower(text)

	// Check if it contains city information
	if strings.Contains(cleanedLower, "city") || strings.Contains(cleanedLower, "country") {
		return fmt.Sprintf("I found information about %s and prepared some details for you!", cityName)
	}

	// Check for content type indicators
	if strings.Contains(cleanedLower, "hotel") || strings.Contains(cleanedLower, "accommodation") {
		return fmt.Sprintf("I found some excellent hotel options in %s for you!", cityName)
	}

	if strings.Contains(cleanedLower, "restaurant") || strings.Contains(cleanedLower, "dining") {
		return fmt.Sprintf("I discovered some amazing restaurants in %s for you!", cityName)
	}

	if strings.Contains(cleanedLower, "poi") || strings.Contains(cleanedLower, "attraction") || strings.Contains(cleanedLower, "point") {
		return fmt.Sprintf("I found some exciting places to visit in %s for you!", cityName)
	}

	if strings.Contains(cleanedLower, "itinerary") || strings.Contains(cleanedLower, "plan") {
		return fmt.Sprintf("I created a personalized travel plan for %s!", cityName)
	}

	// If we can't determine the content type, return a generic message
	return fmt.Sprintf("I provided personalized recommendations for %s. Here are some great options I found for you!", cityName)
}

// Format itinerary response to readable text
func formatItineraryResponse(response locitypes.AiCityResponse, cityName string) string {
	// Determine which POI list to use and total count
	var totalPOIs int
	var firstPOIName string

	// Check both POI arrays and get the total count
	if len(response.PointsOfInterest) > 0 {
		totalPOIs += len(response.PointsOfInterest)
		firstPOIName = getFirstPOIName(response.PointsOfInterest)
	}

	if len(response.AIItineraryResponse.PointsOfInterest) > 0 {
		totalPOIs += len(response.AIItineraryResponse.PointsOfInterest)
		if firstPOIName == "" {
			firstPOIName = getFirstPOIName(response.AIItineraryResponse.PointsOfInterest)
		}
	}

	// If we have an itinerary name, use it
	if response.AIItineraryResponse.ItineraryName != "" {
		if totalPOIs > 0 {
			return fmt.Sprintf("I created a personalized itinerary called '%s' for %s with %d amazing places to visit, including %s and more!",
				response.AIItineraryResponse.ItineraryName,
				cityName,
				totalPOIs,
				firstPOIName)
		}
		return fmt.Sprintf("I created a personalized itinerary called '%s' for %s with great recommendations!",
			response.AIItineraryResponse.ItineraryName,
			cityName)
	}

	// Fallback to generic response
	if totalPOIs > 0 {
		return fmt.Sprintf("I found %d great places to visit in %s, including %s. Perfect for your trip!",
			totalPOIs,
			cityName,
			firstPOIName)
	}

	return fmt.Sprintf("I provided personalized recommendations for %s. Here are some great options I found for you!", cityName)
}

// Format hotel response to readable text
func formatHotelResponse(hotels []locitypes.HotelDetailedInfo, cityName string) string {
	if len(hotels) == 0 {
		return fmt.Sprintf("I searched for hotels in %s for you.", cityName)
	}

	return fmt.Sprintf("I found %d excellent hotel%s in %s, including %s and other great options that match your preferences!",
		len(hotels),
		pluralize(len(hotels)),
		cityName,
		hotels[0].Name)
}

// Format restaurant response to readable text
func formatRestaurantResponse(restaurants []locitypes.RestaurantDetailedInfo, cityName string) string {
	if len(restaurants) == 0 {
		return fmt.Sprintf("I searched for restaurants in %s for you.", cityName)
	}

	return fmt.Sprintf("I discovered %d fantastic restaurant%s in %s, starting with %s and many more delicious options!",
		len(restaurants),
		pluralize(len(restaurants)),
		cityName,
		restaurants[0].Name)
}

// Format POI response to readable text
func formatPOIResponse(pois []locitypes.POIDetailedInfo, cityName string) string {
	if len(pois) == 0 {
		return fmt.Sprintf("I searched for activities in %s for you.", cityName)
	}

	return fmt.Sprintf("I found %d exciting place%s to visit in %s, including %s and other amazing spots you'll love!",
		len(pois),
		pluralize(len(pois)),
		cityName,
		pois[0].Name)
}

// Format city data response to readable text
func formatCityDataResponse(cityData locitypes.GeneralCityData) string {
	result := fmt.Sprintf("Let me tell you about %s, %s! ", cityData.City, cityData.Country)

	if cityData.Description != "" {
		result += cityData.Description + " "
	}

	// Add additional details if available
	details := make([]string, 0)

	if cityData.Population != "" {
		details = append(details, fmt.Sprintf("population of %s", cityData.Population))
	}

	if cityData.Weather != "" {
		details = append(details, fmt.Sprintf("weather: %s", cityData.Weather))
	}

	if cityData.Language != "" {
		details = append(details, fmt.Sprintf("language: %s", cityData.Language))
	}

	if len(details) > 0 {
		result += "Key details: " + strings.Join(details, ", ") + ". "
	}

	if cityData.Attractions != "" {
		result += fmt.Sprintf("Notable attractions include: %s. ", cityData.Attractions)
	}

	if cityData.History != "" {
		result += fmt.Sprintf("History: %s", cityData.History)
	}

	return strings.TrimSpace(result)
}

// Helper functions
func getFirstPOIName(pois []locitypes.POIDetailedInfo) string {
	if len(pois) > 0 {
		return pois[0].Name
	}
	return "some amazing attractions"
}

func pluralize(count int) string {
	if count == 1 {
		return ""
	}
	return "s"
}

// UpdateSession updates an existing session
func (r *RepositoryImpl) UpdateSession(ctx context.Context, session locitypes.ChatSession) error {
	query := `
        UPDATE chat_sessions SET current_itinerary = $2, conversation_history = $3, session_context = $4,
                                 updated_at = $5, expires_at = $6, status = $7
        WHERE id = $1
    `
	itineraryJSON, err := json.Marshal(session.CurrentItinerary)
	if err != nil {
		r.logger.ErrorContext(ctx, "Failed to marshal itinerary", slog.Any("error", err))
		return fmt.Errorf("failed to marshal itinerary: %w", err)
	}
	historyJSON, err := json.Marshal(session.ConversationHistory)
	if err != nil {
		r.logger.ErrorContext(ctx, "Failed to marshal history", slog.Any("error", err))
		return fmt.Errorf("failed to marshal history: %w", err)
	}
	contextJSON, err := json.Marshal(session.SessionContext)
	if err != nil {
		r.logger.ErrorContext(ctx, "Failed to marshal context", slog.Any("error", err))
		return fmt.Errorf("failed to marshal context: %w", err)
	}

	_, err = r.pgpool.Exec(ctx, query, session.ID, itineraryJSON, historyJSON, contextJSON,
		session.UpdatedAt, session.ExpiresAt, session.Status)
	if err != nil {
		r.logger.ErrorContext(ctx, "Failed to update session", slog.Any("error", err))
		return fmt.Errorf("failed to update session: %w", err)
	}
	return nil
}

// AddMessageToSession appends a message to the session's conversation history
func (r *RepositoryImpl) AddMessageToSession(ctx context.Context, sessionID uuid.UUID, message locitypes.ConversationMessage) error {
	session, err := r.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	session.ConversationHistory = append(session.ConversationHistory, message)
	session.UpdatedAt = time.Now()
	return r.UpdateSession(ctx, *session)
}

func (r *RepositoryImpl) SaveSinglePOI(ctx context.Context, poi locitypes.POIDetailedInfo, userID, cityID, llmInteractionID uuid.UUID) (uuid.UUID, error) {
	ctx, span := otel.Tracer("LlmInteractionRepo").Start(ctx, "SaveSinglePOI", trace.WithAttributes(
		attribute.String("poi.name", poi.Name), /* ... */
	))
	defer span.End()

	// Validate coordinates before attempting to use them.
	if poi.Latitude < -90 || poi.Latitude > 90 || poi.Longitude < -180 || poi.Longitude > 180 {
		// Or if they are exactly 0,0 and that's considered invalid from LLM
		err := fmt.Errorf("invalid coordinates for POI %s: lat %f, lon %f", poi.Name, poi.Latitude, poi.Longitude)
		span.RecordError(err)
		return uuid.Nil, err
	}

	// If poi.ID is already set (e.g., from LLM or previous step), use it. Otherwise, generate new.
	recordID := poi.ID
	if recordID == uuid.Nil {
		recordID = uuid.New()
	}

	query := `
        INSERT INTO llm_suggested_pois (
            id, user_id, city_id, llm_interaction_id, name,
            latitude, longitude, "location",
            category, description_poi
        ) VALUES (
            $1, $2, $3, $4, $5,
            $6, $7, ST_SetSRID(ST_MakePoint($7, $6), 4326),
            $8, $9
        )
        ON CONFLICT (name, latitude, longitude) DO UPDATE SET
            name = EXCLUDED.name
        RETURNING id
    `

	var returnedID uuid.UUID
	if err := db.WithTx(ctx, r.pgpool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, query,
			recordID,           // $1: id
			userID,             // $2: user_id
			cityID,             // $3: city_id
			llmInteractionID,   // $4: llm_interaction_id
			poi.Name,           // $5: name
			poi.Latitude,       // $6: latitude column value
			poi.Longitude,      // $7: longitude column value (also used as X in ST_MakePoint)
			poi.Category,       // $8: category
			poi.DescriptionPOI, // $9: description_poi
		).Scan(&returnedID); err != nil {
			r.logger.ErrorContext(ctx, "Failed to insert llm_suggested_poi", slog.Any("error", err), slog.String("query", query), slog.String("name", poi.Name))
			span.RecordError(err)
			return fmt.Errorf("failed to save llm_suggested_poi: %w", err)
		}
		return nil
	}); err != nil {
		return uuid.Nil, err
	}

	r.logger.Info("LLM Suggested POI saved successfully", slog.String("id", returnedID.String()))
	return returnedID, nil
}

// GetPOIsBySessionSortedByDistance returns the POIs this session suggested,
// nearest first.
//
// It is scoped by session and by user. It used to filter on city alone — the
// session argument was discarded — so it returned every POI ever suggested for
// a city, by anyone, and the caller assigns the result straight onto the
// session's itinerary. llm_suggested_pois has no session column of its own, so
// the session reaches it through llm_interactions.session_id. The user filter
// is belt and braces: a session already belongs to one user.
//
// Ordering breaks ties on id so that two calls over the same rows agree, which
// matters once callers page this list rather than taking all of it.
func (r *RepositoryImpl) GetPOIsBySessionSortedByDistance(
	ctx context.Context, userID, sessionID, cityID uuid.UUID, userLocation locitypes.UserLocation,
) ([]locitypes.POIDetailedInfo, error) {
	query := `
        SELECT p.id, p.name, p.latitude, p.longitude, p.category, p.description_poi,
               ST_Distance(
                   ST_SetSRID(ST_MakePoint($3, $4), 4326)::geography,
                   p.location::geography
               ) AS distance
        FROM llm_suggested_pois p
        JOIN llm_interactions i ON i.id = p.llm_interaction_id
        WHERE i.session_id = $1
          AND p.user_id = $2 `

	args := []any{sessionID, userID, userLocation.UserLon, userLocation.UserLat}
	if cityID != uuid.Nil {
		query += "AND p.city_id = $5 "
		args = append(args, cityID)
	}
	query += "ORDER BY distance ASC, p.id ASC"

	rows, err := r.pgpool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query POIs for session: %w", err)
	}
	dbRows, err := pgx.CollectRows(rows, pgx.RowToStructByName[sessionPOIRow])
	if err != nil {
		return nil, fmt.Errorf("failed to read POIs for session: %w", err)
	}

	pois := make([]locitypes.POIDetailedInfo, 0, len(dbRows))
	for _, row := range dbRows {
		var poi locitypes.POIDetailedInfo
		poi.ID = row.ID
		poi.Name = row.Name
		if row.Latitude != nil {
			poi.Latitude = *row.Latitude
		}
		if row.Longitude != nil {
			poi.Longitude = *row.Longitude
		}
		if row.Category != nil {
			poi.Category = *row.Category
		}
		if row.DescriptionPOI != nil {
			poi.DescriptionPOI = *row.DescriptionPOI
		}
		if row.Distance != nil {
			poi.Distance = *row.Distance
		}
		pois = append(pois, poi)
	}
	return pois, nil
}

// type POIDetailedInfo struct {
// 	Name        string  `json:"name"`
// 	Latitude    float64 `json:"latitude"`
// 	Longitude   float64 `json:"longitude"`
// 	Category    string  `json:"category"`
// 	Description string  `json:"description"`
// }

// type LlmApiResponseData struct {
// 	GeneralCityData struct {
// 		City            string  `json:"city"`
// 		Country         string  `json:"country"`
// 		Description     string  `json:"description"`
// 		CenterLatitude  float64 `json:"center_latitude"`
// 		CenterLongitude float64 `json:"center_longitude"`
// 		// Add other fields from general_city_data if you need them
// 		// Population       string  `json:"population,omitempty"`
// 		// Area             string  `json:"area,omitempty"`
// 		// Timezone         string  `json:"timezone,omitempty"`
// 		// Language         string  `json:"language,omitempty"`
// 		// Weather          string  `json:"weather,omitempty"`
// 		// Attractions      string  `json:"attractions,omitempty"`
// 		// History          string  `json:"history,omitempty"`
// 	} `json:"general_city_data"`

// 	PointsOfInterest []locitypes.POIDetailedInfo `json:"points_of_interest"` // <--- ADD THIS FIELD for general POIs

// 	ItineraryResponse struct {
// 		ItineraryName      string            `json:"itinerary_name"`
// 		OverallDescription string            `json:"overall_description"`
// 		PointsOfInterest   []locitypes.POIDetailedInfo `json:"points_of_interest"` // This is for itinerary_response.points_of_interest
// 	} `json:"itinerary_response"`
// }

// type LlmApiResponse struct {
// 	SessionID string             `json:"session_id"` // Capture the top-level session_id
// 	Data      LlmApiResponseData `json:"data"`
// 	// Note: The JSON also has a "session_id" inside "data".
// 	// If you need that too, you'd add it to LlmApiResponseData:
// 	// SessionIDInsideData string `json:"session_id,omitempty"`
// }

// domainListPromptRE marks the interactions whose answer is a hotel,
// restaurant or activity list rather than places for an itinerary. The prompt
// wrapper has read "Unified Chat Stream - Domain: …" since the parallel
// generator landed; the old "Unified Chat - Domain: …" substring never matched
// it, so every hotel list was being parsed into itinerary_pois.
var domainListPromptRE = regexp.MustCompile(`(?i)Domain:\s*(dining|accommodation|activities)\b`)

// parsePOIsFromResponse collects the places a stored response text holds. A
// multi-part response is parsed one part at a time; each part may be the
// unified {"data": …} shape, an AiCityResponse, a loose collection, a single
// place, or places joined by commas without the enclosing brackets.
//
// CleanJSON strips a "[part]" header only at the very start of a text, so a
// multi-part blob fed to it whole came back as "{…}\n[general_pois]\n{…}" and
// failed at the '['; hence one section at a time (splitResponseSections, the
// same splitter the chat history uses).
func parsePOIsFromResponse(responseText string, logger *slog.Logger) ([]locitypes.POIDetailedInfo, error) {
	sections := splitResponseSections(responseText)
	if sections == nil {
		return parsePOISection(responseText, logger)
	}
	var all []locitypes.POIDetailedInfo
	for _, tag := range responseSectionOrder {
		section, ok := sections[tag]
		if !ok || section == "" {
			continue
		}
		pois, err := parsePOISection(section, logger)
		if err != nil {
			return nil, err
		}
		all = append(all, pois...)
	}
	if all == nil {
		all = []locitypes.POIDetailedInfo{}
	}
	return all, nil
}

// looksLikeJSON says whether a cleaned response could be JSON at all. Plain
// text ("Processed itinerary request for Rome", a status line persistResults
// stores when no part produced anything) is not a parse failure.
func looksLikeJSON(cleaned string) bool {
	return strings.HasPrefix(cleaned, "{") || strings.HasPrefix(cleaned, "[")
}

// parseCommaJoinedPOIs handles "{…},{…},{…}": places serialised one after
// another without the array brackets. Wrapping them restores the array.
func parseCommaJoinedPOIs(cleaned string) ([]locitypes.POIDetailedInfo, bool) {
	if !strings.HasPrefix(cleaned, "{") || !strings.HasSuffix(cleaned, "}") {
		return nil, false
	}
	var pois []locitypes.POIDetailedInfo
	if err := json.Unmarshal([]byte("["+cleaned+"]"), &pois); err != nil {
		return nil, false
	}
	var named []locitypes.POIDetailedInfo
	for _, p := range pois {
		if p.Name != "" {
			named = append(named, p)
		}
	}
	return named, len(named) > 0
}

func parsePOISection(responseText string, logger *slog.Logger) ([]locitypes.POIDetailedInfo, error) {
	cleanedResponse := generativeAI.CleanJSON(responseText)

	// An empty result (e.g. a bare "null" or a "[section]\nnull" blob) carries
	// no POIs. Return quietly instead of running every parse strategy and
	// logging a spurious WARN.
	if cleanedResponse == "" {
		logger.Debug("parsePOIsFromResponse: empty or null response, no POIs to parse")
		return []locitypes.POIDetailedInfo{}, nil
	}

	// Debug logging to see the actual cleaned response
	logger.Debug("parsePOIsFromResponse: Cleaned response debug",
		"originalLength", len(responseText),
		"cleanedLength", len(cleanedResponse),
		"cleanedPreview", cleanedResponse[:min(500, len(cleanedResponse))],
		"cleanedSuffix", func() string {
			start := max(len(cleanedResponse)-200, 0)
			return cleanedResponse[start:]
		}())

	// Check if this looks like an itinerary response instead of a POI response
	if strings.Contains(cleanedResponse, "itinerary_name") {
		logger.Debug("parsePOIsFromResponse: Response appears to be an itinerary, not POI data")
		return []locitypes.POIDetailedInfo{}, nil
	}

	// First try to parse as unified chat response format with "data" wrapper
	var unifiedResponse struct {
		Data locitypes.AiCityResponse `json:"data"`
	}
	err := json.Unmarshal([]byte(cleanedResponse), &unifiedResponse)
	if err == nil {
		// Collect POIs from both general points_of_interest and itinerary points_of_interest
		var allPOIs []locitypes.POIDetailedInfo
		if unifiedResponse.Data.PointsOfInterest != nil {
			allPOIs = append(allPOIs, unifiedResponse.Data.PointsOfInterest...)
		}
		if unifiedResponse.Data.AIItineraryResponse.PointsOfInterest != nil {
			allPOIs = append(allPOIs, unifiedResponse.Data.AIItineraryResponse.PointsOfInterest...)
		}
		if len(allPOIs) > 0 {
			logger.Debug("parsePOIsFromResponse: Parsed as unified chat response", "poiCount", len(allPOIs))
			return allPOIs, nil
		}
	} else {
		logger.Debug("parsePOIsFromResponse: Failed to parse as unified response", "error", err.Error())
	}

	// Second, try to parse as a full AiCityResponse (for legacy responses)
	var parsedResponse locitypes.AiCityResponse
	err = json.Unmarshal([]byte(cleanedResponse), &parsedResponse)
	if err == nil && parsedResponse.PointsOfInterest != nil {
		logger.Debug("parsePOIsFromResponse: Parsed as AiCityResponse", "poiCount", len(parsedResponse.PointsOfInterest))
		return parsedResponse.PointsOfInterest, nil
	} else if err != nil {
		logger.Debug("parsePOIsFromResponse: Failed to parse as AiCityResponse", "error", err.Error())
	}

	// Third, try to parse loose collections of activities/hotels/restaurants/points_of_interest
	var collectionResponse struct {
		Activities       []locitypes.POIDetailedInfo `json:"activities"`
		Hotels           []locitypes.POIDetailedInfo `json:"hotels"`
		Restaurants      []locitypes.POIDetailedInfo `json:"restaurants"`
		PointsOfInterest []locitypes.POIDetailedInfo `json:"points_of_interest"`
	}
	if err := json.Unmarshal([]byte(cleanedResponse), &collectionResponse); err == nil {
		var allPOIs []locitypes.POIDetailedInfo
		allPOIs = append(allPOIs, collectionResponse.PointsOfInterest...)
		allPOIs = append(allPOIs, collectionResponse.Restaurants...)
		allPOIs = append(allPOIs, collectionResponse.Hotels...)
		allPOIs = append(allPOIs, collectionResponse.Activities...)
		if len(allPOIs) > 0 {
			logger.Debug("parsePOIsFromResponse: Parsed as loose collection", "poiCount", len(allPOIs))
			return allPOIs, nil
		}
	}

	// Third, try to parse as a single POI (for individual POI additions)
	var singlePOI locitypes.POIDetailedInfo
	err = json.Unmarshal([]byte(cleanedResponse), &singlePOI)
	if err == nil && singlePOI.Name != "" {
		logger.Debug("parsePOIsFromResponse: Parsed as single POI", "poiName", singlePOI.Name)
		return []locitypes.POIDetailedInfo{singlePOI}, nil
	}

	// Fourth, places joined by commas with no enclosing array.
	if pois, ok := parseCommaJoinedPOIs(cleanedResponse); ok {
		logger.Debug("parsePOIsFromResponse: Parsed as comma-joined places", "poiCount", len(pois))
		return pois, nil
	}

	// Plain text was never going to parse; say so at debug level only.
	if !looksLikeJSON(cleanedResponse) {
		logger.Debug("parsePOIsFromResponse: response is not JSON, no POIs to parse",
			"responsePreview", cleanedResponse[:min(80, len(cleanedResponse))])
		return []locitypes.POIDetailedInfo{}, nil
	}

	// If all fail, log the error and return empty
	logger.Warn("parsePOIsFromResponse: Could not parse response as unified chat, AiCityResponse, or single POI",
		"error", err,
		"cleanedResponseLength", len(cleanedResponse),
		"responsePreview", cleanedResponse[:min(200, len(cleanedResponse))])
	return []locitypes.POIDetailedInfo{}, nil
}

func (r *RepositoryImpl) GetOrCreatePOI(ctx context.Context, tx pgx.Tx, POIDetailedInfo locitypes.POIDetailedInfo, cityID, _ uuid.UUID) (uuid.UUID, error) {
	var poiDBID uuid.UUID
	// Match the identity the unique index enforces, (city_id, lower(btrim(name))),
	// or a differently spelled copy of a stored place misses here, fails the
	// insert below with 23505 and aborts the caller's whole transaction.
	findPoiQuery := `SELECT id FROM points_of_interest WHERE city_id = $2 AND lower(btrim(name)) = lower(btrim($1)) LIMIT 1`
	err := tx.QueryRow(ctx, findPoiQuery, POIDetailedInfo.Name, cityID).Scan(&poiDBID)

	if errors.Is(err, pgx.ErrNoRows) {
		// ON CONFLICT covers a concurrent insert of the same place. The no-op
		// update is what makes RETURNING hand back the existing id.
		createPoiQuery := `
            INSERT INTO points_of_interest (name, city_id, location, category, description)
            VALUES ($1, $2, ST_SetSRID(ST_MakePoint($3, $4), 4326), $5, $6)
            ON CONFLICT (city_id, lower(btrim(name))) DO UPDATE SET name = points_of_interest.name
            RETURNING id`
		err = tx.QueryRow(ctx, createPoiQuery,
			POIDetailedInfo.Name,
			cityID,
			POIDetailedInfo.Longitude, // lon, lat for ST_MakePoint
			POIDetailedInfo.Latitude,
			POIDetailedInfo.Category,
			POIDetailedInfo.DescriptionPOI, // Assumes locitypes.POIDetailedInfo has DescriptionPOI from JSON
		).Scan(&poiDBID)
		if err != nil {
			r.logger.ErrorContext(ctx, "GetOrCreatePOI: Failed to insert new POI", "error", err, "poi_name", POIDetailedInfo.Name)
			return uuid.Nil, fmt.Errorf("GetOrCreatePOI: failed to insert new POI '%s': %w", POIDetailedInfo.Name, err)
		}
	} else if err != nil {
		r.logger.ErrorContext(ctx, "GetOrCreatePOI: Failed to query existing POI", "error", err, "poi_name", POIDetailedInfo.Name)
		return uuid.Nil, fmt.Errorf("GetOrCreatePOI: failed to query existing POI '%s': %w", POIDetailedInfo.Name, err)
	}
	return poiDBID, nil
}

func (r *RepositoryImpl) SaveItineraryPOIs(ctx context.Context, itineraryID uuid.UUID, pois []locitypes.POIDetailedInfo) error {
	batch := &pgx.Batch{}
	for i, poi := range pois {
		query := `
            INSERT INTO itinerary_pois (itinerary_id, poi_id, order_index, ai_description)
            VALUES ($1, $2, $3, $4)
            ON CONFLICT (itinerary_id, poi_id) DO UPDATE SET
                order_index = EXCLUDED.order_index,
                ai_description = EXCLUDED.ai_description,
                updated_at = NOW()
        `
		batch.Queue(query, itineraryID, poi.ID, i, poi.DescriptionPOI)
	}

	br := r.pgpool.SendBatch(ctx, batch)
	defer br.Close()

	for i := range pois {
		_, err := br.Exec()
		if err != nil {
			return fmt.Errorf("failed to execute batch insert for itinerary_poi %d: %w", i, err)
		}
	}

	return nil
}

// GetRecentChatSessions directly queries chat_sessions table for recent sessions
func (r *RepositoryImpl) GetRecentChatSessions(ctx context.Context, userID uuid.UUID, limit int) ([]locitypes.ChatSession, error) {
	query := `
		SELECT id, user_id, profile_id, city_name, conversation_history, created_at, updated_at, COALESCE(search_type, 'itinerary') as search_type
		FROM chat_sessions
		WHERE user_id = $1 AND status = 'active' AND parent_session_id IS NULL
		ORDER BY created_at DESC
		LIMIT $2
	`

	rows, err := r.pgpool.Query(ctx, query, userID, limit)
	if err != nil {
		r.logger.Error("Failed to query recent chat sessions", slog.Any("error", err))
		return nil, fmt.Errorf("failed to query recent chat sessions: %w", err)
	}
	defer rows.Close()

	var sessions []locitypes.ChatSession
	for rows.Next() {
		var session locitypes.ChatSession
		var historyJSON []byte
		err := rows.Scan(&session.ID, &session.UserID, &session.ProfileID, &session.CityName,
			&historyJSON, &session.CreatedAt, &session.UpdatedAt, &session.SearchType)
		if err != nil {
			r.logger.Warn("Failed to scan session row", slog.Any("error", err))
			continue
		}

		// Parse conversation history JSON
		if len(historyJSON) > 0 {
			if err := json.Unmarshal(historyJSON, &session.ConversationHistory); err != nil {
				r.logger.Warn("Failed to parse conversation history", slog.Any("error", err))
				session.ConversationHistory = []locitypes.ConversationMessage{}
			}
		}

		sessions = append(sessions, session)
	}

	return sessions, nil
}

// GetRecentChatSessionsByType directly queries chat_sessions table for recent sessions filtered by search_type
func (r *RepositoryImpl) GetRecentChatSessionsByType(ctx context.Context, userID uuid.UUID, searchType locitypes.SearchType, limit int) ([]locitypes.ChatSession, error) {
	query := `
		SELECT id, user_id, profile_id, city_name, conversation_history, created_at, updated_at, search_type
		FROM chat_sessions
		WHERE user_id = $1 AND status = 'active' AND search_type = $2 AND parent_session_id IS NULL
		ORDER BY created_at DESC
		LIMIT $3
	`

	rows, err := r.pgpool.Query(ctx, query, userID, searchType, limit)
	if err != nil {
		r.logger.Error("Failed to query recent chat sessions by type",
			slog.Any("error", err),
			slog.String("search_type", string(searchType)))
		return nil, fmt.Errorf("failed to query recent chat sessions by type: %w", err)
	}
	defer rows.Close()

	var sessions []locitypes.ChatSession
	for rows.Next() {
		var session locitypes.ChatSession
		var historyJSON []byte
		err := rows.Scan(&session.ID, &session.UserID, &session.ProfileID, &session.CityName,
			&historyJSON, &session.CreatedAt, &session.UpdatedAt, &session.SearchType)
		if err != nil {
			r.logger.Warn("Failed to scan session row", slog.Any("error", err))
			continue
		}

		// Parse conversation history JSON
		if len(historyJSON) > 0 {
			if err := json.Unmarshal(historyJSON, &session.ConversationHistory); err != nil {
				r.logger.Warn("Failed to parse conversation history", slog.Any("error", err))
				session.ConversationHistory = []locitypes.ConversationMessage{}
			}
		}

		sessions = append(sessions, session)
	}

	r.logger.Info("Retrieved chat sessions by type",
		slog.String("user_id", userID.String()),
		slog.String("search_type", string(searchType)),
		slog.Int("count", len(sessions)))

	return sessions, nil
}

// GetTrendingDiscoveries returns the most searched cities/queries today
func (r *RepositoryImpl) GetTrendingDiscoveries(ctx context.Context, limit int) ([]locitypes.TrendingDiscovery, error) {
	query := `
		SELECT
			city_name,
			COUNT(*) as search_count,
			CASE
				WHEN city_name ILIKE '%tokyo%' THEN '🍜'
				WHEN city_name ILIKE '%paris%' THEN '☕'
				WHEN city_name ILIKE '%new york%' OR city_name ILIKE '%nyc%' THEN '🏙️'
				WHEN city_name ILIKE '%bali%' THEN '🏖️'
				WHEN city_name ILIKE '%rome%' THEN '🍅'
				WHEN city_name ILIKE '%london%' THEN '☂️'
				WHEN city_name ILIKE '%barcelona%' THEN '🎨'
				ELSE '🗺️'
			END as emoji,
			COALESCE(
				(SELECT msg->>'content'
				 FROM chat_sessions cs
				 CROSS JOIN LATERAL jsonb_array_elements(cs.conversation_history) msg
				 WHERE cs.city_name = chat_sessions.city_name
				   AND msg->>'role' = 'user'
				 LIMIT 1),
				city_name
			) as first_message
		FROM chat_sessions
		WHERE created_at >= CURRENT_DATE
			AND status = 'active'
			AND city_name IS NOT NULL
			AND city_name != ''
		GROUP BY city_name
		ORDER BY search_count DESC, city_name ASC
		LIMIT $1
	`

	rows, err := r.pgpool.Query(ctx, query, limit)
	if err != nil {
		r.logger.Error("Failed to query trending discoveries", slog.Any("error", err))
		return nil, fmt.Errorf("failed to query trending discoveries: %w", err)
	}
	defer rows.Close()

	var discoveries []locitypes.TrendingDiscovery
	for rows.Next() {
		var discovery locitypes.TrendingDiscovery
		err := rows.Scan(&discovery.CityName, &discovery.SearchCount, &discovery.Emoji, &discovery.FirstMessage)
		if err != nil {
			r.logger.Warn("Failed to scan trending discovery row", slog.Any("error", err))
			continue
		}
		discoveries = append(discoveries, discovery)
	}

	r.logger.Info("Retrieved trending discoveries", slog.Int("count", len(discoveries)))
	return discoveries, nil
}

// GetFeaturedCollections returns curated featured collections
func (r *RepositoryImpl) GetFeaturedCollections(_ context.Context, limit int) ([]locitypes.FeaturedCollection, error) {
	// For now, return hardcoded collections
	// TODO: Move this to a database table when we have proper featured collections system
	collections := []locitypes.FeaturedCollection{
		{
			ID:          uuid.New(),
			Title:       "European Food Capitals",
			Description: "Culinary adventures across Europe",
			Emoji:       "🇪🇺",
			ItemCount:   12,
			Category:    "food",
			CreatedAt:   time.Now(),
		},
		{
			ID:          uuid.New(),
			Title:       "Asian Night Markets",
			Description: "Street food and night life",
			Emoji:       "🏮",
			ItemCount:   15,
			Category:    "markets",
			CreatedAt:   time.Now(),
		},
		{
			ID:          uuid.New(),
			Title:       "California Wineries",
			Description: "Wine tasting tours",
			Emoji:       "🍷",
			ItemCount:   8,
			Category:    "wine",
			CreatedAt:   time.Now(),
		},
		{
			ID:          uuid.New(),
			Title:       "Art Museums Worldwide",
			Description: "World-class art collections",
			Emoji:       "🎨",
			ItemCount:   20,
			Category:    "culture",
			CreatedAt:   time.Now(),
		},
	}

	if limit > 0 && limit < len(collections) {
		collections = collections[:limit]
	}

	r.logger.Info("Retrieved featured collections", slog.Int("count", len(collections)))
	return collections, nil
}

// sessionIDForKey turns a grouped session key back into the id a client can
// open. A real session id comes back as itself; before this, every key was
// hashed into a v5 UUID, so nothing GetChatSessions listed could be found by
// GetChatSession (the web /itinerary page and the iOS Ask Loci list both
// got "session not found" for every past session). Only the synthesized
// "city_date" keys for interactions with no session are hashed.
func sessionIDForKey(key string) uuid.UUID {
	if id, err := uuid.Parse(key); err == nil {
		return id
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(key))
}
