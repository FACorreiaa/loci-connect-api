package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/cityphoto"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/health"
	"github.com/FACorreiaa/loci-connect-api/pkg/storage"
)

type fakeBatch struct {
	stats       cityphoto.BatchStats
	err         error
	calls       int
	limit       int
	deadline    time.Time
	hasDeadline bool
}

func (f *fakeBatch) RunBatch(ctx context.Context, limit int) (cityphoto.BatchStats, error) {
	f.calls++
	f.limit = limit
	f.deadline, f.hasDeadline = ctx.Deadline()
	return f.stats, f.err
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestRunCityPhotoBatchSkipsWhenOff(t *testing.T) {
	fake := &fakeBatch{}
	run, err := runCityPhotoBatch(context.Background(), nil, 10, health.NewRecorder(nil), quietLogger())
	if run != nil || err != nil {
		t.Fatalf("nil batch: got %v, %v", run, err)
	}
	run, err = runCityPhotoBatch(context.Background(), fake, 0, health.NewRecorder(nil), quietLogger())
	if run != nil || err != nil || fake.calls != 0 {
		t.Fatalf("limit 0: got %v, %v, calls %d", run, err, fake.calls)
	}
}

func TestRunCityPhotoBatchRecordsStats(t *testing.T) {
	fake := &fakeBatch{stats: cityphoto.BatchStats{Claimed: 3, Ready: 2, None: 1}}
	run, err := runCityPhotoBatch(context.Background(), fake, 5, health.NewRecorder(nil), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	if fake.limit != 5 {
		t.Fatalf("limit = %d", fake.limit)
	}
	if run.Kind != health.RunCityPhotos || run.ItemsSeen != 3 || run.ItemsUpdated != 2 || run.ItemsFailed != 0 {
		t.Fatalf("run = %+v", run)
	}
}

// M1: the batch must end before its claims' lease does, or a slow run would
// still be working rows another run has already re-claimed.
func TestRunCityPhotoBatchEndsBeforeTheLease(t *testing.T) {
	fake := &fakeBatch{}
	before := time.Now()
	if _, err := runCityPhotoBatch(context.Background(), fake, 5, health.NewRecorder(nil), quietLogger()); err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	if !fake.hasDeadline {
		t.Fatal("the batch ran without a deadline")
	}
	if fake.deadline.Before(before.Add(cityphoto.BatchTimeout)) || fake.deadline.After(after.Add(cityphoto.BatchTimeout)) {
		t.Errorf("batch deadline %v, want %v after the start", fake.deadline.Sub(before), cityphoto.BatchTimeout)
	}
}

func TestRunCityPhotoBatchReturnsError(t *testing.T) {
	boom := errors.New("claim failed")
	fake := &fakeBatch{err: boom, stats: cityphoto.BatchStats{Claimed: 2, Failed: 2}}
	run, err := runCityPhotoBatch(context.Background(), fake, 5, health.NewRecorder(nil), quietLogger())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if run == nil || run.ItemsFailed != 2 {
		t.Fatalf("run = %+v", run)
	}
}

func TestCheckCityPhotoConfig(t *testing.T) {
	enabled := storage.Config{Endpoint: "https://s3.example", Bucket: "b", AccessKey: "k", SecretKey: "s"}
	if !enabled.Enabled() {
		t.Fatal("fixture storage config must count as enabled")
	}
	cases := []struct {
		name    string
		limit   int
		cfg     storage.Config
		base    string
		wantErr bool
	}{
		{"flag off ignores config", 0, storage.Config{}, "", false},
		{"storage disabled", 5, storage.Config{}, "https://img.example", true},
		{"base url empty", 5, enabled, "", true},
		{"base url blank", 5, enabled, "  ", true},
		{"configured", 5, enabled, "https://img.example", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkCityPhotoConfig(tc.limit, tc.cfg, tc.base)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
