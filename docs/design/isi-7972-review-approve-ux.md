# ISI-7972 — C4: Content review & approve UX

Part 2 / C4 (parent ISI-7887). The `/content` detail view where a human reviews
a draft, clears its scrub findings, and approves — approval opens C3's PR. This
is **assembly** of the existing review primitives (ISI-7780 chain) plus one
small backend addition the gate contract left unbuilt.

Blocked-by (both merged): C1 ISI-7968 (ContentDraft model + fields) and C3
ISI-7970 (`POST /v1/content/{id}/publish`, scrub gate).

## What already existed (reused, not rebuilt)

- **Reader + inline comments + anchors** — `markdown.tsx` / `CommentMark`.
- **Peer review + @mention + AgentRequest "request changes" + resolve** —
  `ReviewPanel`, `ReviewThreadList`, the `/v1/agent-requests` flow (ISI-7820/21).
- **Publish terminal action** — `POST /v1/content/{id}/publish` (C3). The scrub
  gate predicate (`app/content.UnresolvedFindings`, `ScrubFinding.Blocks`) and
  the `waived`/`waivedBy` fields already shipped with C1/C3.

## The one backend gap C4 had to close: an interactive waive route

C3 added the gate (publish refuses while any finding is unwaived, 409) and the
`waived`/`waivedBy` fields, but **no interactive way to set them**. The only
writer was the system `Backfill` seam (C2/C3, no session), and the interactive
`PUT /v1/content/{id}` deliberately omits `scrubFindings`. So a draft carrying a
finding could never clear the gate from the UI. C4's acceptance ("each
resolvable/**waivable**"; "Approve disabled until findings are resolved/waived")
requires persistence, so this adds the minimal human counterpart:

`POST /v1/content/{id}/findings/waive` → `Store.WaiveFinding`

- §6.3-gated against the draft owner; audited under the caller (verb `waive`),
  with `WaivedBy` stamped from the session (§6.4 attribution) — unlike
  `Backfill`, which stamps the system actor.
- Addresses one finding by **index + a rule guard** so a concurrent C2 re-scrub
  that reorders the slice can't waive the wrong finding (400 on mismatch).
- Idempotent: re-waiving keeps the first waiver's name.
- **Resolution** (the finding dropping out entirely) stays C2's re-scrub of a
  fixed body; waive is the explicit keep-but-accept decision.

## Frontend (Architect owns)

`booth/web/src/pages/content/`:

- **Source badge** — Recycled vs Manual in the header (`content.source`; empty =
  manual, back-compat).
- **`ScrubFindingsPanel`** — renders `scrubFindings[]` as review annotations
  (severity + rule + message + quote), each with a **Waive** action and a
  "waived by X" label once accepted. Anchored findings also highlight in the
  reader (`CommentMark` gains a `warn`-tinted `tone="finding"`); clicking either
  focuses the other.
- **Publish section** — "Approve & open PR" wired to `contentApi.publish`.
  Disabled, **with the reason shown**, until: a target is set, status is
  in_review/approved, and no unwaived findings remain (mirrors the server gate).
  On success shows the PR link; `published` is terminal (the status Select drops
  out, badge shows Published).

## Scope / ponytail notes

- Peer-review verdicts (ReviewPanel) still drive draft→in_review→approved; the
  terminal **publish** is the C3 action and the one the acceptance gate names.
- No per-reviewer verdict store yet (pre-existing ponytail from M5); unchanged.
- Findings are empty until C2 (ISI-7969, in review) lands and populates them —
  C4 depends only on the merged C1 contract, not on C2.
