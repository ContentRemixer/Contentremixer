// Pure helpers for the Comments rail thread list (ISI-8264 WS4). Kept out of
// the component so the state merges — which have a real failure mode — are
// unit-checkable (commentThreads.selfcheck.ts).

import type { Assignee, Comment } from "./types";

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
