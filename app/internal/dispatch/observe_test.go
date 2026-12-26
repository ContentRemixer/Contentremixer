package dispatch

import (
	"context"
	"errors"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch/port"
)

// runHarness builds a *RunMetrics over in-memory SDK readers so the launcher
// signals can be read back and asserted (mirrors metricsHarness).
type runHarness struct {
	m      *RunMetrics
	reader *sdkmetric.ManualReader
	spans  *tracetest.SpanRecorder
}

func newRunHarness(t *testing.T) *runHarness {
	t.Helper()
	r := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(r))
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	return &runHarness{m: NewRunMetrics(mp, tp), reader: r, spans: sr}
}

func (h *runHarness) collect(t *testing.T) map[string]metricdata.Metrics {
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

// sumByBackend totals an int64 counter/updowncounter for a backend (and an
// optional second label key=val), so a series is asserted by its bounded labels.
func sumByBackend(t *testing.T, md metricdata.Metrics, backend, key, val string) int64 {
	t.Helper()
	s, ok := md.Data.(metricdata.Sum[int64])
	if !ok {
		t.Fatalf("metric %q is not int64 sum (%T)", md.Name, md.Data)
	}
	var total int64
	for _, dp := range s.DataPoints {
		if attrVal(dp.Attributes, attrBackend) != backend {
			continue
		}
		if key != "" && attrVal(dp.Attributes, key) != val {
			continue
		}
		total += dp.Value
	}
	return total
}

func runHistCount(t *testing.T, md metricdata.Metrics, backend, outcome string) uint64 {
	t.Helper()
	hd, ok := md.Data.(metricdata.Histogram[float64])
	if !ok {
		t.Fatalf("metric %q is not float64 histogram (%T)", md.Name, md.Data)
	}
	var n uint64
	for _, dp := range hd.DataPoints {
		if attrVal(dp.Attributes, attrBackend) != backend {
			continue
		}
		if outcome != "" && attrVal(dp.Attributes, attrRunOutcome) != outcome {
			continue
		}
		n += dp.Count
	}
	return n
}

// fakeDispatcher is a port.Dispatcher stub: a fixed backend name, a scripted
// spawn outcome, and a scripted Status state.
type fakeDispatcher struct {
	backend   string
	spawnErr  error
	spawnID   string
	statusSt  port.State
	statusErr error
	reapErr   error
	spawns    int
	reaps     int
}

func (f *fakeDispatcher) Backend() string { return f.backend }
func (f *fakeDispatcher) Spawn(context.Context, port.SpawnRequest) (port.SpawnResponse, error) {
	f.spawns++
	if f.spawnErr != nil {
		return port.SpawnResponse{}, f.spawnErr
	}
	return port.SpawnResponse{ActorID: f.spawnID, State: port.StateRunning}, nil
}
func (f *fakeDispatcher) Status(context.Context, string) (port.StatusResponse, error) {
	if f.statusErr != nil {
		return port.StatusResponse{}, f.statusErr
	}
	return port.StatusResponse{ActorID: f.spawnID, State: f.statusSt}, nil
}
func (f *fakeDispatcher) Terminate(context.Context, string) error {
	f.reaps++
	return f.reapErr
}
func (f *fakeDispatcher) Suspend(context.Context, string) (port.SuspendResponse, error) {
	return port.SuspendResponse{}, port.ErrUnsupported
}
func (f *fakeDispatcher) Resume(context.Context, string, port.ResumeRequest) (port.ResumeResponse, error) {
	return port.ResumeResponse{}, port.ErrUnsupported
}

// TestObserving_RunLifecycle_IsBackendAgnostic is the WS-6 heart: the SAME
// launcher signals fire for a run whether the backend is inhouse or
// agentsubstrate, distinguished only by the `backend` label — so a backend swap
// never dims the dashboard.
func TestObserving_RunLifecycle_IsBackendAgnostic(t *testing.T) {
	for _, backend := range []string{port.BackendInhouse, port.BackendAgentSubstrate} {
		t.Run(backend, func(t *testing.T) {
			h := newRunHarness(t)
			inner := &fakeDispatcher{backend: backend, spawnID: "act_1", statusSt: port.StateSucceeded}
			o := NewObservingDispatcher(inner, h.m)

			sp, err := o.Spawn(context.Background(), port.SpawnRequest{ActorTemplate: "media"})
			if err != nil {
				t.Fatalf("Spawn: %v", err)
			}
			st, err := o.Status(context.Background(), sp.ActorID)
			if err != nil {
				t.Fatalf("Status: %v", err)
			}
			if !st.State.Terminal() {
				t.Fatalf("Status.State = %q, want terminal", st.State)
			}

			all := h.collect(t)
			if got := sumByBackend(t, all[MetricRunSpawnedTotal], backend, attrRunResult, runResultSuccess); got != 1 {
				t.Errorf("spawned_total{%s,success} = %d, want 1", backend, got)
			}
			// live nets to zero: +1 on spawn, -1 on the terminal Status.
			if got := sumByBackend(t, all[MetricRunLive], backend, "", ""); got != 0 {
				t.Errorf("run.live{%s} = %d, want 0 (spawn +1, terminal -1)", backend, got)
			}
			if got := runHistCount(t, all[MetricRunDuration], backend, runOutcomeOK); got != 1 {
				t.Errorf("run.duration{%s,success} count = %d, want 1", backend, got)
			}

			// The spawn span carries the backend + actor id and the trace context
			// the backend propagates into the workload (§6.2).
			spans := h.spans.Ended()
			if len(spans) != 1 || spans[0].Name() != "dispatch.run.spawn" {
				t.Fatalf("spans = %+v, want one dispatch.run.spawn", spans)
			}
			if spanAttr(spans[0], attrActorID) != "act_1" {
				t.Errorf("spawn span actor_id = %q, want act_1", spanAttr(spans[0], attrActorID))
			}
			if spanAttr(spans[0], attrBackend) != backend {
				t.Errorf("spawn span backend = %q, want %q", spanAttr(spans[0], attrBackend), backend)
			}
		})
	}
}

// TestObserving_FailedSpawn records result=error and leaves the live gauge
// untouched (a run that never launched is not in flight).
func TestObserving_FailedSpawn(t *testing.T) {
	h := newRunHarness(t)
	inner := &fakeDispatcher{backend: port.BackendInhouse, spawnErr: errors.New("boom")}
	o := NewObservingDispatcher(inner, h.m)

	if _, err := o.Spawn(context.Background(), port.SpawnRequest{ActorTemplate: "media"}); err == nil {
		t.Fatal("Spawn: want error")
	}
	all := h.collect(t)
	if got := sumByBackend(t, all[MetricRunSpawnedTotal], port.BackendInhouse, attrRunResult, runResultError); got != 1 {
		t.Errorf("spawned_total{inhouse,error} = %d, want 1", got)
	}
	if md, ok := all[MetricRunLive]; ok {
		if got := sumByBackend(t, md, port.BackendInhouse, "", ""); got != 0 {
			t.Errorf("run.live{inhouse} = %d, want 0 after a failed spawn", got)
		}
	}
	if spans := h.spans.Ended(); len(spans) != 1 || spans[0].Status().Code == 0 {
		t.Fatalf("want one spawn span with error status, got %+v", spans)
	}
}

// TestObserving_TerminateBalancesLive proves a run reaped before a terminal
// Status still decrements the live gauge (no leak) and records no duration (a
// reap is not a run outcome).
func TestObserving_TerminateBalancesLive(t *testing.T) {
	h := newRunHarness(t)
	inner := &fakeDispatcher{backend: port.BackendInhouse, spawnID: "act_9", statusSt: port.StateRunning}
	o := NewObservingDispatcher(inner, h.m)

	sp, _ := o.Spawn(context.Background(), port.SpawnRequest{ActorTemplate: "media"})
	if err := o.Terminate(context.Background(), sp.ActorID); err != nil {
		t.Fatalf("Terminate: %v", err)
	}
	all := h.collect(t)
	if got := sumByBackend(t, all[MetricRunLive], port.BackendInhouse, "", ""); got != 0 {
		t.Errorf("run.live{inhouse} = %d, want 0 (spawn +1, terminate -1)", got)
	}
	// A second terminate is idempotent — the live gauge must not go negative.
	if err := o.Terminate(context.Background(), sp.ActorID); err != nil {
		t.Fatalf("Terminate #2: %v", err)
	}
	all = h.collect(t)
	if got := sumByBackend(t, all[MetricRunLive], port.BackendInhouse, "", ""); got != 0 {
		t.Errorf("run.live{inhouse} after 2nd terminate = %d, want 0 (idempotent)", got)
	}
	// No duration recorded for a reap.
	if md, ok := all[MetricRunDuration]; ok {
		if got := runHistCount(t, md, port.BackendInhouse, ""); got != 0 {
			t.Errorf("run.duration recorded for a reap; want 0 points, got %d", got)
		}
	}
}

// TestObserving_FailedTerminateKeepsLive proves a reap that errors does NOT
// decrement the live gauge — the actor is not confirmed gone, so the run stays
// counted until a retry or terminal Status closes it (ISI-8569 review note).
func TestObserving_FailedTerminateKeepsLive(t *testing.T) {
	h := newRunHarness(t)
	inner := &fakeDispatcher{backend: port.BackendInhouse, spawnID: "act_7", statusSt: port.StateRunning, reapErr: errors.New("reap boom")}
	o := NewObservingDispatcher(inner, h.m)

	sp, _ := o.Spawn(context.Background(), port.SpawnRequest{ActorTemplate: "media"})
	if err := o.Terminate(context.Background(), sp.ActorID); err == nil {
		t.Fatal("Terminate: want error")
	}
	all := h.collect(t)
	// live stays at +1: the failed reap left the run in flight.
	if got := sumByBackend(t, all[MetricRunLive], port.BackendInhouse, "", ""); got != 1 {
		t.Errorf("run.live{inhouse} after failed terminate = %d, want 1 (still live)", got)
	}
	// A subsequent successful terminate then balances it.
	inner.reapErr = nil
	if err := o.Terminate(context.Background(), sp.ActorID); err != nil {
		t.Fatalf("Terminate retry: %v", err)
	}
	all = h.collect(t)
	if got := sumByBackend(t, all[MetricRunLive], port.BackendInhouse, "", ""); got != 0 {
		t.Errorf("run.live{inhouse} after successful retry = %d, want 0", got)
	}
}

// TestObserving_NilMetricsIsNoop proves a nil *RunMetrics never panics — a build
// with no exporter runs uninstrumented.
func TestObserving_NilMetricsIsNoop(t *testing.T) {
	inner := &fakeDispatcher{backend: port.BackendInhouse, spawnID: "a", statusSt: port.StateSucceeded}
	o := &ObservingDispatcher{Inner: inner} // Metrics nil → DefaultRunMetrics (global no-op)
	sp, err := o.Spawn(context.Background(), port.SpawnRequest{})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if _, err := o.Status(context.Background(), sp.ActorID); err != nil {
		t.Fatalf("Status: %v", err)
	}
	// Backend passes through.
	if o.Backend() != port.BackendInhouse {
		t.Errorf("Backend() = %q", o.Backend())
	}
}

// spanAttr reads a string attribute off an ended span.
func spanAttr(s sdktrace.ReadOnlySpan, key string) string {
	for _, kv := range s.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.AsString()
		}
	}
	return ""
}
