package cityphoto

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/pkg/commons"
)

var pipelineNow = time.Date(2026, 12, 14, 3, 0, 0, 0, time.UTC)

type readyCall struct {
	photo      Photo
	key, qid   string
	commonsFle string
}

type fakeQueue struct {
	due               []Due
	ready             []readyCall
	none              []time.Time
	qids              []string
	failOn            error
	readyErr, noneErr error
}

func (q *fakeQueue) ClaimDue(context.Context, time.Time, int, time.Duration) ([]Due, error) {
	return q.due, q.failOn
}

func (q *fakeQueue) MarkReady(_ context.Context, _ uuid.UUID, p Photo, key, qid, file string) error {
	q.ready = append(q.ready, readyCall{p, key, qid, file})
	return q.readyErr
}

func (q *fakeQueue) MarkNone(_ context.Context, _ uuid.UUID, at time.Time) error {
	q.none = append(q.none, at)
	return q.noneErr
}

func (q *fakeQueue) SetCityWikidataID(_ context.Context, _ uuid.UUID, qid string) error {
	q.qids = append(q.qids, qid)
	return nil
}

type fakeFinder struct {
	cand    *Candidate
	findErr error
	dlErr   error
	onDl    func()
}

func (f *fakeFinder) Find(context.Context, int64, string) (*Candidate, error) {
	return f.cand, f.findErr
}

func (f *fakeFinder) Download(context.Context, string) (image.Image, error) {
	if f.onDl != nil {
		f.onDl()
	}
	if f.dlErr != nil {
		return nil, f.dlErr
	}
	return noiseImage(640, 480, 1), nil
}

type putCall struct{ key, contentType, cacheControl string }

type fakePutter struct {
	calls []putCall
	err   error
}

func (p *fakePutter) Put(_ context.Context, key, contentType, cacheControl string, _ []byte) error {
	p.calls = append(p.calls, putCall{key, contentType, cacheControl})
	return p.err
}

func lisbon() *Candidate {
	return &Candidate{
		WikidataID: "Q597", File: "Lisbon.jpg", ThumbURL: "https://upload.example.test/l.jpg",
		Credit: commons.Credit{Author: "Jane Doe", Licence: "CC BY-SA 4.0", SourceURL: "https://commons.example.test/Lisbon.jpg"},
	}
}

func newTestPipeline(q *fakeQueue, f *fakeFinder, p *fakePutter, base string) *Pipeline {
	pl := NewPipeline(q, f, p, base, slog.New(slog.NewTextHandler(io.Discard, nil)))
	pl.now = func() time.Time { return pipelineNow }
	return pl
}

func TestRunBatchLisbonReady(t *testing.T) {
	q := &fakeQueue{due: []Due{{CityID: uuid.New(), GeoNamesID: 2267057, Attempts: 1}}}
	put := &fakePutter{}
	stats, err := newTestPipeline(q, &fakeFinder{cand: lisbon()}, put, "https://media.example.test/loci-media").RunBatch(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if stats != (BatchStats{Claimed: 1, Ready: 1}) {
		t.Fatalf("stats = %+v", stats)
	}
	if len(put.calls) != 1 {
		t.Fatalf("puts = %d", len(put.calls))
	}
	c := put.calls[0]
	if !strings.HasPrefix(c.key, "public/city-hero/") || !strings.HasSuffix(c.key, ".jpg") {
		t.Errorf("key = %q", c.key)
	}
	if c.contentType != "image/jpeg" || c.cacheControl != cacheControl {
		t.Errorf("headers = %q / %q", c.contentType, c.cacheControl)
	}
	if len(q.ready) != 1 {
		t.Fatalf("ready = %d", len(q.ready))
	}
	r := q.ready[0]
	if r.key != c.key {
		t.Errorf("object key %q != uploaded %q", r.key, c.key)
	}
	if want := "https://media.example.test/loci-media/" + c.key; r.photo.URL != want {
		t.Errorf("url = %q, want %q", r.photo.URL, want)
	}
	p := r.photo
	if p.Author != "Jane Doe" || p.Licence != "CC BY-SA 4.0" || p.Width != 640 || p.Height != 480 ||
		p.SourceURL != "https://commons.example.test/Lisbon.jpg" {
		t.Errorf("photo = %+v", p)
	}
	if !regexp.MustCompile(`^#[0-9A-F]{6}$`).MatchString(p.DominantColor) {
		t.Errorf("colour = %q", p.DominantColor)
	}
	if r.qid != "Q597" || r.commonsFle != "Lisbon.jpg" {
		t.Errorf("qid/file = %q/%q", r.qid, r.commonsFle)
	}
	if len(q.qids) != 1 || q.qids[0] != "Q597" {
		t.Errorf("SetCityWikidataID = %v", q.qids)
	}
}

func TestRunBatchKnownQIDIsNotWrittenAgain(t *testing.T) {
	q := &fakeQueue{due: []Due{{CityID: uuid.New(), WikidataID: "Q597", Attempts: 1}}}
	if _, err := newTestPipeline(q, &fakeFinder{cand: lisbon()}, &fakePutter{}, "https://m.example.test").RunBatch(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if len(q.qids) != 0 {
		t.Errorf("SetCityWikidataID = %v", q.qids)
	}
}

func TestRunBatchNoCandidateMarksNone(t *testing.T) {
	for name, f := range map[string]*fakeFinder{
		"nil":        {},
		"permanent":  {findErr: ErrPermanent},
		"wrapped":    {findErr: fmt.Errorf("x: %w", ErrNoPhoto)},
		"download":   {cand: lisbon(), dlErr: ErrNoPhoto},
		"too large":  {cand: lisbon(), dlErr: ErrTooLarge},
		"bad source": {cand: lisbon(), dlErr: ErrBadSource},
	} {
		t.Run(name, func(t *testing.T) {
			q := &fakeQueue{due: []Due{{CityID: uuid.New(), Attempts: 1}}}
			put := &fakePutter{}
			stats, _ := newTestPipeline(q, f, put, "https://m.example.test").RunBatch(context.Background(), 1)
			if stats.Claimed != 1 || stats.Failed != 0 || stats.None != 1 || len(put.calls) != 0 || len(q.ready) != 0 {
				t.Fatalf("stats %+v puts %d ready %d", stats, len(put.calls), len(q.ready))
			}
			if len(q.none) != 1 || !q.none[0].Equal(pipelineNow.Add(30*24*time.Hour)) {
				t.Errorf("none = %v", q.none)
			}
		})
	}
}

func TestRunBatchTransientErrorLeavesRowUntilAttemptsRunOut(t *testing.T) {
	boom := errors.New("commons returned 503")
	q := &fakeQueue{due: []Due{{CityID: uuid.New(), Attempts: 2}}}
	stats, _ := newTestPipeline(q, &fakeFinder{findErr: boom}, &fakePutter{}, "https://m.example.test").RunBatch(context.Background(), 1)
	if stats.Failed != 1 || len(q.none) != 0 || len(q.ready) != 0 {
		t.Fatalf("stats %+v none %d ready %d", stats, len(q.none), len(q.ready))
	}

	q = &fakeQueue{due: []Due{{CityID: uuid.New(), Attempts: 5}}}
	stats, _ = newTestPipeline(q, &fakeFinder{findErr: boom}, &fakePutter{}, "https://m.example.test").RunBatch(context.Background(), 1)
	if stats.None != 1 || stats.Failed != 0 || len(q.none) != 1 || !q.none[0].Equal(pipelineNow.Add(30*24*time.Hour)) {
		t.Fatalf("stats %+v none %v", stats, q.none)
	}
}

func TestRunBatchPutterErrorDoesNotMarkReady(t *testing.T) {
	q := &fakeQueue{due: []Due{{CityID: uuid.New(), Attempts: 1}}}
	stats, _ := newTestPipeline(q, &fakeFinder{cand: lisbon()}, &fakePutter{err: errors.New("s3 down")}, "https://m.example.test").RunBatch(context.Background(), 1)
	if stats.Failed != 1 || len(q.ready) != 0 || len(q.none) != 0 {
		t.Fatalf("stats %+v ready %d none %d", stats, len(q.ready), len(q.none))
	}
}

func TestRunBatchTrailingSlashGivesNoDoubleSlash(t *testing.T) {
	q := &fakeQueue{due: []Due{{CityID: uuid.New(), Attempts: 1}}}
	if _, err := newTestPipeline(q, &fakeFinder{cand: lisbon()}, &fakePutter{}, "https://media.example.test/loci-media/").RunBatch(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if len(q.ready) != 1 {
		t.Fatal("not ready")
	}
	if strings.Contains(strings.TrimPrefix(q.ready[0].photo.URL, "https://"), "//") {
		t.Errorf("url = %q", q.ready[0].photo.URL)
	}
}

func TestRunBatchOneFailureDoesNotStopTheBatch(t *testing.T) {
	q := &fakeQueue{due: []Due{{CityID: uuid.New(), Attempts: 1}, {CityID: uuid.New(), Attempts: 1}}}
	put := &fakePutter{}
	pl := newTestPipeline(q, &fakeFinder{cand: lisbon()}, put, "https://m.example.test")
	calls := 0
	pl.src = finderFunc{find: func() (*Candidate, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("boom")
		}
		return lisbon(), nil
	}}
	stats, _ := pl.RunBatch(context.Background(), 2)
	if stats != (BatchStats{Claimed: 2, Ready: 1, Failed: 1}) {
		t.Fatalf("stats = %+v", stats)
	}
}

type finderFunc struct{ find func() (*Candidate, error) }

func (f finderFunc) Find(context.Context, int64, string) (*Candidate, error) { return f.find() }

func (finderFunc) Download(context.Context, string) (image.Image, error) {
	return noiseImage(640, 480, 1), nil
}

func TestRunBatchClaimErrorIsReturned(t *testing.T) {
	q := &fakeQueue{failOn: errors.New("db down")}
	if _, err := newTestPipeline(q, &fakeFinder{}, &fakePutter{}, "https://m.example.test").RunBatch(context.Background(), 1); err == nil {
		t.Fatal("want error")
	}
}

func TestRunBatchMarkReadyFailureAfterPutIsFailed(t *testing.T) {
	q := &fakeQueue{due: []Due{{CityID: uuid.New(), Attempts: 1}}, readyErr: errors.New("db down")}
	put := &fakePutter{}
	stats, _ := newTestPipeline(q, &fakeFinder{cand: lisbon()}, put, "https://m.example.test").RunBatch(context.Background(), 1)
	if stats != (BatchStats{Claimed: 1, Failed: 1}) || len(put.calls) != 1 || len(q.none) != 0 {
		t.Fatalf("stats %+v puts %d none %d", stats, len(put.calls), len(q.none))
	}
}

func TestRunBatchMarkNoneFailureIsFailed(t *testing.T) {
	q := &fakeQueue{due: []Due{{CityID: uuid.New(), Attempts: 1}}, noneErr: errors.New("db down")}
	stats, _ := newTestPipeline(q, &fakeFinder{}, &fakePutter{}, "https://m.example.test").RunBatch(context.Background(), 1)
	if stats != (BatchStats{Claimed: 1, Failed: 1}) {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestRunBatchInvalidQIDIsNeverStored(t *testing.T) {
	for _, qid := range []string{"q5", "Q5; DROP", "Property:P1", "Q0"} {
		t.Run(qid, func(t *testing.T) {
			cand := lisbon()
			cand.WikidataID = qid
			q := &fakeQueue{due: []Due{{CityID: uuid.New(), Attempts: 1}}}
			put := &fakePutter{}
			stats, _ := newTestPipeline(q, &fakeFinder{cand: cand}, put, "https://m.example.test").RunBatch(context.Background(), 1)
			if stats.None != 1 || len(q.qids) != 0 || len(put.calls) != 0 || len(q.ready) != 0 || len(q.none) != 1 {
				t.Fatalf("stats %+v qids %v puts %d", stats, q.qids, len(put.calls))
			}
		})
	}
}

func TestRunBatchCancelledCityIsLeftAloneEvenOnLastAttempt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q := &fakeQueue{due: []Due{{CityID: uuid.New(), Attempts: 1}, {CityID: uuid.New(), Attempts: 5}, {CityID: uuid.New(), Attempts: 1}}}
	put := &fakePutter{}
	f := &fakeFinder{cand: lisbon()}
	calls := 0
	f.onDl = func() {
		calls++
		if calls == 2 {
			cancel()
			f.dlErr = ctx.Err()
		}
	}
	stats, err := newTestPipeline(q, f, put, "https://m.example.test").RunBatch(ctx, 3)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if stats != (BatchStats{Claimed: 3, Ready: 1}) || len(q.none) != 0 || len(q.ready) != 1 {
		t.Fatalf("stats %+v none %d ready %d", stats, len(q.none), len(q.ready))
	}
}

func TestRunBatchRequestTimeoutIsTransientNotAnAbort(t *testing.T) {
	q := &fakeQueue{due: []Due{{CityID: uuid.New(), Attempts: 5}, {CityID: uuid.New(), Attempts: 1}}}
	pl := newTestPipeline(q, nil, &fakePutter{}, "https://m.example.test")
	calls := 0
	pl.src = finderFunc{find: func() (*Candidate, error) {
		calls++
		if calls == 1 {
			return nil, fmt.Errorf("x: %w", context.DeadlineExceeded)
		}
		return lisbon(), nil
	}}
	stats, err := pl.RunBatch(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if stats != (BatchStats{Claimed: 2, Ready: 1, None: 1}) || len(q.none) != 1 {
		t.Fatalf("stats %+v none %d", stats, len(q.none))
	}
}
