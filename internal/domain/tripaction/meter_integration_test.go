//go:build integration

package tripaction

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/subscription"
)

type planStub struct {
	plan string
	err  error
}

func (p planStub) EffectivePlan(context.Context, uuid.UUID) (string, error) { return p.plan, p.err }

func newTestUser(t *testing.T) uuid.UUID {
	t.Helper()
	uid := uuid.New()
	_, err := testDB.Exec(context.Background(), `INSERT INTO users (id, email) VALUES ($1, $2)`, uid, "meter-"+uid.String()+"@loci.test")
	require.NoError(t, err)
	return uid
}

func usage(t *testing.T, uid uuid.UUID) (edits, replans, rows int) {
	t.Helper()
	require.NoError(t, testDB.QueryRow(context.Background(),
		`SELECT COALESCE(SUM(edits),0), COALESCE(SUM(replans),0), COUNT(*) FROM trip_edit_daily_usage WHERE user_id = $1`, uid).Scan(&edits, &replans, &rows))
	return edits, replans, rows
}

func TestMeterSpendsToTheCapThenRefuses(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		unit Unit
	}{{"edit", UnitEdit}, {"replan", UnitReplan}} {
		t.Run(tc.name, func(t *testing.T) {
			uid := newTestUser(t)
			m := NewMeter(testDB, planStub{plan: "free"}, MeterLimits{EditFree: 2, ReplanFree: 2}, slog.Default())
			require.NoError(t, m.Spend(ctx, uid, tc.unit))
			require.NoError(t, m.Spend(ctx, uid, tc.unit))
			err := m.Spend(ctx, uid, tc.unit)
			var le *LimitError
			require.True(t, errors.As(err, &le))
			require.Equal(t, LimitError{Unit: tc.unit, Plan: "free", Limit: 2}, *le)
			e, r, _ := usage(t, uid)
			if tc.unit == UnitEdit {
				require.Equal(t, 2, e)
				require.Equal(t, 0, r)
			} else {
				require.Equal(t, 2, r)
				require.Equal(t, 0, e)
			}
		})
		t.Run(tc.name+" zero limit", func(t *testing.T) {
			uid := newTestUser(t)
			m := NewMeter(testDB, planStub{plan: "free"}, MeterLimits{}, slog.Default())
			var le *LimitError
			require.True(t, errors.As(m.Spend(ctx, uid, tc.unit), &le))
			require.Equal(t, 0, le.Limit)
			_, _, rows := usage(t, uid)
			require.Equal(t, 0, rows)
		})
	}
}

func TestMeterUsesTheEffectivePlan(t *testing.T) {
	ctx := context.Background()
	uid := newTestUser(t)
	m := NewMeter(testDB, planStub{plan: subscription.PlanPremiumMonthly}, MeterLimits{EditFree: 1, EditPro: 3, ReplanFree: 1, ReplanPro: 3}, slog.Default())
	for i := 0; i < 3; i++ {
		require.NoError(t, m.Spend(ctx, uid, UnitEdit))
	}
	var le *LimitError
	require.True(t, errors.As(m.Spend(ctx, uid, UnitEdit), &le))
	require.Equal(t, 3, le.Limit)
	require.Equal(t, subscription.PlanPremiumMonthly, le.Plan)
}

func TestMeterPlanLookupErrorIsReturned(t *testing.T) {
	uid := newTestUser(t)
	boom := errors.New("boom")
	m := NewMeter(testDB, planStub{err: boom}, MeterLimits{EditFree: 5, EditPro: 5}, slog.Default())
	err := m.Spend(context.Background(), uid, UnitEdit)
	require.ErrorIs(t, err, boom)
	var le *LimitError
	require.False(t, errors.As(err, &le))
	_, _, rows := usage(t, uid)
	require.Equal(t, 0, rows)
}

func TestMeterRefund(t *testing.T) {
	ctx := context.Background()
	uid := newTestUser(t)
	m := NewMeter(testDB, planStub{plan: "free"}, MeterLimits{EditFree: 5, ReplanFree: 5}, slog.Default())
	require.NoError(t, m.Spend(ctx, uid, UnitEdit))
	m.Refund(ctx, uid, UnitEdit)
	e, _, _ := usage(t, uid)
	require.Equal(t, 0, e)
	m.Refund(ctx, uid, UnitEdit)
	e, _, _ = usage(t, uid)
	require.Equal(t, 0, e)

	require.NoError(t, m.Spend(ctx, uid, UnitEdit))
	e, r, _ := usage(t, uid)
	require.Equal(t, 1, e)
	require.Equal(t, 0, r)
	m.Refund(ctx, uid, UnitReplan)
	e, r, _ = usage(t, uid)
	require.Equal(t, 1, e)
	require.Equal(t, 0, r)
}

func TestMeterConcurrentSpend(t *testing.T) {
	uid := newTestUser(t)
	m := NewMeter(testDB, planStub{plan: "free"}, MeterLimits{EditFree: 5}, slog.Default())
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if m.Spend(context.Background(), uid, UnitEdit) == nil {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 5, ok.Load())
	e, _, _ := usage(t, uid)
	require.Equal(t, 5, e)
}
