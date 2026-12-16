---
name: graphic
description: Turn a text brief into a single brand illustration card - a title/subtitle SVG on the brand palette, rasterized to a lightweight PNG and published to a browser-fetchable URL. Use when a media actor must fulfill an illustration request from a brief alone.
---
# Graphic skill

Turn a plain-language **brief** into **one brand illustration asset**: a
title/subtitle card on the brand palette, synthesized as SVG, rasterized to a
lightweight PNG, and published to a durable URL the booth can render inline. The
runtime (`tools/graphic-designer/generate.mjs`) does this deterministically in
one pass - this skill is the authoring contract and the quality bar. Lean on
`visual-design` for the palette and the "one message per image" discipline.

## Input: the brief

The brief rides in the work-order notes: the subject, the one line to land, and
(on a rework run) the owner's requested changes. On rework the critique is folded
INTO the brief so the regenerated card reflects the feedback - it is a revision,
not a verbatim re-draw of round 0.

## Output: one illustration card

- **One message per image** - a headline + a short subtitle, not a paragraph.
  Title <= ~8 words; subtitle a single supporting line. Prose stays in the
  article (accessibility + translation); text in the image is for labels only.
- **Brand palette** - violet `#7C3AED`, magenta `#EC4899`, orange `#F97316` on
  dark `#1A1235`; the card carries the `ContentRemixer · Graphic Designer`
  footer mark. The palette is enforced by the runtime; author to it.
- **Lightweight** - rendered at `RENDER_MAX_WIDTH` (800px) and capped at 512 KiB
  PNG (the ISI-8177 cap); a card that would exceed it fails closed rather than
  shipping an oversized asset. WebP/PNG, never a data-URL blob over the cap.
- **Accessible** - the request's alt text describes function, not appearance
  ("Collector pipeline dropping PII before export").

## Pipeline (one deterministic pass - fail closed)
1. **Generate** - a deterministic SVG card from the brief (+ anchor, + any rework
   critique). No model is required; when `MEDIA_IMAGE_MODEL` is wired the skill
   can author the SVG via the model instead, same card contract.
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
Loop in brand/DevRel review (CMO) on wording before merge - the palette is
enforced here, but the copy is editorial.

## Checklist
- [ ] One message: headline (<= ~8 words) + one subtitle line
- [ ] Brand palette respected; footer mark present
- [ ] Rendered <= 800px, PNG <= 512 KiB (fail closed over the cap)
- [ ] Alt text written (function, not appearance)
- [ ] Rework critique folded into the brief (revision, not re-draw)
- [ ] Scrub rules applied: no secrets, emails, customer names, or hostnames
- [ ] Asset published to a durable URL and reported before exit 0
