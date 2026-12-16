#!/usr/bin/env node
// generate.mjs — the media-actor `graphic` skill entrypoint (ISI-8152).
//
// Lifecycle (report-then-exit, AD-1):
//   parse env → build SVG card → rasterize to PNG → publish to a durable,
//   browser-fetchable URL → POST {assetUrl} to SUBSTRATE_RESULT_ENDPOINT →
//   exit 0 ONLY after the report returns 2xx.
//
// FAIL-CLOSED CONTRACT (AC4): any failure in generation, rasterization,
// publish, or report throws → the process exits NON-ZERO and reports NOTHING.
// The Job goes Failed, the control plane keeps Result == nil, MediaFulfiller
// returns ErrNoAsset, and the design row stays parked — never a bogus asset.
//
// Pure helpers + stages take injectable `deps` so generate.test.mjs can drive
// the orchestrator with no Chromium and no network. Playwright is resolved
// lazily (createRequire) so the pure path and unit tests never load it.

import { createRequire } from "node:module";
import process from "node:process";
import { pathToFileURL } from "node:url";

import { buildCardSvg, parseBrief, CARD } from "./lib/card.mjs";
import { setupTracing, extractParent, traceRun } from "./lib/otel.mjs";
import { publishAsset, reportResult } from "./lib/publish.mjs";
import { generateSvg } from "./lib/svggen.mjs";

// --- config -----------------------------------------------------------------

// resolveConfig reads the actor env (runtime.go:67 + ISI-8151). It does NOT
// validate here; the orchestrator fails closed on the first missing essential.
export function resolveConfig(env = process.env) {
  return {
    actorId: env.ACTOR_ID || "",
    skill: env.ACTOR_SKILL || "",
    notes: env.WORKORDER_NOTES || "",
    endpoint: env.SUBSTRATE_RESULT_ENDPOINT || "",
    token: env.SUBSTRATE_RESULT_TOKEN || "",
    sink: env.ASSET_SINK || "data",
    repo: env.ASSET_REPO || env.WORKORDER_REPO || "",
    branch: env.ASSET_BRANCH || "media-assets",
    githubToken: env.GITHUB_TOKEN || "",
    // The model seam (ISI-8298 / "ISI-8150 S5"). MEDIA_IMAGE_MODEL is the model
    // alias the `graphic` Agent CRD's ModelProfile routes to; the gateway origin
    // + key reuse the SAME env the prose writer uses (app/cmd/main.go
    // LITELLM_ENDPOINT / LITELLM_API_KEY → http://litellm:4000). When imageModel
    // AND llmEndpoint are both set the generator is model-backed and fails
    // closed; otherwise run() falls back to the deterministic captioned card.
    imageModel: env.MEDIA_IMAGE_MODEL || "",
    llmEndpoint: env.LITELLM_ENDPOINT || "",
    llmKey: env.LITELLM_API_KEY || "",
    llmTimeoutMs: Number(env.MEDIA_IMAGE_TIMEOUT_MS) || 0,
  };
}

// --- rasterize stage (default, real) ----------------------------------------

const require = createRequire(import.meta.url);

// RENDER_MAX_WIDTH bounds the rasterized pixel width (ISI-8177). The card SVG is
// authored on the 1200x630 OG canvas (CARD), but the PNG byte-size scales with
// the pixel AREA — a full-canvas render of a rich brief produced a ~246 KB PNG
// → ~328 KB base64, over the inline data-URL cap, so the actor failed closed and
// the design row never delivered. Rendering the SAME vector card down to an
// 800px-wide raster (≈44% of the pixels, aspect-ratio preserved) keeps the PNG
// comfortably under the cap while staying crisp and legible inline in the review
// thread — the card is a scalable SVG, so there is no quality cliff. This is the
// recommended "downscale the card" fix (option 1); MAX_DATA_URL_BYTES also gains
// a safety margin (publish.mjs) so an unusually dense brief still fails closed
// rather than silently truncating.
export const RENDER_MAX_WIDTH = 800;

// renderSize scales {width,height} down so the width never exceeds
// RENDER_MAX_WIDTH, preserving aspect ratio. A card already at/under the bound
// renders 1:1. Deterministic (pure integer math) so the rasterized PNG stays
// byte-stable for a given brief.
export function renderSize({ width, height }, maxWidth = RENDER_MAX_WIDTH) {
  const scale = Math.min(1, maxWidth / width);
  return { width: Math.round(width * scale), height: Math.round(height * scale) };
}

// rasterizeSvg renders a standalone SVG to a PNG Buffer via the baked Chromium
// (Playwright). The SVG is embedded in a zero-margin HTML page and CSS-sized to
// the bounded render dimensions (renderSize); the card's viewBox scales the
// vector art to fit, so the screenshot is pixel-exact at the reduced size.
// --no-sandbox mirrors the smoke probe: the Job runs as non-root pwuser under a
// hardened securityContext.
export async function rasterizeSvg(svg, { width, height }) {
  const { width: rw, height: rh } = renderSize({ width, height });
  const { chromium } = require("playwright");
  const browser = await chromium.launch({ headless: true, args: ["--no-sandbox"] });
  try {
    const context = await browser.newContext({ viewport: { width: rw, height: rh } });
    const page = await context.newPage();
    const html = `<!doctype html><html><head><meta charset="utf-8">
      <style>html,body{margin:0;padding:0;background:transparent}
      svg{display:block;width:${rw}px;height:${rh}px}</style></head>
      <body>${svg}</body></html>`;
    await page.setContent(html, { waitUntil: "networkidle" });
    const buf = await page.screenshot({ type: "png", clip: { x: 0, y: 0, width: rw, height: rh } });
    return buf;
  } finally {
    await browser.close();
  }
}

export const defaultDeps = {
  rasterize: rasterizeSvg,
  publish: publishAsset,
  report: reportResult,
  generate: generateSvg,
  log: (...a) => console.log("[graphic]", ...a),
};

// --- orchestrator -----------------------------------------------------------

// run drives the full lifecycle. Returns { assetUrl, status } on success;
// throws on ANY failure so the CLI exits non-zero without reporting.
export async function run(cfg, deps = defaultDeps) {
  const { brief, anchor, feedback } = parseBrief(cfg.notes);
  if (!brief) throw new Error("graphic: WORKORDER_NOTES carried no brief (fail closed)");

  // ISI-8232 (WS2): on a rework run the owner's requested changes ride in the
  // notes. Fold them into the brief the card renders so the regenerated design
  // reflects the critique (not a verbatim re-draw of the original), and flag the
  // card as a revision so it reads as distinct from the round-0 deliverable.
  const effectiveBrief = feedback ? `${brief}\n\nRequested changes: ${feedback}` : brief;

  // The generator is model-backed when a credential is configured (ISI-8298):
  // MEDIA_IMAGE_MODEL routed through the LiteLLM gateway (LITELLM_ENDPOINT).
  // Without both, we fall back to the deterministic captioned card — the card
  // is the no-credential fallback ONLY, never a silent cover for a bad model
  // response (generateSvg fails closed on empty/text-only/unsafe output).
  const modelBacked = Boolean(cfg.imageModel && cfg.llmEndpoint);

  deps.log(
    `actor=${cfg.actorId} sink=${cfg.sink} mode=${modelBacked ? `model:${cfg.imageModel}` : "card"} ` +
      `revision=${!!feedback} brief="${effectiveBrief.slice(0, 60)}"`,
  );

  // 1. GENERATE — a real SVG diagram/flowchart/illustration from the model, or
  //    (no credential) the deterministic captioned card from brief + anchor +
  //    rework critique. Either way the output is a standalone SVG string.
  const svg = modelBacked
    ? await deps.generate(cfg, { brief: effectiveBrief, anchor, feedback })
    : buildCardSvg({ brief: effectiveBrief, anchor, revision: !!feedback });

  // 2. RASTERIZE — SVG → PNG bytes.
  const png = await deps.rasterize(svg, CARD);
  if (!png || png.length === 0) throw new Error("graphic: rasterize produced no PNG (fail closed)");
  deps.log(`rasterized ${png.length}B PNG`);

  // 3. PUBLISH — to a durable, browser-fetchable URL (sink-dependent).
  const assetPath = `assets/graphic/${cfg.actorId || "unknown"}.png`;
  const assetUrl = await deps.publish(png, { ...cfg, assetPath });
  if (!assetUrl) throw new Error("graphic: publish returned no URL (fail closed)");
  deps.log(`published asset (${assetUrl.slice(0, 48)}…)`);

  // 4. REPORT — POST {assetUrl} and only then may the caller exit 0 (AD-1).
  const status = await deps.report({ endpoint: cfg.endpoint, token: cfg.token, assetUrl });
  deps.log(`reported result → ${status}`);

  // bytes is the rasterized PNG size — the media.actor.run span's asset.bytes
  // attribute (ISI-8339 A4b §4.4).
  return { assetUrl, status, bytes: png.length };
}

// --- CLI --------------------------------------------------------------------

async function main() {
  const cfg = resolveConfig();
  // Emit the media.actor.run span under the trace context the substrate
  // injected (ISI-8339 A4b). A no-op unless OTEL_EXPORTER_OTLP_ENDPOINT is set;
  // shutdown() force-flushes before the process exits (report-then-exit, AD-1).
  const { tracer, shutdown } = await setupTracing();
  try {
    await traceRun({ tracer, parent: extractParent(), model: cfg.imageModel, fn: () => run(cfg) });
  } finally {
    await shutdown();
  }
}

// Only run the CLI when executed directly, not when imported by tests.
if (import.meta.url === pathToFileURL(process.argv[1] ?? "").href) {
  main().catch((err) => {
    console.error("[graphic] FAILED:", err.message);
    process.exit(1);
  });
}
