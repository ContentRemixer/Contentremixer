// TypeScript mirror of the Booth content-collaboration JSON contract
// (app/content/types.go, served by booth/internal/server/content.go, W4/ISI-7208).
// The server is authoritative; these shapes track its JSON tags 1:1 so the B3
// reader, inline comments, peer-review threads, and illustration-request flow
// (plan §3.2 B3) consume the API without a translation layer.

// "published" is the terminal state C3 (ISI-7970) back-fills once approval opens
// the PR; it is never set through the interactive status Select (see
// contentStatuses), only by the publish action.
export type ContentStatus = "draft" | "in_review" | "approved" | "published";

// The statuses a human can pick in the status Select. "published" is excluded:
// it is reached only by approving (the publish terminal action), never chosen.
export const contentStatuses: ContentStatus[] = ["draft", "in_review", "approved"];

/** How a draft entered /content (ISI-7968). Empty reads back as "manual". */
export type ContentSource = "manual" | "recycle";

export type ThreadStatus = "open" | "resolved";

export type IllustrationStatus =
  | "requested"
  | "in_progress"
  | "delivered"
  | "accepted"
  | "cancelled";

/**
 * AgentRequestKind types an anchored work request by discipline (ISI-7820):
 * "design" is the original illustration flow; the others route the same tracked
 * work to other agents. Omitting kind on create defaults to "design".
 */
export type AgentRequestKind = "design" | "content" | "review" | "generic";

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
}

/** Where a recycled draft came from (nil for manual drafts); set at ingest. */
export interface Origin {
  repo: string;
  issue?: number;
}

/**
 * ScrubFinding is one secret/PII-scrub annotation on a draft body (C1/C2/C3
 * contract, app/content.ScrubFinding). It renders as a review annotation, not a
 * silent block: it gates the approval→publish action until it is resolved
 * (removed by a C2 re-scrub) or explicitly waived by a reviewer (C4). A finding
 * with waived=false still blocks, regardless of severity (fail-closed).
 */
export interface ScrubFinding {
  rule: string;
  severity?: string;
  message?: string;
  anchor?: Anchor;
  waived?: boolean;
  waivedBy?: string;
}

export interface Content {
  id: string;
  owner: string;
  title: string;
  bodyMd: string;
  status: ContentStatus;
  /** How the draft entered /content; empty is read as "manual" (back-compat). */
  source?: ContentSource;
  /** Set for recycled drafts: the GitHub issue they were generated from. */
  origin?: Origin;
  /** Where the publish PR writes the draft; empty until known. */
  targetRepo?: string;
  targetPath?: string;
  /** Secret/PII-scrub annotations (C2). Each blocks publish until resolved/waived. */
  scrubFindings?: ScrubFinding[];
  /** The publishing PR, back-filled by C3 once the draft is shipped. */
  prUrl?: string;
  createdAt: string;
  updatedAt: string;
}

export interface Comment {
  id: string;
  contentId: string;
  author: string;
  body: string;
  anchor: Anchor;
  resolved: boolean;
  createdAt: string;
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
  brief: string;
  anchor?: Anchor;
  /** Set when the request was raised from a mention in a review thread; the
   * agent's deliverable posts back into this thread. */
  threadId?: string;
  createdAt: string;
  updatedAt: string;
}

export type IllustrationRequest = AgentRequest;

// --- request payloads -------------------------------------------------------

export interface CreateContentRequest {
  title: string;
  bodyMd: string;
}

export interface UpdateContentRequest {
  title?: string;
  bodyMd?: string;
  status?: ContentStatus;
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
}

export type UpdateAgentRequest = UpdateIllustrationRequest;
