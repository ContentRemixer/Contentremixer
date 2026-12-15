// Runnable self-check for the Comments-rail thread merges (ISI-8264 WS4).
// No test framework in this SPA, so this is a standalone assert script:
//   npx tsx src/pages/content/commentThreads.selfcheck.ts
// It fails loudly (throws) if reply-nesting, assignee mapping, or the
// reply-preserving root update regresses.

import {
  appendReply,
  applyRootUpdate,
  toAssignee,
  lifecycleChip,
  agentRequestsByComment,
  commentAssignableMentionables,
} from "./commentThreads";
import type { AgentRequest, Comment } from "./types";

function assert(ok: boolean, label: string) {
  if (!ok) throw new Error(`FAIL: ${label}`);
}

const anchor = { start: 0, end: 0 };
const root = (id: string, over: Partial<Comment> = {}): Comment => ({
  id,
  contentId: "c1",
  author: "alice",
  body: `body-${id}`,
  anchor,
  resolved: false,
  createdAt: "2026-12-14T00:00:00Z",
  ...over,
});

// toAssignee: agent vs person maps onto the @mention namespace.
assert(
  JSON.stringify(toAssignee({ id: "a1", name: "Content Writer", isAgent: true })) ===
    JSON.stringify({ kind: "agent", ref: "a1", label: "Content Writer" }),
  "toAssignee(agent)",
);
assert(
  JSON.stringify(toAssignee({ id: "u1", name: "Priya" })) ===
    JSON.stringify({ kind: "person", ref: "u1", label: "Priya" }),
  "toAssignee(person, no isAgent)",
);

// appendReply: nests under the right root, appends in order, leaves others alone.
const roots = [root("r1", { replies: [root("rep1")] }), root("r2")];
const after = appendReply(roots, "r1", root("rep2"));
assert(after[0].replies!.length === 2, "appendReply appends to existing chain");
assert(after[0].replies![1].id === "rep2", "appendReply appends in order (oldest-first)");
assert(after[1] === roots[1], "appendReply leaves other roots referentially untouched");
const seeded = appendReply([root("r3")], "r3", root("rep3"));
assert(seeded[0].replies!.length === 1 && seeded[0].replies![0].id === "rep3", "appendReply seeds an empty chain");

// applyRootUpdate: the resolve/assign endpoints return the root WITHOUT replies;
// the local reply chain must survive the merge.
const before = [root("r1", { replies: [root("rep1"), root("rep2")] })];
const resolved = applyRootUpdate(before, root("r1", { resolved: true, replies: undefined }));
assert(resolved[0].resolved === true, "applyRootUpdate applies the server field (resolved)");
assert(resolved[0].replies!.length === 2, "applyRootUpdate PRESERVES local replies when server omits them");
// Assign carries a new assignee while replies are preserved.
const assigned = applyRootUpdate(before, root("r1", {
  assignee: { kind: "agent", ref: "a1", label: "SEO Optimizer" },
  replies: undefined,
}));
assert(assigned[0].assignee?.ref === "a1", "applyRootUpdate applies the new assignee");
assert(assigned[0].replies!.length === 2, "applyRootUpdate keeps replies through an assign");
// When the root had no local replies, fall back to whatever the server sent.
const fresh = applyRootUpdate([root("r9")], root("r9", { replies: [root("srv")] }));
assert(fresh[0].replies!.length === 1 && fresh[0].replies![0].id === "srv", "applyRootUpdate falls back to server replies");

// lifecycleChip: aligned to the WS0 substrate scheduling phase (ISI-8313, Mock 3).
// The in-flight distinction is driven by the `phase` field, NOT re-derived from
// status on the FE.
assert(lifecycleChip({ status: "requested", phase: "queued" })!.label === "Assigned", "lifecycleChip(queued)=Assigned");
assert(lifecycleChip({ status: "requested", phase: "queued" })!.tone === "neutral", "lifecycleChip(queued) tone=neutral");
assert(lifecycleChip({ status: "in_progress", phase: "running" })!.busy === true, "lifecycleChip(running) is a live/busy chip");
assert(lifecycleChip({ status: "in_progress", phase: "running" })!.label === "Agent working…", "lifecycleChip(running)=Agent working…");
// Settled states fall through to status (no phase on the wire).
assert(lifecycleChip({ status: "delivered" })!.label === "Replied", "lifecycleChip(delivered)=Replied");
assert(lifecycleChip({ status: "accepted" })!.label === "Resolved", "lifecycleChip(accepted)=Resolved");
assert(lifecycleChip({ status: "accepted" })!.tone === "success", "lifecycleChip(accepted) tone=success");
assert(lifecycleChip({ status: "failed" })!.tone === "warning", "lifecycleChip(failed)=warning");
assert(lifecycleChip({ status: "cancelled" }) === null, "lifecycleChip(cancelled)=null (reads as unassigned)");
// Back-compat: a payload predating the phase field still resolves via status.
assert(lifecycleChip({ status: "requested" })!.label === "Assigned", "lifecycleChip(requested, no phase)=Assigned");
assert(lifecycleChip({ status: "in_progress" })!.busy === true, "lifecycleChip(in_progress, no phase)=busy");

// agentRequestsByComment: index by commentId, latest updatedAt wins, skip
// requests with no commentId (design/thread work stays in the Art tab).
const ar = (over: Partial<AgentRequest>): AgentRequest => ({
  id: "x", contentId: "c1", owner: "alice", assignedAgent: "Content Writer",
  kind: "generic", status: "requested", brief: "", createdAt: "", updatedAt: "", ...over,
});
const idx = agentRequestsByComment([
  ar({ id: "req-old", commentId: "cm1", status: "failed", updatedAt: "2026-12-14T01:00:00Z" }),
  ar({ id: "req-new", commentId: "cm1", status: "in_progress", updatedAt: "2026-12-14T02:00:00Z" }),
  ar({ id: "design1", status: "delivered", updatedAt: "2026-12-14T03:00:00Z" }), // no commentId
]);
assert(idx["cm1"].id === "req-new", "agentRequestsByComment: latest updatedAt wins");
assert(Object.keys(idx).length === 1, "agentRequestsByComment: skips requests with no commentId");

// commentAssignableMentionables (ISI-8318): media agents can't be comment-
// assigned (no comment→media fulfiller), so they're dropped from the assignee
// picker; text agents and people pass through.
const dir = [
  { id: "graphic-designer", name: "Graphic Designer", isAgent: true, produces: "media" },
  { id: "video-creator", name: "Video Creator", isAgent: true, produces: "media" },
  { id: "content-writer", name: "Content Writer", isAgent: true, produces: "text" },
  { id: "code-reviewer", name: "Code Reviewer", isAgent: true, produces: "text" },
  { id: "priya", name: "Priya" }, // person: no isAgent, no produces
];
const assignable = commentAssignableMentionables(dir);
assert(
  assignable.map((m) => m.id).join(",") === "content-writer,code-reviewer,priya",
  "commentAssignableMentionables: drops media agents, keeps text agents + people",
);
assert(
  !assignable.some((m) => m.id === "video-creator" || m.id === "graphic-designer"),
  "commentAssignableMentionables: no media persona survives",
);

console.log("commentThreads.selfcheck: all assertions passed");
