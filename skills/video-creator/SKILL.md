---
name: video-creator
description: Turn a text brief into a video edit manifest (EDL) - no footage required. Pick the platform preset, write the title/caption/sting copy, pace the scenes, and apply the brand palette so the video-designer runtime can assemble a captioned, branded mp4 from generated cards. Use when an agent must author a short explainer/promo video from a brief alone.
---
# Video creator skill

Turn a plain-language **brief** into an **edit manifest (EDL)** - the data object
the `video-designer` runtime (`tools/video-designer/assemble.mjs`) renders into a
finished, captioned, brand-titled mp4 in one ffmpeg pass. This is the
brief→manifest authoring contract: you are the editor writing the cut, not a
video renderer. The no-footage shape builds the video from **generated brand
cards** (`color` sources with `drawtext`) instead of demo clips - see the
supported-kinds note below for exactly which cards today's runtime renders.

`video-creator` authors the EDL; `video-designer` consumes it. Lean on
`visual-design` for the brand palette and the "one message per frame" discipline.

## Input: the brief

A brief is prose (the work-order notes): a topic, the 2-5 points to land, the
target platform, the tone, and a call to action. Your job is to compress it into
a tight script and map that script onto the manifest schema below. Keep it short -
a short-form explainer is 20-45s, not a webinar.

## Output: the edit manifest (EDL)

Author a plain data object (`.json` or a `.mjs` default export) in the **exact
schema `video-designer` consumes** - see `skills/video-designer/SKILL.md` and
`tools/video-designer/examples/`:

```
{ title, slug, platform,                        // platform -> encode preset
  segments: [                                    // ordered
    { kind: "sting-intro", text, duration },     // generated violet brand card (no file)
    { kind: "scene",       text, duration },     // generated content card - WS-3 (see below)
    { kind: "sting-outro", text, duration } ],   // generated orange CTA card (no file)
  titleCard:  { text, start, end },              // violet title overlay
  lowerThird: { text, start, end },              // magenta attribution / tagline
  captions:   { file, mode: "burn"|"sidecar" },  // authored from the script
  audio:      { music, voiceover, duck } }        // optional; omit = silent
```

**Supported segment kinds (base `assemble.mjs` today):** `sting-intro` (generated
violet card), `sting-outro` (generated orange card), and `clip` (a real footage
file, trimmed by `in`/`out`). A **non-sting segment with no `file` is rejected**
(`assemble.mjs` throws). So on today's runtime a no-footage cut is bounded to an
intro/outro sting pair plus the title and lower-third overlays - **there is no
mid-roll generated content card yet.**

**The no-footage workhorse - `scene` content cards - is a WS-3 runtime addition
(ISI-8363).** The brief→manifest generator must extend `assemble.mjs` with a
generated mid-roll content card (`{ kind: "scene", text, duration }` - a `color`
source + `drawtext`, normalized exactly like the stings) so an explainer can land
its points without footage. Author the EDL toward that target shape, but do NOT
emit `scene` (or a bare `sting`) against the base runtime - it will throw until
ISI-8363 lands the kind. A segment *with* a `file` is the `video-designer`
demo-assembly path, not this one.

## Authoring decisions (the brief → EDL mapping)

1. **Pick the platform preset** - map the persona's `contentFormatTargets`
   (ISI-7370) to one `platform`; the preset sets canvas, fps, and the duration
   ceiling. Honor the ceiling (a Short caps at 3 min; aim far shorter).

   | brief intent / target        | `platform`       | canvas     |
   |------------------------------|------------------|------------|
   | landscape explainer (default)| `youtube-video`  | 1920x1080  |
   | vertical / reel / short      | `youtube-short`  | 1080x1920  |
   | square feed post             | `linkedin-post`  | 1080x1080  |

2. **Pace the scenes** - one idea per scene. Give a text card enough time to be
   read at ~2.5 words/sec plus ~1s to land (a 6-word line ~= 3.5s; floor 2s).
   Intro sting ~1.5s, outro/CTA ~2s. The sum is the runtime; keep it under the
   preset ceiling and tight for the platform.

3. **Write the copy** - headline-style, not paragraphs. Title card = the promise;
   each scene card = one point in <=8 words; lower-third = attribution or a
   persistent tagline; outro sting = the single CTA. Brand voice; no secrets,
   real emails, customer names, or internal hostnames on screen (scrub rule).

4. **Apply the brand palette** - the runtime colors the stings and titles for you
   (intro/title violet `#7C3AED`, lower-third magenta `#EC4899`, outro/CTA orange
   `#F97316`, on dark `#1A1235`); author copy to that palette. One message per
   frame (`visual-design`).

5. **Author captions from the script** - every spoken/!on-screen line becomes a
   caption cue (a11y, silent-autoplay). Time the cues to the scene boundaries you
   paced in step 2; `video-designer` re-times them for the intro pre-roll and
   always ships a sidecar even when `mode:"burn"`.

6. **Decide audio (optional)** - omit `audio` for a silent captioned cut (valid
   and common for feed autoplay). For VO, write the narration script = the
   caption text; synthesize with elevenlabs (music with acestep) - this skill
   consumes those files, it does not generate them. The runtime ducks and
   masters to -14 LUFS.

## Deliverable boundary

`video-creator` emits the **manifest** (and the caption + optional VO script).
`video-designer` produces the mp4/poster/sidecar/meta.yaml into
`content/videos/YYYY/<slug>/` and flushes before suspend (ADR-4). Do not
re-implement the ffmpeg pipeline here.

## Review gate

Loop in brand/DevRel review (CMO) on **titles and voice** before merge - the
palette is runtime-applied, but wording, the CTA, and the synthetic voice are
editorial.

## Checklist
- [ ] Brief compressed to a tight script: one idea per scene, <=8 words/line
- [ ] `platform` matches the persona's `contentFormatTargets`; under the ceiling
- [ ] Segments ordered: intro sting -> scene card(s) -> outro/CTA sting
- [ ] No-footage scenes use `scene` cards (no `file`) - gated on ISI-8363; do not
      emit against the base runtime, which supports only sting-intro/outro + clip
- [ ] Scene durations paced for readability (~2.5 w/s + 1s; floor 2s)
- [ ] Title/lower-third/outro use the brand palette (violet / magenta / orange)
- [ ] Captions authored from the script; cues aligned to scene boundaries
- [ ] Audio omitted (silent) OR VO/music files supplied; never a stray key
- [ ] On-screen scrub: no secrets, real emails, customer names, or hostnames
- [ ] Manifest validates against the `video-designer` schema (no invented keys)
- [ ] Brand/DevRel (CMO) signed off on titles + CTA + voice
