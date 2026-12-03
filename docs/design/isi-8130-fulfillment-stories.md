---
issue: ISI-8130
parent: ISI-8125
author: Story Writer
status: ready-for-implementation
date: 2026-12-03
spec: docs/design/isi-8125-review-request-fulfillment.md
---

# ISI-8130 — P1 review-request fulfillment: epic & story breakdown

P1 of the ISI-8125 design (Option B, board-endorsed: orchestrate on **our own
agent substrate**, no third party). Scope: the operator-side fulfillment
consumer + atomic claim + retry + thread-callback + a new fulfillment
work-order shape, and **content/review/@mention** fulfillment via a
publish-free content actor (prose deliverable). Illustration (design-kind) is
P2, carried as the final story and gated on the substrate media-actor launcher.

## Shared context (read before any story)

The capture side (ISI-7820/7821) is complete: comments, review threads, and
`AgentRequest`s persist. The gap is **fulfillment** — `requested` rows sit
forever. The pull-queue `ListIllustrationRequests` exists but has **no consumer
and no waker**.

Grounding facts (verified against `main` @ `be98516`):

- **Table** `booth.illustration_requests` (`app/content/schema.go:104`). Name is
  back-compat; `kind` generalizes it. Status enum (`app/content/types.go:104`):
  `requested → in_progress → delivered → accepted`, plus `cancelled`. There is
  **no** retry/attempt column and **no** terminal `failed` status today.
- **Kinds** (`app/content/types.go:140`): `design`, `content`, `review`,
  `generic`. `DefaultAssigneeAgent = "Graphic Designer"` (design).
- **Operator DB access** already exists: `--content-dsn` / `CONTENT_DSN`,
  defaults to `PGVECTOR_DSN` (`app/cmd/main.go:211`, ISI-7969 ingest). The
  operator opens the same `app/content.Store` the recycle deposit uses, so the
  consumer reuses it — **no new secret, no new DSN**.
- **app/content.Store** already has every row/thread op the callback needs:
  `GetThread` (tenancy check), `InsertMessage` (is_agent callback),
  `GetIllustrationRequest`, `UpdateIllustrationRequest`,
  `ListIllustrationRequests`. New methods needed: atomic **claim**, **requeue
  with retry++**, **mark-failed**.
- **Dispatch seam** (`app/internal/dispatch/dispatch.go`): `Dispatcher` selects a
  `Strategy` by `WorkOrder.ActorTemplate`. The existing `WorkOrder{Repo,
  IssueNumber, Inputs{PRTarget,Token,SourcePath}}` and `ContentStrategy.Run`
  (→ analyzer→writer→checker→**PR assembly**, `content.go:32`) are
  **recycle→GitHub-PR-shaped**. A review request has no repo/issue/PR — it has a
  brief, an anchor, a contentID, and a thread to post back into.
- **ReviewMessage** already carries `IsAgent` and `ThreadID`
  (`app/content/types.go:409`); `AgentRequest.ThreadID` links the request to its
  thread. The create path guards `thread.ContentID == request.ContentID`
  (`booth/internal/content/store.go:742`); the consumer must **re-assert** this
  before posting (tenancy).
- **Media** (`app/internal/dispatch/media.go:26`) `MediaStrategy.Run` **fails
  closed** with `ErrMediaNotWired`. `SubstrateStrategy` is the P1-target
  replacement but needs the media-actor image + `SubstrateClient` wired
  (`--substrate-endpoint` + `--media-actor-image`, `app/cmd/main.go:217`). This
  is the P2 gate.

**Footguns (from prior ISI-8048 work):**

- Adding a Go enum value (new `failed` status) → update the TS union + any
  `Record<>` and `ValidIllustrationStatus`. Cross-pkg const mirrors have no
  compiler link (ISI-8062).
- No backticks in `schema.go` raw-SQL DDL (ISI-8063).
- `ALTER TABLE … ADD COLUMN IF NOT EXISTS` is the only safe migration shape here.
- booth and app are **separate Go modules**; a model change touching both needs
  both edited + booth dist rebuilt if FE types change.

## Story sequence & dependency graph

```
S1 (data layer) ─▶ S2 (work-order + content actor) ─▶ S3 (consumer loop + callback)
                                                         │
                          ┌──────────────────────────────┤
                          ▼                              ▼
         S5 (Observability metrics)        S6 (Code Reviewer review)
                                                         │
S4 (P2 illustration) ── blocked on: media-actor launcher wired ──┘ (independent of S1–S3 merge)
```

S1→S2→S3 are a strict chain (each builds on the prior's types/methods). S4 (P2)
reuses S1–S3 machinery and only adds the design-kind route; it is **blocked** on
the substrate media-actor launcher, not on S1–S3. S5/S6 depend on S3.

---

## Story S1 — Data layer: atomic claim, capped retry, failed terminal state

**As** the fulfillment consumer, **I need** atomic claim and retry/failure
bookkeeping on `illustration_requests`, **so that** two reconcile passes never
double-dispatch and exhausted retries are visible in the queue/UI.

### Acceptance criteria

- **AC1 — schema migration.** GIVEN an existing `booth.illustration_requests`
  table WHEN the operator/booth applies schema THEN columns
  `retry_count INT NOT NULL DEFAULT 0` and `last_error TEXT` exist, added via
  `ALTER TABLE … ADD COLUMN IF NOT EXISTS` (idempotent, no backticks).
- **AC2 — failed status.** GIVEN the status enum WHEN the model is extended THEN
  `IllustrationFailed = "failed"` is a terminal status, `ValidIllustrationStatus`
  accepts it, AND the TS union + any `Record<>` mirror in the web/booth FE is
  updated in the same change.
- **AC3 — atomic claim.** GIVEN a row at `requested` WHEN `ClaimRequest(ctx, id)`
  runs `UPDATE … SET status='in_progress', updated_at=now() WHERE id=$1 AND
  status='requested'` THEN it reports claimed only if exactly 1 row changed; a
  second concurrent claim of the same id reports **not-claimed** (0 rows). AND a
  row not in `requested` is never claimed.
- **AC4 — requeue with retry++.** GIVEN an `in_progress` row WHEN
  `RequeueWithRetry(ctx, id, errMsg, maxRetries)` runs THEN if
  `retry_count < maxRetries` the row returns to `requested` with
  `retry_count = retry_count+1` and `last_error = errMsg`; ELSE the row moves to
  `failed` with `last_error` set. The decision is made in a single statement or a
  transaction (no read-modify-write race).
- **AC5 — mark delivered.** GIVEN an `in_progress` row WHEN delivery succeeds THEN
  a `MarkDelivered(ctx, id)` moves it `in_progress → delivered` (guard on current
  status so a cancelled/again-claimed row is not clobbered).
- **AC6 — tests.** Unit/integration tests cover: concurrent double-claim (only one
  wins), retry increment up to cap, cap→failed transition, and that `failed`/
  `delivered` rows are never re-claimed.

### Tasks

1. `app/content/schema.go`: add the two `ADD COLUMN IF NOT EXISTS` lines after the
   existing illustration_requests block; no backticks.
2. `app/content/types.go`: add `IllustrationFailed`; extend
   `ValidIllustrationStatus`; add `RetryCount int` + `LastError string` to the
   `AgentRequest` struct and the `scanRequest`/insert column lists.
3. `app/content/store.go`: add `ClaimRequest`, `RequeueWithRetry`,
   `MarkDelivered` (status-guarded `UPDATE`s returning rows-affected / the row).
4. FE type mirror: add `"failed"` to the `IllustrationStatus` TS union and any
   status→label `Record` (web + booth). Rebuild booth dist if the type is bundled.
5. Tests in `app/content/store_integration_test.go` (CI-gated DB) per AC6.

### Technical notes

- `UpdateIllustrationRequest` (`store.go:598`) already does status transitions but
  is session/authz-scoped for the REST path — the consumer path is
  system-privileged, so add dedicated unguarded-by-session (but status-guarded)
  methods rather than threading a fake session.
- Keep `maxRetries` a consumer-supplied arg, not a column, so S3 owns the policy.

---

## Story S2 — Fulfillment work-order shape + publish-free content actor

**As** the dispatch seam, **I need** a review-request-shaped work order and a
content actor path that returns prose without opening a PR, **so that**
content/review/@mention requests can be fulfilled through the existing Dispatcher
without the recycle→GitHub-PR assumptions.

### Acceptance criteria

- **AC1 — fulfillment order shape.** GIVEN the dispatch package WHEN a fulfillment
  order is built THEN a new type (e.g. `FulfillmentOrder{RequestID, ContentID,
  ThreadID, Kind, AssignedAgent, Brief string, Anchor *Anchor}`) exists, **distinct
  from** the recycle `WorkOrder` (no Repo/IssueNumber/PRTarget/Token).
- **AC2 — publish-free content actor.** GIVEN a `FulfillmentOrder` of kind
  `content`/`review`/`generic` WHEN the content fulfiller runs THEN it invokes the
  writer on `Brief` (+ anchor/content context) and returns a **prose deliverable
  string** AND performs **no** PR assembly, no GitHub token use, no repo checkout.
- **AC3 — seam fit.** GIVEN the Dispatcher pattern WHEN the fulfiller is added THEN
  it is expressed as a small interface (e.g. `Fulfiller.Fulfill(ctx, order)
  (Deliverable, error)`) so S3 can inject a fake, mirroring how `ContentStrategy`
  takes a `ContentPipeline` interface. It does NOT reuse `ContentStrategy.Run`
  (that path assembles a PR).
- **AC4 — error surface.** GIVEN the writer/gateway errors WHEN `Fulfill` runs THEN
  the error is returned verbatim (so S3 can requeue), not swallowed.
- **AC5 — tests.** Table tests with a fake writer: happy path returns prose;
  writer error propagates; a `design`-kind order routed here returns a typed
  "not a content kind" error (design is S4).

### Tasks

1. `app/internal/dispatch/`: add `fulfillment.go` with `FulfillmentOrder`,
   `Deliverable` (prose + optional metadata), and the `Fulfiller` interface.
2. Implement `ContentFulfiller` that drives the writer directly (reuse the
   analyzer/writer pieces of `app/internal/pipeline` **up to but not including** PR
   assembly). Resolve the model via the gateway default (ModelName empty), matching
   `runContext`.
3. Thread `Brief`/`Anchor`/content body as the writer prompt context.
4. Unit tests `fulfillment_test.go` per AC5.

### Technical notes

- The decisive design fact: the substrate/actors exist; only the **shape** and a
  **publish-free return path** are new. Do not rebuild the writer — invoke it.
- Keep the deliverable a value returned to the caller (S3 posts it); the fulfiller
  must not touch the thread/DB itself (separation keeps tenancy enforcement in one
  place — S3).

---

## Story S3 — Operator fulfillment consumer loop + thread callback + retry

**As** the operator, **I need** a control loop that claims `requested` rows, runs
the matching actor, posts the deliverable into the request's thread, and handles
failure with capped retries, **so that** content/@mention requests reach
`delivered` automatically on our own substrate.

### Acceptance criteria

- **AC1 — poll + claim.** GIVEN `requested` rows WHEN the loop ticks THEN it lists
  `requested` rows (via `ListIllustrationRequests`) and claims each with S1
  `ClaimRequest`; only successfully-claimed rows are dispatched (no
  double-dispatch across two ticks / two operator replicas — relies on the atomic
  claim, so it is leader-election-independent and safe if accidentally run twice).
- **AC2 — route by kind.** GIVEN a claimed row WHEN it is `content`/`review`/
  `generic` THEN it is built into a `FulfillmentOrder` and run through the
  Dispatcher/`ContentFulfiller` (S2); WHEN it is `design` THEN it is **left
  parked** — immediately returned to `requested` without consuming a retry, OR
  skipped from the claim query — so design rows stay safe until P2 (S4). Document
  which; prefer skipping design in the claim query.
- **AC3 — thread callback with tenancy.** GIVEN a successful deliverable AND a
  non-empty `ThreadID` WHEN posting THEN the loop first re-asserts
  `GetThread(ThreadID).ContentID == request.ContentID` and **refuses** to post if
  it mismatches (tenancy: deliverable MUST NOT cross ThreadID/content boundaries);
  on match it `InsertMessage` with `IsAgent=true`, `AuthorSubject=AssignedAgent`,
  `Body=deliverable`, then `MarkDelivered` (`in_progress → delivered`).
- **AC4 — no-thread deliverable.** GIVEN a successful deliverable AND an empty
  `ThreadID` WHEN delivering THEN the row still advances to `delivered` (the
  deliverable is attached per the chosen convention — e.g. a comment on the
  content) without a thread post; no crash on nil thread.
- **AC5 — failure & retry.** GIVEN the fulfiller returns an error WHEN the loop
  handles it THEN it calls S1 `RequeueWithRetry(id, err, maxRetries)`; a transient
  failure re-appears at `requested` for a later tick; after `maxRetries` the row is
  `failed` with `last_error` set and is visible in the queue read (and thus the
  review UI, which already lists the queue).
- **AC6 — wiring.** GIVEN the operator boots WHEN `CONTENT_DSN`/`PGVECTOR_DSN` is
  set THEN the consumer is started (reusing the already-open `app/content.Store`);
  WHEN the DSN is empty THEN the consumer is **not** started (fail-safe, matches the
  recycle-deposit gating). Poll interval + `maxRetries` are flags/env with sane
  defaults.
- **AC7 — lifecycle hygiene.** The loop respects context cancellation on operator
  shutdown; a panic in one row's handling does not kill the loop (per-row
  recover/log); claim→dispatch→deliver is logged at info, failure at warn/error.
- **AC8 — tests.** Loop tests with a fake Store + fake Fulfiller: happy path
  (`requested → delivered`, is_agent message posted), tenancy mismatch refusal,
  retry-then-succeed, retry-exhaustion→`failed`, design-kind parked.

### Tasks

1. New package `app/internal/fulfill` (or similar): `Consumer` holding the Store,
   the Dispatcher/Fulfiller, poll interval, maxRetries.
2. `Run(ctx)` loop: ticker → list `requested` (excluding `design`) → per-row claim
   → build `FulfillmentOrder` → `Fulfill` → tenancy-checked callback → `MarkDelivered`
   / `RequeueWithRetry`. Per-row recover.
3. `app/cmd/main.go`: construct the Consumer when the content DSN is set; add
   `--fulfill-poll-interval` and `--fulfill-max-retries` flags/env; start it under
   the manager's context.
4. Tests `app/internal/fulfill/consumer_test.go` per AC8.

### Technical notes

- Tenancy is the review-critical invariant (design doc §Delegation). Enforce it in
  exactly one place (the callback in S3), never in S2.
- Because claim is atomic, the loop is correct without leader election; if the
  operator already runs leader-elected (it does, ISI-7945), that is a bonus, not a
  requirement. State this in the PR so the reviewer checks the atomic-claim path,
  not a lock.
- Design-kind parked-count is an Observability signal (S5) — emit a log/metric hook
  point even though gen is P2.

---

## Story S4 — P2: illustration (design-kind) fulfillment via substrate media actor

> **Tracked as the pre-existing [ISI-8131] P2 issue** (child of ISI-8125, story
> doc already written in a prior session, assigned to Claude Code). The criteria
> below are the canonical S4 spec; implement on ISI-8131, not a new issue.

**As** the fulfillment consumer, **I need** design-kind requests to run the
substrate media actor and post the asset into the thread, **so that** the
illustration flow the board tested on #9 completes — on our own substrate.

> **BLOCKED** on the substrate media-actor launcher: `SubstrateStrategy` wired
> with `--substrate-endpoint` + `--media-actor-image` and the actor's brief→asset
> return path (`MediaStrategy.Run` fails closed today, `media.go:26`). Until wired,
> design rows stay `requested` (safe fail-closed, per S3 AC2). The dependency is
> **ours**, not a third party (board directive).

### Acceptance criteria

- **AC1.** GIVEN the substrate media path is wired WHEN a `design` row is claimed
  THEN a `FulfillmentOrder` is routed to the media fulfiller, which runs the
  substrate media actor and captures the **asset URL**.
- **AC2.** GIVEN the asset URL WHEN posting THEN the same tenancy-checked thread
  callback (S3 AC3) posts an `IsAgent` `ReviewMessage` referencing the asset, and
  the row flows `in_progress → delivered`.
- **AC3.** GIVEN the media path is NOT wired WHEN the operator boots THEN design
  rows remain parked (unchanged from P1); no crash, clear "parked pending media
  actor" log/metric.
- **AC4.** Retry/failure semantics identical to S3 (capped retry → `failed`).
- **AC5.** Tests with a fake substrate media fulfiller (asset-URL happy path,
  not-wired parked path).

### Tasks

1. Add a `MediaFulfiller` behind the S2 `Fulfiller` interface, backed by
   `SubstrateStrategy`/`SubstrateClient`.
2. Extend S3 routing: `design` → media fulfiller **iff** wired; else park.
3. Wire `--substrate-endpoint` + `--media-actor-image` into the consumer in
   `main.go`.
4. Tests per AC5.

---

## Cross-cutting children (separate owners, per design §Delegation)

- **S6 — Review (Code Reviewer).** Review the new operator control loop:
  claim atomicity (no double-dispatch), retry caps (no infinite requeue), and
  thread-callback **tenancy** (deliverable never crosses ThreadID/content). Blocked
  on S1–S3 PRs.
- **S5 — Observability (metrics).** Queue depth, claim/dispatch/deliver latency,
  retry-exhaustion count, and design-kind "parked pending media actor" count.
  Instruments the S3 loop. Blocked on S3.
