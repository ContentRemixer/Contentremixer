package dispatch

import (
	"fmt"
	"strings"

	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch/agentsubstrate"
	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch/port"
)

// BackendConfig selects which Dispatcher backend a work-order runs on. Swapping
// backends is config, not a caller change (ISI-8429 §6.4): callers hold a
// port.Dispatcher and never learn which backend satisfied it.
type BackendConfig struct {
	// Backend is "inhouse" (default + permanent fallback) or "agentsubstrate".
	// Empty => inhouse.
	Backend string
	// SubstrateEndpoint is the in-house substrate control-plane base URL
	// (agentgateway front door). Required for the inhouse backend.
	SubstrateEndpoint string
	// Upstream optionally injects a pre-built upstream client for the
	// agentsubstrate backend (tests, or a future external 1.37 runtime). When nil
	// and SubstrateEndpoint is set, newBackend pins the concrete Upstream onto our
	// in-house /v1/actors control plane (ISI-8581). When both are empty the adapter
	// returns port.ErrContractUnpinned on every verb — the honest "no run target
	// configured" signal.
	Upstream agentsubstrate.Upstream
	// ResultEndpoint / ResultTokenSecretRef are the Option-B result callback the
	// agentsubstrate adapter projects into the workload (ISI-8125, gate row F4) —
	// ours regardless of backend. LiteLLM{Endpoint,APIKeySecretRef} are the
	// model-backed graphic-skill env (ISI-8302). All backend-agnostic; mirrors the
	// inhouse K8sRuntime config so both backends project identical workload env.
	ResultEndpoint         string
	ResultTokenSecretRef   *port.SecretRef
	LiteLLMEndpoint        string
	LiteLLMAPIKeySecretRef *port.SecretRef
}

// NewDispatcher builds the configured Dispatcher backend. The inhouse backend is
// the default and the permanent fallback; an unknown backend name is an error
// rather than a silent fallback, so a misconfiguration is loud.
//
// Every backend is returned wrapped in an ObservingDispatcher (ISI-8430 WS-6):
// the ISI-8323 run signals are emitted on OUR side of the port, labelled by
// backend, so inhouse and agentsubstrate runs are one uniform observability
// series and a backend swap never dims a dashboard or alert. Wrapping here means
// observability is on by construction — a caller cannot select a backend and
// accidentally bypass it.
func NewDispatcher(cfg BackendConfig) (port.Dispatcher, error) {
	backend, err := newBackend(cfg)
	if err != nil {
		return nil, err
	}
	return NewObservingDispatcher(backend, DefaultRunMetrics()), nil
}

// newBackend builds the bare (uninstrumented) backend NewDispatcher wraps.
func newBackend(cfg BackendConfig) (port.Dispatcher, error) {
	switch strings.TrimSpace(cfg.Backend) {
	case "", port.BackendInhouse:
		if strings.TrimSpace(cfg.SubstrateEndpoint) == "" {
			return nil, fmt.Errorf("dispatch: inhouse backend needs a substrate endpoint")
		}
		return NewInhouseDispatcher(NewSubstrateClient(cfg.SubstrateEndpoint)), nil
	case port.BackendAgentSubstrate:
		// Pin the concrete Upstream onto our /v1/actors control plane (ISI-8581)
		// when one was not injected. This retires ErrContractUnpinned for any
		// deployed config while leaving the honest unpinned signal for the
		// unconfigured case (no injected Upstream AND no endpoint). The Option-B /
		// LiteLLM config below is still applied to the Adapter, but SubstrateUpstream
		// discards that env — our substrate performs Option-B + LiteLLM natively.
		up := cfg.Upstream
		if up == nil && strings.TrimSpace(cfg.SubstrateEndpoint) != "" {
			up = agentsubstrate.NewSubstrateUpstream(cfg.SubstrateEndpoint)
		}
		return &agentsubstrate.Adapter{
			Upstream:               up,
			ResultEndpoint:         cfg.ResultEndpoint,
			ResultTokenSecretRef:   cfg.ResultTokenSecretRef,
			LiteLLMEndpoint:        cfg.LiteLLMEndpoint,
			LiteLLMAPIKeySecretRef: cfg.LiteLLMAPIKeySecretRef,
		}, nil
	default:
		return nil, fmt.Errorf("dispatch: unknown backend %q (want %q or %q)",
			cfg.Backend, port.BackendInhouse, port.BackendAgentSubstrate)
	}
}
