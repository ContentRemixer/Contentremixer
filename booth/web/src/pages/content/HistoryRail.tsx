import { useCallback, useEffect, useMemo, useState } from "react";
import { Badge, Button, useToast } from "../../ui";
import { ApiError } from "../../app/api";
import { contentApi } from "./api";
import { diffLines, diffStat } from "./diff";
import { timeAgo } from "./time";
import type { Content, Revision } from "./types";

// History panel (ISI-8182 S4) — Google-Docs-style version history for a draft.
// Lists captured revisions newest-first; selecting one fetches its snapshot and
// renders a line diff against its parent (view-diff, Option B); "Restore this
// version" writes the snapshot back as a NEW head revision (non-destructive,
// decision Q4) and hands the updated draft back so the main editor reflects it.
//
// Revision bodies are fetched lazily (list is metadata-only), so this component
// owns its fetch state rather than receiving bodies as props.

export interface HistoryRailProps {
  contentId: string;
  revisions: Revision[];
  /** Highest revisionNo = the live body. Its row is marked "current" and is not
   * offered a restore (restoring the head would be a no-op new revision). */
  headRevisionNo: number | null;
  /** Called with the updated draft after a successful restore so the page can
   * refresh the editor body, comment anchors, and revision list. */
  onRestored: (updated: Content) => void;
  /** Q2 status gate (ISI-8211): restore rewrites the body, so it is offered only
   * while the draft is editable (draft/in_review). On an approved/published
   * draft the body is locked server-side; this hides the button so the UI
   * mirrors that gate instead of letting a reviewer click into a 400. */
  editable: boolean;
}

export function HistoryRail({ contentId, revisions, headRevisionNo, onRestored, editable }: HistoryRailProps) {
  const { toast } = useToast();
  const [selectedNo, setSelectedNo] = useState<number | null>(null);
  const [snapshot, setSnapshot] = useState<Revision | null>(null);
  const [parentBody, setParentBody] = useState<string | null>(null);
  const [viewBusy, setViewBusy] = useState(false);
  const [viewError, setViewError] = useState<string | null>(null);
  const [restoreBusy, setRestoreBusy] = useState(false);

  // Reset the open snapshot when switching documents or when the history list
  // changes out from under us (e.g. after a restore adds a new head).
  useEffect(() => {
    setSelectedNo(null);
    setSnapshot(null);
    setParentBody(null);
    setViewError(null);
  }, [contentId]);

  const select = useCallback(
    async (rev: Revision) => {
      setSelectedNo(rev.revisionNo);
      setViewBusy(true);
      setViewError(null);
      setSnapshot(null);
      setParentBody(null);
      try {
        // Fetch the selected snapshot's body, and — for the diff — its parent's.
        // Revision numbers are monotonic (each save is head+1), so the parent is
        // revisionNo-1; the baseline (0) has no parent and diffs against "".
        const [snap, parent] = await Promise.all([
          contentApi.getRevision(contentId, rev.revisionNo),
          rev.revisionNo > 0
            ? contentApi.getRevision(contentId, rev.revisionNo - 1).then((r) => r.bodyMd ?? "")
            : Promise.resolve(""),
        ]);
        setSnapshot(snap);
        setParentBody(parent);
      } catch (err) {
        setViewError(err instanceof ApiError ? err.message : "Could not load this revision.");
      } finally {
        setViewBusy(false);
      }
    },
    [contentId],
  );

  async function restore(revisionNo: number) {
    setRestoreBusy(true);
    try {
      const updated = await contentApi.restoreRevision(contentId, revisionNo);
      onRestored(updated);
      toast({ tone: "success", title: `Restored revision ${revisionNo}` });
      // The restore added a new head; collapse the open snapshot so the refreshed
      // list (driven by the parent) reads cleanly.
      setSelectedNo(null);
      setSnapshot(null);
      setParentBody(null);
    } catch (err) {
      toast({
        tone: "warning",
        title: "Could not restore",
        description: err instanceof ApiError ? err.message : "Please try again.",
      });
    } finally {
      setRestoreBusy(false);
    }
  }

  const diff = useMemo(
    () => (snapshot && parentBody !== null ? diffLines(parentBody, snapshot.bodyMd ?? "") : null),
    [snapshot, parentBody],
  );
  const stat = diff ? diffStat(diff) : null;

  if (revisions.length === 0) {
    return (
      <p className="rounded-lg border border-dashed border-border px-4 py-8 text-center text-sm text-text-muted">
        No edit history yet. Edits to this draft are saved here as versions.
      </p>
    );
  }

  return (
    <div className="flex flex-col gap-3">
      <ol className="flex flex-col gap-1">
        {revisions.map((rev) => {
          const isHead = rev.revisionNo === headRevisionNo;
          const isSelected = rev.revisionNo === selectedNo;
          return (
            <li key={rev.id}>
              <button
                type="button"
                onClick={() => void select(rev)}
                aria-pressed={isSelected}
                className={
                  "w-full rounded-md border px-3 py-2 text-left transition-colors " +
                  (isSelected
                    ? "border-primary bg-primary/5"
                    : "border-border hover:border-border-strong hover:bg-surface-2")
                }
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="truncate text-sm font-medium text-text">
                    {rev.revisionNo === 0 ? "Original" : `Revision ${rev.revisionNo}`}
                  </span>
                  {isHead ? (
                    <Badge tone="primary">Current</Badge>
                  ) : (
                    <span className="shrink-0 text-xs text-text-muted">{timeAgo(rev.createdAt)}</span>
                  )}
                </div>
                <div className="mt-0.5 truncate text-xs text-text-muted">
                  {rev.author || "unknown"}
                  {rev.summary ? ` · ${rev.summary}` : ""}
                </div>
              </button>
            </li>
          );
        })}
      </ol>

      {selectedNo !== null ? (
        <div className="rounded-lg border border-border bg-surface p-3">
          {viewBusy ? (
            <p className="py-6 text-center text-sm text-text-muted">Loading revision…</p>
          ) : viewError ? (
            <p className="py-4 text-center text-sm text-warn">{viewError}</p>
          ) : snapshot ? (
            <>
              <div className="flex items-center justify-between gap-2">
                <h4 className="text-sm font-semibold text-text">
                  {snapshot.revisionNo === 0 ? "Original" : `Revision ${snapshot.revisionNo}`}
                </h4>
                {stat ? (
                  <span className="text-xs tabular-nums">
                    <span className="text-emerald-600 dark:text-emerald-400">+{stat.added}</span>{" "}
                    <span className="text-warn">−{stat.removed}</span>
                  </span>
                ) : null}
              </div>
              <p className="mt-0.5 text-xs text-text-muted">
                {snapshot.author || "unknown"} · {timeAgo(snapshot.createdAt)}
              </p>

              {/* View-diff vs parent (Option B). Unchanged lines are muted;
                  added/removed lines carry a gutter sign and a tinted row. */}
              <div className="mt-3 max-h-80 overflow-auto rounded-md border border-border bg-surface-2/40 font-mono text-xs leading-relaxed">
                {diff && diff.length > 0 ? (
                  diff.map((line, i) => (
                    <div
                      key={i}
                      className={
                        "flex gap-2 px-2 " +
                        (line.op === "add"
                          ? "bg-emerald-500/10 text-text"
                          : line.op === "del"
                            ? "bg-warn/10 text-text-muted line-through decoration-warn/40"
                            : "text-text-muted")
                      }
                    >
                      <span
                        aria-hidden
                        className={
                          "select-none " +
                          (line.op === "add"
                            ? "text-emerald-600 dark:text-emerald-400"
                            : line.op === "del"
                              ? "text-warn"
                              : "text-border-strong")
                        }
                      >
                        {line.op === "add" ? "+" : line.op === "del" ? "−" : " "}
                      </span>
                      <span className="whitespace-pre-wrap break-words">{line.text || " "}</span>
                    </div>
                  ))
                ) : (
                  <p className="px-2 py-4 text-center text-text-muted">
                    No changes from the previous version.
                  </p>
                )}
              </div>

              {snapshot.revisionNo === headRevisionNo ? (
                <p className="mt-3 text-right text-xs text-text-muted">This is the current version.</p>
              ) : editable ? (
                <div className="mt-3 flex justify-end">
                  <Button
                    variant="secondary"
                    size="sm"
                    loading={restoreBusy}
                    onClick={() => void restore(snapshot.revisionNo)}
                  >
                    Restore this version
                  </Button>
                </div>
              ) : (
                <p className="mt-3 text-right text-xs text-text-muted">
                  This draft is locked for review; restore is available only while it is a draft or in review.
                </p>
              )}
            </>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
