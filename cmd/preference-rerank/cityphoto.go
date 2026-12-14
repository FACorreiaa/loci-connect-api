package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/cityphoto"
	"github.com/FACorreiaa/loci-connect-api/internal/domain/health"
	"github.com/FACorreiaa/loci-connect-api/pkg/config"
	"github.com/FACorreiaa/loci-connect-api/pkg/storage"
)

// photoBatch is what the job needs of the city photo pipeline. A nil value
// means the batch is off.
type photoBatch interface {
	RunBatch(ctx context.Context, limit int) (cityphoto.BatchStats, error)
}

// checkCityPhotoConfig refuses to start a city photo batch that has nowhere to
// put or serve its photos. A CronJob asked for the batch and silently doing
// nothing would hide the misconfiguration, so this is an error, not a skip.
func checkCityPhotoConfig(limit int, cfg storage.Config, publicBaseURL string) error {
	if limit <= 0 {
		return nil
	}
	if !cfg.Enabled() {
		return errors.New("city photo batch requested but object storage is not configured")
	}
	if strings.TrimSpace(publicBaseURL) == "" {
		return errors.New("city photo batch requested but CITY_PHOTO_PUBLIC_BASE_URL is empty")
	}
	return nil
}

// newCityPhotoBatch builds the pipeline, or returns nil when the flag is off.
// It returns a photoBatch only on success so a failed build can never leave a
// typed nil inside the interface.
func newCityPhotoBatch(limit int, cfg *config.Config, pool *pgxpool.Pool, logger *slog.Logger) (photoBatch, error) {
	if err := checkCityPhotoConfig(limit, cfg.Storage, cfg.CityPhoto.PublicBaseURL); err != nil {
		return nil, err
	}
	if limit <= 0 {
		return nil, nil
	}
	store, err := storage.NewS3(cfg.Storage)
	if err != nil {
		return nil, err
	}
	if store == nil {
		return nil, errors.New("city photo batch requested but object storage is not configured")
	}
	pipeline := cityphoto.NewPipeline(
		cityphoto.NewRepository(pool), cityphoto.NewSource(nil), store,
		cfg.CityPhoto.PublicBaseURL, logger,
	)
	return pipeline, nil
}

// runCityPhotoBatch bakes hero photos for queued cities and records the run.
// It returns the run so tests can read the counts; nil, nil means it was off.
// No advisory lock: the queue claims rows with SKIP LOCKED, so overlapping
// runs do not collide.
func runCityPhotoBatch(
	ctx context.Context, p photoBatch, limit int, recorder *health.Recorder, logger *slog.Logger,
) (*health.Run, error) {
	if p == nil || limit <= 0 {
		return nil, nil
	}
	run, startErr := recorder.Start(ctx, health.RunCityPhotos)
	if startErr != nil {
		logger.Warn("could not open city photo run record", "error", startErr)
	}
	// The run ends before its claims' lease does, so it never works a row
	// another run has re-claimed. The run record keeps the outer context.
	batchCtx, cancel := context.WithTimeout(ctx, cityphoto.BatchTimeout)
	stats, batchErr := p.RunBatch(batchCtx, limit)
	cancel()
	run.ItemsSeen = stats.Claimed
	run.ItemsUpdated = stats.Ready
	run.ItemsFailed = stats.Failed
	if stats.Failed > 0 {
		run.Warn("%d city photos could not be baked", stats.Failed)
	}
	if finishErr := recorder.Finish(ctx, run, batchErr); finishErr != nil {
		logger.Warn("could not close city photo run record", "error", finishErr)
	}
	if batchErr != nil {
		logger.Warn("city photo batch failed", "error", batchErr,
			"claimed", stats.Claimed, "ready", stats.Ready, "none", stats.None, "failed", stats.Failed)
		return run, batchErr
	}
	logger.Info("city photo batch complete",
		"claimed", stats.Claimed, "ready", stats.Ready, "none", stats.None, "failed", stats.Failed)
	return run, nil
}
