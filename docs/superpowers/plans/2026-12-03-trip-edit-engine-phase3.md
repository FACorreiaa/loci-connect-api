## Owner decisions on the open calls (2026-12-03)

1. **Card confirms:** a turn costs 1 edit unit, and confirming its cards is free. The one exception: confirming a `regenerate_days` card costs 1 re-plan (option a, Task 4).
2. **`set_dates`:** stays a confirm card in Phase 3. Only the four stop edits auto-apply (option a, Tasks 1 and 10).
3. **Old builds at a cap:**
   - Send the new reason together with a readable Connect error message: the exact copy under Global Constraints, "Cap refusal copy".
   - Phase 4 checks that each client shows the server message when the reason is unknown.

---

# Trip Edit Engine Phase 3 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A message that asks to change a trip changes it, in one version, without costing a search. This phase ships:
- proto v5.59.0 (capability, intent, `trip_edit` / `trip_pick` events, Ask Loci and Recents fields);
- StreamChat metering moved from the interceptor into the handler, with a separate daily edit cap and re-plan cap;
- deterministic routing, a no-generation place lookup, one-version batch apply, session follow-ups, and Ask Loci `edit_trip`, all behind flags that default off.

**Architecture:**
- **One entry point:** `tripaction.Service.Edit`. It extracts, spends one edit unit as soon as the message asks for a change, resolves everything in memory, and only then writes: cards (`AutoApply` false) or one `trip.Service.EditStops` batch (`AutoApply` true). A `request_id` log makes a re-sent turn, card or auto-applied, replay instead of running and charging again. `Propose` and `ProposeActions` are untouched, so Telegram and the assistant's cards behave as today.
- **The turn is decided before anything is sent.** `StreamChat` calls the chat service's new `RouteTripTurn` synchronously, before `res.Claim()`. An edit turn sends its events from the handler: no run, no session, no `llm_interactions` row. Anything else is charged one search and runs the pipeline as today.
- **Search metering is deferred, not removed.** The subscription interceptor arms the StreamChat context with its own `consumeQuota`; the handler calls `subscription.ChargeSearch(ctx)`. The error shape is the interceptor's by construction, and there is no new wiring to forget.
- **Edit and re-plan caps** live in a `tripaction.Meter` over a new `trip_edit_daily_usage` table. A unit is spent before any place lookup or write and refunded when the turn then does nothing, so a capped user triggers no lookup (the legacy lookup can generate places) and a turn that falls through to a search is not charged twice.
- **Undo is the existing `RestoreTripVersion` RPC** with `version = prior_version`, `base_version = applied_version`. Every write goes through `writeTrip` or `SavePlan`, both of which snapshot, so the prior version is always restorable. No service-level restore is added (owner decision 2 keeps `set_dates` a card, so Undo never has dates to revert).
- **Recents needs no new table.** An auto-applied edit is a `trip_snapshots` row with `source = 'ai_edit'`; the activity feed gains a fourth branch over it.

**Tech Stack:** Go, Connect, pgx/v5, goose migrations, Postgres (testcontainers), buf, `golang.org/x/sync/errgroup` and `golang.org/x/text` (both already in `go.mod`).

**Spec:** `/Users/fernandocorreia/.claude/plans/synchronous-skipping-taco.md` (Phase 3 section, plus Owner decisions, Flags, Risks, Verification). Verified facts: `.superpowers/phase3-facts.md` in the server worktree.

## Global Constraints

- **Server worktree:** `/Volumes/PortableSSD/Work/production/apps/Loci/.worktrees/server-edit-engine`, branch `feat/trip-edit-engine`. Never work on `main`.
- **Proto worktree (Task 1 creates it):** `/Volumes/PortableSSD/Work/production/apps/Loci/.worktrees/proto-trip-edit`, branch `feat/trip-edit-engine`, off `origin/main`. Do not touch the checkout at `apps/Loci/loci-connect-proto`; it is on someone else's branch.
- **Go env, before every command:** `export GOCACHE=/Volumes/PortableSSD/.cache/go-build GOTMPDIR=/Volumes/PortableSSD/.cache/go-tmp GOLANGCI_LINT_CACHE=/Volumes/PortableSSD/.cache/golangci-lint`
- **Gate:** `make test` (`go test -v -race ./...`), `make lint`, `make test-integration` (`-tags=integration -p 1 -count=1`, needs Docker).
- **Proto:** additive only, tag `v5.59.0`. SSH push fails on this machine: use `git -c credential.helper='!gh auth git-credential'` over HTTPS for fetch, push and `ls-remote`.
- **Server proto bump:** `GOPROXY=direct GONOSUMDB=github.com/FACorreiaa/loci-connect-proto go get github.com/FACorreiaa/loci-connect-proto/v5@v5.59.0`, then `make generate`. The server commits its own `gen/`; CI fails if `make generate` leaves a diff.
- **Migrations:** 0144 and 0145 (main took 0143 for `live_day`), one `NNNN_name.up.sql` file each holding both the `-- +goose Up` and `-- +goose Down` sections, as `pkg/db/migrations/0141_trip_snapshot_meta.up.sql` does.
- **Flags, all default `false`, read with `envFlag` in `cmd/api/dependencies.go`:** `TRIP_EDIT_ROUTING_ENABLED`, `TRIP_EDIT_AUTO_APPLY_ENABLED`, `SESSION_FOLLOWUP_EDITS_ENABLED`, `ASSISTANT_TRIP_EDIT_ENABLED`.
- **Caps, read with `envInt`:** `TRIP_EDIT_DAILY_LIMIT_FREE` 20, `TRIP_EDIT_DAILY_LIMIT_PRO` 100, `TRIP_REPLAN_DAILY_LIMIT_FREE` 3, `TRIP_REPLAN_DAILY_LIMIT_PRO` 15. A limit of 0 or less refuses every request.
- **Who gets which cap:** the plan is `subscription.Service.EffectivePlan`, so a `PRO_EMAILS` comped account gets the Pro caps. The admin email has **no** bypass on edit or re-plan caps (the meter never sees an email); it gets its plan's caps. Raise the env values if the owner needs more while testing.
- **A nil `Deps.Meter` fails closed:** `Edit` and a `regenerate_days` `Apply` return `ErrNoMeter`. Tests that do not care pass `tripaction.Unmetered`.
- **Quota reasons (header `X-Loci-Quota-Reason`, code ResourceExhausted):** `free_daily_limit`, `fair_use` (unchanged), `edit_daily_limit`, `replan_daily_limit` (new).
- **Cap refusal copy (the Connect error message, so builds that don't know the new reasons still show something readable):**
  - `edit_daily_limit`: `You've used today's %d AI edits. Edit the trip by hand, or try again tomorrow.`
  - `replan_daily_limit`: `You've used today's %d AI re-plans. Try again tomorrow.`
  - `%d` is the user's limit. Tasks 3 and 8 test the exact strings.
- **Not flag-gated:** the metering move and trip-bound pricing (Tasks 3 to 8). Everything else is.
- **Flags off means today's behaviour exactly,** apart from the charge matrix below and the next line. `Extract`'s default prompt, `maxActions = 4`, `normalizeStopEdit` and `lookUpStop` are shared with Telegram and the assistant: every new behaviour is opt-in per call (`Snapshot.EditMode`, `EditRequest.EditMode`).
- **Accepted flags-off change (coordinator ruling P17, for owner sign-off at hand-back):** a card turn is answered from the handler, so it no longer claims a run or writes a resume buffer, and its extraction runs before the first byte. A dropped card turn is recovered by re-sending with the same `request_id`, which replays the cards and charges nothing.
- **LLM:** never add `temperature`, `top_p`, `top_k` or assistant prefill to an Anthropic call. `ActionLLM` keeps passing Temperature 0.1 (the Anthropic adapter drops it). Tests never use a real key: `TestLLMClient`, the `scripted` Generator, or `httptest`.
- **Unmetered, always:** the manual editor RPCs (`AddStop`, `RemoveDay`, …), `RestoreTripVersion` (Undo), `DismissTripAction`, and the `trip_pick` turn itself. The user's re-send with `trip_id` is an ordinary bound turn and costs one edit unit.
- **Unchanged metering:** unary `StartChat` / `ContinueChat`, `GetCityGastronomy`, `ImportPlaces` (interceptor), Telegram (`spendQuota`), Ask Loci (`ReserveAsk`).
- **No new dependencies.**

**StreamChat charge matrix** (tested as a table: rows 1 to 6 in Task 8, rows 7 and 8 in Task 16):

| Turn | Search units | Edit units |
|---|---|---|
| Resume replayed from the buffer | 0 | 0 |
| Resume the buffer cannot serve, which generates | 1 | 0 |
| Message with hotel links (comparison) | 1 | 0 |
| Unbound turn, not routed | 1 | 0 |
| Trip turn answered as cards or as a `trip_edit` | 0 | 1 |
| Trip turn that falls through to a generated answer | 1 | 0 |
| `trip_pick` turn (the server asks which trip) | 0 | 0 |
| Edit turn, cards or `trip_edit`, replayed for a repeated `request_id` | 0 | 0 |

## Review Focus

Five failure modes a real user would hit that the tasks' own happy-path tests would not exercise. Each has a named test in the owning task.

1. **Free generation through a dead resume token.** A request with a `resume_token` the buffer cannot serve generates. It must cost one search; a replayed resume must cost nothing. Task 8, `TestStreamChatCharges` rows 1 and 2.
2. **The two caps must not bleed into each other.** An edit-capped user whose trip-bound message is really a question gets an answer and pays a search, not a refusal. A search-capped user still gets their edit. A refusal is a returned Connect error with the header, before any event, with the run reservation left unclaimed. Task 8, `TestStreamChatCapsAreIndependent`.
3. **Flags-off parity for surfaces that never opted in.** A trip-bound message with hotel links is still a comparison. `Extract`'s default prompt is byte-identical. Telegram's `Propose` spends no edit unit. Task 8 `TestBoundHotelLinksStillCompare`, Task 11 `TestDefaultPromptUnchanged`, Task 6 `TestProposeSpendsNothing`.
4. **A re-sent or half-failed turn.** The same `request_id` twice applies once and charges once. A re-plan whose generation fails gives the unit back and leaves the card pending. Task 6 `TestEditCardTurnReplays`, Task 12 `TestAutoApplyReplaysRepeatedRequest`, Task 4 `TestFailedReplanIsRefunded`.
5. **Ask Loci's literal-name rule is the injection barrier.** A place name that appears only in a tool result, in conversation history, or in the model's own words must not auto-apply, even when the model asks for it. Task 20, `TestEditTripNeedsThePlaceInTheUsersText`.

---

### Task 1: Proto v5.59.0

**Files** (in the proto worktree):
- Modify: `proto/loci/chat/chat.proto`
- Modify: `proto/loci/assistant/assistant.proto`
- Modify: `proto/loci/recents/recents.proto`
- Regenerate: `gen/**` (`buf generate`, the plugin versions `buf.gen.yaml` pins)

**Not an unattended task:** it has two external gates, the PR merge and the tag push. The owner approved the release on 2026-12-03; whoever runs it stays with it through both.

**Interfaces:** produces these, which later tasks rely on.

`chat.proto`:

| Where | Addition |
|---|---|
| `ClientCapability` | `CLIENT_CAPABILITY_TRIP_EDIT = 2` |
| new enum `ChatIntent` | `CHAT_INTENT_UNSPECIFIED = 0` (same as AUTO), `CHAT_INTENT_AUTO = 1`, `CHAT_INTENT_SEARCH = 2` |
| `ChatRequest` | `ChatIntent intent = 12`, `enum.defined_only` |
| `StreamEventType` | `STREAM_EVENT_TYPE_TRIP_EDIT = 18`, `STREAM_EVENT_TYPE_TRIP_PICK = 19` |
| `StreamEvent.payload` | `TripEditPayload trip_edit = 37`, `TripPickPayload trip_pick = 38` |
| `TripAction.kind` | `ReplacePlanAction replace_plan = 10` |
| new `TripEditPayload` | `string trip_id = 1`, `loci.trip.TripDraft trip = 2`, `repeated string added_stop_ids = 3`, `repeated string changed_stop_ids = 4`, `string summary = 5`, `int64 prior_version = 6`, `int64 applied_version = 7`, `repeated UnresolvedPlace unresolved = 8`, `bool awaits_owner = 9` |
| new `UnresolvedPlace` | `string query = 1`, `string city_name = 2`, `int32 day_number = 3` (0 when no day was named) |
| new `TripPickPayload` | `repeated TripCandidate candidates = 1`, `max_items: 5` |
| new `TripCandidate` | `string trip_id = 1`, `string title = 2`, `string city_name = 3`, `int32 day_count = 4`, `google.protobuf.Timestamp saved_at = 5`, `google.protobuf.Timestamp updated_at = 6` |
| new `ReplacePlanAction` | `int32 day_count = 1`, `int32 stop_count = 2` |

Comment on `TripEditPayload`: `prior_version == applied_version` means nothing was written and there is nothing to undo; otherwise Undo is `RestoreTripVersion(version = prior_version, base_version = applied_version)`. `trip` is unset for a co-planner.

`assistant.proto`:
- new enum `AssistantCapability`: `ASSISTANT_CAPABILITY_UNSPECIFIED = 0`, `ASSISTANT_CAPABILITY_TRIP_EDIT = 1`.
- `AskAssistantRequest`: `repeated AssistantCapability capabilities = 5`, `max_items: 16`, `defined_only`.
- `AssistantEvent.event`: `loci.chat.TripEditPayload trip_edited = 7`.

`recents.proto`:
- `RecentInteraction`: `string trip_id = 14`.
- `InteractionType`: `INTERACTION_TYPE_EDIT_TRIP = 11`.
- `GetInteractionHistoryRequest`: `bool include_trip_edits = 8`. An older client never sets it and never receives a row it cannot route.

**Steps:**

- [ ] **Check the tag is free and create the worktree.**
  ```
  cd /Volumes/PortableSSD/Work/production/apps/Loci/loci-connect-proto
  git -c credential.helper='!gh auth git-credential' ls-remote --tags https://github.com/FACorreiaa/loci-connect-proto.git v5.59.0
  git -c credential.helper='!gh auth git-credential' fetch https://github.com/FACorreiaa/loci-connect-proto.git main:refs/remotes/origin/main
  git worktree add ../.worktrees/proto-trip-edit -b feat/trip-edit-engine origin/main
  ```
  Expected: `ls-remote` prints nothing. If it prints a ref, stop and ask the owner.
- [ ] **Re-check the field numbers against the fetched `origin/main`** (verified free on 2026-12-03 at `1f67e1af`): `ChatRequest` 12, `ClientCapability` 2, `StreamEventType` 18 and 19, `StreamEvent.payload` 37 and 38, `TripAction.kind` 10, `AskAssistantRequest` 5, `AssistantEvent.event` 7, `RecentInteraction` 14, `InteractionType` 11, `GetInteractionHistoryRequest` 8. If `origin/main` has moved and any is taken, stop and ask the owner; do not renumber on your own.
- [ ] **Write the check first.** `scripts/check-v5.59.0.sh` is not committed; run it from the worktree: `grep -q CLIENT_CAPABILITY_TRIP_EDIT gen/go/loci/chat/chat.pb.go && grep -q TripEditPayload gen/go/loci/assistant/assistant.pb.go && grep -q IncludeTripEdits gen/go/loci/recents/recents.pb.go`. Expected now: FAIL (exit 1).
- [ ] **Edit the three proto files** with exactly the fields above.
- [ ] **Lint and check it is additive:** `buf lint && buf breaking --against 'https://github.com/FACorreiaa/loci-connect-proto.git#branch=main'`. Expected: no output.
- [ ] **Generate:** `buf generate`, then `go build ./gen/go/...`. Check the header of `gen/go/loci/chat/chat.pb.go` still names `protoc-gen-go v1.36.10`. If files you did not touch show version-only churn, leave it out of the commit.
- [ ] **Run the check.** Expected: PASS (exit 0).
- [ ] **Commit:** `feat(chat): trip edit capability, intent, trip_edit and trip_pick events`
- [ ] **Push and open the PR** over HTTPS. When CI is green and the PR is merged, continue; if the repo requires a review you cannot give, stop and ask the owner.
- [ ] **Tag the merge commit.** Fetch `main`, confirm `git log -1 origin/main` is this PR's merge commit, then `git tag v5.59.0 origin/main` and push the tag over HTTPS.
- [ ] **Publish from a clean worktree of the tag:** `git worktree add ../.worktrees/proto-v5.59.0 v5.59.0 && cd ../.worktrees/proto-v5.59.0 && buf push`.
- [ ] **Check the tag contains the change:** `git show v5.59.0:proto/loci/chat/chat.proto | grep -q 'CLIENT_CAPABILITY_TRIP_EDIT = 2' && git show v5.59.0:proto/loci/chat/chat.proto | grep -q 'trip_pick = 38' && echo ok`. Expected: `ok`.

---

### Task 2: Server on v5.59.0, request fields into `ChatContext`

**Files:**
- Modify: `go.mod`, `go.sum`, `gen/**` (via `make generate`)
- Modify: `internal/domain/chat/common/common.go` (`ChatContext`)
- Modify: `internal/domain/chat/handler/chat_handler.go` (the `cc := common.ChatContext{…}` literal, about line 194)
- Test: `internal/domain/chat/handler/chat_request_test.go` (create)

**Interfaces:**
- Consumes: `chatv1.ClientCapability_CLIENT_CAPABILITY_TRIP_EDIT`, `chatv1.ChatIntent_CHAT_INTENT_SEARCH` (Task 1).
- Produces on `common.ChatContext`:
  - `TripEditCapable bool`: the request lists `CLIENT_CAPABILITY_TRIP_EDIT`.
  - `SearchOnly bool`: `intent == CHAT_INTENT_SEARCH`.
  - `RequestID string`: `req.Msg.GetRequestId()` (the field is proto3 optional).
  - `TripTurnRouted bool`: the handler already decided this turn is not an edit (Task 8 sets it).

**Steps:**

- [ ] **Failing test** `TestStreamChatReadsEditFields`: a fake service captures the `ChatContext` it is given. A request with the capability, `intent = SEARCH` and `request_id = "r1"` yields `TripEditCapable`, `SearchOnly` and `RequestID == "r1"`; a request with none yields all three zero.
- [ ] **Run:** `go test ./internal/domain/chat/handler/ -run TestStreamChatReadsEditFields -count=1`. Expected: FAIL (does not compile: unknown fields).
- [ ] **Bump and regenerate:** the `go get` line from Global Constraints, then `make generate`. `git status` afterwards shows only `go.mod`, `go.sum` and `gen/` (`vendor/` is gitignored).
- [ ] **Implement** the four fields and their parsing.
- [ ] **Run** the test, then `go build ./...`. Expected: PASS.
- [ ] **Commit:** `chore(proto): adopt v5.59.0 and read trip-edit request fields`

---

### Task 3: Edit and re-plan caps

**Files:**
- Create: `pkg/db/migrations/0144_trip_edit_daily_usage.up.sql`
- Create: `internal/domain/tripaction/meter.go`
- Modify: `internal/domain/tripaction/service.go` (`Deps.Meter`)
- Modify: `internal/domain/subscription/interceptor.go` (two reason constants)
- Modify: `cmd/api/dependencies.go` (build the meter, pass it in `tripaction.Deps`)
- Test: `internal/domain/tripaction/meter_test.go`, `internal/domain/tripaction/meter_integration_test.go`

**Interfaces:**
- Consumes: `subscription.Service.EffectivePlan(ctx, userID) (string, error)`, `subscription.IsProPlan(plan) bool`, `subscription.QuotaReasonHeader`.
- Produces:
  ```go
  // subscription
  const ( QuotaReasonEditDaily = "edit_daily_limit"; QuotaReasonReplanDaily = "replan_daily_limit" )

  // tripaction
  type Unit string
  const ( UnitEdit Unit = "edit"; UnitReplan Unit = "replan" )

  type Meter interface {
      // Spend takes one unit of today's allowance. *LimitError at the cap.
      Spend(ctx context.Context, userID uuid.UUID, u Unit) error
      // Refund gives one back, never below zero. Best effort: it logs, it does not fail.
      Refund(ctx context.Context, userID uuid.UUID, u Unit)
  }
  type LimitError struct { Unit Unit; Plan string; Limit int }
  func (e *LimitError) Error() string  // the cap refusal copy, with Limit as %d
  func (e *LimitError) Reason() string // subscription.QuotaReasonEditDaily | QuotaReasonReplanDaily
  // LimitConnectError is the one place a cap refusal becomes a Connect error:
  // ResourceExhausted, message from Error(), X-Loci-Quota-Reason from Reason().
  // nil when err is not a *LimitError.
  func LimitConnectError(err error) *connect.Error
  type MeterLimits struct { EditFree, EditPro, ReplanFree, ReplanPro int }
  type PlanSource interface { EffectivePlan(ctx context.Context, userID uuid.UUID) (string, error) }
  func NewMeter(pool *pgxpool.Pool, plans PlanSource, limits MeterLimits, logger *slog.Logger) Meter
  var Unmetered Meter // never refuses; for tests
  var ErrNoMeter = errors.New("trip edits are not metered")
  ```
  `Deps.Meter Meter`.

**Table:** `trip_edit_daily_usage(user_id UUID REFERENCES users (id) ON DELETE CASCADE, day DATE DEFAULT CURRENT_DATE, edits INT NOT NULL DEFAULT 0, replans INT NOT NULL DEFAULT 0, PRIMARY KEY (user_id, day))`. The day is the database's `CURRENT_DATE`, as `user_daily_usage` is.

**Steps:**

- [ ] **Failing unit test** `TestLimitErrorMessage`: `LimitError{UnitEdit, …, 20}.Error()` is exactly `You've used today's 20 AI edits. Edit the trip by hand, or try again tomorrow.`; `LimitError{UnitReplan, …, 3}.Error()` is exactly `You've used today's 3 AI re-plans. Try again tomorrow.`
- [ ] **Failing unit test** `TestLimitConnectError`: for each unit the result is `ResourceExhausted`, its message is `Error()`, and its header is the matching `subscription` constant; a wrapped `*LimitError` is found; any other error gives nil.
- [ ] **Failing integration test** `TestMeterSpendsToTheCapThenRefuses` (table over both units): with a limit of 2, two `Spend`s succeed, the third returns a `*LimitError` carrying the unit, plan and limit, and the stored count is 2, not 3. A limit of 0 refuses the first `Spend` and writes no row.
- [ ] **Failing integration test** `TestMeterUsesTheEffectivePlan`: a user whose plan source answers a Pro plan (a comped account) gets the Pro limit.
- [ ] **Failing integration test** `TestMeterRefund`: `Spend`, `Refund`, then the count is 0; a second `Refund` leaves it 0. Spending edits does not move `replans`.
- [ ] **Failing integration test** `TestMeterConcurrentSpend`: 20 goroutines `Spend` against a limit of 5; exactly 5 succeed.
- [ ] **Run:** `go test -tags=integration -p 1 -count=1 ./internal/domain/tripaction/ -run 'TestMeter|TestLimit'`. Expected: FAIL (undefined: `NewMeter`).
- [ ] **Implement.** `Spend` is one conditional upsert, the shape of `subscription`'s `TryIncrementUsage` (`ON CONFLICT … DO UPDATE … WHERE <column> < $limit`); zero rows affected is the refusal. A plan-lookup error is returned, not treated as free.
- [ ] **Wire** in `dependencies.go`: `tripaction.NewMeter(d.DB.Pool, d.SubscriptionService, tripaction.MeterLimits{…envInt…}, d.Logger)`.
- [ ] **Run** the tests. Expected: PASS.
- [ ] **Migration up and down.** The integration suite applies every migration up. For down, against a local database: `go run github.com/pressly/goose/v3/cmd/goose@$(go list -m -f '{{.Version}}' github.com/pressly/goose/v3) -dir pkg/db/migrations postgres "$DATABASE_URL" up`, then `… down`, then `… up`. Expected: version 143, 142, 143. (`make migrate-up` is a stale placeholder; do not use it.)
- [ ] **Commit:** `feat(tripaction): daily edit and re-plan caps`

---

### Task 4: A confirmed re-plan costs a re-plan

**Files:**
- Modify: `internal/domain/tripaction/service.go` (`Apply`)
- Modify: `internal/domain/chat/handler/trip_actions.go` (`tripActionError`)
- Modify: `internal/domain/assistant/handler.go` (`actionError`, about line 117), `internal/domain/assistant/confirm.go`
- Modify: `internal/domain/messaging/tripcards/planner.go` (`Planner.Apply`, about line 148)
- Test: `internal/domain/tripaction/service_test.go`, `internal/domain/chat/handler/trip_actions_test.go`, `internal/domain/messaging/tripcards/planner_test.go`, `internal/domain/assistant/propose_test.go` (its error-mapping table, about line 566)

**Interfaces:**
- Consumes: `Meter`, `*LimitError`, `LimitConnectError`, `ErrNoMeter` (Task 3).
- Produces: `Service.Apply` returns `*LimitError` for a `regenerate_days` proposal at the cap. No signature change.

**Rules:**
- Only `regenerate_days` spends. Every other kind confirms free (owner decision 1).
- Spend after the pending, expiry and option checks, and **before** the pending→applied transition, so a refusal leaves the card pending.
- Refund on **every** failure after the spend: losing the pending→applied transition (a double tap), a version conflict, a multi-city trip, a generation error. A successful re-plan is the only path that keeps the unit.
- A nil meter returns `ErrNoMeter` for `regenerate_days`; the existing re-plan tests pass `Unmetered`.
- Both Connect handlers (`tripActionError`, the assistant's `actionError`) answer a `*LimitError` through `LimitConnectError`.
- Telegram: the reply is `LimitError.Error()` and `final` is false, so the button stays for tomorrow.

**Steps:**

- [ ] **Failing test** `TestReplanAtTheCapIsRefused`: a meter that refuses `UnitReplan`; `Apply` on a pending `regenerate_days` proposal returns a `*LimitError`, the proposal is still pending, and the regenerator was not called.
- [ ] **Failing test** `TestFailedReplanIsRefunded` (Review Focus 4): the regenerator returns an error; the meter saw one `Spend(UnitReplan)` and one `Refund(UnitReplan)`, and the proposal is pending again. Same for a stale `baseVersion`.
- [ ] **Failing test** `TestDoubleTappedReplanCostsOne`: two concurrent `Apply` calls on one proposal, with a store whose `Transition` lets exactly one through; the meter's net count (spends minus refunds) is 1 and the regenerator ran once.
- [ ] **Failing test** `TestReplanNilMeterFailsClosed`: with `Deps.Meter` nil, `Apply` on a `regenerate_days` proposal returns `ErrNoMeter` and the regenerator is not called; an `add_stop` proposal still applies.
- [ ] **Failing test** `TestOtherCardsConfirmFreeOfReplan`: applying `add_stop`, `set_dates` and `search_flights` proposals calls `Spend` zero times.
- [ ] **Failing test** `TestApplyTripActionReplanLimit` (chat handler): `fakeTripActions` returns a `*LimitError{Unit: UnitReplan, Limit: 3}`; the RPC answers `ResourceExhausted`, header `replan_daily_limit`, message the exact re-plan copy.
- [ ] **Failing test** `TestPlannerReplanLimitReply` (Telegram): `ApplyCurrent` returns the same error; the reply text is the re-plan copy and `final` is false.
- [ ] **Failing test** `TestConfirmReplanLimitIsNotSuccess` (Ask Loci): `Confirm` returns the error, and a new row in the `actionError` table maps it to `ResourceExhausted` with the header, not Internal.
- [ ] **Run:** `go test ./internal/domain/tripaction/ ./internal/domain/chat/handler/ ./internal/domain/messaging/... ./internal/domain/assistant/ -run 'Replan' -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(tripaction): count a confirmed re-plan against the daily re-plan cap`

---

### Task 5: Request dedupe log

A card turn no longer writes a resume buffer (Task 8), so a dropped connection means the client re-sends. This log is what stops the re-send costing a second unit, for card turns and auto-applied turns alike.

**Files:**
- Create: `pkg/db/migrations/0145_trip_edit_requests.up.sql`
- Create: `internal/domain/tripaction/edit_log.go`
- Modify: `internal/domain/tripaction/service.go` (`Deps.EditLog`)
- Modify: `cmd/api/dependencies.go` (`EditLog: tripaction.NewEditLog(d.DB.Pool)`)
- Test: `internal/domain/tripaction/edit_log_integration_test.go`

**Interfaces:**
- Produces:
  ```go
  type EditRecord struct {
      TripID                       uuid.UUID
      PriorVersion, AppliedVersion int64
      ProposalIDs                  []uuid.UUID
      Finished                     bool
  }
  type EditLog interface {
      // Claim records that requestID is being answered. claimed is false when
      // it was seen before; prior then holds what that run did.
      Claim(ctx context.Context, userID uuid.UUID, requestID string, tripID uuid.UUID) (prior *EditRecord, claimed bool, err error)
      // Finish records what the run did.
      Finish(ctx context.Context, userID uuid.UUID, requestID string, rec EditRecord) error
      // Release forgets a run that wrote nothing, so a retry may claim again. Best effort.
      Release(ctx context.Context, userID uuid.UUID, requestID string)
  }
  func NewEditLog(pool *pgxpool.Pool) EditLog
  ```
  `Deps.EditLog EditLog`: nil never dedupes (tests).

**Table:** `trip_edit_requests(user_id UUID REFERENCES users (id) ON DELETE CASCADE, request_id TEXT, trip_id UUID NOT NULL, prior_version BIGINT, applied_version BIGINT, proposal_ids UUID[] NOT NULL DEFAULT '{}', finished_at TIMESTAMPTZ, created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), PRIMARY KEY (user_id, request_id))`. `Claim` first deletes that user's rows older than two days.

**Steps:**

- [ ] **Failing integration test** `TestEditLogClaimsOnce`: 10 concurrent `Claim`s for one key, exactly one is `claimed`; the others get a `prior` with `Finished` false.
- [ ] **Failing integration test** `TestEditLogFinishIsReadBack`: after `Finish` with versions and two proposal ids, a second `Claim` returns them with `Finished` true.
- [ ] **Failing integration test** `TestEditLogReleaseAllowsARetry`: `Claim`, `Release`, `Claim` again is `claimed`. Another user's same `request_id` is independent. A row three days old is gone after the next `Claim`.
- [ ] **Run:** `go test -tags=integration -p 1 -count=1 ./internal/domain/tripaction/ -run TestEditLog`. Expected: FAIL (undefined: `NewEditLog`).
- [ ] **Implement.** `Claim` is `INSERT … ON CONFLICT DO NOTHING`; no row inserted means read the existing one.
- [ ] **Run,** then migration up and down as in Task 3. Expected: PASS; version 144, 143, 144.
- [ ] **Commit:** `feat(tripaction): request log that dedupes a re-sent edit turn`

---

### Task 6: `Service.Edit`, card mode

**Files:**
- Create: `internal/domain/tripaction/edit.go`
- Modify: `internal/domain/tripaction/service.go` (split `storeActions` into resolve and store; behaviour unchanged)
- Test: `internal/domain/tripaction/edit_test.go`

**Interfaces:**
- Consumes: `Extract`, `proposer`, `resolveStopEdit`, `resolve`, `Store.Create`, `Store.Get`, `Meter` (Task 3), `EditLog` (Task 5).
- Produces:
  ```go
  type EditRequest struct {
      UserID, TripID, SessionID uuid.UUID
      Message   string
      RequestID string   // dedupes a re-sent turn; empty never dedupes
      EditMode  bool     // Tasks 11 to 13
      AutoApply bool     // Tasks 12 and 13
      Actions   []Action // already decided; skips extraction (Task 20)
  }
  type Unresolved struct { Query, City string; Day int }
  type EditResult struct {
      TripID         uuid.UUID
      Trip           *trip.Trip // after a write; nil when nothing was written
      PriorVersion   int64
      AppliedVersion int64      // equals PriorVersion when nothing was written
      AddedStopIDs   []uuid.UUID
      ChangedStopIDs []uuid.UUID
      Summary        string
      Unresolved     []Unresolved
      Skipped        []string   // places already on the trip (Task 12)
      Proposals      []Proposal
      AwaitsOwner    bool
      Replayed       bool
  }
  // Empty: nothing written, no cards, nothing unresolved, nothing skipped, not
  // a replay. The caller answers the turn as usual.
  func (r *EditResult) Empty() bool
  func (s *Service) Edit(ctx context.Context, req EditRequest) (*EditResult, error)
  // unexported, used by Edit and storeActions:
  func (s *Service) resolveActions(ctx context.Context, userID uuid.UUID, t *trip.Trip, owner bool, sessionID uuid.UUID, actions []Action) []Proposal // unsaved
  ```

**Order inside `Edit` (this task: `AutoApply` and `EditMode` false):**
1. `proposer` (a viewer gets an empty result, nil error).
2. `EditLog.Claim` when `RequestID` is set. Not claimed: return a `Replayed` result (below). Nothing else runs.
3. `Extract`, unless `req.Actions` is set. No actions: `Release`, return an empty result. **No unit is spent,** so a question on a trip page is never an edit.
4. `Meter.Spend(UnitEdit)`. A `*LimitError` releases the claim and returns: nothing has been looked up or written. A nil meter returns `ErrNoMeter`.
5. `resolveActions`: every lookup and check, nothing stored. It keeps both skips `storeActions` has today (a multi-city `regenerate_days`, a non-owner's hotel card).
6. Nothing resolved: `Refund`, `Release`, return an empty result. The caller answers the turn as a search.
7. `Store.Create` each proposal, then `proposed` (the co-planner notification). A store error before the first card is stored refunds and releases.
8. `Finish` with the proposal ids.

**A replay** returns `Replayed: true`, the trip id, the recorded versions, and the recorded proposals that `Store.Get` still finds pending. It spends nothing and calls no model. An unfinished record (the first run is still going, or died) replays as nothing written and no cards.

One turn costs one unit however many cards it produces. `Propose` and `ProposeActions` keep calling `storeActions` and spend nothing.

**Steps:**

- [ ] **Failing test** `TestEditCardsCostOneUnit`: the `scripted` generator returns four valid actions; the result has four proposals, the store holds four, and the meter saw exactly one `Spend(UnitEdit)`.
- [ ] **Failing test** `TestEditAtTheCapLooksNothingUp`: the meter refuses; `Edit` returns a `*LimitError`, `fakeSpots` was never called, the store is empty, no co-planner notification went out, and the claim was released.
- [ ] **Failing test** `TestEditWithNoChangeIsFree`: the generator returns `{"actions":[]}`: `Empty()`, zero `Spend`s, even with a meter that would refuse. Separately, one `add_stop` whose place `fakeSpots` cannot find: `Empty()`, one `Spend` and one `Refund`.
- [ ] **Failing test** `TestEditNilMeterFailsClosed`: with `Deps.Meter` nil and one extracted action, `Edit` returns `ErrNoMeter` and stores nothing.
- [ ] **Failing test** `TestEditCardTurnReplays` (Review Focus 4): two `Edit` calls with the same `RequestID`. The second is `Replayed`, carries the first run's two proposals, and the generator ran once, `Spend` once, `Store.Create` twice in total. After one of the cards is dismissed, a third call carries only the other. An empty `RequestID` never dedupes.
- [ ] **Failing test** `TestProposeSpendsNothing` (Review Focus 3): `Propose` and `ProposeActions` with a meter and an edit log that fail the test if called still return their proposals.
- [ ] **Failing test** `TestEditByCoPlannerAwaitsOwner`: with `Members` and `Board` set and a non-owner caller, the proposals are stored as suggestions and `AwaitsOwner` is true.
- [ ] **Run:** `go test ./internal/domain/tripaction/ -run 'TestEdit|TestProposeSpendsNothing' -count=1`. Expected: FAIL (undefined: `EditRequest`).
- [ ] **Implement.** Extraction errors release the claim and are returned as they are; the caller decides whether to fall through.
- [ ] **Run** these and the whole package. Expected: PASS, with the existing `Propose` tests untouched.
- [ ] **Commit:** `feat(tripaction): Edit decides, charges, then writes`

---

### Task 7: StreamChat's search charge is deferred to the handler

Live from deploy. Nothing reads a flag. After this task alone the handler does not charge yet, so **Tasks 7 and 8 ship in one PR**; do not merge between them.

**Files:**
- Modify: `internal/domain/subscription/interceptor.go`
- Test: `internal/domain/subscription/interceptor_test.go`

**Interfaces:**
- Produces:
  ```go
  // ChargeSearch spends one daily request for a procedure whose handler decides
  // the price. Same errors and header as the interceptor. A no-op when the
  // context was not armed by the interceptor (unit tests, other transports).
  func ChargeSearch(ctx context.Context) error
  ```

**Rules:** `StreamChat` leaves `meteredProcedures` and joins a new `deferredProcedures` set. For those, `WrapStreamingHandler` consumes nothing and passes `next` a context armed with `i.consumeQuota`. Use a context key of its own: `WithQuotaConsumer` is MCP's, and `poi_service.go` reads it at its generation sites, so reusing it would charge a StreamChat turn twice.

**Steps:**

- [ ] **Failing test** `TestStreamChatIsDeferredNotMetered`: through `WrapStreamingHandler` with the StreamChat procedure, the quota service is not called before `next`; calling `ChargeSearch` on the context `next` receives calls it once; at the limit `ChargeSearch` returns `ResourceExhausted` with `free_daily_limit` (free) or `fair_use` (Pro).
- [ ] **Failing test** `TestUnaryChatIsStillMeteredUpFront`: `StartChat` and `ContinueChat` through `WrapUnary` are charged before `next`. `ChargeSearch(context.Background())` is nil. `subscription.ConsumeQuotaFromContext` on a StreamChat context is still a no-op.
- [ ] **Run:** `go test ./internal/domain/subscription/ -run 'Deferred|StillMetered' -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run** the package. Expected: PASS.
- [ ] **Commit:** `feat(subscription): defer StreamChat's search charge to the handler`

---

### Task 8: The handler decides the turn, then charges

Live from deploy. Nothing reads a flag.

**Files:**
- Modify: `internal/domain/chat/common/common.go` (`TripTurn`)
- Modify: `internal/domain/chat/service/chat_service.go` (the interface; the `tripActions` field becomes `tripEditor`)
- Modify: `internal/domain/chat/service/chat_trip_actions.go` (delete `proposeTripActions`, `TripActionProposer`, `SetTripActions`; add `RouteTripTurn`)
- Modify: `internal/domain/chat/service/chat_stream_session.go` (the `bound` block, lines 680 to 686)
- Modify: `internal/domain/chat/service/chat_hotel_compare.go` (`isHotelComparison`)
- Modify: `internal/domain/chat/handler/chat_handler.go`
- Modify: `cmd/api/dependencies.go` (`SetTripEditor` replaces `SetTripActions`)
- Modify (fakes): `internal/domain/chat/handler/chat_resume_test.go`, `internal/domain/chat/handler/stream_panic_test.go`, `internal/domain/chat/handler/chat_request_test.go`, `internal/domain/chat/service/chat_trip_actions_test.go`
- Test: `internal/domain/chat/service/chat_trip_actions_test.go`, `internal/domain/chat/handler/chat_metering_test.go` (create)

**Interfaces:**
- Consumes: `Service.Edit`, `EditRequest.RequestID` (Task 6), `LimitConnectError`, `ErrNoMeter` (Task 3), `ChargeSearch` (Task 7), `ChatContext.TripTurnRouted`, `SearchOnly`, `RequestID` (Task 2).
- Produces:
  ```go
  // common
  type TripTurn struct {
      Handled bool                    // answered as an edit: send Events, charge no search, claim no run
      Events  []locitypes.StreamEvent // in order; the last is terminal
      SessionTripID uuid.UUID         // set in Task 16, read in Task 18
  }

  // chat service; RouteTripTurn is added to LlmInteractiontService
  RouteTripTurn(cc common.ChatContext) (common.TripTurn, error)
  type TripEditor interface {
      Edit(ctx context.Context, req tripaction.EditRequest) (*tripaction.EditResult, error)
  }
  func (l *ServiceImpl) SetTripEditor(e TripEditor)
  // isHotelComparison is the guard compareHotels opens with, extracted whole:
  // hotelCompare set, HotelComparisonCapable, no resume token, not StopRun, links in the message.
  func (l *ServiceImpl) isHotelComparison(cc common.ChatContext) bool
  ```
  `SetTripActions`, `TripActionProposer` and `proposeTripActions` are deleted: after this task nothing reaches them, and two setters for one service is how a card turn would silently lose its cards. `bound` in `ProcessUnifiedChatMessageStream` becomes `cc.TripID != uuid.Nil && l.tripEditor != nil`; it still sets `SuppressTripSave` and still skips multi-city planning. The pipeline never proposes.

**`RouteTripTurn`, this task (the flag-free branch). Not handled when any of these holds, checked in this order:**
- no editor is set;
- `cc.ResumeToken != ""`;
- `cc.SearchOnly` (only new clients send it; "Search instead" must never be an edit);
- `isHotelComparison(cc)`;
- `cc.TripID == uuid.Nil`.

Otherwise call `Edit` with `AutoApply: false`, `EditMode: false`, `RequestID: cc.RequestID`, under `proposeTimeout` on `cc.Ctx`:
- `*LimitError` or `ErrNoMeter`: return it.
- Any other error or a timeout, or an empty result: not handled (today's "answer as usual"). `Edit` has already refunded.
- Proposals: `Handled`, with one `action_proposal` event per card and the `complete` event `proposeTripActions` sends today. A replay with no surviving cards is `Handled` with `complete` alone.

**Handler order in `StreamChat`:**
1. Build `cc` (unchanged).
2. Resume replay (unchanged). Returns without charging.
3. `turn, err := h.service.RouteTripTurn(cc)`. A `*LimitError` returns `LimitConnectError(err)`; `ErrNoMeter` returns Internal, so a missed wire is an outage, not free edits.
4. `turn.Handled`: map and send `turn.Events`, cancel `llmCtx`, return nil. No `Claim`, no tracker, no resume buffer, no goroutine; the cap interceptor releases the unclaimed reservation.
5. `subscription.ChargeSearch(ctx)`; return its error as it is.
6. Set `cc.TripTurnRouted = true`, then everything from `res.Claim()` on, unchanged.

**Fakes:** `chat_resume_test.go` and `stream_panic_test.go` embed `service.LlmInteractiontService` as a nil interface, so every `StreamChat` they drive would panic on the new method. Give each embedding fake a `RouteTripTurn` that returns `common.TripTurn{}, nil`. `fakeProposer` and `boundTurn` in the service tests move to a fake `TripEditor`.

**Steps:**

- [ ] **Failing test** `TestRouteTripTurnCards` (chat service): a bound turn whose editor returns two proposals is `Handled` with two `action_proposal` events then `complete`, and the editor saw `cc.RequestID`; an empty result, a generic error, a resume token, `SearchOnly` and an unbound turn are not handled; a `*LimitError` and `ErrNoMeter` come back as the error.
- [ ] **Failing test** `TestBoundHotelLinksStillCompare` (Review Focus 3): a bound message with a hotel link, on a capable client with `hotelCompare` set, is not handled and the editor is never called.
- [ ] **Failing test** `TestBoundTurnStillSuppressesTripSave`: with an editor set and `TripTurnRouted`, `ProcessUnifiedChatMessageStream` on a bound turn reaches `runCityFn` with `SuppressTripSave` true and never calls the editor.
- [ ] **Failing test** `TestStreamChatCharges` (handler, real Connect client through a test server with the subscription interceptor and a counting quota service): rows 1 to 6 of the charge matrix. Each asserts the search count, the editor's call count, and whether the pipeline ran. Row 2 (Review Focus 1) sends a `resume_token` and `session_id` the buffer does not hold and asserts exactly one search unit.
- [ ] **Failing test** `TestStreamChatCapsAreIndependent` (Review Focus 2):
  - search quota exhausted, bound turn that yields cards: the cards arrive and no search unit is asked for;
  - editor returns `*LimitError{UnitEdit, Limit: 20}`: the client gets `ResourceExhausted`, header `edit_daily_limit`, `err.Message()` equal to the exact edit copy, zero events, zero search units, and the run store shows the reservation released, not claimed;
  - both exhausted, bound turn that asks for a change: `edit_daily_limit` (never `free_daily_limit`), and the search quota was not asked;
  - edit meter exhausted but the bound message yields no change (editor returns empty): the pipeline answers and exactly one search unit is spent;
  - search quota exhausted on an unbound turn: `ResourceExhausted` with `free_daily_limit`, zero events, reservation released.
- [ ] **Failing test** `TestBoundSearchInsteadIsASearch`: a bound turn with `intent = SEARCH` never calls the editor, runs the pipeline and costs one search.
- [ ] **Failing test** `TestCardTurnWritesNoSearchRecord`: a handled turn never calls `ProcessUnifiedChatMessageStream` on the fake service, claims no run and appends nothing to the resume buffer.
- [ ] **Run:** `go test ./internal/domain/chat/... -run 'RouteTripTurn|BoundHotelLinks|BoundTurnStill|StreamChatCharges|CapsAreIndependent|BoundSearchInstead|CardTurnWrites' -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run** these, then the whole `chat` tree: every existing StreamChat, resume, panic and trip-action test passes. Expected: PASS.
- [ ] **Commit:** `feat(chat): meter StreamChat after the turn is decided; a card turn costs an edit, not a search`

---

### Task 9: One-version batch apply

**Files:**
- Modify: `internal/domain/trip/stop_edits.go`
- Modify: `internal/domain/tripaction/service.go` (`Plans` interface gains `EditStops`)
- Modify (fakes): `internal/domain/tripaction/service_test.go` (`fakePlans`), `internal/domain/tripaction/members_test.go`, and any other `Plans` fake `go vet ./internal/domain/tripaction/` names
- Test: `internal/domain/trip/stop_edits_test.go`, `internal/domain/trip/edit_stops_integration_test.go` (create)

**Interfaces:**
- Consumes: the private `addStop`, `removeStop`, `replaceStop`, `moveStop`; `editDays`.
- Produces:
  ```go
  type StopOpKind int
  const ( StopAdd StopOpKind = iota + 1; StopRemove; StopReplace; StopMove )
  type StopOp struct {
      Kind    StopOpKind
      DayID   uuid.UUID // StopAdd
      StopID  uuid.UUID // StopRemove, StopReplace, StopMove
      Stop    TripStop  // StopAdd, StopReplace
      ToDayID uuid.UUID // StopMove
      ToIndex int
  }
  type EditMeta struct { Source, Summary string; ActorID uuid.UUID }
  // EditStops applies ops in order as one version and one snapshot, or none of them.
  func (s *Service) EditStops(ctx context.Context, userID, tripID uuid.UUID, baseVersion int64, meta EditMeta, ops []StopOp) (*Trip, error)
  ```
  `meta` becomes the trip's `ChangeSource`, `ChangeSummary` and `ActorID` (a `*uuid.UUID` on `Trip`) for that save. Phase 3 callers pass `Source: "ai_edit"`.

**Steps:**

- [ ] **Failing unit test** `TestEditStopsIsAllOrNothing`: three ops where the third names a missing stop return `ErrStopNotFound` and `memTrips.SaveTrip` is never called. An empty `ops` is `ErrInvalidEdit`.
- [ ] **Failing integration test** `TestEditStopsOneVersionOneSnapshot`: three adds on a version-1 trip leave it at version 2 with exactly one new `trip_snapshots` row whose `source` is `ai_edit`, whose `summary` is the one passed, and whose `actor_id` is the user. A stale `baseVersion` is `ErrVersionConflict` and writes nothing.
- [ ] **Failing integration test** `TestUndoRestoresThePriorStops`: after the batch (which includes a remove and a move), `Handler.RestoreTripVersion(version = 1, base_version = 2)` brings back the version-1 stops under the ids they had, at version 3. A second edit in between makes the same call `FailedPrecondition`.
- [ ] **Failing integration test** `TestAIEditKeepsADraft`: the batch on a trip with `saved_at` null sets `saved_at` (auto-keep).
- [ ] **Run:** `go test -tags=integration -p 1 -count=1 ./internal/domain/trip/ -run 'TestEditStops|TestUndoRestores|TestAIEditKeeps'`. Expected: FAIL (undefined: `EditStops`).
- [ ] **Implement** on top of `editDays`, and give every `Plans` fake an `EditStops`.
- [ ] **Run,** then `go test ./internal/domain/tripaction/ -count=1`. Expected: PASS, and the tripaction package compiles.
- [ ] **Commit:** `feat(trip): EditStops applies a batch of stop edits as one version`

---

### Task 10: A place lookup that never generates

**Files:**
- Modify: `internal/domain/poi/poi_search.go`
- Modify: `internal/domain/poi/poi_service.go` (the service interface)
- Test: `internal/domain/poi/poi_search_test.go`, `internal/domain/poi/poi_lexical_integration_test.go`

**Interfaces:**
- Consumes: `cityRepo.FindCityByNameAndCountry`, `poiRepository.SearchPOIsLexical`, `SearchPOIsSemanticByCity`.
- Produces:
  ```go
  // FindPOIsInCity is SearchPOIsByQueryAndCity without the fallback: stored
  // places only. An unknown city or no match is an empty result, nil error.
  func (s *ServiceImpl) FindPOIsInCity(ctx context.Context, query, cityName string) ([]locitypes.POIDetailedInfo, error)
  ```
  Both methods share one unexported `searchStored(ctx, query, cityName) (pois []locitypes.POIDetailedInfo, cityFound bool)`; `SearchPOIsByQueryAndCity` keeps its result for every input.

**Steps:**

- [ ] **Failing unit test** `TestFindPOIsInCityNeverGenerates`: with an LLM client and repository that fail the test when `generatePOIsWithLLM` or `persistGeneratedPOIs` is reached, an unknown city, a known city with no match, and a semantic-lane error each return an empty slice and nil.
- [ ] **Failing unit test** `TestFindPOIsInCityLexicalThenSemantic`: a lexical hit that names the query returns without the semantic lane being called; otherwise semantic results win, and lexical results are used when semantic is empty.
- [ ] **Failing integration test** `TestFindUnknownPlaceInsertsNothing`: `SELECT COUNT(*) FROM pois` is the same before and after looking up a made-up name in a seeded city.
- [ ] **Run:** `go test ./internal/domain/poi/ -run TestFindPOIsInCity -count=1` and `go test -tags=integration -p 1 -count=1 ./internal/domain/poi/ -run TestFindUnknownPlace`. Expected: FAIL (undefined).
- [ ] **Implement** by extracting `searchStored`; add the method to the service interface.
- [ ] **Run** both commands, plus the existing `SearchPOIsByQueryAndCity` tests. Expected: PASS.
- [ ] **Commit:** `feat(poi): FindPOIsInCity looks a place up without generating one`

---

### Task 11: Extraction in edit mode

**Files:**
- Modify: `internal/domain/tripaction/extract.go`, `action.go`
- Test: `internal/domain/tripaction/extract_test.go`, `action_test.go`

**Interfaces:**
- Produces:
  - `Snapshot.EditMode bool`.
  - `Action.Named bool` (`json:"named,omitempty"`): the message named a specific place, not a kind of place.
  - `const maxEditActions = 8`.
  - `func normalizeStopEditIn(a Action, days int, editMode bool) (Action, error)`. `normalizeStopEdit(a, days)` keeps its signature and calls it with `false`, so the `ProposeEdit` RPC and Telegram are untouched.
  - `Extract`'s signature is unchanged.

**Edit mode differs from the default in exactly these ways:**
- The stop kinds are always in the prompt. A trip with no stops lists its days as empty.
- `add_stop` may omit `day`; `Day == 0` passes `normalizeStopEditIn` in edit mode and means "the server chooses". A given day must still be in range.
- `add_stop` and `replace_stop` carry `"named": true|false`.
- On a multi-city trip `add_stop` may carry `"city"`, vetted with `pickCity`.
- The cap is `maxEditActions`.
- The prompt has an example with several adds and no day: "add the Belém Tower and Pastéis de Belém".

**Steps:**

- [ ] **Failing test** `TestDefaultPromptUnchanged` (Review Focus 3): capture the prompt the `scripted` generator receives for a fixed message and snapshot with `EditMode` false, and compare it with a golden string copied from today's output **before** changing `extract.go`. Add it first and see it pass, then keep it passing.
- [ ] **Failing test** `TestEditModeAllowsADaylessAdd`: `{"kind":"add_stop","place":"Belém Tower","named":true}` survives vetting in edit mode with `Day == 0` and `Named`; the same reply in default mode is dropped; `normalizeStopEdit` (two arguments) still refuses `Day == 0`.
- [ ] **Failing test** `TestEditModeTakesEightActions`: ten valid actions give eight in edit mode and four in default mode.
- [ ] **Failing test** `TestEditModeOffersStopKindsOnAnEmptyTrip`: with `Itinerary == ""`, the edit-mode prompt contains `add_stop` and the default prompt does not.
- [ ] **Failing test** `TestEditModeStillRefusesOtherCity`: `other_city: "Rome"` on a Lisbon trip returns no actions in both modes.
- [ ] **Run:** `go test ./internal/domain/tripaction/ -run 'TestDefaultPrompt|TestEditMode' -count=1`. Expected: `TestDefaultPromptUnchanged` PASS, the rest FAIL.
- [ ] **Implement.** Build the edit-mode prompt from its own constant; do not thread conditionals through `extractPrompt`.
- [ ] **Run** the package. Expected: PASS.
- [ ] **Commit:** `feat(tripaction): edit-mode extraction with day-less adds and a named flag`

---

### Task 12: Auto-apply: lookup, placement, one write

**Files:**
- Create: `internal/domain/tripaction/edit_apply.go`, `internal/domain/tripaction/fold.go`
- Modify: `internal/domain/tripaction/edit.go`, `service.go` (`Deps.Finder`)
- Modify: `cmd/api/dependencies.go` (`Finder: d.POISvc`)
- Test: `internal/domain/tripaction/edit_apply_test.go`, `internal/domain/tripaction/fold_test.go`

**Interfaces:**
- Consumes: `Plans.EditStops` (Task 9), `FindPOIsInCity` (Task 10), `Snapshot.EditMode`, `Action.Named` (Task 11), `Edit`'s order and `EditResult.Skipped` (Task 6).
- Produces:
  ```go
  type Finder interface {
      FindPOIsInCity(ctx context.Context, query, cityName string) ([]locitypes.POIDetailedInfo, error)
  }
  // FoldName is the one way two place names are compared: lower-cased,
  // accents removed, a leading "the " dropped, inner spaces collapsed.
  func FoldName(s string) string
  // pickNamed is pickSpot for a named place: exact, then contains, never "first".
  func pickNamed(query string, names []string) int
  // placeDay is the day a day-less add goes on.
  func placeDay(t *trip.Trip, city string, pending map[uuid.UUID]int) *trip.TripDay
  ```
  `Deps.Finder Finder`.

**Rules:**
- **Lookup** (`EditMode` only; otherwise `Spots`, as today): lookups run in parallel under `errgroup` with a limit of 4, each bounded by 3 seconds. Names are compared through `FoldName`. `Named` uses `pickNamed`; otherwise `pickSpot`.
- **Placement:** fewest stops wins, counting adds already assigned in this batch; ties go to the lower day number. On a multi-city trip only days of the place's city are candidates, and with no city named each trip city is searched in trip order and the first hit wins.
- **Already on the trip** (same POI id, or same `FoldName`): not added, listed in `Skipped`, named in `Summary`.
- **What auto-applies:** the four stop edits, for the trip's owner, when `AutoApply`. `set_dates`, `regenerate_days`, hotels and flights are stored as cards (owner decision 2). For a co-planner everything is a suggestion and `AwaitsOwner` is true.
- **Order** (steps 1 to 6 are Task 6's): claim → extract → spend → resolve → `EditStops` once, with `EditMeta{Source: "ai_edit", Summary, ActorID: userID}` → store the cards → `Finish` with versions and proposal ids.
- **After `EditStops` succeeds the write stands.** A card-store error is logged, the cards that did store are returned, and `Finish` still runs. `Release` and `Refund` happen only when nothing was written.
- **Ids:** `AddedStopIDs` are stops in the saved trip that were not in the loaded one and came from an add. `ChangedStopIDs` are moved stops and the new ids of replacements.

**Steps:**

- [ ] **Failing test** `TestFoldName`: "The Belém Tower", "belem  tower" and "BELÉM TOWER" fold to the same string; "Belém" and "Belém Tower" do not.
- [ ] **Failing test** `TestThreeAddsAreOneWrite`: the generator returns three named day-less adds; the fake `Plans` saw one `EditStops` with three `StopAdd` ops and `Source "ai_edit"`, no `AddStop` call, one `Spend`; the result has three `AddedStopIDs`, `AppliedVersion == PriorVersion + 1`, and no proposals.
- [ ] **Failing test** `TestDaylessAddsSpreadOverTheLightestDays`: days holding 3, 1 and 1 stops, three adds: they land on day 2, day 3, then day 2.
- [ ] **Failing test** `TestNamedPlaceNeedsItsName`: asked for "Time Out Market" by name, the finder returns only "Mercado da Ribeira Food Hall"; nothing is applied for it and the legacy `Spots` was never called. "Belem Tower" matches a stored "Belém Tower"; "the Belém Tower" does too. An unnamed "a rooftop bar" takes the finder's first result.
- [ ] **Failing test** `TestPlaceAlreadyOnTheTripIsSkipped`: adding a place whose POI id is on the trip applies nothing for it, lists it in `Skipped` and names it in `Summary`. A turn where **every** place is skipped is not `Empty()`, keeps its unit, writes nothing, and has `PriorVersion == AppliedVersion`.
- [ ] **Failing test** `TestReplanAndHotelsStayCards`: a message yielding one add, one `regenerate_days` and one `set_dates` applies the add and returns two proposals; one `Spend`.
- [ ] **Failing test** `TestCardStoreFailureAfterTheWriteStands`: `EditStops` succeeds and `Store.Create` then fails; `Edit` returns the result with the applied versions and no error, `Finish` was called, and neither `Release` nor `Refund` was.
- [ ] **Failing test** `TestAutoApplyReplaysRepeatedRequest` (Review Focus 4): two `Edit` calls with the same `RequestID`; the second is `Replayed` with the first run's versions and the trip as it is now; `EditStops` ran once and `Spend` once.
- [ ] **Run:** `go test ./internal/domain/tripaction/ -run 'TestFoldName|TestThreeAdds|TestDayless|TestNamedPlace|TestPlaceAlready|TestReplanAndHotels|TestCardStoreFailure|TestAutoApplyReplays' -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run** the package. Expected: PASS, including all Task 6 tests.
- [ ] **Commit:** `feat(tripaction): auto-apply stop edits as one version`

---

### Task 13: Auto-apply: unresolved places, conflicts, the cap

**Files:**
- Modify: `internal/domain/tripaction/edit.go`, `edit_apply.go`
- Test: `internal/domain/tripaction/edit_apply_test.go`

**Interfaces:**
- Consumes: everything Task 12 produces. Produces no new names; it fills `EditResult.Unresolved`.

**Rules:**
- **Unresolved** (`EditMode` only): a place the finder cannot match, a stop the message names that is not on the trip, or an add on a trip with no days. Each is listed with its query, city and day (0 when none was named). In default mode these are dropped silently, as today.
- **Charge:** the unit is kept when anything was applied, carded, skipped or unresolved. A turn where every place is unresolved is answered as an edit and costs the unit.
- **Version conflict:** reload the trip, resolve again against it, retry `EditStops` once. A second conflict is returned, with `Release` and `Refund`.
- **Timeout or any error before a write:** `Release`, and `Refund` when the unit was spent. `Edit` returns the error; the caller decides what to send.

**Steps:**

- [ ] **Failing test** `TestUnresolvedOnlyIsStillAnEditReply`: every place unresolved gives a non-empty result with `PriorVersion == AppliedVersion`, `Trip == nil`, each query in `Unresolved` with its city, one `Spend`, no `Refund`, zero writes.
- [ ] **Failing test** `TestMixedResolvedAndUnresolved`: two of three adds resolve; one `EditStops` with two ops, one entry in `Unresolved`.
- [ ] **Failing test** `TestAddOnATripWithNoDaysIsUnresolved`.
- [ ] **Failing test** `TestEditRetriesOnceOnConflict`: `EditStops` returns `ErrVersionConflict` then succeeds; the second call carries the reloaded version. Two conflicts return the error, and `Release` and `Refund` are each called once.
- [ ] **Failing test** `TestEditTimeoutRefunds`: the finder blocks past the context deadline; `Edit` returns the context error, the meter's net count is 0, the claim is released and nothing was written.
- [ ] **Failing test** `TestAutoApplyAtTheCapWritesNothing`: the meter refuses; the finder is never called, no `EditStops`, no cards, the claim is released.
- [ ] **Run:** `go test ./internal/domain/tripaction/ -run 'TestUnresolvedOnly|TestMixedResolved|TestAddOnATrip|TestEditRetries|TestEditTimeout|TestAutoApplyAtTheCap' -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run** the package. Expected: PASS.
- [ ] **Commit:** `feat(tripaction): report unresolved places and retry an edit once on conflict`

---

### Task 14: Deterministic routing

**Files:**
- Create: `internal/domain/tripaction/route.go`
- Modify: `internal/domain/trip/repository.go` (`ListTripSummaries`, on the exported `Repository` interface and on `*repository`)
- Modify (fakes): `memTrips` and every other `trip.Repository` fake the compiler names
- Modify: `internal/domain/tripaction/service.go` (`Deps.Owned`, `Deps.SessionTrips`)
- Modify: `cmd/api/dependencies.go` (`Owned: d.TripRepo`, `SessionTrips: trip.NewSessionTrips(d.DB.Pool, d.Logger)`)
- Test: `internal/domain/tripaction/route_test.go`, `internal/domain/trip/kept_integration_test.go` (append)

**Interfaces:**
- Consumes: `trip.SessionTrips.LatestForSession`, `FoldName` (Task 12).
- Produces:
  ```go
  // trip. (trip.TripRef already exists with another shape; do not reuse the name.)
  type TripSummary struct { ID uuid.UUID; Title, CityName string; Days int; SavedAt *time.Time; UpdatedAt time.Time }
  // ListTripSummaries is the caller's own live trips, newest first by COALESCE(saved_at, updated_at), at most limit.
  ListTripSummaries(ctx context.Context, userID uuid.UUID, limit int) ([]TripSummary, error)

  // tripaction
  type Owned interface {
      ListTripSummaries(ctx context.Context, userID uuid.UUID, limit int) ([]trip.TripSummary, error)
  }
  type RouteKind int
  const ( RouteSearch RouteKind = iota; RouteEdit; RoutePick )
  type RouteInput struct {
      UserID, TripID, SessionID uuid.UUID
      Message          string
      SessionFollowUps bool
  }
  type Route struct {
      Kind        RouteKind
      TripID      uuid.UUID          // RouteEdit
      Candidates  []trip.TripSummary // RoutePick, at most 5
      FromSession bool               // the target is the session's own trip
  }
  // Route never calls a model.
  func (s *Service) Route(ctx context.Context, in RouteInput) (Route, error)
  ```
  `Deps.Owned Owned`, `Deps.SessionTrips trip.SessionTrips`. With either nil, `Route` answers `RouteEdit` for a set `TripID` and `RouteSearch` otherwise.

**Decision order:**
1. `TripID` set → `RouteEdit` on it. This is the only way to reach a trip the caller does not own.
2. The message has an edit verb **and** a trip reference, and the caller owns at least one trip → resolve among owned trips:
   - "latest saved" / "last saved" → the newest `SavedAt`; none kept → `RoutePick` over all owned.
   - a title or city of an owned trip appears in the message → that trip if exactly one matches, else `RoutePick` over the matches.
   - a bare "my/the itinerary|trip|plan" → the only kept trip if there is exactly one, else `RoutePick` over kept trips (all owned when none is kept).
3. `SessionFollowUps` and `LatestForSession` finds an owned trip → `RouteEdit`, `FromSession` true.
4. Otherwise `RouteSearch`.

Edit verbs, whole words, English only: add, remove, drop, swap, replace, move, put, include. A trip reference is "my|the … itinerary|trip|plan", "latest|last saved", or an owned trip's title or city. Matching goes through `FoldName`. `ListTripSummaries` is read only when step 2's verb test passes.

**Steps:**

- [ ] **Failing table test** `TestRoute`, at least these rows:

  | Message | Setup | Expect |
  |---|---|---|
  | "add the Belém tower and Pastéis de Belém to my latest saved itinerary" | two kept trips | `RouteEdit`, the newer `SavedAt` |
  | "plan a trip to Rome" | owns trips | `RouteSearch` |
  | "add more museums" | owns no trip | `RouteSearch` |
  | "add more museums" | owns trips, no session trip | `RouteSearch` (no trip reference) |
  | "add a museum to my Lisbon trip" | one Lisbon, one Porto | `RouteEdit`, Lisbon |
  | "add a museum to my Lisbon trip" | two Lisbon trips | `RoutePick`, both, newest first |
  | "remove the castle from my itinerary" | exactly one kept | `RouteEdit` |
  | "remove the castle from my itinerary" | seven kept | `RoutePick`, five candidates |
  | "what's the weather" | `TripID` set | `RouteEdit`, that trip |
  | "make it more relaxed" | session trip, `SessionFollowUps` on | `RouteEdit`, `FromSession` |
  | "make it more relaxed" | session trip, `SessionFollowUps` off | `RouteSearch` |
  | "add X to my latest saved itinerary" | session trip and a newer kept trip | `RouteEdit`, the kept trip, `FromSession` false |
  | "Plan my trip to Rome" | owns a Rome trip | `RouteSearch` (no edit verb) |
  | "put together a 3-day Lisbon trip" | owns a Lisbon trip | `RouteEdit`, Lisbon. A known false positive, by the spec's rule: extraction finds no change and the turn falls through to a search (Task 16). |

- [ ] **Failing test** `TestRouteDoesNotListTripsWithoutAVerb`: the `Owned` fake fails the test if called for "plan a trip to Rome".
- [ ] **Failing integration test** `TestListTripSummariesSkipsDeletedAndOthers`: a soft-deleted trip, another user's trip and a trip the caller is only a member of are all absent; the order and the day counts are right.
- [ ] **Run:** `go test ./internal/domain/tripaction/ -run TestRoute -count=1` and `go test -tags=integration -p 1 -count=1 ./internal/domain/trip/ -run TestListTripSummaries`. Expected: FAIL (undefined).
- [ ] **Implement** and wire the two deps.
- [ ] **Run** both commands, then `go build ./...`. Expected: PASS.
- [ ] **Commit:** `feat(tripaction): deterministic routing of edit turns to a trip`

---

### Task 15: `trip_edit` and `trip_pick` on the wire

**Files:**
- Modify: `internal/types/chat_session.go` (beside `EventTypeActionProposal`)
- Modify: `internal/domain/tripaction/proto.go`
- Modify: `internal/domain/chat/handler/chat_handler.go` (`mapEventToProto`, the event-type switch)
- Test: `internal/domain/tripaction/proto_test.go`, `internal/domain/chat/handler/chat_trip_events_test.go` (create)

**Interfaces:**
- Consumes: `EditResult` (Task 6), `trip.TripSummary` (Task 14), `chatv1.TripEditPayload`, `TripPickPayload`, `TripCandidate`, `UnresolvedPlace` (Task 1).
- Produces:
  ```go
  // locitypes
  const ( EventTypeTripEdit = "trip_edit"; EventTypeTripPick = "trip_pick" )
  // event Data: *tripaction.EditResult for trip_edit, []trip.TripSummary for trip_pick

  // tripaction
  func EditToProto(r *EditResult, viewer uuid.UUID) *chatv1.TripEditPayload // trip set only when viewer owns it
  func PicksToProto(c []trip.TripSummary) *chatv1.TripPickPayload           // at most 5
  ```

**Steps:**

- [ ] **Failing test** `TestEditToProto`: versions, stop ids, summary, unresolved places (query, city, day) and `awaits_owner` map across; `trip` is set for the owner and unset for another viewer; a nil-trip result still carries `trip_id`.
- [ ] **Failing test** `TestPicksToProto`: seven summaries give five candidates in order, with `day_count`, `saved_at` unset for a draft, and `updated_at`.
- [ ] **Failing test** `TestMapTripEvents` (handler): a `trip_edit` event maps to `STREAM_EVENT_TYPE_TRIP_EDIT` with the `trip_edit` payload and the event's message; a `trip_pick` event maps to `STREAM_EVENT_TYPE_TRIP_PICK`; undecodable data is an error, as it is for `action_proposal`.
- [ ] **Run:** `go test ./internal/domain/tripaction/ ./internal/domain/chat/handler/ -run 'EditToProto|PicksToProto|MapTripEvents' -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run.** Expected: PASS.
- [ ] **Commit:** `feat(chat): map trip_edit and trip_pick events to proto`

---

### Task 16: Routed turns in StreamChat

**Files:**
- Modify: `internal/domain/chat/service/chat_trip_actions.go`
- Modify: `cmd/api/dependencies.go`
- Test: `internal/domain/chat/service/chat_trip_route_test.go` (create), `internal/domain/chat/handler/chat_metering_test.go`

**Interfaces:**
- Consumes: `Route` (Task 14), `Edit` with `EditMode` / `AutoApply` (Tasks 12, 13), the event types (Task 15), `ChatContext.TripEditCapable`, `SearchOnly`, `RequestID` (Task 2), `RouteTripTurn`'s card branch (Task 8).
- Produces:
  ```go
  type TripEditConfig struct { Routing, AutoApply, SessionFollowUps bool }
  func (l *ServiceImpl) SetTripEdit(cfg TripEditConfig)
  type TripRouter interface { Route(ctx context.Context, in tripaction.RouteInput) (tripaction.Route, error) }
  func (l *ServiceImpl) SetTripRouter(r TripRouter)
  var routeTimeout = 8 * time.Second // extraction on a routed turn with no trip_id
  ```

**`RouteTripTurn`, complete:**
- Task 8's early exits stay first and unchanged (no editor, resume token, `SearchOnly`, hotel links).
- **Gate** = `cfg.Routing && cc.TripEditCapable` and a router is set.
  - **Gate closed:** Task 8's branch, unchanged, including its fall-through on a timeout. This is every current client and every flags-off deploy.
  - **Gate open:** `Route` with `SessionFollowUps: cfg.SessionFollowUps`.
    - `RouteSearch`: not handled.
    - `RoutePick`: `Handled`; one `trip_pick` event, then `complete`. No unit of any kind.
    - `RouteEdit`: `Edit` with `EditMode: true`, `AutoApply: cfg.AutoApply`, `RequestID: cc.RequestID`, the routed trip id; timeout `proposeTimeout` when `cc.TripID` was set, else `routeTimeout`.
- **After `Edit` on a gate-open turn:**
  - `*LimitError` or `ErrNoMeter`: returned.
  - Empty result (no change asked, or another city): not handled. When the route was `FromSession`, set `TripTurn.SessionTripID`.
  - Any other error or a timeout, **whether or not the turn carried `trip_id`**: `Handled` with one `trip_edit` event, then `complete`. Its payload has the trip id, equal versions and an empty summary; the event's message is "I couldn't work that change out. Nothing was changed." `Edit` has already refunded, so the turn costs nothing, and the client's "Search instead" re-sends with `intent = SEARCH`.
  - Otherwise `Handled`: a `trip_edit` event when anything was written, skipped or unresolved, then one `action_proposal` per card, then `complete`.

**Steps:**

- [ ] **Failing table test** `TestRouteTripTurnGate`: with routing on, a turn lacking the capability, a turn with `SearchOnly` and a turn with a resume token never call the router; with routing off, a capable turn never calls it either and a bound turn still takes Task 8's card branch with `EditMode` false.
- [ ] **Failing test** `TestRoutedEditTurn`: the router returns `RouteEdit`; the editor is called with `EditMode`, the configured `AutoApply` and the request id; the events are `trip_edit`, then `complete`.
- [ ] **Failing test** `TestRoutedPickTurn`: `RoutePick` gives one `trip_pick` event with the candidates and never calls the editor.
- [ ] **Failing test** `TestRoutedTimeoutIsAnEmptyEditReply`: with the timeouts shortened and an editor that blocks, a gate-open turn is `Handled` with a `trip_edit` whose versions are equal and whose message is the sentence above, both with and without `trip_id`. The same blocked editor on a gate-closed bound turn is not handled.
- [ ] **Failing test** `TestRoutedZeroActionsFallsThrough`: an empty result is not handled; with `FromSession` it carries `SessionTripID`.
- [ ] **Failing handler test** `TestStreamChatCharges`, rows 7 and 8 of the matrix, plus: a routed edit turn sends `STREAM_EVENT_TYPE_TRIP_EDIT`, charges no search, and leaves the reservation unclaimed.
- [ ] **Failing handler test** `TestSearchInsteadIsASearch`: the same unbound message with `intent = SEARCH` runs the pipeline and costs one search.
- [ ] **Failing integration test** `TestEditTurnsAreNotSearches` (handler package, real chat repository): after a card turn, a `trip_edit` turn and a `trip_pick` turn through `StreamChat`, the user's `llm_interactions` and `chat_sessions` row counts are what they were before.
- [ ] **Run:** `go test ./internal/domain/chat/... -run 'RouteTripTurnGate|RoutedEdit|RoutedPick|RoutedTimeout|RoutedZero|StreamChatCharges|SearchInstead' -count=1` and `go test -tags=integration -p 1 -count=1 ./internal/domain/chat/handler/ -run TestEditTurnsAreNotSearches`. Expected: FAIL.
- [ ] **Implement,** and wire `SetTripRouter(tripActions)` and `SetTripEdit(TripEditConfig{Routing: envFlag("TRIP_EDIT_ROUTING_ENABLED", false), AutoApply: envFlag("TRIP_EDIT_AUTO_APPLY_ENABLED", false), SessionFollowUps: envFlag("SESSION_FOLLOWUP_EDITS_ENABLED", false)})`.
- [ ] **Run** the `chat` tree and the integration test. Expected: PASS.
- [ ] **Commit:** `feat(chat): route capable clients' edit turns to trip_edit and trip_pick`

---

### Task 17: The "Replace your plan with this" card

**Files:**
- Modify: `internal/domain/tripaction/action.go`, `extract.go` (`vetActions`), `service.go`, `proto.go`, `members.go` (`Service.List`)
- Test: `internal/domain/tripaction/replace_plan_test.go` (create)

**Interfaces:**
- Consumes: `Plans.ReplaceDays`, `chatv1.ReplacePlanAction` (Task 1).
- Produces:
  ```go
  const KindReplacePlan Kind = "replace_plan" // server-made only; normalize refuses it, as it does choose_stay
  // Action gains: PlanDays []trip.TripDay `json:"plan_days,omitempty"`
  // ProposePlanReplace offers "Replace your plan with this" for days already
  // generated. It dismisses any pending replace_plan on the trip first.
  func (s *Service) ProposePlanReplace(ctx context.Context, userID, tripID, sessionID uuid.UUID, days []trip.TripDay) (*Proposal, error)
  ```
  `ToProto` maps the kind to `ReplacePlanAction{day_count, stop_count}`; the days stay on the server.

**Rules:**
- `PlanDays` is server data on a struct the model's output decodes into. `vetActions` clears it on **every** action it is given, as `normalizeStopEdit` clears the ids. Only `ProposePlanReplace` sets it.
- Confirming calls `Plans.ReplaceDays` and is free: the generation was the search the turn paid for.
- **The card exists only in the stream it was offered in.** `Service.List` (the `ListTripProposals` RPC and the co-planner board) leaves `replace_plan` proposals out, so a client without the capability never receives the new action kind. Telegram and Ask Loci only ever apply ids of cards they showed, so they cannot reach it. It expires after 24 hours like any owner card.
- The owner only. For a co-planner `ProposePlanReplace` returns nil, nil.

**Steps:**

- [ ] **Failing test** `TestReplacePlanIsServerMadeOnly`: `vetActions` drops an extracted `replace_plan`; an extracted `add_stop` carrying `plan_days` comes out with `PlanDays` nil; `ProposeActions` with a `replace_plan` stores nothing.
- [ ] **Failing test** `TestProposePlanReplaceSupersedes`: a second call leaves exactly one pending `replace_plan` on the trip; `Apply` on it calls `ReplaceDays` with the stored days and spends no unit.
- [ ] **Failing test** `TestReplacePlanIsNotListed`: with a pending `replace_plan` and a pending `add_stop` on a trip, `Service.List` returns only the `add_stop`, for the owner and for a co-planner.
- [ ] **Failing test** `TestReplacePlanToProto`: `day_count` and `stop_count` are set and no stop names appear in the message.
- [ ] **Run:** `go test ./internal/domain/tripaction/ -run 'ReplacePlan|ProposePlanReplace' -count=1`. Expected: FAIL.
- [ ] **Implement.**
- [ ] **Run** the package. Expected: PASS.
- [ ] **Commit:** `feat(tripaction): replace_plan card for an already generated plan`

---

### Task 18: Session follow-ups

**Files:**
- Modify: `internal/domain/chat/common/common.go` (`ChatContext.FollowUpTripID`)
- Modify: `internal/domain/chat/service/chat_process_stream.go` (the block at about line 808), `chat_session_trip.go`, `chat_service.go` (a setter)
- Modify: `internal/domain/chat/handler/chat_handler.go` (copy `turn.SessionTripID` into `cc.FollowUpTripID`)
- Modify: `cmd/api/dependencies.go`
- Test: `internal/domain/chat/service/chat_session_trip_test.go`

**Interfaces:**
- Consumes: `TripTurn.SessionTripID` (Task 16), `ProposePlanReplace` (Task 17), `buildTripFromCityResponse`, the trip repository.
- Produces:
  ```go
  // common.ChatContext
  FollowUpTripID uuid.UUID // the session's trip this generation should refresh

  // chat service
  type PlanReplacer interface {
      ProposePlanReplace(ctx context.Context, userID, tripID, sessionID uuid.UUID, days []trip.TripDay) (*tripaction.Proposal, error)
  }
  func (l *ServiceImpl) SetPlanReplacer(r PlanReplacer)
  ```

**Rules:**
- `cc.FollowUpTripID` is only ever set by a gate-open turn with `SESSION_FOLLOWUP_EDITS_ENABLED` (Task 16). When it is unset, `sessionTripToKeep` and the save block behave exactly as today.
- The follow-up went through the edit path first. This task is what happens when it found no change and regenerated.
- After generation, when `cc.FollowUpTripID` is set and the generated plan is for the same city:
  - **The trip is a draft** (`SavedAt == nil`; any user or AI edit would have kept it): replace its days through the trip repository with `ChangeSource = "chat"`, so it stays a draft. No card.
  - **The trip is kept:** leave it alone and send one `action_proposal` for `replace_plan` before `complete`.
- A different city saves its own trip, as today.

**Steps:**

- [ ] **Failing test** `TestFollowUpReplacesADraft`: with `FollowUpTripID` naming a draft, the regeneration saves the new days on the same trip id with source `chat`, the trip is still a draft, no second trip exists, and no proposal is sent.
- [ ] **Failing test** `TestFollowUpOffersToReplaceAKeptTrip`: with a kept trip, the trip is unchanged and the stream carries one `replace_plan` proposal before `complete`.
- [ ] **Failing test** `TestFollowUpOtherCitySavesItsOwnTrip`: a Warsaw plan in a Lisbon session leaves the Lisbon trip alone and saves a new one.
- [ ] **Failing test** `TestFollowUpUnsetIsToday`: with `FollowUpTripID` unset, the existing `sessionTripToKeep` tests pass unchanged and the replacer is never called.
- [ ] **Run:** `go test ./internal/domain/chat/service/ -run TestFollowUp -count=1`. Expected: FAIL.
- [ ] **Implement,** and wire `chatImpl.SetPlanReplacer(tripActions)`.
- [ ] **Run** the `chat` tree. Expected: PASS.
- [ ] **Commit:** `feat(chat): a session follow-up refreshes its draft or offers to replace the kept plan`

---

### Task 19: Recents shows an edited trip

**Files:**
- Modify: `internal/types/chat.go` (`ActivityKindTripEdit`, `ActivityFeedFilter.IncludeTripEdits`)
- Modify: `internal/domain/recents/recents_repository.go` (`activityFeedQuery`)
- Modify: `internal/domain/recents/activity_mapping.go`, `handler.go`
- Test: `internal/domain/recents/activity_mapping_test.go`, `activity_feed_integration_test.go`

**Interfaces:**
- Consumes: `trip_snapshots.source = 'ai_edit'` (Tasks 9, 12); `recentsv1.RecentInteraction.TripId`, `INTERACTION_TYPE_EDIT_TRIP`, `GetInteractionHistoryRequest.IncludeTripEdits` (Task 1).
- Produces: a feed entry of kind `trip_edit`:

  | Field | Value |
  |---|---|
  | `id`, `entity_id`, `trip_id` | the trip id |
  | `interaction_type` | `INTERACTION_TYPE_EDIT_TRIP` |
  | `entity_type`, `metadata["kind"]` | `trip_edit` |
  | `description` | `"Edited " + trip title`, e.g. "Edited Lisbon · 3 days" |
  | `city_name` | the trip's city |
  | `created_at` | the newest `ai_edit` snapshot's `created_at` |

**Rules:**
- One row per trip: its most recent auto-applied edit. A confirmed card (source `save`) is not an entry.
- Only when the request sets `include_trip_edits`. Without it the query and its result are exactly today's.
- The branch joins `trips` on `user_id = $1 AND deleted_at IS NULL` and honours every existing filter: kinds (`'trip_edit'`), details (`'trip'`), search (on the title), city, since and until.
- It carries its own `LIMIT $2` and the `(occurred_at, id)` ordering, as the other three branches do.
- Nothing is written to `llm_interactions` or `chat_sessions` for an edit (Task 16 tests that); this branch is the only way an edit reaches the feed.

**Steps:**

- [ ] **Failing mapping test** `TestTripEditEntryToProto`: the table above.
- [ ] **Failing integration test** `TestFeedShowsEditedTripOnce`: a trip with three `ai_edit` snapshots and one `editor` snapshot appears once, dated by the newest `ai_edit`; a trip with only `save` and `editor` snapshots does not appear.
- [ ] **Failing integration test** `TestFeedHidesTripEditsFromOlderClients`: without `include_trip_edits` the result equals the result before any edit existed.
- [ ] **Failing integration test** `TestFeedTripEditFiltersAndDeletes`: a soft-deleted trip's edit is absent; `entity_types = ["trip_edit"]` returns only edits; `entity_types = ["prompt"]` returns none; another user's edit is never returned; the city and date filters apply.
- [ ] **Run:** `go test -tags=integration -p 1 -count=1 ./internal/domain/recents/ -run 'TripEdit|TestFeed'`. Expected: FAIL.
- [ ] **Implement.** The flag is one more fixed placeholder (`$11::bool`), so the query stays a constant.
- [ ] **Run,** plus the existing feed tests. Expected: PASS.
- [ ] **Commit:** `feat(recents): an auto-applied edit shows as an edited-trip entry`

---

### Task 20: Ask Loci `edit_trip`

**Files:**
- Create: `internal/domain/assistant/tools_edit.go`
- Modify: `internal/domain/assistant/tools_read.go` (`Sources.Edits`, `Sources.TripEditEnabled`)
- Modify: `internal/domain/assistant/service.go` (tool registration; per-ask tool list; the ask's text and capability on the context)
- Modify: `cmd/api/dependencies.go`
- Test: `internal/domain/assistant/tools_edit_test.go`

**Interfaces:**
- Consumes: `tripaction.Service.Edit` with `Actions` (Tasks 12, 13), `tripaction.FoldName` (Task 12), `tripaction.EditToProto` (Task 15), `assistantv1.AssistantCapability_ASSISTANT_CAPABILITY_TRIP_EDIT`, `AssistantEvent_TripEdited` (Task 1).
- Produces:
  ```go
  type TripEditor interface {
      Edit(ctx context.Context, req tripaction.EditRequest) (*tripaction.EditResult, error)
  }
  // Sources gains: Edits TripEditor; TripEditEnabled bool (ASSISTANT_TRIP_EDIT_ENABLED)
  // Tool "edit_trip": input { trip_id string, places []string } (1 to 8 places)
  // typedPlace reports whether place is something the user typed this turn:
  // after FoldName, at least 3 runes, and present in userText as whole words.
  func typedPlace(userText, place string) bool
  ```

**Rules:**
- The tool is in the model's tool list only when `TripEditEnabled` and the request lists the capability. Otherwise the model sees today's tools and `propose_trip_change` handles everything.
- It auto-applies **only** `add_stop`, **only** on a trip the caller owns (not a member's), and **only** for places where `typedPlace(req.GetText(), place)` is true. The text is the current request's alone: not history, not tool results, not the model's wording.
- `typedPlace` is necessary, not sufficient: a typed fragment still has to match a stored place by name (`Named`, Task 12) or it comes back unresolved.
- Any place that fails the check fails the whole call with a `modelError` telling the model to use `propose_trip_change` for it. Nothing is applied.
- It calls `Edit` with `Actions` (each `Named: true`, no day), `EditMode: true`, `AutoApply: true`. That spends one edit unit; a `*LimitError` becomes a `modelError` carrying its `Error()` text.
- On success it emits `trip_edited` and tells the model what was added, skipped and not found. It counts against `Limits.Proposals` like any other offer.

**Steps:**

- [ ] **Failing test** `TestTypedPlace`: with the user text "add Pastéis de Belém and the Belém Tower to my Lisbon trip": "Pasteis de Belem", "pastéis de belém", "Belém Tower" and "Belem" are typed; "a", "to", "my", "", "Bel" and "Tower of London" are not.
- [ ] **Failing test** `TestEditTripNeedsThePlaceInTheUsersText` (Review Focus 5): the user's text is "add something nice near there"; conversation history and a prior `get_trip` tool result both contain "Belém Tower"; the model calls `edit_trip` with `places: ["Belém Tower"]`. The editor is never called and the tool result is a `modelError` naming `propose_trip_change`. One typed place plus one untyped place also applies nothing. `places: ["to"]` applies nothing.
- [ ] **Failing test** `TestEditTripOwnTripOnly`: a trip the caller is a co-planner on is refused without calling the editor.
- [ ] **Failing test** `TestEditTripAppliesAndEmits`: typed places on an owned trip call `Edit` once with only `add_stop` actions, `Named` and `AutoApply`; a `trip_edited` event is emitted with the versions.
- [ ] **Failing test** `TestEditTripIsHiddenWithoutCapabilityOrFlag`: through the existing stub Anthropic server, the recorded request's tool list lacks `edit_trip` when the flag is off or the request has no capability, and has it when both are set.
- [ ] **Failing test** `TestEditTripAtTheCap`: the editor returns a `*LimitError`; the tool result carries the edit copy and no event is emitted.
- [ ] **Run:** `go test ./internal/domain/assistant/ -run 'TestTypedPlace|TestEditTrip' -count=1`. Expected: FAIL.
- [ ] **Implement.** The request's text and capability reach the tool through the ask's context, set once in `Service.Ask`; `tool.run`'s signature does not change.
- [ ] **Run** the package. Expected: PASS.
- [ ] **Commit:** `feat(assistant): edit_trip adds places the user typed to their own trip`

---

### Task 21: Flags-off parity and the gate

**Files:**
- Test: `internal/domain/chat/handler/chat_flags_off_test.go` (create), the e2e suite in `cmd/api`
- Modify: `cmd/api/dependencies.go` only if a step below finds a gap

**Steps:**

- [ ] **Test** `TestFlagsOffIsTodayPlusPricing` (table, real Connect client, `TripEditConfig{}` zero value): for a client that sends the new capability and for one that does not,
  - an unbound "add X to my latest saved itinerary" runs the pipeline and costs one search;
  - a bound turn yields `action_proposal` events, never `trip_edit` or `trip_pick`;
  - no request ever reaches `Route`, `EditStops` or `FindPOIsInCity`.
- [ ] **Wiring is tested, not read.** A missed meter is already loud (`ErrNoMeter`). Add `TestEditEngineIsWired` to the e2e suite (`-tags=e2e`): against the fully built server, an unbound StreamChat adds one to `user_daily_usage`. The harness never calls a model, so assert the bound half against the built `tripaction.Service` instead: `Edit` with `Actions` set does not return `ErrNoMeter`, and leaves one row in `trip_edit_daily_usage` with `edits = 1` and one in `trip_edit_requests`. Run: `make test-e2e`.
- [ ] **Read `cmd/api/dependencies.go` once more** for what no flags-off test reaches: `Deps.Finder`, `Deps.Owned` and `Deps.SessionTrips` are set; `SetTripRouter`, `SetTripEdit` and `SetPlanReplacer` are called; `SetTripActions` is gone; the four flags and four caps use the names and defaults in Global Constraints.
- [ ] **Run the gate:** `make test`, `make lint`, `make test-integration`. Expected: all pass; migrations 0144 and 0145 apply.
- [ ] **Confirm generated code is clean:** `make generate && git status --short` prints nothing.
- [ ] **Commit:** `test(chat): flags-off parity for the trip edit engine`
- [ ] **Hand back, do not deploy.** Notes for the owner:
  - No infra change is needed to ship: every flag defaults off and the caps default in code. The four flags go into `platform/infra/apps/loci/data/config.yaml` when the Phase 4 clients ship.
  - **For sign-off, live from deploy with the flags off:** a card turn no longer claims a run or writes a resume buffer, and its extraction (up to 20 seconds) runs before the first byte. A dropped connection during a card turn is recovered by re-sending with the same `request_id`, which replays the cards without a second charge.
  - **Spec deviations, both deliberate:** a resume the buffer cannot serve costs one search (the spec says resumes are free); a timeout on a bound turn from a client without the capability still falls through to a search.
