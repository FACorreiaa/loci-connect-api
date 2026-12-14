package cityphoto

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FACorreiaa/loci-connect-api/pkg/commons"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type stub struct {
	*httptest.Server
	searchCalls, uaBad atomic.Int32
	search, claims     string
	licence            string
	wikidataStatus     int
	imageStatus        int
	imageBody          []byte
	imageCalls         atomic.Int32
}

func newStub(t *testing.T) *stub {
	t.Helper()
	st := &stub{
		search: fixture(t, "wikidata_search.json"), claims: fixture(t, "wikidata_claims.json"),
		licence: "CC BY-SA 4.0", imageStatus: 200,
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	st.imageBody = pngBuf.Bytes()
	st.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != commons.UserAgent {
			st.uaBad.Add(1)
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/thumb/"):
			st.imageCalls.Add(1)
			w.WriteHeader(st.imageStatus)
			_, _ = w.Write(st.imageBody)
		case r.URL.Path == "/commons":
			body := strings.NewReplacer("__UPLOAD__", st.URL, "__LICENCE__", st.licence).Replace(fixture(t, "commons_imageinfo.json"))
			_, _ = w.Write([]byte(body))
		case r.URL.Path == "/wikidata":
			if st.wikidataStatus != 0 {
				w.WriteHeader(st.wikidataStatus)
				return
			}
			if r.URL.Query().Get("list") == "search" {
				st.searchCalls.Add(1)
				_, _ = w.Write([]byte(st.search))
				return
			}
			_, _ = w.Write([]byte(st.claims))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(st.Close)
	return st
}

func (st *stub) source() *Source {
	return NewSource(st.Client()).WithEndpoints(st.URL+"/wikidata", st.URL+"/commons", strings.TrimPrefix(st.URL, "http://"))
}

func TestSourceFindLisbon(t *testing.T) {
	st := newStub(t)
	c, err := st.source().Find(context.Background(), 2267057, "")
	if err != nil {
		t.Fatal(err)
	}
	want := Candidate{
		WikidataID: "Q597", File: "Lisbon_view.jpg", ThumbURL: st.URL + "/thumb/Lisbon_view.jpg",
		Credit: commons.Credit{Author: "Jane Doe", Licence: "CC BY-SA 4.0", SourceURL: "https://commons.wikimedia.org/wiki/File:Lisbon_view.jpg"},
	}
	if *c != want {
		t.Fatalf("got %+v want %+v", *c, want)
	}
	if st.uaBad.Load() != 0 {
		t.Error("a request lacked commons.UserAgent")
	}
}

func TestSourceFindKnownQIDSkipsSearch(t *testing.T) {
	st := newStub(t)
	if _, err := st.source().Find(context.Background(), 2267057, "Q597"); err != nil {
		t.Fatal(err)
	}
	if st.searchCalls.Load() != 0 {
		t.Error("search endpoint was called")
	}
}

func TestSourceFindNoPhoto(t *testing.T) {
	cases := map[string]func(*stub){
		"licence":      func(s *stub) { s.licence = "CC BY-NC-SA 4.0" },
		"no P18":       func(s *stub) { s.claims = `{"claims":{}}` },
		"search empty": func(s *stub) { s.search = `{"query":{"search":[]}}` },
		"deprecated only": func(s *stub) {
			s.claims = `{"claims":{"P18":[{"rank":"deprecated","mainsnak":{"datavalue":{"value":"X.jpg"}}}]}}`
		},
	}
	for name, mod := range cases {
		t.Run(name, func(t *testing.T) {
			st := newStub(t)
			mod(st)
			c, err := st.source().Find(context.Background(), 1, "")
			if !errors.Is(err, ErrNoPhoto) || c != nil {
				t.Fatalf("got %v, %v", c, err)
			}
		})
	}
}

func TestSourceFindPreferredRank(t *testing.T) {
	st := newStub(t)
	st.claims = `{"claims":{"P18":[
{"rank":"normal","mainsnak":{"datavalue":{"value":"First.jpg"}}},
{"rank":"preferred","mainsnak":{"datavalue":{"value":"Best.jpg"}}}]}}`
	c, err := st.source().Find(context.Background(), 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if c.File != "Best.jpg" {
		t.Fatalf("file %q", c.File)
	}
}

func TestSourceFindWikidata503IsTransient(t *testing.T) {
	st := newStub(t)
	st.wikidataStatus = http.StatusServiceUnavailable
	_, err := st.source().Find(context.Background(), 1, "")
	if err == nil || errors.Is(err, ErrPermanent) {
		t.Fatalf("want a transient error, got %v", err)
	}
}

func TestSourceDownload(t *testing.T) {
	st := newStub(t)
	s := st.source()
	img, err := s.Download(context.Background(), st.URL+"/thumb/a.png")
	if err != nil || img.Bounds().Dx() != 8 {
		t.Fatalf("got %v, %v", img, err)
	}

	before := st.imageCalls.Load()
	if _, err := s.Download(context.Background(), "http://127.0.0.1:1/thumb/a.png"); !errors.Is(err, ErrPermanent) {
		t.Fatalf("other host: %v", err)
	}
	if st.imageCalls.Load() != before {
		t.Error("request made for a foreign host")
	}

	st.imageStatus = http.StatusNotFound
	if _, err := s.Download(context.Background(), st.URL+"/thumb/a.png"); !errors.Is(err, ErrPermanent) {
		t.Fatalf("404: %v", err)
	}

	st.imageStatus = http.StatusBadGateway
	if _, err := s.Download(context.Background(), st.URL+"/thumb/a.png"); err == nil || errors.Is(err, ErrPermanent) {
		t.Fatalf("502 must be transient: %v", err)
	}

	st.imageStatus = 200
	st.imageBody = bytes.Repeat([]byte{0}, 9<<20)
	if _, err := s.Download(context.Background(), st.URL+"/thumb/a.png"); !errors.Is(err, ErrNoPhoto) {
		t.Fatalf("9 MB: %v", err)
	}
	st.imageBody = []byte("not an image")
	if _, err := s.Download(context.Background(), st.URL+"/thumb/a.png"); !errors.Is(err, ErrNoPhoto) {
		t.Fatalf("garbage: %v", err)
	}
}
