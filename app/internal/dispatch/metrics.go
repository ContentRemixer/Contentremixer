// metrics.go is the Phase-1 observability layer for the dispatch decision
// (ISI-8335, child of the ISI-8323 observability plan §4.1). It lands the
// "dispatch outcome" signal the ISI-8318 silent no-op lacked: an agent-request
// that the resolved fulfiller *cannot* satisfy used to return and vanish; after
// this it is a monotonically rising counter a dashboard tile and an alert watch,
// a span that explains *which* request no-op'd, and a WARN log event.
//
// Like app/internal/telemetry and app/internal/fulfill/metrics.go, this depends
// ONLY on the OpenTelemetry metric + trace API (never the SDK): instruments and
// the tracer are built against whatever MeterProvider/TracerProvider is
// installed, defaulting to the global ones, which are no-ops until main.go wires
// an OTLP exporter (setupOTLP, gated on OTEL_EXPORTER_OTLP_ENDPOINT). Recording
// is therefore a cheap no-op out of the box and becomes live telemetry once an
// exporter is set — the standard Go library-instrumentation pattern.
//
// Cardinality discipline (the O11y "cardinality is the enemy" rule, plan §3.1):
// every metric label here is drawn from a bounded set — the request kind
// (design/content/review/generic), the resolved target (content_fulfiller /
// media_actor), and a five-value outcome enum. Unbounded values (request IDs,
// thread IDs, error strings) are span attributes / log fields on the dispatch
// span, never metric labels.
package dispatch

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	tnoop "go.opentelemetry.io/otel/trace/noop"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/internal/telemetry/metricconv"
)

// scopeName is the OTel instrumentation scope for every dispatch instrument,
// the import path of this package per OTel convention.
const scopeName = "github.com/ContentRemixer/Contentremixer/app/internal/dispatch"

// Metric names. Kept in the contentremixer.* namespace used by the rest of the
// project's telemetry (mirrors fulfill/metrics.go).
const (
	// MetricRequestsTotal — count of dispatch decisions by kind, resolved target,
	// and outcome. The denominator for the dispatch-health SLI and the signal that
	// catches the ISI-8318 class (outcome=no_handler / rejected_unsatisfiable).
	// instrument: counter, unit: 1
	MetricRequestsTotal = metricconv.MetricDispatchRequestsTotal
	// MetricDuration — resolve→fulfill decision latency of one dispatch, labelled
	// by kind and outcome.
	// instrument: histogram, unit: s
	MetricDuration = metricconv.MetricDispatchDuration
)

// Attribute keys. Bounded by construction (see the cardinality note above).
// Sourced from the generated Weaver registry constants (ISI-8340) so the names
// are a contract, not string literals.
const (
	attrKind    = metricconv.AttrDispatchKind
	attrTarget  = metricconv.AttrDispatchTarget
	attrOutcome = metricconv.AttrDispatchOutcome
	// Span-only (unbounded) attributes — NEVER used as metric labels.
	attrRequestID = metricconv.AttrDispatchRequestId
	attrThreadID  = metricconv.AttrDispatchThreadId
	attrReason    = metricconv.AttrDispatchReason
)

// Target is the bounded resolved-fulfiller enum — the `target` label. It is the
// backend a kind resolves to (TargetForKind), not the kind itself, so a dispatch
// that lands on the wrong target (the ISI-8318 class) is visible as a
// target/kind mismatch on the counter.
type Target string

const (
	// TargetContentFulfiller — the publish-free prose fulfiller (content/review/
	// generic kinds).
	TargetContentFulfiller Target = "content_fulfiller"
	// TargetMediaActor — the substrate media actor (design kind, ISI-8131).
	TargetMediaActor Target = "media_actor"
)

// TargetForKind resolves the fulfiller a kind routes to — the same routing the
// consumer's fulfillerFor applies (the media kinds design+video → media actor,
// everything else → content fulfiller). It is the single source of truth for the
// `target` label so the metric and the actual dispatch never drift.
func TargetForKind(kind appcontent.AgentRequestKind) Target {
	if kind == appcontent.KindDesign || kind == appcontent.KindVideo {
		return TargetMediaActor
	}
	return TargetContentFulfiller
}

// Outcome is the bounded dispatch-result enum — the `outcome` label.
type Outcome string

const (
	// OutcomeDispatched — the resolved target fulfilled the order (a deliverable
	// was produced, no error). The happy path.
	OutcomeDispatched Outcome = "dispatched"
	// OutcomeRejectedUnsatisfiable — the resolved target CANNOT satisfy the order's
	// kind (ErrNotContentKind / ErrNotDesignKind). The ISI-8318 class: a request
	// routed to a fulfiller that is wrong for it. Before this metric it returned
	// and vanished; now it is a visible, alertable counter.
	OutcomeRejectedUnsatisfiable Outcome = "rejected_unsatisfiable"
	// OutcomeRejectedGuard — a guard refused the dispatch before the target ran
	// (e.g. the booth comment-assignment media-persona guard, ISI-8287, its
	// operator-side mirror). Reserved for a guard rejection ahead of fulfill; kept
	// in the enum so the bounded `outcome` label set is documented in one place.
	OutcomeRejectedGuard Outcome = "rejected_guard"
	// OutcomeError — the target errored for any other reason (transient fulfiller /
	// actor / gateway failure, ErrNoAsset). The consumer requeues these.
	OutcomeError Outcome = "error"
	// OutcomeNoHandler — no target was resolved for the kind, so the order was
	// PARKED, never dispatched (design kind while the substrate media path is
	// unwired). The other half of the ISI-8318 silent-no-op class.
	OutcomeNoHandler Outcome = "no_handler"
)

// Classify maps a fulfiller error to the dispatch outcome. A nil error is the
// happy path; a kind the target cannot satisfy (ErrNotContentKind /
// ErrNotDesignKind) is the unsatisfiable (ISI-8318) class; anything else is a
// transient error. no_handler is NOT derivable from an error — it is the
// no-target-resolved (park) case, recorded directly by the caller.
func Classify(err error) Outcome {
	switch {
	case err == nil:
		return OutcomeDispatched
	case errors.Is(err, ErrNotContentKind) || errors.Is(err, ErrNotDesignKind):
		return OutcomeRejectedUnsatisfiable
	default:
		return OutcomeError
	}
}

// bucketsDispatchDurationS bounds the resolve→fulfill decision-latency histogram.
// A dispatch spans an LLM writer call or a substrate media-actor await, so the
// buckets run sub-second through minutes (same shape as the fulfillment layer).
var bucketsDispatchDurationS = []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60, 120, 300}

// Metrics holds the dispatch instruments plus the tracer. Build one with New
// (typically via DefaultMetrics) and share it; it is safe for concurrent use. A
// nil *Metrics is a valid no-op receiver, so dispatch can run uninstrumented
// (e.g. in unit tests) without nil checks at every call site.
type Metrics struct {
	requests metric.Int64Counter
	duration metric.Float64Histogram
	tracer   trace.Tracer
}

// NewMetrics constructs the instrument set against mp and a tracer from tp. A nil
// provider falls back to the installed global (otel.GetMeterProvider /
// otel.GetTracerProvider), which defaults to a no-op. The returned *Metrics
// always has usable (never nil) instruments even if some failed to register; the
// joined error is advisory and may be ignored by best-effort callers.
func NewMetrics(mp metric.MeterProvider, tp trace.TracerProvider) (*Metrics, error) {
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	meter := mp.Meter(scopeName, metric.WithInstrumentationVersion("0.1.0"))

	var errs []error
	c, err := meter.Int64Counter(MetricRequestsTotal,
		metric.WithUnit("1"),
		metric.WithDescription("Count of dispatch decisions by kind, resolved target, and outcome."))
	errs = append(errs, err)
	h, err := meter.Float64Histogram(MetricDuration,
		metric.WithUnit("s"),
		metric.WithDescription("Resolve→fulfill dispatch-decision latency, by kind and outcome."),
		metric.WithExplicitBucketBoundaries(bucketsDispatchDurationS...))
	errs = append(errs, err)

	return &Metrics{
		requests: c,
		duration: h,
		tracer:   tp.Tracer(scopeName, trace.WithInstrumentationVersion("0.1.0")),
	}, errors.Join(errs...)
}

// defaultMetrics memoises a *Metrics built against the installed global
// providers. The global providers delegate, so instruments created here before
// SetMeterProvider/SetTracerProvider wire up when real providers are later
// installed — one build is correct for the process lifetime (same contract as
// fulfill.DefaultMetrics / telemetry.Default).
var defaultMetrics = sync.OnceValue(func() *Metrics {
	m, _ := NewMetrics(otel.GetMeterProvider(), otel.GetTracerProvider())
	return m
})

// DefaultMetrics returns the process-wide *Metrics bound to the global OTel
// providers. It is a no-op until the operator installs an exporter.
func DefaultMetrics() *Metrics { return defaultMetrics() }

// Tracer returns the dispatch tracer, falling back to a no-op tracer on a nil or
// unbuilt *Metrics so callers can start spans unconditionally.
func (m *Metrics) Tracer() trace.Tracer {
	if m == nil || m.tracer == nil {
		return tnoop.NewTracerProvider().Tracer(scopeName)
	}
	return m.tracer
}

// RecordDispatch records one dispatch decision: the requests_total counter and —
// when seconds >= 0 — the decision-latency histogram, labelled by kind, resolved
// target, and outcome. Pass a negative seconds to skip the histogram (the
// no_handler/park case has no fulfill latency to time).
func (m *Metrics) RecordDispatch(ctx context.Context, kind appcontent.AgentRequestKind, target Target, outcome Outcome, seconds float64) {
	if m == nil {
		return
	}
	m.requests.Add(ctx, 1, metric.WithAttributes(
		attribute.String(attrKind, string(kind)),
		attribute.String(attrTarget, string(target)),
		attribute.String(attrOutcome, string(outcome)),
	))
	if seconds >= 0 {
		m.duration.Record(ctx, seconds, metric.WithAttributes(
			attribute.String(attrKind, string(kind)),
			attribute.String(attrOutcome, string(outcome)),
		))
	}
}

// RecordNoHandler records the park case: a kind with no resolved target, never
// dispatched (design kind while the substrate media path is unwired). It is the
// no_handler half of the ISI-8318 silent-no-op class, counted on the same
// requests_total counter with no latency (the order never ran).
func (m *Metrics) RecordNoHandler(ctx context.Context, kind appcontent.AgentRequestKind) {
	m.RecordDispatch(ctx, kind, TargetForKind(kind), OutcomeNoHandler, -1)
}

// InstrumentedFulfiller wraps a Fulfiller with the dispatch signals (plan §4.1):
// a resolve→fulfill span carrying the unbounded request/thread id as span
// attributes, the requests_total + duration metrics classified by outcome, and a
// WARN log event `dispatch.unsatisfiable` on a kind the target cannot satisfy. It
// is itself a Fulfiller, so the consumer wires it transparently in place of the
// bare fulfiller and the no-op defaults keep an unwired build clean.
//
// The park (no_handler) outcome is NOT seen here — it happens upstream when no
// target resolves, so the consumer records it directly via RecordNoHandler.
type InstrumentedFulfiller struct {
	// Fulfiller is the wrapped target. Required.
	Fulfiller Fulfiller
	// Target is the resolved-fulfiller label for every dispatch through this
	// wrapper (content_fulfiller / media_actor). Required.
	Target Target
	// Metrics is the dispatch observability layer; nil → DefaultMetrics() (a no-op
	// until an OTLP exporter is wired), so an unset field still instruments in
	// production.
	Metrics *Metrics
	// Log is the structured logger for the dispatch.unsatisfiable event. Zero value
	// (logr.Logger{}) is a safe no-op.
	Log logr.Logger
	// Now returns the current time for the decision-latency measurement; zero →
	// time.Now. Injected so tests can assert a deterministic duration.
	Now func() time.Time
}

// Fulfill runs the wrapped fulfiller inside a dispatch span, classifies the
// outcome, records the counter + duration, and — on an unsatisfiable dispatch —
// emits the WARN log event. The deliverable and error are returned verbatim so
// the consumer's park/requeue/deliver flow is unchanged.
func (f InstrumentedFulfiller) Fulfill(ctx context.Context, order FulfillmentOrder) (Deliverable, error) {
	start := f.now()
	// The span wraps the resolve→fulfill decision. request/thread id ride as span
	// attributes (allowed — a trace explains WHICH request no-op'd) and never as
	// metric labels (cardinality, §3.1).
	ctx, span := f.metrics().Tracer().Start(ctx, metricconv.SpanDispatchFulfill, trace.WithAttributes(
		attribute.String(attrKind, string(order.Kind)),
		attribute.String(attrTarget, string(f.Target)),
		attribute.String(attrRequestID, order.RequestID),
		attribute.String(attrThreadID, order.ThreadID),
	))
	defer span.End()

	d, err := f.Fulfiller.Fulfill(ctx, order)
	outcome := Classify(err)
	span.SetAttributes(attribute.String(attrOutcome, string(outcome)))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, string(outcome))
	}
	if outcome == OutcomeRejectedUnsatisfiable {
		// WARN log event (plan §4.1, the log-pillar carrier). logr has no warn
		// level (see fulfill/consumer.go), so the structured event name carries the
		// severity — the collector keys on "dispatch.unsatisfiable". Unbounded
		// request id + reason are log fields, never metric labels.
		f.Log.Info(metricconv.EventDispatchUnsatisfiable,
			"requestID", order.RequestID,
			"target", string(f.Target),
			"kind", string(order.Kind),
			"reason", err.Error())
		span.SetAttributes(attribute.String(attrReason, err.Error()))
	}
	f.metrics().RecordDispatch(ctx, order.Kind, f.Target, outcome, f.now().Sub(start).Seconds())
	return d, err
}

func (f InstrumentedFulfiller) metrics() *Metrics {
	if f.Metrics != nil {
		return f.Metrics
	}
	return DefaultMetrics()
}

func (f InstrumentedFulfiller) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}
