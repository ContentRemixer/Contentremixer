// Runner is the design-§4 run worker: it chains analyzer → writer → checker
// for one RunContext and hands a passing Mix to the assembler. FAIL-CLOSED:
// when Mastering blocks (or any stage errors), no PR is opened and the run
// is reported on the recycle issue with a comment.
package pr

import (
	"context"
	"fmt"
	"strings"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline"
)

// blockRedactor is optionally implemented by a Checker that can pre-redact
// block-severity leaks honoring its own live ScrubPolicy (ISI-8052 A2 +
// ISI-8074). The subtask-G *checker.Checker satisfies it; the runner treats it
// as optional so the gate (Checker.Check) remains the only required contract.
type blockRedactor interface {
	RedactBlocks(ctx context.Context, m pipeline.Mix) (pipeline.Mix, []pipeline.Violation)
}

// IssueCommenter posts a comment on a recycle issue. Satisfied by
// *githubapp.GitHubClient (structural — the pr package does not import the
// webhook package; layers point inward, design §1).
type IssueCommenter interface {
	PostComment(ctx context.Context, repoFullName string, issueNumber int, token, body string) error
}

// RunRecorder is the ISI-8063 seam the runner writes lightweight pipeline-run
// records through: a `running` record at the start of a run, a `failed` record
// when any stage errors (so a run that never deposits a draft is still visible
// in the Requests view, B1), and a delete once the run deposits a draft (the
// Content row then represents the run). Satisfied structurally by the SAME
// *appcontent.Store the Depositor uses — it is the operator's handle on the
// shared booth.contents DSN — so wiring it costs no new connection.
type RunRecorder interface {
	UpsertRun(ctx context.Context, rec appcontent.RunRecord) error
	DeleteRun(ctx context.Context, repo string, issue int) error
}

// Depositor is the C1 ingest seam (ISI-7968) the recycle terminus deposits a
// ContentDraft through (C2, ISI-7969). Satisfied structurally by
// *appcontent.Store, which the operator opens against the shared booth.contents
// DSN — the pr package imports only the shared app/content types, never Booth.
type Depositor interface {
	Deposit(ctx context.Context, req appcontent.DepositRequest) (appcontent.Content, error)
	Backfill(ctx context.Context, id string, req appcontent.BackfillRequest) (appcontent.Content, error)
}

// SourcePreparer clones/refreshes the per-repo content checkout the analyzer
// reads before Analyze runs (ISI-8123 S2, ISI-8159). Satisfied structurally by
// *gitsource.Cloner; the pr package does not import gitsource (layers point
// inward, design §1). repo is the run's "owner/name"; token is the per-repo
// credential the webhook resolved (installation token or PAT) threaded through
// Run. Nil keeps the pre-S2 behaviour (the analyzer reads whatever a pre-boot
// init-container clone left at the resolver's base).
type SourcePreparer interface {
	Prepare(ctx context.Context, repo, token string) error
}

// RouteResolver resolves the per-DevRel delivery route (ISI-8059) for a run:
// given the run's owner/persona scope and the draft's source repo, it returns
// the configured destination route and true, or false to fall back to same-repo
// (resolution never fails closed). Satisfied by the operator's
// persona.RouteResolver, which reads spec.deliveryRoutes off the DevRelPersona
// CR. Plain-string args keep this seam free of a pipeline import on the
// resolver side (no import cycle). Nil keeps the pre-ISI-8059 behaviour
// (destination = source) for every draft.
type RouteResolver interface {
	ResolveRoute(ctx context.Context, ownerSubject, personaName, sourceRepo string) (contentremixerv1alpha1.DeliveryRoute, bool)
}

// Runner executes one recycle route end-to-end.
type Runner struct {
	// Source, when set, clones/refreshes the per-repo content checkout the
	// analyzer reads BEFORE Analyze (ISI-8123 S2, ISI-8159). It is the
	// request-time replacement for the single pre-boot checkout: each webhook
	// repo is materialised on demand into its own per-repo dir. Nil keeps the
	// pre-S2 behaviour (analyzer reads the resolver's base checkout).
	Source SourcePreparer
	// Analyzer is pipeline stage E. Required.
	Analyzer pipeline.Analyzer
	// Writer is pipeline stage F. Required.
	Writer pipeline.Writer
	// SEO is the post-write SEO enrichment stage (ISI-7806). Optional and
	// DEGRADE-NEVER-FAIL: when nil the run is unchanged; when set it runs
	// between Write and Check and never blocks the run.
	SEO pipeline.SEOOptimizer
	// Checker is pipeline stage G (Mastering). Required.
	Checker pipeline.Checker
	// Assembler is pipeline stage H (this package). It owns every git/PR
	// mutation and is PRESERVED for C3 (approval → PR, ISI-7970): when a
	// Deposit seam is wired the recycle terminus no longer calls it (C2 deposits
	// a draft instead of opening a PR), but the code stays live for the
	// nil-Deposit fallback and for C3 to drive on approval. Required.
	Assembler *Assembler
	// Deposit is the C1 ingest seam (ISI-7968). When wired, the recycle terminus
	// DEPOSITS a ContentDraft into /content instead of opening a PR (C2,
	// ISI-7969) — the acceptance path. When nil, the runner falls back to the
	// pre-C2 assemble-a-PR behaviour so an operator without the content DSN
	// configured still works unchanged.
	Deposit Depositor
	// DraftOwner is the owner subject stamped on deposited recycle drafts — the
	// §6.3 tenant the draft is visible to (an Admin sees all drafts; a matching
	// DevRel session sees its own). Recycle runs are platform-owned in Phase-1,
	// so this is a configured sentinel/DevRel subject, never empty: an empty
	// owner is invisible to everyone but an Admin and is rejected by the seam.
	// Required when Deposit is wired.
	DraftOwner string
	// Routes resolves the per-DevRel delivery route (ISI-8059) at deposit time:
	// it maps the draft's source repo to the destination repo/path its
	// publishing PR targets. Optional — when nil (or no route matches) the
	// terminus falls back to same-repo (destination = source), the pre-ISI-8059
	// behaviour. Only consulted on the Deposit path.
	Routes RouteResolver
	// Runs records pipeline-run state for the Requests view (ISI-8063). Optional
	// and wired alongside Deposit (same store, same DSN): when nil the runner is
	// byte-for-byte unchanged and run visibility stays on the issue-comment path.
	Runs RunRecorder
	// Comments reports blocked/failed runs and opened PRs on the issue.
	// When nil, the runner only logs via the returned error.
	Comments IssueCommenter
}

// RunOutcome reports what one run did.
type RunOutcome struct {
	// Blocked is true when Mastering failed the Mix closed and no PR was
	// opened (design §4). Only the nil-Deposit (assemble) fallback can set it:
	// the C2 deposit path never blocks — scrub findings become annotations on
	// the draft, not a hard gate (ISI-7969, the fix for the #7 disappearance).
	Blocked bool
	// DraftID is set when a ContentDraft was deposited (the C2 path).
	DraftID string
	// PRURL/PRNumber/Branch/Slug are set when a PR was opened (or already
	// existed for the branch) on the nil-Deposit fallback path.
	PRURL    string
	PRNumber int
	Branch   string
	Slug     string
}

// Run executes analyze → write → check → (deposit | assemble) for one route and
// keeps the issue informed. token is the per-repo PAT (ReferenceRepo tokenRef).
func (r *Runner) Run(ctx context.Context, rc pipeline.RunContext, target contentremixerv1alpha1.PRTargetSpec, token string) (RunOutcome, error) {
	if r == nil || r.Analyzer == nil || r.Writer == nil || r.Checker == nil || r.Assembler == nil {
		return RunOutcome{}, fmt.Errorf("pr: runner is not fully wired (analyzer, writer, checker, assembler)")
	}

	// ISI-8063: mark the run in flight so a run still generating (or one that
	// crashes before any stage reports) is visible in the Requests view. A
	// failure overwrites this with `failed`; a successful deposit clears it.
	r.recordRun(ctx, rc, appcontent.RunRunning, "", nil)

	// ISI-8159 S2: materialise the per-repo content checkout before Analyze so
	// the analyzer reads the webhook repo's own content, cloned/refreshed at
	// request time with the per-repo credential (installation token or PAT).
	// FAIL-CLOSED: a clone error aborts the run rather than analysing stale or
	// wrong-repo content. Nil Source keeps the pre-S2 base-checkout path.
	if r.Source != nil {
		if err := r.Source.Prepare(ctx, rc.Repo, token); err != nil {
			r.reportFailure(ctx, rc, token, "preparing the source checkout", err)
			return RunOutcome{}, err
		}
	}

	sample, err := r.Analyzer.Analyze(ctx, rc)
	if err != nil {
		r.reportFailure(ctx, rc, token, "analyzing the source", err)
		return RunOutcome{}, err
	}
	mix, err := r.Writer.Write(ctx, rc, sample)
	if err != nil {
		r.reportFailure(ctx, rc, token, "writing the "+rc.OutputFormat+" draft", err)
		return RunOutcome{}, err
	}
	// SEO enrichment (ISI-7806) between Write and Check. DEGRADE-NEVER-FAIL:
	// the optimizer returns the Mix unchanged on any failure, and even a
	// returned error is non-fatal here — SEO never blocks a run, so we keep
	// the pre-optimize Mix and carry on.
	if r.SEO != nil {
		if enriched, serr := r.SEO.Optimize(ctx, rc, mix); serr == nil {
			mix = enriched
		}
	}
	// ISI-8052 (A2): deterministic auto-redact BEFORE Mastering. The writer is
	// instructed to emit placeholders (writer.systemPrompt), but models don't
	// always comply — so substitute teleprompter placeholders for any
	// block-severity leak (api_… token, cluster DNS, IP, tenant ID) the model
	// synthesized. The redacted Mix is what the checker, the deposited draft,
	// and the eventual PR all see. Each substitution is recorded as a
	// warn-severity annotation so a reviewer sees what was auto-redacted; it
	// never blocks. Un-mappable block leaks (and any in Mix.Meta, untouched
	// here) still trip the fail-closed gate below.
	//
	// ISI-8074: when the Checker is policy-aware (the subtask-G *checker.Checker),
	// the redact pass consults the SAME live ScrubPolicy the gate uses, so an
	// allowlisted value is left intact instead of needlessly placeholdered. A
	// Checker that is not policy-aware simply skips the pass — the gate below
	// still runs fail-closed, so no leak escapes.
	var redactions []pipeline.Violation
	if rd, ok := r.Checker.(blockRedactor); ok {
		mix, redactions = rd.RedactBlocks(ctx, mix)
	}
	check, err := r.Checker.Check(ctx, mix)
	if err != nil {
		r.reportFailure(ctx, rc, token, "mastering check", err)
		return RunOutcome{}, err
	}
	check.Violations = append(check.Violations, redactions...)

	// C2 (ISI-7969): when the ingest seam is wired, deposit a ContentDraft into
	// /content instead of opening a PR. The scrubber's findings become
	// ScrubFindings ANNOTATIONS on the draft — they no longer fail the run
	// closed, so nothing silently disappears (the fix for the #7 disappearance).
	if r.Deposit != nil {
		return r.deposit(ctx, rc, token, sample, mix, check)
	}

	// Fallback (no content DSN configured): the pre-C2 assemble-a-PR path, which
	// is also the commit/PR logic C3 reuses on approval. It stays fail-closed.
	if !check.Passed {
		r.reportBlocked(ctx, rc, token, check)
		return RunOutcome{Blocked: true}, nil
	}
	res, err := r.Assembler.Assemble(ctx, rc, sample, mix, target, token)
	if err != nil {
		r.reportFailure(ctx, rc, token, "assembling the pull request", err)
		return RunOutcome{}, err
	}
	r.comment(ctx, rc, token, openedComment(rc, sample, res))
	return RunOutcome{PRURL: res.PRURL, PRNumber: res.PRNumber, Branch: res.Branch, Slug: res.Slug}, nil
}

// deposit lands the generated Mix as a ContentDraft (source=recycle) in
// /content, annotates it with any scrub findings, and reports the draft back on
// the recycle issue. It NEVER opens a PR and NEVER blocks on scrub findings
// (C2): the draft is the deliverable, ready for human review; C3 opens the PR on
// approval using the preserved Assembler.
func (r *Runner) deposit(ctx context.Context, rc pipeline.RunContext, token string, sample pipeline.Sample, mix pipeline.Mix, check pipeline.CheckResult) (RunOutcome, error) {
	slug := Slug(rc, sample)
	title := strings.TrimSpace(mix.Title)
	if title == "" {
		title = "recycled " + mix.OutputFormat
	}
	// TargetRepo/TargetPath record where C3's PR will publish this draft. By
	// default this is the SOURCE repo at recycled/<slug>/index.md (the path the
	// Assembler writes). When a per-DevRel delivery route matches the source repo
	// (ISI-8059), the destination is stamped from the route instead — many
	// sources may resolve to one destination, same-repo is valid, and an
	// unmatched source keeps the default. The C3 publish already honours a
	// cross-repo Content.TargetRepo, so stamping here is the whole wiring.
	targetRepo := rc.Repo
	targetPath := "recycled/" + slug + "/index.md"
	// branchPrefix/baseBranch stay empty (publisher defaults) unless a route
	// sets them (ISI-8066); the C3 publish path reads them off the draft.
	var branchPrefix, baseBranch string
	if r.Routes != nil {
		if route, ok := r.Routes.ResolveRoute(ctx, rc.Owner.Subject, rc.PersonaName, rc.Repo); ok {
			targetRepo = route.DestinationRepo
			targetPath = renderPathTemplate(route.PathTemplate, slug, targetPath)
			branchPrefix = route.BranchPrefix
			baseBranch = route.BaseBranch
		}
	}
	draft, err := r.Deposit.Deposit(ctx, appcontent.DepositRequest{
		Owner:  r.DraftOwner,
		Source: appcontent.SourceRecycle,
		Title:  title,
		BodyMD: mix.Markdown,
		// Format is part of the dedup key (ISI-8124): an issue labelled for both
		// recycle:blog and recycle:short dispatches two runs with the same
		// repo#issue but different OutputFormat, each of which must land its own
		// draft rather than overwriting the other.
		Origin:       &appcontent.Origin{Repo: rc.Repo, Issue: rc.IssueNumber, Format: mix.OutputFormat},
		TargetRepo:   targetRepo,
		TargetPath:   targetPath,
		BranchPrefix: branchPrefix,
		BaseBranch:   baseBranch,
		// Capture the source text the Mix was generated from so a reviewer can
		// compare source↔generated in the content detail view (ISI-8056/B2).
		SourceMD: sample.Body,
	})
	if err != nil {
		r.reportFailure(ctx, rc, token, "depositing the content draft", err)
		return RunOutcome{}, err
	}
	// Attach scrub findings as annotations (never a hard block). Both block- and
	// warn-severity findings are recorded so a human reviewer sees everything the
	// scrubber caught; the evidence is already redacted (Violation.Match).
	findings := scrubFindings(check.Violations)
	if len(findings) > 0 {
		if _, err := r.Deposit.Backfill(ctx, draft.ID, appcontent.BackfillRequest{ScrubFindings: findings}); err != nil {
			// A back-fill failure must not lose the draft: it is already in
			// /content. Surface the degraded state on the issue and carry on.
			r.comment(ctx, rc, token, fmt.Sprintf("🎛️ **ContentRemixer** deposited draft `%s` but could not attach %d scrub finding(s): %s\n", draft.ID, len(findings), truncate(err.Error(), 400)))
		}
	}
	// The draft is the record of this run now (ISI-8063): drop any run record so
	// the Requests view never double-counts a deposited run as a pending one.
	r.clearRun(ctx, rc)
	r.comment(ctx, rc, token, depositedComment(rc, sample, draft, findings))
	return RunOutcome{DraftID: draft.ID, Slug: slug}, nil
}

// renderPathTemplate expands a delivery route's PathTemplate (ISI-8059),
// replacing the {slug} token with the draft slug. An empty template keeps the
// pipeline default path (def), so a route that sets only a destination repo
// still publishes at recycled/<slug>/index.md.
func renderPathTemplate(tmpl, slug, def string) string {
	t := strings.TrimSpace(tmpl)
	if t == "" {
		return def
	}
	return strings.ReplaceAll(t, "{slug}", slug)
}

// scrubFindings maps the checker's redacted Violations onto draft annotations.
func scrubFindings(vs []pipeline.Violation) []appcontent.ScrubFinding {
	if len(vs) == 0 {
		return nil
	}
	out := make([]appcontent.ScrubFinding, 0, len(vs))
	for _, v := range vs {
		msg := v.Match
		if v.Where != "" {
			msg = v.Where + ": " + v.Match
		}
		out = append(out, appcontent.ScrubFinding{
			Rule:     v.Rule,
			Severity: v.Severity,
			Message:  msg,
		})
	}
	return out
}

// depositedComment reports the deposited draft back on the recycle issue,
// summarising any scrub findings a reviewer should weigh.
func depositedComment(rc pipeline.RunContext, s pipeline.Sample, draft appcontent.Content, findings []appcontent.ScrubFinding) string {
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "🎛️ **ContentRemixer** deposited a draft in `/content` for review — **no PR was opened** (C2).\n\n")
	_, _ = fmt.Fprintf(&b, "- Draft `%s` · status `%s` · target `%s`/`%s`\n", draft.ID, draft.Status, draft.TargetRepo, draft.TargetPath)
	_, _ = fmt.Fprintf(&b, "- Source `%s` @ `%s`\n", s.SourcePath, shortSHA(s.SourceCommit))
	if len(findings) == 0 {
		b.WriteString("- Scrubber: no findings.\n")
	} else {
		_, _ = fmt.Fprintf(&b, "- Scrubber: %d finding(s) recorded as annotations on the draft (not a block):\n", len(findings))
		for _, f := range findings {
			_, _ = fmt.Fprintf(&b, "  - `%s` (**%s**): %s\n", f.Rule, f.Severity, f.Message)
		}
	}
	b.WriteString("\nReview and approve the draft to publish it via the GitHub PR path (C3).\n")
	return b.String()
}

// reportBlocked posts the fail-closed Mastering outcome on the issue. The
// checker already redacted the evidence (Violation.Match); the comment never
// re-leaks what was caught.
func (r *Runner) reportBlocked(ctx context.Context, rc pipeline.RunContext, token string, check pipeline.CheckResult) {
	var b strings.Builder
	b.WriteString("🎛️ **ContentRemixer** run blocked by Mastering — **no PR was opened** (fail-closed).\n\n")
	b.WriteString("Violations found in the generated draft:\n")
	for _, v := range check.Violations {
		_, _ = fmt.Fprintf(&b, "- `%s` (**%s**, %s): %s\n", v.Rule, v.Severity, v.Where, v.Match)
	}
	b.WriteString("\nFix the source or the generation guidance, then remove and re-apply the `recycle:*` label to retry.\n")
	r.comment(ctx, rc, token, b.String())
}

// openedComment reports the assembled PR back on the recycle issue.
func openedComment(rc pipeline.RunContext, s pipeline.Sample, res AssembleResult) string {
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "🎛️ **ContentRemixer** opened #%d: %s\n\n", res.PRNumber, res.PRURL)
	_, _ = fmt.Fprintf(&b, "- Branch `%s` · folder `recycled/%s/`\n", res.Branch, res.Slug)
	_, _ = fmt.Fprintf(&b, "- Source `%s` @ `%s`\n", s.SourcePath, shortSHA(s.SourceCommit))
	b.WriteString("- Sample clearance is in the PR body and in `recycled/" + res.Slug + "/meta.yaml`.\n")
	return b.String()
}

// reportFailure posts a stage failure on the issue before the error travels
// up (fail-visible: nothing silently disappears on a public issue). It is the
// single choke point every stage error flows through, so it is also where the
// run record is marked `failed` (ISI-8063) — one place, every failure.
func (r *Runner) reportFailure(ctx context.Context, rc pipeline.RunContext, token, stage string, err error) {
	r.recordRun(ctx, rc, appcontent.RunFailed, stage, err)
	r.comment(ctx, rc, token, fmt.Sprintf("🎛️ **ContentRemixer** run failed while %s — no PR was opened.\n\n```\n%s\n```\n", stage, truncate(err.Error(), 800)))
}

// recordRun writes one run-state record when the ISI-8063 seam is wired. It is
// best-effort: run visibility must never block or fail a run, so a store error
// is swallowed (the issue comment remains the authoritative fail-visible path).
func (r *Runner) recordRun(ctx context.Context, rc pipeline.RunContext, state appcontent.RunState, stage string, cause error) {
	if r.Runs == nil {
		return
	}
	rec := appcontent.RunRecord{
		Repo:         rc.Repo,
		Issue:        rc.IssueNumber,
		State:        state,
		Stage:        stage,
		OwnerSubject: r.DraftOwner,
	}
	if cause != nil {
		rec.Error = truncate(cause.Error(), 800)
	}
	_ = r.Runs.UpsertRun(ctx, rec)
}

// clearRun drops a run's record once it deposits a draft. Best-effort for the
// same reason as recordRun.
func (r *Runner) clearRun(ctx context.Context, rc pipeline.RunContext) {
	if r.Runs == nil {
		return
	}
	_ = r.Runs.DeleteRun(ctx, rc.Repo, rc.IssueNumber)
}

// comment posts unless commenting is not wired.
func (r *Runner) comment(ctx context.Context, rc pipeline.RunContext, token, body string) {
	if r.Comments == nil {
		return
	}
	_ = r.Comments.PostComment(ctx, rc.Repo, rc.IssueNumber, token, body)
}

// truncate bounds quoted error text in issue comments.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
