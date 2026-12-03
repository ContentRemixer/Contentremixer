// metrics.go is the S4-verified observability layer for the request-time
// go-git cloner (ISI-8159, child of ISI-8123 T2). It instruments the
// clone-or-refresh path (clone.go) with the signals the story calls for
// (deliverable 4):
//
//   - clone/refresh latency, labelled by operation (clone|refresh) and outcome;
//   - cache hit (refresh of an existing checkout) vs miss (fresh clone);
//   - clone/refresh failures.
//
// Like app/internal/fulfill/metrics.go and app/internal/telemetry, this depends
// ONLY on the OpenTelemetry metric API (never the SDK): instruments are built
// against whatever MeterProvider is installed, defaulting to the global one,
// which is a no-op until main.go wires an OTLP exporter (setupOTLP, gated on
// OTEL_EXPORTER_OTLP_ENDPOINT). Recording is therefore a cheap no-op out of the
// box and becomes live telemetry once an exporter is set (ISI-8137 pattern).
//
// Cardinality discipline (the O11y "cardinality is the enemy" rule): every
// metric label here is drawn from a bounded set — a two-value operation enum
// and a two-value outcome enum. Unbounded values (repo names, refs, error
// strings) are log fields on the loop, never metric labels — in particular the
// repo is deliberately NOT a label (an org-installed deployment clones an
// unbounded set of repos).
package gitsource

import (
	"context"
	"errors"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// scopeName is the OTel instrumentation scope for every cloner instrument, the
// import path of this package per OTel convention.
const scopeName = "github.com/ContentRemixer/Contentremixer/app/internal/pipeline/gitsource"

// Metric names, in the contentremixer.* namespace the rest of the project's
// telemetry uses (ISI-8137).
const (
	// MetricCloneDuration — clone/refresh latency of one Prepare, labelled by
	// operation and outcome.
	// instrument: histogram, unit: s
	MetricCloneDuration = "contentremixer.recycle.source_clone.duration"
	// MetricCloneTotal — count of Prepare calls by operation and outcome; the
	// denominator companion to the duration histogram and the base for a
	// cache-hit ratio (clone = miss, refresh = hit) and a success SLI.
	// instrument: counter, unit: 1
	MetricCloneTotal = "contentremixer.recycle.source_clone.total"
)

// Attribute keys. Bounded by construction (see the cardinality note above).
const (
	attrOperation = "contentremixer.recycle.source_clone.operation"
	attrOutcome   = "contentremixer.recycle.source_clone.outcome"
)

// Operation is the bounded clone-path enum: a fresh clone is a cache MISS, an
// in-place refresh of an existing checkout is a cache HIT.
type Operation string

const (
	// OpClone — a fresh clone into an empty/absent per-repo dir (cache miss).
	OpClone Operation = "clone"
	// OpRefresh — a fetch+reset of an existing checkout (cache hit).
	OpRefresh Operation = "refresh"
)

// Outcome is the bounded terminal-result enum for one Prepare.
type Outcome string

const (
	// OutcomeOK — the checkout is ready at the requested ref.
	OutcomeOK Outcome = "ok"
	// OutcomeError — the clone/refresh failed; the run fails closed.
	OutcomeError Outcome = "error"
)

// bucketsCloneDurationS bounds the clone/refresh latency histogram. A shallow
// depth-1 clone of a content repo is network-bound and typically sub-second to
// a few seconds; the buckets span that through a slow-network tail.
var bucketsCloneDurationS = []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60}

// Metrics holds the cloner instruments. Build one with New (typically via
// DefaultMetrics) and share it; it is safe for concurrent use. A nil *Metrics
// is a valid no-op receiver, so the cloner can run uninstrumented (e.g. in unit
// tests) without nil checks at every call site.
type Metrics struct {
	duration metric.Float64Histogram
	total    metric.Int64Counter
}

// New constructs the instrument set against mp. A nil provider falls back to the
// installed global (otel.GetMeterProvider), which defaults to a no-op. The
// returned *Metrics always has usable (never nil) instruments even if some
// failed to register; the joined error is advisory.
func New(mp metric.MeterProvider) (*Metrics, error) {
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	meter := mp.Meter(scopeName, metric.WithInstrumentationVersion("0.1.0"))

	var errs []error
	h, err := meter.Float64Histogram(MetricCloneDuration,
		metric.WithUnit("s"),
		metric.WithDescription("Clone/refresh latency of one request-time recycle source Prepare."),
		metric.WithExplicitBucketBoundaries(bucketsCloneDurationS...))
	errs = append(errs, err)
	c, err := meter.Int64Counter(MetricCloneTotal,
		metric.WithUnit("1"),
		metric.WithDescription("Count of recycle source Prepare calls by operation (clone=miss|refresh=hit) and outcome."))
	errs = append(errs, err)

	return &Metrics{duration: h, total: c}, errors.Join(errs...)
}

// defaultMetrics memoises a *Metrics built against the installed global meter
// provider. The global provider delegates, so instruments created here before
// SetMeterProvider wire up when a real provider is later installed — one build
// is correct for the process lifetime (same contract as telemetry.Default and
// fulfill.DefaultMetrics).
var defaultMetrics = sync.OnceValue(func() *Metrics {
	m, _ := New(otel.GetMeterProvider())
	return m
})

// DefaultMetrics returns the process-wide *Metrics bound to the global OTel
// meter provider. It is a no-op until the operator installs an exporter.
func DefaultMetrics() *Metrics { return defaultMetrics() }

// Record publishes one Prepare's latency and outcome (duration histogram +
// total counter), labelled by operation (clone=miss|refresh=hit) and outcome.
func (m *Metrics) Record(ctx context.Context, op Operation, outcome Outcome, seconds float64) {
	if m == nil {
		return
	}
	set := metric.WithAttributes(
		attribute.String(attrOperation, string(op)),
		attribute.String(attrOutcome, string(outcome)),
	)
	m.duration.Record(ctx, seconds, set)
	m.total.Add(ctx, 1, set)
}
