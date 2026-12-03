package tripaction

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// editLogTTL is how long a request_id is remembered.
const editLogTTL = 48 * time.Hour

// editClaimStale is how long an unfinished claim stands. Past it the attempt
// is taken to be abandoned (the process died or panicked mid-Edit, or its
// Release failed) and the next Claim takes it over. An Edit takes at most
// the chat's 20s proposal budget, so a live one never gets this old.
const editClaimStale = 2 * time.Minute

// EditRecord is what one edit turn did.
type EditRecord struct {
	TripID                       uuid.UUID
	PriorVersion, AppliedVersion int64
	ProposalIDs                  []uuid.UUID
	Finished                     bool
}

// EditLog dedupes a re-sent edit turn by the client's request_id, so the
// re-send neither costs a second unit nor applies twice.
type EditLog interface {
	// Claim records that requestID is being answered. claimed is false when
	// it was seen before; prior then holds what that run did. An unfinished
	// claim older than editClaimStale is taken over (claimed true), so a claim
	// a crash or panic left behind heals itself after two minutes; a
	// finished one never is.
	Claim(ctx context.Context, userID uuid.UUID, requestID string, tripID uuid.UUID) (prior *EditRecord, claimed bool, err error)
	// Finish records what the run did.
	Finish(ctx context.Context, userID uuid.UUID, requestID string, rec EditRecord) error
	// Release forgets a run that wrote nothing, so a retry may claim again. Best effort.
	Release(ctx context.Context, userID uuid.UUID, requestID string)
}

type pgEditLog struct{ pool *pgxpool.Pool }

// NewEditLog keeps the log in trip_edit_requests.
func NewEditLog(pool *pgxpool.Pool) EditLog { return &pgEditLog{pool: pool} }

func (l *pgEditLog) Claim(ctx context.Context, userID uuid.UUID, requestID string, tripID uuid.UUID) (*EditRecord, bool, error) {
	if _, err := l.pool.Exec(ctx,
		`DELETE FROM trip_edit_requests WHERE user_id = $1 AND created_at < NOW() - make_interval(secs => $2)`,
		userID, editLogTTL.Seconds()); err != nil {
		return nil, false, fmt.Errorf("expire edit requests: %w", err)
	}
	// A concurrent Claim may expire the row between the insert and the read;
	// the second pass then inserts it afresh.
	for range 2 {
		tag, err := l.pool.Exec(ctx,
			`INSERT INTO trip_edit_requests (user_id, request_id, trip_id) VALUES ($1, $2, $3)
			 ON CONFLICT (user_id, request_id) DO NOTHING`, userID, requestID, tripID)
		if err != nil {
			return nil, false, fmt.Errorf("claim edit request: %w", err)
		}
		if tag.RowsAffected() == 1 {
			return nil, true, nil
		}
		// The WHERE is re-checked under the row lock, so of several re-sends
		// racing for an abandoned claim only the first moves created_at and wins.
		tag, err = l.pool.Exec(ctx,
			`UPDATE trip_edit_requests
			 SET trip_id = $3, created_at = NOW(), prior_version = NULL, applied_version = NULL, proposal_ids = '{}'
			 WHERE user_id = $1 AND request_id = $2 AND finished_at IS NULL
			   AND created_at < NOW() - make_interval(secs => $4)`,
			userID, requestID, tripID, editClaimStale.Seconds())
		if err != nil {
			return nil, false, fmt.Errorf("take over edit request: %w", err)
		}
		if tag.RowsAffected() == 1 {
			return nil, true, nil
		}
		var rec EditRecord
		err = l.pool.QueryRow(ctx,
			`SELECT trip_id, COALESCE(prior_version, 0), COALESCE(applied_version, 0), proposal_ids, finished_at IS NOT NULL
			 FROM trip_edit_requests WHERE user_id = $1 AND request_id = $2`, userID, requestID).
			Scan(&rec.TripID, &rec.PriorVersion, &rec.AppliedVersion, &rec.ProposalIDs, &rec.Finished)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, false, fmt.Errorf("read edit request: %w", err)
		}
		return &rec, false, nil
	}
	return nil, false, fmt.Errorf("claim edit request %q: row kept vanishing", requestID)
}

func (l *pgEditLog) Finish(ctx context.Context, userID uuid.UUID, requestID string, rec EditRecord) error {
	ids := rec.ProposalIDs
	if ids == nil {
		ids = []uuid.UUID{}
	}
	if _, err := l.pool.Exec(ctx,
		`UPDATE trip_edit_requests
		 SET prior_version = $3, applied_version = $4, proposal_ids = $5, finished_at = NOW()
		 WHERE user_id = $1 AND request_id = $2`,
		userID, requestID, rec.PriorVersion, rec.AppliedVersion, ids); err != nil {
		return fmt.Errorf("finish edit request: %w", err)
	}
	return nil
}

func (l *pgEditLog) Release(ctx context.Context, userID uuid.UUID, requestID string) {
	if _, err := l.pool.Exec(context.WithoutCancel(ctx),
		`DELETE FROM trip_edit_requests WHERE user_id = $1 AND request_id = $2`, userID, requestID); err != nil {
		slog.WarnContext(ctx, "release edit request", "error", err)
	}
}
