---
title: "ISI-8260 — Unify Comment vs Review: UX/IA spec + assignment & agent-state model"
issue: ISI-8260
parent: ISI-8257
workstream: WS0 (UX/IA)
role: Product Manager (John)
status: ready-for-handoff
stepsCompleted:
  - two-concept-model
  - review_threads-and-ReviewPanel-migration
  - assignment-picker-ux
  - agent-lifecycle-states
  - tab-relabel-layout
  - annotated-wireframes
builds-to:
  - WS1 (backend threading + assignment)
  - WS4 (frontend)
---

# ISI-8260 — Comments vs Review: UX/IA spec

**WS0 of [ISI-8257](../../) (approved plan, default = unified model).**
Spec + annotated wireframes only — **no code**. WS1 (backend) and WS4 (frontend) build to this.

- **Target page:** `booth/web/src/pages/content/ContentDetailPage.tsx`
- **Components in scope:** `CommentsRail.tsx`, `ReviewThreadList.tsx`, `ui/ReviewPanel.tsx`, `ui/AssignAgent.tsx` (currently unwired), `ui/InlineComment.tsx` (`CommentThread`/`CommentComposer`).
- **Data today:** `booth.comments` (anchored, no replies), `booth.review_threads`+`review_messages` (threaded), `AgentRequest` (`booth.illustration_requests`, the only path that actually runs an agent).
- **Tokens:** `booth/web/src/styles/tokens.css`. Violet primary `#7C3AED`, warn `#F97316`, success/info/neutral per `Badge` tones.

---

## 1. Problem (board feedback)

> "Review vs comments is confusing." Plus: comments need **replies**; each comment should be **assignable** to a **DevRel / Admin / Agent**; assigning an **Agent** should make it **run and resolve** the comment with full context.

**Root cause (verified in code):** three overlapping constructs live on one page, and a fourth does the real work invisibly.

| # | Construct | File | What it does | Gap |
|---|-----------|------|--------------|-----|
| C1 | `booth.comments` | `CommentsRail.tsx` | Anchored inline notes; resolve/reopen only | **No replies.** Mentions stored as JSONB but **dispatch nothing** |
| C2 | `booth.review_threads` + `review_messages` | `ReviewThreadList.tsx` | Threaded discussion, replies, resolve, `is_agent` messages | Reads like a *second* comments system; "unanchored" purpose unclear to users |
| C3 | `ReviewPanel.tsx` | `ui/ReviewPanel.tsx` | Verdict façade — **not persisted** (`reviews={[]}`); Approve/Request-changes just flips doc status | Looks like per-reviewer review but stores nothing |
| C4 | `AgentRequest` | `illustration_requests` table | **The only construct that runs an agent.** Result posts back into a linked thread | Comment `@mention` never creates one → assigning work to an agent from a comment is impossible today |

The page shows **two list surfaces that both look like "comments"** (C1 anchored, C2 threaded) plus a **verdict panel that looks like review but isn't real** (C3), and the one thing users actually want — "hand this note to an agent" — isn't reachable from either (C4 is wired only to the illustration/art flow).

---

## 2. The two-concept model (the fix)

Collapse to **exactly two** reader-rail concepts. Each answers one question for the user.

### Concept A — **Comments** = *conversation + task surface*
> "Who needs to look at this, and what's the discussion?"

- **Every comment is a thread.** Create → reply → reply. (Today's standalone anchored comment becomes a thread with one message.)
- **Anchored or general.** Anchored = tied to a text selection (today's `comments`). General = page-level, no anchor (this is where **today's `review_threads` land** — see §3).
- **Assignable** to a **DevRel**, an **Admin**, or an **Agent** (§4).
- When assigned to an **Agent**, the thread becomes a **task**: the agent runs with full context and posts its result as a reply, then resolves (§5).
- **Resolve / reopen** per thread (unchanged semantics, now at thread level).

### Concept B — **Review** = *ship / no-ship decision only*
> "Is this safe and approved to publish?"

- **Verdict:** Approve / Request-changes — **persisted** (fixes C3's fake façade; a real verdict record, surfaced in WS1).
- **Scrub findings:** secret/PII annotations, each waivable; a block-severity finding gates publish (existing ISI-8053 behaviour, unchanged).
- **Publish:** the terminal "Approve & open PR" action (unchanged).
- **No free-text discussion lives here.** Any "but why?" conversation belongs in **Comments**. A Request-changes verdict may carry a short reason, but the back-and-forth is a comment thread, not a growing list inside Review.

**One-line mental model for the user:**
> **Comments** is where people (and agents) *talk and do work*. **Review** is the *gate* — a decision, the scrub checklist, and the publish button.

---

## 3. Migration: what happens to `review_threads` and the `ReviewPanel` façade

This is the explicit mapping WS1 implements. **No data is dropped.**

| Today | Under the new model | Mechanism (WS1) |
|-------|---------------------|-----------------|
| `booth.comments` (anchored, no replies) | **Anchored Comment threads.** Each existing row = a thread with one root message, `anchor` preserved | Add `parent_id` (self-ref) **or** a child `comment_messages` table; existing rows become roots. Plan leaves the exact shape to WS1 — spec requires: *a comment can have ordered replies.* |
| `booth.review_threads` + `review_messages` | **General (unanchored) Comment threads.** Subject becomes the thread's first line / title; messages become the reply chain; `is_agent` preserved | Fold `review_threads` into the unified comment model as `anchor = null` threads. `review_messages.is_agent` → the same `is_agent`/author-kind flag on comment replies. Keep the table or migrate rows — WS1's call; **the UI must render both as one "Comments" list.** |
| `ReviewPanel.tsx` reviews list (`reviews={[]}`, never populated) | **Removed as a discussion list.** The panel keeps only the **verdict + publish** role under the **Review** tab | Delete the empty reviewers `<ul>`. The Approve / Request-changes buttons stay but now write a **persisted verdict** (WS1 adds the record) instead of only flipping `content.status`. |
| `ReviewPanel` free-text "Leave a review note…" composer | **Moves to Comments.** A review note is a general comment thread | The composer currently calls `createReview(...)` (a `review_threads` write). Re-point to the unified comment-create path. A Request-changes *reason* is captured on the verdict and may auto-open a general comment thread so the author can reply. |
| `ReviewThreadList.tsx` under the Review tab | **Renders under Comments** as general threads (or is replaced by the unified `CommentsRail`) | WS4 consolidates; see §6. |
| `ScrubFindingsPanel` + Publish | **Stay in Review** exactly as today | No change. |

**Net effect:** the Review tab loses its two "looks like comments" pieces (the phantom reviewers list and the thread list) and becomes a tight **gate**: findings → verdict → publish. Everything conversational collapses into one Comments list.

---

## 4. Assignment picker UX (reuse `ui/AssignAgent.tsx`)

The unwired `AssignAgent.tsx` is a good fit as-is — it already groups **Agents** and **People**, searches by name/role, shows a check on the selected assignee, and takes `assignees: Assignee[]` + `onAssign`. **Reuse it; do not rebuild.**

### Where it appears
- **On the thread header**, right-aligned, next to the resolve control. One assignee per thread.
- Trigger label: `Assign` when unassigned; the assignee's name when set (component already does this).

### What populates it
The three required audiences map onto the existing `Assignee` shape:

| Audience | `Assignee` representation | Source |
|----------|---------------------------|--------|
| **DevRel** | `{ role: "DevRel", isAgent: false }` | mention-directory `people` |
| **Admin** | `{ role: "Admin", isAgent: false }` | mention-directory `people` |
| **Agent** (specific) | `{ isAgent: true, role: "<persona>" }` | mention-directory `agents` |

The existing `GET /v1/mention-directory` already returns `{ agents, people }` (see `MentionDirectory`), so WS4 maps those rows to `Assignee[]`. **No new picker UI.** DevRel/Admin are just people rows surfaced under the "People" group; a specific agent is an "Agents" group row.

### Interaction
- Choosing a **person** (DevRel/Admin) = routing/notification only — it flags "this thread is theirs." No automation.
- Choosing an **Agent** = creates/links an `AgentRequest` for the thread (reuse the existing dispatch engine — see §5) and transitions the thread into the agent lifecycle. **This is the one new wire.**
- Re-assigning is allowed while a thread is open. Re-assigning away from an agent mid-run is a WS1 edge decision (recommended: allowed; the in-flight result still posts when it lands, see §5 failure notes).

```
Thread header (annotated)
┌───────────────────────────────────────────────────────────┐
│  🧵 "Tighten the intro — too hedgy"        [⟳ Assign ▾] [✓] │
│                                             └── AssignAgent  │
│                                                 opens:       │
│                                    ┌─────────────────────┐   │
│                                    │ Search people&agents│   │
│                                    │ ── Agents ──        │   │
│                                    │ ✦ Content Writer    │   │
│                                    │ ✦ SEO Optimizer     │   │
│                                    │ ── People ──        │   │
│                                    │ 👤 Priya · DevRel   │   │
│                                    │ 👤 Admin            │   │
│                                    └─────────────────────┘   │
└───────────────────────────────────────────────────────────┘
```

---

## 5. Agent lifecycle states (what a comment thread shows)

When a thread is assigned to an **Agent**, it carries a **status chip** reflecting the linked `AgentRequest`. States and transitions (reuse `IllustrationStatus` + the ISI-8230 request-changes loop — see `AgentRequest.status`):

```
                   assign agent
      (unassigned) ───────────────▶ ASSIGNED ──dispatch──▶ WORKING
                                        ▲                     │
                               reopen / │                     │ result posts
                            request-chg │                     ▼   as reply
                                        │                   REPLIED
                                        │                     │
                                        │           agent auto-resolves
                                        │                     ▼
                                        └───────────────── RESOLVED
                                                              │
        WORKING ──run error──▶ FAILED ──(re-run)──▶ WORKING   │ reopen
                                  ▲                            ▼
                                  └──────────────────────── (reopened = ASSIGNED)
```

| State | Chip (tone) | Meaning | Who can act |
|-------|-------------|---------|-------------|
| **Assigned** | `Assigned` · neutral/info | Agent chosen; request created, not yet running | Owner can re-assign/unassign |
| **Working** | `Agent working…` · info + spinner | `AgentRequest` claimed by consumer; run in flight | — (watch) |
| **Replied** | `Replied` · info | Agent posted its deliverable as an `is_agent` reply | Owner reviews |
| **Resolved** | `Resolved` · success | Thread closed (agent **auto-resolves on deliver**; see decision below) | Anyone can **reopen** |
| **Failed** | `Failed` · warn | Run errored | Owner **Re-run** or re-assign |
| **Reopened** | returns to **Assigned** | Owner reopened a resolved/failed thread → re-dispatch | Owner adds a note (becomes revision feedback) |

### Decisions baked into this spec (from the approved plan's open defaults)
1. **Agent auto-resolves on successful deliver**, and the thread is **reopenable**. Rationale: keeps the list clean; an agent task that lands is "done" by default, but a human can always reopen if the deliverable misses. (If WS1/board prefer "agent replies but human resolves," that's a one-line change — the chip set already distinguishes **Replied** from **Resolved**.)
2. **Owner or Admin may assign a thread to an agent.** DevRel can assign to people/agents on their own threads. (RBAC specifics are WS1's; UX assumes the assign control is visible to owner+admin.)
3. **Re-run** on a Failed thread reuses the existing request-changes / re-dispatch path (`revisionNotes` fold, ISI-8230/8232) — the owner's reopen note is the feedback the agent sees on re-run.

### Agent context (the board's explicit ask — hand-off note to WS3)
When an agent runs from a comment thread, its context must be **current doc body + the original/initial draft + the full thread conversation** (not just the anchor quote + brief as today). This is **WS3's** backend enrichment (`FulfillmentOrder` in `app/internal/dispatch/fulfillment.go`); WS0 only requires that the **thread conversation is a first-class input**. The UI already has everything (thread messages, anchor, body) — no UX change, flagged here so WS3 doesn't drop it.

---

## 6. Tab relabel + layout (`ContentDetailPage.tsx`)

### Today
`TabsList`: **Comments (n)** · **Review (n + scrub badge)** · **Art (n)** · **History (n)**
- Comments tab → `CommentsRail` (anchored, no replies).
- Review tab → `ScrubFindingsPanel` + `ReviewPanel` (fake) + `ReviewThreadList` (threaded) + Publish.

### New
`TabsList`: **Comments (n)** · **Review ●** · **Art (n)** · **History (n)**

- **Comments (n)** — the single conversation surface. `n` = count of **open** threads (anchored + general combined). Renders the unified thread list: each item is a `CommentThread` with replies, an assignee chip, a resolve toggle, and — when assigned to an agent — the lifecycle chip (§5). The new-comment composer stays (anchored when there's a live selection, general otherwise).
- **Review ●** — the gate. No count of discussion items. The badge is the **scrub-findings-to-resolve** count (existing warn pill) plus the verdict state (Pending / Approved / Changes requested) shown as the header `ReviewStatusBadge`. Contents, top→bottom: **Scrub findings** → **Verdict** (Approve / Request-changes, now persisted) → **Publish**. The phantom reviewers list and the `ReviewThreadList` are gone from here (folded into Comments per §3).
- **Art / History** — unchanged.

### Annotated layout — Comments tab (new)
```
┌─ Comments (3) ─────────── Review ● ──── Art (2) ──── History (5) ─┐
│                                                                   │
│  [ + Comment ]  (anchored to selection, else general)             │
│                                                                   │
│  ┌───────────────────────────────────────────────────────────┐  │
│  │ 🧵 Priya · 2h            “…too hedgy”  [Assign ▾] [Resolve] │  │ ← anchored thread
│  │   Can we tighten this intro?                                │  │
│  │   └ Reply…                                                  │  │
│  └───────────────────────────────────────────────────────────┘  │
│  ┌───────────────────────────────────────────────────────────┐  │
│  │ 🧵 Dan · 1h   (general)      [✦ Content Writer] [Resolve]   │  │ ← general thread,
│  │   @ContentWriter rewrite the CTA for B2B tone              │  │   assigned to agent
│  │   ┌ status: ◖ Agent working… ◗                             │  │
│  │   └ (deliverable will post here as a reply, then Resolved)  │  │
│  └───────────────────────────────────────────────────────────┘  │
│  ┌───────────────────────────────────────────────────────────┐  │
│  │ 🧵 SEO Optimizer ✦ · 20m    [Resolved ✓]        [Reopen]   │  │ ← agent task, done
│  │   @SEOOptimizer add meta description                        │  │
│  │   └ ✦ Done — added meta description (142 chars). [reply]     │  │
│  └───────────────────────────────────────────────────────────┘  │
└───────────────────────────────────────────────────────────────┘
```

### Annotated layout — Review tab (new, trimmed to a gate)
```
┌─ Comments (3) ─────────── Review ● ──── Art (2) ──── History (5) ─┐
│                                                                   │
│  Review                                     [ Pending ● ]         │ ← persisted verdict
│                                                                   │
│  ┌─ Scrub findings (1 to resolve) ───────────────────────────┐  │
│  │ ⚠ secret: AWS key at line 42                     [Waive]   │  │  (unchanged, ISI-8053)
│  └───────────────────────────────────────────────────────────┘  │
│  ┌─ Verdict ─────────────────────────────────────────────────┐  │
│  │  [ Approve ]   [ Request changes ]                          │  │ ← now PERSISTED
│  │  Request-changes reason → opens a general Comment thread    │  │   (was fake façade)
│  └───────────────────────────────────────────────────────────┘  │
│  ┌─ Publish ─────────────────────────────────────────────────┐  │
│  │  Opens a PR to <repo> · <path>.     [ Approve & open PR ]   │  │  (unchanged)
│  │  (disabled until scrub gate clear + target set)             │  │
│  └───────────────────────────────────────────────────────────┘  │
└───────────────────────────────────────────────────────────────┘
```

---

## 7. Copy

| Surface | Copy |
|---------|------|
| Comments tab empty | "No comments yet. Select text to comment on a passage, or add a general note." |
| Assign trigger | `Assign` → becomes assignee name |
| Agent assigned, running | "Agent working…" |
| Agent delivered | "✦ Delivered by <agent>" + Resolved chip |
| Failed | "Run failed — re-run or reassign." |
| Review tab, no verdict | header badge "Pending" |
| Request-changes reason prompt | "Add a reason (optional) — this opens a comment thread for discussion." |

---

## 8. Acceptance (ISI-8260) — self-check

- [x] Written spec for the two-concept model (§2) — comment=thread, anchored/general, assignable; review_threads fold in as unanchored comments.
- [x] Review = ship/no-ship verdict + scrub + publish, no free-text discussion (§2, §6).
- [x] Assignment picker UX reusing `AssignAgent.tsx` for DevRel/Admin/Agent (§4).
- [x] Agent lifecycle states: assigned → working → replied → resolved, + failed/re-run/reopen (§5).
- [x] Relabel/layout of Comments vs Review tabs (§6).
- [x] Annotated wireframes attached (§4, §6 — ASCII annotated; rendered PNG optional follow-up).
- [x] Explicit mapping of `review_threads` and `ReviewPanel` under the new model (§3).

---

## 9. Hand-off to WS1 / WS4

**WS1 (backend) must deliver:**
1. Replies on comments (`parent_id` self-ref or `comment_messages` child table) — §2, §3.
2. Fold `review_threads`/`review_messages` into the unified comment model as `anchor=null` general threads, preserving `is_agent` — §3.
3. Thread **assignee** (`assignee_kind` ∈ {person, agent} + ref + label) — §4.
4. **Persisted review verdict** record (replaces the `ReviewPanel` façade) — §3.
5. Assigning an **agent** to a thread → create/link an `AgentRequest` and dispatch via the existing engine; result posts back as an `is_agent` reply; auto-resolve on deliver — §5. (Reuses ISI-8230/8232 loop for re-run.)

**WS3 (backend context)** — enrich agent run context to current body + original draft (first `content_revisions` snapshot) + full thread conversation — §5 context note.

**WS4 (frontend) must deliver:**
1. Reply composer on every comment thread (`CommentThread` already supports rendering a message list; add reply input).
2. Wire `AssignAgent.tsx` into the thread header, populated from `GET /v1/mention-directory` — §4.
3. Lifecycle status chips driven by the linked `AgentRequest.status` — §5.
4. Consolidate the rail: one Comments list (anchored + general), trim the Review tab to findings/verdict/publish — §6.

No implementation in WS0. This document is the contract.
