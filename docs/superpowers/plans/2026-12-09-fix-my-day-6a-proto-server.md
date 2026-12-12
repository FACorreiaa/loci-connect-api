# Fix My Day 6a (proto v5.61.0 and server) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The server fixes today's day of a trip (running late, raining, this is closed, cut one) as one auto-applied edit, from the `TripService.FixDay` RPC, any chat box and Ask Loci, behind four flags that default off, and answers Phase 4 clients on the existing `trip_edit` / `trip_edited` events with no client change.

**Architecture:**
- **A pure planner, an orchestrator, one write.** `trip.PlanDayFix` (no I/O, no model) turns a plain input struct into ordered steps of `StopOp`s. `tripaction.Service.FixDay` builds that input (place data, held opening hours, hourly rain, city time zone), resolves replacements, spends one edit unit and writes every op through the existing `trip.Service.EditStops` with source `fix_day`: one version, one snapshot.
- **A skip is a mark, written in the save's transaction.** `StopSkip` never deletes a stop. `writeTrip` inserts the SKIPPED marks and records their ids on the snapshot row, so `RestoreTripVersion` (the shipped Undo) can take back exactly the marks that fix made. Every save now reads marks back, so every response shows real statuses.
- **Three doors, one engine.** The RPC and a confirmed co-planner card call `FixDay`. Chat and Ask Loci call `FixTurn`, which is `FixDay` for the owner and a `fix_day` suggestion card for a co-planner, and answers as a `tripaction.EditResult` so the Phase 4 `trip_edit` / `trip_edited` payloads carry it.
- **The model picks one id.** Only the replacement picker calls a model, on at most 8 stored places, with message tracing switched off for the call.

**Tech Stack:** Go, Connect, pgx/v5, goose migrations, Postgres (testcontainers), buf, OpenTelemetry, Open-Meteo. No new dependencies.

**Spec:** `docs/superpowers/specs/2026-12-09-fix-my-day-design.md` (committed as 90851de). Section 1 binds. Background: issue FACorreiaa/loci-connect-api#197; the spec wins where they differ.

## Global Constraints

- **Server worktree:** `/Volumes/PortableSSD/Work/production/apps/Loci/.worktrees/server-fix-day`, branch `feat/fix-my-day` (off 0a8b946). Paths below are relative to it. Never work on `main`.
- **Proto worktree (Task 1 creates it):** `/Volumes/PortableSSD/Work/production/apps/Loci/.worktrees/proto-fix-day`, branch `feat/fix-my-day`, off proto `origin/main`. Never use the main proto checkout at `apps/Loci/loci-connect-proto`.
- **Go env, before every command:** `export GOCACHE=/Volumes/PortableSSD/.cache/go-build GOTMPDIR=/Volumes/PortableSSD/.cache/go-tmp GOLANGCI_LINT_CACHE=/Volumes/PortableSSD/.cache/golangci-lint`
- **Haiku 5.5** comes first. Never send `temperature`, `top_p`, `top_k` or an assistant prefill. Read `platform/infra/docs/llm-haiku-trial.md`.
- **Tests:** stub servers only, never a real key or a network call; integration tests follow the repo's existing Postgres pattern (`//go:build integration`, the package's `TestMain` pool: `testTripDB` in `trip`, `testDB` in `tripaction`, `recents`, `tripbrief`).
- **Coordinates** never appear in logs, prompts, trace spans or the database. Hourly weather is asked for the city centre. Position is used only for walking time and detours. `summary` and `why` are stored (`trip_snapshots`, `trip_edit_requests`), so no wording is built from a position.
- **Proto:** all changes additive, tag `v5.61.0`. **Migration:** 0146 (check that it is still the next free number), one `0146_fix_my_day.up.sql` holding both goose sections, as `pkg/db/migrations/0145_trip_edit_requests.up.sql` does.
- **Flags,** all default off, read in `cmd/api/dependencies.go` with `envFlag` / `envInt`:
  - `FIX_MY_DAY_ENABLED`
  - `FIX_DAY_LLM_PICK_ENABLED`
  - `FIX_DAY_RAIN_THRESHOLD` (default 60, a percentage)
  - `TRIP_BRIEF_FIX_LINKS_ENABLED`
- **Flags off means today's behaviour,** with two exceptions that ship unflagged: every save response now carries statuses read from `trip_stop_marks` (Task 3), and trip briefs leave out stops that are not OPEN (Task 17).
- **Server repo:** the pre-commit hook runs gofumpt, check-migrations, golangci-lint and `make check-all` (race tests). Commits must pass it; never use `--no-verify`.
- **Commit trailer:** `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- **Server proto bump:** `GOPROXY=direct GONOSUMDB=github.com/FACorreiaa/loci-connect-proto go get github.com/FACorreiaa/loci-connect-proto/v5@v5.61.0`, then `make generate`. The server commits its own `gen/`.
- **Proto git transport:** SSH push fails on this machine; use `git -c credential.helper='!gh auth git-credential'` over HTTPS. Proto CI is red for everyone (expired `BUF_TOKEN`); do not gate on it.
- **Rules that hold in every task (spec sections 1 and 4):**
  - Today only, in that day's city. A travel day answers "nothing to do". Any other day is `InvalidArgument`.
  - Never touched: stops that are DONE or SKIPPED, locked (`Stop.Locked`) or pinned (`booking_url`); every stop on another day. A move never targets a travel day, a completed day, a past day or a day in another city.
  - A fix never deletes a stop: out of today means SKIPPED, a move or a replacement.
  - Unknown hours, or a holiday with uncertain hours, never cause a change.
  - At most 4 changes per fix. A shift is one change; a rain swap is one change. Never half a shift.
  - Untimed stops never get a time.
  - A fix that changed nothing charges nothing.
- **Stop status values:** OPEN is 0 (no mark) or 1, DONE 2, SKIPPED 3 (`gamification.go:515-517`, `trip_stop_marks.status IN (2,3)`).

## Review Focus

1. **A message that holds a fix phrase but asks for something else:** a question ("is the Louvre closed on Mondays?"), another day ("drop one of the museums on day 3") or an ordinary edit beside it. The turn is a search or an ordinary edit, and today is untouched. Tests in Task 14.
2. **A stop ticked DONE between the fix's load and its write:** DONE wins, the fix plans again around it, the response reports no SKIPPED change for it, and Undo does not re-open it. Tests in Tasks 3 and 12.
3. **The weather call fails or times out on Raining:** the fix still answers within its budget, only the tapped hour and the next are wet, and nothing is moved to a "dry" day nobody verified. Tests in Tasks 9 and 12.
4. **Around midnight far from UTC** (Tokyo, Honolulu) or with a device in another zone: the day that is today in the city is fixable, yesterday's and tomorrow's are refused. Tests in Tasks 10 and 12.
5. **No opening hours at all** (a city outside Portugal and Spain, or `PLACE_CHECK_ENABLED` off): no chip moves or skips a stop over hours, Cut one falls back to detour then last, and a replacement is labelled hours-unverified. Tests in Tasks 6, 7 and 11.

---

### Task 1: Proto v5.61.0

**Files** (in the proto worktree):
- Modify: `proto/loci/trip/trip.proto`, `proto/loci/chat/chat.proto`
- Regenerate: `gen/**`

**Not an unattended task.** Merging the PR, pushing the tag and `buf push` each need **owner approval**; stop and ask before each.

**Interfaces:** produces, exactly as spec section 6 lists them (field numbers included):

| Where | Addition |
|---|---|
| `trip.proto` imports | `import "loci/achievement/achievement.proto";` (it imports only validate and timestamp, so no cycle; `gamification.proto` must not be imported, it imports `trip.proto`) |
| new enum `FixReason` | `FIX_REASON_UNSPECIFIED = 0`, `_RUNNING_LATE = 1`, `_RAINING = 2`, `_CLOSED = 3`, `_CUT_ONE = 4` |
| new enum `FixChangeKind` | `FIX_CHANGE_KIND_UNSPECIFIED = 0`, `_RETIMED = 1`, `_MOVED_DAY = 2`, `_REPLACED = 3`, `_SKIPPED = 4`, `_REORDERED = 5` |
| new `FixChange` | `kind = 1`, `stop_id = 2`, `stop_name = 3`, `optional int32 from_start_minute = 4`, `to_start_minute = 5`, `from_duration_minutes = 6`, `to_duration_minutes = 7`, `to_day_id = 8`, `to_day_number = 9`, `new_stop_id = 10`, `new_stop_name = 11`, `hours_unverified = 12`, `why = 13` |
| new `FixDayRequest` | `trip_id = 1`, `day_id = 2`, `reason = 3`, `optional string stop_id = 4`, `optional double latitude = 5`, `optional double longitude = 6`, `timezone = 7`, `base_version = 8`, `request_id = 9` |
| new `FixDayResponse` | `TripDraft trip = 1`, `repeated FixChange changes = 2`, `summary = 3`, `prior_version = 4`, `applied_version = 5`, `nothing_to_do = 6`, `optional DayFinish finish = 7` |
| new `DayFinish` | `points_awarded = 1`, `day_finished = 2`, `trip_finished = 3`, `repeated loci.achievement.Achievement unlocked = 4` |
| `TripService` | `rpc FixDay(FixDayRequest) returns (FixDayResponse);` |
| `chat.proto` `TripEditPayload` | `repeated loci.trip.FixChange changes = 10;`, `optional loci.trip.DayFinish finish = 11;` |
| `chat.proto` `TripAction.kind` | `FixDayAction fix_day = 11;` with new `FixDayAction { loci.trip.FixReason reason = 1; string day_id = 2; string stop_id = 3; }` |

Validation, as neighbouring messages do it: `trip_id`, `day_id`, `stop_id` are uuids (`stop_id` may be empty); `reason` is `defined_only` and not 0 on `FixDayRequest` and `FixDayAction`; latitude within ±90, longitude within ±180; `timezone` and `request_id` at most 64 characters. Comment on `FixDayRequest.latitude`: read once at the tap, never stored or logged. Comment on `DayFinish`: the same meaning as `MarkStopResponse`'s fields of the same names.

**Steps:**

- [ ] **Check the tag is free and create the worktree.**
  ```
  cd /Volumes/PortableSSD/Work/production/apps/Loci/loci-connect-proto   # only to add the worktree; edit nothing here
  git -c credential.helper='!gh auth git-credential' ls-remote --tags https://github.com/FACorreiaa/loci-connect-proto.git | tail -3
  git -c credential.helper='!gh auth git-credential' fetch https://github.com/FACorreiaa/loci-connect-proto.git main:refs/remotes/origin/main
  git worktree add ../.worktrees/proto-fix-day -b feat/fix-my-day origin/main
  ```
  Expected: the newest tag is `v5.60.0`. If `v5.61.0` exists, stop and ask the owner.
- [ ] **Re-check the numbers on the fetched `origin/main`:** `TripEditPayload` 10 and 11, `TripAction.kind` 11 are free (verified at 5ba12339). If any is taken, stop and ask; do not renumber.
- [ ] **Write the check first** (not committed): `grep -q 'FIX_REASON_CUT_ONE' gen/go/loci/trip/trip.pb.go && grep -q 'TripServiceFixDayProcedure' gen/go/loci/trip/tripconnect/trip.connect.go && grep -q 'TripAction_FixDay' gen/go/loci/chat/chat.pb.go`. Expected now: exit 1.
- [ ] **Edit the two proto files** with exactly the table above.
- [ ] **Lint and prove it is additive:** `buf lint && buf breaking --against 'https://github.com/FACorreiaa/loci-connect-proto.git#branch=main'`. Expected: no output.
- [ ] **Generate:** `buf generate`, then `go build ./gen/go/...`. The header of `gen/go/loci/trip/trip.pb.go` still names `protoc-gen-go v1.36.10`. Leave version-only churn in untouched files out of the commit.
- [ ] **Run the check.** Expected: exit 0.
- [ ] **Commit:** `feat(trip): FixDay RPC, fix changes and day finish on trip edits`
- [ ] **Push the branch and open the PR** over HTTPS.
- [ ] **Owner approval required: merge the PR.**
- [ ] **Owner approval required: tag.** Fetch `main`, confirm `git log -1 origin/main` is this PR's merge and `v5.60.0` is still the newest tag, then `git tag v5.61.0 origin/main` and push the tag.
- [ ] **Check the tag contains the change:** `git show v5.61.0:proto/loci/trip/trip.proto | grep -q 'rpc FixDay' && git show v5.61.0:proto/loci/chat/chat.proto | grep -q 'fix_day = 11' && echo ok`. Expected: `ok`.
- [ ] **Owner approval required: publish** from a clean worktree of the tag: `git worktree add ../.worktrees/proto-v5.61.0 v5.61.0 && cd ../.worktrees/proto-v5.61.0 && make push`.

Every later task depends on the tag.

---

### Task 2: Server on v5.61.0

**Files:**
- Modify: `go.mod`, `go.sum`, `gen/**` (via `make generate`)
- Create: `internal/domain/trip/fixday_handler.go`
- Test: `internal/domain/trip/fixday_handler_test.go`

**Interfaces:**
- Consumes: `tripv1.FixDayRequest`, `tripv1.FixDayResponse` (Task 1).
- Produces: `func (h *Handler) FixDay(ctx context.Context, req *connect.Request[tripv1.FixDayRequest]) (*connect.Response[tripv1.FixDayResponse], error)`, answering `CodeUnimplemented` ("fix my day is not enabled") while no fixer is attached. Task 13 fills it in.

**Steps:**

- [ ] **Failing test** `TestFixDayWithoutAFixerIsUnimplemented`: `NewHandler(repo, "", nil, nil).FixDay(...)` returns `connect.CodeUnimplemented`. Run `go test ./internal/domain/trip/ -run TestFixDayWithoutAFixer -count=1`. Expected: FAIL (does not compile).
- [ ] **Bump and regenerate** with the `go get` line from Global Constraints, then `make generate`. `git status` shows only `go.mod`, `go.sum`, `gen/`.
- [ ] **Implement** the stub.
- [ ] **Run** the test and `go build ./...`. Expected: PASS.
- [ ] **Commit:** `chore(proto): adopt v5.61.0`

---

### Task 3: Retime and skip ops, marks written in the save

**Files:**
- Create: `pkg/db/migrations/0146_fix_my_day.up.sql`
- Modify: `internal/domain/trip/stop_edits.go` (`StopOpKind`, `StopOp`, `EditStops` at :199-262)
- Modify: `internal/domain/trip/repository.go` (`Trip` at :173, `writeTrip` at :574, `insertSnapshot` at :747)
- Test: `internal/domain/trip/stop_edits_test.go`, `internal/domain/trip/fix_marks_integration_test.go` (create)

**Interfaces:**
- Produces:
  - `StopRetime`, `StopSkip` appended to `StopOpKind` after `StopMoveOp`; `StopOp` gains `Start, Duration *int32` (StopRetime; nil keeps the current value).
  - `const FixSource = "fix_day"`; `const StopStatusDone, StopStatusSkipped int16 = 2, 3`; `func (s TripStop) Open() bool` (status 0 or 1).
  - `var ErrStopNotOpen = invalid("that stop is already done or skipped")` (wraps `ErrInvalidEdit`, as `ErrStopNotFound` does at `stop_edits.go:20`).
  - `Trip` gains unexported per-save fields, reset where `restoreIDs` is: `skipIDs []uuid.UUID`, `restoredVersion int64` (Task 4).
  - Every `SaveTrip` (and so `EditStops`) returns stops whose `Status` and `StatusAt` are what `trip_stop_marks` holds.

**Migration 0146** (first run `ls pkg/db/migrations | tail -3` and confirm 0145 is the last):
```sql
ALTER TABLE cities ADD COLUMN timezone TEXT;
ALTER TABLE trip_snapshots ADD COLUMN skipped_stop_ids UUID[] NOT NULL DEFAULT '{}';
```
Down drops both columns.

**Rules:**
- `StopRetime`: sets `StartMinute` and/or `DurationMinutes`; refuses (`ErrInvalidEdit`) a start outside 0–1439 or a duration outside 1–1440.
- `StopSkip`: refused with `ErrInvalidEdit` unless `meta.Source == FixSource`, and with `ErrStopNotOpen` unless the stop is `Open()`. `EditStops` reloads the trip before it applies the ops (`editDays`, `stop_edits.go:162`) and a tick never bumps the version, so a stop ticked since the caller planned is refused here, not written over. It sets the in-memory status to SKIPPED and appends the id to `t.skipIDs`. The stop stays on its day.
- `writeTrip`, after `keepFieldState` and before `insertSnapshot`, in this order:
  1. When `t.ChangeSource == FixSource` and `skipIDs` is not empty: `INSERT INTO trip_stop_marks (stop_id, trip_id, status) SELECT unnest($1::uuid[]), $2, 3 ON CONFLICT (stop_id) DO NOTHING RETURNING stop_id`. **An existing mark wins:** this covers only the tick that lands between that reload and this insert. Only the returned ids go on the snapshot.
  2. Read back `SELECT stop_id, status, marked_at FROM trip_stop_marks WHERE trip_id = $1` and set `Status` / `StatusAt` on every stop (0 and nil when there is no mark).
  3. `insertSnapshot` writes the returned ids to `skipped_stop_ids` (`'{}'` otherwise).

**Steps:**

- [ ] **Failing unit tests** in `stop_edits_test.go`:
  - `TestStopRetimeKeepsWhatIsNil`: retime with only `Start` leaves the duration; with only `Duration` leaves the start.
  - `TestStopRetimeRefusesOutOfRange`: start 1440 and duration 0 are `ErrInvalidEdit`.
  - `TestStopSkipNeedsAnOpenStop`: skipping a DONE or SKIPPED stop is `ErrStopNotOpen`, and `errors.Is(err, ErrInvalidEdit)` holds.
- [ ] **Failing integration tests** in `fix_marks_integration_test.go` (helpers `keptRepo`, `newTripUser`, `saveTracked`, `snapshotCount`, `editStopsService`):
  - `TestSkipOnlyFixBumpsTheVersion`: `EditStops` with one `StopSkip`, source `fix_day` → version +1, one new snapshot, the stop is still on its day, returned `Status == 3`, one `trip_stop_marks` row with status 3, and the snapshot's `skipped_stop_ids == {stop}`.
  - `TestSkipRefusedOutsideAFix`: the same op with source `ai_edit` is `ErrInvalidEdit`; no mark, no version.
  - `TestSkipOfATickedStopIsRefused` (Review Focus 2): insert a DONE mark by SQL, then `EditStops` with a `StopSkip` for it → `ErrStopNotOpen`; no version, no snapshot.
  - `TestSkipInsertLosesToATickInTheSameWindow` (Review Focus 2; through `repo.SaveTrip` directly, since `EditStops` would reload): `GetTrip`, set `ChangeSource = FixSource` and `skipIDs = {stop}` on the loaded trip, insert a DONE mark by SQL, then `SaveTrip` → the mark stays 2, the returned status is 2, `skipped_stop_ids == {}`.
  - `TestSaveResponseCarriesStoredStatuses`: mark a stop DONE through SQL, then `SaveTrip` a draft whose stop says status 0 → the returned stop is DONE; the snapshot JSON for that version says DONE too.
- [ ] **Run:** `go test ./internal/domain/trip/ -run 'TestStop(Retime|Skip)' -count=1` and `go test -tags=integration -p 1 -count=1 ./internal/domain/trip/ -run 'TestSkip|TestSaveResponse'`. Expected: FAIL.
- [ ] **Implement** the migration, the ops and the three `writeTrip` steps.
- [ ] **Run** both commands, then `make check-migrations`. Expected: PASS.
- [ ] **Commit:** `feat(trip): retime and skip stop ops, skip marks written with the save`

---

### Task 4: Undo re-opens what the fix skipped

**Files:**
- Modify: `internal/domain/trip/handler_tracking.go:287-349` (`RestoreTripVersion`), `internal/domain/trip/repository.go` (`writeTrip`)
- Test: `internal/domain/trip/fix_marks_integration_test.go`

**Interfaces:**
- Consumes: `Trip.restoredVersion`, `trip_snapshots.skipped_stop_ids` (Task 3).
- Produces: `RestoreTripVersion` sets `cur.restoredVersion = req.Msg.GetVersion()`. In `writeTrip`, before the mark read-back, when `t.ChangeSource == "restore"` and `t.restoredVersion == baseVersion-1`:
  ```sql
  DELETE FROM trip_stop_marks m USING trip_snapshots s
  WHERE s.trip_id = $1 AND s.version = $2 AND m.trip_id = $1
    AND m.stop_id = ANY(s.skipped_stop_ids) AND m.status = 3
  ```
  with `$2 = baseVersion`. Nothing else in a restore touches marks.

**Steps:**

- [ ] **Failing integration tests** (through `Handler.RestoreTripVersion`):
  - `TestUndoReopensSkippedStops`: fix-skip stops A and B (v2), restore `version=1, base_version=2` → both OPEN in the response and in `trip_stop_marks`; stop ids unchanged.
  - `TestUndoKeepsALaterTick`: after the fix, set A's mark to DONE by SQL; undo → A stays DONE, B is OPEN.
  - `TestUndoKeepsDayCompletion`: set `trip_days.completed_at` after the fix; undo leaves it set (decision 6).
  - `TestOlderRestoreLeavesMarksAlone`: fix-skip at v2, another edit at v3, restore `version=1, base_version=3` → the SKIPPED mark stays.
  - `TestRestoreResponseCarriesStoredStatuses`: a restore to a snapshot whose JSON says a stop is OPEN, while its mark is DONE, answers DONE.
- [ ] **Run:** `go test -tags=integration -p 1 -count=1 ./internal/domain/trip/ -run 'TestUndo|TestOlderRestore|TestRestoreResponse'`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(trip): undoing a fix re-opens the stops it skipped`

---

### Task 5: Day timeline

**Files:**
- Create: `internal/domain/trip/daytimeline.go`, `internal/domain/trip/dayfix.go` (the `FixStop` struct only)
- Test: `internal/domain/trip/daytimeline_test.go`

**Interfaces:**
- Produces (this task also creates `dayfix.go` holding only the `FixStop` struct, exactly as Task 7's Interfaces block gives it; Task 7 adds the rest of that file):
  ```go
  type Slot struct {
      StopID     uuid.UUID
      Start, End int  // minutes from local midnight
      Timed      bool // the stop has its own start_minute
  }
  // DaySlots estimates when each OPEN stop happens. For reasoning only:
  // nothing it returns is ever written to a stop.
  func DaySlots(stops []FixStop, dayStartMinute *int32, nowMinute int) []Slot
  ```
- A port of iOS `DayTimeline.slots` (`loci-ios` `Features/Trips/Model/DayTimeline.swift:26-52`) with the spec's two changes: only OPEN stops count, and the cursor for untimed stops never starts before `nowMinute`.

**Rules:** the cursor starts at `max(dayStartMinute or 540, nowMinute)`. A timed stop starts at its own start. An untimed stop starts at the cursor. Duration is `duration_minutes` or 90, clamped to 30–240. After each stop the cursor is its end plus 15.

**Steps:**

- [ ] **Failing tests** (table `TestDaySlots`):
  - two untimed stops, now 08:00 → `[540,630]`, `[645,735]`;
  - `dayStartMinute = 630` → the first starts at 630;
  - now 14:00 → the first untimed starts at 840;
  - a timed stop at 840 with duration 10, then an untimed with duration 600 → `[840,870]`, `[885,1125]`;
  - a DONE and a SKIPPED stop between two OPEN ones produce no slot and take no time.
- [ ] **Run:** `go test ./internal/domain/trip/ -run TestDaySlots -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(trip): day timeline estimate for untimed stops`

---

### Task 6: placecheck's held read

**Files:**
- Create: `internal/domain/placecheck/held.go`
- Modify: `internal/domain/placecheck/moves.go:91-125` (`openDay` uses `KnownOpen`; behaviour unchanged)
- Test: `internal/domain/placecheck/held_test.go`

**Interfaces:**
- Produces:
  ```go
  // Held answers for a stop as if it were on a day, from verifications
  // already stored. It never asks the map. Safe on a nil Planner: every
  // answer is then the zero Check (hours unknown).
  func (p *Planner) Held(ctx context.Context, days []Day) func(day int, s Stop) Check
  // KnownShut: the place was found, its hours read, they contradict the
  // visit, and the day is not a holiday with uncertain hours.
  func KnownShut(c Check) bool
  // KnownOpen: found, not a holiday, and open for the whole visit (timed) or
  // opening that day (untimed). The rule openDay already applies.
  func KnownOpen(c Check, timed bool) bool
  // LaterDay is the nearest day after today that s could move to from
  // days[from]: dated after today, not Fixed, same City, and no overlap
  // with a timed stop already on it. needOpen: the place must be KnownOpen
  // there; otherwise only a day it is KnownShut on is refused. index is
  // indexFor.
  func LaterDay(days []Day, from int, s Stop, eval func(int, Stop) Check, today time.Time, needOpen bool) (to, index int, ok bool)
  ```
- `Held` is `plan(ctx, days, false)`'s second result, wrapped so it is never nil. `suggestMoves` and its UTC "today" are not changed; `LaterDay` takes `today` from the caller (the city's date at UTC midnight). Spec section 4 asks for "known to be open" only on This is closed (`needOpen: true`); Running late and Raining say "a later day", so they pass `false` and a stop with no stored hours can still move.

**Steps:**

- [ ] **Failing tests:**
  - `TestHeldNeverAsksTheMap`: a `Finder` stub that fails the test when called; `Held` over a plan with unheld places returns `StatusUnchecked` and the stub is never called (`p.Wait()` first).
  - `TestHeldOnANilPlannerKnowsNothing` (Review Focus 5): `(*Planner)(nil).Held(ctx, days)(0, stop)` is the zero `Check`; `KnownShut` and `KnownOpen` are both false for it.
  - `TestKnownShutIgnoresUncertainHolidays`: `HoursShutThatDay` with `HolidayHoursUnknown` is not known shut.
  - `TestLaterDay` (table): skips a travel day (`Fixed`), a day in another city, a past day and today itself; refuses a day where the visit overlaps a timed stop; of two candidates takes the nearer; with `needOpen` a day with no verification is refused, without it that day is taken and only a known-shut day is refused.
  - `TestSuggestMovesUnchanged`: the existing `moves_test.go` suite still passes untouched.
- [ ] **Run:** `go test ./internal/domain/placecheck/ -count=1`. Expected: FAIL (new symbols).
- [ ] **Implement.**
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(placecheck): exported read of held hours and later-day lookup`

---

### Task 7: The fix planner: types, never-touched, Cut one, This is closed

**Files:**
- Modify: `internal/domain/trip/dayfix.go` (Task 5 created it with `FixStop`)
- Test: `internal/domain/trip/dayfix_test.go`

**Interfaces:**
- Consumes: `StopOp` kinds (Task 3), `DaySlots` (Task 5), `placecheck.KnownShut` / `KnownOpen` / `LaterDay` (Task 6), `routeorder.HaversineM`, `routeorder.Position`.
- Produces (later tasks use these names exactly):
  ```go
  type FixReason int     // FixRunningLate=1, FixRaining=2, FixClosed=3, FixCutOne=4 (the proto's values)
  type FixChangeKind int // FixRetimed=1, FixMovedDay=2, FixReplaced=3, FixSkipped=4, FixReordered=5

  type FixChange struct {
      Kind                                         FixChangeKind
      StopID                                       uuid.UUID
      StopName                                     string
      FromStart, ToStart, FromDuration, ToDuration *int32
      ToDayID                                      uuid.UUID
      ToDayNumber                                  int32
      NewStopID                                    uuid.UUID // filled by the orchestrator after the save
      NewStopName                                  string
      HoursUnverified                              bool
      Why                                          string
  }
  type FixStop struct {
      ID                    uuid.UUID
      POIID, Name, Category string
      Start, Duration       *int32
      Status                int16
      Locked, Pinned        bool
      Lat, Lon              *float64
  }
  type FixDayInfo struct {
      ID                uuid.UUID
      Number            int32
      Date              *time.Time
      City              string // compared only with another day's
      Travel, Completed bool
      Stops             []FixStop
  }
  type HoursFunc func(day int, s placecheck.Stop) placecheck.Check
  type FixInput struct {
      Reason         FixReason
      Days           []FixDayInfo
      Today          int                 // index into Days
      StopID         uuid.UUID           // FixClosed: the stop named
      NowMinute      int                 // minutes from midnight, city zone
      TodayDate      time.Time           // the city's date, at UTC midnight
      DayStartMinute *int32
      WetHours       []bool              // 24 flags for today; nil when the forecast is unknown
      DryDays        map[int]bool        // by day index; a missing day is unknown, not dry
      Position       *routeorder.Position
      Hours          HoursFunc           // nil: every hour is unknown
  }
  type ReplaceNeed struct {
      StopID   uuid.UUID
      Indoor   bool   // rain: the place must be indoor; closed: same kind
      Category string // the old stop's category
  }
  type FixStep struct {
      Line    string       // one sentence; also each change's Why
      Changes []FixChange  // one row per stop the step touches
      Ops     []StopOp
      Replace *ReplaceNeed // set: Ops are filled by the orchestrator once a place is found
      Else    *FixStep     // taken when no replacement is found; nil keeps the stop
  }
  type FixPlan struct {
      Steps   []FixStep
      Kept    []string // names of stops left as they are, for the summary
      Dropped []string // step lines the 4-change cap left out
      Note    string   // the sentence for a plan with no steps
  }
  func PlanDayFix(in FixInput) FixPlan
  func FixSummary(p FixPlan, applied []FixStep) string
  func (s FixStop) touchable() bool // Open(), not Locked, not Pinned
  ```
- `HoursFunc` carries the evaluator `placecheck.Planner.Held` returns rather than a parsed schedule per stop: holiday handling comes with it, and a table test supplies a closure.
- `PlanDayFix` keeps a working copy of the days and applies each step to it before planning the next, so a second move sees the first: unexported `type workingDays struct{ days []FixDayInfo; today int }` with `newWorkingDays(in FixInput) *workingDays`, `(w *workingDays) apply(step FixStep)` and `(w *workingDays) checkDays() []placecheck.Day` (`Fixed = Travel || Completed`).
- The cap counts `Steps`, not `Changes`: `capSteps(steps []FixStep, check func(applied []FixStep) bool) (kept, dropped []FixStep)` keeps the longest prefix of at most 4 steps for which `check` holds. `check` is "no two timed OPEN stops of today overlap, and today's timed stops are in start order". The prefix may be empty.

**Copy** (`Line`, and `Note` for a plan with no steps; `FixSummary` joins the applied lines with spaces, then `Left as is: A, B.` when `Kept` is set, then `Not done, to keep the changes few: X; Y.` when `Dropped` is set; with no applied step it is `Note`):

| Case | Sentence |
|---|---|
| skip | `Skipped %s.` |
| move to another day | `Moved %s to day %d.` |
| replace | `Swapped %s for %s.` plus ` Its hours are not verified.` when unverified |
| travel day | `Today is a travel day. Nothing to fix.` |
| closed stop is locked / pinned / DONE / SKIPPED | `%s is locked, so it stays.` / `%s has a booking, so it stays.` / `%s is already done.` / `%s is already skipped.` |
| cut one, nothing touchable | `Nothing left today that can be cut.` |

**Rules** (spec section 4, the two short chips):
- **Travel day:** no steps, the travel-day note, for every reason.
- **This is closed** (`in.StopID` on today): untouchable → no steps, the note above. Else one step: `LaterDay(needOpen: true)` → `StopMoveOp` (MOVED_DAY); else a `Replace` step (`Indoor: false`) whose `Else` is a `StopSkip` step; a stop with no category goes straight to the skip. "Closed" is the traveller's word: it needs no hours.
- **Cut one:** among touchable stops of today, skip one: the one with the worst known hours problem (`KnownShut`; order `HoursShutThatDay`, `HoursShutByThen`, `HoursClosesEarly`, `HoursOpensLater`; ties by day order); else the biggest detour `d(prev,s) + d(s,next) − d(prev,next)` over stops with a position, where `prev` of the first stop is `in.Position` when given; else the last one.

**Steps:**

- [ ] **Failing tests** (table per chip; build days with a small `fixDay(stops ...FixStop)` helper and hours with a `map[uuid.UUID]placecheck.Check` closure):
  - `TestNeverTouched`: for each of the four reasons, a day whose only other stops are pinned, locked, DONE and SKIPPED yields no op naming them, and no op names a stop on another day.
  - `TestTravelDayIsNothingToDo`: every reason → no steps, the travel-day note.
  - `TestClosedMovesToTheNearestLaterOpenDay`; `TestClosedReplacesWhenNoDayIsOpen` (step has `Replace`, its `Else` is a skip); `TestClosedSkipsAStopWithNoCategory`; `TestClosedLeavesALockedStop` (note `"Museu X is locked, so it stays."`).
  - `TestClosedNeverTargetsABadDay`: travel, completed, past and other-city days are never `ToDayID`.
  - `TestCutOnePrefersAKnownShutStop`; `TestCutOneFallsBackToTheBiggestDetour` (three stops in a line and one far off: the far one goes); `TestCutOneStartsTheDetourAtThePosition`; `TestCutOneTakesTheLastWithoutPositions`.
  - `TestUnknownHoursChangeNothing` (Review Focus 5): with `Hours == nil`, and with a holiday check whose `HolidayHoursUnknown` is true, Cut one still picks by detour and no step cites hours.
  - `TestCutOneOnUntimedAndMixedDays`: the same picks on an all-untimed day and a mixed one; no op is a `StopRetime`.
  - `TestCapKeepsTheLongestConsistentPrefix`: six steps and a `check` that fails for prefixes of length 3 and 4 → 2 kept, 4 dropped.
  - `TestFixSummaryCopy`: the exact sentences in the table.
- [ ] **Run:** `go test ./internal/domain/trip/ -run 'TestNeverTouched|TestTravelDay|TestClosed|TestCutOne|TestUnknownHours|TestCap|TestFixSummary' -count=1`. Expected: FAIL.
- [ ] **Implement** `dayfix.go`.
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(trip): fix planner with cut one and this is closed`

---

### Task 8: Running late

**Files:**
- Create: `internal/domain/trip/dayfix_late.go`
- Test: `internal/domain/trip/dayfix_late_test.go`

**Interfaces:**
- Consumes: Task 7's types, `workingDays`, `capSteps`, `LaterDay(needOpen: false)`.
- Produces: `func planLate(in FixInput, w *workingDays) FixPlan`, called from `PlanDayFix`.

**Rules:**
- `L` = `NowMinute` minus the start of the first OPEN timed stop of today, plus the walking time to it when `Position` and the stop's position are both known (`HaversineM × 1.3 / 1.3 m/s`, in minutes), rounded up to a multiple of 5. `L ≤ 5` → note `You're on time. Nothing to fix.` No OPEN timed stop → note `No timed stops left today. Nothing to fix.`
- **Step 1, the shift:** one step that retimes every touchable OPEN timed stop by `L` (one RETIMED change per stop, `Line`: `Moved the rest of today %d min later.`). Untimed stops are never retimed. A stop whose new start would pass 1439 is left out of the shift (`StopRetime` would refuse it and fail the whole write) and gets its own step: move it, else skip it.
- **Then, per shifted stop in start order,** at most one further step each:
  - it overlaps an untouchable timed stop, its hours are `HoursClosesEarly` (known), or it ends past 1440: shorten it to fit (`Shortened %s to %d min.`, RETIMED, minimum 30 min); else move it to a later day; else skip it;
  - it is known shut by its new start (`HoursShutByThen`, `HoursShutThatDay`): move it, else skip it.
- **Cap:** `capSteps` with Task 7's `check`. When even the shift alone fails the check, the plan has no steps and `Dropped` names them all.

**Steps:**

- [ ] **Failing tests** (table `TestRunningLate`; stops at 10:00, 12:00, 15:00 of 60 min unless said):
  - now 10:25, no position → `L = 25`, one step, three RETIMED changes to 10:25, 12:25, 15:25;
  - now 10:04 → no steps, `You're on time. Nothing to fix.`;
  - now 10:22, position 650 m (straight line) from the first stop → walking 11 min → `L = 35`;
  - all stops untimed → `No timed stops left today. Nothing to fix.`;
  - the first stop DONE → `L` is measured from the 12:00 stop;
  - a locked stop at 12:00 and `L = 90`: the 10:00 stop moves to 11:30 and is shortened to 30 min; the locked stop has no change;
  - the same with `L = 110`: shortening would leave under 30 min → moved to the next later day, hours unknown there included; with no usable later day → skipped;
  - a stop whose hours close at 16:00, shifted to 15:25–16:25 → shortened to 35 min;
  - a stop known shut by its new start → moved, else skipped;
  - unknown hours → shifted only, no second step;
  - a stop at 23:30 with `L = 45` → not in the shift's ops; its own step moves it, else skips it;
  - a mixed day: the untimed stops have no change and no `StopRetime`;
  - `L = 25` with five stops each needing a follow-up: the result has at most 4 steps, the day passes `check`, `Dropped` names the rest;
  - a shift that cannot be made consistent within 4 steps → no steps at all (never half a shift).
- [ ] **Run:** `go test ./internal/domain/trip/ -run TestRunningLate -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(trip): running late fix`

---

### Task 9: Raining

**Files:**
- Create: `internal/domain/trip/dayfix_rain.go`, `internal/domain/trip/dayfix_words.go`
- Test: `internal/domain/trip/dayfix_rain_test.go`

**Interfaces:**
- Consumes: Task 7's types, `workingDays`, `DaySlots`, `LaterDay(needOpen: false)`.
- Produces: `func planRain(in FixInput, w *workingDays) FixPlan`; `func IsOutdoor(category string) bool`; `func IsIndoor(category string) bool` (exported: the picker filters with `IsIndoor`).

**Word table** (`dayfix_words.go`; matched on `placematch.Tokens(category)`, as `placecheck.venueWords` is at `placecheck/service.go:47`). A category with words from both lists, or from neither, is neither outdoor nor indoor.
- **Outdoor:** `park`, `garden`, `gardens`, `beach`, `viewpoint`, `miradouro`, `mirador`, `lookout`, `square`, `plaza`, `praca`, `promenade`, `waterfront`, `trail`, `hike`, `hiking`, `walk`, `nature`, `lake`, `river`, `harbour`, `harbor`, `pier`, `bridge`, `street`, `neighborhood`, `neighbourhood`, `district`, `zoo`, `botanical`, `cemetery`, `ruins`, `monument`, `vineyard`, `rooftop`, `outdoor`.
- **Indoor:** `museum`, `museu`, `museo`, `gallery`, `galeria`, `church`, `cathedral`, `basilica`, `chapel`, `monastery`, `palace`, `library`, `aquarium`, `theatre`, `theater`, `cinema`, `restaurant`, `restaurante`, `cafe`, `coffee`, `bakery`, `pastry`, `bar`, `pub`, `tavern`, `winery`, `shop`, `shopping`, `mall`, `store`, `bookshop`, `bookstore`, `spa`, `indoor`.

**Rules:**
- Wet hours: `in.WetHours` (nil counts as all dry) with the hour of `NowMinute` and the next hour forced wet. A stop is in a wet hour when any hour of its slot is wet: its own times when timed, its `DaySlots` estimate when not.
- For each touchable outdoor stop in a wet hour, in day order, one step:
  1. **Swap** with a touchable indoor stop whose slot is wholly dry: timed with timed (the two exchange start minutes and list positions; each keeps its duration), untimed with untimed (they exchange list positions). Refused when either would be `KnownShut` at its new time or would overlap another timed stop. Two REORDERED changes, `Line`: `Swapped %s and %s.` A stop is a partner once.
  2. else **move** to the nearest later day with `DryDays[i] == true` (`LaterDay(needOpen: false)` over a copy of the days with every non-dry day marked `Fixed`). An unknown day is not dry. `Line`: `Moved %s to day %d.`
  3. else a **`Replace`** step (`Indoor: true`) with `Else == nil`.
  4. A stop left by all three is added to `Kept`; rain alone never skips (decision 5). With no steps the note is `Kept %s: nowhere drier to put it.` (names joined with `, `).
- No outdoor stop in a wet hour → note `No outdoor stop is in the rain. Nothing to fix.`
- Steps past the fourth go to `Dropped`.

**Steps:**

- [ ] **Failing tests** (table `TestRaining`):
  - a Park at 14:00 and a Museum at 17:00, wet 14–15, now 13:50 → one step, two REORDERED changes, the park at 17:00 and the museum at 14:00, and the museum before the park in the list;
  - both untimed → positions exchanged, no `StopRetime`;
  - a timed park and only an untimed museum → no swap (timed with timed only);
  - the swap would put the museum in an hour it is known shut → refused; falls to the move;
  - the swap would overlap a locked timed stop → refused;
  - no indoor partner and `DryDays = {2: true}`, with `Hours == nil` (no verification anywhere) → MOVED_DAY to day 3; the same with the park known shut on day 3 → not moved there;
  - no indoor partner and `DryDays` empty → a `Replace` step with `Indoor: true` and no `Else`;
  - a stop with category `"Experience"` is neither: it is never moved and never a partner;
  - the forecast says dry all day (`WetHours` all false), now 14:10, a park at 14:00 and one at 15:30 → both count as wet; a park at 18:00 does not;
  - `WetHours == nil` (Review Focus 3) → only the tapped hour and the next are wet, and no step moves a stop to another day;
  - `TestRainNeverSkips`: across every row above, no op is a `StopSkip` or a `StopRemove`;
  - six outdoor stops in the rain with six partners → 4 steps, 2 lines in `Dropped`;
  - `TestOutdoorIndoorWords`: `"Park"` outdoor, `"Art Museum"` indoor, `"Rooftop Bar"` neither, `""` neither.
- [ ] **Run:** `go test ./internal/domain/trip/ -run 'TestRain|TestOutdoorIndoor' -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(trip): raining fix`

---

### Task 10: Hourly rain, the city's time zone and dated trips

**Files:**
- Create: `internal/domain/localcontext/openmeteo_hourly.go`, `internal/domain/tripaction/fix_store.go`
- Test: `internal/domain/localcontext/openmeteo_hourly_test.go`, `internal/domain/tripaction/fix_store_integration_test.go`, `internal/domain/tripaction/fix_zone_test.go`

**Interfaces:**
- Produces:
  ```go
  // localcontext
  type HourlyPrecip struct {
      At      time.Time // wall clock in the forecast's zone
      ProbPct int       // 0..100
  }
  type HourlyForecast struct {
      Timezone string // IANA, as Open-Meteo resolved it
      Hours    []HourlyPrecip
  }
  func (a *OpenMeteoAdapter) Hourly(ctx context.Context, lat, lon float64) (HourlyForecast, error)

  // tripaction
  type DatedDay struct {
      Trip     trip.TripSummary
      DayID    uuid.UUID
      Date     time.Time // the day's calendar date, UTC midnight
      CityZone string    // cities.timezone, "" when not filled
  }
  type FixStore interface {
      CityZone(ctx context.Context, cityID uuid.UUID) (zone string, lat, lon *float64, err error)
      SetCityZone(ctx context.Context, cityID uuid.UUID, zone string) error
      UserZone(ctx context.Context, userID uuid.UUID) (string, error)
      // DaysBetween is the caller's own live trips' days dated from..to inclusive.
      DaysBetween(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]DatedDay, error)
  }
  func NewFixStore(pool *pgxpool.Pool) FixStore
  // fixZone is the first valid IANA zone of city, request, user; else UTC.
  func fixZone(cityZone, requestZone, userZone string) *time.Location
  // todayIn is t in loc, as a calendar date at UTC midnight.
  func todayIn(t time.Time, loc *time.Location) time.Time
  ```
- `Hourly` asks `/v1/forecast` with `hourly=precipitation_probability`, `timezone=auto`, `forecast_days=16`, and `apikey` when set (`openmeteo.go:83-95` is the daily twin). Cached under `"hourly:" + cacheKey(lat, lon)` for `ttlForecast`. Times parse as `2006-01-02T15:04` in the returned zone. The existing daily adapter returns a fraction; this one keeps the provider's percentage, which is what `FIX_DAY_RAIN_THRESHOLD` compares against.
- **`Hourly` errors carry no URL.** `http.Client.Do` wraps the request URL (which holds the coordinates) in `*url.Error`; return `fmt.Errorf("open-meteo hourly: %w", ue.Err)`.
- `CityZone` reads `cities.timezone` and the centre (`ST_Y(center_location)`, `ST_X(center_location)`, as `city_repository.go:139` does). `UserZone` reads `users.timezone` (`tripbrief/repository.go:23-36` shows the column). `DaysBetween` joins `trips` (owner, `deleted_at IS NULL`), `trip_days` (`date BETWEEN $2 AND $3`) and `cities` on `COALESCE(d.city_id, t.city_id)`; it fills `TripSummary` as `ListTripSummaries` does (`repository.go:398`). SQL cannot know each city's "today", so callers ask for UTC today ±1 and decide in Go.

**Steps:**

- [ ] **Failing tests:**
  - `TestHourlyParsesZoneAndPercent`: an `httptest` server (as `openmeteo_test.go:22` builds one) answers `{"timezone":"Europe/Lisbon","hourly":{"time":["2026-12-09T14:00","2026-12-09T15:00"],"precipitation_probability":[70,20]}}` → zone `Europe/Lisbon`, `Hours[0].ProbPct == 70`, `Hours[0].At` is 14:00 in Lisbon; the request has `timezone=auto` and `hourly=precipitation_probability`.
  - `TestHourlyIsCachedApartFromDaily`: `Forecast` then `Hourly` on the same coordinates make two requests; a second `Hourly` makes none.
  - `TestHourlyErrorHidesTheURL`: against a closed server, the error text contains neither `latitude` nor the coordinates.
  - `TestHourlyRejectsUnevenArrays`: `time` and `precipitation_probability` of different lengths is an error.
  - `TestFixZoneOrder` (table): city `Asia/Tokyo` beats request `Europe/Lisbon`; empty city → request; an invalid request zone (`"Mars/Base"`) → user; all empty → UTC.
  - `TestTodayInAcrossMidnight` (Review Focus 4): 2026-12-09 15:30 UTC is 2026-12-10 in `Asia/Tokyo` and 2026-12-09 in `Pacific/Honolulu`.
  - Integration `TestFixStoreCityZoneRoundTrip`; `TestFixStoreDaysBetween`: two owned trips with days on the window, a deleted trip, a trip the user is only a member of, and a trip outside the window → exactly the two owned ones, each with its `DayID`, `Date` and `CityZone`.
- [ ] **Run:** `go test ./internal/domain/localcontext/ -run TestHourly -count=1 && go test ./internal/domain/tripaction/ -run 'TestFixZone|TestTodayIn' -count=1 && go test -tags=integration -p 1 -count=1 ./internal/domain/tripaction/ -run TestFixStore`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(localcontext): hourly rain chance and the city's time zone`

---

### Task 11: Tracing switch and the replacement picker

**Files:**
- Modify: `pkg/ai/tracing.go` (sites :55, :111, :125)
- Create: `internal/domain/tripaction/fix_pick.go`
- Test: `pkg/ai/tracing_test.go`, `internal/domain/tripaction/fix_pick_test.go`

**Interfaces:**
- Consumes: `Finder.FindPOIsInCity` (`edit_apply.go:22`), `placeStop` (`chat_stops.go:81`), `trip.IsIndoor` (Task 9), `trip.ReplaceNeed`, `trip.HoursFunc`, `Deps.LLM` (`tripaction.Generator`).
- Produces:
  ```go
  // pkg/ai
  // WithoutMessageTrace makes this package's spans leave out
  // gen_ai.input.messages and gen_ai.output.messages for calls made with
  // ctx. Model name, provider and token counts are still recorded.
  func WithoutMessageTrace(ctx context.Context) context.Context

  // tripaction
  type FixConfig struct {
      Enabled, LLMPick bool
      RainThreshold    int // percent; 60 when zero
  }
  // pickReplacement finds a stored place to stand in for old on its day.
  // ok is false when there is none. unverified: the place's hours for the
  // slot are not known to be open.
  func (s *Service) pickReplacement(ctx context.Context, t *trip.Trip, city string, old trip.FixStop, day int, need trip.ReplaceNeed, hours trip.HoursFunc) (stop *trip.TripStop, unverified, ok bool)
  ```
- `finish` has no context, so `start` returns whether messages are traced and the three sites branch on it.

**Picker rules** (spec section 5):
1. Query: `need.Category` for a closed stop; the fixed string `museum gallery indoor` for rain. `FindPOIsInCity(query, city)` returns up to 20 stored places.
2. Drop places already on the trip (by `POIID`, and by folded name), places with no position (0,0), places `KnownShut` for the old stop's slot, and: for rain, places where `!trip.IsIndoor(category)`; for closed, places whose category shares no token with `need.Category`. The semantic lane always returns its nearest places, so this filter is what keeps a park from replacing a park in the rain.
3. Sort by `HaversineM` to the old stop when it has a position (search order otherwise); keep 8.
4. With `Fix.LLMPick` and a non-nil `Deps.LLM`: one `GenerateText` call under `context.WithTimeout(ai.WithoutMessageTrace(ctx), 4*time.Second)`. The prompt lists one line per candidate, `<id> | <name> | <category> | <description, first 120 runes>`, names the reason in a sentence, and asks for `{"id": "<one of the ids>"}`. It holds no coordinate and no distance.
5. An id outside the list, unparseable JSON, an error or a timeout takes the first (nearest) candidate.
6. The stop is `placeStop(candidate)` with the old stop's `StartMinute` and `DurationMinutes` copied onto it (`replaceStop` keeps only the order index). `unverified = !placecheck.KnownOpen(check, timed)`.

**Haiku sampling parameters.** `Deps.LLM` is the chat service's `actionLLM`, which sets `Temperature: 0.1` (`chat_trip_actions.go:66`). The Anthropic adapter never sends it (`pkg/anthropic/chat.go:12-13`), and `pkg/anthropic/chat_test.go:150-164` asserts the request body has no `temperature`, `top_p` or `top_k`. The picker adds no config of its own and no prefill.

**Steps:**

- [ ] **Verify the adapter drops sampling parameters:** `go test ./pkg/anthropic/ -run 'Test.*' -count=1`. Expected: PASS, including the test at `chat_test.go:150`. If it fails, stop: the picker must not ship on this path.
- [ ] **Failing tests:**
  - `TestWithoutMessageTraceDropsMessagesAtAllThreeSites` (`tracetest.NewInMemoryExporter`, a stub `ChatClient`): for `Generate`, `GenerateText` and a drained `GenerateStream` called with the switch, no span has `gen_ai.input.messages` or `gen_ai.output.messages`; each still has `gen_ai.request.model`, and `Generate`'s has the token counts. Without the switch all three have both message attributes.
  - `TestPickerTakesTheNearestWhenTheModelStrays`: a stub `Generator` answers `{"id":"not-in-the-list"}` → the nearest candidate. Same for an error, for `"not json"`, and for a stub that blocks past the timeout (shorten the timeout through a package var).
  - `TestPickerNeverCallsTheModelWithTheFlagOff`: the stub fails the test when called.
  - `TestPickerPromptHoldsNoCoordinates`: candidates at 38.7139,-9.1394 and similar; the captured prompt matches no `-?\d{1,3}\.\d{3,}` and holds no `km` or ` m `.
  - `TestPickerSwitchesTracingOff`: the context the stub receives was made by `ai.WithoutMessageTrace` (export a test helper `ai.MessageTraceOff(ctx) bool`).
  - `TestPickerFilters` (table): a place already on the trip, one at 0,0 and one known shut are dropped; for rain a `"Park"` is dropped and a `"Museum"` kept; for closed a `"Cafe"` never replaces a `"Museum"`; 12 valid candidates → the model is shown 8.
  - `TestPickerCopiesTheSlot`: the returned stop has the old stop's start and duration, the new place's name and `POIID`.
  - `TestPickerLabelsUnknownHours` (Review Focus 5): `hours == nil` → `unverified == true`.
  - `TestPickerWithoutACategoryFindsNothing`: a closed stop with `Category == ""` → `ok == false`, the finder is not called.
- [ ] **Run:** `go test ./pkg/ai/ -run TestWithoutMessageTrace -count=1 && go test ./internal/domain/tripaction/ -run TestPicker -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(tripaction): replacement picker; pkg/ai can leave messages out of traces`

---

### Task 12: The orchestrator

**Files:**
- Modify: `internal/domain/gamification/field.go` (new method beside `MarkStop` at :47)
- Modify: `internal/domain/trip/dayfix.go` (request and result types)
- Create: `internal/domain/tripaction/fixday.go`
- Modify: `internal/domain/tripaction/service.go` (`Deps`), `internal/domain/tripaction/edit.go` (`EditResult`)
- Test: `internal/domain/gamification/field_test.go`, `internal/domain/tripaction/fixday_test.go`, `internal/domain/tripaction/fixday_integration_test.go`

**Interfaces:**
- Consumes: everything above; `Meter`, `UnitEdit`, `EditLog`, `Plans.EditStops`, `Trips.GetTrip`, `trip.PlaceLookup` (`stop_places.go:16`).
- Produces:
  ```go
  // gamification: the day-finished check MarkStop runs (field.go:118-126),
  // without marking anything. Zero when points are off or the day is not
  // finished.
  func (s *Service) FinishDayIfDone(ctx context.Context, userID, tripID, dayID uuid.UUID) (DayResult, error)

  // trip
  var ErrFixOff = errors.New("fix my day is not enabled")
  type DayFinish struct {
      PointsAwarded             int
      DayFinished, TripFinished bool
      Unlocked                  []*achievementv1.Achievement
  }
  type DayFixRequest struct {
      UserID, TripID uuid.UUID
      DayID          uuid.UUID // Nil: the trip's day dated today
      Reason         FixReason
      StopID         uuid.UUID // optional
      Message        string    // chat only: may name the closed stop
      Lat, Lon       *float64  `json:"-"` // never stored, logged or traced
      Timezone       string
      BaseVersion    int64     // 0: whatever the trip is at
      RequestID      string
  }
  type DayFixResult struct {
      Trip                         *Trip // after a write; the loaded trip otherwise
      Changes                      []FixChange
      Summary                      string
      PriorVersion, AppliedVersion int64
      NothingToDo                  bool
      Finish                       *DayFinish
      AddedStopIDs, ChangedStopIDs []uuid.UUID
      Replayed                     bool
  }

  // tripaction
  type HourlyWeather interface {
      Hourly(ctx context.Context, lat, lon float64) (localcontext.HourlyForecast, error)
  }
  type HeldHours interface {
      Held(ctx context.Context, days []placecheck.Day) func(day int, s placecheck.Stop) placecheck.Check
  }
  type DayFinisher interface {
      FinishDayIfDone(ctx context.Context, userID, tripID, dayID uuid.UUID) (trip.DayFinish, error)
  }
  // Deps gains: Fix FixConfig; FixStore FixStore; Hourly HourlyWeather;
  // Hours HeldHours; PlaceInfo trip.PlaceLookup; DayFinisher DayFinisher.
  // Each may be nil: no weather, hours unknown, no place data, no points.

  // FixDay fixes the owner's day. Owner only. It is the request-id claim
  // around runFix, which is steps 2 to 11 below on an already loaded trip.
  func (s *Service) FixDay(ctx context.Context, req trip.DayFixRequest) (*trip.DayFixResult, error)
  func (s *Service) runFix(ctx context.Context, req trip.DayFixRequest, t *trip.Trip) (*trip.DayFixResult, error)
  ```
- `EditResult` gains `Fix bool`, `NothingToDo bool`, `Changes []trip.FixChange`, `Finish *trip.DayFinish`, and `func FixEdit(r *trip.DayFixResult, tripID uuid.UUID) *EditResult` fills them (`Fix: true`).
- `FinishDayIfDone` mirrors `MarkStop`: `!s.enabled` → zero; `repo.Trip`; day missing → `ErrNotFound`; `day.Finished()` → `finishDay`. The orchestrator sets `Finish` only when the `trip.DayFinish` it gets back has `DayFinished` (Task 18's adapter does the mapping).

**Flow of `FixDay`** (spec section 5, in this order):
1. `!s.d.Fix.Enabled` → `trip.ErrFixOff`. Load with `Trips.GetTrip(tripID, userID)` (owner-scoped: anyone else gets `trip.ErrNotFound`). With a `RequestID` and an `EditLog`, `Claim`; a finished prior record replays versions, ids and summary with `Replayed: true` and no `Changes`; an unfinished one is `connect.CodeAborted` with chat's in-flight sentence.
2. Find the day: `req.DayID`, or the day dated today when Nil. Zone: `fixZone(cities.timezone, req.Timezone, users.timezone)`; the city is `COALESCE(day.CityID, trip.CityID)`. The day's date must equal `todayIn(now, zone)`, else `ErrInvalidEdit` ("fixes are for today only"); with a Nil `DayID` and no day today the result is `NothingToDo` with `This trip has no day today.`
3. `req.BaseVersion != 0` and not the loaded version → `trip.ErrVersionConflict`. The client holds a stale trip and retries after a refetch.
4. Build `trip.FixInput`:
   - stops: category and position from `PlaceInfo.GetPOIByID` for stops with a `POIID` (at most 60 lookups, the stop's own pin wins), `Pinned = BookingURL != nil && *BookingURL != ""`;
   - `Hours`: `Deps.Hours.Held` over the trip's days (`Fixed = Travel || Completed`, `City` as `stop_checks.go:144-148`); nil dep → nil;
   - weather: when the day has a centre (`day.CityLat/Lon`, else the city's) and `Deps.Hourly` is set, one `Hourly` call under a 2 s timeout. It runs for **every** reason when `cities.timezone` is empty (it is what fills it: `SetCityZone`, then the zone is resolved again), and otherwise only for Raining. `WetHours[h] = ProbPct >= threshold` for today's 24 hours; a later day is dry when no hour from 09:00 to 20:59 is wet, and absent when the forecast does not cover all of them. A failed call leaves `WetHours` and `DryDays` nil and the zone on its fallback;
   - `Position` from `Lat`/`Lon` when both are set; `DayStartMinute` from `t.Constraints.DayStartMinute`; `NowMinute` and `TodayDate` from `Now` in the zone.
5. A typed "closed" with no `StopID`: resolve, in order, a stop of today whose folded name the message holds (`holdsWords`, one match only); the single OPEN stop within 150 m of the position; the single OPEN stop that is `KnownShut`. None → `NothingToDo`, summary `Which stop is closed?`, free.
6. `PlanDayFix`. For each step with `Replace`: `pickReplacement`; found → the step's op is a `StopReplace` and its REPLACED change gets `NewStopName` and `HoursUnverified`; not found → `Else`, or the stop joins `Kept`.
7. No steps → release the claim, answer `NothingToDo` with `FixSummary`; nothing is spent.
8. `Meter == nil` → `ErrNoMeter`. `Meter.Spend(UnitEdit)`; a refusal releases the claim and returns the `*LimitError`. Then `Plans.EditStops(userID, tripID, t.Version, trip.EditMeta{Source: trip.FixSource, Summary: summary, ActorID: userID}, ops)`.
9. On `trip.ErrVersionConflict` or `trip.ErrStopNotOpen` from the write (another edit, or a tick on a stop the plan skips, landed since the load): reload and run steps 2 to 8 once more without spending again. The second plan may be empty; that refunds and answers `NothingToDo`. A second such error refunds, releases and is returned. Any other write error refunds and releases (both under `context.WithoutCancel`).
10. After the save: read `NewStopID` for each replacement off the saved trip (same day, same order index as the old stop); drop a SKIPPED change whose stop did not read back SKIPPED (a tick beat it) and rebuild the summary; `ChangedStopIDs` is every change's `StopID` still on the trip, `AddedStopIDs` every `NewStopID`.
11. Day finish (decision 6): when any change is SKIPPED and `DayFinisher` is set, `FinishDayIfDone(userID, tripID, dayID)`; an error is logged, not returned.
12. `EditLog.Finish` with the versions, ids and summary.

**No position leaves the request.** `FixDay` adds no log attribute or span attribute built from `Lat`, `Lon`, a distance or a walking time.

**Steps:**

- [ ] **Failing gamification tests:** `TestFinishDayIfDoneFinishesAndPaysOnce` (a day whose stops are DONE and SKIPPED → points > 0; a second call → 0); `TestFinishDayIfDoneNeedsOneDoneStop` (all SKIPPED → zero, `completed_at` unset); `TestFinishDayIfDoneIsOffWithPoints` (service built disabled → zero).
- [ ] **Failing unit tests** in `fixday_test.go` (a `fixFixture` over the existing fakes: `fakeFinder`, `racingPlans` from `edit_apply_test.go`, a counting `Meter`, a fake `EditLog`, a fake `FixStore`, a stub `HourlyWeather`, `Now` pinned):
  - `TestFixIsOneVersionAndOneUnit`: Cut one → one `EditStops` call with source `fix_day`, one `Spend(UnitEdit)`, `AppliedVersion == PriorVersion+1`.
  - `TestFixNoOpChargesNothing`: on time → `NothingToDo`, no `Spend`, no `EditStops`, the claim released.
  - `TestFixFailedWriteRefunds`: `EditStops` errors → one `Spend`, one `Refund`, the error returned.
  - `TestFixReplansOnceOnAConflict`: `racingPlans` races once → two `EditStops` calls, one `Spend`, the result's versions count from the reloaded trip; racing twice → `ErrVersionConflict`, refunded.
  - `TestFixStaleBaseVersionIsAConflict`.
  - `TestFixIsOwnerOnlyAndFlagged`: flag off → `trip.ErrFixOff`; another user → `trip.ErrNotFound`.
  - `TestFixOnlyToday` (Review Focus 4): with `Now` 2026-12-09 15:30 UTC and a Tokyo city zone, the day dated 2026-12-10 is fixed and the days dated 12-09 and 12-11 are `ErrInvalidEdit`; with a device zone of `Pacific/Honolulu` and the city zone set, the city wins.
  - `TestFixZoneFallsBackToTheRequestThenTheUser`.
  - `TestFixFillsTheCityZoneForAnyReason`: empty `cities.timezone`, reason Cut one → one `Hourly` call and one `SetCityZone`; with the zone already set and reason Cut one → no `Hourly` call.
  - `TestFixSurvivesAWeatherFailure` (Review Focus 3): `Hourly` errors, and separately blocks past its timeout, on Raining → the fix answers, no change is MOVED_DAY, the whole call takes under 3 s.
  - `TestFixRainThresholdIsAPercentage`: an hour at 59 with threshold 60 is dry; at 60 it is wet.
  - `TestFixClosedResolvesTheNamedStop` (table): by name in the message; by the 150 m rule; by the only known-shut stop; two candidates → `Which stop is closed?`, no `Spend`.
  - `TestFixReplacementReportsTheNewStop`: `NewStopID` is the saved trip's id at the old stop's place, it is in `AddedStopIDs`, and the old id is not in `ChangedStopIDs`.
  - `TestFixRunsTheDayFinishCheckOnlyAfterASkip`: a skip → `DayFinisher` called once and `Finish` set when it reports the day finished; a retime-only fix → not called.
  - `TestFixReplayCarriesNoChanges`: the same `RequestID` twice → the second is `Replayed`, same versions, ids and summary, `Changes` empty, no second `Spend` or write.
  - `TestFixCappedUserWritesNothing`: the meter refuses → `*LimitError`, no `EditStops`, the claim released.
  - `TestFixKeepsPositionOutOfLogsAndSpans`: a capturing `slog.Handler` and an in-memory span exporter over a Running-late fix with `Lat = 38.7139, Lon = -9.1394` → no record or attribute holds `38.71` or `9.13`; the summary and every `Why` hold no digit run matching `\d+\.\d{3,}`.
- [ ] **Failing integration tests** in `fixday_integration_test.go` (real `trip.Service`, `NewMeter`, `NewEditLog`, `NewFixStore`):
  - `TestFixDaySkipThenUndo`: Cut one on a three-stop day → one new snapshot with source `fix_day`, `edits = 1` in `trip_edit_daily_usage`, the stop SKIPPED and still on its day; `RestoreTripVersion(prior, applied)` → OPEN again, same ids.
  - `TestFixDaySkipBeatenByATick` (Review Focus 2): a `Plans` wrapper inserts a DONE mark for the stop Cut one chose, once, just before delegating to the real `EditStops` → the first write is `ErrStopNotOpen`, the fix plans again and skips another stop; the ticked stop is DONE in the response with no change naming it, `edits == 1`, and undo leaves it DONE.
- [ ] **Run:** `go test ./internal/domain/gamification/ -run TestFinishDayIfDone -count=1 && go test ./internal/domain/tripaction/ -run TestFix -count=1 && go test -tags=integration -p 1 -count=1 ./internal/domain/tripaction/ -run TestFixDay`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(tripaction): fix my day orchestrator`

---

### Task 13: `TripService.FixDay`

**Files:**
- Modify: `internal/domain/trip/fixday_handler.go` (Task 2's stub), `internal/domain/trip/handler.go` (`Handler` fields), `internal/domain/trip/mappers.go`
- Test: `internal/domain/trip/fixday_handler_test.go`

**Interfaces:**
- Consumes: `DayFixRequest`, `DayFixResult`, `ErrFixOff` (Task 12).
- Produces:
  ```go
  type DayFixer interface {
      FixDay(ctx context.Context, req DayFixRequest) (*DayFixResult, error)
  }
  // WithDayFixer attaches the fixer. limitErr turns a cap refusal into its
  // Connect error (tripaction.LimitConnectError); nil when err is not one.
  func (h *Handler) WithDayFixer(f DayFixer, limitErr func(error) *connect.Error) *Handler
  func FixChangesToProto(cs []FixChange) []*tripv1.FixChange
  func DayFinishToProto(f *DayFinish) *tripv1.DayFinish // nil in, nil out
  ```
- `tripaction.Service` satisfies `DayFixer` directly.

**Rules:** the caller comes from `userID(ctx)`. Ids parse or `InvalidArgument`. Latitude and longitude are passed only when both are set. Error mapping: `limitErr(err)` first; `ErrFixOff` → `CodeUnimplemented`; a `*connect.Error` passes through; the rest through `toConnectErr` (`handler.go:133`). The response's `trip` is `h.respond(ctx, res.Trip)` (hydrated, as every trip response is). The handler logs nothing about the request.

**Steps:**

- [ ] **Failing tests** (a fake `DayFixer` capturing its request):
  - `TestFixDayMapsTheRequest`: all nine fields arrive; a request with only a latitude passes no position.
  - `TestFixDayMapsTheResponse`: a result with a RETIMED change (from 600 to 625), a REPLACED one (`hours_unverified`) and a `Finish` with one achievement → the proto has the same values in fields 1–13 of `FixChange` and 1–4 of `DayFinish`; `nothing_to_do`, both versions and the summary are carried; unset optional minutes stay unset.
  - `TestFixDayErrorCodes` (table): `ErrFixOff` → Unimplemented; `ErrNotFound` → NotFound; `ErrVersionConflict` → FailedPrecondition; `ErrInvalidEdit` → InvalidArgument; a limit error → ResourceExhausted with header `X-Loci-Quota-Reason: edit_daily_limit`.
  - `TestFixDayWithoutAFixerIsUnimplemented` (Task 2) still passes.
- [ ] **Run:** `go test ./internal/domain/trip/ -run TestFixDay -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(trip): FixDay RPC`

---

### Task 14: Chat: the router, the extractor and the fix turn

**Files:**
- Create: `internal/domain/tripaction/fix_route.go`
- Modify: `internal/domain/tripaction/route.go` (:22-41, `Route` at :150), `extract.go` (`Snapshot`, `editExtractPrompt`, `vetActions`), `action.go` (`Kind`, `Action`), `edit.go` (`Edit`, `EditResult.Empty`), `proto.go` (`EditToProto`), `fixday.go`
- Modify: `internal/domain/chat/service/chat_trip_actions.go` (`routedTurn` at :140, `editTurn` at :216)
- Test: `internal/domain/tripaction/fix_route_test.go`, `route_test.go`, `extract_edit_test.go`, `proto_test.go`, `internal/domain/chat/service/chat_trip_actions_test.go`, `internal/domain/chat/handler/` (event decode)

**Interfaces:**
- Consumes: `FixDay`, `FixEdit`, `FixStore.DaysBetween`, `fixZone`, `todayIn`, `trip.FixChangesToProto`, `trip.DayFinishToProto`.
- Produces:
  ```go
  // FixPhrase is the fix a message asks for, by a fixed phrase table. A
  // question, a message about another day and a message that also asks for
  // an ordinary edit never match (the guards below).
  func FixPhrase(message string) (trip.FixReason, bool)
  // RouteFix is appended to the RouteKind constants after RoutePick.
  // Route gains: Reason trip.FixReason (RouteFix).
  const KindFixDay Kind = "fix_day"
  // Action gains: Reason string `json:"reason,omitempty"`:
  // "running_late", "raining", "closed" or "cut_one". It reuses DayID and StopID.
  // Snapshot gains: FixToday bool.
  // FixTurn answers a typed or dictated fix: FixDay for the owner, a fix_day
  // card for a co-planner (Task 15), as an EditResult with Fix set.
  func (s *Service) FixTurn(ctx context.Context, req trip.DayFixRequest) (*EditResult, error)
  ```
- Chat: `TripFixer interface { FixTurn(ctx context.Context, req trip.DayFixRequest) (*tripaction.EditResult, error) }`, `func (l *ServiceImpl) SetTripFixer(f TripFixer)`.

**Phrase table** (each phrase and the message are folded with `FoldName`, then matched as whole words with `holdsWords`; first reason with a hit, in this order):

| Reason | Phrases |
|---|---|
| running late | `running late`, `running behind`, `behind schedule`, `we are late`, `we're late`, `i am late`, `i'm late`, `overslept` |
| raining | `raining`, `pouring`, `rain started`, `rained out` |
| closed | `is closed`, `it's closed`, `was closed`, `are closed`, `is shut`, `it's shut`, `closed today` |
| cut one | `cut one`, `drop one`, `skip one`, `one less stop`, `too much today`, `too many stops` |

**Guards on `FixPhrase`** (a silent change to today must be what the message asks for). No match when:
- the raw message holds `?`;
- the folded message holds `tomorrow`, `yesterday`, a weekday name, or `day` directly followed by a number;
- with every phrase of the matched reason taken out, what is left holds one of `editVerbs` (`route.go:53`). So "too much today, drop one" is a fix, and "the castle is closed, swap it for a museum" is an ordinary edit.

**Rules:**
- **`Route`** (only with `s.d.Fix.Enabled`; flag off, the table is never consulted). When `FixPhrase` hits, **before** `hasEditVerb` and before the bound-turn shortcut at `route.go:151`: `DaysBetween(user, utcToday−1, utcToday+1)`, keep the days whose date is `todayIn(now, fixZone(day.CityZone, "", userZone))`, and collect their trips.
  - Bound (`in.TripID` set): that trip is among them → `RouteFix{TripID, Reason}`; otherwise `RouteEdit` as today (a co-planner's bound turn is always `RouteEdit`: the query lists owned trips only, and the extractor's `fix_day` kind below covers them).
  - Unbound: one trip → `RouteFix`. Two or more → `pickRoute` over them (the re-send with `trip_id` is the fix). None → routing goes on as if no phrase had matched.
- **`Extract`:** `editExtractPrompt` gains one kind line, shown only when `snap.FixToday`: `- {"kind":"fix_day","reason":"running_late|raining|closed|cut_one","stop_name":"<the stop they say is closed, as listed; omit otherwise>"}  (the traveller says today is going wrong: "ugh, it's bucketing down")`. `vetActions` keeps a `fix_day` only when `snap.EditMode && snap.FixToday` and the reason is one of the four; when one is kept it is the only action returned. The default `extractPrompt` is untouched.
- **`Edit`:** sets `snap.FixToday` when `req.EditMode`, the flag is on and the trip has a day dated today. When the vetted actions are a `fix_day`, `Edit` hands the turn to `runFix` (the body of `FixDay` after its claim; `StopID` from `stop_name` through `editStop`, `edit_apply.go:332`) **before** its own `Meter.Spend`, and records the outcome with its existing `release` / `finish`. The fix's spend is the only one. `EditRequest` gains `Lat, Lon *float64` with `json:"-"`, and chat's `routedTurn` fills them from `cc.UserLocation` on its `RouteEdit` call too, so an extracted fix has the position.
- **`EditResult.Empty()`** is false when `Fix` is set.
- **Chat `routedTurn`:** `case tripaction.RouteFix:` calls `tripFixer.FixTurn` under `proposeTimeout` with `Lat`/`Lon` from `cc.UserLocation`, `Message: cc.Message`, `RequestID: cc.RequestID`, no time zone (`ChatRequest` has none). A fix turn is **always handled** and always sends one `trip_edit`, then cards if any, then completion; `editTurn` emits `trip_edit` when `res.Fix`. A refusal (`refusal(err)`) is returned; any other error is the existing unchanged-edit reply (`editFailedMessage`). A nil `tripFixer` treats `RouteFix` as `RouteSearch`.
- **`EditToProto`:** `Changes` → `changes` (field 10), `Finish` → `finish` (11). For a fix, `changed_stop_ids` and `added_stop_ids` are the result's (Task 12 step 10), so a Phase 4 client highlights and undoes with fields 1–9 alone.

**Steps:**

- [ ] **Failing tests:**
  - `TestFixPhrase` (table): `"we're running late, fix the afternoon"` → late; `"It's RAINING"` → raining; `"the castle is closed"` → closed; `"too much today, drop one"` → cut one; `"add a late dinner"` → no match; `"is the Louvre closed on Mondays?"` and `"will it be raining tomorrow?"` → no match (Review Focus 1); `"closed captions"` → no match; `"add a museum in case it's raining tomorrow"`, `"drop one of the museums on day 3"`, `"the castle is closed on monday"` and `"the castle is closed, swap it for a museum"` → no match.
  - `TestRouteFix` (table, `fakeOwned` plus a fake `FixStore`): a fix phrase with one trip today → `RouteFix` with its id and reason; `"drop one"` (an edit verb) with one trip today → `RouteFix`, not `RouteEdit`; no trip today → `RouteSearch`; two trips today → `RoutePick` with both; a bound turn with a phrase on a trip with a day today → `RouteFix` on that trip; a bound turn with a phrase on a trip with no day today → `RouteEdit`; `"drop one of the museums on day 3"` bound to a trip with a day today → `RouteEdit`; the flag off → today's result for every row, and `DaysBetween` is never called; a trip whose day is today only in UTC, not in its city's zone → not counted.
  - `TestExtractOffersFixDayOnlyToday`: the prompt holds `"fix_day"` only with `EditMode && FixToday`; the default prompt is byte-identical to before (`extract_golden_test.go` still passes).
  - `TestVetActionsKeepsAFixAlone`: a reply with an `add_stop` and a `fix_day` → the fix only; an unknown reason → dropped; `FixToday` false → dropped.
  - `TestEditHandsAFixToTheFixerOnce`: a scripted `fix_day` reply through `Edit` → one `Spend`, one `EditStops` with source `fix_day`, `res.Fix` set.
  - `TestEditToProtoCarriesChangesAndFinish`: fields 10 and 11 set; with no fix they are empty and nil.
  - `TestFixResultSurvivesEventDecode` (chat handler): an `EditResult` with two changes (optional minutes set and unset) and a `Finish` holding one achievement goes through `decodeData` (`chat_handler.go:1012`) and `EditToProto` with every value intact.
  - `TestRoutedFixTurnAlwaysAnswersAsAnEdit`: a `NothingToDo` fix → `Handled`, one `trip_edit` whose message is the summary, then completion; a write → the same with the trip; a `*LimitError` → returned; another error → `editFailedMessage`.
  - `TestQuestionWithAFixPhraseIsASearch` (Review Focus 1, chat service): `"is the Louvre closed on Mondays?"` with one trip today → not handled, `FixTurn` never called.
- [ ] **Run:** `go test ./internal/domain/tripaction/ -run 'TestFixPhrase|TestRouteFix|TestRoute|TestExtract|TestVetActions|TestEditHands|TestEditToProto' -count=1 && go test ./internal/domain/chat/... -run 'TestRoutedFix|TestQuestionWithAFixPhrase|TestFixResultSurvives' -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run** the same, then `go test ./internal/domain/tripaction/ ./internal/domain/chat/... -count=1`. Expected: PASS, the existing route and extract tests included.
- [ ] **Commit:** `feat(chat): a typed fix is routed to fix my day`

---

### Task 15: A co-planner's fix is a suggestion card

**Files:**
- Modify: `internal/domain/tripaction/members.go` (`ProposeEdit` at :72), `service.go` (`apply` at :623, `confirm` at :724), `proto.go` (`ActionFromProto` at :65, `actionToProto` at :97), `fixday.go` (`FixTurn`)
- Test: `internal/domain/tripaction/members_test.go`, `proto_test.go`, `fixday_test.go`

**Interfaces:**
- Consumes: `KindFixDay`, `Action.Reason`, `FixDay`, `fixZone`, `chatv1.FixDayAction`.
- Produces:
  ```go
  // proposeFix stores a fix_day card on t for userID and tells the owner.
  func (s *Service) proposeFix(ctx context.Context, userID uuid.UUID, t *trip.Trip, a Action, source Source, baseVersion int64) (*Proposal, error)
  ```

**Rules** (decision 4):
- `ProposeEdit` accepts `KindFixDay` beside the stop edits, only with the flag on (`trip.ErrFixOff` otherwise). The action stores the reason, `DayID` and `StopID` and nothing else: a position never reaches a card.
- Vetting: the day is on the trip and dated today in the city's zone (else `bad("fixes are for today only")`); for `closed`, the stop is on that day.
- Summary: `Fix today: running late.` / `Fix today: it's raining.` / `Fix today: %s is closed.` / `Fix today: cut one stop.`
- `ExpiresAt` is the end of the local day: midnight after `now` in `fixZone(cityZone, "", proposer's users.timezone)`, not the 7-day `memberProposalTTL`.
- `apply`, `case KindFixDay`: only the trip's owner may confirm (`ErrForbidden` for a co-planner, whatever `CoPlannersMayApply` says). It calls `FixDay` with the card's reason, day and stop, `BaseVersion: base`, no position and no request id, so the fix is planned against the day as it is at that moment. The unit is spent there, by the owner, as for any fix. A `NothingToDo` result returns the unchanged trip and the card closes as applied.
- `confirm`: the message is the fix's summary.
- `FixTurn` for a caller who is on the trip and may edit but is not the owner: `proposeFix` with `SourceChat`, and an `EditResult{Fix: true, AwaitsOwner: true, Summary: "Sent to the trip's planner.", Proposals: [card]}`. A viewer gets `trip.ErrNotFound`.
- `ActionFromProto` / `actionToProto` map `TripAction_FixDay` both ways (reason enum ↔ the four strings).

**Steps:**

- [ ] **Failing tests:**
  - `TestProposeFixStoresACardThatExpiresAtLocalMidnight`: `Now` 2026-12-09 21:00 UTC, city zone `Europe/Lisbon` → `ExpiresAt` is 2026-12-10 00:00 Lisbon; the stored action JSON has `reason`, `day_id`, `stop_id` and no latitude.
  - `TestProposeFixRefusesAnotherDay`; `TestProposeFixIsOffWithTheFlag`.
  - `TestConfirmFixRunsAgainstTheCurrentDay`: the card is made, the trip is then edited (a stop ticked DONE), the owner applies → `FixDay` plans on the trip as it is now; one `Spend(UnitEdit)` for the owner; the proposal is `StatusApplied`.
  - `TestConfirmFixIsTheOwnersOnly`: a co-planner with apply rights → `ErrForbidden`, the card stays pending.
  - `TestExpiredFixCardIsRefused`: `Now` moved past local midnight → `ErrExpired`.
  - `TestFixTurnFromACoPlannerSuggests`: `AwaitsOwner`, one proposal, no `Spend`, no write, the owner notified once.
  - `TestFixDayActionProtoRoundTrip`.
- [ ] **Run:** `go test ./internal/domain/tripaction/ -run 'TestProposeFix|TestConfirmFix|TestExpiredFix|TestFixTurnFromACoPlanner|TestFixDayActionProto' -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(tripaction): a co-planner's fix waits for the owner`

**Phase 4 clients and this card (checked by the controller, 2026-12-09):** both clients fall back to a generic card for an action kind they do not know. It shows `proposal.summary` and Confirm: web `TripActionCard.tsx` (`pickOne`/`replacePlan` are false for unknown kinds) and iOS `TripActionCardView.swift:17-19,28,58` (`default: false`). So the `fix_day` proposal's `summary` must read on its own ("Running late: shift the rest of today by 25 min. Confirm to apply."), and Confirm works without a client change.

---

### Task 16: Ask Loci `fix_day`

**Files:**
- Create: `internal/domain/assistant/tools_fix.go`
- Modify: `internal/domain/assistant/tools_read.go` (`Sources`, near :83), the tool list where `editTools(src)` is appended
- Test: `internal/domain/assistant/tools_fix_test.go`

**Interfaces:**
- Consumes: `tripaction.FixPhrase`, `FixTurn`, `EditToProto`, `askFrom`, `offer`, `modelError`, `readableTrip` (`tools_edit.go`, `tools_read.go:336`).
- Produces: `type TripFixer interface { FixTurn(ctx context.Context, req trip.DayFixRequest) (*tripaction.EditResult, error) }`; `Sources` gains `Fixes TripFixer` and `FixDayEnabled bool`; `func fixTools(src Sources) []tool`.

**Rules:**
- Listed only when `src.FixDayEnabled && src.TripEditEnabled && src.Fixes != nil && src.Members != nil`, and (as `edit_trip`, `tripEdit: true`) only for a client that renders `trip_edited`.
- Tool `fix_day`, properties `trip_id` (string) and `reason` (enum `running_late`, `raining`, `closed`, `cut_one`), both required. Status line `Fixing your day`, timeout 10 s, `offers: true`.
- **The user must have said it this turn:** `FixPhrase(ask.text)` must hit and equal the tool's reason, else `modelError("nothing was changed: the user did not ask for that fix in this message.")`. A tool result or an earlier turn can steer the model, but it cannot put a phrase in the message.
- The request carries `Message: ask.text`, no position, no time zone, no `DayID`.
- A `*LimitError` becomes `modelError(limit.Error())`. The reply to the model is the result's summary, prefixed `Done, the trip is changed: ` when a version was written and `Nothing was changed: ` otherwise. The `trip_edited` event is sent when the result has a write or is `AwaitsOwner`, with the trip hydrated through `s.PresentTrip` for the owner.

**Steps:**

- [ ] **Failing tests** (a fake `TripFixer`):
  - `TestFixDayToolNeedsTheUsersOwnWords`: ask text `"what's on today?"` with a model call of `fix_day(raining)` → `modelError`, the fixer never called; ask text `"it's raining, sort my day"` → called with reason raining and that text as `Message`; ask text raining but reason `cut_one` → refused.
  - `TestFixDayToolIsListedOnlyWithBothFlags` (table over `FixDayEnabled`, `TripEditEnabled`, and a client without the capability).
  - `TestFixDayToolSendsTripEdited`: a written fix → one `AssistantEvent_TripEdited` whose payload has the trip, `changed_stop_ids`, the versions and `changes`; a `NothingToDo` fix → no event, the reply starts `Nothing was changed: `.
  - `TestFixDayToolCapReadsAsTheLimitSentence`.
- [ ] **Run:** `go test ./internal/domain/assistant/ -run TestFixDayTool -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(assistant): fix_day tool`

---

### Task 17: Recents and trip briefs

**Files:**
- Modify: `internal/domain/recents/recents_repository.go:1008`
- Modify: `internal/domain/tripbrief/build.go` (`swapURL` :91, `BuildMorning` :129, `BuildWeatherTurn` :152), `repository.go:122` (`Stops`), `runner.go` (`Runner`, the two `Build*` calls)
- Test: `internal/domain/recents/activity_feed_integration_test.go`, `internal/domain/tripbrief/build_test.go`, `repository_integration_test.go`

**Interfaces:**
- Produces: `BuildMorning(c, stops, wx, alerts, fixLinks bool)`, `BuildWeatherTurn(c, morning, now, fixLinks bool)`, `func (r *Runner) WithFixLinks(on bool) *Runner`.

**Rules:**
- Recents: the lateral subquery reads `s.source IN ('ai_edit','fix_day')`; update its comment.
- `fixLinks` on: the weather-turn URL is `tripURL(c) + "?fix=rain"`; the closed-stop URL is `tripURL(c) + "?swap=<id>&fix=closed"`. Off: both are what they are today.
- `Stops` leaves out stops with a mark (`LEFT JOIN trip_stop_marks m ON m.stop_id = s.id … AND m.stop_id IS NULL`). This is not behind the flag.

**Steps:**

- [ ] **Failing tests:**
  - `TestActivityFeedShowsAFixedTrip`: a trip whose newest snapshot has source `fix_day` appears as one `trip_edit` row dated by that snapshot.
  - `TestBriefFixLinks` (table): `BuildWeatherTurn` with the flag → URL ends `?fix=rain`, without → no query; `BuildMorning` with a closed stop and the flag → `?swap=<id>&fix=closed`, without → `?swap=<id>`; no closed stop → the bare trip URL either way.
  - `TestBriefStopsLeaveOutMarkedStops`: three stops, one DONE and one SKIPPED → `Stops` returns the OPEN one.
- [ ] **Run:** `go test ./internal/domain/tripbrief/ -run TestBriefFixLinks -count=1 && go test -tags=integration -p 1 -count=1 ./internal/domain/recents/ ./internal/domain/tripbrief/ -run 'TestActivityFeedShowsAFixedTrip|TestBriefStops'`. Expected: FAIL.
- [ ] **Implement,** updating the existing callers of the two `Build*` functions.
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(tripbrief): fix links and open stops only; recents lists fixed trips`

---

### Task 18: Flags, wiring, Phase 4 parity, the gate and the infra note

**Files:**
- Create: `cmd/api/fixday_wiring.go`
- Modify: `cmd/api/dependencies.go` (tripaction `Deps` at :1291, the `SetTripEdit` block at :1329, `assistant.Sources` at :704, the brief runner at :1551, `newStopChecks` at :1823)
- Test: `internal/domain/chat/handler/chat_fix_parity_test.go` (create), the e2e suite in `cmd/api`
- Create (not committed anywhere): the infra note, in the hand-back

**Interfaces:**
- Consumes: everything above.
- Produces in `fixday_wiring.go`: `dayFinisher{g *gamification.Service}` adapting `FinishDayIfDone` to `tripaction.DayFinisher` (`gamification` and `trip` do not import each other). It maps as `MarkStop` does (`field.go:118-126`): `PointsAwarded = res.Points`, `DayFinished = res.Points > 0`, `TripFinished = res.TripCompleted`, `Unlocked = res.Unlocked`. Test `TestDayFinisherMapsLikeMarkStop` in `cmd/api`.

**Wiring:**
- `tripaction.Deps`: `Fix: tripaction.FixConfig{Enabled: envFlag("FIX_MY_DAY_ENABLED", false), LLMPick: envFlag("FIX_DAY_LLM_PICK_ENABLED", false), RainThreshold: envInt("FIX_DAY_RAIN_THRESHOLD", 60)}`, `FixStore: tripaction.NewFixStore(d.DB.Pool)`, `Hourly:` an `OpenMeteoAdapter` built as `weather_env.go:58` builds one (`OPENMETEO_BASE_URL`, `OPENMETEO_API_KEY`, the shared signal cache), `Hours:` the planner `newStopChecks()` already builds (keep one instance; nil when `PLACE_CHECK_ENABLED` is off), `PlaceInfo: d.POIRepo`, `DayFinisher: dayFinisher{d.gamification}` (nil when gamification is not built).
- `d.TripHandler = d.TripHandler.WithDayFixer(tripActions, tripaction.LimitConnectError)`; `chatImpl.SetTripFixer(tripActions)`; `assistant.Sources{…, Fixes: tripActions, FixDayEnabled: envFlag("FIX_MY_DAY_ENABLED", false)}`; `d.tripBriefRunner.WithFixLinks(envFlag("TRIP_BRIEF_FIX_LINKS_ENABLED", false))`.

**Steps:**

- [ ] **Failing test** `TestPhase4ClientReadsAFixAndUndoesIt` (integration; real Connect chat handler over a real `tripaction.Service` and trip repository, stub `Generator`, `FixConfig{Enabled: true}`, `TripEditConfig{Routing: true, AutoApply: true}`): a client that sends `CLIENT_CAPABILITY_TRIP_EDIT` and the message `"too much today, drop one"`, with one owned trip dated today →
  - exactly one `trip_edit` event and a completion;
  - reading **only fields 1–9** of the payload: `trip` is set, `applied_version == prior_version + 1`, `changed_stop_ids` holds the skipped stop, `summary` is `Skipped <name>.`, `awaits_owner` is false;
  - the stop in `trip` has status SKIPPED and is still on its day;
  - `RestoreTripVersion(version = prior_version, base_version = applied_version)` answers the trip with that stop OPEN and every stop id as before;
  - `trip_edit_daily_usage.edits == 1` and no search was charged.
- [ ] **Failing test** `TestFixFlagsOffIsToday` (same harness, `FixConfig{}`): the same message is a search; `FixDay` over Connect is `CodeUnimplemented`; a `ProposeTripChange` with a `FixDayAction` is refused; `fix_day` is not in Ask Loci's tool list; the default extract prompt is unchanged.
- [ ] **Run:** `go test -tags=integration -p 1 -count=1 ./internal/domain/chat/handler/ -run 'TestPhase4ClientReadsAFix|TestFixFlagsOffIsToday'`. Expected: FAIL.
- [ ] **Wire** `cmd/api` as above.
- [ ] **Run** both tests. Expected: PASS.
- [ ] **Wiring is tested, not read.** Add `TestFixMyDayIsWired` to the e2e suite (`-tags=e2e`): with `FIX_MY_DAY_ENABLED=true` in the harness env, `FixDay` on a trip with no day today answers `InvalidArgument` (not `Unimplemented`), which proves the handler, the fixer and the store are attached. Run `make test-e2e`.
- [ ] **Run the gate:** `make test`, `make lint`, `make test-integration`, `make check-migrations`. Expected: all pass; migration 0146 applies. `make generate && git status --short` prints nothing.
- [ ] **Commit:** `feat(api): wire fix my day behind its flags`
- [ ] **Write the infra note into the hand-back. Commit nothing in `platform/infra`.** The note says:
  - File: `platform/infra/apps/loci/data/config.yaml` (the `loci` ConfigMap), in a worktree off infra `main`, because merging infra deploys.
  - Keys to add, all off:
    ```yaml
    FIX_MY_DAY_ENABLED: "false"
    FIX_DAY_LLM_PICK_ENABLED: "false"
    FIX_DAY_RAIN_THRESHOLD: "60"
    TRIP_BRIEF_FIX_LINKS_ENABLED: "false"
    ```
  - Bump the `config-revision` annotation in `apps/loci/api/values-production.yaml` in the same PR: Loci reads these from a ConfigMap and does not roll on its own (`platform/infra/docs/llm-haiku-trial.md`, "Loci does not roll").
  - Order: after the server image with this branch is promoted. The server defaults every key to off, so the note is needed only to turn a flag on later; `FIX_MY_DAY_ENABLED` goes on when the 6b and 6c clients ship.
  - Unflagged from deploy: save responses carry stored statuses; trip briefs list OPEN stops only.
  - `ASSISTANT_TRIP_EDIT_ENABLED` must also be on for Ask Loci's `fix_day`.
