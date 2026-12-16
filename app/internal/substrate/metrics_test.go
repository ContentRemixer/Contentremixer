package substrate

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// collectLive reads the actors.live gauge back from an SDK manual reader and
// returns its value per phase label. A phase whose series netted to zero (or
// was never recorded) is simply absent from the map.
func collectLive(t *testing.T, r *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, md := range sm.Metrics {
			if md.Name != MetricActorsLive {
				continue
			}
			sum, ok := md.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("actors.live is %T, want Sum[int64]", md.Data)
			}
			for _, dp := range sum.DataPoints {
				v, _ := dp.Attributes.Value(attribute.Key(attrPhase))
				out[v.AsString()] = dp.Value
			}
		}
	}
	return out
}

// TestActorsLiveNetsPerPhase is the check for the one piece of non-trivial
// logic here: SetActorPhase/ClearActorPhase must keep every per-phase
// occupancy series net-correct across transitions — the classic UpDownCounter
// footgun is an inc under one label that never decrements when the actor moves
// to another. Drive a full lifecycle and assert the gauge reads exactly the
// live occupancy, with drained phases reading 0.
func TestActorsLiveNetsPerPhase(t *testing.T) {
	r := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(r))
	m, err := New(mp)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	// Two actors spawn (spawning), one advances to working, one terminates.
	m.SetActorPhase(ctx, "a", PhaseSpawning)
	m.SetActorPhase(ctx, "b", PhaseSpawning)
	m.SetActorPhase(ctx, "a", PhaseWorking) // a: spawning -> working
	if got := collectLive(t, r); got[string(PhaseSpawning)] != 1 || got[string(PhaseWorking)] != 1 {
		t.Fatalf("after advance: spawning=%d working=%d, want 1/1 (full: %v)",
			got[string(PhaseSpawning)], got[string(PhaseWorking)], got)
	}

	// b reaches a terminal phase (done) -> leaves the live set entirely.
	m.SetActorPhase(ctx, "b", PhaseDone)
	// a is terminated -> cleared.
	m.ClearActorPhase(ctx, "a")
	// A double clear must not underflow.
	m.ClearActorPhase(ctx, "a")

	got := collectLive(t, r)
	for _, ph := range []Phase{PhaseSpawning, PhaseWorking, PhaseDone, PhaseRegrounding} {
		if got[string(ph)] != 0 {
			t.Fatalf("phase %q = %d after full drain, want 0 (full: %v)", ph, got[string(ph)], got)
		}
	}
}

// TestNilMetricsIsNoop guards the documented contract that a nil *Metrics is a
// valid no-op receiver (so the Server runs uninstrumented without nil checks).
func TestNilMetricsIsNoop(t *testing.T) {
	var m *Metrics
	ctx := context.Background()
	// None of these must panic.
	m.RecordSpawned(ctx, "media", true)
	m.RecordResult(ctx, ResultOutcomeSuccess)
	m.RecordReaped(ctx, 3)
	m.RecordDuration(ctx, "media", "success", 1.5)
	m.SetActorPhase(ctx, "a", PhaseWorking)
	m.ClearActorPhase(ctx, "a")
}
