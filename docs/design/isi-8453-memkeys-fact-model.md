# ISI-8453 — MemKeys fact model + write points (WS B2)

- **Epic:** ISI-8444 (MemKeys agent-memory in contentremixer, Option B)
- **Client:** ISI-8449 (B1 Go client), **Contract:** `docs/design/isi-8445-memkeys-networked-api-contract.md` (B0)
- **Author:** Architect (Winston) · **Date:** 2026-12-20

This finalizes the §2.5 "B2 finalizes" mapping in the B0 contract: the typed
contentremixer fact model (`app/memkeys/facts.go`) and the pipeline transitions
that write facts best-effort.

## 1. Package location

B1 shipped the client under `app/internal/memkeys`. B2 **promotes it to the
public `app/memkeys`** package, because two of the four write points live in the
**booth** module (a separate Go module that imports `app` via a replace
directive) and an `internal/` package is not importable across the module
boundary. Promotion is additive — there were no importers of the internal path.

## 2. Conceptual → canonical fact.type mapping

The issue frames three conceptual fact kinds; MemKeys' canonical `fact.type`
vocabulary is a closed set (`docs/architecture.md`): `decision | outcome |
observation | learning | context`. B2 maps the triad onto that vocabulary so the
server never rejects an unknown type, preserving the conceptual distinction and
the specific pipeline event in `fact.subject` + the structured body:

| Conceptual (issue) | canonical `fact.type` | `source.kind` |
|---|---|---|
| **deliverable** | `outcome` | `run_settle` |
| **decision** | `decision` | `run_settle` |
| **feedback** | `observation` | `run_settle` |

`Recorder.Deliverable` / `.Decision` / `.Feedback` are the three entry points.

## 3. Entity keying (fixed keyset; content-key deferral)

The canonical keyset is **fixed** (`project | issue | pr | agent | run | thread
| service | counterpart_agent`). There is **no `content` key**, so the issue's
wished-for `entity.content=Content.ID` cannot be a key in v1 (the same class of
gap as wing/devrel, ISI-8452). B2's resolution, consistent with the ISI-8452
option-(a) stopgap:

- **`Content.ID` is carried in the fact body** (`body.content_id`) — authoritative
  provenance, always, never silently dropped.
- Keyed `entity.*` use only semantically-honest canonical keys:
  - `entity.project` = base `contentremixer`, with a wing **folded into the value
    namespace** (`contentremixer/<wing>`) per the (a) stopgap.
  - `entity.issue` = originating issue (`owner/name#N`) when known (publish path).
  - `entity.run` = per-execution run/request id when known (the AgentRequest id at
    fulfillment / request-changes).
  - `entity.pr` = publishing PR URL when known (publish path).
  - `entity.agent` is advisory only — the server overwrites it from the verified
    principal.
- **Per-content keyed read** ("all facts for content X", the booth history panel,
  contract §2.4) is therefore **not a single keyed read in v1**; it is delivered
  by **ISI-8460** (c2 generic `entity.labels{}`), where `content` becomes a label
  and the panel reads `entity.labels.content=<id>`. Until then a reader scopes by
  `entity.issue`/`entity.project`/`entity.run` and filters on `body.content_id`.

## 4. Write points (best-effort, fail-open via the B1 client)

Each is nil-safe (a nil `*Recorder` — no `MEMKEYS_*` env — is a no-op) and
fail-open (a Store error is logged and swallowed; it never fails the run).

| Event const | Transition | Where | Type |
|---|---|---|---|
| `writer_draft_delivered` | agent prose reply delivered | `app/internal/fulfill/consumer.go` (`recordDeliverable`) | deliverable |
| `media_asset_delivered` | design/video asset delivered | same seam (asset URL set) | deliverable |
| `review_request_changes` | owner sends a delivered item back w/ a reason | `booth/internal/content/store.go` (`UpdateIllustrationRequest`) | feedback |
| `published` | draft published (direct-PR or issue-form) | `booth/internal/approve/publish_store.go` (`recordPublish`) | deliverable |

`approved` (a `decision`) is defined in the model as the natural home for the
decision type but is **not yet wired** — the four write points above are the
issue scope; approve is a cheap follow-up if recall wants it.

> **Note on the "writer draft done" seam.** v1 records the writer's *fulfillment*
> prose (an @mention answered on a draft). The *initial* recycle-pipeline draft
> generation/deposit is a richer "draft created" signal and a good future write
> point, but was kept out of scope to bound this change to the dispatch + booth
> seams.

## 5. Retention / redaction (contract decision #3; owned by B6 / ISI-8456)

The board chose to store **full bodies**. The free-text members (reviewer
feedback, prose drafts) carry a privacy caveat. B2 provides the seam:
`Recorder.BodyFilter func(string) string` is applied to every free-text body
before it leaves the process. v1 ships it **nil (identity / full body)**; **B6
plugs its redaction policy in without touching any write point.**

## 6. Service auth / reachability

Each process builds its recorder from `MEMKEYS_*` env (`memkeys.RecorderFromEnv`):
`MEMKEYS_BASE_URL`, `MEMKEYS_RUN_TOKEN_SECRET`, `MEMKEYS_COMPANY_ID`,
`MEMKEYS_SUBJECT` (defaults: `operator` / `booth`), `MEMKEYS_PROJECT`. Absent →
nil recorder. The operator subject is read-write; booth writes request-changes +
publish facts (v1 enforces the tenant floor only — the contract §4
read-only-by-convention for booth is a MemKeys follow-up, noted there). The
issuer-secret mirror + egress are WS **B5** (ISI-8448, done) / deploy.
