package poi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FACorreiaa/loci-connect-api/pkg/commons"
	"github.com/google/uuid"
)

// commonsReply builds the shape the Commons API actually returns, so the test
// exercises the decoder rather than a convenient invention.
func commonsReply(t *testing.T, licence, artist, credit string) string {
	t.Helper()
	payload := map[string]any{
		"query": map[string]any{
			"pages": map[string]any{
				"12345": map[string]any{
					"title": "File:Cabo Girao.jpg",
					"imageinfo": []any{map[string]any{
						"url":            "https://upload.wikimedia.org/cabo-girao.jpg",
						"descriptionurl": "https://commons.wikimedia.org/wiki/File:Cabo_Girao.jpg",
						"extmetadata": map[string]any{
							"LicenseShortName": map[string]any{"value": licence},
							"Artist":           map[string]any{"value": artist},
							"Credit":           map[string]any{"value": credit},
						},
					}},
				},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal reply: %v", err)
	}
	return string(raw)
}

// place is one to look up, standing in Lisbon.
func place(name, city string) ImageCheck {
	return ImageCheck{POIID: uuid.New(), Name: name, City: city, Latitude: 38.7139, Longitude: -9.1335}
}

// fetcherAgainst answers every Commons request with body. Its Wikidata knows no
// place, so what is tested is the Commons search.
func fetcherAgainst(body string, status int) (*ImageFetcher, *httptest.Server, *[]*http.Request) {
	var seen []*http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "wikidata.test" {
			return reply(http.StatusOK, `{"search":[]}`), nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	return NewImageFetcher(client).WithEndpoints(server.URL, "http://wikidata.test"), server, &seen
}

func TestFetchForPOIReturnsTheImageWithItsCredit(t *testing.T) {
	body := commonsReply(t, "CC BY-SA 4.0", `<a href="/wiki/User:Someone">Someone</a>`, "own work")
	fetcher, server, _ := fetcherAgainst(body, http.StatusOK)
	defer server.Close()

	asked := place("Cabo Girão", "Madeira")
	lookup, err := fetcher.FetchForPOI(context.Background(), asked, 1)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	got := lookup.Images
	if len(got) != 1 || lookup.Via != ImageViaSearch {
		t.Fatalf("expected one image from the search, got %+v", lookup)
	}

	img := got[0]
	if img.POIID != asked.POIID {
		t.Errorf("image is attached to the wrong place: %v", img.POIID)
	}
	if img.URL != "https://upload.wikimedia.org/cabo-girao.jpg" {
		t.Errorf("url: %q", img.URL)
	}
	if img.Licence != "CC BY-SA 4.0" {
		t.Errorf("licence: %q", img.Licence)
	}
	// The markup must not survive into a credit line a person reads.
	if img.Attribution != "Someone" {
		t.Errorf("attribution should be the text, not the markup: %q", img.Attribution)
	}
	if img.Source != "wikimedia" {
		t.Errorf("source: %q", img.Source)
	}
}

// The licence requires naming the author. An image we cannot credit must not be
// stored, because storing it only moves the breach to whatever displays it.
func TestFetchForPOISkipsAnImageItCannotCredit(t *testing.T) {
	for _, tc := range []struct {
		name            string
		licence, artist string
		credit          string
	}{
		{name: "no licence", licence: "", artist: "Someone", credit: "own work"},
		{name: "no author at all", licence: "CC BY-SA 4.0", artist: "", credit: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetcher, server, _ := fetcherAgainst(commonsReply(t, tc.licence, tc.artist, tc.credit), http.StatusOK)
			defer server.Close()

			got, err := fetcher.FetchForPOI(context.Background(), place("Somewhere", "Madeira"), 1)
			if err != nil {
				t.Fatalf("fetch: %v", err)
			}
			if len(got.Images) != 0 {
				t.Errorf("an uncreditable image was kept: %+v", got)
			}
		})
	}
}

// Credit is the fallback when Artist is absent — Commons populates one or the
// other depending on how the file was uploaded.
func TestFetchForPOIFallsBackToCredit(t *testing.T) {
	fetcher, server, _ := fetcherAgainst(commonsReply(t, "CC BY 2.0", "", "Photo by Someone Else"), http.StatusOK)
	defer server.Close()

	got, err := fetcher.FetchForPOI(context.Background(), place("Somewhere", "Madeira"), 1)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(got.Images) != 1 || got.Images[0].Attribution != "Photo by Someone Else" {
		t.Errorf("credit was not used as the attribution: %+v", got)
	}
}

// Wikimedia blocks clients that do not identify themselves, so the header is a
// requirement rather than a courtesy.
func TestFetchForPOIIdentifiesItselfToWikimedia(t *testing.T) {
	fetcher, server, seen := fetcherAgainst(commonsReply(t, "CC BY-SA 4.0", "Someone", ""), http.StatusOK)
	defer server.Close()

	if _, err := fetcher.FetchForPOI(context.Background(), place("Cabo Girão", "Madeira"), 1); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(*seen) != 1 {
		t.Fatalf("expected one request, got %d", len(*seen))
	}
	req := (*seen)[0]
	if ua := req.Header.Get("User-Agent"); ua != commons.UserAgent {
		t.Errorf("User-Agent: %q", ua)
	}
	if q := req.URL.Query().Get("gsrsearch"); q != "filetype:bitmap Cabo Girão Madeira" {
		t.Errorf("the city should narrow the search: %q", q)
	}
}

// A place with no name cannot be searched for, and must not produce a request.
func TestFetchForPOIWithoutANameAsksNothing(t *testing.T) {
	fetcher, server, seen := fetcherAgainst("{}", http.StatusOK)
	defer server.Close()

	got, err := fetcher.FetchForPOI(context.Background(), place("   ", "Madeira"), 1)
	if err != nil || got.Images != nil {
		t.Errorf("expected nothing: %+v, %v", got, err)
	}
	if len(*seen) != 0 {
		t.Errorf("a nameless place should not reach Commons")
	}
}

func TestFetchForPOISurfacesAnUnhappyCommons(t *testing.T) {
	fetcher, server, _ := fetcherAgainst("upstream is unwell", http.StatusServiceUnavailable)
	defer server.Close()

	if _, err := fetcher.FetchForPOI(context.Background(), place("Cabo Girão", "Madeira"), 1); err == nil {
		t.Error("a 503 should be reported, not silently treated as no images")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

// MediaWiki reports "too busy", rate limits and read-only mode with HTTP 200 and
// an error member. Read as an empty result, that says the place has no picture.
func TestFetchForPOISurfacesAnErrorSentWithStatusOK(t *testing.T) {
	body := `{"error":{"code":"cirrussearch-too-busy-error","info":"Search is currently too busy."}}`
	fetcher, server, _ := fetcherAgainst(body, http.StatusOK)
	defer server.Close()

	_, err := fetcher.FetchForPOI(t.Context(), place("Cabo Girão", "Madeira"), 1)
	if err == nil || !strings.Contains(err.Error(), "cirrussearch-too-busy-error") {
		t.Fatalf("expected the API error to surface, got %v", err)
	}
}

// A name alone finds the most famous place that shares it, anywhere.
func TestFetchForPOIWithoutACityAsksNothing(t *testing.T) {
	fetcher, server, seen := fetcherAgainst(commonsReply(t, "CC0", "Someone", ""), http.StatusOK)
	defer server.Close()

	got, err := fetcher.FetchForPOI(t.Context(), place("Castelo de São Jorge", "  "), 1)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(got.Images) != 0 || len(*seen) != 0 {
		t.Fatalf("expected no search and no image, got %d requests and %d images", len(*seen), len(got.Images))
	}
}

func TestFetchForPOISearchesWithTheCity(t *testing.T) {
	fetcher, server, seen := fetcherAgainst(commonsReply(t, "CC0", "Someone", ""), http.StatusOK)
	defer server.Close()

	if _, err := fetcher.FetchForPOI(t.Context(), place("Castelo de São Jorge", "Lisbon"), 1); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got := (*seen)[0].URL.Query().Get("gsrsearch"); got != "filetype:bitmap Castelo de São Jorge Lisbon" {
		t.Errorf("search: %q", got)
	}
}

// The gap runs from the start of one request to the start of the next, so a
// slow reply counts towards it and earlier idle time earns no burst.
func TestFetchForPOIKeepsTheGapBetweenRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		var starts []time.Duration
		replies := []time.Duration{0, 150 * time.Millisecond, time.Second, 0}
		fetcher := NewImageFetcher(&http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			starts = append(starts, time.Since(began))
			time.Sleep(replies[len(starts)-1])
			return reply(http.StatusOK, `{}`), nil
		})})
		for range 2 { // each asks Wikidata, then Commons
			if _, err := fetcher.FetchForPOI(t.Context(), place("Belém Tower", "Lisbon"), 1); err != nil {
				t.Fatalf("FetchForPOI: %v", err)
			}
		}
		want := []time.Duration{0, 400 * time.Millisecond, 800 * time.Millisecond, 1800 * time.Millisecond}
		if !slices.Equal(starts, want) {
			t.Errorf("requests started at %v, want %v", starts, want)
		}
	})
}
