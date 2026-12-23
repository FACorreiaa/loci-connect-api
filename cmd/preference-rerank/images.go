package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/poi"
)

// imageBackfillBudget ends a run that is taking too long, since the re-rank waits
// behind it. The rest of the batch is due again the next night. It is a time
// rather than a count of failures: Commons refuses searches at random for minutes
// at a time, so a few in a row say nothing about the next place.
const imageBackfillBudget = 45 * time.Minute

type imageStore interface {
	RecordImageCheck(ctx context.Context, poiID uuid.UUID, outcome poi.ImageCheckOutcome, images []poi.POIImage) error
}

type imageSearch interface {
	FetchForPOI(ctx context.Context, place poi.ImageCheck, limit int) (poi.ImageLookup, error)
}

type imageCounts struct {
	found, failed int
	// viaSearch is how many of found came from a Commons search, the least
	// certain way to find a photo.
	viaSearch int
	// missing has no photo and Commons knows none.
	missing int
	// unconfirmed keeps a stored photo that the search did not find again.
	unconfirmed int
}

func (c imageCounts) seen() int { return c.found + c.missing + c.unconfirmed + c.failed }

// backfillPOIImages looks up a Wikimedia picture for the places that are due.
//
// Mirrors backfillPOIEmbeddings, including the advisory lock, under a lock id
// of its own so the two backfills in this job cannot block each other.
func backfillPOIImages(
	ctx context.Context,
	database *pgxpool.Pool,
	repo poi.Repository,
	fetcher *poi.ImageFetcher,
	batchSize int,
	logger *slog.Logger,
) (imageCounts, error) {
	if database == nil || repo == nil || fetcher == nil || batchSize <= 0 {
		return imageCounts{}, nil
	}
	lockConn, err := database.Acquire(ctx)
	if err != nil {
		return imageCounts{}, err
	}
	defer lockConn.Release()
	var locked bool
	const imageBackfillLockID int64 = 0x4c4f4349 // "LOCI"
	if err := lockConn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, imageBackfillLockID).Scan(&locked); err != nil {
		return imageCounts{}, err
	}
	if !locked {
		logger.InfoContext(ctx, "POI image backfill already running; skipping overlap")
		return imageCounts{}, nil
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, unlockErr := lockConn.Exec(unlockCtx, `SELECT pg_advisory_unlock($1)`, imageBackfillLockID); unlockErr != nil {
			logger.WarnContext(unlockCtx, "failed to release image backfill lock", "error", unlockErr)
		}
	}()

	due, err := repo.POIsDueForImageCheck(ctx, uuid.Nil, batchSize)
	if err != nil {
		return imageCounts{}, err
	}
	return checkPOIImages(ctx, repo, fetcher, due, logger), nil
}

// checkPOIImages looks each place up and records how it went, so the next run
// moves on to others.
//
// A place Commons knows nothing about is the common case, not an error:
// landmarks resolve, the restaurant round the corner does not.
func checkPOIImages(ctx context.Context, store imageStore, search imageSearch, due []poi.ImageCheck, logger *slog.Logger) imageCounts {
	var counts imageCounts
	began := time.Now()
	for i, place := range due {
		if ctx.Err() != nil {
			break
		}
		if time.Since(began) >= imageBackfillBudget {
			logger.WarnContext(ctx, "POI image backfill ran out of time", "not_reached", len(due)-i)
			break
		}
		lookup, err := search.FetchForPOI(ctx, place, 1)
		if ctx.Err() != nil {
			break // told to stop: nothing was learned about this place
		}
		outcome := poi.ImageCheckNone
		switch {
		case err != nil:
			outcome = poi.ImageCheckFailed
			logger.WarnContext(ctx, "POI image lookup failed", "poi_id", place.POIID.String(), "error", err)
		case len(lookup.Images) > 0:
			outcome = poi.ImageCheckFound
		}

		if err := store.RecordImageCheck(ctx, place.POIID, outcome, lookup.Images); err != nil {
			logger.WarnContext(ctx, "POI image save failed", "poi_id", place.POIID.String(), "error", err)
			if outcome == poi.ImageCheckFound {
				// Remember the attempt, or this place heads the queue every night.
				if err := store.RecordImageCheck(ctx, place.POIID, poi.ImageCheckFailed, nil); err != nil {
					logger.WarnContext(ctx, "POI image check not recorded", "poi_id", place.POIID.String(), "error", err)
				}
			}
			outcome = poi.ImageCheckFailed
		}

		switch {
		case outcome == poi.ImageCheckFailed:
			counts.failed++
		case outcome == poi.ImageCheckFound:
			counts.found++
			if lookup.Via == poi.ImageViaSearch {
				counts.viaSearch++
			}
			// The only record of which places changed, for checking a photo by eye.
			logger.InfoContext(ctx, "POI image found", "poi_id", place.POIID.String(),
				"via", lookup.Via, "had_image", place.HasImage, "page", lookup.Images[0].SourcePageURL)
		case place.HasImage:
			counts.unconfirmed++
		default:
			counts.missing++
		}
	}
	return counts
}
