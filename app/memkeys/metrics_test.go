package memkeys

import (
	"context"
	"net/http"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// metricsHarness builds a *Metrics over an in-memory SDK reader so recorded
// client telemetry can be read back and asserted (mirrors
// app/internal/dispatch/metrics_test.go).
type metricsHarness struct {
	m      *Metrics
	reader *sdkmetric.ManualReader
}

func newMetricsHarness(t *testing.T) *metricsHarness {
	t.Helper()
	r := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(r))
	m, err := NewMetrics(mp)
	if err != nil {
		t.Fatalf("NewMetrics: %v", err)
	}
	return &metricsHarness{m: m, reader: r}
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

// counterSum sums the request-total counter across datapoints matching the
// given op/outcome/code ("" = don't filter on that axis).
func counterSum(t *testing.T, md metricdata.Metrics, op, outcome, code string) int64 {
	t.Helper()
	c, ok := md.Data.(metricdata.Sum[int64])
	if !ok {
		t.Fatalf("metric %q is not int64 sum (%T)", md.Name, md.Data)
	}
	var total int64
	for _, dp := range c.DataPoints {
		if op != "" && attrVal(dp.Attributes, attrMKOperation) != op {
			continue
		}
		if outcome != "" && attrVal(dp.Attributes, attrMKOutcome) != outcome {
			continue
		}
		if code != "" && attrVal(dp.Attributes, attrMKCode) != code {
			continue
		}
		total += dp.Value
	}
	return total
}

func histCount(t *testing.T, md metricdata.Metrics, op string) uint64 {
	t.Helper()
	hd, ok := md.Data.(metricdata.Histogram[float64])
	if !ok {
		t.Fatalf("metric %q is not float64 histogram (%T)", md.Name, md.Data)
	}
	var n uint64
	for _, dp := range hd.DataPoints {
		if op != "" && attrVal(dp.Attributes, attrMKOperation) != op {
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

// TestClientRecordsWriteSuccess proves a successful Store increments
// request_total{operation=store,kind=write,outcome=ok} and records a latency
// point.
func TestClientRecordsWriteSuccess(t *testing.T) {
	h := newMetricsHarness(t)
	c := mock(t, http.StatusOK, `{"fact_id":"f1"}`, nil)
	c.metrics = h.m

	env := Envelope{
		Source: Source{Kind: SourceRunSettle, EmittedAt: time.Unix(1000, 0)},
		Entity: Entity{Project: "contentremixer", Run: "r-7"},
		Fact:   Fact{Type: FactOutcome, Body: "shipped"},
	}
	if _, err := c.Store(context.Background(), env); err != nil {
		t.Fatalf("Store: %v", err)
	}

	all := h.collect(t)
	if got := counterSum(t, all[MetricRequestTotal], string(opStore), "ok", ""); got != 1 {
		t.Errorf("total{store,ok} = %d, want 1", got)
	}
	// kind=write must be stamped on the store datapoint.
	if attrVal(onlyDP(t, all[MetricRequestTotal]), attrMKKind) != "write" {
		t.Error("store datapoint missing kind=write")
	}
	if got := histCount(t, all[MetricRequestDuration], string(opStore)); got != 1 {
		t.Errorf("duration{store} count = %d, want 1", got)
	}
}

// TestClientRecordsReadFailureWithCode proves a failed read increments
// request_total{outcome=error} labelled with the taxonomy code, which is the
// fail-open visibility: the Recorder swallows the error but the counter fires.
func TestClientRecordsReadFailureWithCode(t *testing.T) {
	h := newMetricsHarness(t)
	c := mock(t, http.StatusUnauthorized, `{"code":"unauthenticated","retriable":false,"detail":"no"}`, nil)
	c.metrics = h.m

	if _, err := c.Search(context.Background(), Query{Query: "q"}); err == nil {
		t.Fatal("want error from 401")
	}

	all := h.collect(t)
	if got := counterSum(t, all[MetricRequestTotal], string(opSearch), "error", CodeUnauthenticated); got != 1 {
		t.Errorf("total{search,error,unauthenticated} = %d, want 1", got)
	}
	// kind=read for a search.
	if attrVal(onlyDP(t, all[MetricRequestTotal]), attrMKKind) != "read" {
		t.Error("search datapoint missing kind=read")
	}
}

// TestClientRecordsTransportFailure proves a connection-level failure is
// classified code=transport (not a server taxonomy code).
func TestClientRecordsTransportFailure(t *testing.T) {
	h := newMetricsHarness(t)
	// Point at a closed port: the dial fails fast with "connection refused".
	c := NewClient("http://127.0.0.1:1", StaticToken("t"), WithMetrics(h.m))

	if _, err := c.Fetch(context.Background(), Keys{Project: "contentremixer"}); err == nil {
		t.Fatal("want transport error")
	}

	all := h.collect(t)
	if got := counterSum(t, all[MetricRequestTotal], string(opFetch), "error", "transport"); got != 1 {
		t.Errorf("total{fetch,error,transport} = %d, want 1", got)
	}
}

// TestNilMetricsIsNoop proves the client runs uninstrumented without panicking
// (a nil *Metrics receiver on record).
func TestNilMetricsIsNoop(t *testing.T) {
	var m *Metrics
	m.record(context.Background(), opStore, 0.1, nil) // must not panic
}

// TestErrorCodeTable proves the error→bounded-label classification.
func TestErrorCodeTable(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{&InputError{"bad"}, "invalid_input"},
		{&APIError{Code: CodeFeatureDisabled}, CodeFeatureDisabled},
		{&APIError{Code: "unknown"}, "unknown"},
		{&APIError{Code: "some_new_server_code"}, "other"},
		{context.DeadlineExceeded, "transport"},
	}
	for _, tc := range cases {
		if got := errorCode(tc.err); got != tc.want {
			t.Errorf("errorCode(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

// onlyDP returns the attribute set of the single datapoint of a counter, failing
// if there is not exactly one (the per-test mock issues one call).
func onlyDP(t *testing.T, md metricdata.Metrics) attribute.Set {
	t.Helper()
	c, ok := md.Data.(metricdata.Sum[int64])
	if !ok || len(c.DataPoints) != 1 {
		t.Fatalf("want exactly one datapoint, got %T with %d", md.Data, len(c.DataPoints))
	}
	return c.DataPoints[0].Attributes
}
