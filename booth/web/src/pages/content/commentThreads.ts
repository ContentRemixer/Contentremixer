// Pure helpers for the Comments rail thread list (ISI-8264 WS4). Kept out of
// the component so the state merges — which have a real failure mode — are
// unit-checkable (commentThreads.selfcheck.ts).

import type { AgentRequest, Assignee, Comment } from "./types";

/**
 * Map an AssignAgent pick (the ui Mentionable/Assignee shape: id/name/isAgent)
 * to the content thread-assignee wire shape (kind/ref/label, spec §4). The
 * @mention namespace is reused: an agent picks "agent", a person "person".
 */
export function toAssignee(a: { id: string; name: string; isAgent?: boolean }): Assignee {
  return { kind: a.isAgent ? "agent" : "person", ref: a.id, label: a.name };
}

/**
 * The directory entries a comment thread can actually be assigned to (ISI-8318).
 * Assigning an agent dispatches a kind=generic request the ContentFulfiller
 * satisfies with PROSE (ISI-8262/8287), so a media persona (Graphic Designer,
 * Video Creator) can't be fulfilled through a comment — the backend rejects it
 * and visuals belong on the Art tab. Drop media agents so the assignee picker
 * only offers agents that can run; people (no `produces`) pass through.
 */
export function commentAssignableMentionables<T extends { isAgent?: boolean; produces?: string }>(
  mentionables: T[],
): T[] {
  return mentionables.filter((m) => !(m.isAgent && m.produces === "media"));
}

/**
 * Nest a freshly posted reply under its root, leaving other roots untouched.
 * The server returns the reply with parentId set; we append it to the root's
 * ordered chain so the thread re-renders without a full reload.
 */
export function appendReply(roots: Comment[], parentId: string, reply: Comment): Comment[] {
  return roots.map((c) =>
    c.id === parentId ? { ...c, replies: [...(c.replies ?? []), reply] } : c,
  );
}

/**
 * Apply an updated root (returned by the resolve / assign endpoints) into the
 * list, PRESERVING the locally-nested reply chain. Both endpoints return the
 * root row WITHOUT its replies populated (only list-comments nests them), so a
 * naive replace would silently drop every reply from the open thread. The local
 * chain is the source of truth; we fall back to the server's only when we have
 * none locally.
 */
export function applyRootUpdate(roots: Comment[], updated: Comment): Comment[] {
  return roots.map((c) =>
    c.id === updated.id ? { ...updated, replies: c.replies ?? updated.replies } : c,
  );
}

/** A comment thread's agent-lifecycle chip (spec §5 / Mock 3), aligned to the
 * substrate scheduling phase of the linked AgentRequest. */
export interface LifecycleChip {
  label: string;
  tone: "neutral" | "info" | "success" | "warning";
  /** A run is in flight (phase=running) — render a spinner rather than a dot. */
  busy?: boolean;
}

/**
 * Map a comment-linked AgentRequest to its thread lifecycle chip, aligned to the
 * WS0 substrate scheduling phases (ISI-8313 / ISI-8260 §5, Mock 3):
 *
 *   queued   → Assigned        (neutral)
 *   running  → Agent working…  (info, spinner)
 *   delivered→ Replied         (info)
 *   resolved → Resolved        (success)
 *   error    → Run failed      (warning, offers Re-run)
 *
 * The in-flight distinction is driven by the server `phase` field (the WS0
 * source of truth, `ActiveRunPhase`) rather than re-deriving queued-vs-running
 * from `status` on the FE. `phase` is present only while a run is in flight;
 * settled requests omit it and fall through to the `status` mapping for the
 * terminal chips. The `requested`/`in_progress` status cases are kept as a
 * back-compat fallback for a payload that predates the phase field.
 *
 * Returns null for `cancelled` (the thread reads as unassigned / reopened).
 * `delivered`/`accepted` coincide with the comment being auto-resolved (WS2),
 * where the CommentThread already shows Resolved/Reopen — callers gate on
 * `comment.resolved` so the chip only fronts the pre-resolution states.
 */
export function lifecycleChip(req: Pick<AgentRequest, "status" | "phase">): LifecycleChip | null {
  switch (req.phase) {
    case "queued":
      return { label: "Assigned", tone: "neutral" };
    case "running":
      return { label: "Agent working…", tone: "info", busy: true };
  }
  switch (req.status) {
    case "requested":
      return { label: "Assigned", tone: "neutral" };
    case "in_progress":
      return { label: "Agent working…", tone: "info", busy: true };
    case "delivered":
      return { label: "Replied", tone: "info" };
    case "accepted":
      return { label: "Resolved", tone: "success" };
    case "failed":
      return { label: "Run failed", tone: "warning" };
    case "cancelled":
      return null;
  }
}

/**
 * Index the most-recent comment-linked AgentRequest by commentId (latest
 * updatedAt wins — a re-dispatch supersedes), so each thread can look up its
 * live lifecycle state. Requests without a commentId (design/thread work) are
 * skipped; callers also use the presence of a commentId to keep those out of
 * the Art tab (ISI-8262 comment tasks are not illustrations).
 */
export function agentRequestsByComment(reqs: AgentRequest[]): Record<string, AgentRequest> {
  const out: Record<string, AgentRequest> = {};
  for (const r of reqs) {
    if (!r.commentId) continue;
    const cur = out[r.commentId];
    if (!cur || r.updatedAt > cur.updatedAt) out[r.commentId] = r;
  }
  return out;
}
