// Package content is the Booth API's §6.3-gating front door to the
// content-collaboration domain (ISI-7208, plan §3.2/§3.3). It mirrors the CRD
// store's invariant: every read and write evaluates the frozen authz predicate
// and writes an audit record BEFORE touching the backing Postgres
// (app/content). HTTP handlers reach contents, comments, review threads, and
// illustration requests ONLY through this type, so a new route cannot bypass
// the gate.
//
// Tenancy model (frozen §6.3, applied per entity):
//
//   - Content is an owner-scoped class (NOT admin-only): a DevRel works on
//     their own documents, an Admin sees everything — clause 2, the same path
//     scrapejobs and DevRelPersona use. Creation stamps the owner from the
//     session; a caller can never create or re-home someone else's document.
//   - Comments and review threads are visible to anyone authorized for the
//     PARENT document (peer review): read and write gate on the content's
//     owner. Authors are stamped from the session for display, not for authz.
//   - IllustrationRequest extends clause 2 to work items: the row is visible
//     to its owner, to Admins, and to its ASSIGNED AGENT — the subject match
//     on assigned_agent is what backs the assign-to-agent work queue
//     (GET /v1/illustration-requests?assignee=…). Empty owner/assignee can
//     never match a real session subject (the §6.3 empty-subject rule).
package content

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/memkeys"
	"github.com/ContentRemixer/Contentremixer/booth/auth"
	"github.com/ContentRemixer/Contentremixer/booth/internal/audit"
	"github.com/ContentRemixer/Contentremixer/booth/internal/authz"
)

// ErrForbidden is the §6.3 denial. Handlers map it to HTTP 403.
var ErrForbidden = errors.New("content: forbidden")

// ErrNotFound is the row-missing sentinel, re-exported from the persistence
// layer so handlers depend only on this package. Handlers map it to 404.
var ErrNotFound = appcontent.ErrNotFound

// ErrBadRequest marks caller-input problems (empty body, bad anchor, unknown
// status, illegal transition). Handlers map it to HTTP 400.
var ErrBadRequest = errors.New("content: bad request")

// ErrConflict is the optimistic-lock-miss sentinel, re-exported from the
// persistence layer. WaiveFinding returns it only when its bounded CAS retry is
// exhausted by relentless concurrent writes. Handlers map it to HTTP 409.
var ErrConflict = appcontent.ErrConflict

// Resource kinds recorded in audit entries (§6.4).
const (
	kindContent      = "Content"
	kindComment      = "Comment"
	kindThread       = "ReviewThread"
	kindVerdict      = "ReviewVerdict"
	kindIllustration = "IllustrationRequest"
	kindPipelineRun  = "PipelineRun"
	kindActiveRuns   = "ActiveRuns"
	kindRevision     = "ContentRevision"
	kindAttachment   = "Attachment"
)

// Verbs recorded in audit entries.
const (
	verbCreate = "create"
	verbGet    = "get"
	verbList   = "list"
	verbUpdate = "update"
	verbDelete = "delete"
	verbWaive  = "waive" // reviewer waives one scrub finding (C4, ISI-7972)
)

// Repository is the persistence slice the gate depends on, declared as an
// interface so the gate is unit-testable with a fake (no Postgres).
// *appcontent.Store satisfies it.
type Repository interface {
	InsertContent(ctx context.Context, c appcontent.Content) error
	GetContent(ctx context.Context, id string) (appcontent.Content, error)
	ListContents(ctx context.Context, ownerFilter string) ([]appcontent.Content, error)
	UpdateContent(ctx context.Context, id string, patch appcontent.ContentPatch) (appcontent.Content, error)
	DeleteContent(ctx context.Context, id string) error

	ListRevisions(ctx context.Context, contentID string) ([]appcontent.Revision, error)
	GetRevision(ctx context.Context, contentID string, revisionNo int) (appcontent.Revision, error)

	ListRuns(ctx context.Context, ownerFilter string) ([]appcontent.RunRecord, error)

	// ActiveRunsSummary is the Phase-2 WS0 aggregate (ISI-8310): the tenant-wide
	// active-run count + live-doc list, scoped by content owner ("" = all).
	ActiveRunsSummary(ctx context.Context, ownerFilter string) (appcontent.ActiveRunsSummary, error)

	InsertComment(ctx context.Context, c appcontent.Comment) error
	ListComments(ctx context.Context, contentID string) ([]appcontent.Comment, error)
	SetCommentResolved(ctx context.Context, id, contentID string, resolved bool) (appcontent.Comment, error)
	// SetCommentAssignee (ISI-8261 WS1) sets or, with a nil assignee, clears the
	// thread assignee on a comment, scoped to its document.
	SetCommentAssignee(ctx context.Context, id, contentID string, a *appcontent.Assignee) (appcontent.Comment, error)

	InsertThread(ctx context.Context, t appcontent.ReviewThread, first appcontent.ReviewMessage) error
	GetThread(ctx context.Context, id string) (appcontent.ReviewThread, error)
	ListThreads(ctx context.Context, contentID string) ([]appcontent.ReviewThread, error)
	InsertMessage(ctx context.Context, m appcontent.ReviewMessage) error
	SetThreadStatus(ctx context.Context, id string, status appcontent.ThreadStatus) error

	// ISI-8280: per-reviewer persisted verdicts. InsertReviewVerdict appends one
	// row (history is append-only); ListReviewVerdicts returns the latest verdict
	// per reviewer, newest-first.
	InsertReviewVerdict(ctx context.Context, v appcontent.ReviewVerdict) error
	ListReviewVerdicts(ctx context.Context, contentID string) ([]appcontent.ReviewVerdict, error)

	InsertIllustrationRequest(ctx context.Context, r appcontent.IllustrationRequest) error
	GetIllustrationRequest(ctx context.Context, id string) (appcontent.IllustrationRequest, error)
	ListIllustrationRequests(ctx context.Context, f appcontent.RequestFilter) ([]appcontent.IllustrationRequest, error)
	UpdateIllustrationRequest(ctx context.Context, id string, status *appcontent.IllustrationStatus, assignedAgent *string) (appcontent.IllustrationRequest, error)
	// RequestChanges (ISI-8230) is the owner send-back: it appends a feedback note
	// to the request's revision history and atomically moves it delivered →
	// requested (status-guarded, so a retry is a no-op). It reports whether this
	// call fired the transition.
	RequestChanges(ctx context.Context, id string, note appcontent.RevisionNote) (bool, error)
	// RequeueByComment (ISI-8262 WS2) is the comment-reopen re-run: it moves the
	// request linked to a reopened comment delivered → requested (appending the
	// reopen note), reusing the ISI-8230 loop. No-op (fired=false) when the comment
	// has no linked, delivered request.
	RequeueByComment(ctx context.Context, commentID string, note appcontent.RevisionNote) (bool, error)
	// SetIllustrationRequestThread (ISI-8256) links a review thread to an existing
	// request row — used by request-changes when the request was created without
	// one (standard UI flow) so feedback lands in a visible thread.
	SetIllustrationRequestThread(ctx context.Context, id, threadID string) error
	// ISI-8207 Phase 1 BE: first-class design asset. InsertAttachment stores the
	// delivered image's bytes as a blob served by URL; SetRequestAsset stamps the
	// served URL + metadata onto the request; GetAttachment reads the blob back.
	SetRequestAsset(ctx context.Context, id string, a appcontent.AssetRef) error
	InsertAttachment(ctx context.Context, a appcontent.Attachment) error
	GetAttachment(ctx context.Context, id string) (appcontent.Attachment, error)
}

// Store gates the content-collaboration domain behind §6.3 + audit.
type Store struct {
	db      Repository
	auditor audit.Logger
	// Facts records review feedback (request-changes / reject) as a MemKeys fact
	// (ISI-8453 / WS B2). Set post-construction in main; nil is a valid no-op, and
	// the record is best-effort / fail-open (never fails the send-back).
	Facts *memkeys.Recorder
}

// New builds a gating Store over the content persistence and the audit logger.
func New(db Repository, auditor audit.Logger) *Store {
	return &Store{db: db, auditor: auditor}
}

// --- request payloads -------------------------------------------------------

// CreateContentRequest is the POST /v1/content payload. TargetRepo/TargetPath
// are optional at authoring time (ISI-7971): a manual draft may be created
// without a target and stay editable, then bind one later via PUT before it can
// be approved onto the PR path. Supplying them here binds the target in one
// shot.
type CreateContentRequest struct {
	Title      string `json:"title"`
	BodyMD     string `json:"bodyMd"`
	TargetRepo string `json:"targetRepo"`
	TargetPath string `json:"targetPath"`
}

// UpdateContentRequest is the PUT /v1/content/{id} payload — the interactive
// edit surface. Nil fields keep the stored value. It carries the human-editable
// columns only; the provenance fields (source, origin) are immutable, and the
// machine-populated fields (scrubFindings, prUrl) are back-filled by the C2/C3
// seams (Backfill), never by this route.
type UpdateContentRequest struct {
	Title      *string                   `json:"title"`
	BodyMD     *string                   `json:"bodyMd"`
	Status     *appcontent.ContentStatus `json:"status"`
	TargetRepo *string                   `json:"targetRepo"`
	TargetPath *string                   `json:"targetPath"`
	// ExpectUpdatedAt, when non-nil, turns the write into an optimistic-lock CAS
	// on updated_at (ISI-8181 S3): the interactive editor sends the updatedAt it
	// read so a second saver whose row moved under it gets ErrConflict (HTTP 409)
	// and a reload prompt, rather than silently clobbering the first save.
	ExpectUpdatedAt *time.Time `json:"expectUpdatedAt"`
}

// WaiveFindingRequest is the POST /v1/content/{id}/findings/waive payload (C4,
// ISI-7972). Index is the finding's position in the Content.ScrubFindings slice
// the caller just read; Rule, when set, must match that finding's rule — a guard
// so a concurrent C2 re-scrub that reordered the slice cannot waive the wrong
// finding. Waiving is the interactive counterpart to the system Backfill seam:
// unlike Backfill it carries a session, so the waiver is attributed to the
// reviewer (§6.4) and §6.3-gated against the draft owner.
type WaiveFindingRequest struct {
	Index int    `json:"index"`
	Rule  string `json:"rule"`
}

// CreateCommentRequest is the POST /v1/content/{id}/comments payload. Mentions
// carries the structured @mention spans the composer parsed from Body (plan §6
// P2) so P3 can resolve them without re-parsing prose.
type CreateCommentRequest struct {
	Body     string               `json:"body"`
	Anchor   appcontent.Anchor    `json:"anchor"`
	Mentions []appcontent.Mention `json:"mentions"`
	// ParentID, when set, makes this comment a reply to that root comment
	// (ISI-8261 WS1, spec §2). A reply inherits the root's anchor (its own anchor
	// is ignored); replying to a reply is rejected to keep threads one level deep.
	ParentID string `json:"parentId"`
}

// AssignCommentRequest is the POST /v1/content/{id}/comments/{commentId}/assign
// payload (ISI-8261 WS1). A nil Assignee clears the assignment (unassign); a set
// Assignee hands the thread to that DevRel/Admin/Agent (spec §4). Only the thread
// owner (root author) or an admin may (re)assign, mirroring UpdateIllustrationRequest.
type AssignCommentRequest struct {
	Assignee *appcontent.Assignee `json:"assignee"`
}

// ResolveCommentRequest is the POST /v1/content/{id}/comments/{commentId}/resolve
// payload. A nil Resolved defaults to resolving (true); send false to reopen.
type ResolveCommentRequest struct {
	Resolved *bool `json:"resolved"`
}

// CreateReviewRequest is the POST /v1/content/{id}/reviews payload. An empty
// ThreadID opens a new thread (Subject + Body required); a set ThreadID appends
// Body as a message to that thread.
type CreateReviewRequest struct {
	ThreadID string `json:"threadId"`
	Subject  string `json:"subject"`
	Body     string `json:"body"`
}

// SubmitReviewVerdictRequest is the POST /v1/content/{id}/verdicts payload
// (ISI-8280). Verdict is one of "approved" | "changes-requested" | "commented";
// Note is an optional free-text rationale. The reviewer is stamped from the
// session, never the body.
type SubmitReviewVerdictRequest struct {
	Verdict string `json:"verdict"`
	Note    string `json:"note"`
}

// CreateIllustrationRequestPayload is the POST /v1/agent-requests (and the
// back-compat /v1/illustration-requests) payload. ContentID addresses the
// document (the collection route carries no path id). AssignedAgent defaults to
// the Graphic Designer (plan §3.2 B3); Kind defaults to design (the original
// illustration flow). ThreadID, when set, links the request to the review
// thread the mention was made in — the deliverable posts back into that thread
// (ISI-7820). The FE sends this only when a comment carries an explicit
// "Request …" action; a bare @mention notifies without creating a request.
type CreateIllustrationRequestPayload struct {
	ContentID     string                      `json:"contentId"`
	Brief         string                      `json:"brief"`
	Anchor        *appcontent.Anchor          `json:"anchor"`
	AssignedAgent string                      `json:"assignedAgent"`
	Kind          appcontent.AgentRequestKind `json:"kind"`
	ThreadID      string                      `json:"threadId"`
}

// UpdateIllustrationRequestPayload is the PATCH /v1/agent-requests/{id} (and the
// back-compat /v1/illustration-requests/{id}) payload. Nil/empty fields keep
// the stored value. Deliverable, when set alongside a transition to
// "delivered", is the agent's result: it is posted back into the linked thread
// as an isAgent message (ISI-7820 result callback; P4 renders it).
type UpdateIllustrationRequestPayload struct {
	Status        *appcontent.IllustrationStatus `json:"status"`
	AssignedAgent *string                        `json:"assignedAgent"`
	Deliverable   string                         `json:"deliverable"`
	// Asset, when set alongside a transition to "delivered", is the first-class
	// design asset (ISI-8207 Phase 1 BE): its image bytes are stored as a blob
	// served by URL and its reference stamped onto the request, alongside (not
	// replacing) the legacy text Deliverable. Only meaningful on delivery (same
	// rule as Deliverable); a stray Asset on any other transition is rejected.
	Asset *AssetUpload `json:"asset,omitempty"`
	// Feedback is the owner's request-changes note (ISI-8230): it is REQUIRED on,
	// and only meaningful for, the delivered → requested transition — sending a
	// delivered design back for rework. It is appended to the request's revision
	// history AND posted into the linked review thread with an @mention of the
	// assigned agent. A stray Feedback on any other transition is rejected (mirror
	// of the Deliverable/Asset "delivery-only" rule).
	Feedback string `json:"feedback"`
}

// AssetUpload carries a delivered design's image on the delivery transition
// (ISI-8207). Data is the base64-encoded image bytes; a "data:<mime>;base64,"
// data-URL prefix is accepted and stripped (and its mime adopted when Mime is
// empty). Width/Height are optional pixel dimensions the caller already knows.
// The bytes are decoded and persisted as a blob — never kept as base64 inline.
type AssetUpload struct {
	Mime   string `json:"mime"`
	Data   string `json:"data"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// --- contents ---------------------------------------------------------------

// CreateContent stores a new manual draft owned by the CALLER (§6.3: the owner
// is stamped from the session, never taken from the payload). Manual authoring
// is one of the two ingest paths, so it funnels through the same seam C2 uses
// (ingestDraft) — the single place a draft is validated and inserted.
func (s *Store) CreateContent(ctx context.Context, sess auth.Session, req CreateContentRequest) (appcontent.Content, error) {
	if !s.authorize(sess, sess.Subject) { // §6.3 clause 2: owner == creator
		s.audit(ctx, sess, verbCreate, kindContent, "", false)
		return appcontent.Content{}, ErrForbidden
	}
	out, err := s.ingestDraft(ctx, DepositRequest{
		Owner:      sess.Subject,
		Source:     appcontent.SourceManual,
		Title:      req.Title,
		BodyMD:     req.BodyMD,
		TargetRepo: req.TargetRepo,
		TargetPath: req.TargetPath,
	})
	s.audit(ctx, sess, verbCreate, kindContent, out.ID, err == nil)
	return out, err
}

// GetContent returns one document if §6.3 admits the caller, else
// ErrForbidden. NotFound is safe to reveal (no owner to leak).
func (s *Store) GetContent(ctx context.Context, sess auth.Session, id string) (appcontent.Content, error) {
	c, err := s.db.GetContent(ctx, id)
	if err != nil {
		return appcontent.Content{}, err
	}
	if !s.authorize(sess, c.OwnerSubject) {
		s.audit(ctx, sess, verbGet, kindContent, id, false)
		return appcontent.Content{}, ErrForbidden
	}
	s.audit(ctx, sess, verbGet, kindContent, id, true)
	return c, nil
}

// ListContents returns the documents §6.3 admits: all of them for an Admin,
// only the caller's own for a DevRel (server-side filter, §4).
func (s *Store) ListContents(ctx context.Context, sess auth.Session) ([]appcontent.Content, error) {
	ownerFilter := ""
	if sess.Role != auth.RoleAdmin {
		ownerFilter = sess.Subject
	}
	out, err := s.db.ListContents(ctx, ownerFilter)
	if err != nil {
		s.audit(ctx, sess, verbList, kindContent, "", false)
		return nil, err
	}
	s.audit(ctx, sess, verbList, kindContent, "", true)
	return out, nil
}

// ListRuns returns the pipeline-run records §6.3 admits — all of them for an
// Admin, only the caller's own for a DevRel — applying the SAME tenancy rule as
// ListContents so the Requests view (B1) can merge runs and drafts under one
// predicate. In Phase 1 recycle runs are platform-owned (system:recycle), so a
// DevRel sees none and failed-run diagnostics stay an Admin concern.
func (s *Store) ListRuns(ctx context.Context, sess auth.Session) ([]appcontent.RunRecord, error) {
	ownerFilter := ""
	if sess.Role != auth.RoleAdmin {
		ownerFilter = sess.Subject
	}
	out, err := s.db.ListRuns(ctx, ownerFilter)
	if err != nil {
		s.audit(ctx, sess, verbList, kindPipelineRun, "", false)
		return nil, err
	}
	s.audit(ctx, sess, verbList, kindPipelineRun, "", true)
	return out, nil
}

// ActiveRunsSummary returns the Phase-2 WS0 active-runs aggregate (ISI-8310) the
// caller is §6.3-admitted to: tenant-wide for an Admin, scoped to the caller's
// own drafts for a DevRel — the SAME content-owner tenancy ListContents applies,
// so the returned Docs line up 1:1 with the drafts the caller can see and back
// the content-list badge directly. One grouped query (no N+1); counts only
// in-flight runs (requested/in_progress).
func (s *Store) ActiveRunsSummary(ctx context.Context, sess auth.Session) (appcontent.ActiveRunsSummary, error) {
	ownerFilter := ""
	if sess.Role != auth.RoleAdmin {
		ownerFilter = sess.Subject
	}
	out, err := s.db.ActiveRunsSummary(ctx, ownerFilter)
	if err != nil {
		s.audit(ctx, sess, verbList, kindActiveRuns, "", false)
		return appcontent.ActiveRunsSummary{}, err
	}
	s.audit(ctx, sess, verbList, kindActiveRuns, "", true)
	return out, nil
}

// TenantActiveRuns returns the UNFILTERED tenant-wide active-runs aggregate
// (ISI-8310) for the `contentremixer.booth.active_runs` gauge (ISI-8338, plan
// §4.5): the same "N agents working" totals the global pill shows, as a
// first-class metric. It deliberately bypasses the §6.3 owner scoping and the
// audit log — the observable-gauge callback is a system scrape on the Collector's
// cadence, not a user read, so it must see every tenant's runs and must not spam
// the audit trail. Keep this OFF the request path; only the metrics callback
// calls it.
func (s *Store) TenantActiveRuns(ctx context.Context) (appcontent.ActiveRunsSummary, error) {
	return s.db.ActiveRunsSummary(ctx, "")
}

// requireBodyEditable enforces plan decision Q2 (ISI-8211): a draft body is
// editable only while the draft is in draft/in_review. Once it is approved or
// published the body LOCKS, so an in-flight PR's content can't drift from what
// the draft shipped. This is the authoritative server gate: it backs both the
// interactive PUT /v1/content/{id} (UpdateContent) and the restore path
// (RestoreRevision), so a direct API call is rejected regardless of client. The
// FE mirrors it by hiding the edit toggle and the "Restore this version" button
// on a locked draft, but the lock does not depend on the client enforcing it.
// Only the BODY is locked — status transitions (e.g. approved→published) and
// other metadata patches stay allowed.
func requireBodyEditable(cur appcontent.Content) error {
	if appcontent.IsPRHandoff(cur.Status) {
		return fmt.Errorf("%w: a %s draft is locked; its body cannot be edited or restored (move it back to draft or in_review first)", ErrBadRequest, cur.Status)
	}
	return nil
}

// UpdateContent patches a document the caller owns (or is Admin over). The
// owner field is not patchable — tenancy never moves.
func (s *Store) UpdateContent(ctx context.Context, sess auth.Session, id string, req UpdateContentRequest) (appcontent.Content, error) {
	cur, err := s.db.GetContent(ctx, id)
	if err != nil {
		return appcontent.Content{}, err
	}
	if !s.authorize(sess, cur.OwnerSubject) {
		s.audit(ctx, sess, verbUpdate, kindContent, id, false)
		return appcontent.Content{}, ErrForbidden
	}
	if req.Status != nil && !appcontent.ValidContentStatus(*req.Status) {
		return appcontent.Content{}, fmt.Errorf("%w: unknown content status %q", ErrBadRequest, *req.Status)
	}
	// Q2 status gate (ISI-8211): a body-changing patch is rejected on an
	// approved/published draft. Keyed on the CURRENT status, so the lock applies
	// only once the draft has already left the editable states.
	if req.BodyMD != nil {
		if err := requireBodyEditable(cur); err != nil {
			s.audit(ctx, sess, verbUpdate, kindContent, id, false)
			return appcontent.Content{}, err
		}
	}
	// PR-eligibility invariant (ISI-7971) — the interactive write path. A draft
	// with no target "remains editable but is not PR-eligible": the edit
	// succeeds, the approve does not.
	if err := requirePRTarget(req.Status, req.TargetRepo, req.TargetPath, cur.TargetRepo, cur.TargetPath); err != nil {
		return appcontent.Content{}, err
	}
	out, err := s.db.UpdateContent(ctx, id, appcontent.ContentPatch{
		Title:      req.Title,
		BodyMD:     req.BodyMD,
		Status:     req.Status,
		TargetRepo: req.TargetRepo,
		TargetPath: req.TargetPath,
		// Opt into the DB-layer optimistic-lock CAS when the caller sent the
		// updated_at it read (ISI-8181 S3): a concurrent edit makes this
		// ErrConflict instead of a silent last-writer-wins overwrite.
		ExpectUpdatedAt: req.ExpectUpdatedAt,
		// Attribute the revision captured when the body changes (ISI-8179 S1).
		Author:     sess.Subject,
		AuthorRole: string(sess.Role),
	})
	if err != nil {
		s.audit(ctx, sess, verbUpdate, kindContent, id, false)
		return appcontent.Content{}, err
	}
	s.audit(ctx, sess, verbUpdate, kindContent, id, true)
	return out, nil
}

// WaiveFinding records a reviewer's explicit waiver of ONE scrub finding so it
// no longer blocks the approval→publish gate (C4, ISI-7972). It is the human
// counterpart to the system Backfill seam C2/C3 use: §6.3-gated against the
// draft owner and audited under the caller, with WaivedBy stamped from the
// session (§6.4 attribution). The finding is addressed by index plus a rule
// guard so a concurrent re-scrub cannot waive the wrong one; waiving an already
// waived finding is an idempotent no-op that keeps the first waiver's name.
// Resolution — the finding dropping out of the slice entirely — is C2's
// re-scrub of a fixed body, not this call (plan: findings are resolved OR
// waived; waive is the keep-but-accept decision).
//
// The waive is a read-modify-write of the whole scrub_findings slice, so it
// contends with a C2 Backfill re-scrub that rewrites the same column (ISI-8005).
// To avoid clobbering a concurrent re-scrub — silently dropping a newly-found
// secret/PII block, or resurrecting a resolved one — the write is an
// optimistic-lock CAS on updated_at: a racing re-scrub makes it ErrConflict, and
// we re-read the FRESH slice and re-apply the waive by index+rule, preserving
// whatever the re-scrub added. The rule guard then rejects (ErrBadRequest) a
// re-scrub that moved or resolved the targeted finding, so the caller refreshes.
func (s *Store) WaiveFinding(ctx context.Context, sess auth.Session, id string, req WaiveFindingRequest) (appcontent.Content, error) {
	const maxAttempts = 3
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		cur, err := s.db.GetContent(ctx, id)
		if err != nil {
			return appcontent.Content{}, err
		}
		if !s.authorize(sess, cur.OwnerSubject) {
			s.audit(ctx, sess, verbWaive, kindContent, id, false)
			return appcontent.Content{}, ErrForbidden
		}
		if req.Index < 0 || req.Index >= len(cur.ScrubFindings) {
			s.audit(ctx, sess, verbWaive, kindContent, id, false)
			return appcontent.Content{}, fmt.Errorf("%w: finding index %d out of range (%d finding(s))", ErrBadRequest, req.Index, len(cur.ScrubFindings))
		}
		// Replace the slice wholesale (ContentPatch semantics) rather than mutating
		// the stored value in place.
		findings := append([]appcontent.ScrubFinding(nil), cur.ScrubFindings...)
		f := findings[req.Index]
		if req.Rule != "" && f.Rule != req.Rule {
			s.audit(ctx, sess, verbWaive, kindContent, id, false)
			return appcontent.Content{}, fmt.Errorf("%w: finding %d is %q, not %q (re-scrubbed?)", ErrBadRequest, req.Index, f.Rule, req.Rule)
		}
		if f.Waived { // idempotent: keep the original waiver's attribution
			s.audit(ctx, sess, verbWaive, kindContent, id, true)
			return cur, nil
		}
		f.Waived = true
		f.WaivedBy = sess.Subject
		findings[req.Index] = f
		expect := cur.UpdatedAt
		out, err := s.db.UpdateContent(ctx, id, appcontent.ContentPatch{
			ScrubFindings:   findings,
			ExpectUpdatedAt: &expect,
		})
		if errors.Is(err, ErrConflict) { // a concurrent writer won the row; re-read and re-apply.
			lastErr = err
			continue
		}
		if err != nil {
			s.audit(ctx, sess, verbWaive, kindContent, id, false)
			return appcontent.Content{}, err
		}
		s.audit(ctx, sess, verbWaive, kindContent, id, true)
		return out, nil
	}
	s.audit(ctx, sess, verbWaive, kindContent, id, false)
	return appcontent.Content{}, lastErr
}

// DeleteContent removes a document the caller owns (or is Admin over); the
// schema cascades comments, threads, and illustration requests.
func (s *Store) DeleteContent(ctx context.Context, sess auth.Session, id string) error {
	cur, err := s.db.GetContent(ctx, id)
	if err != nil {
		return err
	}
	if !s.authorize(sess, cur.OwnerSubject) {
		s.audit(ctx, sess, verbDelete, kindContent, id, false)
		return ErrForbidden
	}
	if err := s.db.DeleteContent(ctx, id); err != nil {
		s.audit(ctx, sess, verbDelete, kindContent, id, false)
		return err
	}
	s.audit(ctx, sess, verbDelete, kindContent, id, true)
	return nil
}

// --- revisions (ISI-8179 S1) ------------------------------------------------
//
// Revisions ride the SAME §6.3 tenancy as their parent document: whoever may
// read/edit the draft may read its history and restore a snapshot. The gate
// loads the parent via authorizedContent (which audits the access) so a caller
// can never list, read, or restore revisions of a document they cannot see.

// ListRevisions returns a document's revision history (metadata only) to anyone
// §6.3 admits to the parent document.
func (s *Store) ListRevisions(ctx context.Context, sess auth.Session, contentID string) ([]appcontent.Revision, error) {
	if _, err := s.authorizedContent(ctx, sess, contentID, verbList, kindRevision); err != nil {
		return nil, err
	}
	return s.db.ListRevisions(ctx, contentID)
}

// GetRevision returns one snapshot (with its body) to anyone §6.3 admits to the
// parent document.
func (s *Store) GetRevision(ctx context.Context, sess auth.Session, contentID string, revisionNo int) (appcontent.Revision, error) {
	if _, err := s.authorizedContent(ctx, sess, contentID, verbGet, kindRevision); err != nil {
		return appcontent.Revision{}, err
	}
	return s.db.GetRevision(ctx, contentID, revisionNo)
}

// RestoreRevision non-destructively restores an older snapshot: it writes the
// restored body through the NORMAL edit path (UpdateContent), which captures it
// as a new head revision — nothing in history is lost (ISI-8179 S1). Restoring
// a snapshot whose body already matches the live body is an idempotent no-op
// (UpdateContent captures nothing when the body is unchanged). The caller must
// be §6.3-authorized to edit the document, and the restore is attributed to the
// session with a summary noting which revision it came from.
func (s *Store) RestoreRevision(ctx context.Context, sess auth.Session, contentID string, revisionNo int) (appcontent.Content, error) {
	cur, err := s.authorizedContent(ctx, sess, contentID, verbCreate, kindRevision)
	if err != nil {
		return appcontent.Content{}, err
	}
	// Q2 status gate (ISI-8211): restore rewrites body_md, so it obeys the same
	// lock as a direct edit — rejected on an approved/published draft.
	if err := requireBodyEditable(cur); err != nil {
		s.audit(ctx, sess, verbCreate, kindRevision, contentID, false)
		return appcontent.Content{}, err
	}
	rev, err := s.db.GetRevision(ctx, contentID, revisionNo)
	if err != nil {
		return appcontent.Content{}, err
	}
	summary := fmt.Sprintf("Restore of revision %d", revisionNo)
	out, err := s.db.UpdateContent(ctx, contentID, appcontent.ContentPatch{
		BodyMD:     &rev.BodyMD,
		Author:     sess.Subject,
		AuthorRole: string(sess.Role),
		Summary:    &summary,
	})
	if err != nil {
		s.audit(ctx, sess, verbCreate, kindRevision, contentID, false)
		return appcontent.Content{}, err
	}
	s.audit(ctx, sess, verbCreate, kindRevision, contentID, true)
	return out, nil
}

// --- ingest seam (ISI-7968) -------------------------------------------------
//
// Deposit and Backfill are THE internal entry points other workstreams use to
// put content into /content and to annotate it afterwards. They take an explicit
// actor/owner instead of an auth.Session because the callers run server-side with
// no interactive session (C2 recycle deposit on a GitHub webhook; C2 scrub and
// C3 publish back-fill). Every call is still audited — under the named system
// actor — and still routes through the one validate-and-insert helper the
// interactive CreateContent uses, so there is a single funnel for new drafts.
//
// Contract for callers (C2/C5):
//   - Recycle deposit: Deposit({Owner, Source: SourceRecycle, Origin: {Repo,
//     Issue}, Title, BodyMD, TargetRepo, TargetPath}). Owner is the DevRel the
//     draft belongs to (its §6.3 tenant); it must be non-empty or the draft is
//     invisible to everyone but an Admin.
//   - Manual authoring: handled by CreateContent, which delegates here with
//     Source: SourceManual.
//   - Scrub annotation (C2) / PR back-fill (C3): Backfill(id, {ScrubFindings}
//     / {PRURL, Status}). Nil fields keep the stored value.

// systemActor labels ingest-seam audit rows whose caller has no session.
const systemActor = "system:ingest"

// DepositRequest is the ingest seam's input — the single shape every new draft
// is deposited with. Owner, Source, and Title are required.
type DepositRequest struct {
	Owner      string
	Source     appcontent.ContentSource
	Title      string
	BodyMD     string
	Origin     *appcontent.Origin
	TargetRepo string
	TargetPath string
	// SourceMD is the source text a recycled draft was generated from, captured
	// at ingest for the source↔generated compare view (ISI-8056/B2).
	SourceMD string
}

// BackfillRequest is the back-fill seam's input: the system-side annotation
// C2/C3 apply after a draft exists. Nil fields keep the stored value; a non-nil
// ScrubFindings replaces the stored slice.
type BackfillRequest struct {
	Status        *appcontent.ContentStatus
	TargetRepo    *string
	TargetPath    *string
	ScrubFindings []appcontent.ScrubFinding
	PRURL         *string
}

// Deposit inserts a new draft through the ingest seam and audits it under the
// system actor. Callers that have a session (interactive create) use
// CreateContent instead; this is for server-side workstreams.
func (s *Store) Deposit(ctx context.Context, req DepositRequest) (appcontent.Content, error) {
	out, err := s.ingestDraft(ctx, req)
	s.auditSystem(ctx, verbCreate, kindContent, out.ID, err == nil)
	return out, err
}

// ingestDraft is the one validate-and-insert path for a new draft, shared by
// Deposit (system) and CreateContent (session). It performs NO authz/audit —
// its two callers own that — so the single invariant it enforces is input
// validity and the stamping of defaults.
func (s *Store) ingestDraft(ctx context.Context, req DepositRequest) (appcontent.Content, error) {
	if req.Owner == "" {
		return appcontent.Content{}, fmt.Errorf("%w: owner is required", ErrBadRequest)
	}
	if req.Title == "" {
		return appcontent.Content{}, fmt.Errorf("%w: title is required", ErrBadRequest)
	}
	source := req.Source
	if source == "" {
		source = appcontent.SourceManual
	}
	if !appcontent.ValidContentSource(source) {
		return appcontent.Content{}, fmt.Errorf("%w: unknown content source %q", ErrBadRequest, source)
	}
	c := appcontent.Content{
		ID:           newID(),
		OwnerSubject: req.Owner,
		Title:        req.Title,
		BodyMD:       req.BodyMD,
		Status:       appcontent.ContentDraft,
		Source:       source,
		Origin:       req.Origin,
		TargetRepo:   req.TargetRepo,
		TargetPath:   req.TargetPath,
		SourceMD:     req.SourceMD,
	}
	if err := s.db.InsertContent(ctx, c); err != nil {
		return appcontent.Content{}, err
	}
	return s.db.GetContent(ctx, c.ID)
}

// Backfill applies a system-side annotation to an existing draft (C2 scrub
// findings, C3 PR link / status) and audits it under the system actor. It does
// not re-check §6.3 — the caller is a trusted workstream, not a user session —
// but it DOES re-apply the PR-eligibility invariant (ISI-7971) so a draft can
// never reach a PR-handoff state without a target even on the system path. C3
// operates post-approval so this is normally a no-op; it fails closed if a
// caller ever tries to publish a targetless draft directly.
func (s *Store) Backfill(ctx context.Context, id string, req BackfillRequest) (appcontent.Content, error) {
	if req.Status != nil && !appcontent.ValidContentStatus(*req.Status) {
		return appcontent.Content{}, fmt.Errorf("%w: unknown content status %q", ErrBadRequest, *req.Status)
	}
	if req.Status != nil && appcontent.IsPRHandoff(*req.Status) {
		cur, err := s.db.GetContent(ctx, id)
		if err != nil {
			return appcontent.Content{}, err
		}
		if err := requirePRTarget(req.Status, req.TargetRepo, req.TargetPath, cur.TargetRepo, cur.TargetPath); err != nil {
			return appcontent.Content{}, err
		}
	}
	out, err := s.db.UpdateContent(ctx, id, appcontent.ContentPatch{
		Status:        req.Status,
		TargetRepo:    req.TargetRepo,
		TargetPath:    req.TargetPath,
		ScrubFindings: req.ScrubFindings,
		PRURL:         req.PRURL,
	})
	s.auditSystem(ctx, verbUpdate, kindContent, id, err == nil)
	return out, err
}

// requirePRTarget enforces the PR-eligibility invariant (ISI-7971): a draft may
// only enter a PR-handoff state (approved/published) once it names BOTH a target
// repo and path. effRepo/effPath is the EFFECTIVE target — the patch value when
// this request sets it, else the stored value. Shared by the interactive
// (UpdateContent) and system (Backfill) write paths so the rule is genuinely
// enforced at the whole write seam and is source-agnostic. Values are trimmed so
// a whitespace-only target cannot slip past a direct API caller (review F3).
func requirePRTarget(next *appcontent.ContentStatus, patchRepo, patchPath *string, storedRepo, storedPath string) error {
	if next == nil || !appcontent.IsPRHandoff(*next) {
		return nil
	}
	effRepo, effPath := storedRepo, storedPath
	if patchRepo != nil {
		effRepo = *patchRepo
	}
	if patchPath != nil {
		effPath = *patchPath
	}
	if strings.TrimSpace(effRepo) == "" || strings.TrimSpace(effPath) == "" {
		return fmt.Errorf("%w: a draft needs a target repo and path before it can be %s", ErrBadRequest, *next)
	}
	return nil
}

// --- comments ---------------------------------------------------------------

// ListComments returns a document's inline comments to anyone §6.3 admits to
// the document.
func (s *Store) ListComments(ctx context.Context, sess auth.Session, contentID string) ([]appcontent.Comment, error) {
	if _, err := s.authorizedContent(ctx, sess, contentID, verbList, kindComment); err != nil {
		return nil, err
	}
	flat, err := s.db.ListComments(ctx, contentID)
	if err != nil {
		return nil, err
	}
	return nestComments(flat), nil
}

// nestComments turns the flat, oldest-first comment rows into the
// list-with-replies view (ISI-8261 WS1): roots in order, each carrying its reply
// chain in Replies (also oldest-first). A reply whose parent is missing (should
// not happen under the ON DELETE CASCADE FK) is surfaced as a root so it is never
// silently dropped.
func nestComments(flat []appcontent.Comment) []appcontent.Comment {
	roots := make([]appcontent.Comment, 0, len(flat))
	idx := make(map[string]int, len(flat)) // comment id -> position in roots
	for _, c := range flat {
		if c.ParentID == "" {
			idx[c.ID] = len(roots)
			roots = append(roots, c)
		}
	}
	for _, c := range flat {
		if c.ParentID == "" {
			continue
		}
		if i, ok := idx[c.ParentID]; ok {
			roots[i].Replies = append(roots[i].Replies, c)
		} else {
			roots = append(roots, c) // orphaned reply — never drop it
		}
	}
	return roots
}

// CreateComment adds an anchored inline comment. The author is stamped from
// the session; the anchor must be a sane text range (0 ≤ start ≤ end).
func (s *Store) CreateComment(ctx context.Context, sess auth.Session, contentID string, req CreateCommentRequest) (appcontent.Comment, error) {
	if _, err := s.authorizedContent(ctx, sess, contentID, verbCreate, kindComment); err != nil {
		return appcontent.Comment{}, err
	}
	if req.Body == "" {
		return appcontent.Comment{}, fmt.Errorf("%w: comment body is required", ErrBadRequest)
	}
	if req.Anchor.Start < 0 || req.Anchor.End < req.Anchor.Start {
		return appcontent.Comment{}, fmt.Errorf("%w: anchor must satisfy 0 <= start <= end", ErrBadRequest)
	}
	// Reply path (ISI-8261 WS1): the parent must exist under this document and be
	// a root — threads are one level deep (spec §2), so a reply-to-a-reply is
	// rejected. A reply inherits the root's anchor; its own anchor field is ignored.
	if req.ParentID != "" {
		flat, err := s.db.ListComments(ctx, contentID)
		if err != nil {
			return appcontent.Comment{}, err
		}
		var parent *appcontent.Comment
		for i := range flat {
			if flat[i].ID == req.ParentID {
				parent = &flat[i]
				break
			}
		}
		if parent == nil {
			return appcontent.Comment{}, fmt.Errorf("%w: parent comment %s not found on this document", ErrBadRequest, req.ParentID)
		}
		if parent.ParentID != "" {
			return appcontent.Comment{}, fmt.Errorf("%w: cannot reply to a reply; reply to the root comment %s", ErrBadRequest, parent.ParentID)
		}
		req.Anchor = appcontent.Anchor{}
	}
	for i, m := range req.Mentions {
		if !appcontent.ValidMentionKind(m.Kind) {
			return appcontent.Comment{}, fmt.Errorf("%w: mention %d has unknown kind %q", ErrBadRequest, i, m.Kind)
		}
		if m.Ref == "" {
			return appcontent.Comment{}, fmt.Errorf("%w: mention %d is missing a ref", ErrBadRequest, i)
		}
		// Offsets are advisory anchors into Body (the client computes them in
		// UTF-16 units); only sanity-check their ordering so an encoding skew
		// against Go's rune count can never false-reject a valid mention.
		if m.Start < 0 || m.End < m.Start {
			return appcontent.Comment{}, fmt.Errorf("%w: mention %d span must satisfy 0 <= start <= end", ErrBadRequest, i)
		}
	}
	c := appcontent.Comment{
		ID:            newID(),
		ContentID:     contentID,
		AuthorSubject: sess.Subject,
		Body:          req.Body,
		Anchor:        req.Anchor,
		Mentions:      req.Mentions,
		ParentID:      req.ParentID,
	}
	if err := s.db.InsertComment(ctx, c); err != nil {
		s.audit(ctx, sess, verbCreate, kindComment, c.ID, false)
		return appcontent.Comment{}, err
	}
	s.audit(ctx, sess, verbCreate, kindComment, c.ID, true)
	return c, nil
}

// ResolveComment toggles a comment's resolved flag (ISI-7821 P4). The comment
// must belong to the addressed document, and the caller must be §6.3-authorized
// to update collaboration on it (same verb/kind as any comment mutation).
func (s *Store) ResolveComment(ctx context.Context, sess auth.Session, contentID, commentID string, resolved bool) (appcontent.Comment, error) {
	if _, err := s.authorizedContent(ctx, sess, contentID, verbUpdate, kindComment); err != nil {
		return appcontent.Comment{}, err
	}
	c, err := s.db.SetCommentResolved(ctx, commentID, contentID, resolved)
	if err != nil {
		s.audit(ctx, sess, verbUpdate, kindComment, commentID, false)
		return appcontent.Comment{}, err
	}
	// ISI-8262 (WS2): reopening an agent-resolved comment re-runs the agent.
	// Reuse the ISI-8230 request-changes loop keyed on the comment — if a linked
	// request is `delivered`, flip it back to `requested` (the reopen note becomes
	// the revision feedback the consumer folds in, ISI-8232) so the fulfillment
	// loop re-claims and re-runs it. A no-op when the comment has no linked
	// delivered request, so it is safe on every reopen.
	if !resolved {
		note := appcontent.RevisionNote{Note: "(reopened for re-run)", By: sess.Subject, At: time.Now().UTC()}
		if _, err := s.db.RequeueByComment(ctx, commentID, note); err != nil {
			s.audit(ctx, sess, verbUpdate, kindComment, commentID, false)
			return appcontent.Comment{}, err
		}
	}
	s.audit(ctx, sess, verbUpdate, kindComment, commentID, true)
	return c, nil
}

// AssignComment sets or clears the thread assignee on a root comment (ISI-8261
// WS1, spec §4). It gates twice: the §6.3 document gate (anyone admitted to the
// document) for visibility, then an ownership check mirroring
// UpdateIllustrationRequest — only the thread owner (the root comment's author)
// or an admin may (re)assign. Assignment lives on the root; assigning a reply is
// rejected. A nil assignee unassigns; a set assignee must name a known mention
// namespace (agent|person) and a non-empty ref.
func (s *Store) AssignComment(ctx context.Context, sess auth.Session, contentID, commentID string, a *appcontent.Assignee) (appcontent.Comment, error) {
	if _, err := s.authorizedContent(ctx, sess, contentID, verbUpdate, kindComment); err != nil {
		return appcontent.Comment{}, err
	}
	if a != nil {
		if !appcontent.ValidMentionKind(a.Kind) {
			return appcontent.Comment{}, fmt.Errorf("%w: unknown assignee kind %q", ErrBadRequest, a.Kind)
		}
		if a.Ref == "" {
			return appcontent.Comment{}, fmt.Errorf("%w: assignee ref is required", ErrBadRequest)
		}
		// ISI-8287: assigning an agent below dispatches a kind=generic request the
		// operator's ContentFulfiller satisfies with PROSE. Refuse a persona that
		// produces media up front — otherwise it posts wrong-type prose back into
		// the thread and auto-resolves the comment (confusing, not a crash; the
		// requeue is already capped). Reject before any state mutation. An unknown
		// ref (a live CRD agent beyond the static directory) stays unguarded.
		// ponytail: upgrade path (ISI-8262 option b) is to map a media assignee to
		// a kind=design request + a comment→media fulfiller instead of rejecting.
		if a.Kind == appcontent.MentionAgent {
			if m, ok := appcontent.AgentMentionByRef(a.Ref); ok && m.Produces == appcontent.AgentOutputMedia {
				return appcontent.Comment{}, fmt.Errorf("%w: agent %q produces %s; comment assignments are fulfilled with prose only", ErrBadRequest, a.Ref, m.Produces)
			}
		}
	}
	flat, err := s.db.ListComments(ctx, contentID)
	if err != nil {
		return appcontent.Comment{}, err
	}
	var target *appcontent.Comment
	for i := range flat {
		if flat[i].ID == commentID {
			target = &flat[i]
			break
		}
	}
	if target == nil {
		return appcontent.Comment{}, ErrNotFound
	}
	if target.ParentID != "" {
		return appcontent.Comment{}, fmt.Errorf("%w: a reply cannot be assigned; assign its root thread", ErrBadRequest)
	}
	isOwner := sess.Subject != "" && sess.Subject == target.AuthorSubject
	isAdmin := sess.Role == auth.RoleAdmin
	if !isOwner && !isAdmin {
		s.audit(ctx, sess, verbUpdate, kindComment, commentID, false)
		return appcontent.Comment{}, ErrForbidden
	}
	c, err := s.db.SetCommentAssignee(ctx, commentID, contentID, a)
	if err != nil {
		s.audit(ctx, sess, verbUpdate, kindComment, commentID, false)
		return appcontent.Comment{}, err
	}
	// ISI-8262 (WS2): assigning an agent to a comment thread dispatches the
	// existing fulfillment engine. Spawn a linked AgentRequest (kind=generic,
	// routed purely by assigned agent) carrying the comment link; the fulfillment
	// consumer claims it, runs the agent on the comment's ask, posts its reply
	// back into this thread and auto-resolves the comment (consumer deliver()).
	// The request id is keyed on the comment so re-asserting the SAME assignment
	// is idempotent (InsertIllustrationRequest is ON CONFLICT DO NOTHING) and a
	// reopen re-queues THIS row (RequeueByComment). Only an agent assignee
	// dispatches; a person assignee / unassign is a plain assignment.
	//
	// ponytail: re-assigning an EXISTING linked request to a DIFFERENT agent, and
	// cancelling it on unassign, are out of WS2's acceptance (assign→create,
	// deliver→resolve, reopen→requeue). The idempotent create leaves the first
	// agent's request in place; WS4 (lifecycle chips) owns re-route/cancel.
	if a != nil && a.Kind == appcontent.MentionAgent {
		brief := c.Body
		if strings.TrimSpace(brief) == "" {
			brief = "Address this comment thread."
		}
		agentLabel := a.Label
		if agentLabel == "" {
			agentLabel = a.Ref
		}
		r := appcontent.IllustrationRequest{
			ID:            "comreq-" + commentID,
			ContentID:     contentID,
			OwnerSubject:  c.AuthorSubject, // the thread owner controls the lifecycle
			AssignedAgent: agentLabel,
			Kind:          appcontent.KindGeneric,
			Status:        appcontent.IllustrationRequested,
			Brief:         brief,
			Anchor:        &c.Anchor,
			CommentID:     commentID,
		}
		if err := s.db.InsertIllustrationRequest(ctx, r); err != nil {
			s.audit(ctx, sess, verbCreate, kindIllustration, r.ID, false)
			return appcontent.Comment{}, err
		}
		s.audit(ctx, sess, verbCreate, kindIllustration, r.ID, true)
	}
	s.audit(ctx, sess, verbUpdate, kindComment, commentID, true)
	return c, nil
}

// --- review threads -----------------------------------------------------------

// ListReviewThreads returns a document's peer-review threads (with messages)
// to anyone §6.3 admits to the document.
func (s *Store) ListReviewThreads(ctx context.Context, sess auth.Session, contentID string) ([]appcontent.ReviewThread, error) {
	if _, err := s.authorizedContent(ctx, sess, contentID, verbList, kindThread); err != nil {
		return nil, err
	}
	return s.db.ListThreads(ctx, contentID)
}

// CreateReview opens a new thread on the document, or — when req.ThreadID is
// set — appends req.Body as a message to that thread. Both paths gate on the
// parent document's §6.3 owner; authors are stamped from the session.
func (s *Store) CreateReview(ctx context.Context, sess auth.Session, contentID string, req CreateReviewRequest) (appcontent.ReviewThread, error) {
	if _, err := s.authorizedContent(ctx, sess, contentID, verbCreate, kindThread); err != nil {
		return appcontent.ReviewThread{}, err
	}
	if req.Body == "" {
		return appcontent.ReviewThread{}, fmt.Errorf("%w: review body is required", ErrBadRequest)
	}
	if req.ThreadID == "" {
		if req.Subject == "" {
			return appcontent.ReviewThread{}, fmt.Errorf("%w: thread subject is required", ErrBadRequest)
		}
		t := appcontent.ReviewThread{
			ID:        newID(),
			ContentID: contentID,
			Subject:   req.Subject,
			Status:    appcontent.ThreadOpen,
			CreatedBy: sess.Subject,
		}
		first := appcontent.ReviewMessage{
			ID:            newID(),
			ThreadID:      t.ID,
			AuthorSubject: sess.Subject,
			Body:          req.Body,
		}
		if err := s.db.InsertThread(ctx, t, first); err != nil {
			s.audit(ctx, sess, verbCreate, kindThread, t.ID, false)
			return appcontent.ReviewThread{}, err
		}
		s.audit(ctx, sess, verbCreate, kindThread, t.ID, true)
		return s.db.GetThread(ctx, t.ID)
	}
	// Reply path: the thread must belong to the addressed document.
	t, err := s.db.GetThread(ctx, req.ThreadID)
	if err != nil {
		return appcontent.ReviewThread{}, err
	}
	if t.ContentID != contentID {
		return appcontent.ReviewThread{}, fmt.Errorf("%w: thread %s does not belong to content %s", ErrBadRequest, req.ThreadID, contentID)
	}
	m := appcontent.ReviewMessage{
		ID:            newID(),
		ThreadID:      t.ID,
		AuthorSubject: sess.Subject,
		Body:          req.Body,
	}
	if err := s.db.InsertMessage(ctx, m); err != nil {
		s.audit(ctx, sess, verbCreate, kindThread, t.ID, false)
		return appcontent.ReviewThread{}, err
	}
	s.audit(ctx, sess, verbCreate, kindThread, t.ID, true)
	return s.db.GetThread(ctx, t.ID)
}

// ResolveReviewThread marks a thread resolved. The thread must belong to the
// document; the caller must be §6.3-authorized for the document.
func (s *Store) ResolveReviewThread(ctx context.Context, sess auth.Session, contentID, threadID string) (appcontent.ReviewThread, error) {
	if _, err := s.authorizedContent(ctx, sess, contentID, verbUpdate, kindThread); err != nil {
		return appcontent.ReviewThread{}, err
	}
	t, err := s.db.GetThread(ctx, threadID)
	if err != nil {
		return appcontent.ReviewThread{}, err
	}
	if t.ContentID != contentID {
		return appcontent.ReviewThread{}, fmt.Errorf("%w: thread %s does not belong to content %s", ErrBadRequest, threadID, contentID)
	}
	if err := s.db.SetThreadStatus(ctx, threadID, appcontent.ThreadResolved); err != nil {
		s.audit(ctx, sess, verbUpdate, kindThread, threadID, false)
		return appcontent.ReviewThread{}, err
	}
	s.audit(ctx, sess, verbUpdate, kindThread, threadID, true)
	return s.db.GetThread(ctx, threadID)
}

// --- review verdicts ----------------------------------------------------------

// reviewVerdicts is the closed set of persisted verdict values (ISI-8280). It
// mirrors the FE ReviewPanel ReviewVerdict union minus the synthetic "pending"
// roll-up, which is never submitted.
var reviewVerdicts = map[string]bool{
	"approved":          true,
	"changes-requested": true,
	"commented":         true,
}

// ListReviewVerdicts returns the latest verdict per reviewer for a document
// (ISI-8280) to anyone §6.3 admits to the document.
func (s *Store) ListReviewVerdicts(ctx context.Context, sess auth.Session, contentID string) ([]appcontent.ReviewVerdict, error) {
	if _, err := s.authorizedContent(ctx, sess, contentID, verbList, kindVerdict); err != nil {
		return nil, err
	}
	return s.db.ListReviewVerdicts(ctx, contentID)
}

// SubmitReviewVerdict persists one reviewer's verdict on a document (ISI-8280 —
// replaces the ReviewPanel façade). The reviewer is stamped from the session;
// the caller must be §6.3-authorized for the document. Returns the latest
// verdict per reviewer so the panel can re-render without a second fetch.
func (s *Store) SubmitReviewVerdict(ctx context.Context, sess auth.Session, contentID string, req SubmitReviewVerdictRequest) ([]appcontent.ReviewVerdict, error) {
	if _, err := s.authorizedContent(ctx, sess, contentID, verbCreate, kindVerdict); err != nil {
		return nil, err
	}
	if !reviewVerdicts[req.Verdict] {
		return nil, fmt.Errorf("%w: unknown verdict %q", ErrBadRequest, req.Verdict)
	}
	v := appcontent.ReviewVerdict{
		ID:              newID(),
		ContentID:       contentID,
		ReviewerSubject: sess.Subject,
		Verdict:         req.Verdict,
		Note:            req.Note,
	}
	if err := s.db.InsertReviewVerdict(ctx, v); err != nil {
		s.audit(ctx, sess, verbCreate, kindVerdict, v.ID, false)
		return nil, err
	}
	s.audit(ctx, sess, verbCreate, kindVerdict, v.ID, true)
	return s.db.ListReviewVerdicts(ctx, contentID)
}

// --- illustration requests ------------------------------------------------------

// CreateIllustrationRequest files a new illustration request on a document the
// caller is §6.3-authorized for. The requester is stamped as owner; the
// assigned agent defaults to the Graphic Designer (plan §3.2 B3).
func (s *Store) CreateIllustrationRequest(ctx context.Context, sess auth.Session, contentID string, req CreateIllustrationRequestPayload) (appcontent.IllustrationRequest, error) {
	if _, err := s.authorizedContent(ctx, sess, contentID, verbCreate, kindIllustration); err != nil {
		return appcontent.IllustrationRequest{}, err
	}
	if req.Brief == "" {
		return appcontent.IllustrationRequest{}, fmt.Errorf("%w: brief is required", ErrBadRequest)
	}
	if req.Anchor != nil && (req.Anchor.Start < 0 || req.Anchor.End < req.Anchor.Start) {
		return appcontent.IllustrationRequest{}, fmt.Errorf("%w: anchor must satisfy 0 <= start <= end", ErrBadRequest)
	}
	kind := req.Kind
	if kind == "" {
		kind = appcontent.KindDesign // back-compat: no kind == illustration
	}
	if !appcontent.ValidAgentRequestKind(kind) {
		return appcontent.IllustrationRequest{}, fmt.Errorf("%w: unknown request kind %q", ErrBadRequest, kind)
	}
	// A linked thread must belong to this same document — the deliverable posts
	// back into it, so cross-document linkage would leak a reply across tenants.
	if req.ThreadID != "" {
		t, err := s.db.GetThread(ctx, req.ThreadID)
		if errors.Is(err, ErrNotFound) {
			// A client-supplied, unknown thread is a bad request, not a 404 on
			// the request resource being created.
			return appcontent.IllustrationRequest{}, fmt.Errorf("%w: thread %s not found", ErrBadRequest, req.ThreadID)
		}
		if err != nil {
			return appcontent.IllustrationRequest{}, err
		}
		if t.ContentID != contentID {
			return appcontent.IllustrationRequest{}, fmt.Errorf("%w: thread %s does not belong to content %s", ErrBadRequest, req.ThreadID, contentID)
		}
	}
	assignee := req.AssignedAgent
	if assignee == "" {
		// Kind-aware default (ISI-8367 WS-8): an unassigned video request defaults
		// to the Video Creator, a design request to the Graphic Designer, so the
		// stored assignee is coherent with the media guard below.
		assignee = appcontent.DefaultAssigneeForKind(kind)
	}
	// Fail-closed media guard (ISI-8367 WS-8, mirrors the comment-assign guard
	// ISI-8287): a media request (design/video) must name an assignee whose
	// directory capability covers that kind AND is fulfillable today, else the
	// row would park forever with no live fulfiller — e.g. a video request aimed
	// at the Graphic Designer, or any media kind aimed at a text persona. The
	// request dialog only offers fulfillable media personas, so a rejection here
	// is a client/API contract violation, not a routine UX path. Non-media kinds
	// route through the ContentFulfiller and are not this guard's concern.
	if kind == appcontent.KindDesign || kind == appcontent.KindVideo {
		if !appcontent.MediaFulfillableByLabel(assignee, kind) {
			return appcontent.IllustrationRequest{}, fmt.Errorf("%w: %q cannot fulfill a %q request", ErrBadRequest, assignee, kind)
		}
	}
	r := appcontent.IllustrationRequest{
		ID:            newID(),
		ContentID:     contentID,
		OwnerSubject:  sess.Subject,
		AssignedAgent: assignee,
		Kind:          kind,
		Status:        appcontent.IllustrationRequested,
		Brief:         req.Brief,
		Anchor:        req.Anchor,
		ThreadID:      req.ThreadID,
	}
	if err := s.db.InsertIllustrationRequest(ctx, r); err != nil {
		s.audit(ctx, sess, verbCreate, kindIllustration, r.ID, false)
		return appcontent.IllustrationRequest{}, err
	}
	s.audit(ctx, sess, verbCreate, kindIllustration, r.ID, true)
	return s.db.GetIllustrationRequest(ctx, r.ID)
}

// ListIllustrationRequests is the work-queue read (GET /v1/illustration-
// requests). §6.3 visibility: an Admin sees every row; anyone else sees rows
// they own OR are assigned to. assigneeFilter/statusFilter narrow within that
// visible set (the agent work queue is assigneeFilter == the agent's subject).
func (s *Store) ListIllustrationRequests(ctx context.Context, sess auth.Session, assigneeFilter string, statusFilter appcontent.IllustrationStatus) ([]appcontent.IllustrationRequest, error) {
	if statusFilter != "" && !appcontent.ValidIllustrationStatus(statusFilter) {
		return nil, fmt.Errorf("%w: unknown illustration status %q", ErrBadRequest, statusFilter)
	}
	f := appcontent.RequestFilter{Assignee: assigneeFilter, Status: statusFilter}
	if sess.Role != auth.RoleAdmin {
		f.VisibleTo = sess.Subject
	}
	out, err := s.db.ListIllustrationRequests(ctx, f)
	if err != nil {
		s.audit(ctx, sess, verbList, kindIllustration, "", false)
		return nil, err
	}
	s.audit(ctx, sess, verbList, kindIllustration, "", true)
	return out, nil
}

// GetIllustrationRequest returns one request to its owner, its assigned agent,
// or an Admin (§6.3 clause-2 extension for work items).
func (s *Store) GetIllustrationRequest(ctx context.Context, sess auth.Session, id string) (appcontent.IllustrationRequest, error) {
	r, err := s.db.GetIllustrationRequest(ctx, id)
	if err != nil {
		return appcontent.IllustrationRequest{}, err
	}
	if !s.authorizeWorkItem(sess, r) {
		s.audit(ctx, sess, verbGet, kindIllustration, id, false)
		return appcontent.IllustrationRequest{}, ErrForbidden
	}
	s.audit(ctx, sess, verbGet, kindIllustration, id, true)
	return r, nil
}

// UpdateIllustrationRequest applies status transitions and reassignments.
// Transition rights (who may move a request where):
//
//	requested  → in_progress : the assigned agent (or Admin)
//	requested  → delivered   : the assigned agent (or Admin) — small items may
//	                           be delivered without an explicit start
//	in_progress→ delivered   : the assigned agent (or Admin)
//	delivered  → accepted    : the owner (or Admin)
//	any        → cancelled   : the owner (or Admin)
//
// Reassignment (changing assigned_agent) is owner/Admin-only — an agent cannot
// re-route its own queue. Everything else is a 403.
func (s *Store) UpdateIllustrationRequest(ctx context.Context, sess auth.Session, id string, req UpdateIllustrationRequestPayload) (appcontent.IllustrationRequest, error) {
	r, err := s.db.GetIllustrationRequest(ctx, id)
	if err != nil {
		return appcontent.IllustrationRequest{}, err
	}
	isOwner := sess.Subject != "" && sess.Subject == r.OwnerSubject
	isAssignee := sess.Subject != "" && sess.Subject == r.AssignedAgent
	isAdmin := sess.Role == auth.RoleAdmin
	if !isOwner && !isAssignee && !isAdmin {
		s.audit(ctx, sess, verbUpdate, kindIllustration, id, false)
		return appcontent.IllustrationRequest{}, ErrForbidden
	}
	if req.Status != nil && !appcontent.ValidIllustrationStatus(*req.Status) {
		return appcontent.IllustrationRequest{}, fmt.Errorf("%w: unknown illustration status %q", ErrBadRequest, *req.Status)
	}
	if req.AssignedAgent != nil && *req.AssignedAgent != r.AssignedAgent && !isOwner && !isAdmin {
		s.audit(ctx, sess, verbUpdate, kindIllustration, id, false)
		return appcontent.IllustrationRequest{}, ErrForbidden
	}
	if req.Status != nil && !allowedTransition(isAdmin, isOwner, isAssignee, r.Status, *req.Status) {
		s.audit(ctx, sess, verbUpdate, kindIllustration, id, false)
		return appcontent.IllustrationRequest{}, fmt.Errorf("%w: cannot move agent request from %s to %s", ErrBadRequest, r.Status, *req.Status)
	}
	// ISI-8230 request-changes: the owner sends a DELIVERED design back for rework.
	// Feedback is REQUIRED on, and only meaningful for, this one transition — a
	// stray Feedback on any other move is rejected (mirror of the deliverable/asset
	// "delivery-only" rule). The feedback is appended to the request's revision
	// history AND posted into the linked thread; the row re-enters `requested` so
	// the fulfillment consumer re-runs the designer with no new operator code.
	requestingChanges := req.Status != nil && *req.Status == appcontent.IllustrationRequested && r.Status == appcontent.IllustrationDelivered
	if req.Feedback != "" && !requestingChanges {
		return appcontent.IllustrationRequest{}, fmt.Errorf("%w: feedback may only accompany a request-changes transition (delivered → requested)", ErrBadRequest)
	}
	if requestingChanges {
		if strings.TrimSpace(req.Feedback) == "" {
			return appcontent.IllustrationRequest{}, fmt.Errorf("%w: a request-changes transition requires feedback", ErrBadRequest)
		}
		// Post the feedback into the thread FIRST (fail-closed: no send-back without
		// its recorded feedback). isAgent=false — this is the human reviewer talking,
		// not an agent deliverable. The id is keyed on the request AND the round
		// index (len of prior notes) so a retry of the SAME round is idempotent
		// (ON CONFLICT DO NOTHING) while a later rework round posts a fresh message.
		round := len(r.RevisionNotes)
		msg := appcontent.ReviewMessage{
			ID:            fmt.Sprintf("feedback-%s-%d", r.ID, round),
			ThreadID:      r.ThreadID,
			AuthorSubject: sess.Subject,
			Body:          req.Feedback + "\n\n" + agentMention(r.AssignedAgent),
			IsAgent:       false,
		}
		if r.ThreadID == "" {
			// ISI-8256: requests created via the standard UI flow carry no linked
			// thread (the dialog never sends one), and a missing thread must never
			// block a send-back — the revision notes, not the thread, drive the
			// designer re-run (ISI-8232). Lazily open a thread on the request's
			// content (mirroring CreateReview's new-thread branch) with this
			// round's feedback as its first message, and link it to the request
			// row so later rounds and deliveries find the same thread. A retry
			// after a failed status write re-reads the row, finds the linked
			// thread, and the round-keyed id keeps the plain path idempotent.
			t := appcontent.ReviewThread{
				ID:        newID(),
				ContentID: r.ContentID,
				Subject:   "Illustration rework: " + r.ID,
				Status:    appcontent.ThreadOpen,
				CreatedBy: sess.Subject,
			}
			msg.ThreadID = t.ID
			if err := s.db.InsertThread(ctx, t, msg); err != nil {
				s.audit(ctx, sess, verbUpdate, kindIllustration, id, false)
				return appcontent.IllustrationRequest{}, err
			}
			if err := s.db.SetIllustrationRequestThread(ctx, r.ID, t.ID); err != nil {
				s.audit(ctx, sess, verbUpdate, kindIllustration, id, false)
				return appcontent.IllustrationRequest{}, err
			}
			r.ThreadID = t.ID
		} else if err := s.db.InsertMessage(ctx, msg); err != nil {
			s.audit(ctx, sess, verbUpdate, kindIllustration, id, false)
			return appcontent.IllustrationRequest{}, err
		}
		// Append the note + flip delivered → requested atomically (status-guarded,
		// so a retry after the message committed is a no-op — see RequestChanges).
		note := appcontent.RevisionNote{Note: req.Feedback, By: sess.Subject, At: time.Now().UTC()}
		fired, err := s.db.RequestChanges(ctx, id, note)
		if err != nil {
			s.audit(ctx, sess, verbUpdate, kindIllustration, id, false)
			return appcontent.IllustrationRequest{}, err
		}
		if !fired {
			// The row moved out of `delivered` between our read and the write (a
			// concurrent accept/cancel/send-back). Not ours to transition.
			s.audit(ctx, sess, verbUpdate, kindIllustration, id, false)
			return appcontent.IllustrationRequest{}, fmt.Errorf("%w: request %s is no longer delivered", ErrBadRequest, id)
		}
		s.audit(ctx, sess, verbUpdate, kindIllustration, id, true)
		// ISI-8453 (WS B2): record the rework reason as a MemKeys feedback fact so
		// a later run working the same content recalls why it was sent back. The
		// request id is the run key; Content.ID rides in the body. Best-effort.
		s.Facts.Feedback(ctx, memkeys.EventReviewRequestChanges,
			memkeys.Target{ContentID: r.ContentID, Run: r.ID, Agent: sess.Subject},
			memkeys.Body{Summary: "request-changes on " + string(r.Kind), Text: req.Feedback})
		return s.db.GetIllustrationRequest(ctx, id)
	}
	// Result callback (ISI-7820): a deliverable is only meaningful on the move
	// to "delivered" and needs a linked thread to post into. Validate both
	// BEFORE transitioning so a stray deliverable can never silently vanish.
	deliveringToThread := req.Deliverable != "" && req.Status != nil && *req.Status == appcontent.IllustrationDelivered
	if req.Deliverable != "" && !deliveringToThread {
		return appcontent.IllustrationRequest{}, fmt.Errorf("%w: a deliverable may only accompany a transition to %q", ErrBadRequest, appcontent.IllustrationDelivered)
	}
	if deliveringToThread && r.ThreadID == "" {
		return appcontent.IllustrationRequest{}, fmt.Errorf("%w: request %s has no linked thread to deliver into", ErrBadRequest, id)
	}
	// ISI-8207: a first-class design asset, like the text deliverable, is only
	// meaningful on the move to "delivered". Unlike the text deliverable it does
	// NOT require a linked thread — the asset persists on the request itself, so
	// it is retrievable without parsing a comment body (that is the whole point).
	deliveringAsset := req.Asset != nil && req.Status != nil && *req.Status == appcontent.IllustrationDelivered
	if req.Asset != nil && !deliveringAsset {
		return appcontent.IllustrationRequest{}, fmt.Errorf("%w: an asset may only accompany a transition to %q", ErrBadRequest, appcontent.IllustrationDelivered)
	}
	// Post the agent's deliverable back into the linked thread as an isAgent
	// message FIRST — if that write fails the status stays put (fail-closed: no
	// "delivered" without its deliverable). The author is the delivering agent.
	if deliveringToThread {
		msg := appcontent.ReviewMessage{
			// Deterministic id keyed on the request: InsertMessage is
			// ON CONFLICT DO NOTHING, so a retried delivery (status write
			// failed after the message committed) never double-posts.
			ID:            "deliver-" + r.ID,
			ThreadID:      r.ThreadID,
			AuthorSubject: sess.Subject,
			Body:          req.Deliverable,
			IsAgent:       true,
		}
		if err := s.db.InsertMessage(ctx, msg); err != nil {
			s.audit(ctx, sess, verbUpdate, kindIllustration, id, false)
			return appcontent.IllustrationRequest{}, err
		}
	}
	// Store the design asset as a blob and stamp its reference onto the request
	// BEFORE the status write — same fail-closed ordering as the deliverable: a
	// failure here leaves the row un-delivered rather than "delivered" with a
	// dangling asset. Both the blob insert (keyed on the request id) and the
	// reference stamp are idempotent, so a retried delivery re-stamps cleanly.
	if deliveringAsset {
		att, ref, err := buildAsset(r, *req.Asset)
		if err != nil {
			return appcontent.IllustrationRequest{}, err
		}
		if err := s.db.InsertAttachment(ctx, att); err != nil {
			s.audit(ctx, sess, verbUpdate, kindIllustration, id, false)
			return appcontent.IllustrationRequest{}, err
		}
		if err := s.db.SetRequestAsset(ctx, id, ref); err != nil {
			s.audit(ctx, sess, verbUpdate, kindIllustration, id, false)
			return appcontent.IllustrationRequest{}, err
		}
	}
	out, err := s.db.UpdateIllustrationRequest(ctx, id, req.Status, req.AssignedAgent)
	if err != nil {
		s.audit(ctx, sess, verbUpdate, kindIllustration, id, false)
		return appcontent.IllustrationRequest{}, err
	}
	s.audit(ctx, sess, verbUpdate, kindIllustration, id, true)
	return out, nil
}

// agentMention renders the structured @mention markdown for an agent persona
// (ISI-8230), the machine form `[@Label](agent://ref)` the review UI renders and
// the mention directory (plan §6 P2) recognizes. ref is resolved from the
// DefaultAgentDirectory by label so it matches the first-`@` directory; an agent
// not in the directory falls back to mentioning by its own label as the ref.
// This is a thread-MESSAGE mention (display/notify only) — it is never re-parsed
// into a new AgentRequest (only CreateComment resolves mentions), so it cannot
// double-dispatch the rework the status flip already drives.
func agentMention(label string) string {
	ref := label
	for _, a := range appcontent.DefaultAgentDirectory() {
		if a.Label == label {
			ref = a.Ref
			break
		}
	}
	return fmt.Sprintf("[@%s](agent://%s)", label, ref)
}

// allowedTransition encodes the UpdateIllustrationRequest rights table.
func allowedTransition(isAdmin, isOwner, isAssignee bool, from, to appcontent.IllustrationStatus) bool {
	if isAdmin {
		return true // clause 1: Admins may move a request anywhere legal-by-enum
	}
	switch to {
	case appcontent.IllustrationInProgress:
		return isAssignee && from == appcontent.IllustrationRequested
	case appcontent.IllustrationDelivered:
		return isAssignee && (from == appcontent.IllustrationRequested || from == appcontent.IllustrationInProgress)
	case appcontent.IllustrationAccepted:
		return isOwner && from == appcontent.IllustrationDelivered
	case appcontent.IllustrationRequested:
		// ISI-8230: the owner may send a DELIVERED design back for rework,
		// re-entering `requested` so the fulfillment consumer re-runs the designer.
		// ISI-8313: the owner may also RE-RUN a FAILED agent run (the comment
		// lifecycle "Re-run", spec §5) — re-entering `requested` re-dispatches the
		// consumer with a fresh retry budget (UpdateIllustrationRequest resets
		// retry_count on any →requested move, ISI-8295). Owner-only from a terminal
		// delivered/failed state — never a free "reset" of a queued/in-flight row.
		return isOwner && (from == appcontent.IllustrationDelivered || from == appcontent.IllustrationFailed)
	case appcontent.IllustrationCancelled:
		return isOwner
	default:
		return false
	}
}

// GetAttachment returns a stored asset's bytes + metadata to anyone §6.3 admits
// for the owning draft (ISI-8207 Phase 1 BE). The blob is scoped to its
// content_id; an attachment with no content link is Admin-only. The serving
// route streams the bytes with this mime — they are never base64-encoded back
// into JSON, which is the whole point of storing the image as a blob.
func (s *Store) GetAttachment(ctx context.Context, sess auth.Session, id string) (appcontent.Attachment, error) {
	a, err := s.db.GetAttachment(ctx, id)
	if err != nil {
		return appcontent.Attachment{}, err
	}
	if a.ContentID == "" {
		if sess.Role != auth.RoleAdmin {
			s.audit(ctx, sess, verbGet, kindAttachment, id, false)
			return appcontent.Attachment{}, ErrForbidden
		}
		s.audit(ctx, sess, verbGet, kindAttachment, id, true)
		return a, nil
	}
	if _, err := s.authorizedContent(ctx, sess, a.ContentID, verbGet, kindAttachment); err != nil {
		return appcontent.Attachment{}, err
	}
	return a, nil
}

// AttachmentURL is the served path for a stored asset. The FE renders the asset
// from this URL (GET /v1/attachments/{id}); the bytes are never base64-inlined.
// It delegates to the shared app/content helper so the agent-delivery gate and
// the automated media-actor path (ISI-8208) mint identical URLs.
func AttachmentURL(id string) string { return appcontent.AttachmentURL(id) }

// buildAsset decodes an AssetUpload into the blob to store and the reference to
// stamp onto the request (ISI-8207). The decode/sniff/id logic is the shared
// appcontent.BuildAsset — the single source of truth both this agent-delivery
// gate and the automated consumer (ISI-8208) use so a delivered design lands
// byte-identically regardless of path. A decode failure is a 400 here (an agent
// upload must carry a real image); the consumer treats the same error as a
// transient fulfillment failure instead.
func buildAsset(r appcontent.IllustrationRequest, up AssetUpload) (appcontent.Attachment, appcontent.AssetRef, error) {
	att, ref, err := appcontent.BuildAsset(r.ID, r.ContentID, up.Data, up.Mime, up.Width, up.Height)
	if err != nil {
		return appcontent.Attachment{}, appcontent.AssetRef{}, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	return att, ref, nil
}

// --- shared gate helpers -------------------------------------------------------

// authorizedContent loads a document and returns it when §6.3 admits the
// caller; otherwise it records the deny and returns ErrForbidden.
func (s *Store) authorizedContent(ctx context.Context, sess auth.Session, contentID, verb, kind string) (appcontent.Content, error) {
	c, err := s.db.GetContent(ctx, contentID)
	if err != nil {
		return appcontent.Content{}, err
	}
	if !s.authorize(sess, c.OwnerSubject) {
		s.audit(ctx, sess, verb, kind, contentID, false)
		return appcontent.Content{}, ErrForbidden
	}
	s.audit(ctx, sess, verb, kind, contentID, true)
	return c, nil
}

// authorize is the frozen §6.3 predicate over an owner-scoped class.
func (s *Store) authorize(sess auth.Session, ownerSubject string) bool {
	return authz.Authorize(string(sess.Role), sess.Subject, false, ownerSubject)
}

// authorizeWorkItem is §6.3 for illustration requests: clause 1 (Admin), or
// clause 2 on EITHER tenancy key — the owner (requester) or the assigned agent
// (the work item's worker). Empty subjects never match, per §6.3.
func (s *Store) authorizeWorkItem(sess auth.Session, r appcontent.IllustrationRequest) bool {
	if sess.Role == auth.RoleAdmin {
		return true
	}
	return sess.Subject != "" && (sess.Subject == r.OwnerSubject || sess.Subject == r.AssignedAgent)
}

// audit records one §6.4 entry.
func (s *Store) audit(ctx context.Context, sess auth.Session, verb, kind, name string, allowed bool) {
	decision := audit.DecisionDeny
	if allowed {
		decision = audit.DecisionAllow
	}
	s.auditor.Log(ctx, audit.Entry{
		Subject:      sess.Subject,
		Role:         string(sess.Role),
		Verb:         verb,
		ResourceKind: kind,
		ResourceName: name,
		Decision:     decision,
	})
}

// auditSystem records one §6.4 entry for an ingest-seam call that has no user
// session (the caller is a trusted server-side workstream). The row is stamped
// with the named system actor so the audit trail still attributes the write.
func (s *Store) auditSystem(ctx context.Context, verb, kind, name string, allowed bool) {
	decision := audit.DecisionDeny
	if allowed {
		decision = audit.DecisionAllow
	}
	s.auditor.Log(ctx, audit.Entry{
		Subject:      systemActor,
		Role:         "system",
		Verb:         verb,
		ResourceKind: kind,
		ResourceName: name,
		Decision:     decision,
	})
}

// newID returns a random hex id, the same discipline as scrapejobs.
func newID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("content: crypto/rand unavailable: " + err.Error())
	}
	return hex.EncodeToString(b)
}
