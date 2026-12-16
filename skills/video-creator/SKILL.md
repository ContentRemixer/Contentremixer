---
name: video-creator
description: Turn a text brief into a video edit manifest (EDL) - no footage required. Pick the platform preset, write the title/caption/sting copy, pace the scenes, and apply the brand palette so the video-designer runtime can assemble a captioned, branded mp4 from generated cards. Use when an agent must author a short explainer/promo video from a brief alone.
---
# Video creator skill

Turn a plain-language **brief** into an **edit manifest (EDL)** - the data object
the `video-designer` runtime (`tools/video-designer/assemble.mjs`) renders into a
finished, captioned, brand-titled mp4 in one ffmpeg pass. This is the
brief→manifest authoring contract: you are the editor writing the cut, not a
video renderer. No demo footage is required - the no-footage shape builds the
whole video from **generated brand cards** (sting/title/scene cards are `color`
sources with `drawtext`), so a text brief alone produces a publishable video.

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
  segments: [                                    // ordered scenes; NO `file` = generated card
    { kind: "sting-intro", text, duration },     // violet brand card
    { kind: "sting",       text, duration },     // a generated content scene card
    { kind: "sting-outro", text, duration } ],   // orange CTA card
  titleCard:  { text, start, end },              // violet title overlay
  lowerThird: { text, start, end },              // magenta attribution / tagline
  captions:   { file, mode: "burn"|"sidecar" },  // authored from the script
  audio:      { music, voiceover, duck } }        // optional; omit = silent
```

A segment **without a `file`** is a generated solid brand card - the no-footage
default. (A segment *with* a `file` reuses real footage; that is the
`video-designer` demo-assembly path, not this one.) Do not invent manifest keys
the runtime does not read; if a scene needs a shape the runtime cannot render,
flag it rather than emitting a field `assemble.mjs` will ignore.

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
   each content sting = one point in <=8 words; lower-third = attribution or a
   persistent tagline; outro sting = the single CTA. Brand voice; no secrets,
   real emails, customer names, or internal hostnames on screen (scrub rule).

4. **Apply the brand palette** - the runtime enforces it, but author to it:
   intro/title violet `#7C3AED`, lower-third magenta `#EC4899`, outro/CTA orange
   `#F97316`, on dark `#1A1235`. One message per frame (`visual-design`).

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
palette is enforced, but wording, the CTA, and the synthetic voice are editorial.

## Checklist
- [ ] Brief compressed to a tight script: one idea per scene, <=8 words/line
- [ ] `platform` matches the persona's `contentFormatTargets`; under the ceiling
- [ ] Segments ordered: intro sting -> content sting(s) -> outro/CTA sting
- [ ] Every content segment has NO `file` (generated card) - no footage assumed
- [ ] Scene durations paced for readability (~2.5 w/s + 1s; floor 2s)
- [ ] Title/lower-third/outro use the brand palette (violet / magenta / orange)
- [ ] Captions authored from the script; cues aligned to scene boundaries
- [ ] Audio omitted (silent) OR VO/music files supplied; never a stray key
- [ ] On-screen scrub: no secrets, real emails, customer names, or hostnames
- [ ] Manifest validates against the `video-designer` schema (no invented keys)
- [ ] Brand/DevRel (CMO) signed off on titles + CTA + voice
