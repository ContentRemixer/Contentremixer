// observe.go re-homes the ISI-8323 run-lifecycle signals ONTO OUR SIDE of the
// dispatch port (ISI-8430 WS-6, ISI-8429 §6.2/§6.5). It is the "launcher"
// observability layer the port contract promises:
//
//	port.go: "The run/transition/outcome signals (ISI-8323) are emitted by our
//	launcher above the port and are backend-agnostic; this label lets the
//	benchmark gate (ISI-8536) attribute them per backend."
//
// Why it has to live here and not in a backend. The inhouse substrate CONTROL
// PLANE emits rich run signals of its own (app/internal/substrate/metrics.go:
// contentremixer.substrate.*) — but those come from OUR server process. The
// agentsubstrate backend talks to an UPSTREAM control plane that emits none of
// them, so the moment config flips Backend=agentsubstrate those series go dark.
// A dashboard/alert keyed on a backend-specific series would silently stop
// firing after the cutover — the worst observability failure mode. WS-6 fixes
// that by emitting a UNIFORM, backend-agnostic run signal from the caller side
// of the port, so both backends look identical to observability and only the
// `backend` label distinguishes them (the ISI-8536 gate's per-backend view).
//
// These launcher signals live in their own contentremixer.dispatch.run.*
// namespace — deliberately NOT the substrate.* names — so they never collide
// with or double-count the inhouse server-side series. substrate.* stays as
// inhouse-only control-plane richness; dispatch.run.* is the cross-backend lens.
//
// Trace propagation (§6.2 "TRACEPARENT propagated into the workload"): the Spawn
// span started here is the current span when the wrapped backend makes its
// launch call, so the backend's HTTP client injects OUR W3C traceparent on the
// wire and the backend plants it as workload env — one trace from launcher →
// spawn → actor, regardless of which backend ran it. The launcher-side half of
// that propagation is backend-agnostic and lives here; the env-plant is the
// backend's job (the inhouse server + the agentsubstrate adapter each do it).
//
// Like the rest of this package it depends ONLY on the OTel API (never the SDK):
// instruments bind to the installed global providers, no-ops until an exporter
// is wired — so an uninstrumented build stays clean and a nil *RunMetrics is a
// valid no-op receiver.
package dispatch

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	tnoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch/port"
)

// Launcher-side run-signal names. Kept in the contentremixer.dispatch.run.*
// namespace (above the port, backend-agnostic) so they never collide with the
// inhouse server-side contentremixer.substrate.* series. Defined inline as the
// sibling dispatch metrics.go and substrate/metrics.go do; promotion into the
// Weaver registry (metricconv) is the ISI-8323 A6 follow-up, not a blocker here.
const (
	// MetricRunSpawnedTotal — count of run launches through the port, by backend
	// and result{success|error}. The denominator for the per-backend launch SLI
	// and the signal that survives a backend swap unchanged.
	// instrument: counter, unit: 1
	MetricRunSpawnedTotal = "contentremixer.dispatch.run.spawned_total"
	// MetricRunLive — current in-flight runs launched through the port, by
	// backend. +1 on a successful spawn, -1 when a run first reaches a terminal
	// state (or on terminate). The backend-agnostic mirror of substrate.actors.live.
	// instrument: updowncounter, unit: 1
	MetricRunLive = "contentremixer.dispatch.run.live"
	// MetricRunDuration — spawn→terminal wall-clock of one run, by backend and
	// outcome{success|failure}. Measured on OUR side of the port, so it is
	// comparable across backends for the ISI-8536 parity gate.
	// instrument: histogram, unit: s
	MetricRunDuration = "contentremixer.dispatch.run.duration"
)

// Launcher-side attribute keys. Bounded by construction: `backend` is the
// two-value port enum (inhouse|agentsubstrate), `result`/`outcome` are small
// enums. The unbounded actor id rides as a span attribute only, never a label.
const (
	attrBackend    = "contentremixer.dispatch.backend"
	attrRunResult  = "contentremixer.dispatch.run.result"
	attrRunOutcome = "contentremixer.dispatch.run.outcome"
	attrActorID    = "contentremixer.dispatch.actor_id"
)

// Run result/outcome enums (bounded label sets).
const (
	runResultSuccess = "success"
	runResultError   = "error"
	runOutcomeOK     = "success"
	runOutcomeFailed = "failure"
)

// bucketsRunDurationS bounds the spawn→terminal histogram. A run is a media
// actor (scrape/graphic/video Job) or a recycle actor — seconds through several
// minutes — so the buckets mirror substrate.actor.duration.
var bucketsRunDurationS = []float64{0.5, 1, 2, 5, 10, 30, 60, 120, 300, 600}

// RunMetrics holds the launcher-side run instruments plus the small in-process
// state the live gauge + duration histogram need (spawn time per actor id). A
// nil *RunMetrics is a valid no-op receiver. Safe for concurrent use.
type RunMetrics struct {
	spawned  metric.Int64Counter
	live     metric.Int64UpDownCounter
	duration metric.Float64Histogram
	tracer   trace.Tracer

	// started tracks the spawn wall-clock per in-flight actor id, so the first
	// terminal Status (or Terminate) can close the duration histogram and
	// decrement the live gauge exactly once.
	//
	// ponytail: in-process map, rebuilt empty after a launcher restart — a run
	// in flight across a restart leaks one `live` increment and records no
	// duration (same eventual-consistency ceiling substrate.Metrics.livePhase
	// already accepts for a control-plane restart). Upgrade path: persist
	// spawn-time on the request row if cross-restart balance ever matters.
	mu      sync.Mutex
	started map[string]time.Time
}

// NewRunMetrics constructs the launcher instrument set against mp and a tracer
// from tp. Nil providers fall back to the installed globals (no-op until an
// exporter is wired). The returned *RunMetrics always has usable instruments.
func NewRunMetrics(mp metric.MeterProvider, tp trace.TracerProvider) *RunMetrics {
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	meter := mp.Meter(scopeName, metric.WithInstrumentationVersion("0.1.0"))
	spawned, _ := meter.Int64Counter(MetricRunSpawnedTotal,
		metric.WithUnit("1"),
		metric.WithDescription("Count of run launches through the dispatch port, by backend and result."))
	live, _ := meter.Int64UpDownCounter(MetricRunLive,
		metric.WithUnit("1"),
		metric.WithDescription("In-flight runs launched through the dispatch port, by backend."))
	duration, _ := meter.Float64Histogram(MetricRunDuration,
		metric.WithUnit("s"),
		metric.WithDescription("Spawn→terminal wall-clock of one run, by backend and outcome."),
		metric.WithExplicitBucketBoundaries(bucketsRunDurationS...))
	return &RunMetrics{
		spawned:  spawned,
		live:     live,
		duration: duration,
		tracer:   tp.Tracer(scopeName, trace.WithInstrumentationVersion("0.1.0")),
		started:  make(map[string]time.Time),
	}
}

// defaultRunMetrics memoises a *RunMetrics bound to the global providers (one
// build is correct for the process lifetime — same contract as DefaultMetrics).
var defaultRunMetrics = sync.OnceValue(func() *RunMetrics {
	return NewRunMetrics(otel.GetMeterProvider(), otel.GetTracerProvider())
})

// DefaultRunMetrics returns the process-wide launcher *RunMetrics bound to the
// global OTel providers. A no-op until an OTLP exporter is installed.
func DefaultRunMetrics() *RunMetrics { return defaultRunMetrics() }

func (m *RunMetrics) tr() trace.Tracer {
	if m == nil || m.tracer == nil {
		return tnoop.NewTracerProvider().Tracer(scopeName)
	}
	return m.tracer
}

// recordSpawn records one launch and, on success, starts tracking the run.
func (m *RunMetrics) recordSpawn(ctx context.Context, backend, actorID string, ok bool) {
	if m == nil {
		return
	}
	result := runResultError
	if ok {
		result = runResultSuccess
	}
	m.spawned.Add(ctx, 1, metric.WithAttributes(
		attribute.String(attrBackend, backend),
		attribute.String(attrRunResult, result),
	))
	if !ok || actorID == "" {
		return
	}
	m.mu.Lock()
	m.started[actorID] = time.Now()
	m.mu.Unlock()
	m.live.Add(ctx, 1, metric.WithAttributes(attribute.String(attrBackend, backend)))
}

// recordTerminal closes a run exactly once: it records the spawn→terminal
// duration (when the spawn time is known) and decrements the live gauge. A
// second call for the same actor id is a no-op, so a terminal Status followed by
// a Terminate (or a duplicate poll) keeps every series net-correct.
func (m *RunMetrics) recordTerminal(ctx context.Context, backend, actorID, outcome string) {
	if m == nil || actorID == "" {
		return
	}
	m.mu.Lock()
	start, had := m.started[actorID]
	if had {
		delete(m.started, actorID)
	}
	m.mu.Unlock()
	if !had {
		return // already closed, or never tracked (spawn failed) — nothing to balance
	}
	if outcome != "" {
		m.duration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(
			attribute.String(attrBackend, backend),
			attribute.String(attrRunOutcome, outcome),
		))
	}
	m.live.Add(ctx, -1, metric.WithAttributes(attribute.String(attrBackend, backend)))
}

// ObservingDispatcher wraps any port.Dispatcher with the backend-agnostic
// ISI-8323 run signals (WS-6). It is itself a port.Dispatcher, so it composes
// transparently: callers hold the wrapped Dispatcher and never learn it is
// instrumented, and the `backend` label on every signal comes from the wrapped
// backend's own Backend() — so inhouse and agentsubstrate runs are one uniform
// series distinguished only by that label.
//
// The optional verbs (Suspend/Resume) pass straight through uninstrumented: they
// are off the media critical path (port.go) and a backend may not support them,
// so there is no run-lifecycle signal to attach to them.
type ObservingDispatcher struct {
	// Inner is the wrapped backend. Required.
	Inner port.Dispatcher
	// Metrics is the launcher observability layer; nil → DefaultRunMetrics() (a
	// no-op until an exporter is wired), so a zero-value wrapper still instruments
	// in production.
	Metrics *RunMetrics
}

var _ port.Dispatcher = (*ObservingDispatcher)(nil)

// NewObservingDispatcher wraps inner so its runs emit the WS-6 launcher signals.
func NewObservingDispatcher(inner port.Dispatcher, m *RunMetrics) *ObservingDispatcher {
	return &ObservingDispatcher{Inner: inner, Metrics: m}
}

func (o *ObservingDispatcher) metrics() *RunMetrics {
	if o.Metrics != nil {
		return o.Metrics
	}
	return DefaultRunMetrics()
}

// Backend implements port.Dispatcher — the wrapped backend's identity, which is
// also the `backend` label on every signal this wrapper emits.
func (o *ObservingDispatcher) Backend() string { return o.Inner.Backend() }

// Spawn launches a run inside a `dispatch.run.spawn` span (the span whose trace
// context the backend propagates into the workload) and records the launch by
// backend and result.
func (o *ObservingDispatcher) Spawn(ctx context.Context, req port.SpawnRequest) (port.SpawnResponse, error) {
	backend := o.Inner.Backend()
	ctx, span := o.metrics().tr().Start(ctx, "dispatch.run.spawn", trace.WithAttributes(
		attribute.String(attrBackend, backend),
		attribute.String(attrKind, req.ActorTemplate),
	))
	defer span.End()

	resp, err := o.Inner.Spawn(ctx, req)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, runResultError)
		o.metrics().recordSpawn(ctx, backend, "", false)
		return resp, err
	}
	span.SetAttributes(attribute.String(attrActorID, resp.ActorID))
	o.metrics().recordSpawn(ctx, backend, resp.ActorID, true)
	return resp, nil
}

// Status polls the run and, the first time it observes a terminal state, closes
// the run's duration + live signals (by backend and success/failure outcome).
func (o *ObservingDispatcher) Status(ctx context.Context, actorID string) (port.StatusResponse, error) {
	resp, err := o.Inner.Status(ctx, actorID)
	if err != nil {
		return resp, err
	}
	if resp.State.Terminal() {
		o.metrics().recordTerminal(ctx, o.Inner.Backend(), actorID, terminalOutcome(resp.State))
	}
	return resp, nil
}

// Terminate reaps the run inside a span and, only on a SUCCESSFUL reap, balances
// the live gauge for a run that was terminated before a terminal Status was
// observed (no duration in that case — a reap is not a run outcome). A FAILED
// reap leaves the run counted as live: the actor is not confirmed gone, so a
// retry or a later terminal Status still closes it (ISI-8569 review note). The
// decrement is idempotent regardless, so a reap after a terminal Status is a
// no-op.
func (o *ObservingDispatcher) Terminate(ctx context.Context, actorID string) error {
	backend := o.Inner.Backend()
	ctx, span := o.metrics().tr().Start(ctx, "dispatch.run.terminate", trace.WithAttributes(
		attribute.String(attrBackend, backend),
		attribute.String(attrActorID, actorID),
	))
	defer span.End()

	err := o.Inner.Terminate(ctx, actorID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "")
		return err // run not confirmed reaped — keep it counted as live
	}
	// Pass an empty outcome so no duration is recorded — a reap is not a run result.
	o.metrics().recordTerminal(ctx, backend, actorID, "")
	return nil
}

// Suspend passes through (optional verb — no run-lifecycle signal).
func (o *ObservingDispatcher) Suspend(ctx context.Context, actorID string) (port.SuspendResponse, error) {
	return o.Inner.Suspend(ctx, actorID)
}

// Resume passes through (optional verb — no run-lifecycle signal).
func (o *ObservingDispatcher) Resume(ctx context.Context, actorID string, req port.ResumeRequest) (port.ResumeResponse, error) {
	return o.Inner.Resume(ctx, actorID, req)
}

// terminalOutcome maps a terminal port.State onto the bounded run-outcome label.
func terminalOutcome(s port.State) string {
	if s == port.StateSucceeded {
		return runOutcomeOK
	}
	return runOutcomeFailed
}
