---
name: graphic
description: Turn a text brief into a single brand illustration asset - an SVG (a deterministic title/subtitle card today, a model-authored illustration/diagram when the generative backend is wired) rasterized to a lightweight PNG and published to a browser-fetchable URL. Use when a media actor must fulfill an illustration request from a brief alone.
---
# Graphic skill

Turn a plain-language **brief** into **one brand illustration asset**: an SVG
rasterized to a lightweight PNG and published to a durable URL the booth renders
inline. Two render paths share this contract: **today** the runtime
(`tools/graphic-designer/generate.mjs`) synthesizes a deterministic
**title/subtitle placeholder card** (`lib/card.mjs`) with no model - it proves
the whole brief→emit→report→render path end to end; **when the generative-image
backend is wired** (`MEDIA_IMAGE_MODEL` / S5) the skill authors a richer brand
illustration or technical diagram via the model, same contract. Either way this
skill is the authoring contract and the quality bar. Lean on `visual-design` for
the illustration/diagram taxonomy, the palette, and the "one message per image"
discipline.

## Input: the brief

The brief rides in the work-order notes: the subject, the one line to land, and
(on a rework run) the owner's requested changes. On rework the critique is folded
INTO the brief so the regenerated card reflects the feedback - it is a revision,
not a verbatim re-draw of round 0.

## Output: one illustration asset

- **One message per image** - a headline + a short subtitle (placeholder card),
  or one labeled diagram/illustration (model path), not a paragraph. Title
  <= ~8 words; subtitle a single supporting line. Prose stays in the article
  (accessibility + translation); text in the image is for labels only.
- **Brand palette** - author to violet `#7C3AED`, magenta `#EC4899`, orange
  `#F97316` on dark `#1A1235`; the card carries the `ContentRemixer · Graphic
  Designer` footer mark. NOTE: the current deterministic card (`lib/card.mjs`)
  renders a neutral dark/indigo theme that is NOT yet reconciled to this
  palette - a tracked follow-up (see ISI-8359 review); the palette is the target
  the contract sets, not a runtime guarantee today.
- **Lightweight** - rendered at `RENDER_MAX_WIDTH` (800px) and capped at 512 KiB
  PNG (the ISI-8177 cap); a card that would exceed it fails closed rather than
  shipping an oversized asset. WebP/PNG, never a data-URL blob over the cap.
- **Accessible** - the request's alt text describes function, not appearance
  ("Collector pipeline dropping PII before export").

## Pipeline (one pass - fail closed)
1. **Generate** - an SVG from the brief (+ anchor, + any rework critique). Today
   this is the deterministic placeholder card (no model); when `MEDIA_IMAGE_MODEL`
   is wired the model authors the SVG instead, same output contract.
2. **Rasterize** - SVG -> PNG via sharp/libvips (cairosvg is broken on this host);
   an empty PNG is a failure, not a blank deliverable.
3. **Publish** - to a browser-fetchable URL (git sink to the PR branch, or a
   capped data URL); refuse to report an empty `assetUrl`.
4. **Report** - POST `{assetUrl}` to the substrate result endpoint, and only then
   may the actor exit 0 (AD-1): job success must imply the asset is durable.

## Scrub rules
No tenant IDs, tokens, IPs, real emails, customer names, or internal hostnames in
the card - blur or use a placeholder.

## Review gate
Loop in brand/DevRel review (CMO) on wording and on-brand rendering before merge -
the copy is editorial, and (until the card.mjs palette follow-up lands) the brand
colors are not yet runtime-guaranteed.

## Checklist
- [ ] One message: headline (<= ~8 words) + one subtitle line / one labeled visual
- [ ] Authored to the brand palette; footer mark present (card palette: follow-up)
- [ ] Rendered <= 800px, PNG <= 512 KiB (fail closed over the cap)
- [ ] Alt text written (function, not appearance)
- [ ] Rework critique folded into the brief (revision, not re-draw)
- [ ] Scrub rules applied: no secrets, emails, customer names, or hostnames
- [ ] Asset published to a durable URL and reported before exit 0
