import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useParams, Link } from "react-router-dom";
import {
  cx,
  Badge,
  Button,
  Input,
  Textarea,
  Dialog,
  DialogContent,
  DialogBody,
  DialogFooter,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
  ReviewPanel,
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
  useToast,
} from "../../ui";
import type { BadgeTone, Mentionable, MentionSpan, ReviewEntry } from "../../ui";
import {
  ChevronRightIcon,
  CommentIcon,
  ContentIcon,
  CopyIcon,
  LayersIcon,
  SparkleIcon,
} from "../../components/icons";
import { FullScreenLoader, Spinner } from "../../components/Loader";
import { ApiError } from "../../app/api";
import { contentApi } from "./api";
import { renderMarkdown, offsetFromPoint } from "./markdown";
import type { Highlight } from "./markdown";
import { CommentsRail } from "./CommentsRail";
import { HistoryRail } from "./HistoryRail";
import { ReviewThreadList } from "./ReviewThreadList";
import { ScrubFindingsPanel } from "./ScrubFindingsPanel";
import { IllustrationList } from "./IllustrationList";
import { PriorWorkPanel } from "./PriorWorkPanel";
import { RequestIllustrationDialog } from "./RequestIllustrationDialog";
import { InsertDesignDialog } from "./InsertDesignDialog";
import type { InsertPlacement } from "./InsertDesignDialog";
import { RequestChangesDialog } from "./RequestChangesDialog";
import { insertImageIntoBody, insertVideoIntoBody } from "./insertImage";
import { appendReply, applyRootUpdate, agentRequestsByComment } from "./commentThreads";
import { isActiveRun, reworkInFlight } from "./inflight";
import { contentStatuses, findingBlocks, isVideoMime, originLabel, originUrl } from "./types";
import type {
  Anchor,
  Assignee,
  Comment,
  Content,
  ContentStatus,
  IllustrationRequest,
  IllustrationStatus,
  Revision,
  ReviewThread,
  ReviewVerdict as ReviewVerdictRecord,
} from "./types";
import { timeAgo } from "./time";

const statusMeta: Record<ContentStatus, { label: string; tone: BadgeTone }> = {
  draft: { label: "Draft", tone: "neutral" },
  in_review: { label: "In review", tone: "warning" },
  approved: { label: "Approved", tone: "success" },
  published: { label: "Published", tone: "primary" },
};

// Source badge (C4): how the draft entered /content. Empty reads as manual.
const sourceMeta: Record<"manual" | "recycle", { label: string; tone: BadgeTone }> = {
  manual: { label: "Manual", tone: "neutral" },
  recycle: { label: "Recycled", tone: "accent" },
};

interface Selection {
  anchor: Anchor;
  top: number;
  left: number;
}

// Right-click context menu pinned to the viewport point the reviewer clicked.
// It operates on the selection anchor captured at open time (M1, plan §6 P1).
interface ContextMenuState {
  anchor: Anchor;
  x: number;
  y: number;
}

export function ContentDetailPage() {
  const { id = "" } = useParams();
  const { toast } = useToast();
  const readerRef = useRef<HTMLDivElement>(null);
  const editorRef = useRef<HTMLTextAreaElement>(null);

  const [content, setContent] = useState<Content | null>(null);
  const [comments, setComments] = useState<Comment[]>([]);
  const [reviews, setReviews] = useState<ReviewThread[]>([]);
  const [verdicts, setVerdicts] = useState<ReviewVerdictRecord[]>([]);
  const [illustrations, setIllustrations] = useState<IllustrationRequest[]>([]);
  // Revision history (ISI-8182 S4): metadata-only list, newest-first. Bodies
  // and diffs are fetched lazily by the History rail when a revision is opened.
  const [revisions, setRevisions] = useState<Revision[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);

  // Edit mode (ISI-8181 S3): the read-only reader toggles into a markdown
  // editor seeded from bodyMd. Status-gated (editable only in draft/in_review)
  // and CAS-guarded on save; a 409 opens the reload-prompt dialog so a second
  // concurrent saver never silently clobbers the first.
  const [editing, setEditing] = useState(false);
  const [draftBody, setDraftBody] = useState("");
  const [saveBusy, setSaveBusy] = useState(false);
  const [conflict, setConflict] = useState(false);

  // ISI-8258: the edit-mode editor auto-grows to the document's height so the
  // whole draft is visible at once (no cramped inner scrollbar). Keyed on
  // draftBody and editing: fires when the editor mounts and on every keystroke.
  useLayoutEffect(() => {
    const el = editorRef.current;
    if (!editing || !el) return;
    el.style.height = "auto";
    el.style.height = `${el.scrollHeight}px`;
  }, [draftBody, editing]);

  const [tab, setTab] = useState("comments");
  // Source↔generated compare (ISI-8056/B2): off by default so the single-pane
  // annotated reader is unchanged until a reviewer opts in. Only offered when
  // the draft carries a captured source body.
  const [compareSource, setCompareSource] = useState(false);
  const [activeCommentId, setActiveCommentId] = useState<string | null>(null);
  const [selection, setSelection] = useState<Selection | null>(null);
  const [menu, setMenu] = useState<ContextMenuState | null>(null);
  const [pendingAnchor, setPendingAnchor] = useState<Anchor | null>(null);
  // Seed text the comment composer opens with — pre-fills a pending @mention
  // for the "Request content here" / "Ask an agent…" stubs (full UX in P2).
  const [composerSeed, setComposerSeed] = useState("");
  const [illusAnchor, setIllusAnchor] = useState<Anchor | undefined>(undefined);
  const [illusOpen, setIllusOpen] = useState(false);
  // Agents + people the composer's `@` autocomplete offers (plan §6 P2).
  const [mentionables, setMentionables] = useState<Mentionable[]>([]);
  // A directory-load failure must be observable, not silently swallowed: an
  // empty popover from a failed fetch is otherwise indistinguishable from
  // "working but no matches" (ISI-8205). null = ok; set = the last load failed.
  const [mentionablesError, setMentionablesError] = useState<string | null>(null);

  const [commentBusy, setCommentBusy] = useState(false);
  const [busyCommentId, setBusyCommentId] = useState<string | null>(null);
  const [replyBusyId, setReplyBusyId] = useState<string | null>(null);
  const [assignBusyId, setAssignBusyId] = useState<string | null>(null);
  const [busyThreadId, setBusyThreadId] = useState<string | null>(null);
  const [reviewCreating, setReviewCreating] = useState(false);
  const [illusBusyId, setIllusBusyId] = useState<string | null>(null);
  // Insert-into-draft (ISI-8210): the design being embedded (null = dialog
  // closed) and the in-flight save flag for its CAS write.
  const [insertReq, setInsertReq] = useState<IllustrationRequest | null>(null);
  const [insertBusy, setInsertBusy] = useState(false);
  // Request-changes (ISI-8233 WS3): the delivered design being sent back for
  // rework (null = dialog closed). The in-flight flag reuses illusBusyId so the
  // card's actions disable together while the PATCH is in flight.
  const [changesReq, setChangesReq] = useState<IllustrationRequest | null>(null);
  const [statusBusy, setStatusBusy] = useState(false);
  const [waiveBusyIndex, setWaiveBusyIndex] = useState<number | null>(null);
  const [publishBusy, setPublishBusy] = useState(false);
  const [activeFindingIndex, setActiveFindingIndex] = useState<number | null>(null);

  // Publish-target binding (ISI-7971). Seeded from the loaded document; a draft
  // is PR-eligible — approvable onto C3's PR path — only once both are set.
  const [targetRepo, setTargetRepo] = useState("");
  const [targetPath, setTargetPath] = useState("");
  const [targetBusy, setTargetBusy] = useState(false);

  const reload = useCallback(async () => {
    setLoading(true);
    setLoadError(null);
    try {
      const doc = await contentApi.get(id);
      setContent(doc);
      setTargetRepo(doc.targetRepo ?? "");
      setTargetPath(doc.targetPath ?? "");
      // Collaboration data is best-effort; a failure here shouldn't blank the
      // reader. Each list defaults to [] on error.
      const [cs, rs, ir, rv, vd] = await Promise.all([
        contentApi.listComments(id).catch(() => [] as Comment[]),
        contentApi.listReviews(id).catch(() => [] as ReviewThread[]),
        contentApi.listIllustrationRequests(id).catch(() => [] as IllustrationRequest[]),
        contentApi.listRevisions(id).catch(() => [] as Revision[]),
        contentApi.listVerdicts(id).catch(() => [] as ReviewVerdictRecord[]),
      ]);
      setComments(cs);
      setReviews(rs);
      setIllustrations(ir);
      setRevisions(rv);
      setVerdicts(vd);
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) {
        setLoadError("not-found");
      } else if (err instanceof ApiError && err.status === 403) {
        setLoadError("forbidden");
      } else {
        setLoadError(err instanceof ApiError ? err.message : "Failed to load content.");
      }
    } finally {
      setLoading(false);
    }
  }, [id]);

  useEffect(() => {
    void reload();
  }, [reload]);

  // Rework/delivery progress polling (ISI-8296). A design request sits in a
  // non-terminal state ("requested" → "in_progress") while the fulfillment
  // consumer runs the agent — on first delivery and, after Request changes
  // (ISI-8233), on each rework round (~30s+ later). The consumer then flips the
  // request to "delivered" and posts a new asset + comment. Without polling the
  // user sees nothing until a manual reload, so a rework reads as "nothing
  // happened" and a "failed" exhaustion stays silent. Refresh the requests (and
  // comments, which carry the agent's new note) while any request is working;
  // the effect keys off a derived boolean so a settled queue stops the timer.
  // Mirrors the scrape-job polling in PersonaSourcesPanel.
  const illusWorking = illustrations.some((r) => isActiveRun(r.status));
  useEffect(() => {
    if (!illusWorking) return;
    const timer = window.setInterval(() => {
      void Promise.allSettled([
        contentApi.listIllustrationRequests(id),
        contentApi.listComments(id),
      ]).then(([ir, cs]) => {
        if (ir.status === "fulfilled") setIllustrations(ir.value);
        if (cs.status === "fulfilled") setComments(cs.value);
      });
    }, 5000);
    return () => window.clearInterval(timer);
  }, [illusWorking, id]);

  // Load the @mention directory the comment/review composers source. A failure
  // is surfaced and retryable (ISI-8205) rather than silently swallowed — the
  // old silent catch made an empty popover look identical whether the fetch
  // failed or the directory was simply empty.
  const loadDirectory = useCallback(() => {
    let live = true;
    contentApi
      .mentionDirectory()
      .then((d) => {
        if (!live) return;
        const map = (
          e: { id: string; name: string; role?: string; produces?: "text" | "media" },
          isAgent: boolean,
        ): Mentionable => ({
          id: e.id,
          name: e.name,
          role: e.role,
          isAgent,
          produces: e.produces,
        });
        setMentionables([
          ...d.agents.map((a) => map(a, true)),
          ...d.people.map((p) => map(p, false)),
        ]);
        setMentionablesError(null);
      })
      .catch((err) => {
        if (!live) return;
        console.error("mention directory failed to load", err);
        setMentionables([]);
        setMentionablesError(err instanceof ApiError ? err.message : "Couldn’t load the @mention directory.");
      });
    return () => {
      live = false;
    };
  }, []);

  useEffect(() => loadDirectory(), [loadDirectory]);

  // Reset the compare toggle when navigating between documents so it doesn't
  // carry over to a draft that may have no captured source (ISI-8056/B2 review).
  useEffect(() => {
    setCompareSource(false);
    setEditing(false);
    setConflict(false);
  }, [id]);

  // Highlights are derived from the anchored comments plus the live selection
  // the author is about to comment on.
  const highlights = useMemo<Highlight[]>(() => {
    // A comment whose anchor went stale (its quoted span was edited away,
    // ISI-8180 S2) has no valid place in the current body — skip the reader
    // highlight and surface it as orphaned in the rail instead.
    const hs: Highlight[] = comments
      .filter((c) => !c.anchor.stale)
      .map((c) => ({
        start: c.anchor.start,
        end: c.anchor.end,
        commentId: c.id,
        active: c.id === activeCommentId,
        resolved: c.resolved,
      }));
    // Scrub findings with a local anchor render as warn-tinted annotations
    // (C4). A waived finding is shown resolved (dotted) rather than tinted.
    (content?.scrubFindings ?? []).forEach((f, i) => {
      if (!f.anchor) return;
      hs.push({
        start: f.anchor.start,
        end: f.anchor.end,
        commentId: `finding:${i}`,
        tone: "finding",
        active: i === activeFindingIndex,
        resolved: f.waived,
      });
    });
    if (pendingAnchor) {
      hs.push({ start: pendingAnchor.start, end: pendingAnchor.end, commentId: "__pending__", active: true });
    }
    return hs;
  }, [comments, activeCommentId, pendingAnchor, content?.scrubFindings, activeFindingIndex]);

  const body = useMemo(
    () =>
      content
        ? renderMarkdown(content.bodyMd, {
            highlights,
            onMarkClick: (commentId) => {
              if (commentId === "__pending__") return;
              if (commentId.startsWith("finding:")) {
                setActiveFindingIndex(Number(commentId.slice("finding:".length)));
                setTab("review");
                return;
              }
              setActiveCommentId(commentId);
              setTab("comments");
            },
          })
        : null,
    [content, highlights],
  );

  // The captured source text, rendered read-only (no annotations: comments and
  // scrub findings anchor into the GENERATED bodyMd, not the source). ISI-8056/B2.
  const sourceBody = useMemo(
    () =>
      content?.sourceMd ? renderMarkdown(content.sourceMd, { highlights: [] }) : null,
    [content?.sourceMd],
  );

  // Resolve the live reader selection to a bodyMd anchor plus its screen rect.
  // Offsets index the raw markdown (the W4 Anchor contract). We resolve the
  // Range's start/end directly to absolute offsets via the data-off markers the
  // renderer emits (offsetFromPoint), then derive the quote from bodyMd.slice —
  // immune to the rendering divergence that broke indexOf(sel.toString()) once a
  // selection crossed inline formatting, a link, or a line break (ISI-8128).
  const anchorFromSelection = useCallback((): { anchor: Anchor; rect: DOMRect } | null => {
    if (!content || !readerRef.current) return null;
    const sel = window.getSelection();
    if (!sel || sel.isCollapsed || sel.rangeCount === 0) return null;
    const range = sel.getRangeAt(0);
    const root = readerRef.current;
    if (!root.contains(range.startContainer) || !root.contains(range.endContainer)) return null;
    const a = offsetFromPoint(root, range.startContainer, range.startOffset);
    const b = offsetFromPoint(root, range.endContainer, range.endOffset);
    if (a === null || b === null) return null;
    const start = Math.min(a, b);
    const end = Math.max(a, b);
    if (end <= start) return null;
    const quote = content.bodyMd.slice(start, end);
    if (!quote.trim()) return null;
    return { anchor: { start, end, quote }, rect: range.getBoundingClientRect() };
  }, [content]);

  // Hover/keyboard affordance: show the floating toolbar over the selection.
  const onMouseUp = useCallback(() => {
    const hit = anchorFromSelection();
    if (!hit || !readerRef.current) {
      setSelection(null);
      return;
    }
    const crect = readerRef.current.getBoundingClientRect();
    setSelection({
      anchor: hit.anchor,
      top: hit.rect.top - crect.top,
      left: hit.rect.left - crect.left + hit.rect.width / 2,
    });
  }, [anchorFromSelection]);

  // Primary gesture (M1): right-click a selection → menu at the cursor. With no
  // valid selection we fall through to the browser's native context menu.
  const onContextMenu = useCallback(
    (e: React.MouseEvent) => {
      const hit = anchorFromSelection();
      if (!hit) return;
      e.preventDefault();
      setSelection(null);
      setMenu({ anchor: hit.anchor, x: e.clientX, y: e.clientY });
    },
    [anchorFromSelection],
  );

  function clearSelection() {
    window.getSelection()?.removeAllRanges();
    setSelection(null);
  }

  // Menu/toolbar actions all operate on a resolved anchor. Each closes the
  // transient surfaces (menu + floating toolbar) before opening its target.
  function startComment(anchor: Anchor, seed = "") {
    setComposerSeed(seed);
    setPendingAnchor(anchor);
    setTab("comments");
    setMenu(null);
    clearSelection();
  }

  function startIllustration(anchor?: Anchor) {
    setIllusAnchor(anchor);
    setIllusOpen(true);
    setMenu(null);
    clearSelection();
  }

  async function copyQuote(anchor: Anchor) {
    setMenu(null);
    const text = anchor.quote ?? content?.bodyMd.slice(anchor.start, anchor.end) ?? "";
    try {
      await navigator.clipboard.writeText(text);
      toast({ tone: "success", title: "Copied to clipboard" });
    } catch {
      toast({ tone: "warning", title: "Couldn't copy", description: "Clipboard is unavailable." });
    }
    clearSelection();
  }

  async function submitComment(text: string, mentions: MentionSpan[]) {
    if (!pendingAnchor) return;
    setCommentBusy(true);
    try {
      const created = await contentApi.addComment(id, {
        body: text,
        anchor: pendingAnchor,
        mentions: mentions.length > 0 ? mentions : undefined,
      });
      setComments((prev) => [...prev, created]);
      setPendingAnchor(null);
      setComposerSeed("");
      setActiveCommentId(created.id);
    } catch (err) {
      toast({
        tone: "warning",
        title: "Could not add comment",
        description: err instanceof ApiError ? err.message : "Please try again.",
      });
    } finally {
      setCommentBusy(false);
    }
  }

  async function resolveComment(commentId: string, resolved: boolean) {
    setBusyCommentId(commentId);
    try {
      const updated = await contentApi.resolveComment(id, commentId, resolved);
      // resolveComment returns the root without its reply chain; preserve the
      // locally-nested replies so resolving/reopening never drops them.
      setComments((prev) => applyRootUpdate(prev, updated));
    } catch (err) {
      toast({ tone: "warning", title: "Could not update comment", description: errMsg(err) });
    } finally {
      setBusyCommentId(null);
    }
  }

  // Post a reply onto a root comment thread (ISI-8264 WS4). The server inherits
  // the root's anchor; the returned reply is nested into the root's reply chain
  // so the thread re-renders without a full reload.
  async function replyComment(commentId: string, text: string, mentions: MentionSpan[]) {
    setReplyBusyId(commentId);
    try {
      const reply = await contentApi.replyComment(
        id,
        commentId,
        text,
        mentions.length > 0 ? mentions : undefined,
      );
      setComments((prev) => appendReply(prev, commentId, reply));
    } catch (err) {
      toast({ tone: "warning", title: "Could not post reply", description: errMsg(err) });
    } finally {
      setReplyBusyId(null);
    }
  }

  // Set (or, with a null assignee, clear) a comment thread's assignee (ISI-8264
  // WS4, spec §4). Assigning an agent is the hook WS2 dispatches an AgentRequest
  // on; here WS4 only persists the assignee and reflects it on the thread.
  async function assignComment(commentId: string, assignee: Assignee | null) {
    setAssignBusyId(commentId);
    try {
      const updated = await contentApi.assignComment(id, commentId, assignee);
      // Preserve the locally-nested reply chain: the assign endpoint returns the
      // root without its replies populated.
      setComments((prev) => applyRootUpdate(prev, updated));
    } catch (err) {
      toast({ tone: "warning", title: "Could not assign comment", description: errMsg(err) });
    } finally {
      setAssignBusyId(null);
    }
  }

  async function replyReview(threadId: string, text: string) {
    setBusyThreadId(threadId);
    try {
      const updated = await contentApi.addReview(id, { threadId, body: text });
      setReviews((prev) => prev.map((t) => (t.id === updated.id ? updated : t)));
    } catch (err) {
      toast({ tone: "warning", title: "Could not post reply", description: errMsg(err) });
    } finally {
      setBusyThreadId(null);
    }
  }

  async function resolveReview(threadId: string) {
    setBusyThreadId(threadId);
    try {
      const updated = await contentApi.resolveReview(id, threadId);
      setReviews((prev) => prev.map((t) => (t.id === updated.id ? updated : t)));
    } catch (err) {
      toast({ tone: "warning", title: "Could not resolve thread", description: errMsg(err) });
    } finally {
      setBusyThreadId(null);
    }
  }

  async function createReview(subject: string, text: string) {
    setReviewCreating(true);
    try {
      const created = await contentApi.addReview(id, { subject, body: text });
      setReviews((prev) => [...prev, created]);
    } catch (err) {
      toast({ tone: "warning", title: "Could not start thread", description: errMsg(err) });
    } finally {
      setReviewCreating(false);
    }
  }

  // ISI-8280: persist the reviewer's verdict (no longer a façade). The POST
  // returns the refreshed latest-per-reviewer set, so the panel re-renders
  // without a second fetch. A failure is surfaced but does not block the doc-
  // status side-effect below.
  async function submitVerdict(verdict: string, note: string) {
    try {
      const next = await contentApi.submitVerdict(id, { verdict, note });
      setVerdicts(next);
    } catch (err) {
      toast({ tone: "warning", title: "Could not record verdict", description: errMsg(err) });
    }
  }

  async function updateIllustration(reqId: string, status: IllustrationStatus) {
    setIllusBusyId(reqId);
    try {
      const updated = await contentApi.updateIllustration(reqId, { status });
      setIllustrations((prev) => prev.map((r) => (r.id === updated.id ? updated : r)));
    } catch (err) {
      toast({ tone: "warning", title: "Could not update request", description: errMsg(err) });
    } finally {
      setIllusBusyId(null);
    }
  }

  // Request-changes (ISI-8233 WS3): send a delivered design back for rework.
  // PATCH delivered→requested carrying the feedback note (ISI-8230 WS1); the
  // fulfillment consumer re-claims the request and the agent re-delivers. Owner-
  // only is enforced server-side (mirrors Accept/Cancel). On error the toast
  // fires and the dialog stays open so the note is not lost.
  async function requestChanges(reqId: string, feedback: string) {
    setIllusBusyId(reqId);
    try {
      const updated = await contentApi.updateIllustration(reqId, {
        status: "requested",
        feedback,
      });
      setIllustrations((prev) => prev.map((r) => (r.id === updated.id ? updated : r)));
      setChangesReq(null);
    } catch (err) {
      toast({ tone: "warning", title: "Could not request changes", description: errMsg(err) });
    } finally {
      setIllusBusyId(null);
    }
  }

  // Insert-into-draft (ISI-8210, spec §2.3): embed an accepted/delivered design
  // as a block in bodyMd. An image delivers a markdown image token; a Video
  // Creator asset (video/*, ISI-8366 WS-7) delivers a raw `<video>` block, since
  // markdown has no video embed. Placement "anchor" lands the block at the end of
  // the line containing the request's anchor.end; "end" appends.
  async function doInsert(alt: string, placement: InsertPlacement) {
    if (!content || !insertReq?.assetUrl) return;
    const req = insertReq;
    const assetUrl = insertReq.assetUrl;
    const video = isVideoMime(req.assetMime);
    const insert = video ? insertVideoIntoBody : insertImageIntoBody;
    const noun = video ? "Video" : "Image";
    // Offset to anchor at: the request anchor's end for "anchor" placement (only
    // offered for a live anchor), else null = append at end of draft.
    const at =
      placement === "anchor" && req.anchor && req.anchor.stale !== true ? req.anchor.end : null;

    // Mid-edit: fold the asset into the editor's unsaved text so the author's
    // edits and the asset both persist on their next Save — never clobber them.
    if (editing) {
      setDraftBody((prev) => insert(prev, alt, assetUrl, at));
      setInsertReq(null);
      toast({ tone: "success", title: `${noun} added — save the draft to keep it.` });
      return;
    }

    setInsertBusy(true);
    try {
      const nextBody = insert(content.bodyMd, alt, assetUrl, at);
      // Same CAS path as saveBody (ISI-8181): echo updatedAt so a concurrent
      // writer gets 409, not a silent clobber. The write remaps comment/finding
      // anchors past the insertion point in the same tx (ISI-8180 S2).
      const updated = await contentApi.update(id, {
        bodyMd: nextBody,
        expectUpdatedAt: content.updatedAt,
      });
      setContent(updated);
      const [cs, rv] = await Promise.all([
        contentApi.listComments(id).catch(() => comments),
        contentApi.listRevisions(id).catch(() => revisions),
      ]);
      setComments(cs);
      setRevisions(rv);
      setInsertReq(null);
      toast({ tone: "success", title: `${noun} inserted into draft.` });
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        // Row moved under us — close the insert dialog and reuse the reload prompt.
        setInsertReq(null);
        setConflict(true);
      } else {
        toast({ tone: "warning", title: `Could not insert ${noun.toLowerCase()}`, description: errMsg(err) });
      }
    } finally {
      setInsertBusy(false);
    }
  }

  async function saveTarget() {
    if (!content) return;
    setTargetBusy(true);
    try {
      const updated = await contentApi.update(id, {
        targetRepo: targetRepo.trim(),
        targetPath: targetPath.trim(),
      });
      setContent(updated);
      setTargetRepo(updated.targetRepo ?? "");
      setTargetPath(updated.targetPath ?? "");
      toast({ tone: "success", title: "Publish target saved" });
    } catch (err) {
      toast({ tone: "warning", title: "Could not save target", description: errMsg(err) });
    } finally {
      setTargetBusy(false);
    }
  }

  // Enter edit mode: seed the editor from the live body and drop any transient
  // annotation surfaces (a pending comment/selection makes no sense mid-edit).
  function startEdit() {
    if (!content) return;
    setDraftBody(content.bodyMd);
    setPendingAnchor(null);
    setComposerSeed("");
    clearSelection();
    setMenu(null);
    setEditing(true);
  }

  async function saveBody() {
    if (!content) return;
    setSaveBusy(true);
    try {
      // CAS on updatedAt (ISI-8181 S3): echo the value we loaded so a second
      // saver whose row already moved gets 409, not a silent clobber.
      const updated = await contentApi.update(id, {
        bodyMd: draftBody,
        expectUpdatedAt: content.updatedAt,
      });
      setContent(updated);
      // Comment + finding anchors were remapped in the same write (ISI-8180 S2):
      // findings ride on `updated`; comments are separate rows, so re-fetch to
      // pick up their shifted offsets and any new stale flags.
      const cs = await contentApi.listComments(id).catch(() => comments);
      setComments(cs);
      // The save captured a new head revision (ISI-8179) — refresh the list so
      // the History tab shows it without a full page reload.
      const rv = await contentApi.listRevisions(id).catch(() => revisions);
      setRevisions(rv);
      setEditing(false);
      toast({ tone: "success", title: "Draft saved" });
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        // The row moved under us — keep the editor (and the author's text) and
        // prompt a reload rather than overwriting the other save.
        setConflict(true);
      } else {
        toast({ tone: "warning", title: "Could not save draft", description: errMsg(err) });
      }
    } finally {
      setSaveBusy(false);
    }
  }

  async function changeStatus(next: ContentStatus) {
    if (!content || next === content.status) return;
    // PR-eligibility (ISI-7971): approving hands the draft to C3's PR path, so
    // it must name a target first. The server enforces this too (400); the
    // client guard turns that into a clear, pre-emptive message.
    if (next === "approved" && !(content.targetRepo && content.targetPath)) {
      toast({
        tone: "warning",
        title: "Set a publish target first",
        description: "A draft needs a target repo and path before it can be approved.",
      });
      return;
    }
    setStatusBusy(true);
    try {
      const updated = await contentApi.update(id, { status: next });
      setContent(updated);
      toast({ tone: "success", title: `Moved to ${statusMeta[next].label}` });
    } catch (err) {
      toast({ tone: "warning", title: "Could not change status", description: errMsg(err) });
    } finally {
      setStatusBusy(false);
    }
  }

  async function waiveFinding(index: number, rule: string) {
    setWaiveBusyIndex(index);
    try {
      const updated = await contentApi.waiveFinding(id, { index, rule });
      setContent(updated);
    } catch (err) {
      toast({ tone: "warning", title: "Could not waive finding", description: errMsg(err) });
    } finally {
      setWaiveBusyIndex(null);
    }
  }

  async function publishDraft() {
    if (!content) return;
    setPublishBusy(true);
    try {
      const res = await contentApi.publish(id);
      // Reflect the terminal state locally without a full reload flash.
      setContent((prev) => (prev ? { ...prev, status: "published", prUrl: res.prUrl } : prev));
      toast({
        tone: "success",
        title: res.idempotent ? "Already published" : "Published — PR opened",
        description: res.prUrl,
      });
    } catch (err) {
      // 409 = scrub gate still blocks; 400 = no publish target; surface verbatim.
      toast({ tone: "warning", title: "Could not publish", description: errMsg(err) });
    } finally {
      setPublishBusy(false);
    }
  }

  // Restore (ISI-8182 S4): the History rail already wrote the snapshot back as a
  // new head and hands us the updated draft. Reflect the restored body in the
  // editor, re-fetch comments (their anchors were remapped onto the restored
  // body by S2's engine), and refresh the revision list to show the new head.
  async function onRevisionRestored(updated: Content) {
    setContent(updated);
    if (editing) setDraftBody(updated.bodyMd);
    const [cs, rv] = await Promise.all([
      contentApi.listComments(id).catch(() => comments),
      contentApi.listRevisions(id).catch(() => revisions),
    ]);
    setComments(cs);
    setRevisions(rv);
  }

  if (loading) return <FullScreenLoader label="Loading document…" />;

  if (loadError) {
    const copy =
      loadError === "not-found"
        ? { title: "Document not found", body: "It may have been removed." }
        : loadError === "forbidden"
          ? { title: "Not authorized", body: "You don't have access to this document." }
          : { title: "Couldn't load document", body: loadError };
    return (
      <section className="mx-auto max-w-md py-16 text-center">
        <h1 className="text-lg font-semibold text-text">{copy.title}</h1>
        <p className="mt-2 text-sm text-text-muted">{copy.body}</p>
        <div className="mt-4 flex justify-center gap-2">
          <Button variant="secondary" onClick={() => void reload()}>
            Retry
          </Button>
          <Link
            to="/content"
            className="inline-flex h-10 items-center rounded-md px-4 text-sm font-medium text-text-muted hover:bg-surface-2 hover:text-text"
          >
            Back to content
          </Link>
        </div>
      </section>
    );
  }

  if (!content) return null;
  const meta = statusMeta[content.status];
  const source = sourceMeta[content.source === "recycle" ? "recycle" : "manual"];
  // Provenance (ISI-8056/B2): the stored Origin is rendered as a GitHub deep
  // link so a reviewer can trace the draft back to its source issue.
  const origin = content.origin;
  const originHref = origin ? originUrl(origin) : null;
  // The captured source body powers the side-by-side compare. When absent
  // (manual drafts, or recycle drafts deposited before capture by B1) the
  // compare toggle is not offered and the provenance block explains why.
  const hasSource = Boolean(content.sourceMd && content.sourceMd.trim());
  const showCompare = compareSource && hasSource;
  const findings = content.scrubFindings ?? [];
  // Only blocking findings (block/unknown severity, unwaived) gate publish; warn
  // is advisory (findingBlocks mirrors the server gate, ISI-8053).
  const unresolvedFindings = findings.filter(findingBlocks).length;
  // Comments tab count = open threads across both surfaces (spec §6): open
  // anchored comment threads plus open general (review) threads.
  const openThreadCount =
    comments.filter((c) => !c.resolved).length +
    reviews.filter((t) => t.status !== "resolved").length;
  // Comment-dispatched agent tasks (ISI-8262 WS2) ride the same AgentRequest
  // table but belong to a comment thread, not the Art rail. Split them: the Art
  // tab shows only design/thread requests (no commentId); comment-linked ones
  // drive their thread's §5 lifecycle chip (ISI-8264 WS4).
  // Plain consts (not useMemo): this is below the loading/!content early
  // returns, where a hook would violate the Rules of Hooks (the first render
  // bails before here). The lists are tiny, so recomputing per render is free.
  const artRequests = illustrations.filter((r) => !r.commentId);
  const agentByComment = agentRequestsByComment(illustrations);
  // Phase-2 in-flight signalling (ISI-8314 WS4, Mock 4): each tab lights a live
  // ring in its label + a running state in its body while an agent works it.
  // Art lights when any art request is queued/running. Review lights when
  // changes were requested AND a conversational agent run is reworking them —
  // the ring + working line clear (the verdict re-opens) the moment it lands.
  const artWorking = artRequests.some((r) => isActiveRun(r.status));
  // Latest recorded verdict (newest-first) rolled up to the gate's header badge:
  // an approved/published doc reads Approved, an open changes-requested reads
  // Changes requested, otherwise Pending (Mock 4 note 4).
  const latestVerdict = verdicts[0]?.verdict;
  const verdictSummary =
    content.status === "approved" || content.status === "published"
      ? "approved"
      : latestVerdict === "changes-requested"
        ? "changes-requested"
        : "pending";
  const reviewReworking = verdictSummary === "changes-requested" && reworkInFlight(illustrations);
  const hasTarget = Boolean(content.targetRepo && content.targetPath);
  const isPublished = content.status === "published";
  // Edit gate (ISI-8181 S3, plan decision Q2): the body is editable while a
  // draft is still in flight (draft/in_review) and locks once approved/published
  // so an in-flight PR's content can't drift. Authz (owner + Admin) is enforced
  // server-side (decision Q5); a non-owner's save surfaces as a 403 toast.
  const editable = content.status === "draft" || content.status === "in_review";
  // The approval→publish terminal action (C3) is permitted from in_review or
  // approved, with a target set and no unresolved scrub findings. The button
  // mirrors the server gate so a reviewer sees WHY it is disabled before trying.
  const publishBlockedReason = isPublished
    ? null
    : !hasTarget
      ? "This draft has no publish target yet."
      : content.status !== "in_review" && content.status !== "approved"
        ? "Move the draft to In review or Approved to publish."
        : unresolvedFindings > 0
          ? `Resolve or waive ${unresolvedFindings} scrub finding${unresolvedFindings === 1 ? "" : "s"} first.`
          : null;
  const canPublish = !isPublished && publishBlockedReason === null;
  // Target binding (ISI-7971): a draft is PR-eligible only once both are set.
  const prEligible = hasTarget;
  const targetDirty =
    targetRepo.trim() !== (content.targetRepo ?? "") ||
    targetPath.trim() !== (content.targetPath ?? "");

  return (
    <section className="flex flex-col gap-5">
      {/* Breadcrumb + title + status */}
      <header className="flex flex-col gap-3 border-b border-border pb-4">
        <nav className="flex items-center gap-1 text-xs text-text-muted">
          <Link to="/content" className="hover:text-text">
            Content
          </Link>
          <ChevronRightIcon size={13} />
          <span className="truncate text-text">{content.title}</span>
        </nav>
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="min-w-0">
            <h1 className="truncate text-xl font-semibold text-text">{content.title}</h1>
            <p className="mt-1 text-xs text-text-muted">
              {content.owner} · updated {timeAgo(content.updatedAt)}
            </p>
          </div>
          <div className="flex items-center gap-2">
            <Badge tone={source.tone}>{source.label}</Badge>
            <Badge tone={meta.tone} dot>
              {meta.label}
            </Badge>
            {/* Published is terminal — the Select only drives the pre-publish
                lifecycle, so it drops out once the PR is open. */}
            {isPublished ? null : (
              <Select
                value={content.status}
                onValueChange={(v) => void changeStatus(v as ContentStatus)}
                disabled={statusBusy}
              >
                <SelectTrigger className="h-9 w-36" aria-label="Document status">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {contentStatuses.map((s) => (
                    <SelectItem key={s} value={s}>
                      {statusMeta[s].label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}
          </div>
        </div>
      </header>

      {/* Publish-target binding (ISI-7971): a draft must name where it will be
          published before it can be approved onto the GitHub PR path. Manual
          and recycled drafts share this gate, so a manually authored draft
          rides the same review → approve → PR path once a target is set. */}
      <div className="rounded-lg border border-border bg-surface p-4">
        <div className="flex flex-wrap items-end gap-3">
          <label className="flex min-w-[12rem] flex-1 flex-col gap-1">
            <span className="text-xs font-medium text-text-muted">Target repo</span>
            <Input
              value={targetRepo}
              onChange={(e) => setTargetRepo(e.target.value)}
              placeholder="owner/name"
            />
          </label>
          <label className="flex min-w-[12rem] flex-1 flex-col gap-1">
            <span className="text-xs font-medium text-text-muted">Target path</span>
            <Input
              value={targetPath}
              onChange={(e) => setTargetPath(e.target.value)}
              placeholder="posts/my-article.md"
            />
          </label>
          <Button
            variant="secondary"
            loading={targetBusy}
            disabled={!targetDirty}
            onClick={() => void saveTarget()}
          >
            Save target
          </Button>
        </div>
        {/* Resolved destination (ISI-8061/C3): the target repo/path are stamped
            at deposit by the persona's delivery route (ISI-8059/C1). Surface
            whether this draft is routed cross-repo (destination ≠ source) or
            publishes back to its source (the unmatched-source fallback), so a
            reviewer sees where a route is sending the content before approving. */}
        {hasTarget ? (
          <div className="mt-2 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs">
            <span className="font-medium text-text-muted">Resolves to</span>
            <span className="text-text">
              {content.targetRepo} · {content.targetPath}
            </span>
            {content.origin?.repo && content.origin.repo !== content.targetRepo ? (
              <Badge tone="primary" title={`Routed from ${content.origin.repo} by a delivery route`}>
                routed cross-repo
              </Badge>
            ) : content.origin?.repo ? (
              <Badge tone="neutral" title="No delivery route matched — publishes back to its source repo">
                same-repo
              </Badge>
            ) : null}
          </div>
        ) : null}
        <p className="mt-2 text-xs text-text-muted">
          {prEligible
            ? "This draft is PR-eligible — it can be approved and published."
            : "Add a target repo and path to make this draft PR-eligible (approvable)."}
        </p>
      </div>

      {/* Provenance (ISI-8056/B2): render the stored source Origin — a recycled
          draft deep-links back to the GitHub issue it was generated from. This
          was the gap the ticket named ("the source Origin … is stored but not
          rendered"). */}
      {origin ? (
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1 rounded-lg border border-border bg-surface px-4 py-3 text-sm">
          <span className="font-medium text-text">Source</span>
          <span className="text-text-muted">·</span>
          {originHref ? (
            <a
              href={originHref}
              target="_blank"
              rel="noreferrer"
              className="text-primary underline decoration-primary/40 underline-offset-2 hover:decoration-primary"
            >
              {originLabel(origin)}
            </a>
          ) : (
            <span className="text-text">{originLabel(origin)}</span>
          )}
          {!hasSource ? (
            <span className="text-xs text-text-muted">· source text not captured for this draft</span>
          ) : null}
        </div>
      ) : null}

      <div className="grid gap-6 lg:grid-cols-[minmax(0,1fr)_22rem]">
        {/* Reader column: optional source↔generated side-by-side (ISI-8056/B2).
            Compare is off by default and only offered when a source body was
            captured, so the single-pane annotated reader is unchanged otherwise. */}
        <div className="flex min-w-0 flex-col gap-3">
          {hasSource || editable || editing ? (
            <div className="flex items-center justify-end gap-2">
              {/* Compare is meaningless against an unsaved edit — hide it while
                  editing so the toolbar only offers Save/Cancel. */}
              {hasSource && !editing ? (
                <Button
                  variant={showCompare ? "secondary" : "ghost"}
                  size="sm"
                  onClick={() => setCompareSource((v) => !v)}
                  aria-pressed={showCompare}
                >
                  {showCompare ? "Hide source" : "Compare source"}
                </Button>
              ) : null}
              {editing ? (
                <>
                  <Button
                    variant="ghost"
                    size="sm"
                    disabled={saveBusy}
                    onClick={() => setEditing(false)}
                  >
                    Cancel
                  </Button>
                  <Button
                    variant="primary"
                    size="sm"
                    loading={saveBusy}
                    disabled={draftBody === content.bodyMd}
                    onClick={() => void saveBody()}
                  >
                    Save
                  </Button>
                </>
              ) : editable ? (
                <Button variant="secondary" size="sm" onClick={startEdit}>
                  Edit
                </Button>
              ) : null}
            </div>
          ) : null}

          <div className={showCompare ? "grid gap-4 md:grid-cols-2" : ""}>
            {showCompare ? (
              <div className="min-w-0 rounded-lg border border-border bg-surface-2/40 p-6 text-[15px] sm:p-8">
                <p className="mb-3 text-xs font-semibold uppercase tracking-wide text-text-muted">
                  Source
                </p>
                {sourceBody}
              </div>
            ) : null}

            {/* Generated draft — the annotated, selectable reader. Comment and
                scrub-finding anchors index this body, so selection stays here
                even in compare mode (the source pane is read-only). */}
            <div
              ref={readerRef}
              onMouseUp={editing ? undefined : onMouseUp}
              onContextMenu={editing ? undefined : onContextMenu}
              className="relative min-w-0 rounded-lg border border-border bg-surface p-6 text-[15px] shadow-card sm:p-8"
            >
              {showCompare ? (
                <p className="mb-3 text-xs font-semibold uppercase tracking-wide text-text-muted">
                  Generated
                </p>
              ) : null}
              {editing ? (
                // Markdown editor (ISI-8181 S3). Plain monospace textarea seeded
                // from bodyMd — no annotation gestures while editing; comment and
                // finding anchors re-attach to the saved body via S2's remap.
                <Textarea
                  ref={editorRef}
                  autoFocus
                  value={draftBody}
                  onChange={(e) => setDraftBody(e.target.value)}
                  disabled={saveBusy}
                  spellCheck={false}
                  className="min-h-[24rem] w-full resize-none overflow-hidden font-mono text-sm leading-relaxed"
                  aria-label="Draft markdown"
                />
              ) : (
                body
              )}

              {/* Secondary affordance: floating toolbar over the live selection.
                  Right-click (onContextMenu) is the primary gesture. Suppressed
                  in edit mode. */}
              {!editing && selection ? (
                <div
                  className="absolute z-20 -translate-x-1/2 -translate-y-full"
                  style={{ top: selection.top - 8, left: selection.left }}
                >
                  <div className="flex items-center gap-1 rounded-lg border border-border bg-surface-raised p-1 shadow-card">
                    <Button variant="ghost" size="sm" onClick={() => startComment(selection.anchor)}>
                      Comment
                    </Button>
                    <div className="h-4 w-px bg-border" />
                    <Button variant="ghost" size="sm" onClick={() => startIllustration(selection.anchor)}>
                      Request illustration
                    </Button>
                  </div>
                </div>
              ) : null}
            </div>
          </div>
        </div>

        {/* Collaboration rail */}
        <aside className="lg:sticky lg:top-4 lg:self-start">
          <Tabs value={tab} onValueChange={setTab}>
            <TabsList className="w-full">
              {/* Comments count = open threads, anchored + general combined
                  (spec §6): the one conversation surface. */}
              <TabsTrigger value="comments">Comments ({openThreadCount})</TabsTrigger>
              {/* Review is the gate, not a discussion list (spec §6): no thread
                  count — a verdict dot (pending/approved) plus the scrub
                  findings-to-resolve pill. */}
              <TabsTrigger value="review">
                Review
                <span
                  className={cx(
                    "ml-1 inline-block h-1.5 w-1.5 rounded-full",
                    content.status === "approved" || content.status === "published"
                      ? "bg-success"
                      : "bg-text-muted/50",
                  )}
                  title={
                    content.status === "approved" || content.status === "published"
                      ? "Approved"
                      : "Pending verdict"
                  }
                />
                {unresolvedFindings > 0 ? (
                  <span
                    className="ml-1 inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-warn/15 px-1 text-[10px] font-semibold text-warn"
                    title={`${unresolvedFindings} scrub finding(s) to resolve`}
                  >
                    {unresolvedFindings}
                  </span>
                ) : null}
                {/* Live ring while an agent is reworking a Request-changes
                    verdict (ISI-8314, Mock 4 note 1). Clears when the rework
                    lands and the verdict re-opens. */}
                {reviewReworking ? (
                  <span className="ml-1 inline-flex" title="An agent is reworking the requested changes">
                    <Spinner size={12} />
                  </span>
                ) : null}
              </TabsTrigger>
              {/* Art tab keeps its count and gains a live ring while any
                  illustration request is queued/running (ISI-8314, Mock 4
                  note 1). The ring is the only in-flight affordance — removing
                  it is the idle state. */}
              <TabsTrigger value="art">
                Art ({artRequests.length})
                {artWorking ? (
                  <span className="ml-1 inline-flex" title="An agent is working on a request">
                    <Spinner size={12} />
                  </span>
                ) : null}
              </TabsTrigger>
              <TabsTrigger value="history">History ({revisions.length})</TabsTrigger>
              {/* MemKeys work-done history for this draft (ISI-8455 WS B4):
                  deliverables, feedback, decisions. Read-only, loaded lazily. */}
              <TabsTrigger value="prior-work">Prior work</TabsTrigger>
            </TabsList>

            {/* A directory-load failure disables @mention autocomplete in every
                composer below; surface it (ISI-8205) instead of leaving an
                empty popover that looks like "no matches". */}
            {mentionablesError ? (
              <div
                role="alert"
                className="mt-4 flex items-center justify-between gap-2 rounded-md border border-warn/30 bg-warn/10 px-3 py-2 text-xs text-warn"
              >
                <span>@mention autocomplete is unavailable — {mentionablesError}</span>
                <Button variant="ghost" size="sm" onClick={() => loadDirectory()}>
                  Retry
                </Button>
              </div>
            ) : null}

            {/* Comments = the single conversation + task surface (spec §2/§6):
                anchored comment threads (with replies + assignment) first, then
                the general (unanchored) threads folded in from the former
                "Review threads". Both read as one Comments list. */}
            <TabsContent value="comments" className="mt-4 flex flex-col gap-5">
              <CommentsRail
                comments={comments}
                pendingAnchor={pendingAnchor}
                composerSeed={composerSeed}
                mentionables={mentionables}
                activeCommentId={activeCommentId}
                busy={commentBusy}
                busyCommentId={busyCommentId}
                replyBusyId={replyBusyId}
                assignBusyId={assignBusyId}
                rerunBusyId={illusBusyId}
                onFocus={setActiveCommentId}
                onSubmit={submitComment}
                onCancelCompose={() => {
                  setPendingAnchor(null);
                  setComposerSeed("");
                }}
                onResolve={resolveComment}
                onReply={replyComment}
                onAssign={assignComment}
                onRerun={(reqId) => void updateIllustration(reqId, "requested")}
                agentByComment={agentByComment}
              />
              <div className="flex flex-col gap-2">
                <p className="text-xs font-medium uppercase tracking-wide text-text-muted">
                  General threads
                </p>
                <ReviewThreadList
                  threads={reviews}
                  mentionables={mentionables}
                  busyThreadId={busyThreadId}
                  creating={reviewCreating}
                  onReply={replyReview}
                  onResolve={resolveReview}
                  onCreate={createReview}
                />
              </div>
            </TabsContent>

            <TabsContent value="review" className="mt-4 flex flex-col gap-4">
              {/* Scrub findings (C4): secret/PII annotations surfaced as a
                  review surface, each waivable. A block-severity finding gates
                  the approval→publish action below; warn is advisory (ISI-8053). */}
              <ScrubFindingsPanel
                findings={findings}
                busyIndex={waiveBusyIndex}
                onWaive={(index, rule) => void waiveFinding(index, rule)}
                onFocus={(index) => setActiveFindingIndex(index)}
              />
              {/* M5 document-level peer review: Approve / Request changes drive
                  the document status (the existing publish gate); a free-text
                  note opens a review thread so nothing is dropped. ISI-8280:
                  each submission ALSO persists a per-reviewer verdict record
                  (booth.review_verdicts), surfaced here — no longer a façade. */}
              <ReviewPanel
                reviews={verdicts.map(
                  (v): ReviewEntry => ({
                    id: v.id,
                    reviewer: { name: v.reviewer },
                    verdict: v.verdict,
                    note: v.note || undefined,
                    timeLabel: timeAgo(v.createdAt),
                  }),
                )}
                mentionables={mentionables}
                summary={verdictSummary}
                reworking={reviewReworking}
                busy={statusBusy || reviewCreating}
                onSubmitReview={(verdict, note) => {
                  void submitVerdict(verdict, note);
                  if (verdict === "approved") void changeStatus("approved");
                  else if (verdict === "changes-requested") void changeStatus("in_review");
                  else if (note.trim()) void createReview("Review note", note.trim());
                }}
              />
              {/* Terminal action (C3, ISI-7970): approving opens exactly one PR
                  to the draft's target. Disabled — with the reason shown — until
                  the scrub gate is clear and a target is set. */}
              <section className="rounded-lg border border-border bg-surface p-4 shadow-card">
                <div className="flex items-center justify-between gap-2">
                  <h3 className="text-sm font-semibold text-text">Publish</h3>
                  {isPublished ? <Badge tone="info" dot>Published</Badge> : null}
                </div>
                {content.prUrl ? (
                  <p className="mt-2 text-sm">
                    <a
                      href={content.prUrl}
                      target="_blank"
                      rel="noreferrer"
                      className="text-primary underline decoration-primary/40 underline-offset-2 hover:decoration-primary"
                    >
                      View pull request →
                    </a>
                  </p>
                ) : (
                  <>
                    <p className="mt-2 text-xs text-text-muted">
                      {content.targetRepo && content.targetPath
                        ? `Opens a PR to ${content.targetRepo} · ${content.targetPath}.`
                        : "Set a publish target to enable approval."}
                    </p>
                    <Button
                      variant="primary"
                      size="sm"
                      className="mt-3"
                      disabled={!canPublish || publishBusy}
                      onClick={() => void publishDraft()}
                    >
                      {publishBusy ? "Opening PR…" : "Approve & open PR"}
                    </Button>
                    {publishBlockedReason ? (
                      <p className="mt-2 text-xs text-warn">{publishBlockedReason}</p>
                    ) : null}
                  </>
                )}
              </section>
            </TabsContent>

            <TabsContent value="art" className="mt-4">
              <IllustrationList
                requests={artRequests}
                busyId={illusBusyId}
                editable={editable}
                onUpdateStatus={updateIllustration}
                onRequestNew={() => {
                  setIllusAnchor(undefined);
                  setIllusOpen(true);
                }}
                onInsert={(req) => setInsertReq(req)}
                onRequestChanges={(req) => setChangesReq(req)}
              />
            </TabsContent>

            <TabsContent value="history" className="mt-4">
              {/* Version history (ISI-8182 S4): list / view / diff / restore.
                  revisions are newest-first, so the head is the first row. */}
              <HistoryRail
                contentId={id}
                revisions={revisions}
                headRevisionNo={revisions.length > 0 ? revisions[0].revisionNo : null}
                onRestored={(updated) => void onRevisionRestored(updated)}
                editable={editable}
              />
            </TabsContent>

            <TabsContent value="prior-work" className="mt-4">
              <PriorWorkPanel contentId={id} />
            </TabsContent>
          </Tabs>
        </aside>
      </div>

      <RequestIllustrationDialog
        contentId={id}
        open={illusOpen}
        onOpenChange={setIllusOpen}
        anchor={illusAnchor}
        onCreated={(req) => {
          setIllustrations((prev) => [...prev, req]);
          setTab("art");
        }}
      />

      {/* Insert-into-draft dialog (ISI-8210): captures alt text + placement for
          embedding an accepted design; the CAS body write is done by doInsert. */}
      <InsertDesignDialog
        request={insertReq}
        busy={insertBusy}
        onOpenChange={(open) => !open && setInsertReq(null)}
        onConfirm={(alt, placement) => void doInsert(alt, placement)}
      />

      {/* Request-changes dialog (ISI-8233 WS3): captures the owner's rework
          feedback; requestChanges owns the delivered→requested PATCH. busy ties
          to the card's illusBusyId so the dialog button and card actions share
          one in-flight state. */}
      <RequestChangesDialog
        request={changesReq}
        busy={changesReq ? illusBusyId === changesReq.id : false}
        onOpenChange={(open) => !open && setChangesReq(null)}
        onConfirm={(feedback) => {
          if (changesReq) void requestChanges(changesReq.id, feedback);
        }}
      />

      {/* CAS-conflict reload prompt (ISI-8181 S3). A 409 on save means another
          editor wrote the row first; we keep this editor's text on screen so it
          can be copied out, and reloading discards it in favour of the latest. */}
      <Dialog open={conflict} onOpenChange={setConflict}>
        <DialogContent>
          <DialogBody>
            <h2 className="text-base font-semibold text-text">This draft changed</h2>
            <p className="mt-2 text-sm text-text-muted">
              Someone else saved an edit while you were working. Your changes were
              not saved and the latest version is not shown yet. Reload to see the
              current draft — copy any text you want to keep first.
            </p>
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" onClick={() => setConflict(false)}>
              Keep editing
            </Button>
            <Button
              variant="primary"
              onClick={() => {
                setConflict(false);
                setEditing(false);
                void reload();
              }}
            >
              Reload latest
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Right-click context menu (M1). An invisible zero-size trigger is pinned
          to the click point; Radix anchors the keyboard-navigable menu to it and
          handles escape/outside-click dismissal. */}
      <DropdownMenu open={!!menu} onOpenChange={(open) => !open && setMenu(null)}>
        <DropdownMenuTrigger asChild>
          <span
            aria-hidden
            className="pointer-events-none fixed h-0 w-0"
            style={{ left: menu?.x ?? 0, top: menu?.y ?? 0 }}
          />
        </DropdownMenuTrigger>
        {menu ? (
          <DropdownMenuContent align="start" sideOffset={2} className="min-w-[13rem]">
            <DropdownMenuItem onSelect={() => startComment(menu.anchor)}>
              <CommentIcon size={15} /> Comment
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={() => startIllustration(menu.anchor)}>
              <LayersIcon size={15} /> Request design here
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={() => startComment(menu.anchor, "@content ")}>
              <ContentIcon size={15} /> Request content here
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={() => startComment(menu.anchor, "@agent ")}>
              <SparkleIcon size={15} /> Ask an agent…
            </DropdownMenuItem>
            <DropdownMenuSeparator />
            <DropdownMenuItem onSelect={() => copyQuote(menu.anchor)}>
              <CopyIcon size={15} /> Copy
            </DropdownMenuItem>
          </DropdownMenuContent>
        ) : null}
      </DropdownMenu>
    </section>
  );
}

function errMsg(err: unknown): string {
  return err instanceof ApiError ? err.message : "Please try again.";
}
