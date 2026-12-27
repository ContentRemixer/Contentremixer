package agentsubstrate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch/port"
)

// SubstrateUpstream is the concrete Upstream pinned by ISI-8581. It translates
// the adapter's LaunchSpec onto our in-house batch/v1 substrate control-plane
// HTTP contract (docs/substrate/control-plane-contract.md §3) behind the
// agentgateway front door.
//
// Why this, and not an external runtime: the ISI-8429 spike found NO external
// non-kagent run contract (agentgateway is a proxy, kagent is ADK-agent-shaped
// only and was removed). Our batch/v1 substrate is the ONLY run target that
// exists, so the board directive (ISI-8577 step 2) is to pin against it. This
// retires port.ErrContractUnpinned for any deployed config.
//
// Two impedances this adapter absorbs internally (ISI-8429 §6.3 invariant 1/2),
// so neither reaches callers nor the port:
//
//  1. Identity. The adapter OWNS the actor id (it bakes an Option-B callback URL
//     keyed by that id before launch). Our substrate assigns its OWN id on spawn
//     and cannot accept a caller-supplied one, so this impl keeps a private
//     ourID→substrateID map — exactly the mapping the Upstream doc anticipates.
//  2. Shape + native Option-B. The LaunchSpec carries the work-order as flat
//     container env (the shape a true external runtime takes); our substrate
//     wants the structured §3.1 body and performs Option-B result capture +
//     LiteLLM injection ITSELF. So Launch un-flattens WORKORDER_*/MEMORY_* back
//     into the structured body and DISCARDS the adapter's SUBSTRATE_RESULT_* /
//     LITELLM_* env (redundant here) — leaving a body byte-identical to the one
//     the inhouse backend posts. That identity is the ISI-8536 parity result.
//
// When a genuine external 1.37 runtime appears, only this file changes (a
// different body to a different URL, likely no id map); no caller, no port.
type SubstrateUpstream struct {
	// BaseURL is the substrate control-plane base (agentgateway front door), e.g.
	// "http://substrate-control-plane.contentremixer.svc:8080". No trailing slash.
	BaseURL string
	// HTTP is the underlying client; a 30s-timeout client is used when nil. Long
	// polls are bounded by the caller's context, not this timeout.
	HTTP *http.Client

	mu  sync.Mutex
	ids map[string]string // adapter-owned actorID -> substrate-assigned actorId
}

var _ Upstream = (*SubstrateUpstream)(nil)

// NewSubstrateUpstream builds an Upstream for the given control-plane base URL.
func NewSubstrateUpstream(baseURL string) *SubstrateUpstream {
	return &SubstrateUpstream{BaseURL: strings.TrimRight(baseURL, "/"), ids: map[string]string{}}
}

func (u *SubstrateUpstream) httpClient() *http.Client {
	if u.HTTP != nil {
		return u.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// Launch un-flattens the adapter's env into the structured §3.1 spawn body, posts
// /v1/actors, and records the ourID→substrateID mapping for Poll/Reap. Our
// substrate owns identity and native Option-B, so the adapter's ACTOR_ID /
// SUBSTRATE_RESULT_* / LITELLM_* env are deliberately dropped.
func (u *SubstrateUpstream) Launch(ctx context.Context, spec LaunchSpec) error {
	issue, _ := strconv.Atoi(spec.Env["WORKORDER_ISSUE"])
	body := wireSpawnRequest{
		ActorTemplate: spec.ActorTemplate,
		Image:         spec.Image,
		Skill:         spec.Skill,
		ImageModel:    spec.ImageModel,
		WorkOrder: wireWorkOrder{
			Repo:        spec.Env["WORKORDER_REPO"],
			IssueNumber: issue,
			Inputs: wireInputs{
				SourcePath:   spec.Env["WORKORDER_SOURCE_PATH"],
				Notes:        spec.Env["WORKORDER_NOTES"],
				InputFormat:  spec.Env["WORKORDER_INPUT_FORMAT"],
				OutputFormat: spec.Env["WORKORDER_OUTPUT_FORMAT"],
			},
		},
		MemoryRef:      wireMemoryRef{Owner: spec.Env["MEMORY_OWNER"], Persona: spec.Env["MEMORY_PERSONA"]},
		WorkerSelector: spec.WorkerSelector,
		TokenSecretRef: tokenRef(spec.SecretEnv),
	}
	var out wireSpawnResponse
	if err := u.do(ctx, http.MethodPost, "/v1/actors", body, &out); err != nil {
		return err
	}
	u.mu.Lock()
	u.ids[spec.ActorID] = out.ActorID
	u.mu.Unlock()
	return nil
}

// Poll maps our actor id to the substrate's id and GETs /v1/actors/{id} (§3.2),
// mapping the native status onto the port's State enum. The §3 state strings are
// identical to port.State values, so the map is a direct cast.
func (u *SubstrateUpstream) Poll(ctx context.Context, actorID string) (RunState, error) {
	subID, ok := u.lookup(actorID)
	if !ok {
		return RunState{}, fmt.Errorf("substrate: unknown actor %q (no launch mapping)", actorID)
	}
	var out wireStatusResponse
	if err := u.do(ctx, http.MethodGet, "/v1/actors/"+subID, nil, &out); err != nil {
		return RunState{}, err
	}
	rs := RunState{State: port.State(out.State), Phase: out.Phase, Error: out.Error}
	if out.Result != nil {
		rs.Result = &port.Result{PRURL: out.Result.PRURL, AssetURL: out.Result.AssetURL}
	}
	return rs, nil
}

// Reap DELETEs /v1/actors/{id} (§3.5). It is idempotent: an unknown/already-reaped
// actor is a no-op, and a 404 for a run the substrate already dropped is success.
func (u *SubstrateUpstream) Reap(ctx context.Context, actorID string) error {
	subID, ok := u.lookup(actorID)
	if !ok {
		return nil // never launched or already reaped — no-op (idempotent)
	}
	err := u.do(ctx, http.MethodDelete, "/v1/actors/"+subID, nil, nil)
	if err != nil && !strings.Contains(err.Error(), "404") {
		return err
	}
	u.mu.Lock()
	delete(u.ids, actorID)
	u.mu.Unlock()
	return nil
}

func (u *SubstrateUpstream) lookup(actorID string) (string, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	subID, ok := u.ids[actorID]
	return subID, ok
}

func (u *SubstrateUpstream) do(ctx context.Context, method, path string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		rdr = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.BaseURL+path, rdr)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")

	resp, err := u.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("substrate %s: %s", resp.Status, readError(resp.Body))
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func readError(rc io.ReadCloser) string {
	raw, _ := io.ReadAll(io.LimitReader(rc, 1<<16))
	var env struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Error != "" {
		return env.Error
	}
	if msg := strings.TrimSpace(string(raw)); msg != "" {
		return msg
	}
	return "unknown error"
}

// tokenRef extracts the per-repo GITHUB_TOKEN projection the §3 body carries as a
// single tokenSecretRef. The substrate injects its own result token + litellm key
// natively, so only GITHUB_TOKEN from the adapter's SecretEnv crosses here.
func tokenRef(secretEnv map[string]port.SecretRef) *wireSecretRef {
	r, ok := secretEnv["GITHUB_TOKEN"]
	if !ok {
		return nil
	}
	return &wireSecretRef{Name: r.Name, Key: r.Key}
}

// --- §3 wire types (mirror app/internal/substrate; the ACL rule forbids this
// package from importing the dispatch package, whose copies are unexported) ---

type wireSecretRef struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

type wireMemoryRef struct {
	Owner   string `json:"owner,omitempty"`
	Persona string `json:"persona,omitempty"`
}

type wireInputs struct {
	SourcePath   string `json:"sourcePath,omitempty"`
	Notes        string `json:"notes,omitempty"`
	InputFormat  string `json:"inputFormat,omitempty"`
	OutputFormat string `json:"outputFormat,omitempty"`
}

type wireWorkOrder struct {
	Repo        string     `json:"repo"`
	IssueNumber int        `json:"issueNumber"`
	Inputs      wireInputs `json:"inputs"`
}

type wireSpawnRequest struct {
	ActorTemplate  string            `json:"actorTemplate"`
	Image          string            `json:"image"`
	Skill          string            `json:"skill"`
	ImageModel     string            `json:"imageModel,omitempty"`
	WorkOrder      wireWorkOrder     `json:"workOrder"`
	MemoryRef      wireMemoryRef     `json:"memoryRef,omitempty"`
	WorkerSelector map[string]string `json:"workerSelector,omitempty"`
	TokenSecretRef *wireSecretRef    `json:"tokenSecretRef,omitempty"`
}

type wireSpawnResponse struct {
	ActorID string `json:"actorId"`
	State   string `json:"state"`
}

type wireResult struct {
	PRURL    string `json:"prUrl,omitempty"`
	AssetURL string `json:"assetUrl,omitempty"`
}

type wireStatusResponse struct {
	ActorID string      `json:"actorId"`
	State   string      `json:"state"`
	Phase   string      `json:"phase"`
	Result  *wireResult `json:"result,omitempty"`
	Error   string      `json:"error,omitempty"`
}
