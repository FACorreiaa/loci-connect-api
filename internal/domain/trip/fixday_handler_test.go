package trip

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect"

	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
)

func TestFixDayWithoutAFixerIsUnimplemented(t *testing.T) {
	h := NewHandler(&fakeTripRepo{}, "", nil, nil)
	_, err := h.FixDay(context.Background(), connect.NewRequest(&tripv1.FixDayRequest{}))
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeUnimplemented {
		t.Fatalf("want CodeUnimplemented, got %v", err)
	}
}
