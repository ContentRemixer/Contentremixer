package workspace

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// TestPackUnpackRoundTripFidelity is the ISI-8597 acceptance check: a real git
// checkout — tracked file (committed), untracked file (mid-edit scratch), an
// executable, a symlink, a nested dir, and the full .git state (HEAD + branch
// ref + index) — survives Pack→Unpack byte-for-byte, mode-for-mode. That is
// what lets a suspended actor resume mid-PR without a rebuild.
func TestPackUnpackRoundTripFidelity(t *testing.T) {
	src := t.TempDir()

	// A real repo so .git/HEAD, .git/refs/heads/*, and .git/index are genuine.
	repo, err := git.PlainInit(src, false)
	if err != nil {
		t.Fatalf("git init: %v", err)
	}
	writeFile(t, src, "README.md", "# tracked\n", 0o644)
	writeFile(t, src, "pkg/lib.go", "package pkg\n", 0o644)
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}
	if _, err := wt.Add("."); err != nil {
		t.Fatalf("add: %v", err)
	}
	if _, err := wt.Commit("init", &git.CommitOptions{
		Author: &object.Signature{Name: "t", Email: "t@e", When: time.Unix(1700000000, 0)},
	}); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// Untracked mid-edit scratch + an executable + a symlink — all must survive.
	writeFile(t, src, "scratch.txt", "uncommitted work\n", 0o644)
	writeFile(t, src, "run.sh", "#!/bin/sh\necho hi\n", 0o755)
	if err := os.Symlink("README.md", filepath.Join(src, "link")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	archive, sha, err := Pack(src)
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	if sha == "" || sha != Sum(archive) {
		t.Fatalf("sha not verifiable: returned %q, Sum=%q", sha, Sum(archive))
	}

	// Pack is deterministic → the sha is stable (needed for sha-verified resume).
	if _, sha2, err := Pack(src); err != nil || sha2 != sha {
		t.Fatalf("pack not deterministic: sha=%q sha2=%q err=%v", sha, sha2, err)
	}

	dst := t.TempDir()
	if err := Unpack(archive, dst); err != nil {
		t.Fatalf("unpack: %v", err)
	}

	before := snapshotTree(t, src)
	after := snapshotTree(t, dst)
	if len(before) != len(after) {
		t.Fatalf("entry count differs: src=%d dst=%d", len(before), len(after))
	}
	for rel, b := range before {
		a, ok := after[rel]
		if !ok {
			t.Fatalf("missing after unpack: %s", rel)
		}
		if a != b {
			t.Fatalf("entry %s differs:\n src=%+v\n dst=%+v", rel, b, a)
		}
	}

	// HEAD must point at the committed branch after restore (resume mid-branch).
	head, err := os.ReadFile(filepath.Join(dst, ".git", "HEAD"))
	if err != nil {
		t.Fatalf("read restored HEAD: %v", err)
	}
	if string(head) == "" {
		t.Fatal("restored .git/HEAD is empty")
	}

	// git's index stat cache matches when mtime is preserved. tar carries
	// 1-second granularity (rounding sub-second away), so assert the delta is
	// within that 1s — a sub-second drift at worst costs git one content
	// re-check, which still reads clean.
	si, _ := os.Stat(filepath.Join(src, "README.md"))
	di, _ := os.Stat(filepath.Join(dst, "README.md"))
	if d := si.ModTime().Sub(di.ModTime()); d < -time.Second || d > time.Second {
		t.Fatalf("mtime not preserved within 1s: src=%v dst=%v", si.ModTime(), di.ModTime())
	}
}

func TestPackRejectsNonDir(t *testing.T) {
	f := filepath.Join(t.TempDir(), "x")
	writeFile(t, filepath.Dir(f), "x", "y", 0o644)
	if _, _, err := Pack(f); err == nil {
		t.Fatal("expected error packing a non-directory")
	}
}

func TestUnpackRejectsZipSlip(t *testing.T) {
	// Hand-build an archive with an escaping entry and confirm Unpack refuses it.
	escape := buildEvilArchive(t, "../escape.txt", "pwned")
	if err := Unpack(escape, t.TempDir()); err == nil {
		t.Fatal("expected zip-slip rejection")
	}
}

// --- helpers ---

type entry struct {
	mode os.FileMode
	data string // file content, or "->target" for a symlink
}

func snapshotTree(t *testing.T, root string) map[string]entry {
	t.Helper()
	out := map[string]entry{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		fi, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			tgt, _ := os.Readlink(p)
			out[rel] = entry{mode: fi.Mode().Type(), data: "->" + tgt}
		case fi.IsDir():
			out[rel] = entry{mode: fi.Mode().Type()}
		default:
			b, _ := os.ReadFile(p)
			out[rel] = entry{mode: fi.Mode(), data: string(b)}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}

func writeFile(t *testing.T, root, rel, content string, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	// WriteFile honours umask; force the intended mode (e.g. 0755 exec bit).
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

// buildEvilArchive produces a gzip tar with one regular-file entry at name,
// used to prove Unpack's zip-slip guard rejects escaping paths.
func buildEvilArchive(t *testing.T, name, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
