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
import { rasterizeSvg } from "./generate.mjs";

const PNG_MAGIC = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);

async function main() {
  const t0 = Date.now();
  const svg = buildCardSvg({
    brief: "graphic-designer cold-start smoke — render a captioned illustration card",
    anchor: "the anchored span renders in the quote block",
  });
  const png = await rasterizeSvg(svg, CARD);
  if (!png || png.length === 0) throw new Error("rasterize produced no PNG");
  if (!png.subarray(0, 8).equals(PNG_MAGIC)) throw new Error("output is not a PNG (bad magic header)");
  const elapsed = ((Date.now() - t0) / 1000).toFixed(1);
  console.log(`[graphic smoke] OK: ${png.length}B PNG (${CARD.width}x${CARD.height}) in ${elapsed}s`);
}

main().catch((err) => {
  console.error("[graphic smoke] FAILED:", err.message);
  process.exit(1);
});
