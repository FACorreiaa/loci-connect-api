package cityphoto

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.uber.org/ratelimit"

	"github.com/FACorreiaa/loci-connect-api/pkg/commons"
)

// ErrNoPhoto means this city has no photo we may use, now or on a retry: no
// Wikidata item, no P18, a licence that forbids a blurred derivative, no named
// author, or a source image that is missing, undecodable or too large. The
// pipeline records it as "none". Every other error from this file (timeouts,
// 5xx, 429, a broken body) is transient and is retried.
var ErrNoPhoto = errors.New("no usable city photo")

// ErrPermanent is the brief's name for the same condition.
var ErrPermanent = ErrNoPhoto

const (
	wikidataEndpoint  = "https://www.wikidata.org/w/api.php"
	defaultUploadHost = "upload.wikimedia.org"
	sourceMinInterval = 200 * time.Millisecond
	// maxJSONBytes bounds every API reply, as poi's image fetcher does.
	maxJSONBytes = 4 << 20
	// maxSourceBytes caps the source image. The thumbnail URL keeps real
	// downloads far below this; a bigger body is not something to bake.
	maxSourceBytes = 8 << 20
	thumbWidth     = "1280"
)

// Source finds a city's credited picture on Wikidata and Commons and fetches it.
type Source struct {
	http       *http.Client
	wikidata   string
	commons    string
	uploadHost string
	limiter    ratelimit.Limiter
}

// NewSource builds a Source. A nil client gets a timeout: this runs in a batch
// job where a hung connection would stall the sweep.
func NewSource(client *http.Client) *Source {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &Source{
		http:       client,
		wikidata:   wikidataEndpoint,
		commons:    commons.Endpoint,
		uploadHost: defaultUploadHost,
		limiter:    ratelimit.New(1, ratelimit.Per(sourceMinInterval), ratelimit.WithoutSlack),
	}
}

// WithEndpoints points the Source at stub servers. It also removes the pacing,
// so tests do not sleep on the production rate. uploadHost is a host[:port].
func (s *Source) WithEndpoints(wikidata, commonsURL, uploadHost string) *Source {
	s.wikidata, s.commons, s.uploadHost = wikidata, commonsURL, uploadHost
	s.limiter = ratelimit.NewUnlimited()
	return s
}

// Candidate is a photo we may bake, with the credit to show beside it.
type Candidate struct {
	WikidataID, File, ThumbURL string
	Credit                     commons.Credit
}

// Find walks GeoNames id -> Wikidata item -> P18 -> Commons imageinfo. A
// non-empty knownQID skips the search. It returns ErrNoPhoto when the city has
// no usable photo.
func (s *Source) Find(ctx context.Context, geonamesID int64, knownQID string) (*Candidate, error) {
	qid := strings.TrimSpace(knownQID)
	if qid == "" {
		var err error
		if qid, err = s.searchItem(ctx, geonamesID); err != nil {
			return nil, err
		}
	}
	file, err := s.imageFile(ctx, qid)
	if err != nil {
		return nil, err
	}
	info, err := s.imageInfo(ctx, file)
	if err != nil {
		return nil, err
	}
	credit, ok := commons.NamedCreditFor(info)
	if !ok || !commons.AllowsBlurredDerivative(strings.TrimSpace(credit.Licence)) {
		return nil, fmt.Errorf("%w: licence or credit not acceptable", ErrNoPhoto)
	}
	thumb := info.ThumbURL
	if thumb == "" {
		thumb = info.URL
	}
	if thumb == "" {
		return nil, fmt.Errorf("%w: no image url", ErrNoPhoto)
	}
	return &Candidate{WikidataID: qid, File: file, ThumbURL: thumb, Credit: credit}, nil
}

func (s *Source) searchItem(ctx context.Context, geonamesID int64) (string, error) {
	var out struct {
		Query struct {
			Search []struct {
				Title string `json:"title"`
			} `json:"search"`
		} `json:"query"`
	}
	err := s.getJSON(ctx, s.wikidata, url.Values{
		"action":   {"query"},
		"list":     {"search"},
		"srsearch": {fmt.Sprintf("haswbstatement:P1566=%d", geonamesID)},
		"srlimit":  {"1"},
		"format":   {"json"},
	}, &out)
	if err != nil {
		return "", err
	}
	if len(out.Query.Search) == 0 || out.Query.Search[0].Title == "" {
		return "", fmt.Errorf("%w: no wikidata item", ErrNoPhoto)
	}
	return out.Query.Search[0].Title, nil
}

// imageFile picks the P18 file: preferred rank first, then the first normal,
// never a deprecated one.
func (s *Source) imageFile(ctx context.Context, qid string) (string, error) {
	var out struct {
		Claims struct {
			P18 []struct {
				Rank     string `json:"rank"`
				Mainsnak struct {
					Datavalue struct {
						Value string `json:"value"`
					} `json:"datavalue"`
				} `json:"mainsnak"`
			} `json:"P18"`
		} `json:"claims"`
	}
	err := s.getJSON(ctx, s.wikidata, url.Values{
		"action":   {"wbgetclaims"},
		"entity":   {qid},
		"property": {"P18"},
		"format":   {"json"},
	}, &out)
	if err != nil {
		return "", err
	}
	normal := ""
	for _, c := range out.Claims.P18 {
		v := c.Mainsnak.Datavalue.Value
		if v == "" {
			continue
		}
		switch c.Rank {
		case "preferred":
			return v, nil
		case "normal":
			if normal == "" {
				normal = v
			}
		}
	}
	if normal == "" {
		return "", fmt.Errorf("%w: no P18 image", ErrNoPhoto)
	}
	return normal, nil
}

func (s *Source) imageInfo(ctx context.Context, file string) (commons.ImageInfo, error) {
	var out commons.Response
	err := s.getJSON(ctx, s.commons, url.Values{
		"action":              {"query"},
		"format":              {"json"},
		"formatversion":       {"1"},
		"titles":              {"File:" + file},
		"prop":                {"imageinfo"},
		"iiprop":              {"url|extmetadata"},
		"iiurlwidth":          {thumbWidth},
		"iiextmetadatafilter": {"LicenseShortName|Artist|Credit"},
	}, &out)
	if err != nil {
		return commons.ImageInfo{}, err
	}
	for _, p := range out.Query.Pages {
		if p.MissingKey == nil && len(p.ImageInfo) > 0 {
			return p.ImageInfo[0], nil
		}
	}
	return commons.ImageInfo{}, fmt.Errorf("%w: commons has no such file", ErrNoPhoto)
}

// Download fetches thumbURL, which must be on the upload host: the URL comes
// from a third-party reply, so it is never followed to an arbitrary host. A
// 404, an oversized body or an undecodable image is ErrNoPhoto; other statuses
// are transient.
func (s *Source) Download(ctx context.Context, thumbURL string) (image.Image, error) {
	u, err := url.Parse(thumbURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host != s.uploadHost {
		return nil, fmt.Errorf("%w: image url is not on the upload host", ErrNoPhoto)
	}
	s.limiter.Take()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, thumbURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build image request: %w", err)
	}
	req.Header.Set("User-Agent", commons.UserAgent)
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download city photo: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: image not found", ErrNoPhoto)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download city photo: status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSourceBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read city photo: %w", err)
	}
	if len(body) > maxSourceBytes {
		return nil, fmt.Errorf("%w: image over %d bytes", ErrNoPhoto, maxSourceBytes)
	}
	img, err := Decode(body)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoPhoto, err)
	}
	return img, nil
}

func (s *Source) getJSON(ctx context.Context, base string, params url.Values, out any) error {
	s.limiter.Take()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?"+params.Encode(), nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", commons.UserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return fmt.Errorf("call %s: %w", req.URL.Host, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s returned %d", req.URL.Host, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONBytes)).Decode(out); err != nil {
		return fmt.Errorf("decode %s reply: %w", req.URL.Host, err)
	}
	return nil
}
