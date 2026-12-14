package cityphoto

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/FACorreiaa/loci-connect-api/pkg/storage"
)

const (
	// claimLease is how long a claimed row stays out of the queue. It is also
	// the delay before a transient failure is retried.
	claimLease = time.Hour
	// noneRetry is how long a city with no usable photo is left alone.
	noneRetry = 30 * 24 * time.Hour
	// maxAttempts bounds the retries of a transient failure; Due.Attempts
	// already counts the claim being worked on.
	maxAttempts = 5
	// cacheControl suits the key, which is named after the content hash.
	cacheControl = "public, max-age=31536000, immutable"
)

type queue interface {
	ClaimDue(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]Due, error)
	MarkReady(ctx context.Context, cityID uuid.UUID, p Photo, objectKey, wikidataID, commonsFile string) error
	MarkNone(ctx context.Context, cityID uuid.UUID, retryAfter time.Time) error
	SetCityWikidataID(ctx context.Context, cityID uuid.UUID, qid string) error
}

type finder interface {
	Find(ctx context.Context, geonamesID int64, knownQID string) (*Candidate, error)
	Download(ctx context.Context, thumbURL string) (image.Image, error)
}

// Pipeline turns due cities into baked, uploaded, credited hero photos.
type Pipeline struct {
	q          queue
	src        finder
	store      storage.Putter
	publicBase string
	logger     *slog.Logger
	now        func() time.Time
}

func NewPipeline(q queue, src finder, store storage.Putter, publicBaseURL string, logger *slog.Logger) *Pipeline {
	return &Pipeline{
		q: q, src: src, store: store, logger: logger, now: time.Now,
		publicBase: strings.TrimRight(publicBaseURL, "/"),
	}
}

// BatchStats counts what a batch did. Failed rows stay in the queue.
type BatchStats struct{ Claimed, Ready, None, Failed int }

// RunBatch claims up to limit due cities and works them one after another, so
// the Commons limiter alone sets the pace. One city's failure never stops the
// rest; only a failed claim or a cancelled context ends the batch early.
func (p *Pipeline) RunBatch(ctx context.Context, limit int) (BatchStats, error) {
	due, err := p.q.ClaimDue(ctx, p.now(), limit, claimLease)
	if err != nil {
		return BatchStats{}, fmt.Errorf("claim due city photos: %w", err)
	}
	stats := BatchStats{Claimed: len(due)}
	for _, d := range due {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		switch p.process(ctx, d) {
		case outcomeAborted:
			// The city keeps its claim and its attempt; the lease returns it.
			if err := ctx.Err(); err != nil {
				return stats, err
			}
			return stats, context.Canceled
		case outcomeReady:
			stats.Ready++
		case outcomeNone:
			stats.None++
		default:
			stats.Failed++
		}
	}
	return stats, nil
}

type outcome int

const (
	outcomeFailed outcome = iota
	outcomeReady
	outcomeNone
	outcomeAborted
)

func (p *Pipeline) process(ctx context.Context, d Due) outcome {
	log := p.logger.With("city_id", d.CityID)
	err := p.makeReady(ctx, d)
	switch {
	case err == nil:
		log.Info("city photo ready")
		return outcomeReady
	case ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		// Only the batch's own context counts: a per-request timeout is a
		// transient failure of this city. A shutdown says nothing about the city, so it must not spend the
		// city's last attempt or park it.
		log.Info("city photo interrupted")
		return outcomeAborted
	case isPermanent(err):
		return p.park(ctx, d, log, "no usable city photo", err)
	case d.Attempts >= maxAttempts:
		return p.park(ctx, d, log, "city photo attempts exhausted", err)
	default:
		log.Warn("city photo failed, will retry", "attempts", d.Attempts, "error", err)
		return outcomeFailed
	}
}

func (p *Pipeline) park(ctx context.Context, d Due, log *slog.Logger, msg string, cause error) outcome {
	if err := p.q.MarkNone(ctx, d.CityID, p.now().Add(noneRetry)); err != nil {
		log.Error("mark city photo none failed", "error", err)
		return outcomeFailed
	}
	if cause != nil {
		log.Info(msg, "error", cause)
	} else {
		log.Info(msg)
	}
	return outcomeNone
}

func isPermanent(err error) bool {
	return errors.Is(err, ErrNoPhoto) || errors.Is(err, ErrTooLarge) || errors.Is(err, ErrBadSource)
}

// makeReady runs the steps for one city. A nil Candidate is ErrNoPhoto.
func (p *Pipeline) makeReady(ctx context.Context, d Due) error {
	cand, err := p.src.Find(ctx, d.GeoNamesID, d.WikidataID)
	if err != nil {
		return err
	}
	if cand == nil {
		return ErrNoPhoto
	}
	if !qidPattern.MatchString(cand.WikidataID) {
		return fmt.Errorf("%w: not a wikidata item id", ErrNoPhoto)
	}
	if cand.WikidataID != d.WikidataID {
		if err := p.q.SetCityWikidataID(ctx, d.CityID, cand.WikidataID); err != nil {
			return fmt.Errorf("record wikidata id: %w", err)
		}
	}
	img, err := p.src.Download(ctx, cand.ThumbURL)
	if err != nil {
		return err
	}
	baked, err := Bake(img)
	if err != nil {
		return err
	}
	key := "public/city-hero/" + baked.SHA256 + ".jpg"
	if err := p.store.Put(ctx, key, "image/jpeg", cacheControl, baked.JPEG); err != nil {
		return fmt.Errorf("upload city photo: %w", err)
	}
	photo := Photo{
		URL:           p.publicBase + "/" + key,
		DominantColor: baked.DominantColor,
		Width:         baked.Width,
		Height:        baked.Height,
		Author:        cand.Credit.Author,
		Licence:       cand.Credit.Licence,
		SourceURL:     cand.Credit.SourceURL,
	}
	if err := p.q.MarkReady(ctx, d.CityID, photo, key, cand.WikidataID, cand.File); err != nil {
		return fmt.Errorf("mark city photo ready: %w", err)
	}
	return nil
}
