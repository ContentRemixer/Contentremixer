---
issue: ISI-8125
parent: ISI-8048
author: Winston (Architect)
status: accepted
date: 2026-12-03
boardDirective: "we have agent substrate so our solution should manage the orchestration without relying on any third party solution" (local-board, 2026-12-03)
stepsCompleted: [context, options, decision, phasing, delegation]
---

# ISI-8125 — Review-request fulfillment: architecture decision

## Problem

The Google-Docs-style review *capture* is solid (ISI-7820/7821): comments,
review threads, and `AgentRequest`s (illustration + @mention) all persist
correctly. But there is **no fulfillment**. An `AgentRequest` is inserted at
status `requested`, assigned to a persona (default `Graphic Designer`,
`app/content/types.go:128`), and then sits there forever — both #9 draft
requests are stuck in `requested`. The lifecycle `requested → in_progress →
delivered` is only reachable by a manual `PATCH`.

The original design intended a **pull-based work queue**: `GET
/v1/agent-requests?assignee=…` lists a persona's queue
(`booth/internal/content/store.go:768`). Two halves were never built:

1. **No consumer** — nothing reads `requested` rows and does the work.
2. **No waker** — nothing tells the assigned agent a row exists.

## What the assignees actually are

The request assignees are **not** Paperclip company agents. They are in-cluster
**Agent CRDs** with actor runtimes, seeded in `booth/internal/seed/agents.go`:

| `@mention` ref / `AssignedAgent` | Agent CRD | SkillKind | ActorTemplate |
|----------------------------------|-----------|-----------|---------------|
| `Graphic Designer` / `graphic-designer` | `graphic` | `graphic` | **media** |
| `Content Writer` / `content-writer` | `content-writer` | `writer` | content |
| `Code Reviewer` / `code-reviewer` | (review persona) | — | content |

Their runtime is dispatched by the operator through the existing seam
`app/internal/dispatch` (`Dispatcher` → `Strategy` → inline / k8s-Job /
substrate). This is the decisive fact for the mechanism choice.

## Options considered

### Option A — Paperclip-issue dispatch (booth → control plane) — REJECTED

On create, booth calls the Paperclip control-plane API to open an issue
assigned to the persona's Paperclip agent id; the agent wakes on heartbeat,
does the work, `PATCH`es the request, posts the deliverable.

Rejected because the assignees are **in-cluster Agent CRDs, not Paperclip
agents**. Routing through Paperclip would (a) require a persona→Paperclip-agent-id
map that does not exist, (b) provision a Paperclip API token into the booth
deployment — a new secret and a new outward trust boundary from a cluster
service, (c) duplicate the actor runtime that the operator already owns. It
solves a problem we do not have.

> **Board directive (2026-12-03, local-board):** *"we have agent substrate so
> our solution should manage the orchestration without relying on any third
> party solution."* This explicitly rejects Option A and locks Option B: all
> orchestration stays on **our own agent substrate** (the `app/internal/substrate`
> control plane + the content/media actors behind the `app/internal/dispatch`
> seam). No third-party / Paperclip dependency.

### Option B — operator-side fulfillment consumer over the existing dispatch seam — RECOMMENDED

A new operator control loop fulfills the queue using infrastructure the
operator **already has**:

1. **Claim.** The operator already opens the booth Postgres (`CONTENT_DSN`,
   defaults to `PGVECTOR_DSN`; `app/cmd/main.go:211`, ISI-7969). A poll loop
   claims `requested` rows with an atomic
   `UPDATE … SET status='in_progress' WHERE id=$1 AND status='requested'`
   so two reconcile passes never double-dispatch (same UPSERT discipline as
   the recycle webhook de-dup).
2. **Route.** Resolve `AssignedAgent` + `Kind` → the matching Agent CRD
   (`graphic`→media, `writer`/review/generic→content) → run it through the
   `app/internal/dispatch` seam.
3. **Deliver to the thread, not a PR.** The deliverable (image asset URL for
   design; prose for content/review) is posted as an `IsAgent` `ReviewMessage`
   into the request's linked `ThreadID`. The model **already** carries
   `AgentRequest.ThreadID` and `ReviewMessage.IsAgent` for exactly this
   (`app/content/types.go:399,430`). Then flow `in_progress → delivered`.
4. **Failure.** On actor error, return the row to `requested` with a capped
   retry counter; exhausted retries surface in the queue (and the review UI,
   which already reads the queue).

**Why B (lean-architecture lens):** reuses the operator's existing DB access,
Dispatcher seam, actor templates, and thread-callback model; **no new secret,
no new trust boundary, no Paperclip coupling**; one unified path for every
request kind; and it degrades safely (see phasing).

## The real constraint: the dispatch seam is recycle→PR-shaped (not a third-party gap)

The substrate already exists. `SubstrateStrategy` (`app/internal/dispatch/substrate.go`)
spawns the **media actor on our own substrate control plane** and awaits terminal
status — it is the P1 replacement for the stub k8s-Job `MediaStrategy`
(`media.go:25`, which fails closed). So illustration is **not** blocked on a
third party and not fundamentally blocked on "no image-gen" — it routes through
our substrate media actor (ISI-7395/7396).

The genuine constraint is **shape**, not availability. Every existing `Strategy`
and the `WorkOrder` it consumes were built for the recycle→GitHub-PR pipeline:
`WorkOrder{Repo, IssueNumber, Inputs{PRTarget, Token, SourcePath}}`, and
`ContentStrategy.Run` runs analyzer→writer→checker→**PR assembly**
(`content.go:32`). A review-request has **no repo, no issue, no PR target** — it
has a *brief*, an *anchor*, and a *review thread to post back into*.

So fulfillment needs, regardless of mechanism:

1. A **fulfillment work-order shape** (brief + anchor + contentID + threadID),
   distinct from the recycle `WorkOrder`, fed into the same Dispatcher seam.
2. A **publish-free actor return path**: the actor returns its deliverable
   (asset URL for design; prose for content) to the booth so the consumer posts
   it as an `IsAgent` `ReviewMessage` into `ThreadID` — it does **not** open a PR.

This is the genuinely new code. The substrate, the Dispatcher seam, and the
actor runtimes are reused; the work-order shape and the return path are new.

## Recommended phasing

Both phases share the new consumer, claim/retry, fulfillment work-order, and
thread-callback machinery. They differ only in the actor + deliverable type.

| Phase | Scope | Notes |
|-------|-------|-------|
| **P1** | Consumer + atomic claim + retry + thread-callback + fulfillment work-order, and **content/review/@mention** fulfillment (prose deliverable via a publish-free content actor). | Self-contained on our substrate; no external dependency. |
| **P2** | **Illustration (design-kind)** fulfillment: run the **substrate media actor**, capture the asset, post it into the thread. | On our substrate (`SubstrateStrategy`). Needs the media-actor image + `SubstrateClient` wired in the operator deployment and the actor's brief→asset return path; verify at build time. Until wired, design-kind rows stay `requested` (safe fail-closed), but the dependency is **ours**, not a third party. |

The board tested **illustration** on #9. P1 makes @mention/content requests
fulfilled now; illustration follows as soon as the substrate media-actor
return-path is wired — both on our own substrate, per the board directive.

## Delegation (after approval)

- **Story Writer** — stories for the P1 consumer + claim/callback + content
  fulfillment, and a P2 story gated on the media-actor launcher.
- **Code Reviewer (Amelia)** — review the new operator control loop (claim
  atomicity, retry caps, thread-callback tenancy: the deliverable must not leak
  across `ThreadID`/content boundaries — the create path already guards this).
- **Observability** — metrics for queue depth, claim/dispatch/deliver latency,
  retry-exhaustion, and design-kind "parked pending media actor" count.

## Board decision (2026-12-03)

Board endorsed Option B via directive: orchestration stays on our own agent
substrate, no third-party solution. Decision accepted; proceeding to
implementation via delegated child issues (Story Writer → stories; Coding →
build; Code Reviewer → review; Observability → metrics).
