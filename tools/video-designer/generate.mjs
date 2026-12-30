#!/usr/bin/env node
// generate.mjs — the media-actor `video-designer` skill entrypoint (ISI-8363 /
// WS-3, parent ISI-8354 Option C). Invoked by the image entrypoint
// (tools/media-actor/entrypoint.sh: `video-designer)` → node
// video-designer/generate.mjs) with the actor env.
//
// Lifecycle (report-then-exit, AD-1 — same contract as graphic/generate.mjs):
//   parse env → synthesize edit manifest (brief→manifest adapter, lib/manifest)
//   → render MP4 via the baked ffmpeg (assemble.mjs/runPipeline) → enforce the
//   byte cap → publish to a durable, browser-fetchable URL → POST {assetUrl} to
//   SUBSTRATE_RESULT_ENDPOINT → exit 0 ONLY after the report returns 2xx.
//
// FAIL-CLOSED CONTRACT: ANY failure in synthesis, render, publish, or report
// throws → the process exits NON-ZERO and reports NOTHING. The Job goes Failed,
// the control plane keeps Result == nil, MediaFulfiller returns ErrNoAsset, and
// the request stays parked — never a bogus asset.
//
// This is an ADAPTER, not a from-scratch video generator: it reuses the baked
// ffmpeg assemble.mjs. The pure manifest synthesis (lib/manifest.mjs) and the
// stages take injectable `deps` so generate.test.mjs drives the orchestrator
// with no ffmpeg and no network.

import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import process from "node:process";
import { pathToFileURL } from "node:url";

import { runPipeline } from "./assemble.mjs";
import { parseBrief, synthesizeManifest } from "./lib/manifest.mjs";
import { setupTracing, extractParent, traceRun } from "./lib/otel.mjs";
import { publishAsset, reportResult, MAX_VIDEO_BYTES } from "./lib/publish.mjs";

// --- config -----------------------------------------------------------------

// resolveConfig reads the actor env (substrate/runtime.go). It does NOT validate
// here; run() fails closed on the first missing essential (empty brief, etc.).
export function resolveConfig(env = process.env) {
  return {
    actorId: env.ACTOR_ID || "",
    skill: env.ACTOR_SKILL || "",
    notes: env.WORKORDER_NOTES || "",
    outputFormat: env.WORKORDER_OUTPUT_FORMAT || "",
    endpoint: env.SUBSTRATE_RESULT_ENDPOINT || "",
    token: env.SUBSTRATE_RESULT_TOKEN || "",
    sink: env.ASSET_SINK || "data",
    repo: env.ASSET_REPO || env.WORKORDER_REPO || "",
    branch: env.ASSET_BRANCH || "media-assets",
    githubToken: env.GITHUB_TOKEN || "",
    // The media model seam (ISI-8361): the video skill has no dedicated model
    // and reuses the SAME MEDIA_IMAGE_MODEL env the graphic actor routes to.
    // Today video synthesis is deterministic (manifest adapter, no LLM), so this
    // is normally empty → the span records media.model="none". It is carried
    // only so the media.actor.run span's model attr stays accurate if a model is
    // ever wired in.
    imageModel: env.MEDIA_IMAGE_MODEL || "",
  };
}

export const defaultDeps = {
  // The real renderer: the baked ffmpeg one-pass assembler. Its own defaultDeps
  // resolve the font and spawn ffmpeg.
  pipeline: (config) => runPipeline(config),
  mkdtemp: () => fs.mkdtemp(path.join(os.tmpdir() || "/tmp", "video-gen-")),
  readFile: (p) => fs.readFile(p),
  publish: publishAsset,
  report: reportResult,
  log: (...a) => console.log("[video-designer]", ...a),
};

// --- orchestrator -----------------------------------------------------------

// run drives the full lifecycle. Returns { assetUrl, status, durationSec,
// mp4Bytes } on success; throws on ANY failure so the CLI exits non-zero
// without reporting.
export async function run(cfg, deps = defaultDeps) {
  const { brief, anchor, feedback } = parseBrief(cfg.notes);
  if (!brief) throw new Error("video-designer: WORKORDER_NOTES carried no brief (fail closed)");

  // 1. SYNTHESIZE — brief → edit manifest (caps on duration/resolution enforced
  //    here; throws fail-closed if over).
  const { manifest, durationSec, preset, revision } = synthesizeManifest({
    brief,
    anchor,
    feedback,
    outputFormat: cfg.outputFormat,
    slug: cfg.actorId,
  });
  deps.log(
    `actor=${cfg.actorId} platform=${preset.name} ${preset.width}x${preset.height}` +
      ` dur=${durationSec}s revision=${revision} title="${manifest.title.slice(0, 48)}"`,
  );

  // 2. RENDER — drive the baked ffmpeg assembler. A fresh temp dir is both the
  //    work dir and the content/asset root so the delivered MP4 lands under it.
  const workDir = await deps.mkdtemp();
  const res = await deps.pipeline({
    manifest,
    slug: manifest.slug,
    platform: manifest.platform,
    contentRoot: workDir,
    assetRoot: workDir,
    workDir,
  });
  if (!res || !res.mp4) throw new Error("video-designer: assemble produced no MP4 (fail closed)");

  // 3. READ + CAP — load the rendered bytes and enforce the byte-size cap before
  //    publishing (the duration/resolution caps were enforced at synthesis).
  const mp4 = await deps.readFile(res.mp4);
  if (!mp4 || mp4.length === 0) {
    throw new Error("video-designer: rendered MP4 is empty (fail closed)");
  }
  if (mp4.length > MAX_VIDEO_BYTES) {
    throw new Error(
      `video-designer: MP4 ${mp4.length}B exceeds cap ${MAX_VIDEO_BYTES}B (fail closed)`,
    );
  }
  deps.log(`rendered ${mp4.length}B MP4 (${res.mp4})`);

  // 4. PUBLISH — to a durable, browser-fetchable URL (sink-dependent).
  const assetPath = `assets/video/${cfg.actorId || "unknown"}.mp4`;
  const assetUrl = await deps.publish(mp4, { ...cfg, assetPath });
  if (!assetUrl) throw new Error("video-designer: publish returned no URL (fail closed)");
  deps.log(`published asset (${assetUrl.slice(0, 48)}…)`);

  // 5. REPORT — POST {assetUrl}; only then may the caller exit 0 (AD-1).
  const status = await deps.report({ endpoint: cfg.endpoint, token: cfg.token, assetUrl });
  deps.log(`reported result → ${status}`);

  return { assetUrl, status, durationSec, mp4Bytes: mp4.length };
}

// --- CLI --------------------------------------------------------------------

async function main() {
  const cfg = resolveConfig();
  // Emit the media.actor.run span under the trace context the substrate injected
  // (ISI-8339), labelled media.skill so a video run is distinguishable from a
  // graphic one (ISI-8364 / WS-9). cfg.skill is ACTOR_SKILL (="video-designer"
  // on the entrypoint's video branch); we fall back to the literal so the label
  // is always present on an ad-hoc run. A no-op unless OTEL_EXPORTER_OTLP_ENDPOINT
  // is set; shutdown() force-flushes before the process exits (report-then-exit,
  // AD-1). The fn adapts run()'s { mp4Bytes } into the { bytes } traceRun records
  // as asset.bytes.
  const { tracer, shutdown } = await setupTracing();
  try {
    await traceRun({
      tracer,
      parent: extractParent(),
      model: cfg.imageModel,
      skill: cfg.skill || "video-designer",
      fn: async () => {
        const res = await run(cfg);
        return { ...res, bytes: res.mp4Bytes };
      },
    });
  } finally {
    await shutdown();
  }
}

// Only run the CLI when executed directly, not when imported by tests.
if (import.meta.url === pathToFileURL(process.argv[1] ?? "").href) {
  main().then(
    () => {
      // AD-1 "only then may the caller exit 0": main() has resolved, so run()
      // published the asset AND the result POST returned 2xx AND the OTEL
      // shutdown() force-flush in main()'s finally has completed. Exit 0
      // EXPLICITLY rather than waiting for the event loop to drain.
      //
      // ISI-8683: unlike graphic's generate.mjs (which drains and exits on its
      // own), the video render/publish path leaves a keep-alive handle open
      // after a successful report — an undici socket pooled by the result-POST
      // fetch (and/or a timer on the ffmpeg/manifest path). With nothing to
      // drain it, the node process stayed Running for the full
      // activeDeadlineSeconds (1800s) → DeadlineExceeded → backoff → requeue
      // loop, so a kind=video request rendered + reported 200 but NEVER reached
      // `delivered`. An explicit exit(0) on the success path guarantees a
      // terminal Job regardless of any stray keep-alive handle, mirroring the
      // exit(1) on the failure path below.
      process.exit(0);
    },
    (err) => {
      console.error("[video-designer] FAILED:", err.message);
      process.exit(1);
    },
  );
}
