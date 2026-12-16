package main

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
)

// activeRunsSource yields the UNFILTERED tenant-wide active-runs aggregate for
// the gauge callback. *content.Store satisfies it; the narrow interface keeps
// the gauge wiring unit-testable without a Postgres-backed Repository.
type activeRunsSource interface {
	TenantActiveRuns(ctx context.Context) (appcontent.ActiveRunsSummary, error)
}

// otelScopeName is the OTel instrumentation scope for booth's own instruments
// (the active_runs gauge). It is this module's import path, per OTel convention.
// The otelhttp middleware uses its own scope.
const otelScopeName = "github.com/ContentRemixer/Contentremixer/booth"

// setupOTLP wires the process-wide OpenTelemetry SDK providers to an OTLP/gRPC
// exporter so booth's otelhttp RED metrics/server spans and the active_runs
// gauge start emitting to the in-cluster Collector (ISI-8323 §4.5 / A5). It is a
// deliberate per-module copy of the operator's app/cmd/main.go helper: booth is
// a separate Go module (see booth/go.mod) and cannot import app/cmd, so the two
// share the pattern, not the symbol.
//
// Strictly opt-in: with OTEL_EXPORTER_OTLP_ENDPOINT unset (local/test runs) it
// installs nothing and telemetry stays a cheap global no-op, changing no
// existing behaviour. When set (k8squad-test overlay) the exporters read all
// connection settings from the standard OTEL_EXPORTER_OTLP_* env and resource
// attributes from OTEL_SERVICE_NAME / OTEL_RESOURCE_ATTRIBUTES; it defaults
// OTEL_SERVICE_NAME to contentremixer-booth so booth is always identifiable even
// before the deploy overlay (ISI-8323 B2) sets it, while an explicit env wins.
//
// The gRPC dials are non-blocking: an unreachable Collector never stalls
// startup, it just retries in the background, and batched spans/metrics are
// flushed by the returned shutdown func on clean exit.
func setupOTLP(ctx context.Context, log *slog.Logger) (func(context.Context) error, error) {
	noop := func(context.Context) error { return nil }
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" &&
		os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") == "" &&
		os.Getenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT") == "" {
		log.Info("OTLP export disabled (no OTEL_EXPORTER_OTLP_ENDPOINT); telemetry is a no-op")
		return noop, nil
	}

	if os.Getenv("OTEL_SERVICE_NAME") == "" {
		_ = os.Setenv("OTEL_SERVICE_NAME", "contentremixer-booth")
	}

	res, err := resource.New(ctx,
		resource.WithFromEnv(),      // OTEL_SERVICE_NAME + OTEL_RESOURCE_ATTRIBUTES
		resource.WithTelemetrySDK(), // telemetry.sdk.* identity
		resource.WithProcess(),      // pid/executable for the booth process
		resource.WithContainer(),    // container.id when running in k8s
	)
	if err != nil {
		// Partial resources (e.g. container.id unavailable) are non-fatal; use
		// what we resolved rather than failing booth over telemetry.
		log.Error("partial OTLP resource detection; continuing", slog.Any("err", err))
	}

	traceExp, err := otlptracegrpc.New(ctx)
	if err != nil {
		return noop, err
	}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithBatcher(traceExp),
	)
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{},
	))

	metricExp, err := otlpmetricgrpc.New(ctx)
	if err != nil {
		_ = tp.Shutdown(ctx)
		return noop, err
	}
	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExp)),
	)
	otel.SetMeterProvider(mp)

	log.Info("OTLP export enabled", slog.String("endpoint", os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")))
	return func(c context.Context) error {
		// Flush metrics first, then traces; both are best-effort on shutdown.
		return errors.Join(mp.Shutdown(c), tp.Shutdown(c))
	}, nil
}

// registerActiveRunsGauge registers the contentremixer.booth.active_runs
// observable gauge (ISI-8338, plan §4.5): it mirrors the GET /v1/active-runs
// aggregate (ISI-8310) so the "N agents working" number is a first-class metric
// rather than only a UI read. The gauge is observed on the MeterProvider's
// collection cadence by re-running the UNFILTERED tenant-wide aggregate; it is
// split by a bounded `phase` attribute (queued|running) so the sum of the two
// series is the tenant total, matching the aggregate's Total = Queued + Running.
//
// With OTLP disabled the global MeterProvider is a no-op and both the
// registration and the callback cost nothing. A scrape-time query error is
// logged and the observation skipped — a Postgres hiccup must never crash booth.
func registerActiveRunsGauge(cs activeRunsSource, log *slog.Logger) error {
	meter := otel.Meter(otelScopeName)
	_, err := meter.Int64ObservableGauge(
		"contentremixer.booth.active_runs",
		metric.WithDescription("In-flight agent runs across all tenants (queued+running), mirroring GET /v1/active-runs."),
		metric.WithUnit("{run}"),
		metric.WithInt64Callback(func(ctx context.Context, o metric.Int64Observer) error {
			sum, err := cs.TenantActiveRuns(ctx)
			if err != nil {
				log.Warn("active_runs gauge scrape failed", slog.Any("err", err))
				return nil // skip this observation; never fail collection
			}
			o.Observe(int64(sum.Queued), metric.WithAttributes(attribute.String("phase", "queued")))
			o.Observe(int64(sum.Running), metric.WithAttributes(attribute.String("phase", "running")))
			return nil
		}),
	)
	return err
}
