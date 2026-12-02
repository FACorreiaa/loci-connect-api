# Trip Tracking Phase 1 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make Trip the one itinerary. This phase adds:
- a kept flag (`saved_at`);
- rename, soft delete and restore;
- add and remove days;
- server-side stop notes;
- version history and restore;
- bookmark dual-write and shims.

It ships as proto v5.58.0 plus server changes.

**Architecture:**
- New columns on `trips`, `trip_stops` and `trip_snapshots`.
- `writeTrip` stamps `saved_at` itself, from a transient `ChangeSource` on `Trip`. Chat auto-saves stay drafts; every other write keeps the trip.
- The new TripService RPCs live in a new `handler_tracking.go`. RPCs that change days or stops go through the existing `Handler.mutate`. Keep and delete are single UPDATEs that don't bump `version`.
- Soft delete is a `deleted_at IS NULL` filter at every `FROM trips` reader. A sweeper purges deleted trips after 30 days.

**Tech Stack:** Go, Connect, pgx/v5, goose migrations, Postgres (testcontainers via `internal/testsupport`), buf.

**Spec:** `/Users/fernandocorreia/.claude/plans/synchronous-skipping-taco.md` (Phase 1 section, plus Owner decisions).

## Global Constraints

- **Migrations:** goose `-- +goose Up` / `StatementBegin` format, as in `pkg/db/migrations/0137_checker_proposals.up.sql`. The next free number is **0139** (0138 is taken by `drop_timescaledb_and_tiger`).
- **Proto is additive only.** New field numbers: `TripDraft` 25, `TripStop` 18, `ListTripsRequest` 3.
- **Proto release:** tag `v5.58.0`. Check the tag contains `saved_at` before running `go get`. SSH push fails on this machine, so push over HTTPS with `git -c credential.helper='!gh auth git-credential'`.
- **No new dependencies.**
- **Integration tests:** `//go:build integration`, package `trip`, using the `testTripDB`, `newTripUser(t, email)` and `as(uid)` helpers. Run with `go test -tags=integration -p 1 -count=1`. They need Docker.
- **Owner decisions:**
  - Editing a draft keeps it (auto-keep).
  - Chat auto-saves are drafts.
  - "Latest saved" means the newest `saved_at`.
  - Unmatched bookmarks are handled in Phase 5, not here.
- **`BOOKMARK_SHIM_MODE`** takes `legacy`, `dual` or `trips`, default `legacy`. Infra sets the real value after the image is promoted.
- **Work on branches:** `feat/trip-tracking` in proto and in server, never on `main`.

## Review Focus

1. **Old clients calling `ListTrips` with no filter must never see deleted trips.** Pinned in Task 3.
2. **A deleted trip must not open from a share link, the friend feed, a member's list, the calendar or Ask Loci's `list_trips`.** Pinned in Task 4.
3. **Removing the last remaining day is refused** (InvalidArgument), not left as an empty trip. Pinned in Task 5.
4. **Restoring a version from before a day was added or removed keeps `end_date` in step with the day count** on a dated trip. Pinned in Task 6.
5. **A chat turn that re-saves a session's draft must not keep it.** Only non-chat writes keep. Pinned in Task 2.
6. **An old client's full `SaveTrip` (no `user_note` field) must not wipe notes.** Restore must not move the trip's dates. Pinned in Tasks 2 and 6.

---

### Task 1: Proto v5.58.0

**Files:**
- Modify: `loci-connect-proto/proto/loci/trip/trip.proto`
- Modify: `loci-connect-proto/proto/loci/itinerary/itinerary.proto` (deprecate the bookmark RPCs)
- Regenerate: `loci-connect-proto/gen/**` (`buf generate`)

**Interfaces:** produces these Go types in package `tripv1`. Later tasks rely on them.

**Fields:**
- `TripDraft.saved_at = 25`: `optional google.protobuf.Timestamp`, read-only. Null means the trip is a draft.
- `TripStop.user_note = 18`: `string`, the traveller's own note. This is separate from `notes`, which holds the AI rationale.
- `enum TripListFilter`:
  - `TRIP_LIST_FILTER_UNSPECIFIED = 0`: every non-deleted trip.
  - `TRIP_LIST_FILTER_KEPT = 1`
  - `TRIP_LIST_FILTER_DRAFTS = 2`
  - `TRIP_LIST_FILTER_DELETED = 3`: owner only; ignores `include_member`.
- `ListTripsRequest.filter = 3`.
- `message TripVersion`: `int64 version = 1`, `google.protobuf.Timestamp created_at = 2`, `string source = 3`, `string summary = 4`.

**RPCs:**

| RPC | Request | Returns |
|---|---|---|
| `SetTripKept` | `{trip_id, bool kept}` | `TripDraft` |
| `RenameTrip` | `{trip_id, int64 base_version, string title}` (title min 1, max 120) | `TripDraft` |
| `DeleteTrip` | `{trip_id}` | `DeleteTripResponse {}` |
| `RestoreDeletedTrip` | `{trip_id}` | `TripDraft` |
| `AddDay` | `{trip_id, int64 base_version, optional string after_day_id}` (no `after_day_id` appends) | `TripDraft` |
| `RemoveDay` | `{trip_id, int64 base_version, string day_id}` | `TripDraft` |
| `SetStopNote` | `{trip_id, int64 base_version, string stop_id, string note}` (max 2000) | `TripDraft` |
| `ListTripVersions` | `{trip_id, loci.common.PaginationRequest pagination}` | `{repeated TripVersion versions, loci.common.PaginationMetadata pagination}` |
| `GetTripVersion` | `{trip_id, int64 version}` | `TripDraft` |
| `RestoreTripVersion` | `{trip_id, int64 version, int64 base_version}` | `TripDraft` |

**Validation and deprecations:**
- Validate every `trip_id`, `day_id` and `stop_id` with `(buf.validate.field).string.uuid = true`, matching neighbouring requests.
- In `itinerary.proto`, set `option deprecated = true;` on the bookmark RPCs (`BookmarkItinerary`, `GetUserItineraries`, `GetItinerary`, `UpdateItinerary`, `DeleteBookmark`), with a comment "use TripService kept trips".

- [ ] **Step 1:** In `loci-connect-proto`, check out `main` and create a branch:
  ```bash
  git checkout -b feat/trip-tracking
  ```
- [ ] **Step 2:** Add the fields, enum, messages and RPCs above. Copy the neighbouring request style (`MoveStopRequest`).
- [ ] **Step 3:** Run `buf lint && buf breaking --against '.git#branch=main' && buf generate`. Expected: no lint errors, no breaking changes, and only new symbols in `gen/`.
- [ ] **Step 4:** Check the generated headers. The `protoc-gen-go` version must match the version `buf.gen.yaml` pins. Revert any unrelated churn.
- [ ] **Step 5:** Build iOS against the regenerated protos. iOS builds from the local `../../loci-connect-proto` checkout, so new RPCs can break Swift conformers:
  ```bash
  cd ../loci-ios/loci && xcodebuild -project loci.xcodeproj -scheme "loci Beta" -destination 'generic/platform=iOS Simulator' build
  ```
  Expected: `BUILD SUCCEEDED`.
- [ ] **Step 6:** Commit with explicit paths only: `git add proto/loci/trip/trip.proto proto/loci/itinerary/itinerary.proto gen/`. The tree has unrelated tracked `.build/` deletions that must stay out. Message: `feat(trip): kept flag, rename, delete, days, notes, version history`. Push over HTTPS and open a PR.
- [ ] **Step 7:** Release, once the owner has merged the PR:
  1. `git checkout main && git pull`
  2. Confirm `git log -1 --stat` includes `trip.proto`.
  3. Check that the `v5.58.0` tag is free.
  4. Run `make release VERSION=v5.58.0`. The tag push goes over HTTPS; `buf push` needs BSR auth.
  5. Verify with `git tag --contains HEAD`.

**Dev note:** until the tag exists, the server builds against an uncommitted `go.work` (`go work init . ../loci-connect-proto`). Task 9 removes it.

---

### Task 2: Migrations and kept/notes/snapshot-meta plumbing in `writeTrip`

**Files:**
- Create migrations:
  - `pkg/db/migrations/0139_trip_kept_deleted.{up,down}.sql`
  - `0140_trip_stop_user_note.{up,down}.sql`
  - `0141_trip_snapshot_meta.{up,down}.sql`
  - `0142_trip_kept_backfill.{up,down}.sql`
- Modify: `internal/domain/trip/repository.go` (`Trip`, `TripStop`, `tripColumns`, `scanTrip`, `writeTrip`, `insertDays`, `loadDays`, `insertSnapshot`, `SetShare`, new `carryUserNotes`)
- Modify: `internal/domain/trip/plan_repository.go` (the `SavePlan` UPDATE and its lock query)
- Modify: `internal/domain/trip/sharing.go:187` (the visibility UPDATE)
- Test: `internal/domain/trip/kept_integration_test.go`

**Interfaces:**
- Produces fields on `Trip`:
  - `SavedAt *time.Time`, read-only from the DB.
  - `DeletedAt *time.Time`.
  - `ChangeSource string`, tagged `json:"-"`. One of `"chat"`, `"editor"`, `"restore"`, `"rename"`, `"assistant"`; empty means `"save"`.
  - `ChangeSummary string`, tagged `json:"-"`.
  - `ActorID *uuid.UUID`, tagged `json:"-"`.
  - unexported `dayDelta int`: the change in day count from this edit. Set by Task 5 and Task 6.
- Produces `TripStop.UserNote string`.

**Migrations:**

| Migration | Up |
|---|---|
| 0139 | `ALTER TABLE trips ADD COLUMN saved_at TIMESTAMPTZ NULL, ADD COLUMN deleted_at TIMESTAMPTZ NULL;`<br>`CREATE INDEX idx_trips_kept ON trips (user_id, saved_at DESC) WHERE saved_at IS NOT NULL AND deleted_at IS NULL;` |
| 0140 | `ALTER TABLE trip_stops ADD COLUMN user_note TEXT NOT NULL DEFAULT '';` |
| 0141 | `ALTER TABLE trip_snapshots ADD COLUMN source TEXT NOT NULL DEFAULT 'save', ADD COLUMN summary TEXT NOT NULL DEFAULT '', ADD COLUMN actor_id UUID NULL;` |

**0142 backfill:** `UPDATE trips SET saved_at = updated_at WHERE saved_at IS NULL AND NOT (<untouched draft>)`. An untouched draft is all of:
- `version = 1`;
- `source_session_id IS NOT NULL`;
- `start_date IS NULL`;
- `visibility = 1`;
- no `trip_stays` row;
- no `trip_flights` row;
- no `trip_members` row;
- no `user_saved_itineraries` row with `session_id::text = trips.source_session_id`.

**Down migrations:**
- 0139: drop both columns and the index.
- 0140 and 0141: drop the columns.
- 0142: no-op, with a comment.

**Steps:**
- [ ] **Step 1: Write failing tests** in `kept_integration_test.go`:
  - `TestNewTripIsKeptUnlessChat`: `SaveTrip(&Trip{…}, 0)` → `SavedAt != nil`. The same with `ChangeSource: "chat"` → `SavedAt == nil`.
  - `TestEditKeepsDraft`: save a chat draft, then save it again with `ChangeSource: "editor"` → `SavedAt != nil`. Save again → `SavedAt` is unchanged (equal timestamps).
  - `TestChatResaveStaysDraft`: save a chat draft, then re-save with `ChangeSource: "chat"` → `SavedAt == nil`. *(Review Focus 5.)*
  - `TestUserNoteRoundTrips`: a stop with `UserNote: "book ahead"` comes back from `GetTrip` with the same note.
  - `TestPlanWriteKeepsDraft`: `SetDates`, `SetStay` or `AddFlight` on a chat draft → `SavedAt != nil`.
  - `TestShareKeepsDraft`: changing the visibility of a chat draft away from private → `SavedAt != nil`.
  - `TestOldClientSaveKeepsUserNote`: set a stop's note with `ChangeSource: "note"`, then `SaveTrip` the trip with `UserNote: ""` on that stop and `ChangeSource` empty → the note is still stored.
  - `TestSaveDeletedTripNotFound`: set `deleted_at` by SQL, then `SaveTrip` (existing) → `ErrNotFound`, and `SavePlan` → `ErrNotFound`.
  - `TestSnapshotMetaAndPrune`: 55 saves → `SELECT count(*) FROM trip_snapshots WHERE trip_id=$1` = 50. The newest row has the `source` and `summary` from the last save.
- [ ] **Step 2:** Run `go test -tags=integration -p 1 -count=1 ./internal/domain/trip/ -run 'Kept|Draft|UserNote|SnapshotMeta'`. Expected: compile FAIL (unknown fields).
- [ ] **Step 3:** Write the four migrations.
- [ ] **Step 4:** Implement in `repository.go`:
  - Add `saved_at, deleted_at` to the end of `tripColumns` and scan them.
  - **INSERT** sets `saved_at = CASE WHEN $9 THEN NOW() END`, where `$9 = t.ChangeSource != "chat"`.
  - **UPDATE** adds `saved_at = CASE WHEN $7 THEN COALESCE(saved_at, NOW()) ELSE saved_at END` and returns `saved_at`.
  - The client never writes `saved_at`.
  - **`user_note` is server-owned**, like `carryPins`. New `carryUserNotes(ctx, tx, t)` runs before the days are deleted. It copies the stored `user_note` onto every incoming stop whose id the trip owned, unless `t.ChangeSource == "note"`. Then `insertDays` writes `user_note` and `loadDays` reads it.
  - The `FOR UPDATE` lock queries in `writeTrip` and `SavePlan` gain `AND deleted_at IS NULL`.
  - **Auto-keep** also fires in three more writes, each adding `saved_at = COALESCE(saved_at, NOW())`:
    - the `SavePlan` UPDATE (dates, stays and flights are user actions);
    - the `SetShare` UPDATE;
    - the `sharing.go` visibility UPDATE, when the new visibility is not private.
  - `insertSnapshot` writes `source` (`ChangeSource`, or `"save"` when empty), `summary` and `actor_id`, then runs `DELETE FROM trip_snapshots WHERE trip_id=$1 AND version <= $2 - 50`.
- [ ] **Step 5:** Re-run the Step 2 command. Expected: PASS. Then run `go test ./internal/domain/trip/...` (unit). Expected: PASS.
- [ ] **Step 6:** Commit (`feat(trip): kept flag, stop user notes, snapshot metadata`).

---

### Task 3: Repository tracking methods and the list filter

**Files:**
- Modify: `internal/domain/trip/repository.go`
- Modify: `internal/domain/trip/members.go` (`ListWithMember`)
- `ListTrips` callers (`assistant`, `calendar`, `hotelcompare`, `cmd/api/news_adapters.go`) stay unchanged. Through `ListTrips` they automatically stop seeing deleted trips.
- Test: `internal/domain/trip/tracking_integration_test.go`

**Interfaces:**

Produced in package `trip`:

```go
type ListFilter int
const (ListAll ListFilter = iota; ListKept; ListDrafts; ListDeleted)

ListTripsFiltered(ctx, userID uuid.UUID, filter ListFilter, limit, offset int) ([]*Trip, int, error)
// ListTrips keeps its signature and becomes ListTripsFiltered(…, ListAll, …), so existing fakes still compile
SetKept(ctx, id, userID uuid.UUID, kept bool) (*Trip, error)       // no version bump; updated_at = NOW()
SoftDelete(ctx, id, userID uuid.UUID) error                        // deleted_at = NOW(); ErrNotFound if not owner/absent/already deleted
RestoreDeleted(ctx, id, userID uuid.UUID) (*Trip, error)           // deleted_at = NULL; ErrNotFound unless deleted <30d
ListVersions(ctx, id, userID uuid.UUID, limit, offset int) ([]TripVersion, int, error)
GetVersion(ctx, id, userID uuid.UUID, version int64) (*Trip, error) // unmarshals trip_snapshots.data
type TripVersion struct { Version int64; CreatedAt time.Time; Source, Summary string }
```

All of these are added to the `Repository` interface. `ListTrips` keeps its signature, so the existing fakes in the `assistant`, `calendar` and `hotelcompare` tests still compile.

**Behaviour:**
- `GetTrip` and `LatestForSession` gain `AND deleted_at IS NULL`.
- `ListAll` means not deleted.
- `ListKept`: `saved_at IS NOT NULL`, ordered by `saved_at DESC`.
- `ListDrafts`: `saved_at IS NULL`.
- `ListDeleted`: deleted less than 30 days ago, ordered by `deleted_at DESC`.

**Steps:**
- [ ] **Step 1: Write failing tests:**
  - `TestListFilters`: a kept trip, a draft and a deleted trip → `ListAll` has 2 and no deleted trip *(Review Focus 1)*; `ListKept` = [kept]; `ListDrafts` = [draft]; `ListDeleted` = [deleted].
  - `TestKeptOrderIsSavedAt`: keep A, then keep B, then edit A → `ListKept` = [B, A] (keep order, not edit order).
  - `TestSetKeptNoVersionBump`: `version` is unchanged after `SetKept(true)` and `SetKept(false)`.
  - `TestSoftDeleteAndRestore`: after `SoftDelete`, `GetTrip` → `ErrNotFound`, and `LatestForSession` → `ErrNotFound`. After `RestoreDeleted`, `GetTrip` succeeds. A second `SoftDelete` by another user → `ErrNotFound`.
  - `TestVersions`: three saves → `ListVersions` returns versions 3, 2, 1. `GetVersion(1).Days` equals the first save's days.
- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement. Give `ListWithMember` a `filter ListFilter` parameter and the same filter clause on `t.`; `ListDeleted` ignores members.
- [ ] **Step 4:** Run `go build ./... && go vet -tags=integration ./... && go test -tags=integration -p 1 -count=1 ./internal/domain/trip/ -run 'ListFilters|KeptOrder|SetKept|SoftDelete|Versions'`. Expected: PASS.
- [ ] **Step 5:** Commit (`feat(trip): kept/draft/deleted filters, soft delete, version reads`).

---

### Task 4: Soft-delete filter at every trips reader, plus the purge sweeper

**Files:**

Add `deleted_at IS NULL`, as `t.deleted_at IS NULL` where the query aliases the table, to every query that reads `FROM trips` or `JOIN trips` in:
- `internal/domain/journal/repository.go`
- `recap/repository.go`, `recap/repository_year.go`
- `achievements/repository.go`
- `gamification/repository.go`
- `tripbrief/repository.go`
- `travelhistory/repository.go`, `travelhistory/backfill.go`
- `social/feed_repository.go`, `social/repository.go`
- `retrieval/history.go`
- `trip/plan_repository.go`, `trip/members.go`, `trip/sharing.go`, `trip/checklist_repository.go`, `trip/stop_check_runner.go`
- `userdata/export.go`

**Create:**
- `internal/domain/trip/purge.go`: a `Purger` that copies the shape of `journal/sweeper.go` (`Run(ctx) error`, `tick`, and a `Locker` for single-replica runs).
- Test: `internal/domain/trip/softdelete_integration_test.go`.

**Interfaces:**
- Produces `NewPurger(db *pgxpool.Pool, lock Locker, log *slog.Logger) *Purger`. `Locker` is a local interface with the same shape as `journal.Locker` (`TryLock(ctx) (unlock func(), err error)`), satisfied by `pglock.Locker`. Also produces and `(*Purger).Purge(ctx, now time.Time) (int64, error)`. Purge runs `DELETE FROM trips WHERE deleted_at < now - 30 days` and relies on the existing FK cascades.
- Wire `Run` in `cmd/api` next to the journal sweeper.

**Steps:**
- [ ] **Step 1: Write failing tests** in `softdelete_integration_test.go`, all on one trip shared with `VisibilityLink` and with a co-planner, then soft-deleted *(Review Focus 2)*:
  - `GetSharedTrip(share_code)` → NotFound.
  - The friend feed lacks it.
  - The member's `ListWithMember` lacks it.
  - The tripbrief repository's today-trips query lacks it. Find it with `grep -n "FROM trips" internal/domain/tripbrief/repository.go`.
  - `userdata` export lacks it.
  - `TestPurge`: the trip has a copy (`CopyTrip`), a member, a pending `trip_action_proposals` row and a journal entry, with `deleted_at` 31 days ago. After `Purge` the row is gone, the copy survives with `copied_from_trip_id = NULL`, and `Purge` returns 1. A trip with `deleted_at` 29 days ago stays. FKs found: `travel_history` and `copied_from_trip_id` are `ON DELETE SET NULL`. Check every other `REFERENCES trips` is CASCADE; one RESTRICT blocks the whole sweep.
- [ ] **Step 2:** Run. Expected: FAIL.
- [ ] **Step 3:** Add the filters. Check none are missed with:
  ```bash
  grep -rn -e "FROM trips" -e "JOIN trips" internal | grep -v _test.go
  ```
  Every hit must have `deleted_at` within the same query, or a comment saying why it doesn't. The one allowed exception is `Purge` itself.
- [ ] **Step 4:** Run `go test -tags=integration -p 1 -count=1 ./internal/domain/...`. Expected: PASS, with no regressions in the journal, recap, social and trip suites.
- [ ] **Step 5:** Commit (`feat(trip): hide soft-deleted trips everywhere; purge after 30 days`).

---

### Task 5: Day add/remove and stop notes (pure edits)

**Files:**
- Modify: `internal/domain/trip/stop_edits.go`
- Modify: `internal/domain/trip/repository.go` (`writeTrip` calls `followDayCount`)
- Test: `internal/domain/trip/stop_edits_test.go` (unit), plus one case in `tracking_integration_test.go`

**Interfaces:**

```go
func addDay(t *Trip, afterDayID *uuid.UUID) (*TripDay, error)  // new day after afterDayID, or appended; renumbers; Date = prev.Date+1 and later dated days shift +1; t.dayDelta++
func removeDay(t *Trip, dayID uuid.UUID) error                 // drops day + its stops; renumbers; later dated days shift −1; t.dayDelta--; ErrInvalidEdit if last day or len(t.Cities) > 1
func setStopNote(t *Trip, stopID uuid.UUID, note string) error // trims; ErrInvalidEdit if > 2000 runes; ErrStopNotFound; sets t.ChangeSource = "note"
func followDayCount(ctx context.Context, tx pgx.Tx, t *Trip) error // if StartDate and EndDate set and dayDelta != 0: end_date += dayDelta days, never before start_date
```

- `addDay` also returns `ErrInvalidEdit` when `len(t.Cities) > 1`. V1 is single-city only.
- A new day copies its city fields from the day before it.

**Steps:**
- [ ] **Step 1: Write failing unit tests:**
  - `TestAddDayAppends`: 2 days → 3, `DayNumber` 1..3, and the new date is the day-2 date plus 1.
  - `TestAddDayAfterShiftsDates`: insert after day 1 → the old day 2's date moves by +1.
  - `TestRemoveDayRenumbers`: removing the middle of 3 → day numbers 1, 2, and dates shift back.
  - `TestRemoveLastDayRefused`: 1 day → `ErrInvalidEdit` *(Review Focus 3)*.
  - `TestDayOpsRefuseMultiCity`.
  - `TestSetStopNote`: the note is set and trimmed; 2001 runes → `ErrInvalidEdit`.
- [ ] **Step 2:** Write the failing integration test `TestAddDayMovesEndDate`: a dated trip (start 1 Jun, end 2 Jun), `addDay` and save → `EndDate` = 3 Jun.
- [ ] **Step 3:** Run `go test ./internal/domain/trip/ -run 'Day|StopNote'`. Expected: FAIL.
- [ ] **Step 4:** Implement the four functions. Call `followDayCount` in `writeTrip` after `followDayOne`.
  - It shifts the end date by the change in day count; it does not recompute it from `len(Days)`. `applyDates` (`plan.go:61`) doesn't tie the date span to the day count, so a trip may legitimately have more days of dates than planned days.
- [ ] **Step 5:** Run the unit and integration tests. Expected: PASS.
- [ ] **Step 6:** Commit (`feat(trip): add/remove day, stop user notes`).

---

### Task 6: TripService handlers and mappers

**Files:**
- Create: `internal/domain/trip/handler_tracking.go`
- Modify: `internal/domain/trip/mappers.go`:
  - `tripToProto` sets `SavedAt`, and `UserNote` on each stop.
  - `tripFromProto` ignores `saved_at`, since the server owns it.
  - `tripFromProto` does not read `user_note`. Task 2's `carryUserNotes` keeps the stored note, and only `SetStopNote` changes it.
  - Share mappers strip `user_note` exactly where they strip `notes`. Find that place with `grep -n "Notes" sharing.go mappers.go`.
- Modify: `internal/domain/trip/handler.go` (`ListTrips` maps `req.Msg.Filter` to a `ListFilter`)
- Test: `internal/domain/trip/handler_tracking_integration_test.go`

**Interfaces:**
- Consumes: Task 3 repository methods, Task 5 pure edits, and `Handler.mutate`.
- Produces handler methods for each Task 1 RPC:
  - `RenameTrip`, `AddDay`, `RemoveDay`, `SetStopNote`: use `h.mutate`. Each sets `ChangeSource` (`"rename"` or `"editor"`) and `ChangeSummary` (for example `Renamed to "Lisbon weekend"`, `Added day 4`, `Removed day 2`, `Note on Tile Museum`). Rename bumps the version.
  - `SetTripKept`, `DeleteTrip`, `RestoreDeletedTrip`: call the repository directly. No version bump.
  - `ListTripVersions`, `GetTripVersion`: owner only. **`GetTripVersion` returns `tripToProto(snapshot)` directly, never `h.respond`.** `respond` hydrates places and runs stop checks (`stop_places.go:43`), and the checks create checker proposals, so an old version or a deleted trip must not trigger them. `ListTrips` with filter DELETED also maps with `tripToProto`, not `respondAll`.
  - `RestoreTripVersion`:
    1. Load the current trip and check `base_version`; a mismatch is FailedPrecondition.
    2. Load the snapshot.
    3. Set `cur.Days`, `cur.Legs` and `cur.Cities` from the snapshot.
    4. **Re-date the restored days:** when `cur.StartDate != nil`, `day.Date = StartDate + (DayNumber−1)`; otherwise `nil`. Without this, `followDayOne` would move the trip's dates to the snapshot's.
    5. Set `dayDelta = len(snapshot.Days) − len(old cur.Days)`, `ChangeSource = "restore"` and `ChangeSummary = "Restored version N"`.
    6. Save with `SaveTrip`.
    7. Dates, stays, flights, title, visibility and user notes stay as they are now.

**Steps:**
- [ ] **Step 1: Write failing tests:**
  - `TestRenameTripBumpsVersion`.
  - `TestRenameValidates`: empty or 121 characters → InvalidArgument (buf validate plus a handler check).
  - `TestDeleteTripThenRestore`: after `DeleteTrip`, `ListTrips(filter=DELETED)` contains it. After `RestoreDeletedTrip`, `ListTrips()` contains it.
  - `TestRestoreVersionRestoresStops`: v1 has A and B; adding C gives v2; restore v1 gives v3 with stops A and B, the same stop ids as v1, and `ListTripVersions[0].Source == "restore"`.
  - `TestRestoreVersionStaleBase`: returns FailedPrecondition.
  - `TestRestoreKeepsEndDateInStep`: a dated 2-day trip, `AddDay` → 3 days; restore v1 → 2 days and `EndDate = start + 1` *(Review Focus 4)*.
  - `TestRestoreKeepsStartDate`: v1 is undated; `SetTripDates(1 Jun–2 Jun)`; restore v1 → `StartDate` is still 1 Jun and the days are dated 1 Jun and 2 Jun.
  - `TestGetTripVersionNoCheckerOffers`: `GetTripVersion` with a stop checker attached → `SELECT count(*) FROM trip_action_proposals WHERE source='checker' AND trip_id=$1` = 0.
  - `TestSetStopNoteNotShared`: the owner sees `user_note`; `GetSharedTrip` does not, unless `ShareDetails` is set (same rule as `notes`).
  - `TestSavedAtInDraft`: `GetTrip.SavedAt` is set for a kept trip and nil for a draft.
- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement the handlers and mappers.
- [ ] **Step 4:** Run `go test -tags=integration -p 1 -count=1 ./internal/domain/trip/ && go test ./internal/domain/trip/`. Expected: PASS.
- [ ] **Step 5:** Commit (`feat(trip): kept/rename/delete/day/note/version RPCs`).

---

### Task 7: Chat auto-saves are drafts with a better title

**Files:**
- Modify: `internal/domain/chat/service/chat_trip.go:110-120`. Set `ChangeSource: "chat"` and the title `"<City> · N days"` (`"<City> · 1 day"` for one day; `"Trip"` when there's no city). N is `len(t.Days)` after the days are built, so set the title after the day loop.
- Modify: `internal/domain/chat/service/chat_multicity.go:~361`. Set `ChangeSource: "chat"`; the title is unchanged.
- Modify: every other chat-path `SaveTrip` or `ReplaceDays` call that rewrites a session's draft. Find them with:
  ```bash
  grep -rn "SaveTrip\|ReplaceDays" internal/domain/chat
  ```
  Set `ChangeSource: "chat"` on each.
- Test: `internal/domain/chat/service/chat_trip_test.go`

**Steps:**
- [ ] **Step 1: Write failing tests:**
  - `TestBuildTripTitle`: Lisbon with 3 days → `"Lisbon · 3 days"`; 1 day → `"Lisbon · 1 day"`; empty city → `"Trip"`.
  - `TestBuildTripIsChatSource`: `ChangeSource == "chat"`.
- [ ] **Step 2:** Run `go test ./internal/domain/chat/service/ -run BuildTrip`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the tests. Expected: PASS. Also run `go test ./internal/domain/chat/...`, updating fixtures that assert `"Trip to "` and recording each change in the commit body.
- [ ] **Step 5:** Commit (`feat(chat): auto-saved trips are drafts titled "City · N days"`).

---

### Task 8: Bookmark dual-write and shims

**Files:**
- Modify: `pkg/config/config.go`: `BookmarkShimMode string` from `BOOKMARK_SHIM_MODE`, default `"legacy"`, validated to one of `legacy`, `dual` or `trips`.
- Modify: `internal/domain/trip/repository.go`: add `KeepForBookmark`.
- Modify: `internal/domain/list/handler/itinerary_handler.go`: add `WithTrips(k TripKeeper, mode string)`. Then:
  - **`BookmarkItinerary`**, in `dual` or `trips` mode: after the legacy save, call `KeepForBookmark`. In `trips` mode, skip the legacy insert.
  - **`GetUserItineraries`**, in `trips` mode: return `ListTripsFiltered(ListKept)` mapped to `UserSavedItinerary`:
    - `id` = trip id;
    - `title`;
    - `description` = `"<N> stops"`;
    - `session_id` = `source_session_id`;
    - `estimated_duration_days` = `len(days)`;
    - `created_at` = `saved_at`;
    - `markdown_content` = `""`.
  - **`GetItinerary(id)`**, in `trips` mode: reads the kept trip and maps it the same way.
  - **`DeleteBookmark(id)`**, in `trips` mode: `SetKept(id, false)`. It never deletes the trip.
- Modify: `cmd/api/dependencies.go:1087`: wire `WithTrips(tripRepo, cfg.BookmarkShimMode)`.
- Test: `internal/domain/list/handler/itinerary_shim_integration_test.go`

**Interfaces:**

```go
type TripKeeper interface {
    KeepForBookmark(ctx context.Context, userID uuid.UUID, sessionID *uuid.UUID, cityName string) (*uuid.UUID, error)
    ListTripsFiltered(ctx context.Context, userID uuid.UUID, filter trip.ListFilter, limit, offset int) ([]*trip.Trip, int, error)
    GetTrip(ctx context.Context, id, userID uuid.UUID) (*trip.Trip, error)
    SetKept(ctx context.Context, id, userID uuid.UUID, kept bool) (*trip.Trip, error)
}
```

`KeepForBookmark`:
1. With a session: `LatestForSession`, then `SetKept(true)`.
2. Otherwise: the newest draft (`saved_at IS NULL`, not deleted) whose `lower(city_name) = lower(cityName)` and whose `updated_at` falls within 24h before now, then `SetKept(true)`.
3. With no match: returns `nil, nil`.

The `ItineraryHandler` in package `list/handler` defines this interface itself and must not import trip handler internals.

**Steps:**
- [ ] **Step 1: Write failing tests:**
  - `TestDualWriteKeepsSessionTrip`: in `dual` mode, bookmarking with a `session_id` sets `saved_at` on that session's draft, and the legacy row exists too.
  - `TestDualWriteCityFallback`: no session; the city's draft from 1h ago gets kept.
  - `TestTripsModeLists`: `GetUserItineraries` returns kept trips only, mapped (title, `session_id`, `estimated_duration_days`).
  - `TestTripsModeDeleteUnkeeps`: after `DeleteBookmark(tripID)`, the trip exists with `SavedAt == nil`.
  - `TestLegacyModeUnchanged`: existing behaviour (an existing test may already cover it; reuse it).
- [ ] **Step 2:** Run them. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run `go test -tags=integration -p 1 -count=1 ./internal/domain/list/... ./internal/domain/trip/`. Expected: PASS.
- [ ] **Step 5:** Commit (`feat(itinerary): bookmark dual-write to kept trips; trips-mode shims`).

---

### Task 9: Switch to the released proto, verify everything, open the PR

- [ ] **Step 1:** Remove `go.work` and `go.work.sum`. Run:
  ```bash
  go get github.com/FACorreiaa/loci-connect-proto/v5@v5.58.0 && go mod tidy
  ```
  If a `vendor/` directory exists, also run `go mod vendor`.
- [ ] **Step 2:** Run:
  ```bash
  make check-all && go test -tags=integration -p 1 -count=1 ./...
  ```
  Expected: all pass. If anything fails, paste the output into the PR and fix it before going on.
- [ ] **Step 3:** Check the down migrations by hand. `make migrate-down` is a stub that drops an unrelated table, so don't run it. Use the integration container's DSN:
  1. Run the `-- +goose Down` blocks of 0142, 0141, 0140 and 0139, in that order, with `psql`.
  2. Run their Up blocks again.

  Expected: no errors.
- [ ] **Step 4:** Push `feat/trip-tracking` over HTTPS and open the PR. The body lists:
  - the RPCs added;
  - the migrations 0139–0142;
  - `BOOKMARK_SHIM_MODE` (default `legacy`);
  - the infra follow-up: after promotion, set `BOOKMARK_SHIM_MODE=dual` in `platform/infra/apps/loci/data/config.yaml`, in a worktree off infra main.
