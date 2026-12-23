package main

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/poi"
)

type fakeImageStore struct {
	recorded map[uuid.UUID]poi.ImageCheckOutcome
	saveErr  error
}

func (s *fakeImageStore) RecordImageCheck(_ context.Context, id uuid.UUID, o poi.ImageCheckOutcome, _ []poi.POIImage) error {
	if s.saveErr != nil && o == poi.ImageCheckFound {
		return s.saveErr
	}
	s.recorded[id] = o
	return nil
}

type fakeImageSearch struct {
	answer func(name string) ([]poi.POIImage, error)
	asked  []string
}

func (f *fakeImageSearch) FetchForPOI(_ context.Context, place poi.ImageCheck, _ int) (poi.ImageLookup, error) {
	f.asked = append(f.asked, place.Name+", "+place.City)
	images, err := f.answer(place.Name)
	return poi.ImageLookup{Images: images, Via: poi.ImageViaSearch}, err
}

func check(name string, hasImage bool) poi.ImageCheck {
	return poi.ImageCheck{POIID: uuid.New(), Name: name, City: "Lisbon", HasImage: hasImage}
}

func TestCheckPOIImagesRecordsEveryOutcome(t *testing.T) {
	due := []poi.ImageCheck{check("found", true), check("none", false), check("kept", true), check("busy", false)}
	search := &fakeImageSearch{answer: func(name string) ([]poi.POIImage, error) {
		switch name {
		case "found":
			return []poi.POIImage{{URL: "https://img.example/x.jpg"}}, nil
		case "busy":
			return nil, errors.New("commons is busy")
		}
		return nil, nil
	}}
	store := &fakeImageStore{recorded: map[uuid.UUID]poi.ImageCheckOutcome{}}

	got := checkPOIImages(t.Context(), store, search, due, slog.New(slog.DiscardHandler))

	if want := (imageCounts{found: 1, viaSearch: 1, missing: 1, unconfirmed: 1, failed: 1}); got != want {
		t.Errorf("counts: %+v, want %+v", got, want)
	}
	want := []poi.ImageCheckOutcome{poi.ImageCheckFound, poi.ImageCheckNone, poi.ImageCheckNone, poi.ImageCheckFailed}
	for i, d := range due {
		if store.recorded[d.POIID] != want[i] {
			t.Errorf("%s: recorded %q, want %q", d.Name, store.recorded[d.POIID], want[i])
		}
	}
	if search.asked[0] != "found, Lisbon" {
		t.Errorf("asked %q", search.asked[0])
	}
}

// Commons refuses searches at random for minutes at a time. Giving up after a few
// in a row ended the run of 23 December ten places in.
func TestCheckPOIImagesGoesOnAfterManyFailures(t *testing.T) {
	var due []poi.ImageCheck
	for range 20 {
		due = append(due, check("busy", false))
	}
	due = append(due, check("found", true))
	search := &fakeImageSearch{answer: func(name string) ([]poi.POIImage, error) {
		if name == "busy" {
			return nil, errors.New("commons is busy")
		}
		return []poi.POIImage{{URL: "https://img.example/x.jpg"}}, nil
	}}
	store := &fakeImageStore{recorded: map[uuid.UUID]poi.ImageCheckOutcome{}}

	got := checkPOIImages(t.Context(), store, search, due, slog.New(slog.DiscardHandler))
	if got.failed != 20 || got.found != 1 {
		t.Errorf("counts: %+v, want 20 failed and 1 found", got)
	}
}

// The re-rank waits behind the photos, so a slow night has to end.
func TestCheckPOIImagesStopsWhenTimeIsUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		due := make([]poi.ImageCheck, 10)
		for i := range due {
			due[i] = check("slow", false)
		}
		search := &fakeImageSearch{answer: func(string) ([]poi.POIImage, error) {
			time.Sleep(imageBackfillBudget / 3)
			return nil, nil
		}}
		store := &fakeImageStore{recorded: map[uuid.UUID]poi.ImageCheckOutcome{}}

		got := checkPOIImages(t.Context(), store, search, due, slog.New(slog.DiscardHandler))
		if len(search.asked) != 3 || got.seen() != 3 || len(store.recorded) != 3 {
			t.Errorf("asked %d, seen %d, recorded %d, want 3 of each", len(search.asked), got.seen(), len(store.recorded))
		}
	})
}

// A job told to stop has not learned anything about the place it was on.
func TestCheckPOIImagesRecordsNothingAfterAShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	search := &fakeImageSearch{answer: func(string) ([]poi.POIImage, error) {
		cancel()
		return nil, context.Canceled
	}}
	store := &fakeImageStore{recorded: map[uuid.UUID]poi.ImageCheckOutcome{}}

	got := checkPOIImages(ctx, store, search, []poi.ImageCheck{check("a", false), check("b", false)}, slog.New(slog.DiscardHandler))
	if len(store.recorded) != 0 || len(search.asked) != 1 || got != (imageCounts{}) {
		t.Errorf("recorded %d, asked %d, counts %+v", len(store.recorded), len(search.asked), got)
	}
}

func TestCheckPOIImagesCountsAPhotoItCouldNotSave(t *testing.T) {
	due := []poi.ImageCheck{check("found", false)}
	search := &fakeImageSearch{answer: func(string) ([]poi.POIImage, error) { return []poi.POIImage{{URL: "x"}}, nil }}
	store := &fakeImageStore{recorded: map[uuid.UUID]poi.ImageCheckOutcome{}, saveErr: errors.New("db away")}

	if got := checkPOIImages(t.Context(), store, search, due, slog.New(slog.DiscardHandler)); got != (imageCounts{failed: 1}) {
		t.Errorf("counts: %+v", got)
	}
	if store.recorded[due[0].POIID] != poi.ImageCheckFailed {
		t.Errorf("recorded %q, want failed", store.recorded[due[0].POIID])
	}
}
