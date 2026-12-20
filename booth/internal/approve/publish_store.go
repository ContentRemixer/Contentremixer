package approve

import (
	"context"
	"errors"
	"fmt"
	"strings"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/memkeys"
	"github.com/ContentRemixer/Contentremixer/booth/auth"
	"github.com/ContentRemixer/Contentremixer/booth/internal/audit"
	bcontent "github.com/ContentRemixer/Contentremixer/booth/internal/content"
)

// ErrBlocked is the scrub-gate refusal (ISI-7970 C3): the draft still carries
// unresolved (unwaived) scrub findings, so publish is refused before any GitHub
// call. The HTTP layer maps it to 409 Conflict.
var ErrBlocked = errors.New("approve: publish blocked by unresolved scrub findings")

// Audit verb + resource kind for the publish terminal action (§6.4).
const (
	verbPublish = "publish"
	kindDraft   = "ContentDraft"
)

// draftStore is the slice of the content gating store the publish action needs:
// the §6.3-gated read (authorization + existence) and the system-side back-fill
// seam that records the PR link and the published status. *content.Store
// satisfies it.
type draftStore interface {
	GetContent(ctx context.Context, sess auth.Session, id string) (appcontent.Content, error)
	Backfill(ctx context.Context, id string, req bcontent.BackfillRequest) (appcontent.Content, error)
	// GetAttachment fetches a stored design asset's bytes+mime for the publish
	// URL-rewrite (ISI-8220). It is §6.3-gated on the owning draft; the same
	// session that just passed GetContent for the draft is authorized for the
	// draft's own attachments.
	GetAttachment(ctx context.Context, sess auth.Session, id string) (appcontent.Attachment, error)
}

// DraftGate is the §6.3-gated approval→publish terminal action (ISI-7970 C3):
// a reviewed ContentDraft is approved by a human, and that approval — and only
// that approval — opens the publishing PR. It composes the merged C1 content
// model (the draft), the scrub gate (app/content.UnresolvedFindings), and the
// booth-native Publisher, mirroring the dual-approval store's gate→act→audit
// discipline (ISI-7153). See docs/design/isi-7970-approval-pr-publish.md.
type DraftGate struct {
	drafts    draftStore
	publisher Publisher
	auditor   audit.Logger
	// Facts records a publish as a MemKeys deliverable fact (ISI-8453 / WS B2).
	// Set post-construction in main; nil is a valid no-op, and the record is
	// best-effort / fail-open — the PR is already open and recorded, so a memory
	// write must never fail the published draft.
	Facts *memkeys.Recorder
}

// NewDraftGate builds the publish action. drafts is the content gating store,
// publisher opens the PR, auditor records the §6.4 decision.
func NewDraftGate(drafts draftStore, publisher Publisher, auditor audit.Logger) *DraftGate {
	return &DraftGate{drafts: drafts, publisher: publisher, auditor: auditor}
}

// recordPublish logs a published draft as a MemKeys deliverable fact. Content.ID
// rides in the body; the origin issue ("owner/name#N") becomes entity.issue and
// the PR URL entity.pr when known. Best-effort / nil-safe.
func (g *DraftGate) recordPublish(ctx context.Context, sess auth.Session, c appcontent.Content, prURL string) {
	t := memkeys.Target{ContentID: c.ID, PR: prURL, Agent: sess.Subject}
	if c.Origin != nil && c.Origin.Issue > 0 && strings.Contains(strings.Trim(c.Origin.Repo, "/"), "/") {
		t.Issue = fmt.Sprintf("%s#%d", strings.Trim(c.Origin.Repo, "/"), c.Origin.Issue)
	}
	g.Facts.Deliverable(ctx, memkeys.EventPublished, t, memkeys.Body{
		Summary: "published: " + c.Title,
		Detail:  map[string]any{"target_repo": c.TargetRepo, "target_path": c.TargetPath, "pr_url": prURL},
	})
}

// PublishDraftResult is the POST /v1/content/{id}/publish response.
type PublishDraftResult struct {
	ContentID  string `json:"contentId"`
	Repo       string `json:"repo"`
	Path       string `json:"path"`
	PRNumber   int    `json:"prNumber,omitempty"`
	PRURL      string `json:"prUrl"`
	Branch     string `json:"branch,omitempty"`
	Idempotent bool   `json:"idempotent"`
	Approver   string `json:"approver"`
}

// PublishDraft is the terminal action. Order: resolve+§6.3-gate → state/target
// guard → scrub gate → publish (commit + one PR) → back-fill PR link + status
// published → comment the origin issue (soft) → audit. A gate refusal or a
// pre-publish guard failure is audited as a denied mutation and surfaced before
// any GitHub call; a GitHub fault after the gate passes is ErrReflect (→ 502).
func (g *DraftGate) PublishDraft(ctx context.Context, sess auth.Session, id string) (PublishDraftResult, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return PublishDraftResult{}, fmt.Errorf("%w: content id required", ErrBadRequest)
	}

	// 1. Resolve + authorize through the content store's §6.3 owner gate.
	c, err := g.drafts.GetContent(ctx, sess, id)
	if err != nil {
		return PublishDraftResult{}, mapContentErr(err)
	}

	// 1a. Already published → idempotent no-op; return the recorded PR.
	if c.Status == appcontent.ContentPublished {
		return PublishDraftResult{
			ContentID: c.ID, Repo: c.TargetRepo, Path: c.TargetPath,
			PRURL: c.PRURL, Idempotent: true, Approver: sess.Subject,
		}, nil
	}

	// 2. State guard.
	if c.Status != appcontent.ContentInReview && c.Status != appcontent.ContentApproved {
		g.audit(ctx, sess, id, false)
		return PublishDraftResult{}, fmt.Errorf("%w: draft must be in_review or approved to publish (is %q)", ErrBadRequest, c.Status)
	}

	// 2a. Publish mechanism: a draft that declares `publishMode: issue-form`
	// ships through the destination repo's own Issue-Form Action (Option B,
	// ISI-8189); every other draft takes the legacy direct-PR path. Parse+
	// validate before the target guard so a malformed issue-form draft 400s
	// before any GitHub call.
	form, err := buildIssueForm(c)
	if err != nil {
		g.audit(ctx, sess, id, false)
		return PublishDraftResult{}, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}

	// 2b. Target guard (C2 deposits drafts with target set; fail closed rather
	// than guess). Both mechanisms need a destination repo; only the direct-PR
	// path needs a file path (the issue-form repo computes its own path).
	repo := strings.TrimSpace(c.TargetRepo)
	path := strings.TrimSpace(c.TargetPath)
	if repo == "" || !strings.Contains(strings.Trim(repo, "/"), "/") || (form == nil && path == "") {
		g.audit(ctx, sess, id, false)
		return PublishDraftResult{}, fmt.Errorf("%w: draft has no publish target (targetRepo/targetPath)", ErrBadRequest)
	}

	// 3. Scrub gate — refuse before any GitHub call while unresolved findings
	// remain (ISI-7970 acceptance; app/content.UnresolvedFindings is the shared
	// C3/C4 contract). Applies to BOTH mechanisms — an issue-form draft must not
	// leak secrets into the publish issue either.
	if blockers := appcontent.UnresolvedFindings(c.ScrubFindings); len(blockers) > 0 {
		g.audit(ctx, sess, id, false)
		return PublishDraftResult{}, fmt.Errorf("%w: %d finding(s) must be resolved or waived", ErrBlocked, len(blockers))
	}

	// 4a. Option-B issue-form path: file one labelled publish issue; the
	// destination repo's Action opens the schema-correct PR.
	if form != nil {
		return g.publishIssueForm(ctx, sess, c, repo, form)
	}

	// 4b. Direct-PR path: commit the body to the target path and open one PR.
	//
	// First rewrite any booth-internal design-asset image URLs (ISI-8220): the
	// FE insert path (ISI-8210) embeds `/v1/attachments/{id}` into the body,
	// which is auth-gated and unreachable from a published article. Copy the
	// bytes into the repo (as extra tree entries in the same PR) and point the
	// body at the repo-relative path. A referenced asset that cannot be resolved
	// fails CLOSED rather than shipping a dangling link that 404s.
	body, assets, err := rewriteAttachmentAssets(c.BodyMD, path, func(aid string) (appcontent.Attachment, error) {
		return g.drafts.GetAttachment(ctx, sess, aid)
	})
	if err != nil {
		g.audit(ctx, sess, id, false)
		if errors.Is(err, bcontent.ErrNotFound) || errors.Is(err, bcontent.ErrForbidden) || errors.Is(err, bcontent.ErrBadRequest) {
			return PublishDraftResult{}, fmt.Errorf("%w: %v", ErrBadRequest, err)
		}
		return PublishDraftResult{}, fmt.Errorf("%w: copying design assets failed: %v", ErrReflect, err)
	}

	in := PublishInput{
		Path:   path,
		Body:   body,
		Assets: assets,
		Title:  publishTitle(c),
		PRBody: publishBody(c),
		// Route-stamped publish branch config (ISI-8066); empty keeps the
		// publisher's own defaults ("content/" prefix, "main" base).
		BranchPrefix: c.BranchPrefix,
		BaseBranch:   c.BaseBranch,
	}
	if c.Origin != nil && c.Origin.Issue > 0 {
		in.OriginIssue = c.Origin.Issue // disambiguates the branch name across issues
	}
	res, err := g.publisher.Publish(ctx, repo, in)
	if err != nil {
		g.audit(ctx, sess, id, false)
		if errors.Is(err, ErrInvalid) {
			return PublishDraftResult{}, fmt.Errorf("%w: %v", ErrBadRequest, err)
		}
		return PublishDraftResult{}, fmt.Errorf("%w: %v", ErrReflect, err)
	}

	// 5. Back-fill the PR link + published status through the system seam.
	status := appcontent.ContentPublished
	if _, err := g.drafts.Backfill(ctx, id, bcontent.BackfillRequest{Status: &status, PRURL: &res.PRURL}); err != nil {
		g.audit(ctx, sess, id, false)
		return PublishDraftResult{}, fmt.Errorf("%w: recording PR on draft failed: %v", ErrReflect, err)
	}

	// 6. Comment the PR link onto the origin issue (which may live in a different
	// repo than the publish target). Soft: the PR is already open and recorded,
	// so a flaky issue comment must not fail the published draft.
	if c.Origin != nil && strings.Contains(strings.Trim(c.Origin.Repo, "/"), "/") && c.Origin.Issue > 0 {
		_, _ = g.publisher.CommentIssue(ctx, c.Origin.Repo, c.Origin.Issue, "📄 Published from Booth: "+res.PRURL)
	}

	g.audit(ctx, sess, id, true)
	// ISI-8453 (WS B2): record the publish as a MemKeys deliverable fact.
	g.recordPublish(ctx, sess, c, res.PRURL)
	return PublishDraftResult{
		ContentID:  c.ID,
		Repo:       repo,
		Path:       path,
		PRNumber:   res.PRNumber,
		PRURL:      res.PRURL,
		Branch:     res.Branch,
		Idempotent: res.Idempotent,
		Approver:   sess.Subject,
	}, nil
}

// publishIssueForm is the Option-B terminal step (ISI-8189): it files one
// labelled publish issue in the destination repo (whose own Action turns it
// into a schema-correct PR), records the issue URL + published status on the
// draft, and soft-comments the origin issue. It mirrors the direct-PR path's
// back-fill/comment/audit discipline. There is no PR number or branch here —
// the destination repo owns both — so the result carries only the issue URL.
func (g *DraftGate) publishIssueForm(ctx context.Context, sess auth.Session, c appcontent.Content, repo string, form *issueFormPublish) (PublishDraftResult, error) {
	url, err := g.publisher.CreateIssue(ctx, repo, form.Title, form.Body, form.Labels)
	if err != nil {
		g.audit(ctx, sess, c.ID, false)
		if errors.Is(err, ErrInvalid) {
			return PublishDraftResult{}, fmt.Errorf("%w: %v", ErrBadRequest, err)
		}
		return PublishDraftResult{}, fmt.Errorf("%w: %v", ErrReflect, err)
	}

	status := appcontent.ContentPublished
	if _, err := g.drafts.Backfill(ctx, c.ID, bcontent.BackfillRequest{Status: &status, PRURL: &url}); err != nil {
		g.audit(ctx, sess, c.ID, false)
		return PublishDraftResult{}, fmt.Errorf("%w: recording publish issue on draft failed: %v", ErrReflect, err)
	}

	if c.Origin != nil && strings.Contains(strings.Trim(c.Origin.Repo, "/"), "/") && c.Origin.Issue > 0 {
		_, _ = g.publisher.CommentIssue(ctx, c.Origin.Repo, c.Origin.Issue, "📄 Filed website publish issue from Booth: "+url)
	}

	g.audit(ctx, sess, c.ID, true)
	// ISI-8453 (WS B2): record the publish as a MemKeys deliverable fact.
	g.recordPublish(ctx, sess, c, url)
	return PublishDraftResult{
		ContentID: c.ID,
		Repo:      repo,
		PRURL:     url,
		Approver:  sess.Subject,
	}, nil
}

// publishTitle is the PR title for a published draft.
func publishTitle(c appcontent.Content) string {
	t := strings.TrimSpace(c.Title)
	if t == "" {
		t = "content: " + c.ID
	}
	return "publish: " + t
}

// publishBody is the PR description. It links the originating issue and, when
// the origin issue lives in the SAME repo as the PR target, adds a "Closes #n"
// so merging the PR closes the recycle issue (GitHub only honours Closes within
// the PR's own repo).
func publishBody(c appcontent.Content) string {
	var b strings.Builder
	b.WriteString("Published from Booth in-product approval (ISI-7970).\n")
	if c.Origin != nil && c.Origin.Issue > 0 {
		origin := strings.TrimSpace(c.Origin.Repo)
		if origin == strings.TrimSpace(c.TargetRepo) {
			fmt.Fprintf(&b, "\nCloses #%d\n", c.Origin.Issue)
		} else if strings.Contains(strings.Trim(origin, "/"), "/") {
			fmt.Fprintf(&b, "\nOrigin: %s#%d\n", origin, c.Origin.Issue)
		}
	}
	return b.String()
}

// mapContentErr translates the content gating store's sentinels onto the
// approve action's sentinels so the HTTP layer maps them uniformly.
func mapContentErr(err error) error {
	switch {
	case errors.Is(err, bcontent.ErrForbidden):
		return ErrForbidden
	case errors.Is(err, bcontent.ErrNotFound):
		return ErrNotFound
	case errors.Is(err, bcontent.ErrBadRequest):
		return fmt.Errorf("%w: %v", ErrBadRequest, err)
	default:
		return err
	}
}

// audit records one §6.4 entry for the publish verb against the draft.
func (g *DraftGate) audit(ctx context.Context, sess auth.Session, id string, allowed bool) {
	decision := audit.DecisionDeny
	if allowed {
		decision = audit.DecisionAllow
	}
	g.auditor.Log(ctx, audit.Entry{
		Subject:      sess.Subject,
		Role:         string(sess.Role),
		Verb:         verbPublish,
		ResourceKind: kindDraft,
		ResourceName: id,
		Decision:     decision,
	})
}
