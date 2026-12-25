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
	runState  RunState
	reaped    int
	launchErr error
}

func (f *fakeUpstream) Launch(_ context.Context, spec LaunchSpec) error {
	f.gotSpec = spec
	return f.launchErr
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

func TestAdapter_Spawn_TranslatesFullDataContract(t *testing.T) {
	t.Parallel()
	up := &fakeUpstream{}
	a := &Adapter{
		Upstream:               up,
		IDFunc:                 func() string { return "act_test" }, // deterministic id
		ResultEndpoint:         "http://cp.contentremixer.svc:8080/",
		ResultTokenSecretRef:   &port.SecretRef{Name: "substrate-result", Key: "token"},
		LiteLLMEndpoint:        "http://litellm:4000",
		LiteLLMAPIKeySecretRef: &port.SecretRef{Name: "litellm", Key: "api-key"},
	}

	sp, err := a.Spawn(context.Background(), port.SpawnRequest{
		ActorTemplate: "media",
		Image:         "ghcr.io/x/media-actor@sha256:abc",
		ImageModel:    "graphic-svg",
		WorkOrder: port.WorkOrder{Repo: "o/r", IssueNumber: 7, Inputs: port.Inputs{
			OutputFormat: "svg",
		}},
		TokenSecretRef: &port.SecretRef{Name: "gh", Key: "token"},
	})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	// Adapter owns identity (Option B bakes the callback URL pre-launch).
	if sp.ActorID != "act_test" || sp.State != port.StateRunning {
		t.Fatalf("Spawn response = %+v", sp)
	}
	if up.gotSpec.ActorID != "act_test" {
		t.Fatalf("launch spec id = %q, want act_test", up.gotSpec.ActorID)
	}

	// Work-order travels as container env (never an agent spec); gate row F1.
	if up.gotSpec.Env["WORKORDER_REPO"] != "o/r" || up.gotSpec.Env["WORKORDER_ISSUE"] != "7" {
		t.Fatalf("work-order env not translated: %+v", up.gotSpec.Env)
	}
	if up.gotSpec.Env["WORKORDER_OUTPUT_FORMAT"] != "svg" {
		t.Fatalf("output format env missing: %+v", up.gotSpec.Env)
	}
	// Model env (ISI-8302): alias + gateway origin projected for the graphic skill.
	if up.gotSpec.Env["MEDIA_IMAGE_MODEL"] != "graphic-svg" || up.gotSpec.Env["LITELLM_ENDPOINT"] != "http://litellm:4000" {
		t.Fatalf("model env not translated: %+v", up.gotSpec.Env)
	}
	// Option-B result callback (ISI-8125): endpoint keyed by our actor id (F4).
	if got, want := up.gotSpec.Env["SUBSTRATE_RESULT_ENDPOINT"], "http://cp.contentremixer.svc:8080/v1/actors/act_test/result"; got != want {
		t.Fatalf("result endpoint = %q, want %q", got, want)
	}
	// Every secret-backed env projected by reference, never a literal (F4/F5).
	if r, ok := up.gotSpec.SecretEnv["GITHUB_TOKEN"]; !ok || r.Name != "gh" {
		t.Fatalf("per-repo token not projected by reference: %+v", up.gotSpec.SecretEnv)
	}
	if r, ok := up.gotSpec.SecretEnv["SUBSTRATE_RESULT_TOKEN"]; !ok || r.Name != "substrate-result" {
		t.Fatalf("result token not projected by reference: %+v", up.gotSpec.SecretEnv)
	}
	if r, ok := up.gotSpec.SecretEnv["LITELLM_API_KEY"]; !ok || r.Name != "litellm" {
		t.Fatalf("litellm key not projected by reference: %+v", up.gotSpec.SecretEnv)
	}
	// Scratch + actorResources (ISI-8426) asserted on the launch spec; F6/F7.
	if !up.gotSpec.ScratchRequired || up.gotSpec.CPURequest != "1" || up.gotSpec.MemoryRequest != "1536Mi" {
		t.Fatalf("scratch/resources not asserted: %+v", up.gotSpec)
	}
}

// With no result endpoint / secret refs configured the adapter omits those env
// rather than projecting empty values — the walking-skeleton degrade, parity with
// the inhouse runtime's own empty-endpoint behaviour.
func TestAdapter_Spawn_OmitsUnsetProjections(t *testing.T) {
	t.Parallel()
	up := &fakeUpstream{}
	a := &Adapter{Upstream: up, IDFunc: func() string { return "act_x" }}

	if _, err := a.Spawn(context.Background(), port.SpawnRequest{ActorTemplate: "media"}); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if _, ok := up.gotSpec.Env["SUBSTRATE_RESULT_ENDPOINT"]; ok {
		t.Fatalf("result endpoint should be omitted when unset: %+v", up.gotSpec.Env)
	}
	if _, ok := up.gotSpec.Env["MEDIA_IMAGE_MODEL"]; ok {
		t.Fatalf("model env should be omitted when unset: %+v", up.gotSpec.Env)
	}
	if len(up.gotSpec.SecretEnv) != 0 {
		t.Fatalf("no secret env should be projected when unset: %+v", up.gotSpec.SecretEnv)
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

// The default (nil IDFunc) id generator produces distinct, non-empty ids so two
// concurrent spawns never collide on the Option-B callback route.
func TestAdapter_DefaultIDsAreDistinct(t *testing.T) {
	t.Parallel()
	a := &Adapter{}
	id1, id2 := a.newID(), a.newID()
	if id1 == "" || id1 == id2 {
		t.Fatalf("ids not distinct/non-empty: %q %q", id1, id2)
	}
}
