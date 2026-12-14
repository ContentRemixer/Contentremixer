// Pure helpers for the Comments rail thread list (ISI-8264 WS4). Kept out of
// the component so the state merges — which have a real failure mode — are
// unit-checkable (commentThreads.selfcheck.ts).

import type { AgentRequest, Assignee, Comment, IllustrationStatus } from "./types";

/**
 * Map an AssignAgent pick (the ui Mentionable/Assignee shape: id/name/isAgent)
 * to the content thread-assignee wire shape (kind/ref/label, spec §4). The
 * @mention namespace is reused: an agent picks "agent", a person "person".
 */
export function toAssignee(a: { id: string; name: string; isAgent?: boolean }): Assignee {
  return { kind: a.isAgent ? "agent" : "person", ref: a.id, label: a.name };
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

/** A comment thread's agent-lifecycle chip (spec §5), derived from the linked
 * AgentRequest's status. */
export interface LifecycleChip {
  label: string;
  tone: "info" | "success" | "warning";
  /** A run is in flight (in_progress) — render a live dot. */
  busy?: boolean;
}

/**
 * Map a comment-linked AgentRequest status to its thread lifecycle chip
 * (spec §5). Returns null for `cancelled` (the thread reads as unassigned /
 * reopened). `delivered`/`accepted` coincide with the comment being
 * auto-resolved (WS2), where the CommentThread already shows Resolved/Reopen —
 * callers gate on `comment.resolved` so the chip only fronts the pre-resolution
 * states (assigned / working / failed).
 */
export function lifecycleChip(status: IllustrationStatus): LifecycleChip | null {
  switch (status) {
    case "requested":
      return { label: "Assigned", tone: "info" };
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
