package gitsource

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/analyzer"
)

// buildSourceRepo writes a one-file git repo to a temp dir and returns its path,
// its default branch name, and a func to add a new commit (for the refresh
// test). It uses go-git so the test needs no `git` binary — the same constraint
// the production cloner lives under.
func buildSourceRepo(t *testing.T, name, body string) (path, ref string, commit func(name, body string)) {
	t.Helper()
	path = t.TempDir()
	repo, err := git.PlainInit(path, false)
	if err != nil {
		t.Fatalf("PlainInit: %v", err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatalf("Worktree: %v", err)
	}
	sig := &object.Signature{Name: "t", Email: "t@test"}
	commit = func(fname, fbody string) {
		if err := os.WriteFile(filepath.Join(path, fname), []byte(fbody), 0o644); err != nil {
			t.Fatalf("write %s: %v", fname, err)
		}
		if _, err := wt.Add(fname); err != nil {
			t.Fatalf("add %s: %v", fname, err)
		}
		if _, err := wt.Commit("commit "+fname, &git.CommitOptions{Author: sig, Committer: sig}); err != nil {
			t.Fatalf("commit %s: %v", fname, err)
		}
	}
	commit(name, body)
	head, err := repo.Head()
	if err != nil {
		t.Fatalf("Head: %v", err)
	}
	return path, head.Name().Short(), commit
}

// readClone reads a file from the destination checkout and fails if absent.
func readClone(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read %s from clone: %v", name, err)
	}
	return string(b)
}

// TestCloneOrRefresh_FreshClone covers the first-run (cache-miss) path: an
// absent checkout is cloned shallowly and the analyzer can resolve its commit.
func TestCloneOrRefresh_FreshClone(t *testing.T) {
	src, ref, _ := buildSourceRepo(t, "post.md", "v1\n")
	c := &Cloner{}
	dir := filepath.Join(t.TempDir(), "octo", "demo")

	op, err := c.cloneOrRefresh(context.Background(), dir, src, ref, nil)
	if err != nil {
		t.Fatalf("cloneOrRefresh: %v", err)
	}
	if op != OpClone {
		t.Fatalf("op = %q, want %q (fresh clone = miss)", op, OpClone)
	}
	if got := readClone(t, dir, "post.md"); got != "v1\n" {
		t.Fatalf("cloned body = %q, want v1", got)
	}
	// The clone must leave a readable .git the analyzer's Commit() can parse.
	if _, err := (analyzer.LocalFS{Root: dir}).Commit(); err != nil {
		t.Fatalf("analyzer Commit over clone: %v", err)
	}
}

// TestCloneOrRefresh_RefreshExisting covers the restart (cache-hit) path: an
// existing checkout is fetched + hard-reset to the moved branch tip in place.
func TestCloneOrRefresh_RefreshExisting(t *testing.T) {
	src, ref, commit := buildSourceRepo(t, "post.md", "v1\n")
	c := &Cloner{}
	dir := filepath.Join(t.TempDir(), "octo", "demo")

	if _, err := c.cloneOrRefresh(context.Background(), dir, src, ref, nil); err != nil {
		t.Fatalf("initial clone: %v", err)
	}
	// Move the source branch tip, then refresh.
	commit("post.md", "v2\n")
	op, err := c.cloneOrRefresh(context.Background(), dir, src, ref, nil)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if op != OpRefresh {
		t.Fatalf("op = %q, want %q (existing checkout = hit)", op, OpRefresh)
	}
	if got := readClone(t, dir, "post.md"); got != "v2\n" {
		t.Fatalf("refreshed body = %q, want v2 (hard reset to new tip)", got)
	}
}

// TestCloneOrRefresh_ClearsPartialCheckout proves a dir with stray, non-.git
// contents (a wedged prior clone) is cleaned before cloning, mirroring the init
// container's `rm -rf`.
func TestCloneOrRefresh_ClearsPartialCheckout(t *testing.T) {
	src, ref, _ := buildSourceRepo(t, "post.md", "v1\n")
	dir := filepath.Join(t.TempDir(), "octo", "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stray.txt"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}

	c := &Cloner{}
	op, err := c.cloneOrRefresh(context.Background(), dir, src, ref, nil)
	if err != nil {
		t.Fatalf("cloneOrRefresh over partial dir: %v", err)
	}
	if op != OpClone {
		t.Fatalf("op = %q, want %q", op, OpClone)
	}
	if _, err := os.Stat(filepath.Join(dir, "stray.txt")); !os.IsNotExist(err) {
		t.Fatalf("stray file survived the clean; stat err = %v", err)
	}
	if got := readClone(t, dir, "post.md"); got != "v1\n" {
		t.Fatalf("cloned body = %q, want v1", got)
	}
}

// TestCloneOrRefresh_RecoversCorruptGitDir proves the self-heal (ISI-8170): a
// present-but-corrupt .git (a prior go-git op interrupted mid-write) makes
// refresh() error on every run; the next run must clear-and-reclone ONCE rather
// than propagate the error (which would wedge the recycle source closed until
// the pod restarts), and the failed refresh must be observable in metrics.
func TestCloneOrRefresh_RecoversCorruptGitDir(t *testing.T) {
	src, ref, _ := buildSourceRepo(t, "post.md", "v1\n")
	r := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(r))
	m, err := New(mp)
	if err != nil {
		t.Fatalf("New metrics: %v", err)
	}
	c := &Cloner{Metrics: m}
	dir := filepath.Join(t.TempDir(), "octo", "demo")

	// Seed a healthy checkout.
	if _, err := c.cloneOrRefresh(context.Background(), dir, src, ref, nil); err != nil {
		t.Fatalf("initial clone: %v", err)
	}
	// Corrupt .git in place: present (os.Stat succeeds) but unreadable by go-git
	// (no HEAD), so refresh()'s PlainOpen errors — mimicking an interrupted write.
	gitDir := filepath.Join(dir, ".git")
	if err := os.RemoveAll(gitDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "garbage"), []byte("corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Next run must self-heal via reclone rather than propagate the refresh error.
	op, err := c.cloneOrRefresh(context.Background(), dir, src, ref, nil)
	if err != nil {
		t.Fatalf("cloneOrRefresh over corrupt .git = %v, want self-heal", err)
	}
	if op != OpClone {
		t.Fatalf("op = %q, want %q (reclone self-heal)", op, OpClone)
	}
	if got := readClone(t, dir, "post.md"); got != "v1\n" {
		t.Fatalf("recovered body = %q, want v1", got)
	}
	// The healed checkout must be analyzer-readable again.
	if _, err := (analyzer.LocalFS{Root: dir}).Commit(); err != nil {
		t.Fatalf("analyzer Commit over healed clone: %v", err)
	}

	// The failed refresh that triggered the heal must be observable
	// (op=refresh, outcome=error) so a wedged repo is not silently masked by the
	// reclone's clone/ok (recorded by Prepare).
	if got := totalCount(t, r, OpRefresh, OutcomeError); got != 1 {
		t.Fatalf("refresh/error count = %d, want 1 (self-heal observable)", got)
	}
}

// totalCount returns the MetricCloneTotal counter value for the given
// operation/outcome labels (0 if no matching datapoint).
func totalCount(t *testing.T, r sdkmetric.Reader, op Operation, outcome Outcome) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, md := range sm.Metrics {
			if md.Name != MetricCloneTotal {
				continue
			}
			sum, ok := md.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("clone total: unexpected shape %T", md.Data)
			}
			for _, dp := range sum.DataPoints {
				var gotOp, gotOutcome string
				for _, kv := range dp.Attributes.ToSlice() {
					switch kv.Key {
					case attrOperation:
						gotOp = kv.Value.AsString()
					case attrOutcome:
						gotOutcome = kv.Value.AsString()
					}
				}
				if gotOp == string(op) && gotOutcome == string(outcome) {
					return dp.Value
				}
			}
		}
	}
	return 0
}

// TestPrepare_NoPerRepoIdentityIsNoop proves a malformed/empty repo identity is
// a no-op (the resolver then falls back to Base, the single-repo path) and
// records nothing.
func TestPrepare_NoPerRepoIdentityIsNoop(t *testing.T) {
	base := t.TempDir()
	c := &Cloner{Base: base}
	for _, repo := range []string{"", "no-slash", "../escape/x"} {
		if err := c.Prepare(context.Background(), repo, "tok"); err != nil {
			t.Fatalf("Prepare(%q) = %v, want nil no-op", repo, err)
		}
		// No per-repo dir should have been created under base.
		if ents, _ := os.ReadDir(base); len(ents) != 0 {
			t.Fatalf("Prepare(%q) created %d entries under base, want 0", repo, len(ents))
		}
	}
}

// TestPrepare_ClonesPerRepoAndRecordsMetric drives Prepare end-to-end against a
// local source (via the RemoteURL seam), asserting the per-repo dir is
// populated at <base>/<owner>/<name> and the clone metric is recorded with
// op=clone, outcome=ok.
func TestPrepare_ClonesPerRepoAndRecordsMetric(t *testing.T) {
	src, ref, _ := buildSourceRepo(t, "post.md", "hello\n")
	base := t.TempDir()
	r := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(r))
	m, err := New(mp)
	if err != nil {
		t.Fatalf("New metrics: %v", err)
	}
	c := &Cloner{
		Base:       base,
		DefaultRef: ref,
		RemoteURL:  func(string) string { return src },
		Metrics:    m,
	}

	if err := c.Prepare(context.Background(), "octo/demo", "tok"); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	// The per-repo dir the resolver reads must now hold the cloned content.
	dir, ok := analyzer.PerRepoDir(base, "octo/demo")
	if !ok {
		t.Fatal("PerRepoDir returned ok=false for a valid repo")
	}
	if got := readClone(t, dir, "post.md"); got != "hello\n" {
		t.Fatalf("per-repo body = %q, want hello", got)
	}

	// Clone metric recorded with op=clone, outcome=ok.
	var rm metricdata.ResourceMetrics
	if cerr := r.Collect(context.Background(), &rm); cerr != nil {
		t.Fatalf("collect: %v", cerr)
	}
	var op, outcome string
	for _, sm := range rm.ScopeMetrics {
		for _, md := range sm.Metrics {
			if md.Name != MetricCloneTotal {
				continue
			}
			sum, ok := md.Data.(metricdata.Sum[int64])
			if !ok || len(sum.DataPoints) != 1 {
				t.Fatalf("clone total: unexpected shape %T", md.Data)
			}
			for _, kv := range sum.DataPoints[0].Attributes.ToSlice() {
				switch kv.Key {
				case attrOperation:
					op = kv.Value.AsString()
				case attrOutcome:
					outcome = kv.Value.AsString()
				}
			}
		}
	}
	if op != string(OpClone) || outcome != string(OutcomeOK) {
		t.Fatalf("clone metric labels op=%q outcome=%q, want %q/%q", op, outcome, OpClone, OutcomeOK)
	}
}

// TestBasicAuth covers username derivation for both a bare token and a
// "user:secret" form.
func TestBasicAuth(t *testing.T) {
	if a := basicAuth("ghs_abc"); a.Username != "x-access-token" || a.Password != "ghs_abc" {
		t.Fatalf("bare token: got %q:%q", a.Username, a.Password)
	}
	if a := basicAuth("myuser:ghp_xyz"); a.Username != "myuser" || a.Password != "ghp_xyz" {
		t.Fatalf("user:secret: got %q:%q", a.Username, a.Password)
	}
}
