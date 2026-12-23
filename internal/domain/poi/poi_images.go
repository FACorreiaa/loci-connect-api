package poi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/ratelimit"

	"github.com/FACorreiaa/loci-connect-api/pkg/commons"
	"github.com/FACorreiaa/loci-connect-api/pkg/geo"
	"github.com/FACorreiaa/loci-connect-api/pkg/placematch"
)

const (
	// wikimediaMinInterval paces requests. Wikimedia allows an identified client
	// 200 a minute; this is 150, and the nightly backfill is in no hurry.
	wikimediaMinInterval = 400 * time.Millisecond

	// A busy Wikimedia is asked again after a pause: its search turns away
	// unattended clients at random for minutes at a time, however slowly they
	// ask, and the next try often works. Five seconds is the least its rules
	// ask for when the reply names no time.
	wikimediaAttempts   = 4
	wikimediaRetryPause = 5 * time.Second
	wikimediaMaxPause   = time.Minute

	// maxNamesakeKm is how far from the place a Wikidata item of the same name
	// may be. It is the size of a city, not of a building, because a place's
	// stored position can be kilometres off. It is enough to tell the castle in
	// Lisbon from the fort of the same name in Ghana.
	maxNamesakeKm = 25

	// maxWikimediaReply bounds a reply. An item with many statements, such as a
	// large city, runs to a few megabytes.
	maxWikimediaReply = 16 << 20

	// imageCandidates is how many files to ask for when one is wanted, because
	// some name no author and cannot be shown.
	imageCandidates = 10
)

// How an ImageLookup found its picture.
const (
	ImageViaMap    = "map"    // the Wikidata item OpenStreetMap links to the place
	ImageViaName   = "name"   // a nearby Wikidata item of the same name
	ImageViaSearch = "search" // the best Commons search result that can be shown
)

// ImageLookup is what a look-up found. Via is empty when it found nothing.
type ImageLookup struct {
	Images []POIImage
	Via    string
}

// ImageFetcher finds pictures for places on Wikimedia Commons.
type ImageFetcher struct {
	httpClient *http.Client
	commons    string
	wikidata   string
	limiter    ratelimit.Limiter
	pause      time.Duration
}

// NewImageFetcher builds a fetcher. A nil client gets one with a timeout: this
// runs in a batch job where a hung connection would stall the whole sweep.
func NewImageFetcher(client *http.Client) *ImageFetcher {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &ImageFetcher{
		httpClient: client,
		commons:    commons.Endpoint,
		wikidata:   commons.WikidataEndpoint,
		limiter:    ratelimit.New(1, ratelimit.Per(wikimediaMinInterval), ratelimit.WithoutSlack),
		pause:      wikimediaRetryPause,
	}
}

// WithEndpoints points the fetcher at stub servers and removes the waiting, so
// tests do not sleep. Instance fields rather than package globals, so tests
// cannot leak into each other.
func (f *ImageFetcher) WithEndpoints(commonsURL, wikidataURL string) *ImageFetcher {
	f.commons, f.wikidata = commonsURL, wikidataURL
	f.limiter = ratelimit.NewUnlimited()
	f.pause = 0
	return f
}

// FetchForPOI returns pictures for one place, or nothing.
//
// Nothing is an ordinary outcome, not a failure: Commons covers landmarks,
// museums and monuments well and restaurants and bars barely at all. A place
// without a picture renders without one.
//
// Wikidata is asked first, because people chose the picture it names for that
// very place. A Commons search only returns the best text match, and Commons
// often refuses to search at all. An error from Wikidata ends the look-up rather
// than settling for the search: the place is tried again another night.
//
// A place with no city is not looked up: "Castelo de São Jorge" alone finds
// Elmina Castle in Ghana, and no picture is better than the wrong one.
//
// limit caps how many images the search returns; Wikidata gives one.
func (f *ImageFetcher) FetchForPOI(ctx context.Context, place ImageCheck, limit int) (ImageLookup, error) {
	if limit <= 0 {
		limit = 1
	}
	place.Name, place.City = strings.TrimSpace(place.Name), strings.TrimSpace(place.City)
	if place.Name == "" || place.City == "" {
		return ImageLookup{}, nil
	}

	if commons.IsItemID(place.WikidataID) {
		items, err := f.items(ctx, []string{place.WikidataID})
		if err != nil && !errors.Is(err, errNoSuchItem) {
			return ImageLookup{}, err
		}
		img, err := f.itemImage(ctx, place.POIID, items[place.WikidataID])
		if err != nil {
			return ImageLookup{}, err
		}
		if img != nil {
			return ImageLookup{Images: []POIImage{*img}, Via: ImageViaMap}, nil
		}
	}

	img, err := f.namesakeImage(ctx, place)
	if err != nil {
		return ImageLookup{}, err
	}
	if img != nil {
		return ImageLookup{Images: []POIImage{*img}, Via: ImageViaName}, nil
	}

	images, err := f.searchCommons(ctx, place, limit)
	if err != nil || len(images) == 0 {
		return ImageLookup{}, err
	}
	return ImageLookup{Images: images, Via: ImageViaSearch}, nil
}

// wikidataItem is the part of an item a look-up needs.
type wikidataItem struct {
	Claims struct {
		Image    []commons.TextClaim `json:"P18"`
		Category []commons.TextClaim `json:"P373"`
		Position []struct {
			Rank     string `json:"rank"`
			Mainsnak struct {
				Datavalue struct {
					Value *struct {
						Latitude  float64 `json:"latitude"`
						Longitude float64 `json:"longitude"`
					} `json:"value"`
				} `json:"datavalue"`
			} `json:"mainsnak"`
		} `json:"P625"`
	} `json:"claims"`
}

func (i wikidataItem) near(lat, lon float64) bool {
	for _, p := range i.Claims.Position {
		if v := p.Mainsnak.Datavalue.Value; v != nil && p.Rank != "deprecated" &&
			geo.HaversineKm(lat, lon, v.Latitude, v.Longitude) <= maxNamesakeKm {
			return true
		}
	}
	return false
}

// namesakeImage takes the picture of the first Wikidata item that bears the
// place's name, in any language, and lies in the same city.
func (f *ImageFetcher) namesakeImage(ctx context.Context, place ImageCheck) (*POIImage, error) {
	var found struct {
		Search []struct {
			ID    string `json:"id"`
			Match struct {
				Text string `json:"text"`
			} `json:"match"`
		} `json:"search"`
	}
	if err := f.getJSON(ctx, f.wikidata, url.Values{
		"action":   {"wbsearchentities"},
		"format":   {"json"},
		"search":   {place.Name},
		"language": {"en"}, // names in other languages match too
		"type":     {"item"},
		"limit":    {"5"},
	}, &found); err != nil {
		return nil, err
	}

	// The search matches the start of a name, so "Alfama" also finds "Alfama
	// Fado Museum".
	name := placematch.Fold(place.Name)
	var ids []string
	for _, hit := range found.Search {
		if commons.IsItemID(hit.ID) && placematch.Fold(hit.Match.Text) == name {
			ids = append(ids, hit.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	items, err := f.items(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if !items[id].near(place.Latitude, place.Longitude) {
			continue
		}
		if img, err := f.itemImage(ctx, place.POIID, items[id]); err != nil || img != nil {
			return img, err
		}
	}
	return nil, nil
}

func (f *ImageFetcher) items(ctx context.Context, ids []string) (map[string]wikidataItem, error) {
	var out struct {
		Entities map[string]wikidataItem `json:"entities"`
	}
	err := f.getJSON(ctx, f.wikidata, url.Values{
		"action": {"wbgetentities"},
		"format": {"json"},
		"ids":    {strings.Join(ids, "|")},
		"props":  {"claims"},
	}, &out)
	return out.Entities, err
}

// itemImage returns the picture an item names. When it names none that can be
// shown, a file from the item's Commons category stands in: the picture of the
// castle in Lisbon names no author, for one. It returns nil when both fail.
func (f *ImageFetcher) itemImage(ctx context.Context, poiID uuid.UUID, item wikidataItem) (*POIImage, error) {
	if file := commons.PickText(item.Claims.Image); showable(file) {
		images, err := f.images(ctx, poiID, url.Values{"titles": {"File:" + file}}, showable, 1)
		if err != nil {
			return nil, err
		}
		if len(images) > 0 {
			return &images[0], nil
		}
	}

	category := commons.PickText(item.Claims.Category)
	if category == "" {
		return nil, nil
	}
	// A category also holds trees, plaques and logos. A file named after the
	// place is most likely of the place, so the list starts at that name.
	images, err := f.images(ctx, poiID, url.Values{
		"generator":             {"categorymembers"},
		"gcmtitle":              {"Category:" + category},
		"gcmtype":               {"file"},
		"gcmstartsortkeyprefix": {category},
		"gcmlimit":              {strconv.Itoa(imageCandidates)},
	}, func(file string) bool {
		return showable(file) && strings.HasPrefix(placematch.Fold(file), placematch.Fold(category))
	}, 1)
	if err != nil || len(images) == 0 {
		return nil, err
	}
	return &images[0], nil
}

// showable reports whether a file is a picture every surface can draw, and not a
// drawing, scan or document.
func showable(file string) bool {
	switch strings.ToLower(path.Ext(file)) {
	case ".jpg", ".jpeg", ".png", ".webp":
		return true
	}
	return false
}

func (f *ImageFetcher) searchCommons(ctx context.Context, place ImageCheck, limit int) ([]POIImage, error) {
	return f.images(ctx, place.POIID, url.Values{
		"generator":    {"search"},
		"gsrsearch":    {"filetype:bitmap " + place.Name + " " + place.City},
		"gsrnamespace": {"6"}, // File: namespace
		"gsrlimit":     {strconv.Itoa(max(limit, imageCandidates))},
	}, showable, limit)
}

// images asks Commons for the files that which selects, and returns the first
// limit of them, best search result first, that keep accepts by name and that
// can be credited.
func (f *ImageFetcher) images(ctx context.Context, poiID uuid.UUID, which url.Values, keep func(file string) bool, limit int) ([]POIImage, error) {
	params := url.Values{
		"action":              {"query"},
		"format":              {"json"},
		"formatversion":       {"1"},
		"prop":                {"imageinfo"},
		"iiprop":              {"url|extmetadata"},
		"iiurlwidth":          {"1024"},
		"iiextmetadatafilter": {"LicenseShortName|Artist|Credit"},
	}
	maps.Copy(params, which)
	var parsed commons.Response
	if err := f.getJSON(ctx, f.commons, params, &parsed); err != nil {
		return nil, err
	}

	pages := slices.Collect(maps.Values(parsed.Query.Pages))
	slices.SortFunc(pages, func(a, b commons.Page) int {
		return cmp.Or(cmp.Compare(a.Index, b.Index), strings.Compare(a.Title, b.Title))
	})
	var out []POIImage
	for _, page := range pages {
		if len(page.ImageInfo) == 0 || !keep(strings.TrimPrefix(page.Title, "File:")) {
			continue
		}
		info := page.ImageInfo[0]

		// No credit, no image: see commons.CreditFor.
		credit, ok := commons.CreditFor(info)
		if !ok || info.URL == "" {
			continue
		}

		out = append(out, POIImage{
			POIID:         poiID,
			URL:           info.URL,
			Source:        "wikimedia",
			Licence:       credit.Licence,
			Attribution:   credit.Author,
			SourcePageURL: credit.SourceURL,
			Position:      len(out),
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// errNoSuchItem means the map links to a Wikidata item that has been deleted.
var errNoSuchItem = errors.New("no such wikidata item")

// busyError is a refusal that a later try may not get.
type busyError struct {
	reason string
	// wait is what the reply asked for; zero when it did not say.
	wait time.Duration
}

func (e *busyError) Error() string { return e.reason }

// getJSON asks one API and decodes its reply, trying again while it is busy.
func (f *ImageFetcher) getJSON(ctx context.Context, endpoint string, params url.Values, out any) error {
	for attempt := 1; ; attempt++ {
		err := f.getOnce(ctx, endpoint, params, out)
		var busy *busyError
		if err == nil || !errors.As(err, &busy) || attempt == wikimediaAttempts {
			return err
		}
		wait := min(max(busy.wait, f.pause*time.Duration(attempt)), wikimediaMaxPause)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (f *ImageFetcher) getOnce(ctx context.Context, endpoint string, params url.Values, out any) error {
	f.limiter.Take()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return fmt.Errorf("build wikimedia request: %w", err)
	}
	req.Header.Set("User-Agent", commons.UserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := f.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("call %s: %w", req.URL.Host, err)
	}
	defer resp.Body.Close()

	// Only the form in seconds; Wikimedia does not send dates.
	seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
	wait := time.Duration(seconds) * time.Second

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return &busyError{reason: fmt.Sprintf("%s returned %d", req.URL.Host, resp.StatusCode), wait: wait}
	default:
		return fmt.Errorf("%s returned %d", req.URL.Host, resp.StatusCode)
	}

	// Bounded like every other external read in this codebase: a surprise
	// gigabyte should fail, not exhaust the batch job's memory.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxWikimediaReply))
	if err != nil {
		return fmt.Errorf("read %s reply: %w", req.URL.Host, err)
	}

	// MediaWiki reports a busy search, a rate limit and similar errors with HTTP
	// 200 and an "error" member. Without this they decode to an empty result and
	// the place is counted as having no picture.
	var apiErr struct {
		Error *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &apiErr) == nil && apiErr.Error != nil {
		reason := fmt.Sprintf("%s api error %q", req.URL.Host, apiErr.Error.Code)
		switch apiErr.Error.Code {
		case "cirrussearch-too-busy-error", "ratelimited", "maxlag", "readonly":
			return &busyError{reason: reason, wait: wait}
		case "no-such-entity":
			return errNoSuchItem
		}
		return errors.New(reason)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode %s reply: %w", req.URL.Host, err)
	}
	return nil
}
