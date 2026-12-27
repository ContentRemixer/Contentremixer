package substrate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/ContentRemixer/Contentremixer/app/internal/substrate/workspace"
)

// TestSuspendResumeSnapshotsWorkspace proves the ISI-8597 wiring end to end
// through the control plane: with a workspace Manager configured, POST
// /suspend tars the actor's checkout to the store (recording its sha on the
// record), and POST /resume restores the exact tree into a fresh checkout —
// even after the on-disk checkout is clobbered as a reaped Job pod would leave
// it.
func TestSuspendResumeSnapshotsWorkspace(t *testing.T) {
	root := t.TempDir()
	snapRoot := t.TempDir()
	rt := &fakeRuntime{}
	srv, st := newTestServer(rt)
	srv.SetWorkspace(&workspace.Manager{Root: root, Snap: workspace.DirSnapshotter{Root: snapRoot}})
	h := srv.Handler()

	id := spawnOne(t, h)

	// The actor's writable checkout, mid-run.
	checkout := filepath.Join(root, id)
	if err := os.MkdirAll(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "work.txt"), []byte("mid-PR\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// suspend
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/actors/"+id+"/suspend", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("suspend: want 200, got %d (%s)", rec.Code, rec.Body)
	}
	if _, err := os.Stat(filepath.Join(snapRoot, id, workspace.ObjectName)); err != nil {
		t.Fatalf("suspend did not write snapshot object: %v", err)
	}
	a, _ := st.Get(context.Background(), id)
	if a.WorkspaceSnapshotSha == "" {
		t.Fatal("suspend did not record WorkspaceSnapshotSha")
	}

	// Clobber the checkout as a torn-down pod would leave it.
	if err := os.RemoveAll(checkout); err != nil {
		t.Fatal(err)
	}

	// resume
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/actors/"+id+"/resume", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("resume: want 200, got %d (%s)", rec.Code, rec.Body)
	}
	got, err := os.ReadFile(filepath.Join(checkout, "work.txt"))
	if err != nil {
		t.Fatalf("resume did not restore checkout: %v", err)
	}
	if string(got) != "mid-PR\n" {
		t.Fatalf("restored content = %q, want %q", got, "mid-PR\n")
	}
}

// TestSuspendAbortsWhenSnapshotFails confirms the fail-safe: if the workspace
// capture fails (here, the actor has no checkout dir to tar), suspend returns
// an error and does NOT tear the Job down — we never destroy a tree we could
// not snapshot.
func TestSuspendAbortsWhenSnapshotFails(t *testing.T) {
	rt := &fakeRuntime{}
	srv, _ := newTestServer(rt)
	srv.SetWorkspace(&workspace.Manager{Root: t.TempDir(), Snap: workspace.DirSnapshotter{Root: t.TempDir()}})
	h := srv.Handler()

	id := spawnOne(t, h) // no checkout dir created → Pack fails

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/actors/"+id+"/suspend", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("suspend: want 502 on snapshot failure, got %d (%s)", rec.Code, rec.Body)
	}
	if rt.teardowns != 0 {
		t.Fatalf("teardown ran despite snapshot failure (%d) — not fail-safe", rt.teardowns)
	}
}
