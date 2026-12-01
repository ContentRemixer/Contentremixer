package content

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// RunState is the lifecycle position of a recycle pipeline run that has NOT
// deposited a draft (ISI-8063). A run that succeeds deposits a Content row and
// its run record is deleted — the draft is then the record of the run — so this
// store only ever holds runs that are in flight or have hard-failed, which is
// exactly the set the Requests view (B1) could not otherwise see.
type RunState string

const (
	// RunRunning — the pipeline is working this origin (analyze→write→check).
	// Ephemeral; overwritten by RunFailed or cleared by a successful deposit.
	RunRunning RunState = "running"
	// RunFailed — a stage errored, so no draft was deposited. Stage/Error carry
	// the detail the operator otherwise only wrote as a GitHub issue comment.
	RunFailed RunState = "failed"
)

// ValidRunState reports whether s is a known run state.
func ValidRunState(s RunState) bool {
	switch s {
	case RunRunning, RunFailed:
		return true
	}
	return false
}

// RunRecord is one recycle pipeline run keyed on its GitHub origin (Repo +
// Issue). It is deliberately lightweight: just enough for the Requests view to
// show a run that produced no draft. OwnerSubject is the §6.3 tenant (the
// recycle draft owner, platform-owned in Phase 1) so the Booth gate can filter
// run records the same way it filters drafts.
type RunRecord struct {
	Repo         string    `json:"repo"`
	Issue        int       `json:"issue"`
	State        RunState  `json:"state"`
	Stage        string    `json:"stage,omitempty"`
	Error        string    `json:"error,omitempty"`
	OwnerSubject string    `json:"owner"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// UpsertRun records (or refreshes) one run's state. It is keyed on (repo,
// issue): a re-delivery or a state transition updates the same row, so the
// store holds at most one record per origin. created_at is preserved across
// updates; updated_at always advances.
func (s *Store) UpsertRun(ctx context.Context, rec RunRecord) error {
	if rec.Repo == "" || rec.Issue == 0 {
		return fmt.Errorf("%w: run record needs a repo and issue", ErrBadRequest)
	}
	if !ValidRunState(rec.State) {
		return fmt.Errorf("%w: unknown run state %q", ErrBadRequest, rec.State)
	}
	if _, err := s.pool.Exec(ctx, `
INSERT INTO booth.pipeline_runs (repo, issue, state, stage, error_text, owner_subject, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, now(), now())
ON CONFLICT (repo, issue) DO UPDATE SET
	state         = EXCLUDED.state,
	stage         = EXCLUDED.stage,
	error_text    = EXCLUDED.error_text,
	owner_subject = EXCLUDED.owner_subject,
	updated_at    = now()`,
		rec.Repo, rec.Issue, string(rec.State), rec.Stage, rec.Error, rec.OwnerSubject); err != nil {
		return fmt.Errorf("content: upsert run: %w", err)
	}
	return nil
}

// DeleteRun removes a run record for an origin. The runner calls it once a run
// deposits a draft: the Content row now represents the run, so keeping a stale
// run record would double-count it in the merge. Deleting a non-existent
// origin is a no-op (not an error) — a run that never recorded a `running` row
// still clears cleanly.
func (s *Store) DeleteRun(ctx context.Context, repo string, issue int) error {
	if _, err := s.pool.Exec(ctx,
		`DELETE FROM booth.pipeline_runs WHERE repo = $1 AND issue = $2`, repo, issue); err != nil {
		return fmt.Errorf("content: delete run: %w", err)
	}
	return nil
}

// ListRuns returns run records newest-first. ownerFilter "" means all records
// (the Admin view); a non-empty filter scopes to that owner_subject, mirroring
// ListContents so the Booth §6.3 gate applies the same tenancy rule to runs and
// drafts.
func (s *Store) ListRuns(ctx context.Context, ownerFilter string) ([]RunRecord, error) {
	q := `SELECT repo, issue, state, stage, error_text, owner_subject, created_at, updated_at
	      FROM booth.pipeline_runs`
	var args []any
	if ownerFilter != "" {
		q += ` WHERE owner_subject = $1`
		args = append(args, ownerFilter)
	}
	// Secondary keys make the order total: two rows written in the same tick
	// (now() resolves equal) still sort deterministically, so the Requests view
	// renders a stable list across refreshes.
	q += ` ORDER BY updated_at DESC, repo ASC, issue ASC`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("content: list runs: %w", err)
	}
	defer rows.Close()
	var out []RunRecord
	for rows.Next() {
		var r RunRecord
		var state string
		if err := rows.Scan(&r.Repo, &r.Issue, &state, &r.Stage, &r.Error,
			&r.OwnerSubject, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, fmt.Errorf("content: scan run: %w", err)
		}
		r.State = RunState(state)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("content: iterate runs: %w", err)
	}
	return out, nil
}
