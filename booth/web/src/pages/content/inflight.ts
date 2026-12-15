// Phase-2 in-flight signalling derivations (ISI-8314 WS4, Mock 4). The Review &
// Art tabs signal live agent work in their label (a live ring) and body (a
// running card / working line). These pure helpers are the shared source of
// truth for "is an agent working" so the signal is defined once and unit-checked
// (inflight.selfcheck.ts) without React.

import type { AgentRequest, IllustrationStatus } from "./types";

/**
 * Mirrors app/content.IsActiveRun (ISI-8310): a request is an in-flight agent
 * run while queued (`requested`) or running (`in_progress`). Every other status
 * (delivered/accepted/cancelled/failed) is settled and does NOT count. This is
 * the one predicate every Phase-2 in-flight surface shares.
 */
export function isActiveRun(s: IllustrationStatus): boolean {
  return s === "requested" || s === "in_progress";
}

/**
 * Elapsed MM:SS (H:MM:SS past an hour) between an ISO start and `nowMs`. The Art
 * running card renders this live as "queued → running · 00:18" (Mock 4 note 2).
 * A bad timestamp yields "" (render nothing) and a clock skew clamps at 0.
 */
export function formatElapsed(fromIso: string, nowMs: number): string {
  const start = new Date(fromIso).getTime();
  if (Number.isNaN(start)) return "";
  let secs = Math.max(0, Math.floor((nowMs - start) / 1000));
  const hrs = Math.floor(secs / 3600);
  secs -= hrs * 3600;
  const mins = Math.floor(secs / 60);
  secs -= mins * 60;
  const pad = (n: number) => String(n).padStart(2, "0");
  return hrs > 0 ? `${hrs}:${pad(mins)}:${pad(secs)}` : `${pad(mins)}:${pad(secs)}`;
}

/**
 * The queued→running phase label for an in-flight run (ISI-8310 ActivePhase): a
 * claimed run reads "queued → running"; an unclaimed one just "queued". Empty
 * for a settled status (the caller only renders it while isActiveRun).
 */
export function runPhaseLabel(s: IllustrationStatus): string {
  if (s === "in_progress") return "queued → running";
  if (s === "requested") return "queued";
  return "";
}

/**
 * Whether a *conversational* agent run — one linked to a comment or review
 * thread, i.e. rework-in-response rather than a fresh design request — is in
 * flight (ISI-8314, Mock 4 note 3). Combined by the caller with a
 * changes-requested verdict to light the Review tab's ring + working line; it
 * clears (the verdict re-opens) the moment the rework lands and the run settles.
 */
export function reworkInFlight(reqs: AgentRequest[]): boolean {
  return reqs.some((r) => (r.commentId || r.threadId) && isActiveRun(r.status));
}
