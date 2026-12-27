package dispatch

import (
	"context"
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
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

// Selecting agentsubstrate with NEITHER an injected Upstream NOR a substrate
// endpoint yields an honest ErrContractUnpinned on spawn, never a silent no-op.
// (A deployed config always sets SubstrateEndpoint, which pins the concrete
// Upstream per ISI-8581; this is the unconfigured case.)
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

// ISI-8581 benchmark gate harness, functional-parity leg. With the concrete
// Upstream pinned onto /v1/actors (SubstrateEndpoint set), the agentsubstrate
// adapter must emit — for every work-order — a §3.1 spawn body byte-identical to
// the one the inhouse reference backend posts, and must map terminal State +
// Result and idempotent reap identically. Both backends terminate at the same
// control-plane contract, so parity is decidable in-process without a cluster;
// this is the mechanical, CI-reproducible stand-in for the §3.3 N-work-order
// harness. The only intended difference is run identity (adapter-owned id mapped
// to the substrate-assigned id inside SubstrateUpstream), which never appears on
// the spawn body.
func TestBenchmarkGate_AdapterWireParityWithInhouse(t *testing.T) {
	t.Parallel()

	orders := []port.SpawnRequest{
		{
			ActorTemplate: "media", Image: "ghcr.io/x/media-actor@sha256:abc", Skill: "graphic-designer", ImageModel: "graphic-svg",
			WorkOrder:      port.WorkOrder{Repo: "o/r", IssueNumber: 7, Inputs: port.Inputs{SourcePath: "content/a.md", OutputFormat: "svg"}},
			TokenSecretRef: &port.SecretRef{Name: "gh", Key: "token"},
		},
		{
			ActorTemplate: "media", Image: "ghcr.io/x/media-actor@sha256:def", Skill: "video-designer",
			WorkOrder:      port.WorkOrder{Repo: "ContentRemixer/Contentremixer", IssueNumber: 4242, Inputs: port.Inputs{SourcePath: "content/b.md", Notes: "punchy", InputFormat: "auto", OutputFormat: "demo"}},
			TokenSecretRef: &port.SecretRef{Name: "repo-pat", Key: "token"},
			MemoryRef:      port.MemoryRef{Owner: "sub-123", Persona: "henrik-devrel"},
		},
		{
			ActorTemplate: "media", Image: "ghcr.io/x/media-actor@sha256:ghi", Skill: "graphic-designer",
			WorkOrder: port.WorkOrder{Repo: "o/smoke", IssueNumber: 1, Inputs: port.Inputs{OutputFormat: "png"}},
			// No token: a smoke path. Both backends must omit the ref identically.
		},
	}

	for i, wo := range orders {
		wo := wo
		i := i
		t.Run(wo.WorkOrder.Repo, func(t *testing.T) {
			t.Parallel()

			inSrv := &subServer{states: []actorState{stateSucceeded}, assetURL: "https://cdn/x.png"}
			inTS := httptest.NewServer(inSrv.handler())
			defer inTS.Close()
			asSrv := &subServer{states: []actorState{stateSucceeded}, assetURL: "https://cdn/x.png"}
			asTS := httptest.NewServer(asSrv.handler())
			defer asTS.Close()

			inhouse, err := NewDispatcher(BackendConfig{Backend: port.BackendInhouse, SubstrateEndpoint: inTS.URL})
			if err != nil {
				t.Fatalf("inhouse NewDispatcher: %v", err)
			}
			adapter, err := NewDispatcher(BackendConfig{Backend: port.BackendAgentSubstrate, SubstrateEndpoint: asTS.URL})
			if err != nil {
				t.Fatalf("agentsubstrate NewDispatcher: %v", err)
			}
			if adapter.Backend() != port.BackendAgentSubstrate {
				t.Fatalf("adapter Backend() = %q", adapter.Backend())
			}

			inSp, err := inhouse.Spawn(context.Background(), wo)
			if err != nil {
				t.Fatalf("[%d] inhouse Spawn: %v", i, err)
			}
			asSp, err := adapter.Spawn(context.Background(), wo)
			if err != nil {
				t.Fatalf("[%d] adapter Spawn (ErrContractUnpinned retired?): %v", i, err)
			}
			if inSp.State != asSp.State {
				t.Fatalf("[%d] spawn state parity: inhouse=%q adapter=%q", i, inSp.State, asSp.State)
			}

			// The two §3.1 bodies the control planes decoded must be byte-equal:
			// same work-order, memory ref, image/model/skill/template, token-by-ref.
			if !reflect.DeepEqual(inSrv.spawnDecode, asSrv.spawnDecode) {
				t.Fatalf("[%d] spawn body parity:\n inhouse=%+v\n adapter=%+v", i, inSrv.spawnDecode, asSrv.spawnDecode)
			}
			// Token literal must never cross the wire on either backend (F5).
			if strings.Contains(string(inSrv.spawnRaw), "ghp_") || strings.Contains(string(asSrv.spawnRaw), "ghp_") {
				t.Fatalf("[%d] token literal leaked onto the wire", i)
			}

			// Terminal state + Result mapping parity.
			inStatus, err := inhouse.Status(context.Background(), inSp.ActorID)
			if err != nil {
				t.Fatalf("[%d] inhouse Status: %v", i, err)
			}
			asStatus, err := adapter.Status(context.Background(), asSp.ActorID)
			if err != nil {
				t.Fatalf("[%d] adapter Status: %v", i, err)
			}
			if inStatus.State != asStatus.State || !asStatus.State.Terminal() {
				t.Fatalf("[%d] terminal state parity: inhouse=%q adapter=%q", i, inStatus.State, asStatus.State)
			}
			if (inStatus.Result == nil) != (asStatus.Result == nil) ||
				(inStatus.Result != nil && *inStatus.Result != *asStatus.Result) {
				t.Fatalf("[%d] result parity: inhouse=%+v adapter=%+v", i, inStatus.Result, asStatus.Result)
			}

			// Idempotent reap on the adapter (Terminate is a no-op twice).
			if err := adapter.Terminate(context.Background(), asSp.ActorID); err != nil {
				t.Fatalf("[%d] adapter Terminate: %v", i, err)
			}
			if err := adapter.Terminate(context.Background(), asSp.ActorID); err != nil {
				t.Fatalf("[%d] adapter Terminate (2nd, must be no-op): %v", i, err)
			}
		})
	}
}
