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

| `BackendConfig.Backend` | Result |
|---|---|
| `""` (unset) | **inhouse** — the default |
| `"inhouse"` | inhouse (requires `SubstrateEndpoint`) |
| `"agentsubstrate"` | agentsubstrate adapter (requires a pinned `Upstream`; see §4) |
| anything else | **error** — unknown backend is loud, never a silent fallback |

Key invariants (asserted by `app/internal/dispatch/backend_test.go`):

- Empty backend ⇒ inhouse (`default is inhouse`).
- inhouse without a `SubstrateEndpoint` is a startup error, not a silent no-op.
- An unknown backend name (`"kagent"`, typos) is a startup error.
- Selecting `agentsubstrate` with a nil `Upstream` returns `port.ErrContractUnpinned`
  on every verb — honest and loud, never a silent drop
  (`TestAgentSubstrateBackend_UnpinnedIsLoud`).

## 2. Falling back to in-house

Because `inhouse` is the default, falling back is the absence of an override:

1. Remove/clear the `agentsubstrate` backend selector in the dispatcher config
   (set `Backend` to `""` or `"inhouse"`).
2. Ensure `SubstrateEndpoint` points at the live in-house substrate control plane
   (the agentgateway front door → `app/internal/substrate` `/v1/actors`).
3. Roll the dispatcher. No code change, no image rebuild — the in-house image is
   always present and current (§3).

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

## 4. Demotion from default — deliberately NOT done yet

WS-8's headline ("default to agentsubstrate") is **gated** and has not been executed.
Flipping the default today would route the entire dispatch path into
`ErrContractUnpinned`. The demotion only becomes safe once ALL of the following hold —
owned by epic ISI-8430:

- **Benchmark gate = GO.** ISI-8536 currently stands at **NO-GO**.
- **Upstream run contract pinned.** `BackendConfig.Upstream` is nil until ISI-8429
  pins a concrete non-kagent run contract; ISI-8568 left the concrete `Upstream` wire
  **deferred/out-of-runtime**, so agentsubstrate has no live target.
- **A stable cutover (WS-7 / ISI-8541).** WS-7 resolved as a *decision to withhold the
  flip*, not as a cutover. Default stays `inhouse`.

When those clear, demotion is a one-line config change (dispatcher `Backend:
"agentsubstrate"` with a real `Upstream`) plus pruning of any deploy wiring that then
duplicates the agentsubstrate path — **not** a deletion of the in-house code or image.
Until then this runbook is the fallback-of-record and `inhouse` remains the default.
