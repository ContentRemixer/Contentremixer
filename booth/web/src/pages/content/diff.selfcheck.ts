// Runnable self-check for the line-diff (ISI-8182 S4). No test framework in this
// SPA, so this is a standalone assert script: `npx tsx src/pages/content/diff.selfcheck.ts`.
// It fails loudly (throws) if the LCS line diff regresses.

import { diffLines, diffStat } from "./diff";

function eq(actual: unknown, expected: unknown, label: string): void {
  const a = JSON.stringify(actual);
  const e = JSON.stringify(expected);
  if (a !== e) throw new Error(`FAIL ${label}:\n  got  ${a}\n  want ${e}`);
}

// Identical bodies → all unchanged, no added/removed lines.
{
  const d = diffLines("a\nb\nc", "a\nb\nc");
  eq(
    d.map((l) => l.op),
    ["eq", "eq", "eq"],
    "identical → all eq",
  );
  eq(diffStat(d), { added: 0, removed: 0 }, "identical → 0/0");
}

// One line changed in the middle → that line is a del + an add; neighbours stay.
{
  const d = diffLines("a\nb\nc", "a\nB\nc");
  eq(
    d.map((l) => `${l.op}:${l.text}`),
    ["eq:a", "del:b", "add:B", "eq:c"],
    "middle change → del+add",
  );
  eq(diffStat(d), { added: 1, removed: 1 }, "middle change → 1/1");
}

// Pure insertion at the end keeps the shared prefix as eq.
{
  const d = diffLines("a\nb", "a\nb\nc\nd");
  eq(diffStat(d), { added: 2, removed: 0 }, "append → 2/0");
  eq(d[0], { op: "eq", text: "a" }, "append keeps prefix");
}

// Pure deletion from the front.
{
  const d = diffLines("x\na\nb", "a\nb");
  eq(diffStat(d), { added: 0, removed: 1 }, "front delete → 0/1");
  eq(d[0], { op: "del", text: "x" }, "front delete removes first");
}

// Baseline diff (parent body "") → every line is an addition.
{
  const d = diffLines("", "hello\nworld");
  eq(diffStat(d), { added: 2, removed: 0 }, "from empty → all adds");
}

console.log("diff.selfcheck: all assertions passed");
