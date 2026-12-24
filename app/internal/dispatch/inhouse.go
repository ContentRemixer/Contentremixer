package dispatch

import (
	"context"

	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch/port"
)

// InhouseDispatcher binds our batch/v1-Job substrate (the live SubstrateClient →
// app/internal/substrate) to the frozen dispatch port (ISI-8429 §6.1). It is the
// REFERENCE implementation of the contract: the thing that defines "correct" for
// the ISI-8536 benchmark gate, the live default, and the permanent fallback
// (ISI-8429 §6.4).
//
// It is a 1:1 translation between the port DTOs and the SubstrateClient wire
// types (which stay unexported to the package — the port is the public shape).
// Because the port shape was frozen to MATCH this existing contract, the
// translation is mechanical and carries no impedance; the impedance lives only
// in the agentsubstrate adapter.
type InhouseDispatcher struct {
	Client *SubstrateClient
}

var _ port.Dispatcher = (*InhouseDispatcher)(nil)

// NewInhouseDispatcher wraps a SubstrateClient as a port.Dispatcher.
func NewInhouseDispatcher(c *SubstrateClient) *InhouseDispatcher {
	return &InhouseDispatcher{Client: c}
}

// Backend implements port.Dispatcher.
func (*InhouseDispatcher) Backend() string { return port.BackendInhouse }

// Spawn implements port.Dispatcher.
func (d *InhouseDispatcher) Spawn(ctx context.Context, req port.SpawnRequest) (port.SpawnResponse, error) {
	in := spawnRequest{
		ActorTemplate: req.ActorTemplate,
		Image:         req.Image,
		Skill:         req.Skill,
		ImageModel:    req.ImageModel,
		WorkOrder: workOrder{
			Repo:        req.WorkOrder.Repo,
			IssueNumber: req.WorkOrder.IssueNumber,
			Inputs: inputs{
				SourcePath:   req.WorkOrder.Inputs.SourcePath,
				Notes:        req.WorkOrder.Inputs.Notes,
				InputFormat:  req.WorkOrder.Inputs.InputFormat,
				OutputFormat: req.WorkOrder.Inputs.OutputFormat,
			},
		},
		MemoryRef:      memoryRef{Owner: req.MemoryRef.Owner, Persona: req.MemoryRef.Persona},
		WorkerSelector: req.WorkerSelector,
		TokenSecretRef: toWireSecretRef(req.TokenSecretRef),
	}
	out, err := d.Client.Spawn(ctx, in)
	if err != nil {
		return port.SpawnResponse{}, err
	}
	return port.SpawnResponse{ActorID: out.ActorID, State: port.State(out.State)}, nil
}

// Status implements port.Dispatcher.
func (d *InhouseDispatcher) Status(ctx context.Context, actorID string) (port.StatusResponse, error) {
	out, err := d.Client.Status(ctx, actorID)
	if err != nil {
		return port.StatusResponse{}, err
	}
	return port.StatusResponse{
		ActorID: out.ActorID,
		State:   port.State(out.State),
		Phase:   out.Phase,
		Result:  toPortResult(out.Result),
		Error:   out.Error,
	}, nil
}

// Terminate implements port.Dispatcher.
func (d *InhouseDispatcher) Terminate(ctx context.Context, actorID string) error {
	return d.Client.Terminate(ctx, actorID)
}

// Suspend implements port.Dispatcher.
func (d *InhouseDispatcher) Suspend(ctx context.Context, actorID string) (port.SuspendResponse, error) {
	out, err := d.Client.Suspend(ctx, actorID)
	if err != nil {
		return port.SuspendResponse{}, err
	}
	return port.SuspendResponse{ActorID: out.ActorID, State: port.State(out.State), SnapshotID: out.SnapshotID}, nil
}

// Resume implements port.Dispatcher.
func (d *InhouseDispatcher) Resume(ctx context.Context, actorID string, req port.ResumeRequest) (port.ResumeResponse, error) {
	out, err := d.Client.Resume(ctx, actorID, resumeRequest{
		MemoryRef: memoryRef{Owner: req.MemoryRef.Owner, Persona: req.MemoryRef.Persona},
	})
	if err != nil {
		return port.ResumeResponse{}, err
	}
	return port.ResumeResponse{ActorID: out.ActorID, State: port.State(out.State)}, nil
}

func toWireSecretRef(r *port.SecretRef) *SecretRef {
	if r == nil {
		return nil
	}
	return &SecretRef{Name: r.Name, Key: r.Key}
}

func toPortResult(r *result) *port.Result {
	if r == nil {
		return nil
	}
	return &port.Result{PRURL: r.PRURL, AssetURL: r.AssetURL}
}
