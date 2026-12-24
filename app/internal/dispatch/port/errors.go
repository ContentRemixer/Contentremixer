package port

import "errors"

// ErrUnsupported is returned by a Dispatcher for an OPTIONAL verb (Suspend /
// Resume) it does not implement. Callers on the media critical path never invoke
// those verbs, so a backend that cannot snapshot is still fully gate-eligible.
var ErrUnsupported = errors.New("dispatch: operation not supported by this backend")

// ErrContractUnpinned is returned by the agentsubstrate backend while the
// upstream Agent Substrate run contract is not yet pinned (ISI-8429 re-pin,
// the standing blocker on epic ISI-8430). It is a FIRST-CLASS, honest signal —
// the adapter scaffold compiles and satisfies the port, but cannot translate a
// verb onto an upstream that exposes no non-kagent launch+status+result surface
// yet. Selecting the agentsubstrate backend before the re-pin surfaces this,
// never a silent no-op; callers fall back to the inhouse backend.
var ErrContractUnpinned = errors.New("dispatch: agentsubstrate upstream run contract not yet pinned (ISI-8429)")
