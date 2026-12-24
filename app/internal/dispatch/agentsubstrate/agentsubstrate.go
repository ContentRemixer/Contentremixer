// Package agentsubstrate is the anti-corruption adapter that implements the
// frozen dispatch port (ISI-8429 §6.1) on top of the upstream Agent Substrate.
//
// It is the ONE place in the tree permitted to import upstream types (ISI-8429
// §6.3 invariant 1). Everything upstream-specific — whatever CRD/HTTP/CLI the
// upstream run contract turns out to be — lives behind the Upstream seam below
// and is translated to/from the backend-agnostic port DTOs here, so an upstream
// breaking change is confined to this package and never reaches callers.
//
// Build status (ISI-8536 / ISI-8430 WS-2):
//   - The adapter STRUCTURE is complete and compiles: every port verb maps its
//     DTO onto an Upstream call and maps the response back. This is the thin,
//     swappable adapter the board asked for.
//   - The upstream wire is NOT filled, because the upstream non-kagent run
//     contract is not yet pinned (ISI-8429 re-pin — the standing blocker on epic
//     ISI-8430). With no Upstream wired, every verb returns
//     port.ErrContractUnpinned — an honest, first-class signal, never a silent
//     no-op. When ISI-8429 pins the contract, exactly ONE concrete Upstream impl
//     drops in here and the adapter goes live with no caller change.
package agentsubstrate

import (
	"context"
	"fmt"

	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch/port"
)

// Upstream is the minimal surface the upstream Agent Substrate must expose for
// this adapter to translate onto — the EXACT contract ISI-8429 must pin: launch
// a containerized workload, poll its run state, reap it. It is deliberately our
// shape (ISI-8429 §6.3 invariant 2); the concrete impl that knows the real
// upstream types is the only thing that changes when the contract lands.
//
// This is the adapter's one external dependency. Keeping it an interface is what
// makes the upstream swappable and the adapter unit-testable without a cluster.
type Upstream interface {
	// Launch starts one containerized workload from spec and returns an opaque
	// upstream run id.
	Launch(ctx context.Context, spec LaunchSpec) (runID string, err error)
	// Poll returns the current run state for an upstream run id.
	Poll(ctx context.Context, runID string) (RunState, error)
	// Reap deletes an upstream run (idempotent).
	Reap(ctx context.Context, runID string) error
}

// LaunchSpec is the adapter's translation of a port.SpawnRequest into the
// upstream's terms — image + work-order env + the per-run projections (token,
// scratch, resources, Option-B result callback) the upstream must apply to the
// launched workload. It carries OUR shape; the Upstream impl maps it to the real
// upstream request. The callback endpoint/token stay ours (ISI-8125 Option B):
// the adapter must ensure the upstream projects them into the workload, and must
// NOT route the result through an upstream agent/A2A terminal (gate row F4).
type LaunchSpec struct {
	Image          string
	ActorTemplate  string
	Skill          string
	ImageModel     string
	Env            map[string]string // WORKORDER_* work-order env (gate rows F1)
	TokenSecretRef *port.SecretRef   // per-repo GITHUB_TOKEN by reference (F5)
	WorkerSelector map[string]string
	// Scratch (F6) and actorResources (F7, ISI-8426) are backend-applied
	// invariants: the Upstream impl MUST project a size-bounded scratch volume
	// and 1 vCPU / 1536Mi onto the workload. They are not port DTO fields; the
	// adapter asserts them here so the gate can verify them per backend.
	ScratchRequired bool
	CPURequest      string
	MemoryRequest   string
}

// RunState is the upstream's run status mapped toward the port's State enum.
type RunState struct {
	State  port.State
	Phase  string
	Result *port.Result
	Error  string
}

// Adapter implements port.Dispatcher against the upstream Agent Substrate.
// A nil Upstream means the contract is not yet pinned (ISI-8429); in that mode
// every verb returns port.ErrContractUnpinned.
type Adapter struct {
	// Upstream is the pinned upstream client (the only upstream-aware code).
	// Nil until ISI-8429 pins the run contract.
	Upstream Upstream
	// ResultCallbackEndpoint / ResultCallbackToken are the Option-B callback the
	// adapter must have the upstream project into the workload (F4). They travel
	// as a SecretRef into the pod, never as a literal to the upstream API.
	ResultCallbackToken *port.SecretRef
}

var _ port.Dispatcher = (*Adapter)(nil)

// Backend implements port.Dispatcher.
func (*Adapter) Backend() string { return port.BackendAgentSubstrate }

// Spawn translates the port request into a LaunchSpec and launches it upstream.
func (a *Adapter) Spawn(ctx context.Context, req port.SpawnRequest) (port.SpawnResponse, error) {
	if a.Upstream == nil {
		return port.SpawnResponse{}, port.ErrContractUnpinned
	}
	spec := LaunchSpec{
		Image:         req.Image,
		ActorTemplate: req.ActorTemplate,
		Skill:         req.Skill,
		ImageModel:    req.ImageModel,
		Env: map[string]string{
			"ACTOR_TEMPLATE":          req.ActorTemplate,
			"WORKORDER_REPO":          req.WorkOrder.Repo,
			"WORKORDER_ISSUE":         fmt.Sprintf("%d", req.WorkOrder.IssueNumber),
			"WORKORDER_SOURCE_PATH":   req.WorkOrder.Inputs.SourcePath,
			"WORKORDER_NOTES":         req.WorkOrder.Inputs.Notes,
			"WORKORDER_INPUT_FORMAT":  req.WorkOrder.Inputs.InputFormat,
			"WORKORDER_OUTPUT_FORMAT": req.WorkOrder.Inputs.OutputFormat,
		},
		TokenSecretRef:  req.TokenSecretRef,
		WorkerSelector:  req.WorkerSelector,
		ScratchRequired: true,
		CPURequest:      "1",
		MemoryRequest:   "1536Mi",
	}
	runID, err := a.Upstream.Launch(ctx, spec)
	if err != nil {
		return port.SpawnResponse{}, fmt.Errorf("agentsubstrate: launch upstream workload: %w", err)
	}
	return port.SpawnResponse{ActorID: runID, State: port.StateRunning}, nil
}

// Status polls the upstream run and maps it back onto the port state machine.
func (a *Adapter) Status(ctx context.Context, actorID string) (port.StatusResponse, error) {
	if a.Upstream == nil {
		return port.StatusResponse{}, port.ErrContractUnpinned
	}
	rs, err := a.Upstream.Poll(ctx, actorID)
	if err != nil {
		return port.StatusResponse{}, fmt.Errorf("agentsubstrate: poll upstream run %s: %w", actorID, err)
	}
	return port.StatusResponse{
		ActorID: actorID,
		State:   rs.State,
		Phase:   rs.Phase,
		Result:  rs.Result,
		Error:   rs.Error,
	}, nil
}

// Terminate reaps the upstream run (idempotent).
func (a *Adapter) Terminate(ctx context.Context, actorID string) error {
	if a.Upstream == nil {
		return port.ErrContractUnpinned
	}
	if err := a.Upstream.Reap(ctx, actorID); err != nil {
		return fmt.Errorf("agentsubstrate: reap upstream run %s: %w", actorID, err)
	}
	return nil
}

// Suspend is optional and not offered by the upstream run contract scope.
func (a *Adapter) Suspend(ctx context.Context, actorID string) (port.SuspendResponse, error) {
	if a.Upstream == nil {
		return port.SuspendResponse{}, port.ErrContractUnpinned
	}
	return port.SuspendResponse{}, port.ErrUnsupported
}

// Resume is optional and not offered by the upstream run contract scope.
func (a *Adapter) Resume(ctx context.Context, actorID string, _ port.ResumeRequest) (port.ResumeResponse, error) {
	if a.Upstream == nil {
		return port.ResumeResponse{}, port.ErrContractUnpinned
	}
	return port.ResumeResponse{}, port.ErrUnsupported
}
