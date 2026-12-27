package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

func TestDirSnapshotterNoSnapshot(t *testing.T) {
	d := DirSnapshotter{Root: t.TempDir()}
	if _, err := d.Load(context.Background(), "nope"); !errors.Is(err, ErrNoSnapshot) {
		t.Fatalf("want ErrNoSnapshot, got %v", err)
	}
}
