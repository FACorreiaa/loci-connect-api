package geoplace

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Both files are written by cmd/gen-places and committed.
var (
	//go:embed data/towns.tsv.gz
	townsFile []byte
	//go:embed data/countries.jsonl.gz
	bordersFile []byte
)

// syncLockKey makes replicas that start together load the data once.
const syncLockKey = 0x67656f706c616365 // "geoplace"

// loadVersion is part of the version. Raise it when the way the files are
// loaded changes, so the tables are filled again.
const loadVersion = "1"

func dataVersion() string {
	h := sha256.New()
	h.Write([]byte(loadVersion))
	h.Write(townsFile)
	h.Write(bordersFile)
	return hex.EncodeToString(h.Sum(nil))
}

// Sync fills the tables from the files built into this binary and reports
// whether it had to. It does nothing when they already hold those files. All
// of it is one transaction, so lookups see the old rows until the new ones are
// complete.
func (s *Store) Sync(ctx context.Context) (loaded bool, err error) {
	version := dataVersion()
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(syncLockKey)); err != nil {
			return fmt.Errorf("lock: %w", err)
		}
		var have string
		err := tx.QueryRow(ctx, `SELECT version FROM geo_places_version`).Scan(&have)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read version: %w", err)
		}
		if have == version {
			return nil
		}
		// DELETE, not TRUNCATE: TRUNCATE would hold up every lookup until commit.
		if _, err := tx.Exec(ctx, `DELETE FROM geo_towns; DELETE FROM geo_borders`); err != nil {
			return fmt.Errorf("clear: %w", err)
		}
		if err := loadTowns(ctx, tx); err != nil {
			return fmt.Errorf("towns: %w", err)
		}
		if err := loadBorders(ctx, tx); err != nil {
			return fmt.Errorf("borders: %w", err)
		}
		if _, err := tx.Exec(ctx, `
            INSERT INTO geo_places_version (version) VALUES ($1)
            ON CONFLICT (only_row) DO UPDATE SET version = EXCLUDED.version, loaded_at = NOW()`, version); err != nil {
			return fmt.Errorf("write version: %w", err)
		}
		loaded = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("geoplace: sync: %w", err)
	}
	return loaded, nil
}

func loadTowns(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `
        CREATE TEMP TABLE geo_towns_in (
            geonames_id BIGINT, name TEXT, country_code TEXT, region TEXT,
            lat DOUBLE PRECISION, lon DOUBLE PRECISION, reach_km DOUBLE PRECISION, off_border BOOLEAN
        ) ON COMMIT DROP`); err != nil {
		return err
	}
	zr, err := gzip.NewReader(bytes.NewReader(townsFile))
	if err != nil {
		return err
	}
	lines := bufio.NewScanner(zr)
	columns := []string{"geonames_id", "name", "country_code", "region", "lat", "lon", "reach_km", "off_border"}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"geo_towns_in"}, columns, pgx.CopyFromFunc(func() ([]any, error) {
		if !lines.Scan() {
			return nil, lines.Err()
		}
		return townRow(lines.Text())
	})); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
        INSERT INTO geo_towns (geonames_id, name, country_code, region, location, reach_km, off_border)
        SELECT geonames_id, name, country_code, region,
               ST_SetSRID(ST_MakePoint(lon, lat), 4326)::geography, reach_km, off_border
        FROM geo_towns_in`)
	return err
}

// townRow reads one line of towns.tsv: id, name, country, region, lat, lon,
// reach, off border.
func townRow(line string) ([]any, error) {
	x := strings.Split(line, "\t")
	if len(x) != 8 {
		return nil, fmt.Errorf("line %q has %d fields, want 8", line, len(x))
	}
	id, err1 := strconv.ParseInt(x[0], 10, 64)
	lat, err2 := strconv.ParseFloat(x[4], 64)
	lon, err3 := strconv.ParseFloat(x[5], 64)
	reach, err4 := strconv.ParseFloat(x[6], 64)
	offBorder, err5 := strconv.ParseBool(x[7])
	if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
		return nil, fmt.Errorf("line %q: %w", line, err)
	}
	return []any{id, x[1], x[2], x[3], lat, lon, reach, offBorder}, nil
}

func loadBorders(ctx context.Context, tx pgx.Tx) error {
	zr, err := gzip.NewReader(bytes.NewReader(bordersFile))
	if err != nil {
		return err
	}
	dec := json.NewDecoder(zr)
	for {
		var b struct {
			Code string          `json:"code"`
			Name string          `json:"name"`
			Area json.RawMessage `json:"area"`
		}
		if err := dec.Decode(&b); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		// Rounding can make a border cross itself, which ST_MakeValid mends;
		// what is left of it that is not an area (3) is dropped.
		if _, err := tx.Exec(ctx, `
            INSERT INTO geo_borders (country_code, country_name, area)
            SELECT $1, $2, ST_Subdivide((ST_Dump(ST_CollectionExtract(
                       ST_MakeValid(ST_SetSRID(ST_GeomFromGeoJSON($3), 4326)), 3))).geom, 128)`,
			b.Code, b.Name, string(b.Area)); err != nil {
			return fmt.Errorf("%s: %w", b.Code, err)
		}
	}
}
