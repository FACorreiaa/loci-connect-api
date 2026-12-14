package localcontext

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	lcv1 "github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/localcontext"
	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/poi"
)

// fakeHighlights records the query the handler made.
type fakeHighlights struct {
	out   []poi.Highlight
	err   error
	calls int
	gotID uuid.UUID
	gotN  int
}

func (f *fakeHighlights) HighlightsByCity(_ context.Context, cityID uuid.UUID, limit int) ([]poi.Highlight, error) {
	f.calls++
	f.gotID, f.gotN = cityID, limit
	return f.out, f.err
}

func highlightsHandler(src HighlightSource, cities PlaceCities, logger *slog.Logger) *Handler {
	return NewHandler(StubWeather{}, true, logger).
		WithPlaceHero(PlaceHero{Cities: cities, Highlights: src})
}

func cityHighlightsReq(id string, limit int32) *connect.Request[lcv1.GetPlaceHighlightsRequest] {
	return connect.NewRequest(&lcv1.GetPlaceHighlightsRequest{
		Where: &lcv1.GetPlaceHighlightsRequest_CityId{CityId: id}, Limit: limit,
	})
}

func TestGetPlaceHighlightsLimit(t *testing.T) {
	for _, tc := range []struct {
		in   int32
		want int
	}{{-3, 8}, {0, 8}, {5, 5}, {12, 12}, {50, 12}} {
		t.Run(fmt.Sprint(tc.in), func(t *testing.T) {
			src := &fakeHighlights{}
			h := highlightsHandler(src, &fakePlaceCities{}, quietLogger())
			if _, err := h.GetPlaceHighlights(context.Background(), cityHighlightsReq(lisbonID.String(), tc.in)); err != nil {
				t.Fatal(err)
			}
			if src.gotN != tc.want || src.gotID != lisbonID {
				t.Fatalf("source saw (%v, %d), want (%v, %d)", src.gotID, src.gotN, lisbonID, tc.want)
			}
		})
	}
}

func TestGetPlaceHighlightsMapsEveryField(t *testing.T) {
	id := uuid.New()
	src := &fakeHighlights{out: []poi.Highlight{{
		POIID: id, Name: "Museu do Azulejo", Category: "museum", Lat: 38.7255, Lon: -9.1139,
		ImageURL: "https://img.example/a.jpg", ImageAuthor: "A. Author", ImageLicence: "CC BY-SA 4.0",
		ImageSourceURL: "https://commons.example/File:a.jpg",
	}}}
	h := highlightsHandler(src, &fakePlaceCities{}, quietLogger())
	resp, err := h.GetPlaceHighlights(context.Background(), cityHighlightsReq(lisbonID.String(), 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Msg.GetHighlights()) != 1 {
		t.Fatalf("highlights = %+v", resp.Msg)
	}
	got := resp.Msg.GetHighlights()[0]
	if got.GetPoiId() != id.String() || got.GetName() != "Museu do Azulejo" || got.GetCategory() != "museum" ||
		got.GetLatitude() != 38.7255 || got.GetLongitude() != -9.1139 ||
		got.GetImageUrl() != "https://img.example/a.jpg" || got.GetImageAuthor() != "A. Author" ||
		got.GetImageLicence() != "CC BY-SA 4.0" || got.GetImageSourceUrl() != "https://commons.example/File:a.jpg" {
		t.Fatalf("mapped = %+v", got)
	}
}

func TestGetPlaceHighlightsDeviceResolvesTheCityFirst(t *testing.T) {
	src := &fakeHighlights{}
	cities := &fakePlaceCities{device: lisbonCity}
	h := highlightsHandler(src, cities, quietLogger())
	_, err := h.GetPlaceHighlights(context.Background(), connect.NewRequest(&lcv1.GetPlaceHighlightsRequest{
		Where: &lcv1.GetPlaceHighlightsRequest_Device{Device: &lcv1.PlaceCoordinates{Latitude: 38.723, Longitude: -9.139}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cities.gotLat != 38.72 || cities.gotLon != -9.14 {
		t.Errorf("city lookup saw (%v, %v), want the rounded (38.72, -9.14)", cities.gotLat, cities.gotLon)
	}
	if src.gotID != lisbonID || src.gotN != 8 {
		t.Errorf("source saw (%v, %d)", src.gotID, src.gotN)
	}
}

// T8-M2: a hung city lookup answers the empty strip at the lookup's own cap,
// not at the brief's ten seconds.
func TestGetPlaceHighlightsDeviceLookupHasItsOwnCap(t *testing.T) {
	old := placeCityTimeout
	placeCityTimeout = 100 * time.Millisecond
	t.Cleanup(func() { placeCityTimeout = old })

	src := &fakeHighlights{out: []poi.Highlight{{Name: "must not appear"}}}
	h := highlightsHandler(src, &fakePlaceCities{block: true}, quietLogger())
	started := time.Now()
	resp, err := h.GetPlaceHighlights(context.Background(), connect.NewRequest(&lcv1.GetPlaceHighlightsRequest{
		Where: &lcv1.GetPlaceHighlightsRequest_Device{Device: &lcv1.PlaceCoordinates{Latitude: 38.723, Longitude: -9.139}},
	}))
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("a hanging city lookup held the highlights for %v; its cap is %v", elapsed, placeCityTimeout)
	}
	if err != nil || len(resp.Msg.GetHighlights()) != 0 || src.calls != 0 {
		t.Fatalf("err %v, resp %+v, source calls %d", err, resp, src.calls)
	}
}

// A device with no stored city, or only a transient one, has nothing to list.
func TestGetPlaceHighlightsUnresolvedCityIsEmpty(t *testing.T) {
	for name, city := range map[string]*ResolvedPlaceCity{
		"none":      nil,
		"transient": {Name: "Somewhere", HasCentre: true},
	} {
		t.Run(name, func(t *testing.T) {
			src := &fakeHighlights{out: []poi.Highlight{{Name: "must not appear"}}}
			h := highlightsHandler(src, &fakePlaceCities{device: city}, quietLogger())
			resp, err := h.GetPlaceHighlights(context.Background(), connect.NewRequest(&lcv1.GetPlaceHighlightsRequest{
				Where: &lcv1.GetPlaceHighlightsRequest_Device{Device: &lcv1.PlaceCoordinates{Latitude: 38.723, Longitude: -9.139}},
			}))
			if err != nil || len(resp.Msg.GetHighlights()) != 0 || src.calls != 0 {
				t.Fatalf("err %v, resp %+v, source calls %d", err, resp, src.calls)
			}
		})
	}
}

func TestGetPlaceHighlightsRejectsBadInput(t *testing.T) {
	h := highlightsHandler(&fakeHighlights{}, &fakePlaceCities{}, quietLogger())
	_, err := h.GetPlaceHighlights(context.Background(), cityHighlightsReq("not-a-uuid", 0))
	if got := connect.CodeOf(err); got != connect.CodeInvalidArgument {
		t.Errorf("bad id code = %v", got)
	}
	_, err = h.GetPlaceHighlights(context.Background(), connect.NewRequest(&lcv1.GetPlaceHighlightsRequest{}))
	if got := connect.CodeOf(err); got != connect.CodeInvalidArgument {
		t.Errorf("empty where code = %v", got)
	}
}

func TestGetPlaceHighlightsOffWithoutASource(t *testing.T) {
	h := NewHandler(StubWeather{}, true, quietLogger()).WithPlaceHero(PlaceHero{Cities: &fakePlaceCities{}})
	resp, err := h.GetPlaceHighlights(context.Background(), cityHighlightsReq(lisbonID.String(), 0))
	if err != nil || len(resp.Msg.GetHighlights()) != 0 {
		t.Fatalf("err %v, resp %+v", err, resp)
	}
}

func TestGetPlaceHighlightsSourceErrorIsEmptyAndLogsNoCoordinates(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	srcErr := fmt.Errorf("query: %w", &url.Error{Op: "Get", URL: "https://db.example.test/near/38.72/-9.14", Err: errors.New("boom")})
	cityErr := fmt.Errorf("place city: %w", &url.Error{Op: "Get", URL: "https://geo.example.test/near/38.72/-9.14", Err: errors.New("i/o timeout")})

	// A failing source, reached by city id.
	h := highlightsHandler(&fakeHighlights{err: srcErr}, &fakePlaceCities{}, logger)
	resp, err := h.GetPlaceHighlights(context.Background(), cityHighlightsReq(lisbonID.String(), 0))
	if err != nil || len(resp.Msg.GetHighlights()) != 0 {
		t.Fatalf("err %v, resp %+v", err, resp)
	}
	// A failing city lookup, reached by device.
	h = highlightsHandler(&fakeHighlights{}, &fakePlaceCities{deviceErr: cityErr}, logger)
	resp, err = h.GetPlaceHighlights(context.Background(), connect.NewRequest(&lcv1.GetPlaceHighlightsRequest{
		Where: &lcv1.GetPlaceHighlightsRequest_Device{Device: &lcv1.PlaceCoordinates{Latitude: 38.723456, Longitude: -9.139876}},
	}))
	if err != nil || len(resp.Msg.GetHighlights()) != 0 {
		t.Fatalf("err %v, resp %+v", err, resp)
	}

	out := buf.String()
	for _, leak := range []string{"38.72", "-9.14", "9.13", "38.7"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q leaked into logs:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "boom") {
		t.Errorf("the failure itself should still be logged:\n%s", out)
	}
}
