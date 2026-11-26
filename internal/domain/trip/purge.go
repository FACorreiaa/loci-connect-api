package trip

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/FACorreiaa/loci-connect-api/pkg/pglock"
)

// PurgerLockKey keeps one replica purging at a time.
const PurgerLockKey int64 = 0x6c6f6369747270 // "locitrp"

// purgeEvery is how often deleted trips past retention are removed. The
// window is thirty days, so an hourly pass is plenty.
const purgeEvery = time.Hour

// Locker is the advisory lock the purger runs under (pglock.Locker).
type Locker interface {
	TryLock(ctx context.Context) (unlock func(), err error)
}

// Purger permanently removes trips soft-deleted longer ago than
// deletedRetention. Everything hanging off a trip goes with it through the
// foreign keys' ON DELETE CASCADE; copies and travel history keep their rows
// with the link cleared (ON DELETE SET NULL).
type Purger struct {
	db   *pgxpool.Pool
	lock Locker
	log  *slog.Logger
}

// NewPurger builds the purger. lock may be nil (tests).
func NewPurger(db *pgxpool.Pool, lock Locker, log *slog.Logger) *Purger {
	if log == nil {
		log = slog.Default()
	}
	return &Purger{db: db, lock: lock, log: log.With(slog.String("component", "trip-purger"))}
}

// Run purges every hour until ctx ends.
func (p *Purger) Run(ctx context.Context) error {
	t := time.NewTicker(purgeEvery)
	defer t.Stop()
	for {
		p.tick(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (p *Purger) tick(ctx context.Context) {
	if p.lock != nil {
		unlock, err := p.lock.TryLock(ctx)
		if err != nil {
			if !errors.Is(err, pglock.ErrHeld) && ctx.Err() == nil {
				p.log.WarnContext(ctx, "trip purge lock", slog.Any("error", err))
			}
			return
		}
		defer unlock()
	}
	n, err := p.Purge(ctx, time.Now())
	switch {
	case err != nil && ctx.Err() == nil:
		p.log.WarnContext(ctx, "trip purge failed", slog.Any("error", err))
	case n > 0:
		p.log.InfoContext(ctx, "purged deleted trips", slog.Int64("count", n))
	}
}

// Purge deletes the trips soft-deleted more than deletedRetention before now
// and returns how many. This is the one reader of trips that must see deleted
// rows.
func (p *Purger) Purge(ctx context.Context, now time.Time) (int64, error) {
	tag, err := p.db.Exec(ctx, `DELETE FROM trips WHERE deleted_at < $1`, now.Add(-deletedRetention))
	if err != nil {
		return 0, fmt.Errorf("purge deleted trips: %w", err)
	}
	return tag.RowsAffected(), nil
}
