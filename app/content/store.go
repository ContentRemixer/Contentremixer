package content

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound is returned by Store methods when the addressed row does not
// exist. The Booth gate surfaces it as HTTP 404.
var ErrNotFound = errors.New("content: not found")

// ErrConflict is returned by UpdateContent when a ContentPatch.ExpectUpdatedAt
// optimistic-lock guard no longer matches the stored row — i.e. another writer
// updated it since the caller read it. The Booth gate surfaces it as HTTP 409.
var ErrConflict = errors.New("content: update conflict")

// Store is the Postgres persistence for the content-collaboration domain. It
// performs NO authorization (see the package comment); the §6.3 gate lives in
// booth/internal/content.
type Store struct {
	pool *pgxpool.Pool
}

// Open dials the DSN, applies the idempotent schema (a dedicated "booth"
// schema), and returns a ready Store. The caller owns Close.
func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("content: parsing DSN: %w", err)
	}
	// Resolve unqualified table names against the booth schema first.
	cfg.ConnConfig.RuntimeParams["search_path"] = "booth,public"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("content: connecting: %w", err)
	}
	if _, err := pool.Exec(ctx, schemaDDL); err != nil {
		pool.Close()
		return nil, fmt.Errorf("content: applying schema: %w", err)
	}
	return &Store{pool: pool}, nil
}

// Close releases the connection pool.
func (s *Store) Close() { s.pool.Close() }

// --- contents -------------------------------------------------------------

// contentCols is the column list shared by every contents SELECT, kept in one
// place so Insert/Get/List/Update stay in lockstep with scanContent.
const contentCols = `id, owner_subject, title, body_md, status,
	source, origin_repo, origin_issue, origin_format, target_repo, target_path, branch_prefix, base_branch, scrub_findings, pr_url,
	source_md, created_at, updated_at`

// scanContent materializes one booth.contents row. Legacy rows read back with
// zero-valued ISI-7968 fields; an empty source is normalised to SourceManual so
// callers never see the empty discriminator.
func scanContent(row scanner) (Content, error) {
	var c Content
	var status, source string
	var origin Origin
	var findings []byte
	if err := row.Scan(&c.ID, &c.OwnerSubject, &c.Title, &c.BodyMD, &status,
		&source, &origin.Repo, &origin.Issue, &origin.Format, &c.TargetRepo, &c.TargetPath, &c.BranchPrefix, &c.BaseBranch, &findings, &c.PRURL,
		&c.SourceMD, &c.CreatedAt, &c.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Content{}, ErrNotFound
		}
		return Content{}, fmt.Errorf("content: scan content: %w", err)
	}
	c.Status = ContentStatus(status)
	c.Source = ContentSource(source)
	if c.Source == "" {
		c.Source = SourceManual
	}
	if origin.Repo != "" || origin.Issue != 0 || origin.Format != "" {
		c.Origin = &origin
	}
	if len(findings) > 0 {
		if err := json.Unmarshal(findings, &c.ScrubFindings); err != nil {
			return Content{}, fmt.Errorf("content: unmarshal scrub findings: %w", err)
		}
	}
	return c, nil
}

// InsertContent stores a new row as-is (ids and owners are assigned by the
// caller — the Booth gate stamps them from the session; the ingest seam stamps
// source/origin/target).
func (s *Store) InsertContent(ctx context.Context, c Content) error {
	findings, err := marshalFindings(c.ScrubFindings)
	if err != nil {
		return err
	}
	var originRepo, originFormat string
	var originIssue int
	if c.Origin != nil {
		originRepo, originIssue, originFormat = c.Origin.Repo, c.Origin.Issue, c.Origin.Format
	}
	source := c.Source
	if source == "" {
		source = SourceManual
	}
	// Insert the draft and seed its baseline revision 0 in one transaction
	// (ISI-8179 S1): the original body is always the start of history, and a
	// draft can never exist without its baseline.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("content: begin insert tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
INSERT INTO booth.contents
	(id, owner_subject, title, body_md, status,
	 source, origin_repo, origin_issue, origin_format, target_repo, target_path, branch_prefix, base_branch, scrub_findings, pr_url,
	 source_md, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, now(), now())`,
		c.ID, c.OwnerSubject, c.Title, c.BodyMD, string(c.Status),
		string(source), originRepo, originIssue, originFormat, c.TargetRepo, c.TargetPath, c.BranchPrefix, c.BaseBranch, findings, c.PRURL, c.SourceMD); err != nil {
		return fmt.Errorf("content: insert content: %w", err)
	}
	if err := captureRevision(ctx, tx, c.ID, c.BodyMD, c.OwnerSubject, "", "baseline"); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("content: commit insert tx: %w", err)
	}
	return nil
}

// GetContent returns one row by id, or ErrNotFound.
func (s *Store) GetContent(ctx context.Context, id string) (Content, error) {
	return scanContent(s.pool.QueryRow(ctx, `SELECT `+contentCols+` FROM booth.contents WHERE id = $1`, id))
}

// ListContents returns rows ordered newest-first. ownerFilter "" means all
// owners; the §6.3 filter is decided by the gate, which passes the caller's
// subject for a DevRel and "" for an Admin.
func (s *Store) ListContents(ctx context.Context, ownerFilter string) ([]Content, error) {
	q := `SELECT ` + contentCols + ` FROM booth.contents`
	args := []any{}
	if ownerFilter != "" {
		args = append(args, ownerFilter)
		q += fmt.Sprintf(" WHERE owner_subject = $%d", len(args))
	}
	q += " ORDER BY updated_at DESC"
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("content: list contents: %w", err)
	}
	defer rows.Close()
	var out []Content
	for rows.Next() {
		c, err := scanContent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpdateContent patches the mutable columns of one row (owner, source, and
// origin are immutable — re-homing tenancy and rewriting provenance are not
// supported) and returns the updated row. A nil ContentPatch field keeps the
// stored value; a non-nil ScrubFindings replaces the stored slice. This single
// path serves the interactive PUT and the C2/C3 back-fill seams alike.
//
// It writes ONLY the columns the patch names (not a read-modify-write of every
// mutable column), so two concurrent writers of disjoint fields don't clobber
// each other — e.g. a C2 scrub back-fill of scrubFindings cannot drop a user's
// in-flight title/body edit, and vice-versa.
//
// For the SAME column it is last-writer-wins by default. A read-modify-write
// caller that DOES contend on a column (C4 WaiveFinding vs a C2 re-scrub, both
// rewriting scrub_findings) sets patch.ExpectUpdatedAt to opt into an
// optimistic-lock CAS: the UPDATE then fires only if updated_at is unchanged,
// else ErrConflict, so the caller re-reads and re-applies instead of clobbering.
func (s *Store) UpdateContent(ctx context.Context, id string, patch ContentPatch) (Content, error) {
	sets := []string{"updated_at = now()"}
	args := []any{id}
	add := func(col string, val any) {
		args = append(args, val)
		sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
	}
	if patch.Title != nil {
		add("title", *patch.Title)
	}
	if patch.BodyMD != nil {
		add("body_md", *patch.BodyMD)
	}
	if patch.Status != nil {
		add("status", string(*patch.Status))
	}
	if patch.TargetRepo != nil {
		add("target_repo", *patch.TargetRepo)
	}
	if patch.TargetPath != nil {
		add("target_path", *patch.TargetPath)
	}
	if patch.BranchPrefix != nil {
		add("branch_prefix", *patch.BranchPrefix)
	}
	if patch.BaseBranch != nil {
		add("base_branch", *patch.BaseBranch)
	}
	if patch.ScrubFindings != nil {
		findings, err := marshalFindings(patch.ScrubFindings)
		if err != nil {
			return Content{}, err
		}
		add("scrub_findings", findings)
	}
	if patch.PRURL != nil {
		add("pr_url", *patch.PRURL)
	}
	where := "id = $1"
	if patch.ExpectUpdatedAt != nil {
		args = append(args, *patch.ExpectUpdatedAt)
		where += fmt.Sprintf(" AND updated_at = $%d", len(args))
	}
	// Run the patch and any revision capture in one transaction (ISI-8179 S1):
	// the snapshot and the body write it describes must commit together. The row
	// is locked FOR UPDATE first so we read the pre-edit body (to detect a real
	// change and seed a legacy baseline) without racing a concurrent writer.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Content{}, fmt.Errorf("content: begin update tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var oldBody, owner string
	var oldFindingsJSON []byte
	err = tx.QueryRow(ctx, `SELECT body_md, owner_subject, scrub_findings FROM booth.contents WHERE id = $1 FOR UPDATE`, id).Scan(&oldBody, &owner, &oldFindingsJSON)
	if errors.Is(err, pgx.ErrNoRows) {
		return Content{}, ErrNotFound
	}
	if err != nil {
		return Content{}, fmt.Errorf("content: lock content: %w", err)
	}

	ct, err := tx.Exec(ctx, `UPDATE booth.contents SET `+strings.Join(sets, ", ")+` WHERE `+where, args...)
	if err != nil {
		return Content{}, fmt.Errorf("content: update content: %w", err)
	}
	if ct.RowsAffected() == 0 {
		// The row exists (locked above), so zero rows affected can only be a
		// CAS guard whose updated_at moved since the caller read it.
		if patch.ExpectUpdatedAt != nil {
			return Content{}, ErrConflict
		}
		return Content{}, ErrNotFound // defensive; unreachable given the lock
	}

	// Capture a snapshot only when the body actually changed — a no-op save (or
	// a patch that never set BodyMD) records nothing.
	if patch.BodyMD != nil && *patch.BodyMD != oldBody {
		// Keep comment + finding anchors attached across the edit (ISI-8180 S2),
		// in the SAME transaction as the body + revision write so an anchor can
		// never point into a body the row never committed.
		remap := newAnchorRemap(oldBody, *patch.BodyMD)
		if err := remapCommentAnchors(ctx, tx, id, remap); err != nil {
			return Content{}, err
		}
		// Only remap the STORED findings; a patch that supplies ScrubFindings
		// alongside a body edit (a C2 re-scrub) already anchored them against the
		// new body, so the main UPDATE above wrote the authoritative set.
		if patch.ScrubFindings == nil {
			if err := remapFindingAnchors(ctx, tx, id, oldFindingsJSON, remap); err != nil {
				return Content{}, err
			}
		}
		// A pre-ISI-8179 draft has no baseline yet; seed rev 0 from the pre-edit
		// body before recording the new head, so its history starts from origin.
		hasRev, err := revisionExists(ctx, tx, id)
		if err != nil {
			return Content{}, err
		}
		if !hasRev {
			if err := captureRevision(ctx, tx, id, oldBody, owner, "", "baseline"); err != nil {
				return Content{}, err
			}
		}
		summary := ""
		if patch.Summary != nil {
			summary = *patch.Summary
		}
		if err := captureRevision(ctx, tx, id, *patch.BodyMD, patch.Author, patch.AuthorRole, summary); err != nil {
			return Content{}, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return Content{}, fmt.Errorf("content: commit update tx: %w", err)
	}
	return s.GetContent(ctx, id)
}

// marshalFindings encodes scrub findings to JSONB, or SQL NULL when empty.
func marshalFindings(f []ScrubFinding) ([]byte, error) {
	if len(f) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(f)
	if err != nil {
		return nil, fmt.Errorf("content: marshal scrub findings: %w", err)
	}
	return b, nil
}

// DeleteContent removes one row; dependent comments/threads/requests cascade.
func (s *Store) DeleteContent(ctx context.Context, id string) error {
	ct, err := s.pool.Exec(ctx, `DELETE FROM booth.contents WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("content: delete content: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// --- comments -------------------------------------------------------------

// InsertComment stores a new anchored comment as-is, persisting its structured
// @mention spans as JSONB (nil/empty → SQL NULL).
func (s *Store) InsertComment(ctx context.Context, c Comment) error {
	var mentions []byte
	if len(c.Mentions) > 0 {
		var err error
		if mentions, err = json.Marshal(c.Mentions); err != nil {
			return fmt.Errorf("content: marshal mentions: %w", err)
		}
	}
	// Empty ParentID is a root comment → NULL parent (an empty string would
	// violate the self-FK). Empty assignee columns read back as an unassigned
	// (nil) Assignee.
	var parent any
	if c.ParentID != "" {
		parent = c.ParentID
	}
	kind, ref, label := assigneeCols(c.Assignee)
	// ON CONFLICT (id) DO NOTHING makes the insert idempotent by id, mirroring
	// InsertMessage: an agent deliverable posted as a reply with a deterministic id
	// (ISI-8262) is never double-posted if a partially-applied delivery retries.
	// Human comments use random ids and never collide.
	_, err := s.pool.Exec(ctx, `
INSERT INTO booth.comments (id, content_id, author_subject, body, anchor_start, anchor_end, anchor_quote, mentions, parent_comment_id, assignee_kind, assignee_ref, assignee_label, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, now())
ON CONFLICT (id) DO NOTHING`,
		c.ID, c.ContentID, c.AuthorSubject, c.Body, c.Anchor.Start, c.Anchor.End, c.Anchor.Quote, mentions, parent, kind, ref, label)
	if err != nil {
		return fmt.Errorf("content: insert comment: %w", err)
	}
	return nil
}

// assigneeCols flattens an Assignee (or nil) into the three comment columns;
// nil → all empty (unassigned). scanAssignee is the inverse.
func assigneeCols(a *Assignee) (kind, ref, label string) {
	if a == nil {
		return "", "", ""
	}
	return string(a.Kind), a.Ref, a.Label
}

// scanAssignee rebuilds an Assignee from the three columns; an empty kind means
// unassigned (nil).
func scanAssignee(kind, ref, label string) *Assignee {
	if kind == "" {
		return nil
	}
	return &Assignee{Kind: MentionKind(kind), Ref: ref, Label: label}
}

// ListComments returns one document's comments oldest-first, each with its
// structured @mention spans attached.
func (s *Store) ListComments(ctx context.Context, contentID string) ([]Comment, error) {
	rows, err := s.pool.Query(ctx, `
SELECT id, content_id, author_subject, body, anchor_start, anchor_end, anchor_quote, anchor_stale, mentions, resolved, created_at,
       COALESCE(parent_comment_id, ''), assignee_kind, assignee_ref, assignee_label
  FROM booth.comments WHERE content_id = $1 ORDER BY created_at ASC`, contentID)
	if err != nil {
		return nil, fmt.Errorf("content: list comments: %w", err)
	}
	defer rows.Close()
	var out []Comment
	for rows.Next() {
		var c Comment
		var mentions []byte
		var aKind, aRef, aLabel string
		if err := rows.Scan(&c.ID, &c.ContentID, &c.AuthorSubject, &c.Body,
			&c.Anchor.Start, &c.Anchor.End, &c.Anchor.Quote, &c.Anchor.Stale, &mentions, &c.Resolved, &c.CreatedAt,
			&c.ParentID, &aKind, &aRef, &aLabel); err != nil {
			return nil, fmt.Errorf("content: scan comment: %w", err)
		}
		c.Assignee = scanAssignee(aKind, aRef, aLabel)
		if len(mentions) > 0 {
			if err := json.Unmarshal(mentions, &c.Mentions); err != nil {
				return nil, fmt.Errorf("content: unmarshal mentions: %w", err)
			}
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetCommentResolved toggles a comment's resolved flag, scoped to its parent
// document so a comment can't be resolved through the wrong content id. It
// returns the updated comment, or ErrNotFound when no such comment exists under
// that document (ISI-7821 P4).
func (s *Store) SetCommentResolved(ctx context.Context, id, contentID string, resolved bool) (Comment, error) {
	var c Comment
	err := s.pool.QueryRow(ctx, `
UPDATE booth.comments SET resolved = $3
 WHERE id = $1 AND content_id = $2
 RETURNING id, content_id, author_subject, body, anchor_start, anchor_end, anchor_quote, anchor_stale, resolved, created_at`,
		id, contentID, resolved).Scan(&c.ID, &c.ContentID, &c.AuthorSubject, &c.Body,
		&c.Anchor.Start, &c.Anchor.End, &c.Anchor.Quote, &c.Anchor.Stale, &c.Resolved, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Comment{}, ErrNotFound
	}
	if err != nil {
		return Comment{}, fmt.Errorf("content: set comment resolved: %w", err)
	}
	return c, nil
}

// SetCommentAssignee sets (or, with a nil assignee, clears) the thread assignee
// on one comment, scoped to its parent document. It returns the updated comment,
// or ErrNotFound when no such comment exists under that document (ISI-8261 WS1).
func (s *Store) SetCommentAssignee(ctx context.Context, id, contentID string, a *Assignee) (Comment, error) {
	kind, ref, label := assigneeCols(a)
	var c Comment
	var mentions []byte
	var aKind, aRef, aLabel string
	err := s.pool.QueryRow(ctx, `
UPDATE booth.comments SET assignee_kind = $3, assignee_ref = $4, assignee_label = $5
 WHERE id = $1 AND content_id = $2
 RETURNING id, content_id, author_subject, body, anchor_start, anchor_end, anchor_quote, anchor_stale, mentions, resolved, created_at,
           COALESCE(parent_comment_id, ''), assignee_kind, assignee_ref, assignee_label`,
		id, contentID, kind, ref, label).Scan(&c.ID, &c.ContentID, &c.AuthorSubject, &c.Body,
		&c.Anchor.Start, &c.Anchor.End, &c.Anchor.Quote, &c.Anchor.Stale, &mentions, &c.Resolved, &c.CreatedAt,
		&c.ParentID, &aKind, &aRef, &aLabel)
	if errors.Is(err, pgx.ErrNoRows) {
		return Comment{}, ErrNotFound
	}
	if err != nil {
		return Comment{}, fmt.Errorf("content: set comment assignee: %w", err)
	}
	if len(mentions) > 0 {
		if err := json.Unmarshal(mentions, &c.Mentions); err != nil {
			return Comment{}, fmt.Errorf("content: unmarshal mentions: %w", err)
		}
	}
	c.Assignee = scanAssignee(aKind, aRef, aLabel)
	return c, nil
}

// --- review threads ---------------------------------------------------------

// InsertThread stores a thread and its first message in one transaction — a
// thread always opens with its opening message.
func (s *Store) InsertThread(ctx context.Context, t ReviewThread, first ReviewMessage) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("content: begin thread tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
INSERT INTO booth.review_threads (id, content_id, subject, status, created_by, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, now(), now())`,
		t.ID, t.ContentID, t.Subject, string(t.Status), t.CreatedBy); err != nil {
		return fmt.Errorf("content: insert thread: %w", err)
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO booth.review_messages (id, thread_id, author_subject, body, created_at)
VALUES ($1, $2, $3, $4, now())`,
		first.ID, t.ID, first.AuthorSubject, first.Body); err != nil {
		return fmt.Errorf("content: insert opening message: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("content: commit thread tx: %w", err)
	}
	return nil
}

// GetThread returns one thread by id with its messages attached oldest-first
// (like ListThreads), or ErrNotFound. Hydrating messages here keeps the
// create/reply/resolve responses non-nil — a message-less thread marshals
// Messages as JSON null and crashes the Review tab's unguarded map (ISI-8307).
func (s *Store) GetThread(ctx context.Context, id string) (ReviewThread, error) {
	row := s.pool.QueryRow(ctx, `
SELECT id, content_id, subject, status, created_by, created_at, updated_at
  FROM booth.review_threads WHERE id = $1`, id)
	var t ReviewThread
	var status string
	if err := row.Scan(&t.ID, &t.ContentID, &t.Subject, &status, &t.CreatedBy, &t.CreatedAt, &t.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ReviewThread{}, ErrNotFound
		}
		return ReviewThread{}, fmt.Errorf("content: get thread: %w", err)
	}
	t.Status = ThreadStatus(status)
	msgs, err := s.messagesFor(ctx, []string{t.ID})
	if err != nil {
		return ReviewThread{}, err
	}
	t.Messages = msgs[t.ID]
	return t, nil
}

// ListThreads returns one document's threads newest-first, each with its
// messages attached oldest-first.
func (s *Store) ListThreads(ctx context.Context, contentID string) ([]ReviewThread, error) {
	rows, err := s.pool.Query(ctx, `
SELECT id, content_id, subject, status, created_by, created_at, updated_at
  FROM booth.review_threads WHERE content_id = $1 ORDER BY updated_at DESC`, contentID)
	if err != nil {
		return nil, fmt.Errorf("content: list threads: %w", err)
	}
	defer rows.Close()
	var out []ReviewThread
	for rows.Next() {
		var t ReviewThread
		var status string
		if err := rows.Scan(&t.ID, &t.ContentID, &t.Subject, &status, &t.CreatedBy, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, fmt.Errorf("content: scan thread: %w", err)
		}
		t.Status = ThreadStatus(status)
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ids := make([]string, len(out))
	for i := range out {
		ids[i] = out[i].ID
	}
	msgs, err := s.messagesFor(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Messages = msgs[out[i].ID]
	}
	return out, nil
}

// messagesFor fetches the messages of the given threads in one round-trip,
// grouped by thread id, oldest-first.
func (s *Store) messagesFor(ctx context.Context, threadIDs []string) (map[string][]ReviewMessage, error) {
	out := make(map[string][]ReviewMessage)
	if len(threadIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
SELECT id, thread_id, author_subject, body, is_agent, created_at
  FROM booth.review_messages WHERE thread_id = ANY($1) ORDER BY created_at ASC`, threadIDs)
	if err != nil {
		return nil, fmt.Errorf("content: list messages: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m ReviewMessage
		if err := rows.Scan(&m.ID, &m.ThreadID, &m.AuthorSubject, &m.Body, &m.IsAgent, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("content: scan message: %w", err)
		}
		out[m.ThreadID] = append(out[m.ThreadID], m)
	}
	return out, rows.Err()
}

// InsertMessage appends one message to a thread and bumps the thread's
// updated_at (the discussion's recency signal).
func (s *Store) InsertMessage(ctx context.Context, m ReviewMessage) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("content: begin message tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// ON CONFLICT DO NOTHING makes the insert idempotent by id: a deliverable
	// posted with a deterministic id (see the gate's result callback) is never
	// double-posted if the agent retries a partially-applied delivery. Normal
	// replies use random ids and never collide (ISI-7820).
	if _, err := tx.Exec(ctx, `
INSERT INTO booth.review_messages (id, thread_id, author_subject, body, is_agent, created_at)
VALUES ($1, $2, $3, $4, $5, now())
ON CONFLICT (id) DO NOTHING`,
		m.ID, m.ThreadID, m.AuthorSubject, m.Body, m.IsAgent); err != nil {
		return fmt.Errorf("content: insert message: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE booth.review_threads SET updated_at = now() WHERE id = $1`, m.ThreadID); err != nil {
		return fmt.Errorf("content: touch thread: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("content: commit message tx: %w", err)
	}
	return nil
}

// SetThreadStatus updates a thread's open/resolved status.
func (s *Store) SetThreadStatus(ctx context.Context, id string, status ThreadStatus) error {
	ct, err := s.pool.Exec(ctx, `UPDATE booth.review_threads SET status = $2, updated_at = now() WHERE id = $1`, id, string(status))
	if err != nil {
		return fmt.Errorf("content: set thread status: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// --- review verdicts ---------------------------------------------------------

// InsertReviewVerdict appends one reviewer verdict (ISI-8280). Rows are
// append-only; the latest row per reviewer is that reviewer's current verdict.
func (s *Store) InsertReviewVerdict(ctx context.Context, v ReviewVerdict) error {
	if _, err := s.pool.Exec(ctx, `
INSERT INTO booth.review_verdicts (id, content_id, reviewer_subject, verdict, note, created_at)
VALUES ($1, $2, $3, $4, $5, now())`,
		v.ID, v.ContentID, v.ReviewerSubject, v.Verdict, v.Note); err != nil {
		return fmt.Errorf("content: insert review verdict: %w", err)
	}
	return nil
}

// ListReviewVerdicts returns the latest verdict per reviewer for a document,
// newest-first (ISI-8280). Append-only history stays in the table; the inner
// DISTINCT ON collapses each reviewer to their most recent row so the panel
// shows one current verdict per reviewer.
func (s *Store) ListReviewVerdicts(ctx context.Context, contentID string) ([]ReviewVerdict, error) {
	rows, err := s.pool.Query(ctx, `
SELECT id, content_id, reviewer_subject, verdict, note, created_at FROM (
  SELECT DISTINCT ON (reviewer_subject) id, content_id, reviewer_subject, verdict, note, created_at
    FROM booth.review_verdicts WHERE content_id = $1
    ORDER BY reviewer_subject, created_at DESC
) latest ORDER BY created_at DESC`, contentID)
	if err != nil {
		return nil, fmt.Errorf("content: list review verdicts: %w", err)
	}
	defer rows.Close()
	var out []ReviewVerdict
	for rows.Next() {
		var v ReviewVerdict
		if err := rows.Scan(&v.ID, &v.ContentID, &v.ReviewerSubject, &v.Verdict, &v.Note, &v.CreatedAt); err != nil {
			return nil, fmt.Errorf("content: scan review verdict: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// --- illustration requests ---------------------------------------------------

// RequestFilter narrows ListIllustrationRequests. Empty fields mean "no
// filter". VisibleTo is the §6.3 work-queue visibility the gate computes: when
// set, only rows the subject owns OR is assigned to are returned ("" means all
// rows — used by the Admin path and the store integration tests).
type RequestFilter struct {
	Owner     string
	Assignee  string
	Status    IllustrationStatus
	VisibleTo string
}

// InsertIllustrationRequest stores a new request as-is. An empty Kind defaults
// to KindDesign (the original illustration flow) for back-compat.
func (s *Store) InsertIllustrationRequest(ctx context.Context, r IllustrationRequest) error {
	var anchor []byte
	if r.Anchor != nil {
		var err error
		anchor, err = json.Marshal(r.Anchor)
		if err != nil {
			return fmt.Errorf("content: marshal anchor: %w", err)
		}
	}
	if r.Kind == "" {
		r.Kind = KindDesign
	}
	// ON CONFLICT (id) DO NOTHING makes the insert idempotent by id: the comment-
	// assignment path (ISI-8262) keys the request id on the comment, so
	// re-asserting the same agent assignment never spawns a duplicate request.
	// Illustration/mention creates use random ids and never collide.
	if _, err := s.pool.Exec(ctx, `
INSERT INTO booth.illustration_requests (id, content_id, owner_subject, assigned_agent, kind, status, brief, anchor, thread_id, comment_id, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, now(), now())
ON CONFLICT (id) DO NOTHING`,
		r.ID, r.ContentID, r.OwnerSubject, r.AssignedAgent, string(r.Kind), string(r.Status), r.Brief, anchor, nullStr(r.ThreadID), nullStr(r.CommentID)); err != nil {
		return fmt.Errorf("content: insert agent request: %w", err)
	}
	return nil
}

// GetIllustrationRequest returns one row by id, or ErrNotFound.
func (s *Store) GetIllustrationRequest(ctx context.Context, id string) (IllustrationRequest, error) {
	return s.scanRequest(s.pool.QueryRow(ctx, `
SELECT id, content_id, owner_subject, assigned_agent, kind, status, brief, anchor, thread_id, comment_id, retry_count, last_error, asset_url, asset_mime, asset_width, asset_height, revision_notes, created_at, updated_at
  FROM booth.illustration_requests WHERE id = $1`, id))
}

// ListIllustrationRequests returns rows matching the filter, newest-first.
func (s *Store) ListIllustrationRequests(ctx context.Context, f RequestFilter) ([]IllustrationRequest, error) {
	q := `SELECT id, content_id, owner_subject, assigned_agent, kind, status, brief, anchor, thread_id, comment_id, retry_count, last_error, asset_url, asset_mime, asset_width, asset_height, revision_notes, created_at, updated_at
  FROM booth.illustration_requests`
	var conds []string
	var args []any
	add := func(cond string, val any) {
		args = append(args, val)
		conds = append(conds, fmt.Sprintf(cond, len(args)))
	}
	if f.Owner != "" {
		add("owner_subject = $%d", f.Owner)
	}
	if f.Assignee != "" {
		add("assigned_agent = $%d", f.Assignee)
	}
	if f.Status != "" {
		add("status = $%d", string(f.Status))
	}
	if f.VisibleTo != "" {
		args = append(args, f.VisibleTo)
		conds = append(conds, fmt.Sprintf("(owner_subject = $%d OR assigned_agent = $%d)", len(args), len(args)))
	}
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY updated_at DESC"
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("content: list illustration requests: %w", err)
	}
	defer rows.Close()
	var out []IllustrationRequest
	for rows.Next() {
		r, err := s.scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// scanner is the shared row-scan surface of QueryRow and Rows.
type scanner interface{ Scan(dest ...any) error }

// scanRequest materializes one illustration_requests (agent request) row.
func (s *Store) scanRequest(row scanner) (IllustrationRequest, error) {
	var r IllustrationRequest
	var kind, status string
	var anchor, revisionNotes []byte
	var threadID, commentID, lastError *string
	if err := row.Scan(&r.ID, &r.ContentID, &r.OwnerSubject, &r.AssignedAgent, &kind, &status, &r.Brief, &anchor, &threadID, &commentID, &r.RetryCount, &lastError, &r.AssetURL, &r.AssetMime, &r.AssetWidth, &r.AssetHeight, &revisionNotes, &r.CreatedAt, &r.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return IllustrationRequest{}, ErrNotFound
		}
		return IllustrationRequest{}, fmt.Errorf("content: scan agent request: %w", err)
	}
	r.Kind = AgentRequestKind(kind)
	r.Status = IllustrationStatus(status)
	// Derive the WS0 scheduling phase (ISI-8313): in-flight requests carry
	// queued/running; settled ones get "" (omitted on the wire). This is the
	// single materialization point for both the list and get read paths the FE
	// comment chip consumes, so the phase is always consistent with the status.
	r.Phase = ActiveRunPhase(r.Status)
	if threadID != nil {
		r.ThreadID = *threadID
	}
	if commentID != nil {
		r.CommentID = *commentID
	}
	if lastError != nil {
		r.LastError = *lastError
	}
	if revisionNotes != nil {
		if err := json.Unmarshal(revisionNotes, &r.RevisionNotes); err != nil {
			return IllustrationRequest{}, fmt.Errorf("content: unmarshal revision notes: %w", err)
		}
	}
	if anchor != nil {
		var a Anchor
		if err := json.Unmarshal(anchor, &a); err != nil {
			return IllustrationRequest{}, fmt.Errorf("content: unmarshal anchor: %w", err)
		}
		r.Anchor = &a
	}
	return r, nil
}

// nullStr maps "" to a SQL NULL so an unset thread_id stays NULL (not "").
func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// UpdateIllustrationRequest patches status and/or assignee and returns the
// updated row. Transition legality is the gate's decision, not the store's.
func (s *Store) UpdateIllustrationRequest(ctx context.Context, id string, status *IllustrationStatus, assignedAgent *string) (IllustrationRequest, error) {
	cur, err := s.GetIllustrationRequest(ctx, id)
	if err != nil {
		return IllustrationRequest{}, err
	}
	if status != nil {
		cur.Status = *status
	}
	if assignedAgent != nil {
		cur.AssignedAgent = *assignedAgent
	}
	// A row (re-)entering `requested` gets a fresh retry budget: retry_count only
	// ever increments (RequeueWithRetry) and is never otherwise reset, so without
	// this any accrued retries carry into the new round and one transient failure
	// exhausts the budget → silent `failed` (ISI-8295). Non-`requested` targets
	// leave retry_count untouched.
	if _, err := s.pool.Exec(ctx, `
UPDATE booth.illustration_requests
   SET status = $2, assigned_agent = $3, updated_at = now(),
       retry_count = CASE WHEN $2 = 'requested' THEN 0 ELSE retry_count END
 WHERE id = $1`,
		id, string(cur.Status), cur.AssignedAgent); err != nil {
		return IllustrationRequest{}, fmt.Errorf("content: update illustration request: %w", err)
	}
	return s.GetIllustrationRequest(ctx, id)
}

// ClaimRequest atomically moves a row requested → in_progress and reports
// whether THIS call won the claim (ISI-8133 S1 AC3). It is the fulfillment
// consumer's double-dispatch guard: the status predicate in the UPDATE means
// only the first of two concurrent claims (or two reconcile passes / two
// operator replicas) touches a row, so the loop is correct WITHOUT leader
// election. A row not in `requested` (already claimed, cancelled, delivered,
// failed) matches 0 rows and returns claimed=false — never clobbered.
//
// Unlike UpdateIllustrationRequest this path is system-privileged (the operator
// has no session), so it is unguarded-by-session but strictly status-guarded.
func (s *Store) ClaimRequest(ctx context.Context, id string) (bool, error) {
	ct, err := s.pool.Exec(ctx, `
UPDATE booth.illustration_requests
   SET status = 'in_progress', updated_at = now()
 WHERE id = $1 AND status = 'requested'`, id)
	if err != nil {
		return false, fmt.Errorf("content: claim request: %w", err)
	}
	return ct.RowsAffected() == 1, nil
}

// RequeueWithRetry records a failed fulfillment on an in_progress row and
// decides its next state in a SINGLE statement — no read-modify-write race
// (ISI-8133 S1 AC4). If retry_count < maxRetries the row returns to `requested`
// (retry_count++), to be re-claimed on a later tick; otherwise it moves to the
// terminal `failed` status. Either way last_error is set. The resulting status
// is returned so the consumer can log/meter retry exhaustion. The UPDATE is
// guarded on status = 'in_progress', so a row that was cancelled or re-claimed
// out from under the worker is left untouched and reported as ErrNotFound.
func (s *Store) RequeueWithRetry(ctx context.Context, id, errMsg string, maxRetries int) (IllustrationStatus, error) {
	var status string
	err := s.pool.QueryRow(ctx, `
UPDATE booth.illustration_requests
   SET status      = CASE WHEN retry_count < $3 THEN 'requested' ELSE 'failed' END,
       retry_count = CASE WHEN retry_count < $3 THEN retry_count + 1 ELSE retry_count END,
       last_error  = $2,
       updated_at  = now()
 WHERE id = $1 AND status = 'in_progress'
 RETURNING status`, id, errMsg, maxRetries).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("content: requeue with retry: %w", err)
	}
	return IllustrationStatus(status), nil
}

// MarkDelivered moves a row in_progress → delivered and reports whether the
// transition fired (ISI-8133 S1 AC5). It is status-guarded so a row that was
// cancelled or re-claimed since the worker started is NOT clobbered back to
// delivered — delivered=false signals the caller the row moved on.
func (s *Store) MarkDelivered(ctx context.Context, id string) (bool, error) {
	ct, err := s.pool.Exec(ctx, `
UPDATE booth.illustration_requests
   SET status = 'delivered', updated_at = now()
 WHERE id = $1 AND status = 'in_progress'`, id)
	if err != nil {
		return false, fmt.Errorf("content: mark delivered: %w", err)
	}
	return ct.RowsAffected() == 1, nil
}

// RequestChanges is the owner's "send this delivered design back for rework"
// transition (ISI-8230): in ONE status-guarded statement it APPENDS the
// feedback note to the request's revision_notes history AND moves the row
// delivered → requested, so the fulfillment consumer (which polls `requested`)
// re-claims it and re-runs the designer with no new operator code. It reports
// whether THIS call fired the transition.
//
// Idempotency is by the status predicate, exactly like ClaimRequest/MarkDelivered:
// after a successful call the row is `requested`, so a retried call matches 0
// rows (fired=false) and neither re-appends the note nor re-flips the status — a
// partially-applied request-changes (e.g. the thread post committed but the HTTP
// response was lost) is safe to retry. A row not in `delivered` (already
// re-requested, cancelled, accepted) likewise matches 0 rows and is never
// clobbered. The append uses `||` on a COALESCEd array so the first note on a
// pre-ISI-8230 (NULL) row starts a fresh `[]`.
func (s *Store) RequestChanges(ctx context.Context, id string, note RevisionNote) (bool, error) {
	b, err := json.Marshal([]RevisionNote{note})
	if err != nil {
		return false, fmt.Errorf("content: marshal revision note: %w", err)
	}
	// retry_count is reset to 0: each rework round re-enters `requested` and must
	// get a fresh DefaultMaxRetries budget. Without this a prior round's accrued
	// retries carry over, so one transient media-actor failure in a later round
	// silently exhausts the budget and flips the row to `failed` (ISI-8295).
	ct, err := s.pool.Exec(ctx, `
UPDATE booth.illustration_requests
   SET revision_notes = COALESCE(revision_notes, '[]'::jsonb) || $2::jsonb,
       status         = 'requested',
       retry_count    = 0,
       updated_at     = now()
 WHERE id = $1 AND status = 'delivered'`, id, b)
	if err != nil {
		return false, fmt.Errorf("content: request changes: %w", err)
	}
	return ct.RowsAffected() == 1, nil
}

// RequeueByComment is the comment-reopen re-run (ISI-8262 WS2): when a human
// reopens an agent-resolved comment, the request linked to that comment is sent
// back for a fresh run. It is RequestChanges keyed on comment_id instead of the
// request id — ONE status-guarded statement that appends the reopen note to the
// request's revision history AND moves it delivered → requested, so the
// fulfillment consumer re-claims and re-runs the agent with the reopen feedback
// folded in (ISI-8232), with no new operator code. It reports whether THIS call
// fired the transition. A comment with no linked request, or a request not in
// `delivered` (never delivered, already re-requested, cancelled), matches 0 rows
// (fired=false) and is left untouched — so calling it on every reopen is safe.
func (s *Store) RequeueByComment(ctx context.Context, commentID string, note RevisionNote) (bool, error) {
	b, err := json.Marshal([]RevisionNote{note})
	if err != nil {
		return false, fmt.Errorf("content: marshal revision note: %w", err)
	}
	// retry_count reset: same fresh-budget-per-rework-round invariant as
	// RequestChanges — a comment-reopen round must not inherit a prior round's
	// accrued retries, which would silently exhaust → `failed` (ISI-8295).
	ct, err := s.pool.Exec(ctx, `
UPDATE booth.illustration_requests
   SET revision_notes = COALESCE(revision_notes, '[]'::jsonb) || $2::jsonb,
       status         = 'requested',
       retry_count    = 0,
       updated_at     = now()
 WHERE comment_id = $1 AND status = 'delivered'`, commentID, b)
	if err != nil {
		return false, fmt.Errorf("content: requeue by comment: %w", err)
	}
	return ct.RowsAffected() == 1, nil
}

// SetRequestAsset stamps the first-class design-asset reference onto a request
// row (ISI-8207 Phase 1 BE). It is the store half of the delivery transition:
// the gate stores the blob (InsertAttachment) then records the served URL +
// metadata here, alongside (not replacing) the legacy text deliverable. The
// write is unconditional on status — the gate has already validated the move to
// `delivered` — and is a no-op-safe overwrite so a retried delivery re-stamps
// the same values.
func (s *Store) SetRequestAsset(ctx context.Context, id string, a AssetRef) error {
	ct, err := s.pool.Exec(ctx, `
UPDATE booth.illustration_requests
   SET asset_url = $2, asset_mime = $3, asset_width = $4, asset_height = $5, updated_at = now()
 WHERE id = $1`, id, a.URL, a.Mime, a.Width, a.Height)
	if err != nil {
		return fmt.Errorf("content: set request asset: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetIllustrationRequestThread links a review thread to an existing request row
// (ISI-8256). It is the persistence half of the request-changes lazy path: the
// gate opens a thread for a threadless request (the standard UI flow never
// sends one) and stamps it here so later rework rounds and deliveries find the
// same thread. Like SetRequestAsset, the write is unconditional on status (the
// gate has already validated the transition) and idempotent on retry.
func (s *Store) SetIllustrationRequestThread(ctx context.Context, id, threadID string) error {
	ct, err := s.pool.Exec(ctx, "UPDATE booth.illustration_requests SET thread_id = $2, updated_at = now() WHERE id = $1", id, threadID)
	if err != nil {
		return fmt.Errorf("content: set request thread: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// AssetRef is the stored asset's reference (URL + metadata) written onto a
// request by SetRequestAsset.
type AssetRef struct {
	URL    string
	Mime   string
	Width  int
	Height int
}

// InsertAttachment stores one binary asset's bytes (ISI-8207 Phase 1 BE). The id
// is caller-supplied and deterministic (keyed on the request) so a retried
// delivery UPSERTs the same row rather than piling up duplicate blobs. The bytes
// are served by URL via GetAttachment, never base64-inlined into a comment.
func (s *Store) InsertAttachment(ctx context.Context, a Attachment) error {
	if _, err := s.pool.Exec(ctx, `
INSERT INTO booth.attachments (id, content_id, mime, width, height, bytes, created_at)
VALUES ($1, $2, $3, $4, $5, $6, now())
ON CONFLICT (id) DO UPDATE
   SET content_id = EXCLUDED.content_id, mime = EXCLUDED.mime,
       width = EXCLUDED.width, height = EXCLUDED.height, bytes = EXCLUDED.bytes`,
		a.ID, nullStr(a.ContentID), a.Mime, a.Width, a.Height, a.Bytes); err != nil {
		return fmt.Errorf("content: insert attachment: %w", err)
	}
	return nil
}

// GetAttachment returns one stored asset (bytes + metadata) by id, or
// ErrNotFound. Authorization (§6.3 over the owning draft) is the gate's job.
func (s *Store) GetAttachment(ctx context.Context, id string) (Attachment, error) {
	var a Attachment
	var contentID *string
	err := s.pool.QueryRow(ctx, `
SELECT id, content_id, mime, width, height, bytes, created_at
  FROM booth.attachments WHERE id = $1`, id).
		Scan(&a.ID, &contentID, &a.Mime, &a.Width, &a.Height, &a.Bytes, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Attachment{}, ErrNotFound
	}
	if err != nil {
		return Attachment{}, fmt.Errorf("content: get attachment: %w", err)
	}
	if contentID != nil {
		a.ContentID = *contentID
	}
	return a, nil
}

// AttachmentURL is the served path for a stored asset. The FE renders the asset
// from this URL (GET /v1/attachments/{id}); the bytes are never base64-inlined.
func AttachmentURL(id string) string { return "/v1/attachments/" + id }

// AttachmentIDForRequest derives the deterministic blob id for a request's
// delivered asset. Keyed on the request so a retried delivery UPSERTs the same
// row (InsertAttachment is ON CONFLICT) rather than leaking duplicate blobs.
func AttachmentIDForRequest(reqID string) string { return "asset-" + reqID }

// b64whitespace strips the newlines some MIME base64 encoders wrap at — the
// base64 alphabet never contains whitespace, so this only removes framing.
var b64whitespace = strings.NewReplacer("\n", "", "\r", "", " ", "", "\t", "")

// BuildAsset decodes an inline image payload into the blob to store and the
// reference to stamp onto a request (ISI-8207 / ISI-8208). It is the single
// source of truth shared by the agent-delivery gate (booth) and the automated
// media-actor path (fulfill consumer) so both land byte-identical assets.
//
// data is base64; a "data:<mime>;base64,<payload>" data-URL envelope is accepted
// and its mime adopted when the mime argument is empty. The mime is sniffed from
// the bytes as a last resort so a delivered asset always carries a servable
// content type. Empty/undecodable bytes are an ErrBadRequest — a design delivery
// must carry a real image. The returned Attachment id and AssetRef URL are
// derived deterministically from reqID.
//
// It returns PLAIN errors (no sentinel): the decode failure classification is
// each caller's concern — the agent-delivery gate wraps it as ErrBadRequest
// (→HTTP 400), the automated consumer treats it as a transient fulfillment
// failure (→requeue). BuildAsset handles ONLY inline bytes; a caller holding an
// already-fetchable external URL (e.g. a non-default media-actor ASSET_SINK)
// must stamp that URL onto the asset field directly rather than routing it here.
func BuildAsset(reqID, contentID, data, mime string, width, height int) (Attachment, AssetRef, error) {
	data = strings.TrimSpace(data)
	mime = strings.TrimSpace(mime)
	if strings.HasPrefix(data, "data:") {
		if comma := strings.IndexByte(data, ','); comma >= 0 {
			meta := data[len("data:"):comma]
			data = data[comma+1:]
			if mime == "" {
				mime = meta
				if semi := strings.IndexByte(meta, ';'); semi >= 0 {
					mime = meta[:semi]
				}
			}
		}
	}
	raw, err := base64.StdEncoding.DecodeString(b64whitespace.Replace(data))
	if err != nil {
		return Attachment{}, AssetRef{}, fmt.Errorf("asset data is not valid base64: %w", err)
	}
	if len(raw) == 0 {
		return Attachment{}, AssetRef{}, errors.New("asset carries no bytes")
	}
	if mime == "" {
		mime = http.DetectContentType(raw)
	}
	id := AttachmentIDForRequest(reqID)
	att := Attachment{ID: id, ContentID: contentID, Mime: mime, Width: width, Height: height, Bytes: raw}
	ref := AssetRef{URL: AttachmentURL(id), Mime: mime, Width: width, Height: height}
	return att, ref, nil
}
