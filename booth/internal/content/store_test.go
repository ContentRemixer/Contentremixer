package content

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/booth/auth"
	"github.com/ContentRemixer/Contentremixer/booth/internal/audit"
)

// fakeRepo is an in-memory Repository so the §6.3 gate is testable without
// Postgres. It performs NO authorization — persistence only.
type fakeRepo struct {
	fail        bool // every method errors when set (drives the gate's error paths)
	contents    map[string]appcontent.Content
	comments    map[string]appcontent.Comment
	threads     map[string]appcontent.ReviewThread
	messages    map[string][]appcontent.ReviewMessage
	verdicts    map[string][]appcontent.ReviewVerdict // ISI-8280: append-only verdict history per content
	requests    map[string]appcontent.IllustrationRequest
	revisions   map[string][]appcontent.Revision // ISI-8179: per-content history
	runs        []appcontent.RunRecord
	attachments map[string]appcontent.Attachment // ISI-8207: blob store

	// beforeUpdate, when set, runs at the top of UpdateContent to simulate a
	// concurrent writer landing between a caller's read and its CAS write.
	beforeUpdate func(id string)
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		contents:    map[string]appcontent.Content{},
		comments:    map[string]appcontent.Comment{},
		threads:     map[string]appcontent.ReviewThread{},
		messages:    map[string][]appcontent.ReviewMessage{},
		verdicts:    map[string][]appcontent.ReviewVerdict{},
		requests:    map[string]appcontent.IllustrationRequest{},
		revisions:   map[string][]appcontent.Revision{},
		attachments: map[string]appcontent.Attachment{},
	}
}

// addRevision mirrors the store's captureRevision: append the next revision_no
// (0 if none yet) with the given body/author, linking the prior head.
func (f *fakeRepo) addRevision(contentID, body, author, role, summary string) {
	hist := f.revisions[contentID]
	rev := appcontent.Revision{
		ID:            fmt.Sprintf("%s-rev%d", contentID, len(hist)),
		ContentID:     contentID,
		RevisionNo:    len(hist),
		AuthorSubject: author,
		AuthorRole:    role,
		BodyMD:        body,
		Summary:       summary,
	}
	if len(hist) > 0 {
		rev.ParentRevisionID = hist[len(hist)-1].ID
	}
	f.revisions[contentID] = append(hist, rev)
}

func (f *fakeRepo) InsertContent(_ context.Context, c appcontent.Content) error {
	if f.fail {
		return errRepo
	}
	f.contents[c.ID] = c
	f.addRevision(c.ID, c.BodyMD, c.OwnerSubject, "", "baseline") // baseline rev 0
	return nil
}

func (f *fakeRepo) GetContent(_ context.Context, id string) (appcontent.Content, error) {
	if f.fail {
		return appcontent.Content{}, errRepo
	}
	c, ok := f.contents[id]
	if !ok {
		return appcontent.Content{}, appcontent.ErrNotFound
	}
	return c, nil
}

func (f *fakeRepo) ListContents(_ context.Context, ownerFilter string) ([]appcontent.Content, error) {
	if f.fail {
		return nil, errRepo
	}
	var out []appcontent.Content
	for _, c := range f.contents {
		if ownerFilter == "" || c.OwnerSubject == ownerFilter {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeRepo) ListRuns(_ context.Context, ownerFilter string) ([]appcontent.RunRecord, error) {
	if f.fail {
		return nil, errRepo
	}
	var out []appcontent.RunRecord
	for _, r := range f.runs {
		if ownerFilter == "" || r.OwnerSubject == ownerFilter {
			out = append(out, r)
		}
	}
	return out, nil
}

// ActiveRunsSummary mirrors the real SQL (ISI-8310): count in-flight requests
// joined to their content, scoped by CONTENT owner, split by phase. The map
// iteration order is non-deterministic but the real store sorts its output, so
// callers index Docs by contentId rather than relying on order.
func (f *fakeRepo) ActiveRunsSummary(_ context.Context, ownerFilter string) (appcontent.ActiveRunsSummary, error) {
	if f.fail {
		return appcontent.ActiveRunsSummary{}, errRepo
	}
	byContent := map[string]*appcontent.ActiveRunDoc{}
	var sum appcontent.ActiveRunsSummary
	for _, r := range f.requests {
		if !appcontent.IsActiveRun(r.Status) {
			continue
		}
		c, ok := f.contents[r.ContentID]
		if !ok || (ownerFilter != "" && c.OwnerSubject != ownerFilter) {
			continue
		}
		d := byContent[c.ID]
		if d == nil {
			d = &appcontent.ActiveRunDoc{ContentID: c.ID, Title: c.Title, Owner: c.OwnerSubject}
			byContent[c.ID] = d
		}
		d.Total++
		sum.Total++
		if appcontent.ActiveRunPhase(r.Status) == appcontent.PhaseQueued {
			d.Queued++
			sum.Queued++
		} else {
			d.Running++
			sum.Running++
		}
	}
	sum.Docs = make([]appcontent.ActiveRunDoc, 0, len(byContent))
	for _, d := range byContent {
		sum.Docs = append(sum.Docs, *d)
	}
	return sum, nil
}

func (f *fakeRepo) UpdateContent(_ context.Context, id string, patch appcontent.ContentPatch) (appcontent.Content, error) {
	if f.fail {
		return appcontent.Content{}, errRepo
	}
	if f.beforeUpdate != nil {
		f.beforeUpdate(id)
	}
	c, ok := f.contents[id]
	if !ok {
		return appcontent.Content{}, appcontent.ErrNotFound
	}
	if patch.ExpectUpdatedAt != nil && !c.UpdatedAt.Equal(*patch.ExpectUpdatedAt) {
		return appcontent.Content{}, appcontent.ErrConflict
	}
	oldBody := c.BodyMD
	if patch.Title != nil {
		c.Title = *patch.Title
	}
	if patch.BodyMD != nil {
		c.BodyMD = *patch.BodyMD
	}
	if patch.Status != nil {
		c.Status = *patch.Status
	}
	if patch.TargetRepo != nil {
		c.TargetRepo = *patch.TargetRepo
	}
	if patch.TargetPath != nil {
		c.TargetPath = *patch.TargetPath
	}
	if patch.ScrubFindings != nil {
		c.ScrubFindings = patch.ScrubFindings
	}
	if patch.PRURL != nil {
		c.PRURL = *patch.PRURL
	}
	f.contents[id] = c
	// Capture a revision only on a real body change (ISI-8179 S1), seeding a
	// baseline first for any content that has none yet.
	if patch.BodyMD != nil && *patch.BodyMD != oldBody {
		if len(f.revisions[id]) == 0 {
			f.addRevision(id, oldBody, c.OwnerSubject, "", "baseline")
		}
		summary := ""
		if patch.Summary != nil {
			summary = *patch.Summary
		}
		f.addRevision(id, *patch.BodyMD, patch.Author, patch.AuthorRole, summary)
	}
	return c, nil
}

func (f *fakeRepo) ListRevisions(_ context.Context, contentID string) ([]appcontent.Revision, error) {
	if f.fail {
		return nil, errRepo
	}
	hist := f.revisions[contentID]
	out := make([]appcontent.Revision, 0, len(hist))
	for i := len(hist) - 1; i >= 0; i-- { // newest-first, metadata only
		r := hist[i]
		r.BodyMD = ""
		out = append(out, r)
	}
	return out, nil
}

func (f *fakeRepo) GetRevision(_ context.Context, contentID string, revisionNo int) (appcontent.Revision, error) {
	if f.fail {
		return appcontent.Revision{}, errRepo
	}
	for _, r := range f.revisions[contentID] {
		if r.RevisionNo == revisionNo {
			return r, nil
		}
	}
	return appcontent.Revision{}, appcontent.ErrNotFound
}

func (f *fakeRepo) DeleteContent(_ context.Context, id string) error {
	if f.fail {
		return errRepo
	}
	if _, ok := f.contents[id]; !ok {
		return appcontent.ErrNotFound
	}
	delete(f.contents, id)
	for cid, c := range f.comments {
		if c.ContentID == id {
			delete(f.comments, cid)
		}
	}
	for tid, t := range f.threads {
		if t.ContentID == id {
			delete(f.threads, tid)
			delete(f.messages, tid)
		}
	}
	for rid, r := range f.requests {
		if r.ContentID == id {
			delete(f.requests, rid)
		}
	}
	return nil
}

func (f *fakeRepo) InsertComment(_ context.Context, c appcontent.Comment) error {
	if f.fail {
		return errRepo
	}
	f.comments[c.ID] = c
	return nil
}

func (f *fakeRepo) ListComments(_ context.Context, contentID string) ([]appcontent.Comment, error) {
	if f.fail {
		return nil, errRepo
	}
	var out []appcontent.Comment
	for _, c := range f.comments {
		if c.ContentID == contentID {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeRepo) SetCommentResolved(_ context.Context, id, contentID string, resolved bool) (appcontent.Comment, error) {
	if f.fail {
		return appcontent.Comment{}, errRepo
	}
	c, ok := f.comments[id]
	if !ok || c.ContentID != contentID {
		return appcontent.Comment{}, ErrNotFound
	}
	c.Resolved = resolved
	f.comments[id] = c
	return c, nil
}

func (f *fakeRepo) SetCommentAssignee(_ context.Context, id, contentID string, a *appcontent.Assignee) (appcontent.Comment, error) {
	if f.fail {
		return appcontent.Comment{}, errRepo
	}
	c, ok := f.comments[id]
	if !ok || c.ContentID != contentID {
		return appcontent.Comment{}, ErrNotFound
	}
	c.Assignee = a
	f.comments[id] = c
	return c, nil
}

func (f *fakeRepo) InsertThread(_ context.Context, t appcontent.ReviewThread, first appcontent.ReviewMessage) error {
	if f.fail {
		return errRepo
	}
	f.threads[t.ID] = t
	f.messages[t.ID] = append(f.messages[t.ID], first)
	return nil
}

func (f *fakeRepo) GetThread(_ context.Context, id string) (appcontent.ReviewThread, error) {
	if f.fail {
		return appcontent.ReviewThread{}, errRepo
	}
	t, ok := f.threads[id]
	if !ok {
		return appcontent.ReviewThread{}, appcontent.ErrNotFound
	}
	t.Messages = f.messages[t.ID]
	return t, nil
}

func (f *fakeRepo) ListThreads(_ context.Context, contentID string) ([]appcontent.ReviewThread, error) {
	if f.fail {
		return nil, errRepo
	}
	var out []appcontent.ReviewThread
	for _, t := range f.threads {
		if t.ContentID == contentID {
			t.Messages = f.messages[t.ID]
			out = append(out, t)
		}
	}
	return out, nil
}

func (f *fakeRepo) InsertMessage(_ context.Context, m appcontent.ReviewMessage) error {
	if f.fail {
		return errRepo
	}
	// Mirror the store's ON CONFLICT (id) DO NOTHING: a message id already
	// present is a no-op (idempotent delivery retry, ISI-7820).
	for _, existing := range f.messages[m.ThreadID] {
		if existing.ID == m.ID {
			return nil
		}
	}
	f.messages[m.ThreadID] = append(f.messages[m.ThreadID], m)
	return nil
}

func (f *fakeRepo) SetThreadStatus(_ context.Context, id string, status appcontent.ThreadStatus) error {
	if f.fail {
		return errRepo
	}
	t, ok := f.threads[id]
	if !ok {
		return appcontent.ErrNotFound
	}
	t.Status = status
	f.threads[id] = t
	return nil
}

func (f *fakeRepo) InsertReviewVerdict(_ context.Context, v appcontent.ReviewVerdict) error {
	if f.fail {
		return errRepo
	}
	if v.CreatedAt.IsZero() { // mirror the SQL now() default
		v.CreatedAt = time.Now()
	}
	f.verdicts[v.ContentID] = append(f.verdicts[v.ContentID], v)
	return nil
}

func (f *fakeRepo) ListReviewVerdicts(_ context.Context, contentID string) ([]appcontent.ReviewVerdict, error) {
	if f.fail {
		return nil, errRepo
	}
	// Latest verdict per reviewer, newest-first — mirrors the store query.
	latest := map[string]appcontent.ReviewVerdict{}
	for _, v := range f.verdicts[contentID] {
		if cur, ok := latest[v.ReviewerSubject]; !ok || v.CreatedAt.After(cur.CreatedAt) {
			latest[v.ReviewerSubject] = v
		}
	}
	out := make([]appcontent.ReviewVerdict, 0, len(latest))
	for _, v := range latest {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (f *fakeRepo) InsertIllustrationRequest(_ context.Context, r appcontent.IllustrationRequest) error {
	if f.fail {
		return errRepo
	}
	f.requests[r.ID] = r
	return nil
}

func (f *fakeRepo) GetIllustrationRequest(_ context.Context, id string) (appcontent.IllustrationRequest, error) {
	if f.fail {
		return appcontent.IllustrationRequest{}, errRepo
	}
	r, ok := f.requests[id]
	if !ok {
		return appcontent.IllustrationRequest{}, appcontent.ErrNotFound
	}
	return r, nil
}

func (f *fakeRepo) ListIllustrationRequests(_ context.Context, flt appcontent.RequestFilter) ([]appcontent.IllustrationRequest, error) {
	if f.fail {
		return nil, errRepo
	}
	var out []appcontent.IllustrationRequest
	for _, r := range f.requests {
		if flt.Owner != "" && r.OwnerSubject != flt.Owner {
			continue
		}
		if flt.Assignee != "" && r.AssignedAgent != flt.Assignee {
			continue
		}
		if flt.Status != "" && r.Status != flt.Status {
			continue
		}
		if flt.VisibleTo != "" && r.OwnerSubject != flt.VisibleTo && r.AssignedAgent != flt.VisibleTo {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func (f *fakeRepo) UpdateIllustrationRequest(_ context.Context, id string, status *appcontent.IllustrationStatus, assignedAgent *string) (appcontent.IllustrationRequest, error) {
	if f.fail {
		return appcontent.IllustrationRequest{}, errRepo
	}
	r, ok := f.requests[id]
	if !ok {
		return appcontent.IllustrationRequest{}, appcontent.ErrNotFound
	}
	if status != nil {
		r.Status = *status
	}
	if assignedAgent != nil {
		r.AssignedAgent = *assignedAgent
	}
	f.requests[id] = r
	return r, nil
}

func (f *fakeRepo) RequestChanges(_ context.Context, id string, note appcontent.RevisionNote) (bool, error) {
	if f.fail {
		return false, errRepo
	}
	r, ok := f.requests[id]
	if !ok {
		return false, appcontent.ErrNotFound
	}
	// Mirror the store's status-guarded single statement: only a `delivered` row
	// transitions, so a retry after the flip is a no-op (fired=false).
	if r.Status != appcontent.IllustrationDelivered {
		return false, nil
	}
	r.RevisionNotes = append(r.RevisionNotes, note)
	r.Status = appcontent.IllustrationRequested
	f.requests[id] = r
	return true, nil
}

func (f *fakeRepo) RequeueByComment(_ context.Context, commentID string, note appcontent.RevisionNote) (bool, error) {
	if f.fail {
		return false, errRepo
	}
	// Mirror the store's single status-guarded statement keyed on comment_id: only
	// a linked `delivered` row transitions, so a reopen with no such row is a no-op.
	for id, r := range f.requests {
		if r.CommentID == commentID && r.Status == appcontent.IllustrationDelivered {
			r.RevisionNotes = append(r.RevisionNotes, note)
			r.Status = appcontent.IllustrationRequested
			f.requests[id] = r
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeRepo) SetIllustrationRequestThread(_ context.Context, id, threadID string) error {
	if f.fail {
		return errRepo
	}
	r, ok := f.requests[id]
	if !ok {
		return appcontent.ErrNotFound
	}
	r.ThreadID = threadID
	f.requests[id] = r
	return nil
}

func (f *fakeRepo) SetRequestAsset(_ context.Context, id string, a appcontent.AssetRef) error {
	if f.fail {
		return errRepo
	}
	r, ok := f.requests[id]
	if !ok {
		return appcontent.ErrNotFound
	}
	r.AssetURL, r.AssetMime, r.AssetWidth, r.AssetHeight = a.URL, a.Mime, a.Width, a.Height
	f.requests[id] = r
	return nil
}

func (f *fakeRepo) InsertAttachment(_ context.Context, a appcontent.Attachment) error {
	if f.fail {
		return errRepo
	}
	f.attachments[a.ID] = a
	return nil
}

func (f *fakeRepo) GetAttachment(_ context.Context, id string) (appcontent.Attachment, error) {
	if f.fail {
		return appcontent.Attachment{}, errRepo
	}
	a, ok := f.attachments[id]
	if !ok {
		return appcontent.Attachment{}, appcontent.ErrNotFound
	}
	return a, nil
}

// --- test scaffolding --------------------------------------------------------

type captureAuditor struct{ entries []audit.Entry }

func (c *captureAuditor) Log(_ context.Context, e audit.Entry) { c.entries = append(c.entries, e) }

func (c *captureAuditor) find(verb, kind, name, decision string) *audit.Entry {
	for i := range c.entries {
		e := &c.entries[i]
		if e.Verb == verb && e.ResourceKind == kind && e.ResourceName == name && e.Decision == decision {
			return e
		}
	}
	return nil
}

var _ audit.Logger = (*captureAuditor)(nil)

func devrel(subject string) auth.Session {
	return auth.Session{Subject: subject, Role: auth.RoleDevRel}
}
func admin(subject string) auth.Session { return auth.Session{Subject: subject, Role: auth.RoleAdmin} }

func newTestGate() (*Store, *fakeRepo, *captureAuditor) {
	repo := newFakeRepo()
	aud := &captureAuditor{}
	return New(repo, aud), repo, aud
}

func strPtr(s string) *string { return &s }

// mustCreate makes a document owned by owner and returns its id.
func mustCreate(t *testing.T, s *Store, owner auth.Session, title string) appcontent.Content {
	t.Helper()
	c, err := s.CreateContent(context.Background(), owner, CreateContentRequest{Title: title, BodyMD: "# " + title})
	if err != nil {
		t.Fatalf("CreateContent: %v", err)
	}
	return c
}

// --- §6.3 matrix -------------------------------------------------------------

func TestGate_ContentOwnership(t *testing.T) {
	s, _, aud := newTestGate()
	ctx := context.Background()

	mine, err := s.CreateContent(ctx, devrel("alice"), CreateContentRequest{Title: "Mine"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if mine.OwnerSubject != "alice" {
		t.Fatalf("owner not stamped from session: %q", mine.OwnerSubject)
	}
	if mine.Status != appcontent.ContentDraft {
		t.Fatalf("new content not draft: %q", mine.Status)
	}
	if aud.find(verbCreate, kindContent, mine.ID, audit.DecisionAllow) == nil {
		t.Fatal("create allow not audited")
	}

	if _, err := s.CreateContent(ctx, devrel("alice"), CreateContentRequest{}); err == nil {
		t.Fatal("empty title accepted")
	}

	if _, err := s.GetContent(ctx, devrel("bob"), mine.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("bob reading alice's content: want ErrForbidden, got %v", err)
	}
	if aud.find(verbGet, kindContent, mine.ID, audit.DecisionDeny) == nil {
		t.Fatal("deny not audited")
	}
	if _, err := s.GetContent(ctx, devrel("alice"), mine.ID); err != nil {
		t.Fatalf("alice reading own: %v", err)
	}
	if _, err := s.GetContent(ctx, admin("root"), mine.ID); err != nil {
		t.Fatalf("admin reading alice's: %v", err)
	}
	if _, err := s.GetContent(ctx, devrel("alice"), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing content: want ErrNotFound, got %v", err)
	}
}

func TestGate_ContentListFilteredServerSide(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	mustCreate(t, s, devrel("alice"), "A1")
	mustCreate(t, s, devrel("bob"), "B1")

	aliceRows, err := s.ListContents(ctx, devrel("alice"))
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(aliceRows) != 1 || aliceRows[0].OwnerSubject != "alice" {
		t.Fatalf("devrel list not owner-filtered: %+v", aliceRows)
	}
	adminRows, err := s.ListContents(ctx, admin("root"))
	if err != nil {
		t.Fatalf("admin list: %v", err)
	}
	if len(adminRows) != 2 {
		t.Fatalf("admin list should see all: %+v", adminRows)
	}
}

func TestGate_RunListFilteredServerSide(t *testing.T) {
	s, repo, _ := newTestGate()
	ctx := context.Background()
	// Recycle runs are platform-owned (system:recycle); seed one owned by a
	// DevRel too to prove the tenancy filter is the SAME as ListContents.
	repo.runs = []appcontent.RunRecord{
		{Repo: "o/r", Issue: 1, State: appcontent.RunFailed, OwnerSubject: "system:recycle"},
		{Repo: "o/r", Issue: 2, State: appcontent.RunFailed, OwnerSubject: "alice"},
	}

	aliceRuns, err := s.ListRuns(ctx, devrel("alice"))
	if err != nil {
		t.Fatalf("list runs: %v", err)
	}
	if len(aliceRuns) != 1 || aliceRuns[0].OwnerSubject != "alice" {
		t.Fatalf("devrel run list not owner-filtered: %+v", aliceRuns)
	}
	adminRuns, err := s.ListRuns(ctx, admin("root"))
	if err != nil {
		t.Fatalf("admin list runs: %v", err)
	}
	if len(adminRuns) != 2 {
		t.Fatalf("admin run list should see all: %+v", adminRuns)
	}
}

func TestGate_ContentUpdateDelete(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	mine := mustCreate(t, s, devrel("alice"), "A1")

	if _, err := s.UpdateContent(ctx, devrel("bob"), mine.ID, UpdateContentRequest{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("bob updating alice's: want ErrForbidden, got %v", err)
	}
	bad := appcontent.ContentStatus("nope")
	if _, err := s.UpdateContent(ctx, devrel("alice"), mine.ID, UpdateContentRequest{Status: &bad}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("invalid status: want ErrBadRequest, got %v", err)
	}
	review := appcontent.ContentInReview
	got, err := s.UpdateContent(ctx, admin("root"), mine.ID, UpdateContentRequest{Status: &review})
	if err != nil {
		t.Fatalf("admin update: %v", err)
	}
	if got.Status != review {
		t.Fatalf("status not applied: %q", got.Status)
	}

	if err := s.DeleteContent(ctx, devrel("bob"), mine.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("bob deleting alice's: want ErrForbidden, got %v", err)
	}
	if err := s.DeleteContent(ctx, devrel("alice"), mine.ID); err != nil {
		t.Fatalf("owner delete: %v", err)
	}
}

// TestGate_ContentUpdateCAS proves the interactive PUT threads ExpectUpdatedAt
// into the store's optimistic-lock CAS (ISI-8181 S3): a stale timestamp is
// ErrConflict (the Booth gate maps it to HTTP 409, so the editor shows a reload
// prompt instead of clobbering), while the current timestamp — and a nil, the
// non-editor callers' default — saves.
func TestGate_ContentUpdateCAS(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	c := mustCreate(t, s, devrel("alice"), "Draft")

	edited := "# Draft\n\nedited body"
	stale := c.UpdatedAt.Add(time.Hour) // never matches the stored row

	if _, err := s.UpdateContent(ctx, devrel("alice"), c.ID, UpdateContentRequest{
		BodyMD:          &edited,
		ExpectUpdatedAt: &stale,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale CAS: want ErrConflict, got %v", err)
	}

	fresh := c.UpdatedAt
	got, err := s.UpdateContent(ctx, devrel("alice"), c.ID, UpdateContentRequest{
		BodyMD:          &edited,
		ExpectUpdatedAt: &fresh,
	})
	if err != nil {
		t.Fatalf("fresh CAS: %v", err)
	}
	if got.BodyMD != edited {
		t.Fatalf("fresh CAS did not persist body: %q", got.BodyMD)
	}

	// No ExpectUpdatedAt → last-writer-wins, as other callers rely on.
	again := "# Draft\n\nedited again"
	if _, err := s.UpdateContent(ctx, devrel("alice"), c.ID, UpdateContentRequest{BodyMD: &again}); err != nil {
		t.Fatalf("nil CAS must still save: %v", err)
	}
}

// TestGate_Revisions covers the ISI-8179 S1 gate: history rides the parent
// document's §6.3 tenancy, a body edit captures exactly one new revision, a
// no-op save captures none, and a restore produces a new head equal to the
// restored snapshot while leaving prior history intact.
func TestGate_Revisions(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	c := mustCreate(t, s, devrel("alice"), "Draft") // BodyMD "# Draft", baseline rev 0

	// §6.3: a stranger can neither list, read, nor restore history.
	if _, err := s.ListRevisions(ctx, devrel("bob"), c.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger ListRevisions: want ErrForbidden, got %v", err)
	}
	if _, err := s.GetRevision(ctx, devrel("bob"), c.ID, 0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger GetRevision: want ErrForbidden, got %v", err)
	}
	if _, err := s.RestoreRevision(ctx, devrel("bob"), c.ID, 0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger RestoreRevision: want ErrForbidden, got %v", err)
	}

	// Baseline present at create.
	revs, err := s.ListRevisions(ctx, devrel("alice"), c.ID)
	if err != nil || len(revs) != 1 || revs[0].RevisionNo != 0 {
		t.Fatalf("baseline revisions: %v %+v", err, revs)
	}

	// A no-op save (title only, body unchanged) captures no revision.
	if _, err := s.UpdateContent(ctx, devrel("alice"), c.ID, UpdateContentRequest{Title: strPtr("Renamed")}); err != nil {
		t.Fatalf("title-only update: %v", err)
	}
	if revs, _ := s.ListRevisions(ctx, devrel("alice"), c.ID); len(revs) != 1 {
		t.Fatalf("no-op save must not capture a revision, got %d", len(revs))
	}

	// A body edit captures exactly one new revision, attributed to the editor.
	edited := "# Draft\n\nnow with a body"
	if _, err := s.UpdateContent(ctx, devrel("alice"), c.ID, UpdateContentRequest{BodyMD: &edited}); err != nil {
		t.Fatalf("body update: %v", err)
	}
	revs, _ = s.ListRevisions(ctx, devrel("alice"), c.ID)
	if len(revs) != 2 || revs[0].RevisionNo != 1 { // newest-first
		t.Fatalf("one edit -> head rev 1: got %+v", revs)
	}
	if revs[0].AuthorSubject != "alice" || revs[0].AuthorRole != string(auth.RoleDevRel) {
		t.Fatalf("revision not attributed to editor: %+v", revs[0])
	}

	// Non-destructive restore of rev 0 produces a new head equal to that body,
	// without losing the intermediate revision.
	restored, err := s.RestoreRevision(ctx, devrel("alice"), c.ID, 0)
	if err != nil {
		t.Fatalf("restore rev 0: %v", err)
	}
	if restored.BodyMD != "# Draft" {
		t.Fatalf("restore did not reinstate rev 0 body: %q", restored.BodyMD)
	}
	revs, _ = s.ListRevisions(ctx, devrel("alice"), c.ID)
	if len(revs) != 3 || revs[0].RevisionNo != 2 {
		t.Fatalf("restore must add a head revision: got %+v", revs)
	}
	head, err := s.GetRevision(ctx, devrel("alice"), c.ID, 2)
	if err != nil || head.BodyMD != "# Draft" {
		t.Fatalf("head snapshot body: %v %q", err, head.BodyMD)
	}
	// Prior history intact: rev 1 (the intermediate edit) still fetchable.
	if r1, err := s.GetRevision(ctx, devrel("alice"), c.ID, 1); err != nil || r1.BodyMD != edited {
		t.Fatalf("intermediate revision lost: %v %q", err, r1.BodyMD)
	}
}

// TestGate_BodyLockedWhenApprovedOrPublished is the ISI-8211 check: once a
// draft reaches a PR-handoff state (approved/published) its body LOCKS, so an
// in-flight PR's content can't drift. The lock is enforced server-side on BOTH
// body-changing paths — a direct PUT (UpdateContent) and a restore — regardless
// of client, while status transitions and metadata patches stay allowed.
func TestGate_BodyLockedWhenApprovedOrPublished(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	alice := devrel("alice")
	c := mustCreate(t, s, alice, "Locked") // body "# Locked", rev 0

	// Editable while draft: a body edit succeeds and captures a revision.
	edited := "# Locked\n\nstill a draft"
	if _, err := s.UpdateContent(ctx, alice, c.ID, UpdateContentRequest{BodyMD: &edited}); err != nil {
		t.Fatalf("body edit on a draft must succeed: %v", err)
	}

	// Approve (binding a target in the same request so the PR-eligibility
	// invariant is satisfied) — this leaves the editable states.
	approved := appcontent.ContentApproved
	repo, path := "Org/Content", "posts/locked.md"
	if _, err := s.UpdateContent(ctx, alice, c.ID, UpdateContentRequest{
		Status: &approved, TargetRepo: &repo, TargetPath: &path,
	}); err != nil {
		t.Fatalf("approve: %v", err)
	}

	// A body-changing PUT is now rejected…
	drift := "# Locked\n\nPR content must not drift"
	if _, err := s.UpdateContent(ctx, alice, c.ID, UpdateContentRequest{BodyMD: &drift}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("body edit on an approved draft: want ErrBadRequest, got %v", err)
	}
	// …and so is a restore (same write path, same lock).
	if _, err := s.RestoreRevision(ctx, alice, c.ID, 0); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("restore on an approved draft: want ErrBadRequest, got %v", err)
	}
	// Admin is bound by the Q2 state gate too — it is not an authz question.
	if _, err := s.RestoreRevision(ctx, admin("root"), c.ID, 0); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("admin restore on an approved draft: want ErrBadRequest, got %v", err)
	}

	// A status-only transition (approved→published) is NOT a body change and
	// must still be allowed — only the body locks, not the lifecycle.
	published := appcontent.ContentPublished
	if _, err := s.UpdateContent(ctx, alice, c.ID, UpdateContentRequest{Status: &published}); err != nil {
		t.Fatalf("status transition on a locked draft must still succeed: %v", err)
	}
	// Body stays locked in the terminal published state as well.
	if _, err := s.UpdateContent(ctx, alice, c.ID, UpdateContentRequest{BodyMD: &drift}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("body edit on a published draft: want ErrBadRequest, got %v", err)
	}
	// Metadata-only patch (title) is not a body change, so it is still allowed.
	if _, err := s.UpdateContent(ctx, alice, c.ID, UpdateContentRequest{Title: strPtr("Renamed")}); err != nil {
		t.Fatalf("title patch on a locked draft must still succeed: %v", err)
	}

	// History is intact: the pre-lock body edit (rev 1) is still fetchable.
	if r1, err := s.GetRevision(ctx, alice, c.ID, 1); err != nil || r1.BodyMD != edited {
		t.Fatalf("pre-lock revision lost: %v %q", err, r1.BodyMD)
	}
}

func TestGate_CommentsGateOnParentContent(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	mine := mustCreate(t, s, devrel("alice"), "A1")

	if _, err := s.CreateComment(ctx, devrel("bob"), mine.ID, CreateCommentRequest{Body: "hi"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger commenting: want ErrForbidden, got %v", err)
	}
	if _, err := s.CreateComment(ctx, devrel("alice"), mine.ID, CreateCommentRequest{Body: ""}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("empty body: want ErrBadRequest, got %v", err)
	}
	if _, err := s.CreateComment(ctx, devrel("alice"), mine.ID, CreateCommentRequest{Body: "x", Anchor: appcontent.Anchor{Start: -1, End: 2}}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("negative anchor: want ErrBadRequest, got %v", err)
	}
	c, err := s.CreateComment(ctx, devrel("alice"), mine.ID, CreateCommentRequest{
		Body: "tighten this", Anchor: appcontent.Anchor{Start: 4, End: 10, Quote: "intro"},
	})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	if c.AuthorSubject != "alice" || c.Anchor.Start != 4 {
		t.Fatalf("comment not stamped/anchored: %+v", c)
	}
	if _, err := s.ListComments(ctx, devrel("bob"), mine.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger listing comments: want ErrForbidden, got %v", err)
	}
	got, err := s.ListComments(ctx, admin("root"), mine.ID)
	if err != nil || len(got) != 1 {
		t.Fatalf("admin list comments: %v %+v", err, got)
	}
}

func TestGate_ResolveComment(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	mine := mustCreate(t, s, devrel("alice"), "A1")
	other := mustCreate(t, s, devrel("alice"), "A2")

	c, err := s.CreateComment(ctx, devrel("alice"), mine.ID, CreateCommentRequest{Body: "tighten"})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	if c.Resolved {
		t.Fatalf("new comment should be unresolved")
	}
	// A stranger can't resolve a comment on someone else's doc (§6.3).
	if _, err := s.ResolveComment(ctx, devrel("bob"), mine.ID, c.ID, true); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger resolve: want ErrForbidden, got %v", err)
	}
	// Resolve persists and round-trips.
	got, err := s.ResolveComment(ctx, devrel("alice"), mine.ID, c.ID, true)
	if err != nil || !got.Resolved {
		t.Fatalf("resolve: %v %+v", err, got)
	}
	// Reopen flips it back.
	got, err = s.ResolveComment(ctx, devrel("alice"), mine.ID, c.ID, false)
	if err != nil || got.Resolved {
		t.Fatalf("reopen: %v %+v", err, got)
	}
	// A comment can't be resolved through the wrong document id.
	if _, err := s.ResolveComment(ctx, devrel("alice"), other.ID, c.ID, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-doc resolve: want ErrNotFound, got %v", err)
	}
}

func TestGate_CommentMentions(t *testing.T) {
	s, repo, _ := newTestGate()
	ctx := context.Background()
	mine := mustCreate(t, s, devrel("alice"), "A1")

	// An unknown mention kind is rejected.
	if _, err := s.CreateComment(ctx, devrel("alice"), mine.ID, CreateCommentRequest{
		Body:     "hi [@x](team://x)",
		Mentions: []appcontent.Mention{{Kind: "team", Ref: "x", Label: "x"}},
	}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("unknown mention kind: want ErrBadRequest, got %v", err)
	}
	// A mention missing its ref is rejected.
	if _, err := s.CreateComment(ctx, devrel("alice"), mine.ID, CreateCommentRequest{
		Body:     "hi",
		Mentions: []appcontent.Mention{{Kind: appcontent.MentionAgent, Label: "x"}},
	}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("mention missing ref: want ErrBadRequest, got %v", err)
	}
	// A reversed span is rejected.
	if _, err := s.CreateComment(ctx, devrel("alice"), mine.ID, CreateCommentRequest{
		Body:     "hi",
		Mentions: []appcontent.Mention{{Kind: appcontent.MentionAgent, Ref: "graphic-designer", Label: "Graphic Designer", Start: 5, End: 2}},
	}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("reversed mention span: want ErrBadRequest, got %v", err)
	}

	// A valid agent+person mention is persisted as structured spans.
	body := "ping [@Graphic Designer](agent://graphic-designer) and [@alice](person://alice)"
	c, err := s.CreateComment(ctx, devrel("alice"), mine.ID, CreateCommentRequest{
		Body: body,
		Mentions: []appcontent.Mention{
			{Kind: appcontent.MentionAgent, Ref: "graphic-designer", Label: "Graphic Designer", Start: 5, End: 50},
			{Kind: appcontent.MentionPerson, Ref: "alice", Label: "alice", Start: 55, End: 78},
		},
	})
	if err != nil {
		t.Fatalf("comment with mentions: %v", err)
	}
	if len(c.Mentions) != 2 || c.Mentions[0].Ref != "graphic-designer" || c.Mentions[1].Kind != appcontent.MentionPerson {
		t.Fatalf("mentions not attached: %+v", c.Mentions)
	}
	// The spans round-trip through the repository.
	if stored := repo.comments[c.ID]; len(stored.Mentions) != 2 {
		t.Fatalf("mentions not persisted: %+v", stored.Mentions)
	}
}

// TestGate_CommentReplies covers the ISI-8261 reply model: a reply links to its
// root, inherits the root's (empty) anchor, threads stay one level deep, and the
// list-with-replies view nests replies under their root.
func TestGate_CommentReplies(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	mine := mustCreate(t, s, devrel("alice"), "A1")

	root, err := s.CreateComment(ctx, devrel("alice"), mine.ID, CreateCommentRequest{
		Body: "tighten the intro", Anchor: appcontent.Anchor{Start: 4, End: 10, Quote: "intro"},
	})
	if err != nil {
		t.Fatalf("root: %v", err)
	}

	// Replying to a non-existent parent on this doc is rejected.
	if _, err := s.CreateComment(ctx, devrel("alice"), mine.ID, CreateCommentRequest{Body: "x", ParentID: "nope"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("reply to missing parent: want ErrBadRequest, got %v", err)
	}

	// A reply links to the root and inherits the root's anchor (its own is ignored).
	reply, err := s.CreateComment(ctx, devrel("alice"), mine.ID, CreateCommentRequest{
		Body: "agreed", ParentID: root.ID, Anchor: appcontent.Anchor{Start: 99, End: 120},
	})
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	if reply.ParentID != root.ID {
		t.Fatalf("reply not linked: %+v", reply)
	}
	if reply.Anchor != (appcontent.Anchor{}) {
		t.Fatalf("reply should inherit empty anchor, got %+v", reply.Anchor)
	}

	// Threads are one level deep: replying to a reply is rejected.
	if _, err := s.CreateComment(ctx, devrel("alice"), mine.ID, CreateCommentRequest{Body: "nested", ParentID: reply.ID}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("reply to a reply: want ErrBadRequest, got %v", err)
	}

	// list-with-replies: one root carrying its reply, nested.
	got, err := s.ListComments(ctx, devrel("alice"), mine.ID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 root thread, got %d: %+v", len(got), got)
	}
	if got[0].ID != root.ID || len(got[0].Replies) != 1 || got[0].Replies[0].ID != reply.ID {
		t.Fatalf("replies not nested under root: %+v", got[0])
	}
}

// TestGate_AssignComment covers the ISI-8261 assignment model: validation, the
// owner-or-admin ownership layer (mirroring UpdateIllustrationRequest), replies
// not being assignable, set/clear round-trip, and cross-doc scoping.
func TestGate_AssignComment(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	mine := mustCreate(t, s, devrel("alice"), "A1")
	other := mustCreate(t, s, devrel("alice"), "A2")

	// Admin authors the root thread, so the thread owner ("root") is distinct
	// from the document owner (alice) — this isolates the ownership layer from the
	// §6.3 document gate.
	root, err := s.CreateComment(ctx, admin("root"), mine.ID, CreateCommentRequest{Body: "who owns this?"})
	if err != nil {
		t.Fatalf("root: %v", err)
	}
	agent := &appcontent.Assignee{Kind: appcontent.MentionAgent, Ref: "content-writer", Label: "Content Writer"}

	// A stranger is stopped by the §6.3 document gate.
	if _, err := s.AssignComment(ctx, devrel("bob"), mine.ID, root.ID, agent); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger assign: want ErrForbidden, got %v", err)
	}
	// The document owner is admitted by §6.3 but is NOT the thread owner nor an
	// admin → the ownership layer rejects her.
	if _, err := s.AssignComment(ctx, devrel("alice"), mine.ID, root.ID, agent); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-owner non-admin assign: want ErrForbidden, got %v", err)
	}
	// Unknown kind and empty ref are rejected (by the thread owner, past authz).
	if _, err := s.AssignComment(ctx, admin("root"), mine.ID, root.ID, &appcontent.Assignee{Kind: "team", Ref: "x"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("bad kind: want ErrBadRequest, got %v", err)
	}
	if _, err := s.AssignComment(ctx, admin("root"), mine.ID, root.ID, &appcontent.Assignee{Kind: appcontent.MentionAgent}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("empty ref: want ErrBadRequest, got %v", err)
	}
	// The thread owner assigns an agent; it round-trips.
	c, err := s.AssignComment(ctx, admin("root"), mine.ID, root.ID, agent)
	if err != nil {
		t.Fatalf("owner assign: %v", err)
	}
	if c.Assignee == nil || c.Assignee.Ref != "content-writer" || c.Assignee.Kind != appcontent.MentionAgent {
		t.Fatalf("assignee not set: %+v", c.Assignee)
	}
	// A reply cannot be assigned — assign the root thread instead.
	reply, err := s.CreateComment(ctx, admin("root"), mine.ID, CreateCommentRequest{Body: "re", ParentID: root.ID})
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	if _, err := s.AssignComment(ctx, admin("root"), mine.ID, reply.ID, agent); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("assign a reply: want ErrBadRequest, got %v", err)
	}
	// Unassigning (nil) clears it.
	c, err = s.AssignComment(ctx, admin("root"), mine.ID, root.ID, nil)
	if err != nil || c.Assignee != nil {
		t.Fatalf("unassign: %v %+v", err, c.Assignee)
	}
	// A comment can't be assigned through the wrong document id.
	if _, err := s.AssignComment(ctx, admin("root"), other.ID, root.ID, agent); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-doc assign: want ErrNotFound, got %v", err)
	}
}

// TestGate_AssignAgentDispatchesRequest covers ISI-8262 WS2: assigning an agent
// to a comment spawns a linked, deterministic-id AgentRequest (kind=generic,
// brief=comment body, owner=thread owner); re-asserting the same assignment is
// idempotent; a person assignee dispatches nothing; and reopening the comment
// after delivery re-queues the linked request (delivered → requested).
func TestGate_AssignAgentDispatchesRequest(t *testing.T) {
	s, repo, _ := newTestGate()
	ctx := context.Background()
	doc := mustCreate(t, s, devrel("alice"), "A1")
	root, err := s.CreateComment(ctx, devrel("alice"), doc.ID, CreateCommentRequest{Body: "please tighten this"})
	if err != nil {
		t.Fatalf("root: %v", err)
	}

	// A person assignee is a plain assignment — no request dispatched.
	person := &appcontent.Assignee{Kind: appcontent.MentionPerson, Ref: "bob", Label: "Bob"}
	if _, err := s.AssignComment(ctx, devrel("alice"), doc.ID, root.ID, person); err != nil {
		t.Fatalf("assign person: %v", err)
	}
	if len(repo.requests) != 0 {
		t.Fatalf("person assign dispatched a request: %+v", repo.requests)
	}

	// Assigning an agent spawns exactly one linked request.
	agent := &appcontent.Assignee{Kind: appcontent.MentionAgent, Ref: "content-writer", Label: "Content Writer"}
	if _, err := s.AssignComment(ctx, devrel("alice"), doc.ID, root.ID, agent); err != nil {
		t.Fatalf("assign agent: %v", err)
	}
	wantID := "comreq-" + root.ID
	r, ok := repo.requests[wantID]
	if !ok {
		t.Fatalf("no request created with id %q; have %v", wantID, repo.requests)
	}
	if r.CommentID != root.ID || r.Kind != appcontent.KindGeneric || r.AssignedAgent != "Content Writer" ||
		r.Status != appcontent.IllustrationRequested || r.Brief != "please tighten this" || r.OwnerSubject != "alice" {
		t.Fatalf("request fields wrong: %+v", r)
	}

	// Re-asserting the same agent assignment is idempotent (ON CONFLICT DO NOTHING).
	if _, err := s.AssignComment(ctx, devrel("alice"), doc.ID, root.ID, agent); err != nil {
		t.Fatalf("re-assign agent: %v", err)
	}
	if len(repo.requests) != 1 {
		t.Fatalf("re-assign spawned a duplicate request: %+v", repo.requests)
	}

	// Simulate the consumer delivering: the row is now `delivered`. Reopening the
	// comment re-queues it (the ISI-8230 loop keyed on the comment, ISI-8262).
	deliv := repo.requests[wantID]
	deliv.Status = appcontent.IllustrationDelivered
	repo.requests[wantID] = deliv
	if _, err := s.ResolveComment(ctx, devrel("alice"), doc.ID, root.ID, false); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got := repo.requests[wantID]
	if got.Status != appcontent.IllustrationRequested {
		t.Fatalf("reopen did not re-queue: status=%s", got.Status)
	}
	if len(got.RevisionNotes) != 1 || got.RevisionNotes[0].By != "alice" {
		t.Fatalf("reopen note not appended: %+v", got.RevisionNotes)
	}
	// Reopening again when NOT delivered is a safe no-op (no extra note).
	if _, err := s.ResolveComment(ctx, devrel("alice"), doc.ID, root.ID, false); err != nil {
		t.Fatalf("reopen no-op: %v", err)
	}
	if n := len(repo.requests[wantID].RevisionNotes); n != 1 {
		t.Fatalf("reopen on non-delivered row re-queued: notes=%d", n)
	}
}

// TestGate_AssignMediaAgentRejected covers ISI-8287: a comment assignment is
// fulfilled with prose (kind=generic → ContentFulfiller), so assigning a media
// persona (graphic/video) is rejected up front with ErrBadRequest and dispatches
// nothing; a text persona still assigns and dispatches; and an unknown agent ref
// (a live CRD agent beyond the static directory) stays unguarded.
func TestGate_AssignMediaAgentRejected(t *testing.T) {
	s, repo, _ := newTestGate()
	ctx := context.Background()
	doc := mustCreate(t, s, devrel("alice"), "A1")
	root, err := s.CreateComment(ctx, devrel("alice"), doc.ID, CreateCommentRequest{Body: "make this pop"})
	if err != nil {
		t.Fatalf("root: %v", err)
	}

	for _, ref := range []string{"video-creator", "graphic-designer"} {
		media := &appcontent.Assignee{Kind: appcontent.MentionAgent, Ref: ref, Label: ref}
		if _, err := s.AssignComment(ctx, devrel("alice"), doc.ID, root.ID, media); !errors.Is(err, ErrBadRequest) {
			t.Fatalf("assign %s: want ErrBadRequest, got %v", ref, err)
		}
	}
	if len(repo.requests) != 0 {
		t.Fatalf("media assign dispatched a request: %+v", repo.requests)
	}
	// It must also not have mutated the assignee (rejected before the DB write).
	roots, err := s.ListComments(ctx, devrel("alice"), doc.ID)
	if err != nil {
		t.Fatalf("list after reject: %v", err)
	}
	if len(roots) != 1 || roots[0].Assignee != nil {
		t.Fatalf("media assign leaked state: %+v", roots)
	}

	// A text persona still assigns and dispatches.
	text := &appcontent.Assignee{Kind: appcontent.MentionAgent, Ref: "content-writer", Label: "Content Writer"}
	if _, err := s.AssignComment(ctx, devrel("alice"), doc.ID, root.ID, text); err != nil {
		t.Fatalf("assign text persona: %v", err)
	}
	if len(repo.requests) != 1 {
		t.Fatalf("text assign did not dispatch exactly one request: %+v", repo.requests)
	}

	// An unknown agent ref is left unguarded (not in the static directory).
	unknown := &appcontent.Assignee{Kind: appcontent.MentionAgent, Ref: "future-agent", Label: "Future Agent"}
	if _, err := s.AssignComment(ctx, devrel("alice"), doc.ID, root.ID, unknown); err != nil {
		t.Fatalf("assign unknown ref: want allowed, got %v", err)
	}
}

func TestGate_ReviewThreads(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	mine := mustCreate(t, s, devrel("alice"), "A1")

	th, err := s.CreateReview(ctx, devrel("alice"), mine.ID, CreateReviewRequest{Subject: "structure", Body: "reorder sections"})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	if th.Status != appcontent.ThreadOpen || th.CreatedBy != "alice" {
		t.Fatalf("thread wrong: %+v", th)
	}
	// ISI-8307: the create response must carry its opening message, not
	// Messages: null — otherwise the Review tab crashes (null.map).
	if len(th.Messages) != 1 || th.Messages[0].Body != "reorder sections" {
		t.Fatalf("create should carry the opening message: %+v", th.Messages)
	}
	th, err = s.CreateReview(ctx, devrel("alice"), mine.ID, CreateReviewRequest{ThreadID: th.ID, Body: "agreed"})
	if err != nil {
		t.Fatalf("reply: %v", err)
	}
	if len(th.Messages) != 2 {
		t.Fatalf("thread should carry 2 messages: %+v", th.Messages)
	}

	other := mustCreate(t, s, devrel("bob"), "B1")
	if _, err := s.CreateReview(ctx, devrel("alice"), other.ID, CreateReviewRequest{ThreadID: th.ID, Body: "cross-doc"}); err == nil {
		t.Fatal("thread reply on wrong document accepted")
	}
	if _, err := s.ResolveReviewThread(ctx, devrel("bob"), mine.ID, th.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger resolving: want ErrForbidden, got %v", err)
	}
	resolved, err := s.ResolveReviewThread(ctx, devrel("alice"), mine.ID, th.ID)
	if err != nil || resolved.Status != appcontent.ThreadResolved {
		t.Fatalf("resolve: %v %+v", err, resolved)
	}
}

func TestGate_IllustrationWorkQueue(t *testing.T) {
	s, repo, _ := newTestGate()
	ctx := context.Background()
	mine := mustCreate(t, s, devrel("alice"), "A1")

	r, err := s.CreateIllustrationRequest(ctx, devrel("alice"), mine.ID, CreateIllustrationRequestPayload{Brief: "hero diagram"})
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	if r.AssignedAgent != appcontent.DefaultAssigneeAgent {
		t.Fatalf("assignee not defaulted: %q", r.AssignedAgent)
	}
	if r.OwnerSubject != "alice" || r.Status != appcontent.IllustrationRequested {
		t.Fatalf("request wrong: %+v", r)
	}

	// A second request owned by bob but assigned to alice (seeded directly —
	// the gate stamps owners, the queue rule is what's under test).
	repo.requests["seeded"] = appcontent.IllustrationRequest{
		ID: "seeded", ContentID: mine.ID, OwnerSubject: "bob",
		AssignedAgent: "alice", Status: appcontent.IllustrationRequested, Brief: "x",
	}

	// The agent work queue: the assigned agent sees its items.
	aliceQ, err := s.ListIllustrationRequests(ctx, devrel("alice"), "", "")
	if err != nil {
		t.Fatalf("queue: %v", err)
	}
	if len(aliceQ) != 2 {
		t.Fatalf("alice should see own + assigned: %+v", aliceQ)
	}
	bobQ, err := s.ListIllustrationRequests(ctx, devrel("bob"), "", "")
	if err != nil {
		t.Fatalf("queue: %v", err)
	}
	if len(bobQ) != 1 || bobQ[0].ID != "seeded" {
		t.Fatalf("bob should see only his own: %+v", bobQ)
	}
	adminQ, err := s.ListIllustrationRequests(ctx, admin("root"), "", "")
	if err != nil || len(adminQ) != 2 {
		t.Fatalf("admin queue: %v %+v", err, adminQ)
	}

	// ?assignee= narrows within the visible set.
	byAgent, err := s.ListIllustrationRequests(ctx, admin("root"), appcontent.DefaultAssigneeAgent, "")
	if err != nil || len(byAgent) != 1 || byAgent[0].ID != r.ID {
		t.Fatalf("assignee filter: %v %+v", err, byAgent)
	}
	bad := appcontent.IllustrationStatus("nope")
	if _, err := s.ListIllustrationRequests(ctx, admin("root"), "", bad); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("bad status filter: want ErrBadRequest, got %v", err)
	}
}

func TestGate_IllustrationTransitions(t *testing.T) {
	s, repo, _ := newTestGate()
	ctx := context.Background()
	mine := mustCreate(t, s, devrel("alice"), "A1")
	r, err := s.CreateIllustrationRequest(ctx, devrel("alice"), mine.ID, CreateIllustrationRequestPayload{Brief: "hero"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	agent := devrel(appcontent.DefaultAssigneeAgent)
	owner := devrel("alice")
	stranger := devrel("mallory")

	inProgress := appcontent.IllustrationInProgress
	delivered := appcontent.IllustrationDelivered
	accepted := appcontent.IllustrationAccepted
	cancelled := appcontent.IllustrationCancelled

	if _, err := s.UpdateIllustrationRequest(ctx, stranger, r.ID, UpdateIllustrationRequestPayload{Status: &inProgress}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger transition: want ErrForbidden, got %v", err)
	}
	// The agent may start and deliver…
	if _, err := s.UpdateIllustrationRequest(ctx, agent, r.ID, UpdateIllustrationRequestPayload{Status: &inProgress}); err != nil {
		t.Fatalf("agent start: %v", err)
	}
	if _, err := s.UpdateIllustrationRequest(ctx, agent, r.ID, UpdateIllustrationRequestPayload{Status: &delivered}); err != nil {
		t.Fatalf("agent deliver: %v", err)
	}
	// …but may not accept or re-route.
	if _, err := s.UpdateIllustrationRequest(ctx, agent, r.ID, UpdateIllustrationRequestPayload{Status: &accepted}); err == nil {
		t.Fatal("agent accept accepted")
	}
	if _, err := s.UpdateIllustrationRequest(ctx, agent, r.ID, UpdateIllustrationRequestPayload{AssignedAgent: strPtr("Other Agent")}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("agent reassign: want ErrForbidden, got %v", err)
	}
	// The owner accepts; a fresh request can be cancelled by its owner.
	if _, err := s.UpdateIllustrationRequest(ctx, owner, r.ID, UpdateIllustrationRequestPayload{Status: &accepted}); err != nil {
		t.Fatalf("owner accept: %v", err)
	}
	bobDoc := mustCreate(t, s, devrel("bob"), "B1")
	r2, err := s.CreateIllustrationRequest(ctx, devrel("bob"), bobDoc.ID, CreateIllustrationRequestPayload{Brief: "second"})
	if err != nil {
		t.Fatalf("create 2: %v", err)
	}
	if _, err := s.UpdateIllustrationRequest(ctx, devrel("bob"), r2.ID, UpdateIllustrationRequestPayload{Status: &cancelled}); err != nil {
		t.Fatalf("owner cancel: %v", err)
	}
	// Admin moves anything anywhere legal-by-enum.
	repo.requests["admin-case"] = appcontent.IllustrationRequest{
		ID: "admin-case", ContentID: mine.ID, OwnerSubject: "bob",
		AssignedAgent: "agent-x", Status: appcontent.IllustrationRequested, Brief: "x",
	}
	if _, err := s.UpdateIllustrationRequest(ctx, admin("root"), "admin-case", UpdateIllustrationRequestPayload{Status: &delivered, AssignedAgent: strPtr("agent-y")}); err != nil {
		t.Fatalf("admin move: %v", err)
	}
	// Owner cannot jump the queue: requested → accepted is illegal.
	if _, err := s.UpdateIllustrationRequest(ctx, devrel("bob"), r2.ID, UpdateIllustrationRequestPayload{Status: &accepted}); err == nil {
		t.Fatal("owner skipping delivery accepted")
	}
	// GetIllustrationRequest visibility follows the same rule.
	if _, err := s.GetIllustrationRequest(ctx, stranger, r.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger get: want ErrForbidden, got %v", err)
	}
	if _, err := s.GetIllustrationRequest(ctx, agent, r.ID); err != nil {
		t.Fatalf("agent get: %v", err)
	}
}

// TestGate_AgentRequestKindAndDelivery covers the ISI-7820 generalization:
// typed kinds (default design, back-compat), thread linkage validated against
// the parent document, and the result-callback write path (delivering an agent
// request posts its deliverable back into the linked thread as an isAgent
// message).
func TestGate_AgentRequestKindAndDelivery(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	alice := devrel("alice")
	doc := mustCreate(t, s, alice, "A1")

	// Back-compat: no kind defaults to design.
	def, err := s.CreateIllustrationRequest(ctx, alice, doc.ID, CreateIllustrationRequestPayload{Brief: "hero"})
	if err != nil {
		t.Fatalf("create default: %v", err)
	}
	if def.Kind != appcontent.KindDesign {
		t.Fatalf("default kind: want design, got %q", def.Kind)
	}

	// Unknown kind is rejected.
	if _, err := s.CreateIllustrationRequest(ctx, alice, doc.ID, CreateIllustrationRequestPayload{Brief: "x", Kind: "bogus"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("bad kind: want ErrBadRequest, got %v", err)
	}

	// A mention-as-work request: kind=content, linked to a review thread.
	thread, err := s.CreateReview(ctx, alice, doc.ID, CreateReviewRequest{Subject: "Para 2", Body: "@DevRel Writer please expand this"})
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	writer := "DevRel Writer"
	req, err := s.CreateIllustrationRequest(ctx, alice, doc.ID, CreateIllustrationRequestPayload{
		Brief: "expand paragraph 2", Kind: appcontent.KindContent,
		AssignedAgent: writer, ThreadID: thread.ID,
		Anchor: &appcontent.Anchor{Start: 0, End: 5},
	})
	if err != nil {
		t.Fatalf("create content request: %v", err)
	}
	if req.Kind != appcontent.KindContent || req.ThreadID != thread.ID {
		t.Fatalf("content request wrong: %+v", req)
	}
	// It lands in the assignee's work queue.
	q, err := s.ListIllustrationRequests(ctx, admin("root"), writer, "")
	if err != nil || len(q) != 1 || q[0].ID != req.ID {
		t.Fatalf("writer queue: %v %+v", err, q)
	}

	// Cross-document thread linkage is rejected.
	other := mustCreate(t, s, alice, "A2")
	if _, err := s.CreateIllustrationRequest(ctx, alice, other.ID, CreateIllustrationRequestPayload{Brief: "x", ThreadID: thread.ID}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("cross-doc thread: want ErrBadRequest, got %v", err)
	}
	// An unknown thread id is a bad request (not a 404 on the created resource).
	if _, err := s.CreateIllustrationRequest(ctx, alice, doc.ID, CreateIllustrationRequestPayload{Brief: "x", ThreadID: "no-such-thread"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("unknown thread: want ErrBadRequest, got %v", err)
	}

	agent := devrel(writer)
	delivered := appcontent.IllustrationDelivered
	inProgress := appcontent.IllustrationInProgress

	// A deliverable not accompanying a delivered transition is rejected.
	if _, err := s.UpdateIllustrationRequest(ctx, agent, req.ID, UpdateIllustrationRequestPayload{Status: &inProgress, Deliverable: "oops"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("deliverable on non-delivered: want ErrBadRequest, got %v", err)
	}
	// A deliverable on a request with no linked thread is rejected.
	if _, err := s.UpdateIllustrationRequest(ctx, devrel(appcontent.DefaultAssigneeAgent), def.ID, UpdateIllustrationRequestPayload{Status: &delivered, Deliverable: "no thread"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("deliverable without thread: want ErrBadRequest, got %v", err)
	}

	// The happy path: the agent delivers; the result posts back as an isAgent
	// message in the linked thread.
	if _, err := s.UpdateIllustrationRequest(ctx, agent, req.ID, UpdateIllustrationRequestPayload{Status: &delivered, Deliverable: "Here is the expanded copy."}); err != nil {
		t.Fatalf("agent deliver: %v", err)
	}
	threads, err := s.ListReviewThreads(ctx, alice, doc.ID)
	if err != nil {
		t.Fatalf("list threads: %v", err)
	}
	var got *appcontent.ReviewMessage
	for i := range threads {
		if threads[i].ID != thread.ID {
			continue
		}
		msgs := threads[i].Messages
		got = &msgs[len(msgs)-1]
	}
	if got == nil {
		t.Fatal("linked thread not found")
	}
	if !got.IsAgent || got.Body != "Here is the expanded copy." || got.AuthorSubject != writer {
		t.Fatalf("deliverable message wrong: %+v", got)
	}

	// Idempotent redelivery: an admin re-delivering (delivered→delivered, legal
	// for admins) with the same deliverable must NOT double-post — the message
	// id is deterministic and InsertMessage is ON CONFLICT DO NOTHING.
	if _, err := s.UpdateIllustrationRequest(ctx, admin("root"), req.ID, UpdateIllustrationRequestPayload{Status: &delivered, Deliverable: "Here is the expanded copy."}); err != nil {
		t.Fatalf("admin redeliver: %v", err)
	}
	threads2, _ := s.ListReviewThreads(ctx, alice, doc.ID)
	for _, th := range threads2 {
		if th.ID != thread.ID {
			continue
		}
		agentMsgs := 0
		for _, m := range th.Messages {
			if m.IsAgent {
				agentMsgs++
			}
		}
		if agentMsgs != 1 {
			t.Fatalf("redelivery double-posted: want 1 agent message, got %d", agentMsgs)
		}
	}
}

// TestGate_MediaAssigneeFulfillable covers the ISI-8367 WS-8 fail-closed guard:
// a media request (design/video) is rejected unless the named assignee is a
// fulfillable media persona for that kind. The default design→Graphic Designer
// and the new video→Video Creator pairs are accepted; a cross-wired or
// off-roster media assignee is rejected with ErrBadRequest. Non-media kinds are
// unaffected (covered by TestGate_AgentRequestKindAndDelivery's content case).
func TestGate_MediaAssigneeFulfillable(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	alice := devrel("alice")
	doc := mustCreate(t, s, alice, "M1")

	// Default design request → Graphic Designer (assignee omitted): accepted.
	if _, err := s.CreateIllustrationRequest(ctx, alice, doc.ID, CreateIllustrationRequestPayload{Brief: "hero"}); err != nil {
		t.Fatalf("default design → GD: %v", err)
	}
	// Video request → Video Creator: accepted now the media path is wired.
	if _, err := s.CreateIllustrationRequest(ctx, alice, doc.ID, CreateIllustrationRequestPayload{
		Brief: "sizzle reel", Kind: appcontent.KindVideo, AssignedAgent: "Video Creator",
	}); err != nil {
		t.Fatalf("video → Video Creator: %v", err)
	}
	// Video request → Graphic Designer: no live fulfiller, rejected fail-closed.
	if _, err := s.CreateIllustrationRequest(ctx, alice, doc.ID, CreateIllustrationRequestPayload{
		Brief: "x", Kind: appcontent.KindVideo, AssignedAgent: appcontent.DefaultAssigneeAgent,
	}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("video → GD: want ErrBadRequest, got %v", err)
	}
	// Design request → off-roster assignee: rejected fail-closed.
	if _, err := s.CreateIllustrationRequest(ctx, alice, doc.ID, CreateIllustrationRequestPayload{
		Brief: "x", Kind: appcontent.KindDesign, AssignedAgent: "Someone Else",
	}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("design → off-roster: want ErrBadRequest, got %v", err)
	}
}

// TestGate_RequestChanges covers ISI-8230 WS1: the owner sends a DELIVERED
// design back for rework (delivered → requested) carrying feedback. It asserts
// the owner-only / from-delivered guard, the required-feedback + linked-thread
// guards, the APPEND (not overwrite) revision history across rework rounds, and
// the feedback posted as an isAgent=false message with an @mention of the agent.
func TestGate_RequestChanges(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	alice := devrel("alice")
	doc := mustCreate(t, s, alice, "hero")
	gd := devrel(appcontent.DefaultAssigneeAgent)
	delivered := appcontent.IllustrationDelivered
	requested := appcontent.IllustrationRequested

	// A request linked to a review thread, delivered by the agent.
	thread, _ := s.CreateReview(ctx, alice, doc.ID, CreateReviewRequest{Subject: "design", Body: "please draw"})
	req, err := s.CreateIllustrationRequest(ctx, alice, doc.ID, CreateIllustrationRequestPayload{Brief: "hero", ThreadID: thread.ID})
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	if _, err := s.UpdateIllustrationRequest(ctx, gd, req.ID, UpdateIllustrationRequestPayload{Status: &delivered, Deliverable: "v1"}); err != nil {
		t.Fatalf("deliver v1: %v", err)
	}

	// Feedback on a non-request-changes transition is rejected (delivery-only rule).
	if _, err := s.UpdateIllustrationRequest(ctx, alice, req.ID, UpdateIllustrationRequestPayload{Feedback: "stray"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("stray feedback: want ErrBadRequest, got %v", err)
	}
	// Owner-only: the assigned agent cannot send its own work back to requested.
	if _, err := s.UpdateIllustrationRequest(ctx, gd, req.ID, UpdateIllustrationRequestPayload{Status: &requested, Feedback: "more blue"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("agent request-changes: want ErrBadRequest, got %v", err)
	}
	// Request-changes with empty feedback is rejected.
	if _, err := s.UpdateIllustrationRequest(ctx, alice, req.ID, UpdateIllustrationRequestPayload{Status: &requested, Feedback: "   "}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("empty feedback: want ErrBadRequest, got %v", err)
	}

	// Happy path: the owner requests changes. The row returns to `requested`, the
	// note is appended, and the feedback posts as an isAgent=false thread message
	// with an @mention of the assigned agent.
	out, err := s.UpdateIllustrationRequest(ctx, alice, req.ID, UpdateIllustrationRequestPayload{Status: &requested, Feedback: "make it blue"})
	if err != nil {
		t.Fatalf("request changes: %v", err)
	}
	if out.Status != appcontent.IllustrationRequested {
		t.Fatalf("status: want requested, got %q", out.Status)
	}
	if len(out.RevisionNotes) != 1 || out.RevisionNotes[0].Note != "make it blue" || out.RevisionNotes[0].By != "alice" {
		t.Fatalf("revision note not appended: %+v", out.RevisionNotes)
	}
	feedbackMsg := lastThreadMessage(t, s, alice, doc.ID, thread.ID)
	if feedbackMsg.IsAgent || feedbackMsg.AuthorSubject != "alice" {
		t.Fatalf("feedback message authorship wrong: %+v", feedbackMsg)
	}
	wantMention := "[@" + appcontent.DefaultAssigneeAgent + "](agent://graphic-designer)"
	if !strings.Contains(feedbackMsg.Body, "make it blue") || !strings.Contains(feedbackMsg.Body, wantMention) {
		t.Fatalf("feedback message body missing feedback or mention: %q", feedbackMsg.Body)
	}

	// Rework round 2: the agent re-delivers (requested → delivered), the owner
	// requests changes again. The second note APPENDS (history preserved), and a
	// DISTINCT feedback message is posted (round-keyed id, not swallowed).
	if _, err := s.UpdateIllustrationRequest(ctx, gd, req.ID, UpdateIllustrationRequestPayload{Status: &delivered, Deliverable: "v2"}); err != nil {
		t.Fatalf("deliver v2: %v", err)
	}
	out2, err := s.UpdateIllustrationRequest(ctx, alice, req.ID, UpdateIllustrationRequestPayload{Status: &requested, Feedback: "too dark"})
	if err != nil {
		t.Fatalf("request changes round 2: %v", err)
	}
	if len(out2.RevisionNotes) != 2 || out2.RevisionNotes[1].Note != "too dark" {
		t.Fatalf("round 2 note not appended (history lost?): %+v", out2.RevisionNotes)
	}
	humanMsgs := 0
	for _, th := range mustThreads(t, s, alice, doc.ID) {
		if th.ID != thread.ID {
			continue
		}
		for _, m := range th.Messages {
			if !m.IsAgent && strings.Contains(m.Body, "agent://") {
				humanMsgs++
			}
		}
	}
	if humanMsgs != 2 {
		t.Fatalf("want 2 distinct feedback messages across rework rounds, got %d", humanMsgs)
	}

	// ISI-8256: a delivered request with NO thread now accepts request-changes —
	// a thread is lazily opened on the content (feedback as first message) and
	// linked to the request row; note appended, status flipped.
	noThread, _ := s.CreateIllustrationRequest(ctx, alice, doc.ID, CreateIllustrationRequestPayload{Brief: "threadless"})
	if _, err := s.UpdateIllustrationRequest(ctx, gd, noThread.ID, UpdateIllustrationRequestPayload{Status: &delivered, Deliverable: "d"}); err != nil {
		// a design request with no thread may still deliver an asset, but a text
		// deliverable needs a thread; use an asset-free delivery path via admin.
		if _, err := s.UpdateIllustrationRequest(ctx, admin("root"), noThread.ID, UpdateIllustrationRequestPayload{Status: &delivered}); err != nil {
			t.Fatalf("deliver threadless: %v", err)
		}
	}
	noThreadOut, err := s.UpdateIllustrationRequest(ctx, alice, noThread.ID, UpdateIllustrationRequestPayload{Status: &requested, Feedback: "lazily link me"})
	if err != nil {
		t.Fatalf("request-changes without thread (ISI-8256): %v", err)
	}
	if noThreadOut.Status != appcontent.IllustrationRequested || len(noThreadOut.RevisionNotes) != 1 || noThreadOut.RevisionNotes[0].Note != "lazily link me" {
		t.Fatalf("threadless request-changes did not flip/append: status=%q notes=%+v", noThreadOut.Status, noThreadOut.RevisionNotes)
	}
	if noThreadOut.ThreadID == "" || noThreadOut.ThreadID == thread.ID {
		t.Fatalf("threadless request-changes did not lazily link a fresh thread: %+v", noThreadOut)
	}
	lazyMsg := lastThreadMessage(t, s, alice, doc.ID, noThreadOut.ThreadID)
	if lazyMsg.IsAgent || lazyMsg.AuthorSubject != "alice" || !strings.Contains(lazyMsg.Body, "lazily link me") {
		t.Fatalf("lazy thread feedback message wrong: %+v", lazyMsg)
	}
	// Round 2 reuses the SAME lazily linked thread (no duplicate threads).
	if _, err := s.UpdateIllustrationRequest(ctx, gd, noThread.ID, UpdateIllustrationRequestPayload{Status: &delivered, Deliverable: "d2"}); err != nil {
		if _, err := s.UpdateIllustrationRequest(ctx, admin("root"), noThread.ID, UpdateIllustrationRequestPayload{Status: &delivered}); err != nil {
			t.Fatalf("re-deliver threadless: %v", err)
		}
	}
	noThread2, err := s.UpdateIllustrationRequest(ctx, alice, noThread.ID, UpdateIllustrationRequestPayload{Status: &requested, Feedback: "round two"})
	if err != nil {
		t.Fatalf("threadless request-changes round 2: %v", err)
	}
	if len(noThread2.RevisionNotes) != 2 || noThread2.ThreadID != noThreadOut.ThreadID {
		t.Fatalf("round 2 did not reuse the lazily linked thread: notes=%+v thread=%q want %q", noThread2.RevisionNotes, noThread2.ThreadID, noThreadOut.ThreadID)
	}
}

// lastThreadMessage returns the most recent message in the named thread.
func lastThreadMessage(t *testing.T, s *Store, sess auth.Session, contentID, threadID string) appcontent.ReviewMessage {
	t.Helper()
	for _, th := range mustThreads(t, s, sess, contentID) {
		if th.ID == threadID {
			if len(th.Messages) == 0 {
				t.Fatalf("thread %s has no messages", threadID)
			}
			return th.Messages[len(th.Messages)-1]
		}
	}
	t.Fatalf("thread %s not found", threadID)
	return appcontent.ReviewMessage{}
}

// mustThreads lists a document's review threads or fails the test.
func mustThreads(t *testing.T, s *Store, sess auth.Session, contentID string) []appcontent.ReviewThread {
	t.Helper()
	threads, err := s.ListReviewThreads(context.Background(), sess, contentID)
	if err != nil {
		t.Fatalf("list threads: %v", err)
	}
	return threads
}

// TestGate_DeliverDesignAsset covers ISI-8207 Phase 1 BE: a delivered design
// persists a first-class asset reference (asset_url + mime + dims) on the
// request AND stores the image bytes as a blob served by URL — never inlined as
// base64. It also covers the back-compat (text-only) path, the data-URL
// envelope strip + mime inference, and the "asset only on delivery" guard.
func TestGate_DeliverDesignAsset(t *testing.T) {
	s, repo, _ := newTestGate()
	ctx := context.Background()
	alice := devrel("alice")
	doc := mustCreate(t, s, alice, "hero")
	gd := devrel(appcontent.DefaultAssigneeAgent)
	delivered := appcontent.IllustrationDelivered
	inProgress := appcontent.IllustrationInProgress

	// A 1x1 PNG — real bytes so http.DetectContentType and base64 round-trip.
	png := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
		0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
	}
	b64 := base64.StdEncoding.EncodeToString(png)

	// Happy path: a design request (no thread needed) delivers an asset.
	req, err := s.CreateIllustrationRequest(ctx, alice, doc.ID, CreateIllustrationRequestPayload{Brief: "hero diagram"})
	if err != nil {
		t.Fatalf("create request: %v", err)
	}

	// An asset on a non-delivery transition is rejected (mirrors the deliverable rule).
	if _, err := s.UpdateIllustrationRequest(ctx, gd, req.ID, UpdateIllustrationRequestPayload{
		Status: &inProgress, Asset: &AssetUpload{Mime: "image/png", Data: b64},
	}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("asset on non-delivery: want ErrBadRequest, got %v", err)
	}

	out, err := s.UpdateIllustrationRequest(ctx, gd, req.ID, UpdateIllustrationRequestPayload{
		Status: &delivered,
		Asset:  &AssetUpload{Mime: "image/png", Data: b64, Width: 1, Height: 1},
	})
	if err != nil {
		t.Fatalf("deliver asset: %v", err)
	}
	// The reference is persisted on the request — retrievable without a comment body.
	wantURL := AttachmentURL("asset-" + req.ID)
	if out.AssetURL != wantURL || out.AssetMime != "image/png" || out.AssetWidth != 1 || out.AssetHeight != 1 {
		t.Fatalf("asset ref not stamped: %+v", out)
	}
	if out.Status != appcontent.IllustrationDelivered {
		t.Fatalf("status: want delivered, got %q", out.Status)
	}
	// A re-read sees the same reference (not just the returned value).
	got, err := s.GetIllustrationRequest(ctx, alice, req.ID)
	if err != nil || got.AssetURL != wantURL {
		t.Fatalf("re-read asset ref: %v %+v", err, got)
	}

	// The bytes are a stored blob, served by URL — NOT base64 inlined anywhere.
	att, err := s.GetAttachment(ctx, alice, "asset-"+req.ID)
	if err != nil {
		t.Fatalf("get attachment: %v", err)
	}
	if string(att.Bytes) != string(png) || att.Mime != "image/png" || att.ContentID != doc.ID {
		t.Fatalf("blob wrong: mime=%q contentID=%q bytes=%d", att.Mime, att.ContentID, len(att.Bytes))
	}

	// §6.3: a stranger cannot fetch the blob of someone else's draft.
	if _, err := s.GetAttachment(ctx, devrel("mallory"), "asset-"+req.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger blob read: want ErrForbidden, got %v", err)
	}

	// data-URL envelope is stripped and the mime inferred when the payload omits it.
	req2, _ := s.CreateIllustrationRequest(ctx, alice, doc.ID, CreateIllustrationRequestPayload{Brief: "second"})
	out2, err := s.UpdateIllustrationRequest(ctx, gd, req2.ID, UpdateIllustrationRequestPayload{
		Status: &delivered,
		Asset:  &AssetUpload{Data: "data:image/png;base64," + b64},
	})
	if err != nil {
		t.Fatalf("deliver data-url asset: %v", err)
	}
	if out2.AssetMime != "image/png" {
		t.Fatalf("data-url mime adopt: want image/png, got %q", out2.AssetMime)
	}

	// Back-compat: a text-only delivery still works and stamps NO asset.
	thread, _ := s.CreateReview(ctx, alice, doc.ID, CreateReviewRequest{Subject: "s", Body: "b"})
	req3, _ := s.CreateIllustrationRequest(ctx, alice, doc.ID, CreateIllustrationRequestPayload{Brief: "text", ThreadID: thread.ID})
	out3, err := s.UpdateIllustrationRequest(ctx, gd, req3.ID, UpdateIllustrationRequestPayload{Status: &delivered, Deliverable: "words only"})
	if err != nil {
		t.Fatalf("text-only deliver: %v", err)
	}
	if out3.AssetURL != "" || out3.AssetMime != "" {
		t.Fatalf("text-only delivery should carry no asset: %+v", out3)
	}
	if _, ok := repo.attachments["asset-"+req3.ID]; ok {
		t.Fatal("text-only delivery wrote a blob")
	}

	// A delivery whose asset decodes to nothing is a bad request.
	req4, _ := s.CreateIllustrationRequest(ctx, alice, doc.ID, CreateIllustrationRequestPayload{Brief: "empty"})
	if _, err := s.UpdateIllustrationRequest(ctx, gd, req4.ID, UpdateIllustrationRequestPayload{
		Status: &delivered, Asset: &AssetUpload{Mime: "image/png", Data: ""},
	}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("empty asset: want ErrBadRequest, got %v", err)
	}
}

func TestGate_BadRequests(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	mine := mustCreate(t, s, devrel("alice"), "A1")

	if _, err := s.CreateIllustrationRequest(ctx, devrel("alice"), mine.ID, CreateIllustrationRequestPayload{}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("empty brief: want ErrBadRequest, got %v", err)
	}
	if _, err := s.CreateIllustrationRequest(ctx, devrel("alice"), mine.ID, CreateIllustrationRequestPayload{Brief: "x", Anchor: &appcontent.Anchor{Start: 5, End: 1}}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("inverted anchor: want ErrBadRequest, got %v", err)
	}
	if _, err := s.CreateReview(ctx, devrel("alice"), mine.ID, CreateReviewRequest{Body: "no subject"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("thread without subject: want ErrBadRequest, got %v", err)
	}
	if _, err := s.CreateContent(ctx, admin("root"), CreateContentRequest{Title: fmt.Sprintf("%d", 1)}); err != nil {
		t.Fatalf("admin create: %v", err)
	}
}

// TestWaiveFinding covers the C4 interactive waive route (ISI-7972): §6.3 gate,
// index/rule guards, WaivedBy attribution, idempotency, and that a waived
// finding clears the shared publish gate (app/content.UnresolvedFindings).
func TestWaiveFinding(t *testing.T) {
	s, repo, _ := newTestGate()
	ctx := context.Background()

	c := mustCreate(t, s, devrel("alice"), "Doc")
	// Seed two blocking scrub findings directly on the stored row (C2 populates
	// these via Backfill in production; the interactive route only waives). Both
	// are block-severity so each gates publish until waived — warn-severity
	// findings are advisory and never block (ISI-8053; that policy is pinned in
	// app/content.TestScrubGate), so they would not exercise the gate here.
	seeded := repo.contents[c.ID]
	seeded.ScrubFindings = []appcontent.ScrubFinding{
		{Rule: "aws-access-key", Severity: "block", Message: "key in body"},
		{Rule: "email-pii", Severity: "block", Message: "address in body"},
	}
	repo.contents[c.ID] = seeded

	// A non-owner DevRel cannot waive (§6.3).
	if _, err := s.WaiveFinding(ctx, devrel("mallory"), c.ID, WaiveFindingRequest{Index: 0, Rule: "aws-access-key"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-owner waive: want ErrForbidden, got %v", err)
	}
	// Rule guard rejects a stale index→rule mismatch.
	if _, err := s.WaiveFinding(ctx, devrel("alice"), c.ID, WaiveFindingRequest{Index: 0, Rule: "email-pii"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("rule mismatch: want ErrBadRequest, got %v", err)
	}
	// Out-of-range index rejected.
	if _, err := s.WaiveFinding(ctx, devrel("alice"), c.ID, WaiveFindingRequest{Index: 9}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("index out of range: want ErrBadRequest, got %v", err)
	}

	// Owner waives finding 0; still one unresolved (finding 1) so the gate holds.
	out, err := s.WaiveFinding(ctx, devrel("alice"), c.ID, WaiveFindingRequest{Index: 0, Rule: "aws-access-key"})
	if err != nil {
		t.Fatalf("waive 0: %v", err)
	}
	if !out.ScrubFindings[0].Waived || out.ScrubFindings[0].WaivedBy != "alice" {
		t.Fatalf("finding 0 not attributed to alice: %+v", out.ScrubFindings[0])
	}
	if n := len(appcontent.UnresolvedFindings(out.ScrubFindings)); n != 1 {
		t.Fatalf("after one waive: want 1 unresolved, got %d", n)
	}

	// Idempotent re-waive keeps the first waiver even if a different user retries.
	if out, err = s.WaiveFinding(ctx, admin("root"), c.ID, WaiveFindingRequest{Index: 0, Rule: "aws-access-key"}); err != nil {
		t.Fatalf("re-waive: %v", err)
	}
	if out.ScrubFindings[0].WaivedBy != "alice" {
		t.Fatalf("idempotent waive changed attribution: %+v", out.ScrubFindings[0])
	}

	// Admin waives the last finding; the gate is now clear.
	out, err = s.WaiveFinding(ctx, admin("root"), c.ID, WaiveFindingRequest{Index: 1, Rule: "email-pii"})
	if err != nil {
		t.Fatalf("waive 1: %v", err)
	}
	if n := len(appcontent.UnresolvedFindings(out.ScrubFindings)); n != 0 {
		t.Fatalf("after waiving all: want 0 unresolved, got %d", n)
	}
}

// TestWaiveFindingConcurrentRescrub proves the ISI-8005 fix: a C2 Backfill
// re-scrub that rewrites scrub_findings between the waive's read and its write
// is detected (CAS on updated_at → ErrConflict) and the retry re-applies the
// waive against the FRESH slice, so a newly-found block is preserved rather than
// clobbered by the waive's stale snapshot.
func TestWaiveFindingConcurrentRescrub(t *testing.T) {
	s, repo, _ := newTestGate()
	ctx := context.Background()

	c := mustCreate(t, s, devrel("alice"), "Doc")
	base := repo.contents[c.ID]
	base.UpdatedAt = time.Unix(1000, 0)
	base.ScrubFindings = []appcontent.ScrubFinding{
		{Rule: "aws-access-key", Severity: "block", Message: "key in body"},
	}
	repo.contents[c.ID] = base

	// Simulate a C2 re-scrub committing once — after the waive has read the row
	// but before it writes — appending a newly-found block and bumping updated_at.
	fired := false
	repo.beforeUpdate = func(id string) {
		if fired {
			return
		}
		fired = true
		cur := repo.contents[id]
		cur.ScrubFindings = append(append([]appcontent.ScrubFinding(nil), cur.ScrubFindings...),
			appcontent.ScrubFinding{Rule: "gcp-service-account", Severity: "block", Message: "new leak"})
		cur.UpdatedAt = cur.UpdatedAt.Add(time.Second)
		repo.contents[id] = cur
	}

	out, err := s.WaiveFinding(ctx, devrel("alice"), c.ID, WaiveFindingRequest{Index: 0, Rule: "aws-access-key"})
	if err != nil {
		t.Fatalf("waive under concurrent re-scrub: %v", err)
	}
	if !fired {
		t.Fatal("test bug: concurrent re-scrub hook never fired")
	}
	if len(out.ScrubFindings) != 2 {
		t.Fatalf("re-scrub finding clobbered: want 2 findings, got %d (%+v)", len(out.ScrubFindings), out.ScrubFindings)
	}
	if !out.ScrubFindings[0].Waived || out.ScrubFindings[0].WaivedBy != "alice" {
		t.Fatalf("finding 0 not waived by alice: %+v", out.ScrubFindings[0])
	}
	if out.ScrubFindings[1].Rule != "gcp-service-account" || out.ScrubFindings[1].Waived {
		t.Fatalf("newly-found finding dropped or wrongly waived: %+v", out.ScrubFindings[1])
	}
}

var errRepo = errors.New("repo down")

// TestGate_RepoFailures walks every gate operation against a failing repo:
// each must surface the persistence error (never a silent success).
func TestGate_RepoFailures(t *testing.T) {
	s, repo, _ := newTestGate()
	ctx := context.Background()
	doc := mustCreate(t, s, devrel("alice"), "A1")
	thread, err := s.CreateReview(ctx, devrel("alice"), doc.ID, CreateReviewRequest{Subject: "s", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	req, err := s.CreateIllustrationRequest(ctx, devrel("alice"), doc.ID, CreateIllustrationRequestPayload{Brief: "b"})
	if err != nil {
		t.Fatal(err)
	}
	repo.fail = true

	ops := []struct {
		name string
		call func() error
	}{
		{"create content", func() error {
			_, err := s.CreateContent(ctx, devrel("alice"), CreateContentRequest{Title: "x"})
			return err
		}},
		{"get content", func() error { _, err := s.GetContent(ctx, devrel("alice"), doc.ID); return err }},
		{"list contents", func() error { _, err := s.ListContents(ctx, devrel("alice")); return err }},
		{"update content", func() error {
			_, err := s.UpdateContent(ctx, devrel("alice"), doc.ID, UpdateContentRequest{})
			return err
		}},
		{"delete content", func() error { return s.DeleteContent(ctx, devrel("alice"), doc.ID) }},
		{"list comments", func() error { _, err := s.ListComments(ctx, devrel("alice"), doc.ID); return err }},
		{"create comment", func() error {
			_, err := s.CreateComment(ctx, devrel("alice"), doc.ID, CreateCommentRequest{Body: "x"})
			return err
		}},
		{"list threads", func() error { _, err := s.ListReviewThreads(ctx, devrel("alice"), doc.ID); return err }},
		{"create thread", func() error {
			_, err := s.CreateReview(ctx, devrel("alice"), doc.ID, CreateReviewRequest{Subject: "s", Body: "b"})
			return err
		}},
		{"reply thread", func() error {
			_, err := s.CreateReview(ctx, devrel("alice"), doc.ID, CreateReviewRequest{ThreadID: thread.ID, Body: "r"})
			return err
		}},
		{"resolve thread", func() error { _, err := s.ResolveReviewThread(ctx, devrel("alice"), doc.ID, thread.ID); return err }},
		{"create illustration", func() error {
			_, err := s.CreateIllustrationRequest(ctx, devrel("alice"), doc.ID, CreateIllustrationRequestPayload{Brief: "b"})
			return err
		}},
		{"list illustrations", func() error { _, err := s.ListIllustrationRequests(ctx, devrel("alice"), "", ""); return err }},
		{"get illustration", func() error { _, err := s.GetIllustrationRequest(ctx, devrel("alice"), req.ID); return err }},
		{"update illustration", func() error {
			inProgress := appcontent.IllustrationInProgress
			_, err := s.UpdateIllustrationRequest(ctx, devrel(appcontent.DefaultAssigneeAgent), req.ID, UpdateIllustrationRequestPayload{Status: &inProgress})
			return err
		}},
	}
	for _, op := range ops {
		if err := op.call(); err == nil {
			t.Fatalf("%s: silently succeeded against a failing repo", op.name)
		}
	}
}

// TestGate_MissingParent covers the not-found passthroughs for child entities.
func TestGate_MissingParent(t *testing.T) {
	s, _, _ := newTestGate()
	ctx := context.Background()
	if _, err := s.ListComments(ctx, devrel("alice"), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("comments on missing content: %v", err)
	}
	if _, err := s.CreateComment(ctx, devrel("alice"), "missing", CreateCommentRequest{Body: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("comment on missing content: %v", err)
	}
	if _, err := s.ListReviewThreads(ctx, devrel("alice"), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("threads on missing content: %v", err)
	}
	if _, err := s.CreateReview(ctx, devrel("alice"), "missing", CreateReviewRequest{Subject: "s", Body: "b"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("thread on missing content: %v", err)
	}
	if _, err := s.CreateIllustrationRequest(ctx, devrel("alice"), "missing", CreateIllustrationRequestPayload{Brief: "b"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("illustration on missing content: %v", err)
	}
	if _, err := s.GetIllustrationRequest(ctx, devrel("alice"), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing illustration: %v", err)
	}
	if _, err := s.UpdateContent(ctx, devrel("alice"), "missing", UpdateContentRequest{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing content: %v", err)
	}
	if err := s.DeleteContent(ctx, devrel("alice"), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing content: %v", err)
	}
	if _, err := s.UpdateIllustrationRequest(ctx, devrel("alice"), "missing", UpdateIllustrationRequestPayload{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing illustration: %v", err)
	}
	if _, err := s.ResolveReviewThread(ctx, devrel("alice"), "c", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("resolve missing thread: %v", err)
	}
}

// ISI-8280: persisted review verdicts. Validates the closed verdict set, that
// resubmitting collapses to the latest verdict per reviewer while distinct
// reviewers each keep a row, forbids non-owners, and audits the write.
func TestGate_ReviewVerdicts(t *testing.T) {
	s, _, aud := newTestGate()
	ctx := context.Background()
	c := mustCreate(t, s, devrel("alice"), "Doc")

	// Unknown verdict is rejected before any row is written.
	if _, err := s.SubmitReviewVerdict(ctx, devrel("alice"), c.ID, SubmitReviewVerdictRequest{Verdict: "lgtm"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("unknown verdict: want ErrBadRequest, got %v", err)
	}

	// Alice approves, then changes her mind — latest wins, one row for her.
	if _, err := s.SubmitReviewVerdict(ctx, devrel("alice"), c.ID, SubmitReviewVerdictRequest{Verdict: "approved", Note: "ship it"}); err != nil {
		t.Fatalf("submit approved: %v", err)
	}
	time.Sleep(time.Millisecond) // distinct created_at so "latest" is well-defined
	out, err := s.SubmitReviewVerdict(ctx, devrel("alice"), c.ID, SubmitReviewVerdictRequest{Verdict: "changes-requested", Note: "one nit"})
	if err != nil {
		t.Fatalf("submit changes: %v", err)
	}
	if len(out) != 1 || out[0].Verdict != "changes-requested" || out[0].ReviewerSubject != "alice" {
		t.Fatalf("latest-per-reviewer collapse failed: %+v", out)
	}
	if aud.find(verbCreate, kindVerdict, out[0].ID, audit.DecisionAllow) == nil {
		t.Fatal("verdict write not audited")
	}

	// A non-owner may not submit a verdict (§6.3).
	if _, err := s.SubmitReviewVerdict(ctx, devrel("bob"), c.ID, SubmitReviewVerdictRequest{Verdict: "approved"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-owner verdict: want ErrForbidden, got %v", err)
	}

	// Admin is a distinct reviewer: two rows, newest-first.
	list, err := s.SubmitReviewVerdict(ctx, admin("carol"), c.ID, SubmitReviewVerdictRequest{Verdict: "approved"})
	if err != nil {
		t.Fatalf("admin submit: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("want 2 reviewers, got %d: %+v", len(list), list)
	}
	if list[0].ReviewerSubject != "carol" {
		t.Fatalf("newest-first ordering broken: %+v", list)
	}

	got, err := s.ListReviewVerdicts(ctx, devrel("alice"), c.ID)
	if err != nil || len(got) != 2 {
		t.Fatalf("list verdicts: %v / %+v", err, got)
	}
}

// TestGate_ActiveRunsSummaryScoping proves the Phase-2 WS0 aggregate (ISI-8310)
// applies the same §6.3 content-owner tenancy as ListContents: an Admin sees the
// tenant-wide total; a DevRel sees only runs on their own drafts. Both calls are
// audited.
func TestGate_ActiveRunsSummaryScoping(t *testing.T) {
	gate, repo, aud := newTestGate()
	ctx := context.Background()
	repo.contents["ca"] = appcontent.Content{ID: "ca", OwnerSubject: "alice", Title: "Alice Doc"}
	repo.contents["cb"] = appcontent.Content{ID: "cb", OwnerSubject: "bob", Title: "Bob Doc"}
	repo.requests["a1"] = appcontent.IllustrationRequest{ID: "a1", ContentID: "ca", OwnerSubject: "alice", Status: appcontent.IllustrationRequested}
	repo.requests["a2"] = appcontent.IllustrationRequest{ID: "a2", ContentID: "ca", OwnerSubject: "alice", Status: appcontent.IllustrationInProgress}
	repo.requests["b1"] = appcontent.IllustrationRequest{ID: "b1", ContentID: "cb", OwnerSubject: "bob", Status: appcontent.IllustrationInProgress}
	repo.requests["b2"] = appcontent.IllustrationRequest{ID: "b2", ContentID: "cb", OwnerSubject: "bob", Status: appcontent.IllustrationDelivered} // settled

	// Admin: tenant-wide (3 active across both docs).
	all, err := gate.ActiveRunsSummary(ctx, admin("root"))
	if err != nil || all.Total != 3 || len(all.Docs) != 2 {
		t.Fatalf("admin summary = %+v (err %v), want total 3 over 2 docs", all, err)
	}

	// DevRel bob: only cb's single active run (the delivered one excluded).
	bob, err := gate.ActiveRunsSummary(ctx, devrel("bob"))
	if err != nil || bob.Total != 1 || len(bob.Docs) != 1 || bob.Docs[0].ContentID != "cb" {
		t.Fatalf("bob summary = %+v (err %v), want only cb's 1 active run", bob, err)
	}

	if aud.find(verbList, kindActiveRuns, "", audit.DecisionAllow) == nil {
		t.Fatalf("expected a successful %s %s audit entry", verbList, kindActiveRuns)
	}
}
