// Runnable self-check for the "Request a visual" assignee derivation
// (ISI-8367 WS-8). No test framework in this SPA, so this is a standalone
// assert script:
//   npx tsx src/pages/content/mediaAssignees.selfcheck.ts
// It fails loudly (throws) if the media-persona filter, the fallback, or the
// Graphic-Designer-first ordering regresses.

import { mediaOptions, FALLBACK_OPTION } from "./mediaAssignees";
import type { MentionEntry } from "./types";

function assert(ok: boolean, label: string) {
  if (!ok) throw new Error(`FAIL: ${label}`);
}

// The live directory as served by GET /v1/mention-directory (ISI-8367 WS-8).
const directory: MentionEntry[] = [
  { id: "video-creator", name: "Video Creator", isAgent: true, produces: "media", mediaKinds: ["video"], fulfillable: true },
  { id: "graphic-designer", name: "Graphic Designer", isAgent: true, produces: "media", mediaKinds: ["design"], fulfillable: true },
  { id: "content-writer", name: "Content Writer", isAgent: true, produces: "text", fulfillable: true },
  { id: "code-reviewer", name: "Code Reviewer", isAgent: true, produces: "text", fulfillable: true },
];

// --- Only fulfillable media personas are offered -----------------------------
const opts = mediaOptions(directory);
assert(opts.length === 2, "two media personas offered (not the text ones)");
assert(opts.every((o) => o.name !== "Content Writer" && o.name !== "Code Reviewer"), "text personas dropped");

// --- Graphic Designer is first (the default), even though it is listed 2nd ----
assert(opts[0].name === "Graphic Designer" && opts[0].kind === "design", "Graphic Designer first → design");
assert(opts.some((o) => o.name === "Video Creator" && o.kind === "video"), "Video Creator → video");

// --- An unfulfillable media persona is excluded ------------------------------
const parked = mediaOptions([
  { id: "x", name: "Parked Media", isAgent: true, produces: "media", mediaKinds: ["video"], fulfillable: false },
]);
assert(parked.length === 1 && parked[0] === FALLBACK_OPTION, "no fulfillable persona → fallback");

// --- An empty directory degrades to the Graphic Designer design fallback ------
const empty = mediaOptions([]);
assert(empty.length === 1 && empty[0].name === "Graphic Designer" && empty[0].kind === "design", "empty → GD fallback");

console.log("mediaAssignees.selfcheck: OK");
