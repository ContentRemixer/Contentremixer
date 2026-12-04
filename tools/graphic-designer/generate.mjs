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
import { publishAsset, reportResult } from "./lib/publish.mjs";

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
  };
}

// --- rasterize stage (default, real) ----------------------------------------

const require = createRequire(import.meta.url);

// rasterizeSvg renders a standalone SVG to a PNG Buffer via the baked Chromium
// (Playwright). The SVG is embedded in a zero-margin HTML page sized to the
// card so the screenshot is pixel-exact. --no-sandbox mirrors the smoke probe:
// the Job runs as non-root pwuser under a hardened securityContext.
export async function rasterizeSvg(svg, { width, height }) {
  const { chromium } = require("playwright");
  const browser = await chromium.launch({ headless: true, args: ["--no-sandbox"] });
  try {
    const context = await browser.newContext({ viewport: { width, height } });
    const page = await context.newPage();
    const html = `<!doctype html><html><head><meta charset="utf-8">
      <style>html,body{margin:0;padding:0;background:transparent}</style></head>
      <body>${svg}</body></html>`;
    await page.setContent(html, { waitUntil: "networkidle" });
    const buf = await page.screenshot({ type: "png", clip: { x: 0, y: 0, width, height } });
    return buf;
  } finally {
    await browser.close();
  }
}

export const defaultDeps = {
  rasterize: rasterizeSvg,
  publish: publishAsset,
  report: reportResult,
  log: (...a) => console.log("[graphic]", ...a),
};

// --- orchestrator -----------------------------------------------------------

// run drives the full lifecycle. Returns { assetUrl, status } on success;
// throws on ANY failure so the CLI exits non-zero without reporting.
export async function run(cfg, deps = defaultDeps) {
  const { brief, anchor } = parseBrief(cfg.notes);
  if (!brief) throw new Error("graphic: WORKORDER_NOTES carried no brief (fail closed)");

  deps.log(`actor=${cfg.actorId} sink=${cfg.sink} brief="${brief.slice(0, 60)}"`);

  // 1. GENERATE — deterministic SVG card from brief + anchor.
  const svg = buildCardSvg({ brief, anchor });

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

  return { assetUrl, status };
}

// --- CLI --------------------------------------------------------------------

async function main() {
  const cfg = resolveConfig();
  await run(cfg);
}

// Only run the CLI when executed directly, not when imported by tests.
if (import.meta.url === pathToFileURL(process.argv[1] ?? "").href) {
  main().catch((err) => {
    console.error("[graphic] FAILED:", err.message);
    process.exit(1);
  });
}
