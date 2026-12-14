package localcontext

import (
	"context"
	"errors"
	"log/slog"

	"connectrpc.com/connect"
	lcv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/localcontext"
	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/poi"
)

const (
	defaultHighlights = 8
	maxHighlights     = 12
)

// HighlightSource lists a city's places that have a credited picture. It is
// the one part of the hero that reads the places table. Its methods never log
// or wrap anything that identifies a position.
type HighlightSource interface {
	HighlightsByCity(ctx context.Context, cityID uuid.UUID, limit int) ([]poi.Highlight, error)
}

// GetPlaceHighlights lists catalogue places with a credited image, for the
// dashboard's "places to see". It reads the database only. A device is first
// resolved to its city, and the places are then those of that city: there is
// no radius search around the position. Anything that goes wrong, and a
// device with no stored city, answers an empty list: the strip hides and the
// dashboard never fails over it.
func (h *Handler) GetPlaceHighlights(
	ctx context.Context,
	req *connect.Request[lcv1.GetPlaceHighlightsRequest],
) (*connect.Response[lcv1.GetPlaceHighlightsResponse], error) {
	if h.hero == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("place hero is off"))
	}
	limit := int(req.Msg.GetLimit())
	if limit <= 0 {
		limit = defaultHighlights
	}
	limit = min(limit, maxHighlights)

	var cityID uuid.UUID
	switch where := req.Msg.GetWhere().(type) {
	case *lcv1.GetPlaceHighlightsRequest_Device:
		if where.Device == nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("device position is required"))
		}
		cityID = h.highlightCityFromDevice(ctx, where.Device)

	case *lcv1.GetPlaceHighlightsRequest_CityId:
		id, err := uuid.Parse(where.CityId)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("city_id is not a UUID"))
		}
		cityID = id

	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("where is required"))
	}

	out := &lcv1.GetPlaceHighlightsResponse{Highlights: []*lcv1.PlaceHighlight{}}
	if cityID == uuid.Nil || h.hero.Highlights == nil {
		return connect.NewResponse(out), nil
	}
	rows, err := h.hero.Highlights.HighlightsByCity(ctx, cityID, limit)
	if err != nil {
		h.logger.WarnContext(ctx, "place highlights: query failed",
			slog.String("city_id", cityID.String()), slog.String("error", redactErr(err)))
		return connect.NewResponse(out), nil
	}
	for _, p := range rows {
		out.Highlights = append(out.Highlights, &lcv1.PlaceHighlight{
			PoiId:          p.POIID.String(),
			Name:           p.Name,
			Category:       p.Category,
			Latitude:       p.Lat,
			Longitude:      p.Lon,
			ImageUrl:       p.ImageURL,
			ImageAuthor:    p.ImageAuthor,
			ImageLicence:   p.ImageLicence,
			ImageSourceUrl: p.ImageSourceURL,
		})
	}
	return connect.NewResponse(out), nil
}

// highlightCityFromDevice is the id of the stored city the device is in, or
// uuid.Nil when there is none, a transient one, or the lookup failed (the
// resolver logs its own failure). The position is rounded here, as for the
// brief, and goes no further than the resolver.
func (h *Handler) highlightCityFromDevice(ctx context.Context, d *lcv1.PlaceCoordinates) uuid.UUID {
	ctx, cancel := context.WithTimeout(ctx, placeBriefTimeout)
	defer cancel()
	lat2, lon2 := roundCoord(d.GetLatitude()), roundCoord(d.GetLongitude())
	place := h.lookupPlace(ctx, lat2, lon2)
	city, err := h.hero.Cities.FromDevice(ctx, lat2, lon2, place)
	if err != nil || city == nil {
		return uuid.Nil
	}
	return city.ID
}
