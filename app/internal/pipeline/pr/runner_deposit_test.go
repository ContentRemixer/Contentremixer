package pr

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/writer"
)

// fakeDepositor is an in-memory C1 ingest seam: it records deposited drafts and
// back-fills without any Postgres, so the deposit terminus (C2) is testable.
type fakeDepositor struct {
	mu        sync.Mutex
	deposited []appcontent.DepositRequest
	backfills map[string]appcontent.BackfillRequest
	store     map[string]appcontent.Content
	seq       int
}

func newFakeDepositor() *fakeDepositor {
	return &fakeDepositor{backfills: map[string]appcontent.BackfillRequest{}, store: map[string]appcontent.Content{}}
}

func (f *fakeDepositor) Deposit(_ context.Context, req appcontent.DepositRequest) (appcontent.Content, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	id := "draft-" + string(rune('0'+f.seq))
	f.deposited = append(f.deposited, req)
	c := appcontent.Content{
		ID:           id,
		OwnerSubject: req.Owner,
		Title:        req.Title,
		BodyMD:       req.BodyMD,
		Status:       appcontent.ContentDraft,
		Source:       req.Source,
		Origin:       req.Origin,
		TargetRepo:   req.TargetRepo,
		TargetPath:   req.TargetPath,
		SourceMD:     req.SourceMD,
	}
	f.store[id] = c
	return c, nil
}

func (f *fakeDepositor) Backfill(_ context.Context, id string, req appcontent.BackfillRequest) (appcontent.Content, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.backfills[id] = req
	c := f.store[id]
	c.ScrubFindings = req.ScrubFindings
	f.store[id] = c
	return c, nil
}

// TestRunnerDepositsDraftInsteadOfPR proves the C2 acceptance: with the ingest
// seam wired, a recycle run deposits a visible ContentDraft (source=recycle,
// origin + target recorded) and opens NO PR.
func TestRunnerDepositsDraftInsteadOfPR(t *testing.T) {
	fake := &fakeGitHub{}
	srv := fake.server(t)
	comments := &recordingComments{}
	runner := newRunner(writer.GeneratorFunc(func(context.Context, writer.GenerateRequest) (writer.GenerateResponse, error) {
		return writer.GenerateResponse{
			Content: "# The boring fix for leaking secrets\n\nRotate early.\n\n## Steps\n\nOne at a time.\n",
			Model:   "anthropic/claude-opus-4",
		}, nil
	}), comments, srv.URL)
	dep := newFakeDepositor()
	runner.Deposit = dep
	runner.DraftOwner = "system:recycle"

	out, err := runner.Run(context.Background(), runContext(), contentremixerv1alpha1.PRTargetSpec{}, testPAT)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out.Blocked {
		t.Fatalf("deposit path must never block")
	}
	if out.DraftID == "" || out.PRNumber != 0 || out.PRURL != "" {
		t.Fatalf("expected a deposited draft and no PR: %+v", out)
	}
	if n := fake.countCalls("/pulls"); n != 0 {
		t.Fatalf("deposit path must not open a PR; got %d /pulls calls", n)
	}
	if n := fake.countCalls("/git/"); n != 0 {
		t.Fatalf("deposit path must not mutate git; got %d /git/ calls", n)
	}
	if len(dep.deposited) != 1 {
		t.Fatalf("expected exactly one deposit, got %d", len(dep.deposited))
	}
	got := dep.deposited[0]
	if got.Source != appcontent.SourceRecycle {
		t.Errorf("source = %q, want recycle", got.Source)
	}
	if got.Owner != "system:recycle" {
		t.Errorf("owner = %q, want system:recycle", got.Owner)
	}
	if got.Origin == nil || got.Origin.Repo != testRepo || got.Origin.Issue != testIssue {
		t.Errorf("origin = %+v, want {%s #%d}", got.Origin, testRepo, testIssue)
	}
	if got.TargetRepo != testRepo || got.TargetPath != "recycled/42-blog-demo-video/index.md" {
		t.Errorf("target = %s/%s, want %s/recycled/42-blog-demo-video/index.md", got.TargetRepo, got.TargetPath, testRepo)
	}
	if !strings.Contains(got.BodyMD, "boring fix for leaking secrets") {
		t.Errorf("deposited body is not the generated Mix: %q", got.BodyMD)
	}
	// ISI-8056/B2: the deposit captures the source text (Sample.Body) so the
	// content detail can render source↔generated side-by-side.
	if got.SourceMD != teleprompterSample().Body {
		t.Errorf("deposited SourceMD = %q, want the sample body %q", got.SourceMD, teleprompterSample().Body)
	}
	// This fixture carries no secrets, so any findings the checker emits are
	// advisory (seo-meta warnings) — they annotate the draft and never block it.
	for _, bf := range dep.backfills {
		for _, f := range bf.ScrubFindings {
			if f.Severity == "block" {
				t.Errorf("clean fixture produced an unexpected block finding: %+v", f)
			}
		}
	}
	bodies := comments.bodies()
	if len(bodies) == 0 || !strings.Contains(bodies[len(bodies)-1], "deposited a draft") {
		t.Errorf("expected a draft-deposited issue comment, got %v", bodies)
	}
}

// fakeRunRecorder is an in-memory ISI-8063 run store keyed on repo#issue, so
// the run-visibility lifecycle is testable without Postgres.
type fakeRunRecorder struct {
	mu   sync.Mutex
	runs map[string]appcontent.RunRecord
}

func newFakeRunRecorder() *fakeRunRecorder {
	return &fakeRunRecorder{runs: map[string]appcontent.RunRecord{}}
}

func runKey(repo string, issue int) string { return fmt.Sprintf("%s#%d", repo, issue) }

func (f *fakeRunRecorder) UpsertRun(_ context.Context, rec appcontent.RunRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[runKey(rec.Repo, rec.Issue)] = rec
	return nil
}

func (f *fakeRunRecorder) DeleteRun(_ context.Context, repo string, issue int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.runs, runKey(repo, issue))
	return nil
}

func (f *fakeRunRecorder) get(repo string, issue int) (appcontent.RunRecord, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.runs[runKey(repo, issue)]
	return r, ok
}

// TestRunnerClearsRunRecordOnDeposit proves the ISI-8063 success path: a run
// that deposits a draft leaves NO pending run record (the Content row is the
// record of the run), so the Requests view never double-counts it.
func TestRunnerClearsRunRecordOnDeposit(t *testing.T) {
	fake := &fakeGitHub{}
	srv := fake.server(t)
	runner := newRunner(writer.GeneratorFunc(func(context.Context, writer.GenerateRequest) (writer.GenerateResponse, error) {
		return writer.GenerateResponse{
			Content: "# The boring fix\n\nRotate early.\n\n## Steps\n\nOne at a time.\n",
			Model:   "anthropic/claude-opus-4",
		}, nil
	}), &recordingComments{}, srv.URL)
	runner.Deposit = newFakeDepositor()
	runner.DraftOwner = "system:recycle"
	rec := newFakeRunRecorder()
	runner.Runs = rec

	out, err := runner.Run(context.Background(), runContext(), contentremixerv1alpha1.PRTargetSpec{}, testPAT)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out.DraftID == "" {
		t.Fatalf("expected a deposited draft: %+v", out)
	}
	if r, ok := rec.get(testRepo, testIssue); ok {
		t.Fatalf("a deposited run must leave no pending run record, got %+v", r)
	}
}

// TestRunnerRecordsFailedRun proves the ISI-8063 gap fix: a run whose stage
// errors (so it deposits NO draft) leaves a `failed` run record carrying the
// origin, stage, owner, and redacted error — the Requests view's only handle on
// a run that otherwise exists solely as a GitHub issue comment.
func TestRunnerRecordsFailedRun(t *testing.T) {
	fake := &fakeGitHub{}
	srv := fake.server(t)
	runner := newRunner(writer.GeneratorFunc(func(context.Context, writer.GenerateRequest) (writer.GenerateResponse, error) {
		return writer.GenerateResponse{}, fmt.Errorf("model gateway exploded: token sk-should-be-redacted-by-truncate")
	}), &recordingComments{}, srv.URL)
	runner.Deposit = newFakeDepositor()
	runner.DraftOwner = "system:recycle"
	rec := newFakeRunRecorder()
	runner.Runs = rec

	if _, err := runner.Run(context.Background(), runContext(), contentremixerv1alpha1.PRTargetSpec{}, testPAT); err == nil {
		t.Fatalf("expected the writer failure to propagate")
	}
	r, ok := rec.get(testRepo, testIssue)
	if !ok {
		t.Fatalf("a failed run must leave a run record for the Requests view")
	}
	if r.State != appcontent.RunFailed {
		t.Errorf("state = %q, want %q", r.State, appcontent.RunFailed)
	}
	if r.OwnerSubject != "system:recycle" {
		t.Errorf("owner = %q, want system:recycle", r.OwnerSubject)
	}
	if !strings.Contains(r.Stage, "writing") {
		t.Errorf("stage = %q, want the write stage", r.Stage)
	}
	if !strings.Contains(r.Error, "model gateway exploded") {
		t.Errorf("error should carry the stage failure, got %q", r.Error)
	}
}

// TestRunnerDepositRecordsScrubFindingsNotBlock proves the #7-disappearance
// fix: a draft the scrubber flags is STILL deposited, and the findings become
// annotations (Backfill) rather than a fail-closed hard block.
func TestRunnerDepositRecordsScrubFindingsNotBlock(t *testing.T) {
	fake := &fakeGitHub{}
	srv := fake.server(t)
	comments := &recordingComments{}
	runner := newRunner(writer.GeneratorFunc(func(context.Context, writer.GenerateRequest) (writer.GenerateResponse, error) {
		return writer.GenerateResponse{
			Content: "# Leaky draft\n\nKey sk-proj-0123456789abcdefghijklmnop and host 10.0.0.5 in prose.\n",
			Model:   "anthropic/claude-opus-4",
		}, nil
	}), comments, srv.URL)
	dep := newFakeDepositor()
	runner.Deposit = dep
	runner.DraftOwner = "system:recycle"

	out, err := runner.Run(context.Background(), runContext(), contentremixerv1alpha1.PRTargetSpec{}, testPAT)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out.Blocked {
		t.Fatalf("scrub findings must NOT block the deposit path (the #7 fix)")
	}
	if out.DraftID == "" {
		t.Fatalf("the flagged draft must still be deposited: %+v", out)
	}
	if n := fake.countCalls("/pulls"); n != 0 {
		t.Fatalf("deposit path must not open a PR; got %d /pulls calls", n)
	}
	bf, ok := dep.backfills[out.DraftID]
	if !ok || len(bf.ScrubFindings) == 0 {
		t.Fatalf("expected scrub findings back-filled onto the draft, got %+v", dep.backfills)
	}
	var rules []string
	for _, f := range bf.ScrubFindings {
		rules = append(rules, f.Rule)
		if strings.Contains(f.Message, "sk-proj-0123456789abcdefghijklmnop") {
			t.Errorf("finding message must not re-leak the raw secret: %q", f.Message)
		}
	}
	joined := strings.Join(rules, ",")
	for _, want := range []string{"token", "ip"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected a %q finding, got rules %v", want, rules)
		}
	}
	// The issue comment surfaces the findings but never re-leaks the secret.
	last := comments.bodies()[len(comments.bodies())-1]
	if !strings.Contains(last, "annotations on the draft") {
		t.Errorf("deposit comment should explain findings are annotations, got:\n%s", last)
	}
	if strings.Contains(last, "sk-proj-0123456789abcdefghijklmnop") {
		t.Errorf("deposit comment must not re-leak the caught secret:\n%s", last)
	}
}

// fakeRouteResolver is an in-memory pr.RouteResolver (ISI-8059): it returns a
// fixed route and records the args it was called with, so the deposit terminus'
// route resolution is testable without a k8s client.
type fakeRouteResolver struct {
	route    contentremixerv1alpha1.DeliveryRoute
	ok       bool
	gotOwner string
	gotName  string
	gotSrc   string
}

func (f *fakeRouteResolver) ResolveRoute(_ context.Context, ownerSubject, personaName, sourceRepo string) (contentremixerv1alpha1.DeliveryRoute, bool) {
	f.gotOwner, f.gotName, f.gotSrc = ownerSubject, personaName, sourceRepo
	return f.route, f.ok
}

// TestRunnerDepositStampsResolvedRoute proves ISI-8059: when a per-DevRel route
// matches the draft's source repo, the deposited draft's TargetRepo/TargetPath
// are stamped from the route (cross-repo destination + {slug}-expanded path),
// and the resolver is handed the run's owner/persona/source.
func TestRunnerDepositStampsResolvedRoute(t *testing.T) {
	fake := &fakeGitHub{}
	srv := fake.server(t)
	runner := newRunner(writer.GeneratorFunc(func(context.Context, writer.GenerateRequest) (writer.GenerateResponse, error) {
		return writer.GenerateResponse{Content: "# Routed draft\n\nBody.\n", Model: "anthropic/claude-opus-4"}, nil
	}), &recordingComments{}, srv.URL)
	dep := newFakeDepositor()
	runner.Deposit = dep
	runner.DraftOwner = "system:recycle"
	resolver := &fakeRouteResolver{
		route: contentremixerv1alpha1.DeliveryRoute{
			SourceRepo:      testRepo,
			DestinationRepo: "ContentRemixer/blog-site",
			PathTemplate:    "blog/{slug}/index.md",
			BranchPrefix:    "devrel/",
			BaseBranch:      "develop",
		},
		ok: true,
	}
	runner.Routes = resolver

	rc := runContext()
	rc.Owner = contentremixerv1alpha1.OwnerRef{Subject: "devrel-alice"}
	rc.PersonaName = "alice"

	out, err := runner.Run(context.Background(), rc, contentremixerv1alpha1.PRTargetSpec{}, testPAT)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out.DraftID == "" {
		t.Fatalf("expected a deposited draft: %+v", out)
	}
	got := dep.deposited[0]
	if got.TargetRepo != "ContentRemixer/blog-site" {
		t.Errorf("TargetRepo = %q, want ContentRemixer/blog-site (route destination)", got.TargetRepo)
	}
	if got.TargetPath != "blog/42-blog-demo-video/index.md" {
		t.Errorf("TargetPath = %q, want blog/42-blog-demo-video/index.md ({slug} expanded)", got.TargetPath)
	}
	// ISI-8066: the route's branch config is stamped onto the deposit so the C3
	// publish path can honour it.
	if got.BranchPrefix != "devrel/" || got.BaseBranch != "develop" {
		t.Errorf("branch config = (%q,%q), want (devrel/,develop) from route", got.BranchPrefix, got.BaseBranch)
	}
	// Origin stays the SOURCE repo even when the destination differs (the issue
	// to comment back on lives in the source repo).
	if got.Origin == nil || got.Origin.Repo != testRepo {
		t.Errorf("origin repo = %+v, want source %s", got.Origin, testRepo)
	}
	if resolver.gotOwner != "devrel-alice" || resolver.gotName != "alice" || resolver.gotSrc != testRepo {
		t.Errorf("resolver args = (%q,%q,%q), want (devrel-alice,alice,%s)", resolver.gotOwner, resolver.gotName, resolver.gotSrc, testRepo)
	}
}

// TestRunnerDepositUnmatchedRouteFallsBackToSameRepo proves the ISI-8059
// no-fail-closed constraint: when the resolver returns no route, the draft keeps
// the default same-repo destination.
func TestRunnerDepositUnmatchedRouteFallsBackToSameRepo(t *testing.T) {
	fake := &fakeGitHub{}
	srv := fake.server(t)
	runner := newRunner(writer.GeneratorFunc(func(context.Context, writer.GenerateRequest) (writer.GenerateResponse, error) {
		return writer.GenerateResponse{Content: "# Unrouted\n\nBody.\n", Model: "anthropic/claude-opus-4"}, nil
	}), &recordingComments{}, srv.URL)
	dep := newFakeDepositor()
	runner.Deposit = dep
	runner.DraftOwner = "system:recycle"
	runner.Routes = &fakeRouteResolver{ok: false}

	if _, err := runner.Run(context.Background(), runContext(), contentremixerv1alpha1.PRTargetSpec{}, testPAT); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got := dep.deposited[0]
	if got.TargetRepo != testRepo || got.TargetPath != "recycled/42-blog-demo-video/index.md" {
		t.Errorf("unmatched route must fall back to same-repo default; got %s/%s", got.TargetRepo, got.TargetPath)
	}
}
