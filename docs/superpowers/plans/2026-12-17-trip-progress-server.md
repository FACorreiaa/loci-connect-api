# Trip Progress — Server (proto v5.64.0, migration 0149) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A kept trip remembers how it was walked. Days and the trip finish and get stamped even with points off, "trip finished" fires once, a trip reports its Finished stamp and its number of visits, the owner can see and one-tap mark stops whose place they already visited elsewhere (paying nothing), and three new trip achievements are earned and attributed to the trip.

**Architecture:**
- **Finishing is history, not points.** `trip_days.completed_at` and the new `trips.finished_at` are written above the points kill switch. `day_finished`, `trip_finished` and `every_stop` are true only on the call that wrote the stamp (NULL to set) or made Every stop true. Awards stay behind the switch and are separate from the signals.
- **A mark knows how it was made.** `trip_stop_marks.via` (1 walked, 2 from history) and `visited_on` (the traveller's local date of the walk). Visits are runs of walked dates fewer than 5 days apart.
- **History ticks pay nothing.** `MarkSeenStops` writes `via = 2`, no visit row and no stop, city or neighbourhood award. A day or trip award is withheld only while every done stop of it came from history; the keys are idempotent, so it pays on the first real walk.
- **One switch.** `TRIP_PROGRESS_ENABLED` (default off) becomes `Entitlements.trip_progress`, gates the two new RPCs (Unimplemented while off) and hides the three new achievements. The columns, the stamps and the `trip_finished` fix are always on.

**Tech Stack:** Go 1.27, Connect, buf (protovalidate), pgx/v5, goose, Postgres (testcontainers). No new dependencies.

**Spec:**
- **Binding:** `/Users/fernandocorreia/.claude/plans/ethereal-humming-quilt.md` (owner decisions of 2026-12-17, design, verification list).
- **Background:** `/Volumes/PortableSSD/Work/production/apps/Loci/.worktrees/phase3-issue-drafts/trip-progress-design.md`. The plan wins where they differ, and this document wins over both where "Corrections to the design" says so.
- **Contract:** FACorreiaa/loci-connect-proto#70, branch `feat/trip-progress`, commit `6443216a`, worktree `/Volumes/PortableSSD/Work/production/apps/Loci/.worktrees/proto-trip-progress`.

**Owner-gated (the executor stops and asks before each):**
1. Merging proto PR #70, tagging `v5.64.0`, `buf push`. Task 14 cannot start until the tag exists.
2. Merging the server PR (Task 14 opens it and stops).
3. Promotion through `~/Work/production/platform/infra` and adding `TRIP_PROGRESS_ENABLED` there. Not part of this plan.
4. Flipping the flag. Not part of this plan.

## Corrections to the design

Each was checked against the server worktree at `9e11257`.

1. **Package path.** Achievements live in `internal/domain/achievements`, not `gamification/achievements`. It imports `gamification`, so the trip-id context key is exported from `gamification`.
2. **No new index on `user_visited_pois`.** `UNIQUE (user_id, poi_id, visited_at)` (`pkg/db/migrations/0070_travel_history.up.sql:73-96`, never dropped) already indexes the lookup and its "latest visit". 0149 adds none there. It adds a partial index on `user_achievements (trip_id)` for the new `ON DELETE SET NULL`.
3. **Two kill-switch sites, not one.** `FinishDayIfDone` also returns on `!s.enabled` (`internal/domain/gamification/field.go:146`). It must stamp too, and `TestFinishDayIfDoneIsOffWithPoints` is rewritten.
4. **`SetMark` runs before the place lookup** (`field.go:76` against `:89-99`), and `logVisit` computes its own instant (`stop_visit.go:65-66`). The walk instant is hoisted and computed once; `marked_at` therefore dates the visit row as well as `visited_on`.
5. **`SaveTrip` does not use `tripColumns`.** It has its own `RETURNING` lists (`internal/domain/trip/repository.go:596`, `:623-629`) and `readStopMarks` (`:797-828`) reads no `via`. Both are extended, else every save response drops the stamp and the web replaces its cached trip with it.
6. **Snapshots marshal the whole `Trip`** (`repository.go:863-864`). The three new read-side fields get `json:"-"`.
7. **Award gate wording.** "Pays only with at least one via=1 stop" would stop paying the legacy `CompleteTripDay` on a day with no marks (`service.go:400-407`). The gate is: withhold only when the day has done stops and every one is from history.
8. **`visited_on` backfill must not abort boot.** `AT TIME ZONE` with a zone Postgres does not know fails the statement (see the comment on `nightVisitsSQL`, `achievements/repository.go:150-152`). The zone is joined through `pg_timezone_names`, else UTC.
9. **`finished_at` backfill has a second pass:** trips whose every day with stops is stamped but that have no kind-8 row (finished through `CompleteTripDay` while points were off).
10. **Hiding the new definitions** must also cover `EarnedCount`, `UnseenBackfillCount`, `Showcase` and "mark all seen", because 0149 inserts rows while the switch is off.
11. **The visits rule exists twice** (Go for reads, SQL for counters and the backfill). `trip`, `recap` and `gamification` do not import each other in a way all three can share (`trip` imports neither; `recap` does not import `trip`), so the Go rule lives in a leaf package `internal/domain/trip/walkvisits`. One boundary table is run against both.
12. **`CompleteTripDayResponse.trip_completed` and `DayFinish` change with `MarkStop`:** all follow the stamp. `tripaction` keeps a finish that paid late (`fixday.go:1105`).
13. **The flag is read in `pkg/config`** (`Social.TripProgressEnabled`), beside `GamificationEnabled` and `AchievementsEnabled`, per the workspace rule. `FIX_MY_DAY_ENABLED` still uses `envFlag` in `cmd/api`; that is not copied.
14. **Migrations are one file each** with a `-- +goose Down` section. There is no `.down.sql`.
15. **Added, owner can veto: a finished day with no stamp is stamped on the next tick anywhere in the trip.** Today `MarkStop` only looks at the marked stop's day (`field.go:122`), so deleting a day's last open stop leaves that day, and the trip, unfinishable. A save never stamps.
16. **`GetTripProgress.earned`** lists one entry per achievement at its highest tier, walk and explore categories only, since an explicit evaluation can also grant things the trip did not cause.

## Global Constraints

### Worktrees and branches
- **Server:** `/Volumes/PortableSSD/Work/production/apps/Loci/.worktrees/server-trip-progress`, branch `feat/trip-progress`, off main `9e11257`. Paths below are relative to it. Never work on `main`. Do not read `.worktrees/fixday-read-server`; it is older.
- **Proto:** `/Volumes/PortableSSD/Work/production/apps/Loci/.worktrees/proto-trip-progress` is read-only for this plan. Never edit it, the main proto checkout, or `.worktrees/fixday-read-proto`.

### Go
- **Env, before every command:** `export GOCACHE=/Volumes/PortableSSD/.cache/go-build GOTMPDIR=/Volumes/PortableSSD/.cache/go-tmp GOLANGCI_LINT_CACHE=/Volumes/PortableSSD/.cache/golangci-lint`
- **Before committing,** run `go mod download` outside the hook, because the hook fails with "not a git repository" in the VCS cache otherwise.
- **Tasks 1-13 build through a local `go.work`** (Task 1). It and `go.work.sum` are gitignored (`.gitignore:21`; `git check-ignore go.work.sum` prints it). Never commit either, never add a `replace`, never run `make generate`, `go mod tidy` or `go mod vendor` before Task 14 (`go mod vendor` refuses workspace mode, and `make generate` reads the pinned version). `go.mod`, `go.sum` and `gen/` must be unchanged in every commit before Task 14.
- **Do not push before Task 14.** CI has no `go.work` and would fail to compile.

### Hard rules
- **No new dependencies.**
- **Coordinates** never go into logs, prompts, trace spans or the database beyond what `logVisit` already writes.
- **The switch gates only what the plan says.** With `TRIP_PROGRESS_ENABLED` off: `trip_progress` is false, `GetTripProgress` and `MarkSeenStops` answer `Unimplemented`, and the three new achievements are neither granted, listed nor counted. Whatever the switch: columns are written, stamps are written, the finish signals follow the stamps.
- **A history tick never pays and never records a visit.** No `points_events` row of kind 11, 4 or 12 and no `user_visited_pois` row comes from `MarkSeenStops`.
- **`SaveTrip` never writes `finished_at`,** and never stamps a day or a trip.
- **Migration 0149 must not be able to abort boot** on data: no `::uuid` cast of a ledger key, no unguarded `AT TIME ZONE`.
- **No new goroutines.** `achievements`, `trip` and `recap` run under `testsupport.Main` (goleak); they must stay clean.
- **NilAway only reports** (`make nilaway`). Read the path before changing anything.

### Tests and commits
- **Integration tests** run with `-tags=integration -p 1 -count=1`. **e2e tests** run with `-tags=e2e -p 1 -count=1 ./cmd/api/...`. Both need Docker.
- **Test style follows the package:** plain `t.Fatalf` in `gamification`, testify in `achievements`, `trip`, `recap` and `cmd/api`.
- **Pre-commit hook:** gofumpt, golangci-lint and `make check-all`. Commits must pass it. Never use `--no-verify`.
- **Commit trailer:** `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- **Stage by path,** exactly the paths each task lists. Never `git add -A`.

### Pinned names and values
| Name | Value |
|---|---|
| `walkvisits.VisitGapDays` | `5` |
| `gamification.ViaWalked`, `gamification.ViaHistory` | `int16` `1`, `2` |
| `gamification.MaxLateTick` | `7 * 24 * time.Hour` (exists, `stop_visit.go:32`) |
| Trip-finished ledger row | kind `8` (`KindTripCompleted`, `gamification.go:39`), `ref_key = 'trip:' + trip id` (`service.go:434`) |
| Day-finished ledger row | kind `7`, `'tripday:' + day id` (`service.go:424`) |
| Achievement ids | `unfinished-business`, `completionist`, `slow-burn` |
| Completionist tiers | `1, 3, 8, 20` |
| Slow Burn | `90` days |

## Review Focus

1. **A stop ticked from history, then walked for real without reopening it.** `MarkStop(DONE)` on a `via = 2` row must upgrade it to walked, date it, record the visit, pay the stop, and pay the day and trip awards that were withheld. `day_finished` and `trip_finished` stay false, since the stamps were written earlier. *Pinned by:* Task 4 (`SetMark` upgrade) and Task 10 (`TestWalkingAHistoryTickPaysWhatWasWithheld`).
2. **An offline tick that arrives days later.** With `marked_at` 26 hours old the walk is dated then, in the traveller's zone, and so is the visit; 8 days old, in the future, or absent, the server's time is used. A fix that places them at the stop still wins. *Pinned by:* Task 4 (`TestWalkTime`, `TestMarkStopDatesTheWalk`).
3. **Deleting the last open stop of a day instead of ticking it.** The save finishes nothing. The next tick anywhere in the trip stamps that day and, if it was the last, the trip, once. If no stop is left to tick, the client calls the existing `CompleteTripDay` for the unstamped day, where the marks decide. *Pinned by:* Task 5 (`TestATickFinishesADayAnEditCompleted`) and Task 7 (`TestSaveTripNeverFinishes`).
4. **A copied trip whose stop ids are new.** Every stop reads as seen before; `MarkSeenStops` can finish it, pays nothing, and earns none of the three achievements nor Full House. *Pinned by:* Task 10 (`TestACopiedTripCannotBeFarmed`) and Task 9 (`TestTripCountersIgnoreHistoryTicks`).
5. **A traveller with no stored zone, or one Postgres does not know.** The walk is dated in UTC, and 0149 backfills such rows in UTC rather than failing boot. *Pinned by:* Task 2 (the `Mars/Olympus` row) and Task 4 (the no-zone row).

Also decided and pinned: a trip of travel days only never finishes (Task 5); `every_stop` fires again if a stop is reopened and re-ticked, because it is derived and not stored (Task 6); an achievement earned between deploy and the flag flip is granted live at the first evaluation after the flip, which is accepted because it is recent and real.

---

### Task 1: Build against the unreleased contract

**Files:**
- Create, never commit: `go.work`, `go.work.sum`

**Interfaces:** produces a workspace in which `github.com/FACorreiaa/loci-connect-proto/v5` resolves to the proto worktree at `6443216a`.

- [ ] **Step 1: Confirm the contract commit.** `git -C /Volumes/PortableSSD/Work/production/apps/Loci/.worktrees/proto-trip-progress rev-parse --short=8 HEAD` prints `6443216a`. If not, stop and ask.
- [ ] **Step 2: Confirm the build fails without it.** `go doc github.com/FACorreiaa/loci-connect-proto/v5/gen/go/loci/gamification MarkSeenStopsRequest`. Expected: FAIL, `no symbol MarkSeenStopsRequest`.
- [ ] **Step 3: Create the workspace.** `go work init . ../proto-trip-progress`
- [ ] **Step 4: Verify.** The `go doc` command of Step 2 now prints the type; `go build ./...` passes; `git status --short` prints nothing (both files ignored). No commit.

---

### Task 2: Migration 0149, schema and the two date backfills

**Files:**
- Create: `pkg/db/migrations/0149_trip_progress.up.sql`
- Test: `internal/domain/gamification/migration_0149_integration_test.go`

**Interfaces:** produces `trips.finished_at`, `trip_stop_marks.via`, `trip_stop_marks.visited_on`, `user_achievements.trip_id`. Task 9 appends the achievement backfill to the same file.

- [ ] **Step 1: Write the failing test** `TestMigration0149BackfillsStampsAndWalkDates`, following `TestMigration0125BackfillsWeekStreaks` (`repository_integration_test.go:642-688`): read the file, `strings.Cut` on `-- +goose Down`, run the down half, seed, run the up half, assert. Seed with `seedUser`:

| Row | Seed | Assert after up |
|---|---|---|
| paid trip | kind-8 row `trip:<id>` with `created_at = 2026-03-03 10:00Z` | `finished_at = 2026-03-03 10:00Z` |
| unpaid finished trip | two days with one stop each, `completed_at` `2026-04-01 09:00Z` and `2026-04-02 09:00Z`, plus a travel day with no stop and no stamp; no ledger row | `finished_at = 2026-04-02 09:00Z` |
| half-finished trip | two days with stops, one stamped | `finished_at IS NULL` |
| odd ledger key | a kind-8 row for the same user with `ref_key = 'trip:not-a-uuid'` | the up half does not error |
| walk in Auckland | `user_progress.timezone = 'Pacific/Auckland'`; a status-2 mark with `marked_at = 2026-10-01 12:00Z` | `visited_on = 2026-10-02`, `via = 1` |
| skipped | same user, status-3 mark | `visited_on IS NULL`, `via = 1` |
| unknown zone | `timezone = 'Mars/Olympus'`, status-2 mark at `2026-10-01 23:30Z` | `visited_on = 2026-10-01` |
| no progress row | a user with no `user_progress` row, status-2 mark at `2026-10-01 23:30Z` | `visited_on = 2026-10-01` |

Then run the down half and assert `information_schema.columns` has none of the four columns, and run the up half again so the package's other tests have the schema. Register that last up in `t.Cleanup` as well, guarded by "column missing", so a failed assertion does not leave the shared database down.

- [ ] **Step 2: Run it.** `go test -tags=integration -p 1 -count=1 -run TestMigration0149 ./internal/domain/gamification/`. Expected: FAIL, no such file.
- [ ] **Step 3: Write the migration,** exactly:

```sql
-- +goose Up
-- +goose StatementBegin
-- Trip progress. When a trip was first finished: every day with stops
-- finished. Written once and kept through later edits.
ALTER TABLE trips ADD COLUMN finished_at TIMESTAMPTZ;
-- A finished trip is 'trip:<id>' in the ledger. Compared as text: a key that
-- is not a uuid must not stop the migration.
UPDATE trips t SET finished_at = pe.created_at
FROM points_events pe
WHERE pe.kind = 8 AND pe.user_id = t.user_id AND pe.ref_key = 'trip:' || t.id::text;
-- Finished while points were off: every day with stops carries a stamp.
UPDATE trips t SET finished_at = f.last
FROM (
    SELECT d.trip_id, MAX(d.completed_at) AS last
    FROM trip_days d
    WHERE EXISTS (SELECT 1 FROM trip_stops s WHERE s.day_id = d.id)
    GROUP BY d.trip_id
    HAVING bool_and(d.completed_at IS NOT NULL)
) f
WHERE f.trip_id = t.id AND t.finished_at IS NULL;

-- How a stop was marked done: 1 walked on this trip, 2 from the traveller's
-- history. visited_on is their local date of the walk; NULL for a skip and
-- for a mark from history.
ALTER TABLE trip_stop_marks
    ADD COLUMN via SMALLINT NOT NULL DEFAULT 1 CHECK (via IN (1, 2)),
    ADD COLUMN visited_on DATE;
-- A zone Postgres does not know would fail the statement, so it reads as UTC.
UPDATE trip_stop_marks m
SET visited_on = (m.marked_at AT TIME ZONE COALESCE(z.name, 'UTC'))::date
FROM trips t
LEFT JOIN user_progress up ON up.user_id = t.user_id
LEFT JOIN pg_timezone_names z ON z.name = up.timezone
WHERE t.id = m.trip_id AND m.status = 2;

-- The trip whose stop earned an achievement, when one did.
ALTER TABLE user_achievements ADD COLUMN trip_id UUID REFERENCES trips (id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_user_achievements_trip ON user_achievements (trip_id) WHERE trip_id IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DELETE FROM user_achievements WHERE achievement_id IN ('unfinished-business', 'completionist', 'slow-burn');
DROP INDEX IF EXISTS idx_user_achievements_trip;
ALTER TABLE user_achievements DROP COLUMN IF EXISTS trip_id;
ALTER TABLE trip_stop_marks DROP COLUMN IF EXISTS visited_on;
ALTER TABLE trip_stop_marks DROP COLUMN IF EXISTS via;
ALTER TABLE trips DROP COLUMN IF EXISTS finished_at;
-- +goose StatementEnd
```

- [ ] **Step 4: Run it.** Same command. Expected: PASS. Then `go test -tags=integration -p 1 -count=1 ./internal/domain/gamification/ ./pkg/db/...`: PASS (goose applies 0149 at container start).
- [ ] **Step 5: Commit.** `git add pkg/db/migrations/0149_trip_progress.up.sql internal/domain/gamification/migration_0149_integration_test.go` with `feat(db): 0149 trip progress columns and their backfill`.

---

### Task 3: The visits rule

**Files:**
- Create: `internal/domain/trip/walkvisits/walkvisits.go`
- Test: `internal/domain/trip/walkvisits/walkvisits_test.go`

**Interfaces:** produces
```go
package walkvisits
const VisitGapDays = 5
// Count is how many separate visits days make. days are civil dates at UTC
// midnight, in any order, repeats allowed.
func Count(days []time.Time) int
```

- [ ] **Step 1: Write the failing test** `TestCount`, a table over day-of-October-2026 lists unless noted:

| Dates | Want |
|---|---|
| none | 0 |
| 1 | 1 |
| 1, 2, 3 | 1 |
| 1, 9 | 2 |
| 1, 5 (gap 4) | 1 |
| 1, 6 (gap 5) | 2 |
| 1, 4, 8 (gaps 3 and 4: a chain is one visit) | 1 |
| 3, 1, 1, 2 (unordered, repeated) | 1 |
| 1, 6, 11 | 3 |
| 28 Feb 2027, 5 Mar 2027 (gap 5 across a month) | 2 |

Export the table as `var Cases` in a non-test file `cases.go` of the same package (name, `[]time.Time`, want), so Task 9 runs the same rows against the SQL.

- [ ] **Step 2: Run it.** `go test ./internal/domain/trip/walkvisits/`. Expected: FAIL, undefined.
- [ ] **Step 3: Implement.** Sort a copy; a date starts a new visit when it is the first or lies `VisitGapDays` or more days after the date before it (the previous outing, not the visit's first day). Whole days are `int(b.Sub(a).Hours() / 24)`, which is exact for UTC midnights. The input is not modified.
- [ ] **Step 4: Run it.** Expected: PASS.
- [ ] **Step 5: Commit.** `git add internal/domain/trip/walkvisits` with `feat(trip): walk visits, runs of walking days fewer than five days apart`.

---

### Task 4: A mark records how and when the stop was walked

**Files:**
- Modify: `internal/domain/gamification/repository.go` (`:66` interface, `:151-159` `StopState`, `:654-663` trip query, `:690-710` `SetMark`)
- Modify: `internal/domain/gamification/stop_visit.go` (`:42` `logVisit`, `:144-152` `visitTime`)
- Modify: `internal/domain/gamification/field.go` (`:47-99`)
- Modify: `internal/domain/gamification/handler.go` (`:367`)
- Modify: `internal/domain/gamification/service_test.go` (`:239` fake `SetMark`), `internal/domain/gamification/repository_integration_test.go` (the six `SetMark` calls at `:291-756`)
- Test: `internal/domain/gamification/stop_visit_test.go`, `internal/domain/gamification/handler_mark_stop_test.go`, `internal/domain/gamification/trip_progress_integration_test.go` (new)

**Interfaces:**
- Consumes: `MarkStopRequest.MarkedAt` (`*timestamppb.Timestamp`).
- Produces:
```go
const (
	ViaWalked  int16 = 1
	ViaHistory int16 = 2
)
// StopState gains: Via int16 (ViaWalked when the stop has no mark).
// Repository:
SetMark(ctx context.Context, tripID, stopID uuid.UUID, status StopStatus, visitedOn *time.Time) error
// Service: MarkStop keeps its signature and calls MarkStopAt with a nil markedAt.
func (s *Service) MarkStopAt(ctx context.Context, userID uuid.UUID, tripID, stopID string, status StopStatus, tz string, fix *Fix, markedAt *time.Time) (StopResult, error)
func fixTime(fix *Fix, now time.Time, lat, lon float64) (time.Time, bool)
func walkTime(fix *Fix, markedAt *time.Time, now time.Time, lat, lon float64, located bool) time.Time
// logVisit gains a last parameter: at time.Time
```
`MarkStop` keeps its signature because 21 tests call it.

- [ ] **Step 1: Write the failing unit test** `TestWalkTime` in `stop_visit_test.go`. `now` is `noon`; the stop is the Pantheon (41.8986, 12.4769); "at the stop" is a fix there with `AccuracyM: 20`.

| Case | Want |
|---|---|
| no fix, no marked_at | `noon` |
| marked_at `noon-26h` | `noon-26h` |
| marked_at `noon+1m` | `noon` |
| marked_at `noon-8*24h` | `noon` |
| marked_at the zero time | `noon` |
| marked_at `noon-26h`, fix at the stop observed `noon-3h` | `noon-3h` |
| marked_at `noon-26h`, fix across town (41.9029, 12.4534) observed `noon-3h` | `noon-26h` |
| `located` false, fix observed `noon-3h`, marked_at `noon-26h` | `noon-26h` |

The existing `visitTime` tests must still pass unchanged.

- [ ] **Step 2: Write the failing handler test** `TestMarkStopHandlerCarriesMarkedAt` in `handler_mark_stop_test.go`, shaped like `TestMarkStopHandlerCarriesTheFixAndTheVisit`: send `MarkedAt: timestamppb.New(noon.Add(-26*time.Hour))`, `Timezone: "UTC"`; assert the fake repo recorded `visitedOn = 2026-09-30` for the stop, and the fake visits recorded `VisitedAt = noon-26h`. A request with no `MarkedAt` records `2026-10-01`. The fake repo's `SetMark` stores `visitedOn` per stop and sets `Via = ViaWalked`.
- [ ] **Step 3: Write the failing integration test** `TestMarkStopDatesTheWalk` in the new file, on the `live` harness (`stop_visit_integration_test.go:73`), reading `trip_stop_marks` directly:

| Step | Assert |
|---|---|
| DONE with tz `Pacific/Auckland`, clock `noon` | `status 2, via 1, visited_on 2026-10-02` |
| DONE again, clock moved to `noon+48h` | `visited_on` still `2026-10-02`, `marked_at` unchanged |
| SKIPPED | `status 3, via 1, visited_on NULL` |
| OPEN | no row |
| a second traveller with no zone sent (`tz ""`) and no `user_progress` row, clock `2026-10-01 23:30Z` | `visited_on 2026-10-01` |
| `MarkStopAt` with `markedAt = noon-26h`, tz `Pacific/Auckland`, a stop with a POI | `visited_on 2026-09-30` (10:00Z is 23:00 in Auckland) and `user_visited_pois.visited_at = noon-26h` |
| a row set to `via = 2, visited_on NULL` by SQL, then DONE with tz `UTC` | `via 1, visited_on 2026-10-01` |

- [ ] **Step 4: Run them.** `go test ./internal/domain/gamification/` and `go test -tags=integration -p 1 -count=1 -run TestMarkStopDatesTheWalk ./internal/domain/gamification/`. Expected: FAIL to compile (`undefined: walkTime`, too many arguments to `SetMark`).
- [ ] **Step 5: Implement the instant.** `fixTime` is the body of today's `visitTime` returning `(fix.ObservedAt, true)` or `(time.Time{}, false)`; `visitTime` becomes a wrapper that falls back to `now`. Then:
```go
// walkTime is when the traveller walked a stop they are marking done: the
// time of a fix that places them there (fixTime); else the time the device
// says the stop was marked, when that is in the past and no more than
// MaxLateTick old; else now.
func walkTime(fix *Fix, markedAt *time.Time, now time.Time, lat, lon float64, located bool) time.Time {
	at := now
	if markedAt != nil && !markedAt.IsZero() && !markedAt.After(now) && now.Sub(*markedAt) <= MaxLateTick {
		at = *markedAt
	}
	if located {
		if t, ok := fixTime(fix, now, lat, lon); ok {
			at = t
		}
	}
	return at
}
```
`logVisit` takes `at` and no longer calls `visitTime`; `visitSource` keeps using the real `now`.
- [ ] **Step 6: Implement `SetMark`.** The OPEN branch is unchanged. The other becomes, with `$4::date`:
```sql
INSERT INTO trip_stop_marks (stop_id, trip_id, status, via, visited_on) VALUES ($1, $2, $3, 1, $4)
ON CONFLICT (stop_id) DO UPDATE
SET status = EXCLUDED.status, marked_at = NOW(), via = 1, visited_on = EXCLUDED.visited_on
WHERE trip_stop_marks.status <> EXCLUDED.status
   OR (EXCLUDED.status = 2 AND trip_stop_marks.via = 2)
```
The `kept` CTE stays. `Trip` reads `COALESCE(m.via, 1::smallint)` into `StopState.Via`.
- [ ] **Step 7: Reorder `MarkStopAt`** (the body of today's `MarkStop`), after the stop is found: the place lookup (`:85-96`); `lat, lon, located := stop.position(place)`; `at := walkTime(fix, markedAt, s.now(), lat, lon, located)`; `visitedOn` is `LocalDate(at, s.timezone(ctx, userID))` for DONE and nil otherwise; `SetMark`; set `stop.Status` and, for DONE, `stop.Via = ViaWalked`; `logVisit(..., at)`. The handler passes `req.Msg.GetMarkedAt()` as a `*time.Time` when it is not nil.
- [ ] **Step 8: Run.** Both commands of Step 4, then the whole package with and without the integration tag. Expected: PASS.
- [ ] **Step 9: Commit.** `git add internal/domain/gamification` with `feat(gamification): a mark records how and when its stop was walked`.

---

### Task 5: Finishing is history, and its signals follow the stamp

**Files:**
- Modify: `internal/domain/gamification/repository.go` (interface `:68`, `TripState` `:127-136`, `:162-209` helpers, `Trip` `:644-648`)
- Modify: `internal/domain/gamification/service.go` (`:371-374` `DayResult`, `:380-409`, `:413-447` `finishDay`)
- Modify: `internal/domain/gamification/field.go` (`:100-130`, `:145-161`)
- Modify: `cmd/api/fixday_wiring.go` (`:97-106`), `internal/domain/tripaction/fixday.go` (`:1105`)
- Modify tests: `internal/domain/gamification/service_test.go` (fake `FinishTrip`), `internal/domain/gamification/field_test.go` (`:579-593`), `cmd/api/fixday_wiring_test.go` (`:31-37`), `internal/domain/tripaction/fixday_test.go`
- Test: `internal/domain/gamification/finish_test.go` (new), `internal/domain/gamification/trip_progress_integration_test.go`

**Interfaces:** produces
```go
// Repository: FinishTrip stamps the trip finished at at, once. It reports
// whether this call wrote the stamp.
FinishTrip(ctx context.Context, tripID uuid.UUID, at time.Time) (bool, error)

// TripState gains: FinishedAt *time.Time
func (d DayState) HistoryOnly() bool // has a done stop, and every done stop is ViaHistory
func (t TripState) Walked() bool     // some stamped day with stops is not HistoryOnly

type DayResult struct {
	Result
	DayFinished   bool // this call stamped the day finished
	TripCompleted bool // this call stamped the trip finished
}
func (s *Service) stampFinished(ctx context.Context, trip *TripState, force int) (days []int, tripNow bool, err error)
func (s *Service) payFinished(ctx context.Context, userID uuid.UUID, trip *TripState, days []int) (Result, error)
```
`finishDay(ctx, userID, trip, di)` keeps its signature and becomes `stampFinished(force di)` then `payFinished` over `di` and every day stamped.

**What changes for callers:**
| Caller | Before | After |
|---|---|---|
| `MarkStopResponse.day_finished` | the day award was inserted | this call stamped the stop's day |
| `MarkStopResponse.trip_finished` | the trip is done (every tick) | this call stamped the trip |
| `CompleteTripDayResponse.trip_completed` | the trip is done (every call) | this call stamped the trip |
| `trip.DayFinish` from a fix's skip | zero with points off; `DayFinished = Points > 0` | stamps with points off; `DayFinished` and `TripFinished` follow the stamps |
| Points | unchanged, still behind the switch, still keyed | a history-only day or trip is withheld (Task 10 exercises it) |

- [ ] **Step 1: Write the failing unit tests** in `finish_test.go`, on the fake repo:
  - `TestFinishSignalsFollowTheStamp`: trip of days `2, 1`. Stop a DONE, stop b SKIPPED: `DayFinished true, TripFinished false`. Stop c DONE: `DayFinished true, TripFinished true`, points `8 + 15 + 25`. Stop b DONE (a leftover): `DayFinished false, TripFinished false`, points `8`. Stop b OPEN then DONE: both false. `repo.trips[id].state.FinishedAt` equals `noon` throughout after c.
  - `TestFinishStampsWithPointsOff`: `NewService(repo, nil, nil, nil, false)` with `now = noon`, one stop DONE: `DayFinished true, TripFinished true, Points 0`, `len(repo.events) == 0`, `CompletedAt` and `FinishedAt` set.
  - `TestATickFinishesADayAnEditCompleted`: days `1, 2`. Mark day two's first stop DONE, then delete its second stop from the fake state (the edit). Mark day one's stop DONE: `DayFinished true` (day one), `TripFinished true`, day two `CompletedAt != nil`, and the ledger holds both `tripday:` keys.
  - `TestLegacyCompleteTripDayStillPays`: a day with no marks, `CompleteTripDay(..., stopsDone 2, ...)`: `Points == 15`, `DayFinished true`. A second call: `Points 0, DayFinished false, TripCompleted false`.
  - `TestATravelDayOnlyTripNeverFinishes`: a trip of one day with no stops, `CompleteTripDay(..., 1, ...)`: `TripCompleted false`, `FinishedAt nil`.
  - `TestHistoryOnlyAndWalked`: table over `DayState`. No done stop: `HistoryOnly false`. Done stops all `ViaHistory`: true. One `ViaWalked` among them: false. Unmarked day: false. `TripState.Walked` is false for two stamped history-only days and true when one of them is not.
- [ ] **Step 2: Rewrite three existing tests.**
  - `field_test.go` `TestFinishDayIfDoneIsOffWithPoints` becomes `TestFinishDayIfDoneStampsWithPointsOff`: `Points 0`, no events, `DayFinished true`, `TripCompleted true`, `CompletedAt != nil`.
  - `cmd/api/fixday_wiring_test.go`: the two rows gain `DayFinished: true` on the input; add `{DayResult{DayFinished: true}, DayFinish{DayFinished: true}}` (points off) and `{DayResult{Result: Result{Points: 15}}, DayFinish{PointsAwarded: 15}}` (paid late).
  - `tripaction/fixday_test.go`: add a case where `fakeFinisher.res = trip.DayFinish{PointsAwarded: 15}` and assert the fix result's `Finish` is not nil.
- [ ] **Step 3: Write the failing integration test** `TestTripFinishesOnceAndWithPointsOff` (two subtests on `newLive(t, true)` and `newLive(t, false)`): three stops; a DONE, b SKIPPED, c DONE gives `TripFinished` only on the third call; read `trips.finished_at` and call it `first`; b DONE gives `TripFinished false`; `finished_at` still equals `first`; `repo.FinishTrip` called again returns `false`. With points off, `points_events` has no row for the user and `finished_at` is still set.
- [ ] **Step 4: Run.** `go test ./internal/domain/gamification/ ./cmd/api/ ./internal/domain/tripaction/`. Expected: FAIL to compile (`unknown field DayFinished`, `undefined: FinishTrip`).
- [ ] **Step 5: Implement the repository.** `FinishTrip` is `UPDATE trips SET finished_at = $2 WHERE id = $1 AND finished_at IS NULL AND deleted_at IS NULL`, true when one row changed. `Trip` selects `t.finished_at`. The fake sets `FinishedAt` when nil and reports whether it did.
- [ ] **Step 6: Implement the stamping.**
```go
// stampFinished stamps what the marks have finished, and reports what this
// call stamped: day force whatever its marks say (the caller has decided it
// is finished; -1 for none), every other day the marks finish that carries no
// stamp (an edit removed its last open stop), then the trip once every day
// with stops is stamped. It is not behind the kill switch: finishing is
// history, not points.
func (s *Service) stampFinished(ctx context.Context, trip *TripState, force int) (days []int, tripNow bool, err error) {
	now := s.now()
	for i := range trip.Days {
		d := &trip.Days[i]
		if i != force && (d.CompletedAt != nil || !d.Finished()) {
			continue
		}
		stamped, err := s.repo.CompleteDay(ctx, d.ID)
		if err != nil {
			return nil, false, err
		}
		if d.CompletedAt == nil {
			d.CompletedAt = &now
		}
		if stamped {
			days = append(days, i)
		}
	}
	if trip.FinishedAt == nil && trip.Done() {
		if tripNow, err = s.repo.FinishTrip(ctx, trip.ID, now); err != nil {
			return nil, false, err
		}
		trip.FinishedAt = &now
	}
	return days, tripNow, nil
}
```
- [ ] **Step 7: Implement the paying.** `payFinished` awards `tripday:<id>` (today's label and city) for each day in `days` that is not `HistoryOnly()`, then `trip:<id>` when `trip.Done() && trip.Walked()`. It sums points, keeps the `Totals` of the last award that paid, and appends unlocks. `Award` already does nothing with points off.
- [ ] **Step 8: Rewire the callers.**
  - `MarkStopAt`, in place of `:100-130`: `force` is `di` when `day.Finished()`, else `-1`; `stampFinished` runs before the `!s.enabled` return; `out.DayFinished` is whether `di` is among the stamped days and `out.TripFinished` is `tripNow`. After the switch and the stop award (unchanged), `payFinished` over the stamped days plus `di` when the day is finished.
  - `FinishDayIfDone`: drop the `!s.enabled` return at `:146`.
  - `dayFinishOf`: `DayFinished: res.DayFinished`. Update its comment.
  - `tripaction/fixday.go:1105`: `case f.DayFinished || f.TripFinished || f.PointsAwarded > 0:`.
- [ ] **Step 9: Run.** Step 4's command, then `go test -tags=integration -p 1 -count=1 ./internal/domain/gamification/`. Expected: PASS, including the untouched `TestMarkStopPaysOnceAndFinishesDaysAndTrips`.
- [ ] **Step 10: Commit.** `git add internal/domain/gamification cmd/api/fixday_wiring.go cmd/api/fixday_wiring_test.go internal/domain/tripaction/fixday.go internal/domain/tripaction/fixday_test.go` with `fix(gamification): days and trips finish with points off, and say so once`.

---

### Task 6: Every stop, and achievements judged on a tick that paid nothing

**Files:**
- Modify: `internal/domain/gamification/repository.go`, `internal/domain/gamification/field.go` (`StopResult` `:25-34`, `MarkStopAt`), `internal/domain/gamification/handler.go` (`:372-380`)
- Test: `internal/domain/gamification/finish_test.go`, `internal/domain/gamification/handler_mark_stop_test.go`

**Interfaces:**
- Consumes: `MarkStopResponse.EveryStop`.
- Produces: `func (t TripState) EveryStop() bool` (the trip is stamped finished, has a stop, and every stop is done) and `StopResult.EveryStop bool`.

- [ ] **Step 1: Write the failing tests.**
  - `TestEveryStopFiresWhenItBecomesTrue`: three stops; a DONE, b SKIPPED, c DONE (finished, not every stop): `EveryStop false` on all three. b DONE: `true`. b DONE again: `false`. Append a fourth stop to the fake state, mark a OPEN then DONE: `false` (the new stop is open). Mark the fourth DONE: `true`, with `TripFinished false`. b OPEN then DONE: `true` again; a comment says it is derived, so a reopened stop fires it again.
  - `TestMarkStopJudgesAchievementsWhenNothingPaid`: `fakeAchiever` wired; a DONE stop that pays calls it through the award (`calls >= 1`); reset; OPEN then DONE on the same stop (paid before, `Points 0`): `calls == 1` and the unlock is in `collectUnlocks`' list. A SKIPPED mark that finishes nothing: `calls == 0`.
  - Handler: `TestMarkStopHandlerReportsEveryStop`, a one-stop trip marked DONE answers `EveryStop true`.
- [ ] **Step 2: Run.** `go test ./internal/domain/gamification/`. Expected: FAIL to compile.
- [ ] **Step 3: Implement.** In `MarkStopAt`, read `every := trip.EveryStop()` right after the trip loads; after `stampFinished`, `out.EveryStop = !every && trip.EveryStop()`. At the end of the enabled path: `if out.Points == 0 && (status == StopDone || out.TripFinished) { s.evaluate(ctx, userID) }`. The handler maps `EveryStop`.
- [ ] **Step 4: Run.** Expected: PASS.
- [ ] **Step 5: Commit.** `git add internal/domain/gamification` with `feat(gamification): every stop, and achievements judged on a tick that paid nothing`.

---

### Task 7: Trips read their stamp, their visits and their history ticks

**Files:**
- Modify: `internal/domain/trip/repository.go` (`TripStop` `:66-72`, `Trip` `:205-207`, `GetTrip` `:307`, `ListTripsFiltered` `:386-392`, `SaveTrip` after its commit, `writeTrip` update `:621-629`, `readStopMarks` `:797-828`, stop query `:1361-1383`, `tripColumns` and `scanTrip` `:1405-1417`)
- Modify: `internal/domain/trip/sharing.go` (`loadOne` `:211`, `listTripsOrdered` `:287-291`, `redactForViewer` `:381-385`)
- Modify: `internal/domain/trip/mappers.go` (`tripToProto` `:220-222`, `StopToProto` `:518-545`)
- Test: `internal/domain/trip/progress_integration_test.go` (new), `internal/domain/trip/trip_test.go`, `internal/domain/trip/sharing_test.go`

**Interfaces:**
- Consumes: `walkvisits.Count`; `TripDraft.FinishedAt`, `TripDraft.WalkVisits`, `TripStop.FromHistory`.
- Produces:
```go
// Trip gains, read side only and never in a snapshot:
FinishedAt *time.Time `json:"-"`
WalkVisits int32      `json:"-"`
// TripStop gains:
FromHistory bool `json:"-"`
// loadVisits sets WalkVisits on every trip in one query, however many trips.
func (r *repository) loadVisits(ctx context.Context, trips []*Trip) error
```

- [ ] **Step 1: Write the failing unit tests.**
  - `TestTripToProtoCarriesProgress` (`trip_test.go`): `FinishedAt = 2026-03-03T10:00Z`, `WalkVisits = 2`, one stop with `FromHistory true`: the proto has all three; with `FinishedAt nil` the proto's `FinishedAt` is nil.
  - `TestTripFromProtoIgnoresProgress`: a draft with `FinishedAt`, `WalkVisits: 9`, a stop with `FromHistory: true` gives a `Trip` with `FinishedAt nil`, `WalkVisits 0`, `FromHistory false`.
  - `TestRedactForViewerHidesHistoryTicks` (`sharing_test.go`): after `redactForViewer`, every stop has `FromHistory false`; `FinishedAt` and `WalkVisits` are unchanged.
- [ ] **Step 2: Write the failing integration tests** in `progress_integration_test.go`, seeding marks and `finished_at` with SQL.
  - `TestTripReadsCarryProgress`: trip A with `finished_at` set and walked marks dated 1, 2 and 9 October plus one `via = 2` mark; trip B with one walked mark; trip C with none. `GetTrip(A)`: `FinishedAt` equals the seed, `WalkVisits == 2`, `FromHistory` true on exactly the `via = 2` stop. `ListTripsFiltered(owner, ListAll, 10, 0)`: visits by id are `A 2, B 1, C 0`. The sharing repository's `TripByID(A)` reads the same `WalkVisits` and `FinishedAt`.
  - `TestSaveTripKeepsTheFinishedStamp`: on finished trip A, `SaveTrip` with a new day holding one stop and a new stop on day one. The returned trip and a fresh `GetTrip` both have `FinishedAt` equal to the seed and `WalkVisits == 2`. Then `GetVersion(1)` saved back with `ChangeSource "restore"` leaves `finished_at` the same. The newest row of `trip_snapshots` satisfies `NOT (data ? 'FinishedAt') AND NOT (data ? 'WalkVisits')`.
  - `TestSaveTripNeverFinishes`: a two-stop day with one stop DONE and one open, no stamps. `SaveTrip` without the open stop: `trip_days.completed_at IS NULL` and `trips.finished_at IS NULL`.
  - `TestACopyStartsUnfinished`: `SaveTrip(copyOf(A, owner), 0)`: `FinishedAt nil`, `WalkVisits 0`, every stop's `Status` 0 and `FromHistory false`.
- [ ] **Step 3: Run.** `go test ./internal/domain/trip/` and `go test -tags=integration -p 1 -count=1 -run 'TestTripReadsCarryProgress|TestSaveTrip(KeepsTheFinishedStamp|NeverFinishes)|TestACopyStartsUnfinished' ./internal/domain/trip/`. Expected: FAIL to compile.
- [ ] **Step 4: Implement the reads.**
  - `tripColumns` ends `saved_at, deleted_at, finished_at`; `scanTrip` scans it last.
  - The update's `RETURNING` (`:625-626`) adds `finished_at`, scanned into `t.FinishedAt`. The `SET` list is not touched. The insert is not touched.
  - The stop query adds `COALESCE(m.via = 2 AND m.status = 2, FALSE)`, scanned into `s.FromHistory`. `readStopMarks` selects `via` and sets `FromHistory` the same way, false for an unmarked stop.
  - `loadVisits`:
```sql
SELECT DISTINCT trip_id, visited_on FROM trip_stop_marks
WHERE trip_id = ANY($1) AND status = 2 AND via = 1 AND visited_on IS NOT NULL
ORDER BY trip_id, visited_on
```
  It returns without a query for no trips, groups the dates by trip and sets `WalkVisits = int32(walkvisits.Count(dates))`, zero for a trip with no row.
  - Call it once at each of: `GetTrip` after `loadDays`; `ListTripsFiltered` after the hydrate loop; `loadOne`; `listTripsOrdered` after its loop; `SaveTrip` after the transaction commits, on the saved trip. Never inside a per-trip loop.
- [ ] **Step 5: Implement the mappers.** `tripToProto` sets `FinishedAt` (when not nil) and `WalkVisits`; `StopToProto` sets `FromHistory`. `redactForViewer` clears `FromHistory` in the loop that clears `Locked`, with a comment that it says something of the owner's travel history. `tripFromProto` and `stopFromProto` are not touched.
- [ ] **Step 6: Run.** Both commands, then the whole package with the integration tag. Expected: PASS, goleak clean.
- [ ] **Step 7: Commit.** `git add internal/domain/trip` with `feat(trip): trips read their finished stamp, visits and history ticks`.

---

### Task 8: An achievement remembers the trip that earned it

**Files:**
- Modify: `internal/domain/gamification/achievements.go` (`:16-28` `Achiever`), `internal/domain/gamification/field.go`, `internal/domain/gamification/service.go` (`CompleteTripDay`)
- Modify: `internal/domain/achievements/repository.go` (`:56` and `:223-252` `Grant`), `internal/domain/achievements/service.go` (`:151`)
- Modify tests: `internal/domain/achievements/service_test.go` (fake `Grant` `:58`), `internal/domain/gamification/service_test.go` (`fakeAchiever` `:849-859`)
- Test: `internal/domain/achievements/service_test.go`, `internal/domain/achievements/repository_integration_test.go`, `internal/domain/gamification/finish_test.go`

**Interfaces:** produces
```go
// package gamification
func WithTrip(ctx context.Context, tripID uuid.UUID) context.Context
func TripFrom(ctx context.Context) (uuid.UUID, bool)
// Achiever gains:
EarnedOnTrip(ctx context.Context, userID, tripID uuid.UUID) ([]*achievementv1.AchievementSummary, error)

// package achievements
// Repository:
Grant(ctx context.Context, userID uuid.UUID, units []Unit, source Source, tripID *uuid.UUID) ([]Unit, error)
EarnedOnTrip(ctx context.Context, userID, tripID uuid.UUID) ([]Earned, error) // newest first
// Service:
func (s *Service) EarnedOnTrip(ctx context.Context, userID, tripID uuid.UUID) ([]*achievementv1.AchievementSummary, error)
```

- [ ] **Step 1: Write the failing tests.**
  - `achievements/service_test.go` `TestEvaluateStampsTheTrip`: the fake `Grant` records `tripID`. With `gamification.WithTrip(ctx, trip)` a live grant records `&trip`; without it, nil; for a user not yet backfilled (source backfill) with the trip in context, nil.
  - `achievements/service_test.go` `TestEarnedOnTrip`: the fake returns, newest first, `trailhead` tier 2, `trailhead` tier 1, `kindred` tier 0, `round-trip` tier 0. The service returns two summaries in order: `trailhead` at `ACHIEVEMENT_TIER_SILVER`, then `round-trip`. With `enabled false` it returns nil.
  - `achievements/repository_integration_test.go` `TestGrantStampsAndReadsTheTrip`: `Grant` two units with a trip and one without; `EarnedOnTrip` returns the two; after `DELETE FROM trips WHERE id = $1` it returns none and all three rows still exist with `trip_id IS NULL`.
  - `gamification/finish_test.go` `TestMarkStopPutsTheTripInContext`: `fakeAchiever.Evaluate` records `TripFrom(ctx)`; after a paying `MarkStop` it holds the trip id. Same for `CompleteTripDay` and `FinishDayIfDone`.
- [ ] **Step 2: Run.** `go test ./internal/domain/achievements/ ./internal/domain/gamification/`. Expected: FAIL to compile.
- [ ] **Step 3: Implement.**
  - `WithTrip` and `TripFrom` use an unexported key type beside `unlocksKey`. `MarkStopAt`, `CompleteTripDay` and `FinishDayIfDone` call `ctx = WithTrip(ctx, tid)` right after the ids parse. (`AwardQuietly` keeps context values.)
  - `Evaluate` passes `&id` to `Grant` only when `source == SourceLive` and `TripFrom` finds one.
  - `Grant` inserts `trip_id` as `$5`. `EarnedOnTrip` (repository) is `SELECT achievement_id, tier, earned_at, source, seen_at IS NOT NULL FROM user_achievements WHERE user_id = $1 AND trip_id = $2 ORDER BY earned_at DESC, achievement_id, tier DESC`.
  - `EarnedOnTrip` (service) keeps the first row of each achievement id, drops ids `ByID` does not know and ids whose category is neither `CatWalk` nor `CatExplore`, maps with `Summary`, and stops at 50.
- [ ] **Step 4: Run.** Step 2's command, then `go test -tags=integration -p 1 -count=1 ./internal/domain/achievements/`. Expected: PASS.
- [ ] **Step 5: Commit.** `git add internal/domain/achievements internal/domain/gamification` with `feat(achievements): an achievement remembers the trip that earned it`.

---

### Task 9: Three trip achievements, hidden while the switch is off

**Files:**
- Modify: `internal/domain/achievements/catalogue.go` (`:45-75`, `:78-92`, `:151-189`), `internal/domain/achievements/repository.go` (`:86-148`), `internal/domain/achievements/service.go` (`:54-64`, `:97-116`, `:131-189`, `:242-296`, `:349-399`)
- Modify: `pkg/db/migrations/0149_trip_progress.up.sql` (append to the Up section)
- Modify tests: `internal/domain/achievements/service_test.go` (`:187-188`, `:226`)
- Test: `internal/domain/achievements/service_test.go`, `internal/domain/achievements/repository_integration_test.go`, `internal/domain/achievements/migration_0149_integration_test.go` (new)

**Interfaces:** produces
```go
const (
	CountComebackTrips Counter = "comeback_trips"
	CountCompleteTrips Counter = "complete_trips"
	CountSlowTrips     Counter = "slow_trips"
)
// Def gains: TripProgress bool (listed and granted only while trip progress is on)
func Due(defs []Def, counts map[Counter]int64, held map[Unit]Earned) []Unit
func (s *Service) WithTripProgress(on bool) *Service // sets s.defs; off by default
```
Definitions, each with `TripProgress: true`, placed in `Catalogue` after the last track, the last moment and the last secret:
```go
{ID: "completionist", Title: "Completionist", Kind: KindTrack, Category: CatWalk, Icon: "check-check", Counter: CountCompleteTrips, Blurb: "Trips of five or more stops with every stop seen: %d.", Tiers: [4]int64{1, 3, 8, 20}, TripProgress: true},
{ID: "unfinished-business", Title: "Unfinished Business", Kind: KindMoment, Category: CatWalk, Icon: "rotate-ccw", Counter: CountComebackTrips, Blurb: "Come back to a trip on a later visit and finish it.", TripProgress: true},
{ID: "slow-burn", Title: "Slow Burn", Kind: KindSecret, Category: CatWalk, Icon: "hourglass", Counter: CountSlowTrips, Blurb: "Finish a trip 90 days or more after its first stop.", TripProgress: true},
```

- [ ] **Step 1: Write the failing unit tests** in `service_test.go`.
  - Change `:187-188` to expect `TotalUnits() == 85`, and `:226` to `Due(Catalogue, counts, held)`.
  - `TestTripAchievementsAreHiddenWhileOff`: counts `comeback_trips 1, complete_trips 3, slow_trips 1`, and the fake already holds `{completionist, 1}` and `{slow-burn, 0}` as unseen backfill rows. With the default service: `Evaluate` grants none of the three ids; `List` has `Total 79`, no achievement with any of the three ids, `EarnedCount` and `UnseenBackfillCount` not counting them; `Showcase` omits them; `MarkSeen(ctx, u, nil)` leaves both rows unseen (the service passes the visible ids instead of none). After `WithTripProgress(true)`: `List` has `Total 85`, `UnseenBackfillCount 2`, and `Evaluate` grants `unfinished-business` and `completionist` tier 2.
- [ ] **Step 2: Write the failing integration tests.**
  - `TestTripCountersOnTheRealSchema` (`repository_integration_test.go`): for each row of `walkvisits.Cases`, a finished trip with one walked mark per date; `comeback_trips` is 1 exactly when `want >= 2`. This is the parity check of the SQL against `walkvisits.Count`.
  - `TestTripCountersIgnoreHistoryTicks`: a finished five-stop trip, all walked: `complete_trips 1`. One mark set to `via = 2`: `0`. Six stops with a sixth open: `0`. Not finished: `0`. A six-stop finished day with a kind-7 row: `full_days 1`; one mark `via = 2`: `full_days 0`. A trip walked on 1 October and finished 30 December (90 days): `slow_trips 1`; finished 29 December: `0`. A soft-deleted trip counts for none.
  - `TestMigration0149BackfillsTripAchievementsQuietly` (new file, same down, seed, up pattern as Task 2, with a `t.Cleanup` that re-runs up when a column is missing): seed a finished trip walked on 1 and 9 October with five stops all done, for a user already backfilled. After up: rows `unfinished-business` tier 0 and `completionist` tier 1, each with `source = 'backfill'`, `trip_id IS NULL`, `seen_at IS NULL`; no `slow-burn`. A second user with an unfinished trip gets none. Then, with a counting fake `Notifier` and `Feed` on a service with `WithTripProgress(true)`: `List` reports `UnseenBackfillCount 2`, `Evaluate` returns nil, and both fakes have zero calls.
- [ ] **Step 3: Run.** `go test ./internal/domain/achievements/`. Expected: FAIL to compile.
- [ ] **Step 4: Implement the counters.** Add two fragments and three rows to `counterSQL`, and `AND m.via = 1` to `CountFullDays`' inner `EXISTS` (`:141`).
```go
// finishedTripSQL is the user's finished trips; visitsOfTripSQL is trip t's
// walk visits, the rule of walkvisits.Count (gap of 5 days).
const finishedTripSQL = `FROM trips t WHERE t.user_id = $1 AND t.deleted_at IS NULL AND t.finished_at IS NOT NULL`
const visitsOfTripSQL = `(SELECT COUNT(*) FROM (
	SELECT o.visited_on, lag(o.visited_on) OVER (ORDER BY o.visited_on) AS prev
	FROM (SELECT DISTINCT m.visited_on FROM trip_stop_marks m
	      WHERE m.trip_id = t.id AND m.status = 2 AND m.via = 1 AND m.visited_on IS NOT NULL) o) g
	WHERE g.prev IS NULL OR g.visited_on - g.prev >= 5)`
```
| Counter | SQL |
|---|---|
| `CountComebackTrips` | `SELECT COUNT(*) ` + finishedTripSQL + ` AND ` + visitsOfTripSQL + ` >= 2` |
| `CountCompleteTrips` | finished, and `(SELECT COUNT(*) FROM trip_stops s JOIN trip_days d ON d.id = s.day_id WHERE d.trip_id = t.id) >= 5`, and no stop of the trip without a `status = 2` mark, and `(SELECT COUNT(*) FROM trip_stop_marks m WHERE m.trip_id = t.id AND m.status = 2 AND m.via = 1) >= 5` |
| `CountSlowTrips` | finished, and `(t.finished_at AT TIME ZONE 'UTC')::date - (SELECT MIN(m.visited_on) FROM trip_stop_marks m WHERE m.trip_id = t.id AND m.status = 2 AND m.via = 1) >= 90` |

`Trailhead` (`CountStops`, `:100`) counts kind-11 ledger rows, which a history tick never writes, so it is not changed.

- [ ] **Step 5: Implement the gate.** `NewService` sets `s.defs` to `Catalogue` without the `TripProgress` definitions; `WithTripProgress(true)` sets it to all of `Catalogue`. `Evaluate`, `List` and their `Total` read `s.defs`; `List`'s earned loop and `Showcase` skip ids not in `s.defs`; `MarkSeen` with no ids and the switch off passes the ids of `s.defs`. `ByID` and `TotalUnits` keep reading `Catalogue`.
- [ ] **Step 6: Append the backfill** to the Up section of 0149, before its `-- +goose StatementEnd`. At migration time every mark is `via = 1`.
```sql
-- The three trip achievements, for trips already walked. source 'backfill':
-- no push, no feed, revealed once.
INSERT INTO user_achievements (user_id, achievement_id, tier, source)
SELECT DISTINCT t.user_id, 'unfinished-business', 0, 'backfill'
FROM trips t
WHERE t.deleted_at IS NULL AND t.finished_at IS NOT NULL
  AND (SELECT COUNT(*) FROM (
          SELECT o.visited_on, lag(o.visited_on) OVER (ORDER BY o.visited_on) AS prev
          FROM (SELECT DISTINCT m.visited_on FROM trip_stop_marks m
                WHERE m.trip_id = t.id AND m.status = 2 AND m.via = 1 AND m.visited_on IS NOT NULL) o) g
       WHERE g.prev IS NULL OR g.visited_on - g.prev >= 5) >= 2
ON CONFLICT DO NOTHING;

INSERT INTO user_achievements (user_id, achievement_id, tier, source)
SELECT c.user_id, 'completionist', tier.n, 'backfill'
FROM (
    SELECT t.user_id, COUNT(*) AS trips
    FROM trips t
    WHERE t.deleted_at IS NULL AND t.finished_at IS NOT NULL
      AND (SELECT COUNT(*) FROM trip_stops s JOIN trip_days d ON d.id = s.day_id WHERE d.trip_id = t.id) >= 5
      AND NOT EXISTS (
          SELECT 1 FROM trip_stops s JOIN trip_days d ON d.id = s.day_id
          WHERE d.trip_id = t.id
            AND NOT EXISTS (SELECT 1 FROM trip_stop_marks m WHERE m.stop_id = s.id AND m.status = 2))
      AND (SELECT COUNT(*) FROM trip_stop_marks m WHERE m.trip_id = t.id AND m.status = 2 AND m.via = 1) >= 5
    GROUP BY t.user_id
) c
JOIN (VALUES (1, 1), (2, 3), (3, 8), (4, 20)) AS tier (n, need) ON c.trips >= tier.need
ON CONFLICT DO NOTHING;

INSERT INTO user_achievements (user_id, achievement_id, tier, source)
SELECT DISTINCT t.user_id, 'slow-burn', 0, 'backfill'
FROM trips t
WHERE t.deleted_at IS NULL AND t.finished_at IS NOT NULL
  AND (t.finished_at AT TIME ZONE 'UTC')::date
      - (SELECT MIN(m.visited_on) FROM trip_stop_marks m
         WHERE m.trip_id = t.id AND m.status = 2 AND m.via = 1) >= 90
ON CONFLICT DO NOTHING;
```
- [ ] **Step 7: Run.** `go test ./internal/domain/achievements/`, then `go test -tags=integration -p 1 -count=1 ./internal/domain/achievements/ ./internal/domain/gamification/`. Expected: PASS, including Task 2's test against the longer file, and goleak clean.
- [ ] **Step 8: Commit.** `git add internal/domain/achievements pkg/db/migrations/0149_trip_progress.up.sql` with `feat(achievements): unfinished business, completionist and slow burn`.

---

### Task 10: Places seen before, and marking them seen

**Files:**
- Modify: `internal/domain/gamification/repository.go` (interface, two methods)
- Create: `internal/domain/gamification/seen.go` (service), `internal/domain/gamification/handler_seen.go`
- Modify: `internal/domain/gamification/handler.go` (`:22-34`), `internal/domain/gamification/service_test.go` (fake)
- Test: `internal/domain/gamification/seen_test.go`, `internal/domain/gamification/handler_seen_test.go`, `internal/domain/gamification/seen_integration_test.go` (all new)

**Interfaces:**
- Consumes: `GetTripProgressRequest/Response`, `MarkSeenStopsRequest/Response`, `SeenStop`; `Achiever.EarnedOnTrip`; `stampFinished`, `payFinished`, `WithTrip`.
- Produces:
```go
type SeenStop struct {
	StopID    uuid.UUID
	VisitedAt time.Time // the latest visit to the stop's place outside the trip
}
// Repository:
// SeenBefore lists the trip's open or skipped stops whose place userID
// visited outside this trip, in trip order, at most 500.
SeenBefore(ctx context.Context, userID, tripID uuid.UUID) ([]SeenStop, error)
// MarkSeen marks stops done from history and returns those it marked: stops
// with no mark and skipped stops. A done stop is left as it is.
MarkSeen(ctx context.Context, tripID uuid.UUID, stopIDs []uuid.UUID) ([]uuid.UUID, error)

type TripProgress struct {
	SeenBefore []SeenStop
	Earned     []*achievementv1.AchievementSummary
}
type SeenResult struct {
	Marked       []uuid.UUID
	DaysFinished int
	TripFinished bool
	EveryStop    bool
}
func (s *Service) TripProgress(ctx context.Context, userID uuid.UUID, tripID string) (*TripProgress, error)
func (s *Service) MarkSeenStops(ctx context.Context, userID uuid.UUID, tripID string, stopIDs []string, tz string) (SeenResult, error)
func (h *Handler) WithTripProgress(on bool) *Handler
```
Both service methods check the owner with `s.repo.Trip(ctx, userID, tid)`, as `MarkStop` does (`field.go:61`): anyone else, or a deleted trip, is `ErrNotFound`.

- [ ] **Step 1: Write the failing integration tests** in `seen_integration_test.go` on the `live` harness. Visits are inserted into `user_visited_pois` directly; "another trip" is a second `l.newTrip`.
  - `TestSeenBeforeMatchesVisitsOutsideTheTrip`: places p1 (a manual visit with no trip on 2026-03-10, and one on another trip on 2026-05-02), p2 (another trip), p3 (a visit filed under this trip only), p4 (none), and p1 visited by a different user only for p4's sake. Stops in order: s1 p1 open, s2 p2 skipped, s3 p3 open, s4 p4 open, s5 with no place open, s6 p1 done. Want exactly `[s1, s2]`, with `s1.VisitedAt` the 2026-05-02 instant. A stranger calling `TripProgress` gets `ErrNotFound`.
  - `TestMarkSeenStopsMarksOnlyWhatWasSeenBefore`: send `[s1, s2, s4, a random uuid, "junk"]`. `Marked` is `[s1, s2]`; both rows read `status 2, via 2, visited_on NULL`; s4 has no row; the user's `user_visited_pois` and `points_events` row counts are what they were. A stranger gets `ErrNotFound`.
  - `TestMarkSeenStopsFinishesAndPaysNothing`: a one-day trip of two stops, both seen before. `DaysFinished 1, TripFinished true, EveryStop true`; `finished_at` and `completed_at` set; zero `points_events` rows for the user. A second identical call: `Marked` empty, `DaysFinished 0`, `TripFinished false`, `EveryStop false`. The same with `newLive(t, false)`.
  - `TestWalkingAHistoryTickPaysWhatWasWithheld`: after the call above, `MarkStop(s1, DONE)` with no reopen. The row reads `via 1` with `visited_on 2026-10-01`; the ledger now holds exactly one `stop:<s1>` row, one `tripday:<day>` row and one `trip:<trip>` row; `res.DayFinished` and `res.TripFinished` are false; `l.linked(s1) == 1`.
  - `TestAMixedDayPaysAtOnce`: day of two stops; s1 walked with `MarkStop`, then `MarkSeenStops([s2])`: `DaysFinished 1`, and the ledger holds the `tripday:` and `trip:` rows.
  - `TestACopiedTripCannotBeFarmed`: walk a two-stop trip to its end (paid). Make a second trip with new stop ids and the same two places. `SeenBefore` lists both of its stops. Count the user's ledger rows; `MarkSeenStops` on both: `TripFinished true`, and the count is unchanged.
- [ ] **Step 2: Write the failing unit tests.**
  - `seen_test.go` `TestMarkSeenStopsJudgesAchievementsOnce`: `fakeAchiever` wired, the fake repo's `SeenBefore` returning two stops; one call marks both and `calls == 1`, with the trip in context; a call that marks nothing has `calls == 0`.
  - `handler_seen_test.go` `TestTripProgressRPCsFollowTheSwitch`: with `NewHandler(svc, nil)`, both RPCs answer `connect.CodeUnimplemented`. With `.WithTripProgress(true)`: `GetTripProgress` maps `seen_before` (stop id, `visited_at`) and `earned`; `MarkSeenStops` maps `marked_stop_ids`, `days_finished`, `trip_finished`, `every_stop` and `unlocked` from the request's collector; an unknown trip is `connect.CodeNotFound`; no caller is `connect.CodeUnauthenticated`.
- [ ] **Step 3: Run.** `go test ./internal/domain/gamification/`. Expected: FAIL to compile.
- [ ] **Step 4: Implement the repository.**
```sql
-- SeenBefore ($1 trip, $2 user)
SELECT s.id, MAX(v.visited_at)
FROM trip_stops s
JOIN trip_days d ON d.id = s.day_id
LEFT JOIN trip_stop_marks m ON m.stop_id = s.id
JOIN user_visited_pois v
  ON v.user_id = $2 AND v.poi_id = s.poi_id AND v.trip_id IS DISTINCT FROM $1
WHERE d.trip_id = $1 AND s.poi_id <> '' AND COALESCE(m.status, 1) <> 2
GROUP BY s.id, d.day_number, s.order_index
ORDER BY d.day_number, s.order_index
LIMIT 500
```
```sql
-- MarkSeen ($1 stop ids, $2 trip)
WITH kept AS (
	UPDATE trips SET saved_at = NOW()
	WHERE id = $2 AND saved_at IS NULL AND deleted_at IS NULL
)
INSERT INTO trip_stop_marks (stop_id, trip_id, status, via, visited_on)
SELECT unnest($1::uuid[]), $2, 2, 2, NULL
ON CONFLICT (stop_id) DO UPDATE
SET status = 2, via = 2, visited_on = NULL, marked_at = NOW()
WHERE trip_stop_marks.status = 3
RETURNING stop_id
```
One query per trip for the matches; the existing unique index on `(user_id, poi_id, visited_at)` serves it.
- [ ] **Step 5: Implement the service.** `TripProgress`: parse, owner check, `SeenBefore`, and `s.achiever.EarnedOnTrip` when an achiever is set. `MarkSeenStops`, in order:
  1. Parse the trip id (`ErrNotFound` when it is not a uuid); `ctx = WithTrip(ctx, tid)`; store a valid zone as `MarkStop` does.
  2. Load the trip (owner check); `every := trip.EveryStop()`.
  3. `SeenBefore`; keep the requested ids that parse and are in it; none left returns the zero result.
  4. `MarkSeen`; for each returned id set the stop's `Status = StopDone` and `Via = ViaHistory` in the loaded trip.
  5. `stampFinished(ctx, trip, -1)`; `DaysFinished` is how many days it stamped, `TripFinished` its `tripNow`, `EveryStop` is `!every && trip.EveryStop()`.
  6. With points on, `payFinished` over the stamped days (history-only ones are withheld inside it).
  7. When something was marked, `s.evaluate(ctx, userID)` once.
  It never calls `logVisit`, `firstCity`, `firstNeighborhood` or a stop award.
- [ ] **Step 6: Implement the handlers.** Each checks the switch first (`connect.CodeUnimplemented`, `errors.New("trip progress is not enabled")`), then `caller`. `MarkSeenStops` wraps the context with `collectUnlocks`. Errors go through `h.connectErr`.
- [ ] **Step 7: Run.** `go test ./internal/domain/gamification/`, then `go test -tags=integration -p 1 -count=1 ./internal/domain/gamification/`. Expected: PASS.
- [ ] **Step 8: Commit.** `git add internal/domain/gamification` with `feat(gamification): places seen before, and marking them seen for no points`.

---

### Task 11: The switch

**Files:**
- Modify: `pkg/config/environ.go` (`:65`), `pkg/config/config.go` (`:77-79`, `:631`), `pkg/config/characterization_test.go` (`:201`)
- Modify: `internal/domain/entitlement/handler.go` (`:35-52`, `:103-112`)
- Modify: `cmd/api/dependencies.go` (`:1242-1252`, `:1515`), `cmd/api/fixday_wiring.go` (one helper)
- Test: `internal/domain/entitlement/handler_test.go`, `cmd/api/fixday_wiring_test.go`, `cmd/api/e2e_test.go`

**Interfaces:**
- Consumes: `Entitlements.TripProgress`; `achievements.Service.WithTripProgress`; `gamification.Handler.WithTripProgress`.
- Produces: `config.SocialConfig.TripProgressEnabled bool` (`TRIP_PROGRESS_ENABLED`, default false); `func (h *Handler) WithTripProgress(on bool) *Handler` on the entitlement handler; `func tripProgressOn(on bool, h *gamification.Handler) bool` in `cmd/api`.

- [ ] **Step 1: Write the failing tests.**
  - `characterization_test.go`: add `flag("TRIP_PROGRESS_ENABLED", "Social.TripProgressEnabled", false),` after the `ACHIEVEMENTS_ENABLED` row.
  - Entitlement: `TestGetEntitlementsReportsTripProgress`, beside the `fix_my_day` test: false by default, true after `WithTripProgress(true)`, and `FixMyDay` unaffected either way.
  - `fixday_wiring_test.go` `TestTripProgressOn`: `(true, nil)` is false; `(false, handler)` is false; `(true, handler)` is true.
  - e2e `TestTripProgressIsWired`, shaped like `TestFixMyDayIsWired` (`e2e_test.go:541-566`), with a helper `tripProgressEntitlement` beside `fixMyDayEntitlement` (`:438-447`). Unset: the entitlement is false and `GetTripProgress` with a random uuid is `connect.CodeUnimplemented`. In a second subtest with `t.Setenv("TRIP_PROGRESS_ENABLED", "true")` and a fresh `bootServer`: the entitlement is true, `GetTripProgress` with a random uuid is `connect.CodeNotFound`, and `ListAchievements` reports `Total 85` against `79` in the first.
- [ ] **Step 2: Run.** `go test ./pkg/config/ ./internal/domain/entitlement/ ./cmd/api/`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - Config: `TripProgressEnabled string \`env:"TRIP_PROGRESS_ENABLED"\`` in `environ.go`; the `SocialConfig` field with the comment "TripProgressEnabled turns on trip progress: Entitlements.trip_progress, GetTripProgress, MarkSeenStops and the three trip achievements. Off by default."; `TripProgressEnabled: asBool(raw.TripProgressEnabled, false),`. No `os.Getenv` and no `envFlag`.
  - Entitlement: a `tripProgress` field, `WithTripProgress`, and `TripProgress: h.tripProgress` in the response.
  - Wiring: read `d.Config.Social.TripProgressEnabled` once. `d.achievements` gets `.WithTripProgress(on)` where it is built (`:1242-1245`); `gamification.NewHandler(...)` gets `.WithTripProgress(on)` (`:1252`); the entitlement handler gets `.WithTripProgress(tripProgressOn(on, d.GamificationHandler))` (`:1515`). `tripProgressOn` is the flag and a handler to answer, as `fixMyDayOn` is.
- [ ] **Step 4: Run.** Step 2's command, then `go test -tags=e2e -p 1 -count=1 -run 'TestTripProgressIsWired|TestFixMyDayIsWired' ./cmd/api/...`. Expected: PASS.
- [ ] **Step 5: Commit.** `git add pkg/config internal/domain/entitlement cmd/api/dependencies.go cmd/api/fixday_wiring.go cmd/api/fixday_wiring_test.go cmd/api/e2e_test.go` with `feat(entitlement): trip_progress reports the switch that gates trip progress`.

---

### Task 12: The recap's days card

**Files:**
- Modify: `internal/domain/recap/facts.go` (`:11-51`), `internal/domain/recap/repository.go` (`LoadTripFacts` `:426-442`, `loadDays` `:550-575`), `internal/domain/recap/builder.go` (`:369-400`), `internal/domain/recap/redact.go` (`:137-154`)
- Test: `internal/domain/recap/builder_test.go`, `internal/domain/recap/redact_test.go`, `internal/domain/recap/repository_integration_test.go`

**Interfaces:**
- Consumes: `walkvisits.Count`; `DaysCard.FinishedOn`, `DaysCard.Visits`, `DaysCard.EveryStop`.
- Produces: `TripFacts.FinishedAt *time.Time` and `TripFacts.Visits int`.

- [ ] **Step 1: Write the failing tests.**
  - `builder_test.go` `TestDaysCardCarriesTheStamp`: facts with one completed day, `StopsPlanned 3`, `FinishedAt 2026-03-03T23:30Z`, `Visits 2`.

| Zone | StopsDone | FinishedOn | Visits | EveryStop |
|---|---|---|---|---|
| `Europe/Lisbon` | 3 | `2026-03-03` | 2 | true |
| `Asia/Tokyo` | 3 | `2026-03-04` | 2 | true |
| `Europe/Lisbon` | 2 | `2026-03-03` | 2 | false |
| `Europe/Lisbon`, `FinishedAt nil` | 3 | `""` | 2 | false |

  - `redact_test.go`: a days card with the three fields set keeps all three through the redaction.
  - `repository_integration_test.go` `TestLoadTripFactsReadsTheStamp`: `finished_at` set, walked marks on 1 and 9 October, one `via = 2` mark: `FinishedAt` equals the seed, `Visits == 2`, and `StopsDone` counts the history tick too.
- [ ] **Step 2: Run.** `go test ./internal/domain/recap/`. Expected: FAIL to compile.
- [ ] **Step 3: Implement.** `LoadTripFacts`' trip query also selects `t.finished_at`. `loadDays` runs one more query, `SELECT DISTINCT visited_on FROM trip_stop_marks WHERE trip_id = $1 AND status = 2 AND via = 1 AND visited_on IS NOT NULL`, and sets `f.Visits = walkvisits.Count(dates)`. In `days`: `FinishedOn` is `LocalDate(*f.FinishedAt, loc).Format(time.DateOnly)` when set; `Visits`; `EveryStop` is `f.FinishedAt != nil && f.StopsPlanned > 0 && f.StopsDone == f.StopsPlanned`. `redact.go` copies the three fields. The card's headline is not changed.
- [ ] **Step 4: Run.** Step 2's command, then `go test -tags=integration -p 1 -count=1 ./internal/domain/recap/`. Expected: PASS, goleak clean.
- [ ] **Step 5: Commit.** `git add internal/domain/recap` with `feat(recap): the days card says when the trip was finished and over how many visits`.

---

### Task 13: Whole-branch check

**Files:** none, unless a check finds something.

- [ ] **Step 1:** `go mod download`, then `make check-all`. Expected: PASS.
- [ ] **Step 2:** `go test -tags=integration -p 1 -count=1 ./internal/domain/gamification/ ./internal/domain/achievements/ ./internal/domain/trip/... ./internal/domain/recap/ ./internal/domain/entitlement/ ./internal/domain/tripaction/ ./pkg/db/... ./pkg/config/`. Expected: PASS, and no goleak failure from `achievements`, `trip` or `recap`.
- [ ] **Step 3:** `go test -tags=e2e -p 1 -count=1 ./cmd/api/...`. Expected: PASS.
- [ ] **Step 4:** `make nilaway`. Report only. Read every finding in a file this branch touched; change code only where the path is real.
- [ ] **Step 5: Verification list.** Confirm each line of the approved plan's server list has its test:

| Verification | Test |
|---|---|
| finish with points off | `TestFinishStampsWithPointsOff`, `TestTripFinishesOnceAndWithPointsOff` |
| `trip_finished` exactly once, incl. leftover ticks | `TestFinishSignalsFollowTheStamp`, `TestTripFinishesOnceAndWithPointsOff` |
| finished only from history, award withheld | `TestMarkSeenStopsFinishesAndPaysNothing` |
| stamp survives a new day and a new stop | `TestSaveTripKeepsTheFinishedStamp` |
| Every stop on, off after a stop is added | `TestEveryStopFiresWhenItBecomesTrue` |
| visits 1,2,3 is 1; 1,9 is 2 | `TestCount`, `TestTripCountersOnTheRealSchema` |
| MarkSeenStops pays 0, then pays after a walk | `TestMarkSeenStopsFinishesAndPaysNothing`, `TestWalkingAHistoryTickPaysWhatWasWithheld` |
| copy-trip farm | `TestACopiedTripCannotBeFarmed`, `TestACopyStartsUnfinished` |
| CountFullDays ignores via=2 | `TestTripCountersIgnoreHistoryTicks` |
| attribution trip_id set | `TestEvaluateStampsTheTrip`, `TestGrantStampsAndReadsTheTrip` |
| 0149 up and down, backfill quiet | `TestMigration0149BackfillsStampsAndWalkDates`, `TestMigration0149BackfillsTripAchievementsQuietly` |
| goleak and nilaway | Steps 2 and 4 |

- [ ] **Step 6:** `git status --short` prints nothing; `git diff origin/main --stat -- go.mod go.sum gen` prints nothing. Commit only if a step above changed a file, with the paths it changed and `chore: trip progress branch checks`.

---

### Task 14: Switch to the tag, push, open the PR

**Not an unattended task.** Precondition, owner-gated: proto PR #70 is merged and `v5.64.0` is tagged. If the tag is missing, stop and ask. Merging the server PR is the owner's.

**Files:**
- Delete (untracked): `go.work`, `go.work.sum`
- Modify: `go.mod`, `go.sum`, `gen/**`

- [ ] **Step 1: Verify the tag holds the contract.**
```bash
P=/Volumes/PortableSSD/Work/production/apps/Loci/.worktrees/proto-trip-progress
git -C "$P" fetch origin --tags
git -C "$P" rev-parse v5.64.0
git -C "$P" merge-base --is-ancestor 6443216a v5.64.0 \
  || git -C "$P" diff --exit-code 6443216a v5.64.0 -- proto gen/go
```
The second form covers a squash merge. If both fail, stop: the tag differs from what this branch was built against.
- [ ] **Step 2: Leave the workspace.** `rm go.work go.work.sum`, then `go build ./...`. Expected: FAIL (`undefined` proto fields), which proves the workspace is gone.
- [ ] **Step 3: Bump.** `GOPROXY=direct GONOSUMDB=github.com/FACorreiaa/loci-connect-proto go get github.com/FACorreiaa/loci-connect-proto/v5@v5.64.0`, then `make generate` (it regenerates `gen/` from the tag, tidies and vendors; `vendor/` is ignored). `git status --short` shows only `go.mod`, `go.sum` and `gen/`.
- [ ] **Step 4: Full run.** `go mod download`, `make check-all`, Task 13's Steps 2 and 3. Expected: PASS.
- [ ] **Step 5: Commit.** `git add go.mod go.sum gen` with `build: loci-connect-proto v5.64.0`.
- [ ] **Step 6: Push and open the PR.** `git push -u https://github.com/FACorreiaa/loci-connect-api.git feat/trip-progress` (the SSH remote fails on this machine), then `gh pr create` against `main`, titled `feat: trip progress (finished stamp, seen before, trip achievements)`. The body lists: the switch and that it is off by default; what is always on (columns, stamps, the `trip_finished` fix); the behaviour changes of Task 5's table; migration 0149 and that its backfill is quiet; the corrections to the design; and the note for the client plans below. Stop here. Do not merge.

**Note for the web and iOS plans** (put it in the PR body): a trip with nothing left to tick and no `finished_at` has a finished day with no stamp. The client calls the existing `CompleteTripDay` for that day; the marks decide, and the answer's `trip_completed` is true once.
