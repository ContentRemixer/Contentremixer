// metrics.go instruments the substrate control-plane HTTP surface (ISI-8323
// A3). It gives the substrate process — which had no telemetry at all — the
// actor-lifecycle signals the observability plan §4.3 calls for:
//
//   - actors.spawned_total  — spawn attempts, by actor kind and result;
//   - actors.live           — current live (non-terminal) actor occupancy by phase;
//   - result.received_total — actor /result callbacks, by outcome;
//   - gc.reaped_total       — actor records reaped (external run-gc / future reaper);
//   - actor.duration        — spawn→terminal wall-clock, by kind and outcome.
//
// Like app/internal/fulfill/metrics.go and app/internal/telemetry, this depends
// ONLY on the OpenTelemetry metric API (never the SDK): instruments bind to
// whatever MeterProvider is installed, defaulting to the global one, which is a
// no-op until the process wires an OTLP exporter (otelinit.Setup, gated on
// OTEL_EXPORTER_OTLP_ENDPOINT). Recording is a cheap no-op out of the box and
// becomes live telemetry once an exporter is set — so non-cluster/e2e runs that
// never configure an endpoint stay clean.
//
// Cardinality discipline (the O11y "cardinality is the enemy" rule): every
// label is drawn from a bounded set — the actor kind (the ActorTemplate: a
// handful of template names), a coarse result/outcome enum, and the Phase enum.
// Unbounded values (actor ids, repo, error strings) are span attributes or log
// fields, never metric labels.
package substrate

import (
	"context"
	"errors"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/ContentRemixer/Contentremixer/app/internal/telemetry/metricconv"
)

// scopeName is the OTel instrumentation scope for every substrate instrument,
// the import path of this package per OTel convention.
const scopeName = "github.com/ContentRemixer/Contentremixer/app/internal/substrate"

// Metric names, in the contentremixer.* namespace shared by the rest of the
// project's telemetry. Defined inline (as fulfill/metrics.go and telemetry.go
// do); promotion into the Weaver registry is ISI-8323 A6, not a blocker here.
const (
	// MetricSpawnedTotal — spawn attempts, by kind and result{success|error}.
	MetricSpawnedTotal = metricconv.MetricSubstrateActorsSpawnedTotal
	// MetricActorsLive — live (non-terminal) actor occupancy, by phase.
	MetricActorsLive = metricconv.MetricSubstrateActorsLive
	// MetricResultReceivedTotal — actor /result callbacks, by outcome.
	MetricResultReceivedTotal = metricconv.MetricSubstrateResultReceivedTotal
	// MetricGCReapedTotal — actor records reaped (the external run-gc path /
	// ISI-8174 or a future in-process reaper). No in-binary call site yet; the
	// recorder exists so the series is ready when a reaper is wired.
	MetricGCReapedTotal = metricconv.MetricSubstrateGcReapedTotal
	// MetricActorDuration — spawn→terminal wall-clock of one actor, by kind and
	// outcome. instrument: histogram, unit: s
	MetricActorDuration = metricconv.MetricSubstrateActorDuration
	// MetricMediaRunTotal — ingested media-actor results, by image model and
	// outcome (ISI-8323 A4 §4.4). The control-plane-side half of the media-run
	// signal: a run that completes POSTs its result and is counted here; a
	// crash-looping actor that never POSTs is NOT counted, so it shows as a
	// spawned-but-no-result gap against spawned_total (the C-phase crash-loop
	// detector). instrument: counter, unit: 1
	MetricMediaRunTotal = metricconv.MetricMediaRunTotal
)

// Attribute keys, sourced from the generated Weaver registry constants (ISI-8340)
// so the names are a contract, not string literals.
const (
	attrKind    = metricconv.AttrSubstrateKind
	attrResult  = metricconv.AttrSubstrateResult
	attrOutcome = metricconv.AttrSubstrateOutcome
	attrPhase   = metricconv.AttrSubstratePhase
	// media.run_total labels live in the media.* namespace (§4.6), distinct
	// from the substrate.* keys above.
	attrMediaModel   = metricconv.AttrMediaModel
	attrMediaOutcome = metricconv.AttrMediaOutcome
)

// modelNone is the `model` label for a media run that carried no image model
// (keeps the series bounded and explicit rather than emitting "").
const modelNone = "none"

// RunOutcome is the bounded outcome enum on media.run_total.
type RunOutcome string

const (
	// RunSuccess — the actor reported a terminal deliverable (assetUrl or prUrl).
	// This is the only outcome ingested today: the /result handler rejects an
	// empty report, and a failed run never POSTs (it is the absence gap vs
	// spawned_total). The enum is kept open for a future actor-reported failure.
	RunSuccess RunOutcome = "success"
)

// ResultOutcome is the bounded outcome enum for the /result callback.
type ResultOutcome string

const (
	ResultOutcomeSuccess      ResultOutcome = "success"
	ResultOutcomeFailure      ResultOutcome = "failure"
	ResultOutcomeAuthRejected ResultOutcome = "auth_rejected"
)

// bucketsActorDurationS bounds the spawn→terminal histogram. A media actor run
// (scrape/graphic Job) is seconds-to-minutes, so buckets span sub-second
// through several minutes.
var bucketsActorDurationS = []float64{0.5, 1, 2, 5, 10, 30, 60, 120, 300, 600}

// livePhases is the set of phases that count as live occupancy on the
// actors.live gauge. A phase outside this set (suspended, done) means the actor
// has left the live set — so SetActorPhase with such a phase decrements it.
var livePhases = map[Phase]bool{
	PhaseSpawning:    true,
	PhaseWorking:     true,
	PhaseFlushing:    true,
	PhaseRegrounding: true,
}

// Metrics holds the substrate instruments plus the small amount of in-process
// state the actors.live occupancy gauge needs. Build one with New (via
// DefaultMetrics) and share it; it is safe for concurrent use. A nil *Metrics
// is a valid no-op receiver, so the Server can run uninstrumented (unit tests)
// without nil checks at every call site.
type Metrics struct {
	spawned       metric.Int64Counter
	live          metric.Int64UpDownCounter
	result        metric.Int64Counter
	reaped        metric.Int64Counter
	duration      metric.Float64Histogram
	mediaRunTotal metric.Int64Counter

	// livePhase tracks, per actor id, the phase currently counted on the
	// actors.live gauge, so SetActorPhase can decrement the old phase and
	// increment the new one — keeping every per-phase series net-correct across
	// transitions. In-process (rebuilt from spawns after a restart); a gauge is
	// allowed to be eventually consistent after a control-plane restart.
	mu        sync.Mutex
	livePhase map[string]Phase
}

// New constructs the instrument set against mp. A nil provider falls back to
// the installed global (otel.GetMeterProvider), which defaults to a no-op. The
// returned *Metrics always has usable (never nil) instruments even if some
// failed to register; the joined error is advisory.
func New(mp metric.MeterProvider) (*Metrics, error) {
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	meter := mp.Meter(scopeName, metric.WithInstrumentationVersion("0.1.0"))

	var errs []error
	cnt := func(name, desc string) metric.Int64Counter {
		c, err := meter.Int64Counter(name, metric.WithUnit("1"), metric.WithDescription(desc))
		errs = append(errs, err)
		return c
	}

	m := &Metrics{livePhase: make(map[string]Phase)}
	m.spawned = cnt(MetricSpawnedTotal, "Count of actor spawn attempts, by kind and result.")
	udc, err := meter.Int64UpDownCounter(MetricActorsLive,
		metric.WithUnit("1"),
		metric.WithDescription("Live (non-terminal) actors currently occupying the substrate, by phase."))
	errs = append(errs, err)
	m.live = udc
	m.result = cnt(MetricResultReceivedTotal, "Count of actor /result callbacks received, by outcome.")
	m.reaped = cnt(MetricGCReapedTotal, "Count of actor records reaped by the run-gc path.")
	m.mediaRunTotal = cnt(MetricMediaRunTotal, "Count of ingested media-actor results, by image model and outcome.")
	h, err := meter.Float64Histogram(MetricActorDuration,
		metric.WithUnit("s"),
		metric.WithDescription("Spawn → terminal wall-clock of one actor, by kind and outcome."),
		metric.WithExplicitBucketBoundaries(bucketsActorDurationS...))
	errs = append(errs, err)
	m.duration = h

	return m, errors.Join(errs...)
}

// defaultMetrics memoises a *Metrics built against the installed global meter
// provider. The global provider delegates, so instruments created here before
// SetMeterProvider wire up when a real provider is later installed — one build
// is correct for the process lifetime (same contract as fulfill.Default).
var defaultMetrics = sync.OnceValue(func() *Metrics {
	m, _ := New(otel.GetMeterProvider())
	return m
})

// DefaultMetrics returns the process-wide *Metrics bound to the global OTel
// meter provider. It is a no-op until otelinit.Setup installs an exporter.
func DefaultMetrics() *Metrics { return defaultMetrics() }

// RecordSpawned records one spawn attempt: result=success when the runtime
// accepted the actor, result=error when Spawn failed. kind is the actor
// template (bounded).
func (m *Metrics) RecordSpawned(ctx context.Context, kind string, ok bool) {
	if m == nil {
		return
	}
	result := "error"
	if ok {
		result = "success"
	}
	m.spawned.Add(ctx, 1, metric.WithAttributes(
		attribute.String(attrKind, kind),
		attribute.String(attrResult, result),
	))
}

// RecordResult records one /result callback by outcome.
func (m *Metrics) RecordResult(ctx context.Context, outcome ResultOutcome) {
	if m == nil {
		return
	}
	m.result.Add(ctx, 1, metric.WithAttributes(attribute.String(attrOutcome, string(outcome))))
}

// RecordMediaRun increments media.run_total for one ingested actor result
// (§4.4). model is the actor's image-model alias (empty → "none"); outcome is
// the terminal outcome of the run.
func (m *Metrics) RecordMediaRun(ctx context.Context, model string, outcome RunOutcome) {
	if m == nil {
		return
	}
	if model == "" {
		model = modelNone
	}
	m.mediaRunTotal.Add(ctx, 1, metric.WithAttributes(
		attribute.String(attrMediaModel, model),
		attribute.String(attrMediaOutcome, string(outcome)),
	))
}

// RecordReaped records n reaped actor records (gc.reaped_total). No in-binary
// caller yet — the run-gc reaper is an external CronJob (ISI-8174); this is the
// control-plane-side recorder for when an in-process reaper is wired (A4).
func (m *Metrics) RecordReaped(ctx context.Context, n int) {
	if m == nil || n <= 0 {
		return
	}
	m.reaped.Add(ctx, int64(n))
}

// RecordDuration records one actor's spawn→terminal wall-clock, by kind and
// outcome{success|failure}.
func (m *Metrics) RecordDuration(ctx context.Context, kind, outcome string, seconds float64) {
	if m == nil {
		return
	}
	m.duration.Record(ctx, seconds, metric.WithAttributes(
		attribute.String(attrKind, kind),
		attribute.String(attrOutcome, outcome),
	))
}

// SetActorPhase moves the actor's contribution to the actors.live gauge to
// phase: it decrements whatever phase the actor was last counted under and, if
// phase is a live phase, increments the new one. A non-live phase (suspended,
// done) just clears the actor — so a single call per observed transition keeps
// every per-phase series net-correct. Idempotent for an unchanged phase.
func (m *Metrics) SetActorPhase(ctx context.Context, actorID string, phase Phase) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old, had := m.livePhase[actorID]
	if had && old == phase {
		return // already counted under this phase
	}
	if had {
		m.live.Add(ctx, -1, metric.WithAttributes(attribute.String(attrPhase, string(old))))
		delete(m.livePhase, actorID)
	}
	if livePhases[phase] {
		m.live.Add(ctx, 1, metric.WithAttributes(attribute.String(attrPhase, string(phase))))
		m.livePhase[actorID] = phase
	}
}

// ClearActorPhase removes the actor from the actors.live gauge (terminate /
// delete). Idempotent — clearing an already-cleared actor is a no-op.
func (m *Metrics) ClearActorPhase(ctx context.Context, actorID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, had := m.livePhase[actorID]; had {
		m.live.Add(ctx, -1, metric.WithAttributes(attribute.String(attrPhase, string(old))))
		delete(m.livePhase, actorID)
	}
}
