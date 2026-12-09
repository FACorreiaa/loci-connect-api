# Fix my day: design (Phase 6, issue #197)

Proto v5.61.0, migration 0146. Spec: FACorreiaa/loci-connect-api#197, which carries the full Phase 6 plan text from 2026-11-26. This document supersedes that text where they differ.

Read against server 0a8b946, web 62b3513, iOS 0031c07 and proto v5.60.0 (2026-12-09). Fable (Plan agent) designed it from code reads, and the owner settled the open calls on 2026-12-09.

## Intent

A traveller whose day goes wrong (running late, rain, a shut door, too much planned) fixes **today** with one tap or one sentence. They should not have to rebuild the day by hand.

The fix is applied at once, as one trip edit:
- one version and one edit unit;
- the changed stops are highlighted;
- Undo is offered.

It is for the trip owner on the day itself. It works from the chips and from any chat box, Ask Loci included.

**Goals**
- Four chips on today: **Running late**, **Raining**, **This is closed**, **Cut one**.
- The same four fixes when typed or dictated in any box ("we're running late, fix the afternoon").
- Every fix is one auto-applied edit, shown on the Phase 4 trip-edit card or toast with Undo.
- Web and iOS ship together.

**Non-goals**
- Fixing days other than today.
- Travel days.
- Inventing times for untimed stops.
- Weather sources other than Open-Meteo.
- Map coverage beyond Portugal and Spain.
- An undo for fixes that survives later edits.
- Queueing fixes made offline.

**Anti-goals** (a failure even if everything else works)
- A silent wrong change mid-day that the traveller can't see or reverse.
- A stop deleted by a fix.
- A position stored, logged, put in a prompt or put in a trace span.
- A charge for a fix that changed nothing.
- A move or skip based on opening hours nobody knows.

## 1. Owner decisions (2026-12-09)

1. **A fix that takes a stop out of today marks it SKIPPED** (the live-day status). It never deletes the stop. Moves to another day and replacements are still real edits.
2. **Rules engine.** Deterministic rules plan every fix. The model only picks one replacement place from at most 8 stored candidates, and no coordinates go in the prompt.
3. **Opening hours abroad: ship as designed and label it.** The hours store covers Portugal and Spain only. Elsewhere, unknown hours cause no change, and a replacement whose hours are unknown is shown as "hours not verified". `points_of_interest.opening_hours` is not used.
4. **A co-planner's fix becomes a new `fix_day` suggestion card.** When the owner confirms it, the fix runs at that moment against the current day. It expires at the end of the local day.
5. **Raining, when there is no way out: keep the stop and say so.** Rain alone never skips a stop. The tap counts as "wet now and for the next hour" even when the forecast says dry.
6. **A fix that skips the day's last open stop runs the same day-finished check as a hand tick**, points included. Undo keeps the completion, as re-opening a stop does today.
7. **Undo is the shipped Phase 4 Undo** (`RestoreTripVersion`). When it goes stale, the message says how to re-open skipped stops (or to use History). There is no `UndoFix`.
8. **iOS `WalkDayView` gets the chips in v1.** The trip context goes into `WalkDay`. Days in Saved that are not from a trip show no chips.
9. **Sequencing:**
   - Proto v5.61.0 and the server are built now, behind flags that are off.
   - Client pieces that don't touch files #145 or 4b rewrite can start now: the API module, the view mapping, the chips component, the Today band.
   - The trip page, live-day and WalkDay placements wait until web live-day #145 and iOS 4b merge.
   - Web and iOS ship together.

**Controller calls** (not asked; overridable):
- **Never touched:** locked stops (`Stop.Locked`, from live-day), alongside pinned stops (`booking_url`) and stops that are DONE or SKIPPED.
- **How a skip is stored:** written inside the `EditStops` transaction, with the snapshot recording which stops it skipped. The alternative, `EditStops` followed by `MarkStop`, is not atomic, and a fix that only skips would make no version.
- **What the change cap counts:** a Running-late shift is one change, and a rain swap is one change. A plan over the cap stops at the last consistent step and never half-shifts (section 4).
- **Day finished reaches the client:** `DayFinish` goes on `FixDayResponse` and on `TripEditPayload`, and the clients reuse the tick celebration (section 6).

## 2. The issue's facts, re-verified

| Fact (2026-11-26) | Today |
|---|---|
| Today bands exist | True. Web: `components/features/Dashboard/TodayBand.tsx` and `lib/dashboard/today.ts`. iOS: `Features/Trips/UI/TodayBand.swift`, which holds `TodayControls` at line 26. Neither reads stop status when it picks "next". |
| `EditStopDuration` sets `start_minute` (`handler.go:352`) | True, now at `trip/handler.go:363`. |
| Closed-stop moves work for future days | True (`placecheck/moves.go`, `trip/stop_checks.go`), but narrower than the plan assumed: only stops shut all day, only to days after today, "today" is UTC, and the evaluator is unexported. |
| `ChatRequest.user_location` (`chat.proto:430`) | True, now at `chat.proto:433`. `ChatRequest` has no time zone field. |
| `?swap=` handled on both clients | True. Web: `routes/trips/[id].tsx:246`. iOS: `Core/Routing/AppRouter.swift:122,197`. Web PR #145 moves the web handling and adds `view=overview`. |
| No city time zone; `tripbrief` uses `users.timezone` | True (`tripbrief/repository.go:23-36`). The `cities` table has no zone column. |
| `openmeteo.go` is daily-only | True (`localcontext/openmeteo.go:87`, with `timezone=UTC` at :91). |
| Live Activity slots are fixed at start | True (`TripDayActivityController.swift:14-19`; `Running.slots` is a `let`). There is no `reload`. |
| `pkg/ai/tracing.go:111` records prompts | True, at three sites: `:55` (stream output), `:111` (input) and `:125` (output). |
| Pinned means `booking_url` or a linked reservation | **Stale.** Trips have no reservation link. Until Phase 8, pinned means `booking_url`. |

What live-day changed:
- **Stop status** (OPEN, DONE, SKIPPED) lives in `trip_stop_marks`, written by `gamification.MarkStop`. `SaveTrip` never writes it, and `MarkStop` never bumps the trip's version.
- **`Stop.Locked`** exists and is owned by the server (`repository.go:946`).
- **iOS `DayTimeline.slots`** still exists and is the right model to port. It does not filter by status.
- **Snapshots** carry each stop's `Status` as it was loaded at that save (`TripStop.Status` has no `json:"-"`). `RestoreTripVersion` never writes marks.

**To confirm with a test:** a whole-trip `SaveTrip` and a restore appear to answer with the statuses from the request or the snapshot, not from `trip_stop_marks`. Section 5 fixes this.

**Not verified by the designer:** whether the four Phase 3 flags are on in production. Its local infra checkout was behind `main`. *Controller note: they are on. LuminaVaultInfra #742 and #743 are merged, and the `config-revision` annotation is in `apps/loci/api/values-production.yaml` on `main`.*

## 3. Approaches considered

**Who plans the fix**

| Approach | Trade-off |
|---|---|
| **A rules engine plans; the model only picks a replacement** | Testable, free when nothing changes, and no coordinates go near a prompt. The rules are blunt. **Picked.** |
| The model proposes the whole day | Flexible, but a wrong silent change mid-day is the top risk. It costs a model call per tap and needs positions in the prompt. |
| The rules plan and the model writes the summary | Adds a model call for the wording only. Rejected. |

**Where SKIPPED is stored**

| Approach | Trade-off |
|---|---|
| `EditStops`, then `MarkStop` for each stop | Not atomic. A fix that only skips makes no new version, so the Phase 4 card says "Nothing to change" and hides Undo. |
| Move status into the versioned trip | Every tick would bump the version, which breaks offline ticks and the reorder queue. |
| **The mark is written inside the `EditStops` transaction, and the snapshot lists what the fix skipped** | One version, one snapshot, and Undo reverts only the fix's own marks. It bypasses `MarkStop`'s side effects; section 5 handles that. **Picked.** |

## 4. Rules

### Inputs

The orchestrator builds a plain struct. `trip.Trip` alone lacks the category, hours and position of stops that come from a stored place.
- **Per stop:** id, name, category, start, duration, status, locked, pinned, position, and the parsed hours schedule (nil when unknown).
- **Per day:** date, city, whether it is a travel day, whether it is completed, whether it is a holiday.
- **Clock:** now, in the city's time zone.
- **Weather:** wet hours for today and dry flags for later days, both optional.
- **Position:** optional, used only for walking time and detours.

### Never touched

- Stops that are DONE or SKIPPED, locked, or pinned (`booking_url`).
- Every stop on another day.
- A move never targets a travel day, a completed day, a past day or a day in another city.

### Shared rules

- Today only. On a travel day the answer is "nothing to do". Any other day is `InvalidArgument`.
- Unknown hours, or a holiday with uncertain hours, never cause a change.
- **At most 4 changes per fix.** The summary names the stops it kept. *Controller call:* the cap counts what the traveller has to absorb, not the stops touched.
  - Running late's shift of the remaining timed stops by L is **one** change, however many stops it moves. They all move by the same L, so they cannot overlap one another.
  - Every shortening, move to another day, replacement or skip that the shift triggers counts as one change.
  - A rain swap of two stops counts as one change.
  - When the plan would go past 4, it stops at the last whole step that keeps the day consistent: no overlap and no stop left behind its neighbour. The steps it dropped are named in the summary. **It never applies half a shift.**
- Untimed stops never get a time. `daytimeline` estimates their slots for reasoning only:
  - the day starts at 09:00, or at `day_start_minute`;
  - each stop takes 90 min by default, clamped to 30–240;
  - 15 min between stops;
  - only OPEN stops count, starting no earlier than now.

### Per chip

| Chip | Trigger | Per stop, in order | Nothing to do when |
|---|---|---|---|
| **Running late** | L = now minus the start of the first OPEN timed stop, plus the walking time when a position is given (haversine × 1.3, at 1.3 m/s), rounded up to 5 min | Shift every touchable OPEN timed stop by L. If it then overlaps an untouchable timed stop, closes early or runs past midnight: shorten it (30 min minimum), else move it to a later day, else skip it. If it is shut by its new start: move it, else skip it. | L ≤ 5 min, or there is no OPEN timed stop |
| **Raining** | A wet hour is one where the hourly chance of rain is at least `FIX_DAY_RAIN_THRESHOLD`. The tap makes the current hour and the next one wet. | For each outdoor OPEN stop in a wet hour: swap slots with an indoor OPEN stop in a dry hour (timed with timed, untimed with untimed; refused if either stop would be known-closed or overlap); else move it to the nearest later dry day; else replace it with an indoor place; else keep it. | No outdoor stop falls in a wet hour |
| **This is closed** | The stop the traveller names | Move it to the nearest later day where it is known to be open; else replace it with a place of the same kind; else skip it. | The stop is locked, pinned or not OPEN; the summary says which |
| **Cut one** | — | Skip one stop: the one with the worst known hours problem; else the one with the biggest detour (`routeorder.HaversineM`, d(prev,s) + d(s,next) − d(prev,next), starting from the position when given); else the last one. | No touchable OPEN stop |

- **Outdoor or indoor** comes from a word table over the free-text category, the way `placecheck.venueWords` works. A stop with an unknown category is neither: it is left alone and is never a swap partner.
- **Moves** reuse `placecheck`'s rules: nearest day, the later one on a tie, same city, no overlap, placed by `indexFor`.
- **A typed "closed" that names no stop** resolves to, in order:
  1. a stop of today named in the message;
  2. the OPEN stop within 150 m of the position;
  3. the only OPEN stop with a known-closed check.
  Otherwise the answer asks which stop, and that costs nothing.

## 5. Server

### Migration 0146
- `cities.timezone TEXT`, filled lazily.
- `trip_snapshots.skipped_stop_ids UUID[]`.

### `trip/stop_edits.go`
- New op `StopRetime`: start and duration; nil keeps the current value.
- New op `StopSkip`: refused unless the stop is OPEN.
- Both run inside the single `EditStops` closure. A swap within the day uses the existing `StopMoveOp`.

### `trip/repository.go` (`writeTrip`)
- For a save whose source is `fix_day`: insert SKIPPED marks for the skipped ids in the same transaction, and store those ids on the snapshot row.
- At the end of every save: read the trip's marks back into the returned stops, so every response shows the real statuses.

### `RestoreTripVersion`
- When the snapshot at `base_version` has `skipped_stop_ids` and `version == base_version − 1`, delete those marks in the same transaction, but only where they are still SKIPPED.
- A stop the traveller has ticked DONE since then keeps its tick.
- An older restore from History never touches marks.

### New files
- **`trip/dayfix.go`:** `PlanDayFix(in FixInput) FixPlan`. Pure. A step that needs a replacement carries an "else" step for when none is found.
- **`trip/daytimeline.go`:** the Go port described in section 4.
- **`placecheck`:** one exported read of stored verifications. It never queries the map.
- **`localcontext/openmeteo_hourly.go`:** `hourly=precipitation_probability`, `timezone=auto`. It asks for the **city centre**, never the device's position, and returns the IANA zone, which fills `cities.timezone`.
- **`tripaction/fixday.go`:** the orchestrator.

### Orchestrator
1. Load the trip; check the owner, the flag and that the day is today.
2. Resolve the time zone: `cities.timezone`, else the request's zone, else `users.timezone`, else UTC.
3. Build the input and plan the fix.
4. Resolve replacements.
5. If the plan is empty, answer `nothing_to_do` and charge nothing.
6. `Meter.Spend(UnitEdit)`, then `EditStops` with source `fix_day`. Refund if the write fails.
7. Run the day-finish check (decision 6).

On a version conflict it reloads and plans again, once. `request_id` goes through the existing `EditLog`, so a re-send replays the versions, ids and summary, but not `changes`.

### Replacement picker
1. `FindPOIsInCity(category words, city)` returns up to 20 stored places.
2. Drop places already on the trip and places with no position. Sort by distance to the old stop and keep 8.
3. With `FIX_DAY_LLM_PICK_ENABLED`, Haiku gets the names, categories and one-line descriptions and answers `{"id": …}`, with a 4 s limit.
4. An id outside the list, an error or a timeout takes the nearest place.
5. No coordinates or distances go in the prompt.

### LLM tracing switch
- In `pkg/ai`: a context value that makes all three tracing sites skip the message attributes while keeping the model name and token counts.
- The picker sets it.

### Router
- `RouteFix` is matched before `hasEditVerb`. `editVerbs` has no fix phrase, and "drop one" would otherwise route as an edit.
- A phrase table for each reason.
- It applies only when the user owns exactly one trip with a day today. Two such trips give the existing pick.
- `ListTripSummaries` has no dates, so this needs one new query that includes them.
- `extract.go` gets the matching kind for turns bound to a trip.
- On the chat path, "today" is in the city's zone, else in `users.timezone`.

### Other server changes
- **Co-planner:** a `fix_day` proposal (decision 4) that expires at the end of the local day.
- **Recents:** widen `recents_repository.go:1008` to `source IN ('ai_edit','fix_day')`.
- **`tripbrief`:**
  - with `TRIP_BRIEF_FIX_LINKS_ENABLED`, the link for a turn in the weather gets `?fix=rain`;
  - the link for a closed stop becomes `?swap=<id>&fix=closed`;
  - `Stops` leaves out stops that are not OPEN.
- **Logs:** the logging interceptor records only sizes (`pkg/interceptors/logging.go:36`). FixDay adds no log line or span attribute that holds a position.

## 6. Proto v5.61.0 (all additive)

```proto
// trip.proto
enum FixReason { FIX_REASON_UNSPECIFIED = 0; FIX_REASON_RUNNING_LATE = 1; FIX_REASON_RAINING = 2;
                 FIX_REASON_CLOSED = 3; FIX_REASON_CUT_ONE = 4; }
enum FixChangeKind { FIX_CHANGE_KIND_UNSPECIFIED = 0; FIX_CHANGE_KIND_RETIMED = 1; FIX_CHANGE_KIND_MOVED_DAY = 2;
                     FIX_CHANGE_KIND_REPLACED = 3; FIX_CHANGE_KIND_SKIPPED = 4; FIX_CHANGE_KIND_REORDERED = 5; }
message FixChange {
  FixChangeKind kind = 1;
  string stop_id = 2;  string stop_name = 3;
  optional int32 from_start_minute = 4;      optional int32 to_start_minute = 5;
  optional int32 from_duration_minutes = 6;  optional int32 to_duration_minutes = 7;
  string to_day_id = 8;    int32 to_day_number = 9;      // MOVED_DAY
  string new_stop_id = 10; string new_stop_name = 11;    // REPLACED
  bool hours_unverified = 12;
  string why = 13;                                       // one server-built sentence
}
message FixDayRequest {
  string trip_id = 1; string day_id = 2; FixReason reason = 3;
  optional string stop_id = 4;
  optional double latitude = 5; optional double longitude = 6;
  string timezone = 7; int64 base_version = 8; string request_id = 9;
}
message FixDayResponse {
  TripDraft trip = 1; repeated FixChange changes = 2; string summary = 3;
  int64 prior_version = 4; int64 applied_version = 5; bool nothing_to_do = 6;
  optional DayFinish finish = 7;   // set only when the fix finished the day (decision 6)
}
// The same meaning as MarkStopResponse's fields of the same names (gamification.proto).
message DayFinish {
  int32 points_awarded = 1; bool day_finished = 2; bool trip_finished = 3;
  repeated loci.achievement.Achievement unlocked = 4;
}
rpc FixDay(FixDayRequest) returns (FixDayResponse);

// chat.proto
// TripEditPayload: repeated loci.trip.FixChange changes = 10; optional loci.trip.DayFinish finish = 11;
// TripAction oneof: FixDayAction { FixReason reason; string day_id; string stop_id; }  (next free number)
```

- **Chat** carries a fix on the existing `trip_edit` event. Every changed, skipped or moved stop id goes in `changed_stop_ids`, and a replacement's new id goes in `added_stop_ids`. A client that already handles Phase 4 edits shows the card, highlights and Undo with no change.
- **Ask Loci** gets a `fix_day` tool beside `edit_trip`, and answers on the existing `trip_edited` event.
- **No new capability or event type.**
- **Day finished** (*controller call*): when the fix finished the day, `finish` carries the points, the day and trip flags and any achievements. Clients show the same celebration a hand tick shows (web: `routes/trips/[id].tsx:374-380`). The fields go in now, so a second proto release is not needed for them.

## 7. Clients

### Where the chips live

| Client | Places | Why |
|---|---|---|
| Web | The dashboard `TodayBand`; the live-day screen when its day is today; the today header in Overview | The band is where a traveller lands; live day is where they are when they're out. |
| iOS | `TodayControls`, which covers `TodayBand` and the `TripEditorView` day header; the header of the `LiveDayView` sheet when its day is today; `WalkDayView` when it was opened from a trip's today | One component in three places. `WalkDayView` gets the chips too (decision 8): `WalkDay` gains the trip id, day id and version when it is opened from a trip. |

The chips show to the owner, on today, when today is not a travel day. A co-planner sees them labelled as suggestions.

### Flow
1. **Tap.** "This is closed" first opens a picker of today's OPEN stops, with the next one preselected.
2. **Flush** any pending reorder save and any kept ticks.
3. **Read the location**, with a 3 s limit.
   - Web: `getCurrentPosition`.
   - iOS: the live-day store's last fix, or `CurrentLocation.fetch(timeout: 3 s)` only when permission is already granted. A chip never shows the permission prompt.
   - If there is no fix, send none.
4. **Call `FixDay`.**
5. **Show the result.** Build the Phase 4 edit view from the response and run the Phase 4 apply: cache, highlights, toast with Undo. The toast lasts only 6–8 s, so also show a compact result row under the chips, with the summary and Undo, until it is dismissed.

### Other states

| State | Behaviour |
|---|---|
| Kept ticks | For stops in `changes`, the status in the returned trip replaces a kept tick. Other kept ticks stay queued. |
| Nothing to do | The server's summary, inline. No toast, no charge. |
| Cap reached | The existing `edit_daily_limit` message, plus "See Pro plans". |
| Offline | The chips are disabled, with "Fix my day needs a connection." Nothing is queued. |
| Conflict | Refetch and retry once, then show the server's state. |
| Co-planner | The fix is sent as a suggestion, with the existing "Sent to the trip's planner" line. No Undo. |
| `?fix=` link | Opens today's day with the chip preselected (and the stop, for `closed`). It never calls `FixDay`. Older builds ignore `fix` and open the swap picker. |

### Skipped stops elsewhere
- **Today band:** on both clients, "next" becomes the first OPEN stop.
- **iOS Live Activity:** `TripDayActivityController.reload(trip:)` rebuilds the slots from the stops that are not SKIPPED.
  - It keeps the current stop by id. If that stop is gone, it takes the next one by time, and it ends the activity when none remain.
  - It re-arms the geofences and reminders.
  - It is called from `TripEditorGate.syncLists`, from `TripEditApplier.applied` and `undo`, and from the live-day save path.

## 8. Sequencing

1. **Proto v5.61.0:** tag it, `buf push`, and check that the tag holds the change.
2. **Server,** behind the four flags, all off.
3. **Clients,** shipping together.
   - **Web can start now** with `lib/api/fix-day.ts`, the view mapping, the chips component and the `TodayBand` placement. `routes/trips/[id].tsx` and the live-day screen wait for #145, which rewrites that file.
   - **iOS can start now,** stacked on the 4b branch, with the service, the chips in `TodayControls` and `reload`. The cost is one rebase when 4b lands. The `TripEditorView`, `AppRouter`, `LiveDayView` and `WalkDay` changes wait for 4b to merge.
4. **Infra flags,** after the server image is promoted.

## 9. Tests

- **`dayfix`:** a table for each chip, over timed, untimed and mixed days.
- **Never touched:** pinned, locked, DONE and SKIPPED stops survive every chip.
- **Hours:** unknown hours and uncertain holidays cause no change.
- **Time zone:** the city's zone wins over the device's, and the fallback order holds.
- **One fix:**
  - makes one version, one snapshot and one edit unit;
  - a fix that only skips still bumps the version;
  - a no-op charges nothing;
  - a failed write refunds.
- **Undo:**
  - the stop ids come back;
  - stops the fix skipped return to OPEN;
  - a stop ticked DONE after the fix stays DONE;
  - a restore to an older version leaves marks alone.
- **Save response:** statuses match `trip_stop_marks`, after a whole-trip save and after a restore.
- **Picker:**
  - a stub model that returns an id outside the list takes the nearest place;
  - with the flag off, the model is never called;
  - the prompt holds no coordinates.
- **Tracing:** the switch drops the message attributes at all three sites.
- **Router:**
  - a fix phrase beats an edit verb;
  - with no trip today, the turn is a search;
  - with two trips today, it is a pick.
- **Clients:**
  - a `?fix=` link makes no write;
  - after the 3 s location limit, the fix goes ahead without a position;
  - iOS `reload` keeps the current stop and drops a skipped one.
- All model tests use stub servers.

## 10. Risks

- **A wrong silent change mid-day.** Guards: the rules, the 4-change cap, the result row that stays, and Undo.
- **Code that still counts a skipped stop.** The placecheck verdict and `offerFixes` are not changed here, so a skipped stop may still be offered a move.
- **A queued DONE tick** for a stop the fix skipped arrives later and wins. Flushing first narrows the window.
- **Open-Meteo's free tier is non-commercial.** `OPENMETEO_API_KEY` is supported.
- **Haiku sampling parameters.** `actionLLM` passes a temperature in its config (`chat_trip_actions.go:66`). Confirm that the Anthropic adapter drops it before the picker reuses that path.
- **Replays** carry no `changes`.

### Critical files
- `.worktrees/fixday-read-server/internal/domain/trip/stop_edits.go`
- `.worktrees/fixday-read-server/internal/domain/trip/repository.go`
- `.worktrees/fixday-read-server/internal/domain/trip/handler_tracking.go`
- `.worktrees/fixday-read-server/internal/domain/tripaction/route.go`
- `.worktrees/fixday-read-proto/proto/loci/trip/trip.proto`
