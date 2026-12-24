# ISI-8537 — WS-1: Target architecture & migration design

**Status:** Design — ready for board ratification (no code change in this workstream)
**Author:** Winston (Architect)
**Date:** 2026-12-24
**Epic:** ISI-8430 (adopt Agent Substrate behind a thin adapter) · **WS:** WS-1
**Pins / builds on:** ISI-8429 §6 (board-ratified ADAPTER contract surface, 2026-12-24),
ISI-8418 adoption work breakdown, ISI-8422 (Extend — bounded worker pool, independent),
ISI-8426 (actorResources), ISI-8125 (Option B result callback), ISI-8323 (observability).
**Code touched by the boundary (for reference only):** `app/internal/dispatch/substrate.go`
(`SubstrateClient` + wire DTOs), `app/internal/dispatch/dispatch.go` (`Runtime`, `Strategy`),
`app/cmd/main.go` L545–636 (today's config-gated media wiring).

---

## TL;DR

The contract is already pinned (ISI-8429 §6). WS-1's job is to **ratify and freeze** it as the
single anti-corruption boundary, say exactly **what is frozen vs. what may still move**, and specify
the **config-driven two-backend selection** plus the **canary / rollback / acceptance gate** that
WS-7 executes. This is a design ratification, not a re-derivation — three decisions and three
mechanisms, below. **No code lands in WS-1.** The in-house `batch/v1`-Job backend stays the default
and permanent fallback; `agentsubstrate` becomes a second implementation behind the *same* port,
selected by one config key. Nothing above the port changes.

> **Naming caution (ISI-8418):** "in-house substrate" = our `app/internal/substrate` control plane
> (`batch/v1` Jobs). "Agent Substrate" = the org's upstream platform (agentgateway, no kagent). They
> are different things that share a word. Throughout this doc the two backends are `inhouse` and
> `agentsubstrate`; never shorten either to "substrate".

---

## 1. Ratify & freeze the Dispatcher port + DTO contract (the single ACL boundary)

### 1.1 What is frozen

The anti-corruption boundary is the **`Dispatcher` port** (ISI-8429 §6.1) — the verb set our
`SubstrateClient` already speaks — over the **backend-agnostic DTO contract** (§6.2). WS-1 ratifies
the following as frozen for the life of the epic:

**Verbs (the port):**

| Verb | Semantics | Required? |
|---|---|---|
| `Spawn(ctx, SpawnRequest) → SpawnResponse` | launch ONE containerized work-order | required |
| `Status(ctx, actorID) → StatusResponse` | poll state + terminal `Result` | required |
| `Terminate(ctx, actorID) → error` | reap, **idempotent** | required |
| `Suspend(ctx, actorID) → SuspendResponse` | snapshot execution state | optional |
| `Resume(ctx, actorID, Reqs) → ResumeResponse` | re-ground + continue | optional |

**DTOs (what the port carries — the shapes already in `substrate.go` L259–335):** `SpawnRequest`
(`actorTemplate`, `image`, `skill`, `workOrder{repo,issueNumber,inputs}`, `imageModel`, `memoryRef`,
`workerSelector`, `tokenSecretRef`), `SpawnResponse`, `StatusResponse` (`state` ∈
{running|suspended|succeeded|failed|unknown}, `phase`, `result`, `error`), `Result`
(`prUrl` | `assetUrl`, exactly one), `SuspendResponse`, `Resume{Request,Response}`.

**The carried data contract (frozen, backend-agnostic):**
- **Work-order as container env, never an agent spec:** `ACTOR_TEMPLATE`, `WORKORDER_REPO`,
  `WORKORDER_ISSUE`, `WORKORDER_SOURCE_PATH`, `WORKORDER_NOTES`, `WORKORDER_INPUT_FORMAT`,
  `WORKORDER_OUTPUT_FORMAT` (+ model env).
- **Publish-free result callback (ISI-8125 Option B), ours regardless of backend:**
  `SUBSTRATE_RESULT_ENDPOINT` + `SUBSTRATE_RESULT_TOKEN` (projected as a `SecretRef`).
- **Tenancy / secrets / resources:** per-repo `GITHUB_TOKEN` `SecretRef`, scratch volume,
  resource requests (ISI-8426 `actorResources`, 1 vCPU / 1536Mi).
- **Observability:** `TRACEPARENT` propagated into the workload; ISI-8323 run/transition/outcome
  signals emitted by **our** launcher + actor, **not** by the backend.

### 1.2 The three invariants (ratified verbatim from ISI-8429 §6.3)

1. **No upstream type crosses the port.** Only the `agentsubstrate` adapter package may import or
   name an upstream type (kagent `Agent`/A2A, ate.dev CRDs, or a generic upstream HTTP shape).
   Dispatch, fulfillment, and the actor images see **only** `Dispatcher` + its DTOs. An upstream
   breaking change ⇒ edits confined to one package.
2. **The contract is our shape, not theirs.** The port speaks *"launch this image with this
   work-order env, call me back with the result."* If a backend is agent-shaped, the adapter
   **absorbs** the impedance (wrap the render as the backend wants, capture its terminal output,
   feed the same `consumer.deliver()`); that translation lives **inside** the adapter.
3. **Versioned & fallback-capable.** `Dispatcher` is a pinned, versioned contract; the in-house
   `batch/v1`-Job backend is a first-class, always-available implementation and the safe fallback.
   Backend selection is **config**, not a caller change.

### 1.3 WS-1 ratification decisions (what this workstream adds on top of §6)

- **D1 — Freeze the DTO shape at today's wire form.** The `substrate.go` wire types (L259–335) are
  the frozen DTO. No field is removed or renamed for the epic. New fields may only be **added**, must
  be **optional with a safe zero value** (back-compat with the in-house backend), and must be
  **backend-agnostic** — no field may exist solely to express an upstream concept. A field that only
  one backend can honour is a §6.3-#2 violation and belongs inside the adapter, not on the DTO.
- **D2 — Extract the port as a Go interface in WS-2, not WS-1.** Today `SubstrateClient` is a
  concrete HTTP struct and the two call sites (`SubstrateStrategy`, `MediaFulfiller`) hold it by
  pointer. The mechanical change — define `type Dispatcher interface { … }`, make `SubstrateClient`
  satisfy it, hold callers by the interface — is **WS-2's first commit** and is pure refactor (zero
  behaviour change, guarded by the existing `substrate_test.go` wire fixtures). WS-1 only ratifies
  that this is the shape; it writes no code.
- **D3 — Versioning rule.** The port carries an implicit **v1**. The contract is changed only by
  additive, optional, backend-agnostic fields (per D1). Any change that would force a caller edit, or
  that only one backend can satisfy, is **out of contract** and must be re-ratified by the board
  before WS-2..WS-8 proceed. This is the tripwire that keeps the adapter thin.
- **D4 — Optional verbs may be unsupported.** `Suspend`/`Resume` are optional. A backend that cannot
  honour them returns a typed `ErrUnsupported`; callers already only *await terminal status*
  (`awaitActor`, `substrate.go` L106–141) and never require suspend/resume, so an unsupported
  snapshot is a no-op degrade, never an error to the fulfillment path.

---

## 2. Two-backend selection as config (not a caller change) — ISI-8429 §6.4

### 2.1 The two backends behind the one port

| Backend id | Implementation | Role |
|---|---|---|
| `inhouse` | `SubstrateClient` → our `app/internal/substrate` control plane (`batch/v1` Jobs) | **default + permanent fallback**; the reference implementation of the contract |
| `agentsubstrate` | thin adapter → upstream Agent Substrate on the org 1.37 cluster | **to build (WS-2..WS-4)**; the **only** package that knows the upstream API |

### 2.2 Selection is one config key, resolved once at startup

Today the media path is already config-gated, but *implicitly*: presence of `--substrate-endpoint` +
`--media-actor-image` flips the media template from a raw k8s-Job to the in-house control plane
(`main.go` L545–564, L620–632). WS-1 ratifies replacing that implicit flip with an **explicit named
backend**:

```
DISPATCH_MEDIA_BACKEND = inhouse | agentsubstrate      # default: inhouse
```

- A tiny **factory** in `main.go` maps the id → a `Dispatcher` implementation and injects it into
  `SubstrateStrategy.Client` / `MediaFulfiller.Client` (which become `Dispatcher`-typed per D2). This
  is the **only** site that knows both backends exist.
- **Unset / unknown / misconfigured ⇒ `inhouse`.** Fail-closed to the always-available backend; the
  epic can never ship a config that strands fulfillment.
- Callers (`SubstrateStrategy.Run`, `MediaFulfiller.Fulfill`, the consumer, the operator) are
  **unchanged** — they hold the port, not a backend. This is the §6.4 guarantee: *"swapping = pointing
  config at a different `Dispatcher` impl + redeploy."*

### 2.3 Canary needs a split, not just a switch

A single global `DISPATCH_MEDIA_BACKEND` is a **100/0 switch** — fine for dev/staging and for the
final cutover, but WS-7 needs to send *a fraction* of live traffic to `agentsubstrate`. WS-1
specifies a second, optional key the factory reads:

```
DISPATCH_MEDIA_CANARY_PERCENT = 0..100                 # default: 0 (pure inhouse)
```

The factory wraps the two `Dispatcher` impls in a **`SplittingDispatcher`** that routes each `Spawn`
by a stable hash of the work-order identity (content ID / request ID) so a given request is
deterministically pinned to one backend for its whole `Spawn→Status→Terminate` lifecycle (no
mid-flight backend change). `0` ⇒ all `inhouse`; `100` ⇒ all `agentsubstrate`; in between is the
canary dial. The split lives **inside the factory/adapter layer** — still no caller change, still one
port. (`SplittingDispatcher` is itself a `Dispatcher`; it is the one allowed exception to "config
picks exactly one impl", and it holds only the two real impls, no upstream types.)

---

## 3. Canary + rollback (WS-7)

### 3.1 Parallel-run posture

Both backends are deployed and healthy before any live traffic shifts. `inhouse` is never torn down
during WS-7 — decommission is WS-8 and is explicitly **after** sustained parity. The canary is a
**dial, not a flag day**:

```
0%  →  5%  →  25%  →  50%  →  100%
```

Each step holds until the acceptance signals (§4) are green for a **soak window** (recommend ≥ 50
successful `agentsubstrate` media runs AND ≥ 24h wall-clock, whichever is longer — media volume is
low, so time-bounding alone would under-sample). Advancing is a board/DevOps decision on the §4
dashboard, not automatic.

### 3.2 Rollback

Rollback is **cheap and total** by construction, because `inhouse` stays live and the split is config:

- **Trigger (any of):** `agentsubstrate` dispatch-outcome error rate exceeds `inhouse` baseline by a
  ratified margin (§4); `fulfillment.retry_exhausted.total` rises on the `agentsubstrate` slice; a
  §6.3 invariant breach is detected (an upstream type would have to cross the port to fix a bug);
  result-callback (Option B) parity fails (asset/PR not delivered to the thread); or a
  secret/scratch/resource projection failure on the upstream pod.
- **Action:** set `DISPATCH_MEDIA_CANARY_PERCENT=0` (or `DISPATCH_MEDIA_BACKEND=inhouse`) and roll
  the deployment. New work-orders route to `inhouse` immediately. In-flight `agentsubstrate` actors
  finish or are `Terminate`d (idempotent); no work is lost because the Option B callback is
  idempotent on the thread and a requeued request re-dispatches on the new backend.
- **No data migration on rollback.** Nothing upstream-specific is persisted on our side of the port
  (invariant #1), so there is no state to unwind — the reason the frozen boundary matters.

### 3.3 Pre-canary gates (must be true before 5%)

1. Port extracted + in-house backend passing the existing `substrate_test.go` wire fixtures through
   the interface (WS-2 D2 refactor merged, zero behaviour change).
2. `agentsubstrate` adapter passes the **same** wire-contract fixtures (contract parity, not a new
   test suite) — the adapter is conformance-tested against the frozen DTO.
3. WS-5 cluster co-location live (org 1.37). **Known blocker (ISI-8429 §6.5 / ISI-8428):** the
   upstream kagent worker pool `ateworker` cannot bind `:443` (CrashLoopBackOff). The *contract* does
   not depend on this; the *adapter PoC / canary* does. Named unblock owner: **DevOps/ProxOps**
   (P0-A / ISI-8428 / ISI-8437). WS-7 cannot start its canary until WS-5 is green.

---

## 4. Acceptance signals feeding the benchmark gate

The gate is **parity against the `inhouse` baseline**, not an absolute target — `inhouse` is the
reference implementation, so the question WS-7 answers is *"does `agentsubstrate` match it?"* All
signals already exist from ISI-8323 and are sliced by backend via a **new `runtime` / `backend`
dimension** (WS-1 ratifies adding a backend label; today `Runtime` is recorded as `substrate-actor`
for all paths — WS-2 adds `agentsubstrate` as a distinct value so canary vs. fallback is visible
without a new metric).

| Signal (existing, ISI-8323) | Metric | Gate (per-backend slice) |
|---|---|---|
| Dispatch outcome mix | `contentremixer.dispatch.requests_total` {kind,target,**backend**,outcome} | `agentsubstrate` error/unsatisfiable rate ≤ `inhouse` baseline + ratified margin |
| Dispatch decision latency | `contentremixer.dispatch.duration` | no regression vs. `inhouse` p50/p95 |
| Fulfillment outcome | `contentremixer.fulfillment.total` {kind,outcome} on the canary slice | success rate ≥ `inhouse` baseline |
| Fulfillment duration | `contentremixer.fulfillment.duration` | end-to-end media latency within a ratified band of `inhouse` |
| Retry exhaustion | `contentremixer.fulfillment.retry_exhausted.total` | **zero** net increase attributable to `agentsubstrate` |
| Queue / backpressure | `contentremixer.fulfillment.queue_depth` + the ISI-8422 in-flight gauge | no sustained growth under canary |
| Live run health | `ActiveRunsSummary` (ISI-8310 active-runs aggregate) | no stuck/orphaned `agentsubstrate` runs |

**Result parity (functional, not just metric):** every `agentsubstrate` run must deliver the same
`Result` shape through the frozen port — exactly one of `prUrl` (recycle path) / `assetUrl`
(review-request path) — and the Option B callback must post it to the correct thread. This is
asserted by the contract-conformance fixtures (§3.3 gate 2) plus manual spot-check during the 5% step.

**Benchmark-gate decision rule:** advance a canary step only when every row above is green for the
soak window AND no §6.3 invariant breach occurred. The exact numeric margins (error-rate delta,
latency band) are a board/Observability call at WS-7 kickoff on real `inhouse` baselines — WS-1 fixes
*which* signals decide and *that* the rule is parity, not the thresholds (which need live baselines).

---

## 5. Migration sequence (recap, WS-1's framing)

```
WS-1 ratify port + selection + canary/gate (this doc, no code)
  └─> WS-2 extract Dispatcher interface (refactor, 0 behaviour) + agentsubstrate adapter skeleton
        └─> WS-3 actor packaging under agentsubstrate (reuse ISI-8426 actorResources)
              └─> WS-4 result-capture / Option B callback parity on the adapter
                    └─> WS-5 DevOps cluster co-location (P0-A/ISI-8428) ── gates canary
                          └─> WS-6 observability: add `backend` label, keep ISI-8323 our side
                                └─> WS-7 canary 0→5→25→50→100 behind SplittingDispatcher + rollback
                                      └─> WS-8 decommission inhouse ONLY after sustained parity
ISI-8422 (Extend) runs in parallel — independent, NOT gated on any of the above.
```

## 6. Open items for board ratification

1. **Config key names** (`DISPATCH_MEDIA_BACKEND`, `DISPATCH_MEDIA_CANARY_PERCENT`) — ratify or
   rename.
2. **Soak window** (≥ 50 runs AND ≥ 24h per step) — confirm given low media volume.
3. **Numeric gate margins** — deferred to WS-7 kickoff on live `inhouse` baselines (WS-1 fixes the
   signals + the parity rule, not the numbers). Confirm this deferral is acceptable.
4. **WS-5 blocker ownership** — confirm DevOps/ProxOps owns the `ateworker :443` CrashLoop unblock
   (ISI-8428); WS-7 canary is gated on it.

---

*WS-1 deliverable per ISI-8537: ratifies the frozen `Dispatcher` port + DTO contract as the single
anti-corruption boundary (§1, invariants intact — no upstream type crosses the port); defines
two-backend selection as config, not a caller change (§2); specifies the canary + rollback for WS-7
and the acceptance signals feeding the benchmark gate (§3–§4). No code change.*
