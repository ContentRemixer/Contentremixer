// otel.test.mjs — ISI-8339 A4b acceptance: the media.actor.run span is a child
// of the substrate-injected trace context and carries media.model / outcome /
// asset.bytes. Drives traceRun with an in-memory exporter (no cluster, no OTLP).

import assert from "node:assert/strict";
import { test } from "node:test";

import { propagation, trace } from "@opentelemetry/api";
import { W3CTraceContextPropagator } from "@opentelemetry/core";
import {
  BasicTracerProvider,
  InMemorySpanExporter,
  SimpleSpanProcessor,
} from "@opentelemetry/sdk-trace-base";

import { SPAN_NAME, extractParent, traceRun } from "./lib/otel.mjs";

// A fixed W3C traceparent standing in for what substrate injects into the env.
const PARENT_TRACEPARENT = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01";
const PARENT_TRACE_ID = "0af7651916cd43dd8448eb211c80319c";
const PARENT_SPAN_ID = "b7ad6b7169203331";

function newHarness() {
  const exporter = new InMemorySpanExporter();
  const provider = new BasicTracerProvider({ spanProcessors: [new SimpleSpanProcessor(exporter)] });
  propagation.setGlobalPropagator(new W3CTraceContextPropagator());
  return { exporter, tracer: provider.getTracer("test") };
}

test("media.actor.run is a child of the injected context with success attributes", async () => {
  const { exporter, tracer } = newHarness();
  const parent = extractParent({ TRACEPARENT: PARENT_TRACEPARENT });

  const res = await traceRun({
    tracer,
    parent,
    model: "graphic-svg",
    fn: async () => ({ assetUrl: "https://cdn/x.png", bytes: 13900 }),
  });
  assert.equal(res.bytes, 13900);

  const spans = exporter.getFinishedSpans();
  assert.equal(spans.length, 1, "exactly one span");
  const s = spans[0];
  assert.equal(s.name, SPAN_NAME);
  // Reconstructable as ONE trace: the span hangs off the injected parent.
  assert.equal(s.spanContext().traceId, PARENT_TRACE_ID, "same trace as substrate.spawn");
  assert.equal(s.parentSpanContext?.spanId ?? s.parentSpanId, PARENT_SPAN_ID, "parented to spawn span");
  assert.equal(s.attributes["media.model"], "graphic-svg");
  assert.equal(s.attributes["outcome"], "success");
  assert.equal(s.attributes["asset.bytes"], 13900);
});

test("a failed run marks the span outcome=failure and re-throws (fail-closed)", async () => {
  const { exporter, tracer } = newHarness();
  await assert.rejects(
    traceRun({
      tracer,
      parent: extractParent({ TRACEPARENT: PARENT_TRACEPARENT }),
      model: "",
      fn: async () => {
        throw new Error("rasterize produced no PNG");
      },
    }),
    /rasterize produced no PNG/,
  );
  const s = exporter.getFinishedSpans()[0];
  assert.equal(s.attributes["outcome"], "failure");
  assert.equal(s.attributes["media.model"], "none", "empty model → none");
  assert.equal(s.status.code, trace.SpanStatusCode?.ERROR ?? 2);
});

test("media.skill is optional and additive (ISI-8364): omitted → attribute absent, passed → set", async () => {
  // Graphic passes no skill (its telemetry is unchanged); the shared seam still
  // sets media.skill when a caller (the video actor) passes one.
  const bare = newHarness();
  await traceRun({
    tracer: bare.tracer,
    parent: extractParent({ TRACEPARENT: PARENT_TRACEPARENT }),
    model: "graphic-svg",
    fn: async () => ({ bytes: 1 }),
  });
  assert.equal("media.skill" in bare.exporter.getFinishedSpans()[0].attributes, false);

  const labelled = newHarness();
  await traceRun({
    tracer: labelled.tracer,
    parent: extractParent({ TRACEPARENT: PARENT_TRACEPARENT }),
    model: "",
    skill: "video-designer",
    fn: async () => ({ bytes: 1 }),
  });
  assert.equal(labelled.exporter.getFinishedSpans()[0].attributes["media.skill"], "video-designer");
});

test("extractParent with no traceparent yields no remote parent (no-op clean)", () => {
  newHarness();
  const ctx = extractParent({});
  assert.equal(trace.getSpanContext(ctx), undefined, "no parent extracted");
});
