package poi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/FACorreiaa/loci-connect-api/pkg/commons"
	"github.com/google/uuid"
	"go.uber.org/ratelimit"
)

// commonsMinInterval paces requests to Commons.
//
// The backfill is the only caller and it is not in a hurry — it runs nightly
// against places nobody is waiting on. One request every 200ms is well inside
// what Wikimedia asks of an unauthenticated client, and being a good guest of a
// donated service costs nothing here.
const commonsMinInterval = 200 * time.Millisecond

// ImageFetcher finds pictures for places on Wikimedia Commons.
type ImageFetcher struct {
	httpClient *http.Client
	endpoint   string
	limiter    ratelimit.Limiter
}

// NewImageFetcher builds a fetcher. A nil client gets one with a timeout: this
// runs in a batch job where a hung connection would stall the whole sweep.
func NewImageFetcher(client *http.Client) *ImageFetcher {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &ImageFetcher{
		httpClient: client,
		endpoint:   commons.Endpoint,
		limiter:    ratelimit.New(1, ratelimit.Per(commonsMinInterval), ratelimit.WithoutSlack),
	}
}

// WithEndpoint points the fetcher at another base URL. The test seam, matching
// telegram.Client.WithBaseURL — an instance field rather than a package global,
// so tests cannot leak into each other.
func (f *ImageFetcher) WithEndpoint(endpoint string) *ImageFetcher {
	f.endpoint = endpoint
	return f
}

// FetchForPOI returns pictures for one place, or nothing.
//
// Nothing is an ordinary outcome, not a failure: Commons covers landmarks,
// museums and monuments well and restaurants and bars barely at all. A place
// without a picture renders without one.
//
// The search is name and city together, and a place with no city is not searched
// for: "Castelo de São Jorge" alone finds Elmina Castle in Ghana, and no picture
// is better than the wrong one.
//
// limit caps how many images are returned for a single place.
func (f *ImageFetcher) FetchForPOI(ctx context.Context, poiID uuid.UUID, name, cityName string, limit int) ([]POIImage, error) {
	if limit <= 0 {
		limit = 1
	}
	name, cityName = strings.TrimSpace(name), strings.TrimSpace(cityName)
	if name == "" || cityName == "" {
		return nil, nil
	}
	query := name + " " + cityName

	f.limiter.Take()

	params := url.Values{
		"action":              {"query"},
		"format":              {"json"},
		"formatversion":       {"1"},
		"generator":           {"search"},
		"gsrsearch":           {"filetype:bitmap " + query},
		"gsrnamespace":        {"6"}, // File: namespace
		"gsrlimit":            {fmt.Sprint(limit)},
		"prop":                {"imageinfo"},
		"iiprop":              {"url|extmetadata"},
		"iiurlwidth":          {"1024"},
		"iiextmetadatafilter": {"LicenseShortName|Artist|Credit"},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("build commons request: %w", err)
	}
	req.Header.Set("User-Agent", commons.UserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := f.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call commons: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("commons returned %d", resp.StatusCode)
	}

	// Bounded like every other external read in this codebase: a surprise
	// gigabyte should fail, not exhaust the batch job's memory.
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read commons response: %w", err)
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
		return nil, fmt.Errorf("commons api error %q", apiErr.Error.Code)
	}

	var parsed commons.Response
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode commons response: %w", err)
	}

	var out []POIImage
	position := 0
	for _, page := range parsed.Query.Pages {
		if len(page.ImageInfo) == 0 {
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
			Position:      position,
		})
		position++
		if len(out) >= limit {
			break
		}
	}

	return out, nil
}
