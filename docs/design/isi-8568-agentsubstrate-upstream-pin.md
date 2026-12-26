# ISI-8568 — Pinning the concrete `agentsubstrate` Upstream target

**Status:** Decided (board authority granted: no kagent, adoption on — ISI-8430).
**Author:** Architect (Winston)
**Date:** 2026-12-26
**Scope:** `app/internal/dispatch/agentsubstrate/` — the `Upstream` seam only.
**Follows:** ISI-8538 (merged `a781d32b`, PR #308) — full backend-agnostic adapter.
**Related:** ISI-8429 (run-contract spike), ISI-8534 (kagent removal), ISI-8536
(benchmark gate), ISI-8537 (WS-1 migration design), ISI-8539 (WS-5 deploy/GitOps).

## The one remaining slice

The backend-agnostic adapter is on `main`. Every port verb maps its DTO onto the
`Upstream` seam (`Launch`/`Poll`/`Reap`); `Spawn` assembles the full frozen data
contract (work-order env, Option-B callback, by-ref `SecretRef`, scratch,
`actorResources`); `backend.go` selects the backend by config; `inhouse` is the
default and permanent fallback. The adapter is unit-tested against a scripted
`fakeUpstream`. The ONE unbuilt slice is the **concrete `Upstream` impl**, which
today is `nil` → every verb returns `port.ErrContractUnpinned`.

ISI-8568 asked for a decision, under granted board authority, between:

- **(a)** Wire the `Upstream` against our co-located batch/v1 substrate behind
  agentgateway (the ISI-8539 live-validate target), or
- **(b)** Declare the agentsubstrate backend out-of-runtime, retain the
  `ErrContractUnpinned` seam, and keep `inhouse` the sole live backend until an
  external non-kagent runtime exists.

## Decision: (b) — out-of-runtime / deferred

The concrete `Upstream` target is **deferred**. The agentsubstrate backend has no
distinct runtime to launch against today. `inhouse` (= our batch/v1 substrate
behind agentgateway) remains the sole live backend; the `ErrContractUnpinned`
seam is retained as the honest "no external runtime yet" signal. When an external
non-kagent runtime exists, exactly one concrete `Upstream` impl drops in here with
no caller change — the adapter is already shaped and tested for that day.

This is a definitive engineering pin made under the granted authority, **not** a
request for the board to choose.

## Why not (a) — the inhouse-equivalence argument

This is the crux, and it is a code fact, not a preference:

```
inhouse:         SubstrateClient ─▶ agentgateway ─▶ substrate /v1/actors  (our batch/v1 Jobs)
agentsubstrate(a): Upstream impl ─▶ SubstrateClient ─▶ agentgateway ─▶ substrate /v1/actors
```

The `inhouse` backend already is "our co-located batch/v1 substrate behind
agentgateway" — `dispatch.SubstrateClient` targets exactly the `/v1/actors`
contract (`app/internal/substrate`). Pointing the agentsubstrate `Upstream` at the
same `/v1/actors` makes it **`inhouse` with a second DTO-translation layer** — the
same runtime, reached twice:

1. **Zero added capability.** Both paths launch the identical media-actor Job on
   the identical substrate. The adapter's distinct purpose — absorb an *external*
   upstream's impedance behind an anti-corruption boundary (ISI-8429 §6.3 inv.1) —
   has nothing to absorb when the "upstream" is our own control plane.
2. **A lossy, pointless round-trip.** `Adapter.Spawn` deliberately flattens the
   work-order into a `WORKORDER_*` env map (the shape a generic container-launcher
   upstream consumes). Our substrate instead takes a *structured* `WorkOrder` and
   builds that env itself inside the Job. An `Upstream` targeting our substrate
   would have to **un-flatten** the env (string keys, `Atoi` on the issue number)
   back into a `substrate.SpawnRequest` — re-deriving data we already had — only to
   re-hit a client (`SubstrateClient`) that already exists and is already tested.
3. **A misleading parity green.** The ISI-8536 gate compares `agentsubstrate` vs
   `inhouse` for functional parity. If both resolve to the same `/v1/actors`
   runtime, the gate compares a thing to itself through two translation layers —
   tautologically passing, proving nothing about a real external runtime. A green
   there would read as "adoption works" when it means "our substrate works, wrapped
   twice."
4. **Nothing is de-risked.** The port→`LaunchSpec`→`Upstream` translation is
   already covered by `agentsubstrate_test.go` (scripted `fakeUpstream`); the
   HTTP-to-our-substrate leg is already covered by `inhouse` + `SubstrateClient`
   tests. Wiring to our own substrate exercises no untested code.
5. **The abstraction is not even in the live path yet.** `NewDispatcher`/
   `BackendConfig` are defined and tested but not wired into `main()`; the
   production dispatch path still uses `SubstrateClient` directly. So `inhouse` is
   already the de facto sole backend — (b) formalizes a state that is already true.

A pragmatic architecture does not ship two code paths to one backend for no
capability gain. That is the opposite of boring, simple, and maintainable.

## Why the prerequisite is genuinely absent (not a punt)

- **ISI-8429 verdict (board-accepted):** upstream Agent Substrate exposes no
  non-kagent run contract. agentgateway is a proxy; kagent was the only runtime.
- **ISI-8534:** kagent was removed. The one external runtime the adapter was built
  to adopt no longer exists.

So "wire against an external non-kagent runtime" has no target through no fault of
this adapter. The board's "adoption on" directive (ISI-8430) is a *goal* gated on a
*prerequisite* — an external non-kagent runtime — that does not exist and is not
ours to manufacture. Faking it by wrapping our own substrate would be indirection
masquerading as adoption. The honest status: the adapter is fully built and ready;
the final wire is blocked on an external runtime that isn't there.

## What this means for the dependent workstreams

- **ISI-8539 (WS-5 deploy/GitOps)** has no distinct live-validate target: its named
  target (our co-located substrate behind agentgateway) *is* the `inhouse` backend,
  already deployed and validated. WS-5's agentsubstrate deploy is deferred to the
  same prerequisite — an external non-kagent runtime — rather than deploying a
  second path to the same substrate.
- **ISI-8536 (benchmark gate)** stays as a re-triggerable gate, re-run when a real
  external backend exists; it is not meaningfully exercisable against our own
  substrate.
- **`inhouse`** is unchanged: default, permanent fallback, and sole live backend.

## The drop-in, when the day comes

Add one type implementing `agentsubstrate.Upstream` (`Launch`/`Poll`/`Reap`)
against the real external runtime's API, set it on `BackendConfig.Upstream`, and
flip `BackendConfig.Backend` to `agentsubstrate` by config. No caller changes; the
`ErrContractUnpinned` path simply stops being reached. The adapter, the gate, and
the deploy workstream were all shaped for exactly this swap.
