package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/booth/auth"
	"github.com/ContentRemixer/Contentremixer/booth/internal/audit"
	"github.com/ContentRemixer/Contentremixer/booth/internal/content"
	"github.com/ContentRemixer/Contentremixer/booth/internal/store"
)

// memRepo is a minimal in-memory content.Repository so the HTTP layer can be
// tested without Postgres; the SQL half is covered by app/content tests.
type memRepo struct {
	fail bool // ListContents errors when set (drives the 500 path)

	contents    map[string]appcontent.Content
	comments    map[string]appcontent.Comment
	threads     map[string]appcontent.ReviewThread
	messages    map[string][]appcontent.ReviewMessage
	verdicts    map[string][]appcontent.ReviewVerdict // ISI-8280
	requests    map[string]appcontent.IllustrationRequest
	revisions   map[string][]appcontent.Revision // ISI-8179 S1
	runs        []appcontent.RunRecord
	attachments map[string]appcontent.Attachment // ISI-8207
}

var errBoom = errors.New("boom")

func newMemRepo() *memRepo {
	return &memRepo{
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

func (f *memRepo) addRevision(contentID, body, author, role, summary string) {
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

func (f *memRepo) InsertContent(_ context.Context, c appcontent.Content) error {
	f.contents[c.ID] = c
	f.addRevision(c.ID, c.BodyMD, c.OwnerSubject, "", "baseline")
	return nil
}

func (f *memRepo) GetContent(_ context.Context, id string) (appcontent.Content, error) {
	c, ok := f.contents[id]
	if !ok {
		return appcontent.Content{}, appcontent.ErrNotFound
	}
	return c, nil
}

func (f *memRepo) ListContents(_ context.Context, ownerFilter string) ([]appcontent.Content, error) {
	if f.fail {
		return nil, errBoom
	}
	var out []appcontent.Content
	for _, c := range f.contents {
		if ownerFilter == "" || c.OwnerSubject == ownerFilter {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *memRepo) ListRuns(_ context.Context, ownerFilter string) ([]appcontent.RunRecord, error) {
	if f.fail {
		return nil, errBoom
	}
	var out []appcontent.RunRecord
	for _, r := range f.runs {
		if ownerFilter == "" || r.OwnerSubject == ownerFilter {
			out = append(out, r)
		}
	}
	return out, nil
}

// ActiveRunsSummary mirrors the real SQL (ISI-8310): in-flight requests joined to
// their content, scoped by content owner, split by phase.
func (f *memRepo) ActiveRunsSummary(_ context.Context, ownerFilter string) (appcontent.ActiveRunsSummary, error) {
	if f.fail {
		return appcontent.ActiveRunsSummary{}, errBoom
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

func (f *memRepo) UpdateContent(_ context.Context, id string, patch appcontent.ContentPatch) (appcontent.Content, error) {
	c, ok := f.contents[id]
	if !ok {
		return appcontent.Content{}, appcontent.ErrNotFound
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

func (f *memRepo) ListRevisions(_ context.Context, contentID string) ([]appcontent.Revision, error) {
	if f.fail {
		return nil, errBoom
	}
	hist := f.revisions[contentID]
	out := make([]appcontent.Revision, 0, len(hist))
	for i := len(hist) - 1; i >= 0; i-- {
		r := hist[i]
		r.BodyMD = ""
		out = append(out, r)
	}
	return out, nil
}

func (f *memRepo) GetRevision(_ context.Context, contentID string, revisionNo int) (appcontent.Revision, error) {
	if f.fail {
		return appcontent.Revision{}, errBoom
	}
	for _, r := range f.revisions[contentID] {
		if r.RevisionNo == revisionNo {
			return r, nil
		}
	}
	return appcontent.Revision{}, appcontent.ErrNotFound
}

func (f *memRepo) DeleteContent(_ context.Context, id string) error {
	delete(f.contents, id)
	return nil
}

func (f *memRepo) InsertComment(_ context.Context, c appcontent.Comment) error {
	f.comments[c.ID] = c
	return nil
}

func (f *memRepo) ListComments(_ context.Context, contentID string) ([]appcontent.Comment, error) {
	var out []appcontent.Comment
	for _, c := range f.comments {
		if c.ContentID == contentID {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *memRepo) SetCommentResolved(_ context.Context, id, contentID string, resolved bool) (appcontent.Comment, error) {
	c, ok := f.comments[id]
	if !ok || c.ContentID != contentID {
		return appcontent.Comment{}, content.ErrNotFound
	}
	c.Resolved = resolved
	f.comments[id] = c
	return c, nil
}

func (f *memRepo) SetCommentAssignee(_ context.Context, id, contentID string, a *appcontent.Assignee) (appcontent.Comment, error) {
	c, ok := f.comments[id]
	if !ok || c.ContentID != contentID {
		return appcontent.Comment{}, content.ErrNotFound
	}
	c.Assignee = a
	f.comments[id] = c
	return c, nil
}

func (f *memRepo) InsertThread(_ context.Context, t appcontent.ReviewThread, first appcontent.ReviewMessage) error {
	f.threads[t.ID] = t
	f.messages[t.ID] = append(f.messages[t.ID], first)
	return nil
}

func (f *memRepo) GetThread(_ context.Context, id string) (appcontent.ReviewThread, error) {
	t, ok := f.threads[id]
	if !ok {
		return appcontent.ReviewThread{}, appcontent.ErrNotFound
	}
	t.Messages = f.messages[id]
	return t, nil
}

func (f *memRepo) ListThreads(_ context.Context, contentID string) ([]appcontent.ReviewThread, error) {
	var out []appcontent.ReviewThread
	for _, t := range f.threads {
		if t.ContentID == contentID {
			t.Messages = f.messages[t.ID]
			out = append(out, t)
		}
	}
	return out, nil
}

func (f *memRepo) InsertMessage(_ context.Context, m appcontent.ReviewMessage) error {
	f.messages[m.ThreadID] = append(f.messages[m.ThreadID], m)
	return nil
}

func (f *memRepo) SetThreadStatus(_ context.Context, id string, status appcontent.ThreadStatus) error {
	t, ok := f.threads[id]
	if !ok {
		return appcontent.ErrNotFound
	}
	t.Status = status
	f.threads[id] = t
	return nil
}

func (f *memRepo) InsertReviewVerdict(_ context.Context, v appcontent.ReviewVerdict) error {
	if v.CreatedAt.IsZero() { // mirror the SQL now() default
		v.CreatedAt = time.Now()
	}
	f.verdicts[v.ContentID] = append(f.verdicts[v.ContentID], v)
	return nil
}

func (f *memRepo) ListReviewVerdicts(_ context.Context, contentID string) ([]appcontent.ReviewVerdict, error) {
	if f.fail {
		return nil, errBoom
	}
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

func (f *memRepo) InsertIllustrationRequest(_ context.Context, r appcontent.IllustrationRequest) error {
	f.requests[r.ID] = r
	return nil
}

func (f *memRepo) GetIllustrationRequest(_ context.Context, id string) (appcontent.IllustrationRequest, error) {
	r, ok := f.requests[id]
	if !ok {
		return appcontent.IllustrationRequest{}, appcontent.ErrNotFound
	}
	return r, nil
}

func (f *memRepo) ListIllustrationRequests(_ context.Context, flt appcontent.RequestFilter) ([]appcontent.IllustrationRequest, error) {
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

func (f *memRepo) UpdateIllustrationRequest(_ context.Context, id string, status *appcontent.IllustrationStatus, assignedAgent *string) (appcontent.IllustrationRequest, error) {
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

func (f *memRepo) RequestChanges(_ context.Context, id string, note appcontent.RevisionNote) (bool, error) {
	r, ok := f.requests[id]
	if !ok {
		return false, appcontent.ErrNotFound
	}
	if r.Status != appcontent.IllustrationDelivered {
		return false, nil
	}
	r.RevisionNotes = append(r.RevisionNotes, note)
	r.Status = appcontent.IllustrationRequested
	f.requests[id] = r
	return true, nil
}

func (f *memRepo) RequeueByComment(_ context.Context, commentID string, note appcontent.RevisionNote) (bool, error) {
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

func (f *memRepo) SetIllustrationRequestThread(_ context.Context, id, threadID string) error {
	r, ok := f.requests[id]
	if !ok {
		return appcontent.ErrNotFound
	}
	r.ThreadID = threadID
	f.requests[id] = r
	return nil
}

func (f *memRepo) SetRequestAsset(_ context.Context, id string, a appcontent.AssetRef) error {
	r, ok := f.requests[id]
	if !ok {
		return appcontent.ErrNotFound
	}
	r.AssetURL, r.AssetMime, r.AssetWidth, r.AssetHeight = a.URL, a.Mime, a.Width, a.Height
	f.requests[id] = r
	return nil
}

func (f *memRepo) InsertAttachment(_ context.Context, a appcontent.Attachment) error {
	if f.attachments == nil {
		f.attachments = map[string]appcontent.Attachment{}
	}
	f.attachments[a.ID] = a
	return nil
}

func (f *memRepo) GetAttachment(_ context.Context, id string) (appcontent.Attachment, error) {
	a, ok := f.attachments[id]
	if !ok {
		return appcontent.Attachment{}, appcontent.ErrNotFound
	}
	return a, nil
}

var _ content.Repository = (*memRepo)(nil)

// memRepoForTest captures the last memRepo built for tests that inject
// failures.
var memRepoForTest *memRepo

// newContentTestServer wires a Server whose content routes are backed by the
// §6.3 gate over an in-memory repo.
func newContentTestServer(t *testing.T) (http.Handler, *auth.TokenCodec, *content.Store) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := appv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	st := store.New(c, ns, audit.NewSlogLogger(nil))

	adminHash, err := auth.HashPassword("admin-pw")
	if err != nil {
		t.Fatal(err)
	}
	prov, err := auth.Bootstrap(auth.Config{
		SessionKey:    testKey,
		SessionTTL:    time.Hour,
		AdminUsername: "admin",
		AdminHash:     adminHash,
		SecureCookie:  false,
	})
	if err != nil {
		t.Fatal(err)
	}
	repo := newMemRepo()
	memRepoForTest = repo
	cs := content.New(repo, audit.NewSlogLogger(nil))
	return New(prov, st, nil, cs, nil, nil, nil, nil).Handler(), prov.Codec, cs
}

// TestContentRoutes_Unauthenticated covers the middleware wrap: no session, no
// content access.
func TestContentRoutes_Unauthenticated(t *testing.T) {
	h, _, _ := newContentTestServer(t)
	for _, method := range []string{"GET", "POST"} {
		rec := do(t, h, method, "/v1/content", "", "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s /v1/content without session: want 401, got %d", method, rec.Code)
		}
	}
	rec := do(t, h, "GET", "/v1/illustration-requests", "", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET illustration-requests without session: want 401, got %d", rec.Code)
	}
}

// TestContentRoutes_Lifecycle walks the whole B3 collaboration flow over HTTP:
// create a document, comment on an anchor, open a review thread, request an
// illustration (default-assigning the Graphic Designer), work the agent queue
// through delivery, and accept it as the owner.
func TestContentRoutes_Lifecycle(t *testing.T) {
	h, codec, _ := newContentTestServer(t)
	alice := tokenFor(t, codec, "alice", auth.RoleDevRel)
	agent := tokenFor(t, codec, appcontent.DefaultAssigneeAgent, auth.RoleDevRel)

	rec := do(t, h, "POST", "/v1/content", alice, `{"title":"K8s show notes","bodyMd":"# intro"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create content: %d %s", rec.Code, rec.Body.String())
	}
	var doc appcontent.Content
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode content: %v", err)
	}
	if doc.OwnerSubject != "alice" || doc.Status != appcontent.ContentDraft {
		t.Fatalf("content wrong: %+v", doc)
	}

	rec = do(t, h, "GET", "/v1/content", alice, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), doc.ID) {
		t.Fatalf("list content: %d %s", rec.Code, rec.Body.String())
	}

	rec = do(t, h, "GET", "/v1/content/"+doc.ID, alice, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get content: %d", rec.Code)
	}
	rec = do(t, h, "PUT", "/v1/content/"+doc.ID, alice, `{"status":"in_review"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update content: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, "PUT", "/v1/content/"+doc.ID, alice, `{"status":"bogus"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bogus status: want 400, got %d", rec.Code)
	}
	rec = do(t, h, "GET", "/v1/content/missing", alice, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing content: want 404, got %d", rec.Code)
	}

	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/comments", alice, `{"body":"tighten","anchor":{"start":0,"end":6,"quote":"# intro"}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create comment: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, "GET", "/v1/content/"+doc.ID+"/comments", alice, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "tighten") {
		t.Fatalf("list comments: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/comments", alice, `{"body":"","anchor":{"start":0,"end":1}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty comment: want 400, got %d", rec.Code)
	}
	// Resolve a single comment (ISI-7821 P4): default body resolves, explicit
	// false reopens, and the new state round-trips through the list.
	var mkComment appcontent.Comment
	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/comments", alice, `{"body":"resolve me","anchor":{"start":0,"end":1}}`)
	if err := json.Unmarshal(rec.Body.Bytes(), &mkComment); err != nil {
		t.Fatal(err)
	}
	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/comments/"+mkComment.ID+"/resolve", alice, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"resolved":true`) {
		t.Fatalf("resolve comment: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/comments/"+mkComment.ID+"/resolve", alice, `{"resolved":false}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"resolved":false`) {
		t.Fatalf("reopen comment: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/comments/missing/resolve", alice, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("resolve missing comment: want 404, got %d", rec.Code)
	}

	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/reviews", alice, `{"subject":"structure","body":"reorder"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create review: %d %s", rec.Code, rec.Body.String())
	}
	var thread appcontent.ReviewThread
	if err := json.Unmarshal(rec.Body.Bytes(), &thread); err != nil {
		t.Fatal(err)
	}
	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/reviews", alice, `{"threadId":"`+thread.ID+`","body":"done"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("reply review: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/reviews/"+thread.ID+"/resolve", alice, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve review: %d %s", rec.Code, rec.Body.String())
	}

	rec = do(t, h, "POST", "/v1/illustration-requests", alice, `{"contentId":"`+doc.ID+`","brief":"hero diagram","anchor":{"start":0,"end":6}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create illustration: %d %s", rec.Code, rec.Body.String())
	}
	var req appcontent.IllustrationRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &req); err != nil {
		t.Fatal(err)
	}
	if req.AssignedAgent != appcontent.DefaultAssigneeAgent {
		t.Fatalf("assignee not defaulted: %+v", req)
	}

	rec = do(t, h, "GET", "/v1/illustration-requests?assignee="+url.QueryEscape(appcontent.DefaultAssigneeAgent), agent, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), req.ID) {
		t.Fatalf("agent queue: %d %s", rec.Code, rec.Body.String())
	}
	bob := tokenFor(t, codec, "bob", auth.RoleDevRel)
	rec = do(t, h, "GET", "/v1/illustration-requests", bob, "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), req.ID) {
		t.Fatalf("stranger queue leak: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, "GET", "/v1/illustration-requests?status=bogus", alice, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bogus status filter: want 400, got %d", rec.Code)
	}

	rec = do(t, h, "PATCH", "/v1/illustration-requests/"+req.ID, agent, `{"status":"in_progress"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("agent start: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, "PATCH", "/v1/illustration-requests/"+req.ID, agent, `{"status":"delivered"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("agent deliver: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, "PATCH", "/v1/illustration-requests/"+req.ID, bob, `{"status":"accepted"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("stranger transition: want 403, got %d", rec.Code)
	}
	rec = do(t, h, "PATCH", "/v1/illustration-requests/"+req.ID, alice, `{"status":"accepted"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner accept: %d %s", rec.Code, rec.Body.String())
	}
}

// TestContentRoutes_RepliesAndAssign covers the ISI-8261 WS1 routes over HTTP:
// a reply created via parentId nests under its root in the list-with-replies
// view, the owner can assign/unassign a thread, and a stranger is refused.
func TestContentRoutes_RepliesAndAssign(t *testing.T) {
	h, codec, _ := newContentTestServer(t)
	alice := tokenFor(t, codec, "alice", auth.RoleDevRel)
	bob := tokenFor(t, codec, "bob", auth.RoleDevRel)

	rec := do(t, h, "POST", "/v1/content", alice, `{"title":"notes","bodyMd":"# intro"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create content: %d %s", rec.Code, rec.Body.String())
	}
	var doc appcontent.Content
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}

	// Root comment, then a reply to it via parentId.
	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/comments", alice, `{"body":"tighten","anchor":{"start":0,"end":6}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("root comment: %d %s", rec.Code, rec.Body.String())
	}
	var root appcontent.Comment
	if err := json.Unmarshal(rec.Body.Bytes(), &root); err != nil {
		t.Fatal(err)
	}
	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/comments", alice, `{"body":"agreed","parentId":"`+root.ID+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("reply: %d %s", rec.Code, rec.Body.String())
	}

	// list-with-replies nests the reply under its root.
	rec = do(t, h, "GET", "/v1/content/"+doc.ID+"/comments", alice, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	var threads []appcontent.Comment
	if err := json.Unmarshal(rec.Body.Bytes(), &threads); err != nil {
		t.Fatal(err)
	}
	if len(threads) != 1 || len(threads[0].Replies) != 1 || threads[0].Replies[0].Body != "agreed" {
		t.Fatalf("replies not nested: %+v", threads)
	}

	// Owner assigns the thread to an agent; it round-trips.
	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/comments/"+root.ID+"/assign", alice,
		`{"assignee":{"kind":"agent","ref":"content-writer","label":"Content Writer"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("assign: %d %s", rec.Code, rec.Body.String())
	}
	var assigned appcontent.Comment
	if err := json.Unmarshal(rec.Body.Bytes(), &assigned); err != nil {
		t.Fatal(err)
	}
	if assigned.Assignee == nil || assigned.Assignee.Ref != "content-writer" {
		t.Fatalf("assignee not set: %+v", assigned.Assignee)
	}

	// A stranger (not §6.3-admitted to the doc) is refused.
	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/comments/"+root.ID+"/assign", bob,
		`{"assignee":{"kind":"agent","ref":"content-writer","label":"Content Writer"}}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("stranger assign: want 403, got %d %s", rec.Code, rec.Body.String())
	}

	// Unassign (null assignee) clears it.
	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/comments/"+root.ID+"/assign", alice, `{"assignee":null}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("unassign: %d %s", rec.Code, rec.Body.String())
	}
	var cleared appcontent.Comment
	if err := json.Unmarshal(rec.Body.Bytes(), &cleared); err != nil {
		t.Fatal(err)
	}
	if cleared.Assignee != nil {
		t.Fatalf("assignee not cleared: %+v", cleared.Assignee)
	}
}

// TestContentRoutes_AttachmentServing covers ISI-8207 Phase 1 BE over HTTP: a
// design delivered with an asset payload stamps the request with a served
// asset_url, and GET /v1/attachments/{id} streams the raw bytes with the stored
// content type (never base64) — §6.3-gated on the owning draft.
func TestContentRoutes_AttachmentServing(t *testing.T) {
	h, codec, _ := newContentTestServer(t)
	alice := tokenFor(t, codec, "alice", auth.RoleDevRel)
	gd := tokenFor(t, codec, appcontent.DefaultAssigneeAgent, auth.RoleDevRel)
	bob := tokenFor(t, codec, "bob", auth.RoleDevRel)

	rec := do(t, h, "POST", "/v1/content", alice, `{"title":"post","bodyMd":"# body"}`)
	var doc appcontent.Content
	_ = json.Unmarshal(rec.Body.Bytes(), &doc)

	rec = do(t, h, "POST", "/v1/illustration-requests", alice, `{"contentId":"`+doc.ID+`","brief":"hero"}`)
	var req appcontent.IllustrationRequest
	_ = json.Unmarshal(rec.Body.Bytes(), &req)

	png := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	b64 := base64.StdEncoding.EncodeToString(png)
	rec = do(t, h, "PATCH", "/v1/illustration-requests/"+req.ID, gd,
		`{"status":"delivered","asset":{"mime":"image/png","data":"`+b64+`","width":2,"height":3}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("deliver asset: %d %s", rec.Code, rec.Body.String())
	}
	var delivered appcontent.IllustrationRequest
	_ = json.Unmarshal(rec.Body.Bytes(), &delivered)
	wantURL := "/v1/attachments/asset-" + req.ID
	if delivered.AssetURL != wantURL || delivered.AssetWidth != 2 || delivered.AssetHeight != 3 {
		t.Fatalf("asset ref on response: %+v", delivered)
	}

	// The owner fetches the raw bytes with the stored content type.
	rec = do(t, h, "GET", wantURL, alice, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("serve asset: %d %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("content-type: want image/png, got %q", ct)
	}
	if rec.Body.String() != string(png) {
		t.Fatalf("served bytes differ from stored blob")
	}

	// §6.3: a stranger cannot fetch the blob; an unknown id is 404.
	if rec = do(t, h, "GET", wantURL, bob, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("stranger serve: want 403, got %d", rec.Code)
	}
	if rec = do(t, h, "GET", "/v1/attachments/nope", alice, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("missing attachment: want 404, got %d", rec.Code)
	}
	// Even a full GET of an image now advertises byte ranges (ServeContent), so a
	// seek-capable client may range-fetch any stored blob.
	if rec = do(t, h, "GET", wantURL, alice, ""); rec.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("accept-ranges on image: want bytes, got %q", rec.Header().Get("Accept-Ranges"))
	}
}

// getRange fetches an attachment with an explicit Range header — do() cannot set
// extra headers, so the request is built inline.
func getRange(t *testing.T, h http.Handler, path, bearer, rangeHdr string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Authorization", "Bearer "+bearer)
	r.Header.Set("Range", rangeHdr)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// TestContentRoutes_AttachmentRangeServing covers ISI-8365: a large-ish video/mp4
// blob is stored first-class and served with HTTP range support so a <video>
// element can seek. The same path serves image/* unaffected (full 200).
func TestContentRoutes_AttachmentRangeServing(t *testing.T) {
	h, codec, _ := newContentTestServer(t)
	alice := tokenFor(t, codec, "alice", auth.RoleDevRel)
	// A kind:video request defaults to the Video Creator (ISI-8367 WS-8), so the
	// delivering agent — whose subject must match the assignee — is the Video
	// Creator, not the Graphic Designer.
	vc := tokenFor(t, codec, appcontent.DefaultAssigneeForKind(appcontent.KindVideo), auth.RoleDevRel)

	rec := do(t, h, "POST", "/v1/content", alice, `{"title":"post","bodyMd":"# body"}`)
	var doc appcontent.Content
	_ = json.Unmarshal(rec.Body.Bytes(), &doc)

	rec = do(t, h, "POST", "/v1/illustration-requests", alice,
		`{"contentId":"`+doc.ID+`","brief":"sting","kind":"video"}`)
	var req appcontent.IllustrationRequest
	_ = json.Unmarshal(rec.Body.Bytes(), &req)

	// A deterministic multi-KiB blob stands in for an mp4 (bigger than a single
	// range window so a partial fetch is meaningful).
	raw := make([]byte, 4096)
	for i := range raw {
		raw[i] = byte(i % 251)
	}
	b64 := base64.StdEncoding.EncodeToString(raw)
	rec = do(t, h, "PATCH", "/v1/illustration-requests/"+req.ID, vc,
		`{"status":"delivered","asset":{"mime":"video/mp4","data":"`+b64+`"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("deliver video asset: %d %s", rec.Code, rec.Body.String())
	}
	url := "/v1/attachments/asset-" + req.ID

	// Full GET: 200, stored mime preserved, byte ranges advertised, full blob.
	rec = do(t, h, "GET", url, alice, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("full serve: %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "video/mp4" {
		t.Fatalf("content-type: want video/mp4, got %q", ct)
	}
	if rec.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("accept-ranges: want bytes, got %q", rec.Header().Get("Accept-Ranges"))
	}
	if !bytes.Equal(rec.Body.Bytes(), raw) {
		t.Fatalf("full body differs from stored blob (%d vs %d)", rec.Body.Len(), len(raw))
	}

	// A Range request returns 206 with exactly that window + a Content-Range.
	rec = getRange(t, h, url, alice, "bytes=100-299")
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("range serve: want 206, got %d", rec.Code)
	}
	if cr := rec.Header().Get("Content-Range"); cr != "bytes 100-299/4096" {
		t.Fatalf("content-range: %q", cr)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "video/mp4" {
		t.Fatalf("range content-type: want video/mp4, got %q", ct)
	}
	if !bytes.Equal(rec.Body.Bytes(), raw[100:300]) {
		t.Fatalf("range body differs from stored window")
	}

	// An unsatisfiable range is rejected 416 (not silently full-served).
	rec = getRange(t, h, url, alice, "bytes=99999-")
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("bad range: want 416, got %d", rec.Code)
	}
}

// TestContentRoutes_Scoping covers the §6.3 denial over HTTP: another DevRel
// cannot read, comment on, or delete alice's document.
// TestContentRoutes_AgentRequests exercises the ISI-7820 generalization over
// HTTP: the /v1/agent-requests route, a typed thread-linked request, and the
// deliverable callback that posts the agent's result back into the thread.
// TestContentRoutes_Revisions walks the ISI-8179 S1 HTTP surface: a draft has a
// baseline on create, a body edit adds a revision, GET returns one snapshot, a
// non-integer revId is 400, and restore reinstates an older body as a new head.
func TestContentRoutes_Revisions(t *testing.T) {
	h, codec, _ := newContentTestServer(t)
	alice := tokenFor(t, codec, "alice", auth.RoleDevRel)

	rec := do(t, h, "POST", "/v1/content", alice, `{"title":"Notes","bodyMd":"v0"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created appcontent.Content
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	// Baseline present.
	rec = do(t, h, "GET", "/v1/content/"+created.ID+"/revisions", alice, "")
	var revs []appcontent.Revision
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &revs) != nil || len(revs) != 1 {
		t.Fatalf("baseline list: %d %s", rec.Code, rec.Body.String())
	}

	// Edit the body -> one new revision (head rev 1).
	if rec := do(t, h, "PUT", "/v1/content/"+created.ID, alice, `{"bodyMd":"v1"}`); rec.Code != http.StatusOK {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, "GET", "/v1/content/"+created.ID+"/revisions", alice, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &revs); err != nil || len(revs) != 2 || revs[0].RevisionNo != 1 {
		t.Fatalf("after edit: %v %+v", err, revs)
	}

	// GET one snapshot carries its body.
	rec = do(t, h, "GET", "/v1/content/"+created.ID+"/revisions/0", alice, "")
	var rev0 appcontent.Revision
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &rev0) != nil || rev0.BodyMD != "v0" {
		t.Fatalf("get rev 0: %d %s", rec.Code, rec.Body.String())
	}

	// A non-integer revId is a 400.
	if rec := do(t, h, "GET", "/v1/content/"+created.ID+"/revisions/abc", alice, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad revId: want 400, got %d", rec.Code)
	}

	// Restore rev 0 -> new head equal to v0, body reinstated on the draft.
	rec = do(t, h, "POST", "/v1/content/"+created.ID+"/revisions/0/restore", alice, "")
	var restored appcontent.Content
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &restored) != nil || restored.BodyMD != "v0" {
		t.Fatalf("restore: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, "GET", "/v1/content/"+created.ID+"/revisions", alice, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &revs); err != nil || len(revs) != 3 || revs[0].RevisionNo != 2 {
		t.Fatalf("after restore: %v %+v", err, revs)
	}
}

func TestContentRoutes_AgentRequests(t *testing.T) {
	h, codec, _ := newContentTestServer(t)
	alice := tokenFor(t, codec, "alice", auth.RoleDevRel)
	writer := tokenFor(t, codec, "DevRel Writer", auth.RoleDevRel)

	rec := do(t, h, "POST", "/v1/content", alice, `{"title":"notes","bodyMd":"# intro"}`)
	var doc appcontent.Content
	_ = json.Unmarshal(rec.Body.Bytes(), &doc)

	// A mention in a thread, then a typed, thread-linked request on the generalized route.
	rec = do(t, h, "POST", "/v1/content/"+doc.ID+"/reviews", alice, `{"subject":"para 2","body":"@DevRel Writer expand"}`)
	var thread appcontent.ReviewThread
	_ = json.Unmarshal(rec.Body.Bytes(), &thread)

	rec = do(t, h, "POST", "/v1/agent-requests", alice,
		`{"contentId":"`+doc.ID+`","brief":"expand para 2","kind":"content","assignedAgent":"DevRel Writer","threadId":"`+thread.ID+`","anchor":{"start":0,"end":5}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create agent request: %d %s", rec.Code, rec.Body.String())
	}
	var req appcontent.AgentRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &req); err != nil {
		t.Fatal(err)
	}
	if req.Kind != appcontent.KindContent || req.ThreadID != thread.ID {
		t.Fatalf("request wrong: %+v", req)
	}

	// Unknown kind → 400.
	rec = do(t, h, "POST", "/v1/agent-requests", alice, `{"contentId":"`+doc.ID+`","brief":"x","kind":"bogus"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad kind: want 400, got %d", rec.Code)
	}

	// The writer sees it in its queue via the alias route too.
	rec = do(t, h, "GET", "/v1/illustration-requests?assignee="+url.QueryEscape("DevRel Writer"), writer, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), req.ID) {
		t.Fatalf("writer queue: %d %s", rec.Code, rec.Body.String())
	}

	// The writer delivers with a deliverable → it posts back into the thread.
	rec = do(t, h, "PATCH", "/v1/agent-requests/"+req.ID, writer, `{"status":"delivered","deliverable":"Here is the expanded copy."}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("deliver: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, "GET", "/v1/content/"+doc.ID+"/reviews", alice, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Here is the expanded copy.") || !strings.Contains(rec.Body.String(), `"isAgent":true`) {
		t.Fatalf("deliverable not in thread: %d %s", rec.Code, rec.Body.String())
	}
}

func TestContentRoutes_Scoping(t *testing.T) {
	h, codec, cs := newContentTestServer(t)
	alice := tokenFor(t, codec, "alice", auth.RoleDevRel)
	bob := tokenFor(t, codec, "bob", auth.RoleDevRel)

	doc, err := cs.CreateContent(t.Context(), auth.Session{Subject: "alice", Role: auth.RoleDevRel}, content.CreateContentRequest{Title: "A"})
	if err != nil {
		t.Fatal(err)
	}

	if rec := do(t, h, "GET", "/v1/content/"+doc.ID, bob, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("bob get: want 403, got %d", rec.Code)
	}
	if rec := do(t, h, "POST", "/v1/content/"+doc.ID+"/comments", bob, `{"body":"hi"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("bob comment: want 403, got %d", rec.Code)
	}
	if rec := do(t, h, "DELETE", "/v1/content/"+doc.ID, bob, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("bob delete: want 403, got %d", rec.Code)
	}
	if rec := do(t, h, "DELETE", "/v1/content/"+doc.ID, alice, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("alice delete: want 204, got %d", rec.Code)
	}
}

// TestContentRoutes_BadBodies covers the JSON decode rejections and the
// not-found parent paths.
func TestContentRoutes_BadBodies(t *testing.T) {
	h, codec, cs := newContentTestServer(t)
	alice := tokenFor(t, codec, "alice", auth.RoleDevRel)
	doc, err := cs.CreateContent(t.Context(), auth.Session{Subject: "alice", Role: auth.RoleDevRel}, content.CreateContentRequest{Title: "A"})
	if err != nil {
		t.Fatal(err)
	}
	bad := []struct{ method, path string }{
		{"POST", "/v1/content"},
		{"PUT", "/v1/content/" + doc.ID},
		{"POST", "/v1/content/" + doc.ID + "/comments"},
		{"POST", "/v1/content/" + doc.ID + "/reviews"},
		{"POST", "/v1/illustration-requests"},
		{"PATCH", "/v1/illustration-requests/x"},
	}
	for _, tc := range bad {
		rec := do(t, h, tc.method, tc.path, alice, "{")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s %s: want 400, got %d", tc.method, tc.path, rec.Code)
		}
	}
	rec := do(t, h, "POST", "/v1/content/missing/comments", alice, `{"body":"x"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("comment on missing content: want 404, got %d", rec.Code)
	}
	rec = do(t, h, "GET", "/v1/illustration-requests/missing", alice, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing illustration: want 404, got %d", rec.Code)
	}
}

// TestPipelineRunsRoute proves the ISI-8063 endpoint is mounted and applies the
// same §6.3 tenancy as the content list: an Admin sees all run records, a DevRel
// only their own (so platform-owned recycle-failure runs stay Admin-only).
func TestPipelineRunsRoute(t *testing.T) {
	h, codec, _ := newContentTestServer(t)
	memRepoForTest.runs = []appcontent.RunRecord{
		{Repo: "o/r", Issue: 1, State: appcontent.RunFailed, Stage: "writing the blog draft", OwnerSubject: "system:recycle"},
		{Repo: "o/r", Issue: 2, State: appcontent.RunFailed, OwnerSubject: "alice"},
	}

	admin := tokenFor(t, codec, "root", auth.RoleAdmin)
	rec := do(t, h, "GET", "/v1/pipeline-runs", admin, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin pipeline-runs: %d %s", rec.Code, rec.Body.String())
	}
	var adminRuns []appcontent.RunRecord
	if err := json.Unmarshal(rec.Body.Bytes(), &adminRuns); err != nil {
		t.Fatalf("decode runs: %v", err)
	}
	if len(adminRuns) != 2 {
		t.Fatalf("admin should see all runs, got %+v", adminRuns)
	}

	alice := tokenFor(t, codec, "alice", auth.RoleDevRel)
	rec = do(t, h, "GET", "/v1/pipeline-runs", alice, "")
	var aliceRuns []appcontent.RunRecord
	if err := json.Unmarshal(rec.Body.Bytes(), &aliceRuns); err != nil {
		t.Fatalf("decode runs: %v", err)
	}
	if len(aliceRuns) != 1 || aliceRuns[0].OwnerSubject != "alice" {
		t.Fatalf("devrel run list not owner-filtered: %+v", aliceRuns)
	}
}

// TestContentRoutes_StoreError covers the 500 mapping when the gate surfaces a
// raw persistence error.
func TestContentRoutes_StoreError(t *testing.T) {
	h, codec, _ := newContentTestServer(t)
	alice := tokenFor(t, codec, "alice", auth.RoleDevRel)
	memRepoForTest.fail = true
	rec := do(t, h, "GET", "/v1/content", alice, "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("store error: want 500, got %d %s", rec.Code, rec.Body.String())
	}
}

// TestContentRoutes_ActiveRuns exercises the ISI-8310 endpoint end-to-end: a
// freshly-created agent request (status requested) shows up as one queued active
// run on its document in GET /v1/active-runs, with the doc named for the popover.
func TestContentRoutes_ActiveRuns(t *testing.T) {
	h, codec, _ := newContentTestServer(t)
	alice := tokenFor(t, codec, "alice", auth.RoleDevRel)

	rec := do(t, h, "POST", "/v1/content", alice, `{"title":"Live Doc","bodyMd":"# intro"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create content: %d %s", rec.Code, rec.Body.String())
	}
	var doc appcontent.Content
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode content: %v", err)
	}

	// No runs yet → empty, well-formed summary (docs is [] not null).
	rec = do(t, h, "GET", "/v1/active-runs", alice, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"docs":[]`) {
		t.Fatalf("empty active-runs: %d %s", rec.Code, rec.Body.String())
	}

	rec = do(t, h, "POST", "/v1/agent-requests", alice, `{"contentId":"`+doc.ID+`","brief":"rewrite the CTA"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create agent request: %d %s", rec.Code, rec.Body.String())
	}

	rec = do(t, h, "GET", "/v1/active-runs", alice, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("active-runs: %d %s", rec.Code, rec.Body.String())
	}
	var sum appcontent.ActiveRunsSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &sum); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	if sum.Total != 1 || sum.Queued != 1 || sum.Running != 0 || len(sum.Docs) != 1 {
		t.Fatalf("summary = %+v, want total 1 queued 1 running 0 over 1 doc", sum)
	}
	if d := sum.Docs[0]; d.ContentID != doc.ID || d.Title != "Live Doc" || d.Queued != 1 {
		t.Fatalf("live doc = %+v, want queued run on %q (Live Doc)", d, doc.ID)
	}
}
