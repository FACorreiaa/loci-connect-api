package user

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/FACorreiaa/loci-connect-api/pkg/db"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

var _ UserRepo = (*PostgresUserRepo)(nil)

// UserRepo defines the contract for user data persistence.
//
//revive:disable-next-line:exported
type UserRepo interface {
	// GetUserByID retrieves a user's full profile by their unique ID.
	// Returns locitypes.ErrNotFound if the user doesn't exist or is inactive.
	GetUserByID(ctx context.Context, userID uuid.UUID) (*locitypes.UserProfile, error)

	// UpdateProfile updates mutable fields on a user's profile.
	// It takes the userID and a struct containing only the fields to be updated (use pointers).
	// Returns locitypes.ErrNotFound if the user doesn't exist.
	UpdateProfile(ctx context.Context, userID uuid.UUID, params locitypes.UpdateProfileParams) error

	UpdateLastLogin(ctx context.Context, userID uuid.UUID) error

	// MarkEmailAsVerified sets the email_verified_at timestamp.
	MarkEmailAsVerified(ctx context.Context, userID uuid.UUID) error

	// DeactivateUser marks a user as inactive (soft delete).
	// This also invalidates all active sessions/tokens.
	DeactivateUser(ctx context.Context, userID uuid.UUID) error

	// ReactivateUser marks a user as active.
	ReactivateUser(ctx context.Context, userID uuid.UUID) error

	// GetNotificationSettings returns the account's notification switches,
	// creating the default row on first read so callers never have to special
	// case "this user has never touched these".
	GetNotificationSettings(ctx context.Context, userID uuid.UUID) (*locitypes.NotificationSettings, error)

	// UpdateNotificationSettings applies a partial update and returns the
	// stored result.
	UpdateNotificationSettings(ctx context.Context, userID uuid.UUID, params locitypes.UpdateNotificationSettingsParams) (*locitypes.NotificationSettings, error)

	// DeleteUser permanently removes the user row. Owned data cascades via FK
	// ON DELETE CASCADE (self-service account deletion). Irreversible.
	DeleteUser(ctx context.Context, userID uuid.UUID) error
}

type PostgresUserRepo struct {
	logger *slog.Logger
	pgpool *pgxpool.Pool
}

func NewPostgresUserRepo(pgxpool *pgxpool.Pool, logger *slog.Logger) *PostgresUserRepo {
	return &PostgresUserRepo{
		logger: logger,
		pgpool: pgxpool,
	}
}

// userProfileRow is a local struct for GetUserByID query that includes stats fields
type userProfileRow struct {
	ID              uuid.UUID  `db:"id"`
	Username        *string    `db:"username"`
	Firstname       *string    `db:"firstname"`
	Lastname        *string    `db:"lastname"`
	PhoneNumber     *string    `db:"phone"`
	Age             *int       `db:"age"`
	City            *string    `db:"city"`
	Country         *string    `db:"country"`
	Email           string     `db:"email"`
	DisplayName     *string    `db:"display_name"`
	ProfileImageURL *string    `db:"profile_image_url"`
	EmailVerifiedAt *time.Time `db:"email_verified_at"`
	AboutYou        *string    `db:"about_you"`
	Location        *string    `db:"location"`
	Interests       []string   `db:"interests"`
	Badges          []string   `db:"badges"`
	PlacesVisited   int        `db:"places_visited"`
	ReviewsWritten  int        `db:"reviews_written"`
	ListsCreated    int        `db:"lists_created"`
	Followers       int        `db:"followers"`
	Following       int        `db:"following"`
	IsActive        bool       `db:"is_active"`
	LastLoginAt     *time.Time `db:"last_login_at"`
	Theme           *string    `db:"theme"`
	Language        *string    `db:"language"`
	Timezone        *string    `db:"timezone"`
	Units           *string    `db:"units"`
	Currency        *string    `db:"currency"`
	CreatedAt       time.Time  `db:"created_at"`
	UpdatedAt       time.Time  `db:"updated_at"`
}

func (r *PostgresUserRepo) GetUserByID(ctx context.Context, userID uuid.UUID) (*locitypes.UserProfile, error) {
	query := `
		SELECT id, username, firstname, lastname, phone, age, city,
		       country, email, display_name, profile_image_url,
		       email_verified_at, about_you, location, 
		       COALESCE(interests, '{}') as interests, 
		       COALESCE(badges, '{}') as badges,
		       -- Derived from travel history rather than read from the
		       -- users.places_visited counter. That counter had no backing rows,
		       -- so nothing could ever reconcile it and nothing did: it drifted
		       -- silently. Counting the rows costs an index scan and is correct
		       -- by construction. See internal/domain/travelhistory.
		       (SELECT COUNT(*) FROM user_visited_cities v WHERE v.user_id = users.id) as places_visited,
		       -- Same story as places_visited above: users.lists_created is a
		       -- counter column that no code path has ever incremented, so it
		       -- read 0 for every user forever. Counted from the rows instead.
		       (SELECT COUNT(*) FROM lists l WHERE l.user_id = users.id) as lists_created,
		       -- reviews_written, followers and following are counters for
		       -- features that do not exist yet: there is no reviews table and
		       -- no social graph, so nothing can write them and nothing does.
		       -- They stay 0 here rather than pretending, and the profile screen
		       -- no longer renders them as though they were real numbers.
		       0 as reviews_written,
		       0 as followers,
		       0 as following,
		       is_active, last_login_at, theme, language,
		       timezone, units, currency, created_at, updated_at
		FROM users WHERE id = $1 AND is_active = TRUE
	`

	rows, err := r.pgpool.Query(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to query user: %w", err)
	}

	row, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[userProfileRow])
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, fmt.Errorf("user not found: %w", locitypes.ErrNotFound)
		}
		return nil, fmt.Errorf("user not found: %w", err)
	}

	user := &locitypes.UserProfile{
		ID:              row.ID,
		Email:           row.Email,
		Username:        row.Username,
		Firstname:       row.Firstname,
		Lastname:        row.Lastname,
		PhoneNumber:     row.PhoneNumber,
		Age:             row.Age,
		City:            row.City,
		Country:         row.Country,
		DisplayName:     row.DisplayName,
		ProfileImageURL: row.ProfileImageURL,
		EmailVerifiedAt: row.EmailVerifiedAt,
		AboutYou:        row.AboutYou,
		Location:        row.Location,
		Interests:       row.Interests,
		Badges:          row.Badges,
		IsActive:        row.IsActive,
		LastLoginAt:     row.LastLoginAt,
		Theme:           row.Theme,
		Language:        row.Language,
		Timezone:        row.Timezone,
		Units:           row.Units,
		Currency:        row.Currency,
		CreatedAt:       row.CreatedAt,
		UpdatedAt:       row.UpdatedAt,
	}

	// Set additional fields for frontend compatibility
	user.Bio = user.AboutYou           // Map about_you to bio
	user.Avatar = user.ProfileImageURL // Map profile_image_url to avatar
	user.JoinedDate = user.CreatedAt   // Map created_at to joinedDate
	user.Stats = &locitypes.UserStats{
		PlacesVisited:  row.PlacesVisited,
		ReviewsWritten: row.ReviewsWritten,
		ListsCreated:   row.ListsCreated,
		Followers:      row.Followers,
		Following:      row.Following,
	}

	return user, nil
}

func (r *PostgresUserRepo) UpdateProfile(ctx context.Context, userID uuid.UUID, params locitypes.UpdateProfileParams) error {
	ctx, span := otel.Tracer("UserRepo").Start(ctx, "UpdateProfile", trace.WithAttributes(
		semconv.DBSystemPostgreSQL,
		attribute.String("db.operation", "UPDATE"),
		attribute.String("db.sql.table", "users"),
		attribute.String("db.user.id", userID.String()),
	))
	defer span.End()

	l := r.logger.With(slog.String("method", "UpdateProfile"), slog.String("userID", userID.String()))
	l.DebugContext(ctx, "Updating user profile", slog.Any("params", params)) // Log incoming params

	// Use squirrel or build query dynamically
	var setClauses []string
	var args []any
	argID := 1 // Argument counter for placeholders ($1, $2, ...)

	// Check each field in params. If not nil, add to SET clause and args slice.
	if params.Username != nil {
		setClauses = append(setClauses, fmt.Sprintf("username = $%d", argID))
		args = append(args, *params.Username)
		argID++
		span.SetAttributes(attribute.Bool("update.username", true)) // Add trace attribute
	}
	if params.Email != nil {
		// Nobody has proved the new address yet, and a verified email decides
		// whose account an OAuth sign-in opens.
		setClauses = append(setClauses, fmt.Sprintf(
			"email = $%[1]d, email_verified_at = CASE WHEN email = $%[1]d THEN email_verified_at END", argID))
		args = append(args, *params.Email)
		argID++
		span.SetAttributes(attribute.Bool("update.email", true))
	}
	if params.DisplayName != nil {
		setClauses = append(setClauses, fmt.Sprintf("display_name = $%d", argID))
		args = append(args, *params.DisplayName)
		argID++
		span.SetAttributes(attribute.Bool("update.display_name", true))
	}
	if params.ProfileImageURL != nil {
		setClauses = append(setClauses, fmt.Sprintf("profile_image_url = $%d", argID))
		args = append(args, *params.ProfileImageURL)
		argID++
		span.SetAttributes(attribute.Bool("update.profile_image_url", true))
	}
	if params.Firstname != nil {
		setClauses = append(setClauses, fmt.Sprintf("firstname = $%d", argID))
		args = append(args, *params.Firstname)
		argID++
		span.SetAttributes(attribute.Bool("update.firstname", true))
	}
	if params.Lastname != nil {
		setClauses = append(setClauses, fmt.Sprintf("lastname = $%d", argID))
		args = append(args, *params.Lastname)
		argID++
		span.SetAttributes(attribute.Bool("update.lastname", true))
	}
	if params.Age != nil {
		setClauses = append(setClauses, fmt.Sprintf("age = $%d", argID))
		args = append(args, *params.Age)
		argID++
		span.SetAttributes(attribute.Bool("update.age", true))
	}
	if params.City != nil {
		setClauses = append(setClauses, fmt.Sprintf("city = $%d", argID))
		args = append(args, *params.City)
		argID++
		span.SetAttributes(attribute.Bool("update.city", true))
	}
	if params.Country != nil {
		setClauses = append(setClauses, fmt.Sprintf("country = $%d", argID))
		args = append(args, *params.Country)
		argID++
		span.SetAttributes(attribute.Bool("update.country", true))
	}
	if params.AboutYou != nil {
		setClauses = append(setClauses, fmt.Sprintf("about_you = $%d", argID))
		args = append(args, *params.AboutYou)
		argID++
		span.SetAttributes(attribute.Bool("update.about_you", true))
	}
	if params.Location != nil {
		setClauses = append(setClauses, fmt.Sprintf("location = $%d", argID))
		args = append(args, *params.Location)
		argID++
		span.SetAttributes(attribute.Bool("update.location", true))
	}
	if params.Interests != nil {
		setClauses = append(setClauses, fmt.Sprintf("interests = $%d", argID))
		args = append(args, *params.Interests)
		argID++
		span.SetAttributes(attribute.Bool("update.interests", true))
	}
	if params.PhoneNumber != nil {
		setClauses = append(setClauses, fmt.Sprintf("phone = $%d", argID))
		args = append(args, *params.PhoneNumber)
		argID++
		span.SetAttributes(attribute.Bool("update.phone", true))
	}
	if params.Badges != nil {
		setClauses = append(setClauses, fmt.Sprintf("badges = $%d", argID))
		args = append(args, *params.Badges)
		argID++
		span.SetAttributes(attribute.Bool("update.badges", true))
	}
	if params.Theme != nil {
		setClauses = append(setClauses, fmt.Sprintf("theme = $%d", argID))
		args = append(args, *params.Theme)
		argID++
		span.SetAttributes(attribute.Bool("update.theme", true))
	}
	if params.Language != nil {
		setClauses = append(setClauses, fmt.Sprintf("language = $%d", argID))
		args = append(args, *params.Language)
		argID++
		span.SetAttributes(attribute.Bool("update.language", true))
	}
	if params.Timezone != nil {
		setClauses = append(setClauses, fmt.Sprintf("timezone = $%d", argID))
		args = append(args, *params.Timezone)
		argID++
		span.SetAttributes(attribute.Bool("update.timezone", true))
	}
	if params.Units != nil {
		setClauses = append(setClauses, fmt.Sprintf("units = $%d", argID))
		args = append(args, *params.Units)
		argID++
		span.SetAttributes(attribute.Bool("update.units", true))
	}
	if params.Currency != nil {
		setClauses = append(setClauses, fmt.Sprintf("currency = $%d", argID))
		args = append(args, *params.Currency)
		argID++
		span.SetAttributes(attribute.Bool("update.currency", true))
	}

	// If no fields were provided to update, return early (or error?)
	if len(setClauses) == 0 {
		l.WarnContext(ctx, "UpdateProfile called with no fields to update")
		span.SetStatus(codes.Ok, "No update fields provided") // Not an error, just no-op
		return nil                                            // Or return specific error locitypes.ErrBadRequest("no update fields provided")
	}

	// Add updated_at clause (always update this if other fields change)
	setClauses = append(setClauses, fmt.Sprintf("updated_at = $%d", argID))
	args = append(args, time.Now())
	argID++

	// Final WHERE clause argument
	args = append(args, userID)

	// Construct the final query
	query := fmt.Sprintf("UPDATE users SET %s WHERE id = $%d AND is_active = TRUE",
		strings.Join(setClauses, ", "), // e.g., "username = $1, age = $2, updated_at = $3"
		argID,                          // The placeholder for userID
	)

	l.DebugContext(ctx, "Executing dynamic update query", slog.String("query", query), slog.Int("arg_count", len(args)))

	// Execute the dynamic query
	tag, err := r.pgpool.Exec(ctx, query, args...)
	if err != nil {
		// Add specific error checking (e.g., unique constraint violations on email/username if updated)
		l.ErrorContext(ctx, "Failed to execute update profile query", slog.Any("error", err))
		span.RecordError(err)
		span.SetStatus(codes.Error, "DB UPDATE failed")
		return fmt.Errorf("database error updating profile: %w", err)
	}

	// Check if the user existed and was updated
	if tag.RowsAffected() == 0 {
		l.WarnContext(ctx, "User not found or no update occurred", slog.Int64("rows_affected", tag.RowsAffected()))
		span.SetStatus(codes.Error, "User not found or no change")
		// Check if user exists to differentiate "not found" vs "no effective change"
		var exists bool
		checkErr := r.pgpool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE id = $1 AND is_active = TRUE)", userID).Scan(&exists)
		if checkErr == nil && !exists {
			return fmt.Errorf("user not found for update: %w", locitypes.ErrNotFound)
		}
		// If user exists, maybe the provided values were the same as existing ones.
		// Or maybe user was inactive. Treat as not found for simplicity for now.
		return fmt.Errorf("user not found or update failed: %w", locitypes.ErrNotFound)
	}

	l.InfoContext(ctx, "User profile updated successfully")
	span.SetStatus(codes.Ok, "Profile updated")
	return nil
}

// UpdateLastLogin implements user.UserRepo.
func (r *PostgresUserRepo) UpdateLastLogin(ctx context.Context, userID uuid.UUID) error {
	ctx, span := otel.Tracer("UserRepo").Start(ctx, "UpdateLastLogin", trace.WithAttributes(
		semconv.DBSystemPostgreSQL,
		attribute.String("db.operation", "UPDATE"),
		attribute.String("db.sql.table", "users"),
		attribute.String("db.user.id", userID.String()),
	))
	defer span.End()

	l := r.logger.With(slog.String("method", "UpdateLastLogin"), slog.String("userID", userID.String()))
	l.DebugContext(ctx, "Updating user last login timestamp")

	query := `
        UPDATE users
        SET last_login_at = $1, updated_at = $1
        WHERE id = $2`

	now := time.Now()
	tag, err := r.pgpool.Exec(ctx, query, now, userID)
	if err != nil {
		l.ErrorContext(ctx, "Failed to update user last login timestamp", slog.Any("error", err))
		span.RecordError(err)
		span.SetStatus(codes.Error, "DB UPDATE failed")
		return fmt.Errorf("database error updating last login: %w", err)
	}

	if tag.RowsAffected() == 0 {
		err := fmt.Errorf("user not found: %w", locitypes.ErrNotFound)
		l.WarnContext(ctx, "Attempted to update last login for non-existent user")
		span.RecordError(err)
		span.SetStatus(codes.Error, "User not found")
		return err
	}

	l.InfoContext(ctx, "User last login timestamp updated successfully")
	span.SetStatus(codes.Ok, "Last login updated")
	return nil
}

// MarkEmailAsVerified implements user.UserRepo.
func (r *PostgresUserRepo) MarkEmailAsVerified(ctx context.Context, userID uuid.UUID) error {
	ctx, span := otel.Tracer("UserRepo").Start(ctx, "MarkEmailAsVerified", trace.WithAttributes(
		semconv.DBSystemPostgreSQL,
		attribute.String("db.operation", "UPDATE"),
		attribute.String("db.sql.table", "users"),
		attribute.String("db.user.id", userID.String()),
	))
	defer span.End()

	l := r.logger.With(slog.String("method", "MarkEmailAsVerified"), slog.String("userID", userID.String()))
	l.DebugContext(ctx, "Marking user email as verified")

	query := `
        UPDATE users
        SET email_verified_at = $1, updated_at = $1
        WHERE id = $2 AND email_verified_at IS NULL`

	now := time.Now()
	tag, err := r.pgpool.Exec(ctx, query, now, userID)
	if err != nil {
		l.ErrorContext(ctx, "Failed to mark user email as verified", slog.Any("error", err))
		span.RecordError(err)
		span.SetStatus(codes.Error, "DB UPDATE failed")
		return fmt.Errorf("database error marking email as verified: %w", err)
	}

	if tag.RowsAffected() == 0 {
		// Check if the user exists
		var exists bool
		err := r.pgpool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id = $1)", userID).Scan(&exists)
		if err != nil {
			l.ErrorContext(ctx, "Failed to check if user exists", slog.Any("error", err))
			span.RecordError(err)
			span.SetStatus(codes.Error, "DB query failed")
			return fmt.Errorf("database error checking user existence: %w", err)
		}

		if !exists {
			err := fmt.Errorf("user not found: %w", locitypes.ErrNotFound)
			l.WarnContext(ctx, "Attempted to mark email as verified for non-existent user")
			span.RecordError(err)
			span.SetStatus(codes.Error, "User not found")
			return err
		}

		// User exists but email is already verified
		l.InfoContext(ctx, "User email already verified")
		span.SetStatus(codes.Ok, "Email already verified")
		return nil
	}

	l.InfoContext(ctx, "User email marked as verified successfully")
	span.SetStatus(codes.Ok, "Email verified")
	return nil
}

// DeactivateUser implements user.UserRepo.
func (r *PostgresUserRepo) DeactivateUser(ctx context.Context, userID uuid.UUID) error {
	ctx, span := otel.Tracer("UserRepo").Start(ctx, "DeactivateUser", trace.WithAttributes(
		semconv.DBSystemPostgreSQL,
		attribute.String("db.operation", "UPDATE"),
		attribute.String("db.sql.table", "users"),
		attribute.String("db.user.id", userID.String()),
	))
	defer span.End()

	l := r.logger.With(slog.String("method", "DeactivateUser"), slog.String("userID", userID.String()))
	l.DebugContext(ctx, "Deactivating user")

	// alreadyInactive is set inside the tx when the user exists but is not active,
	// so we can return nil after the (no-op) commit instead of erroring.
	var alreadyInactive bool
	if err := db.WithTxBegin(ctx, r.pgpool, func(tx pgx.Tx) error {
		// First, check if the user exists and is active
		var isActive bool
		if err := tx.QueryRow(ctx, "SELECT is_active FROM users WHERE id = $1", userID).Scan(&isActive); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				l.WarnContext(ctx, "Attempted to deactivate non-existent user")
				span.RecordError(err)
				span.SetStatus(codes.Error, "User not found")
				return fmt.Errorf("user not found: %w", locitypes.ErrNotFound)
			}
			l.ErrorContext(ctx, "Failed to check user active status", slog.Any("error", err))
			span.RecordError(err)
			span.SetStatus(codes.Error, "DB query failed")
			return fmt.Errorf("database error checking user status: %w", err)
		}

		if !isActive {
			alreadyInactive = true
			return nil
		}

		// Deactivate the user
		if _, err := tx.Exec(ctx, "UPDATE users SET is_active = FALSE, updated_at = $1 WHERE id = $2", time.Now(), userID); err != nil {
			l.ErrorContext(ctx, "Failed to deactivate user", slog.Any("error", err))
			span.RecordError(err)
			span.SetStatus(codes.Error, "DB UPDATE failed")
			return fmt.Errorf("database error deactivating user: %w", err)
		}

		// Sign the user out.
		//
		// This used to mark rows in refresh_tokens and sessions, neither of
		// which has ever had a row inserted into it: both were superseded by
		// user_sessions and left behind. So deactivating an account updated
		// nothing, reported success, and the account's refresh tokens went on
		// working until they expired on their own.
		if _, err := tx.Exec(ctx, "DELETE FROM user_sessions WHERE user_id = $1", userID); err != nil {
			l.ErrorContext(ctx, "Failed to end user sessions", slog.Any("error", err))
			span.RecordError(err)
			span.SetStatus(codes.Error, "DB DELETE failed")
			return fmt.Errorf("database error ending user sessions: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}

	if alreadyInactive {
		l.InfoContext(ctx, "User is already inactive")
		span.SetStatus(codes.Ok, "User already inactive")
		return nil
	}

	l.InfoContext(ctx, "User deactivated successfully")
	span.SetStatus(codes.Ok, "User deactivated")
	return nil
}

// ReactivateUser implements user.UserRepo.
func (r *PostgresUserRepo) ReactivateUser(ctx context.Context, userID uuid.UUID) error {
	ctx, span := otel.Tracer("UserRepo").Start(ctx, "ReactivateUser", trace.WithAttributes(
		semconv.DBSystemPostgreSQL,
		attribute.String("db.operation", "UPDATE"),
		attribute.String("db.sql.table", "users"),
		attribute.String("db.user.id", userID.String()),
	))
	defer span.End()

	l := r.logger.With(slog.String("method", "ReactivateUser"), slog.String("userID", userID.String()))
	l.DebugContext(ctx, "Reactivating user")

	// Check if the user exists and is inactive
	var isActive bool
	err := r.pgpool.QueryRow(ctx, "SELECT is_active FROM users WHERE id = $1", userID).Scan(&isActive)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			l.WarnContext(ctx, "Attempted to reactivate non-existent user")
			span.RecordError(err)
			span.SetStatus(codes.Error, "User not found")
			return fmt.Errorf("user not found: %w", locitypes.ErrNotFound)
		}
		l.ErrorContext(ctx, "Failed to check user active status", slog.Any("error", err))
		span.RecordError(err)
		span.SetStatus(codes.Error, "DB query failed")
		return fmt.Errorf("database error checking user status: %w", err)
	}

	if isActive {
		l.InfoContext(ctx, "User is already active")
		span.SetStatus(codes.Ok, "User already active")
		return nil
	}

	// Reactivate the user
	_, err = r.pgpool.Exec(ctx, "UPDATE users SET is_active = TRUE, updated_at = $1 WHERE id = $2", time.Now(), userID)
	if err != nil {
		l.ErrorContext(ctx, "Failed to reactivate user", slog.Any("error", err))
		span.RecordError(err)
		span.SetStatus(codes.Error, "DB UPDATE failed")
		return fmt.Errorf("database error reactivating user: %w", err)
	}

	l.InfoContext(ctx, "User reactivated successfully")
	span.SetStatus(codes.Ok, "User reactivated")
	return nil
}

// DeleteUser permanently removes the user and cascades owned data via FK
// ON DELETE CASCADE. Irreversible — callers must confirm intent upstream.
func (r *PostgresUserRepo) DeleteUser(ctx context.Context, userID uuid.UUID) error {
	ct, err := r.pgpool.Exec(ctx, "DELETE FROM users WHERE id = $1", userID)
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return fmt.Errorf("user not found")
	}
	return nil
}

// GetNotificationSettings returns the account's switches, inserting the default
// row on first read. search_finished is delivered as a push to the account's
// registered devices; the others still just record a preference.
func (r *PostgresUserRepo) GetNotificationSettings(ctx context.Context, userID uuid.UUID) (*locitypes.NotificationSettings, error) {
	// Upsert-on-read so every caller gets a row rather than having to treat
	// "never configured" as a separate state. personalization_settings does the
	// same thing for the same reason.
	query := `
		INSERT INTO notification_settings (user_id)
		VALUES ($1)
		ON CONFLICT (user_id) DO UPDATE SET user_id = EXCLUDED.user_id
		RETURNING recommendations, trip_reminders, search_finished, friend_activity,
			leaderboard_visible, streak_reminders, progress_updates, city_board_visible, nearby_fits, cheers, updated_at`

	var out locitypes.NotificationSettings
	if err := r.pgpool.QueryRow(ctx, query, userID).
		Scan(&out.Recommendations, &out.TripReminders, &out.SearchFinished, &out.FriendActivity,
			&out.LeaderboardVisible, &out.StreakReminders, &out.ProgressUpdates, &out.CityBoardVisible, &out.NearbyFits, &out.Cheers, &out.UpdatedAt); err != nil {
		return nil, fmt.Errorf("read notification settings: %w", err)
	}
	return &out, nil
}

// UpdateNotificationSettings applies a partial update. A nil field is a switch
// the request did not mention and keeps whatever is stored. search_finished is
// delivered as a push to the account's registered devices; the others still
// just record a preference.
func (r *PostgresUserRepo) UpdateNotificationSettings(ctx context.Context, userID uuid.UUID, params locitypes.UpdateNotificationSettingsParams) (*locitypes.NotificationSettings, error) {
	query := `
		INSERT INTO notification_settings (user_id, recommendations, trip_reminders, search_finished, friend_activity,
			leaderboard_visible, streak_reminders, progress_updates, city_board_visible, nearby_fits, cheers, updated_at)
		VALUES ($1, COALESCE($2, FALSE), COALESCE($3, FALSE), COALESCE($4, TRUE), COALESCE($5, TRUE),
			COALESCE($6, TRUE), COALESCE($7, TRUE), COALESCE($8, TRUE), COALESCE($9, TRUE), COALESCE($10, FALSE), COALESCE($11, TRUE), NOW())
		ON CONFLICT (user_id) DO UPDATE SET
			recommendations = COALESCE($2, notification_settings.recommendations),
			trip_reminders  = COALESCE($3, notification_settings.trip_reminders),
			search_finished = COALESCE($4, notification_settings.search_finished),
			friend_activity = COALESCE($5, notification_settings.friend_activity),
			leaderboard_visible = COALESCE($6, notification_settings.leaderboard_visible),
			streak_reminders    = COALESCE($7, notification_settings.streak_reminders),
			progress_updates    = COALESCE($8, notification_settings.progress_updates),
			city_board_visible  = COALESCE($9, notification_settings.city_board_visible),
			nearby_fits         = COALESCE($10, notification_settings.nearby_fits),
			cheers              = COALESCE($11, notification_settings.cheers),
			updated_at      = NOW()
		RETURNING recommendations, trip_reminders, search_finished, friend_activity,
			leaderboard_visible, streak_reminders, progress_updates, city_board_visible, nearby_fits, cheers, updated_at`

	var out locitypes.NotificationSettings
	if err := r.pgpool.QueryRow(ctx, query, userID, params.Recommendations, params.TripReminders, params.SearchFinished, params.FriendActivity,
		params.LeaderboardVisible, params.StreakReminders, params.ProgressUpdates, params.CityBoardVisible, params.NearbyFits, params.Cheers).
		Scan(&out.Recommendations, &out.TripReminders, &out.SearchFinished, &out.FriendActivity,
			&out.LeaderboardVisible, &out.StreakReminders, &out.ProgressUpdates, &out.CityBoardVisible, &out.NearbyFits, &out.Cheers, &out.UpdatedAt); err != nil {
		return nil, fmt.Errorf("update notification settings: %w", err)
	}
	return &out, nil
}
