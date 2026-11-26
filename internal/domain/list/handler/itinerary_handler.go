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
		// Un-keep, never delete the trip. An id that is no trip may be a
		// legacy bookmark, so it goes on to the (quiet) legacy removal.
		_, err := h.trips.SetKept(ctx, itineraryID, userID, false)
		if err == nil {
			msg := "itinerary bookmark removed: " + itineraryID.String()
			return connect.NewResponse(&commonpb.Response{Success: true, Message: &msg}), nil
		}
		if !errors.Is(err, trip.ErrNotFound) {
			h.logger.ErrorContext(ctx, "could not un-keep trip", slog.Any("error", err))
			return nil, connect.NewError(connect.CodeInternal, err)
		}
	}

	if err := h.chatService.RemoveItinerary(ctx, userID, itineraryID); err != nil {
		h.logger.ErrorContext(ctx, "could not remove bookmarked itinerary", slog.Any("error", err))
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	msg := "itinerary bookmark removed: " + itineraryID.String()
	return connect.NewResponse(&commonpb.Response{
		Success: true,
		Message: &msg,
	}), nil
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
	for _, t := range trips {
		out = append(out, tripToProto(t))
		if t.SourceSessionID != nil {
			sessions[*t.SourceSessionID] = true
		}
	}
	// Bookmarks no trip matched stay visible after the kept trips (first page
	// only), unless a kept trip already covers their session.
	if page == 1 {
		legacy, lerr := h.chatService.GetBookmarkedItineraries(ctx, userID, 1, pageSize)
		if lerr != nil {
			h.logger.WarnContext(ctx, "could not list legacy bookmarks", slog.Any("error", lerr))
		} else {
			for i := range legacy.Itineraries {
				it := &legacy.Itineraries[i]
				if it.SessionID != nil && sessions[it.SessionID.String()] {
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
