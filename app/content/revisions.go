package content

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Revision is one captured snapshot of a content draft's body (ISI-8179 S1).
// RevisionNo is the per-document counter (0 = baseline) that the API addresses a
// revision by; BodyMD is the full body as of that save and is populated only by
// GetRevision — ListRevisions returns metadata only (BodyMD empty) so a history
// panel stays light. ParentRevisionID records lineage ("" for the baseline).
type Revision struct {
	ID               string    `json:"id"`
	ContentID        string    `json:"contentId"`
	RevisionNo       int       `json:"revisionNo"`
	AuthorSubject    string    `json:"author"`
	AuthorRole       string    `json:"authorRole,omitempty"`
	BodyMD           string    `json:"bodyMd,omitempty"`
	ParentRevisionID string    `json:"parentRevisionId,omitempty"`
	Summary          string    `json:"summary,omitempty"`
	CreatedAt        time.Time `json:"createdAt"`
}

// captureRevision inserts a new revision for contentID inside the caller's
// transaction, assigning the next revision_no (0 if none exist yet) and linking
// parent_revision_id to the current head. It runs ONLY within the UpdateContent
// / InsertContent transactions so a snapshot and the body write it describes
// commit together — history can never record a body the draft never had.
func captureRevision(ctx context.Context, tx pgx.Tx, contentID, body, author, role, summary string) error {
	var headNo int
	var headID string
	nextNo := 0
	var parentID *string
	err := tx.QueryRow(ctx,
		`SELECT revision_no, id FROM booth.content_revisions WHERE content_id = $1 ORDER BY revision_no DESC LIMIT 1`,
		contentID).Scan(&headNo, &headID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// First revision for this document: baseline rev 0, no parent.
	case err != nil:
		return fmt.Errorf("content: revision head lookup: %w", err)
	default:
		nextNo = headNo + 1
		parentID = &headID
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO booth.content_revisions
	(id, content_id, revision_no, author_subject, author_role, body_md, parent_revision_id, summary, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())`,
		newID(), contentID, nextNo, author, role, body, parentID, summary); err != nil {
		return fmt.Errorf("content: insert revision: %w", err)
	}
	return nil
}

// revisionExists reports whether contentID has any captured revision yet, used
// by UpdateContent to lazily seed a baseline for pre-ISI-8179 rows.
func revisionExists(ctx context.Context, tx pgx.Tx, contentID string) (bool, error) {
	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM booth.content_revisions WHERE content_id = $1)`, contentID).Scan(&exists); err != nil {
		return false, fmt.Errorf("content: revision presence: %w", err)
	}
	return exists, nil
}

// ListRevisions returns a document's revision history newest-first, metadata
// only (BodyMD left empty — fetch a body with GetRevision). An empty result is
// not an error: a draft with no edits simply has no history beyond its baseline.
func (s *Store) ListRevisions(ctx context.Context, contentID string) ([]Revision, error) {
	rows, err := s.pool.Query(ctx, `
SELECT id, content_id, revision_no, author_subject, author_role, parent_revision_id, summary, created_at
  FROM booth.content_revisions WHERE content_id = $1 ORDER BY revision_no DESC`, contentID)
	if err != nil {
		return nil, fmt.Errorf("content: list revisions: %w", err)
	}
	defer rows.Close()
	var out []Revision
	for rows.Next() {
		var r Revision
		var parentID *string
		if err := rows.Scan(&r.ID, &r.ContentID, &r.RevisionNo, &r.AuthorSubject, &r.AuthorRole, &parentID, &r.Summary, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("content: scan revision: %w", err)
		}
		if parentID != nil {
			r.ParentRevisionID = *parentID
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRevision returns one snapshot (with its BodyMD) by document + revision_no,
// or ErrNotFound.
func (s *Store) GetRevision(ctx context.Context, contentID string, revisionNo int) (Revision, error) {
	var r Revision
	var parentID *string
	err := s.pool.QueryRow(ctx, `
SELECT id, content_id, revision_no, author_subject, author_role, body_md, parent_revision_id, summary, created_at
  FROM booth.content_revisions WHERE content_id = $1 AND revision_no = $2`, contentID, revisionNo).
		Scan(&r.ID, &r.ContentID, &r.RevisionNo, &r.AuthorSubject, &r.AuthorRole, &r.BodyMD, &parentID, &r.Summary, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Revision{}, ErrNotFound
	}
	if err != nil {
		return Revision{}, fmt.Errorf("content: get revision: %w", err)
	}
	if parentID != nil {
		r.ParentRevisionID = *parentID
	}
	return r, nil
}
