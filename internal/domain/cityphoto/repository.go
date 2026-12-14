// Package cityphoto keeps the queue of city hero photos: which cities still
// need one, which are being worked on, and the finished, credited picture.
package cityphoto

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/FACorreiaa/loci-connect-api/pkg/db"
)

// Photo is a finished hero photo with the credit its licence requires.
type Photo struct {
	URL           string
	DominantColor string
	Width, Height int
	Author        string
	Licence       string
	SourceURL     string
}

// Due is a city whose photo is still to be found.
type Due struct {
	CityID     uuid.UUID
	Name       string
	GeoNamesID int64
	// WikidataID is cities.wikidata_id, read when the row is claimed, so a
	// city whose Wikidata id is already known skips the GeoNames lookup. It is
	// empty when the city has none yet; this is not city_photos.wikidata_id,
	// which records the id the stored photo was found under.
	WikidataID string
	// Attempts counts this claim: it is the value after ClaimDue's increment.
	Attempts int
}

// Repository reads and writes city_photos.
type Repository struct{ pool *pgxpool.Pool }

func NewRepository(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

// ReadyOrQueue returns the city's photo when one is ready, and queues the
// city when it has no row yet. A pending or none row yields nil. Every brief
// calls this, so a city that has a row is answered by the read alone; only a
// city seen for the first time costs an INSERT.
func (r *Repository) ReadyOrQueue(ctx context.Context, cityID uuid.UUID) (*Photo, error) {
	var p Photo
	var status string
	// A row that is not ready has NULL photo columns; the ready one is
	// guaranteed whole by city_photos_ready_is_credited.
	err := r.pool.QueryRow(ctx, `
		SELECT status, COALESCE(url, ''), COALESCE(dominant_color, ''), COALESCE(width, 0), COALESCE(height, 0),
		       COALESCE(author, ''), COALESCE(licence, ''), COALESCE(source_url, '')
		FROM city_photos WHERE city_id = $1`, cityID).
		Scan(&status, &p.URL, &p.DominantColor, &p.Width, &p.Height, &p.Author, &p.Licence, &p.SourceURL)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := r.pool.Exec(ctx,
			`INSERT INTO city_photos (city_id) VALUES ($1) ON CONFLICT (city_id) DO NOTHING`, cityID); err != nil {
			return nil, fmt.Errorf("queue city photo: %w", err)
		}
		return nil, nil //nolint:nilnil // just queued: no photo yet is not an error
	}
	if err != nil {
		return nil, fmt.Errorf("read city photo: %w", err)
	}
	if status != "ready" {
		return nil, nil //nolint:nilnil // no ready photo is not an error
	}
	return &p, nil
}

// ClaimDue takes up to limit cities that are not ready, are due at now and
// already carry a GeoNames id, and leases them: retry_after moves to now+lease
// and attempts goes up by one, in the transaction that selected them. A crashed
// worker's rows therefore come back when the lease runs out. SKIP LOCKED makes
// an overlapping claimer take other rows instead of waiting for these.
//
// Cities without a geonames_id wait; the brief fills it on its next call.
func (r *Repository) ClaimDue(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]Due, error) {
	var due []Due
	err := db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT p.city_id, c.name, c.geonames_id, COALESCE(c.wikidata_id, ''), p.attempts
			FROM city_photos p
			JOIN cities c ON c.id = p.city_id
			WHERE p.status <> 'ready' AND p.retry_after <= $1 AND c.geonames_id IS NOT NULL
			ORDER BY p.retry_after
			LIMIT $2
			FOR UPDATE OF p SKIP LOCKED`, now, limit)
		if err != nil {
			return fmt.Errorf("select due city photos: %w", err)
		}
		for rows.Next() {
			var d Due
			if err := rows.Scan(&d.CityID, &d.Name, &d.GeoNamesID, &d.WikidataID, &d.Attempts); err != nil {
				rows.Close()
				return fmt.Errorf("scan due city photo: %w", err)
			}
			d.Attempts++
			due = append(due, d)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, d := range due {
			if _, err := tx.Exec(ctx, `
				UPDATE city_photos
				SET retry_after = $2, attempts = attempts + 1, updated_at = NOW()
				WHERE city_id = $1`, d.CityID, now.Add(lease)); err != nil {
				return fmt.Errorf("lease city photo %s: %w", d.CityID, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return due, nil
}

// MarkReady stores the finished photo. attempts goes back to zero so a later
// failure starts counting afresh. The CHECK on the table refuses a photo
// without its credit, and the error says so.
func (r *Repository) MarkReady(ctx context.Context, cityID uuid.UUID, p Photo, objectKey, wikidataID, commonsFile string) error {
	tag, err := r.pool.Exec(ctx, `
		UPDATE city_photos
		SET status = 'ready', attempts = 0, url = $2, object_key = $3, dominant_color = $4,
		    width = $5, height = $6, author = $7, licence = $8, source_url = NULLIF($9, ''),
		    wikidata_id = NULLIF($10, ''), commons_file = NULLIF($11, ''), updated_at = NOW()
		WHERE city_id = $1`,
		cityID, p.URL, objectKey, p.DominantColor, p.Width, p.Height, p.Author, p.Licence,
		p.SourceURL, wikidataID, commonsFile)
	if err != nil {
		return fmt.Errorf("mark city photo ready: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("mark city photo ready: no row for city %s", cityID)
	}
	return nil
}

// MarkNone records that no usable, credited picture exists and parks the city
// until retryAfter. attempts goes back to zero: the verdict is final for now,
// so one network error after the park must not count on top of old failures.
//
// A ready row is never parked over: another run that re-claimed the city
// after a lease ran out may have finished it. That case returns nil, because
// the city has a photo, which is what the caller was working towards. A city
// with no row at all is still an error.
func (r *Repository) MarkNone(ctx context.Context, cityID uuid.UUID, retryAfter time.Time) error {
	tag, err := r.pool.Exec(ctx, `
		UPDATE city_photos
		SET status = 'none', attempts = 0, retry_after = $2, updated_at = NOW()
		WHERE city_id = $1 AND status <> 'ready'`, cityID, retryAfter)
	if err != nil {
		return fmt.Errorf("mark city photo none: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	var exists bool
	if err := r.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM city_photos WHERE city_id = $1)`, cityID).Scan(&exists); err != nil {
		return fmt.Errorf("mark city photo none: %w", err)
	}
	if !exists {
		return fmt.Errorf("mark city photo none: no row for city %s", cityID)
	}
	return nil
}

// SetCityWikidataID records the city's Wikidata id once. A known id is never
// overwritten: the first one found stays.
func (r *Repository) SetCityWikidataID(ctx context.Context, cityID uuid.UUID, qid string) error {
	if _, err := r.pool.Exec(ctx,
		`UPDATE cities SET wikidata_id = COALESCE(wikidata_id, $2) WHERE id = $1`, cityID, qid); err != nil {
		return fmt.Errorf("set city wikidata id: %w", err)
	}
	return nil
}

// Release hands claimed rows that were never worked back to the queue: due
// again at at, with the claim's attempt given back. A batch calls it when it
// is cancelled, so a shutdown neither spends attempts nor leaves the rows
// waiting out their lease. Ready rows are left alone.
func (r *Repository) Release(ctx context.Context, cityIDs []uuid.UUID, at time.Time) error {
	if len(cityIDs) == 0 {
		return nil
	}
	if _, err := r.pool.Exec(ctx, `
		UPDATE city_photos
		SET retry_after = $2, attempts = GREATEST(attempts - 1, 0), updated_at = NOW()
		WHERE city_id = ANY($1) AND status <> 'ready'`, cityIDs, at); err != nil {
		return fmt.Errorf("release city photos: %w", err)
	}
	return nil
}
