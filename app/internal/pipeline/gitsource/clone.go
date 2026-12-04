// Package gitsource populates the per-repo content checkout the analyzer reads
// (analyzer.SourceFSResolver, ISI-8123 S1) at request time, by cloning or
// refreshing the repository named in the incoming recycle webhook (ISI-8123
// S2, ISI-8159).
//
// It is the Go port of the init-container clone-or-refresh script
// (deploy/overlays/k8squad-test recycle-checkout-sync): shallow depth-1, single
// branch, idempotent clone-or-fetch+reset. Crucially it uses pure-Go go-git,
// NOT a `git` subprocess — the distroless manager image ships no git binary (by
// design; analyzer/fs.go reads .git plumbing directly), so the request-time
// clone cannot shell out. One static pre-boot checkout is thereby retired for
// recycle sources: each webhook repo is materialised on demand into its own
// <base>/<owner>/<name> dir, while the writer FS stays pinned to <base> (S1).
//
// Auth is per-repo and per-request: the caller threads the credential the
// webhook already resolved (appauth installation token, or the ReferenceRepo
// spec.tokenRef PAT — resolveToken in webhook.go). The token is passed as HTTP
// BasicAuth on each git operation and is NEVER persisted into the checkout's
// remote URL, so a rotated token always takes effect and no secret is written
// to the volume.
package gitsource

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/analyzer"
)

// DefaultRef is the branch cloned/refreshed when the cloner has no configured
// default (mirrors the init container's RECYCLE_REF default).
const DefaultRef = "main"

// Cloner clones or refreshes the per-repo recycle source checkout before the
// analyzer reads it. It satisfies the pr.SourcePreparer seam. Safe for
// concurrent use: clones of the same repo are serialised by a per-dir mutex so
// a future concurrent run worker never races two go-git operations on one
// checkout (the worker is single-goroutine FIFO today, but this guards ahead).
type Cloner struct {
	// Base is the checkout root (RECYCLE_CHECKOUT_PATH) — the same base the
	// analyzer's LocalFSResolver reads from. Per-repo dirs are created under it
	// at <Base>/<owner>/<name> (analyzer.PerRepoDir). Required.
	Base string
	// DefaultRef is the branch to clone/refresh. Empty => DefaultRef ("main").
	DefaultRef string
	// RemoteURL builds the clone URL for a "owner/name" repo. Nil defaults to
	// public github.com (https://github.com/<repo>.git); override for a GitHub
	// Enterprise host (or a local path in tests). The URL must NOT embed
	// credentials — auth is passed per-op (see package doc).
	RemoteURL func(repo string) string
	// Metrics instruments the clone path (latency, hit/miss, failures). Nil is a
	// valid no-op; wire DefaultMetrics in main.go for live telemetry.
	Metrics *Metrics

	// locks serialises clone-or-refresh per checkout dir.
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// Prepare clones or refreshes repo's content checkout into its per-repo dir so
// the analyzer's resolver (keyed on the same repo) reads fresh content. token
// is the per-repo write/read credential the webhook resolved (installation
// token or PAT). A repo whose identity does not map to a per-repo dir (empty or
// malformed "owner/name") is a no-op: the resolver then falls back to Base, the
// single-repo / back-compat path, unchanged.
//
// FAIL-CLOSED: a clone/refresh error is returned so the run fails visibly
// rather than analysing stale or wrong-repo content.
func (c *Cloner) Prepare(ctx context.Context, repo, token string) error {
	log := logf.FromContext(ctx).WithName("recycle-source")

	dir, ok := analyzer.PerRepoDir(c.Base, repo)
	if !ok {
		// No per-repo identity: nothing to clone; the resolver uses Base.
		log.Info("no per-repo checkout for source (using base checkout)", "repo", repo, "base", c.Base)
		return nil
	}

	unlock := c.lockDir(dir)
	defer unlock()

	ref := strings.TrimSpace(c.DefaultRef)
	if ref == "" {
		ref = DefaultRef
	}
	// No credentials in the stored URL: auth is passed per-op so a rotated
	// token takes effect and no secret is written to the checkout (see package
	// doc). go-git over HTTPS wants BasicAuth; GitHub accepts "x-access-token"
	// as the username with the token (installation token or PAT) as the
	// password.
	remote := c.remoteURL(repo)
	auth := basicAuth(token)

	start := time.Now()
	op, err := c.cloneOrRefresh(ctx, dir, remote, ref, auth)
	elapsed := time.Since(start).Seconds()
	if err != nil {
		c.Metrics.Record(ctx, op, OutcomeError, elapsed)
		return fmt.Errorf("gitsource: preparing %s@%s: %w", repo, ref, err)
	}
	c.Metrics.Record(ctx, op, OutcomeOK, elapsed)
	log.Info("prepared recycle source checkout", "repo", repo, "ref", ref, "dir", dir, "op", string(op))
	return nil
}

// remoteURL returns the clone URL for repo, defaulting to public github.com.
func (c *Cloner) remoteURL(repo string) string {
	if c.RemoteURL != nil {
		return c.RemoteURL(repo)
	}
	return fmt.Sprintf("https://github.com/%s.git", repo)
}

// cloneOrRefresh is the idempotent core, mirroring the init container: refresh
// an existing checkout in place (fetch depth-1 + hard reset to the branch tip),
// otherwise clean any partial contents and clone fresh (shallow, single
// branch). It returns which operation it ran so the caller can label metrics.
func (c *Cloner) cloneOrRefresh(ctx context.Context, dir, remote, ref string, auth transport.AuthMethod) (Operation, error) {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		// Existing checkout: refresh in place (the cache-hit path).
		start := time.Now()
		if rerr := refresh(ctx, dir, ref, auth); rerr == nil {
			return OpRefresh, nil
		} else {
			// A present-but-corrupt .git — a prior go-git op interrupted
			// mid-write (ctx-cancel / OOM within the pod lifetime) — leaves .git
			// present (so os.Stat succeeds) but unreadable, so refresh
			// (PlainOpen/FetchContext) errors on EVERY subsequent run, wedging
			// this repo's recycle source closed until the pod restarts (emptyDir
			// wipe) — which a stable cluster may defer indefinitely. Self-heal
			// ONCE: record the failed refresh so the heal is observable
			// (refresh/error), then fall through to clear-and-reclone below.
			// Single attempt — the reclone lands a healthy .git, so this is not a
			// retry ring (a still-failing reclone fails closed as before).
			c.Metrics.Record(ctx, OpRefresh, OutcomeError, time.Since(start).Seconds())
			logf.FromContext(ctx).WithName("recycle-source").Info(
				"refresh failed; reclone to self-heal checkout", "dir", dir, "err", rerr.Error())
		}
	} else if !os.IsNotExist(err) {
		return OpRefresh, fmt.Errorf("stat existing checkout: %w", err)
	}

	// First run, a prior clone left partial non-.git contents, or a corrupt .git
	// being self-healed: clear whatever is there so PlainClone can't wedge on a
	// non-empty directory (the init container's `rm -rf`). PlainCloneContext
	// recreates the dir.
	if err := os.RemoveAll(dir); err != nil {
		return OpClone, fmt.Errorf("clearing partial checkout: %w", err)
	}
	if err := clone(ctx, dir, remote, ref, auth); err != nil {
		return OpClone, err
	}
	return OpClone, nil
}

// clone performs a shallow, single-branch clone of ref into dir.
func clone(ctx context.Context, dir, remote, ref string, auth transport.AuthMethod) error {
	_, err := git.PlainCloneContext(ctx, dir, false, &git.CloneOptions{
		URL:           remote,
		Auth:          auth,
		Depth:         1,
		SingleBranch:  true,
		ReferenceName: plumbing.NewBranchReferenceName(ref),
		Tags:          git.NoTags,
	})
	if err != nil {
		return fmt.Errorf("clone: %w", err)
	}
	return nil
}

// refresh fetches ref shallowly into an existing checkout and hard-resets the
// worktree to the fetched tip — the restart path, so a rotated token or a moved
// branch tip both take effect without re-cloning.
func refresh(ctx context.Context, dir, ref string, auth transport.AuthMethod) error {
	repo, err := git.PlainOpen(dir)
	if err != nil {
		return fmt.Errorf("open existing checkout: %w", err)
	}
	spec := config.RefSpec(fmt.Sprintf("+refs/heads/%s:refs/remotes/origin/%s", ref, ref))
	err = repo.FetchContext(ctx, &git.FetchOptions{
		RemoteName: git.DefaultRemoteName,
		Auth:       auth,
		Depth:      1,
		RefSpecs:   []config.RefSpec{spec},
		Force:      true,
		Tags:       git.NoTags,
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return fmt.Errorf("fetch: %w", err)
	}
	remoteRef, err := repo.Reference(plumbing.NewRemoteReferenceName(git.DefaultRemoteName, ref), true)
	if err != nil {
		return fmt.Errorf("resolving fetched %s: %w", ref, err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		return fmt.Errorf("worktree: %w", err)
	}
	if err := wt.Reset(&git.ResetOptions{Commit: remoteRef.Hash(), Mode: git.HardReset}); err != nil {
		return fmt.Errorf("reset to %s: %w", ref, err)
	}
	return nil
}

// basicAuth builds the HTTP BasicAuth for a GitHub clone. GitHub accepts the
// literal username "x-access-token" with an installation token or PAT as the
// password; a token that already carries a "user:secret" form (some stored
// PATs do) is split so the embedded username is honoured.
func basicAuth(token string) *githttp.BasicAuth {
	user, pass := "x-access-token", token
	if u, p, ok := strings.Cut(token, ":"); ok {
		user, pass = u, p
	}
	return &githttp.BasicAuth{Username: user, Password: pass}
}

// lockDir returns the unlock func for dir's serialising mutex, creating it on
// first use.
func (c *Cloner) lockDir(dir string) func() {
	c.mu.Lock()
	if c.locks == nil {
		c.locks = map[string]*sync.Mutex{}
	}
	m := c.locks[dir]
	if m == nil {
		m = &sync.Mutex{}
		c.locks[dir] = m
	}
	c.mu.Unlock()
	m.Lock()
	return m.Unlock
}
