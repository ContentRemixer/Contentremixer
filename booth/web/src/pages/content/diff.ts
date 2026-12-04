// Minimal line-level diff for the History panel's view-diff (ISI-8182 S4).
// A revision snapshot is compared against its parent to show what a save
// changed. We keep this dependency-free: a classic LCS over lines yields a
// stable, readable unified view (added / removed / unchanged) — enough to
// answer "what did this edit do" without a full word-level diff.
//
// ponytail: O(n·m) LCS table over line counts. Drafts are short prose (tens to
// a few hundred lines), so the quadratic table is trivial; a Myers diff is the
// upgrade path if we ever diff large bodies.

export type DiffOp = "eq" | "add" | "del";

export interface DiffLine {
  op: DiffOp;
  text: string;
}

// Split on newlines, preserving an exact round-trip (no trailing-empty trim):
// a body ending in "\n" has a trailing empty line, which the diff should treat
// as real so an added/removed final newline is visible.
function lines(s: string): string[] {
  // An empty body is zero lines, not one empty line — otherwise the rev-0
  // baseline (parent body "") would diff as a spurious removed blank line.
  return s === "" ? [] : s.split("\n");
}

/**
 * diffLines returns a unified line diff transforming `before` into `after`.
 * Unchanged lines carry op:"eq"; lines only in `before` are op:"del"; lines
 * only in `after` are op:"add". Order follows the LCS backtrace so the result
 * reads top-to-bottom like a patch.
 */
export function diffLines(before: string, after: string): DiffLine[] {
  const a = lines(before);
  const b = lines(after);
  const n = a.length;
  const m = b.length;

  // LCS length table: lcs[i][j] = longest common subsequence of a[i:] and b[j:].
  const lcs: number[][] = Array.from({ length: n + 1 }, () => new Array<number>(m + 1).fill(0));
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      lcs[i][j] = a[i] === b[j] ? lcs[i + 1][j + 1] + 1 : Math.max(lcs[i + 1][j], lcs[i][j + 1]);
    }
  }

  const out: DiffLine[] = [];
  let i = 0;
  let j = 0;
  while (i < n && j < m) {
    if (a[i] === b[j]) {
      out.push({ op: "eq", text: a[i] });
      i++;
      j++;
    } else if (lcs[i + 1][j] >= lcs[i][j + 1]) {
      out.push({ op: "del", text: a[i] });
      i++;
    } else {
      out.push({ op: "add", text: b[j] });
      j++;
    }
  }
  while (i < n) out.push({ op: "del", text: a[i++] });
  while (j < m) out.push({ op: "add", text: b[j++] });
  return out;
}

/** Count of changed (added + removed) lines — a compact "+x −y" summary. */
export function diffStat(diff: DiffLine[]): { added: number; removed: number } {
  let added = 0;
  let removed = 0;
  for (const d of diff) {
    if (d.op === "add") added++;
    else if (d.op === "del") removed++;
  }
  return { added, removed };
}
