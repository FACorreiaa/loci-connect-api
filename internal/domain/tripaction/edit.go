package tripaction

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
)

// notifyBudget bounds telling the owner about cards stored after the turn's
// own deadline passed.
const notifyBudget = 5 * time.Second

// EditRequest is one trip-bound chat turn to turn into changes.
type EditRequest struct {
	UserID, TripID, SessionID uuid.UUID
	Message                   string
	RequestID                 string   // dedupes a re-sent turn; empty never dedupes
	EditMode                  bool     // Tasks 11 to 13
	AutoApply                 bool     // Tasks 12 and 13
	Actions                   []Action // already decided; skips extraction (Task 20)
}

// Unresolved is a place the turn named that could not be found.
type Unresolved struct {
	Query, City string
	Day         int
}

// EditResult is what one edit turn did.
type EditResult struct {
	TripID         uuid.UUID
	Trip           *trip.Trip // after a write; nil when nothing was written
	PriorVersion   int64
	AppliedVersion int64 // equals PriorVersion when nothing was written
	AddedStopIDs   []uuid.UUID
	ChangedStopIDs []uuid.UUID
	Summary        string
	Unresolved     []Unresolved
	Skipped        []string // places already on the trip (Task 12)
	Proposals      []Proposal
	AwaitsOwner    bool
	Replayed       bool
	// InFlight: a re-send whose first attempt has not finished. It carries
	// nothing yet; the caller asks the client to try again shortly.
	InFlight bool
}

// Empty is a turn that wrote nothing, offered no cards, left nothing
// unresolved or skipped, and is not a replay (in flight or finished). The
// caller answers it as usual.
func (r *EditResult) Empty() bool {
	return r == nil || (!r.Replayed && r.Trip == nil && len(r.Proposals) == 0 &&
		len(r.Unresolved) == 0 && len(r.Skipped) == 0 &&
		len(r.AddedStopIDs) == 0 && len(r.ChangedStopIDs) == 0)
}

// Edit decides what a trip-bound message asks for, charges one edit unit for
// the turn, then stores one card per change. A turn that asks for nothing,
// or whose changes cannot be found, costs nothing. Once one card is stored
// the turn is answered with the cards stored, even if a later write fails.
func (s *Service) Edit(ctx context.Context, req EditRequest) (*EditResult, error) {
	t, owner, err := s.proposer(ctx, req.UserID, req.TripID)
	if err != nil || t == nil {
		return &EditResult{TripID: req.TripID}, err
	}
	res := &EditResult{TripID: t.ID, PriorVersion: t.Version, AppliedVersion: t.Version, AwaitsOwner: !owner}

	// The release and refund must survive a cancelled request.
	bg := context.WithoutCancel(ctx)
	claimed := false
	if req.RequestID != "" && s.d.EditLog != nil {
		prior, ok, err := s.d.EditLog.Claim(ctx, req.UserID, req.RequestID, t.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return s.replay(ctx, req, prior), nil
		}
		claimed = true
	}
	release := func() {
		if claimed {
			s.d.EditLog.Release(bg, req.UserID, req.RequestID)
		}
	}

	snap := snapshotOf(t, s.d.Now())
	actions := req.Actions
	if actions != nil {
		actions = vetActions(actions, snap)
	} else if actions, err = Extract(ctx, s.d.LLM, req.Message, snap); err != nil {
		release()
		return nil, err
	}
	if len(actions) == 0 {
		release()
		return res, nil
	}

	if s.d.Meter == nil {
		release()
		return nil, ErrNoMeter
	}
	if err := s.d.Meter.Spend(ctx, req.UserID, UnitEdit); err != nil {
		release()
		return nil, err
	}

	proposals := s.resolveActions(ctx, req.UserID, t, owner, req.SessionID, actions)
	if len(proposals) == 0 {
		s.d.Meter.Refund(bg, req.UserID, UnitEdit)
		release()
		return res, nil
	}

	stored := proposals[:0:0]
	for i := range proposals {
		if err := s.d.Store.Create(ctx, &proposals[i]); err != nil {
			if len(stored) == 0 {
				s.d.Meter.Refund(bg, req.UserID, UnitEdit)
				release()
				return nil, err
			}
			// Some cards exist: the turn is answered with them. It keeps its
			// unit and a re-send replays them; an error here would make the
			// chat charge a search on top.
			s.d.Logger.WarnContext(ctx, "trip edit: storing a card failed; answering with the cards stored",
				slog.Int("stored", len(stored)), slog.Int("proposed", len(proposals)), slog.Any("error", err))
			break
		}
		stored = append(stored, proposals[i])
	}
	// A deadline may have landed between two writes: the owner still hears,
	// within a bound of its own.
	notifyCtx, cancelNotify := ctx, context.CancelFunc(func() {})
	if ctx.Err() != nil {
		notifyCtx, cancelNotify = context.WithTimeout(bg, notifyBudget)
	}
	s.proposed(notifyCtx, req.UserID, t, owner, stored)
	cancelNotify()
	s.finish(bg, req, res, stored)
	res.Proposals = stored
	return res, nil
}

func (s *Service) finish(ctx context.Context, req EditRequest, res *EditResult, stored []Proposal) {
	if req.RequestID == "" || s.d.EditLog == nil {
		return
	}
	ids := make([]uuid.UUID, len(stored))
	for i, p := range stored {
		ids[i] = p.ID
	}
	rec := EditRecord{TripID: res.TripID, PriorVersion: res.PriorVersion, AppliedVersion: res.AppliedVersion, ProposalIDs: ids, Finished: true}
	if err := s.d.EditLog.Finish(ctx, req.UserID, req.RequestID, rec); err != nil {
		s.d.Logger.WarnContext(ctx, "trip edit: could not record the finished turn", slog.Any("error", err))
	}
}

// replay answers a re-sent turn from its record: no unit, no model. A
// record for another trip replays as nothing written; an unfinished one is
// in flight (EditLog.Claim takes it over once it is old enough to have been
// abandoned).
func (s *Service) replay(ctx context.Context, req EditRequest, prior *EditRecord) *EditResult {
	res := &EditResult{TripID: req.TripID, Replayed: true}
	if prior == nil || prior.TripID != req.TripID {
		return res
	}
	if !prior.Finished {
		res.InFlight = true
		return res
	}
	res.PriorVersion, res.AppliedVersion = prior.PriorVersion, prior.AppliedVersion
	for _, id := range prior.ProposalIDs {
		p, err := s.d.Store.Get(ctx, id, req.UserID)
		if err == nil && p != nil && p.Status == StatusPending {
			res.Proposals = append(res.Proposals, *p)
		}
	}
	return res
}
