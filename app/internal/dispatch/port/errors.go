package port

import "errors"

// ErrUnsupported is returned by a Dispatcher for an OPTIONAL verb (Suspend /
// Resume) it does not implement. Callers on the media critical path never invoke
// those verbs, so a backend that cannot snapshot is still fully gate-eligible.
var ErrUnsupported = errors.New("dispatch: operation not supported by this backend")

// ErrContractUnpinned is returned by the agentsubstrate backend because it has
// no external runtime to launch against. It is a FIRST-CLASS, honest signal — the
// adapter compiles and satisfies the port, but cannot translate a verb onto an
// upstream that does not exist: ISI-8429 found upstream Agent Substrate exposes no
// non-kagent run contract (agentgateway is a proxy; kagent was the only runtime),
// and ISI-8534 then removed kagent. The ISI-8568 pin is therefore "deferred": the
// concrete Upstream target is out-of-runtime until an external non-kagent runtime
// exists — pointing it at our own substrate would only be the inhouse backend with
// extra indirection. Selecting agentsubstrate surfaces this, never a silent no-op;
// inhouse is the sole live backend and permanent fallback. When an external runtime
// lands, one concrete Upstream impl drops in and this path stops being reached.
var ErrContractUnpinned = errors.New("dispatch: agentsubstrate upstream run contract not yet pinned — no external non-kagent runtime (ISI-8429/ISI-8534/ISI-8568)")
