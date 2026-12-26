// Package agentsubstrate is the anti-corruption adapter that implements the
// frozen dispatch port (ISI-8429 §6.1) on top of the upstream Agent Substrate.
//
// It is the ONE place in the tree permitted to import upstream types (ISI-8429
// §6.3 invariant 1). Everything upstream-specific — whatever CRD/HTTP/CLI the
// upstream run contract turns out to be — lives behind the Upstream seam below
// and is translated to/from the backend-agnostic port DTOs here, so an upstream
// breaking change is confined to this package and never reaches callers.
//
// Build status (ISI-8538 / ISI-8430 WS-2..WS-4):
//   - The adapter STRUCTURE + the full backend-agnostic translation layer are
//     complete and compile: every port verb maps its DTO onto an Upstream call;
//     Spawn assembles the entire frozen data contract (ISI-8537 §1.1) the upstream
//     must apply to the launched workload — work-order env, model env, the
//     publish-free Option-B result callback (SUBSTRATE_RESULT_ENDPOINT/TOKEN), the
//     per-repo GITHUB_TOKEN SecretRef (F5), scratch (F6) and actorResources
//     (F7, ISI-8426). None of that depends on the upstream's concrete types; it is
//     OUR shape (invariant 2).
//   - The upstream WIRE is NOT filled, because there is no external runtime to
//     launch against: ISI-8429 found upstream Agent Substrate exposes no non-kagent
//     run contract, and ISI-8534 removed kagent (the only runtime it had). The
//     ISI-8568 pin is therefore "deferred" — the concrete Upstream target is
//     out-of-runtime until an external non-kagent runtime exists; pointing it at
//     our own batch/v1 substrate would only be the inhouse backend with extra
//     indirection (rationale: docs/design/isi-8568-agentsubstrate-upstream-pin.md).
//     With no Upstream wired, every verb returns port.ErrContractUnpinned — an
//     honest, first-class signal, never a silent no-op; inhouse is the sole live
//     backend and permanent fallback. When an external runtime lands, exactly ONE
//     concrete Upstream impl drops in here (translating this LaunchSpec onto the
//     real upstream request and mapping its run handle to/from our actor id) and
//     the adapter goes live with no caller change.
package agentsubstrate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch/port"
)

// Upstream is the minimal surface the upstream Agent Substrate must expose for
// this adapter to translate onto — the EXACT contract ISI-8429 must pin: launch
// a containerized workload under an id WE choose, poll its run state, reap it. It
// is deliberately our shape (ISI-8429 §6.3 invariant 2); the concrete impl that
// knows the real upstream types is the only thing that changes when the contract
// lands, and it is where any upstream-handle ↔ our-actor-id mapping is absorbed
// (invariant 1) if the real upstream cannot accept a caller-supplied id.
//
// This is the adapter's one external dependency. Keeping it an interface is what
// makes the upstream swappable and the adapter unit-testable without a cluster.
type Upstream interface {
	// Launch starts one containerized workload from spec. The workload is
	// identified by spec.ActorID (the adapter owns identity — see Adapter.newID);
	// the upstream MUST honour that id for the subsequent Poll/Reap. Option-B
	// result capture is out-of-band (the workload calls our control plane back,
	// not the upstream — gate row F4), so Launch returns no id of its own.
	Launch(ctx context.Context, spec LaunchSpec) error
	// Poll returns the current run state for one of our actor ids.
	Poll(ctx context.Context, actorID string) (RunState, error)
	// Reap deletes an upstream run (idempotent).
	Reap(ctx context.Context, actorID string) error
}

// LaunchSpec is the adapter's translation of a port.SpawnRequest into the
// upstream's terms — image + work-order/model env + the per-run projections
// (secret env, scratch, resources) the upstream must apply to the launched
// workload. It carries OUR shape; the Upstream impl maps it to the real upstream
// request.
//
// The Option-B result callback (ISI-8125) stays ours regardless of backend: the
// workload POSTs its terminal Result to SUBSTRATE_RESULT_ENDPOINT (a route on our
// control plane, keyed by ActorID) authenticated by SUBSTRATE_RESULT_TOKEN. Those
// travel in Env / SecretEnv below; the adapter MUST NOT route the result through
// an upstream agent/A2A terminal (gate row F4).
type LaunchSpec struct {
	// ActorID is the adapter-owned run identity. It is baked into the workload env
	// (ACTOR_ID) and into the result-callback URL before launch, so the upstream
	// cannot assign it; the upstream honours it for Poll/Reap.
	ActorID       string
	Image         string
	ActorTemplate string
	Skill         string
	ImageModel    string
	// Env is the plain (non-secret) work-order + model + result-endpoint env the
	// upstream projects onto the workload (gate rows F1).
	Env map[string]string
	// SecretEnv projects secret-backed env by reference, never as a literal on the
	// wire (gate rows F4 result token / F5 per-repo GITHUB_TOKEN / model-gateway
	// key). Env name → the Secret key to project. The Upstream impl renders each as
	// the upstream's native secret projection.
	SecretEnv      map[string]port.SecretRef
	WorkerSelector map[string]string
	// Scratch (F6) and actorResources (F7, ISI-8426) are backend-applied
	// invariants: the Upstream impl MUST project a size-bounded scratch volume and
	// 1 vCPU / 1536Mi onto the workload. They are not port DTO fields; the adapter
	// asserts them here so the gate can verify them per backend.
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
	// ResultEndpoint is the base control-plane URL the workload calls back to
	// report its terminal Result (ISI-8125 Option B), e.g.
	// "http://substrate-control-plane.contentremixer.svc:8080". Empty omits the
	// callback env — the run then has no result capture (walking-skeleton parity
	// with the inhouse backend's own empty-endpoint degrade).
	ResultEndpoint string
	// ResultTokenSecretRef projects the shared control-plane bearer into the
	// workload as SUBSTRATE_RESULT_TOKEN so its /result POST is accepted (F4). Nil
	// omits it (the endpoint then rejects the callback — fail-closed).
	ResultTokenSecretRef *port.SecretRef
	// LiteLLMEndpoint is the LiteLLM gateway origin the media actor's graphic skill
	// generates illustrations through (ISI-8302), injected as the plain
	// LITELLM_ENDPOINT env. Empty omits it so the skill falls back to the captioned
	// card (fail safe) — exact parity with the inhouse runtime.
	LiteLLMEndpoint string
	// LiteLLMAPIKeySecretRef projects the gateway API key as LITELLM_API_KEY by
	// reference. Nil omits it.
	LiteLLMAPIKeySecretRef *port.SecretRef
	// IDFunc generates the adapter-owned actor id. Nil => a crypto/rand hex id.
	// A deterministic func is injected in tests.
	IDFunc func() string
}

var _ port.Dispatcher = (*Adapter)(nil)

// Backend implements port.Dispatcher.
func (*Adapter) Backend() string { return port.BackendAgentSubstrate }

// newID returns the adapter-owned actor id. Identity is ours (not the upstream's)
// because Option B bakes the result-callback URL into the workload env BEFORE
// launch, keyed by this id — the upstream cannot assign an id that already has to
// be on the wire.
func (a *Adapter) newID() string {
	if a.IDFunc != nil {
		return a.IDFunc()
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing is catastrophic and vanishingly rare; surface a
		// recognizable prefix rather than a silent empty id.
		return "act_randfail"
	}
	return "act_" + hex.EncodeToString(b[:])
}

// Spawn translates the port request into a LaunchSpec and launches it upstream.
func (a *Adapter) Spawn(ctx context.Context, req port.SpawnRequest) (port.SpawnResponse, error) {
	if a.Upstream == nil {
		return port.SpawnResponse{}, port.ErrContractUnpinned
	}
	actorID := a.newID()

	// Work-order travels as container env, never an agent spec (invariant 2 / F1).
	// ACTOR_ID is ours and also keys the Option-B callback route below.
	env := map[string]string{
		"ACTOR_ID":                actorID,
		"ACTOR_TEMPLATE":          req.ActorTemplate,
		"WORKORDER_REPO":          req.WorkOrder.Repo,
		"WORKORDER_ISSUE":         strconv.Itoa(req.WorkOrder.IssueNumber),
		"WORKORDER_SOURCE_PATH":   req.WorkOrder.Inputs.SourcePath,
		"WORKORDER_NOTES":         req.WorkOrder.Inputs.Notes,
		"WORKORDER_INPUT_FORMAT":  req.WorkOrder.Inputs.InputFormat,
		"WORKORDER_OUTPUT_FORMAT": req.WorkOrder.Inputs.OutputFormat,
		// MemoryRef is a reference only (ADR-4) — the workload re-grounds itself.
		"MEMORY_OWNER":   req.MemoryRef.Owner,
		"MEMORY_PERSONA": req.MemoryRef.Persona,
	}
	// Model env (ISI-8302): the per-actor graphic model alias + the gateway origin
	// the skill generates through. Each omitted when unset so the skill fails safe
	// to the captioned card — exact parity with the inhouse runtime.
	if req.ImageModel != "" {
		env["MEDIA_IMAGE_MODEL"] = req.ImageModel
	}
	if a.LiteLLMEndpoint != "" {
		env["LITELLM_ENDPOINT"] = a.LiteLLMEndpoint
	}
	// Option-B result callback (ISI-8125): tell the workload where to POST its
	// terminal Result on OUR control plane, keyed by our actor id. The result
	// never routes through an upstream agent/A2A terminal (F4).
	if a.ResultEndpoint != "" {
		env["SUBSTRATE_RESULT_ENDPOINT"] = strings.TrimRight(a.ResultEndpoint, "/") + "/v1/actors/" + actorID + "/result"
	}

	// Secret-backed env, projected by reference, never as a literal (F4/F5).
	secretEnv := map[string]port.SecretRef{}
	if req.TokenSecretRef != nil {
		secretEnv["GITHUB_TOKEN"] = *req.TokenSecretRef
	}
	if a.ResultTokenSecretRef != nil {
		secretEnv["SUBSTRATE_RESULT_TOKEN"] = *a.ResultTokenSecretRef
	}
	if a.LiteLLMAPIKeySecretRef != nil {
		secretEnv["LITELLM_API_KEY"] = *a.LiteLLMAPIKeySecretRef
	}

	spec := LaunchSpec{
		ActorID:        actorID,
		Image:          req.Image,
		ActorTemplate:  req.ActorTemplate,
		Skill:          req.Skill,
		ImageModel:     req.ImageModel,
		Env:            env,
		SecretEnv:      secretEnv,
		WorkerSelector: req.WorkerSelector,
		// actorResources (ISI-8426): 1 vCPU / 1536Mi + a scratch volume (F6/F7).
		ScratchRequired: true,
		CPURequest:      "1",
		MemoryRequest:   "1536Mi",
	}
	if err := a.Upstream.Launch(ctx, spec); err != nil {
		return port.SpawnResponse{}, fmt.Errorf("agentsubstrate: launch upstream workload: %w", err)
	}
	return port.SpawnResponse{ActorID: actorID, State: port.StateRunning}, nil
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
