package tripaction

import (
	"errors"
	"fmt"
	"testing"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/subscription"
)

func TestLimitErrorMessage(t *testing.T) {
	require.Equal(t, "You've used today's 20 AI edits. Edit the trip by hand, or try again tomorrow.",
		(&LimitError{Unit: UnitEdit, Plan: "free", Limit: 20}).Error())
	require.Equal(t, "You've used today's 3 AI re-plans. Try again tomorrow.",
		(&LimitError{Unit: UnitReplan, Plan: "free", Limit: 3}).Error())
}

func TestLimitConnectError(t *testing.T) {
	for _, tc := range []struct {
		unit   Unit
		reason string
	}{
		{UnitEdit, subscription.QuotaReasonEditDaily},
		{UnitReplan, subscription.QuotaReasonReplanDaily},
	} {
		le := &LimitError{Unit: tc.unit, Plan: "free", Limit: 7}
		ce := LimitConnectError(fmt.Errorf("spend: %w", le))
		require.NotNil(t, ce)
		require.Equal(t, connect.CodeResourceExhausted, ce.Code())
		require.Equal(t, le.Error(), ce.Message())
		require.Equal(t, tc.reason, ce.Meta().Get(subscription.QuotaReasonHeader))
	}
	require.Nil(t, LimitConnectError(errors.New("boom")))
	require.Nil(t, LimitConnectError(nil))
}

func TestUnmeteredNeverRefuses(t *testing.T) {
	for i := 0; i < 1000; i++ {
		require.NoError(t, Unmetered.Spend(t.Context(), [16]byte{}, UnitEdit))
	}
}
