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

// EditRequest is one trip-bound chat turn to turn into changes. It carries
// no position: a fix it hands off runs with none (R-F1); only the FixDay
// RPC, which reads the device's position at the tap, carries one.
type EditRequest struct {
	UserID, TripID, SessionID uuid.UUID
	Message                   string
	RequestID                 string   // dedupes a re-sent turn; empty never dedupes
	EditMode                  bool     // Tasks 11 to 13
	AutoApply                 bool     // Tasks 12 and 13
	Actions                   []Action // already decided; skips extraction (Task 20)
	// StrictNames: a named add writes only a stored place whose folded name
	// is the asked name's; one that merely holds it is unresolved. Ask
	// Loci's edit_trip sets it, so a typed fragment ("Lisbon") never writes a
	// place the user did not name ("Lisbon Story Centre").
	StrictNames bool
	// Timezone is the request's IANA zone, "" when none. A fix reads it
	// only for a city with no stored zone; it is never stored.
	Timezone string
}

// Unresolved is a place or stop an edit-mode turn named that could not be
// found: Query as asked; City the one city it was looked for in (on a
// one-city trip, the trip's city), empty when that was several; Day the day
// named, 0 when none was.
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
	Skipped        []string // places already on the trip, not added again
	Proposals      []Proposal
	AwaitsOwner    bool
	Replayed       bool
	// InFlight: a re-send whose first attempt has not finished. It carries
	// nothing yet; the caller asks the client to try again shortly.
	InFlight bool
	// Fix: the turn was a "Fix my day". NothingToDo, Changes and Finish are
	// the fix's (see trip.DayFixResult).
	Fix         bool
	NothingToDo bool
	Changes     []trip.FixChange
	Finish      *trip.DayFinish
}

// FixEdit is a fix's result as an edit turn's. Trip is set only when the
// fix wrote one, as for any edit.
func FixEdit(r *trip.DayFixResult, tripID uuid.UUID) *EditResult {
	if r == nil {
		return &EditResult{TripID: tripID, Fix: true, NothingToDo: true}
	}
	out := &EditResult{
		TripID: tripID, PriorVersion: r.PriorVersion, AppliedVersion: r.AppliedVersion,
		AddedStopIDs: r.AddedStopIDs, ChangedStopIDs: r.ChangedStopIDs, Summary: r.Summary,
		Replayed: r.Replayed, Fix: true, NothingToDo: r.NothingToDo, Changes: r.Changes, Finish: r.Finish,
	}
	if r.AppliedVersion != r.PriorVersion {
		out.Trip = r.Trip
	}
	return out
}

// Empty is a turn that wrote nothing, offered no cards, left nothing
// unresolved or skipped, is not a replay (in flight or finished) and is not
// a fix (a fix is always answered, "nothing to do" included). The caller
// answers it as usual.
func (r *EditResult) Empty() bool {
	return r == nil || (!r.Replayed && !r.Fix && r.Trip == nil && len(r.Proposals) == 0 &&
		len(r.Unresolved) == 0 && len(r.Skipped) == 0 &&
		len(r.AddedStopIDs) == 0 && len(r.ChangedStopIDs) == 0)
}

// Edit decides what a trip-bound message asks for, charges one edit unit for
// the turn, then makes the changes: as cards, or, for the trip's owner in
// edit mode with AutoApply, its stop edits written as one trip version (see
// planEdit), retried once on a version conflict (writeEdits). A turn that
// asks for nothing costs nothing, nor does one whose changes cannot be found
// outside edit mode; in edit mode what cannot be found is listed in
// Unresolved, and that is an answer. Once the trip is written, a place is
// found already on it or unresolved, or one card is stored, the turn is
// answered and keeps its unit, even if a later card fails to store. An edit-
// mode turn whose context ends before its write returns the context's error,
// having written nothing, as does any other error before the write; the
// unit is refunded and the request released.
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
			return s.replay(ctx, req, prior, t, owner), nil
		}
		claimed = true
	}
	release := func() {
		if claimed {
			s.d.EditLog.Release(bg, req.UserID, req.RequestID)
		}
	}

	snap := snapshotOf(t, s.d.Now())
	snap.EditMode = req.EditMode
	today := -1
	// A question, another day or an ordinary edit is never offered a fix
	// (mayFix): a silent change to today must be what the message asks for.
	if req.EditMode && s.d.Fix.Enabled && mayFix(req.Message) {
		today = s.dayToday(ctx, t, req.Timezone)
		snap.FixToday = today >= 0
	}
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
	if actions[0].Kind == KindFixDay {
		// vetActions keeps a fix alone. The fix spends (and refunds) the
		// turn's one unit itself; this turn's claim records the outcome,
		// and a co-planner's card with it.
		fixed, err := s.editFix(ctx, req, t, owner, actions[0], today)
		switch {
		case err != nil:
			release()
			return nil, err
		case fixed.NothingToDo:
			release()
		default:
			s.finish(bg, req, fixed, fixed.Proposals)
		}
		return fixed, nil
	}

	if s.d.Meter == nil {
		release()
		return nil, ErrNoMeter
	}
	if err := s.d.Meter.Spend(ctx, req.UserID, UnitEdit); err != nil {
		release()
		return nil, err
	}

	plan := s.planEdit(ctx, req, t, owner, actions)
	if req.EditMode && ctx.Err() != nil {
		// The lookups were cut short: what was found may be partial, so
		// nothing is written.
		s.d.Meter.Refund(bg, req.UserID, UnitEdit)
		release()
		return nil, ctx.Err()
	}
	if t, err = s.writeEdits(ctx, req, t, &plan, res); err != nil {
		s.d.Meter.Refund(bg, req.UserID, UnitEdit)
		release()
		return nil, err
	}
	if plan.empty() {
		s.d.Meter.Refund(bg, req.UserID, UnitEdit)
		release()
		return res, nil
	}
	res.Skipped, res.Unresolved, res.Summary = plan.skipped, plan.unresolved, plan.summary()
	// A written trip, a skipped place or an unresolved one is already an
	// answer; from here on the unit is kept and a re-send replays.
	answered := res.Trip != nil || len(res.Skipped) > 0 || len(res.Unresolved) > 0

	proposals := plan.cards()
	stored := proposals[:0:0]
	for i := range proposals {
		if err := s.d.Store.Create(ctx, &proposals[i]); err != nil {
			if len(stored) == 0 && !answered {
				s.d.Meter.Refund(bg, req.UserID, UnitEdit)
				release()
				return nil, err
			}
			// The turn is answered with what it did. It keeps its unit and a
			// re-send replays it; an error here would make the chat charge a
			// search on top.
			s.d.Logger.WarnContext(ctx, "trip edit: storing a card failed; answering with what was done",
				slog.Int("stored", len(stored)), slog.Int("proposed", len(proposals)),
				slog.Bool("written", res.Trip != nil), slog.Any("error", err))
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
	rec := EditRecord{
		TripID: res.TripID, PriorVersion: res.PriorVersion, AppliedVersion: res.AppliedVersion, ProposalIDs: ids,
		Summary: res.Summary, AddedStopIDs: res.AddedStopIDs, ChangedStopIDs: res.ChangedStopIDs,
		Skipped: res.Skipped, Unresolved: res.Unresolved, Finished: true,
	}
	if err := s.d.EditLog.Finish(ctx, req.UserID, req.RequestID, rec); err != nil {
		s.d.Logger.WarnContext(ctx, "trip edit: could not record the finished turn", slog.Any("error", err))
	}
}

// replay answers a re-sent turn from its record: no unit, no model. A
// record for another trip replays as nothing written; an unfinished one is
// in flight (EditLog.Claim takes it over once it is old enough to have been
// abandoned). Otherwise it is the first reply again: its versions, stop
// ids, summary, skipped and unresolved places, and the cards still pending.
// A turn that wrote the trip replays with t, the trip as it is now.
func (s *Service) replay(ctx context.Context, req EditRequest, prior *EditRecord, t *trip.Trip, owner bool) *EditResult {
	res := &EditResult{TripID: req.TripID, Replayed: true, AwaitsOwner: !owner}
	if prior == nil || prior.TripID != req.TripID {
		return res
	}
	if !prior.Finished {
		res.InFlight = true
		return res
	}
	res.PriorVersion, res.AppliedVersion = prior.PriorVersion, prior.AppliedVersion
	res.Summary, res.AddedStopIDs, res.ChangedStopIDs = prior.Summary, prior.AddedStopIDs, prior.ChangedStopIDs
	res.Skipped, res.Unresolved = prior.Skipped, prior.Unresolved
	if prior.AppliedVersion != prior.PriorVersion {
		res.Trip = t
	}
	for _, id := range prior.ProposalIDs {
		p, err := s.d.Store.Get(ctx, id, req.UserID)
		if err == nil && p != nil && p.Status == StatusPending {
			res.Proposals = append(res.Proposals, *p)
		}
	}
	return res
}
