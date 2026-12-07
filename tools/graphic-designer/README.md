# graphic-designer (media-actor `graphic` skill)

The `graphic` skill of the `media` actor template (ISI-8152, parent ISI-8150).
A design-kind review request (`@mention` of the Graphic Designer on a `/content`
draft, routed by `MediaFulfiller`, ISI-8131) runs this skill. It turns the
request's brief + anchored span into an **illustration** and reports a
browser-fetchable URL to the substrate control plane, which the review thread
renders inline as `![illustration](<assetUrl>)`.

## Lifecycle (report-then-exit)

```
WORKORDER_NOTES (brief + anchor)
   → buildCardSvg   (deterministic SVG card)
   → rasterizeSvg   (SVG → PNG via the baked Chromium / Playwright)
   → publishAsset   (durable, no-session-fetchable URL — see "Hosting")
   → reportResult   (POST {assetUrl} to SUBSTRATE_RESULT_ENDPOINT, Bearer token)
   → exit 0         (ONLY after the report returns 2xx)
```

**Fail-closed (AC4):** any failure in generation, rasterization, publish, or
report throws → the process exits non-zero and reports **nothing**. The Job goes
`Failed`, the control plane keeps `Result == nil`, `MediaFulfiller` returns
`ErrNoAsset`, and the design row stays parked — never a bogus asset.

## Generation (walking skeleton)

Until a real generative-image backend is wired (ISI-8150 S5, gated on a model
credential), the skill renders a deterministic brand **captioned card** keyed on
the brief — a legible, on-brand placeholder requiring **no model credentials**.
Same input → byte-identical SVG, which keeps the smoke + unit tests honest.
Confirmed as the acceptable walking-skeleton semantic with the Graphic Designer
agent (ISI-8152 AC6).

## Hosting decision (ISI-8152 AC2)

S1 (ISI-8151) shipped the result endpoint as **URL-only JSON** and did not build
the control-plane blob store the ISI-8150 design doc (AD-2) assumed, so the actor
must report a URL it hosts itself. A review-request order carries **no repo and
no PAT**, so git-flushing "to the content/PR branch à la demo-recorder ADR-4" is
impossible on the primary path.

**Default sink = inline `data:image/png;base64,…` URL** (`ASSET_SINK` unset or
`data`): maximally durable (self-contained, never 404s), zero new infra / repo /
credential, and renders inline in the review thread with **no session** — the one
host that satisfies the no-repo primary path fail-closed. The card is rasterized
at a bounded resolution (`RENDER_MAX_WIDTH` = 800px, ISI-8177) so a rich brief's
PNG stays well under the inline cap; `MAX_DATA_URL_BYTES` (512 KiB) is the
backstop so a genuinely runaway asset still fails closed.

**Optional `ASSET_SINK=git`** commits the PNG to a **public** repo via the GitHub
Contents API (`ASSET_REPO`, `GITHUB_TOKEN`, `ASSET_BRANCH`) and reports the raw
URL — the seam for when an external, linkable asset is preferred.

## Environment

| Var | Source | Use |
|-----|--------|-----|
| `ACTOR_ID` | runtime.go | asset path + correlation |
| `ACTOR_SKILL` | runtime.go | `graphic` (dispatched by the image entrypoint) |
| `WORKORDER_NOTES` | runtime.go | brief + `Anchored span: …` + `Revision feedback: …` (rework, ISI-8232) |
| `SUBSTRATE_RESULT_ENDPOINT` | ISI-8151 | full `/v1/actors/{id}/result` URL to POST |
| `SUBSTRATE_RESULT_TOKEN` | ISI-8151 | shared bearer for the result POST |
| `ASSET_SINK` | operator (opt) | `data` (default) \| `git` |
| `ASSET_REPO` / `ASSET_BRANCH` / `GITHUB_TOKEN` | operator (opt) | `git` sink target |

## Run

```sh
npm ci --omit=dev
node generate.mjs        # reads the actor env
node smoke.mjs           # offline render probe (no publish/report)
node --test              # pure unit tests (no Chromium, no network)
```
