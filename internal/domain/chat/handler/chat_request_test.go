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
}

func (s capturingService) ProcessUnifiedChatMessageStream(cc common.ChatContext) error {
	s.got <- cc
	return nil
}

func (capturingService) RouteTripTurn(common.ChatContext) (common.TripTurn, error) {
	return common.TripTurn{}, nil
}

func streamAndCapture(t *testing.T, msg *chatv1.ChatRequest) common.ChatContext {
	t.Helper()
	svc := capturingService{got: make(chan common.ChatContext, 1)}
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
		require.True(t, cc.TripTurnRouted, "a turn that reaches the pipeline was routed as a search")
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
