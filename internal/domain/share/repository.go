package share

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound is returned when a share code does not resolve.
var ErrNotFound = errors.New("share not found")

// Share is the persisted share record.
type Share struct {
	Code        string
	ContentType int32
	ContentID   string
	Title       string
	Description string
	ImageURL    string
	CreatedBy   *uuid.UUID
	ViewCount   int32
	CreatedAt   time.Time
}

type Repository interface {
	Create(ctx context.Context, s *Share) error
	GetByCode(ctx context.Context, code string) (*Share, error)
	// IncrementView bumps view_count and returns the share with the new count.
	IncrementView(ctx context.Context, code string) (*Share, error)
}

type repository struct {
	db     *pgxpool.Pool
	logger *slog.Logger
}

func NewRepository(db *pgxpool.Pool, logger *slog.Logger) Repository {
	return &repository{db: db, logger: logger.With(slog.String("component", "share-repository"))}
}

const shareCols = `share_code, content_type, content_id, title, description, image_url, created_by, view_count, created_at`

func scanShare(row pgx.Row) (*Share, error) {
	var s Share
	if err := row.Scan(&s.Code, &s.ContentType, &s.ContentID, &s.Title, &s.Description,
		&s.ImageURL, &s.CreatedBy, &s.ViewCount, &s.CreatedAt); err != nil {
		return nil, err
	}
	return &s, nil
}

func (r *repository) Create(ctx context.Context, s *Share) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO shares (share_code, content_type, content_id, title, description, image_url, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		s.Code, s.ContentType, s.ContentID, s.Title, s.Description, s.ImageURL, s.CreatedBy)
	return err
}

// OwnershipChecker reports whether a user owns a piece of content. Shares of
// owned content (lists, saved itineraries, trips) check it; places are
// public and anyone may share them.
type OwnershipChecker interface {
	OwnsContent(ctx context.Context, userID uuid.UUID, contentType int32, contentID string) (bool, error)
}

// ownedContentTables names the table and owner column per owned content type
// (ShareContentType numbers).
var ownedContentTables = map[int32]string{
	4: "user_saved_itineraries",
	5: "lists",
	7: "trips",
}

// tripContentType is the ShareContentType of a trip.
const tripContentType int32 = 7

// shareLive keeps a share of a trip from resolving once the trip is deleted
// or purged (shares.content_id has no FK). Other content types are unaffected.
const shareLive = ` AND (content_type <> 7 OR EXISTS (
	SELECT 1 FROM trips t WHERE t.id::text = shares.content_id AND t.deleted_at IS NULL))`

// OwnsContent implements OwnershipChecker. An id that is not a UUID is owned
// by nobody.
func (r *repository) OwnsContent(ctx context.Context, userID uuid.UUID, contentType int32, contentID string) (bool, error) {
	table, ok := ownedContentTables[contentType]
	if !ok {
		return true, nil
	}
	id, err := uuid.Parse(contentID)
	if err != nil {
		return false, nil
	}
	// A soft-deleted trip is owned by nobody: no new link for it.
	live := ""
	if contentType == tripContentType {
		live = " AND deleted_at IS NULL"
	}
	var owned bool
	err = r.db.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM `+table+` WHERE id = $1 AND user_id = $2`+live+`)`, id, userID).Scan(&owned)
	return owned, err
}

func (r *repository) GetByCode(ctx context.Context, code string) (*Share, error) {
	s, err := scanShare(r.db.QueryRow(ctx, `SELECT `+shareCols+` FROM shares WHERE share_code = $1`+shareLive, code))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return s, err
}

func (r *repository) IncrementView(ctx context.Context, code string) (*Share, error) {
	s, err := scanShare(r.db.QueryRow(ctx,
		`UPDATE shares SET view_count = view_count + 1 WHERE share_code = $1`+shareLive+` RETURNING `+shareCols, code))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return s, err
}
