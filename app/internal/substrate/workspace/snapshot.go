package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ObjectName is the fixed per-actor object key suffix. A snapshot lives at
// rustfs ate-snapshots/<actorID>/workspace.tar (ISI-8597 acceptance): one
// object per actor, overwritten each Suspend.
const ObjectName = "workspace.tar"

// ErrNoSnapshot reports that no snapshot exists for an actor — a Resume of an
// actor that was never suspended, or whose snapshot was reaped. Callers treat
// it as "nothing to restore", not a hard failure (resume then falls back to a
// cold rebuild — the pre-ISI-8597 behaviour).
var ErrNoSnapshot = errors.New("workspace: no snapshot for actor")

// Snapshotter is the store port for workspace archives. It is deliberately
// narrow — put/get one opaque blob keyed by actor id — so the backing store
// (rustfs S3, a CSI-mounted bucket, or the local fake) is swappable without
// touching the tar mechanism. The archive is an opaque gzip tar to the store;
// only this package reads its bytes.
type Snapshotter interface {
	// Save writes the archive for actorID, overwriting any prior snapshot.
	Save(ctx context.Context, actorID string, archive []byte) error
	// Load returns the archive for actorID, or ErrNoSnapshot if none exists.
	Load(ctx context.Context, actorID string) ([]byte, error)
}

// DirSnapshotter stores archives on a filesystem under Root, at
// Root/<actorID>/workspace.tar. It backs the tests and models a CSI-mounted
// rustfs bucket (the store presented to the control plane as a directory). The
// S3Snapshotter is the live rustfs transport; both satisfy Snapshotter so the
// Manager and its tests are transport-agnostic.
type DirSnapshotter struct{ Root string }

var _ Snapshotter = (*DirSnapshotter)(nil)

func (d DirSnapshotter) path(actorID string) string {
	return filepath.Join(d.Root, actorID, ObjectName)
}

// Save implements Snapshotter.
func (d DirSnapshotter) Save(_ context.Context, actorID string, archive []byte) error {
	p := d.path(actorID)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	// Write-then-rename so a crashed Save never leaves a truncated archive a
	// later Load would read as a valid-but-partial snapshot.
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, archive, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Load implements Snapshotter.
func (d DirSnapshotter) Load(_ context.Context, actorID string) ([]byte, error) {
	b, err := os.ReadFile(d.path(actorID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoSnapshot
	}
	return b, err
}

// Manager ties the tar mechanism to a Snapshotter and the actor checkout root.
// It is the unit the control plane drives from the OPTIONAL Suspend/Resume port
// verbs (ISI-8429 §6.1): one actor's writable checkout lives at Root/<actorID>
// (the ISI-8160 writable-checkout model, per actor); Suspend tars it to the
// store, Resume restores it into a fresh checkout before the Job re-spawns.
type Manager struct {
	// Root is the base holding per-actor writable checkouts (Root/<actorID>).
	Root string
	// Snap is the archive store (rustfs S3 in production).
	Snap Snapshotter
}

// CheckoutDir is the per-actor writable checkout path Suspend tars and Resume
// restores into.
func (m *Manager) CheckoutDir(actorID string) string {
	return filepath.Join(m.Root, actorID)
}

// Suspend tars the actor's checkout and uploads it, returning the sha256 of the
// uploaded archive. The caller persists the sha (on the Actor record) so Resume
// can verify the download — the "sha-verifiable tar" of the acceptance.
func (m *Manager) Suspend(ctx context.Context, actorID string) (sha string, err error) {
	dir := m.CheckoutDir(actorID)
	archive, sha, err := Pack(dir)
	if err != nil {
		return "", err
	}
	if err := m.Snap.Save(ctx, actorID, archive); err != nil {
		return "", fmt.Errorf("workspace: save snapshot %s: %w", actorID, err)
	}
	return sha, nil
}

// Resume downloads the actor's snapshot, verifies it against expectedSha (skip
// when empty), and extracts it into a FRESH checkout dir (any stale contents
// are cleared first — resume must restore the exact suspended tree, never merge
// onto leftovers). ErrNoSnapshot is returned verbatim so the caller can fall
// back to a cold rebuild.
func (m *Manager) Resume(ctx context.Context, actorID, expectedSha string) error {
	archive, err := m.Snap.Load(ctx, actorID)
	if err != nil {
		return err
	}
	if expectedSha != "" {
		if got := Sum(archive); got != expectedSha {
			return fmt.Errorf("workspace: snapshot %s sha mismatch: got %s want %s", actorID, got, expectedSha)
		}
	}
	dir := m.CheckoutDir(actorID)
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("workspace: clear checkout %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return Unpack(archive, dir)
}
