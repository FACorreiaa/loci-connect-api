package trip

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/FACorreiaa/loci-connect-api/internal/domain/trip/walkvisits"
	"github.com/FACorreiaa/loci-connect-api/pkg/flights"
)

var (
	// ErrNotFound is returned when a trip does not exist or is not owned by the caller.
	ErrNotFound = errors.New("trip not found")
	// ErrVersionConflict is returned when a SaveTrip base version is stale (a
	// concurrent edit landed first). Callers should reload and merge.
	ErrVersionConflict = errors.New("trip version conflict")
)

// TripConstraint mirrors the proto TripConstraint; persisted as JSONB.
type TripConstraint struct {
	BudgetLevel    *int32   `json:"budget_level,omitempty"`
	Pace           int32    `json:"pace,omitempty"`
	Mobility       string   `json:"mobility,omitempty"`
	Interests      []string `json:"interests,omitempty"`
	DayStartMinute *int32   `json:"day_start_minute,omitempty"`
	DayEndMinute   *int32   `json:"day_end_minute,omitempty"`
}

// RecommendationTrace preserves attribution when a recommendation becomes a trip stop.
type RecommendationTrace struct {
	RunID             string `json:"run_id"`
	ItemID            string `json:"item_id"`
	Rank              int32  `json:"rank"`
	AlgorithmVersion  string `json:"algorithm_version"`
	ExperimentVariant string `json:"experiment_variant"`
	Surface           int32  `json:"surface"`
	Channel           int32  `json:"channel"`
}

// TripStop is a place on a day's timeline.
type TripStop struct {
	ID                  uuid.UUID
	POIID               string
	OrderIndex          int32
	Name                string
	StartMinute         *int32
	DurationMinutes     *int32
	Notes               string
	BookingURL          *string
	RecommendationTrace *RecommendationTrace

	// The stop's own pin, for a place with no POI behind it (pasted from a
	// map link). Lat and Lon are set together or not at all. A stop with a
	// POI usually leaves them nil and is placed by the POI when read.
	Lat     *float64
	Lon     *float64
	Address *string

	// Read side only: how the traveller marked the stop (gamification
	// MarkStop). Zero is open. SaveTrip returns what trip_stop_marks holds,
	// whatever the client sent; only a fix's StopSkip writes a mark there.
	Status   int16
	StatusAt *time.Time
	// FromHistory is a DONE tick that came from the traveller's visit
	// history, not from walking. Read side only, never in a snapshot.
	FromHistory bool `json:"-"`

	// UserNote is the traveller's own note on the stop. It is server-owned:
	// a whole-trip save keeps the stored note unless ChangeSource is "note".
	UserNote string

	// Locked is the traveller's wish that the stop keep its place when an
	// order is suggested. Server-owned like UserNote: a whole-trip save
	// keeps the stored value unless ChangeSource is "lock".
	Locked bool
}

// TripDay is one day of a trip.
type TripDay struct {
	ID        uuid.UUID
	DayNumber int32
	Date      *time.Time
	Stops     []TripStop

	// Which city this day is spent in. Empty means the trip's primary city,
	// which is how every single-city trip looks.
	CityID    *uuid.UUID
	CityName  string
	CityLat   *float64
	CityLon   *float64
	TravelDay bool

	// Read side only: when the traveller finished the day. SaveTrip carries
	// it across its replace-all for days that survive the edit.
	CompletedAt *time.Time
}

// TripLeg is travel between two consecutive cities in a multi-city trip.
//
// AfterDay is the day number at whose end the journey happens (0 = the outbound
// leg from home). It is a plain number rather than a day FK so a leg survives
// days being renumbered mid-edit.
type TripLeg struct {
	ID           uuid.UUID
	AfterDay     int32
	FromName     string
	ToName       string
	FromLat      *float64
	FromLon      *float64
	ToLat        *float64
	ToLon        *float64
	DistanceKm   float64
	DurationMins int32
	Mode         string
	BookingURL   *string
}

// TripCity is one city of a multi-city trip, in visiting order, linked to the
// chat session its places were generated in. Empty for a single-city trip.
type TripCity struct {
	CityName   string
	CityID     *uuid.UUID
	SessionID  *uuid.UUID
	Nights     int32
	OrderIndex int32
}

// TripStay is where the traveller sleeps in one city. Keyed by city name, not
// by TripCity, because a single-city trip has no Cities entries.
type TripStay struct {
	ID         uuid.UUID
	CityName   string
	POIID      string
	Name       string
	StarRating string
	CheckIn    *time.Time
	CheckOut   *time.Time
	BookingURL *string
	// Lat and Lon are set together or not at all. A stay without them has no
	// transport section.
	Lat, Lon *float64
	Address  string
	// PriceNote is what the traveller said they would pay, as they wrote it.
	PriceNote *string
}

// HasPin reports whether the stay knows where it is.
func (s TripStay) HasPin() bool { return s.Lat != nil && s.Lon != nil }

// TripFlight is a flight the traveller chose. Links are server-built; the
// pointer fields are whatever the traveller typed, never a quoted fare.
type TripFlight struct {
	ID          uuid.UUID
	Origin      flights.Place
	Destination flights.Place
	DepartDate  time.Time
	ReturnDate  *time.Time
	Passengers  int32
	Cabin       flights.Cabin
	Links       []flights.Link
	Carrier     *string
	FlightNo    *string
	PriceText   *string
	Notes       *string
}

// Trip is the full editable trip aggregate.
type Trip struct {
	ID          uuid.UUID
	UserID      uuid.UUID
	CityID      *uuid.UUID
	CityName    string
	Title       string
	Constraints TripConstraint
	Days        []TripDay
	// Legs is travel between the trip's cities. Empty for a single-city trip.
	Legs []TripLeg
	// Cities of a multi-city trip, in visiting order. Empty for one city.
	Cities []TripCity
	// The plan: dates, stays and flights. SaveTrip never writes these (see
	// PlanRepository); it reads them back so its response is complete.
	StartDate       *time.Time
	EndDate         *time.Time
	Stays           []TripStay
	Flights         []TripFlight
	Version         int64
	SourceSessionID *string
	IsPublic        bool
	ShareCode       *string
	// Visibility is who besides the owner may open the trip (TripVisibility).
	Visibility Visibility
	// ShareDetails includes stop notes and booking links in what others see.
	ShareDetails bool
	// CopiedFromTripID is the trip this one was copied from with CopyTrip.
	CopiedFromTripID *uuid.UUID
	CreatedAt        time.Time
	UpdatedAt        time.Time

	// SavedAt is when the trip became kept; nil for a draft a chat search
	// saved. Read only: the database sets it, the client never writes it.
	SavedAt *time.Time
	// DeletedAt is set when the trip is soft-deleted.
	DeletedAt *time.Time
	// FinishedAt is when the trip was stamped finished. Read side only:
	// gamification stamps it, SaveTrip never writes it and no snapshot holds it.
	FinishedAt *time.Time `json:"-"`
	// WalkVisits is how many separate visits the walked ticks make
	// (loadVisits). Read side only, never in a snapshot.
	WalkVisits int32 `json:"-"`

	// What this save is, for the snapshot it writes and for the kept flag.
	// ChangeSource is one of "chat", "editor", "restore", "rename",
	// "assistant", "ai_edit", "note", "lock", "bookmark" or FixSource; empty
	// means "save".
	// Only "chat" leaves a trip a draft; only "note" may change a stop's
	// stored user note, only "lock" a stop's stored lock, and only FixSource
	// a stop's mark (SKIPPED).
	ChangeSource  string     `json:"-"`
	ChangeSummary string     `json:"-"`
	ActorID       *uuid.UUID `json:"-"`

	// The change in day count made by this edit, used by followDayCount.
	// Unexported, so it is never marshalled into snapshots.
	dayDelta int
	// restoreIDs are day and stop ids from one of this trip's own snapshots,
	// set by a version restore: a day or stop removed since comes back
	// under its old id. They are server-issued and this trip's alone, and
	// their rows were deleted, so the ids are free. Per save, like dayDelta.
	restoreIDs map[uuid.UUID]bool
	// skipIDs are the stops a fix marked SKIPPED in memory; writeTrip
	// records them in trip_stop_marks. Per save.
	skipIDs []uuid.UUID
	// restoredVersion is the version a restore brought back. Per save.
	restoredVersion int64
}

// Repository persists trips. SaveTrip enforces optimistic concurrency and writes
// an immutable snapshot per version.
type Repository interface {
	GetTrip(ctx context.Context, id, userID uuid.UUID) (*Trip, error)
	ListTrips(ctx context.Context, userID uuid.UUID, limit, offset int) ([]*Trip, int, error)
	// ListTripSummaries is the caller's own live trips, newest first by
	// COALESCE(saved_at, updated_at), at most limit. Trips they are only a
	// member of are not included.
	ListTripSummaries(ctx context.Context, userID uuid.UUID, limit int) ([]TripSummary, error)
	SaveTrip(ctx context.Context, t *Trip, baseVersion int64) (*Trip, error)
	SetShare(ctx context.Context, id, userID uuid.UUID, isPublic bool, shareCode string) (*Trip, error)
}

// TrackingRepository is Repository plus the kept/deleted/history methods. It
// is a separate interface so consumers that only read trips (and their test
// fakes) need not implement it; NewRepository returns it.
type TrackingRepository interface {
	Repository
	ListTripsFiltered(ctx context.Context, userID uuid.UUID, filter ListFilter, limit, offset int) ([]*Trip, int, error)
	SetKept(ctx context.Context, id, userID uuid.UUID, kept bool) (*Trip, error)
	SoftDelete(ctx context.Context, id, userID uuid.UUID) error
	RestoreDeleted(ctx context.Context, id, userID uuid.UUID) (*Trip, error)
	ListVersions(ctx context.Context, id, userID uuid.UUID, limit, offset int) ([]TripVersion, int, error)
	GetVersion(ctx context.Context, id, userID uuid.UUID, version int64) (*Trip, error)
	// KeepForBookmark keeps the draft a legacy bookmark call refers to and
	// returns its id, or nil, nil when there is none.
	KeepForBookmark(ctx context.Context, userID uuid.UUID, sessionID *uuid.UUID, cityName string) (*uuid.UUID, error)
	// TripsForBookmarks is KeepForBookmark inverted: the trip each legacy
	// bookmark row refers to, or nil.
	TripsForBookmarks(ctx context.Context, userID uuid.UUID, refs []BookmarkRef) ([]*uuid.UUID, error)
	// AdoptBookmark gives one legacy bookmark its kept trip.
	AdoptBookmark(ctx context.Context, userID, bookmarkID uuid.UUID, sessionID *uuid.UUID, rebuilt *Trip) (uuid.UUID, AdoptOutcome, error)
}

type repository struct {
	db     *pgxpool.Pool
	logger *slog.Logger
	// links, when set, rebuilds a saved flight's links on every read, so a
	// change to how links are built (an affiliate tag turned on, a new site)
	// reaches flights saved before it. The stored links column is then only
	// a fallback for readers without a provider.
	links flights.Provider
}

// RepositoryOption configures NewRepository.
type RepositoryOption func(*repository)

// WithFlightLinks makes reads rebuild saved flights' links with p.
func WithFlightLinks(p flights.Provider) RepositoryOption {
	return func(r *repository) { r.links = p }
}

func NewRepository(db *pgxpool.Pool, logger *slog.Logger, opts ...RepositoryOption) TrackingRepository {
	r := &repository{db: db, logger: logger.With(slog.String("component", "trip-repository"))}
	for _, o := range opts {
		o(r)
	}
	return r
}

func (r *repository) GetTrip(ctx context.Context, id, userID uuid.UUID) (*Trip, error) {
	row := r.db.QueryRow(ctx, `
		SELECT `+tripColumns+`
		FROM trips WHERE id = $1 AND user_id = $2 AND deleted_at IS NULL`, id, userID)

	t, err := scanTrip(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get trip: %w", err)
	}

	if err := r.loadDays(ctx, t); err != nil {
		return nil, err
	}
	if err := r.loadVisits(ctx, []*Trip{t}); err != nil {
		return nil, err
	}
	return t, nil
}

// loadVisits sets WalkVisits on every trip in one query, however many
// trips: the walked days of each, counted by walkvisits. A trip with no
// walked day gets zero. It is never called per trip.
func (r *repository) loadVisits(ctx context.Context, trips []*Trip) error {
	if len(trips) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(trips))
	for i, t := range trips {
		ids[i] = t.ID
	}
	rows, err := r.db.Query(ctx, `
		SELECT DISTINCT trip_id, visited_on FROM trip_stop_marks
		WHERE trip_id = ANY($1) AND status = 2 AND via = 1 AND visited_on IS NOT NULL
		ORDER BY trip_id, visited_on`, ids)
	if err != nil {
		return fmt.Errorf("load visits: %w", err)
	}
	days := map[uuid.UUID][]time.Time{}
	var (
		id uuid.UUID
		on time.Time
	)
	if _, err := pgx.ForEachRow(rows, []any{&id, &on}, func() error {
		days[id] = append(days[id], on)
		return nil
	}); err != nil {
		return fmt.Errorf("load visits: %w", err)
	}
	for _, t := range trips {
		t.WalkVisits = int32(walkvisits.Count(days[t.ID])) //nolint:gosec // a trip has far fewer than 2^31 visits
	}
	return nil
}

// ListFilter selects which of a user's trips a list returns.
type ListFilter int

const (
	// ListAll is every trip that is not deleted.
	ListAll ListFilter = iota
	// ListKept is the trips the traveller kept, newest kept first.
	ListKept
	// ListDrafts is the trips a chat search saved and nobody kept.
	ListDrafts
	// ListDeleted is the trips deleted within deletedRetention.
	ListDeleted
)

// deletedRetention is how long a soft-deleted trip can still be listed and
// restored. The purge job reuses it.
const deletedRetention = 30 * 24 * time.Hour

// filterClause is the SQL predicate and ORDER BY for f over the trips table.
func filterClause(f ListFilter) (where, order string) {
	switch f {
	case ListKept:
		return "deleted_at IS NULL AND saved_at IS NOT NULL", "saved_at DESC"
	case ListDrafts:
		return "deleted_at IS NULL AND saved_at IS NULL", "updated_at DESC"
	case ListDeleted:
		return fmt.Sprintf("deleted_at IS NOT NULL AND deleted_at > NOW() - interval '%d seconds'", int(deletedRetention.Seconds())), "deleted_at DESC"
	default:
		return "deleted_at IS NULL", "updated_at DESC"
	}
}

// TripVersion is one entry of a trip's history.
type TripVersion struct {
	Version   int64
	CreatedAt time.Time
	Source    string
	Summary   string
}

func (r *repository) ListTrips(ctx context.Context, userID uuid.UUID, limit, offset int) ([]*Trip, int, error) {
	return r.ListTripsFiltered(ctx, userID, ListAll, limit, offset)
}

func (r *repository) ListTripsFiltered(ctx context.Context, userID uuid.UUID, filter ListFilter, limit, offset int) ([]*Trip, int, error) {
	where, order := filterClause(filter)
	var total int
	if err := r.db.QueryRow(ctx, `SELECT COUNT(*) FROM trips WHERE user_id = $1 AND `+where, userID).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count trips: %w", err)
	}

	rows, err := r.db.Query(ctx, `
		SELECT `+tripColumns+`
		FROM trips WHERE user_id = $1 AND `+where+`
		ORDER BY `+order+`
		LIMIT $2 OFFSET $3`, userID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list trips: %w", err)
	}
	defer rows.Close()

	var trips []*Trip
	for rows.Next() {
		t, err := scanTrip(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan trip: %w", err)
		}
		trips = append(trips, t)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	// Hydrate days for each trip (list views show day/stop counts).
	for _, t := range trips {
		if err := r.loadDays(ctx, t); err != nil {
			return nil, 0, err
		}
	}
	if err := r.loadVisits(ctx, trips); err != nil {
		return nil, 0, err
	}
	return trips, total, nil
}

// TripSummary is a trip reduced to what picking one needs. (TripRef is a
// different shape.)
type TripSummary struct {
	ID              uuid.UUID
	Title, CityName string
	Days            int
	SavedAt         *time.Time
	UpdatedAt       time.Time
}

func (r *repository) ListTripSummaries(ctx context.Context, userID uuid.UUID, limit int) ([]TripSummary, error) {
	rows, err := r.db.Query(ctx, `
		SELECT t.id, t.title, t.city_name, t.saved_at, t.updated_at,
		       (SELECT COUNT(*) FROM trip_days d WHERE d.trip_id = t.id)
		FROM trips t
		WHERE t.user_id = $1 AND t.deleted_at IS NULL
		ORDER BY COALESCE(t.saved_at, t.updated_at) DESC, t.id
		LIMIT $2`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("list trip summaries: %w", err)
	}
	defer rows.Close()
	var out []TripSummary
	for rows.Next() {
		var s TripSummary
		if err := rows.Scan(&s.ID, &s.Title, &s.CityName, &s.SavedAt, &s.UpdatedAt, &s.Days); err != nil {
			return nil, fmt.Errorf("scan trip summary: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SetKept keeps or un-keeps a trip. It is not an edit: the version does not
// move and no snapshot is written.
func (r *repository) SetKept(ctx context.Context, id, userID uuid.UUID, kept bool) (*Trip, error) {
	ct, err := r.db.Exec(ctx, `
		UPDATE trips SET saved_at = CASE WHEN $3 THEN COALESCE(saved_at, NOW()) END, updated_at = NOW()
		WHERE id = $1 AND user_id = $2 AND deleted_at IS NULL`, id, userID, kept)
	if err != nil {
		return nil, fmt.Errorf("set kept: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	return r.GetTrip(ctx, id, userID)
}

// SoftDelete hides a trip; RestoreDeleted brings it back within deletedRetention.
func (r *repository) SoftDelete(ctx context.Context, id, userID uuid.UUID) error {
	ct, err := r.db.Exec(ctx, `
		UPDATE trips SET deleted_at = NOW()
		WHERE id = $1 AND user_id = $2 AND deleted_at IS NULL`, id, userID)
	if err != nil {
		return fmt.Errorf("soft delete trip: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RestoreDeleted undoes SoftDelete for a trip deleted less than
// deletedRetention ago.
func (r *repository) RestoreDeleted(ctx context.Context, id, userID uuid.UUID) (*Trip, error) {
	ct, err := r.db.Exec(ctx, `
		UPDATE trips SET deleted_at = NULL
		WHERE id = $1 AND user_id = $2 AND deleted_at IS NOT NULL AND deleted_at > $3`,
		id, userID, time.Now().Add(-deletedRetention))
	if err != nil {
		return nil, fmt.Errorf("restore trip: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	return r.GetTrip(ctx, id, userID)
}

// ownsLiveTrip is ErrNotFound unless userID owns the undeleted trip id.
func (r *repository) ownsLiveTrip(ctx context.Context, id, userID uuid.UUID) error {
	var one int
	err := r.db.QueryRow(ctx, `SELECT 1 FROM trips WHERE id = $1 AND user_id = $2 AND deleted_at IS NULL`, id, userID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("check trip owner: %w", err)
	}
	return nil
}

// ListVersions is a trip's history, newest first. Owner only.
func (r *repository) ListVersions(ctx context.Context, id, userID uuid.UUID, limit, offset int) ([]TripVersion, int, error) {
	if err := r.ownsLiveTrip(ctx, id, userID); err != nil {
		return nil, 0, err
	}
	var total int
	if err := r.db.QueryRow(ctx, `SELECT COUNT(*) FROM trip_snapshots WHERE trip_id = $1`, id).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count versions: %w", err)
	}
	rows, err := r.db.Query(ctx, `
		SELECT version, created_at, source, summary FROM trip_snapshots
		WHERE trip_id = $1 ORDER BY version DESC LIMIT $2 OFFSET $3`, id, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list versions: %w", err)
	}
	defer rows.Close()
	var out []TripVersion
	for rows.Next() {
		var v TripVersion
		if err := rows.Scan(&v.Version, &v.CreatedAt, &v.Source, &v.Summary); err != nil {
			return nil, 0, fmt.Errorf("scan version: %w", err)
		}
		out = append(out, v)
	}
	return out, total, rows.Err()
}

// GetVersion is the trip as it stood at version. Owner only.
func (r *repository) GetVersion(ctx context.Context, id, userID uuid.UUID, version int64) (*Trip, error) {
	if err := r.ownsLiveTrip(ctx, id, userID); err != nil {
		return nil, err
	}
	var data []byte
	err := r.db.QueryRow(ctx, `SELECT data FROM trip_snapshots WHERE trip_id = $1 AND version = $2`, id, version).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get version: %w", err)
	}
	var t Trip
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, fmt.Errorf("decode version: %w", err)
	}
	return &t, nil
}

// SaveTrip upserts a trip in a single transaction: it validates the base version,
// bumps the stored version, replaces days+stops, and appends a snapshot.
func (r *repository) SaveTrip(ctx context.Context, t *Trip, baseVersion int64) (*Trip, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback is a no-op after commit

	if err := writeTrip(ctx, tx, t, baseVersion); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	// The client's draft carries no plan; what is stored is the truth.
	if err := r.loadPlan(ctx, t); err != nil {
		return nil, err
	}
	if err := r.loadVisits(ctx, []*Trip{t}); err != nil {
		return nil, err
	}
	return t, nil
}

// CreateTripTx writes a new trip (t.ID must be nil) inside a transaction the
// caller owns, so the trip commits or rolls back with the caller's other
// writes. It sets t.ID, t.Version and the stored timestamps. City Pack claims
// use it to write the trip and its claim row as one unit.
func CreateTripTx(ctx context.Context, tx pgx.Tx, t *Trip) error {
	if t.ID != uuid.Nil {
		return fmt.Errorf("create trip: id %s already set", t.ID)
	}
	return writeTrip(ctx, tx, t, 0)
}

// TxWriter adapts CreateTripTx to an interface, for callers that take their
// trip writer as a dependency.
type TxWriter struct{}

// CreateTripTx writes a new trip inside tx and returns its id.
func (TxWriter) CreateTripTx(ctx context.Context, tx pgx.Tx, t *Trip) (uuid.UUID, error) {
	if err := CreateTripTx(ctx, tx, t); err != nil {
		return uuid.Nil, err
	}
	return t.ID, nil
}

// writeTrip is SaveTrip's body: everything but the transaction's begin and
// commit and the plan read-back.
func writeTrip(ctx context.Context, tx pgx.Tx, t *Trip, baseVersion int64) error {
	constraintsJSON, err := json.Marshal(t.Constraints)
	if err != nil {
		return fmt.Errorf("marshal constraints: %w", err)
	}

	var newVersion int64
	existing := t.ID != uuid.Nil
	if !existing {
		// New trip: version starts at 1.
		newVersion = 1
		err = tx.QueryRow(ctx, `
			INSERT INTO trips (user_id, city_id, city_name, title, constraints, version, source_session_id,
			                   copied_from_trip_id, saved_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, CASE WHEN $9 THEN NOW() END)
			RETURNING id, created_at, updated_at, visibility, share_details, saved_at`,
			t.UserID, t.CityID, t.CityName, t.Title, constraintsJSON, newVersion, t.SourceSessionID,
			t.CopiedFromTripID, t.ChangeSource != "chat").
			Scan(&t.ID, &t.CreatedAt, &t.UpdatedAt, &t.Visibility, &t.ShareDetails, &t.SavedAt)
		if err != nil {
			return fmt.Errorf("insert trip: %w", err)
		}
	} else {
		// Existing trip: lock the row and enforce the base version.
		var storedVersion int64
		err = tx.QueryRow(ctx, `SELECT version FROM trips WHERE id = $1 AND user_id = $2 AND deleted_at IS NULL FOR UPDATE`,
			t.ID, t.UserID).Scan(&storedVersion)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock trip: %w", err)
		}
		if storedVersion != baseVersion {
			return ErrVersionConflict
		}
		newVersion = storedVersion + 1
		// Sharing is not part of a save (SetTripVisibility owns it), so the
		// stored values come back rather than whatever the client sent.
		err = tx.QueryRow(ctx, `
			UPDATE trips SET city_id = $1, city_name = $2, title = $3, constraints = $4,
			                 version = $5, updated_at = NOW(),
			                 saved_at = CASE WHEN $7 THEN COALESCE(saved_at, NOW()) ELSE saved_at END
			WHERE id = $6
			RETURNING is_public, share_code, visibility, share_details, copied_from_trip_id, created_at, updated_at,
			          start_date, end_date, saved_at, finished_at`,
			t.CityID, t.CityName, t.Title, constraintsJSON, newVersion, t.ID, t.ChangeSource != "chat").
			Scan(&t.IsPublic, &t.ShareCode, &t.Visibility, &t.ShareDetails, &t.CopiedFromTripID, &t.CreatedAt, &t.UpdatedAt,
				&t.StartDate, &t.EndDate, &t.SavedAt, &t.FinishedAt)
		if err != nil {
			return fmt.Errorf("update trip: %w", err)
		}
	}
	t.Version = newVersion

	// Replace-all days + stops (simplest correct model for trip-sized data),
	// but ids survive: a day or stop the client sends back with the id it was
	// given is re-inserted under that id, so an edit never invalidates what
	// the clients hold (web's AddToTrip day choice, iOS's reminders keyed by
	// stop). Only ids this trip owned before the save are honoured, plus,
	// on a version restore, the ids of that version's own days and stops.
	owned, err := ownedIDs(ctx, tx, t.ID)
	if err != nil {
		return err
	}
	keep := owned
	if len(t.restoreIDs) > 0 {
		keep = make(map[uuid.UUID]bool, len(owned)+len(t.restoreIDs))
		for id := range owned {
			keep[id] = true
		}
		for id := range t.restoreIDs {
			keep[id] = true
		}
	}
	finished, err := finishedDays(ctx, tx, t.ID)
	if err != nil {
		return err
	}
	if err := carryPins(ctx, tx, t); err != nil {
		return err
	}
	if err := carryUserNotes(ctx, tx, t, owned); err != nil {
		return err
	}
	if err := carryStopLocks(ctx, tx, t, owned); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM trip_days WHERE trip_id = $1`, t.ID); err != nil {
		return fmt.Errorf("clear days: %w", err)
	}
	if err := insertDays(ctx, tx, t, keep); err != nil {
		return err
	}
	if err := keepFieldState(ctx, tx, t, finished); err != nil {
		return err
	}
	skipped, err := writeSkipMarks(ctx, tx, t)
	if err != nil {
		return err
	}
	if err := undoSkipMarks(ctx, tx, t, baseVersion); err != nil {
		return err
	}
	if err := readStopMarks(ctx, tx, t); err != nil {
		return err
	}
	if existing {
		if err := followDayOne(ctx, tx, t); err != nil {
			return err
		}
		if err := followDayCount(ctx, tx, t); err != nil {
			return err
		}
	}

	// Legs, replace-all like days, and with ids kept the same way: the globe
	// draws each leg as an arc keyed by GlobeArc.id, so a leg that survives an
	// edit must survive it under the same id. A leg the client sends back with
	// an id this trip owned keeps it; a leg sent without one (clients that
	// predate stable leg ids, or the multi-city planner rebuilding the route)
	// takes the id of the old leg on the same hop, after_day + from + to. Only
	// legs that are gone lose their ids.
	oldLegs, err := existingLegs(ctx, tx, t.ID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM trip_legs WHERE trip_id = $1`, t.ID); err != nil {
		return fmt.Errorf("clear legs: %w", err)
	}
	if err := insertLegs(ctx, tx, t, assignLegIDs(t.Legs, oldLegs)); err != nil {
		return err
	}

	// Cities, replace-all like days and legs — but only when some are sent.
	// A client that predates multi-city trips sends none, and saving its edit
	// must not cut the trip off from each city's results.
	if len(t.Cities) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM trip_cities WHERE trip_id = $1`, t.ID); err != nil {
			return fmt.Errorf("clear cities: %w", err)
		}
		if err := insertCities(ctx, tx, t); err != nil {
			return err
		}
	}

	t.dayDelta = 0
	t.restoreIDs = nil
	t.skipIDs = nil
	t.restoredVersion = 0
	return insertSnapshot(ctx, tx, t, skipped)
}

// writeSkipMarks writes the SKIPPED marks a fix made, in the save's own
// transaction, and returns the stops it marked. An existing mark wins: a stop
// ticked between EditStops' reload and this insert keeps its tick and is not
// returned, so neither the snapshot nor Undo counts it as skipped.
//
// Only stops the save kept are marked (t.Days holds the saved ids by now): a
// skip of a stop the same batch removed or replaced, or of one it added (saved
// under a new id), marks nothing.
func writeSkipMarks(ctx context.Context, tx pgx.Tx, t *Trip) ([]uuid.UUID, error) {
	if t.ChangeSource != FixSource || len(t.skipIDs) == 0 {
		return nil, nil
	}
	saved := map[uuid.UUID]bool{}
	for _, d := range t.Days {
		for _, s := range d.Stops {
			saved[s.ID] = true
		}
	}
	ids := make([]uuid.UUID, 0, len(t.skipIDs))
	for _, id := range t.skipIDs {
		if saved[id] {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		INSERT INTO trip_stop_marks (stop_id, trip_id, status)
		SELECT unnest($1::uuid[]), $2, 3
		ON CONFLICT (stop_id) DO NOTHING
		RETURNING stop_id`, ids, t.ID)
	if err != nil {
		return nil, fmt.Errorf("skip stops: %w", err)
	}
	marked, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("skip stops: %w", err)
	}
	return marked, nil
}

// undoSkipMarks is a fix's Undo taking back its marks. A restore of the
// version just before the base is the Undo of the base version's save; if
// that save was a fix, its snapshot lists the stops it marked SKIPPED, and
// those marks go. Nothing else a restore does touches marks: a stop ticked
// DONE since keeps its tick, and an older restore leaves every mark alone.
func undoSkipMarks(ctx context.Context, tx pgx.Tx, t *Trip, baseVersion int64) error {
	if t.ChangeSource != "restore" || t.restoredVersion != baseVersion-1 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM trip_stop_marks m USING trip_snapshots s
		WHERE s.trip_id = $1 AND s.version = $2 AND m.trip_id = $1
		  AND m.stop_id = ANY(s.skipped_stop_ids) AND m.status = 3`, t.ID, baseVersion); err != nil {
		return fmt.Errorf("undo skip marks: %w", err)
	}
	return nil
}

// readStopMarks sets every stop's Status and StatusAt to what trip_stop_marks
// holds (0 and nil for no mark), so a save's response and its snapshot never
// carry a status the client sent or a skip that lost to a tick.
func readStopMarks(ctx context.Context, tx pgx.Tx, t *Trip) error {
	type mark struct {
		status  int16
		at      time.Time
		history bool
	}
	rows, err := tx.Query(ctx, `SELECT stop_id, status, marked_at, via = 2 AND status = 2 FROM trip_stop_marks WHERE trip_id = $1`, t.ID)
	if err != nil {
		return fmt.Errorf("read stop marks: %w", err)
	}
	marks := map[uuid.UUID]mark{}
	var (
		id uuid.UUID
		m  mark
	)
	if _, err := pgx.ForEachRow(rows, []any{&id, &m.status, &m.at, &m.history}, func() error {
		marks[id] = m
		return nil
	}); err != nil {
		return fmt.Errorf("read stop marks: %w", err)
	}
	for di := range t.Days {
		for si := range t.Days[di].Stops {
			s := &t.Days[di].Stops[si]
			s.Status, s.StatusAt, s.FromHistory = 0, nil, false
			if m, ok := marks[s.ID]; ok {
				at := m.at
				s.Status, s.StatusAt, s.FromHistory = m.status, &at, m.history
			}
		}
	}
	return nil
}

// followDayOne keeps a dated trip's start and end on its days. The calendars'
// "Pin dates" (web and iOS) re-date a trip by sending its days back through
// SaveTrip; when day 1 arrives on a new date, the plan's dates move by the
// same number of days, keeping their span, so the editor and the calendar
// never show two different trips. t.StartDate/EndDate are the stored values
// here (SaveTrip's UPDATE returns them).
func followDayOne(ctx context.Context, tx pgx.Tx, t *Trip) error {
	if t.StartDate == nil || t.EndDate == nil {
		return nil
	}
	for _, d := range t.Days {
		if d.DayNumber != 1 || d.Date == nil {
			continue
		}
		start, first := dateOnly(*t.StartDate), dateOnly(*d.Date)
		if first.Equal(start) {
			return nil
		}
		shift := int(first.Sub(start).Hours() / 24)
		end := dateOnly(*t.EndDate).AddDate(0, 0, shift)
		if _, err := tx.Exec(ctx, `UPDATE trips SET start_date = $1, end_date = $2 WHERE id = $3`,
			first, end, t.ID); err != nil {
			return fmt.Errorf("move plan dates: %w", err)
		}
		t.StartDate, t.EndDate = &first, &end
		return nil
	}
	return nil
}

// insertSnapshot appends the immutable per-version snapshot every save writes,
// for merge-safe reconciliation. skipped is the stops this version's fix
// marked SKIPPED, which its Undo re-opens.
func insertSnapshot(ctx context.Context, tx pgx.Tx, t *Trip, skipped []uuid.UUID) error {
	snapshotJSON, err := json.Marshal(t)
	if err != nil {
		return fmt.Errorf("marshal snapshot: %w", err)
	}
	if skipped == nil {
		skipped = []uuid.UUID{} // the column is NOT NULL; nil would bind as NULL
	}
	source := t.ChangeSource
	if source == "" {
		source = "save"
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO trip_snapshots (trip_id, version, data, source, summary, actor_id, skipped_stop_ids)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		t.ID, t.Version, snapshotJSON, source, t.ChangeSummary, t.ActorID, skipped); err != nil {
		return fmt.Errorf("insert snapshot: %w", err)
	}
	// Keep the newest 50 versions of a trip.
	if _, err := tx.Exec(ctx, `DELETE FROM trip_snapshots WHERE trip_id = $1 AND version <= $2 - 50`,
		t.ID, t.Version); err != nil {
		return fmt.Errorf("prune snapshots: %w", err)
	}
	return nil
}

func (r *repository) SetShare(ctx context.Context, id, userID uuid.UUID, isPublic bool, shareCode string) (*Trip, error) {
	ct, err := r.db.Exec(ctx, `
		UPDATE trips SET is_public = $1, share_code = COALESCE(share_code, $2), updated_at = NOW(),
		                 saved_at = COALESCE(saved_at, NOW())
		WHERE id = $3 AND user_id = $4 AND deleted_at IS NULL`, isPublic, shareCode, id, userID)
	if err != nil {
		return nil, fmt.Errorf("set share: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	return r.GetTrip(ctx, id, userID)
}

// loadLegs populates t.Legs, ordered along the route.
func (r *repository) loadLegs(ctx context.Context, t *Trip) error {
	rows, err := r.db.Query(ctx, `
		SELECT id, after_day, from_name, to_name, from_lat, from_lon, to_lat, to_lon,
		       distance_km, duration_mins, mode, booking_url
		FROM trip_legs WHERE trip_id = $1 ORDER BY after_day, created_at`, t.ID)
	if err != nil {
		return fmt.Errorf("load legs: %w", err)
	}
	defer rows.Close()

	t.Legs = nil
	for rows.Next() {
		var l TripLeg
		if err := rows.Scan(&l.ID, &l.AfterDay, &l.FromName, &l.ToName,
			&l.FromLat, &l.FromLon, &l.ToLat, &l.ToLon,
			&l.DistanceKm, &l.DurationMins, &l.Mode, &l.BookingURL); err != nil {
			return fmt.Errorf("scan leg: %w", err)
		}
		t.Legs = append(t.Legs, l)
	}
	return rows.Err()
}

// insertDays writes a trip's days and then its stops as two batched round
// trips instead of one per row. Day ids come back from the first batch so the
// stops can reference them; ids are assigned back onto t in place.
// ownedIDs is every day and stop id a trip has right now, so a save can tell
// an id the client is handing back from one it made up or took from another
// trip. Empty for a new trip.
func ownedIDs(ctx context.Context, tx pgx.Tx, tripID uuid.UUID) (map[uuid.UUID]bool, error) {
	owned := map[uuid.UUID]bool{}
	if tripID == uuid.Nil {
		return owned, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT d.id FROM trip_days d WHERE d.trip_id = $1
		UNION ALL
		SELECT s.id FROM trip_stops s JOIN trip_days d ON d.id = s.day_id WHERE d.trip_id = $1`, tripID)
	if err != nil {
		return nil, fmt.Errorf("owned ids: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("owned ids: %w", err)
		}
		owned[id] = true
	}
	return owned, rows.Err()
}

// carryPins keeps the pin of every stop that comes back without one.
//
// A save replaces all stops, and a client built before stops had pins sends
// none: without this its next whole-trip save (a rename, a reorder) would
// erase the position of every pasted place. A stop is matched by its id and
// must still name the same place, so replacing a stop does not inherit the
// old one's position. A client cannot clear a pin by omitting it; nothing
// needs to.
func carryPins(ctx context.Context, tx pgx.Tx, t *Trip) error {
	if t.ID == uuid.Nil {
		return nil
	}
	type pin struct {
		poiID    string
		lat, lon *float64
		address  *string
	}
	rows, err := tx.Query(ctx, `
		SELECT s.id, s.poi_id, s.lat, s.lon, s.address
		FROM trip_stops s JOIN trip_days d ON d.id = s.day_id
		WHERE d.trip_id = $1 AND (s.lat IS NOT NULL OR s.address IS NOT NULL)`, t.ID)
	if err != nil {
		return fmt.Errorf("stored pins: %w", err)
	}
	defer rows.Close()
	stored := map[uuid.UUID]pin{}
	for rows.Next() {
		var (
			id uuid.UUID
			p  pin
		)
		if err := rows.Scan(&id, &p.poiID, &p.lat, &p.lon, &p.address); err != nil {
			return fmt.Errorf("stored pins: %w", err)
		}
		stored[id] = p
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("stored pins: %w", err)
	}
	if len(stored) == 0 {
		return nil
	}
	for di := range t.Days {
		for si := range t.Days[di].Stops {
			s := &t.Days[di].Stops[si]
			p, ok := stored[s.ID]
			if !ok || p.poiID != s.POIID {
				continue
			}
			if s.Lat == nil && s.Lon == nil {
				s.Lat, s.Lon = p.lat, p.lon
			}
			if s.Address == nil {
				s.Address = p.address
			}
		}
	}
	return nil
}

// carryUserNotes keeps a stop's stored user note across a save. The note is
// server-owned: a client that predates it sends none, and its whole-trip save
// must not erase what the traveller wrote. Only a save with ChangeSource
// "note" may change it. A stop is matched by an id the trip owned.
func carryUserNotes(ctx context.Context, tx pgx.Tx, t *Trip, owned map[uuid.UUID]bool) error {
	if t.ID == uuid.Nil || t.ChangeSource == "note" {
		return nil
	}
	rows, err := tx.Query(ctx, `
		SELECT s.id, s.user_note
		FROM trip_stops s JOIN trip_days d ON d.id = s.day_id
		WHERE d.trip_id = $1 AND s.user_note <> ''`, t.ID)
	if err != nil {
		return fmt.Errorf("stored user notes: %w", err)
	}
	defer rows.Close()
	stored := map[uuid.UUID]string{}
	for rows.Next() {
		var (
			id   uuid.UUID
			note string
		)
		if err := rows.Scan(&id, &note); err != nil {
			return fmt.Errorf("stored user notes: %w", err)
		}
		stored[id] = note
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("stored user notes: %w", err)
	}
	for di := range t.Days {
		for si := range t.Days[di].Stops {
			s := &t.Days[di].Stops[si]
			if !owned[s.ID] {
				continue
			}
			s.UserNote = stored[s.ID]
		}
	}
	return nil
}

// carryStopLocks keeps a stop's stored lock across a save, as carryUserNotes
// keeps its note. The lock is server-owned: a client that predates it sends
// none, and a save built from a proto never carries one, so a whole-trip save
// must neither clear a lock nor set one. Only a save with ChangeSource "lock"
// may change it. A stop is matched by an id the trip owned; a stop the save
// brings in under any other id (a version restore's own stops) keeps the
// value it came with.
func carryStopLocks(ctx context.Context, tx pgx.Tx, t *Trip, owned map[uuid.UUID]bool) error {
	if t.ID == uuid.Nil || t.ChangeSource == "lock" {
		return nil
	}
	rows, err := tx.Query(ctx, `
		SELECT s.id
		FROM trip_stops s JOIN trip_days d ON d.id = s.day_id
		WHERE d.trip_id = $1 AND s.locked`, t.ID)
	if err != nil {
		return fmt.Errorf("stored stop locks: %w", err)
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return fmt.Errorf("stored stop locks: %w", err)
	}
	stored := make(map[uuid.UUID]bool, len(locked))
	for _, id := range locked {
		stored[id] = true
	}
	for di := range t.Days {
		for si := range t.Days[di].Stops {
			s := &t.Days[di].Stops[si]
			if !owned[s.ID] {
				continue
			}
			s.Locked = stored[s.ID]
		}
	}
	return nil
}

// finishedDays is when each finished day of a trip was finished, read before
// SaveTrip replaces the days.
func finishedDays(ctx context.Context, tx pgx.Tx, tripID uuid.UUID) (map[uuid.UUID]time.Time, error) {
	out := map[uuid.UUID]time.Time{}
	if tripID == uuid.Nil {
		return out, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT id, completed_at FROM trip_days WHERE trip_id = $1 AND completed_at IS NOT NULL`, tripID)
	if err != nil {
		return nil, fmt.Errorf("finished days: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id uuid.UUID
			at time.Time
		)
		if err := rows.Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("finished days: %w", err)
		}
		out[id] = at
	}
	return out, rows.Err()
}

// keepFieldState puts back what the field score recorded on a trip that the
// replace-all just dropped: when each surviving day was finished. Stop marks
// live in their own table keyed by stop id, so they survive as long as the
// stop does; marks on stops this save removed are dropped.
func keepFieldState(ctx context.Context, tx pgx.Tx, t *Trip, finished map[uuid.UUID]time.Time) error {
	for i := range t.Days {
		at, ok := finished[t.Days[i].ID]
		if !ok {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE trip_days SET completed_at = $2 WHERE id = $1`, t.Days[i].ID, at); err != nil {
			return fmt.Errorf("keep finished day: %w", err)
		}
		t.Days[i].CompletedAt = &at
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM trip_stop_marks m
		WHERE m.trip_id = $1 AND NOT EXISTS (
			SELECT 1 FROM trip_stops s JOIN trip_days d ON d.id = s.day_id
			WHERE d.trip_id = $1 AND s.id = m.stop_id)`, t.ID); err != nil {
		return fmt.Errorf("prune stop marks: %w", err)
	}
	return nil
}

// keepID is the id to insert a day or stop under: the one the client sent
// back when this trip owned it (or, on a restore, when the restored version
// had it), otherwise nil for the database to choose.
func keepID(id uuid.UUID, owned map[uuid.UUID]bool) *uuid.UUID {
	if id == uuid.Nil || !owned[id] {
		return nil
	}
	return &id
}

func insertDays(ctx context.Context, tx pgx.Tx, t *Trip, owned map[uuid.UUID]bool) error {
	if len(t.Days) == 0 {
		return nil
	}
	days := &pgx.Batch{}
	for di := range t.Days {
		day := &t.Days[di]
		days.Queue(`
			INSERT INTO trip_days (id, trip_id, day_number, date, city_id, city_name, city_lat, city_lon, travel_day)
			VALUES (COALESCE($1, gen_random_uuid()), $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id`,
			keepID(day.ID, owned), t.ID, day.DayNumber, day.Date,
			day.CityID, day.CityName, day.CityLat, day.CityLon, day.TravelDay)
	}
	br := tx.SendBatch(ctx, days)
	for di := range t.Days {
		if err := br.QueryRow().Scan(&t.Days[di].ID); err != nil {
			_ = br.Close()
			return fmt.Errorf("insert day: %w", err)
		}
	}
	if err := br.Close(); err != nil {
		return fmt.Errorf("insert day: %w", err)
	}

	stops := &pgx.Batch{}
	for di := range t.Days {
		day := &t.Days[di]
		for si := range day.Stops {
			s := &day.Stops[si]
			traceJSON, err := json.Marshal(s.RecommendationTrace)
			if err != nil {
				return fmt.Errorf("marshal recommendation trace: %w", err)
			}
			stops.Queue(`
				INSERT INTO trip_stops (id, day_id, poi_id, order_index, name, start_minute, duration_minutes, notes, booking_url, recommendation_trace, lat, lon, address, user_note, locked)
				VALUES (COALESCE($1, gen_random_uuid()), $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15) RETURNING id`,
				keepID(s.ID, owned), day.ID, s.POIID, s.OrderIndex, s.Name, s.StartMinute, s.DurationMinutes, s.Notes, s.BookingURL, traceJSON,
				s.Lat, s.Lon, s.Address, s.UserNote, s.Locked)
		}
	}
	if stops.Len() == 0 {
		return nil
	}
	br = tx.SendBatch(ctx, stops)
	for di := range t.Days {
		for si := range t.Days[di].Stops {
			if err := br.QueryRow().Scan(&t.Days[di].Stops[si].ID); err != nil {
				_ = br.Close()
				return fmt.Errorf("insert stop: %w", err)
			}
		}
	}
	if err := br.Close(); err != nil {
		return fmt.Errorf("insert stop: %w", err)
	}
	return nil
}

// legKey identifies a hop for matching a re-sent leg to the one it replaces
// when the client did not send the id back.
type legKey struct {
	afterDay int32
	from, to string
}

func keyOfLeg(l TripLeg) legKey {
	return legKey{afterDay: l.AfterDay, from: strings.ToLower(strings.TrimSpace(l.FromName)), to: strings.ToLower(strings.TrimSpace(l.ToName))}
}

// existingLegs is the trip's legs as they stand before a save: id and hop.
// Empty for a new trip.
func existingLegs(ctx context.Context, tx pgx.Tx, tripID uuid.UUID) ([]TripLeg, error) {
	if tripID == uuid.Nil {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT id, after_day, from_name, to_name FROM trip_legs
		WHERE trip_id = $1 ORDER BY after_day, created_at, id`, tripID)
	if err != nil {
		return nil, fmt.Errorf("existing legs: %w", err)
	}
	defer rows.Close()
	var out []TripLeg
	for rows.Next() {
		var l TripLeg
		if err := rows.Scan(&l.ID, &l.AfterDay, &l.FromName, &l.ToName); err != nil {
			return nil, fmt.Errorf("existing legs: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// assignLegIDs decides the id each incoming leg is written under, by index;
// nil means a fresh one. An id the client sent back wins when this trip owned
// it; otherwise the first unclaimed old leg on the same hop lends its id. No
// id is handed out twice, so duplicate or replayed ids cannot collide on the
// primary key, and an id from another trip is never honoured.
func assignLegIDs(incoming, old []TripLeg) []*uuid.UUID {
	out := make([]*uuid.UUID, len(incoming))
	owned := make(map[uuid.UUID]bool, len(old))
	for _, l := range old {
		owned[l.ID] = true
	}
	claimed := map[uuid.UUID]bool{}
	// Explicit ids first, so a hop match cannot steal an id a later leg sends.
	for i, l := range incoming {
		if l.ID != uuid.Nil && owned[l.ID] && !claimed[l.ID] {
			id := l.ID
			out[i] = &id
			claimed[id] = true
		}
	}
	for i, l := range incoming {
		if out[i] != nil {
			continue
		}
		k := keyOfLeg(l)
		for _, o := range old {
			if !claimed[o.ID] && keyOfLeg(o) == k {
				id := o.ID
				out[i] = &id
				claimed[id] = true
				break
			}
		}
	}
	return out
}

// insertLegs writes a trip's legs in one batched round trip, each under the
// id ids gives it (nil: the database picks), assigning the stored ids back
// onto t in place.
func insertLegs(ctx context.Context, tx pgx.Tx, t *Trip, ids []*uuid.UUID) error {
	if len(t.Legs) == 0 {
		return nil
	}
	legs := &pgx.Batch{}
	for li := range t.Legs {
		leg := &t.Legs[li]
		var id *uuid.UUID
		if li < len(ids) {
			id = ids[li]
		}
		legs.Queue(`
			INSERT INTO trip_legs (id, trip_id, after_day, from_name, to_name, from_lat, from_lon, to_lat, to_lon,
				distance_km, duration_mins, mode, booking_url)
			VALUES (COALESCE($1, gen_random_uuid()), $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) RETURNING id`,
			id, t.ID, leg.AfterDay, leg.FromName, leg.ToName, leg.FromLat, leg.FromLon, leg.ToLat, leg.ToLon,
			leg.DistanceKm, leg.DurationMins, leg.Mode, leg.BookingURL)
	}
	br := tx.SendBatch(ctx, legs)
	for li := range t.Legs {
		if err := br.QueryRow().Scan(&t.Legs[li].ID); err != nil {
			_ = br.Close()
			return fmt.Errorf("insert leg: %w", err)
		}
	}
	if err := br.Close(); err != nil {
		return fmt.Errorf("insert leg: %w", err)
	}
	return nil
}

// loadDays populates t.Days and their stops, ordered, plus the legs between
// cities — a multi-city trip is not complete without them.
func (r *repository) loadDays(ctx context.Context, t *Trip) error {
	if err := r.loadLegs(ctx, t); err != nil {
		return err
	}
	if err := r.loadCities(ctx, t); err != nil {
		return err
	}
	if err := r.loadPlan(ctx, t); err != nil {
		return err
	}
	dayRows, err := r.db.Query(ctx, `
		SELECT id, day_number, date, city_id, city_name, city_lat, city_lon, travel_day, completed_at
		FROM trip_days WHERE trip_id = $1 ORDER BY day_number`, t.ID)
	if err != nil {
		return fmt.Errorf("load days: %w", err)
	}
	defer dayRows.Close()

	dayByID := map[uuid.UUID]*TripDay{}
	t.Days = nil
	for dayRows.Next() {
		var d TripDay
		if err := dayRows.Scan(&d.ID, &d.DayNumber, &d.Date,
			&d.CityID, &d.CityName, &d.CityLat, &d.CityLon, &d.TravelDay, &d.CompletedAt); err != nil {
			return fmt.Errorf("scan day: %w", err)
		}
		t.Days = append(t.Days, d)
	}
	if err := dayRows.Err(); err != nil {
		return err
	}
	for i := range t.Days {
		dayByID[t.Days[i].ID] = &t.Days[i]
	}
	if len(t.Days) == 0 {
		return nil
	}

	stopRows, err := r.db.Query(ctx, `
		SELECT s.id, s.day_id, s.poi_id, s.order_index, s.name, s.start_minute,
		       s.duration_minutes, s.notes, s.booking_url, s.recommendation_trace,
		       COALESCE(m.status, 0::smallint), m.marked_at, s.lat, s.lon, s.address, s.user_note, s.locked,
		       COALESCE(m.via = 2 AND m.status = 2, FALSE)
		FROM trip_stops s
		JOIN trip_days d ON d.id = s.day_id
		LEFT JOIN trip_stop_marks m ON m.stop_id = s.id
		WHERE d.trip_id = $1
		ORDER BY d.day_number, s.order_index`, t.ID)
	if err != nil {
		return fmt.Errorf("load stops: %w", err)
	}
	defer stopRows.Close()

	for stopRows.Next() {
		var (
			s         TripStop
			dayID     uuid.UUID
			traceJSON []byte
		)
		if err := stopRows.Scan(&s.ID, &dayID, &s.POIID, &s.OrderIndex, &s.Name,
			&s.StartMinute, &s.DurationMinutes, &s.Notes, &s.BookingURL, &traceJSON,
			&s.Status, &s.StatusAt, &s.Lat, &s.Lon, &s.Address, &s.UserNote, &s.Locked, &s.FromHistory); err != nil {
			return fmt.Errorf("scan stop: %w", err)
		}
		if len(traceJSON) > 0 && string(traceJSON) != "null" {
			s.RecommendationTrace = &RecommendationTrace{}
			if err := json.Unmarshal(traceJSON, s.RecommendationTrace); err != nil {
				return fmt.Errorf("unmarshal recommendation trace: %w", err)
			}
		}
		if d := dayByID[dayID]; d != nil {
			d.Stops = append(d.Stops, s)
		}
	}
	return stopRows.Err()
}

// rowScanner abstracts pgx.Row and pgx.Rows for scanTrip.
type rowScanner interface {
	Scan(dest ...any) error
}

// tripColumns is what scanTrip reads, in order.
const tripColumns = `id, user_id, city_id, city_name, title, constraints, version,
		       source_session_id, is_public, share_code, created_at, updated_at,
		       visibility, share_details, copied_from_trip_id, start_date, end_date,
		       saved_at, deleted_at, finished_at`

func scanTrip(row rowScanner) (*Trip, error) {
	var (
		t               Trip
		constraintsJSON []byte
	)
	if err := row.Scan(&t.ID, &t.UserID, &t.CityID, &t.CityName, &t.Title, &constraintsJSON,
		&t.Version, &t.SourceSessionID, &t.IsPublic, &t.ShareCode, &t.CreatedAt, &t.UpdatedAt,
		&t.Visibility, &t.ShareDetails, &t.CopiedFromTripID, &t.StartDate, &t.EndDate, &t.SavedAt, &t.DeletedAt, &t.FinishedAt); err != nil {
		return nil, err
	}
	if len(constraintsJSON) > 0 {
		if err := json.Unmarshal(constraintsJSON, &t.Constraints); err != nil {
			return nil, fmt.Errorf("unmarshal constraints: %w", err)
		}
	}
	return &t, nil
}

// insertCities writes a trip's cities in one batched round trip.
func insertCities(ctx context.Context, tx pgx.Tx, t *Trip) error {
	if len(t.Cities) == 0 {
		return nil
	}
	b := &pgx.Batch{}
	for i := range t.Cities {
		c := &t.Cities[i]
		b.Queue(`
			INSERT INTO trip_cities (trip_id, order_index, city_name, city_id, session_id, nights)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			t.ID, c.OrderIndex, c.CityName, c.CityID, c.SessionID, c.Nights)
	}
	br := tx.SendBatch(ctx, b)
	for range t.Cities {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return fmt.Errorf("insert city: %w", err)
		}
	}
	if err := br.Close(); err != nil {
		return fmt.Errorf("insert city: %w", err)
	}
	return nil
}

// loadCities populates t.Cities in visiting order.
func (r *repository) loadCities(ctx context.Context, t *Trip) error {
	rows, err := r.db.Query(ctx, `
		SELECT order_index, city_name, city_id, session_id, nights
		FROM trip_cities WHERE trip_id = $1 ORDER BY order_index`, t.ID)
	if err != nil {
		return fmt.Errorf("load cities: %w", err)
	}
	defer rows.Close()
	t.Cities = nil
	for rows.Next() {
		var c TripCity
		if err := rows.Scan(&c.OrderIndex, &c.CityName, &c.CityID, &c.SessionID, &c.Nights); err != nil {
			return fmt.Errorf("scan city: %w", err)
		}
		t.Cities = append(t.Cities, c)
	}
	return rows.Err()
}

// loadPlan populates t.Stays and t.Flights. Dates come with the trip row.
func (r *repository) loadPlan(ctx context.Context, t *Trip) error {
	rows, err := r.db.Query(ctx, `
		SELECT id, city_name, poi_id, name, star_rating, check_in, check_out, booking_url,
		       lat, lon, address, price_note
		FROM trip_stays WHERE trip_id = $1 ORDER BY check_in NULLS LAST, city_name`, t.ID)
	if err != nil {
		return fmt.Errorf("load stays: %w", err)
	}
	t.Stays = nil
	for rows.Next() {
		var s TripStay
		if err := rows.Scan(&s.ID, &s.CityName, &s.POIID, &s.Name, &s.StarRating, &s.CheckIn, &s.CheckOut, &s.BookingURL,
			&s.Lat, &s.Lon, &s.Address, &s.PriceNote); err != nil {
			rows.Close()
			return fmt.Errorf("scan stay: %w", err)
		}
		t.Stays = append(t.Stays, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load stays: %w", err)
	}

	rows, err = r.db.Query(ctx, `
		SELECT id, origin_name, origin_iata, destination_name, destination_iata, depart_date, return_date,
		       passengers, cabin, links, carrier, flight_no, price_text, notes
		FROM trip_flights WHERE trip_id = $1 ORDER BY depart_date, created_at`, t.ID)
	if err != nil {
		return fmt.Errorf("load flights: %w", err)
	}
	defer rows.Close()
	t.Flights = nil
	for rows.Next() {
		var (
			f         TripFlight
			cabin     int32
			linksJSON []byte
		)
		if err := rows.Scan(&f.ID, &f.Origin.Name, &f.Origin.IATA, &f.Destination.Name, &f.Destination.IATA,
			&f.DepartDate, &f.ReturnDate, &f.Passengers, &cabin, &linksJSON,
			&f.Carrier, &f.FlightNo, &f.PriceText, &f.Notes); err != nil {
			return fmt.Errorf("scan flight: %w", err)
		}
		f.Cabin = flights.Cabin(cabin)
		if err := json.Unmarshal(linksJSON, &f.Links); err != nil {
			return fmt.Errorf("unmarshal flight links: %w", err)
		}
		t.Flights = append(t.Flights, f)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rebuildFlightLinks(t.Flights, r.links)
	return nil
}

// rebuildFlightLinks replaces each flight's stored links with ones built now
// from its query. A nil provider leaves them as stored.
func rebuildFlightLinks(fs []TripFlight, p flights.Provider) {
	if p == nil {
		return
	}
	for i := range fs {
		fs[i].Links = p.Links(FlightQuery(fs[i]))
	}
}

// SessionTrips finds the trip a chat conversation produced, for a chat
// platform that knows the conversation but not the trip (Telegram).
type SessionTrips interface {
	LatestForSession(ctx context.Context, userID, sessionID uuid.UUID) (*Trip, error)
}

// Provenance tells a chat draft nobody touched from a trip someone edited.
// saved_at alone cannot: un-keeping a trip (SetKept false, removing a legacy
// bookmark) sets it back to NULL whatever was done to the trip meanwhile.
type Provenance interface {
	// OnlyChatSaves reports whether the trip has versions, every one of them
	// a "chat" save, and no marks, walked days or comments.
	OnlyChatSaves(ctx context.Context, tripID uuid.UUID) (bool, error)
}

// NewProvenance is the Postgres Provenance.
func NewProvenance(db *pgxpool.Pool, logger *slog.Logger) Provenance {
	return &repository{db: db, logger: logger.With(slog.String("component", "trip-provenance"))}
}

// OnlyChatSaves is true when every snapshot of the trip has source "chat"
// and the traveller left nothing beside it: no marked stop, no walked day,
// no comment, no journal diary, no photo. Those live outside the snapshots,
// and a save that replaces the days loses them (a day's completed_at goes
// with its row; marks, comments, diaries and photo pins are keyed by day or
// stop id). A photo counts from its upload, before it is confirmed; photos
// are deleted outright, so there is no deleted_at to skip. A lock needs no
// clause: it is saved with its own "lock" snapshot. A trip with no
// snapshots is not: there is nothing to vouch for it. Snapshots from before
// migration 0141 read "save", so they count as edits.
func (r *repository) OnlyChatSaves(ctx context.Context, tripID uuid.UUID) (bool, error) {
	var only bool
	err := r.db.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM trip_snapshots WHERE trip_id = $1)
		   AND NOT EXISTS (SELECT 1 FROM trip_snapshots WHERE trip_id = $1 AND source <> 'chat')
		   AND NOT EXISTS (SELECT 1 FROM trip_stop_marks WHERE trip_id = $1)
		   AND NOT EXISTS (SELECT 1 FROM trip_days WHERE trip_id = $1 AND completed_at IS NOT NULL)
		   AND NOT EXISTS (SELECT 1 FROM trip_comments WHERE trip_id = $1)
		   AND NOT EXISTS (SELECT 1 FROM trip_day_diaries WHERE trip_id = $1)
		   AND NOT EXISTS (SELECT 1 FROM trip_photos WHERE trip_id = $1)`,
		tripID).Scan(&only)
	if err != nil {
		return false, fmt.Errorf("trip provenance: %w", err)
	}
	return only, nil
}

// NewSessionTrips is the Postgres SessionTrips.
func NewSessionTrips(db *pgxpool.Pool, logger *slog.Logger) SessionTrips {
	return &repository{db: db, logger: logger.With(slog.String("component", "trip-session-lookup"))}
}

// LatestForSession is the user's most recently edited trip generated in
// sessionID, or ErrNotFound. A session is a trip's own
// (trips.source_session_id) or the session of one of a multi-city trip's
// cities (trip_cities.session_id), so opening any city of a route finds the
// route's trip.
func (r *repository) LatestForSession(ctx context.Context, userID, sessionID uuid.UUID) (*Trip, error) {
	var id uuid.UUID
	err := r.db.QueryRow(ctx, `
		SELECT t.id FROM trips t
		WHERE t.user_id = $1 AND t.deleted_at IS NULL
		  AND (t.source_session_id = $2
		       OR EXISTS (SELECT 1 FROM trip_cities c WHERE c.trip_id = t.id AND c.session_id = $3))
		ORDER BY t.updated_at DESC LIMIT 1`, userID, sessionID.String(), sessionID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("trip for session: %w", err)
	}
	return r.GetTrip(ctx, id, userID)
}

// bookmarkCityWindow is how recent a draft must be for a bookmark with no
// session to be matched to it by city name.
const bookmarkCityWindow = 24 * time.Hour

// KeepForBookmark keeps the trip a legacy BookmarkItinerary call refers to.
// With a session it is that session's latest trip; otherwise the newest draft
// for the city edited in the last 24 hours. No match is nil, nil: the caller
// has nothing to keep, which is not an error.
func (r *repository) KeepForBookmark(ctx context.Context, userID uuid.UUID, sessionID *uuid.UUID, cityName string) (*uuid.UUID, error) {
	var id uuid.UUID
	switch {
	case sessionID != nil:
		t, err := r.LatestForSession(ctx, userID, *sessionID)
		if errors.Is(err, ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		id = t.ID
	case strings.TrimSpace(cityName) != "":
		err := r.db.QueryRow(ctx, `
			SELECT id FROM trips
			WHERE user_id = $1 AND saved_at IS NULL AND deleted_at IS NULL
			  AND lower(city_name) = lower($2) AND updated_at >= $3
			ORDER BY updated_at DESC LIMIT 1`,
			userID, strings.TrimSpace(cityName), time.Now().Add(-bookmarkCityWindow)).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("draft for city: %w", err)
		}
	default:
		return nil, nil
	}
	if _, err := r.SetKept(ctx, id, userID, true); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &id, nil
}

// stopDone is trip_stop_marks.status for a stop the traveller saw
// (gamification.StopDone).
const stopDone = 2

// EveryStop reports whether the trip is stamped finished, has a stop, and
// every stop is done. It is gamification.TripState.EveryStop for a trip read
// here.
func (t *Trip) EveryStop() bool {
	if t.FinishedAt == nil {
		return false
	}
	seen := false
	for _, d := range t.Days {
		for _, s := range d.Stops {
			if s.Status != stopDone {
				return false
			}
			seen = true
		}
	}
	return seen
}

// AdoptOutcome is what AdoptBookmark did.
type AdoptOutcome int

const (
	// AdoptSourceGone: no trip, and nothing to build one from.
	AdoptSourceGone AdoptOutcome = iota
	// AdoptConverted: the rebuilt trip was written.
	AdoptConverted
	// AdoptExisting: the bookmark's session already had a trip.
	AdoptExisting
	// AdoptTripDeleted: the user deleted that trip, so none is built.
	AdoptTripDeleted
)

// AdoptBookmark gives the user's legacy bookmark its kept trip and returns the
// trip's id (uuid.Nil when it has none).
//
// sessionID is the bookmark's chat session and rebuilt the trip built from it;
// either may be nil. A trip the session already has, matched as
// LatestForSession matches it, always wins over rebuilt, and a draft among
// them is kept. A deleted one is respected: opening an old bookmark must not
// bring back a trip its owner threw away.
//
// The new trip carries the session, which is how shipped clients and
// TripsForBookmarks recognise the bookmark as its twin. The bookmark row stays,
// so its shares and list entries keep working. saved_at is the bookmark's own
// date, so the trip takes the bookmark's place in the saved list.
//
// ErrNotFound when the bookmark is missing or somebody else's.
func (r *repository) AdoptBookmark(ctx context.Context, userID, bookmarkID uuid.UUID, sessionID *uuid.UUID, rebuilt *Trip) (uuid.UUID, AdoptOutcome, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return uuid.Nil, AdoptSourceGone, fmt.Errorf("adopt bookmark: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The row lock makes a second open of the same bookmark wait for the first.
	var bookmarkedAt time.Time
	err = tx.QueryRow(ctx, `
		SELECT created_at FROM user_saved_itineraries WHERE id = $1 AND user_id = $2 FOR UPDATE`,
		bookmarkID, userID).Scan(&bookmarkedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, AdoptSourceGone, ErrNotFound
	}
	if err != nil {
		return uuid.Nil, AdoptSourceGone, fmt.Errorf("adopt bookmark: %w", err)
	}
	if sessionID == nil {
		return uuid.Nil, AdoptSourceGone, nil
	}
	// One chat can have been bookmarked twice, which two row locks do not order.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		"adopt-bookmark:"+userID.String()+":"+sessionID.String()); err != nil {
		return uuid.Nil, AdoptSourceGone, fmt.Errorf("adopt bookmark: %w", err)
	}

	var (
		id      uuid.UUID
		deleted bool
	)
	err = tx.QueryRow(ctx, `
		SELECT t.id, t.deleted_at IS NOT NULL FROM trips t
		WHERE t.user_id = $1
		  AND (t.source_session_id = $2
		       OR EXISTS (SELECT 1 FROM trip_cities c WHERE c.trip_id = t.id AND c.session_id = $3))
		ORDER BY (t.deleted_at IS NOT NULL), t.updated_at DESC LIMIT 1`,
		userID, sessionID.String(), *sessionID).Scan(&id, &deleted)
	outcome := AdoptExisting
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if rebuilt == nil {
			return uuid.Nil, AdoptSourceGone, nil
		}
		if err := CreateTripTx(ctx, tx, rebuilt); err != nil {
			return uuid.Nil, AdoptSourceGone, fmt.Errorf("adopt bookmark: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE trips SET saved_at = $2 WHERE id = $1`, rebuilt.ID, bookmarkedAt); err != nil {
			return uuid.Nil, AdoptSourceGone, fmt.Errorf("adopt bookmark: %w", err)
		}
		id, outcome = rebuilt.ID, AdoptConverted
	case err != nil:
		return uuid.Nil, AdoptSourceGone, fmt.Errorf("adopt bookmark: %w", err)
	case deleted:
		return uuid.Nil, AdoptTripDeleted, nil
	default:
		if _, err := tx.Exec(ctx, `
			UPDATE trips SET saved_at = $2, updated_at = NOW() WHERE id = $1 AND saved_at IS NULL`, id, bookmarkedAt); err != nil {
			return uuid.Nil, AdoptSourceGone, fmt.Errorf("adopt bookmark: %w", err)
		}
	}

	// A bookmark saved without its session is recognised as the trip's twin
	// only once it has one. The session may be gone while its trip is not.
	if _, err := tx.Exec(ctx, `
		UPDATE user_saved_itineraries SET session_id = $2
		WHERE id = $1 AND session_id IS NULL AND EXISTS (SELECT 1 FROM chat_sessions WHERE id = $2)`,
		bookmarkID, *sessionID); err != nil {
		return uuid.Nil, AdoptSourceGone, fmt.Errorf("adopt bookmark: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return uuid.Nil, AdoptSourceGone, fmt.Errorf("adopt bookmark: %w", err)
	}
	return id, outcome, nil
}

// BookmarkRef is what a legacy bookmark row (user_saved_itineraries) says
// about the trip it saved.
type BookmarkRef struct {
	SessionID *uuid.UUID
	CityID    *uuid.UUID
	CreatedAt time.Time
}

// TripsForBookmarks is KeepForBookmark inverted (ruling R14): for each legacy
// bookmark row, the trip that bookmark refers to, or nil. One query for all
// rows, so every bookmark shim (delete, list dedupe) shares one rule.
//
//   - A row with a session is matched by the session alone, as
//     LatestForSession matches it: the user's most recently edited live trip
//     whose own session, or one of whose cities' sessions, it is.
//   - A row without one is matched by city: the user's live kept trip in the
//     row's city (trips.city_id is the row's primary_city_id, or the trip's
//     city name is that city's name, case-insensitively) whose saved_at is
//     within bookmarkCityWindow of the row's created_at either way, nearest
//     first. A dual-mode bookmark writes its row just before it keeps the
//     trip, so the window is symmetric. A row with no city matches nothing.
//
// Each row matches at most one trip.
func (r *repository) TripsForBookmarks(ctx context.Context, userID uuid.UUID, refs []BookmarkRef) ([]*uuid.UUID, error) {
	out := make([]*uuid.UUID, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	sessions := make([]pgtype.UUID, len(refs))
	cities := make([]pgtype.UUID, len(refs))
	created := make([]time.Time, len(refs))
	for i, b := range refs {
		if b.SessionID != nil {
			sessions[i] = pgtype.UUID{Bytes: *b.SessionID, Valid: true}
		}
		if b.CityID != nil {
			cities[i] = pgtype.UUID{Bytes: *b.CityID, Valid: true}
		}
		created[i] = b.CreatedAt
	}
	rows, err := r.db.Query(ctx, `
		SELECT b.ord, COALESCE(s.id, c.id)
		FROM unnest($2::uuid[], $3::uuid[], $4::timestamptz[]) WITH ORDINALITY AS b(session_id, city_id, created_at, ord)
		LEFT JOIN LATERAL (
			SELECT t.id FROM trips t
			WHERE b.session_id IS NOT NULL
			  AND t.user_id = $1 AND t.deleted_at IS NULL
			  AND (t.source_session_id = b.session_id::text
			       OR EXISTS (SELECT 1 FROM trip_cities tc WHERE tc.trip_id = t.id AND tc.session_id = b.session_id))
			ORDER BY t.updated_at DESC LIMIT 1
		) s ON TRUE
		LEFT JOIN LATERAL (
			SELECT t.id FROM trips t
			WHERE b.session_id IS NULL AND b.city_id IS NOT NULL
			  AND t.user_id = $1 AND t.deleted_at IS NULL AND t.saved_at IS NOT NULL
			  AND (t.city_id = b.city_id
			       OR lower(t.city_name) = (SELECT lower(ci.name) FROM cities ci WHERE ci.id = b.city_id))
			  AND abs(extract(epoch FROM t.saved_at - b.created_at)) <= $5
			ORDER BY abs(extract(epoch FROM t.saved_at - b.created_at)), t.id LIMIT 1
		) c ON TRUE`,
		userID, sessions, cities, created, bookmarkCityWindow.Seconds())
	if err != nil {
		return nil, fmt.Errorf("trips for bookmarks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			ord int64
			id  pgtype.UUID
		)
		if err := rows.Scan(&ord, &id); err != nil {
			return nil, fmt.Errorf("trips for bookmarks: %w", err)
		}
		if id.Valid && ord >= 1 && int(ord) <= len(out) {
			tid := uuid.UUID(id.Bytes)
			out[ord-1] = &tid
		}
	}
	return out, rows.Err()
}
