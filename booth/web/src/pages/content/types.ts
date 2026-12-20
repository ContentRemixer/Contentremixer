// TypeScript mirror of the Booth content-collaboration JSON contract
// (app/content/types.go, served by booth/internal/server/content.go, W4/ISI-7208).
// The server is authoritative; these shapes track its JSON tags 1:1 so the B3
// reader, inline comments, peer-review threads, and illustration-request flow
// (plan §3.2 B3) consume the API without a translation layer.

export type ContentStatus = "draft" | "in_review" | "approved" | "published";

// Statuses a user can SELECT in the UI. "published" is a first-class,
// API-returned status (the terminal state C3 back-fills once approval opens the
// PR) but is never chosen interactively, so it is intentionally excluded from
// the dropdown array while remaining a valid, displayable ContentStatus
// (ISI-7971 review F1).
export const contentStatuses: ContentStatus[] = ["draft", "in_review", "approved"];

/**
 * ContentSource records how a draft entered /content (ISI-7968): "manual" is
 * authored in the web UI, "recycle" is deposited from a GitHub issue. Absent on
 * pre-redesign rows, which the server reads back as "manual".
 */
export type ContentSource = "manual" | "recycle";

export type ThreadStatus = "open" | "resolved";

export type IllustrationStatus =
  | "requested"
  | "in_progress"
  | "delivered"
  | "accepted"
  | "cancelled"
  // ISI-8133 (S1): terminal state when the fulfillment consumer exhausts its
  // capped retries without delivering. Visible in the queue so an exhausted
  // request is surfaced rather than stuck at "requested".
  | "failed";

/**
 * ActivePhase is the coarse substrate scheduling phase of an IN-FLIGHT agent run
 * (ISI-8310 WS0 / ISI-8313), mirroring the server `ActiveRunPhase`: `queued`
 * (request accepted, not yet claimed) → the "Assigned" chip; `running` (claimed,
 * run in flight) → the "Agent working…" chip. Settled requests carry no phase
 * (the field is omitted), so the comment lifecycle chip falls back to `status`
 * for the terminal Replied/Resolved/Failed states.
 */
export type ActivePhase = "queued" | "running";

/**
 * AgentRequestKind types an anchored work request by discipline (ISI-7820):
 * "design" is the original illustration flow; "video" (ISI-8354 WS-1) routes to
 * the media Video Creator; the others route the same tracked work to other
 * agents. Omitting kind on create defaults to "design".
 */
export type AgentRequestKind = "design" | "content" | "review" | "video" | "generic";

/** The agent persona a new illustration request defaults to (plan §3.2 B3). */
export const DEFAULT_ILLUSTRATION_ASSIGNEE = "Graphic Designer";

/**
 * Anchor pins a comment (or illustration request) to a text range of BodyMD:
 * inclusive start / exclusive end character offsets into the raw markdown, plus
 * the quoted span so the anchor still renders after minor edits.
 */
export interface Anchor {
  start: number;
  end: number;
  quote?: string;
  /**
   * Set when a body edit detached this anchor — the quoted span was deleted or
   * rewritten and the remapping engine could not relocate it (ISI-8180 S2). The
   * thread/finding is kept; render it as orphaned rather than at a wrong offset.
   */
  stale?: boolean;
}

/** Where a recycled draft came from (nil for manual drafts); set at ingest. */
export interface Origin {
  repo: string;
  issue?: number;
}

/** Scrub-finding severities (mirror app/content.SeverityBlock/SeverityWarn). */
export const SEVERITY_BLOCK = "block";
export const SEVERITY_WARN = "warn";

/** A human label for an Origin: "owner/name#123", or just the repo when the
 * draft is not issue-scoped (issue 0/absent). */
export function originLabel(o: Origin): string {
  return o.issue ? `${o.repo}#${o.issue}` : o.repo;
}

/** The github.com URL for an Origin — deep-links to the issue when issue-scoped,
 * otherwise the repository. Returns null when the repo isn't "owner/name". */
export function originUrl(o: Origin): string | null {
  if (!/^[^/\s]+\/[^/\s]+$/.test(o.repo)) return null;
  return o.issue
    ? `https://github.com/${o.repo}/issues/${o.issue}`
    : `https://github.com/${o.repo}`;
}

/**
 * ScrubFinding is one secret/PII-scrub annotation on a draft body (C1/C2/C3
 * contract, app/content.ScrubFinding). It renders as a review annotation, not a
 * silent block: a block-severity finding gates the approval→publish action
 * until it is resolved (removed by a C2 re-scrub) or explicitly waived by a
 * reviewer (C4); a warn-severity finding is advisory and never blocks (ISI-8053).
 */
export interface ScrubFinding {
  rule: string;
  severity?: string;
  message?: string;
  anchor?: Anchor;
  waived?: boolean;
  waivedBy?: string;
}

/**
 * findingBlocks mirrors app/content.ScrubFinding.Blocks() (ISI-8053): a warn
 * finding is advisory and never blocks; every other severity blocks publish
 * until it is waived. An empty/unknown severity blocks (fail-closed), matching
 * the authoritative server gate (UnresolvedFindings), so the UI never offers a
 * publish the server would 409.
 */
export function findingBlocks(f: ScrubFinding): boolean {
  return f.severity !== SEVERITY_WARN && !f.waived;
}

/** RunState is the lifecycle of a recycle run that has NOT deposited a draft. */
export type RunState = "running" | "failed";

/**
 * PipelineRun is a lightweight recycle-run record (ISI-8063, app/content.
 * RunRecord) for runs that never produce a Content row — hard failures and
 * in-flight runs. The Requests view (B1, ISI-8055) merges these with deposited
 * drafts, deduped on repo#issue: a run that later deposits a draft has its
 * record deleted, so a PipelineRun here is always a run with no draft to show.
 */
export interface PipelineRun {
  repo: string;
  issue: number;
  state: RunState;
  stage?: string;
  error?: string;
  owner: string;
  createdAt: string;
  updatedAt: string;
}

export interface Content {
  id: string;
  owner: string;
  title: string;
  bodyMd: string;
  status: ContentStatus;
  /** How the draft entered /content (ISI-7968). */
  source: ContentSource;
  /** Set for recycled drafts: the GitHub issue they were generated from. */
  origin?: Origin;
  /** Where the draft is destined to be published — the file C3's PR writes.
   * A draft is PR-eligible (approvable) only once BOTH are set (ISI-7971);
   * empty until a target is bound. */
  targetRepo?: string;
  targetPath?: string;
  /** The source text the draft was generated from — the exact reference body
   * captured at recycle time (pipeline Sample.Body), persisted on the draft so
   * a reviewer compares against what was actually used rather than a live,
   * mutable GitHub issue (ISI-8056/B2; populated by the run surface, ISI-8055/B1).
   * Absent for manual drafts and for recycle drafts deposited before capture. */
  sourceMd?: string;
  /** Secret/PII-scrub annotations (C2). Block-severity gates publish until
   * resolved/waived; warn is advisory (findingBlocks, ISI-8053). */
  scrubFindings?: ScrubFinding[];
  /** The publishing PR, back-filled by C3 once the draft is shipped. */
  prUrl?: string;
  createdAt: string;
  updatedAt: string;
}

/**
 * Revision is one captured snapshot of a draft's body (ISI-8179 S1, mirrors
 * app/content.Revision). revisionNo is the per-document counter the API
 * addresses a snapshot by (0 = baseline). bodyMd is populated only by
 * getRevision — listRevisions returns metadata only (bodyMd absent) so the
 * History panel list stays light. parentRevisionId records lineage ("" baseline).
 */
export interface Revision {
  id: string;
  contentId: string;
  revisionNo: number;
  author: string;
  authorRole?: string;
  bodyMd?: string;
  parentRevisionId?: string;
  summary?: string;
  createdAt: string;
}

export type MentionKind = "agent" | "person";

/**
 * A structured @mention span on a comment (plan §6 P2). Mirrors
 * app/content.Mention: kind+ref name the directory entry, label is the display
 * name captured at mention time, and [start,end) point at the
 * `[@label](<kind>://<ref>)` machine form in the comment body. Persisted so P3
 * can resolve mentions server-side without re-parsing prose.
 */
export interface Mention {
  kind: MentionKind;
  ref: string;
  label: string;
  start: number;
  end: number;
}

/**
 * Who a comment thread is handed to (ISI-8261 WS1, UX spec §4). Mirrors
 * app/content.Assignee. kind reuses the @mention namespace — "agent" for a
 * specific persona, "person" for a human (DevRel/Admin are person-role
 * audiences); ref is the directory id, label the display name. Assigning an
 * agent is the hook WS2 dispatches on.
 */
export interface Assignee {
  kind: MentionKind;
  ref: string;
  label: string;
}

export interface Comment {
  id: string;
  contentId: string;
  author: string;
  body: string;
  anchor: Anchor;
  mentions?: Mention[];
  resolved: boolean;
  createdAt: string;
  /** Set on a reply; links it to its root comment (ISI-8261 WS1). */
  parentId?: string;
  /** The one assignee a thread (root) is handed to; absent = unassigned. */
  assignee?: Assignee;
  /** A root's ordered reply chain (list-with-replies view); absent on a reply. */
  replies?: Comment[];
}

/** One row of the @mention directory (GET /v1/mention-directory). */
export interface MentionEntry {
  id: string;
  name: string;
  role?: string;
  isAgent: boolean;
  /** For an agent, what it emits ("text"/"media"). The assignee picker uses it
   *  to drop media personas, which can't be comment-assigned (ISI-8287/8318). */
  produces?: "text" | "media";
  /** For a media agent, the request kinds it produces (e.g. ["design"] /
   *  ["video"]). The request dialog lists only media personas whose kinds are
   *  non-empty and `fulfillable` (ISI-8367 WS-8). */
  mediaKinds?: AgentRequestKind[];
  /** Whether a live fulfiller services this persona's output today. */
  fulfillable?: boolean;
}

/** The @mention directory: agents and people as separate groups. */
export interface MentionDirectory {
  agents: MentionEntry[];
  people: MentionEntry[];
}

export interface ReviewMessage {
  id: string;
  threadId: string;
  author: string;
  body: string;
  /** True for an agent-authored message, e.g. a delivered AgentRequest result
   * posted back into the thread (ISI-7820; rendered by ISI-7821/P4). */
  isAgent: boolean;
  createdAt: string;
}

export interface ReviewThread {
  id: string;
  contentId: string;
  subject: string;
  status: ThreadStatus;
  createdBy: string;
  messages: ReviewMessage[];
  createdAt: string;
  updatedAt: string;
}

/**
 * ReviewVerdict is one reviewer's persisted ship/no-ship decision (ISI-8280,
 * spec §9 item 4). The API returns the latest verdict per reviewer, newest-first;
 * the ReviewPanel surfaces them in place of its old no-op façade. verdict is one
 * of "approved" | "changes-requested" | "commented".
 */
export interface ReviewVerdict {
  id: string;
  contentId: string;
  reviewer: string;
  verdict: "approved" | "changes-requested" | "commented";
  note: string;
  createdAt: string;
}

/**
 * AgentRequest is the generalized anchored work request (ISI-7820). The name
 * IllustrationRequest is kept as an alias: a kind=design request IS the
 * original illustration flow.
 */
export interface AgentRequest {
  id: string;
  contentId: string;
  owner: string;
  assignedAgent: string;
  kind: AgentRequestKind;
  status: IllustrationStatus;
  /** Coarse substrate scheduling phase of an in-flight run (ISI-8313, server
   * ActiveRunPhase): `queued`/`running` while the agent is working, omitted once
   * settled. The comment lifecycle chip reads this for the Assigned-vs-Working
   * split (the WS0 source of truth) and falls back to `status` for the rest. */
  phase?: ActivePhase;
  brief: string;
  anchor?: Anchor;
  /** Set when the request was raised from a mention in a review thread; the
   * agent's deliverable posts back into this thread. */
  threadId?: string;
  /** Set when the request was dispatched from a COMMENT-thread assignment
   * (ISI-8262 WS2): the agent's deliverable posts back as a child comment and
   * the comment is auto-resolved on deliver. Mutually exclusive with threadId.
   * Drives the comment-thread agent-lifecycle chip (ISI-8264 WS4, spec §5). */
  commentId?: string;
  /** First-class delivered-design asset (ISI-8207/8208 BE; ISI-8209 render).
   * Populated when a design was delivered (status delivered/accepted): the
   * generated image is a stored blob served by URL (assetUrl →
   * GET /v1/attachments/{id}), NOT base64 inlined in a thread comment. Empty
   * for text-only deliverables and legacy pre-ISI-8207 rows (back-compat). */
  assetUrl?: string;
  assetMime?: string;
  assetWidth?: number;
  assetHeight?: number;
  /** Append-only history of owner request-changes rounds (ISI-8230 WS1): each
   * delivered→requested rework appends a note here, oldest-first. Empty for a
   * request that was never sent back. The round count is revisionNotes.length,
   * so the current round number is revisionNotes.length + 1. */
  revisionNotes?: RevisionNote[];
  createdAt: string;
  updatedAt: string;
}

/**
 * RevisionNote is one owner request-changes round on a delivered design
 * (ISI-8230 WS1; mirrors app/content.RevisionNote): note is the reviewer's
 * feedback, by is the owner who asked for it, at is when. Appended — never
 * overwritten — to AgentRequest.revisionNotes.
 */
export interface RevisionNote {
  note: string;
  by: string;
  at: string;
}

export type IllustrationRequest = AgentRequest;

/** True when a delivered asset is a video (ISI-8366, WS-7). The Video Creator
 * (ISI-8360) delivers `video/*` (video/mp4 today); the FE branches render +
 * insert on this so a video previews with playback and embeds as a `<video>`
 * block rather than a markdown image that would not play. */
export function isVideoMime(mime?: string): boolean {
  return (mime ?? "").toLowerCase().startsWith("video/");
}

/**
 * ActiveRunDoc is one live document in the active-runs aggregate (ISI-8310 WS0;
 * GET /v1/active-runs). A draft with ≥1 in-flight agent run, with the count split
 * by phase (queued vs running). Running + queued === total by construction. The
 * content-list badge (ISI-8311 WS1) indexes Docs by contentId and renders total.
 */
export interface ActiveRunDoc {
  contentId: string;
  title: string;
  owner: string;
  total: number;
  queued: number;
  running: number;
}

/**
 * ActiveRunsSummary is the tenant-wide active-runs aggregate (ISI-8310): the
 * single source of truth every Phase-2 "agent working" surface consumes. The
 * top-level totals feed the global popover (WS2); docs is the per-document list
 * (each draft with ≥1 active run) the content-list badge (WS1) indexes. docs is
 * never null (server marshals [] when nothing is running).
 */
export interface ActiveRunsSummary {
  total: number;
  queued: number;
  running: number;
  docs: ActiveRunDoc[];
}

// --- request payloads -------------------------------------------------------

export interface CreateContentRequest {
  title: string;
  bodyMd: string;
  /** Optional at authoring time (ISI-7971): bind the publish target now, or
   * leave empty and bind it later via update before approving. */
  targetRepo?: string;
  targetPath?: string;
}

export interface UpdateContentRequest {
  title?: string;
  bodyMd?: string;
  status?: ContentStatus;
  /** Bind/rebind the publish target. A draft cannot be set to "approved"
   * unless both are non-empty (server-enforced, ISI-7971). */
  targetRepo?: string;
  targetPath?: string;
  /** The updatedAt the editor read, echoed back to opt into the server's
   * optimistic-lock CAS (ISI-8181 S3): a stale value → 409 (ApiError), so a
   * second concurrent saver gets a reload prompt instead of clobbering. */
  expectUpdatedAt?: string;
}

/**
 * WaiveFindingRequest addresses one scrub finding to waive (C4, ISI-7972).
 * index is its position in Content.scrubFindings; rule guards against a stale
 * index after a concurrent re-scrub (the server rejects an index→rule mismatch).
 */
export interface WaiveFindingRequest {
  index: number;
  rule: string;
}

/** POST /v1/content/{id}/publish response (C3, ISI-7970). */
export interface PublishDraftResult {
  contentId: string;
  repo: string;
  path: string;
  prNumber?: number;
  prUrl: string;
  branch?: string;
  idempotent: boolean;
  approver: string;
}

export interface CreateCommentRequest {
  body: string;
  anchor: Anchor;
  /** Structured @mention spans parsed from body at submit (plan §6 P2). */
  mentions?: Mention[];
  /**
   * Set to reply to a root comment (ISI-8261 WS1). A reply inherits the root's
   * anchor (its own anchor is ignored); replying to a reply is rejected.
   */
  parentId?: string;
}

/**
 * POST /v1/content/{id}/comments/{commentId}/assign payload (ISI-8261 WS1). A
 * null/undefined assignee unassigns; a set assignee hands the thread to that
 * DevRel/Admin/Agent. Only the thread owner or an admin may (re)assign.
 */
export interface AssignCommentRequest {
  assignee: Assignee | null;
}

export interface CreateReviewRequest {
  /** Empty opens a new thread (subject + body); set appends a message. */
  threadId?: string;
  subject?: string;
  body: string;
}

export interface CreateIllustrationRequest {
  contentId: string;
  brief: string;
  anchor?: Anchor;
  /** Defaults server-side to the Graphic Designer when omitted. */
  assignedAgent?: string;
  /** Defaults server-side to "design" when omitted (ISI-7820). */
  kind?: AgentRequestKind;
  /** Link to the review thread the mention was made in, so the deliverable
   * posts back into it. Send this only when a comment carries an explicit
   * "Request …" action; a bare @mention notifies without a request. */
  threadId?: string;
}

/** Alias: CreateIllustrationRequest is a create of any AgentRequest kind. */
export type CreateAgentRequest = CreateIllustrationRequest;

export interface UpdateIllustrationRequest {
  status?: IllustrationStatus;
  assignedAgent?: string;
  /** The agent's result, posted into the linked thread as an isAgent message.
   * Only valid alongside status:"delivered" on a request that has a threadId. */
  deliverable?: string;
  /** Owner request-changes feedback (ISI-8230 WS1). REQUIRED on — and only
   * valid for — the delivered→requested rework move; rejected on any other
   * transition. Appended to the request's revisionNotes and posted into the
   * linked thread as a note mentioning the assigned agent, who re-runs. */
  feedback?: string;
}

export type UpdateAgentRequest = UpdateIllustrationRequest;

// MemKeys "Prior work" panel (ISI-8455 WS B4): the read-only work-done history
// for a draft — deliverables produced, reviewer feedback, decisions — mapped
// from MemKeys facts recorded by the pipeline (B2, ISI-8453).
export interface PriorWorkItem {
  id: string;
  /** Canonical MemKeys fact.type: outcome | decision | observation. */
  type: string;
  /** Conceptual label: deliverable | decision | feedback. */
  kind: string;
  event: string;
  summary: string;
  text?: string;
  agent?: string;
  detail?: Record<string, unknown>;
  eventTime: string;
}

export interface PriorWorkResponse {
  items: PriorWorkItem[];
  /** false when MemKeys is unwired or unreachable — the panel says so rather
   * than showing a misleading empty "no prior work". */
  available: boolean;
}
