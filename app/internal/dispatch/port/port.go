// Package port is the frozen agent-substrate contract surface (ISI-8429 §6.1).
//
// It is the single boundary every dispatch backend implements and the only
// thing callers (dispatch, fulfillment, the actor images) are allowed to depend
// on. NOTHING upstream-specific — kagent Agent CRD, A2A sessions, ate.dev types,
// or any generic upstream HTTP shape — may appear in this package. That is the
// anti-corruption rule (ISI-8429 §6.3 invariant 1): an upstream breaking change
// must be absorbable inside one adapter package, never rippling to callers.
//
// Two backends sit behind this one port (ISI-8429 §6.4):
//
//   - inhouse        — our batch/v1-Job substrate; the live default and the
//     permanent fallback (ISI-8429 §6.4). The reference
//     implementation that DEFINES "correct" for the benchmark
//     gate (ISI-8536).
//   - agentsubstrate — the thin adapter onto the upstream Agent Substrate; the
//     ONLY package that knows the upstream API. Buildable as a
//     scaffold now; its upstream translation is gated on the
//     ISI-8429 run-contract re-pin.
//
// Selecting a backend is config, not a caller change.
package port

import "context"

// Dispatcher is the frozen contract surface (ISI-8429 §6.1). The verb set is
// imperative — "launch ONE containerized work-order, poll its state + terminal
// result, reap it" — deliberately OUR shape, not any upstream's (ISI-8429 §6.3
// invariant 2). Suspend/Resume are optional (snapshot/resume); they are not on
// the media critical path and a backend MAY return ErrUnsupported for them.
type Dispatcher interface {
	// Spawn launches exactly one containerized work-order and returns its id +
	// initial state.
	Spawn(ctx context.Context, req SpawnRequest) (SpawnResponse, error)
	// Status polls an actor's state, phase, and (once terminal) its Result.
	Status(ctx context.Context, actorID string) (StatusResponse, error)
	// Terminate reaps an actor (and any snapshot). It is idempotent: a second
	// call on an already-reaped actor is a no-op, not an error.
	Terminate(ctx context.Context, actorID string) error
	// Suspend snapshots execution state (OPTIONAL).
	Suspend(ctx context.Context, actorID string) (SuspendResponse, error)
	// Resume re-grounds and continues a suspended actor (OPTIONAL).
	Resume(ctx context.Context, actorID string, req ResumeRequest) (ResumeResponse, error)
	// Backend names the concrete backend ("inhouse" | "agentsubstrate") for
	// observability labelling. The run/transition/outcome signals (ISI-8323) are
	// emitted by our launcher above the port and are backend-agnostic; this label
	// lets the benchmark gate (ISI-8536) attribute them per backend.
	Backend() string
}

// Backend identifiers (the config-selectable values).
const (
	BackendInhouse        = "inhouse"
	BackendAgentSubstrate = "agentsubstrate"
)

// State is the backend-agnostic actor lifecycle enum (contract §3.2). Both
// backends MUST map their native state onto exactly these values — that
// equivalence is functional-parity rows F2 of the ISI-8536 gate.
type State string

const (
	StateRunning   State = "running"
	StateSuspended State = "suspended"
	StateSucceeded State = "succeeded"
	StateFailed    State = "failed"
	StateUnknown   State = "unknown"
)

// Terminal reports whether s is a terminal state (succeeded or failed).
func (s State) Terminal() bool { return s == StateSucceeded || s == StateFailed }

// SecretRef names a Kubernetes Secret key projected into the actor pod by
// reference (contract §3.1). The per-repo GITHUB_TOKEN and the Option-B result
// token cross the port as THIS reference, never as a literal on the wire —
// functional-parity rows F4/F5 of the gate.
type SecretRef struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// MemoryRef points a (resumable) actor at the external style layer (ADR-4). A
// reference only; the control plane never reads or snapshots memory bytes.
type MemoryRef struct {
	Owner   string `json:"owner,omitempty"`
	Persona string `json:"persona,omitempty"`
}

// Inputs is the work-order payload the actor renders from.
type Inputs struct {
	SourcePath   string `json:"sourcePath,omitempty"`
	Notes        string `json:"notes,omitempty"`
	InputFormat  string `json:"inputFormat,omitempty"`
	OutputFormat string `json:"outputFormat,omitempty"`
}

// WorkOrder identifies the repo/issue the actor acts on, plus its inputs.
type WorkOrder struct {
	Repo        string `json:"repo"`
	IssueNumber int    `json:"issueNumber"`
	Inputs      Inputs `json:"inputs"`
}

// SpawnRequest carries the work-order as env on a container IMAGE, never an
// agent spec (ISI-8429 §6.2). If a backend is agent-shaped, its adapter absorbs
// the impedance internally (ISI-8429 §6.3 invariant 2) — this shape does not
// bend to accommodate it.
//
// Backend-applied invariants NOT carried here (they are the backend's job, not
// the port's — keeping the port thin): the publish-free result callback
// (SUBSTRATE_RESULT_ENDPOINT/TOKEN, ISI-8125 Option B), the scratch volume, and
// actorResources (ISI-8426, 1 vCPU / 1536Mi). Each is a MUST the backend honours
// and the gate verifies (F4/F6/F7), but none belongs on the wire DTO.
type SpawnRequest struct {
	ActorTemplate  string            `json:"actorTemplate"`
	Image          string            `json:"image"`
	Skill          string            `json:"skill"`
	ImageModel     string            `json:"imageModel,omitempty"`
	WorkOrder      WorkOrder         `json:"workOrder"`
	MemoryRef      MemoryRef         `json:"memoryRef,omitempty"`
	WorkerSelector map[string]string `json:"workerSelector,omitempty"`
	// TokenSecretRef projects the per-repo GITHUB_TOKEN into the actor pod by
	// reference (F5). Nil => no token projected (smoke paths).
	TokenSecretRef *SecretRef `json:"tokenSecretRef,omitempty"`
}

// SpawnResponse is the launch acknowledgement.
type SpawnResponse struct {
	ActorID string `json:"actorId"`
	State   State  `json:"state"`
}

// Result is the terminal deliverable (contract §3.2). Exactly one field is set:
// PRURL for the recycle media actor's opened PR; AssetURL for the review-request
// media actor's generated illustration (ISI-8131).
type Result struct {
	PRURL    string `json:"prUrl,omitempty"`
	AssetURL string `json:"assetUrl,omitempty"`
}

// StatusResponse is one poll of an actor (contract §3.2).
type StatusResponse struct {
	ActorID string  `json:"actorId"`
	State   State   `json:"state"`
	Phase   string  `json:"phase"`
	Result  *Result `json:"result,omitempty"`
	Error   string  `json:"error,omitempty"`
}

// SuspendResponse acknowledges a snapshot (optional verb).
type SuspendResponse struct {
	ActorID    string `json:"actorId"`
	State      State  `json:"state"`
	SnapshotID string `json:"snapshotId"`
}

// ResumeRequest carries the re-ground source for a suspended actor (optional).
type ResumeRequest struct {
	MemoryRef MemoryRef `json:"memoryRef,omitempty"`
}

// ResumeResponse acknowledges a resume (optional verb).
type ResumeResponse struct {
	ActorID string `json:"actorId"`
	State   State  `json:"state"`
}
