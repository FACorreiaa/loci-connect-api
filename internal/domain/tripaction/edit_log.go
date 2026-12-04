package tripaction

import (
	"context"
	"encoding/json"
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

// EditRecord is what one edit turn did: enough to answer a re-send with
// the same reply.
type EditRecord struct {
	TripID                       uuid.UUID
	PriorVersion, AppliedVersion int64
	ProposalIDs                  []uuid.UUID
	Summary                      string
	AddedStopIDs, ChangedStopIDs []uuid.UUID
	Skipped                      []string
	Unresolved                   []Unresolved
	Finished                     bool
}

// unresolvedRow is how an Unresolved is kept in trip_edit_requests.unresolved.
type unresolvedRow struct {
	Query string `json:"query"`
	City  string `json:"city"`
	Day   int    `json:"day"`
}

func encodeUnresolved(us []Unresolved) (string, error) {
	rows := make([]unresolvedRow, len(us))
	for i, u := range us {
		rows[i] = unresolvedRow(u)
	}
	b, err := json.Marshal(rows)
	return string(b), err
}

func decodeUnresolved(raw []byte) ([]Unresolved, error) {
	var rows []unresolvedRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	out := make([]Unresolved, len(rows))
	for i, r := range rows {
		out[i] = Unresolved(r)
	}
	return out, nil
}

// orEmpty keeps a nil slice out of a NOT NULL array column.
func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// orNil reads an empty array column back as nil, as the turn had it.
func orNil[T any](s []T) []T {
	if len(s) == 0 {
		return nil
	}
	return s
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
			 SET trip_id = $3, created_at = NOW(), prior_version = NULL, applied_version = NULL, proposal_ids = '{}',
			     summary = '', added_stop_ids = '{}', changed_stop_ids = '{}', skipped = '{}', unresolved = '[]'
			 WHERE user_id = $1 AND request_id = $2 AND finished_at IS NULL
			   AND created_at < NOW() - make_interval(secs => $4)`,
			userID, requestID, tripID, editClaimStale.Seconds())
		if err != nil {
			return nil, false, fmt.Errorf("take over edit request: %w", err)
		}
		if tag.RowsAffected() == 1 {
			return nil, true, nil
		}
		rec, err := l.read(ctx, userID, requestID)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, false, fmt.Errorf("read edit request: %w", err)
		}
		return rec, false, nil
	}
	return nil, false, fmt.Errorf("claim edit request %q: row kept vanishing", requestID)
}

func (l *pgEditLog) read(ctx context.Context, userID uuid.UUID, requestID string) (*EditRecord, error) {
	var (
		rec        EditRecord
		unresolved []byte
	)
	err := l.pool.QueryRow(ctx,
		`SELECT trip_id, COALESCE(prior_version, 0), COALESCE(applied_version, 0), proposal_ids,
		        summary, added_stop_ids, changed_stop_ids, skipped, unresolved, finished_at IS NOT NULL
		 FROM trip_edit_requests WHERE user_id = $1 AND request_id = $2`, userID, requestID).
		Scan(&rec.TripID, &rec.PriorVersion, &rec.AppliedVersion, &rec.ProposalIDs,
			&rec.Summary, &rec.AddedStopIDs, &rec.ChangedStopIDs, &rec.Skipped, &unresolved, &rec.Finished)
	if err != nil {
		return nil, err
	}
	if rec.Unresolved, err = decodeUnresolved(unresolved); err != nil {
		return nil, err
	}
	rec.AddedStopIDs, rec.ChangedStopIDs, rec.Skipped = orNil(rec.AddedStopIDs), orNil(rec.ChangedStopIDs), orNil(rec.Skipped)
	return &rec, nil
}

func (l *pgEditLog) Finish(ctx context.Context, userID uuid.UUID, requestID string, rec EditRecord) error {
	unresolved, err := encodeUnresolved(rec.Unresolved)
	if err != nil {
		return fmt.Errorf("finish edit request: %w", err)
	}
	if _, err := l.pool.Exec(ctx,
		`UPDATE trip_edit_requests
		 SET prior_version = $3, applied_version = $4, proposal_ids = $5, summary = $6, added_stop_ids = $7,
		     changed_stop_ids = $8, skipped = $9, unresolved = $10, finished_at = NOW()
		 WHERE user_id = $1 AND request_id = $2`,
		userID, requestID, rec.PriorVersion, rec.AppliedVersion, orEmpty(rec.ProposalIDs), rec.Summary,
		orEmpty(rec.AddedStopIDs), orEmpty(rec.ChangedStopIDs), orEmpty(rec.Skipped), unresolved); err != nil {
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
