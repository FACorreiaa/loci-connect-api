package tripaction

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/subscription"
)

// Unit is what the daily caps count.
type Unit string

const (
	// UnitEdit is one AI edit turn.
	UnitEdit Unit = "edit"
	// UnitReplan is one regenerated set of days.
	UnitReplan Unit = "replan"
)

// ErrNoMeter is what a service built without a Meter answers: trip edits fail
// closed rather than run unmetered.
var ErrNoMeter = errors.New("trip edits are not metered")

// Meter counts the day's AI edits and re-plans against the user's plan.
type Meter interface {
	// Spend takes one unit of today's allowance. *LimitError at the cap.
	Spend(ctx context.Context, userID uuid.UUID, u Unit) error
	// Refund gives one back, never below zero. Best effort: it logs, it does not fail.
	Refund(ctx context.Context, userID uuid.UUID, u Unit)
}

// LimitError is a spend refused at the day's cap.
type LimitError struct {
	Unit  Unit
	Plan  string
	Limit int
}

func (e *LimitError) Error() string {
	if e.Unit == UnitReplan {
		return fmt.Sprintf("You've used today's %d AI re-plans. Try again tomorrow.", e.Limit)
	}
	return fmt.Sprintf("You've used today's %d AI edits. Edit the trip by hand, or try again tomorrow.", e.Limit)
}

// Reason is the X-Loci-Quota-Reason value for this refusal.
func (e *LimitError) Reason() string {
	if e.Unit == UnitReplan {
		return subscription.QuotaReasonReplanDaily
	}
	return subscription.QuotaReasonEditDaily
}

// LimitConnectError is the one place a cap refusal becomes a Connect error:
// ResourceExhausted, message from Error(), X-Loci-Quota-Reason from Reason().
// nil when err is not a *LimitError.
func LimitConnectError(err error) *connect.Error {
	var le *LimitError
	if !errors.As(err, &le) {
		return nil
	}
	ce := connect.NewError(connect.CodeResourceExhausted, errors.New(le.Error()))
	ce.Meta().Set(subscription.QuotaReasonHeader, le.Reason())
	return ce
}

// MeterLimits are the daily caps per plan. Zero or less refuses every request.
type MeterLimits struct{ EditFree, EditPro, ReplanFree, ReplanPro int }

// PlanSource answers which plan applies to a user (*subscription.Service).
type PlanSource interface {
	EffectivePlan(ctx context.Context, userID uuid.UUID) (string, error)
}

type pgMeter struct {
	pool   *pgxpool.Pool
	plans  PlanSource
	limits MeterLimits
	logger *slog.Logger
}

// NewMeter meters against trip_edit_daily_usage, days by the database's CURRENT_DATE.
func NewMeter(pool *pgxpool.Pool, plans PlanSource, limits MeterLimits, logger *slog.Logger) Meter {
	if logger == nil {
		logger = slog.Default()
	}
	return &pgMeter{pool: pool, plans: plans, limits: limits, logger: logger}
}

func (m *pgMeter) limit(u Unit, pro bool) int {
	switch {
	case u == UnitReplan && pro:
		return m.limits.ReplanPro
	case u == UnitReplan:
		return m.limits.ReplanFree
	case pro:
		return m.limits.EditPro
	}
	return m.limits.EditFree
}

func column(u Unit) (string, error) {
	switch u {
	case UnitEdit:
		return "edits", nil
	case UnitReplan:
		return "replans", nil
	}
	return "", fmt.Errorf("tripaction: unknown meter unit %q", u)
}

func (m *pgMeter) Spend(ctx context.Context, userID uuid.UUID, u Unit) error {
	col, err := column(u)
	if err != nil {
		return err
	}
	plan, err := m.plans.EffectivePlan(ctx, userID)
	if err != nil {
		return fmt.Errorf("look up plan: %w", err)
	}
	limit := m.limit(u, subscription.IsProPlan(plan))
	refused := &LimitError{Unit: u, Plan: plan, Limit: limit}
	// A fresh row would take its first unit without ever meeting the WHERE,
	// so a cap of zero is answered before the insert.
	if limit <= 0 {
		return refused
	}
	// col comes from the closed switch above, never from input.
	q := fmt.Sprintf(`
		INSERT INTO trip_edit_daily_usage (user_id, day, %[1]s)
		VALUES ($1, CURRENT_DATE, 1)
		ON CONFLICT (user_id, day)
		DO UPDATE SET %[1]s = trip_edit_daily_usage.%[1]s + 1
		WHERE trip_edit_daily_usage.%[1]s < $2`, col)
	tag, err := m.pool.Exec(ctx, q, userID, limit)
	if err != nil {
		return fmt.Errorf("spend %s: %w", u, err)
	}
	if tag.RowsAffected() == 0 {
		return refused
	}
	return nil
}

func (m *pgMeter) Refund(ctx context.Context, userID uuid.UUID, u Unit) {
	col, err := column(u)
	if err != nil {
		m.logger.Warn("trip meter refund", "err", err)
		return
	}
	q := fmt.Sprintf(`UPDATE trip_edit_daily_usage SET %[1]s = GREATEST(%[1]s - 1, 0) WHERE user_id = $1 AND day = CURRENT_DATE`, col)
	if _, err := m.pool.Exec(ctx, q, userID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		m.logger.Warn("trip meter refund failed", "unit", u, "user_id", userID, "err", err)
	}
}

type unmetered struct{}

func (unmetered) Spend(context.Context, uuid.UUID, Unit) error { return nil }
func (unmetered) Refund(context.Context, uuid.UUID, Unit)      {}

// Unmetered never refuses; for tests.
var Unmetered Meter = unmetered{}
