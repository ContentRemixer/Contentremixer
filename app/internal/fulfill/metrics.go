// metrics.go is the S5 observability layer for the fulfillment consumer
// (ISI-8137, child of ISI-8130). It instruments the S3 control loop
// (consumer.go) with the four signals the design calls for
// (docs/design/isi-8130-fulfillment-stories.md, Cross-cutting S5):
//
//   - queue depth — `requested` rows waiting, broken out by request kind;
//   - claim → dispatch → deliver latency, with the terminal outcome;
//   - retry-exhaustion count — rows that reached the terminal `failed` status;
//   - the design-kind "parked pending media actor" gauge — the P2 gate signal
//     (ISI-8131): design rows the loop refuses to claim until the substrate
//     media path lands.
//
// Like app/internal/telemetry, this depends ONLY on the OpenTelemetry metric
// API (never the SDK): instruments are built against whatever MeterProvider is
// installed, defaulting to the global one, which is a no-op until main.go wires
// an OTLP exporter (setupOTLP, gated on OTEL_EXPORTER_OTLP_ENDPOINT). Recording
// is therefore a cheap no-op out of the box and becomes live telemetry once an
// exporter is set — the standard Go library-instrumentation pattern, and the
// same one the persona/RAG layer uses.
//
// Cardinality discipline (the O11y "cardinality is the enemy" rule): every
// metric label here is drawn from a bounded set — the request kind
// (design/content/review/generic) and a five-value outcome enum. Unbounded
// values (request IDs, thread IDs, error strings) are log fields on the loop,
// never metric labels.
package fulfill

import (
	"context"
	"errors"
	"strings"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/internal/telemetry/metricconv"
)

// scopeName is the OTel instrumentation scope for every fulfillment instrument,
// the import path of this package per OTel convention.
const scopeName = "github.com/ContentRemixer/Contentremixer/app/internal/fulfill"

// Metric names. Kept in the contentremixer.* namespace used by the rest of the
// project's telemetry. They are defined inline (not in the Weaver metricconv
// registry) exactly as telemetry.go defines the GenAI/DB semconv histograms
// inline; promoting them into the generated registry is a follow-up (noted on
// ISI-8137), not a blocker on shipping the signals.
const (
	// MetricQueueDepth — number of `requested` rows awaiting fulfillment, by kind.
	// instrument: gauge, unit: 1
	MetricQueueDepth = "contentremixer.fulfillment.queue_depth"
	// MetricParked — number of design-kind rows parked pending the media actor
	// (S4 / ISI-8131). The P2 gate signal: it goes to zero once the media path
	// lands and design rows start being claimed.
	// instrument: gauge, unit: 1
	MetricParked = "contentremixer.fulfillment.parked"
	// MetricDuration — claim → dispatch → deliver latency of one handled row,
	// labelled by kind and terminal outcome.
	// instrument: histogram, unit: s
	MetricDuration = "contentremixer.fulfillment.duration"
	// MetricTotal — count of handled rows by kind and outcome; the denominator
	// companion to the duration histogram (and the base for a success SLI).
	// instrument: counter, unit: 1
	MetricTotal = "contentremixer.fulfillment.total"
	// MetricRetryExhausted — count of rows that exhausted their retry budget and
	// reached the terminal `failed` status, by kind.
	// instrument: counter, unit: 1
	MetricRetryExhaustedTotal = "contentremixer.fulfillment.retry_exhausted.total"
	// MetricInFlight — number of claimed rows currently being fulfilled (actors in
	// flight), the ISI-8422 concurrency gauge. An up/down counter: +1 on claim, -1
	// when the row finishes, so it reads live pool occupancy bounded by the
	// consumer's Concurrency. Pairs with MetricQueueDepth (waiting) to show the
	// whole pipeline: depth = backlog, in_flight = active.
	// instrument: updowncounter, unit: 1
	MetricInFlight = "contentremixer.fulfillment.concurrency.in_flight"
	// MetricRunTransitions — count of run-lifecycle state transitions, labelled
	// by agent (bounded roster), kind, and the from→to status pair (ISI-8336,
	// plan §4.2). Runs-per-agent, failure-rate (to=failed / terminal), and
	// queue-depth-per-agent (paired with MetricQueueDepth) are all derivable from
	// this series. The consumer records the three transitions it owns —
	// requested→in_progress (claim), in_progress→delivered, in_progress→failed;
	// the full `from`/`to` label domain spans the lifecycle so transitions driven
	// elsewhere (e.g. delivered→cancelled) share the same metric when recorded.
	// instrument: counter, unit: 1
	MetricRunTransitions = metricconv.MetricRunTransitionsTotal
)

// Attribute keys. Bounded by construction (see the cardinality note above).
const (
	// attrKind + the run.* keys are the A6 (ISI-8340) registry contract; attrOutcome
	// is an ISI-8137 fulfillment.* label (not in A6 scope), kept inline.
	attrKind    = metricconv.AttrFulfillmentKind
	attrOutcome = "contentremixer.fulfillment.outcome"
	attrAgent   = metricconv.AttrRunAgent
	attrFrom    = metricconv.AttrRunFrom
	attrTo      = metricconv.AttrRunTo
)

// agentOther is the bounded-roster fallback for an AssignedAgent value outside
// the known persona set. Clamping to a fixed roster (see normalizeAgent) keeps
// the `agent` label low-cardinality even though AssignedAgent is a free-form
// request field (booth defaults it to DefaultAssigneeAgent but a client may set
// any string).
const agentOther = "other"

// normalizeAgent clamps a free-form AssignedAgent string to the bounded agent
// roster the `agent` label is restricted to (plan §4.2 / §8.4 default roster:
// Graphic Designer, ProseWriter, Content Reviewer, …). It slugifies the input
// (lower-case, spaces/underscores → hyphens) so label- and ref-form aliases map
// to one canonical slug, and folds the renamed Code Reviewer → Content Reviewer
// persona (ISI-8299). Anything unrecognised collapses to agentOther, so an
// unexpected assignee can never explode metric cardinality.
func normalizeAgent(agent string) string {
	s := strings.ToLower(strings.TrimSpace(agent))
	s = strings.ReplaceAll(s, " ", "-")
	s = strings.ReplaceAll(s, "_", "-")
	switch s {
	case "graphic-designer":
		return "graphic-designer"
	case "prosewriter", "content-writer":
		return "prosewriter"
	case "content-reviewer", "code-reviewer":
		return "content-reviewer"
	case "video-creator":
		return "video-creator"
	default:
		return agentOther
	}
}

// Outcome is the bounded terminal-result enum for a single handled row — the
// `outcome` label on the duration histogram and total counter.
type Outcome string

const (
	// OutcomeDelivered — the deliverable was posted (or the no-thread row
	// advanced) and the row reached `delivered`.
	OutcomeDelivered Outcome = "delivered"
	// OutcomeRequeued — a transient failure; the row was re-queued at `requested`
	// for a later tick (retry budget not yet exhausted).
	OutcomeRequeued Outcome = "requeued"
	// OutcomeFailed — the retry budget was exhausted; the row reached the terminal
	// `failed` status.
	OutcomeFailed Outcome = "failed"
)

// bucketsFulfillDurationS bounds the claim→deliver latency histogram. Fulfillment
// is not latency-critical (DefaultPollInterval is 30s and the work is an LLM
// writer call), so the buckets span sub-second through minutes.
var bucketsFulfillDurationS = []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60, 120, 300}

// Metrics holds the fulfillment-consumer instruments. Build one with New
// (typically via DefaultMetrics) and share it; it is safe for concurrent use. A
// nil *Metrics is a valid no-op receiver, so the consumer can run uninstrumented
// (e.g. in unit tests) without nil checks at every call site.
type Metrics struct {
	queueDepth     metric.Int64Gauge
	parked         metric.Int64Gauge
	duration       metric.Float64Histogram
	total          metric.Int64Counter
	retryExhausted metric.Int64Counter
	runTransitions metric.Int64Counter
	inFlight       metric.Int64UpDownCounter
}

// New constructs the instrument set against mp. A nil provider falls back to the
// installed global (otel.GetMeterProvider), which defaults to a no-op. The
// returned *Metrics always has usable (never nil) instruments even if some
// failed to register; the joined error is advisory and may be ignored by callers
// that want best-effort telemetry.
func New(mp metric.MeterProvider) (*Metrics, error) {
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	meter := mp.Meter(scopeName, metric.WithInstrumentationVersion("0.1.0"))

	var errs []error
	igauge := func(name, desc string) metric.Int64Gauge {
		g, err := meter.Int64Gauge(name, metric.WithUnit("1"), metric.WithDescription(desc))
		errs = append(errs, err)
		return g
	}
	cnt := func(name, desc string) metric.Int64Counter {
		c, err := meter.Int64Counter(name, metric.WithUnit("1"), metric.WithDescription(desc))
		errs = append(errs, err)
		return c
	}

	m := &Metrics{}
	m.queueDepth = igauge(MetricQueueDepth, "Number of `requested` fulfillment rows awaiting claim, by kind.")
	m.parked = igauge(MetricParked, "Number of design-kind rows parked pending the media actor (P2 gate signal).")
	h, err := meter.Float64Histogram(MetricDuration,
		metric.WithUnit("s"),
		metric.WithDescription("Claim → dispatch → deliver latency of one handled fulfillment row."),
		metric.WithExplicitBucketBoundaries(bucketsFulfillDurationS...))
	errs = append(errs, err)
	m.duration = h
	m.total = cnt(MetricTotal, "Count of handled fulfillment rows by kind and outcome.")
	m.retryExhausted = cnt(MetricRetryExhaustedTotal, "Count of fulfillment rows that exhausted their retry budget and reached `failed`.")
	m.runTransitions = cnt(MetricRunTransitions, "Count of run-lifecycle state transitions by agent, kind, and from→to status.")
	udc, err := meter.Int64UpDownCounter(MetricInFlight,
		metric.WithUnit("1"),
		metric.WithDescription("Number of claimed fulfillment rows currently being fulfilled (actors in flight), bounded by the consumer's Concurrency."))
	errs = append(errs, err)
	m.inFlight = udc

	return m, errors.Join(errs...)
}

// defaultMetrics memoises a *Metrics built against the installed global meter
// provider. The global provider delegates, so instruments created here before
// SetMeterProvider wire up when a real provider is later installed — one build
// is correct for the process lifetime (same contract as telemetry.Default).
var defaultMetrics = sync.OnceValue(func() *Metrics {
	m, _ := New(otel.GetMeterProvider())
	return m
})

// DefaultMetrics returns the process-wide *Metrics bound to the global OTel
// meter provider. It is a no-op until the operator installs an exporter.
func DefaultMetrics() *Metrics { return defaultMetrics() }

// knownKinds is the bounded kind set the queue-depth gauge reports every poll.
// Recording all known kinds each poll (0 when absent) keeps every
// queue_depth{kind} series live, so a kind that drains to empty reads as 0
// rather than going stale at its last non-zero value.
var knownKinds = []appcontent.AgentRequestKind{
	appcontent.KindDesign,
	appcontent.KindContent,
	appcontent.KindReview,
	appcontent.KindVideo,
	appcontent.KindGeneric,
}

// ObserveQueue publishes the per-kind queue-depth gauge and the parked gauge
// from one poll's snapshot of the `requested` queue. depthByKind carries the
// count per kind seen this poll; parked is the count of design rows the loop
// refused to claim (the P2 gate signal). Called once per poll with the whole
// snapshot so the gauges reflect instantaneous queue state, not a running sum.
func (m *Metrics) ObserveQueue(ctx context.Context, depthByKind map[appcontent.AgentRequestKind]int, parked int) {
	if m == nil {
		return
	}
	for _, k := range knownKinds {
		m.queueDepth.Record(ctx, int64(depthByKind[k]), metric.WithAttributes(attribute.String(attrKind, string(k))))
	}
	m.parked.Record(ctx, int64(parked))
}

// RecordOutcome records one handled row's claim→deliver latency and its terminal
// outcome (duration histogram + total counter), labelled by kind and outcome.
func (m *Metrics) RecordOutcome(ctx context.Context, kind appcontent.AgentRequestKind, outcome Outcome, seconds float64) {
	if m == nil {
		return
	}
	set := metric.WithAttributes(
		attribute.String(attrKind, string(kind)),
		attribute.String(attrOutcome, string(outcome)),
	)
	m.duration.Record(ctx, seconds, set)
	m.total.Add(ctx, 1, set)
}

// RecordRetryExhausted records a row that exhausted its retry budget and reached
// the terminal `failed` status, by kind — the retry-exhaustion count. It is the
// by-kind companion to the OutcomeFailed series on the total counter.
func (m *Metrics) RecordRetryExhausted(ctx context.Context, kind appcontent.AgentRequestKind) {
	if m == nil {
		return
	}
	m.retryExhausted.Add(ctx, 1, metric.WithAttributes(attribute.String(attrKind, string(kind))))
}

// AddInFlight adjusts the in-flight concurrency gauge by delta (ISI-8422):
// +1 when a row is claimed for dispatch, -1 when it finishes. The running sum is
// the number of fulfillment actors in flight, bounded by the consumer's
// Concurrency. No kind label — it measures total pool occupancy against that cap.
func (m *Metrics) AddInFlight(ctx context.Context, delta int64) {
	if m == nil {
		return
	}
	m.inFlight.Add(ctx, delta)
}

// RecordTransition records one run-lifecycle state transition (ISI-8336, plan
// §4.2): the agent (clamped to the bounded roster by normalizeAgent), the
// request kind, and the from→to status pair. Called at each transition the
// consumer drives so runs-per-agent and per-agent failure rate are
// reconstructable from the emitted series.
func (m *Metrics) RecordTransition(ctx context.Context, agent string, kind appcontent.AgentRequestKind, from, to appcontent.IllustrationStatus) {
	if m == nil {
		return
	}
	m.runTransitions.Add(ctx, 1, metric.WithAttributes(
		attribute.String(attrAgent, normalizeAgent(agent)),
		attribute.String(attrKind, string(kind)),
		attribute.String(attrFrom, string(from)),
		attribute.String(attrTo, string(to)),
	))
}
