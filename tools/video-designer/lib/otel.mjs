// otel.mjs — the media-actor `video-designer` skill's tracing seam. A
// verbatim copy of the graphic skill's seam (ISI-8339 A4b, plan §4.4), kept in
// this package so the video tool stays self-contained (its own node_modules in
// the baked media-actor image); it differs ONLY in scopeName and carries the
// ISI-8364 media.skill label so video runs are distinguishable from graphic.
//
// The substrate control plane (A3 / ISI-8337) injects the W3C trace context of
// its `substrate.spawn` span into this actor's Job env (TRACEPARENT/TRACESTATE,
// set in app/internal/substrate/runtime.go). This module extracts that parent
// and emits a single `media.actor.run` span under it, so one media run is
// reconstructable as a single trace: dispatch → substrate.spawn →
// media.actor.run → substrate.result.
//
// NO-OP UNTIL WIRED (mirrors the Go API-only pattern and runtime.go's own
// "no-op when no exporter wired"): the SDK provider is installed ONLY when
// OTEL_EXPORTER_OTLP_ENDPOINT is set. Without it, getTracer returns the API's
// no-op tracer and no propagator is registered, so unit tests, the smoke path,
// and non-cluster runs stay clean and export nothing.

import { context, propagation, trace, SpanStatusCode } from "@opentelemetry/api";

// SPAN_NAME is the single span this actor emits. It matches the ISI-8323 Weaver
// registry name (A6) and the plan §4.4 contract.
export const SPAN_NAME = "media.actor.run";

// scopeName is the OTel instrumentation scope for the actor's tracer.
const scopeName = "@contentremixer/video-designer";

// setupTracing installs an OTLP/HTTP exporter + Node tracer provider when
// OTEL_EXPORTER_OTLP_ENDPOINT is set, and returns { tracer, shutdown }. shutdown
// force-flushes — REQUIRED for this short-lived, report-then-exit process
// (AD-1): a BatchSpanProcessor would otherwise drop the span when the process
// exits before its scheduled flush. When no endpoint is set it returns the
// API's no-op tracer and a no-op shutdown.
export async function setupTracing(env = process.env) {
  const endpoint = env.OTEL_EXPORTER_OTLP_ENDPOINT || "";
  if (!endpoint) {
    return { tracer: trace.getTracer(scopeName), shutdown: async () => {} };
  }
  const { NodeTracerProvider, BatchSpanProcessor } = await import("@opentelemetry/sdk-trace-node");
  const { OTLPTraceExporter } = await import("@opentelemetry/exporter-trace-otlp-http");
  const { resourceFromAttributes } = await import("@opentelemetry/resources");
  const { ATTR_SERVICE_NAME } = await import("@opentelemetry/semantic-conventions");

  const provider = new NodeTracerProvider({
    resource: resourceFromAttributes({
      [ATTR_SERVICE_NAME]: env.OTEL_SERVICE_NAME || "contentremixer-media-actor",
    }),
    spanProcessors: [new BatchSpanProcessor(new OTLPTraceExporter())],
  });
  // register() installs the global W3C trace-context propagator (so
  // extractParent can parse the injected TRACEPARENT) + the async context
  // manager. Only reached when an endpoint is configured.
  provider.register();

  return {
    tracer: trace.getTracer(scopeName),
    shutdown: async () => {
      try {
        await provider.shutdown();
      } catch {
        // best-effort flush; never let telemetry teardown fail the run.
      }
    },
  };
}

// extractParent reads the W3C traceparent/tracestate the substrate injected
// into the Job env and returns a context carrying the remote parent span. With
// no propagator registered (no exporter) or no TRACEPARENT, it returns the
// active context, so the span is simply a root (or a no-op).
export function extractParent(env = process.env) {
  const carrier = {};
  if (env.TRACEPARENT) carrier.traceparent = env.TRACEPARENT;
  if (env.TRACESTATE) carrier.tracestate = env.TRACESTATE;
  return propagation.extract(context.active(), carrier);
}

// traceRun wraps fn() in the media.actor.run span under parent, recording the
// §4.4 attributes: media.model (always), media.skill (only when a skill is
// given — ISI-8364, so a video run is distinguishable from a graphic one), and
// on success outcome=success + asset.bytes (from fn()'s returned { bytes }). On
// failure it records the exception, sets outcome=failure + ERROR status, and
// re-throws so the CLI still exits non-zero (fail-closed). Returns fn()'s result
// on success.
//
// skill is optional and additive: an omitted/empty skill sets NO media.skill
// attribute, so a caller that does not pass one emits exactly the pre-ISI-8364
// attribute set (graphic's telemetry stays unchanged).
export async function traceRun({ tracer, parent, model, skill, fn }) {
  const attributes = { "media.model": model || "none" };
  if (skill) attributes["media.skill"] = skill;
  const span = tracer.startSpan(SPAN_NAME, { attributes }, parent);
  try {
    const res = await context.with(trace.setSpan(parent, span), fn);
    span.setAttribute("outcome", "success");
    if (res && typeof res.bytes === "number") {
      span.setAttribute("asset.bytes", res.bytes);
    }
    return res;
  } catch (err) {
    span.setAttribute("outcome", "failure");
    span.recordException(err);
    span.setStatus({ code: SpanStatusCode.ERROR, message: err?.message || String(err) });
    throw err;
  } finally {
    span.end();
  }
}
