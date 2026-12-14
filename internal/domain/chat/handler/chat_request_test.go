package handler

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	chatv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/chat/chatconnect"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/common"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/service"
)

// capturingService records the ChatContext the handler builds and ends the
// stream at once.
type capturingService struct {
	service.LlmInteractiontService
	got chan common.ChatContext
	// turn is what RouteTripTurn answers: a search unless a test says not.
	turn common.TripTurn
}

func (s capturingService) ProcessUnifiedChatMessageStream(cc common.ChatContext) error {
	s.got <- cc
	return nil
}

func (s capturingService) RouteTripTurn(common.ChatContext) (common.TripTurn, error) {
	return s.turn, nil
}

func streamAndCapture(t *testing.T, msg *chatv1.ChatRequest) common.ChatContext {
	t.Helper()
	return streamAndCaptureTurn(t, msg, common.TripTurn{})
}

// streamAndCaptureTurn is streamAndCapture with RouteTripTurn answering turn.
func streamAndCaptureTurn(t *testing.T, msg *chatv1.ChatRequest, turn common.TripTurn) common.ChatContext {
	t.Helper()
	svc := capturingService{got: make(chan common.ChatContext, 1), turn: turn}
	h := NewChatHandler(svc, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)

	mux := http.NewServeMux()
	path, handler := chatconnect.NewChatServiceHandler(h,
		connect.WithInterceptors(claimsInjector{userID: uuid.New().String()}))
	mux.Handle(path, handler)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := chatconnect.NewChatServiceClient(srv.Client(), srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	stream, err := client.StreamChat(ctx, connect.NewRequest(msg))
	require.NoError(t, err)
	for stream.Receive() {
	}
	select {
	case cc := <-svc.got:
		return cc
	case <-time.After(5 * time.Second):
		t.Fatal("service was never called")
		return common.ChatContext{}
	}
}

func TestStreamChatReadsEditFields(t *testing.T) {
	t.Run("set", func(t *testing.T) {
		cc := streamAndCapture(t, &chatv1.ChatRequest{
			Message:  "hello",
			CityName: proto.String("Porto"),
			Capabilities: []chatv1.ClientCapability{
				chatv1.ClientCapability_CLIENT_CAPABILITY_TRIP_EDIT,
			},
			Intent:    chatv1.ChatIntent_CHAT_INTENT_SEARCH,
			RequestId: proto.String("r1"),
		})
		require.True(t, cc.TripEditCapable)
		require.True(t, cc.SearchOnly)
		require.Equal(t, "r1", cc.RequestID)
	})
	t.Run("unset", func(t *testing.T) {
		cc := streamAndCapture(t, &chatv1.ChatRequest{
			Message:  "hello",
			CityName: proto.String("Porto"),
		})
		require.False(t, cc.TripEditCapable)
		require.False(t, cc.SearchOnly)
		require.Empty(t, cc.RequestID)
	})
}

// ChatRequest.timezone reaches the service as ChatContext.Timezone, and is
// "" when the client sent none.
func TestChatRequestCarriesTheTimezone(t *testing.T) {
	cc := streamAndCapture(t, &chatv1.ChatRequest{
		Message: "hello", CityName: proto.String("Porto"), Timezone: "Europe/Lisbon",
	})
	require.Equal(t, "Europe/Lisbon", cc.Timezone)

	cc = streamAndCapture(t, &chatv1.ChatRequest{Message: "hello", CityName: proto.String("Porto")})
	require.Empty(t, cc.Timezone)
}

// A session follow-up the edit path found nothing to change in reaches the
// pipeline naming the session's trip, so the generation refreshes it; any
// other search names none.
func TestStreamChatCarriesTheSessionTripToThePipeline(t *testing.T) {
	msg := func() *chatv1.ChatRequest {
		return &chatv1.ChatRequest{Message: "make it more relaxed", CityName: proto.String("Lisbon")}
	}
	tripID := uuid.New()
	cc := streamAndCaptureTurn(t, msg(), common.TripTurn{SessionTripID: tripID})
	require.Equal(t, tripID, cc.FollowUpTripID)

	cc = streamAndCaptureTurn(t, msg(), common.TripTurn{})
	require.Equal(t, uuid.Nil, cc.FollowUpTripID)
}
