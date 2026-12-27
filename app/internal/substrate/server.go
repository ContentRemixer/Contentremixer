package substrate

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/ContentRemixer/Contentremixer/app/internal/substrate/workspace"
	"github.com/ContentRemixer/Contentremixer/app/internal/telemetry/metricconv"
)

// Server implements the substrate control-plane HTTP contract (§3) over a
// durable Store and an execution Runtime.
type Server struct {
	store   Store
	runtime Runtime
	log     *slog.Logger
	now     func() time.Time
	newID   func() string
	// resultToken is the shared control-plane bearer the /result callback
	// requires (ISI-8151). Empty → the endpoint is disabled (fail-closed, all
	// POSTs rejected 403) until the shared token is wired via the deploy Secret.
	resultToken string
	// metrics + tracer instrument the HTTP surface (ISI-8323 A3). Both bind to
	// the global OTel providers, so they are a no-op until otelinit.Setup wires
	// an exporter — unit tests (NewServer with the global no-op) are unaffected.
	metrics *Metrics
	tracer  trace.Tracer
	// workspace snapshots an actor's writable checkout on Suspend and restores
	// it on Resume (ISI-8597, inhouse WS-3). Nil → the walking-skeleton
	// behaviour (teardown-and-respawn, no workspace capture): a backward-compat
	// no-op, so deployments without a snapshot store keep working unchanged.
	workspace *workspace.Manager
}

// NewServer wires a Server. log may be nil (a discard logger is used).
func NewServer(store Store, runtime Runtime, log *slog.Logger) *Server {
	if log == nil {
		log = slog.New(slog.NewTextHandler(discard{}, nil))
	}
	return &Server{
		store:   store,
		runtime: runtime,
		log:     log,
		now:     time.Now,
		newID:   newActorID,
		metrics: DefaultMetrics(),
		tracer:  otel.Tracer(scopeName),
	}
}

// SetResultToken configures the shared bearer the actor→control-plane /result
// callback must present (ISI-8151). See handleResult for the auth semantics.
func (s *Server) SetResultToken(tok string) { s.resultToken = tok }

// SetWorkspace enables workspace Suspend/Resume (ISI-8597): Suspend tars the
// actor's checkout to m's store, Resume restores it. Nil keeps the
// walking-skeleton behaviour.
func (s *Server) SetWorkspace(m *workspace.Manager) { s.workspace = m }

// Handler returns the mux for all contract routes plus health probes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/actors", s.handleSpawn)
	mux.HandleFunc("GET /v1/actors/{id}", s.handleStatus)
	mux.HandleFunc("POST /v1/actors/{id}/result", s.handleResult)
	mux.HandleFunc("POST /v1/actors/{id}/suspend", s.handleSuspend)
	mux.HandleFunc("POST /v1/actors/{id}/resume", s.handleResume)
	mux.HandleFunc("DELETE /v1/actors/{id}", s.handleTerminate)
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /readyz", s.handleReadyz)
	return mux
}

func (s *Server) handleSpawn(w http.ResponseWriter, r *http.Request) {
	// Span wrapping the spawn decision (ISI-8323 A3). The context it carries is
	// what runtime.Spawn injects into the actor Job (W3C traceparent env), so an
	// actor run is one trace dispatch → spawn → result (A4 consumes the far end).
	ctx, span := s.tracer.Start(r.Context(), metricconv.SpanSubstrateSpawn)
	defer span.End()

	var req SpawnRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if req.ActorTemplate == "" || req.Image == "" {
		writeErr(w, http.StatusBadRequest, "actorTemplate and image are required")
		return
	}
	now := s.now()
	a := &Actor{
		ID:             s.newID(),
		ActorTemplate:  req.ActorTemplate,
		Image:          req.Image,
		Skill:          req.Skill,
		WorkOrder:      req.WorkOrder,
		ImageModel:     req.ImageModel,
		MemoryRef:      req.MemoryRef,
		WorkerSelector: req.WorkerSelector,
		TokenSecretRef: req.TokenSecretRef,
		State:          StateRunning,
		Phase:          PhaseSpawning,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	// Unbounded ids go on the span, never on a metric label (cardinality rule).
	span.SetAttributes(
		attribute.String(metricconv.AttrSubstrateActorId, a.ID),
		attribute.String(attrKind, a.ActorTemplate),
	)
	// Persist BEFORE spawning so a crash mid-spawn leaves a reap-able record.
	if err := s.store.Create(ctx, a); err != nil {
		s.log.Error("spawn: store create", slog.String("actor", a.ID), slog.Any("err", err))
		span.RecordError(err)
		span.SetStatus(codes.Error, "store create")
		writeErr(w, http.StatusInternalServerError, "could not persist actor")
		return
	}
	jobName, err := s.runtime.Spawn(ctx, a)
	if err != nil {
		a.State, a.Phase, a.Error = StateFailed, PhaseDone, err.Error()
		a.UpdatedAt = s.now()
		_ = s.store.Update(ctx, a)
		s.log.Error("spawn: runtime", slog.String("actor", a.ID), slog.Any("err", err))
		span.RecordError(err)
		span.SetStatus(codes.Error, "runtime spawn")
		s.metrics.RecordSpawned(ctx, a.ActorTemplate, false)
		writeErr(w, http.StatusBadGateway, "actor runtime could not spawn")
		return
	}
	a.JobName = jobName
	a.UpdatedAt = s.now()
	_ = s.store.Update(ctx, a)
	s.metrics.RecordSpawned(ctx, a.ActorTemplate, true)
	s.metrics.SetActorPhase(ctx, a.ID, a.Phase)
	writeJSON(w, http.StatusCreated, SpawnResponse{ActorID: a.ID, State: a.State})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	a, ok := s.load(w, r)
	if !ok {
		return
	}
	// Refresh execution state from the runtime unless already terminal/suspended.
	if a.State == StateRunning {
		st, ph, res, errStr, err := s.runtime.Observe(r.Context(), a)
		if err == nil {
			wasRunning := a.State
			a.State, a.Phase = st, ph
			if res != nil {
				a.Result = res
			}
			if errStr != "" {
				a.Error = errStr
			}
			a.UpdatedAt = s.now()
			_ = s.store.Update(r.Context(), a)
			// Move the live-occupancy gauge to the observed phase; a terminal
			// phase clears it. On the running → terminal edge (observed once,
			// since the next status skips Observe) record the run duration.
			s.metrics.SetActorPhase(r.Context(), a.ID, a.Phase)
			if wasRunning == StateRunning && (st == StateSucceeded || st == StateFailed) {
				outcome := "success"
				if st == StateFailed {
					outcome = "failure"
				}
				s.metrics.RecordDuration(r.Context(), a.ActorTemplate, outcome, s.now().Sub(a.CreatedAt).Seconds())
			}
		} else {
			s.log.Warn("status: observe", slog.String("actor", a.ID), slog.Any("err", err))
		}
	}
	writeJSON(w, http.StatusOK, StatusResponse{
		ActorID: a.ID, State: a.State, Phase: a.Phase, Result: a.Result, Error: a.Error,
	})
}

// handleResult ingests an actor's terminal Result (ISI-8151). A real media Job
// has no Result until it calls back here; without this path status always
// reports an empty Result → MediaFulfiller → ErrNoAsset. Last-writer-wins so a
// retried report is idempotent (never 5xx).
//
// AUTH (walking-skeleton v1): a single shared control-plane bearer, wired as a
// Secret into both the control plane (expected value) and every actor Job
// (presented via SUBSTRATE_RESULT_TOKEN, injected at Spawn). A valid bearer is
// trusted to report for any actor id — per-actor-scoped tokens are a v2
// hardening. An unconfigured token disables the endpoint entirely (fail-closed).
func (s *Server) handleResult(w http.ResponseWriter, r *http.Request) {
	ctx, span := s.tracer.Start(r.Context(), metricconv.SpanSubstrateResult)
	defer span.End()

	if !s.authzResult(w, r) {
		span.SetStatus(codes.Error, "auth rejected")
		s.metrics.RecordResult(ctx, ResultOutcomeAuthRejected)
		return
	}
	a, ok := s.load(w, r)
	if !ok {
		return
	}
	span.SetAttributes(attribute.String(metricconv.AttrSubstrateActorId, a.ID))
	var rep ResultReport
	if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if rep.AssetURL == "" && rep.PRURL == "" {
		writeErr(w, http.StatusBadRequest, "result requires assetUrl or prUrl")
		return
	}
	// Capture the reported Result; execution state is left to Observe (the Job
	// transitions to Succeeded on its own). Overwriting is intentional:
	// last-writer-wins makes a duplicate report (actor retry) idempotent.
	a.Result = &Result{PRURL: rep.PRURL, AssetURL: rep.AssetURL}
	a.UpdatedAt = s.now()
	if err := s.store.Update(ctx, a); err != nil {
		s.log.Error("result: store update", slog.String("actor", a.ID), slog.Any("err", err))
		span.RecordError(err)
		span.SetStatus(codes.Error, "store update")
		s.metrics.RecordResult(ctx, ResultOutcomeFailure)
		writeErr(w, http.StatusInternalServerError, "could not persist result")
		return
	}
	s.metrics.RecordResult(ctx, ResultOutcomeSuccess)
	// §4.4: count the ingested media run by image model and outcome. A report
	// that reaches here always carried a deliverable (the guard above rejected
	// an empty one), so the outcome is success; a failed run never POSTs and is
	// instead the spawned-but-no-result gap against spawned_total.
	s.metrics.RecordMediaRun(ctx, a.ImageModel, RunSuccess)
	writeJSON(w, http.StatusOK, StatusResponse{
		ActorID: a.ID, State: a.State, Phase: a.Phase, Result: a.Result, Error: a.Error,
	})
}

// authzResult enforces the shared-bearer gate for the /result callback. It
// returns false (and has already written the response) on any rejection.
func (s *Server) authzResult(w http.ResponseWriter, r *http.Request) bool {
	if s.resultToken == "" {
		writeErr(w, http.StatusForbidden, "result endpoint not configured")
		return false
	}
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(got), []byte(s.resultToken)) != 1 {
		writeErr(w, http.StatusUnauthorized, "invalid or missing credential")
		return false
	}
	return true
}

func (s *Server) handleSuspend(w http.ResponseWriter, r *http.Request) {
	a, ok := s.load(w, r)
	if !ok {
		return
	}
	// Workspace capture (ISI-8597) BEFORE teardown: tar the actor's checkout to
	// the snapshot store first, so a capture failure aborts the suspend with the
	// Job still running — we never destroy a working tree we could not snapshot.
	if s.workspace != nil {
		sha, err := s.workspace.Suspend(r.Context(), a.ID)
		if err != nil {
			s.log.Error("suspend: workspace snapshot", slog.String("actor", a.ID), slog.Any("err", err))
			writeErr(w, http.StatusBadGateway, "could not snapshot actor workspace")
			return
		}
		a.WorkspaceSnapshotSha = sha
	}
	// ADR-4: execution-only teardown. The actor has already flushed memory
	// (caller-enforced ordering); we tear down the Job and keep the record.
	if err := s.runtime.Teardown(r.Context(), a); err != nil {
		s.log.Error("suspend: teardown", slog.String("actor", a.ID), slog.Any("err", err))
		writeErr(w, http.StatusBadGateway, "could not suspend actor")
		return
	}
	a.State, a.Phase = StateSuspended, PhaseSuspended
	a.SnapshotID = "snap_" + a.ID
	a.UpdatedAt = s.now()
	if err := s.store.Update(r.Context(), a); err != nil {
		writeErr(w, http.StatusInternalServerError, "could not persist suspended state")
		return
	}
	// Suspend tears the Job down (ADR-4): the actor no longer occupies execution.
	s.metrics.ClearActorPhase(r.Context(), a.ID)
	writeJSON(w, http.StatusOK, SuspendResponse{ActorID: a.ID, State: a.State, SnapshotID: a.SnapshotID})
}

func (s *Server) handleResume(w http.ResponseWriter, r *http.Request) {
	a, ok := s.load(w, r)
	if !ok {
		return
	}
	if a.State != StateSuspended {
		writeErr(w, http.StatusConflict, "actor is not suspended")
		return
	}
	// Optional re-ground source (contract §3.4): passed to the actor, not read.
	var req ResumeRequest
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	if req.MemoryRef != (MemoryRef{}) {
		a.MemoryRef = req.MemoryRef
	}
	// Workspace restore (ISI-8597) BEFORE respawn: extract the suspended
	// checkout into a fresh volume so the resumed Job continues mid-run. A
	// missing snapshot (never captured, or reaped) falls back to a cold
	// rebuild — the pre-ISI-8597 behaviour; a corrupt/sha-mismatched snapshot
	// is fatal (we refuse to resume onto a bad tree).
	if s.workspace != nil {
		switch err := s.workspace.Resume(r.Context(), a.ID, a.WorkspaceSnapshotSha); {
		case err == nil:
		case errors.Is(err, workspace.ErrNoSnapshot):
			s.log.Warn("resume: no workspace snapshot, cold rebuild", slog.String("actor", a.ID))
		default:
			s.log.Error("resume: workspace restore", slog.String("actor", a.ID), slog.Any("err", err))
			writeErr(w, http.StatusBadGateway, "could not restore actor workspace")
			return
		}
	}
	jobName, err := s.runtime.Spawn(r.Context(), a)
	if err != nil {
		s.log.Error("resume: spawn", slog.String("actor", a.ID), slog.Any("err", err))
		writeErr(w, http.StatusBadGateway, "could not resume actor")
		return
	}
	a.JobName = jobName
	a.State, a.Phase = StateRunning, PhaseRegrounding
	a.UpdatedAt = s.now()
	if err := s.store.Update(r.Context(), a); err != nil {
		writeErr(w, http.StatusInternalServerError, "could not persist resumed state")
		return
	}
	// The actor re-enters the live set (its Job is recreated).
	s.metrics.SetActorPhase(r.Context(), a.ID, a.Phase)
	writeJSON(w, http.StatusOK, ResumeResponse{ActorID: a.ID, State: a.State})
}

func (s *Server) handleTerminate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a, err := s.store.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			// Idempotent terminate (contract §3.5): already gone → 204.
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeErr(w, http.StatusInternalServerError, "store error")
		return
	}
	if err := s.runtime.Teardown(r.Context(), a); err != nil {
		s.log.Error("terminate: teardown", slog.String("actor", a.ID), slog.Any("err", err))
		writeErr(w, http.StatusBadGateway, "could not terminate actor")
		return
	}
	if err := s.store.Delete(r.Context(), id); err != nil {
		writeErr(w, http.StatusInternalServerError, "could not delete actor record")
		return
	}
	s.metrics.ClearActorPhase(r.Context(), id)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "store not ready")
		return
	}
	w.WriteHeader(http.StatusOK)
}

// load fetches the path actor and writes 404/500 on failure.
func (s *Server) load(w http.ResponseWriter, r *http.Request) (*Actor, bool) {
	id := r.PathValue("id")
	a, err := s.store.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusNotFound, "actor not found")
			return nil, false
		}
		writeErr(w, http.StatusInternalServerError, "store error")
		return nil, false
	}
	return a, true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, errorBody{Error: msg})
}

// newActorID returns an opaque, collision-resistant id ("act_" + 16 hex bytes).
func newActorID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "act_" + hex.EncodeToString(b[:])
}

// discard is an io.Writer that drops everything (nil-logger sink).
type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
