// Typed client for the content-collaboration API (plan §3.2 B3). Thin wrappers
// over the shared fetch helper (app/api.ts) — the HMAC session cookie is sent
// automatically; a 401 is surfaced centrally as the session-expired state.

import { api } from "../../app/api";
import type {
  ActiveRunsSummary,
  Assignee,
  AssignCommentRequest,
  Comment,
  Content,
  Mention,
  PipelineRun,
  CreateCommentRequest,
  CreateIllustrationRequest,
  CreateReviewRequest,
  IllustrationRequest,
  PublishDraftResult,
  PriorWorkResponse,
  MentionDirectory,
  Revision,
  ReviewThread,
  ReviewVerdict,
  UpdateContentRequest,
  UpdateIllustrationRequest,
  WaiveFindingRequest,
} from "./types";

// The server marshals nil slices as JSON null; normalise to [] so callers never
// branch on it.
const arr = <T>(v: T[] | null): T[] => v ?? [];

export const contentApi = {
  list: () => api.get<Content[] | null>("/v1/content").then(arr),

  // The tenant-wide active-agent-runs aggregate (ISI-8310 WS0): one call feeds
  // both the content-list per-doc badge (ISI-8311) and the global popover (WS2).
  // docs is never null server-side, but normalise defensively so callers index
  // it without a null-branch.
  activeRuns: () =>
    api
      .get<ActiveRunsSummary>("/v1/active-runs")
      .then((s) => ({ ...s, docs: s.docs ?? [] })),

  // Recycle runs that never deposited a draft (hard failures / in-flight),
  // merged with the draft list by the Requests view (ISI-8063). §6.3-gated:
  // an Admin sees all, a DevRel only their own (none in Phase 1 — recycle runs
  // are platform-owned, so failed-run diagnostics are an Admin concern).
  listRuns: () => api.get<PipelineRun[] | null>("/v1/pipeline-runs").then(arr),

  get: (id: string) => api.get<Content>(`/v1/content/${encodeURIComponent(id)}`),

  update: (id: string, body: UpdateContentRequest) =>
    api.put<Content>(`/v1/content/${encodeURIComponent(id)}`, body),

  // Waive one scrub finding so it no longer blocks publish (C4, ISI-7972).
  // Returns the updated document with the finding marked waived + waivedBy.
  waiveFinding: (id: string, body: WaiveFindingRequest) =>
    api.post<Content>(`/v1/content/${encodeURIComponent(id)}/findings/waive`, body),

  // The approval→publish terminal action (C3, ISI-7970): opens exactly one PR
  // to the draft's target and moves it to "published". 409 when scrub findings
  // still block; 400 when no publish target is set.
  publish: (id: string) =>
    api.post<PublishDraftResult>(`/v1/content/${encodeURIComponent(id)}/publish`),

  // The @mention directory the comment composer sources (plan §6 P2): fixed
  // agent personas + the username roster. Returned as two groups.
  mentionDirectory: () =>
    api
      .get<MentionDirectory | null>("/v1/mention-directory")
      .then((d) => d ?? { agents: [], people: [] }),

  // Revision history (ISI-8179 S1): list is metadata-only (newest-first, no
  // bodyMd); get fetches one snapshot's full body by revision number; restore
  // non-destructively writes the snapshot as a new head and returns the updated
  // draft (decision Q4). revisionNo is the integer the server addresses by.
  listRevisions: (id: string) =>
    api.get<Revision[] | null>(`/v1/content/${encodeURIComponent(id)}/revisions`).then(arr),

  getRevision: (id: string, revisionNo: number) =>
    api.get<Revision>(`/v1/content/${encodeURIComponent(id)}/revisions/${revisionNo}`),

  restoreRevision: (id: string, revisionNo: number) =>
    api.post<Content>(`/v1/content/${encodeURIComponent(id)}/revisions/${revisionNo}/restore`),

  listComments: (id: string) =>
    api.get<Comment[] | null>(`/v1/content/${encodeURIComponent(id)}/comments`).then(arr),

  addComment: (id: string, body: CreateCommentRequest) =>
    api.post<Comment>(`/v1/content/${encodeURIComponent(id)}/comments`, body),

  // Reply to a root comment (ISI-8261 WS1). The server inherits the root's
  // anchor, so the reply carries a zero anchor. mentions may ride along.
  replyComment: (id: string, parentId: string, body: string, mentions?: Mention[]) =>
    api.post<Comment>(`/v1/content/${encodeURIComponent(id)}/comments`, {
      body,
      anchor: { start: 0, end: 0 },
      parentId,
      mentions,
    } satisfies CreateCommentRequest),

  resolveComment: (id: string, commentId: string, resolved: boolean) =>
    api.post<Comment>(
      `/v1/content/${encodeURIComponent(id)}/comments/${encodeURIComponent(commentId)}/resolve`,
      { resolved },
    ),

  // Set (or, with a null assignee, clear) a comment thread's assignee (ISI-8261
  // WS1). Only the thread owner or an admin may (re)assign; others get 403.
  assignComment: (id: string, commentId: string, assignee: Assignee | null) =>
    api.post<Comment>(
      `/v1/content/${encodeURIComponent(id)}/comments/${encodeURIComponent(commentId)}/assign`,
      { assignee } satisfies AssignCommentRequest,
    ),

  listReviews: (id: string) =>
    api.get<ReviewThread[] | null>(`/v1/content/${encodeURIComponent(id)}/reviews`).then(arr),

  addReview: (id: string, body: CreateReviewRequest) =>
    api.post<ReviewThread>(`/v1/content/${encodeURIComponent(id)}/reviews`, body),

  resolveReview: (id: string, threadId: string) =>
    api.post<ReviewThread>(
      `/v1/content/${encodeURIComponent(id)}/reviews/${encodeURIComponent(threadId)}/resolve`,
    ),

  // Persisted per-reviewer verdicts (ISI-8280). listVerdicts returns the latest
  // verdict per reviewer, newest-first; submitVerdict records the session
  // reviewer's verdict and returns the refreshed set.
  listVerdicts: (id: string) =>
    api.get<ReviewVerdict[] | null>(`/v1/content/${encodeURIComponent(id)}/verdicts`).then(arr),

  submitVerdict: (id: string, body: { verdict: string; note: string }) =>
    api
      .post<ReviewVerdict[] | null>(`/v1/content/${encodeURIComponent(id)}/verdicts`, body)
      .then(arr),

  // MemKeys work-done history for this draft (ISI-8455 WS B4): deliverables,
  // feedback, decisions. available:false means MemKeys is unwired/unreachable —
  // the panel surfaces that rather than a misleading empty state.
  priorWork: (id: string) =>
    api.get<PriorWorkResponse>(`/v1/content/${encodeURIComponent(id)}/prior-work`),

  listIllustrationRequests: (contentId: string) =>
    api
      .get<IllustrationRequest[] | null>("/v1/illustration-requests")
      .then(arr)
      // The collection route has no content filter server-side; narrow here so the
      // detail page shows only this document's requests.
      .then((reqs) => reqs.filter((r) => r.contentId === contentId)),

  requestIllustration: (body: CreateIllustrationRequest) =>
    api.post<IllustrationRequest>("/v1/illustration-requests", body),

  updateIllustration: (id: string, body: UpdateIllustrationRequest) =>
    api.patch<IllustrationRequest>(
      `/v1/illustration-requests/${encodeURIComponent(id)}`,
      body,
    ),
};
