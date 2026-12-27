# In-house substrate: permanent fallback & reference implementation

**Issue:** ISI-8542 (WS-8, epic ISI-8430) · **Status of flip:** NOT performed — see §4.

The in-house `batch/v1`-Job substrate (`app/internal/substrate`, `app/cmd/substrate`,
driven through `app/internal/dispatch/inhouse.go`) is **not** being deleted. Per the
board-ruled run contract (ISI-8429 §6.4) it is kept as:

1. the **permanent fallback** backend, and
2. the **reference implementation** of the frozen dispatch port — the thing the
   ISI-8536 benchmark gate measures "correct" against.

This runbook documents how backend selection works, how to fall back, and the exact
conditions under which `inhouse` would be demoted from default. It does **not** change
any default: today and until the preconditions in §4 are met, `inhouse` is the live
default.

## 1. Backend selection (config, not code)

Selection lives entirely in `dispatch.BackendConfig` → `dispatch.NewDispatcher`
(`app/internal/dispatch/backend.go`). Callers hold a `port.Dispatcher` and never learn
which backend satisfied it, so switching is a config change, never a caller change.

**The live selector is the `DISPATCH_BACKEND` environment variable** (ISI-8602 WS-7).
`app/cmd/main.go` reads it and builds the fulfillment media dispatcher via
`dispatch.NewDispatcher(BackendConfig{Backend: $DISPATCH_BACKEND, SubstrateEndpoint:
…})`. The recycle media path (`SubstrateStrategy`) is pinned to the inhouse dispatcher
explicitly and is **not** flipped by this var — only the fulfillment (design/video)
path is. Both backends target our own `/v1/actors` control plane, so the agentsubstrate
flip adds zero new capability today; its value is production-validating the port/adapter
seam (ISI-8536 gate = GO, wire-parity).

| `DISPATCH_BACKEND` / `BackendConfig.Backend` | Result |
|---|---|
| `""` (unset) | **inhouse** — the default |
| `"inhouse"` | inhouse (requires `SubstrateEndpoint`) |
| `"agentsubstrate"` | agentsubstrate adapter, pinned onto our `/v1/actors` via `SubstrateUpstream` (ISI-8581) when `SubstrateEndpoint` is set |
| anything else | **error** — unknown backend is loud; `main.go` fails the media path closed (design rows park) rather than silently dropping |

Key invariants (asserted by `app/internal/dispatch/backend_test.go`):

- Empty backend ⇒ inhouse (`default is inhouse`).
- inhouse without a `SubstrateEndpoint` is a startup error, not a silent no-op.
- An unknown backend name (`"kagent"`, typos) is a startup error.
- Selecting `agentsubstrate` with a nil `Upstream` returns `port.ErrContractUnpinned`
  on every verb — honest and loud, never a silent drop
  (`TestAgentSubstrateBackend_UnpinnedIsLoud`).

## 2. Falling back to in-house

Because `inhouse` is the default, falling back is the absence of an override:

1. Unset `DISPATCH_BACKEND` (or set it to `inhouse`) on the operator/dispatcher
   Deployment — e.g. remove the env entry from the deploy overlay and `kubectl apply`,
   or `kubectl set env deploy/<operator> DISPATCH_BACKEND-`.
2. Ensure `SUBSTRATE_ENDPOINT` points at the live in-house substrate control plane
   (the agentgateway front door → `app/internal/substrate` `/v1/actors`).
3. Roll the dispatcher (rollout restart). No code change, no image rebuild — the
   in-house image is always present and current (§3).

This is the **rollback** for the §4 flip: a single env removal + rollout, seconds to
apply, no image rebuild.

The in-house path has no dependency on any upstream agent-substrate deployment, so it
is a clean failure domain: if agentsubstrate is unreachable or unpinned, reverting the
config restores a fully-working dispatch path.

## 3. Keeping the code & image buildable (permanent)

The in-house substrate must stay buildable even while it is not the headline backend.
Minimal verification (module root is `app/`):

```
cd app
go build ./internal/dispatch/... ./cmd/substrate/... ./internal/substrate/...
go test  ./internal/dispatch/ -run 'TestNewDispatcher|TestInhouse|TestAgentSubstrate' -count=1
```

Both are green as of ISI-8542. CI builds and tests these packages on every change;
do not gate the in-house image build behind an agentsubstrate feature flag.

## 4. Demotion from default — gates CLEARED, flip is a deploy config change

All three preconditions are now satisfied (board approved the WS-7 flip on ISI-8577,
2026-12-27; executed under ISI-8602):

- **Benchmark gate = GO.** ISI-8536 re-run through the semconv-proxy/collector
  (ISI-8580) returned DeepEqual wire-parity **GREEN**.
- **Upstream run contract pinned.** ISI-8581 (PR #317) added `SubstrateUpstream`, which
  pins Launch/Poll/Reap onto our `/v1/actors` and retires `ErrContractUnpinned` for any
  configured `agentsubstrate` backend. `NewDispatcher` builds it automatically from
  `SubstrateEndpoint` when no `Upstream` is injected.
- **A stable cutover (WS-7 / ISI-8602).** The entrypoint is now wired: `app/cmd/main.go`
  selects the fulfillment media backend from `DISPATCH_BACKEND` (see §1). The default is
  still `inhouse` — landing the wiring changed **no** runtime behavior.

**Performing the flip** (after the E2E parallel-run validation on k8squad-test passes):

1. Set `DISPATCH_BACKEND=agentsubstrate` on the operator/dispatcher Deployment env and
   roll it. `SUBSTRATE_ENDPOINT` must already point at the live `/v1/actors` front door.
2. Drive a design/video review request end-to-end and confirm the asset is delivered.
3. Watch `contentremixer.dispatch.run.*{backend="agentsubstrate"}` — the WS-6
   `ObservingDispatcher` labels every run by backend, so the flip is visible on the
   existing dashboards with no new instrumentation.

**Roll back on ANY regression vs inhouse** (§2): unset `DISPATCH_BACKEND` and roll. The
in-house code and image are **never** deleted — they remain the permanent fallback and
the reference implementation for the gate.
