#!/usr/bin/env node
// smoke.mjs — the graphic-skill cold-start probe (mirrors demo-recorder/
// video-designer smokes). Exercises the WHOLE local render path the real skill
// uses — build the deterministic SVG card → rasterize to PNG via the baked
// Chromium — WITHOUT any network: it does NOT publish or report (no control
// plane in CI). Asserts a non-empty PNG with the PNG magic header. Exits 0 on a
// valid PNG, non-zero otherwise. Used by media-actor-image-publish.yml.
//
// Run: node graphic-designer/smoke.mjs

import process from "node:process";

import { buildCardSvg, CARD } from "./lib/card.mjs";
import { rasterizeSvg, renderSize } from "./generate.mjs";
import { MAX_DATA_URL_BYTES, pngToDataUrl } from "./lib/publish.mjs";

const PNG_MAGIC = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);

// A deliberately RICH brief — long title + many body lines + an anchored span —
// to reproduce the ISI-8177 worst case (a dense card rasterizes to a big PNG).
// The smoke must prove the full render→publish path now fits the inline data-URL
// cap, so it exercises pngToDataUrl (the actual `data` sink), not just the PNG.
const RICH_BRIEF =
  "Design an ambitious wide-format launch illustration that explains the entire " +
  "LiteLLM budget-per-user proxy pipeline end to end, showing many users hitting " +
  "the proxy concurrently, per-user budget meters filling, rate-limit gates, and " +
  "the downstream model routing fanning out across providers with rich detail.";

async function main() {
  const t0 = Date.now();
  const svg = buildCardSvg({
    brief: RICH_BRIEF,
    anchor: "the budget meter and the per-user rate-limit gate on the proxy edge",
  });
  const png = await rasterizeSvg(svg, CARD);
  if (!png || png.length === 0) throw new Error("rasterize produced no PNG");
  if (!png.subarray(0, 8).equals(PNG_MAGIC)) throw new Error("output is not a PNG (bad magic header)");

  // Prove the fix (ISI-8177): the default `data` sink must encode this rich card
  // under the cap. pngToDataUrl throws if it would exceed MAX_DATA_URL_BYTES, so
  // a regression (e.g. RENDER_MAX_WIDTH bumped back up) fails this gate in CI.
  const url = pngToDataUrl(png);
  const { width: rw, height: rh } = renderSize(CARD);
  const elapsed = ((Date.now() - t0) / 1000).toFixed(1);
  console.log(
    `[graphic smoke] OK: ${png.length}B PNG @ ${rw}x${rh} (card ${CARD.width}x${CARD.height}) ` +
      `→ ${url.length}B data URL, cap ${MAX_DATA_URL_BYTES}B in ${elapsed}s`,
  );
}

main().catch((err) => {
  console.error("[graphic smoke] FAILED:", err.message);
  process.exit(1);
});
