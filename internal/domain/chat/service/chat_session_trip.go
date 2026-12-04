package service

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/chat/common"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/tripaction"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// PlanReplacer offers "Replace your plan with this" on a kept trip for days
// already generated (*tripaction.Service).
type PlanReplacer interface {
	ProposePlanReplace(ctx context.Context, userID, tripID, sessionID uuid.UUID, days []trip.TripDay) (*tripaction.Proposal, error)
}

// SetPlanReplacer attaches what a session follow-up uses to offer its plan
// to a kept trip. Nil: a kept trip is left alone and no card is sent.
func (l *ServiceImpl) SetPlanReplacer(r PlanReplacer) { l.planReplacer = r }

// SetTripProvenance attaches the edit-history check that tells an untouched
// draft (replaced silently) from an edited one (offered a card). Nil offers
// the card for every trip.
func (l *ServiceImpl) SetTripProvenance(p trip.Provenance) { l.tripProvenance = p }

// saveTurnTrip auto-persists the generated itinerary as an editable TripDraft
// so it appears in /trips. Best-effort for itinerary/general domains: a
// trip-save error never fails the stream. The trip's id is stashed on
// cc.TripID so the completion event can deep-link the client to /trips/:id.
//
// A session follow-up the edit path found nothing to change in
// (cc.FollowUpTripID) refreshes that trip instead (refreshFollowUpTrip).
// Without one, or when it does not apply, the turn saves as it always has.
func (l *ServiceImpl) saveTurnTrip(ctx, storageCtx context.Context, cc *common.ChatContext, data *locitypes.AiCityResponse, runID string, cityID uuid.UUID) {
	if l.refreshFollowUpTrip(ctx, storageCtx, cc, data, runID, cityID) {
		return
	}
	// A follow-up in a session that already has its trip keeps that trip: the
	// traveller may have edited it, and a second one would both fork the plan
	// and leave the itinerary page pointing at an unedited copy.
	if kept := l.sessionTripToKeep(storageCtx, *cc); kept != uuid.Nil {
		cc.TripID = kept
		cc.SuppressTripSave = true
	}
	if l.tripRepo != nil && !cc.SuppressTripSave && (cc.Domain == locitypes.DomainItinerary || cc.Domain == locitypes.DomainGeneral) {
		if tr := buildTripFromCityResponse(cc, data, runID); tr != nil {
			saved, terr := l.tripRepo.SaveTrip(storageCtx, tr, 0)
			if terr != nil {
				l.logger.WarnContext(ctx, "auto trip persist failed", slog.Any("error", terr))
			} else if saved != nil {
				cc.TripID = saved.ID
				l.logger.InfoContext(ctx, "auto-persisted trip from itinerary",
					slog.String("trip_id", saved.ID.String()), slog.Int("days", len(saved.Days)))
			}
		}
	}
}

// refreshFollowUpTrip refreshes the session's trip a follow-up regenerated
// (cc.FollowUpTripID) and reports whether it took care of this turn's trip.
//
// The follow-up went through the edit path first, which found nothing to
// change, so the new plan is what the traveller asked for. An untouched
// draft (untouchedDraft) is still the chat's own: its days are replaced with
// a "chat" save, so it stays a draft and no card is needed. Any other trip,
// kept or ever edited, is the traveller's: it is left alone and the plan is
// offered as one replace_plan card, sent here, before
// the completion event.
//
// Anything else returns false and the turn saves as it always has: no
// follow-up trip, a turn that saves nothing (a bound turn, a multi-city
// child), an answer that is not a plan, a session that was not resumed, a
// trip that is gone, deleted or not the caller's, and a plan for another
// city. A multi-city trip counts as another city: one city's plan would
// replace every city's days.
func (l *ServiceImpl) refreshFollowUpTrip(ctx, storageCtx context.Context, cc *common.ChatContext, data *locitypes.AiCityResponse, runID string, cityID uuid.UUID) bool {
	if cc.FollowUpTripID == uuid.Nil || l.tripRepo == nil || cc.SuppressTripSave || cc.TripID != uuid.Nil {
		return false
	}
	if cc.Domain != locitypes.DomainItinerary && cc.Domain != locitypes.DomainGeneral {
		return false
	}
	if cc.RequestedSessionID == uuid.Nil || cc.SessionID != cc.RequestedSessionID {
		return false
	}
	plan := buildTripFromCityResponse(cc, data, runID)
	if plan == nil {
		return false
	}
	existing, err := l.tripRepo.GetTrip(storageCtx, cc.FollowUpTripID, cc.UserID)
	if err != nil {
		l.logger.WarnContext(ctx, "session follow-up trip unavailable; saving as usual",
			slog.String("trip_id", cc.FollowUpTripID.String()), slog.Any("error", err))
		return false
	}
	if !sameTripCity(existing, cc.CityName, cityID) {
		return false
	}
	cc.TripID = existing.ID
	cc.SuppressTripSave = true
	if l.untouchedDraft(ctx, storageCtx, existing) {
		l.replaceDraftDays(ctx, storageCtx, existing, plan.Days)
	} else {
		l.offerPlanReplace(ctx, storageCtx, cc, existing.ID, plan.Days)
	}
	return true
}

// untouchedDraft says whether t is a draft only the chat ever wrote. saved_at
// is not enough: un-keeping a trip sets it back to NULL, whatever was done to
// the trip while it was kept. So every version must be a "chat" save too.
// When that cannot be told (no check wired, a failed lookup) the answer is
// no: a card costs a tap, a silent replace costs the traveller's edits.
func (l *ServiceImpl) untouchedDraft(ctx, storageCtx context.Context, t *trip.Trip) bool {
	if t.SavedAt != nil || l.tripProvenance == nil {
		return false
	}
	only, err := l.tripProvenance.OnlyChatSaves(storageCtx, t.ID)
	if err != nil {
		l.logger.WarnContext(ctx, "session follow-up: trip history unreadable; offering a card instead",
			slog.String("trip_id", t.ID.String()), slog.Any("error", err))
		return false
	}
	return only
}

// replaceDraftDays writes a new plan onto a draft as a "chat" save, so it
// stays a draft; SaveTrip's id and version rules apply as for any save. The
// title follows the day count while it is still the one chat gave it. A
// failed save keeps the draft as it was: never a second trip.
func (l *ServiceImpl) replaceDraftDays(ctx, storageCtx context.Context, draft *trip.Trip, days []trip.TripDay) {
	if draft.Title == chatTripTitle(draft.CityName, len(draft.Days)) {
		draft.Title = chatTripTitle(draft.CityName, len(days))
	}
	draft.Days = days
	draft.ChangeSource = "chat"
	saved, err := l.tripRepo.SaveTrip(storageCtx, draft, draft.Version)
	if err != nil {
		l.logger.WarnContext(ctx, "session follow-up draft refresh failed; draft left as it was",
			slog.String("trip_id", draft.ID.String()), slog.Any("error", err))
		return
	}
	l.logger.InfoContext(ctx, "refreshed session draft from follow-up",
		slog.String("trip_id", saved.ID.String()), slog.Int("days", len(saved.Days)))
}

// offerPlanReplace sends the replace_plan card for a kept trip. The search
// was already paid for, so no trouble here fails the turn: an error, or no
// card (a co-planner, an empty plan, no replacer wired), is logged and the
// turn completes without one.
func (l *ServiceImpl) offerPlanReplace(ctx, storageCtx context.Context, cc *common.ChatContext, tripID uuid.UUID, days []trip.TripDay) {
	if l.planReplacer == nil {
		return
	}
	p, err := l.planReplacer.ProposePlanReplace(storageCtx, cc.UserID, tripID, cc.SessionID, days)
	if err != nil {
		l.logger.WarnContext(ctx, "session follow-up: replace_plan card failed; completing without it",
			slog.String("trip_id", tripID.String()), slog.Any("error", err))
		return
	}
	if p == nil {
		l.logger.InfoContext(ctx, "session follow-up: no replace_plan card for this trip",
			slog.String("trip_id", tripID.String()))
		return
	}
	// context.Background(), as for the answer itself: the card must reach a
	// client that is still listening for complete.
	l.sendEvent(context.Background(), cc.EventCh, locitypes.StreamEvent{
		Type: locitypes.EventTypeActionProposal, Message: p.Summary, Data: *p,
	}, 3)
}

// sameTripCity says whether a plan for cityName (cityID when it was resolved)
// is about the single-city trip t: the ids when both have one, otherwise the
// folded names. A multi-city trip never is.
func sameTripCity(t *trip.Trip, cityName string, cityID uuid.UUID) bool {
	if len(t.Cities) > 0 {
		return false
	}
	if t.CityID != nil && cityID != uuid.Nil {
		return *t.CityID == cityID
	}
	folded := tripaction.FoldName(cityName)
	return folded != "" && folded == tripaction.FoldName(t.CityName)
}

// SetSessionTrips attaches the lookup that stops a follow-up turn from saving
// a second trip for a session that already has one.
func (l *ServiceImpl) SetSessionTrips(s trip.SessionTrips) { l.sessionTrips = s }

// sessionTripToKeep is the id of the trip this turn should leave alone
// instead of saving a new one, or uuid.Nil when it should save as usual.
//
// Every generation used to save a trip. A follow-up typed under an itinerary
// resumes the same session and regenerates, so each follow-up left another
// trip behind with the same source session, and the traveller's edits on the
// first were on a trip nothing pointed at any more.
//
// Only a resumed session can already have a trip. A trip for a different city
// is not this turn's trip: "now do Warsaw" in a Lisbon session still gets its
// own. A turn already bound to a trip (or already told not to save) is not
// looked up at all. A lookup failure falls back to saving: a duplicate trip
// is the lesser harm than a generation with no trip.
func (l *ServiceImpl) sessionTripToKeep(ctx context.Context, cc common.ChatContext) uuid.UUID {
	if l.sessionTrips == nil || cc.SuppressTripSave || cc.TripID != uuid.Nil {
		return uuid.Nil
	}
	if cc.RequestedSessionID == uuid.Nil || cc.SessionID != cc.RequestedSessionID {
		return uuid.Nil
	}
	existing, err := l.sessionTrips.LatestForSession(ctx, cc.UserID, cc.SessionID)
	if err != nil {
		if !errors.Is(err, trip.ErrNotFound) {
			l.logger.WarnContext(ctx, "session trip lookup failed; saving a new trip",
				slog.String("session_id", cc.SessionID.String()), slog.Any("error", err))
		}
		return uuid.Nil
	}
	if existing == nil || !sameCity(existing.CityName, cc.CityName) {
		return uuid.Nil
	}
	return existing.ID
}

func sameCity(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}
