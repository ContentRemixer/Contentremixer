import { cx, CommentComposer, CommentThread, Button, Badge, AssignAgent } from "../../ui";
import type { Mentionable, MentionSpan } from "../../ui";
import { SparkleIcon, RefreshIcon } from "../../components/icons";
import { toAssignee, lifecycleChip, commentAssignableMentionables } from "./commentThreads";
import { timeAgo } from "./time";
import type { AgentRequest, Comment, Anchor, Assignee } from "./types";

// Comments rail for the B3 reader: the list of anchored comment threads plus,
// when the reader has a live selection, a composer to file a new one against it.
// Each comment is a thread (ISI-8264 WS4, spec §2): a root message with an
// ordered reply chain, resolve/reopen, and a single assignee (DevRel / Admin /
// Agent) set via the AssignAgent picker on the thread header (spec §4). When a
// thread is handed to an agent the status chip names it (spec §5); the richer
// working/replied lifecycle lights up once WS2 (ISI-8262) dispatches and links
// an AgentRequest — the chip set is seam-ready for a per-thread status field.

export interface CommentsRailProps {
  /** Root comment threads (each with an ordered `replies` chain). */
  comments: Comment[];
  /** Pending selection the composer will anchor a new comment to. */
  pendingAnchor: Anchor | null;
  /** Seed text the composer opens with (e.g. a pre-filled @mention). */
  composerSeed?: string;
  /** Agents + people the composers' `@` autocomplete and the assign picker
   * offer (plan §6 P2 / spec §4). */
  mentionables?: Mentionable[];
  activeCommentId: string | null;
  busy: boolean;
  /** Comment currently awaiting a resolve/reopen round-trip. */
  busyCommentId: string | null;
  /** Thread currently awaiting a reply post. */
  replyBusyId?: string | null;
  /** Thread currently awaiting an (un)assign round-trip. */
  assignBusyId?: string | null;
  /** Live agent-lifecycle state per thread, keyed by comment id: the
   * most-recent comment-linked AgentRequest (ISI-8262 WS2). Drives the §5
   * status chip. Absent/empty when no thread has been handed to an agent. */
  agentByComment?: Record<string, AgentRequest>;
  onFocus: (commentId: string) => void;
  onSubmit: (body: string, mentions: MentionSpan[]) => void;
  onCancelCompose: () => void;
  /** Request currently awaiting a re-run round-trip, keyed by request id. */
  rerunBusyId?: string | null;
  /** Toggle a comment's resolved flag (ISI-7821 P4). */
  onResolve: (commentId: string, resolved: boolean) => void;
  /** Post a reply onto a root thread (ISI-8264 WS4). */
  onReply: (commentId: string, body: string, mentions: MentionSpan[]) => void;
  /** Set (or, with null, clear) the thread assignee (ISI-8264 WS4, spec §4). */
  onAssign: (commentId: string, assignee: Assignee | null) => void;
  /** Re-run a FAILED agent run on a thread (ISI-8313, spec §5 / Mock 3): the
   * linked request re-enters `requested` and the consumer re-dispatches. */
  onRerun?: (requestId: string) => void;
}

// The assignee chip shown on a thread header: an agent is violet + sparkle (it
// becomes a task), a person is a neutral routing flag. The lifecycle word is
// kept minimal — "Assigned" — until WS2 surfaces a live AgentRequest status.
function AssigneeChip({ assignee }: { assignee: Assignee }) {
  if (assignee.kind === "agent") {
    return (
      <Badge tone="info" dot>
        <SparkleIcon size={11} /> {assignee.label}
      </Badge>
    );
  }
  return <Badge tone="neutral">{assignee.label}</Badge>;
}

// The agent-lifecycle state of an agent-assigned thread (spec §5 / Mock 3),
// aligned to the substrate scheduling phase of the linked AgentRequest:
// queued→Assigned, running→Agent working…, delivered→Replied, resolved→Resolved,
// error→Run failed. A running chip shows a spinner; the settled chips a static
// dot. Shown only pre-resolution — once WS2 auto-resolves the comment on deliver,
// the CommentThread's Resolved/Reopen footer takes over.
function LifecycleBadge({ req }: { req: AgentRequest }) {
  const chip = lifecycleChip(req);
  if (!chip) return null;
  return (
    <Badge tone={chip.tone} dot={!chip.busy}>
      {chip.busy ? <RefreshIcon size={11} className="animate-spin" /> : null}
      {chip.label}
    </Badge>
  );
}

// Compose the thread-header status: the assignee identity, plus the live agent
// lifecycle chip when a thread was handed to an agent and is still open.
function threadStatus(c: Comment, req: AgentRequest | undefined) {
  if (!c.assignee && !req) return undefined;
  return (
    <span className="flex flex-wrap items-center gap-1">
      {c.assignee ? <AssigneeChip assignee={c.assignee} /> : null}
      {req && !c.resolved ? <LifecycleBadge req={req} /> : null}
    </span>
  );
}

export function CommentsRail({
  comments,
  pendingAnchor,
  composerSeed = "",
  mentionables,
  activeCommentId,
  busy,
  busyCommentId,
  replyBusyId,
  assignBusyId,
  rerunBusyId,
  agentByComment,
  onFocus,
  onSubmit,
  onCancelCompose,
  onResolve,
  onReply,
  onAssign,
  onRerun,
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
          No comments yet. Select text in the document to comment on a passage, or add a general note below.
        </p>
      ) : null}

      {comments.map((c) => {
        // A body edit deleted or rewrote the span this comment pinned to and the
        // remap engine couldn't relocate it (ISI-8180 S2). The thread is kept but
        // no longer points anywhere in the body — mark it and drop "Jump to text".
        const stale = Boolean(c.anchor.stale);
        // The linked agent run, if any. A `failed` run offers a Re-run action in
        // the thread footer (ISI-8313, spec §5 / Mock 3): re-dispatch THIS row.
        const req = agentByComment?.[c.id];
        const canRerun = Boolean(onRerun) && req?.status === "failed" && !c.resolved;
        // The thread = root message + its ordered reply chain (ISI-8264 WS4).
        const items = [
          {
            id: c.id,
            author: { name: c.author, isAgent: false },
            body: c.body,
            timeLabel: timeAgo(c.createdAt),
          },
          ...(c.replies ?? []).map((r) => ({
            id: r.id,
            author: { name: r.author, isAgent: false },
            body: r.body,
            timeLabel: timeAgo(r.createdAt),
          })),
        ];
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
              busy={replyBusyId === c.id || busyCommentId === c.id}
              className={cx("w-full", stale && "opacity-70")}
              comments={items}
              mentionables={mentionables}
              statusChip={threadStatus(c, req)}
              footerAction={
                canRerun && req ? (
                  <Button
                    variant="secondary"
                    size="sm"
                    disabled={rerunBusyId === req.id}
                    onClick={() => onRerun?.(req.id)}
                  >
                    Re-run
                  </Button>
                ) : undefined
              }
              // Re-assignment is allowed while a thread is open (spec §4); once
              // resolved the picker is hidden to keep the closed card tidy.
              assignControl={
                c.resolved ? undefined : (
                  <AssignAgent
                    assignees={commentAssignableMentionables(mentionables ?? [])}
                    selectedId={c.assignee?.ref}
                    busy={assignBusyId === c.id}
                    label="Assign"
                    onAssign={(a) => onAssign(c.id, toAssignee(a))}
                  />
                )
              }
              onReply={
                c.resolved ? undefined : (body, mentions) => onReply(c.id, body, mentions)
              }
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
