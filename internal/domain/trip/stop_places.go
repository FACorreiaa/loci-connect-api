package trip

import (
	"context"

	tripv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/trip"
	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/poi/presenter"
	locitypes "github.com/FACorreiaa/loci-connect-api/internal/types"
)

// PlaceLookup is the one read the trip responses need from the POI store:
// the place behind a stop's poi_id, so the phone has coordinates (geofences,
// "Next · 1.2 km"), hours and photos without another round trip.
type PlaceLookup interface {
	GetPOIByID(ctx context.Context, poiID uuid.UUID) (*locitypes.POIDetailedInfo, error)
}

// maxHydratedStops bounds the lookups one response may cost. A trip with
// more stops than this gets its first stops hydrated and the rest bare.
const maxHydratedStops = 60

// WithPlaces attaches the store the stops are hydrated from. Nil is
// supported: stops then carry only their id and name, as before.
func (h *Handler) WithPlaces(places PlaceLookup) *Handler {
	h.places = places
	return h
}

// respond maps a trip and fills in each stop's place and picture.
func (h *Handler) respond(ctx context.Context, t *Trip) *tripv1.TripDraft {
	return h.respondAll(ctx, []*Trip{t})[0]
}

// PresentTrip is t as GetTrip returns it to its owner, minus the members and
// fix offers: stops hydrated with their places, checks and pictures. For a
// caller outside this package that hands the owner their trip (a chat
// trip_edit). It checks for itself that viewer owns t, so a caller's own gate
// is never the only one: for anyone else, or no trip, it is nil.
func (h *Handler) PresentTrip(ctx context.Context, viewer uuid.UUID, t *Trip) *tripv1.TripDraft {
	if t == nil || viewer == uuid.Nil || t.UserID != viewer {
		return nil
	}
	p := h.respond(ctx, t)
	p.ViewerRole = tripv1.TripRole_TRIP_ROLE_OWNER
	return p
}

// respondAll maps a page of trips. Pictures are looked up once for the whole
// page rather than once per trip.
func (h *Handler) respondAll(ctx context.Context, trips []*Trip) []*tripv1.TripDraft {
	out := make([]*tripv1.TripDraft, 0, len(trips))
	for _, t := range trips {
		p := tripToProto(t)
		h.hydrateStops(ctx, p)
		h.checkStops(ctx, p)
		placeDayCities(p)
		out = append(out, p)
	}
	h.fillStopImages(ctx, out...)
	return out
}

// hydrateStops sets `poi` on every stop whose poi_id names a place the store
// still has. A missing place, a bad id or a store error leaves that stop as
// it was; the response never fails for it.
func (h *Handler) hydrateStops(ctx context.Context, draft *tripv1.TripDraft) {
	if h.places == nil || draft == nil {
		return
	}
	found := map[uuid.UUID]*locitypes.POIDetailedInfo{}
	looked := 0
	for _, day := range draft.GetDays() {
		for _, stop := range day.GetStops() {
			id, err := uuid.Parse(stop.GetPoiId())
			if err != nil || id == uuid.Nil {
				continue
			}
			poi, seen := found[id]
			if !seen {
				if looked >= maxHydratedStops {
					continue
				}
				looked++
				poi, err = h.places.GetPOIByID(ctx, id)
				if err != nil || poi == nil {
					found[id] = nil
					continue
				}
				found[id] = poi
			}
			if poi != nil {
				stop.Poi = presenter.ToPOIProto(poi)
				pinFromPlace(stop, poi)
			}
		}
	}
}

// pinFromPlace gives a stop its place's position and address when it has none
// of its own, so a client places any stop from the stop's own
// latitude/longitude and never has to know which kind it is. A pin the stop
// already carries wins: it is what the traveller put there. A place with no
// stored position (0,0) gives none.
func pinFromPlace(stop *tripv1.TripStop, poi *locitypes.POIDetailedInfo) {
	if stop.Latitude == nil && stop.Longitude == nil && (poi.Latitude != 0 || poi.Longitude != 0) {
		lat, lon := poi.Latitude, poi.Longitude
		stop.Latitude, stop.Longitude = &lat, &lon
	}
	if stop.Address == nil && poi.Address != "" {
		addr := poi.Address
		stop.Address = &addr
	}
}
