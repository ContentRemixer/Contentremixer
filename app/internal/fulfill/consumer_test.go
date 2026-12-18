package fulfill

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch"
)

// fakeStore is an in-memory S1 Store (AC8): it models the atomic claim /
// requeue / mark-delivered status machine on a map of rows, and records the
// messages the loop posts, so a test asserts the full requested→delivered (or
// →failed) transition and the is_agent thread post without Postgres.
type fakeStore struct {
	mu       sync.Mutex
	rows     map[string]*appcontent.IllustrationRequest
	threads  map[string]appcontent.ReviewThread
	messages []appcontent.ReviewMessage
	// comments / resolved record the comment-dispatch delivery (ISI-8262): the
	// agent reply posted as a child comment and the auto-resolve flag by comment id.
	comments []appcontent.Comment
	resolved map[string]bool
	// getThreadErr, when set for an id, is returned by GetThread.
	getThreadErr map[string]error
	// attachments / assetRefs record the first-class design-asset writes (ISI-8208)
	// so a test can assert the automated path lands the asset on the request row.
	attachments map[string]appcontent.Attachment
	assetRefs   map[string]appcontent.AssetRef
	// contents / revisions / commentsByContent back the WS3 enrichment reads
	// (ISI-8263): the live draft body, its rev-0 snapshot, and a document's flat
	// comment list the consumer projects the assigned thread out of.
	contents          map[string]appcontent.Content
	revisions         map[string]appcontent.Revision // key: contentID#revNo
	commentsByContent map[string][]appcontent.Comment
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		rows:              map[string]*appcontent.IllustrationRequest{},
		threads:           map[string]appcontent.ReviewThread{},
		getThreadErr:      map[string]error{},
		attachments:       map[string]appcontent.Attachment{},
		assetRefs:         map[string]appcontent.AssetRef{},
		resolved:          map[string]bool{},
		contents:          map[string]appcontent.Content{},
		revisions:         map[string]appcontent.Revision{},
		commentsByContent: map[string][]appcontent.Comment{},
	}
}

func (s *fakeStore) GetContent(_ context.Context, id string) (appcontent.Content, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.contents[id]
	if !ok {
		return appcontent.Content{}, appcontent.ErrNotFound
	}
	return c, nil
}

func (s *fakeStore) GetRevision(_ context.Context, contentID string, revisionNo int) (appcontent.Revision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.revisions[fmt.Sprintf("%s#%d", contentID, revisionNo)]
	if !ok {
		return appcontent.Revision{}, appcontent.ErrNotFound
	}
	return r, nil
}

func (s *fakeStore) ListComments(_ context.Context, contentID string) ([]appcontent.Comment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commentsByContent[contentID], nil
}

func (s *fakeStore) put(r appcontent.IllustrationRequest) {
	cp := r
	s.rows[r.ID] = &cp
}

func (s *fakeStore) ListIllustrationRequests(_ context.Context, f appcontent.RequestFilter) ([]appcontent.IllustrationRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []appcontent.IllustrationRequest
	for _, r := range s.rows {
		if f.Status != "" && r.Status != f.Status {
			continue
		}
		out = append(out, *r)
	}
	return out, nil
}

func (s *fakeStore) ClaimRequest(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	if !ok || r.Status != appcontent.IllustrationRequested {
		return false, nil
	}
	r.Status = appcontent.IllustrationInProgress
	return true, nil
}

func (s *fakeStore) RequeueWithRetry(_ context.Context, id, errMsg string, maxRetries int) (appcontent.IllustrationStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	if !ok || r.Status != appcontent.IllustrationInProgress {
		return "", appcontent.ErrNotFound
	}
	r.LastError = errMsg
	if r.RetryCount < maxRetries {
		r.RetryCount++
		r.Status = appcontent.IllustrationRequested
	} else {
		r.Status = appcontent.IllustrationFailed
	}
	return r.Status, nil
}

func (s *fakeStore) MarkDelivered(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	if !ok || r.Status != appcontent.IllustrationInProgress {
		return false, nil
	}
	r.Status = appcontent.IllustrationDelivered
	return true, nil
}

func (s *fakeStore) GetThread(_ context.Context, id string) (appcontent.ReviewThread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.getThreadErr[id]; err != nil {
		return appcontent.ReviewThread{}, err
	}
	t, ok := s.threads[id]
	if !ok {
		return appcontent.ReviewThread{}, appcontent.ErrNotFound
	}
	return t, nil
}

func (s *fakeStore) InsertMessage(_ context.Context, m appcontent.ReviewMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Mirror the store's ON CONFLICT (id) DO NOTHING idempotency.
	for _, existing := range s.messages {
		if existing.ID == m.ID {
			return nil
		}
	}
	s.messages = append(s.messages, m)
	return nil
}

func (s *fakeStore) InsertComment(_ context.Context, c appcontent.Comment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Mirror the store's ON CONFLICT (id) DO NOTHING idempotency.
	for _, existing := range s.comments {
		if existing.ID == c.ID {
			return nil
		}
	}
	s.comments = append(s.comments, c)
	return nil
}

func (s *fakeStore) SetCommentResolved(_ context.Context, id, contentID string, resolved bool) (appcontent.Comment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resolved[id] = resolved
	return appcontent.Comment{ID: id, ContentID: contentID, Resolved: resolved}, nil
}

func (s *fakeStore) InsertAttachment(_ context.Context, a appcontent.Attachment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attachments[a.ID] = a // ON CONFLICT upsert: last write wins, same as the store
	return nil
}

func (s *fakeStore) SetRequestAsset(_ context.Context, id string, a appcontent.AssetRef) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	if !ok {
		return appcontent.ErrNotFound
	}
	r.AssetURL, r.AssetMime, r.AssetWidth, r.AssetHeight = a.URL, a.Mime, a.Width, a.Height
	s.assetRefs[id] = a
	return nil
}

func (s *fakeStore) status(id string) appcontent.IllustrationStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows[id].Status
}

// fakeFulfiller is the injected S2 Fulfiller. errsThenOK returns the queued
// errors on successive calls, then the canned deliverable — modeling transient
// failure then success.
type fakeFulfiller struct {
	mu          sync.Mutex
	deliverable dispatch.Deliverable
	errs        []error
	calls       int
	// gotOrder captures the last order the consumer built, so a test can assert
	// the WS3 enrichment (current body + original snapshot + conversation).
	gotOrder dispatch.FulfillmentOrder
}

func (f *fakeFulfiller) Fulfill(_ context.Context, order dispatch.FulfillmentOrder) (dispatch.Deliverable, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.gotOrder = order
	if len(f.errs) > 0 {
		err := f.errs[0]
		f.errs = f.errs[1:]
		if err != nil {
			return dispatch.Deliverable{}, err
		}
	}
	return f.deliverable, nil
}

func newConsumer(s Store, f dispatch.Fulfiller, maxRetries int) *Consumer {
	return &Consumer{Store: s, Fulfiller: f, MaxRetries: maxRetries, Log: logr.Discard()}
}

// TestPollOnce_HappyPath proves AC3: a content request with a tenancy-matching
// thread goes requested → delivered, and an is_agent deliverable is posted into
// the thread with AuthorSubject = the assigned agent.
func TestPollOnce_HappyPath(t *testing.T) {
	s := newFakeStore()
	s.threads["thread-7"] = appcontent.ReviewThread{ID: "thread-7", ContentID: "content-42"}
	s.put(appcontent.IllustrationRequest{
		ID: "req-1", ContentID: "content-42", ThreadID: "thread-7",
		Kind: appcontent.KindContent, AssignedAgent: "agent://writer",
		Brief: "Tighten the intro.", Status: appcontent.IllustrationRequested,
	})
	f := &fakeFulfiller{deliverable: dispatch.Deliverable{Prose: "Here is the tighter intro.", Model: "claude-sonnet"}}

	newConsumer(s, f, 3).pollOnce(context.Background())

	if got := s.status("req-1"); got != appcontent.IllustrationDelivered {
		t.Fatalf("status = %q, want delivered", got)
	}
	if len(s.messages) != 1 {
		t.Fatalf("want exactly one posted message, got %d", len(s.messages))
	}
	m := s.messages[0]
	if !m.IsAgent {
		t.Error("deliverable message must be is_agent")
	}
	if m.ThreadID != "thread-7" || m.AuthorSubject != "agent://writer" || m.Body != "Here is the tighter intro." {
		t.Errorf("posted message mismatch: %+v", m)
	}
}

// TestPollOnce_CommentDispatch proves ISI-8262 WS2 delivery: a request linked to
// a COMMENT (CommentID set) posts its deliverable as a reply (child of the root
// comment, authored by the agent) AND auto-resolves the comment, then advances to
// delivered. No review-thread message is posted on this path.
func TestPollOnce_CommentDispatch(t *testing.T) {
	s := newFakeStore()
	s.put(appcontent.IllustrationRequest{
		ID: "comreq-c1", ContentID: "content-42", CommentID: "c1",
		Kind: appcontent.KindGeneric, AssignedAgent: "Content Writer",
		Brief: "please tighten this", Status: appcontent.IllustrationRequested,
	})
	f := &fakeFulfiller{deliverable: dispatch.Deliverable{Prose: "Tightened draft here.", Model: "claude-sonnet"}}

	newConsumer(s, f, 3).pollOnce(context.Background())

	if got := s.status("comreq-c1"); got != appcontent.IllustrationDelivered {
		t.Fatalf("status = %q, want delivered", got)
	}
	if len(s.messages) != 0 {
		t.Fatalf("comment-dispatch must not post a review-thread message, got %d", len(s.messages))
	}
	if len(s.comments) != 1 {
		t.Fatalf("want exactly one reply comment, got %d", len(s.comments))
	}
	reply := s.comments[0]
	if reply.ParentID != "c1" || reply.ContentID != "content-42" ||
		reply.AuthorSubject != "Content Writer" || reply.Body != "Tightened draft here." {
		t.Fatalf("reply comment mismatch: %+v", reply)
	}
	if reply.ID != "fulfill-comment-comreq-c1-0" {
		t.Fatalf("reply id not round-keyed: %q", reply.ID)
	}
	if !s.resolved["c1"] {
		t.Fatalf("comment c1 was not auto-resolved")
	}
}

// TestPollOnce_EnrichedContext proves ISI-8263 (WS3): for an agent-assigned
// comment request the consumer loads the enriched context and threads it into
// the order — the live draft body (current document), the rev-0 snapshot
// (original document), and the assigned comment thread's conversation (root +
// replies, oldest-first). It is the WS3 acceptance assertion.
func TestPollOnce_EnrichedContext(t *testing.T) {
	s := newFakeStore()
	s.contents["content-42"] = appcontent.Content{ID: "content-42", BodyMD: "# Live draft\n\nThe current body."}
	s.revisions["content-42#0"] = appcontent.Revision{ContentID: "content-42", RevisionNo: 0, BodyMD: "# Original\n\nThe very first body."}
	// A flat comment list: the assigned root c1 with two replies, plus an
	// UNRELATED comment c9 that must NOT leak into the conversation.
	s.commentsByContent["content-42"] = []appcontent.Comment{
		{ID: "c1", ContentID: "content-42", AuthorSubject: "devrel@x", Body: "please tighten this"},
		{ID: "c9", ContentID: "content-42", AuthorSubject: "other@x", Body: "unrelated thread"},
		{ID: "r1", ContentID: "content-42", ParentID: "c1", AuthorSubject: "Content Writer", Body: "first attempt"},
		{ID: "r2", ContentID: "content-42", ParentID: "c1", AuthorSubject: "devrel@x", Body: "still too long"},
	}
	s.put(appcontent.IllustrationRequest{
		ID: "comreq-c1", ContentID: "content-42", CommentID: "c1",
		Kind: appcontent.KindGeneric, AssignedAgent: "Content Writer",
		Brief: "please tighten this", Status: appcontent.IllustrationRequested,
	})
	f := &fakeFulfiller{deliverable: dispatch.Deliverable{Prose: "Tightened."}}

	newConsumer(s, f, 3).pollOnce(context.Background())

	got := f.gotOrder
	if got.CurrentBody != "# Live draft\n\nThe current body." {
		t.Errorf("order did not carry current body, got %q", got.CurrentBody)
	}
	if got.OriginalBody != "# Original\n\nThe very first body." {
		t.Errorf("order did not carry original (rev-0) body, got %q", got.OriginalBody)
	}
	wantConv := []dispatch.ConversationTurn{
		{Author: "devrel@x", Body: "please tighten this"},
		{Author: "Content Writer", Body: "first attempt"},
		{Author: "devrel@x", Body: "still too long"},
	}
	if len(got.Conversation) != len(wantConv) {
		t.Fatalf("conversation length = %d, want %d: %+v", len(got.Conversation), len(wantConv), got.Conversation)
	}
	for i, turn := range wantConv {
		if got.Conversation[i] != turn {
			t.Errorf("conversation[%d] = %+v, want %+v", i, got.Conversation[i], turn)
		}
	}
}

// TestPollOnce_EnrichedContext_FailOpen proves WS3 enrichment is fail-OPEN: with
// no stored content/revision/comments the loads all come back empty/not-found,
// yet the request still fulfills and delivers — enrichment never blocks.
func TestPollOnce_EnrichedContext_FailOpen(t *testing.T) {
	s := newFakeStore()
	s.put(appcontent.IllustrationRequest{
		ID: "comreq-c2", ContentID: "missing", CommentID: "c2",
		Kind: appcontent.KindGeneric, AssignedAgent: "Content Writer",
		Brief: "do the thing", Status: appcontent.IllustrationRequested,
	})
	f := &fakeFulfiller{deliverable: dispatch.Deliverable{Prose: "done"}}

	newConsumer(s, f, 3).pollOnce(context.Background())

	if got := s.status("comreq-c2"); got != appcontent.IllustrationDelivered {
		t.Fatalf("status = %q, want delivered despite empty context", got)
	}
	if o := f.gotOrder; o.CurrentBody != "" || o.OriginalBody != "" || len(o.Conversation) != 0 {
		t.Errorf("expected empty context on fail-open, got %+v", o)
	}
}

// TestPollOnce_NoThread proves AC4: a request with an empty ThreadID still
// advances to delivered, and nothing is posted (no nil-thread crash).
func TestPollOnce_NoThread(t *testing.T) {
	s := newFakeStore()
	s.put(appcontent.IllustrationRequest{
		ID: "req-2", ContentID: "content-9", Kind: appcontent.KindGeneric,
		AssignedAgent: "agent://writer", Status: appcontent.IllustrationRequested,
	})
	f := &fakeFulfiller{deliverable: dispatch.Deliverable{Prose: "done"}}

	newConsumer(s, f, 3).pollOnce(context.Background())

	if got := s.status("req-2"); got != appcontent.IllustrationDelivered {
		t.Fatalf("status = %q, want delivered", got)
	}
	if len(s.messages) != 0 {
		t.Fatalf("no-thread request must not post a message, got %d", len(s.messages))
	}
}

// TestPollOnce_TenancyMismatchRefused proves AC3's refusal: when the thread's
// content differs from the request's content, the loop MUST NOT post, and the
// row must not reach delivered (it is requeued/failed instead).
func TestPollOnce_TenancyMismatchRefused(t *testing.T) {
	s := newFakeStore()
	// Thread belongs to a DIFFERENT content than the request targets.
	s.threads["thread-x"] = appcontent.ReviewThread{ID: "thread-x", ContentID: "content-OTHER"}
	s.put(appcontent.IllustrationRequest{
		ID: "req-3", ContentID: "content-mine", ThreadID: "thread-x",
		Kind: appcontent.KindReview, AssignedAgent: "agent://reviewer",
		Status: appcontent.IllustrationRequested,
	})
	f := &fakeFulfiller{deliverable: dispatch.Deliverable{Prose: "leaked deliverable"}}

	// Refusal is a (non-posting) error that requeues; with cap=1 the second tick
	// drives the row to failed. The point is: it never posts, never delivers.
	c := newConsumer(s, f, 1)
	c.pollOnce(context.Background()) // refuse → requeued
	c.pollOnce(context.Background()) // refuse → failed (cap reached)

	if len(s.messages) != 0 {
		t.Fatalf("tenancy mismatch must refuse to post; got %d messages", len(s.messages))
	}
	if got := s.status("req-3"); got == appcontent.IllustrationDelivered {
		t.Fatalf("tenancy-mismatched request must never reach delivered (got %q)", got)
	}
	if got := s.status("req-3"); got != appcontent.IllustrationFailed {
		t.Fatalf("status = %q, want failed after refusal", got)
	}
	if s.rows["req-3"].LastError == "" {
		t.Error("last_error must record the tenancy refusal")
	}
}

// TestPollOnce_RetryThenSucceed proves AC5 (transient): a fulfiller error
// requeues the row to requested; a later tick re-claims it and succeeds.
func TestPollOnce_RetryThenSucceed(t *testing.T) {
	s := newFakeStore()
	s.put(appcontent.IllustrationRequest{
		ID: "req-4", ContentID: "content-1", Kind: appcontent.KindContent,
		AssignedAgent: "agent://writer", Status: appcontent.IllustrationRequested,
	})
	f := &fakeFulfiller{
		deliverable: dispatch.Deliverable{Prose: "eventually"},
		errs:        []error{errors.New("gateway 503")}, // fail once, then succeed
	}
	c := newConsumer(s, f, 3)

	c.pollOnce(context.Background()) // tick 1: fails → requeued
	if got := s.status("req-4"); got != appcontent.IllustrationRequested {
		t.Fatalf("after transient failure status = %q, want requested", got)
	}
	if s.rows["req-4"].RetryCount != 1 {
		t.Fatalf("retry_count = %d, want 1", s.rows["req-4"].RetryCount)
	}

	c.pollOnce(context.Background()) // tick 2: re-claims → succeeds
	if got := s.status("req-4"); got != appcontent.IllustrationDelivered {
		t.Fatalf("after retry status = %q, want delivered", got)
	}
	if f.calls != 2 {
		t.Fatalf("fulfiller calls = %d, want 2 (fail then succeed)", f.calls)
	}
}

// TestPollOnce_RetryExhaustion proves AC5 (cap): a persistently failing
// fulfiller drives the row to `failed` after maxRetries, with last_error set.
func TestPollOnce_RetryExhaustion(t *testing.T) {
	s := newFakeStore()
	s.put(appcontent.IllustrationRequest{
		ID: "req-5", ContentID: "content-1", Kind: appcontent.KindContent,
		AssignedAgent: "agent://writer", Status: appcontent.IllustrationRequested,
	})
	boom := errors.New("gateway permanently down")
	f := &fakeFulfiller{errs: []error{boom, boom, boom, boom}} // always fails
	c := newConsumer(s, f, 2)                                  // cap = 2 retries

	// tick 1: fail → requeued (retry 1); tick 2: fail → requeued (retry 2);
	// tick 3: fail → cap reached → failed.
	for i := 0; i < 3; i++ {
		c.pollOnce(context.Background())
	}

	if got := s.status("req-5"); got != appcontent.IllustrationFailed {
		t.Fatalf("status = %q, want failed after exhausting retries", got)
	}
	if s.rows["req-5"].RetryCount != 2 {
		t.Fatalf("retry_count = %d, want 2 (the cap)", s.rows["req-5"].RetryCount)
	}
	if s.rows["req-5"].LastError == "" {
		t.Error("last_error must be set on the failed row")
	}
	// AC5: a failed row is still visible in the queue read.
	all, _ := s.ListIllustrationRequests(context.Background(), appcontent.RequestFilter{Status: appcontent.IllustrationFailed})
	if len(all) != 1 {
		t.Fatalf("failed row must be visible in the queue read, got %d", len(all))
	}
}

// TestPollOnce_DesignParked proves AC2: a design-kind row is never claimed (it
// stays requested, no retry consumed) and the fulfiller is never invoked.
func TestPollOnce_DesignParked(t *testing.T) {
	s := newFakeStore()
	s.put(appcontent.IllustrationRequest{
		ID: "req-6", ContentID: "content-1", Kind: appcontent.KindDesign,
		AssignedAgent: "Graphic Designer", Status: appcontent.IllustrationRequested,
	})
	f := &fakeFulfiller{deliverable: dispatch.Deliverable{Prose: "should not run"}}

	newConsumer(s, f, 3).pollOnce(context.Background())

	if got := s.status("req-6"); got != appcontent.IllustrationRequested {
		t.Fatalf("design row must stay requested (parked), got %q", got)
	}
	if f.calls != 0 {
		t.Fatalf("design row must not invoke the fulfiller, calls = %d", f.calls)
	}
	if s.rows["req-6"].RetryCount != 0 {
		t.Fatalf("parked design row must not consume a retry, retry_count = %d", s.rows["req-6"].RetryCount)
	}
}

// TestPollOnce_DesignFulfilledViaMedia proves S4/ISI-8131 AC1+AC2: when the
// MediaFulfiller is wired, a design row IS claimed, runs the media fulfiller,
// and the asset URL it returns is posted into the thread as an is_agent markdown
// image, flowing requested → delivered.
func TestPollOnce_DesignFulfilledViaMedia(t *testing.T) {
	s := newFakeStore()
	s.threads["thread-9"] = appcontent.ReviewThread{ID: "thread-9", ContentID: "content-99"}
	s.put(appcontent.IllustrationRequest{
		ID: "req-d", ContentID: "content-99", ThreadID: "thread-9",
		Kind: appcontent.KindDesign, AssignedAgent: "Graphic Designer",
		Brief: "A hero banner.", Status: appcontent.IllustrationRequested,
	})
	prose := &fakeFulfiller{} // must NOT run for a design row
	media := &fakeFulfiller{deliverable: dispatch.Deliverable{AssetURL: "https://cdn/x/banner.png"}}
	c := &Consumer{Store: s, Fulfiller: prose, MediaFulfiller: media, MaxRetries: 3, Log: logr.Discard()}

	c.pollOnce(context.Background())

	if got := s.status("req-d"); got != appcontent.IllustrationDelivered {
		t.Fatalf("status = %q, want delivered", got)
	}
	if prose.calls != 0 {
		t.Errorf("prose fulfiller must not run for a design row, calls = %d", prose.calls)
	}
	if media.calls != 1 {
		t.Errorf("media fulfiller calls = %d, want 1", media.calls)
	}
	if len(s.messages) != 1 {
		t.Fatalf("want exactly one posted message, got %d", len(s.messages))
	}
	m := s.messages[0]
	if !m.IsAgent || m.ThreadID != "thread-9" || m.AuthorSubject != "Graphic Designer" {
		t.Errorf("posted message mismatch: %+v", m)
	}
	if m.Body != "![illustration](https://cdn/x/banner.png)" {
		t.Errorf("design deliverable body = %q, want a markdown image referencing the asset", m.Body)
	}
	// ISI-8208: an already-fetchable (non-data:) sink URL is stamped onto the
	// request's first-class asset field directly, with no inline blob stored.
	if got := s.assetRefs["req-d"].URL; got != "https://cdn/x/banner.png" {
		t.Errorf("stamped asset URL = %q, want the external sink URL", got)
	}
	if s.rows["req-d"].AssetURL != "https://cdn/x/banner.png" {
		t.Errorf("request row AssetURL = %q, want the external sink URL", s.rows["req-d"].AssetURL)
	}
	if len(s.attachments) != 0 {
		t.Errorf("external sink URL must store no blob, got %d attachment(s)", len(s.attachments))
	}
}

// TestPollOnce_VideoRoutesToMedia (ISI-8360 / WS-2) proves a KindVideo row is
// routed to the MediaFulfiller — the same media path as design — and never to
// the prose Fulfiller. When the media path is unwired the row parks (fail-closed)
// exactly like a design row.
func TestPollOnce_VideoRoutesToMedia(t *testing.T) {
	s := newFakeStore()
	s.threads["thread-v"] = appcontent.ReviewThread{ID: "thread-v", ContentID: "content-v"}
	s.put(appcontent.IllustrationRequest{
		ID: "req-v", ContentID: "content-v", ThreadID: "thread-v",
		Kind: appcontent.KindVideo, AssignedAgent: "Video Creator",
		Brief: "A 15s launch teaser.", Status: appcontent.IllustrationRequested,
	})
	prose := &fakeFulfiller{} // must NOT run for a video row
	media := &fakeFulfiller{deliverable: dispatch.Deliverable{AssetURL: "https://cdn/x/teaser.mp4"}}
	c := &Consumer{Store: s, Fulfiller: prose, MediaFulfiller: media, MaxRetries: 3, Log: logr.Discard()}

	c.pollOnce(context.Background())

	if media.calls != 1 {
		t.Errorf("video row must run the media fulfiller, calls = %d", media.calls)
	}
	if prose.calls != 0 {
		t.Errorf("prose fulfiller must not run for a video row, calls = %d", prose.calls)
	}
	if got := s.status("req-v"); got != appcontent.IllustrationDelivered {
		t.Fatalf("status = %q, want delivered", got)
	}

	// Unwired media path => video row parks (fail-closed), prose never runs.
	s2 := newFakeStore()
	s2.put(appcontent.IllustrationRequest{
		ID: "req-v2", ContentID: "content-v", Kind: appcontent.KindVideo,
		AssignedAgent: "Video Creator", Status: appcontent.IllustrationRequested,
	})
	parkProse := &fakeFulfiller{}
	newConsumer(s2, parkProse, 3).pollOnce(context.Background())
	if got := s2.status("req-v2"); got != appcontent.IllustrationRequested {
		t.Fatalf("unwired video row must stay requested (parked), got %q", got)
	}
	if parkProse.calls != 0 {
		t.Errorf("parked video row must not invoke the prose fulfiller, calls = %d", parkProse.calls)
	}
}

// TestPollOnce_DesignDataURLStoredAsBlob proves the ISI-8208 default path: the
// media actor's inline data: URL is decoded to a first-class blob (served by
// GET /v1/attachments/{id}) and stamped onto the request's asset field — the
// SAME field an agent-delivered design lands on (ISI-8207) — and the thread
// markdown image references the STABLE served URL, not the raw data URL.
func TestPollOnce_DesignDataURLStoredAsBlob(t *testing.T) {
	s := newFakeStore()
	s.threads["thread-9"] = appcontent.ReviewThread{ID: "thread-9", ContentID: "content-99"}
	s.put(appcontent.IllustrationRequest{
		ID: "req-x", ContentID: "content-99", ThreadID: "thread-9",
		Kind: appcontent.KindDesign, AssignedAgent: "Graphic Designer",
		Brief: "A hero banner.", Status: appcontent.IllustrationRequested,
	})
	// A valid 1x1 PNG as the default inline sink emits it.
	const png1x1 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
	media := &fakeFulfiller{deliverable: dispatch.Deliverable{AssetURL: "data:image/png;base64," + png1x1}}
	c := &Consumer{Store: s, Fulfiller: &fakeFulfiller{}, MediaFulfiller: media, MaxRetries: 3, Log: logr.Discard()}

	c.pollOnce(context.Background())

	if got := s.status("req-x"); got != appcontent.IllustrationDelivered {
		t.Fatalf("status = %q, want delivered", got)
	}
	att, ok := s.attachments["asset-req-x"]
	if !ok {
		t.Fatalf("want a stored blob keyed asset-req-x, got %v", s.attachments)
	}
	if att.ContentID != "content-99" || att.Mime != "image/png" || len(att.Bytes) == 0 {
		t.Errorf("stored attachment mismatch: %+v (bytes=%d)", att, len(att.Bytes))
	}
	if got := s.rows["req-x"].AssetURL; got != "/v1/attachments/asset-req-x" {
		t.Errorf("request row AssetURL = %q, want the served attachment URL", got)
	}
	if s.rows["req-x"].AssetMime != "image/png" {
		t.Errorf("request row AssetMime = %q, want image/png", s.rows["req-x"].AssetMime)
	}
	if len(s.messages) != 1 || s.messages[0].Body != "![illustration](/v1/attachments/asset-req-x)" {
		t.Errorf("thread body must reference the served URL, got %+v", s.messages)
	}
}

// reworkFulfiller returns a different asset URL on each call, modeling a
// designer that re-runs with the owner's feedback and produces a new image.
type reworkFulfiller struct {
	mu   sync.Mutex
	urls []string
}

func (f *reworkFulfiller) Fulfill(_ context.Context, _ dispatch.FulfillmentOrder) (dispatch.Deliverable, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	url := f.urls[0]
	if len(f.urls) > 1 {
		f.urls = f.urls[1:]
	}
	return dispatch.Deliverable{AssetURL: url}, nil
}

// TestPollOnce_RequestChangesReworkRoundTrip is the ISI-8230 WS1 KEY RISK: after
// an owner sends a DELIVERED design back for rework (delivered → requested, the
// store's RequestChanges), the fulfillment consumer must RE-CLAIM the row
// (atomic requested → in_progress, ClaimRequest's status guard) and the stale
// asset from the prior round must be OVERWRITTEN on re-delivery. It also proves
// the round-keyed message id posts a FRESH thread message per round rather than
// swallowing round 2 as a duplicate of round 0.
func TestPollOnce_RequestChangesReworkRoundTrip(t *testing.T) {
	s := newFakeStore()
	s.threads["thread-r"] = appcontent.ReviewThread{ID: "thread-r", ContentID: "content-rr"}
	s.put(appcontent.IllustrationRequest{
		ID: "req-rw", ContentID: "content-rr", ThreadID: "thread-r",
		Kind: appcontent.KindDesign, AssignedAgent: "Graphic Designer",
		Brief: "A hero banner.", Status: appcontent.IllustrationRequested,
	})
	media := &reworkFulfiller{urls: []string{"https://cdn/x/v1.png", "https://cdn/x/v2.png"}}
	c := &Consumer{Store: s, Fulfiller: &fakeFulfiller{}, MediaFulfiller: media, MaxRetries: 3, Log: logr.Discard()}

	// Round 1: the designer delivers v1.
	c.pollOnce(context.Background())
	if got := s.status("req-rw"); got != appcontent.IllustrationDelivered {
		t.Fatalf("round 1 status = %q, want delivered", got)
	}
	if got := s.rows["req-rw"].AssetURL; got != "https://cdn/x/v1.png" {
		t.Fatalf("round 1 asset = %q, want v1", got)
	}
	if len(s.messages) != 1 {
		t.Fatalf("round 1: want 1 thread message, got %d", len(s.messages))
	}

	// The owner requests changes: send the delivered row back to `requested` with
	// a feedback note (what the booth gate's RequestChanges does atomically).
	s.mu.Lock()
	r := s.rows["req-rw"]
	r.Status = appcontent.IllustrationRequested
	r.RevisionNotes = append(r.RevisionNotes, appcontent.RevisionNote{Note: "make it blue", By: "alice"})
	s.mu.Unlock()

	// Round 2: the consumer must re-claim the re-requested row and re-deliver.
	c.pollOnce(context.Background())
	if got := s.status("req-rw"); got != appcontent.IllustrationDelivered {
		t.Fatalf("round 2 status = %q, want delivered (row must be re-claimed)", got)
	}
	// The stale v1 asset is OVERWRITTEN by the rework's v2 asset.
	if got := s.rows["req-rw"].AssetURL; got != "https://cdn/x/v2.png" {
		t.Fatalf("round 2 asset = %q, want v2 (stale asset not overwritten)", got)
	}
	// A FRESH thread message for round 2 (round-keyed id), not swallowed as a dup.
	if len(s.messages) != 2 {
		t.Fatalf("round 2: want a 2nd distinct thread message, got %d", len(s.messages))
	}
	if s.messages[0].ID == s.messages[1].ID {
		t.Fatalf("round 2 message id collided with round 1: %q", s.messages[1].ID)
	}
	if s.messages[1].Body != "![illustration](https://cdn/x/v2.png)" {
		t.Fatalf("round 2 body = %q, want the v2 image", s.messages[1].Body)
	}
}

// TestPollOnce_DoubleClaimGuard proves AC1: a row already in_progress (claimed
// by a prior tick / another replica) is not re-dispatched — ClaimRequest's
// status predicate is the whole guard, no lock.
func TestPollOnce_DoubleClaimGuard(t *testing.T) {
	s := newFakeStore()
	s.put(appcontent.IllustrationRequest{
		ID: "req-7", ContentID: "content-1", Kind: appcontent.KindContent,
		AssignedAgent: "agent://writer", Status: appcontent.IllustrationInProgress,
	})
	f := &fakeFulfiller{deliverable: dispatch.Deliverable{Prose: "x"}}

	// pollOnce filters to requested, so an in_progress row is never listed; even
	// if it were, ClaimRequest would return claimed=false. Assert the fulfiller
	// never runs.
	newConsumer(s, f, 3).pollOnce(context.Background())
	if f.calls != 0 {
		t.Fatalf("an in_progress row must not be dispatched, calls = %d", f.calls)
	}
}

// TestStart_RespectsContextCancel proves AC7: Start returns (cleanly) when its
// context is cancelled, rather than blocking forever.
func TestStart_RespectsContextCancel(t *testing.T) {
	s := newFakeStore()
	f := &fakeFulfiller{}
	c := newConsumer(s, f, 3)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled

	done := make(chan error, 1)
	go func() { done <- c.Start(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start returned %v, want nil on ctx cancel", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not return after context cancellation")
	}
}

// TestConsumer_StartSignature is a compile-time guard that Consumer satisfies
// the controller-runtime Runnable shape (Start(ctx) error) main.go adds it as.
var _ interface {
	Start(context.Context) error
} = (*Consumer)(nil)

// concurrencyProbe is an S2 Fulfiller that records peak simultaneous Fulfill
// calls and per-request call counts (ISI-8422). It holds each call for `delay`
// so a drain of many rows genuinely overlaps, letting a test observe the pool's
// in-flight cap and prove no row is dispatched twice.
type concurrencyProbe struct {
	mu    sync.Mutex
	cur   int
	peak  int
	perID map[string]int
	delay time.Duration
}

func (p *concurrencyProbe) Fulfill(_ context.Context, order dispatch.FulfillmentOrder) (dispatch.Deliverable, error) {
	p.mu.Lock()
	p.cur++
	if p.cur > p.peak {
		p.peak = p.cur
	}
	if p.perID == nil {
		p.perID = map[string]int{}
	}
	p.perID[order.RequestID]++
	p.mu.Unlock()
	time.Sleep(p.delay)
	p.mu.Lock()
	p.cur--
	p.mu.Unlock()
	return dispatch.Deliverable{Prose: "ok"}, nil
}

// seedRequested puts n requested content-kind rows (no thread, so delivery is
// the simple no-post → delivered path) owned by `owner`, ids `<prefix>-<i>`.
func seedRequested(s *fakeStore, owner, prefix string, n int) {
	for i := 0; i < n; i++ {
		s.put(appcontent.IllustrationRequest{
			ID: fmt.Sprintf("%s-%d", prefix, i), ContentID: "content-1",
			OwnerSubject: owner, Kind: appcontent.KindContent,
			AssignedAgent: "agent://writer", Status: appcontent.IllustrationRequested,
		})
	}
}

// TestPollOnce_BoundedConcurrency proves the ISI-8422 core: a poll drains all
// rows concurrently but never runs more than Concurrency fulfillers at once (the
// pool size IS the concurrent-actor cap), and every row still reaches delivered.
func TestPollOnce_BoundedConcurrency(t *testing.T) {
	s := newFakeStore()
	const n, cap = 20, 4
	seedRequested(s, "alice", "req", n)
	p := &concurrencyProbe{delay: 5 * time.Millisecond}
	c := &Consumer{Store: s, Fulfiller: p, MaxRetries: 3, Concurrency: cap, Log: logr.Discard()}

	c.pollOnce(context.Background())

	if p.peak > cap {
		t.Fatalf("observed %d concurrent fulfillers, must not exceed Concurrency=%d", p.peak, cap)
	}
	if p.peak < 2 {
		t.Fatalf("peak concurrency = %d, expected the pool to run rows in parallel (>1)", p.peak)
	}
	if len(p.perID) != n {
		t.Fatalf("fulfilled %d distinct rows, want %d", len(p.perID), n)
	}
	for id, calls := range p.perID {
		if calls != 1 {
			t.Fatalf("row %s dispatched %d times, want exactly 1 (no double-dispatch)", id, calls)
		}
		if got := s.status(id); got != appcontent.IllustrationDelivered {
			t.Fatalf("row %s status = %q, want delivered", id, got)
		}
	}
}

// TestPollOnce_NoDoubleDispatchUnderReplicas proves the atomic claim holds under
// true concurrency: two consumers sharing one store poll the SAME queue at the
// same time (the two-replica / overlapping-tick case), yet each row is fulfilled
// exactly once. This is the claim-race acceptance.
func TestPollOnce_NoDoubleDispatchUnderReplicas(t *testing.T) {
	s := newFakeStore()
	const n = 30
	seedRequested(s, "alice", "rr", n)
	p := &concurrencyProbe{delay: 2 * time.Millisecond}
	mk := func() *Consumer {
		return &Consumer{Store: s, Fulfiller: p, MaxRetries: 3, Concurrency: 8, Log: logr.Discard()}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	for i := 0; i < 2; i++ {
		go func() { defer wg.Done(); mk().pollOnce(context.Background()) }()
	}
	wg.Wait()

	if len(p.perID) != n {
		t.Fatalf("fulfilled %d distinct rows, want %d", len(p.perID), n)
	}
	for id, calls := range p.perID {
		if calls != 1 {
			t.Fatalf("row %s dispatched %d times across replicas, want exactly 1", id, calls)
		}
	}
}

// TestFairOrder proves scope §3 fairness: a one-row owner is never starved behind
// a burst from another owner, and ordering is oldest-first (globally and within
// an owner).
func TestFairOrder(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(mins int) time.Time { return base.Add(time.Duration(mins) * time.Minute) }
	// alice bursts 5 rows (t=10..14); bob has one OLDER row (t=5).
	reqs := []appcontent.IllustrationRequest{
		{ID: "a4", OwnerSubject: "alice", CreatedAt: at(14)},
		{ID: "a0", OwnerSubject: "alice", CreatedAt: at(10)},
		{ID: "a2", OwnerSubject: "alice", CreatedAt: at(12)},
		{ID: "bob0", OwnerSubject: "bob", CreatedAt: at(5)},
		{ID: "a1", OwnerSubject: "alice", CreatedAt: at(11)},
		{ID: "a3", OwnerSubject: "alice", CreatedAt: at(13)},
	}
	got := fairOrder(reqs)

	if len(got) != len(reqs) {
		t.Fatalf("fairOrder dropped rows: got %d, want %d", len(got), len(reqs))
	}
	// bob's single older row leads (owners ordered by oldest pending row).
	if got[0].ID != "bob0" {
		t.Fatalf("globally-oldest row must lead, got %q", got[0].ID)
	}
	// bob is not starved: his only row is in the first round (position < number of owners = 2).
	bobPos := -1
	for i, r := range got {
		if r.ID == "bob0" {
			bobPos = i
		}
	}
	if bobPos >= 2 {
		t.Fatalf("one-row owner starved behind the burst: bob at position %d", bobPos)
	}
	// alice's rows stay oldest-first among themselves.
	var aliceOrder []string
	for _, r := range got {
		if r.OwnerSubject == "alice" {
			aliceOrder = append(aliceOrder, r.ID)
		}
	}
	want := []string{"a0", "a1", "a2", "a3", "a4"}
	for i := range want {
		if aliceOrder[i] != want[i] {
			t.Fatalf("alice rows not oldest-first: got %v, want %v", aliceOrder, want)
		}
	}
}
