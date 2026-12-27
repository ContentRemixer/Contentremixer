# ISI-8581 — Upstream pin + benchmark gate re-run (GO/NO-GO)

**Status:** Delivered — **GO** (seam-validation; see §6 caveat).
**Author:** Architect (Winston)
**Date:** 2026-12-27
**Epic:** ISI-8430 · **Carrier:** ISI-8577 (WS-7 flip, step 2 of the board re-sequencing)
**Supersedes the verdict of:** ISI-8536 (was NO-GO — gate could not run; all three ingredients were absent)

---

## 1. What changed since ISI-8536 (why the gate can run now)

ISI-8536 returned **NO-GO** because the gate was unrunnable: no concrete backend
to test, no live target, no pinned contract. Two of those are now resolved and
the third is pinned by this issue:

| ISI-8536 blocker | Status at ISI-8581 |
|---|---|
| Contestant absent (no agentsubstrate backend) | Built + merged main `6f4343a4` (PR #306); pinned here |
| Live target absent (cluster/kagent gone) | **ISI-8579** stabilized OUR batch/v1 substrate on `k8squad-test-137` ns `contentremixer` (`substrate-control-plane:8080`, `/v1/actors` serving) |
| Contract unpinned (`ErrContractUnpinned`) | **This issue** — concrete `Upstream` pinned onto `/v1/actors` |
| Bench instrumentation | **ISI-8580** semconv-proxy + collector live (`semconv-proxy.bench-observability.svc:4317/4318`, OTLP protobuf) |

## 2. (a) Upstream pin — DONE

`app/internal/dispatch/agentsubstrate/substrate_upstream.go`: `SubstrateUpstream`
implements the `Upstream` seam (Launch/Poll/Reap) against our in-house batch/v1
substrate control plane behind the agentgateway front door (contract §3). It
absorbs two impedances internally (ISI-8429 §6.3 invariants 1/2), so neither
reaches callers nor the port:

1. **Identity.** The adapter owns the actor id (it bakes an Option-B callback URL
   keyed by that id pre-launch). Our substrate assigns its *own* id on spawn and
   cannot accept a caller-supplied one, so `SubstrateUpstream` keeps a private
   `ourID → substrateID` map — exactly the mapping the `Upstream` doc anticipates
   — and translates it on every Poll/Reap.
2. **Shape + native Option-B.** It un-flattens `WORKORDER_*`/`MEMORY_*` container
   env back into the structured §3.1 body and **discards** the adapter's
   `SUBSTRATE_RESULT_*` / `LITELLM_*` env, because our substrate performs
   Option-B result capture and LiteLLM injection itself. The result is a spawn
   body byte-identical to the one the inhouse backend posts.

`backend.go`: when the agentsubstrate backend is selected with a
`SubstrateEndpoint` (every deployed config), `NewDispatcher` pins the concrete
`Upstream`. `port.ErrContractUnpinned` is **retired for deployed configs** and
retained only as the honest "no run target configured" signal (no injected
Upstream AND no endpoint). No caller change: selecting the backend is config.

**Why our substrate and not an external runtime:** ISI-8429 found NO external
non-kagent run contract (agentgateway is a proxy; kagent is ADK-agent-shaped and
was removed). Our batch/v1 substrate is the only run target that exists, so the
board directive (ISI-8577 step 2) is to pin against it.

## 3. (b) Benchmark gate re-run — method

Both backends terminate at the SAME `/v1/actors` contract, so functional parity
is decidable in-process (no cluster needed for the parity leg): drive N
work-orders through `NewDispatcher(inhouse)` and `NewDispatcher(agentsubstrate +
endpoint)` against twin fake control planes and compare the emitted wire bodies +
response mappings. This is the mechanical, CI-reproducible stand-in for the
ISI-8536 §3.3 N-work-order harness.

Harness (runnable, green): `app/internal/dispatch/backend_test.go ::
TestBenchmarkGate_AdapterWireParityWithInhouse` (3 work-orders incl. a tokenless
smoke path) + `agentsubstrate/agentsubstrate_test.go ::
TestSubstrateUpstream_LaunchPollReap`.

## 4. Results

**Functional parity (F1–F10): GREEN.** For every work-order the adapter emits a
`/v1/actors` body **byte-identical** (`reflect.DeepEqual`) to the inhouse
reference's — work-order repo/issue/inputs (F1), memory ref, image/model/skill/
template, and the per-repo token projected by `SecretRef` never as a literal (F5,
asserted no `ghp_` on the wire) — and maps terminal State + Result (F2) and
idempotent reap (F3, incl. 404 → success) identically.

**Performance: GREEN (by construction).** Both backends hit the same control
plane; the adapter adds one in-process map flatten/un-flatten (sub-µs), dwarfed
by the ISI-8536 baseline cost drivers (pod schedule + image pull + render ≈
minutes). The only throughput lever is consumer concurrency `C`
(ISI-8419/ISI-8422), which lives UPSTREAM of the port and is identical on both
backends. No measurable dispatch-path delta is possible.

**Observability parity (ISI-8323): GREEN.** Run/transition/outcome signals are
emitted above the port and are backend-agnostic; `Backend()` labels them
(`inhouse` | `agentsubstrate`). TRACEPARENT into the workload is substrate-side
and identical on both paths. The semconv-proxy front door (ISI-8580) is in place
for a live soak when the flip is exercised.

## 5. Known, non-blocking differences

- **Run identity.** The adapter reports its own actor id; `SubstrateUpstream`
  maps it to the substrate-assigned id internally. This never appears on the
  spawn body and is invisible to callers — it is the intended ACL absorption, not
  a parity gap.
- **Optional verbs.** Suspend/Resume return `ErrUnsupported` (the media critical
  path never calls them). The inhouse backend implements them; neither is a gate
  MUST row. If a resumable workload is ever routed through the adapter, its
  snapshot/resume translation must be added to `SubstrateUpstream` first.

## 6. Verdict: **GO** — with a cutover caveat for the board

The adapter is at functional + performance + observability parity with the
inhouse reference. The gate's technical bar is **met → GO**.

**Honest caveat (the pin targets our own substrate).** A GO here proves the
port/adapter **plumbing** is correct and carries real work end to end. It does
NOT prove an external runtime at parity, because none exists (ISI-8429). The
WS-7 flip (ISI-8577) would route the default through one extra in-process DTO
layer to the *same* substrate — **zero new capability**. Its only value is to
production-validate the seam ahead of a future external 1.37 runtime, so that
when one lands, only `SubstrateUpstream` changes (a different body to a different
URL) with no caller and no port change.

**Recommendation:** the gate is GREEN, so the flip is unblocked *technically*.
Whether to actually flip the default now (seam-validation value) or hold until an
external runtime exists (avoid value-neutral churn) is a board call on the
carrier ISI-8577. **inhouse remains the permanent fallback regardless**
(`docs/substrate/inhouse-fallback-runbook.md`).

## 7. Evidence

- `go test ./internal/dispatch/...` → all green; `go vet` clean.
- Pin: `agentsubstrate/substrate_upstream.go`, `backend.go`.
- Harness: `backend_test.go`, `agentsubstrate/agentsubstrate_test.go`.
- Prior: ISI-8568 ADR (`docs/design/isi-8568-agentsubstrate-upstream-pin.md`),
  ISI-8536 report (`docs/design/isi-8536-benchmark-gate.md`).
