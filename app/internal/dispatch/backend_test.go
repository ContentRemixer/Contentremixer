package dispatch

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch/agentsubstrate"
	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch/port"
)

// Both backends satisfy the frozen port — the whole point of ISI-8536: one
// contract, interchangeable implementations.
var (
	_ port.Dispatcher = (*InhouseDispatcher)(nil)
	_ port.Dispatcher = (*agentsubstrate.Adapter)(nil)
)

func TestNewDispatcher_SelectsBackend(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		cfg     BackendConfig
		want    string
		wantErr bool
	}{
		{"default is inhouse", BackendConfig{SubstrateEndpoint: "http://sub:8080"}, port.BackendInhouse, false},
		{"explicit inhouse", BackendConfig{Backend: "inhouse", SubstrateEndpoint: "http://sub:8080"}, port.BackendInhouse, false},
		{"agentsubstrate", BackendConfig{Backend: "agentsubstrate"}, port.BackendAgentSubstrate, false},
		{"inhouse needs endpoint", BackendConfig{Backend: "inhouse"}, "", true},
		{"unknown backend errors", BackendConfig{Backend: "kagent"}, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, err := NewDispatcher(tt.cfg)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("want error, got dispatcher %v", d)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := d.Backend(); got != tt.want {
				t.Fatalf("Backend() = %q, want %q", got, tt.want)
			}
		})
	}
}

// The inhouse backend is the reference implementation: a port.SpawnRequest must
// translate 1:1 onto the §3 wire and a succeeded Status must map the terminal
// Result back onto the port DTO.
func TestInhouseDispatcher_TranslatesThroughPort(t *testing.T) {
	t.Parallel()
	srv := &subServer{states: []actorState{stateSucceeded}, assetURL: "https://cdn/x.png"}
	ts := httptest.NewServer(srv.handler())
	defer ts.Close()

	d := NewInhouseDispatcher(NewSubstrateClient(ts.URL))

	sp, err := d.Spawn(context.Background(), port.SpawnRequest{
		ActorTemplate: "media",
		Image:         "ghcr.io/x/media-actor@sha256:abc",
		Skill:         "graphic-designer",
		WorkOrder: port.WorkOrder{Repo: "o/r", IssueNumber: 7, Inputs: port.Inputs{
			SourcePath: "content/x.md", OutputFormat: "svg",
		}},
		TokenSecretRef: &port.SecretRef{Name: "gh", Key: "token"},
	})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if sp.ActorID != "act_1" || sp.State != port.StateRunning {
		t.Fatalf("Spawn response = %+v", sp)
	}

	// The wire body the server decoded must carry our work-order verbatim.
	if srv.spawnDecode.WorkOrder.Repo != "o/r" || srv.spawnDecode.WorkOrder.IssueNumber != 7 {
		t.Fatalf("work-order not carried: %+v", srv.spawnDecode.WorkOrder)
	}
	if srv.spawnDecode.TokenSecretRef == nil || srv.spawnDecode.TokenSecretRef.Name != "gh" {
		t.Fatalf("token secret ref not projected by reference: %+v", srv.spawnDecode.TokenSecretRef)
	}

	st, err := d.Status(context.Background(), sp.ActorID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.State != port.StateSucceeded || !st.State.Terminal() {
		t.Fatalf("Status.State = %q", st.State)
	}
	if st.Result == nil || st.Result.AssetURL != "https://cdn/x.png" {
		t.Fatalf("terminal result not mapped: %+v", st.Result)
	}
}

// Selecting agentsubstrate before ISI-8429 pins the upstream contract yields an
// honest ErrContractUnpinned on spawn, never a silent no-op.
func TestAgentSubstrateBackend_UnpinnedIsLoud(t *testing.T) {
	t.Parallel()
	d, err := NewDispatcher(BackendConfig{Backend: port.BackendAgentSubstrate})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}
	if _, err := d.Spawn(context.Background(), port.SpawnRequest{}); !errors.Is(err, port.ErrContractUnpinned) {
		t.Fatalf("Spawn err = %v, want ErrContractUnpinned", err)
	}
}
