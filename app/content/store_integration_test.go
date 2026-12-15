package content

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

// These exercise the real SQL, transactions, filters, and cascade deletes
// against a live Postgres. They run only when CONTENT_TEST_DSN is set (same
// discipline as PGVECTOR_TEST_DSN / REVIEW_TEST_DSN); the tables are plain —
// no vector extension — so CI points this at the same Postgres service.
func testStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("CONTENT_TEST_DSN")
	if dsn == "" {
		t.Skip("CONTENT_TEST_DSN not set; skipping content store integration test")
	}
	st, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		// Isolate runs: drop the booth schema so repeated runs start clean.
		_, _ = st.pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS booth CASCADE")
		st.Close()
	})
	return st
}

// TestDepositIdempotentPerOrigin proves a repeat recycle deposit for the same
// origin (GitHub's opened+labeled double-fire) REFRESHES the one draft rather
// than spawning a duplicate, and never regresses a human-advanced status.
func TestDepositIdempotentPerOrigin(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	origin := &Origin{Repo: "Org/Repo", Issue: 7}

	first, err := st.Deposit(ctx, DepositRequest{Owner: "system:recycle", Source: SourceRecycle, Title: "v1", BodyMD: "body one", Origin: origin, TargetRepo: "Org/Repo", TargetPath: "recycled/7-blog/index.md"})
	if err != nil {
		t.Fatalf("first deposit: %v", err)
	}
	// A human moves it along before the webhook redelivers.
	inReview := ContentInReview
	if _, err := st.Backfill(ctx, first.ID, BackfillRequest{Status: &inReview}); err != nil {
		t.Fatalf("advance status: %v", err)
	}

	second, err := st.Deposit(ctx, DepositRequest{Owner: "system:recycle", Source: SourceRecycle, Title: "v2", BodyMD: "body two", Origin: origin, TargetRepo: "Org/Repo", TargetPath: "recycled/7-blog/index.md"})
	if err != nil {
		t.Fatalf("second deposit: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("re-deposit spawned a duplicate: %s != %s", second.ID, first.ID)
	}
	if second.BodyMD != "body two" || second.Title != "v2" {
		t.Errorf("re-deposit did not refresh content: %+v", second)
	}
	if second.Status != ContentInReview {
		t.Errorf("re-deposit regressed status to %q, want in_review preserved", second.Status)
	}
	all, err := st.ListContents(ctx, "system:recycle")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("expected exactly one draft for the origin, got %d", len(all))
	}

	// A DIFFERENT origin is a distinct draft.
	other, err := st.Deposit(ctx, DepositRequest{Owner: "system:recycle", Source: SourceRecycle, Title: "o", BodyMD: "b", Origin: &Origin{Repo: "Org/Repo", Issue: 8}})
	if err != nil {
		t.Fatalf("other-origin deposit: %v", err)
	}
	if other.ID == first.ID {
		t.Fatalf("different origin must be a distinct draft")
	}
}

// TestDepositDistinctFormatsOneIssue proves ISI-8124: one issue labelled for two
// formats (recycle:blog + recycle:short) deposits twice with the same repo#issue
// but different format and yields TWO coexisting drafts, while a redelivery of
// the SAME format still dedups onto its own draft.
func TestDepositDistinctFormatsOneIssue(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	blog, err := st.Deposit(ctx, DepositRequest{Owner: "system:recycle", Source: SourceRecycle, Title: "the blog", BodyMD: "blog body", Origin: &Origin{Repo: "Org/Data", Issue: 9, Format: "blog"}})
	if err != nil {
		t.Fatalf("blog deposit: %v", err)
	}
	short, err := st.Deposit(ctx, DepositRequest{Owner: "system:recycle", Source: SourceRecycle, Title: "the short", BodyMD: "short body", Origin: &Origin{Repo: "Org/Data", Issue: 9, Format: "short"}})
	if err != nil {
		t.Fatalf("short deposit: %v", err)
	}
	if blog.ID == short.ID {
		t.Fatalf("blog and short collapsed to one draft: %s", blog.ID)
	}
	all, err := st.ListContents(ctx, "system:recycle")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("one issue, two formats: expected 2 drafts, got %d", len(all))
	}

	// A redelivery of the SAME format (GitHub's opened+labeled double-fire) must
	// still dedup onto that format's draft, not spawn a third.
	blogAgain, err := st.Deposit(ctx, DepositRequest{Owner: "system:recycle", Source: SourceRecycle, Title: "the blog v2", BodyMD: "blog body v2", Origin: &Origin{Repo: "Org/Data", Issue: 9, Format: "blog"}})
	if err != nil {
		t.Fatalf("blog redelivery: %v", err)
	}
	if blogAgain.ID != blog.ID {
		t.Fatalf("same-format redelivery spawned a duplicate: %s != %s", blogAgain.ID, blog.ID)
	}
	if blogAgain.BodyMD != "blog body v2" {
		t.Errorf("same-format redelivery did not refresh the blog draft: %+v", blogAgain)
	}
	if again, _ := st.ListContents(ctx, "system:recycle"); len(again) != 2 {
		t.Fatalf("same-format redelivery changed the draft count to %d, want 2", len(again))
	}
	// The format round-trips so the dedup key survives a read.
	if blogAgain.Origin == nil || blogAgain.Origin.Format != "blog" {
		t.Errorf("origin format did not round-trip: %+v", blogAgain.Origin)
	}
}

func TestStore_ContentLifecycle(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	c := Content{ID: "c1", OwnerSubject: "alice", Title: "T", BodyMD: "b", Status: ContentDraft}
	if err := st.InsertContent(ctx, c); err != nil {
		t.Fatalf("insert: %v", err)
	}
	// Open is idempotent (schema IF NOT EXISTS) — reopening must not fail.
	if _, err := Open(ctx, os.Getenv("CONTENT_TEST_DSN")); err != nil {
		t.Fatalf("reopen: %v", err)
	}

	got, err := st.GetContent(ctx, "c1")
	if err != nil || got.Title != "T" {
		t.Fatalf("get: %v %+v", err, got)
	}
	// Back-compat (ISI-7968): a row inserted without a source reads back as
	// manual with no provenance/target/findings.
	if got.Source != SourceManual || got.Origin != nil || got.PRURL != "" || got.ScrubFindings != nil {
		t.Fatalf("back-compat defaults wrong: %+v", got)
	}
	if _, err := st.GetContent(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("missing: want ErrNotFound, got %v", err)
	}

	// Recycle row with the full ISI-7968 field set round-trips through SQL
	// (origin flattened columns, target, published status, scrub JSONB, PR URL).
	rec := Content{
		ID: "rec1", OwnerSubject: "alice", Title: "R", BodyMD: "b", Status: ContentDraft,
		Source: SourceRecycle, Origin: &Origin{Repo: "Org/Repo", Issue: 7},
		TargetRepo: "Org/Content", TargetPath: "p.md",
		BranchPrefix: "devrel/", BaseBranch: "develop", // ISI-8066: route branch config round-trips
	}
	if err := st.InsertContent(ctx, rec); err != nil {
		t.Fatalf("insert recycle: %v", err)
	}
	pr := "https://github.com/Org/Content/pull/1"
	pub := ContentPublished
	recUpd, err := st.UpdateContent(ctx, "rec1", ContentPatch{
		Status:        &pub,
		ScrubFindings: []ScrubFinding{{Rule: "aws-key", Severity: "block"}},
		PRURL:         &pr,
	})
	if err != nil {
		t.Fatalf("update recycle: %v", err)
	}
	if recUpd.Source != SourceRecycle || recUpd.Origin == nil || recUpd.Origin.Issue != 7 ||
		recUpd.Status != ContentPublished || recUpd.PRURL != pr ||
		len(recUpd.ScrubFindings) != 1 || recUpd.ScrubFindings[0].Rule != "aws-key" ||
		recUpd.TargetPath != "p.md" || recUpd.BranchPrefix != "devrel/" || recUpd.BaseBranch != "develop" {
		t.Fatalf("recycle round-trip wrong: %+v", recUpd)
	}
	if err := st.DeleteContent(ctx, "rec1"); err != nil {
		t.Fatalf("delete recycle: %v", err)
	}

	if err := st.InsertContent(ctx, Content{ID: "c2", OwnerSubject: "bob", Title: "B"}); err != nil {
		t.Fatal(err)
	}
	aliceRows, err := st.ListContents(ctx, "alice")
	if err != nil || len(aliceRows) != 1 {
		t.Fatalf("list filtered: %v %+v", err, aliceRows)
	}
	allRows, err := st.ListContents(ctx, "")
	if err != nil || len(allRows) != 2 {
		t.Fatalf("list all: %v %+v", err, allRows)
	}

	newTitle := "T2"
	review := ContentInReview
	upd, err := st.UpdateContent(ctx, "c1", ContentPatch{Title: &newTitle, Status: &review})
	if err != nil || upd.Title != "T2" || upd.Status != review {
		t.Fatalf("update: %v %+v", err, upd)
	}
}

func TestStore_CommentsAndThreads(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	if err := st.InsertContent(ctx, Content{ID: "c1", OwnerSubject: "alice", Title: "T"}); err != nil {
		t.Fatal(err)
	}

	cm := Comment{ID: "m1", ContentID: "c1", AuthorSubject: "alice", Body: "x", Anchor: Anchor{Start: 0, End: 2, Quote: "xx"}}
	if err := st.InsertComment(ctx, cm); err != nil {
		t.Fatalf("insert comment: %v", err)
	}
	cms, err := st.ListComments(ctx, "c1")
	if err != nil || len(cms) != 1 || cms[0].Anchor.End != 2 {
		t.Fatalf("list comments: %v %+v", err, cms)
	}

	th := ReviewThread{ID: "t1", ContentID: "c1", Subject: "s", Status: ThreadOpen, CreatedBy: "alice"}
	first := ReviewMessage{ID: "g1", ThreadID: "t1", AuthorSubject: "alice", Body: "first"}
	if err := st.InsertThread(ctx, th, first); err != nil {
		t.Fatalf("insert thread: %v", err)
	}
	// An agent-authored deliverable (ISI-7820 result callback) round-trips its
	// is_agent flag.
	if err := st.InsertMessage(ctx, ReviewMessage{ID: "g2", ThreadID: "t1", AuthorSubject: "Graphic Designer", Body: "reply", IsAgent: true}); err != nil {
		t.Fatalf("insert message: %v", err)
	}
	threads, err := st.ListThreads(ctx, "c1")
	if err != nil || len(threads) != 1 || len(threads[0].Messages) != 2 {
		t.Fatalf("list threads: %v %+v", err, threads)
	}
	msgs := threads[0].Messages
	if msgs[0].IsAgent {
		t.Fatalf("human opening message flagged is_agent: %+v", msgs[0])
	}
	if !msgs[1].IsAgent {
		t.Fatalf("agent reply missing is_agent: %+v", msgs[1])
	}
	// Re-inserting the same message id is a no-op (ON CONFLICT DO NOTHING) — the
	// idempotency the ISI-7820 deliverable callback relies on for safe retries.
	if err := st.InsertMessage(ctx, ReviewMessage{ID: "g2", ThreadID: "t1", AuthorSubject: "Graphic Designer", Body: "dup", IsAgent: true}); err != nil {
		t.Fatalf("idempotent reinsert: %v", err)
	}
	if again, _ := st.ListThreads(ctx, "c1"); len(again[0].Messages) != 2 {
		t.Fatalf("duplicate message id created a second row: %d", len(again[0].Messages))
	}
	if err := st.SetThreadStatus(ctx, "t1", ThreadResolved); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	got, err := st.GetThread(ctx, "t1")
	if err != nil || got.Status != ThreadResolved {
		t.Fatalf("get thread: %v %+v", err, got)
	}
	// ISI-8307: GetThread must hydrate messages (not leave Messages nil →
	// JSON null → Review-tab null.map crash). The create/reply/resolve store
	// responses are built from GetThread.
	if len(got.Messages) != 2 {
		t.Fatalf("GetThread should hydrate messages, got %d: %+v", len(got.Messages), got.Messages)
	}
}

func TestStore_IllustrationRequests(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	if err := st.InsertContent(ctx, Content{ID: "c1", OwnerSubject: "alice", Title: "T"}); err != nil {
		t.Fatal(err)
	}

	// r1 is a thread-linked content request (ISI-7820): kind + thread_id must
	// round-trip.
	if err := st.InsertThread(ctx, ReviewThread{ID: "t1", ContentID: "c1", Subject: "s", Status: ThreadOpen, CreatedBy: "alice"},
		ReviewMessage{ID: "g1", ThreadID: "t1", AuthorSubject: "alice", Body: "@DevRel Writer expand"}); err != nil {
		t.Fatalf("insert thread: %v", err)
	}
	r := IllustrationRequest{
		ID: "r1", ContentID: "c1", OwnerSubject: "alice",
		AssignedAgent: DefaultAssigneeAgent, Kind: KindContent, Status: IllustrationRequested,
		Brief: "hero", Anchor: &Anchor{Start: 1, End: 4}, ThreadID: "t1",
	}
	if err := st.InsertIllustrationRequest(ctx, r); err != nil {
		t.Fatalf("insert: %v", err)
	}
	// r2 omits Kind — the store must default it to design (back-compat).
	if err := st.InsertIllustrationRequest(ctx, IllustrationRequest{
		ID: "r2", ContentID: "c1", OwnerSubject: "bob", AssignedAgent: "agent-x",
		Status: IllustrationRequested, Brief: "second",
	}); err != nil {
		t.Fatal(err)
	}

	got, err := st.GetIllustrationRequest(ctx, "r1")
	if err != nil || got.Anchor == nil || got.Anchor.Start != 1 {
		t.Fatalf("get (anchor round-trip): %v %+v", err, got)
	}
	if got.Kind != KindContent || got.ThreadID != "t1" {
		t.Fatalf("kind/thread round-trip: %+v", got)
	}
	if r2, err := st.GetIllustrationRequest(ctx, "r2"); err != nil || r2.Kind != KindDesign {
		t.Fatalf("default kind: want design, got %+v (%v)", r2, err)
	}
	if _, err := st.GetIllustrationRequest(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("missing: want ErrNotFound, got %v", err)
	}

	// Work-queue visibility: alice sees r1 (own) but not r2.
	vis, err := st.ListIllustrationRequests(ctx, RequestFilter{VisibleTo: "alice"})
	if err != nil || len(vis) != 1 || vis[0].ID != "r1" {
		t.Fatalf("visible-to: %v %+v", err, vis)
	}
	// Assignee queue.
	queue, err := st.ListIllustrationRequests(ctx, RequestFilter{Assignee: DefaultAssigneeAgent})
	if err != nil || len(queue) != 1 || queue[0].ID != "r1" {
		t.Fatalf("assignee queue: %v %+v", err, queue)
	}
	// Owner + status filters compose.
	delivered := IllustrationDelivered
	if _, err := st.UpdateIllustrationRequest(ctx, "r1", &delivered, nil); err != nil {
		t.Fatalf("update: %v", err)
	}
	byStatus, err := st.ListIllustrationRequests(ctx, RequestFilter{Owner: "alice", Status: delivered})
	if err != nil || len(byStatus) != 1 {
		t.Fatalf("owner+status: %v %+v", err, byStatus)
	}

	// Deleting the content cascades comments, threads, and requests.
	if err := st.DeleteContent(ctx, "c1"); err != nil {
		t.Fatalf("delete content: %v", err)
	}
	if _, err := st.GetIllustrationRequest(ctx, "r1"); err != ErrNotFound {
		t.Fatalf("cascade: want ErrNotFound, got %v", err)
	}
	if err := st.DeleteContent(ctx, "c1"); err != ErrNotFound {
		t.Fatalf("double delete: want ErrNotFound, got %v", err)
	}
}

// TestStore_FulfillmentClaimRetry exercises the ISI-8133 S1 fulfillment data
// layer: atomic claim (only one of N concurrent claims wins), capped retry via
// RequeueWithRetry, the cap→failed transition, status-guarded MarkDelivered,
// and the invariant that terminal (failed/delivered) or non-requested rows are
// never re-claimed (AC6).
func TestStore_FulfillmentClaimRetry(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	if err := st.InsertContent(ctx, Content{ID: "c1", OwnerSubject: "alice", Title: "T"}); err != nil {
		t.Fatal(err)
	}
	mk := func(id string) {
		t.Helper()
		if err := st.InsertIllustrationRequest(ctx, IllustrationRequest{
			ID: id, ContentID: "c1", OwnerSubject: "alice", AssignedAgent: "Content Writer",
			Kind: KindContent, Status: IllustrationRequested, Brief: "b",
		}); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}

	// --- Atomic claim: N concurrent claims, exactly one wins. ---
	mk("claim")
	const n = 8
	var wg sync.WaitGroup
	results := make([]bool, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = st.ClaimRequest(ctx, "claim")
		}(i)
	}
	close(start)
	wg.Wait()
	won := 0
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("concurrent claim %d: %v", i, errs[i])
		}
		if results[i] {
			won++
		}
	}
	if won != 1 {
		t.Fatalf("concurrent double-claim: want exactly 1 winner, got %d", won)
	}
	// The row is now in_progress and cannot be re-claimed.
	if claimed, err := st.ClaimRequest(ctx, "claim"); err != nil || claimed {
		t.Fatalf("re-claim of in_progress row: claimed=%v err=%v, want false/nil", claimed, err)
	}

	// --- Retry up to the cap, then →failed. maxRetries=2. ---
	mk("retry")
	const maxRetries = 2
	for attempt := 1; attempt <= maxRetries; attempt++ {
		if ok, err := st.ClaimRequest(ctx, "retry"); err != nil || !ok {
			t.Fatalf("retry claim attempt %d: ok=%v err=%v", attempt, ok, err)
		}
		status, err := st.RequeueWithRetry(ctx, "retry", fmt.Sprintf("boom %d", attempt), maxRetries)
		if err != nil {
			t.Fatalf("requeue attempt %d: %v", attempt, err)
		}
		if status != IllustrationRequested {
			t.Fatalf("requeue attempt %d: status=%q want requested", attempt, status)
		}
		got, err := st.GetIllustrationRequest(ctx, "retry")
		if err != nil {
			t.Fatal(err)
		}
		if got.RetryCount != attempt {
			t.Fatalf("retry attempt %d: retry_count=%d want %d", attempt, got.RetryCount, attempt)
		}
		if got.LastError != fmt.Sprintf("boom %d", attempt) {
			t.Fatalf("retry attempt %d: last_error=%q", attempt, got.LastError)
		}
		if got.Status != IllustrationRequested {
			t.Fatalf("retry attempt %d: row status=%q want requested", attempt, got.Status)
		}
	}
	// One more failure with retry_count == maxRetries: cap → failed.
	if ok, err := st.ClaimRequest(ctx, "retry"); err != nil || !ok {
		t.Fatalf("cap claim: ok=%v err=%v", ok, err)
	}
	status, err := st.RequeueWithRetry(ctx, "retry", "final", maxRetries)
	if err != nil {
		t.Fatalf("cap requeue: %v", err)
	}
	if status != IllustrationFailed {
		t.Fatalf("cap requeue: status=%q want failed", status)
	}
	failed, err := st.GetIllustrationRequest(ctx, "retry")
	if err != nil {
		t.Fatal(err)
	}
	if failed.Status != IllustrationFailed || failed.LastError != "final" || failed.RetryCount != maxRetries {
		t.Fatalf("failed row: %+v", failed)
	}
	// A failed row is terminal: never re-claimed.
	if claimed, err := st.ClaimRequest(ctx, "retry"); err != nil || claimed {
		t.Fatalf("re-claim of failed row: claimed=%v err=%v, want false/nil", claimed, err)
	}

	// --- MarkDelivered is status-guarded in_progress → delivered. ---
	mk("deliver")
	// Still requested (not claimed): mark-delivered must not fire.
	if ok, err := st.MarkDelivered(ctx, "deliver"); err != nil || ok {
		t.Fatalf("mark-delivered of requested row: ok=%v err=%v, want false/nil", ok, err)
	}
	if ok, err := st.ClaimRequest(ctx, "deliver"); err != nil || !ok {
		t.Fatalf("deliver claim: ok=%v err=%v", ok, err)
	}
	if ok, err := st.MarkDelivered(ctx, "deliver"); err != nil || !ok {
		t.Fatalf("mark-delivered: ok=%v err=%v, want true/nil", ok, err)
	}
	// A delivered row is terminal: never re-claimed, and a second deliver is a no-op.
	if claimed, err := st.ClaimRequest(ctx, "deliver"); err != nil || claimed {
		t.Fatalf("re-claim of delivered row: claimed=%v err=%v, want false/nil", claimed, err)
	}
	if ok, err := st.MarkDelivered(ctx, "deliver"); err != nil || ok {
		t.Fatalf("double mark-delivered: ok=%v err=%v, want false/nil", ok, err)
	}

	// --- RequeueWithRetry refuses a row not in_progress (guarded). ---
	mk("guard")
	if _, err := st.RequeueWithRetry(ctx, "guard", "x", 3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("requeue of requested row: err=%v want ErrNotFound", err)
	}
}

// TestStore_ReworkResetsRetryBudget is the ISI-8295 reliability regression:
// retry_count only ever increments (RequeueWithRetry), so a rework round that
// re-enters `requested` MUST reset the budget to 0 — otherwise a prior round's
// accrued retries carry over and one transient failure in a later round silently
// exhausts the budget and flips the row to `failed`. All three re-entry paths
// reset: RequestChanges and RequeueByComment (delivered→requested) and
// UpdateIllustrationRequest (→requested).
func TestStore_ReworkResetsRetryBudget(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	if err := st.InsertContent(ctx, Content{ID: "c1", OwnerSubject: "alice", Title: "T"}); err != nil {
		t.Fatal(err)
	}
	mk := func(id string) {
		t.Helper()
		if err := st.InsertIllustrationRequest(ctx, IllustrationRequest{
			ID: id, ContentID: "c1", OwnerSubject: "alice", AssignedAgent: "Graphic Designer",
			Kind: KindDesign, Status: IllustrationRequested, Brief: "b",
		}); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	const maxRetries = 2
	// burnBudget claims and requeue-fails `id` right up to the cap (retry_count ==
	// maxRetries), leaving it in `requested` — the exact "exhausted a prior round"
	// state that the reset must clear.
	burnBudget := func(id string) {
		t.Helper()
		for attempt := 1; attempt <= maxRetries; attempt++ {
			if ok, err := st.ClaimRequest(ctx, id); err != nil || !ok {
				t.Fatalf("burn claim %s attempt %d: ok=%v err=%v", id, attempt, ok, err)
			}
			if _, err := st.RequeueWithRetry(ctx, id, "flaky", maxRetries); err != nil {
				t.Fatalf("burn requeue %s attempt %d: %v", id, attempt, err)
			}
		}
		got, err := st.GetIllustrationRequest(ctx, id)
		if err != nil || got.RetryCount != maxRetries {
			t.Fatalf("burn %s: retry_count=%d want %d (%v)", id, got.RetryCount, maxRetries, err)
		}
	}

	// --- Path 1: RequestChanges (delivered→requested) resets the budget. ---
	mk("rc")
	burnBudget("rc")
	// Deliver the (now at-cap) row, then the owner sends it back for rework.
	if ok, err := st.ClaimRequest(ctx, "rc"); err != nil || !ok {
		t.Fatalf("rc deliver claim: ok=%v err=%v", ok, err)
	}
	if ok, err := st.MarkDelivered(ctx, "rc"); err != nil || !ok {
		t.Fatalf("rc mark-delivered: ok=%v err=%v", ok, err)
	}
	if fired, err := st.RequestChanges(ctx, "rc", RevisionNote{Note: "make it pop", By: "alice", At: time.Unix(1, 0).UTC()}); err != nil || !fired {
		t.Fatalf("request-changes: fired=%v err=%v", fired, err)
	}
	got, err := st.GetIllustrationRequest(ctx, "rc")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != IllustrationRequested || got.RetryCount != 0 {
		t.Fatalf("after request-changes: status=%q retry_count=%d want requested/0", got.Status, got.RetryCount)
	}
	if len(got.RevisionNotes) != 1 {
		t.Fatalf("request-changes should append one note, got %d", len(got.RevisionNotes))
	}
	// The fresh budget survives a full retry round: maxRetries failures stay
	// `requested` (would have hit the cap→failed without the reset).
	for attempt := 1; attempt <= maxRetries; attempt++ {
		if ok, err := st.ClaimRequest(ctx, "rc"); err != nil || !ok {
			t.Fatalf("round-2 claim attempt %d: ok=%v err=%v", attempt, ok, err)
		}
		status, err := st.RequeueWithRetry(ctx, "rc", "round2", maxRetries)
		if err != nil {
			t.Fatalf("round-2 requeue attempt %d: %v", attempt, err)
		}
		if status != IllustrationRequested {
			t.Fatalf("round-2 attempt %d: status=%q want requested (budget not reset?)", attempt, status)
		}
	}

	// --- Path 2: UpdateIllustrationRequest (→requested) resets the budget. ---
	mk("upd")
	burnBudget("upd")
	requested := IllustrationRequested
	if _, err := st.UpdateIllustrationRequest(ctx, "upd", &requested, nil); err != nil {
		t.Fatalf("update→requested: %v", err)
	}
	if got, err := st.GetIllustrationRequest(ctx, "upd"); err != nil || got.RetryCount != 0 {
		t.Fatalf("update→requested should reset retry_count to 0, got %d (%v)", got.RetryCount, err)
	}
	// A non-`requested` target must NOT touch retry_count.
	mk("keep")
	burnBudget("keep")
	cancelled := IllustrationCancelled
	if _, err := st.UpdateIllustrationRequest(ctx, "keep", &cancelled, nil); err != nil {
		t.Fatalf("update→cancelled: %v", err)
	}
	if got, err := st.GetIllustrationRequest(ctx, "keep"); err != nil || got.RetryCount != maxRetries {
		t.Fatalf("update→cancelled must preserve retry_count=%d, got %d (%v)", maxRetries, got.RetryCount, err)
	}

	// --- Path 3: RequeueByComment (comment-reopen, ISI-8262) resets too. ---
	if err := st.InsertComment(ctx, Comment{ID: "cm", ContentID: "c1", AuthorSubject: "alice", Body: "reopen"}); err != nil {
		t.Fatalf("insert comment: %v", err)
	}
	if err := st.InsertIllustrationRequest(ctx, IllustrationRequest{
		ID: "byc", ContentID: "c1", OwnerSubject: "alice", AssignedAgent: "Graphic Designer",
		Kind: KindDesign, Status: IllustrationRequested, Brief: "b", CommentID: "cm",
	}); err != nil {
		t.Fatalf("insert byc: %v", err)
	}
	burnBudget("byc")
	if ok, err := st.ClaimRequest(ctx, "byc"); err != nil || !ok {
		t.Fatalf("byc deliver claim: ok=%v err=%v", ok, err)
	}
	if ok, err := st.MarkDelivered(ctx, "byc"); err != nil || !ok {
		t.Fatalf("byc mark-delivered: ok=%v err=%v", ok, err)
	}
	if fired, err := st.RequeueByComment(ctx, "cm", RevisionNote{Note: "redo", By: "alice", At: time.Unix(2, 0).UTC()}); err != nil || !fired {
		t.Fatalf("requeue-by-comment: fired=%v err=%v", fired, err)
	}
	if got, err := st.GetIllustrationRequest(ctx, "byc"); err != nil || got.Status != IllustrationRequested || got.RetryCount != 0 {
		t.Fatalf("after requeue-by-comment: status=%q retry_count=%d want requested/0 (%v)", got.Status, got.RetryCount, err)
	}
}

// TestPipelineRunLifecycle exercises the ISI-8063 run store against live SQL:
// UPSERT on (repo, issue) refreshes one row (never duplicates), ListRuns
// honours the owner filter, and DeleteRun clears the record a deposit retires.
func TestPipelineRunLifecycle(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	if err := st.UpsertRun(ctx, RunRecord{Repo: "Org/Repo", Issue: 9, State: RunRunning, OwnerSubject: "system:recycle"}); err != nil {
		t.Fatalf("upsert running: %v", err)
	}
	// Same origin, new state: UPSERT must refresh in place, not duplicate.
	if err := st.UpsertRun(ctx, RunRecord{Repo: "Org/Repo", Issue: 9, State: RunFailed, Stage: "writing the blog draft", Error: "gateway 500", OwnerSubject: "system:recycle"}); err != nil {
		t.Fatalf("upsert failed: %v", err)
	}
	// A second origin owned by a DevRel, to prove the owner filter.
	if err := st.UpsertRun(ctx, RunRecord{Repo: "Org/Repo", Issue: 10, State: RunFailed, OwnerSubject: "alice"}); err != nil {
		t.Fatalf("upsert alice: %v", err)
	}

	all, err := st.ListRuns(ctx, "")
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("UPSERT should hold one row per origin, got %d: %+v", len(all), all)
	}

	sysRuns, err := st.ListRuns(ctx, "system:recycle")
	if err != nil {
		t.Fatalf("list owner: %v", err)
	}
	if len(sysRuns) != 1 {
		t.Fatalf("owner filter: want 1, got %d", len(sysRuns))
	}
	got := sysRuns[0]
	if got.Issue != 9 || got.State != RunFailed || got.Stage != "writing the blog draft" || got.Error != "gateway 500" {
		t.Fatalf("refreshed row not read back: %+v", got)
	}

	if err := st.DeleteRun(ctx, "Org/Repo", 9); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if left, _ := st.ListRuns(ctx, ""); len(left) != 1 {
		t.Fatalf("delete should retire exactly the one origin, got %+v", left)
	}
	// Deleting a non-existent origin is a no-op, never an error.
	if err := st.DeleteRun(ctx, "Org/Repo", 9); err != nil {
		t.Fatalf("idempotent delete: %v", err)
	}
}

// TestUpsertRunRejectsBadInput covers the input invariants, which fail before
// any DB call, so this runs even without CONTENT_TEST_DSN.
func TestUpsertRunRejectsBadInput(t *testing.T) {
	s := &Store{}
	ctx := context.Background()
	cases := []RunRecord{
		{Issue: 1, State: RunRunning},                   // empty repo
		{Repo: "o/r", State: RunRunning},                // zero issue
		{Repo: "o/r", Issue: 1, State: RunState("huh")}, // unknown state
	}
	for _, rec := range cases {
		if err := s.UpsertRun(ctx, rec); !errors.Is(err, ErrBadRequest) {
			t.Errorf("UpsertRun(%+v) err = %v, want ErrBadRequest", rec, err)
		}
	}
}

// TestStore_Revisions proves the ISI-8179 S1 capture + restore + CAS behavior
// against real SQL: a baseline at create, exactly one new revision per real
// body change (none for a no-op save), a non-destructive restore that adds a
// new head equal to the restored snapshot, and that a body-changing update
// under a stale CAS guard is ErrConflict and captures NO revision.
func TestStore_Revisions(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	if err := st.InsertContent(ctx, Content{ID: "r1", OwnerSubject: "alice", Title: "T", BodyMD: "v0"}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	// Baseline rev 0 seeded at create.
	revs, err := st.ListRevisions(ctx, "r1")
	if err != nil || len(revs) != 1 || revs[0].RevisionNo != 0 || revs[0].AuthorSubject != "alice" {
		t.Fatalf("baseline: %v %+v", err, revs)
	}
	// ListRevisions is metadata-only (no body).
	if revs[0].BodyMD != "" {
		t.Fatalf("ListRevisions must omit body, got %q", revs[0].BodyMD)
	}

	// No-op save (title only): no new revision.
	nt := "T2"
	if _, err := st.UpdateContent(ctx, "r1", ContentPatch{Title: &nt}); err != nil {
		t.Fatalf("title update: %v", err)
	}
	// A save that sets BodyMD to the SAME value is also a no-op.
	same := "v0"
	if _, err := st.UpdateContent(ctx, "r1", ContentPatch{BodyMD: &same}); err != nil {
		t.Fatalf("same-body update: %v", err)
	}
	if revs, _ := st.ListRevisions(ctx, "r1"); len(revs) != 1 {
		t.Fatalf("no-op saves must not capture, got %d", len(revs))
	}

	// Real body change: one new revision (rev 1), attributed + parented.
	v1 := "v1"
	if _, err := st.UpdateContent(ctx, "r1", ContentPatch{BodyMD: &v1, Author: "alice", AuthorRole: "devrel"}); err != nil {
		t.Fatalf("body update: %v", err)
	}
	revs, _ = st.ListRevisions(ctx, "r1")
	if len(revs) != 2 || revs[0].RevisionNo != 1 || revs[0].AuthorSubject != "alice" || revs[0].ParentRevisionID == "" {
		t.Fatalf("one edit -> rev 1 parented: %+v", revs)
	}
	got1, err := st.GetRevision(ctx, "r1", 1)
	if err != nil || got1.BodyMD != "v1" {
		t.Fatalf("GetRevision(1): %v %q", err, got1.BodyMD)
	}
	if _, err := st.GetRevision(ctx, "r1", 99); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetRevision(missing): want ErrNotFound, got %v", err)
	}

	// Restore rev 0 via the normal edit path: new head rev 2 == v0, history kept.
	rev0, _ := st.GetRevision(ctx, "r1", 0)
	restoreSummary := "Restore of revision 0"
	out, err := st.UpdateContent(ctx, "r1", ContentPatch{BodyMD: &rev0.BodyMD, Author: "alice", Summary: &restoreSummary})
	if err != nil || out.BodyMD != "v0" {
		t.Fatalf("restore: %v %q", err, out.BodyMD)
	}
	revs, _ = st.ListRevisions(ctx, "r1")
	if len(revs) != 3 || revs[0].RevisionNo != 2 || revs[0].Summary != restoreSummary {
		t.Fatalf("restore head: %+v", revs)
	}
	head, _ := st.GetRevision(ctx, "r1", 2)
	if head.BodyMD != "v0" {
		t.Fatalf("restored head body: %q", head.BodyMD)
	}

	// CAS boundary: a body-changing update under a STALE updated_at is
	// ErrConflict and captures no revision.
	cur, _ := st.GetContent(ctx, "r1")
	stale := cur.UpdatedAt.Add(-time.Hour)
	v3 := "v3"
	if _, err := st.UpdateContent(ctx, "r1", ContentPatch{BodyMD: &v3, Author: "alice", ExpectUpdatedAt: &stale}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale CAS: want ErrConflict, got %v", err)
	}
	if revs, _ := st.ListRevisions(ctx, "r1"); len(revs) != 3 {
		t.Fatalf("conflicted edit must not capture a revision, got %d", len(revs))
	}

	// Legacy row (no baseline) gets one lazily seeded on first body change.
	if _, err := st.pool.Exec(ctx, `INSERT INTO booth.contents (id, owner_subject, title, body_md) VALUES ('legacy','bob','L','old')`); err != nil {
		t.Fatalf("legacy insert: %v", err)
	}
	if _, err := st.pool.Exec(ctx, `DELETE FROM booth.content_revisions WHERE content_id='legacy'`); err != nil {
		t.Fatalf("legacy strip: %v", err)
	}
	ln := "new"
	if _, err := st.UpdateContent(ctx, "legacy", ContentPatch{BodyMD: &ln, Author: "bob"}); err != nil {
		t.Fatalf("legacy edit: %v", err)
	}
	lrevs, _ := st.ListRevisions(ctx, "legacy")
	if len(lrevs) != 2 || lrevs[1].BodyMD != "" { // metadata-only list; two rows: baseline(old)+head(new)
		t.Fatalf("legacy baseline seed: %+v", lrevs)
	}
	if b0, _ := st.GetRevision(ctx, "legacy", 0); b0.BodyMD != "old" {
		t.Fatalf("legacy baseline body: %q", b0.BodyMD)
	}
}

// TestStore_ActiveRunsSummary exercises the ISI-8310 aggregate against real SQL:
// the single grouped query counts only in-flight runs (requested/in_progress),
// splits them by phase per content, scopes by content owner, and rolls up the
// tenant-wide totals + live-doc list. Settled rows (delivered/…) never count.
func TestStore_ActiveRunsSummary(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	if err := st.InsertContent(ctx, Content{ID: "ca", OwnerSubject: "alice", Title: "Alice Doc"}); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertContent(ctx, Content{ID: "cb", OwnerSubject: "bob", Title: "Bob Doc"}); err != nil {
		t.Fatal(err)
	}
	mk := func(id, content, owner string, status IllustrationStatus) {
		t.Helper()
		if err := st.InsertIllustrationRequest(ctx, IllustrationRequest{
			ID: id, ContentID: content, OwnerSubject: owner, AssignedAgent: "Content Writer",
			Kind: KindContent, Status: status, Brief: "b",
		}); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	// ca: 2 queued + 1 running = 3 active. cb: 1 running. A delivered row on ca
	// must be ignored.
	mk("a1", "ca", "alice", IllustrationRequested)
	mk("a2", "ca", "alice", IllustrationRequested)
	mk("a3", "ca", "alice", IllustrationInProgress)
	mk("a4", "ca", "alice", IllustrationDelivered) // settled — excluded
	mk("b1", "cb", "bob", IllustrationInProgress)

	// Tenant-wide (owner filter ""): both docs, totals rolled up.
	all, err := st.ActiveRunsSummary(ctx, "")
	if err != nil {
		t.Fatalf("summary all: %v", err)
	}
	if all.Total != 4 || all.Queued != 2 || all.Running != 2 {
		t.Fatalf("tenant totals = {total:%d queued:%d running:%d}, want {4 2 2}", all.Total, all.Queued, all.Running)
	}
	if len(all.Docs) != 2 {
		t.Fatalf("len(Docs) = %d, want 2", len(all.Docs))
	}
	byID := map[string]ActiveRunDoc{}
	for _, d := range all.Docs {
		byID[d.ContentID] = d
	}
	if ca := byID["ca"]; ca.Total != 3 || ca.Queued != 2 || ca.Running != 1 || ca.Title != "Alice Doc" || ca.Owner != "alice" {
		t.Fatalf("ca doc = %+v, want {ca Alice Doc alice 3 2 1}", ca)
	}
	if cb := byID["cb"]; cb.Total != 1 || cb.Running != 1 {
		t.Fatalf("cb doc = %+v, want total 1 running 1", cb)
	}

	// Owner-scoped (bob): only cb, and the tenant totals shrink to bob's slice.
	bob, err := st.ActiveRunsSummary(ctx, "bob")
	if err != nil {
		t.Fatalf("summary bob: %v", err)
	}
	if bob.Total != 1 || len(bob.Docs) != 1 || bob.Docs[0].ContentID != "cb" {
		t.Fatalf("bob summary = %+v, want only cb", bob)
	}

	// An owner with no active runs gets an empty (well-formed) summary.
	none, err := st.ActiveRunsSummary(ctx, "nobody")
	if err != nil {
		t.Fatalf("summary nobody: %v", err)
	}
	if none.Total != 0 || none.Docs == nil || len(none.Docs) != 0 {
		t.Fatalf("empty summary = %+v, want zero totals and non-nil empty Docs", none)
	}
}
