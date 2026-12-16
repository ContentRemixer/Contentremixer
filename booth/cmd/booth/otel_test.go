package main

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
)

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// fakeRuns is a one-method activeRunsSource returning a fixed aggregate.
type fakeRuns struct {
	sum appcontent.ActiveRunsSummary
	err error
}

func (f fakeRuns) TenantActiveRuns(context.Context) (appcontent.ActiveRunsSummary, error) {
	return f.sum, f.err
}

// TestActiveRunsGauge asserts the active_runs gauge (ISI-8338 §4.5) emits one
// data point per phase (queued|running) carrying the aggregate's counts, so
// their sum is the tenant Total. It wires an in-memory SDK reader as the global
// MeterProvider — the same path the real PeriodicReader drives.
func TestActiveRunsGauge(t *testing.T) {
	r := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(r)))

	src := fakeRuns{sum: appcontent.ActiveRunsSummary{Total: 5, Queued: 2, Running: 3}}
	if err := registerActiveRunsGauge(src, discardLogger()); err != nil {
		t.Fatalf("register: %v", err)
	}

	var rm metricdata.ResourceMetrics
	if err := r.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}

	byPhase := map[string]int64{}
	var found bool
	for _, sm := range rm.ScopeMetrics {
		for _, md := range sm.Metrics {
			if md.Name != "contentremixer.booth.active_runs" {
				continue
			}
			found = true
			g, ok := md.Data.(metricdata.Gauge[int64])
			if !ok {
				t.Fatalf("active_runs is %T, want Gauge[int64]", md.Data)
			}
			for _, dp := range g.DataPoints {
				phase, _ := dp.Attributes.Value("phase")
				byPhase[phase.AsString()] = dp.Value
			}
		}
	}
	if !found {
		t.Fatal("active_runs gauge not recorded")
	}
	if byPhase["queued"] != 2 || byPhase["running"] != 3 {
		t.Fatalf("phase split = queued:%d running:%d, want 2/3", byPhase["queued"], byPhase["running"])
	}
	if total := byPhase["queued"] + byPhase["running"]; total != 5 {
		t.Fatalf("queued+running = %d, want Total 5", total)
	}
}

// TestActiveRunsGauge_ScrapeError asserts a query error is swallowed (the
// callback returns nil) so a Postgres hiccup never fails metric collection.
func TestActiveRunsGauge_ScrapeError(t *testing.T) {
	r := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(r)))

	src := fakeRuns{err: context.DeadlineExceeded}
	if err := registerActiveRunsGauge(src, discardLogger()); err != nil {
		t.Fatalf("register: %v", err)
	}
	var rm metricdata.ResourceMetrics
	if err := r.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect must not fail on a scrape error: %v", err)
	}
}
