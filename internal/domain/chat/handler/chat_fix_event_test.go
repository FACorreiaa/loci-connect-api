package handler

import (
	"testing"
	"time"

	achievementv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/achievement"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
)

// A fix's trip_edit goes out through decodeData (a JSON round trip) and
// EditToProto: every change and the day's finish come through intact.
func TestFixResultSurvivesEventDecode(t *testing.T) {
	owner := uuid.New()
	from, to, fromDur, toDur := int32(600), int32(630), int32(90), int32(60)
	rarity := float32(12.5)
	in := &tripaction.EditResult{
		TripID: uuid.New(), PriorVersion: 3, AppliedVersion: 4, Summary: "Shifted A; swapped B.", Fix: true,
		ChangedStopIDs: []uuid.UUID{uuid.New()}, AddedStopIDs: []uuid.UUID{uuid.New()},
		Changes: []trip.FixChange{
			{
				Kind: trip.FixRetimed, StopID: uuid.New(), StopName: "A",
				FromStart: &from, ToStart: &to, FromDuration: &fromDur, ToDuration: &toDur, Why: "You're 30 min behind.",
			},
			{
				Kind: trip.FixReplaced, StopID: uuid.New(), StopName: "B", ToDayID: uuid.New(), ToDayNumber: 2,
				NewStopID: uuid.New(), NewStopName: "C", HoursUnverified: true, Why: "B is closed.",
			},
		},
		Finish: &trip.DayFinish{
			PointsAwarded: 40, DayFinished: true, TripFinished: true,
			Unlocked: []*achievementv1.Achievement{{
				Id: "rain-dancer", Title: "Rain dancer", Description: "Fixed a wet day", Icon: "cloud", Category: "moments",
				Kind: achievementv1.AchievementKind(1), Tier: achievementv1.AchievementTier(2),
				Steps:    []*achievementv1.TierStep{{Tier: achievementv1.AchievementTier(1), Threshold: 3, EarnedAt: timestamppb.New(time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC))}},
				Progress: 3, NextTarget: 5, RarityPct: &rarity, Hidden: true, IsNew: true,
				EarnedAt: timestamppb.New(time.Date(2026, 12, 10, 15, 4, 5, 6, time.UTC)),
			}},
		},
	}

	var out tripaction.EditResult
	require.True(t, decodeData(in, &out))
	require.Equal(t, in.Changes, out.Changes)
	require.Nil(t, out.Changes[1].FromStart, "an unset minute stays unset")
	require.True(t, out.Fix)
	require.False(t, out.NothingToDo)

	want, got := tripaction.EditToProto(in, owner), tripaction.EditToProto(&out, owner)
	require.True(t, proto.Equal(want, got), "want %v\ngot  %v", want, got)
	require.Len(t, got.GetChanges(), 2)
	require.NotNil(t, got.GetChanges()[0].FromStartMinute)
	require.Nil(t, got.GetChanges()[1].FromStartMinute)
	require.Equal(t, int32(40), got.GetFinish().GetPointsAwarded())
	require.Len(t, got.GetFinish().GetUnlocked(), 1)
	require.True(t, proto.Equal(in.Finish.Unlocked[0], got.GetFinish().GetUnlocked()[0]))
}
