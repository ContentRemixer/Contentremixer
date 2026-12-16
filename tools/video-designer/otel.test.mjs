// otel.test.mjs — ISI-8364 (WS-9) acceptance: a video actor run emits the
// media.actor.run span carrying the media.skill label so it is distinguishable
// from a graphic run, while the shared seam leaves graphic's attribute set
// unchanged when no skill is passed. Drives traceRun with an in-memory exporter
// (no cluster, no OTLP) — the same harness shape as the graphic seam's test.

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

function newHarness() {
  const exporter = new InMemorySpanExporter();
  const provider = new BasicTracerProvider({ spanProcessors: [new SimpleSpanProcessor(exporter)] });
  propagation.setGlobalPropagator(new W3CTraceContextPropagator());
  return { exporter, tracer: provider.getTracer("test") };
}

test("a video run emits media.actor.run carrying media.skill=video-designer", async () => {
  const { exporter, tracer } = newHarness();
  const parent = extractParent({ TRACEPARENT: PARENT_TRACEPARENT });

  // The generate.mjs CLI adapts run()'s { mp4Bytes } into { bytes } (asset.bytes).
  const res = await traceRun({
    tracer,
    parent,
    model: "", // video synthesis is deterministic today → media.model="none"
    skill: "video-designer",
    fn: async () => ({ assetUrl: "https://cdn/x.mp4", bytes: 1_200_000 }),
  });
  assert.equal(res.bytes, 1_200_000);

  const spans = exporter.getFinishedSpans();
  assert.equal(spans.length, 1, "exactly one span");
  const s = spans[0];
  assert.equal(s.name, SPAN_NAME);
  // Same trace as the substrate.spawn parent — one reconstructable media run.
  assert.equal(s.spanContext().traceId, PARENT_TRACE_ID, "same trace as substrate.spawn");
  // The WS-9 label: distinguishes video from graphic.
  assert.equal(s.attributes["media.skill"], "video-designer");
  assert.equal(s.attributes["media.model"], "none", "empty model → none");
  assert.equal(s.attributes["outcome"], "success");
  assert.equal(s.attributes["asset.bytes"], 1_200_000);
});

test("no skill → no media.skill attribute (graphic telemetry stays unchanged)", async () => {
  const { exporter, tracer } = newHarness();
  await traceRun({
    tracer,
    parent: extractParent({ TRACEPARENT: PARENT_TRACEPARENT }),
    model: "graphic-svg",
    fn: async () => ({ bytes: 13900 }),
  });
  const s = exporter.getFinishedSpans()[0];
  assert.equal("media.skill" in s.attributes, false, "media.skill is additive, absent when omitted");
  assert.equal(s.attributes["media.model"], "graphic-svg");
});

test("a failed video run marks outcome=failure and re-throws (fail-closed)", async () => {
  const { exporter, tracer } = newHarness();
  await assert.rejects(
    traceRun({
      tracer,
      parent: extractParent({ TRACEPARENT: PARENT_TRACEPARENT }),
      model: "",
      skill: "video-designer",
      fn: async () => {
        throw new Error("assemble produced no MP4");
      },
    }),
    /assemble produced no MP4/,
  );
  const s = exporter.getFinishedSpans()[0];
  assert.equal(s.attributes["media.skill"], "video-designer", "label present even on failure");
  assert.equal(s.attributes["outcome"], "failure");
  assert.equal(s.status.code, trace.SpanStatusCode?.ERROR ?? 2);
});
