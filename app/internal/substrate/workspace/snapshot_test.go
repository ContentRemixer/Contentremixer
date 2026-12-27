package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestManagerSuspendResumeRoundTrip drives the full ISI-8597 inhouse path: an
// actor's checkout is tarred to the store on Suspend, then — after the checkout
// is mutated/clobbered as a stale Job pod would leave it — Resume restores the
// exact suspended tree into a fresh checkout and verifies it against the stored
// sha.
func TestManagerSuspendResumeRoundTrip(t *testing.T) {
	root := t.TempDir()
	snapRoot := t.TempDir()
	m := &Manager{Root: root, Snap: DirSnapshotter{Root: snapRoot}}
	const actor = "act_abc123"

	co := m.CheckoutDir(actor)
	writeFile(t, co, "keep.txt", "resume me\n", 0o644)
	writeFile(t, co, "nested/data.bin", "payload\n", 0o600)

	sha, err := m.Suspend(context.Background(), actor)
	if err != nil {
		t.Fatalf("suspend: %v", err)
	}
	if sha == "" {
		t.Fatal("suspend returned empty sha")
	}
	// Acceptance: a tar object landed at <actor>/workspace.tar in the store.
	if _, err := os.Stat(filepath.Join(snapRoot, actor, ObjectName)); err != nil {
		t.Fatalf("snapshot object not written: %v", err)
	}

	// Clobber the checkout: delete the real file, drop in junk — resume must not
	// merge onto this.
	if err := os.RemoveAll(co); err != nil {
		t.Fatal(err)
	}
	writeFile(t, co, "junk.txt", "stale leftover\n", 0o644)

	if err := m.Resume(context.Background(), actor, sha); err != nil {
		t.Fatalf("resume: %v", err)
	}

	got := snapshotTree(t, co)
	if _, stale := got["junk.txt"]; stale {
		t.Fatal("resume merged onto stale checkout; junk.txt survived")
	}
	if e, ok := got["keep.txt"]; !ok || e.data != "resume me\n" {
		t.Fatalf("keep.txt not restored: %+v", e)
	}
	if e, ok := got[filepath.Join("nested", "data.bin")]; !ok || e.data != "payload\n" {
		t.Fatalf("nested/data.bin not restored: %+v", e)
	}
}

func TestResumeNoSnapshotIsSentinel(t *testing.T) {
	m := &Manager{Root: t.TempDir(), Snap: DirSnapshotter{Root: t.TempDir()}}
	err := m.Resume(context.Background(), "act_never", "")
	if !errors.Is(err, ErrNoSnapshot) {
		t.Fatalf("want ErrNoSnapshot, got %v", err)
	}
}

func TestResumeRejectsShaMismatch(t *testing.T) {
	root := t.TempDir()
	snapRoot := t.TempDir()
	m := &Manager{Root: root, Snap: DirSnapshotter{Root: snapRoot}}
	const actor = "act_tamper"

	writeFile(t, m.CheckoutDir(actor), "f.txt", "real\n", 0o644)
	sha, err := m.Suspend(context.Background(), actor)
	if err != nil {
		t.Fatalf("suspend: %v", err)
	}

	// Corrupt the stored archive — resume against the known-good sha must refuse.
	if err := os.WriteFile(filepath.Join(snapRoot, actor, ObjectName), []byte("corrupted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.Resume(context.Background(), actor, sha); err == nil {
		t.Fatal("expected sha-mismatch error on corrupted snapshot")
	}
}

// TestCrossNodeSuspendResume is the ISI-8598 WS-4 e2e: an actor is suspended
// mid-work on node A and resumed on node B, through the one shared snapshot
// store (rustfs ate-snapshots/<actor>/workspace.tar), with NO rebuild.
//
// "Cross-node" is modelled as two separate Managers whose per-node checkout
// roots (the node-local writable volume, ISI-8160) are DISTINCT directories —
// node B has never seen node A's checkout — joined only by the shared
// Snapshotter, exactly as two substrate pods on different nodes share one
// rustfs bucket but not each other's local disk.
//
// Unlike TestPackUnpackRoundTripFidelity (go-git, in-process), this drives the
// real git binary: the actor's checkout is a genuine clone, resume lands on a
// different node, and we prove the agent CONTINUES its branch — a fresh commit
// on node B whose parent is node A's HEAD — which only holds if branch, HEAD,
// index, and the working tree all crossed intact.
func TestCrossNodeSuspendResume(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not on PATH; cross-node e2e needs real git")
	}

	// One store, shared by both nodes — the single rustfs bucket.
	store := DirSnapshotter{Root: t.TempDir()}
	nodeA := &Manager{Root: t.TempDir(), Snap: store}
	nodeB := &Manager{Root: t.TempDir(), Snap: store}
	const actor = "act_crossnode"

	// --- node A: a real checkout the agent has worked in, mid-PR ---
	coA := nodeA.CheckoutDir(actor)
	if err := os.MkdirAll(coA, 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gitBin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=actor", "GIT_AUTHOR_EMAIL=actor@substrate",
			"GIT_COMMITTER_NAME=actor", "GIT_COMMITTER_EMAIL=actor@substrate",
			"GIT_AUTHOR_DATE=2026-12-27T00:00:00Z", "GIT_COMMITTER_DATE=2026-12-27T00:00:00Z",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s (in %s): %v\n%s", strings.Join(args, " "), dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	git(coA, "init", "-b", "feat/isi-8598-cross-node")
	git(coA, "config", "commit.gpgsign", "false")
	writeFile(t, coA, "README.md", "# tracked, committed\n", 0o644)
	writeFile(t, coA, "src/app.go", "package app\n", 0o644)
	git(coA, "add", ".")
	git(coA, "commit", "-m", "base commit on feat branch")

	// Mid-work state the resume must preserve: a staged edit (index) and an
	// untracked scratch file (uncommitted agent output).
	writeFile(t, coA, "src/app.go", "package app\n\nfunc New() {}\n", 0o644)
	git(coA, "add", "src/app.go")
	writeFile(t, coA, "scratch.txt", "mid-edit, not yet committed\n", 0o644)

	wantHead := git(coA, "rev-parse", "HEAD")
	wantBranch := git(coA, "rev-parse", "--abbrev-ref", "HEAD")
	wantStatus := git(coA, "status", "--porcelain")

	// --- suspend on node A ---
	sha, err := nodeA.Suspend(context.Background(), actor)
	if err != nil {
		t.Fatalf("suspend on node A: %v", err)
	}

	// --- resume on node B (never saw node A's disk) ---
	if err := nodeB.Resume(context.Background(), actor, sha); err != nil {
		t.Fatalf("resume on node B: %v", err)
	}
	coB := nodeB.CheckoutDir(actor)

	// Working tree is byte-identical across the two node-local roots.
	a, b := snapshotTree(t, coA), snapshotTree(t, coB)
	if len(a) != len(b) {
		t.Fatalf("tree size differs across nodes: A=%d B=%d", len(a), len(b))
	}
	for rel, ea := range a {
		eb, ok := b[rel]
		if !ok {
			t.Fatalf("entry %s lost crossing nodes", rel)
		}
		if ea != eb {
			t.Fatalf("entry %s differs across nodes:\n A=%+v\n B=%+v", rel, ea, eb)
		}
	}

	// git agrees node B is on the same branch, at the same HEAD, with the same
	// staged+untracked state — resumed mid-PR, not rebuilt.
	if got := git(coB, "rev-parse", "HEAD"); got != wantHead {
		t.Fatalf("HEAD crossed wrong: A=%s B=%s", wantHead, got)
	}
	if got := git(coB, "rev-parse", "--abbrev-ref", "HEAD"); got != wantBranch {
		t.Fatalf("branch crossed wrong: A=%s B=%s", wantBranch, got)
	}
	if got := git(coB, "status", "--porcelain"); got != wantStatus {
		t.Fatalf("working-tree status differs across nodes:\n A=%q\n B=%q", wantStatus, got)
	}

	// The agent continues its PR on node B with no rebuild: commit the staged
	// edit and confirm the new commit descends from node A's HEAD.
	git(coB, "commit", "-m", "continue PR on node B")
	if parent := git(coB, "rev-parse", "HEAD~1"); parent != wantHead {
		t.Fatalf("continuation commit does not descend from node A HEAD: parent=%s want=%s", parent, wantHead)
	}
}

func TestDirSnapshotterNoSnapshot(t *testing.T) {
	d := DirSnapshotter{Root: t.TempDir()}
	if _, err := d.Load(context.Background(), "nope"); !errors.Is(err, ErrNoSnapshot) {
		t.Fatalf("want ErrNoSnapshot, got %v", err)
	}
}
