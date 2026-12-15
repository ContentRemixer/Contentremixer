// Runnable self-check for the Phase-2 in-flight signalling derivations
// (ISI-8314 WS4). No test framework in this SPA, so this is a standalone assert
// script:
//   npx tsx src/pages/content/inflight.selfcheck.ts
// It fails loudly (throws) if the active-run predicate, the elapsed formatter,
// the phase label, or the rework-in-flight signal regresses.

import { isActiveRun, formatElapsed, runPhaseLabel, reworkInFlight } from "./inflight";
import type { AgentRequest } from "./types";

function assert(ok: boolean, label: string) {
  if (!ok) throw new Error(`FAIL: ${label}`);
}

// --- isActiveRun: queued/running are in-flight; everything else settled -------
assert(isActiveRun("requested"), "requested is active");
assert(isActiveRun("in_progress"), "in_progress is active");
for (const s of ["delivered", "accepted", "cancelled", "failed"] as const) {
  assert(!isActiveRun(s), `${s} is settled`);
}

// --- formatElapsed: MM:SS, rolls over to H:MM:SS, clamps, guards bad input ----
const t0 = "2026-12-15T00:00:00Z";
const base = new Date(t0).getTime();
assert(formatElapsed(t0, base) === "00:00", "zero elapsed");
assert(formatElapsed(t0, base + 18_000) === "00:18", "18s → 00:18 (Mock 4)");
assert(formatElapsed(t0, base + 65_000) === "01:05", "65s → 01:05");
assert(formatElapsed(t0, base + 3_725_000) === "1:02:05", "past an hour → H:MM:SS");
assert(formatElapsed(t0, base - 5_000) === "00:00", "clock skew clamps at 0");
assert(formatElapsed("not-a-date", base) === "", "bad timestamp → empty");

// --- runPhaseLabel -----------------------------------------------------------
assert(runPhaseLabel("requested") === "queued", "requested → queued");
assert(runPhaseLabel("in_progress") === "queued → running", "in_progress → queued → running");
assert(runPhaseLabel("delivered") === "", "settled → no phase label");

// --- reworkInFlight: only conversational (comment/thread-linked) in-flight runs
const req = (over: Partial<AgentRequest>): AgentRequest => ({
  id: "r1",
  contentId: "c1",
  owner: "alice",
  assignedAgent: "Content Writer",
  kind: "generic",
  status: "in_progress",
  brief: "rework",
  createdAt: t0,
  updatedAt: t0,
  ...over,
});
assert(reworkInFlight([req({ commentId: "cm1", status: "in_progress" })]), "comment-linked in-flight = rework");
assert(reworkInFlight([req({ threadId: "th1", status: "requested" })]), "thread-linked queued = rework");
assert(!reworkInFlight([req({ commentId: "cm1", status: "delivered" })]), "settled comment run = no rework");
assert(!reworkInFlight([req({ status: "in_progress" })]), "unlinked (art) run = not rework");
assert(!reworkInFlight([]), "no runs = no rework");

console.log("inflight.selfcheck: all assertions passed");
