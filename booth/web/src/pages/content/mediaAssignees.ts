// Pure derivation for the "Request a visual" assignee dropdown (ISI-8367 WS-8),
// kept out of the .tsx so it is testable without React (mediaAssignees.selfcheck.ts).
import { DEFAULT_ILLUSTRATION_ASSIGNEE } from "./types";
import type { AgentRequestKind, MentionEntry } from "./types";

// MediaOption is one dropdown row: a fulfillable media persona and the request
// kind it produces (its first/only media kind).
export interface MediaOption {
  name: string;
  kind: AgentRequestKind;
}

// FALLBACK_OPTION is offered when the directory can't be loaded or exposes no
// fulfillable media persona: a design request to the Graphic Designer still
// works end-to-end (the original illustration flow).
export const FALLBACK_OPTION: MediaOption = {
  name: DEFAULT_ILLUSTRATION_ASSIGNEE,
  kind: "design",
};

// mediaOptions derives the dropdown from the directory: agents that are
// fulfillable AND carry at least one media kind (the ISI-8367 WS-8 capability
// signal). The Graphic Designer sorts first so it stays the default; an empty
// result degrades to the fallback rather than an empty picker.
export function mediaOptions(agents: MentionEntry[]): MediaOption[] {
  const opts = agents
    .filter((a) => a.fulfillable && a.mediaKinds !== undefined && a.mediaKinds.length > 0)
    .map((a) => ({ name: a.name, kind: a.mediaKinds![0] }));
  if (opts.length === 0) return [FALLBACK_OPTION];
  opts.sort((a, b) =>
    a.name === DEFAULT_ILLUSTRATION_ASSIGNEE ? -1 : b.name === DEFAULT_ILLUSTRATION_ASSIGNEE ? 1 : 0,
  );
  return opts;
}
