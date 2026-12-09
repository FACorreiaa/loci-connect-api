package trip

import (
	"context"
	"errors"

	"connectrpc.com/connect"

	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
)

// FixDay answers Unimplemented until a fixer is attached.
func (h *Handler) FixDay(_ context.Context, _ *connect.Request[tripv1.FixDayRequest]) (*connect.Response[tripv1.FixDayResponse], error) {
	return nil, connect.NewError(connect.CodeUnimplemented, errors.New("fix my day is not enabled"))
}
