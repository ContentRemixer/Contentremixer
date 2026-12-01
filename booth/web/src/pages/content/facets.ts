// Pure filter/sort logic for the Content list facets (ISI-8057, plan §B3).
// Kept React-free so it can be unit-checked without a renderer
// (see scripts/facets.selfcheck.ts). The server (app/content) is authoritative
// for the Content shape; the only semantics replicated here is the scrub-gate
// predicate: a finding is "unresolved" until it is waived, matching
// app/content.ScrubFinding.Blocks() (waived=false still blocks, any severity).

import type { Content, ContentSource, ContentStatus } from "./types";

export type FindingsFacet = "all" | "unresolved" | "clean";
export type SortKey = "updated" | "title" | "status";

/** "all" plus the sentinels used by the target facet ("none" = no target bound). */
export interface ContentFacets {
  status: "all" | ContentStatus;
  source: "all" | ContentSource;
  findings: FindingsFacet;
  target: string; // "all" | "none" | "<owner>/<repo>"
  sort: SortKey;
}

export const DEFAULT_FACETS: ContentFacets = {
  status: "all",
  source: "all",
  findings: "all",
  target: "all",
  sort: "updated",
};

export function facetsAreDefault(f: ContentFacets): boolean {
  return (
    f.status === "all" &&
    f.source === "all" &&
    f.findings === "all" &&
    f.target === "all"
  );
}

/** A finding still gates publish ("unresolved") until it is waived — mirrors
 * app/content.ScrubFinding.Blocks(). Resolved findings are removed server-side,
 * so an empty/absent slice means the scrub gate is clear. */
export function hasUnresolvedFindings(c: Content): boolean {
  return (c.scrubFindings ?? []).some((f) => !f.waived);
}

/** Distinct, sorted target repos present in the list (drafts with no target are
 * excluded here; the "No target" bucket is offered separately). */
export function targetRepoOptions(items: Content[]): string[] {
  const seen = new Set<string>();
  for (const c of items) if (c.targetRepo) seen.add(c.targetRepo);
  return Array.from(seen).sort();
}

export function anyUntargeted(items: Content[]): boolean {
  return items.some((c) => !c.targetRepo);
}

/** Filter then sort. Returns a new array; never mutates the input. ISO-8601
 * timestamps sort lexically, which is chronological, so "updated" needs no
 * Date parse. */
export function filterSortContent(items: Content[], f: ContentFacets): Content[] {
  const out = items.filter((c) => {
    if (f.status !== "all" && c.status !== f.status) return false;
    // Empty source reads back as "manual" (server back-compat for pre-C2 rows).
    if (f.source !== "all" && (c.source || "manual") !== f.source) return false;
    if (f.findings === "unresolved" && !hasUnresolvedFindings(c)) return false;
    if (f.findings === "clean" && hasUnresolvedFindings(c)) return false;
    if (f.target === "none" && c.targetRepo) return false;
    if (f.target !== "all" && f.target !== "none" && c.targetRepo !== f.target) return false;
    return true;
  });
  out.sort((a, b) => {
    switch (f.sort) {
      case "title":
        return a.title.localeCompare(b.title);
      case "status":
        // Group by status, newest-first within a group.
        return a.status.localeCompare(b.status) || b.updatedAt.localeCompare(a.updatedAt);
      default:
        return b.updatedAt.localeCompare(a.updatedAt);
    }
  });
  return out;
}
