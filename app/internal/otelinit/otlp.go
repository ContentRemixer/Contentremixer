// Package otelinit wires the process-wide OpenTelemetry SDK providers to an
// OTLP/gRPC exporter. It is the single shared implementation behind both the
// operator (app/cmd/main.go) and the substrate control plane
// (app/cmd/substrate/main.go) so the two binaries enable OTLP identically
// (ISI-8323 A3) — same env gating, same provider wiring, same shutdown flush.
//
// It depends on the OTel SDK (the exporters + providers); the instrumentation
// packages (app/internal/telemetry, fulfill, substrate) stay API-only and
// record through whatever provider this installs. Until Setup runs with an
// endpoint configured, those recordings are a cheap no-op — so non-cluster and
// e2e runs that never set OTEL_EXPORTER_OTLP_ENDPOINT stay clean.
package otelinit

import (
	"context"
	"errors"
	"os"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// noop is the always-safe shutdown returned when export is disabled or a wiring
// step fails. Callers may ignore the enabled/err return and still defer it.
func noop(context.Context) error { return nil }

// Setup installs process-wide tracer + meter providers backed by an OTLP/gRPC
// exporter and the W3C trace-context + baggage propagators, reading all
// connection settings (endpoint, scheme→(in)secure, headers, timeout) from the
// standard OTEL_EXPORTER_OTLP_* env and resource attributes from
// OTEL_SERVICE_NAME / OTEL_RESOURCE_ATTRIBUTES.
//
// It is strictly opt-in: with none of OTEL_EXPORTER_OTLP_ENDPOINT /
// _TRACES_ENDPOINT / _METRICS_ENDPOINT set it installs nothing, returns a no-op
// shutdown and enabled=false, and telemetry stays a global-provider no-op — so
// this changes no behaviour for a process that does not configure an endpoint.
//
// The gRPC dials are non-blocking: an unreachable Collector never stalls
// startup, it just retries in the background. Batched spans/metrics are flushed
// by the returned shutdown func on clean exit (metrics first, then traces; both
// best-effort). The shutdown func is always non-nil.
func Setup(ctx context.Context) (shutdown func(context.Context) error, enabled bool, err error) {
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" &&
		os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") == "" &&
		os.Getenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT") == "" {
		return noop, false, nil
	}

	// Partial resources (e.g. container.id unavailable) are non-fatal: use what
	// resolved rather than failing the process over telemetry identity. The
	// resource.New error is deliberately not surfaced — it is advisory, and
	// swallowing it keeps this helper identical for both callers (no logger).
	res, _ := resource.New(ctx,
		resource.WithFromEnv(),      // OTEL_SERVICE_NAME + OTEL_RESOURCE_ATTRIBUTES
		resource.WithTelemetrySDK(), // telemetry.sdk.* identity
		resource.WithProcess(),      // pid/executable for the process
		resource.WithContainer(),    // container.id when running in k8s
	)

	traceExp, err := otlptracegrpc.New(ctx)
	if err != nil {
		return noop, false, err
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
		return noop, false, err
	}
	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExp)),
	)
	otel.SetMeterProvider(mp)

	return func(c context.Context) error {
		return errors.Join(mp.Shutdown(c), tp.Shutdown(c))
	}, true, nil
}
