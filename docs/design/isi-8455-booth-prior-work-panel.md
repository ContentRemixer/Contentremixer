# ISI-8455 — Booth "Prior work" panel (WS B4, v1)

Epic [ISI-8444](/ISI/issues/ISI-8444) (Option-B MemKeys agent-memory). Backed by
the B1 read client ([ISI-8449](/ISI/issues/ISI-8449), `app/memkeys`) and the B2
fact model ([ISI-8453](/ISI/issues/ISI-8453)). This is the short UX/PM + solution
spec the issue calls for; it fixes the panel shape and the read contract before
the FE build.

## 1. What it is

A read-only panel on the content detail page that surfaces the MemKeys
work-done history for the draft being viewed: the deliverables produced, the
reviewer feedback that drove rework, and the decisions/publishes taken. It gives
a DevRel (and a reviewer) the "what has already happened to this piece" context
that otherwise only lives scattered across comments, revisions, and agent runs.

It is **augmentation, never the critical path** (contract §5): if MemKeys is
unconfigured or unreachable the panel degrades to a quiet empty state and the
page is otherwise unaffected.

## 2. Scope call — content-scoped, not DevRel-scoped (v1)

The issue title says "prior work for this DevRel". The honest v1 realizable from
what B2 actually records is **this content's history**. Why:

- B2's write points (`writer_draft_delivered`, `media_asset_delivered`,
  `review_request_changes`, `published`) set `entity.project=contentremixer`,
  `entity.run`, `entity.agent`, `entity.pr`, and carry `content_id` in the fact
  **body**. None of them set `Target.Wing`, so there is **no DevRel/wing
  dimension keyed in MemKeys today** — every fact lands under one project.
- The only discriminator for "this piece of work" is `body.content_id`.
- The content detail page is about one content, owned by one DevRel. Its MemKeys
  history is exactly the useful, tenancy-safe slice (the caller is already
  authorized for this content via the existing `GetContent` owner/admin rule).

DevRel-wide aggregation ("every piece this DevRel has worked") is a clean v2: it
needs either a wing fold in the write points' `entity.project` or the
[ISI-8460](/ISI/issues/ISI-8460) generic `entity.labels.content` key, plus an
owner→content-set filter in booth. Deferred, not dropped.

## 3. Read contract

`GET /v1/content/{id}/prior-work` (session-protected; distinct from
`/revisions`, which powers the existing version-history "History" tab).

1. Authorize: `content.GetContent(ctx, sess, id)` — reuses the content
   owner/admin tenancy rule; its error maps to the usual 401/403/404.
2. Fetch: `memkeys.Fetch(Keys{Project: "contentremixer", Limit: 500})` — the
   deterministic keyed read (not semantic Search, which may be feature-disabled).
3. Filter client-side to facts whose `body.content_id == id`.
   - `ponytail:` O(n) body scan over the project's current facts, bounded by the
     fetch Limit. The keyed read lands when ISI-8460 moves `content_id` into
     `entity.labels` and the fetch can filter server-side.
4. Map each fact to a panel item and return newest-first.

Response (`PriorWorkResponse`):

```json
{
  "available": true,
  "items": [
    {
      "id": "…", "type": "outcome", "kind": "deliverable",
      "event": "writer_draft_delivered", "summary": "…", "text": "…",
      "agent": "…", "detail": { "status": "…", "assetUrl": "…" },
      "eventTime": "2026-12-20T…Z"
    }
  ]
}
```

- `available:false` + empty `items` when MemKeys is unconfigured (no `MEMKEYS_*`
  env) or the fetch errors — the panel shows "history unavailable", never a 5xx.
- `kind` is the conceptual label derived from the canonical `type`:
  `outcome→deliverable`, `decision→decision`, `observation→feedback`.

## 4. Panel shape (FE)

A new **"Prior work"** tab in the existing content detail right-rail `Tabs`
(alongside Comments / Review / Art / History). On open it fetches the endpoint
once (lazy — no polling; this is historical data). Each item renders as a row:

- a kind chip (deliverable / feedback / decision) with a tone,
- the one-line `summary` and a relative `eventTime`,
- `agent` when present,
- `text` (collapsed; reviewer feedback / draft prose) behind a "show more",
- a thin `detail` key/value footer when present (model, status, asset url).

Empty / unavailable / error states are explicit and quiet. Read-only — no
actions, no mutation.

## 5. Out of scope (v1)

- DevRel-wide / cross-content aggregation (see §2).
- Semantic search over history (Fetch only).
- Live updates / polling.
- Redaction of free-text bodies — owned by WS B6 ([ISI-8456](/ISI/issues/ISI-8456))
  via the `Recorder.BodyFilter` write-side seam; the panel renders whatever is
  stored.
