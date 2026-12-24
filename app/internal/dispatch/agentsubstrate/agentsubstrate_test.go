package agentsubstrate

import (
	"context"
	"errors"
	"testing"

	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch/port"
)

// fakeUpstream is a scripted stand-in for the (not-yet-pinned) upstream Agent
// Substrate run contract. It lets us prove the adapter's translation is correct
// without a cluster or a real upstream.
type fakeUpstream struct {
	gotSpec   LaunchSpec
	runID     string
	runState  RunState
	reaped    int
	launchErr error
}

func (f *fakeUpstream) Launch(_ context.Context, spec LaunchSpec) (string, error) {
	f.gotSpec = spec
	if f.launchErr != nil {
		return "", f.launchErr
	}
	return f.runID, nil
}
func (f *fakeUpstream) Poll(_ context.Context, _ string) (RunState, error) { return f.runState, nil }
func (f *fakeUpstream) Reap(_ context.Context, _ string) error             { f.reaped++; return nil }

func TestAdapter_NilUpstream_ReturnsContractUnpinned(t *testing.T) {
	t.Parallel()
	a := &Adapter{} // Upstream nil => contract not pinned
	ctx := context.Background()

	if _, err := a.Spawn(ctx, port.SpawnRequest{}); !errors.Is(err, port.ErrContractUnpinned) {
		t.Fatalf("Spawn err = %v", err)
	}
	if _, err := a.Status(ctx, "x"); !errors.Is(err, port.ErrContractUnpinned) {
		t.Fatalf("Status err = %v", err)
	}
	if err := a.Terminate(ctx, "x"); !errors.Is(err, port.ErrContractUnpinned) {
		t.Fatalf("Terminate err = %v", err)
	}
	if _, err := a.Suspend(ctx, "x"); !errors.Is(err, port.ErrContractUnpinned) {
		t.Fatalf("Suspend err = %v", err)
	}
	if _, err := a.Resume(ctx, "x", port.ResumeRequest{}); !errors.Is(err, port.ErrContractUnpinned) {
		t.Fatalf("Resume err = %v", err)
	}
}

func TestAdapter_Spawn_TranslatesWorkOrderEnvAndToken(t *testing.T) {
	t.Parallel()
	up := &fakeUpstream{runID: "run-42"}
	a := &Adapter{Upstream: up}

	sp, err := a.Spawn(context.Background(), port.SpawnRequest{
		ActorTemplate: "media",
		Image:         "ghcr.io/x/media-actor@sha256:abc",
		WorkOrder: port.WorkOrder{Repo: "o/r", IssueNumber: 7, Inputs: port.Inputs{
			OutputFormat: "svg",
		}},
		TokenSecretRef: &port.SecretRef{Name: "gh", Key: "token"},
	})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if sp.ActorID != "run-42" || sp.State != port.StateRunning {
		t.Fatalf("Spawn response = %+v", sp)
	}
	// Work-order travels as container env (never an agent spec); gate row F1.
	if up.gotSpec.Env["WORKORDER_REPO"] != "o/r" || up.gotSpec.Env["WORKORDER_ISSUE"] != "7" {
		t.Fatalf("work-order env not translated: %+v", up.gotSpec.Env)
	}
	if up.gotSpec.Env["WORKORDER_OUTPUT_FORMAT"] != "svg" {
		t.Fatalf("output format env missing: %+v", up.gotSpec.Env)
	}
	// Per-repo token projected by reference, never a literal; gate row F5.
	if up.gotSpec.TokenSecretRef == nil || up.gotSpec.TokenSecretRef.Name != "gh" {
		t.Fatalf("token not projected by reference: %+v", up.gotSpec.TokenSecretRef)
	}
	// Scratch + actorResources (ISI-8426) asserted on the launch spec; F6/F7.
	if !up.gotSpec.ScratchRequired || up.gotSpec.CPURequest != "1" || up.gotSpec.MemoryRequest != "1536Mi" {
		t.Fatalf("scratch/resources not asserted: %+v", up.gotSpec)
	}
}

func TestAdapter_StatusAndTerminate(t *testing.T) {
	t.Parallel()
	up := &fakeUpstream{runState: RunState{
		State:  port.StateSucceeded,
		Phase:  "done",
		Result: &port.Result{AssetURL: "https://cdn/x.png"},
	}}
	a := &Adapter{Upstream: up}

	st, err := a.Status(context.Background(), "run-42")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !st.State.Terminal() || st.Result == nil || st.Result.AssetURL != "https://cdn/x.png" {
		t.Fatalf("status not mapped: %+v", st)
	}

	// Terminate is idempotent — repeated calls are no-ops, not errors.
	if err := a.Terminate(context.Background(), "run-42"); err != nil {
		t.Fatalf("Terminate: %v", err)
	}
	if err := a.Terminate(context.Background(), "run-42"); err != nil {
		t.Fatalf("Terminate (2nd): %v", err)
	}
	if up.reaped != 2 {
		t.Fatalf("reaped = %d, want 2", up.reaped)
	}
}

func TestAdapter_OptionalVerbsUnsupportedWhenPinned(t *testing.T) {
	t.Parallel()
	a := &Adapter{Upstream: &fakeUpstream{}}
	if _, err := a.Suspend(context.Background(), "x"); !errors.Is(err, port.ErrUnsupported) {
		t.Fatalf("Suspend err = %v, want ErrUnsupported", err)
	}
	if _, err := a.Resume(context.Background(), "x", port.ResumeRequest{}); !errors.Is(err, port.ErrUnsupported) {
		t.Fatalf("Resume err = %v, want ErrUnsupported", err)
	}
}
