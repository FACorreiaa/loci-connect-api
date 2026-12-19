package localcontext

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	lcv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/localcontext"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/cityphoto"
)

// placeBriefTimeout bounds the whole brief; the interceptor's default is 30 s,
// far longer than a home screen waits. Ten seconds leaves room for
// WeatherKit's 6 s fetch timeout and then a fallback forecast; whatever is
// still running when it fires is dropped and the brief answers with what it
// has.
var placeBriefTimeout = 10 * time.Second

// placeCityTimeout caps the city lookup behind a device (geocoder search,
// Resolve, a possible SaveCity) inside the brief's budget, as GetHereBrief
// caps its geocoder at 2 s. Without it a hung lookup would hold a forecast
// that is already in until the brief's own deadline. Four seconds covers a
// search and a Resolve. A variable only so tests can lower it.
var placeCityTimeout = 4 * time.Second

// CityPhotoSource returns a city's ready hero photo, or nil when there is none
// yet. A city with no row is queued for the batch to fill, in the same call.
type CityPhotoSource interface {
	ReadyOrQueue(ctx context.Context, cityID uuid.UUID) (*cityphoto.Photo, error)
}

// PlaceHero is what GetPlaceBrief needs beyond the handler's own weather
// adapter. Attached only when PLACE_HERO_ENABLED is on.
type PlaceHero struct {
	Cities     PlaceCities
	Conditions ConditionsProvider // nil: fallback adapter only
	Photos     CityPhotoSource    // nil: no photos
	Highlights HighlightSource    // nil: GetPlaceHighlights answers an empty list
}

// WithPlaceHero turns GetPlaceBrief on. Without it the RPC answers
// Unimplemented, so a deploy with the switch off exposes nothing new.
func (h *Handler) WithPlaceHero(p PlaceHero) *Handler {
	h.hero = &p
	return h
}

// GetPlaceBrief describes where the caller is, a trip city or the home city:
// the city, current conditions and up to ten days of forecast. A failing part
// leaves its fields empty rather than failing the brief.
func (h *Handler) GetPlaceBrief(
	ctx context.Context,
	req *connect.Request[lcv1.GetPlaceBriefRequest],
) (*connect.Response[lcv1.PlaceBrief], error) {
	if h.hero == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("place hero is off"))
	}
	ctx, cancel := context.WithTimeout(ctx, placeBriefTimeout)
	defer cancel()

	// Protovalidate guards these in the server, but the handler does not rely
	// on it.
	switch where := req.Msg.GetWhere().(type) {
	case *lcv1.GetPlaceBriefRequest_Device:
		if where.Device == nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("device position is required"))
		}
		return connect.NewResponse(h.deviceBrief(ctx, where.Device, req.Msg.GetDeviceTimeZone())), nil

	case *lcv1.GetPlaceBriefRequest_CityId:
		id, err := uuid.Parse(where.CityId)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("city_id is not a UUID"))
		}
		// The resolver logs its own failure. Its error is not passed on: the
		// client only needs to know to retry.
		city, err := h.hero.Cities.ByID(ctx, id)
		if err != nil {
			return nil, connect.NewError(connect.CodeUnavailable, errors.New("city lookup failed"))
		}
		if city == nil {
			return nil, connect.NewError(connect.CodeNotFound, errors.New("no such city"))
		}
		return connect.NewResponse(h.cityBrief(ctx, city)), nil

	case *lcv1.GetPlaceBriefRequest_CityName:
		name := strings.TrimSpace(where.CityName)
		if name == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("city_name is required"))
		}
		// A home city is a label the user typed. Unknown, ambiguous, or a
		// store failure (logged by the resolver): the hero shows the label
		// alone rather than guessing at another city's weather.
		city, err := h.hero.Cities.ByName(ctx, name, req.Msg.GetCountryCode())
		if err != nil || city == nil {
			return connect.NewResponse(&lcv1.PlaceBrief{
				Place: &lcv1.HerePlace{Locality: name},
				City:  &lcv1.ResolvedCity{},
			}), nil
		}
		return connect.NewResponse(h.cityBrief(ctx, city)), nil

	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("where is required"))
	}
}

// deviceBrief serves the caller's own position. The weather and the city
// lookup run side by side, and the place name comes from the reverse geocode
// even when no city is found, so a rural hero names its region.
func (h *Handler) deviceBrief(ctx context.Context, d *lcv1.PlaceCoordinates, deviceZone string) *lcv1.PlaceBrief {
	lat2, lon2 := roundCoord(d.GetLatitude()), roundCoord(d.GetLongitude())

	var (
		wg      sync.WaitGroup
		weather briefWeather
		place   Place
		city    *ResolvedPlaceCity
	)
	wg.Go(func() {
		weather = h.placeWeather(ctx, lat2, lon2)
	})
	wg.Go(func() {
		place = h.lookupPlace(ctx, lat2, lon2)
		// A failure is logged by the resolver; the brief goes on without a city.
		city = h.cityFromDevice(ctx, lat2, lon2, place)
	})
	wg.Wait()

	out := &lcv1.PlaceBrief{
		Place: &lcv1.HerePlace{
			Locality: place.Locality, Region: place.Region,
			CountryCode: place.CountryCode, CountryName: place.CountryName,
		},
		City: toResolvedCityProto(city),
	}
	// The device's zone is the place's zone only here, where the device is.
	// It sets this response's clock and is never stored.
	if out.City.TimeZone == "" && usableZone(deviceZone) {
		out.City.TimeZone = deviceZone
	}
	h.setWeather(out, weather)
	h.setPhoto(ctx, out, city)
	return out
}

// cityFromDevice is the device's city, or nil when there is none or the lookup
// failed or ran past placeCityTimeout.
func (h *Handler) cityFromDevice(ctx context.Context, lat2, lon2 float64, place Place) *ResolvedPlaceCity {
	ctx, cancel := context.WithTimeout(ctx, placeCityTimeout)
	defer cancel()
	c, err := h.hero.Cities.FromDevice(ctx, lat2, lon2, place)
	if err != nil {
		return nil
	}
	return c
}

// cityBrief serves a trip or home city. Weather needs the city's centre, so a
// city without one gets a brief with no forecast.
func (h *Handler) cityBrief(ctx context.Context, city *ResolvedPlaceCity) *lcv1.PlaceBrief {
	out := &lcv1.PlaceBrief{
		Place: &lcv1.HerePlace{
			Locality:    city.Name,
			CountryCode: city.CountryCode,
			CountryName: countryName(city.CountryCode),
		},
		City: toResolvedCityProto(city),
	}
	if city.HasCentre {
		h.setWeather(out, h.placeWeather(ctx, roundCoord(city.Lat), roundCoord(city.Lon)))
	}
	h.setPhoto(ctx, out, city)
	return out
}

// setPhoto attaches the city's ready photo, and queues the city when it has
// none. A transient city has no row to queue against, so it gets nothing. Nor
// does a brief whose deadline has already passed: the query could only fail,
// and its Warn would be noise. A failing store leaves the brief without a
// photo; the error is logged by city id only, through redactErr.
func (h *Handler) setPhoto(ctx context.Context, out *lcv1.PlaceBrief, city *ResolvedPlaceCity) {
	if h.hero.Photos == nil || city == nil || city.ID == uuid.Nil || ctx.Err() != nil {
		return
	}
	p, err := h.hero.Photos.ReadyOrQueue(ctx, city.ID)
	if err != nil {
		h.logger.WarnContext(ctx, "place brief: city photo failed",
			slog.String("city_id", city.ID.String()), slog.String("error", redactErr(err)))
		return
	}
	if p == nil {
		return
	}
	out.Photo = &lcv1.CityPhoto{
		BlurredUrl:    p.URL,
		DominantColor: p.DominantColor,
		Width:         int32(p.Width),  //nolint:gosec // bounded by the pipeline's image size cap
		Height:        int32(p.Height), //nolint:gosec // as above
		Author:        p.Author,
		Licence:       p.Licence,
		SourceUrl:     p.SourceURL,
		Modified:      true,
	}
}

// briefWeather is the weather a brief carries and who it is credited to.
type briefWeather struct {
	cur  *CurrentConditions
	days []ForecastDay
	attr Attribution
	// borrowedDays is true when the days come from the fallback while the
	// credit is WeatherKit's, so the credited provider did not forecast them.
	borrowedDays bool
}

// placeWeather asks WeatherKit first and falls back to the handler's forecast
// adapter when WeatherKit is off, has no answer or fails. Errors carry the
// position in their URL, so they are logged only through redactErr.
//
// WeatherKit's *Conditions is shared by every caller of one singleflight, so
// it is read here and never written: the days are cloned before the cap.
func (h *Handler) placeWeather(ctx context.Context, lat2, lon2 float64) briefWeather {
	if h.hero.Conditions != nil {
		c, err := h.hero.Conditions.Conditions(ctx, lat2, lon2)
		if err != nil {
			h.logger.WarnContext(ctx, "place brief: weatherkit failed; using the fallback forecast", slog.String("error", redactErr(err)))
		}
		if err == nil && c != nil && (c.Current != nil || len(c.Daily) > 0) {
			var cur *CurrentConditions
			if c.Current != nil {
				now := *c.Current
				cur = &now
			}
			if len(c.Daily) > 0 {
				return briefWeather{cur: cur, days: slices.Clone(c.Daily[:min(len(c.Daily), placeBriefMaxDays)]), attr: c.Attribution}
			}
			// Current conditions without days (T8-M3): the days come from the
			// fallback, and the hero stays credited to WeatherKit, whose
			// conditions lead it. The fallback goes uncredited, so its days
			// are marked estimated (owner's call on loci-client #154).
			fbDays, _ := h.fallbackDays(ctx, lat2, lon2)
			return briefWeather{cur: cur, days: fbDays, attr: c.Attribution, borrowedDays: len(fbDays) > 0}
		}
	}

	days, attr := h.fallbackDays(ctx, lat2, lon2)
	return briefWeather{days: days, attr: attr}
}

// fallbackDays asks the handler's forecast adapter for up to ten days. A
// failure is logged and answers no days and no credit.
func (h *Handler) fallbackDays(ctx context.Context, lat2, lon2 float64) ([]ForecastDay, Attribution) {
	fc, err := h.weather.Forecast(ctx, lat2, lon2, placeBriefMaxDays)
	if err != nil {
		h.logger.WarnContext(ctx, "place brief: forecast failed", slog.String("error", redactErr(err)))
		return nil, Attribution{}
	}
	var attr Attribution
	if a, ok := h.weather.(attributed); ok {
		attr = a.Attribution()
	}
	return forecastDaysFrom(fc[:min(len(fc), placeBriefMaxDays)]), attr
}

// setWeather writes the conditions into the brief. Estimated describes the
// days: the handler's flag when the fallback is credited (never when
// WeatherKit is), and always when WeatherKit is credited for days the
// fallback forecast.
func (h *Handler) setWeather(out *lcv1.PlaceBrief, w briefWeather) {
	out.Current = toCurrentConditionsProto(w.cur)
	out.Daily = toForecastDaysProto(w.days)
	out.Attribution = toAttributionProto(w.attr)
	out.WeatherIsEstimated = w.borrowedDays || (h.estimated && w.attr.Provider != "weatherkit")
}

// usableZone is tripaction.validZone's rule: an IANA zone the runtime knows,
// and never "Local", which would be the server's own zone.
func usableZone(zone string) bool {
	if zone == "" || zone == "Local" {
		return false
	}
	_, err := time.LoadLocation(zone)
	return err == nil
}

// toResolvedCityProto maps a city, or nil for none. A transient city (found
// by the geocoder, not stored) has no id to give.
func toResolvedCityProto(c *ResolvedPlaceCity) *lcv1.ResolvedCity {
	if c == nil {
		return &lcv1.ResolvedCity{}
	}
	out := &lcv1.ResolvedCity{
		Name:        c.Name,
		CountryCode: c.CountryCode,
		TimeZone:    c.TimeZone,
	}
	if c.ID != uuid.Nil {
		out.Id = c.ID.String()
	}
	if c.HasCentre {
		out.Latitude, out.Longitude = roundCoord(c.Lat), roundCoord(c.Lon)
	}
	return out
}

func toCurrentConditionsProto(c *CurrentConditions) *lcv1.CurrentConditions {
	if c == nil {
		return nil
	}
	return &lcv1.CurrentConditions{
		AsOf:          timestamppb.New(c.AsOf),
		TempC:         c.TempC,
		FeelsLikeC:    c.FeelsLikeC,
		ConditionCode: c.ConditionCode,
		Condition:     c.Condition,
		IsDaylight:    c.IsDaylight,
	}
}

func toForecastDaysProto(days []ForecastDay) []*lcv1.ForecastDay {
	out := make([]*lcv1.ForecastDay, 0, len(days))
	for _, d := range days {
		day := &lcv1.ForecastDay{
			Date:          timestamppb.New(d.Date),
			HighC:         d.HighC,
			LowC:          d.LowC,
			ConditionCode: d.ConditionCode,
			Condition:     d.Condition,
			PrecipProb:    d.PrecipProb,
		}
		if d.Sunrise != nil {
			day.Sunrise = timestamppb.New(*d.Sunrise)
		}
		if d.Sunset != nil {
			day.Sunset = timestamppb.New(*d.Sunset)
		}
		out = append(out, day)
	}
	return out
}

// toAttributionProto is nil when no provider answered: there is nobody to
// credit.
func toAttributionProto(a Attribution) *lcv1.WeatherAttribution {
	if a == (Attribution{}) {
		return nil
	}
	return &lcv1.WeatherAttribution{
		Provider:     a.Provider,
		ServiceName:  a.ServiceName,
		LogoLightUrl: a.LogoLightURL,
		LogoDarkUrl:  a.LogoDarkURL,
		LegalUrl:     a.LegalURL,
	}
}
