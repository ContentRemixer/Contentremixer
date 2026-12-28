package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch/port"
	"github.com/ContentRemixer/Contentremixer/app/internal/execmem"
)

// SubstrateStrategy runs the "media" actor template on a snapshot/resume
// substrate actor (ISI-7397, parent ISI-7389 ADR-1 P1/ADR-4). It replaces the
// k8s-Job MediaStrategy behind the same dispatch.Strategy interface, so flipping
// media from a Job to a substrate actor is a wiring change in main() with zero
// control-plane diff — the operator never branches on which backend ran the
// order (ISI-7393 seam held).
//
// Run spawns a media actor on the substrate control plane (contract
// docs/substrate/control-plane-contract.md §3), then polls its status as the
// wakeup probe until the actor reaches a terminal state — parity with the Job
// path's completion watch.
//
// ADR-4 invariants (ISI-7390 correction) are enforced by the substrate + the
// actor, never by this client: the actor flushes its mesh memory to the external
// style layer *before* the substrate snapshots execution state on suspend, and
// re-grounds from the carried MemoryRef on resume; the snapshot carries no memory
// bytes. This Strategy's role is to pass MemoryRef through as a *reference* (never
// the memory, never the PAT literal) and to await terminal status.
type SubstrateStrategy struct {
	// Dispatcher is the backend the recycle media order runs on (ISI-8602 WS-7).
	// The recycle path is NOT part of the agentsubstrate cutover, so main.go wires
	// this to the inhouse dispatcher (NewInhouseDispatcher) explicitly — it is not
	// flipped by DISPATCH_BACKEND. Holding the port (not a concrete *SubstrateClient)
	// only unifies the spawn/await core (awaitActor) with the fulfillment path.
	// Required.
	Dispatcher port.Dispatcher
	// Image is the pinned media-actor workload image the actor runs
	// (ghcr.io/contentremixer/media-actor@sha256:…). Required.
	Image string
	// WorkerSelector optionally pins actors to media-class workers (node selector
	// labels), passed through verbatim on spawn.
	WorkerSelector map[string]string
	// TokenSecretRef projects the per-repo PAT into the actor pod. The token never
	// crosses the HTTP boundary as a literal (contract §3.1): the spawn carries
	// this {name,key} Secret reference, resolved the same way the Job launcher
	// resolves it today. Optional (nil => no token projected; smoke paths).
	TokenSecretRef *SecretRef
	// PollInterval is the wakeup-probe cadence. Defaults to 5s.
	PollInterval time.Duration
	// ExecMem is the execution-memory seam (ADR-0006 / ISI-8605). Optional: nil =>
	// the lifecycle runs unchanged (no records). When wired (main.go, from the
	// shared MEMKEYS_* env via execmem.FromEnv), the recycle media actor's
	// lifecycle is persisted through the seam, best-effort.
	ExecMem execmem.Memory
}

// SecretRef names a Kubernetes Secret key projected into the actor pod (§3.1).
type SecretRef struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// Runtime reports the substrate-actor backend.
func (SubstrateStrategy) Runtime() Runtime { return RuntimeSubstrate }

// Run spawns a media actor for wo and awaits its terminal status. A failed
// actor's error is surfaced verbatim; a succeeded actor returns nil. Context
// cancellation abandons the wait (the substrate reaps the actor on its own TTL).
func (s SubstrateStrategy) Run(ctx context.Context, wo WorkOrder) error {
	ref := fmt.Sprintf("(skill %q, %s#%d)", wo.Skill, wo.Repo, wo.IssueNumber)
	if s.Dispatcher == nil {
		return fmt.Errorf("substrate: no dispatcher configured %s", ref)
	}
	if strings.TrimSpace(s.Image) == "" {
		return fmt.Errorf("substrate: no media-actor image configured %s", ref)
	}

	req := port.SpawnRequest{
		ActorTemplate: wo.ActorTemplate,
		Image:         s.Image,
		Skill:         wo.Skill,
		WorkOrder: port.WorkOrder{
			Repo:        wo.Repo,
			IssueNumber: wo.IssueNumber,
			Inputs: port.Inputs{
				SourcePath:   wo.Inputs.SourcePath,
				Notes:        wo.Inputs.Notes,
				InputFormat:  wo.Inputs.InputFormat,
				OutputFormat: wo.Inputs.OutputFormat,
			},
		},
		MemoryRef:      port.MemoryRef{Owner: wo.MemoryRef.Owner.Subject, Persona: wo.MemoryRef.Persona},
		WorkerSelector: s.WorkerSelector,
		TokenSecretRef: toPortSecretRef(s.TokenSecretRef),
	}

	// The recycle media path discards the terminal result (its deliverable is a
	// PR the actor opened itself); only terminal status matters here.
	hook := execMemHook{
		Mem:   s.ExecMem,
		Actor: actorForTemplate(wo.ActorTemplate),
		Scope: execmem.Scope{
			// The recycle issue is the logical task — a session stable across any
			// relaunch of its actor (ADR-0006 §2 resume anchor).
			Session:  recycleSessionID(wo.Repo, wo.IssueNumber),
			WorkItem: execmem.WorkItem{Project: wo.Repo, Issue: strconv.Itoa(wo.IssueNumber)},
		},
	}
	_, err := awaitActor(ctx, s.Dispatcher, req, s.PollInterval, ref, hook)
	return err
}

// actorForTemplate maps a dispatch actor template onto the execution-memory
// logical actor (the fact.subject discriminator, ADR-0006 §4). The template is
// already a role slug ("content" | "media"); an empty template falls back to a
// generic "actor" so the subject is always well-formed.
func actorForTemplate(template string) string {
	if t := strings.TrimSpace(template); t != "" {
		return t
	}
	return "actor"
}

// recycleSessionID is the stable session anchor for one recycle task: the
// repo+issue that identifies the logical work across any relaunch of its actor.
func recycleSessionID(repo string, issue int) string {
	return fmt.Sprintf("recycle:%s#%d", strings.TrimSpace(repo), issue)
}

// awaitActor spawns req on the dispatcher d and polls its status at interval until the
// actor reaches a terminal state, returning the terminal Result on success
// (nil-safe for the caller). A failed actor's detail is surfaced verbatim; ctx
// cancellation abandons the wait (the substrate reaps the actor on its own TTL).
// ref is a short "(skill …)" / "(request …)" correlation string woven into
// errors. It is the shared spawn/await core behind both SubstrateStrategy (the
// recycle media path) and MediaFulfiller (the review-request illustration path,
// ISI-8131), which differ only in how they build the spawn body and whether
// they read the Result.
//
// mem is the execution-memory seam (ADR-0006 / ISI-8605): a zero-value hook is a
// no-op, so the lifecycle is unchanged when memory is unconfigured. When wired,
// the actor's lifecycle is persisted through the seam — a resume-first read on
// entry, a progress entry on spawn, and a settle outcome on terminal — all
// best-effort: a memory outage never fails the run (the seam inherits the client's
// log-and-continue posture).
func awaitActor(ctx context.Context, d port.Dispatcher, req port.SpawnRequest, interval time.Duration, ref string, mem execMemHook) (*port.Result, error) {
	// Resume-first: the first call a relaunched/downstream harness makes (ADR-0006
	// §5). Informational on this control-plane path (the actor, not the harness,
	// is suspend/resumed by the substrate), it threads continuity through the seam.
	mem.resume(ctx)

	spawned, err := d.Spawn(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("substrate: spawn media actor %s: %w", ref, err)
	}
	mem.recordSpawn(ctx, spawned.ActorID, req)

	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		st, err := d.Status(ctx, spawned.ActorID)
		if err != nil {
			return nil, fmt.Errorf("substrate: status actor %s %s: %w", spawned.ActorID, ref, err)
		}
		switch st.State {
		case port.StateSucceeded:
			mem.recordSettle(ctx, spawned.ActorID, string(st.State), st.Result, "")
			return st.Result, nil
		case port.StateFailed:
			msg := st.Error
			if msg == "" {
				msg = "actor reported failed with no detail"
			}
			mem.recordSettle(ctx, spawned.ActorID, string(st.State), nil, msg)
			return nil, fmt.Errorf("substrate: media actor %s failed %s: %s", spawned.ActorID, ref, msg)
		}
		// running | suspended | unknown => keep probing. The substrate drives
		// suspend/resume itself; the caller only awaits a terminal state.
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// execMemHook records an actor's lifecycle (spawn → terminal) into the execution-
// memory seam (ADR-0006). A zero value (nil Mem) is inert, so the recycle and
// fulfillment paths stay byte-for-byte unchanged when memory is unconfigured. All
// methods are best-effort: errors are logged at debug and swallowed — memory is
// augmentation, never the critical path, so a MemKeys outage must not fail a run.
type execMemHook struct {
	// Mem is the execution-memory port; nil disables the hook.
	Mem execmem.Memory
	// Scope is the Substrate keyset for this task (session / work item). Run is
	// filled with the spawned actor id (the fresh-per-dispatch anchor) on spawn.
	Scope execmem.Scope
	// Actor is the logical role → fact.subject discriminator (exec:<actor>:…).
	Actor string
	// Log is the structured logger for best-effort misses; nil => slog.Default().
	Log *slog.Logger
}

func (h execMemHook) enabled() bool { return h.Mem != nil && execmem.ValidActor(h.Actor) }

func (h execMemHook) log() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.Default()
}

// miss logs a best-effort memory failure and returns — never propagated.
func (h execMemHook) miss(op string, err error) {
	if err == nil {
		return
	}
	h.log().Debug("execmem lifecycle record missed (best-effort)",
		slog.String("op", op), slog.String("actor", h.Actor), slog.Any("error", err))
}

// resume reads the newest checkpoint for this actor on the session anchor and
// logs continuity when one exists (ADR-0006 §5). Best-effort.
func (h execMemHook) resume(ctx context.Context) {
	if !h.enabled() {
		return
	}
	cp, err := h.Mem.Resume(ctx, h.Scope, h.Actor)
	if err != nil {
		h.miss("resume", err)
		return
	}
	if cp != nil {
		h.log().Info("execmem resumed prior checkpoint",
			slog.String("actor", h.Actor), slog.String("ref", string(cp.Ref)),
			slog.Time("eventTime", cp.EventTime))
	}
}

// recordSpawn persists a progress entry anchored on the fresh dispatch (the
// spawned actor id → Scope.Run), read back by work item (ADR-0006 §3 progress).
func (h execMemHook) recordSpawn(ctx context.Context, actorID string, req port.SpawnRequest) {
	if !h.enabled() {
		return
	}
	scope := h.Scope
	scope.Run = actorID
	_, err := h.Mem.Record(ctx, scope, execmem.Entry{
		Kind:  execmem.KindProgress,
		Actor: h.Actor,
		Body: map[string]any{
			"phase":   "spawned",
			"actorId": actorID,
			"skill":   req.Skill,
			"image":   req.Image,
		},
	})
	h.miss("spawn", err)
}

// recordSettle persists a terminal outcome anchored on the dispatch (ADR-0006 §3
// settle), carrying the actor's terminal state and (on failure) its detail.
func (h execMemHook) recordSettle(ctx context.Context, actorID, state string, res *port.Result, detail string) {
	if !h.enabled() {
		return
	}
	body := map[string]any{"state": state, "actorId": actorID}
	if detail != "" {
		body["detail"] = detail
	}
	if res != nil {
		if res.PRURL != "" {
			body["prUrl"] = res.PRURL
		}
		if res.AssetURL != "" {
			body["assetUrl"] = res.AssetURL
		}
	}
	scope := h.Scope
	scope.Run = actorID
	_, err := h.Mem.Record(ctx, scope, execmem.Entry{
		Kind:  execmem.KindSettle,
		Actor: h.Actor,
		Body:  body,
	})
	h.miss("settle", err)
}

// --- substrate control-plane client (contract §3, verbatim) ---

// SubstrateClient calls the substrate control-plane HTTP contract
// (docs/substrate/control-plane-contract.md §3). Its request/response types must
// match §3 and the substrate server (app/internal/substrate) exactly — the
// substrate_test.go fixtures guard the drift.
type SubstrateClient struct {
	// BaseURL is the agentgateway front door, e.g.
	// "http://substrate.contentremixer.svc:8080". Required, no trailing slash.
	BaseURL string
	// HTTP is the underlying client; defaults to a 30s-timeout client when nil.
	// Long waits are bounded by the Run context, not this timeout.
	HTTP *http.Client
}

// NewSubstrateClient builds a client for the given base URL.
func NewSubstrateClient(baseURL string) *SubstrateClient {
	return &SubstrateClient{BaseURL: strings.TrimRight(baseURL, "/")}
}

// toPortSecretRef lifts the dispatch-package SecretRef the callers carry onto the
// port DTO. The reference (never the literal) crosses the port — the backend
// resolves it (contract §3.1, gate row F5).
func toPortSecretRef(r *SecretRef) *port.SecretRef {
	if r == nil {
		return nil
	}
	return &port.SecretRef{Name: r.Name, Key: r.Key}
}

func (c *SubstrateClient) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// Spawn POSTs /v1/actors (§3.1).
func (c *SubstrateClient) Spawn(ctx context.Context, req spawnRequest) (spawnResponse, error) {
	var out spawnResponse
	err := c.do(ctx, http.MethodPost, "/v1/actors", req, &out)
	return out, err
}

// Status GETs /v1/actors/{id} — the wakeup probe (§3.2).
func (c *SubstrateClient) Status(ctx context.Context, actorID string) (statusResponse, error) {
	var out statusResponse
	err := c.do(ctx, http.MethodGet, "/v1/actors/"+actorID, nil, &out)
	return out, err
}

// Suspend POSTs /v1/actors/{id}/suspend — snapshots execution state only, after
// the actor has flushed mesh memory (§3.3, ADR-4 flush-before-suspend).
func (c *SubstrateClient) Suspend(ctx context.Context, actorID string) (suspendResponse, error) {
	var out suspendResponse
	err := c.do(ctx, http.MethodPost, "/v1/actors/"+actorID+"/suspend", nil, &out)
	return out, err
}

// Resume POSTs /v1/actors/{id}/resume with the re-ground source (§3.4). The
// substrate passes memoryRef to the actor; it never reads it.
func (c *SubstrateClient) Resume(ctx context.Context, actorID string, req resumeRequest) (resumeResponse, error) {
	var out resumeResponse
	err := c.do(ctx, http.MethodPost, "/v1/actors/"+actorID+"/resume", req, &out)
	return out, err
}

// Terminate DELETEs /v1/actors/{id} — reaps actor + snapshot, idempotent (§3.5).
func (c *SubstrateClient) Terminate(ctx context.Context, actorID string) error {
	return c.do(ctx, http.MethodDelete, "/v1/actors/"+actorID, nil, nil)
}

// do issues one request and decodes the JSON response into out (nil out => no
// body expected, e.g. 204). Non-2xx is surfaced via the §3 {"error":…} envelope.
func (c *SubstrateClient) do(ctx context.Context, method, path string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		rdr = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rdr)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient().Do(req)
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
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode %s %s response: %w", method, path, err)
	}
	return nil
}

// readError extracts a human message from a non-2xx body, preferring the uniform
// {"error":…} envelope (contract §3) and falling back to the raw trimmed body.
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

// --- wire types (contract §3; mirror app/internal/substrate) ---

type actorState string

const (
	stateRunning   actorState = "running"
	stateSuspended actorState = "suspended"
	stateSucceeded actorState = "succeeded"
	stateFailed    actorState = "failed"
	stateUnknown   actorState = "unknown"
)

type memoryRef struct {
	Owner   string `json:"owner,omitempty"`
	Persona string `json:"persona,omitempty"`
}

type inputs struct {
	SourcePath   string `json:"sourcePath,omitempty"`
	Notes        string `json:"notes,omitempty"`
	InputFormat  string `json:"inputFormat,omitempty"`
	OutputFormat string `json:"outputFormat,omitempty"`
}

type workOrder struct {
	Repo        string `json:"repo"`
	IssueNumber int    `json:"issueNumber"`
	Inputs      inputs `json:"inputs"`
}

type spawnRequest struct {
	ActorTemplate  string            `json:"actorTemplate"`
	Image          string            `json:"image"`
	Skill          string            `json:"skill"`
	WorkOrder      workOrder         `json:"workOrder"`
	ImageModel     string            `json:"imageModel,omitempty"`
	MemoryRef      memoryRef         `json:"memoryRef,omitempty"`
	WorkerSelector map[string]string `json:"workerSelector,omitempty"`
	TokenSecretRef *SecretRef        `json:"tokenSecretRef,omitempty"`
}

type spawnResponse struct {
	ActorID string     `json:"actorId"`
	State   actorState `json:"state"`
}

// result mirrors substrate.Result (contract §3.2). PRURL is the recycle media
// actor's opened PR; AssetURL is the review-request media actor's generated
// illustration (ISI-8131), the deliverable the fulfillment consumer posts into
// the review thread. Exactly one is set per actor.
type result struct {
	PRURL    string `json:"prUrl,omitempty"`
	AssetURL string `json:"assetUrl,omitempty"`
}

type statusResponse struct {
	ActorID string     `json:"actorId"`
	State   actorState `json:"state"`
	Phase   string     `json:"phase"`
	Result  *result    `json:"result,omitempty"`
	Error   string     `json:"error,omitempty"`
}

type suspendResponse struct {
	ActorID    string     `json:"actorId"`
	State      actorState `json:"state"`
	SnapshotID string     `json:"snapshotId"`
}

type resumeRequest struct {
	MemoryRef memoryRef `json:"memoryRef,omitempty"`
}

type resumeResponse struct {
	ActorID string     `json:"actorId"`
	State   actorState `json:"state"`
}
