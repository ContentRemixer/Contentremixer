package execmem

import "context"

// NoOp is the execution-memory port for an unconfigured deployment: Record and
// Resume/Recall are inert, and the optional verbs report ErrUnsupported. It lets
// a harness depend on Memory unconditionally and behave exactly as it did before
// the seam existed when MemKeys is not wired (MEMKEYS_* unset) — the same
// best-effort posture the underlying client takes on an outage.
type NoOp struct{}

var _ Memory = NoOp{}

// Record is inert and returns an empty ref.
func (NoOp) Record(context.Context, Scope, Entry) (EntryRef, error) { return "", nil }

// Resume reports no checkpoint.
func (NoOp) Resume(context.Context, Scope, string) (*Checkpoint, error) { return nil, nil }

// Recall returns nothing.
func (NoOp) Recall(context.Context, Query) ([]Entry, error) { return nil, nil }

// Search is unsupported.
func (NoOp) Search(context.Context, Scope, string, int) ([]Hit, error) {
	return nil, ErrUnsupported
}

// Trace is unsupported.
func (NoOp) Trace(context.Context, NodeRef, TraceSpec) (Subgraph, error) {
	return Subgraph{}, ErrUnsupported
}
