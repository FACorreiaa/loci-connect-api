package trip

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"connectrpc.com/connect"
	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// maxTripTitleRunes is RenameTripRequest.title's max_len, checked here too so
// a caller past the validation interceptor gets the same answer.
const maxTripTitleRunes = 120

// WithTracking attaches the repository behind the kept, rename, delete, day,
// note and version RPCs. Nil makes them, and ListTrips with a filter, answer
// Unimplemented.
func (h *Handler) WithTracking(r TrackingRepository) *Handler {
	h.tracking = r
	return h
}

func (h *Handler) trackingReady() error {
	if h.tracking == nil {
		return connect.NewError(connect.CodeUnimplemented, errors.New("trip tracking is not enabled"))
	}
	return nil
}

// ownerTarget is the caller and the trip id of an owner-only tracking RPC.
func (h *Handler) ownerTarget(ctx context.Context, tripID string) (uuid.UUID, uuid.UUID, error) {
	if err := h.trackingReady(); err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	uid, err := userID(ctx)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	id, err := uuid.Parse(tripID)
	if err != nil {
		return uuid.Nil, uuid.Nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid trip ID"))
	}
	return uid, id, nil
}

// listFilterFromProto maps the wire filter; anything unknown lists all.
func listFilterFromProto(f tripv1.TripListFilter) ListFilter {
	switch f {
	case tripv1.TripListFilter_TRIP_LIST_FILTER_KEPT:
		return ListKept
	case tripv1.TripListFilter_TRIP_LIST_FILTER_DRAFTS:
		return ListDrafts
	case tripv1.TripListFilter_TRIP_LIST_FILTER_DELETED:
		return ListDeleted
	default:
		return ListAll
	}
}

// listFiltered is ListTrips for a filter other than ListAll. The deleted list
// is the caller's own whatever include_member says, and it is mapped without
// respondAll: a deleted trip is not checked against the map.
func (h *Handler) listFiltered(ctx context.Context, uid uuid.UUID, filter ListFilter, includeMember bool, page, limit int) (*connect.Response[tripv1.ListTripsResponse], error) {
	if filter != ListDeleted && includeMember && h.membersReady() == nil {
		return h.listWithMember(ctx, uid, filter, page, limit)
	}
	trips, total, err := h.tracking.ListTripsFiltered(ctx, uid, filter, limit, (page-1)*limit)
	if err != nil {
		return nil, toConnectErr(err)
	}
	var out []*tripv1.TripDraft
	if filter == ListDeleted {
		out = make([]*tripv1.TripDraft, 0, len(trips))
		for _, t := range trips {
			out = append(out, tripToProto(t))
		}
	} else {
		out = h.respondAll(ctx, trips)
	}
	return connect.NewResponse(&tripv1.ListTripsResponse{
		Trips:      out,
		Pagination: paginationMeta(page, limit, total),
	}), nil
}

// SetTripKept keeps a trip or turns it back into a draft. Not an edit: the
// version does not move.
func (h *Handler) SetTripKept(ctx context.Context, req *connect.Request[tripv1.SetTripKeptRequest]) (*connect.Response[tripv1.TripDraft], error) {
	uid, id, err := h.ownerTarget(ctx, req.Msg.GetTripId())
	if err != nil {
		return nil, err
	}
	t, err := h.tracking.SetKept(ctx, id, uid, req.Msg.GetKept())
	if err != nil {
		return nil, toConnectErr(err)
	}
	return connect.NewResponse(h.respond(ctx, t)), nil
}

func (h *Handler) RenameTrip(ctx context.Context, req *connect.Request[tripv1.RenameTripRequest]) (*connect.Response[tripv1.TripDraft], error) {
	if err := h.trackingReady(); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(req.Msg.GetTitle())
	if n := utf8.RuneCountInString(title); n < 1 || n > maxTripTitleRunes {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("a trip title is 1 to %d characters", maxTripTitleRunes))
	}
	return h.mutate(ctx, req.Msg.GetTripId(), req.Msg.GetBaseVersion(), func(t *Trip) error {
		t.Title = title
		t.ChangeSource = "rename"
		t.ChangeSummary = fmt.Sprintf("Renamed to %q", title)
		return nil
	})
}

// DeleteTrip soft-deletes a trip; RestoreDeletedTrip undoes it.
func (h *Handler) DeleteTrip(ctx context.Context, req *connect.Request[tripv1.DeleteTripRequest]) (*connect.Response[tripv1.DeleteTripResponse], error) {
	uid, id, err := h.ownerTarget(ctx, req.Msg.GetTripId())
	if err != nil {
		return nil, err
	}
	if err := h.tracking.SoftDelete(ctx, id, uid); err != nil {
		return nil, toConnectErr(err)
	}
	return connect.NewResponse(&tripv1.DeleteTripResponse{}), nil
}

func (h *Handler) RestoreDeletedTrip(ctx context.Context, req *connect.Request[tripv1.RestoreDeletedTripRequest]) (*connect.Response[tripv1.TripDraft], error) {
	uid, id, err := h.ownerTarget(ctx, req.Msg.GetTripId())
	if err != nil {
		return nil, err
	}
	t, err := h.tracking.RestoreDeleted(ctx, id, uid)
	if err != nil {
		return nil, toConnectErr(err)
	}
	return connect.NewResponse(h.respond(ctx, t)), nil
}

func (h *Handler) AddDay(ctx context.Context, req *connect.Request[tripv1.AddDayRequest]) (*connect.Response[tripv1.TripDraft], error) {
	if err := h.trackingReady(); err != nil {
		return nil, err
	}
	var after *uuid.UUID
	if req.Msg.AfterDayId != nil {
		id, err := uuid.Parse(req.Msg.GetAfterDayId())
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid day ID"))
		}
		after = &id
	}
	return h.mutate(ctx, req.Msg.GetTripId(), req.Msg.GetBaseVersion(), func(t *Trip) error {
		day, err := addDay(t, after)
		if err != nil {
			return err
		}
		t.ChangeSource = "editor"
		t.ChangeSummary = fmt.Sprintf("Added day %d", day.DayNumber)
		return nil
	})
}

func (h *Handler) RemoveDay(ctx context.Context, req *connect.Request[tripv1.RemoveDayRequest]) (*connect.Response[tripv1.TripDraft], error) {
	if err := h.trackingReady(); err != nil {
		return nil, err
	}
	dayID, err := uuid.Parse(req.Msg.GetDayId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid day ID"))
	}
	return h.mutate(ctx, req.Msg.GetTripId(), req.Msg.GetBaseVersion(), func(t *Trip) error {
		i := dayIndex(t, dayID)
		if i < 0 {
			return ErrDayNotFound
		}
		number := t.Days[i].DayNumber
		if err := removeDay(t, dayID); err != nil {
			return err
		}
		t.ChangeSource = "editor"
		t.ChangeSummary = fmt.Sprintf("Removed day %d", number)
		return nil
	})
}

// SetStopNote sets the traveller's own note on a stop. setStopNote marks the
// save "note", the only kind that may change a stored note.
func (h *Handler) SetStopNote(ctx context.Context, req *connect.Request[tripv1.SetStopNoteRequest]) (*connect.Response[tripv1.TripDraft], error) {
	if err := h.trackingReady(); err != nil {
		return nil, err
	}
	stopID, err := uuid.Parse(req.Msg.GetStopId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid stop ID"))
	}
	return h.mutate(ctx, req.Msg.GetTripId(), req.Msg.GetBaseVersion(), func(t *Trip) error {
		if err := setStopNote(t, stopID, req.Msg.GetNote()); err != nil {
			return err
		}
		s, _ := FindStop(t, stopID)
		t.ChangeSummary = "Note on " + s.Name
		return nil
	})
}

// SetStopLocked sets whether a stop keeps its place when an order is
// suggested. Owner only, like every h.mutate edit. setStopLocked marks the
// save "lock", the only kind that may change a stored lock.
func (h *Handler) SetStopLocked(ctx context.Context, req *connect.Request[tripv1.SetStopLockedRequest]) (*connect.Response[tripv1.TripDraft], error) {
	if err := h.trackingReady(); err != nil {
		return nil, err
	}
	stopID, err := uuid.Parse(req.Msg.GetStopId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid stop ID"))
	}
	locked := req.Msg.GetLocked()
	return h.mutate(ctx, req.Msg.GetTripId(), req.Msg.GetBaseVersion(), func(t *Trip) error {
		if err := setStopLocked(t, stopID, locked); err != nil {
			return err
		}
		s, _ := FindStop(t, stopID)
		t.ChangeSummary = "Unlocked " + s.Name
		if locked {
			t.ChangeSummary = "Locked " + s.Name
		}
		return nil
	})
}

// ListTripVersions is a trip's history, newest first. Owner only.
func (h *Handler) ListTripVersions(ctx context.Context, req *connect.Request[tripv1.ListTripVersionsRequest]) (*connect.Response[tripv1.ListTripVersionsResponse], error) {
	uid, id, err := h.ownerTarget(ctx, req.Msg.GetTripId())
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
	vs, total, err := h.tracking.ListVersions(ctx, id, uid, limit, (page-1)*limit)
	if err != nil {
		return nil, toConnectErr(err)
	}
	out := make([]*tripv1.TripVersion, 0, len(vs))
	for _, v := range vs {
		out = append(out, &tripv1.TripVersion{
			Version: v.Version, CreatedAt: timestamppb.New(v.CreatedAt), Source: v.Source, Summary: v.Summary,
		})
	}
	return connect.NewResponse(&tripv1.ListTripVersionsResponse{
		Versions:   out,
		Pagination: paginationMeta(page, limit, total),
	}), nil
}

// GetTripVersion is the trip as it stood at a version. Owner only. It is
// mapped without respond: an old version is not checked against the map, so
// reading one sets off no lookups and no offers.
func (h *Handler) GetTripVersion(ctx context.Context, req *connect.Request[tripv1.GetTripVersionRequest]) (*connect.Response[tripv1.TripDraft], error) {
	uid, id, err := h.ownerTarget(ctx, req.Msg.GetTripId())
	if err != nil {
		return nil, err
	}
	t, err := h.tracking.GetVersion(ctx, id, uid, req.Msg.GetVersion())
	if err != nil {
		return nil, toConnectErr(err)
	}
	return connect.NewResponse(tripToProto(t)), nil
}

// RestoreTripVersion makes an old version's days, stops, legs and cities the
// trip's again, as a new version, under the ids they had in that version.
// Everything else stays as it is now: dates, stays, flights, title and
// sharing. A stop still on the trip keeps the note and the lock it has now;
// one the old version brings back has those it had then.
func (h *Handler) RestoreTripVersion(ctx context.Context, req *connect.Request[tripv1.RestoreTripVersionRequest]) (*connect.Response[tripv1.TripDraft], error) {
	uid, id, err := h.ownerTarget(ctx, req.Msg.GetTripId())
	if err != nil {
		return nil, err
	}
	base := req.Msg.GetBaseVersion()
	cur, err := h.repo.GetTrip(ctx, id, uid)
	if err != nil {
		return nil, toConnectErr(err)
	}
	if cur.Version != base {
		return nil, connect.NewError(connect.CodeFailedPrecondition, ErrVersionConflict)
	}
	snap, err := h.tracking.GetVersion(ctx, id, uid, req.Msg.GetVersion())
	if err != nil {
		return nil, toConnectErr(err)
	}

	// A stop the trip still has keeps the note and the lock it has now
	// (carryUserNotes and carryStopLocks would see to it too); one that comes
	// back from the old version comes back with those it had then.
	notes := map[uuid.UUID]string{}
	locks := map[uuid.UUID]bool{}
	for _, d := range cur.Days {
		for _, s := range d.Stops {
			notes[s.ID] = s.UserNote
			locks[s.ID] = s.Locked
		}
	}
	// The version's own ids, so removed days and stops come back under them.
	restoreIDs := map[uuid.UUID]bool{}
	for _, d := range snap.Days {
		restoreIDs[d.ID] = true
		for _, s := range d.Stops {
			restoreIDs[s.ID] = true
		}
	}
	delete(restoreIDs, uuid.Nil)
	before := len(cur.Days)
	cur.Days, cur.Legs, cur.Cities = snap.Days, snap.Legs, snap.Cities
	for di := range cur.Days {
		d := &cur.Days[di]
		// Dated from the trip's start as it is now, so followDayOne does not
		// move the trip back to the old version's dates.
		d.Date = nil
		if cur.StartDate != nil {
			date := dateOnly(*cur.StartDate).AddDate(0, 0, int(d.DayNumber)-1)
			d.Date = &date
		}
		for si := range d.Stops {
			if note, ok := notes[d.Stops[si].ID]; ok {
				d.Stops[si].UserNote = note
			}
			if locked, ok := locks[d.Stops[si].ID]; ok {
				d.Stops[si].Locked = locked
			}
		}
	}
	cur.restoreIDs = restoreIDs
	// Restoring the version just before a fix is that fix's Undo: writeTrip
	// then re-opens the stops the fix skipped.
	cur.restoredVersion = req.Msg.GetVersion()
	cur.dayDelta = len(snap.Days) - before
	cur.ChangeSource = "restore"
	cur.ChangeSummary = fmt.Sprintf("Restored version %d", req.Msg.GetVersion())
	saved, err := h.repo.SaveTrip(ctx, cur, base)
	if err != nil {
		return nil, toConnectErr(err)
	}
	return connect.NewResponse(h.respond(ctx, saved)), nil
}
