package poi

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// fakeWikimedia answers the way the live APIs did on 2026-12-23.
type fakeWikimedia struct {
	hits  []string          // "Q1=name it matched", in search order
	items map[string]string // id to its claims
	// files are what the item's category lists; uncredited names no author.
	files      []string
	uncredited string
	// failWith answers a request before anything else does; "" lets it through.
	failWith func(q url.Values) string
	asked    []string
}

func claims(lat, lon float64, file string) string {
	return fmt.Sprintf(`{"P625":[{"rank":"normal","mainsnak":{"datavalue":{"value":{"latitude":%f,"longitude":%f}}}}],`+
		`"P18":[{"rank":"normal","mainsnak":{"datavalue":{"value":%q}}}]}`, lat, lon, file)
}

func (w *fakeWikimedia) RoundTrip(r *http.Request) (*http.Response, error) {
	q := r.URL.Query()
	step := q.Get("action")
	switch {
	case q.Get("titles") != "":
		step = q.Get("titles")
	case q.Get("generator") == "search":
		step = "commons search"
	case q.Get("generator") == "categorymembers":
		step = q.Get("gcmtitle")
	}
	w.asked = append(w.asked, step)
	if w.failWith != nil {
		if body := w.failWith(q); body != "" {
			return reply(http.StatusOK, body), nil
		}
	}
	file := func(titles ...string) string {
		var pages []string
		for i, title := range titles {
			author := "Someone"
			if title == w.uncredited {
				author = ""
			}
			pages = append(pages, fmt.Sprintf(`"%d":{"title":%q,"index":%d,"imageinfo":[{"url":%q,"extmetadata":{`+
				`"LicenseShortName":{"value":"CC0"},"Artist":{"value":%q}}}]}`, 900-i, title, i+1, title, author))
		}
		return `{"query":{"pages":{` + strings.Join(pages, ",") + `}}}`
	}
	switch step {
	case "wbsearchentities":
		var hits []string
		for _, h := range w.hits {
			id, name, _ := strings.Cut(h, "=")
			hits = append(hits, fmt.Sprintf(`{"id":%q,"match":{"text":%q}}`, id, name))
		}
		return reply(http.StatusOK, `{"search":[`+strings.Join(hits, ",")+`]}`), nil
	case "wbgetentities":
		var items []string
		for id := range strings.SplitSeq(q.Get("ids"), "|") {
			c, ok := w.items[id]
			if !ok {
				return reply(http.StatusOK, `{"error":{"code":"no-such-entity"}}`), nil
			}
			items = append(items, fmt.Sprintf(`%q:{"id":%q,"claims":%s}`, id, id, c))
		}
		return reply(http.StatusOK, `{"entities":{`+strings.Join(items, ",")+`}}`), nil
	case "commons search":
		return reply(http.StatusOK, file("File:from search.jpg", "File:second best.jpg")), nil
	case "Category:Castelo de São Jorge":
		return reply(http.StatusOK, file(w.files...)), nil
	default:
		return reply(http.StatusOK, file(step)), nil
	}
}

func (w *fakeWikimedia) fetcher() *ImageFetcher {
	return NewImageFetcher(&http.Client{Transport: w}).WithEndpoints("http://commons.test", "http://wikidata.test")
}

func TestFetchForPOIPrefersWikidata(t *testing.T) {
	const castle = "Castelo de São Jorge"
	const category = `{"P373":[{"rank":"normal","mainsnak":{"datavalue":{"value":"` + castle + `"}}}],`
	lisbon, ghana := claims(38.714, -9.133, "Lisbon.jpg"), claims(5.083, -1.348, "Elmina.jpg")

	for _, tc := range []struct {
		name     string
		mapItem  string
		wiki     fakeWikimedia
		file, by string
	}{
		{
			name: "the namesake in Ghana is passed over, even when it comes first",
			wiki: fakeWikimedia{hits: []string{"Q2=" + castle, "Q1=" + castle}, items: map[string]string{"Q1": lisbon, "Q2": ghana}},
			file: "File:Lisbon.jpg", by: ImageViaName,
		},
		{
			name: "accents and case do not matter",
			wiki: fakeWikimedia{hits: []string{"Q1=castelo de Sao Jorge"}, items: map[string]string{"Q1": lisbon}},
			file: "File:Lisbon.jpg", by: ImageViaName,
		},
		{
			name: "a longer name is another place",
			wiki: fakeWikimedia{hits: []string{"Q1=" + castle + " Museum"}, items: map[string]string{"Q1": lisbon}},
			file: "File:from search.jpg", by: ImageViaSearch,
		},
		{
			name: "only a namesake far away",
			wiki: fakeWikimedia{hits: []string{"Q2=" + castle}, items: map[string]string{"Q2": ghana}},
			file: "File:from search.jpg", by: ImageViaSearch,
		},
		{
			name: "an item without a position could be anywhere",
			wiki: fakeWikimedia{hits: []string{"Q1=" + castle}, items: map[string]string{"Q1": `{"P18":[{"rank":"normal","mainsnak":{"datavalue":{"value":"Painting.jpg"}}}]}`}},
			file: "File:from search.jpg", by: ImageViaSearch,
		},
		{
			name: "the next namesake when the first has no picture a phone shows",
			wiki: fakeWikimedia{hits: []string{"Q1=" + castle, "Q3=" + castle}, items: map[string]string{"Q1": claims(38.714, -9.133, "Plan.svg"), "Q3": lisbon}},
			file: "File:Lisbon.jpg", by: ImageViaName,
		},
		{
			name: "the picture names no author, so its category stands in",
			wiki: fakeWikimedia{
				hits: []string{"Q1=" + castle}, items: map[string]string{"Q1": category + lisbon[1:]}, uncredited: "File:Lisbon.jpg",
				files: []string{"File:Castelo de São Jorge.svg", "File:Castelo De São Jorge (1).jpeg", "File:A tree!.jpg"},
			},
			file: "File:Castelo De São Jorge (1).jpeg", by: ImageViaName,
		},
		{
			name: "nothing in the category is named after the place",
			wiki: fakeWikimedia{
				hits: []string{"Q1=" + castle}, items: map[string]string{"Q1": category + lisbon[1:]}, uncredited: "File:Lisbon.jpg",
				files: []string{"File:A tree!.jpg"},
			},
			file: "File:from search.jpg", by: ImageViaSearch,
		},
		{
			name: "the best search result names no author",
			wiki: fakeWikimedia{uncredited: "File:from search.jpg"},
			file: "File:second best.jpg", by: ImageViaSearch,
		},
		{
			name: "the map's item needs no search", mapItem: "Q1",
			wiki: fakeWikimedia{items: map[string]string{"Q1": lisbon}},
			file: "File:Lisbon.jpg", by: ImageViaMap,
		},
		{
			name: "the map's item was deleted", mapItem: "Q9",
			wiki: fakeWikimedia{hits: []string{"Q1=" + castle}, items: map[string]string{"Q1": lisbon}},
			file: "File:Lisbon.jpg", by: ImageViaName,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := place(castle, "Lisbon")
			asked.WikidataID = tc.mapItem
			got, err := tc.wiki.fetcher().FetchForPOI(t.Context(), asked, 1)
			if err != nil {
				t.Fatalf("fetch: %v", err)
			}
			if len(got.Images) != 1 || got.Images[0].URL != tc.file || got.Via != tc.by {
				t.Fatalf("got %+v, want %s by %s", got, tc.file, tc.by)
			}
			if img := got.Images[0]; img.POIID != asked.POIID || img.Source != "wikimedia" || img.Attribution != "Someone" {
				t.Errorf("image: %+v", img)
			}
			if tc.mapItem == "Q1" && len(tc.wiki.asked) != 2 {
				t.Errorf("asked %v, want the item and its file only", tc.wiki.asked)
			}
		})
	}
}

const tooBusy = `{"error":{"code":"cirrussearch-too-busy-error"}}`

func TestFetchForPOITriesABusyWikimediaAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		searches := 0
		wiki := fakeWikimedia{failWith: func(q url.Values) string {
			if q.Get("generator") != "search" {
				return ""
			}
			if searches++; searches < wikimediaAttempts {
				return tooBusy
			}
			return ""
		}}
		began := time.Now()
		got, err := NewImageFetcher(&http.Client{Transport: &wiki}).FetchForPOI(t.Context(), place("Livraria Lello", "Porto"), 1)
		if err != nil || got.Via != ImageViaSearch {
			t.Fatalf("got %+v, %v", got, err)
		}
		// One pace gap before the search, then pauses of 5, 10 and 15 seconds.
		if waited := time.Since(began); waited != 30*time.Second+wikimediaMinInterval {
			t.Errorf("waited %v", waited)
		}
	})
}

// Settling for the search would store the less certain photo for good.
func TestFetchForPOIDoesNotSearchWhenWikidataStaysBusy(t *testing.T) {
	wiki := fakeWikimedia{failWith: func(url.Values) string { return tooBusy }}
	if _, err := wiki.fetcher().FetchForPOI(t.Context(), place("Livraria Lello", "Porto"), 1); err == nil {
		t.Fatal("expected the look-up to fail")
	}
	if len(wiki.asked) != wikimediaAttempts || wiki.asked[wikimediaAttempts-1] != "wbsearchentities" {
		t.Errorf("asked %v", wiki.asked)
	}
}

func TestFetchForPOIWaitsAsLongAsWikimediaAsks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		fetcher := NewImageFetcher(&http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			calls++
			r := reply(http.StatusOK, `{}`)
			if calls == 1 {
				r = reply(http.StatusTooManyRequests, "")
				r.Header.Set("Retry-After", "42")
			}
			return r, nil
		})})
		began := time.Now()
		if _, err := fetcher.FetchForPOI(t.Context(), place("Livraria Lello", "Porto"), 1); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(began); waited != 42*time.Second+wikimediaMinInterval {
			t.Errorf("waited %v", waited)
		}
	})
}
