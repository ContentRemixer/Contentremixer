import { cx, CommentComposer, CommentThread, Button } from "../../ui";
import type { Mentionable, MentionSpan } from "../../ui";
import { timeAgo } from "./time";
import type { Comment, Anchor } from "./types";

// Comments rail for the B3 reader: the list of anchored inline comments plus,
// when the reader has a live selection, a composer to file a new one against it.
// Comments are standalone anchored notes (no replies — peer-review threads
// cover discussion); each can be resolved/reopened individually (ISI-7821 P4).

export interface CommentsRailProps {
  comments: Comment[];
  /** Pending selection the composer will anchor a new comment to. */
  pendingAnchor: Anchor | null;
  /** Seed text the composer opens with (e.g. a pre-filled @mention). */
  composerSeed?: string;
  /** Agents + people the composer's `@` autocomplete offers (plan §6 P2). */
  mentionables?: Mentionable[];
  activeCommentId: string | null;
  busy: boolean;
  /** Comment currently awaiting a resolve/reopen round-trip. */
  busyCommentId: string | null;
  onFocus: (commentId: string) => void;
  onSubmit: (body: string, mentions: MentionSpan[]) => void;
  onCancelCompose: () => void;
  /** Toggle a comment's resolved flag (ISI-7821 P4). */
  onResolve: (commentId: string, resolved: boolean) => void;
}

export function CommentsRail({
  comments,
  pendingAnchor,
  composerSeed = "",
  mentionables,
  activeCommentId,
  busy,
  busyCommentId,
  onFocus,
  onSubmit,
  onCancelCompose,
  onResolve,
}: CommentsRailProps) {
  return (
    <div className="flex flex-col gap-3">
      {pendingAnchor ? (
        <div className="rounded-lg border border-accent/40 bg-surface-raised p-3 shadow-card">
          {pendingAnchor.quote ? (
            <p className="mb-2 line-clamp-2 border-l-2 border-accent/50 pl-2 text-xs italic text-text-muted">
              “{pendingAnchor.quote}”
            </p>
          ) : null}
          <CommentComposer
            // Remount when the seed changes so a freshly picked menu action
            // re-seeds the box even if the composer is already open.
            key={`${pendingAnchor.start}:${composerSeed}`}
            autoFocus
            initialValue={composerSeed}
            mentionables={mentionables}
            submitLabel="Comment"
            busy={busy}
            onSubmit={onSubmit}
            onCancel={onCancelCompose}
          />
        </div>
      ) : null}

      {comments.length === 0 && !pendingAnchor ? (
        <p className="rounded-lg border border-dashed border-border px-4 py-8 text-center text-sm text-text-muted">
          No comments yet. Select text in the document to add one.
        </p>
      ) : null}

      {comments.map((c) => {
        // A body edit deleted or rewrote the span this comment pinned to and the
        // remap engine couldn't relocate it (ISI-8180 S2). The thread is kept but
        // no longer points anywhere in the body — mark it and drop "Jump to text".
        const stale = Boolean(c.anchor.stale);
        return (
          <div
            key={c.id}
            className={cx(
              "rounded-lg transition-shadow",
              activeCommentId === c.id && "ring-2 ring-accent/50",
            )}
          >
            {stale ? (
              <p className="mb-1 inline-flex items-center gap-1 rounded-md bg-warn/10 px-2 py-0.5 text-[11px] font-medium text-warn">
                Comment on edited/removed text
              </p>
            ) : null}
            <CommentThread
              quote={c.anchor.quote}
              resolved={c.resolved}
              busy={busyCommentId === c.id}
              className={cx("w-full", stale && "opacity-70")}
              comments={[
                {
                  id: c.id,
                  author: { name: c.author, isAgent: false },
                  body: c.body,
                  timeLabel: timeAgo(c.createdAt),
                },
              ]}
              onResolve={c.resolved ? undefined : () => onResolve(c.id, true)}
              onReopen={c.resolved ? () => onResolve(c.id, false) : undefined}
            />
            {stale ? null : (
              <div className="mt-1 px-1">
                <Button variant="ghost" size="sm" onClick={() => onFocus(c.id)}>
                  Jump to text
                </Button>
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}
