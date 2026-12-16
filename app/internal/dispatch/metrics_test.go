package dispatch

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
)

// metricsHarness builds a *Metrics over in-memory SDK readers so recorded
// dispatch telemetry can be read back and asserted (mirrors fulfill/metrics_test.go).
type metricsHarness struct {
	m      *Metrics
	reader *sdkmetric.ManualReader
	spans  *tracetest.SpanRecorder
}

func newMetricsHarness(t *testing.T) *metricsHarness {
	t.Helper()
	r := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(r))
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	m, err := NewMetrics(mp, tp)
	if err != nil {
		t.Fatalf("dispatch.New: %v", err)
	}
	return &metricsHarness{m: m, reader: r, spans: sr}
}

func (h *metricsHarness) collect(t *testing.T) map[string]metricdata.Metrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := h.reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	out := map[string]metricdata.Metrics{}
	for _, sm := range rm.ScopeMetrics {
		for _, md := range sm.Metrics {
			out[md.Name] = md
		}
	}
	return out
}

func counterSum(t *testing.T, md metricdata.Metrics, kind, target, outcome string) int64 {
	t.Helper()
	c, ok := md.Data.(metricdata.Sum[int64])
	if !ok {
		t.Fatalf("metric %q is not int64 sum (%T)", md.Name, md.Data)
	}
	var total int64
	for _, dp := range c.DataPoints {
		if kind != "" && attrVal(dp.Attributes, attrKind) != kind {
			continue
		}
		if target != "" && attrVal(dp.Attributes, attrTarget) != target {
			continue
		}
		if outcome != "" && attrVal(dp.Attributes, attrOutcome) != outcome {
			continue
		}
		total += dp.Value
	}
	return total
}

func histCount(t *testing.T, md metricdata.Metrics, outcome string) uint64 {
	t.Helper()
	h, ok := md.Data.(metricdata.Histogram[float64])
	if !ok {
		t.Fatalf("metric %q is not float64 histogram (%T)", md.Name, md.Data)
	}
	var n uint64
	for _, dp := range h.DataPoints {
		if outcome != "" && attrVal(dp.Attributes, attrOutcome) != outcome {
			continue
		}
		n += dp.Count
	}
	return n
}

func attrVal(set attribute.Set, key string) string {
	v, ok := set.Value(attribute.Key(key))
	if !ok {
		return ""
	}
	return v.String()
}

func fixedDispatchClock(step time.Duration) func() time.Time {
	base := time.Unix(1_700_000_000, 0)
	var n int64
	return func() time.Time {
		t := base.Add(time.Duration(n) * step)
		n++
		return t
	}
}

// fakeFulfiller returns a fixed deliverable or error.
type fakeFulfiller struct {
	d   Deliverable
	err error
}

func (f *fakeFulfiller) Fulfill(_ context.Context, _ FulfillmentOrder) (Deliverable, error) {
	return f.d, f.err
}

// --- Tests ---

// TestInstrumentedFulfiller_HappyPath proves a successful dispatch increments
// requests_total{outcome=dispatched} and records a histogram point, and opens a
// span that closes with no error.
func TestInstrumentedFulfiller_HappyPath(t *testing.T) {
	h := newMetricsHarness(t)
	f := InstrumentedFulfiller{
		Fulfiller: &fakeFulfiller{d: Deliverable{Prose: "ok"}},
		Target:    TargetContentFulfiller,
		Metrics:   h.m,
		Now:       fixedDispatchClock(2 * time.Second),
	}
	order := FulfillmentOrder{
		RequestID: "req-1",
		Kind:      appcontent.KindContent,
		ThreadID:  "th-1",
	}
	d, err := f.Fulfill(context.Background(), order)
	if err != nil {
		t.Fatalf("Fulfill: unexpected error: %v", err)
	}
	if d.Prose != "ok" {
		t.Errorf("Prose = %q, want %q", d.Prose, "ok")
	}

	all := h.collect(t)
	md, ok := all[MetricRequestsTotal]
	if !ok {
		t.Fatalf("metric %q not recorded", MetricRequestsTotal)
	}
	if got := counterSum(t, md, string(appcontent.KindContent), string(TargetContentFulfiller), string(OutcomeDispatched)); got != 1 {
		t.Errorf("requests_total{content,content_fulfiller,dispatched} = %d, want 1", got)
	}
	if got := histCount(t, all[MetricDuration], string(OutcomeDispatched)); got != 1 {
		t.Errorf("duration{dispatched} count = %d, want 1", got)
	}

	spans := h.spans.Ended()
	if len(spans) != 1 {
		t.Fatalf("span count = %d, want 1", len(spans))
	}
	span := spans[0]
	if span.Name() != "dispatch.fulfill" {
		t.Errorf("span name = %q, want %q", span.Name(), "dispatch.fulfill")
	}
	if span.Status().Code != 0 { // 0 = Unset = no error
		t.Errorf("span status code = %v, want Unset", span.Status().Code)
	}
}

// TestInstrumentedFulfiller_Unsatisfiable proves that routing a design-kind order
// to ContentFulfiller (which returns ErrNotContentKind) is classified as
// rejected_unsatisfiable — the ISI-8318 case. The counter increments, the
// histogram records a point, and the original error is returned verbatim.
func TestInstrumentedFulfiller_Unsatisfiable(t *testing.T) {
	h := newMetricsHarness(t)
	unsatisfiableErr := errors.New("dispatch: not a content kind: \"design\"")
	f := InstrumentedFulfiller{
		Fulfiller: &fakeFulfiller{err: errors.Join(ErrNotContentKind, unsatisfiableErr)},
		Target:    TargetContentFulfiller,
		Metrics:   h.m,
		Now:       fixedDispatchClock(time.Second),
	}
	order := FulfillmentOrder{
		RequestID: "req-2",
		Kind:      appcontent.KindDesign,
	}
	_, err := f.Fulfill(context.Background(), order)
	if !errors.Is(err, ErrNotContentKind) {
		t.Fatalf("expected ErrNotContentKind, got %v", err)
	}

	all := h.collect(t)
	md, ok := all[MetricRequestsTotal]
	if !ok {
		t.Fatalf("metric %q not recorded", MetricRequestsTotal)
	}
	if got := counterSum(t, md, string(appcontent.KindDesign), string(TargetContentFulfiller), string(OutcomeRejectedUnsatisfiable)); got != 1 {
		t.Errorf("requests_total{design,content_fulfiller,rejected_unsatisfiable} = %d, want 1", got)
	}
	if got := histCount(t, all[MetricDuration], string(OutcomeRejectedUnsatisfiable)); got != 1 {
		t.Errorf("duration{rejected_unsatisfiable} count = %d, want 1", got)
	}
}

// TestRecordNoHandler proves the park (no_handler) outcome is recorded on
// requests_total with no histogram point (no latency), which is the design-kind
// path when the media actor is unwired — the other half of the ISI-8318 class.
func TestRecordNoHandler(t *testing.T) {
	h := newMetricsHarness(t)
	h.m.RecordNoHandler(context.Background(), appcontent.KindDesign)

	all := h.collect(t)
	md, ok := all[MetricRequestsTotal]
	if !ok {
		t.Fatalf("metric %q not recorded", MetricRequestsTotal)
	}
	if got := counterSum(t, md, string(appcontent.KindDesign), string(TargetMediaActor), string(OutcomeNoHandler)); got != 1 {
		t.Errorf("requests_total{design,media_actor,no_handler} = %d, want 1", got)
	}
	// No histogram point for a parked order — there is no latency to record.
	if _, ok := all[MetricDuration]; ok {
		if n := histCount(t, all[MetricDuration], ""); n != 0 {
			t.Errorf("duration recorded for no_handler; want 0 points")
		}
	}
}

// TestClassify proves the error→outcome classification table.
func TestClassify(t *testing.T) {
	cases := []struct {
		err     error
		outcome Outcome
	}{
		{nil, OutcomeDispatched},
		{ErrNotContentKind, OutcomeRejectedUnsatisfiable},
		{ErrNotDesignKind, OutcomeRejectedUnsatisfiable},
		{errors.New("transient"), OutcomeError},
	}
	for _, tc := range cases {
		if got := Classify(tc.err); got != tc.outcome {
			t.Errorf("Classify(%v) = %q, want %q", tc.err, got, tc.outcome)
		}
	}
}

// TestMetrics_NilReceiverIsNoop proves every record method is a safe no-op on a
// nil *Metrics, so dispatch runs uninstrumented without panicking.
func TestMetrics_NilReceiverIsNoop(t *testing.T) {
	var m *Metrics
	ctx := context.Background()
	m.RecordDispatch(ctx, appcontent.KindContent, TargetContentFulfiller, OutcomeDispatched, 0.1)
	m.RecordNoHandler(ctx, appcontent.KindDesign)
}
