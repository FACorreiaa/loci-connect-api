# Fix My Day 6a.2 (proto v5.62.0, the switch, request zones) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The server tells clients whether "Fix my day" is on (`Entitlements.fix_my_day`), and a fix that does not come from the owner's chip can use the device's time zone when the city has none stored. This covers typed fixes in chat, Ask Loci, a co-planner's suggestion, and the owner's confirm of a card in the trip view or in Ask Loci.

**Architecture:**
- **One switch value.** `fixConfig` is read once in `initHandlers`. `GetEntitlements` reports `Fix.Enabled && tripActions was built`, which is exactly what makes `FixDay` answer.
- **The zone travels with the request and is never stored.** Each door copies its request's IANA zone into the request type it already builds (`RouteInput`, `EditRequest`, `trip.DayFixRequest`), and the service passes it to `fixZone(cityZone, requestZone)`.
- **The city's zone still wins.** A zone the forecast fills is stored, as today. A request zone only stands in where the city has none.
- **Ruling R-F2 narrows rather than reverses.** Before, the router and the fix offer read only stored zones. Now they read the stored zone, else the request's. Never the home zone, and never UTC.

**Tech Stack:** Go, Connect, buf (protovalidate), pgx/v5, Postgres (testcontainers). No new dependencies.

**Spec:**
- **Binding:** `/Volumes/PortableSSD/Work/production/apps/Loci/.worktrees/phase3-issue-drafts/phase6bc-design.md`. The parts that apply are §2 "The switch", rows A1–A3 and §5 open calls. §7, the owner's answers of 2026-12-14, overrides the rest; open call 1 is (a).
- **Background:** `docs/superpowers/specs/2026-12-09-fix-my-day-design.md` and `docs/superpowers/plans/2026-12-09-fix-my-day-6a-proto-server.md`. Both are older than R-F2 on zones. **The code wins:** `fixZone` takes the city's zone, then the request's, and nothing else (`internal/domain/tripaction/fix_store.go:117`).
- **Issue:** FACorreiaa/loci-connect-api#197.

## Global Constraints

### Worktrees and branches
- **Server:** `/Volumes/PortableSSD/Work/production/apps/Loci/.worktrees/server-fix-switch`, branch `feat/fix-my-day-switch`, off main 4b3ddf4. Paths below are relative to it. Never work on `main`.
- **Proto:** Task 1 creates `/Volumes/PortableSSD/Work/production/apps/Loci/.worktrees/proto-fix-switch`, branch `feat/fix-my-day-switch`, off a fetched proto `origin/main`.
  - Never edit the main proto checkout `apps/Loci/loci-connect-proto`, which is on the owner's `feat/trip-tracking`.
  - Never edit the read-only `.worktrees/fixday-read-proto`.

### Go
- **Env, before every command:** `export GOCACHE=/Volumes/PortableSSD/.cache/go-build GOTMPDIR=/Volumes/PortableSSD/.cache/go-tmp GOLANGCI_LINT_CACHE=/Volumes/PortableSSD/.cache/golangci-lint`
- **Before committing,** run `go mod download` outside the hook, because the hook fails with "not a git repository" in the VCS cache otherwise.

### Hard rules
- **No new dependencies.**
- **Coordinates** never go into logs, prompts, trace spans or the database. This plan adds no position anywhere: every new field is a zone name.
- **The request zone is never stored or logged.** It is not written to `cities.timezone` or `users.timezone`, and it is not put on `Action`, `Proposal` or anything else that is persisted. Only a forecast fills `cities.timezone` (`SetCityZone`), as today.
- **Flags default off.** With `FIX_MY_DAY_ENABLED` off, behaviour is exactly as today: `fix_my_day` is false, no route or offer reads a zone, and a zone a client sends is ignored. With the flag on and no zone sent, behaviour is also exactly as today.
- **No new environment variable and no new `os.Getenv`.** #202 moved `pkg/config` to `github.com/Netflix/go-env`, but the fix flags are still read by `envFlag` / `envInt` in `cmd/api`, through `fixConfig` (`cmd/api/fixday_wiring.go:30`). Keep that one reader and read it once (Task 3). Moving the flags into `pkg/config` is out of scope.
- **Haiku 5.5:** never send `temperature`, `top_p` or `top_k`, and never use an assistant prefill. Tests use stub servers only, never a real key.
- **An invalid zone is absent, never an error.** Every request zone reaches `fixZone`, which skips `""`, `"Local"` and any name `time.LoadLocation` rejects. That is exactly what `validZone` refuses. Make `fixZone` call `validZone` so the two cannot drift. A zone longer than 64 characters is refused by protovalidate (`max_len: 64`), as `FixDayRequest.timezone` already is.

### Tests and commits
- **Integration tests** run with `-tags=integration -p 1`. **e2e tests** run with `-tags=e2e -p 1 ./cmd/api/...`.
- **Pre-commit hook:** it runs gofumpt, golangci-lint and `make check-all`. Commits must pass it. Never use `--no-verify`.
- **Commit trailer:** `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

### Proto release
- **Proto git transport:** SSH push fails on this machine. Use `git -c credential.helper='!gh auth git-credential'` over HTTPS. Proto CI is red for everyone (expired `BUF_TOKEN`), so do not gate on it.
- **Server proto bump:** `GOPROXY=direct GONOSUMDB=github.com/FACorreiaa/loci-connect-proto go get github.com/FACorreiaa/loci-connect-proto/v5@v5.62.0`, then `make generate`. `git status` should then show only `go.mod`, `go.sum` and `gen/`.

## Review Focus

1. **A phone still on home time, in a city with no stored zone.** The device's zone decides "today", and a fix near midnight may be refused with "fixes are for today only". Once the city has a zone, the city's zone wins. *Pinned by:* the city-wins rows in Task 2's router test, and the stored-zone rows in Task 2's path test.
2. **A client that sends junk** (`"Mars/Olympus"`, `"Local"`, `""`). It reads as no zone: no InvalidArgument, no UTC guess, and the turn behaves as today. *Pinned by:* Task 2's router and path tables, and Task 4's parity test.
3. **The request zone leaking into storage.** After a fix that ran on a request zone, `cities.timezone` is still NULL and no `SetCityZone` was called. *Pinned by:* Task 2 (`g.store.sets` empty) and Task 4 (an SQL read of `cities`).
4. **A confirm that carries no zone.** Only Telegram's confirm button does this now. It goes through `ApplyCurrent` and stays zone-less, by the owner's ruling. On a city with no stored zone, the card closes as applied with "I can't tell the local time in Lisbon yet." and nothing is spent. That is how a nothing-to-do confirm already closes.
   - Ask Loci's `ConfirmAction` now carries `ConfirmActionRequest.timezone` through `ApplyCurrentInZone`.
   - *Pinned by:* Task 2 ("confirm, no zone", the Telegram path) and Task 4 (`TestConfirmTripPassesTheZone`).
5. **The flag is off and a new client sends zones.** Nothing reads them, the router consults no store, and `fix_my_day` is false. *Pinned by:* Tasks 2 and 3, and the e2e assertion in Task 3.

---

### Task 1: Proto v5.62.0

**Files** (in the proto worktree):
- Modify: `proto/loci/entitlement/v1/entitlement.proto`, `proto/loci/chat/chat.proto`, `proto/loci/assistant/assistant.proto`
- Regenerate and commit: `gen/**` (Go, TS, Swift, and the docs and OpenAPI that `buf.gen.yaml` also writes)

**Not an unattended task.** Merging the PR, pushing the tag and `buf push` each need **owner approval**. The controller stops and asks the owner before each one.

**Interfaces:** produces the following. The numbers are the next free ones at proto 3d3571bc (v5.61.0 plus two dependabot commits), and none of these messages has a `reserved` range.

| Message | Addition |
|---|---|
| `Entitlements` | `bool fix_my_day = 8;` with the comment `// "Fix my day" is switched on for this deployment.` |
| `ChatRequest` | `string timezone = 13 [(buf.validate.field).string.max_len = 64];` |
| `ProposeTripChangeRequest` | `string timezone = 4 [(buf.validate.field).string.max_len = 64];` |
| `ApplyTripActionRequest` | `string timezone = 4 [(buf.validate.field).string.max_len = 64];` |
| `ConfirmActionRequest` (`assistant.proto`) | `string timezone = 3 [(buf.validate.field).string.max_len = 64];` |

Each `timezone` gets the same comment:

```proto
// The device's IANA zone, e.g. "Europe/Lisbon". A fix judges "today" in it
// only when the city has no zone of its own. Never stored.
```

**Steps:**

- [ ] **Check the tag is free and create the worktree.**
  ```
  cd /Volumes/PortableSSD/Work/production/apps/Loci/loci-connect-proto   # only to add the worktree; edit nothing here
  git -c credential.helper='!gh auth git-credential' ls-remote --tags https://github.com/FACorreiaa/loci-connect-proto.git | tail -3
  git -c credential.helper='!gh auth git-credential' fetch https://github.com/FACorreiaa/loci-connect-proto.git main:refs/remotes/origin/main
  git worktree add ../.worktrees/proto-fix-switch -b feat/fix-my-day-switch origin/main
  ```
  Expected: the newest tag is `v5.61.0`. If `v5.62.0` exists, stop and ask the owner.
- [ ] **Re-check the five numbers on the fetched `origin/main`.** The highest field in each message must still be `Entitlements` 7, `ChatRequest` 12, `ProposeTripChangeRequest` 3, `ApplyTripActionRequest` 3 and `ConfirmActionRequest` 2. If any has moved, stop and ask; do not renumber on your own.
- [ ] **Write the check first** (it is not committed):
  ```
  grep -q 'FixMyDay' gen/go/loci/entitlement/v1/entitlement.pb.go && \
  grep -q 'func (x \*ChatRequest) GetTimezone' gen/go/loci/chat/chat.pb.go && \
  grep -q 'func (x \*ProposeTripChangeRequest) GetTimezone' gen/go/loci/chat/chat.pb.go && \
  grep -q 'func (x \*ApplyTripActionRequest) GetTimezone' gen/go/loci/chat/chat.pb.go && \
  grep -q 'func (x \*ConfirmActionRequest) GetTimezone' gen/go/loci/assistant/assistant.pb.go && \
  grep -q 'fixMyDay' gen/ts/loci/entitlement/v1/entitlement_pb.d.ts && \
  grep -q 'fixMyDay' gen/swift/loci/entitlement/v1/entitlement.pb.swift && \
  [ "$(grep -c 'timezone: string' gen/ts/loci/chat/chat_pb.d.ts)" = 4 ] && \
  [ "$(grep -c 'public var timezone: String' gen/swift/loci/chat/chat.pb.swift)" = 4 ] && \
  [ "$(grep -c 'timezone: string' gen/ts/loci/assistant/assistant_pb.d.ts)" = 2 ] && \
  [ "$(grep -c 'public var timezone: String' gen/swift/loci/assistant/assistant.pb.swift)" = 2 ] && echo ok
  ```
  At v5.61.0 each chat count is 1 (`ProposeWatchRequest`) and each assistant count is 1 (`ClientContext`).
  Expected now: no `ok`.
- [ ] **Edit the three proto files** exactly as the table above says.
- [ ] **Lint and prove the change is additive:** `buf lint && buf breaking --against 'https://github.com/FACorreiaa/loci-connect-proto.git#tag=v5.61.0'`. Expected: no output.
- [ ] **Generate:** run `buf generate`, then `go build ./gen/go/...`.
  - The header of `gen/go/loci/chat/chat.pb.go` must still name `protoc-gen-go v1.36.10`. If it names another version, the code came from a local toolchain; regenerate with buf.
  - Leave version-only churn in files you did not touch out of the commit.
- [ ] **Run the check.** Expected: `ok`.
- [ ] **Commit:** `feat(entitlement,chat,assistant): fix_my_day switch and the device zone on fix requests`
- [ ] **Push the branch and open the PR** against `main` over HTTPS. The PR body says the release is additive and gives the five field numbers.
- [ ] **Owner approval required: merge the PR.**
- [ ] **Owner approval required: tag.**
  - Fetch `main`, then confirm two things: `git log -1 origin/main` is this PR's merge, and `v5.61.0` is still the newest tag.
  - Then run `git tag v5.62.0 origin/main` and push the tag over HTTPS.
- [ ] **Check the tag contains the change.** Run the check from step 3 with each `grep -q X file` rewritten as `git show v5.62.0:file | grep -q X`, and add `git show v5.62.0:proto/loci/entitlement/v1/entitlement.proto | grep -q 'fix_my_day = 8'`. Expected: `ok`.
- [ ] **Owner approval required: publish** from a clean worktree of the tag:
  ```
  git worktree add ../.worktrees/proto-v5.62.0 v5.62.0 && cd ../.worktrees/proto-v5.62.0 && make push
  ```
  BSR login may need the owner. Record the BSR commit it prints, because 6b's `package.json` pins it.

Task 3 and Task 4 depend on the tag. Task 2 does not, so the controller can run it while the owner reviews.

---

### Task 2: The service reads a request zone on every fix path

Tripaction only, and no proto is needed.

**Files:**
- Modify: `internal/domain/tripaction/route.go` (`RouteInput`)
- Modify: `internal/domain/tripaction/fix_route.go` (`routeFix`, `tripsToday`)
- Modify: `internal/domain/tripaction/edit.go` (`EditRequest`, the `dayToday` call at :139)
- Modify: `internal/domain/tripaction/fixday.go` (`editFix`, `dayToday`)
- Modify: `internal/domain/tripaction/members.go` (`ProposeEdit`, `proposeFix`)
- Modify: `internal/domain/tripaction/service.go` (`Apply`, `apply`, `applyFix`)
- Modify: `internal/domain/tripaction/fix_store.go` (`fixZone` calls `validZone`)
- Create: `internal/domain/tripaction/fix_request_zone_test.go`

**Interfaces:**
- Consumes: nothing new.
- Produces:
  - `RouteInput.Timezone string` and `EditRequest.Timezone string`: the request's IANA zone, `""` when none.
  - `func (s *Service) tripsToday(ctx context.Context, userID uuid.UUID, zone string) ([]trip.TripSummary, error)`, which uses `fixZone(d.CityZone, zone)`.
  - `func (s *Service) dayToday(ctx context.Context, t *trip.Trip, zone string) int`, which uses `fixZone(z, zone)`. `Edit` passes `req.Timezone`.
  - `editFix` sets `Timezone: req.Timezone` on both `trip.DayFixRequest` it builds: the owner's `fr`, and the co-planner's `newFixRun` request at `fixday.go:299`.
  - `func (s *Service) ProposeEditInZone(ctx context.Context, userID, tripID uuid.UUID, a Action, baseVersion int64, zone string) (*View, error)`.
    - `ProposeEdit` becomes `return s.ProposeEditInZone(ctx, userID, tripID, a, baseVersion, "")`. Its 31 call sites stay as they are.
    - `proposeFix` gains a trailing `zone string` and builds `newFixRun(trip.DayFixRequest{UserID: userID, TripID: t.ID, Timezone: zone})`.
  - `func (s *Service) ApplyInZone(ctx context.Context, userID, proposalID uuid.UUID, option *int, baseVersion int64, zone string) (*trip.Trip, *locitypes.ConversationMessage, error)`.
    - `Apply` becomes `ApplyInZone(..., "")`, so its 58 call sites are unchanged.
  - `func (s *Service) ApplyCurrentInZone(ctx context.Context, userID, proposalID uuid.UUID, option *int, zone string) (*trip.Trip, *locitypes.ConversationMessage, error)`: `ApplyCurrent`'s body, ending in `ApplyInZone(..., version, zone)`.
    - `ApplyCurrent` becomes `ApplyCurrentInZone(..., "")`. Telegram (`tripcards/planner.go:152`) keeps calling it and stays zone-less.
    - Task 4 moves Ask Loci's confirm onto `ApplyCurrentInZone`.
    - `apply` and `applyFix` gain a trailing `zone string`, and `applyFix` sets `req.Timezone = zone`.
- Comments that state the old rule must be updated: `routeFix`, `tripsToday`, `dayToday`, `editFix`, and `proposeFix`'s "judged as a fix judges it". The new rule is: stored city zone, else the request's, else none (R-F2).
- Ask Loci's `edit_trip` sends only add actions (`Actions` is set), so `vetActions` never keeps a `fix_day` there. It gets no zone.
- **Where the "I can't tell the local time" sentence comes from.** Only `FixTurn`, the proposal and the confirm can say it. In chat, a turn with no usable zone is never routed to a fix and is never offered `fix_day`, so it stays a search or an ordinary edit, as today. The "neither" cases below assert that, not the sentence.

**Steps:**

- [ ] **Write the failing tests** in `fix_request_zone_test.go`.
  - **`TestRouteFixTakesTheRequestZoneWhenTheCityHasNone`.** Build the service as `TestRouteFixNeedsTheCitysStoredZone` does (`routeNow`, one Lisbon day dated 2026-12-01). Each row is `{cityZone, requestZone} → kind`:
    - `{"", "Europe/Lisbon"}` → `RouteFix`
    - `{"", ""}` → `RouteSearch`
    - `{"", "Local"}` → `RouteSearch`
    - `{"", "Mars/Base"}` → `RouteSearch`
    - `{"", "Pacific/Kiritimati"}` → `RouteSearch` (it is already 2 December there)
    - `{"Pacific/Kiritimati", "Europe/Lisbon"}` → `RouteSearch` (the city wins)
    - `{"Europe/Lisbon", "Pacific/Kiritimati"}` → `RouteFix` (the city wins)

    Then the same rows bound to the trip: `RouteFix` stays `RouteFix`, and every other row is `RouteEdit`.
  - **`TestRouteFixWithTheFlagOffReadsNoZone`.** With `Fix: FixConfig{}`, the request zone `"Europe/Lisbon"` and the message "it's pouring", the route is `RouteSearch` and `store.calls == 0`.
  - **`TestRequestZoneReachesEveryFixPath`.** Set up as `TestFixWithNoZoneDoesNotGuess` does: `newFixTogether`, the city's zone deleted, `Hourly` nil, and a real `g.meter` unless stated otherwise. Every "with zone" subtest also asserts `g.store.sets` is empty: the zone is not stored.
    - **"RouteEdit, owner, with zone".** Use the scripted reply `{"actions":[{"kind":"fix_day","reason":"cut_one"}]}` and call `Edit(EditRequest{UserID: g.uid, …, EditMode: true, AutoApply: true, Timezone: "Europe/Lisbon"})`. Then:
      - the prompt contains `"kind":"fix_day"`;
      - `res.Fix` is true;
      - `res.ChangedStopIDs` is `[Days[0].Stops[2].ID]`;
      - `g.meter.spends[UnitEdit] == 1`.
    - **"RouteEdit, no or bad zone".** Run the same call with `Timezone` set to `""` and to `"Mars/Olympus"`, and `Meter: failMeter{t}`. Then:
      - the prompt lacks `"kind":"fix_day"`;
      - `g.plans.edits` is empty.
    - **"RouteEdit, co-planner, with zone".** Use the same reply and `UserID: g.co`. Then:
      - `res.AwaitsOwner` is true;
      - there is one card;
      - its `ExpiresAt` is local midnight in Europe/Lisbon after `g.now`;
      - there are no edits.
    - **"chat RouteFix and Ask Loci".** Call `FixTurn(trip.DayFixRequest{UserID: g.uid, …, Reason: trip.FixCutOne, Timezone: "Europe/Lisbon"})`. The fix runs, with one spend. Without a zone the existing subtests already cover the sentence; do not repeat them.
    - **"proposal, with zone".** Call `ProposeEditInZone(ctx, g.co, g.tid, g.fixCard(0, "cut_one", uuid.Nil), 3, "Europe/Lisbon")`. Then:
      - there is one card;
      - there is one push to the owner;
      - nothing is spent.
    - **"proposal, bad zone".** Pass `"Mars/Olympus"`. The result is `ErrInvalid` containing "I can't tell the local time in Lisbon yet.", with no card and no push.
    - **"confirm, with zone".** Propose with a zone as above. Then call `ApplyInZone(ctx, g.uid, v.ID, nil, 3, "Europe/Lisbon")` and, on a fresh card, `ApplyCurrentInZone(ctx, g.uid, v.ID, nil, "Europe/Lisbon")` (the trip view's confirm and Ask Loci's). In each case:
      - there is one edit with `meta.Source == trip.FixSource`;
      - `msg.Content == "Skipped C."`;
      - net spend is 1.
    - **"confirm, no zone".** This is Review Focus 4, Telegram's path. Propose with a zone, then call `ApplyCurrent(ctx, g.uid, v.ID, nil)`. Then:
      - `msg.Content == "I can't tell the local time in Lisbon yet."`;
      - no edit;
      - net spend 0;
      - the card is `StatusApplied`.
- [ ] **Run:** `go test ./internal/domain/tripaction/ -run 'TestRouteFixTakesTheRequestZone|TestRouteFixWithTheFlagOffReadsNoZone|TestRequestZoneReachesEveryFixPath' -count=1`. Expected: FAIL. It does not compile, because `RouteInput.Timezone`, `EditRequest.Timezone`, `ProposeEditInZone`, `ApplyInZone` and `ApplyCurrentInZone` do not exist yet.
- [ ] **Implement** the Interfaces block.
- [ ] **Run** the three tests, then `go test -race ./internal/domain/tripaction/ -count=1`. Expected: PASS. `TestRouteFixNeedsTheCitysStoredZone` and `TestFixWithNoZoneDoesNotGuess` must pass unchanged: they send no request zone, so they still pin R-F2.
- [ ] **Commit:** `feat(tripaction): a fix reads the request's zone when the city has none`

---

### Task 3: Server on v5.62.0 and the switch

**Files:**
- Modify: `go.mod`, `go.sum`, `gen/**` (through `make generate`)
- Modify: `internal/domain/entitlement/handler.go`
- Modify: `cmd/api/dependencies.go` (a `fix` field on `Dependencies`; reads at :707, :1333 and :1511)
- Modify: `cmd/api/fixday_wiring.go`
- Test: `internal/domain/entitlement/handler_test.go`, `cmd/api/fixday_wiring_test.go`, `cmd/api/e2e_test.go`

**Interfaces:**
- Consumes: `entitlementv1.Entitlements.FixMyDay` (Task 1).
- Produces:
  - **The entitlement option.** `func (h *Handler) WithFixMyDay(on bool) *Handler` sets an unexported `fixMyDay bool`. `GetEntitlements` sets `FixMyDay: h.fixMyDay` for every plan.
  - **The switch value.** `func fixMyDayOn(fix tripaction.FixConfig, fixer *tripaction.Service) bool` in `fixday_wiring.go` returns `fix.Enabled && fixer != nil`.
  - **One read of the fix config.** Add `fix tripaction.FixConfig` to `Dependencies`, set once at the top of `initHandlers` with `d.fix = fixConfig(d.Logger)`. Then:
    - `:1333` becomes `Fix: d.fix`;
    - `:707` becomes `FixDayEnabled: d.fix.Enabled`;
    - `:1511` becomes `entitlement.NewHandler(...).WithFixMyDay(fixMyDayOn(d.fix, d.tripActions))`.
  - **Construction order is fine.** All three sit in `initHandlers`: `tripActions` is built at :1302, `initAssistant` runs at :1384 (its only caller), and entitlements at :1511. Re-check this after editing.

**Steps:**

- [ ] **Write the failing tests:**
  - **`TestGetEntitlements_FixMyDay`** (`handler_test.go`), using the stubs `TestGetEntitlements_FreeUnifiedSaves` uses:
    - `NewHandler(...).WithFixMyDay(true)` on the free plan gives `FixMyDay == true`;
    - the same on Pro gives `true`;
    - with no `WithFixMyDay`, it is `false`.
  - **`TestFixMyDayOnIsTheFixersSwitch`** (`fixday_wiring_test.go`), a table over `(Enabled, fixer)`:
    - `(true, tripaction.NewService(tripaction.Deps{}))` → true;
    - `(true, nil)` → false;
    - `(false, built)` → false.
  - **e2e** (`e2e_test.go`):
    - In `TestFixMyDayIsWired`, after login, `GetEntitlements` answers `FixMyDay == true`.
    - In `TestEditEngineIsWired`, where the flag is unset, it answers `false`.
    - Build the client and the auth header as those tests build their other clients.
- [ ] **Run:** `go test ./internal/domain/entitlement/ ./cmd/api/ -run 'FixMyDay' -count=1`. Expected: FAIL, because `FixMyDay` is not generated yet.
- [ ] **Bump and regenerate.** Use the `go get` line from Global Constraints, then `make generate`. Afterwards, `git status` shows only `go.mod`, `go.sum` and `gen/`.
- [ ] **Implement** the Interfaces block.
- [ ] **Prove there is one read.** Run `grep -n 'envFlag("FIX_MY_DAY_ENABLED"' cmd/api/*.go`. Expected: exactly one hit, in `fixday_wiring.go`. The comments in `dependencies.go` that name the flag stay.
- [ ] **Run:**
  - `go build ./... && go test ./internal/domain/entitlement/ ./cmd/api/ -count=1`
  - `go test -tags=e2e -p 1 -count=1 ./cmd/api/... -run 'TestFixMyDayIsWired|TestEditEngineIsWired'`

  Expected: PASS.
- [ ] **Commit:** `feat(entitlement): fix_my_day reports the switch that gates FixDay`

---

### Task 4: Every door passes its request's zone

**Files:**
- Modify: `internal/domain/chat/common/common.go` (`ChatContext` gains `Timezone string`)
- Modify: `internal/domain/chat/handler/chat_handler.go:217` (`Timezone: req.Msg.GetTimezone()`)
- Modify: `internal/domain/chat/service/chat_trip_actions.go`
  - `routedTurn`: the `RouteInput` and the routed `EditRequest` take `Timezone: cc.Timezone`.
  - `fixTurn`: the `DayFixRequest` takes `Timezone: cc.Timezone`. Replace the "ChatRequest carries no time zone" comment.
- Modify: `internal/domain/chat/handler/trip_proposals.go`. The `TripProposals` interface's `ProposeEdit` becomes `ProposeEditInZone`, called with `req.Msg.GetTimezone()`.
- Modify: `internal/domain/chat/handler/trip_actions.go`. The `TripActions` interface's `Apply` becomes `ApplyInZone`, called with `req.Msg.GetTimezone()`.
- Modify: `internal/domain/assistant/tools_edit.go`
  - `askInput` gains `zone string`.
  - `withAsk` sets it from `req.GetContext().GetTimezone()`. The zone is `AskAssistantRequest.context.timezone`, that is `ClientContext.timezone` (field 8); `AskAssistantRequest` has no `timezone` field of its own.
- Modify: `internal/domain/assistant/tools_fix.go`. The `DayFixRequest` takes `Timezone: ask.zone`. Replace the "No position, time zone or day" comment.
- Modify: the Ask Loci confirm, which takes `ConfirmActionRequest.timezone` (field 3). That is a separate RPC with no `context`.
  - `internal/domain/assistant/tools_propose.go:37`: `TripProposer`'s `ApplyCurrent` becomes `ApplyCurrentInZone(ctx, userID, proposalID uuid.UUID, option *int, zone string)`.
  - `internal/domain/assistant/confirm.go`: add `func (s *Service) ConfirmInZone(ctx context.Context, userID, proposalID uuid.UUID, option *int, zone string) (*assistantv1.ConfirmActionResponse, error)`.
    - `Confirm` becomes `ConfirmInZone(..., "")`, so its 20 test call sites stay as they are.
    - `confirmTrip` gains `zone string` and calls `ApplyCurrentInZone`.
  - `internal/domain/assistant/handler.go:77`: call `h.svc.ConfirmInZone(ctx, userID, id, option, req.Msg.GetTimezone())`.
- Test:
  - `internal/domain/chat/service/chat_trip_actions_test.go`
  - `internal/domain/chat/handler/chat_request_test.go`
  - `internal/domain/chat/handler/trip_proposals_test.go`
  - `internal/domain/chat/handler/trip_actions_test.go`
  - `internal/domain/assistant/tools_fix_test.go`
  - `internal/domain/assistant/propose_test.go` (`fakeProposer`)
  - `internal/domain/chat/handler/chat_fix_parity_test.go` (integration)

**Interfaces:**
- Consumes:
  - From Task 3: `chatv1.ChatRequest.Timezone`, `ProposeTripChangeRequest.Timezone`, `ApplyTripActionRequest.Timezone` and `assistantv1.ConfirmActionRequest.Timezone`.
  - From Task 2: `RouteInput.Timezone`, `EditRequest.Timezone`, `ProposeEditInZone`, `ApplyInZone` and `ApplyCurrentInZone`.
- Produces: `common.ChatContext.Timezone string` and `assistant.Service.ConfirmInZone`.
- Not in scope:
  - The non-routed bound turn (`chat_trip_actions.go:139`, not edit mode) is never offered a fix, so it takes no zone.
  - Telegram's confirm (`messaging/tripcards/planner.go:152`) keeps `ApplyCurrent`, zone-less, by the owner's ruling.

**Steps:**

- [ ] **Write the failing tests:**
  - **`TestRoutedTurnCarriesTheRequestZone`** (chat service). Use `capableTurn` with `cc.Timezone = "Europe/Lisbon"`.
    - Through a `RouteFix` router, `fakeTripRouter.got.Timezone` and `fakeFixer.got.Timezone` are both `"Europe/Lisbon"`.
    - Through a `RouteEdit` router, `fakeEditor.got.Timezone` is `"Europe/Lisbon"`.
    - With `cc.Timezone = ""`, all three are `""`.
  - **`TestChatRequestCarriesTheTimezone`** (`chat_request_test.go`, using that file's capture pattern). A `ChatRequest{Timezone: "Europe/Lisbon"}` reaches the service's `ChatContext.Timezone`.
  - **`TestProposeTripChangePassesTheZone`** and **`TestApplyTripActionPassesTheZone`**. The fakes record `zone`; a request with `Timezone: "Asia/Tokyo"` records `"Asia/Tokyo"`.
  - **`TestFixDayToolPassesTheAsksZone`** (`tools_fix_test.go`). Build the ask as `TestFixDayToolSendsTripEdited` does.
    - With `Context: &assistantv1.ClientContext{Timezone: "Europe/Lisbon"}`, `fakeFixer.got.Timezone == "Europe/Lisbon"`.
    - With no context, it is `""`.
  - **`TestConfirmTripPassesTheZone`** (`propose_test.go`, built as `TestConfirmTrip_GoesThroughTheTripActionService`). `fakeProposer.ApplyCurrentInZone` records `zone`.
    - `ConfirmInZone(..., "Europe/Lisbon")` records `"Europe/Lisbon"`.
    - `Confirm(...)` records `""`.
    - Through `Handler.ConfirmAction`, a `ConfirmActionRequest{Timezone: "Asia/Tokyo"}` records `"Asia/Tokyo"`.
  - **`TestChatFixTakesTheRequestZoneWhenTheCityHasNone`** (parity, integration).
    - **Setup:** `newFixParity(t, tripaction.FixConfig{Enabled: true})`, then `UPDATE cities SET timezone = NULL` through `p.pool`. The harness has no `Hourly`, so nothing can fill the zone.
    - **No zone:** `capableRequest(fixMessage)` gives `searchEvents`, the version is unchanged and `p.edits(t) == 0`. This is today's behaviour.
    - **`Timezone: "Mars/Olympus"`:** the same as no zone. There is no error.
    - **`Timezone: "UTC"`:**
      - the events are `tripEditEvents`;
      - `applied == prior+1`;
      - `p.edits(t) == 1`;
      - `SELECT timezone FROM cities WHERE id = (the trip's city)` is still NULL.
- [ ] **Run:**
  - `go test ./internal/domain/chat/... ./internal/domain/assistant/ -run 'Zone|Timezone' -count=1`
  - `go test -tags=integration -p 1 -count=1 ./internal/domain/chat/handler/ -run TestChatFixTakesTheRequestZone`

  Expected: FAIL.
- [ ] **Implement** the Files list. Update every fake that implemented the old `ProposeEdit`, `Apply` or (assistant's) `ApplyCurrent` interface method; `go vet ./...` lists them.
- [ ] **Run:**
  - the two commands above;
  - `go test -tags=integration -p 1 -count=1 ./internal/domain/chat/handler/ -run 'TestPhase4ClientReadsAFixAndUndoesIt|TestFixFlagsOffIsToday'`, which must pass unchanged;
  - `make check-all`.

  Expected: PASS.
- [ ] **Commit:** `feat(chat,assistant): typed fixes, suggestions and confirms carry the device zone`

  Telegram's confirm is the one zone-less path left (Review Focus 4).
