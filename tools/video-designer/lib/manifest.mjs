// manifest.mjs — pure brief→edit-manifest synthesis for the `video-designer`
// media skill (ISI-8363 / WS-3, parent ISI-8354 Option C).
//
// The Video Creator actor receives a free-text brief (WORKORDER_NOTES) and an
// optional anchored span + rework feedback, exactly like the graphic skill. The
// deliverable is a short, on-brand MP4. This module is the ADAPTER the board
// confirmed (C-1 + Shape (i)): it SYNTHESIZES an edit manifest — generated
// intro/outro stings, a title card, and a lower-third, with NO source footage —
// in the authoring shape assemble.mjs already renders (see its header contract).
// generate.mjs then drives the baked ffmpeg via assemble.mjs/runPipeline.
//
// Everything here is PURE (no fs, no network, no clocks) so generate.test.mjs
// asserts the manifest contract with no ffmpeg. The caps (duration, resolution,
// bytes) are enforced here (duration/resolution) and in generate.mjs (bytes).

import { resolvePreset } from "./presets.mjs";

// --- caps -------------------------------------------------------------------

// Hard ceiling on the synthesized timeline. Shape (i) is a brand title card, not
// a long-form cut, so the generated video is a few seconds; this cap fails a
// manifest closed if a future knob ever pushes the generated duration absurdly
// high, independent of the per-platform preset.maxSec (which also applies).
export const MAX_DURATION_SEC = 60;

// Resolution ceiling (pixels). Every platform preset is <= 1920x1080; this is a
// defensive backstop so a future/misconfigured preset can't drive a 4K render on
// the fail-closed media Job. Rejecting here keeps the actor from OOM/timeout.
export const MAX_PIXELS = 1920 * 1080;

// Generated sting durations (seconds). Short by design — a brand bumper, not
// content. Intro carries the title card + lower-third; outro is the sign-off.
export const INTRO_SEC = 2.0;
export const OUTRO_SEC = 1.5;

// --- brief parsing ----------------------------------------------------------

// parseBrief splits WORKORDER_NOTES back into {brief, anchor, feedback}. The
// separators and their append order are the contract MediaFulfiller.mediaBrief
// writes (app/internal/dispatch/media_fulfiller.go): brief, then
// "\n\nAnchored span: ", then "\n\nRevision feedback:\n". Feedback is strictly
// trailing so it is peeled FIRST, then the anchor. Mirrors the graphic skill's
// parseBrief (tools/graphic-designer/lib/card.mjs) — kept local so this tool
// module stays self-contained (no cross-tool import). Blank notes => all empty
// (the caller fails closed on an empty brief).
export function parseBrief(notes) {
  let raw = String(notes ?? "").trim();
  const fbSep = "\n\nRevision feedback:\n";
  let feedback = "";
  const f = raw.indexOf(fbSep);
  if (f !== -1) {
    feedback = raw.slice(f + fbSep.length).trim();
    raw = raw.slice(0, f).trim();
  }
  const sep = "\n\nAnchored span: ";
  const i = raw.indexOf(sep);
  if (i === -1) return { brief: raw, anchor: "", feedback };
  return { brief: raw.slice(0, i).trim(), anchor: raw.slice(i + sep.length).trim(), feedback };
}

// deriveTitle pulls a short headline from the brief: its first sentence/line,
// capped so it stays a single on-screen title. Empty brief => neutral default.
export function deriveTitle(brief) {
  const first = String(brief ?? "").trim().split(/[\n.]/, 1)[0].trim();
  if (!first) return "ContentRemixer";
  return first.length > 60 ? first.slice(0, 59).trimEnd() + "…" : first;
}

// deriveSubtitle is the lower-third line: the anchored span (what the mention
// was pinned to) when present, else a neutral brand kicker. Capped for one line.
export function deriveSubtitle(anchor, revision) {
  const a = String(anchor ?? "").trim();
  if (a) return a.length > 72 ? a.slice(0, 71).trimEnd() + "…" : a;
  return revision ? "ContentRemixer · Revision" : "ContentRemixer";
}

// slugify derives a DNS/path-safe slug from text for the delivered artifact dir.
// Deterministic; falls back to the given default when the text has no word chars.
export function slugify(text, fallback = "video") {
  const s = String(text ?? "")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 48)
    .replace(/-+$/g, "");
  return s || fallback;
}

// resolvePlatform maps the work-order OUTPUT_FORMAT to a known preset, failing
// SAFE to youtube-video rather than failing the whole render closed when the
// format is absent or not a video preset name. A wrong-but-valid landscape
// render still delivers; a hard throw would strand the request at ErrNoAsset.
export function resolvePlatform(outputFormat) {
  const want = String(outputFormat ?? "").trim();
  if (!want) return resolvePreset("youtube-video");
  try {
    return resolvePreset(want);
  } catch {
    return resolvePreset("youtube-video");
  }
}

// --- synthesis --------------------------------------------------------------

// synthesizeManifest turns the parsed brief into a complete edit manifest +
// metadata. Shape (i): TWO generated stings (no `file` => solid brand cards),
// a title card drawn over the intro, and a lower-third subtitle. On a rework run
// the owner's requested changes are folded into the brief the title derives from
// (so a revision reads distinct), matching the graphic skill's WS2 behaviour.
//
// Returns { manifest, durationSec, preset }. Throws (fail closed) if the brief
// is empty or the synthesized video would exceed a cap.
//
// ponytail: captions are intentionally omitted in v1. assemble.mjs re-times a
// caption file by preRollSec (lib/captions.mjs), which is meaningful only once a
// `clip` (source) segment exists; for a sting-only Shape (i) video there is no
// narration track to caption. Upgrade path: when WS adds a source/VO segment,
// synthesize a VTT timed against the content window and set manifest.captions.
export function synthesizeManifest({ brief, anchor = "", feedback = "", outputFormat, slug } = {}) {
  const base = String(brief ?? "").trim();
  if (!base) throw new Error("video-designer: brief is empty (fail closed)");

  const revision = Boolean(String(feedback ?? "").trim());
  // Fold the critique into the brief the title derives from so a rework run
  // regenerates against it rather than re-drawing the round-0 title verbatim.
  const effectiveBrief = revision ? `${base}\n\nRequested changes: ${feedback}` : base;

  const preset = resolvePlatform(outputFormat);
  if (preset.width * preset.height > MAX_PIXELS) {
    throw new Error(
      `video-designer: preset ${preset.name} ${preset.width}x${preset.height} exceeds cap ${MAX_PIXELS}px (fail closed)`,
    );
  }

  const title = deriveTitle(effectiveBrief);
  const subtitle = deriveSubtitle(anchor, revision);
  const durationSec = INTRO_SEC + OUTRO_SEC;

  const cap = preset.maxSec ? Math.min(MAX_DURATION_SEC, preset.maxSec) : MAX_DURATION_SEC;
  if (durationSec > cap) {
    throw new Error(`video-designer: duration ${durationSec}s exceeds cap ${cap}s (fail closed)`);
  }

  const manifest = {
    title,
    slug: slugify(slug || title),
    platform: preset.name,
    // No `file` on either sting => assemble.mjs renders a solid brand card of
    // the given duration (Shape (i): no source footage). The intro stays TEXT-
    // free so the title card + lower-third drawtext own the intro window.
    segments: [
      { kind: "sting-intro", duration: INTRO_SEC },
      { kind: "sting-outro", text: "ContentRemixer", duration: OUTRO_SEC },
    ],
    // Title card + lower-third are drawtext overlays time-gated to the intro
    // window (a small margin inside [0, INTRO_SEC] so they don't bleed into the
    // outro sting). assemble.mjs draws them over the concatenated timeline.
    titleCard: { text: title, start: 0.2, end: INTRO_SEC - 0.1 },
    lowerThird: { text: subtitle, start: 0.3, end: INTRO_SEC - 0.1 },
  };

  return { manifest, durationSec, preset, revision };
}
