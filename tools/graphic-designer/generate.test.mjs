// Unit tests for the `graphic` skill — pure helpers + the orchestrator driven
// with injected stages, so NO Chromium and NO network are needed. Run: node --test
import assert from "node:assert/strict";
import { test } from "node:test";

import {
  CARD,
  buildCardSvg,
  deriveTitle,
  escapeXml,
  parseBrief,
  wrapText,
} from "./lib/card.mjs";
import { MAX_DATA_URL_BYTES, pngToDataUrl, reportResult, publishAsset } from "./lib/publish.mjs";
import { resolveConfig, run, renderSize, RENDER_MAX_WIDTH } from "./generate.mjs";

test("escapeXml neutralizes all five XML metacharacters", () => {
  assert.equal(escapeXml(`<a href="x">&'</a>`), "&lt;a href=&quot;x&quot;&gt;&amp;&apos;&lt;/a&gt;");
});

test("parseBrief splits the MediaFulfiller notes format", () => {
  assert.deepEqual(parseBrief("Draw a rocket\n\nAnchored span: the launch pad"), {
    brief: "Draw a rocket",
    anchor: "the launch pad",
    feedback: "",
  });
  assert.deepEqual(parseBrief("Just a brief"), { brief: "Just a brief", anchor: "", feedback: "" });
  assert.deepEqual(parseBrief(""), { brief: "", anchor: "", feedback: "" });
  assert.deepEqual(parseBrief(undefined), { brief: "", anchor: "", feedback: "" });
});

test("parseBrief peels off the WS2 rework feedback section (ISI-8232)", () => {
  // brief + anchor + feedback — all three sections round-trip, and the feedback
  // (strictly trailing) is stripped so it never leaks into brief or anchor.
  assert.deepEqual(
    parseBrief(
      "Draw a rocket\n\nAnchored span: the launch pad\n\nRevision feedback:\nMake it blue\nBigger flames",
    ),
    { brief: "Draw a rocket", anchor: "the launch pad", feedback: "Make it blue\nBigger flames" },
  );
  // feedback with NO anchor: brief + feedback, anchor empty.
  assert.deepEqual(parseBrief("Draw a rocket\n\nRevision feedback:\nMake it blue"), {
    brief: "Draw a rocket",
    anchor: "",
    feedback: "Make it blue",
  });
});

test("wrapText respects maxChars, hard-breaks long words, caps + ellipsizes", () => {
  assert.deepEqual(wrapText("one two three", 7), ["one two", "three"]);
  const long = wrapText("supercalifragilistic", 5);
  assert.ok(long.every((l) => l.length <= 5));
  const capped = wrapText("a b c d e f g h", 1, 2);
  assert.equal(capped.length, 2);
  assert.ok(capped[1].endsWith("…"));
});

test("deriveTitle takes the first sentence and defaults when empty", () => {
  assert.equal(deriveTitle("A headline. More text."), "A headline");
  assert.equal(deriveTitle(""), "Illustration");
  assert.equal(deriveTitle("x".repeat(200)).endsWith("…"), true);
});

test("buildCardSvg is deterministic, well-formed, escaped, and sized", () => {
  const a = buildCardSvg({ brief: "Draw a <rocket>", anchor: "the & pad" });
  const b = buildCardSvg({ brief: "Draw a <rocket>", anchor: "the & pad" });
  assert.equal(a, b, "same input → byte-identical output");
  assert.ok(a.startsWith("<svg"));
  assert.ok(a.includes(`width="${CARD.width}"`));
  assert.ok(a.includes("ANCHORED SPAN"), "anchor present → quote block rendered");
  assert.ok(!a.includes("<rocket>"), "raw brief markup must be escaped");
  assert.ok(a.includes("&lt;rocket&gt;"));
});

test("buildCardSvg renders the ContentRemixer brand palette (ISI-8369)", () => {
  const svg = buildCardSvg({ brief: "Draw a rocket", anchor: "the launch pad" });
  // Dark brand ground + signature violet→magenta→orange accent bar.
  assert.ok(svg.includes('stop-color="#1A1235"'), "brand dark ground");
  assert.ok(svg.includes('stop-color="#7C3AED"'), "brand violet in the accent gradient");
  assert.ok(svg.includes('stop-color="#EC4899"'), "brand magenta in the accent gradient");
  assert.ok(svg.includes('stop-color="#F97316"'), "brand orange in the accent gradient");
  assert.ok(svg.includes('fill="url(#accent)"'), "accent bar carries the brand gradient");
  // Kicker and type are on the brand palette, not the old indigo theme.
  assert.ok(svg.includes('fill="#EC4899"'), "kicker is brand magenta");
  assert.ok(svg.includes('fill="#F5F3FF"'), "title is brand light");
  assert.ok(!svg.includes("#5b7cfa"), "no off-brand indigo accent");
  assert.ok(!svg.includes("#0b0e1a"), "no off-brand indigo ground");
});

test("buildCardSvg omits the anchor block when unanchored", () => {
  const svg = buildCardSvg({ brief: "no anchor here", anchor: "" });
  assert.ok(!svg.includes("ANCHORED SPAN"));
});

test("buildCardSvg keeps body text clear of the anchor box (ISI-8166)", () => {
  // The collision path: a 3-line title + long brief + an anchor. The anchor box
  // (top H-190) is painted AFTER the body text, so any body baseline at or below
  // H-190 gets obscured. The self-balancing body fit must prevent that for any
  // brief length. This brief has no early period, so deriveTitle yields a long
  // (→3-line) title that shrinks the body budget hardest.
  const brief =
    "Design an ambitious wide-format launch illustration for the platform " +
    "that explains the entire ingestion pipeline end to end with many " +
    "descriptive clauses so the body wraps to several lines well beyond the " +
    "vertical budget that remains above the anchored quote box at the bottom.";
  const svg = buildCardSvg({ brief, anchor: "the launch pad and the ingestion funnel downstream" });

  // Isolate the body <text> node (fill #C9BEE8) and read its tspan baselines.
  const body = svg.match(/<text[^>]*fill="#C9BEE8"[^>]*>([\s\S]*?)<\/text>/);
  assert.ok(body, "body text node present");
  const baselines = [...body[1].matchAll(/y="(\d+)"/g)].map((m) => Number(m[1]));
  assert.ok(baselines.length > 0, "body must render at least one line");
  const anchorTop = CARD.height - 190;
  assert.ok(
    Math.max(...baselines) < anchorTop,
    `last body baseline ${Math.max(...baselines)} must sit above anchor box top ${anchorTop}`,
  );
});

test("buildCardSvg flips the kicker to REVISION on a rework round (ISI-8232)", () => {
  const base = buildCardSvg({ brief: "Draw a rocket", anchor: "" });
  assert.ok(base.includes(">ILLUSTRATION<"), "round-0 card carries the plain kicker");
  assert.ok(!base.includes("REVISION"));
  const rework = buildCardSvg({ brief: "Draw a rocket", anchor: "", revision: true });
  assert.ok(rework.includes("ILLUSTRATION · REVISION"), "rework card flags itself a revision");
  assert.notEqual(base, rework, "a rework card is visibly distinct from round-0");
});

test("renderSize bounds width to RENDER_MAX_WIDTH and preserves aspect ratio (ISI-8177)", () => {
  const r = renderSize(CARD);
  assert.ok(r.width <= RENDER_MAX_WIDTH, "render width must not exceed the cap");
  assert.equal(r.width, RENDER_MAX_WIDTH, "the 1200-wide card scales down to the cap");
  // aspect ratio preserved (within integer rounding)
  const ar = CARD.width / CARD.height;
  assert.ok(Math.abs(r.width / r.height - ar) < 0.01, "aspect ratio preserved");
  // a card already under the bound renders 1:1 (never upscaled)
  assert.deepEqual(renderSize({ width: 400, height: 210 }), { width: 400, height: 210 });
});

test("pngToDataUrl encodes bytes and fails closed on empty/oversized", () => {
  const url = pngToDataUrl(Buffer.from([0x89, 0x50, 0x4e, 0x47]));
  assert.ok(url.startsWith("data:image/png;base64,"));
  assert.throws(() => pngToDataUrl(Buffer.alloc(0)), /empty PNG/);
  assert.throws(() => pngToDataUrl(Buffer.alloc(MAX_DATA_URL_BYTES)), /exceeds cap/);
});

test("reportResult posts {assetUrl} and throws on non-2xx", async () => {
  let seen;
  const ok = await reportResult(
    { endpoint: "http://cp/v1/actors/act_1/result", token: "t", assetUrl: "data:image/png;base64,AAA" },
    async (url, opts) => {
      seen = { url, opts };
      return { ok: true, status: 200, text: async () => "" };
    },
  );
  assert.equal(ok, 200);
  assert.equal(seen.url, "http://cp/v1/actors/act_1/result");
  assert.equal(seen.opts.headers.Authorization, "Bearer t");
  assert.deepEqual(JSON.parse(seen.opts.body), { assetUrl: "data:image/png;base64,AAA" });

  await assert.rejects(
    reportResult({ endpoint: "http://cp", token: "t", assetUrl: "u" }, async () => ({
      ok: false,
      status: 401,
      text: async () => "nope",
    })),
    /report 401/,
  );
});

test("reportResult fails closed on a missing endpoint or empty assetUrl", async () => {
  await assert.rejects(reportResult({ endpoint: "", assetUrl: "u" }), /no SUBSTRATE_RESULT_ENDPOINT/);
  await assert.rejects(reportResult({ endpoint: "http://cp", assetUrl: "" }), /empty assetUrl/);
});

test("publishAsset rejects an unknown sink", async () => {
  await assert.rejects(publishAsset(Buffer.from([1]), { sink: "s3" }), /unknown ASSET_SINK/);
});

test("resolveConfig maps the actor env and falls back ASSET_REPO→WORKORDER_REPO", () => {
  const cfg = resolveConfig({
    ACTOR_ID: "act_9",
    ACTOR_SKILL: "graphic",
    WORKORDER_NOTES: "brief",
    SUBSTRATE_RESULT_ENDPOINT: "http://cp/v1/actors/act_9/result",
    SUBSTRATE_RESULT_TOKEN: "tok",
    WORKORDER_REPO: "org/content",
  });
  assert.equal(cfg.actorId, "act_9");
  assert.equal(cfg.endpoint, "http://cp/v1/actors/act_9/result");
  assert.equal(cfg.token, "tok");
  assert.equal(cfg.repo, "org/content");
  assert.equal(cfg.sink, "data");
});

test("run: happy path generates → rasterizes → publishes → reports exactly once", async () => {
  const calls = [];
  const res = await run(
    { actorId: "act_1", notes: "Draw a rocket\n\nAnchored span: the pad", sink: "data", endpoint: "http://cp", token: "t" },
    {
      rasterize: async (svg, size) => {
        calls.push("rasterize");
        assert.ok(svg.startsWith("<svg"));
        assert.equal(size.width, CARD.width);
        return Buffer.from([0x89, 0x50, 0x4e, 0x47, 1, 2, 3]);
      },
      publish: async (png, cfg) => {
        calls.push("publish");
        assert.ok(png.length > 0);
        assert.equal(cfg.assetPath, "assets/graphic/act_1.png");
        return "data:image/png;base64,AAAA";
      },
      report: async ({ assetUrl, endpoint }) => {
        calls.push("report");
        assert.equal(assetUrl, "data:image/png;base64,AAAA");
        assert.equal(endpoint, "http://cp");
        return 200;
      },
      log: () => {},
    },
  );
  assert.deepEqual(calls, ["rasterize", "publish", "report"]);
  assert.equal(res.status, 200);
});

test("run: a rework round folds the critique into the card and flags it a revision (ISI-8232)", async () => {
  let rendered;
  const res = await run(
    {
      actorId: "act_2",
      notes: "Draw a rocket\n\nAnchored span: the pad\n\nRevision feedback:\nMake it blue",
      sink: "data",
      endpoint: "http://cp",
      token: "t",
    },
    {
      rasterize: async (svg) => {
        rendered = svg;
        return Buffer.from([0x89, 0x50, 0x4e, 0x47, 1]);
      },
      publish: async () => "data:image/png;base64,AAAA",
      report: async () => 200,
      log: () => {},
    },
  );
  assert.equal(res.status, 200);
  assert.ok(rendered.includes("ILLUSTRATION · REVISION"), "the regenerated card flags the rework");
  assert.ok(rendered.includes("Requested changes:"), "the critique is folded into the brief body");
  assert.ok(rendered.includes("Make it blue"), "the reviewer feedback reaches the card");
  assert.ok(rendered.includes("ANCHORED SPAN"), "the original anchor still renders alongside the critique");
});

test("run: model-backed when MEDIA_IMAGE_MODEL + LITELLM_ENDPOINT set, card otherwise (ISI-8298)", async () => {
  const DIAGRAM = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1200 630"><rect width="1200" height="630"/><line x1="0" y1="0" x2="1" y2="1"/></svg>`;
  // credential configured → generator stage is called, card builder is NOT.
  let generated = false;
  let rasterized;
  await run(
    {
      actorId: "a",
      notes: "Diagram the API",
      sink: "data",
      endpoint: "http://cp",
      imageModel: "gpt-img",
      llmEndpoint: "http://litellm:4000",
    },
    {
      generate: async (cfg, { brief }) => {
        generated = true;
        assert.equal(cfg.imageModel, "gpt-img");
        assert.ok(brief.includes("Diagram the API"));
        return DIAGRAM;
      },
      rasterize: async (svg) => {
        rasterized = svg;
        return Buffer.from([0x89, 1]);
      },
      publish: async () => "data:image/png;base64,AAAA",
      report: async () => 200,
      log: () => {},
    },
  );
  assert.ok(generated, "model-backed path invoked the generator");
  assert.equal(rasterized, DIAGRAM, "the model SVG is what gets rasterized");

  // no credential → deterministic card (generator never called).
  let generatedNoCred = false;
  let cardSvg;
  await run(
    { actorId: "a", notes: "Just a brief", sink: "data", endpoint: "http://cp" },
    {
      generate: async () => {
        generatedNoCred = true;
        return "unused";
      },
      rasterize: async (svg) => {
        cardSvg = svg;
        return Buffer.from([0x89, 1]);
      },
      publish: async () => "u",
      report: async () => 200,
      log: () => {},
    },
  );
  assert.equal(generatedNoCred, false, "no credential → generator never called");
  assert.ok(cardSvg.includes("ContentRemixer · Graphic Designer"), "fell back to the captioned card");
});

test("run: model-backed generator failure propagates and NEVER reports (fail closed, ISI-8298)", async () => {
  let reported = false;
  await assert.rejects(
    run(
      {
        actorId: "a",
        notes: "Diagram the API",
        endpoint: "http://cp",
        imageModel: "gpt-img",
        llmEndpoint: "http://litellm:4000",
      },
      {
        generate: async () => {
          throw new Error("no structural shapes (fail closed)");
        },
        rasterize: async () => Buffer.from([1]),
        publish: async () => "u",
        report: async () => {
          reported = true;
          return 200;
        },
        log: () => {},
      },
    ),
    /no structural shapes/,
  );
  assert.equal(reported, false, "a failed model generation must not report an asset");
});

test("resolveConfig maps the ISI-8298 model seam env", () => {
  const cfg = resolveConfig({
    MEDIA_IMAGE_MODEL: "gpt-img",
    LITELLM_ENDPOINT: "http://litellm:4000",
    LITELLM_API_KEY: "sk-x",
    MEDIA_IMAGE_TIMEOUT_MS: "30000",
  });
  assert.equal(cfg.imageModel, "gpt-img");
  assert.equal(cfg.llmEndpoint, "http://litellm:4000");
  assert.equal(cfg.llmKey, "sk-x");
  assert.equal(cfg.llmTimeoutMs, 30000);
});

test("run: fails closed on empty brief and NEVER reports", async () => {
  let reported = false;
  await assert.rejects(
    run(
      { actorId: "a", notes: "", endpoint: "http://cp" },
      { rasterize: async () => Buffer.from([1]), publish: async () => "u", report: async () => { reported = true; return 200; }, log: () => {} },
    ),
    /no brief/,
  );
  assert.equal(reported, false, "a failed generation must not report an asset");
});

test("run: a rasterize failure propagates and NEVER reports (fail closed)", async () => {
  let reported = false;
  await assert.rejects(
    run(
      { actorId: "a", notes: "brief", endpoint: "http://cp" },
      {
        rasterize: async () => { throw new Error("chromium boom"); },
        publish: async () => "u",
        report: async () => { reported = true; return 200; },
        log: () => {},
      },
    ),
    /chromium boom/,
  );
  assert.equal(reported, false);
});
