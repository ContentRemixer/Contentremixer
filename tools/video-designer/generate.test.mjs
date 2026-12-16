// Unit tests for the video-designer `generate` skill (ISI-8363 / WS-3). Run:
//   node --test
//
// These assert the CONTRACT with no ffmpeg and no network: the brief→manifest
// synthesis (Shape (i): generated stings + title card + lower-third, no source
// footage), the caps, and the fail-closed report-then-exit lifecycle driven
// through injectable deps.

import assert from "node:assert/strict";
import { test } from "node:test";

import {
  parseBrief,
  synthesizeManifest,
  deriveTitle,
  deriveSubtitle,
  resolvePlatform,
  slugify,
  INTRO_SEC,
  OUTRO_SEC,
  MAX_PIXELS,
} from "./lib/manifest.mjs";
import { mp4ToDataUrl, reportResult, MAX_VIDEO_BYTES } from "./lib/publish.mjs";
import { run } from "./generate.mjs";

// --- brief parsing ----------------------------------------------------------

test("parseBrief splits brief / anchor / feedback in the fulfiller's order", () => {
  const notes = "Make a teaser\n\nAnchored span: the quoted line\n\nRevision feedback:\npunchier intro";
  assert.deepEqual(parseBrief(notes), {
    brief: "Make a teaser",
    anchor: "the quoted line",
    feedback: "punchier intro",
  });
});

test("parseBrief: bare brief, no separators", () => {
  assert.deepEqual(parseBrief("just a brief"), { brief: "just a brief", anchor: "", feedback: "" });
});

test("parseBrief: blank/undefined => all empty (caller fails closed)", () => {
  assert.deepEqual(parseBrief(""), { brief: "", anchor: "", feedback: "" });
  assert.deepEqual(parseBrief(undefined), { brief: "", anchor: "", feedback: "" });
});

// --- pure helpers -----------------------------------------------------------

test("deriveTitle takes the first line/sentence and caps length", () => {
  assert.equal(deriveTitle("Hello there. Second sentence"), "Hello there");
  assert.equal(deriveTitle(""), "ContentRemixer");
  assert.ok(deriveTitle("x".repeat(100)).endsWith("…"));
});

test("deriveSubtitle prefers the anchor, else a brand/revision kicker", () => {
  assert.equal(deriveSubtitle("pinned text", false), "pinned text");
  assert.equal(deriveSubtitle("", false), "ContentRemixer");
  assert.equal(deriveSubtitle("", true), "ContentRemixer · Revision");
});

test("slugify is path-safe and falls back when empty", () => {
  assert.equal(slugify("Hello, World!"), "hello-world");
  assert.equal(slugify("***"), "video");
});

test("resolvePlatform maps a known format, else falls back to youtube-video", () => {
  assert.equal(resolvePlatform("youtube-short").name, "youtube-short");
  assert.equal(resolvePlatform("").name, "youtube-video");
  assert.equal(resolvePlatform("mp4-nonsense").name, "youtube-video"); // safe fallback, no throw
});

// --- manifest synthesis -----------------------------------------------------

test("synthesizeManifest builds a Shape (i) manifest: stings + title + lower-third, no files", () => {
  const { manifest, durationSec, preset, revision } = synthesizeManifest({
    brief: "Launch recap. The second sentence.",
    anchor: "key quote",
    outputFormat: "youtube-video",
  });

  assert.equal(preset.name, "youtube-video");
  assert.equal(revision, false);
  assert.equal(durationSec, INTRO_SEC + OUTRO_SEC);

  // Exactly two generated stings, neither with a source `file` (no footage).
  assert.equal(manifest.segments.length, 2);
  assert.equal(manifest.segments[0].kind, "sting-intro");
  assert.equal(manifest.segments[1].kind, "sting-outro");
  for (const seg of manifest.segments) assert.equal(seg.file, undefined);

  // Title card + lower-third are present and gated to the intro window.
  assert.equal(manifest.titleCard.text, "Launch recap");
  assert.equal(manifest.lowerThird.text, "key quote");
  assert.ok(manifest.titleCard.end <= INTRO_SEC);
  assert.ok(manifest.lowerThird.end <= INTRO_SEC);
  assert.ok(manifest.slug.length > 0);
});

test("synthesizeManifest folds rework feedback into the title source + flags revision", () => {
  const { manifest, revision } = synthesizeManifest({
    brief: "Original teaser",
    feedback: "make it bolder",
  });
  assert.equal(revision, true);
  // Title still derives from the (first line of the) brief; the critique rides
  // in the effective brief so a future generative backend regenerates against it.
  assert.equal(manifest.titleCard.text, "Original teaser");
  assert.equal(manifest.lowerThird.text, "ContentRemixer · Revision");
});

test("synthesizeManifest respects the platform's duration cap", () => {
  // Every preset's maxSec (>=180) comfortably exceeds the 3.5s sting timeline.
  const { durationSec, preset } = synthesizeManifest({ brief: "x", outputFormat: "youtube-short" });
  assert.ok(preset.maxSec === null || durationSec <= preset.maxSec);
  assert.ok(preset.width * preset.height <= MAX_PIXELS);
});

test("synthesizeManifest fails closed on an empty brief", () => {
  assert.throws(() => synthesizeManifest({ brief: "" }), /brief is empty/);
  assert.throws(() => synthesizeManifest({ brief: "   " }), /brief is empty/);
});

// --- publish helpers (fail-closed) ------------------------------------------

test("mp4ToDataUrl encodes bytes and fails closed on empty / oversized", () => {
  assert.ok(mp4ToDataUrl(Buffer.from("tiny")).startsWith("data:video/mp4;base64,"));
  assert.throws(() => mp4ToDataUrl(Buffer.alloc(0)), /empty MP4/);
  assert.throws(() => mp4ToDataUrl(Buffer.alloc(MAX_VIDEO_BYTES + 1)), /exceeds cap/);
});

test("reportResult posts {assetUrl} and fails closed on no endpoint / non-2xx", async () => {
  let seen = null;
  const okFetch = async (url, opts) => {
    seen = { url, body: JSON.parse(opts.body) };
    return { ok: true, status: 202 };
  };
  assert.equal(await reportResult({ endpoint: "http://x/r", assetUrl: "u" }, okFetch), 202);
  assert.deepEqual(seen.body, { assetUrl: "u" });

  await assert.rejects(reportResult({ endpoint: "", assetUrl: "u" }, okFetch), /no SUBSTRATE_RESULT_ENDPOINT/);
  const badFetch = async () => ({ ok: false, status: 500, text: async () => "boom" });
  await assert.rejects(reportResult({ endpoint: "http://x/r", assetUrl: "u" }, badFetch), /report 500/);
});

// --- orchestrator lifecycle (injected deps, no ffmpeg/network) --------------

function harness(overrides = {}) {
  const calls = [];
  const deps = {
    pipeline: async (cfg) => {
      calls.push(["pipeline", cfg.slug, cfg.platform]);
      return { mp4: `${cfg.workDir}/content/video.mp4` };
    },
    mkdtemp: async () => "/tmp/video-gen-test",
    readFile: async () => Buffer.from("FAKE-MP4-BYTES"),
    publish: async (buf, cfg) => {
      calls.push(["publish", cfg.assetPath, buf.length]);
      return "data:video/mp4;base64,AAAA";
    },
    report: async ({ assetUrl }) => {
      calls.push(["report", assetUrl]);
      return 200;
    },
    log: () => {},
    ...overrides,
  };
  return { calls, deps };
}

const baseCfg = {
  actorId: "actor-1",
  notes: "Weekly recap teaser",
  outputFormat: "youtube-video",
  endpoint: "http://control/v1/actors/actor-1/result",
  token: "t",
  sink: "data",
};

test("run renders → publishes → reports in order and returns the asset url", async () => {
  const { calls, deps } = harness();
  const res = await run(baseCfg, deps);

  assert.equal(res.assetUrl, "data:video/mp4;base64,AAAA");
  assert.equal(res.status, 200);
  assert.equal(res.mp4Bytes, Buffer.from("FAKE-MP4-BYTES").length);

  const order = calls.map((c) => c[0]);
  assert.deepEqual(order, ["pipeline", "publish", "report"]); // report-then-exit, publish first
  assert.equal(calls[1][1], "assets/video/actor-1.mp4"); // asset path keyed on actor
});

test("run fails closed on an empty brief: nothing rendered, nothing reported", async () => {
  const { calls, deps } = harness();
  await assert.rejects(run({ ...baseCfg, notes: "" }, deps), /no brief/);
  assert.equal(calls.length, 0);
});

test("run fails closed on an oversized render: reports NOTHING", async () => {
  const { calls, deps } = harness({
    readFile: async () => Buffer.alloc(MAX_VIDEO_BYTES + 1),
  });
  await assert.rejects(run(baseCfg, deps), /exceeds cap/);
  assert.ok(
    !calls.some((c) => c[0] === "report"),
    "must not report when the rendered MP4 is over the byte cap",
  );
});

test("run fails closed when the renderer yields no MP4", async () => {
  const { calls, deps } = harness({ pipeline: async () => ({}) });
  await assert.rejects(run(baseCfg, deps), /no MP4/);
  assert.ok(!calls.some((c) => c[0] === "report"));
});
