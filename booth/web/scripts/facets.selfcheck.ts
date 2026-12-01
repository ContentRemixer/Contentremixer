// Runnable self-check for the Content list facet logic (ISI-8057).
// No test framework: run with `node scripts/facets.selfcheck.ts` (Node >= 22.18
// strips TS types natively). Exits non-zero on the first failed assertion.
//
// Lives outside src/ so tsc (include: ["src"]) does not try to typecheck the
// node:assert import against the DOM-only app tsconfig.
import assert from "node:assert/strict";
import {
  filterSortContent,
  hasUnresolvedFindings,
  targetRepoOptions,
  anyUntargeted,
  facetsAreDefault,
  DEFAULT_FACETS,
  type ContentFacets,
} from "../src/pages/content/facets.ts";
import type { Content } from "../src/pages/content/types.ts";

let n = 0;
const mk = (over: Partial<Content>): Content => ({
  id: "id-" + n++,
  owner: "owner",
  title: "title",
  bodyMd: "",
  status: "draft",
  source: "manual",
  createdAt: "2026-01-01T00:00:00Z",
  updatedAt: "2026-01-01T00:00:00Z",
  ...over,
});
const facets = (over: Partial<ContentFacets>): ContentFacets => ({ ...DEFAULT_FACETS, ...over });

const manualDraft = mk({ title: "Bravo", status: "draft", source: "manual", updatedAt: "2026-02-01T00:00:00Z" });
const recycleReview = mk({
  title: "Alpha",
  status: "in_review",
  source: "recycle",
  targetRepo: "ContentRemixer/website",
  updatedAt: "2026-03-01T00:00:00Z",
  scrubFindings: [{ rule: "aws-key", waived: false }],
});
const recycleApproved = mk({
  title: "Charlie",
  status: "approved",
  source: "recycle",
  targetRepo: "ContentRemixer/newsletter",
  updatedAt: "2026-01-15T00:00:00Z",
  scrubFindings: [{ rule: "internal-hostname", waived: true }], // waived => resolved
});
const all = [manualDraft, recycleReview, recycleApproved];

// --- hasUnresolvedFindings mirrors ScrubFinding.Blocks() ---
assert.equal(hasUnresolvedFindings(manualDraft), false, "no findings => clean");
assert.equal(hasUnresolvedFindings(recycleReview), true, "unwaived finding blocks");
assert.equal(hasUnresolvedFindings(recycleApproved), false, "waived finding is resolved");

// --- status facet ---
assert.deepEqual(
  filterSortContent(all, facets({ status: "approved" })).map((c) => c.title),
  ["Charlie"],
);

// --- source facet (and empty-source back-compat => manual) ---
assert.deepEqual(
  // Delta has empty source (pre-C2 row) => treated as manual. Default sort is
  // updated desc: Bravo (2026-02) before Delta (2026-01 default).
  filterSortContent([...all, mk({ title: "Delta", source: "" as Content["source"] })], facets({ source: "manual" })).map((c) => c.title),
  ["Bravo", "Delta"],
);
assert.deepEqual(
  filterSortContent(all, facets({ source: "recycle", sort: "title" })).map((c) => c.title),
  ["Alpha", "Charlie"],
);

// --- findings facet ---
assert.deepEqual(
  filterSortContent(all, facets({ findings: "unresolved" })).map((c) => c.title),
  ["Alpha"],
);
assert.deepEqual(
  filterSortContent(all, facets({ findings: "clean", sort: "title" })).map((c) => c.title),
  ["Bravo", "Charlie"],
);

// --- target facet: specific repo + "none" bucket ---
assert.deepEqual(
  filterSortContent(all, facets({ target: "ContentRemixer/website" })).map((c) => c.title),
  ["Alpha"],
);
assert.deepEqual(
  filterSortContent(all, facets({ target: "none" })).map((c) => c.title),
  ["Bravo"], // only the manual draft has no target
);

// --- sort: default is updated desc; title is A→Z ---
assert.deepEqual(
  filterSortContent(all, DEFAULT_FACETS).map((c) => c.title),
  ["Alpha", "Bravo", "Charlie"], // 2026-03 > 2026-02 > 2026-01
);
assert.deepEqual(
  filterSortContent(all, facets({ sort: "title" })).map((c) => c.title),
  ["Alpha", "Bravo", "Charlie"],
);

// --- does not mutate input ---
const before = all.map((c) => c.id);
filterSortContent(all, facets({ sort: "title" }));
assert.deepEqual(all.map((c) => c.id), before, "input order preserved");

// --- option derivation ---
assert.deepEqual(targetRepoOptions(all), ["ContentRemixer/newsletter", "ContentRemixer/website"]);
assert.equal(anyUntargeted(all), true);
assert.equal(anyUntargeted([recycleReview]), false);

// --- facetsAreDefault ---
assert.equal(facetsAreDefault(DEFAULT_FACETS), true);
assert.equal(facetsAreDefault(facets({ status: "draft" })), false);
assert.equal(facetsAreDefault(facets({ sort: "title" })), true, "sort alone is not a filter");

console.log("facets selfcheck OK");
