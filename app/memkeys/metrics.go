// metrics.go is WS B6's (ISI-8456) observability layer for the MemKeys client.
// It instruments the single network chokepoint — Client.do, through which all
// four operations (Store/Fetch/Search/Traverse) pass — with the signals the
// story calls for: memkeys write/read success/fail counts and request latency,
// wired to the existing OTLP pipeline.
//
// Like app/internal/fulfill/metrics.go and app/internal/pipeline/gitsource, this
// depends ONLY on the OpenTelemetry metric API (never the SDK): instruments are
// built against whatever MeterProvider is installed, defaulting to the global
// one, which is a no-op until main wires an OTLP exporter (ISI-8137 pattern).
// Recording is a cheap no-op out of the box and becomes live telemetry once an
// exporter is set, so an unwired deployment (local dev, CI, a cluster before WS
// B5) pays nothing.
//
// Cardinality discipline (the O11y "cardinality is the enemy" rule): every label
// is drawn from a bounded set — a four-value operation enum, a two-value
// write/read kind, a two-value outcome, and (on error only) the closed
// {code,retriable,detail} taxonomy collapsed to a bounded code set. Unbounded
// values (content ids, error detail strings, base URLs) are never labels; they
// live on the Recorder's log line (facts.go) instead.
package memkeys

import (
	"context"
	"errors"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// scopeName is the OTel instrumentation scope — the import path of this package
// per OTel convention.
const scopeName = "github.com/ContentRemixer/Contentremixer/app/memkeys"

// Metric names, in the contentremixer.* namespace the rest of the project's
// telemetry uses (ISI-8137).
const (
	// MetricRequestDuration — latency of one MemKeys call, labelled by operation,
	// kind (write|read) and outcome (ok|error).
	// instrument: histogram, unit: s
	MetricRequestDuration = "contentremixer.memkeys.request.duration"
	// MetricRequestTotal — count of MemKeys calls by operation, kind and outcome
	// (plus the taxonomy code on error). The denominator for a success SLI and
	// the write/read fail rate that the fail-open path (facts.go) swallows.
	// instrument: counter, unit: 1
	MetricRequestTotal = "contentremixer.memkeys.request.total"
)

// Attribute keys. Bounded by construction (see the cardinality note above).
const (
	attrMKOperation = "contentremixer.memkeys.operation" // store|fetch|search|traverse
	attrMKKind      = "contentremixer.memkeys.kind"      // write|read
	attrMKOutcome   = "contentremixer.memkeys.outcome"   // ok|error
	attrMKCode      = "contentremixer.memkeys.code"      // taxonomy code, on error only
)

// operation is the bounded per-call enum. Store is the only write; the three
// reads (fetch|search|traverse) share kind=read.
type operation string

const (
	opStore    operation = "store"
	opFetch    operation = "fetch"
	opSearch   operation = "search"
	opTraverse operation = "traverse"
)

// kind collapses the operation to the write/read axis the story names.
func (o operation) kind() string {
	if o == opStore {
		return "write"
	}
	return "read"
}

// bucketsRequestS bounds the request-latency histogram. One call is bounded by
// DefaultTimeout (2s); the buckets span a fast in-cluster round-trip through the
// timeout tail.
var bucketsRequestS = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 5}

// Metrics holds the client instruments. Build one with NewMetrics (typically via
// DefaultMetrics) and share it; it is safe for concurrent use. A nil *Metrics is
// a valid no-op receiver, so the client runs uninstrumented (unit tests) without
// nil checks at every call site.
type Metrics struct {
	duration metric.Float64Histogram
	total    metric.Int64Counter
}

// NewMetrics constructs the instrument set against mp. A nil provider falls back
// to the installed global (otel.GetMeterProvider), which defaults to a no-op.
// The returned *Metrics always has usable (never nil) instruments even if some
// failed to register; the joined error is advisory.
func NewMetrics(mp metric.MeterProvider) (*Metrics, error) {
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	meter := mp.Meter(scopeName, metric.WithInstrumentationVersion("0.1.0"))

	var errs []error
	h, err := meter.Float64Histogram(MetricRequestDuration,
		metric.WithUnit("s"),
		metric.WithDescription("Latency of one MemKeys call, by operation, kind (write|read) and outcome."),
		metric.WithExplicitBucketBoundaries(bucketsRequestS...))
	errs = append(errs, err)
	c, err := meter.Int64Counter(MetricRequestTotal,
		metric.WithUnit("1"),
		metric.WithDescription("Count of MemKeys calls by operation, kind, outcome (and taxonomy code on error)."))
	errs = append(errs, err)

	return &Metrics{duration: h, total: c}, errors.Join(errs...)
}

// defaultMetrics memoises a *Metrics built against the installed global meter
// provider. The global provider delegates, so instruments created here before
// SetMeterProvider wire up when a real provider is later installed — one build
// is correct for the process lifetime (same contract as fulfill.DefaultMetrics
// and gitsource.DefaultMetrics).
var defaultMetrics = sync.OnceValue(func() *Metrics {
	m, _ := NewMetrics(otel.GetMeterProvider())
	return m
})

// DefaultMetrics returns the process-wide *Metrics bound to the global OTel meter
// provider. It is a no-op until the operator installs an exporter.
func DefaultMetrics() *Metrics { return defaultMetrics() }

// record publishes one call's latency and outcome. Called from Client.do for
// every operation, success or failure — this is the fail-open visibility: the
// Recorder swallows the error, but the error counter still increments here.
func (m *Metrics) record(ctx context.Context, op operation, seconds float64, err error) {
	if m == nil {
		return
	}
	attrs := []attribute.KeyValue{
		attribute.String(attrMKOperation, string(op)),
		attribute.String(attrMKKind, op.kind()),
	}
	if err == nil {
		attrs = append(attrs, attribute.String(attrMKOutcome, "ok"))
	} else {
		attrs = append(attrs,
			attribute.String(attrMKOutcome, "error"),
			attribute.String(attrMKCode, errorCode(err)))
	}
	set := metric.WithAttributes(attrs...)
	m.duration.Record(ctx, seconds, set)
	m.total.Add(ctx, 1, set)
}

// errorCode collapses an error to one bounded label value: a local InputError,
// a known taxonomy code from an *APIError, or "transport" for a network/encoding
// failure. Server-sent codes outside the known set fold to "other" so a rogue
// server can never blow up metric cardinality.
func errorCode(err error) string {
	var ie *InputError
	if errors.As(err, &ie) {
		return "invalid_input"
	}
	var ae *APIError
	if errors.As(err, &ae) {
		switch ae.Code {
		case CodeUnauthenticated, CodeForbidden, CodeNotFound, CodeInvalid, CodeFeatureDisabled, "unknown":
			return ae.Code
		default:
			return "other"
		}
	}
	// Transport (timeout, connection refused), request-build or decode failure.
	return "transport"
}
