package analyzer

import (
	"os"
	"path/filepath"
	"strings"
)

// SourceFSResolver selects the content-source filesystem for a run, keyed on
// the run's reference repo (ISI-8123 S1). It mirrors the ISI-8059
// pr.RouteResolver seam: a small, injectable interface the operator satisfies,
// nil on the Analyzer => the fixed FS (the single-repo / back-compat path).
//
// Resolve is total — it always returns a usable SourceFS (falling back to a
// fixed base when it has no per-repo checkout), so the analyzer never has to
// handle a nil FS from a configured resolver.
type SourceFSResolver interface {
	// Resolve returns the content-source FS for the GitHub "owner/name" repo.
	Resolve(repo string) SourceFS
}

// LocalFSResolver is the operator-side SourceFSResolver: it roots each repo's
// content checkout at <Base>/<owner>/<name>. When that per-repo directory is
// absent (the pre-S1 deployment ships one checkout mounted at Base, i.e.
// RECYCLE_CHECKOUT_PATH), it falls back to Base itself, so the single-repo case
// is byte-for-byte unchanged. S2 (ISI-8159, go-git clone) is what populates
// <Base>/<owner>/<name> at request time; S1 only decouples the selection.
type LocalFSResolver struct {
	// Base is the checkout root (RECYCLE_CHECKOUT_PATH). Required.
	Base string
}

// Resolve implements SourceFSResolver.
func (r *LocalFSResolver) Resolve(repo string) SourceFS {
	return &LocalFS{Root: r.repoRoot(repo)}
}

// repoRoot maps "owner/name" to <Base>/<owner>/<name>, falling back to Base for
// an empty/malformed identity or when the per-repo checkout does not exist yet.
func (r *LocalFSResolver) repoRoot(repo string) string {
	perRepo, ok := PerRepoDir(r.Base, repo)
	if !ok {
		return r.Base
	}
	if info, err := os.Stat(perRepo); err == nil && info.IsDir() {
		return perRepo
	}
	return r.Base
}

// PerRepoDir maps a GitHub "owner/name" identity to its per-repo checkout
// directory <base>/<owner>/<name>, returning ok=false (and base) when repo is
// empty, malformed, or would escape base — in which case the caller uses base
// itself (the single-repo / back-compat path).
//
// It is the single source of truth for the per-repo layout, shared by the
// resolver (which reads the dir) and the S2 go-git cloner (ISI-8159, which
// populates it at request time), so the two never disagree on where a repo's
// content lives.
func PerRepoDir(base, repo string) (string, bool) {
	owner, name, ok := strings.Cut(strings.TrimSpace(repo), "/")
	owner, name = strings.TrimSpace(owner), strings.TrimSpace(name)
	if !ok || owner == "" || name == "" {
		return base, false
	}
	// Defensive: keep the join inside base even though repo comes from the
	// trusted ReferenceRepo spec (a ".." segment would escape the base).
	if strings.Contains(owner, "..") || strings.Contains(name, "..") {
		return base, false
	}
	return filepath.Join(base, owner, name), true
}
