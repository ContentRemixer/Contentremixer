// Package workspace is the inhouse actor workspace Suspend/Resume mechanism
// (ISI-8597, WS-3 of ISI-8592): a semantic workspace-tar that lets a suspended
// actor resume mid-run without a rebuild.
//
// It is DECOUPLED from the upstream ATE gVisor/kata sandbox checkpoint (the
// opaque microVM snapshot the spike ISI-8593 found in the shared ate-snapshots
// rustfs bucket). Instead of depending on that opaque format, we capture the one
// thing that actually makes resume cheaper than rebuild: the actor's writable
// git checkout. Tarring the checkout WHOLESALE — including the .git directory —
// captures the exact working tree in one shot:
//
//   - tracked files      — they are files in the tree
//   - untracked files    — likewise (mid-edit scratch an agent has not committed)
//   - branch / HEAD state — .git/HEAD + .git/refs + .git/index + .git/config
//
// This is both the simplest and the MOST faithful capture: there is no git
// walk to get subtly wrong (go-git is not needed), and restoring .git/index
// with matching file mtimes keeps `git status` clean on resume.
//
// The snapshot crosses to the agreed store (rustfs ate-snapshots, the
// substrate's S3 — no MinIO, ISI-8400) behind the Snapshotter port; see
// snapshot.go. This package stays behind the frozen Dispatcher port's OPTIONAL
// Suspend/Resume verbs (ISI-8429 §6.1) — no DTO or interface change.
package workspace

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Pack tars (gzip) the checkout rooted at dir wholesale and returns the archive
// bytes plus the hex sha256 of those bytes. dir itself is not included in the
// archive; its contents are stored at paths relative to dir, so Unpack restores
// into any target directory. Entries are emitted in lexical walk order, so the
// archive — and therefore its sha — is deterministic for a given tree.
//
// Regular files (with their mode bits and mtime), directories, and symlinks are
// preserved; anything else in a checkout (sockets, devices, named pipes) is
// skipped — a git working tree never legitimately contains them.
func Pack(dir string) (archive []byte, sha string, err error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, "", fmt.Errorf("workspace: stat %s: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, "", fmt.Errorf("workspace: %s is not a directory", dir)
	}

	h := sha256.New()
	// Hash the compressed bytes as they are produced, so the returned sha is the
	// sha of exactly the archive bytes a caller uploads — verifiable on download.
	var buf bytes.Buffer
	mw := io.MultiWriter(&buf, h)
	gw := gzip.NewWriter(mw)
	tw := tar.NewWriter(gw)

	walkErr := filepath.WalkDir(dir, func(path string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if path == dir {
			return nil // never archive the root entry itself
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		mode := fi.Mode()
		switch {
		case mode.IsDir(), mode.IsRegular(), mode&os.ModeSymlink != 0:
			// handled below
		default:
			return nil // skip sockets/devices/pipes — not valid checkout content
		}

		var link string
		if mode&os.ModeSymlink != 0 {
			if link, err = os.Readlink(path); err != nil {
				return err
			}
		}
		hdr, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			return err
		}
		// Use forward slashes for cross-platform archive paths; tar dir entries
		// conventionally carry a trailing slash.
		hdr.Name = filepath.ToSlash(rel)
		if mode.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !mode.IsRegular() {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if _, err := io.Copy(tw, f); err != nil {
			return err
		}
		return nil
	})
	if walkErr != nil {
		return nil, "", fmt.Errorf("workspace: pack %s: %w", dir, walkErr)
	}
	if err := tw.Close(); err != nil {
		return nil, "", fmt.Errorf("workspace: close tar: %w", err)
	}
	if err := gw.Close(); err != nil {
		return nil, "", fmt.Errorf("workspace: close gzip: %w", err)
	}
	return buf.Bytes(), hex.EncodeToString(h.Sum(nil)), nil
}

// Unpack extracts an archive produced by Pack into dir, which must already
// exist and SHOULD be empty (a fresh checkout volume — ISI-8597 resume
// semantics). File modes, mtimes, and symlinks are restored so git stat-cache
// matching keeps the resumed working tree clean. Entry paths are validated to
// stay within dir (zip-slip guard) — this archive is read back from an external
// store, a trust boundary.
func Unpack(archive []byte, dir string) error {
	gr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("workspace: open gzip: %w", err)
	}
	defer func() { _ = gr.Close() }()
	tr := tar.NewReader(gr)

	cleanRoot := filepath.Clean(dir)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("workspace: read tar: %w", err)
		}
		target := filepath.Join(cleanRoot, filepath.FromSlash(hdr.Name))
		// zip-slip: reject any entry that would escape the target dir.
		if target != cleanRoot && !strings.HasPrefix(target, cleanRoot+string(os.PathSeparator)) {
			return fmt.Errorf("workspace: entry %q escapes target dir", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, hdr.FileInfo().Mode().Perm()); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, hdr.FileInfo().Mode().Perm())
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil { //nolint:gosec // bounded by archive, trusted after sha verify
				_ = f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
			// Restore mtime so git's index stat cache matches → clean status.
			_ = os.Chtimes(target, hdr.ModTime, hdr.ModTime)
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		default:
			// ignore — Pack never emits other types
		}
	}
	return nil
}

// Sum returns the hex sha256 of b — the same digest Pack returns for an
// archive, so a downloaded snapshot can be verified against a stored sha.
func Sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
