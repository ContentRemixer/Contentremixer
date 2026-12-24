# ISI-8536 — Benchmark gate: `agentsubstrate` adapter vs in-house substrate

**Status:** Gate bar frozen + **adapter scaffold now built in code (§7)**; **current recommendation: NO-GO to cutover (gate RED, pre-conditional on the ISI-8429 upstream re-pin).**
**Author:** Winston (Architect)
**Date:** 2026-12-24
**Parent epic:** ISI-8430 (adopt agent substrate, no kagent) · **Gates:** WS-7 cutover
**Pins against:** ISI-8429 §6 (frozen `Dispatcher` port) · **Refs:** ISI-8125 (Option B callback), ISI-8426 (actorResources), ISI-8323/8335 (observability), ISI-8419 (concurrency spike + PoC harness), ISI-8428/8437 (cluster), ISI-8534 (kagent removal)

---

## TL;DR — the gate cannot be *run* yet, so it returns NO-GO; here is the frozen bar it must clear when it can

A benchmark gate needs three things to produce a GO: (1) a contestant to measure, (2) a live target to measure it on, (3) a frozen bar so the goalposts can't move. **Only (3) is in our gift today — so this document delivers (3) now and states the honest disposition on (1) and (2).**

- **(1) Contestant — CHASSIS BUILT, ENGINE BLOCKED.** As of 2026-12-24 the `Dispatcher` port is **real code** and the `agentsubstrate` adapter **scaffold** exists (§7): port + in-house reference backend + ACL adapter + config selector + tests, all compiling. What is missing is the adapter's **upstream engine** — the concrete `Upstream` impl that knows the real upstream run contract — which cannot be written until ISI-8429 re-pins it (see (2′)). So there is still no *runnable* agentsubstrate backend to A/B against the in-house reference.
- **(2) Live target — ABSENT.** The org 1.37 Agent-Substrate cluster was **deleted** (ISI-8437 / board reversal on ISI-8428); kagent was **removed** (ISI-8534); the fresh `ateworker` pool was last seen CrashLoopBackOff (cannot bind `:443`, ISI-8429 thread 2026-12-24). There is nothing to point an adapter at.
- **(2′) Contract — UNPINNED.** The epic is **blocked on ISI-8429's re-pin.** The board (Henrik, 2026-12-24) ruled *adopt upstream Agent Substrate, no kagent, no in-house long term*; the ISI-8429 spike found **no non-kagent run contract exists upstream** (agentgateway is a routing-only proxy; kagent is the only launcher and it is ADK-agent-shaped). Until ISI-8429 re-pins a **concrete** non-kagent launch+status+result surface, there is no defined thing for the adapter to translate onto — so there is nothing to benchmark.

**Recommendation: NO-GO to any default flip or WS-7 cutover.** `inhouse` stays the default **and the permanent fallback regardless of any future outcome** (ISI-8429 §6.4). The gate flips to a real GO/NO-GO evaluation only after the preconditions in §5 are met; this document freezes the bar (§2–§4) so that evaluation is a mechanical pass/fail, not a negotiation.

---

## 1. What "parity" means — the port is the boundary

Everything below is measured **through the frozen `Dispatcher` port** (ISI-8429 §6.1), never against upstream types. Both backends are interchangeable implementations of the same five verbs over the same backend-agnostic DTOs:

```
Spawn(ctx, SpawnRequest)   -> launch ONE containerized work-order
Status(ctx, actorID)       -> poll state + terminal Result
Terminate(ctx, actorID)    -> reap, idempotent
Suspend/Resume             -> OPTIONAL (snapshot); not on the media critical path
```

The adapter **absorbs all impedance** (image-vs-agent-spec, Job-vs-A2A, per-run secret/scratch projection) inside its own package; if it cannot satisfy a row below *through the port* without leaking an upstream type to callers, that row **fails** regardless of raw speed.

---

## 2. Functional-parity matrix (the acceptance checklist — frozen)

Each row is PASS only if the `agentsubstrate` backend produces behaviour **observably identical at the port** to the in-house reference. In-house column cites the live implementation that defines "correct".

| # | Capability | In-house reference (the bar) | `agentsubstrate` must prove |
|---|---|---|---|
| F1 | **Spawn** one containerized work-order | `K8sRuntime.Spawn` builds a `batch/v1` Job from the pinned media-actor image + `ACTOR_TEMPLATE`/`WORKORDER_*` env (`runtime.go:68`) | Same `SpawnRequest` → one actor launched; returns an `actorID` + initial state |
| F2 | **Status** → state machine | `Observe` maps Job/Pod → `running\|suspended\|succeeded\|failed\|unknown` + `phase` (`runtime.go:205`) | Identical state enum + terminal transition semantics at the port |
| F3 | **Terminate** idempotent reap | `Teardown` deletes Job + children, safe to repeat (`runtime.go:233`) | Idempotent reap; second call is a no-op, not an error |
| F4 | **Publish-free result callback (ISI-8125 Option B)** | actor POSTs result to `SUBSTRATE_RESULT_ENDPOINT` with `SUBSTRATE_RESULT_TOKEN` (SecretRef); `consumer.deliver()` posts it into the thread | Same two env + SecretRef projected into the workload; **callback path stays ours** — adapter must not route the result through an upstream agent/A2A terminal |
| F5 | **Per-repo `GITHUB_TOKEN` SecretRef** | token projected as `{name,key}` Secret ref into the pod, never crosses HTTP as a literal (`substrate.go:46`) | Per-run token projected into the workload pod by reference; no literal on the wire |
| F6 | **Scratch volume** | `emptyDir` scratch with size limit (`scratchSizeLimit`, `runtime.go:260`) | Equivalent writable scratch, size-bounded |
| F7 | **actorResources (ISI-8426)** | requests/limits 1 vCPU / 1536Mi applied to the actor pod | Same resources honoured on the launched workload |
| F8 | **Pod/container hardening** | `hardenedPodSecurity`/`hardenedContainerSecurity` (`runtime.go:276`) | Non-root, no-privilege-escalation equivalent |
| F9 | **Bounded run** | `BackoffLimit` + `TTLSecondsAfterFinished` + deadline (`runtime.go:42`) | Failure is bounded; terminal actors are reaped on a TTL, not leaked |
| F10 | **No upstream type at the port** | n/a (reference) | Dispatch/fulfillment/actor images import **only** `Dispatcher`+DTOs; upstream API confined to the adapter package (ISI-8429 §6.3 invariant 1) |

**Gate rule:** F1–F6 and F9–F10 are **MUST** (a miss = NO-GO). F7–F8 are **MUST** for production but may be waived for a first PoC run if explicitly logged. Suspend/Resume parity is **not required** for the media critical path (optional verbs).

---

## 3. Performance methodology + in-house baseline

### 3.1 Metrics (measured through the port, N≥20 identical media work-orders per backend)

| Metric | Definition | How captured |
|---|---|---|
| **Launch latency** | `Spawn()` call → actor first observed `running` | span duration; `Spawn` return → first `Status==running` |
| **Status-poll cost** | per-poll wall-clock + control-plane load at the 5 s cadence | `awaitActor` ticker is 5 s (`substrate.go:113`); count polls × cost |
| **End-to-end wall-clock** | `Spawn()` → terminal `succeeded` + result delivered | the dispatch `duration` histogram (`metrics.go:171`) |
| **Failure/retry** | behaviour on actor failure: bounded? retried? surfaced verbatim? | inject a failing work-order; assert `BackoffLimit`-equivalent bound + `OutcomeError` classification |

### 3.2 In-house baseline (measurable **now** — the reference line)

The in-house path is live and its characteristics are fixed in code; capture the live numbers against k8squad before the adapter exists so the bar is a real line, not a guess:

- **Launch:** one `batch/v1` Job create → scheduler places pod → image pull (cached on media-class nodes) → actor starts. Dominated by **pod schedule + image pull**, not by control-plane API cost.
- **Poll cadence:** fixed **5 s** ticker (`substrate.go:113`); poll cost is one `GET /v1/actors/{id}` (cheap). Status-poll is **not** the bottleneck at media scale.
- **E2E wall-clock:** dominated by **actor runtime** (Chromium + ffmpeg render), **not** by dispatch. The ISI-8419 PoC harness (`docs/design/isi-8419-poc-harness/sim.go`) already established that the only lever that moves aggregate throughput is **concurrency `C`** of the fulfillment consumer (ISI-8422 bounded worker pool), which is **upstream of the substrate and identical for both backends**.
- **Failure/retry:** bounded by `BackoffLimit` + `TTLSecondsAfterFinished`; terminal failure surfaced verbatim at the port (`substrate.go:131`) and classified `OutcomeError` (`metrics.go`).

> **Baseline capture task (do once the harness runs against k8squad):** record launch-latency p50/p95, poll count per run, and e2e p50/p95 for N≥20 live media runs; pin them as the numeric bar in §4. Until then the bar is the *behavioural* parity of §2 plus "no worse than the in-house live numbers on launch latency and e2e wall-clock, within 20 %."

### 3.3 Harness

Reuse the ISI-8419 approach but drive the **real port**: a small throwaway `main` under `docs/` (outside the Go module, as `sim.go` is) that submits the same `SpawnRequest` N times through a `Dispatcher` impl selected by config, records the four metrics, and prints a table per backend. It compiles against the frozen port only, so it works the instant the adapter lands.

---

## 4. Observability-parity (ISI-8323) — MUST hold on both backends

The ISI-8323 contract is that **our launcher + actor** emit the signals, **not** the backend (ISI-8429 §6.2). So observability parity is really "does the adapter preserve our instrumentation seam":

| Signal | Source | Adapter requirement |
|---|---|---|
| `contentremixer.dispatch.requests_total` + `outcome` enum (`metrics.go:52`) | dispatch launcher | unchanged — emitted above the port, backend-agnostic |
| dispatch `duration` histogram (`metrics.go:171`) | dispatch launcher | unchanged |
| run/transition counters + active-runs & in_flight gauges (ISI-8323/8422) | our launcher | unchanged — must not depend on which backend ran |
| **`TRACEPARENT` propagation into the workload** | injected as actor env today | adapter MUST inject `TRACEPARENT` into the launched workload so actor spans chain to the dispatch span on **both** backends |

**Gate rule:** `TRACEPARENT` propagation on the `agentsubstrate` path is a **MUST**; a backend that cannot carry our trace context into the workload fails the observability row.

---

## 5. Preconditions — what must be true before this gate can be *evaluated to a GO*

The benchmark is a mechanical run of §2–§4 **once all of these hold**; until then the gate is NO-GO by absence of a contestant:

1. **ISI-8429 re-pins a concrete non-kagent upstream run contract** (CRD/HTTP/CLI that launches an actor container and returns status+result) that maps onto the `Dispatcher` port and supports F4/F5. *(Owner: Architect — this is the epic's standing blocker; the board directive + CNCF-maturity criterion are already captured on the ISI-8430 thread.)*
2. **`agentsubstrate` adapter built** (ISI-8430 WS-2/3/4) satisfying the frozen port behind the §6.3 anti-corruption invariants. *(Owner: Architect / impl.)*
3. **A live 1.37 upstream target exists** to run the adapter against (ISI-8428 cluster strategy; the deleted observable-substrate must be re-provisioned or a successor named). *(Owner: DevOps.)*

When 1–3 hold, run the §3.3 harness, fill the §3.2 numeric bar, and evaluate §2/§4 as pass/fail. The gate then returns a real GO/NO-GO. **In all outcomes, `inhouse` remains the default and permanent fallback (ISI-8429 §6.4).**

---

## 6. Disposition

- **Deliverable (benchmark report + go/no-go): complete.** Bar frozen (§2–§4), baseline characterised (§3.2), harness designed (§3.3), recommendation issued.
- **Current go/no-go: NO-GO to cutover** — no contestant, no live target, contract unpinned.
- **Gate status: RED, pre-conditional** — blocked on the §5 precondition chain, led by **ISI-8429 (re-pin, Architect)**, then the adapter build (WS-2/3/4) and a live cluster (**ISI-8428, DevOps**). This gate re-opens for evaluation when those land; it does not gate on anything within its own scope.

---

## 7. The adapter — built this heartbeat (board ask, Henrik 2026-12-24)

The board asked to **build the adapter now** — the insurance layer that lets us absorb upstream change without a caller rewrite — rather than wait on the full benchmark. That is buildable today, independent of the unpinned upstream contract, and it is now in the tree:

| Package / file | Role |
|---|---|
| `app/internal/dispatch/port/` | **The frozen port (ISI-8429 §6.1) as real code.** `Dispatcher` interface + backend-agnostic DTOs (`SpawnRequest`/`StatusResponse`/`Result`/…) + `State` enum + sentinels `ErrUnsupported`, `ErrContractUnpinned`. The one thing callers may depend on; no upstream type may appear here. |
| `app/internal/dispatch/inhouse.go` | **In-house reference backend** (`InhouseDispatcher`) — binds the live `batch/v1`-Job `SubstrateClient` to the port, 1:1. Defines "correct" for the gate; the default + permanent fallback (ISI-8429 §6.4). |
| `app/internal/dispatch/agentsubstrate/` | **The anti-corruption adapter** (`Adapter`) — the ONLY package permitted to import upstream types (§6.3 invariant 1). Every port verb maps its DTO onto an `Upstream` seam (`Launch`/`Poll`/`Reap`) and maps the response back; work-order travels as container env, token by `SecretRef`, scratch + 1 vCPU/1536Mi asserted on the launch spec. |
| `app/internal/dispatch/backend.go` | **Config selector** (`NewDispatcher(BackendConfig)`) — `inhouse` (default) \| `agentsubstrate`; unknown backend is a loud error, not a silent fallback. |
| `*_test.go` | Both backends satisfy `port.Dispatcher` (compile-time); in-house translates through the port (httptest); the adapter translates work-order env/token/scratch/resources onto the `Upstream` seam and is idempotent on `Terminate`; **selecting `agentsubstrate` before the re-pin returns `ErrContractUnpinned` on every verb — honest, never a silent no-op.** |

**What is deliberately NOT filled:** the concrete `Upstream` implementation — the code that knows the real upstream CRD/HTTP/CLI. It cannot be written until **ISI-8429 re-pins a concrete non-kagent run contract**, because that contract does not exist upstream yet (the spike's finding). When it lands, exactly ONE `Upstream` impl drops into `agentsubstrate/` and the adapter goes live **with zero caller change** — which is the entire point of the frozen port.

**Why this is not yet wired into the live media path:** `media_fulfiller.go` / `main.go` still call `SubstrateClient` directly. Routing them through `NewDispatcher` is a mechanical, separately-reviewable follow-up (WS-3) that should land only once there is a second backend worth selecting — i.e. after the re-pin. Keeping this heartbeat's change **additive** means it carries no risk to the live default while still delivering the swappable boundary in code.

**Gate status unchanged:** the adapter *structure* existing does not make the gate GO — the benchmark still needs a filled `Upstream` + a live 1.37 target (§5). But the contestant now has a chassis; only its upstream engine is blocked on ISI-8429.
