package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonpb "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/common"
	itineraryv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/itinerary"
	"github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/itinerary/itineraryconnect"

	chatservice "github.com/FACorreiaa/loci-connect-api/internal/domain/chat/service"
	listservice "github.com/FACorreiaa/loci-connect-api/internal/domain/list"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
	"github.com/FACorreiaa/loci-connect-api/pkg/interceptors"
)

// Matches the proto's page_size ceiling (buf.validate lte: 100).
const defaultItineraryPageSize = 100

type ItineraryHandler struct {
	itineraryconnect.UnimplementedItineraryServiceHandler
	listService listservice.Service
	chatService chatservice.LlmInteractiontService
	itineraries ItineraryReader
	logger      *slog.Logger
	trips       TripKeeper
	rebuilder   BookmarkRebuilder
	shimMode    string
}

// Bookmark shim modes (BOOKMARK_SHIM_MODE).
const (
	shimLegacy = "legacy"
	shimDual   = "dual"
	shimTrips  = "trips"
)

// TripKeeper is the slice of the trip repository the bookmark shims need.
type TripKeeper interface {
	KeepForBookmark(ctx context.Context, userID uuid.UUID, sessionID *uuid.UUID, cityName string) (*uuid.UUID, error)
	ListTripsFiltered(ctx context.Context, userID uuid.UUID, filter trip.ListFilter, limit, offset int) ([]*trip.Trip, int, error)
	GetTrip(ctx context.Context, id, userID uuid.UUID) (*trip.Trip, error)
	SetKept(ctx context.Context, id, userID uuid.UUID, kept bool) (*trip.Trip, error)
	TripsForBookmarks(ctx context.Context, userID uuid.UUID, refs []trip.BookmarkRef) ([]*uuid.UUID, error)
	AdoptBookmark(ctx context.Context, userID, bookmarkID uuid.UUID, sessionID *uuid.UUID, rebuilt *trip.Trip) (uuid.UUID, trip.AdoptOutcome, error)
}

// BookmarkRebuilder rebuilds the trip a legacy bookmark saved from its chat.
// A nil trip means the chat has nothing to rebuild from.
type BookmarkRebuilder interface {
	TripFromBookmark(ctx context.Context, userID uuid.UUID, it *locitypes.UserSavedItinerary) (*trip.Trip, *uuid.UUID, error)
}

// WithTrips connects the bookmark RPCs to kept trips. mode is "legacy" (the
// default; nothing changes), "dual" or "trips". A nil keeper leaves legacy.
func (h *ItineraryHandler) WithTrips(k TripKeeper, mode string) *ItineraryHandler {
	if k == nil {
		return h
	}
	h.trips, h.shimMode = k, mode
	return h
}

// WithRebuilder enables ConvertItineraryToTrip. It also needs WithTrips in a
// mode other than legacy: only then do clients treat a bookmark and the trip
// on its session as one save.
func (h *ItineraryHandler) WithRebuilder(r BookmarkRebuilder) *ItineraryHandler {
	h.rebuilder = r
	return h
}

func (h *ItineraryHandler) tripsMode() bool { return h.trips != nil && h.shimMode == shimTrips }
func (h *ItineraryHandler) dualMode() bool  { return h.trips != nil && h.shimMode == shimDual }

// ItineraryReader reads one of a user's saved itineraries. It reports a
// missing or foreign itinerary as an error wrapping pgx.ErrNoRows.
type ItineraryReader interface {
	GetItinerary(ctx context.Context, userID, itineraryID uuid.UUID) (*locitypes.UserSavedItinerary, error)
}

// WithItineraries enables GetItinerary.
func (h *ItineraryHandler) WithItineraries(r ItineraryReader) *ItineraryHandler {
	h.itineraries = r
	return h
}

func NewItineraryHandler(
	listService listservice.Service,
	chatService chatservice.LlmInteractiontService,
	logger *slog.Logger,
) *ItineraryHandler {
	return &ItineraryHandler{
		listService: listService,
		chatService: chatService,
		logger:      logger,
	}
}

// BookmarkItinerary implements the bookmarking logic utilizing ChatService
func (h *ItineraryHandler) BookmarkItinerary(ctx context.Context, req *connect.Request[itineraryv1.BookmarkRequest]) (*connect.Response[commonpb.Response], error) {
	userID, err := h.callerID(ctx)
	if err != nil {
		return nil, err
	}

	// Map proto request to domain request
	domainReq := locitypes.BookmarkRequest{
		Title:           req.Msg.Title,
		PrimaryCityName: req.Msg.PrimaryCityName,
		Tags:            req.Msg.Tags,
	}

	if req.Msg.LlmInteractionId != nil {
		if id, err := uuid.Parse(*req.Msg.LlmInteractionId); err == nil {
			domainReq.LlmInteractionID = &id
		}
	}

	if req.Msg.SessionId != nil {
		if id, err := uuid.Parse(*req.Msg.SessionId); err == nil {
			domainReq.SessionID = &id
		}
	}

	if req.Msg.PrimaryCityId != nil {
		if id, err := uuid.Parse(*req.Msg.PrimaryCityId); err == nil {
			domainReq.PrimaryCityID = &id
		}
	}

	if req.Msg.Description != nil {
		domainReq.Description = req.Msg.Description
	}

	if req.Msg.IsPublic != nil {
		domainReq.IsPublic = req.Msg.IsPublic
	}

	if h.tripsMode() {
		// An old client must never see an error for Save: a keep failure or
		// no matching trip falls back to the legacy insert below.
		id, kerr := h.trips.KeepForBookmark(ctx, userID, domainReq.SessionID, domainReq.PrimaryCityName)
		if kerr != nil {
			h.logger.WarnContext(ctx, "could not keep trip for bookmark; using legacy insert", slog.Any("error", kerr))
		}
		if kerr == nil && id != nil {
			msg := "itinerary bookmarked successfully: " + id.String()
			return connect.NewResponse(&commonpb.Response{Success: true, Message: &msg}), nil
		}
	}

	// Call ChatService to save the interaction as an itinerary/bookmark
	savedID, err := h.chatService.SaveItineraryFromInteraction(ctx, userID, domainReq)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	if h.dualMode() {
		// The legacy bookmark is saved; a failure to keep the trip must not fail it.
		if _, kerr := h.trips.KeepForBookmark(ctx, userID, domainReq.SessionID, domainReq.PrimaryCityName); kerr != nil {
			h.logger.WarnContext(ctx, "could not keep trip for bookmark", slog.Any("error", kerr))
		}
	}

	msg := "itinerary bookmarked successfully: " + savedID.String()
	return connect.NewResponse(&commonpb.Response{
		Success: true,
		Message: &msg,
	}), nil
}

// GetUserItineraries lists the itineraries this user has bookmarked, newest first.
func (h *ItineraryHandler) GetUserItineraries(ctx context.Context, req *connect.Request[itineraryv1.GetUserItinerariesRequest]) (*connect.Response[itineraryv1.GetUserItinerariesResponse], error) {
	userID, err := h.callerID(ctx)
	if err != nil {
		return nil, err
	}

	// The request's user_id is ignored: the token decides whose bookmarks these are.
	page, pageSize := 1, defaultItineraryPageSize
	if p := req.Msg.Pagination; p != nil {
		if p.Page > 0 {
			page = int(p.Page)
		}
		if p.PageSize > 0 {
			pageSize = int(p.PageSize)
		}
	}

	if h.tripsMode() {
		return h.listKeptTrips(ctx, userID, page, pageSize)
	}

	saved, err := h.chatService.GetBookmarkedItineraries(ctx, userID, page, pageSize)
	if err != nil {
		h.logger.ErrorContext(ctx, "could not list bookmarked itineraries", slog.Any("error", err))
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	out := make([]*itineraryv1.UserSavedItinerary, 0, len(saved.Itineraries))
	for i := range saved.Itineraries {
		out = append(out, itineraryToProto(&saved.Itineraries[i]))
	}

	return connect.NewResponse(&itineraryv1.GetUserItinerariesResponse{
		Itineraries: out,
		Pagination:  paginationMeta(saved.Page, saved.PageSize, saved.TotalRecords),
	}), nil
}

// GetItinerary returns one of this user's saved itineraries. Another user's
// id answers NotFound, not PermissionDenied, so ids cannot be probed.
func (h *ItineraryHandler) GetItinerary(ctx context.Context, req *connect.Request[itineraryv1.GetItineraryRequest]) (*connect.Response[itineraryv1.GetItineraryResponse], error) {
	userID, err := h.callerID(ctx)
	if err != nil {
		return nil, err
	}
	itineraryID, err := uuid.Parse(req.Msg.ItineraryId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid itinerary ID"))
	}
	if h.tripsMode() {
		t, err := h.trips.GetTrip(ctx, itineraryID, userID)
		if err != nil && !errors.Is(err, trip.ErrNotFound) {
			h.logger.ErrorContext(ctx, "could not read kept trip", slog.Any("error", err))
			return nil, connect.NewError(connect.CodeInternal, errors.New("could not read itinerary"))
		}
		if err == nil && t.SavedAt != nil {
			return connect.NewResponse(&itineraryv1.GetItineraryResponse{Itinerary: tripToProto(t)}), nil
		}
		// Not a kept trip: it may be a legacy bookmark no trip matched, which
		// the merged list still shows. Fall through to the legacy reader.
	}
	if h.itineraries == nil {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("itineraries are not available"))
	}

	it, err := h.itineraries.GetItinerary(ctx, userID, itineraryID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && it == nil) {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("itinerary not found"))
	}
	if err != nil {
		h.logger.ErrorContext(ctx, "could not read itinerary", slog.Any("error", err))
		return nil, connect.NewError(connect.CodeInternal, errors.New("could not read itinerary"))
	}
	return connect.NewResponse(&itineraryv1.GetItineraryResponse{Itinerary: itineraryToProto(it)}), nil
}

// ConvertItineraryToTrip gives one of this user's older saves its kept trip,
// built from the chat it came from, so its stops can be ticked. A save whose
// chat is gone, or whose trip was deleted, is an ordinary answer with no trip.
func (h *ItineraryHandler) ConvertItineraryToTrip(ctx context.Context, req *connect.Request[itineraryv1.ConvertItineraryToTripRequest]) (*connect.Response[itineraryv1.ConvertItineraryToTripResponse], error) {
	userID, err := h.callerID(ctx)
	if err != nil {
		return nil, err
	}
	if h.rebuilder == nil || h.itineraries == nil || (!h.dualMode() && !h.tripsMode()) {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("older saves cannot be converted here"))
	}
	itineraryID, err := uuid.Parse(req.Msg.ItineraryId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid itinerary ID"))
	}

	notFound := connect.NewError(connect.CodeNotFound, errors.New("itinerary not found"))
	fail := func(err error) error {
		h.logger.ErrorContext(ctx, "could not convert itinerary", slog.String("itinerary_id", itineraryID.String()), slog.Any("error", err))
		return connect.NewError(connect.CodeInternal, errors.New("could not convert itinerary"))
	}
	it, err := h.itineraries.GetItinerary(ctx, userID, itineraryID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && it == nil) {
		return nil, notFound
	}
	if err != nil {
		return nil, fail(err)
	}
	rebuilt, sessionID, err := h.rebuilder.TripFromBookmark(ctx, userID, it)
	if err != nil {
		return nil, fail(err)
	}
	tripID, outcome, err := h.trips.AdoptBookmark(ctx, userID, itineraryID, sessionID, rebuilt)
	if errors.Is(err, trip.ErrNotFound) {
		return nil, notFound
	}
	if err != nil {
		return nil, fail(err)
	}

	resp := &itineraryv1.ConvertItineraryToTripResponse{Outcome: conversionToProto(outcome)}
	if tripID != uuid.Nil {
		resp.TripId = tripID.String()
	}
	h.logger.InfoContext(ctx, "opened older save", slog.String("itinerary_id", itineraryID.String()),
		slog.String("outcome", resp.Outcome.String()), slog.String("trip_id", resp.TripId))
	return connect.NewResponse(resp), nil
}

func conversionToProto(o trip.AdoptOutcome) itineraryv1.ItineraryConversion {
	switch o {
	case trip.AdoptConverted:
		return itineraryv1.ItineraryConversion_ITINERARY_CONVERSION_CONVERTED
	case trip.AdoptExisting:
		return itineraryv1.ItineraryConversion_ITINERARY_CONVERSION_EXISTING
	case trip.AdoptTripDeleted:
		return itineraryv1.ItineraryConversion_ITINERARY_CONVERSION_TRIP_DELETED
	case trip.AdoptSourceGone:
		return itineraryv1.ItineraryConversion_ITINERARY_CONVERSION_SOURCE_GONE
	default:
		return itineraryv1.ItineraryConversion_ITINERARY_CONVERSION_UNSPECIFIED
	}
}

// DeleteBookmark removes one of this user's bookmarked itineraries.
func (h *ItineraryHandler) DeleteBookmark(ctx context.Context, req *connect.Request[itineraryv1.DeleteBookmarkRequest]) (*connect.Response[commonpb.Response], error) {
	userID, err := h.callerID(ctx)
	if err != nil {
		return nil, err
	}

	itineraryID, err := uuid.Parse(req.Msg.ItineraryId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid itinerary ID"))
	}

	if h.tripsMode() {
		// A kept trip's id: un-keep it, never delete it, and remove its
		// legacy twins with it so none reappears in the merged list. The
		// twins are resolved first: the city rule only matches kept trips.
		t, err := h.trips.GetTrip(ctx, itineraryID, userID)
		if err != nil && !errors.Is(err, trip.ErrNotFound) {
			h.logger.ErrorContext(ctx, "could not read trip", slog.Any("error", err))
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		if err == nil {
			if err := h.unkeepWithTwins(ctx, userID, t); err != nil {
				return nil, err
			}
			msg := "itinerary bookmark removed: " + itineraryID.String()
			return connect.NewResponse(&commonpb.Response{Success: true, Message: &msg}), nil
		}
		// No trip: it may be a legacy bookmark, which goes on to the (quiet)
		// legacy removal below.
	}

	// In dual and trips modes the legacy row's trip is resolved before the
	// row is removed, then un-kept.
	var kept *uuid.UUID
	if h.dualMode() || h.tripsMode() {
		kept = h.bookmarkTrip(ctx, userID, itineraryID)
	}
	if err := h.chatService.RemoveItinerary(ctx, userID, itineraryID); err != nil {
		h.logger.ErrorContext(ctx, "could not remove bookmarked itinerary", slog.Any("error", err))
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	if kept != nil {
		if _, err := h.trips.SetKept(ctx, *kept, userID, false); err != nil && !errors.Is(err, trip.ErrNotFound) {
			h.logger.ErrorContext(ctx, "could not un-keep bookmarked trip", slog.Any("error", err))
			return nil, connect.NewError(connect.CodeInternal, err)
		}
	}

	msg := "itinerary bookmark removed: " + itineraryID.String()
	return connect.NewResponse(&commonpb.Response{
		Success: true,
		Message: &msg,
	}), nil
}

// bookmarkRef is what a legacy row says about its trip, for TripsForBookmarks.
func bookmarkRef(it *locitypes.UserSavedItinerary) trip.BookmarkRef {
	return trip.BookmarkRef{SessionID: it.SessionID, CityID: it.PrimaryCityID, CreatedAt: it.CreatedAt}
}

// bookmarkTrip is the trip the legacy bookmark id refers to (R14), or nil when
// there is none or it cannot be told. Removing the bookmark goes ahead either
// way, as the legacy delete always has.
func (h *ItineraryHandler) bookmarkTrip(ctx context.Context, userID, itineraryID uuid.UUID) *uuid.UUID {
	if h.itineraries == nil {
		return nil
	}
	it, err := h.itineraries.GetItinerary(ctx, userID, itineraryID)
	if err != nil || it == nil {
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			h.logger.WarnContext(ctx, "could not read bookmark to un-keep its trip", slog.Any("error", err))
		}
		return nil
	}
	ids, err := h.trips.TripsForBookmarks(ctx, userID, []trip.BookmarkRef{bookmarkRef(it)})
	if err != nil {
		h.logger.WarnContext(ctx, "could not match bookmark to a trip", slog.Any("error", err))
		return nil
	}
	return ids[0]
}

// legacyPageSize and legacyMaxPages bound the walk over a user's legacy
// bookmarks when looking for a trip's twins.
const (
	legacyPageSize = 100
	legacyMaxPages = 50
)

// unkeepWithTwins un-keeps t and removes its legacy twins: rows on its
// session, and rows TripsForBookmarks matches to it. The twins are resolved
// before anything is changed.
func (h *ItineraryHandler) unkeepWithTwins(ctx context.Context, userID uuid.UUID, t *trip.Trip) error {
	var rows []locitypes.UserSavedItinerary
	for page := 1; page <= legacyMaxPages; page++ {
		got, err := h.chatService.GetBookmarkedItineraries(ctx, userID, page, legacyPageSize)
		if err != nil {
			h.logger.ErrorContext(ctx, "could not list legacy bookmarks", slog.Any("error", err))
			return connect.NewError(connect.CodeInternal, err)
		}
		rows = append(rows, got.Itineraries...)
		if len(got.Itineraries) < legacyPageSize {
			break
		}
	}
	refs := make([]trip.BookmarkRef, len(rows))
	for i := range rows {
		refs[i] = bookmarkRef(&rows[i])
	}
	matched, err := h.trips.TripsForBookmarks(ctx, userID, refs)
	if err != nil {
		h.logger.ErrorContext(ctx, "could not match legacy bookmarks", slog.Any("error", err))
		return connect.NewError(connect.CodeInternal, err)
	}
	var twins []uuid.UUID
	for i := range rows {
		sameSession := rows[i].SessionID != nil && t.SourceSessionID != nil && rows[i].SessionID.String() == *t.SourceSessionID
		if sameSession || (matched[i] != nil && *matched[i] == t.ID) {
			twins = append(twins, rows[i].ID)
		}
	}

	if _, err := h.trips.SetKept(ctx, t.ID, userID, false); err != nil {
		h.logger.ErrorContext(ctx, "could not un-keep trip", slog.Any("error", err))
		return connect.NewError(connect.CodeInternal, err)
	}
	for _, id := range twins {
		if err := h.chatService.RemoveItinerary(ctx, userID, id); err != nil {
			h.logger.ErrorContext(ctx, "could not remove legacy twin", slog.Any("error", err))
			return connect.NewError(connect.CodeInternal, err)
		}
	}
	return nil
}

// callerID is the authenticated user; every itinerary procedure is user-scoped.
func (h *ItineraryHandler) callerID(ctx context.Context) (uuid.UUID, error) {
	userIDStr, ok := interceptors.GetUserIDFromContext(ctx)
	if !ok || userIDStr == "" {
		return uuid.Nil, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return uuid.Nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid user ID"))
	}
	return userID, nil
}

func paginationMeta(page, pageSize, total int) *commonpb.PaginationMetadata {
	totalPages := 0
	if pageSize > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	return &commonpb.PaginationMetadata{
		TotalRecords: int32(total),
		Page:         int32(page),
		PageSize:     int32(pageSize),
		TotalPages:   int32(totalPages),
		HasMore:      page < totalPages,
	}
}

func itineraryToProto(in *locitypes.UserSavedItinerary) *itineraryv1.UserSavedItinerary {
	out := &itineraryv1.UserSavedItinerary{
		Id:              in.ID.String(),
		UserId:          in.UserID.String(),
		Title:           in.Title,
		MarkdownContent: in.MarkdownContent,
		Tags:            in.Tags,
		IsPublic:        in.IsPublic,
		CreatedAt:       timestamppb.New(in.CreatedAt),
		UpdatedAt:       timestamppb.New(in.UpdatedAt),
	}
	if in.SourceLlmInteractionID != nil {
		out.SourceLlmInteractionId = proto.String(in.SourceLlmInteractionID.String())
	}
	if in.SessionID != nil {
		out.SessionId = proto.String(in.SessionID.String())
	}
	if in.PrimaryCityID != nil {
		out.PrimaryCityId = proto.String(in.PrimaryCityID.String())
	}
	if in.Description != nil && *in.Description != "" {
		out.Description = proto.String(*in.Description)
	}
	out.EstimatedDurationDays = in.EstimatedDurationDays
	out.EstimatedCostLevel = in.EstimatedCostLevel
	return out
}

func (h *ItineraryHandler) listKeptTrips(ctx context.Context, userID uuid.UUID, page, pageSize int) (*connect.Response[itineraryv1.GetUserItinerariesResponse], error) {
	trips, total, err := h.trips.ListTripsFiltered(ctx, userID, trip.ListKept, pageSize, (page-1)*pageSize)
	if err != nil {
		h.logger.ErrorContext(ctx, "could not list kept trips", slog.Any("error", err))
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	out := make([]*itineraryv1.UserSavedItinerary, 0, len(trips))
	sessions := map[string]bool{}
	listed := map[uuid.UUID]bool{}
	for _, t := range trips {
		out = append(out, tripToProto(t))
		listed[t.ID] = true
		if t.SourceSessionID != nil {
			sessions[*t.SourceSessionID] = true
		}
	}
	// Bookmarks no trip matched stay visible after the kept trips (first page
	// only), unless they are a listed trip's twin: on its session, or matched
	// to it by TripsForBookmarks (the city rule).
	if page == 1 {
		legacy, lerr := h.chatService.GetBookmarkedItineraries(ctx, userID, 1, pageSize)
		if lerr != nil {
			h.logger.WarnContext(ctx, "could not list legacy bookmarks", slog.Any("error", lerr))
		} else {
			refs := make([]trip.BookmarkRef, len(legacy.Itineraries))
			for i := range legacy.Itineraries {
				refs[i] = bookmarkRef(&legacy.Itineraries[i])
			}
			matched, merr := h.trips.TripsForBookmarks(ctx, userID, refs)
			if merr != nil {
				h.logger.WarnContext(ctx, "could not match legacy bookmarks; deduping by session only", slog.Any("error", merr))
				matched = make([]*uuid.UUID, len(refs))
			}
			for i := range legacy.Itineraries {
				it := &legacy.Itineraries[i]
				if it.SessionID != nil && sessions[it.SessionID.String()] {
					continue
				}
				if matched[i] != nil && listed[*matched[i]] {
					continue
				}
				out = append(out, itineraryToProto(it))
				total++
			}
		}
	}
	return connect.NewResponse(&itineraryv1.GetUserItinerariesResponse{
		Itineraries: out,
		Pagination:  paginationMeta(page, pageSize, total),
	}), nil
}

// tripToProto shows a kept trip as a legacy saved itinerary.
func tripToProto(t *trip.Trip) *itineraryv1.UserSavedItinerary {
	stops := 0
	for _, d := range t.Days {
		stops += len(d.Stops)
	}
	created := t.CreatedAt
	if t.SavedAt != nil {
		created = *t.SavedAt
	}
	desc := fmt.Sprintf("%d stops", stops)
	out := &itineraryv1.UserSavedItinerary{
		Id:                    t.ID.String(),
		UserId:                t.UserID.String(),
		Title:                 t.Title,
		Description:           &desc,
		MarkdownContent:       "",
		EstimatedDurationDays: proto.Int32(int32(len(t.Days))),
		IsPublic:              t.IsPublic,
		CreatedAt:             timestamppb.New(created),
		UpdatedAt:             timestamppb.New(t.UpdatedAt),
	}
	if t.SourceSessionID != nil && *t.SourceSessionID != "" {
		out.SessionId = proto.String(*t.SourceSessionID)
	}
	if t.CityID != nil {
		out.PrimaryCityId = proto.String(t.CityID.String())
	}
	return out
}
