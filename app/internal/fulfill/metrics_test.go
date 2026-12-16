package fulfill

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch"
)

// metricHarness builds a *Metrics over an in-memory SDK reader so recorded
// fulfillment telemetry can be read back and asserted (mirrors
// telemetry_test.go's harness).
type metricHarness struct {
	m    *Metrics
	read *sdkmetric.ManualReader
}

func newMetricHarness(t *testing.T) *metricHarness {
	t.Helper()
	r := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(r))
	m, err := New(mp)
	if err != nil {
		t.Fatalf("fulfill.New: %v", err)
	}
	return &metricHarness{m: m, read: r}
}

func (h *metricHarness) collect(t *testing.T) map[string]metricdata.Metrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := h.read.Collect(context.Background(), &rm); err != nil {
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

func mustMetric(t *testing.T, all map[string]metricdata.Metrics, name string) metricdata.Metrics {
	t.Helper()
	md, ok := all[name]
	if !ok {
		t.Fatalf("metric %q not recorded", name)
	}
	return md
}

// gaugeValue returns the last-recorded int64 gauge value for the point whose
// `kind` attribute equals kind (pass "" for a gauge with no kind label).
func gaugeValue(t *testing.T, md metricdata.Metrics, kind string) int64 {
	t.Helper()
	g, ok := md.Data.(metricdata.Gauge[int64])
	if !ok {
		t.Fatalf("metric %q is not an int64 gauge (%T)", md.Name, md.Data)
	}
	for _, dp := range g.DataPoints {
		if kindAttr(dp.Attributes) == kind {
			return dp.Value
		}
	}
	t.Fatalf("metric %q has no point for kind=%q", md.Name, kind)
	return 0
}

// counterValue sums the int64 counter points matching the given kind/outcome
// filter ("" matches any).
func counterValue(t *testing.T, md metricdata.Metrics, kind, outcome string) int64 {
	t.Helper()
	c, ok := md.Data.(metricdata.Sum[int64])
	if !ok {
		t.Fatalf("metric %q is not an int64 sum (%T)", md.Name, md.Data)
	}
	var total int64
	for _, dp := range c.DataPoints {
		if kind != "" && kindAttr(dp.Attributes) != kind {
			continue
		}
		if outcome != "" && attrStr(dp.Attributes, attrOutcome) != outcome {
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
		t.Fatalf("metric %q is not a float64 histogram (%T)", md.Name, md.Data)
	}
	var n uint64
	for _, dp := range h.DataPoints {
		if outcome != "" && attrStr(dp.Attributes, attrOutcome) != outcome {
			continue
		}
		n += dp.Count
	}
	return n
}

// transitionValue sums the run-transition counter points matching the given
// agent/from/to filter ("" matches any).
func transitionValue(t *testing.T, md metricdata.Metrics, agent, from, to string) int64 {
	t.Helper()
	c, ok := md.Data.(metricdata.Sum[int64])
	if !ok {
		t.Fatalf("metric %q is not an int64 sum (%T)", md.Name, md.Data)
	}
	var total int64
	for _, dp := range c.DataPoints {
		if agent != "" && attrStr(dp.Attributes, attrAgent) != agent {
			continue
		}
		if from != "" && attrStr(dp.Attributes, attrFrom) != from {
			continue
		}
		if to != "" && attrStr(dp.Attributes, attrTo) != to {
			continue
		}
		total += dp.Value
	}
	return total
}

func kindAttr(set attribute.Set) string { return attrStr(set, attrKind) }

func attrStr(set attribute.Set, key string) string {
	v, ok := set.Value(attribute.Key(key))
	if !ok {
		return ""
	}
	return v.String()
}

// fixedClock advances by a fixed step on each call so a claim→deliver latency
// is deterministic and strictly positive.
func fixedClock(step time.Duration) func() time.Time {
	base := time.Unix(1_700_000_000, 0)
	var n int64
	return func() time.Time {
		t := base.Add(time.Duration(n) * step)
		n++
		return t
	}
}

// TestObserveQueue_DepthAndParked proves the queue-depth gauge reports every
// known kind (0 when absent) and the parked gauge surfaces design rows — the
// P2 gate signal — from one poll snapshot.
func TestObserveQueue_DepthAndParked(t *testing.T) {
	h := newMetricHarness(t)
	s := newFakeStore()
	// Two content rows, one design (parked), no review/generic.
	s.put(appcontent.IllustrationRequest{ID: "c1", Kind: appcontent.KindContent, Status: appcontent.IllustrationRequested})
	s.put(appcontent.IllustrationRequest{ID: "c2", Kind: appcontent.KindContent, Status: appcontent.IllustrationRequested})
	s.put(appcontent.IllustrationRequest{ID: "d1", Kind: appcontent.KindDesign, Status: appcontent.IllustrationRequested})
	c := &Consumer{Store: s, Fulfiller: &fakeFulfiller{}, Metrics: h.m}

	c.pollOnce(context.Background())

	all := h.collect(t)
	depth := mustMetric(t, all, MetricQueueDepth)
	if got := gaugeValue(t, depth, string(appcontent.KindContent)); got != 2 {
		t.Errorf("queue_depth{content} = %d, want 2", got)
	}
	if got := gaugeValue(t, depth, string(appcontent.KindDesign)); got != 1 {
		t.Errorf("queue_depth{design} = %d, want 1", got)
	}
	// Absent kinds are still published as 0 so the series never goes stale.
	if got := gaugeValue(t, depth, string(appcontent.KindReview)); got != 0 {
		t.Errorf("queue_depth{review} = %d, want 0", got)
	}
	if got := gaugeValue(t, mustMetric(t, all, MetricParked), ""); got != 1 {
		t.Errorf("parked = %d, want 1 (the design row)", got)
	}
}

// TestRecordOutcome_Delivered proves a happy-path row records a delivered
// outcome with a strictly-positive claim→deliver latency and bumps the total
// counter — and does NOT touch the retry-exhaustion counter.
func TestRecordOutcome_Delivered(t *testing.T) {
	h := newMetricHarness(t)
	s := newFakeStore()
	s.threads["t1"] = appcontent.ReviewThread{ID: "t1", ContentID: "k1"}
	s.put(appcontent.IllustrationRequest{
		ID: "r1", ContentID: "k1", ThreadID: "t1",
		Kind: appcontent.KindContent, Status: appcontent.IllustrationRequested,
	})
	c := &Consumer{
		Store:     s,
		Fulfiller: &fakeFulfiller{deliverable: dispatch.Deliverable{Prose: "ok"}},
		Metrics:   h.m,
		Now:       fixedClock(2 * time.Second),
	}

	c.pollOnce(context.Background())

	all := h.collect(t)
	if got := counterValue(t, mustMetric(t, all, MetricTotal), string(appcontent.KindContent), string(OutcomeDelivered)); got != 1 {
		t.Errorf("total{content,delivered} = %d, want 1", got)
	}
	if got := histCount(t, mustMetric(t, all, MetricDuration), string(OutcomeDelivered)); got != 1 {
		t.Errorf("duration{delivered} count = %d, want 1", got)
	}
	if _, ok := all[MetricRetryExhaustedTotal]; ok {
		t.Errorf("retry_exhausted recorded on a delivered row; want absent")
	}
}

// TestRecordOutcome_RetryExhaustion proves an always-failing row, polled past
// its retry cap, lands a failed outcome AND the by-kind retry-exhaustion count.
func TestRecordOutcome_RetryExhaustion(t *testing.T) {
	h := newMetricHarness(t)
	s := newFakeStore()
	s.put(appcontent.IllustrationRequest{
		ID: "r1", ContentID: "k1",
		Kind: appcontent.KindContent, Status: appcontent.IllustrationRequested,
	})
	boom := errors.New("boom")
	c := &Consumer{
		Store:      s,
		Fulfiller:  &fakeFulfiller{errs: []error{boom, boom, boom, boom}},
		MaxRetries: 2,
		Metrics:    h.m,
		Now:        fixedClock(time.Second),
	}

	// Poll until the row reaches terminal failed (requeued twice, then failed).
	for i := 0; i < 4 && s.status("r1") != appcontent.IllustrationFailed; i++ {
		c.pollOnce(context.Background())
	}
	if got := s.status("r1"); got != appcontent.IllustrationFailed {
		t.Fatalf("status = %q, want failed", got)
	}

	all := h.collect(t)
	if got := counterValue(t, mustMetric(t, all, MetricTotal), string(appcontent.KindContent), string(OutcomeRequeued)); got != 2 {
		t.Errorf("total{content,requeued} = %d, want 2", got)
	}
	if got := counterValue(t, mustMetric(t, all, MetricTotal), string(appcontent.KindContent), string(OutcomeFailed)); got != 1 {
		t.Errorf("total{content,failed} = %d, want 1", got)
	}
	if got := counterValue(t, mustMetric(t, all, MetricRetryExhaustedTotal), string(appcontent.KindContent), ""); got != 1 {
		t.Errorf("retry_exhausted{content} = %d, want 1", got)
	}
}

// TestRecordTransition_LifecyclePaths proves the run-transition counter records
// the full requested→in_progress→delivered happy path and the
// requested→in_progress→failed path (ISI-8336), labelled by the clamped agent
// roster and kind, driven end-to-end through the consumer.
func TestRecordTransition_LifecyclePaths(t *testing.T) {
	h := newMetricHarness(t)
	s := newFakeStore()
	s.threads["t1"] = appcontent.ReviewThread{ID: "t1", ContentID: "k1"}
	// Happy path: a Graphic Designer content row delivers.
	s.put(appcontent.IllustrationRequest{
		ID: "ok", ContentID: "k1", ThreadID: "t1", AssignedAgent: "Graphic Designer",
		Kind: appcontent.KindContent, Status: appcontent.IllustrationRequested,
	})
	cOK := &Consumer{
		Store:     s,
		Fulfiller: &fakeFulfiller{deliverable: dispatch.Deliverable{Prose: "ok"}},
		Metrics:   h.m,
		Now:       fixedClock(time.Second),
	}
	cOK.pollOnce(context.Background())

	// Failure path: an always-failing row polled past its retry cap reaches failed.
	s2 := newFakeStore()
	s2.put(appcontent.IllustrationRequest{
		ID: "bad", ContentID: "k2", AssignedAgent: "Graphic Designer",
		Kind: appcontent.KindDesign, Status: appcontent.IllustrationRequested,
	})
	boom := errors.New("boom")
	cBad := &Consumer{
		Store:          s2,
		MediaFulfiller: &fakeFulfiller{errs: []error{boom, boom, boom}},
		MaxRetries:     1,
		Metrics:        h.m,
		Now:            fixedClock(time.Second),
	}
	for i := 0; i < 3 && s2.status("bad") != appcontent.IllustrationFailed; i++ {
		cBad.pollOnce(context.Background())
	}
	if got := s2.status("bad"); got != appcontent.IllustrationFailed {
		t.Fatalf("status = %q, want failed", got)
	}

	md := mustMetric(t, h.collect(t), MetricRunTransitions)
	// Happy path: one claim (requested→in_progress) + one delivery.
	if got := transitionValue(t, md, "graphic-designer", "requested", "in_progress"); got < 1 {
		t.Errorf("transitions{graphic-designer,requested→in_progress} = %d, want >= 1", got)
	}
	if got := transitionValue(t, md, "graphic-designer", "in_progress", "delivered"); got != 1 {
		t.Errorf("transitions{graphic-designer,in_progress→delivered} = %d, want 1", got)
	}
	// Failure path: exactly one terminal in_progress→failed.
	if got := transitionValue(t, md, "graphic-designer", "in_progress", "failed"); got != 1 {
		t.Errorf("transitions{graphic-designer,in_progress→failed} = %d, want 1", got)
	}
	// Requeue (→requested) is NOT a `to` value of this counter.
	if got := transitionValue(t, md, "", "", "requested"); got != 0 {
		t.Errorf("transitions{*,*→requested} = %d, want 0 (requeue is not a tracked transition)", got)
	}
}

// TestNormalizeAgent proves the agent label is clamped to the bounded roster:
// label- and ref-form aliases fold to one slug, the renamed Code Reviewer maps
// to content-reviewer, and anything unknown collapses to agentOther so the label
// can never explode cardinality.
func TestNormalizeAgent(t *testing.T) {
	cases := map[string]string{
		"Graphic Designer": "graphic-designer",
		"graphic-designer": "graphic-designer",
		"ProseWriter":      "prosewriter",
		"Content Writer":   "prosewriter",
		"Content Reviewer": "content-reviewer",
		"Code Reviewer":    "content-reviewer",
		"video-creator":    "video-creator",
		"":                 agentOther,
		"Some New Persona": agentOther,
	}
	for in, want := range cases {
		if got := normalizeAgent(in); got != want {
			t.Errorf("normalizeAgent(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestMetrics_NilReceiverIsNoop proves every record method is a safe no-op on a
// nil *Metrics, so the consumer runs uninstrumented without panicking.
func TestMetrics_NilReceiverIsNoop(t *testing.T) {
	var m *Metrics
	ctx := context.Background()
	m.ObserveQueue(ctx, map[appcontent.AgentRequestKind]int{appcontent.KindContent: 1}, 0)
	m.RecordOutcome(ctx, appcontent.KindContent, OutcomeDelivered, 1.5)
	m.RecordRetryExhausted(ctx, appcontent.KindContent)
	m.RecordTransition(ctx, "Graphic Designer", appcontent.KindContent, appcontent.IllustrationRequested, appcontent.IllustrationInProgress)
}
