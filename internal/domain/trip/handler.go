package trip

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"connectrpc.com/connect"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip/tripconnect"
	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/preference"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/subscription"
	"github.com/FACorreiaa/loci-connect-api/pkg/analytics"
	"github.com/FACorreiaa/loci-connect-api/pkg/apierr"
	"github.com/FACorreiaa/loci-connect-api/pkg/flights"
	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
	"github.com/FACorreiaa/loci-connect-api/pkg/routing"
)

// Handler implements TripService.
type Handler struct {
	tripconnect.UnimplementedTripServiceHandler
	repo    Repository
	baseURL string
	prefs   preference.Recorder
	plans   PlanChecker
	// airports backs SearchAirports and ResolveFlightDestination; see WithAirports.
	airports *flights.Airports

	// Optional, attached via WithStayTransport and used only by
	// GetStayTransport.
	around StaySurroundings
	walks  routing.PedestrianRouter

	// Optional, attached via WithPacking and used only by SuggestPacking. Nil is
	// supported: the packing list then carries no weather-driven items rather
	// than guessed ones.
	weather          WeatherSource
	weatherEstimated bool
	log              *slog.Logger

	// Optional, attached via WithSessionTrips. Nil makes GetTripForSession
	// answer Unimplemented.
	sessionTrips SessionTrips

	// Optional, attached via WithPlaces: fills each stop's `poi` in every
	// TripDraft response. Nil leaves stops with their id and name only.
	places PlaceLookup

	// Optional, attached via WithStopChecks: fills each stop's `check` and
	// each day's `verdict` from what a real map says. Nil leaves both absent.
	checks StopChecker
	fixes  StopFixer

	// Optional, attached via WithStopImages: fills each stop's `image` from
	// the POI's first stored picture. Nil leaves stops without one.
	images StopImageLookup

	// Optional, attached via WithAnalytics. Nil records no product events,
	// which is the normal state wherever no PostHog key is configured.
	analytics *analytics.Recorder

	// Optional, attached via WithChecklist. Nil makes the checklist RPCs
	// answer Unimplemented.
	checklist ChecklistRepository

	// Optional, attached via WithSharing. Nil makes the sharing RPCs answer
	// Unimplemented.
	sharing SharingRepository
	graph   SocialGraph
	feed    SharingFeed

	// Optional, attached via WithPlan. Nil makes the plan RPCs (dates, stays,
	// flights) answer Unimplemented.
	plan *Service

	// Optional, attached via WithMembers (which needs WithSharing). Nil
	// makes the member RPCs answer Unimplemented and GetTrip owner-only.
	members  MembersRepository
	befriend Befriender

	// Optional, attached via WithComments (which needs WithMembers). Nil
	// makes the comment RPCs answer Unimplemented.
	comments      CommentsRepository
	commentNotify CommentNotifier
	commentAdmins map[string]struct{}

	// Optional, attached via WithTracking. Nil makes the kept, rename,
	// delete, day, note and version RPCs, and ListTrips with a filter, answer
	// Unimplemented.
	tracking TrackingRepository

	// Optional, attached via WithDayFixer. Nil makes FixDay answer
	// Unimplemented.
	dayFixer DayFixer
	limitErr func(error) *connect.Error

	// now is the clock invites expire by. Nil is time.Now; tests set it.
	now func() time.Time
}

// WithAnalytics attaches the product-event recorder so a re-opened trip reaches
// the same dataset as the web client's events, keyed by the same user.
func (h *Handler) WithAnalytics(r *analytics.Recorder) *Handler {
	h.analytics = r
	return h
}

// PlanChecker resolves effective subscription plan for export gating.
type PlanChecker interface {
	EffectivePlan(ctx context.Context, userID uuid.UUID) (string, error)
}

func NewHandler(repo Repository, baseURL string, prefs preference.Recorder, plans PlanChecker) *Handler {
	if prefs == nil {
		prefs = preference.NewRecorder(nil, nil)
	}
	return &Handler{repo: repo, baseURL: baseURL, prefs: prefs, plans: plans}
}

func userID(ctx context.Context) (uuid.UUID, error) {
	s, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || s == "" {
		return uuid.Nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid user ID"))
	}
	return id, nil
}

func toConnectErr(err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, ErrVersionConflict):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, ErrInvalidEdit):
		return connect.NewError(connect.CodeInvalidArgument, err)
	default:
		return connect.NewError(connect.CodeInternal, err)
	}
}

func (h *Handler) SaveTrip(ctx context.Context, req *connect.Request[tripv1.SaveTripRequest]) (*connect.Response[tripv1.TripDraft], error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	t, err := tripFromProto(req.Msg.GetTrip(), uid)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	saved, err := h.repo.SaveTrip(ctx, t, req.Msg.GetBaseVersion())
	if err != nil {
		return nil, toConnectErr(err)
	}
	return connect.NewResponse(h.respond(ctx, saved)), nil
}

func (h *Handler) GetTrip(ctx context.Context, req *connect.Request[tripv1.GetTripRequest]) (*connect.Response[tripv1.TripDraft], error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(req.Msg.GetTripId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid trip ID"))
	}
	t, err := h.repo.GetTrip(ctx, id, uid)
	if errors.Is(err, ErrNotFound) && h.membersReady() == nil {
		p, merr := h.getMemberTrip(ctx, uid, id)
		if merr != nil {
			return nil, merr
		}
		return connect.NewResponse(p), nil
	}
	if err != nil {
		return nil, toConnectErr(err)
	}
	h.recordReopen(ctx, t, uid)
	h.recordReopenEvent(t, uid)
	p := h.respond(ctx, t)
	p.ViewerRole = tripv1.TripRole_TRIP_ROLE_OWNER
	h.withMembers(ctx, p, t)
	h.offerFixes(t, p)
	return connect.NewResponse(p), nil
}

func (h *Handler) ListTrips(ctx context.Context, req *connect.Request[tripv1.ListTripsRequest]) (*connect.Response[tripv1.ListTripsResponse], error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	page := int(req.Msg.GetPagination().GetPage())
	limit := int(req.Msg.GetPagination().GetPageSize())
	if page <= 0 {
		page = 1
	}
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	if filter := listFilterFromProto(req.Msg.GetFilter()); filter != ListAll {
		if err := h.trackingReady(); err != nil {
			return nil, err
		}
		return h.listFiltered(ctx, uid, filter, req.Msg.GetIncludeMember(), page, limit)
	}
	if req.Msg.GetIncludeMember() && h.membersReady() == nil {
		return h.listWithMember(ctx, uid, ListAll, page, limit)
	}
	trips, total, err := h.repo.ListTrips(ctx, uid, limit, (page-1)*limit)
	if err != nil {
		return nil, toConnectErr(err)
	}
	return connect.NewResponse(&tripv1.ListTripsResponse{
		Trips:      h.respondAll(ctx, trips),
		Pagination: paginationMeta(page, limit, total),
	}), nil
}

// listWithMember is ListTrips with the trips the caller is a member of mixed
// in, each marked with the caller's role and, when not theirs, its owner.
func (h *Handler) listWithMember(ctx context.Context, uid uuid.UUID, filter ListFilter, page, limit int) (*connect.Response[tripv1.ListTripsResponse], error) {
	trips, roles, total, err := h.members.ListWithMember(ctx, uid, filter, limit, (page-1)*limit)
	if err != nil {
		return nil, toConnectErr(err)
	}
	var owners []uuid.UUID
	for _, t := range trips {
		if t.UserID != uid {
			owners = append(owners, t.UserID)
		}
	}
	cards := h.ownerCards(ctx, owners)
	out := h.respondAll(ctx, trips)
	for i, t := range trips {
		if t.UserID == uid {
			out[i].ViewerRole = tripv1.TripRole_TRIP_ROLE_OWNER
			continue
		}
		out[i].ShareCode = ""
		out[i].SourceSessionId = nil
		clearHistoryTicks(out[i])
		out[i].Owner = cards[t.UserID]
		out[i].ViewerRole = roleToProto(roles[t.ID])
	}
	return connect.NewResponse(&tripv1.ListTripsResponse{
		Trips:      out,
		Pagination: paginationMeta(page, limit, total),
	}), nil
}

func (h *Handler) ShareTrip(ctx context.Context, req *connect.Request[tripv1.ShareTripRequest]) (*connect.Response[tripv1.ShareTripResponse], error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(req.Msg.GetTripId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid trip ID"))
	}
	code := newShareCode()
	var t *Trip
	if h.sharing != nil {
		// The old boolean maps onto visibility: shared means "anyone with
		// the link", unshared means private.
		vis := VisibilityPrivate
		if req.Msg.GetIsPublic() {
			vis = VisibilityLink
		}
		t, err = h.sharing.SetVisibility(ctx, id, uid, vis, false, code)
	} else {
		t, err = h.repo.SetShare(ctx, id, uid, req.Msg.GetIsPublic(), code)
	}
	if err != nil {
		return nil, toConnectErr(err)
	}
	shareCode := code
	if t.ShareCode != nil {
		shareCode = *t.ShareCode
	}
	return connect.NewResponse(&tripv1.ShareTripResponse{
		ShareId:  shareCode,
		ShareUrl: ShareURL(shareCode),
	}), nil
}

// mutate loads a trip, applies fn, and saves it with optimistic concurrency.
func (h *Handler) mutate(ctx context.Context, tripID string, baseVersion int64, fn func(*Trip) error) (*connect.Response[tripv1.TripDraft], error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(tripID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid trip ID"))
	}
	t, err := h.repo.GetTrip(ctx, id, uid)
	if err != nil {
		return nil, toConnectErr(err)
	}
	if t.Version != baseVersion {
		return nil, connect.NewError(connect.CodeFailedPrecondition, ErrVersionConflict)
	}
	if err := fn(t); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	saved, err := h.repo.SaveTrip(ctx, t, baseVersion)
	if err != nil {
		return nil, toConnectErr(err)
	}
	return connect.NewResponse(h.respond(ctx, saved)), nil
}

func (h *Handler) ReorderStops(ctx context.Context, req *connect.Request[tripv1.ReorderStopsRequest]) (*connect.Response[tripv1.TripDraft], error) {
	dayID, err := uuid.Parse(req.Msg.GetDayId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid day ID"))
	}
	resp, err := h.mutate(ctx, req.Msg.GetTripId(), req.Msg.GetBaseVersion(), func(t *Trip) error {
		for di := range t.Days {
			day := &t.Days[di]
			if day.ID != dayID {
				continue
			}
			pos := make(map[string]int, len(req.Msg.GetOrderedStopIds()))
			for i, sid := range req.Msg.GetOrderedStopIds() {
				pos[sid] = i
			}
			for si := range day.Stops {
				if p, ok := pos[day.Stops[si].ID.String()]; ok {
					day.Stops[si].OrderIndex = int32(p)
				}
			}
			sortStopsByOrder(day.Stops)
			return nil
		}
		return errors.New("day not found in trip")
	})
	if err == nil && !tripProtoHasRecommendationTrace(resp.Msg) {
		if uid, uerr := userID(ctx); uerr == nil {
			tid := uuid.MustParse(req.Msg.GetTripId())
			h.prefs.Record(ctx, uid, preference.EventReordered, preference.RecordOpts{
				TripID:   &tid,
				Metadata: map[string]any{"day_id": req.Msg.GetDayId()},
			})
		}
	}
	return resp, err
}

func (h *Handler) RenameStop(ctx context.Context, req *connect.Request[tripv1.RenameStopRequest]) (*connect.Response[tripv1.TripDraft], error) {
	return h.mutate(ctx, req.Msg.GetTripId(), req.Msg.GetBaseVersion(), func(t *Trip) error {
		if s := findStop(t, req.Msg.GetStopId()); s != nil {
			s.Name = req.Msg.GetName()
			return nil
		}
		return errors.New("stop not found")
	})
}

func (h *Handler) EditStopDuration(ctx context.Context, req *connect.Request[tripv1.EditStopDurationRequest]) (*connect.Response[tripv1.TripDraft], error) {
	return h.mutate(ctx, req.Msg.GetTripId(), req.Msg.GetBaseVersion(), func(t *Trip) error {
		s := findStop(t, req.Msg.GetStopId())
		if s == nil {
			return errors.New("stop not found")
		}
		if req.Msg.StartMinute != nil {
			v := req.Msg.GetStartMinute()
			s.StartMinute = &v
		}
		d := req.Msg.GetDurationMinutes()
		s.DurationMinutes = &d
		return nil
	})
}

func (h *Handler) SetConstraint(ctx context.Context, req *connect.Request[tripv1.SetConstraintRequest]) (*connect.Response[tripv1.TripDraft], error) {
	return h.mutate(ctx, req.Msg.GetTripId(), req.Msg.GetBaseVersion(), func(t *Trip) error {
		t.Constraints = constraintFromProto(req.Msg.GetConstraints())
		return nil
	})
}

func (h *Handler) AddStop(ctx context.Context, req *connect.Request[tripv1.AddStopRequest]) (*connect.Response[tripv1.TripDraft], error) {
	dayID, err := uuid.Parse(req.Msg.GetDayId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid day ID"))
	}
	// after_stop_id is optional: unset appends, which is what every client
	// built before it does.
	afterID := uuid.Nil
	if req.Msg.AfterStopId != nil {
		if afterID, err = uuid.Parse(req.Msg.GetAfterStopId()); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid after stop ID"))
		}
	}
	resp, err := h.mutate(ctx, req.Msg.GetTripId(), req.Msg.GetBaseVersion(), func(t *Trip) error {
		stop := stopFromProto(req.Msg.GetStop())
		// The server numbers the day and names the stop: a client's id for a
		// stop that does not exist yet would only collide.
		stop.ID = uuid.Nil
		if afterID != uuid.Nil {
			return addStopAfter(t, dayID, afterID, stop)
		}
		return addStop(t, dayID, stop)
	})
	if err == nil {
		h.recordStopSignal(ctx, req.Msg.GetTripId(), req.Msg.GetStop(), preference.EventSaved, "added_to_trip")
	}
	return resp, err
}

// MoveStop moves a stop within its day or to another day of the trip.
func (h *Handler) MoveStop(ctx context.Context, req *connect.Request[tripv1.MoveStopRequest]) (*connect.Response[tripv1.TripDraft], error) {
	stopID, err := uuid.Parse(req.Msg.GetStopId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid stop ID"))
	}
	dayID, err := uuid.Parse(req.Msg.GetToDayId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid day ID"))
	}
	return h.mutate(ctx, req.Msg.GetTripId(), req.Msg.GetBaseVersion(), func(t *Trip) error {
		return moveStop(t, stopID, dayID, int(req.Msg.GetToIndex()))
	})
}

// WithSessionTrips attaches the lookup behind GetTripForSession. Nil makes
// that RPC answer Unimplemented, which clients read as "no trip".
func (h *Handler) WithSessionTrips(s SessionTrips) *Handler {
	h.sessionTrips = s
	return h
}

var errSessionTripsOff = errors.New("trip lookup by session is not enabled")

// GetTripForSession is the caller's own trip built from a chat session, so an
// itinerary opened by its session can be edited as that trip. Owner only: a
// co-planner reaches a shared trip by its id, not by someone else's session.
func (h *Handler) GetTripForSession(ctx context.Context, req *connect.Request[tripv1.GetTripForSessionRequest]) (*connect.Response[tripv1.TripDraft], error) {
	if h.sessionTrips == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, errSessionTripsOff)
	}
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	sessionID, err := uuid.Parse(req.Msg.GetSessionId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid session ID"))
	}
	t, err := h.sessionTrips.LatestForSession(ctx, uid, sessionID)
	if err != nil {
		return nil, toConnectErr(err)
	}
	p := h.respond(ctx, t)
	p.ViewerRole = tripv1.TripRole_TRIP_ROLE_OWNER
	h.withMembers(ctx, p, t)
	return connect.NewResponse(p), nil
}

func (h *Handler) RemoveStop(ctx context.Context, req *connect.Request[tripv1.RemoveStopRequest]) (*connect.Response[tripv1.TripDraft], error) {
	stopID, err := uuid.Parse(req.Msg.GetStopId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid stop ID"))
	}
	var removed *tripv1.TripStop
	resp, err := h.mutate(ctx, req.Msg.GetTripId(), req.Msg.GetBaseVersion(), func(t *Trip) error {
		stop, err := removeStop(t, stopID)
		if err != nil {
			return err
		}
		removed = &tripv1.TripStop{PoiId: stop.POIID, RecommendationTrace: traceToProto(stop.RecommendationTrace)}
		return nil
	})
	if err == nil && removed != nil {
		h.recordStopSignal(ctx, req.Msg.GetTripId(), removed, preference.EventSkipped, "removed_from_trip")
	}
	return resp, err
}

func (h *Handler) ReplaceStop(ctx context.Context, req *connect.Request[tripv1.ReplaceStopRequest]) (*connect.Response[tripv1.TripDraft], error) {
	stopID, err := uuid.Parse(req.Msg.GetStopId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid stop ID"))
	}
	resp, err := h.mutate(ctx, req.Msg.GetTripId(), req.Msg.GetBaseVersion(), func(t *Trip) error {
		return replaceStop(t, stopID, stopFromProto(req.Msg.GetReplacement()))
	})
	if err == nil {
		h.recordStopSignal(ctx, req.Msg.GetTripId(), req.Msg.GetReplacement(), preference.EventSaved, "replaced_trip_stop")
	}
	return resp, err
}

func (h *Handler) recordStopSignal(ctx context.Context, tripID string, stop *tripv1.TripStop, event, action string) {
	uid, err := userID(ctx)
	if err != nil || stop == nil {
		return
	}
	if stop.GetRecommendationTrace() != nil {
		return
	}
	id, err := uuid.Parse(tripID)
	if err != nil {
		return
	}
	metadata := map[string]any{"action": action}
	h.prefs.Record(ctx, uid, event, preference.RecordOpts{POIID: stop.GetPoiId(), TripID: &id, Metadata: metadata})
}

func tripProtoHasRecommendationTrace(trip *tripv1.TripDraft) bool {
	if trip == nil {
		return false
	}
	for _, day := range trip.GetDays() {
		for _, stop := range day.GetStops() {
			if stop.GetRecommendationTrace() != nil {
				return true
			}
		}
	}
	return false
}

func tripHasRecommendationTrace(trip *Trip) bool {
	if trip == nil {
		return false
	}
	for _, day := range trip.Days {
		for _, stop := range day.Stops {
			if stop.RecommendationTrace != nil {
				return true
			}
		}
	}
	return false
}

func (h *Handler) ExportTrip(ctx context.Context, req *connect.Request[tripv1.ExportTripRequest]) (*connect.Response[tripv1.ExportTripResponse], error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(req.Msg.GetTripId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid trip ID"))
	}
	t, err := h.repo.GetTrip(ctx, id, uid)
	if err != nil {
		return nil, toConnectErr(err)
	}
	switch req.Msg.GetFormat() {
	case tripv1.ExportFormat_EXPORT_FORMAT_ICS:
		return connect.NewResponse(&tripv1.ExportTripResponse{
			Data:        []byte(buildICS(t)),
			ContentType: "text/calendar",
			Filename:    safeFilename(t.Title) + ".ics",
		}), nil
	case tripv1.ExportFormat_EXPORT_FORMAT_PDF:
		exportTrip := t
		if h.plans != nil {
			plan, perr := h.plans.EffectivePlan(ctx, uid)
			if perr == nil && !subscription.Entitled(plan) && len(t.Days) > 1 {
				// Gated free: Day 1 only (matches TripKit client soft-gate).
				clone := *t
				clone.Days = append([]TripDay(nil), t.Days[0])
				exportTrip = &clone
			}
		}
		pdfData, err := buildTripPDF(exportTrip)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("pdf: %w", err))
		}
		if !tripHasRecommendationTrace(t) {
			h.prefs.Record(ctx, uid, preference.EventExported, preference.RecordOpts{
				TripID:   &id,
				Metadata: map[string]any{"format": "pdf", "days": len(exportTrip.Days)},
			})
		}
		return connect.NewResponse(&tripv1.ExportTripResponse{
			Data:        pdfData,
			ContentType: "application/pdf",
			Filename:    safeFilename(t.Title) + ".pdf",
		}), nil
	case tripv1.ExportFormat_EXPORT_FORMAT_MARKDOWN:
		if h.plans != nil {
			plan, perr := h.plans.EffectivePlan(ctx, uid)
			if perr == nil && !subscription.Entitled(plan) {
				return nil, apierr.ToConnect(&subscription.EntitlementExceededError{
					Feature: "export",
					Limit:   0,
					Used:    0,
				})
			}
		}
		md := buildTripMarkdown(t)
		if !tripHasRecommendationTrace(t) {
			h.prefs.Record(ctx, uid, preference.EventExported, preference.RecordOpts{
				TripID:   &id,
				Metadata: map[string]any{"format": "markdown", "days": len(t.Days)},
			})
		}
		return connect.NewResponse(&tripv1.ExportTripResponse{
			Data:        []byte(md),
			ContentType: "text/markdown; charset=utf-8",
			Filename:    safeFilename(t.Title) + ".md",
		}), nil
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("unsupported export format"))
	}
}

func findStop(t *Trip, stopID string) *TripStop {
	for di := range t.Days {
		for si := range t.Days[di].Stops {
			if t.Days[di].Stops[si].ID.String() == stopID {
				return &t.Days[di].Stops[si]
			}
		}
	}
	return nil
}

func sortStopsByOrder(stops []TripStop) {
	for i := 1; i < len(stops); i++ {
		for j := i; j > 0 && stops[j-1].OrderIndex > stops[j].OrderIndex; j-- {
			stops[j-1], stops[j] = stops[j], stops[j-1]
		}
	}
}

func safeFilename(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "trip"
	}
	repl := strings.NewReplacer("/", "-", "\\", "-", " ", "_", ":", "-")
	return repl.Replace(s)
}
