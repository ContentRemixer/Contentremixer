package content

// schemaDDL is the forward-only, idempotent migration for the content-
// collaboration tables (ISI-7208, plan §3.3: app-domain data in a Booth-owned
// Postgres schema, reusing the live pgvector instance, ISI-7148). Every
// statement is CREATE … IF NOT EXISTS so Booth can apply it on every startup —
// the same discipline as the rag and review stores.
//
// All tables live in the dedicated "booth" schema so the Booth-owned domain
// stays separate from the operator's persona corpus in public.
const schemaDDL = `
CREATE SCHEMA IF NOT EXISTS booth;

-- Working/draft documents (the DB half of §0.3; published artifacts go to
-- GitHub via the PR path, ISI-7085).
CREATE TABLE IF NOT EXISTS booth.contents (
    id            TEXT        PRIMARY KEY,
    owner_subject TEXT        NOT NULL,
    title         TEXT        NOT NULL,
    body_md       TEXT        NOT NULL DEFAULT '',
    status        TEXT        NOT NULL DEFAULT 'draft',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS contents_owner_idx ON booth.contents (owner_subject);

-- ISI-7968 (Part 2 C1): /content becomes the hub for recycled + manual content.
-- Additive, idempotent columns so existing (manual) rows keep working — each
-- defaults to the back-compat value, so a pre-redesign row reads as a manual
-- draft with no origin/target/findings/PR. ADD COLUMN IF NOT EXISTS is a no-op
-- once applied, matching the apply-on-every-startup discipline above.
ALTER TABLE booth.contents ADD COLUMN IF NOT EXISTS source         TEXT  NOT NULL DEFAULT 'manual';
ALTER TABLE booth.contents ADD COLUMN IF NOT EXISTS origin_repo    TEXT  NOT NULL DEFAULT '';
ALTER TABLE booth.contents ADD COLUMN IF NOT EXISTS origin_issue   INT   NOT NULL DEFAULT 0;
-- ISI-8124: the resolved output format is part of the recycle dedup key so one
-- issue labelled for several formats yields one draft per format, while a
-- webhook re-delivery of the SAME format still dedups. Empty default keeps
-- pre-redesign/manual rows unchanged.
ALTER TABLE booth.contents ADD COLUMN IF NOT EXISTS origin_format  TEXT  NOT NULL DEFAULT '';
ALTER TABLE booth.contents ADD COLUMN IF NOT EXISTS target_repo    TEXT  NOT NULL DEFAULT '';
ALTER TABLE booth.contents ADD COLUMN IF NOT EXISTS target_path    TEXT  NOT NULL DEFAULT '';
ALTER TABLE booth.contents ADD COLUMN IF NOT EXISTS scrub_findings JSONB;
ALTER TABLE booth.contents ADD COLUMN IF NOT EXISTS pr_url         TEXT  NOT NULL DEFAULT '';
-- ISI-8066 (ISI-8059 follow-up): the publish route's branch config, stamped at
-- deposit when a per-DevRel delivery route matches. Empty defaults keep the
-- publisher's own ("content/" prefix, "main" base) for pre-redesign/unrouted rows.
ALTER TABLE booth.contents ADD COLUMN IF NOT EXISTS branch_prefix  TEXT  NOT NULL DEFAULT '';
ALTER TABLE booth.contents ADD COLUMN IF NOT EXISTS base_branch    TEXT  NOT NULL DEFAULT '';
-- ISI-8056 (Part 2 B2): the captured source text a recycled draft was generated
-- from (pipeline Sample.Body), so a reviewer can compare source↔generated. Empty
-- for manual drafts and for recycle drafts deposited before capture.
ALTER TABLE booth.contents ADD COLUMN IF NOT EXISTS source_md      TEXT  NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS contents_source_idx ON booth.contents (source);

-- Anchored inline comments: text-range anchors over contents.body_md.
CREATE TABLE IF NOT EXISTS booth.comments (
    id             TEXT        PRIMARY KEY,
    content_id     TEXT        NOT NULL REFERENCES booth.contents(id) ON DELETE CASCADE,
    author_subject TEXT        NOT NULL,
    body           TEXT        NOT NULL,
    anchor_start   INT         NOT NULL,
    anchor_end     INT         NOT NULL,
    anchor_quote   TEXT        NOT NULL DEFAULT '',
    resolved       BOOLEAN     NOT NULL DEFAULT false,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS comments_content_idx ON booth.comments (content_id);

-- Structured @mention spans on a comment (plan §6 P2): a JSONB array of
-- {kind,ref,label,start,end} so P3 can resolve mentions to tracked work
-- server-side without re-parsing prose. Added forward-only so existing rows
-- keep NULL (read back as an empty slice).
ALTER TABLE booth.comments ADD COLUMN IF NOT EXISTS mentions JSONB;

-- ISI-8180 (S2): the anchor-remapping engine flags a comment whose quoted span
-- a body edit deleted/rewrote so the UI can show it as orphaned. Added
-- forward-only; existing rows read back false (anchor still placed). Finding
-- anchors carry the same flag inside the scrub_findings JSONB, which round-trips
-- the new struct field with no migration.
ALTER TABLE booth.comments ADD COLUMN IF NOT EXISTS anchor_stale BOOLEAN NOT NULL DEFAULT false;

-- ISI-8261 (WS1): threaded replies + assignment on comments (unified comment
-- model, spec §2/§3). A reply is a comment whose parent_comment_id points at the
-- root (self-ref, ON DELETE CASCADE so deleting a thread drops its replies);
-- existing rows keep NULL and read back as roots. assignee_* carries the one
-- assignee a thread (root) can have: kind is the mention namespace
-- ('agent'|'person' — DevRel/Admin are person-role audiences, spec §4), ref is
-- the directory id, label the display name. Additive + idempotent; pre-ISI-8261
-- rows read back empty assignee (unassigned).
ALTER TABLE booth.comments ADD COLUMN IF NOT EXISTS parent_comment_id TEXT REFERENCES booth.comments(id) ON DELETE CASCADE;
ALTER TABLE booth.comments ADD COLUMN IF NOT EXISTS assignee_kind  TEXT NOT NULL DEFAULT '';
ALTER TABLE booth.comments ADD COLUMN IF NOT EXISTS assignee_ref   TEXT NOT NULL DEFAULT '';
ALTER TABLE booth.comments ADD COLUMN IF NOT EXISTS assignee_label TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS comments_parent_idx ON booth.comments (parent_comment_id);

-- Peer-review threads and their messages.
--
-- ISI-8280 (spec §9 item 2) considered folding these into booth.comments as
-- anchor-null general comments and retiring the tables. Decision: RETAINED BY
-- DESIGN. review_threads is the post-back target of the live agent-dispatch loop
-- — illustration_requests.thread_id FKs here, and a delivered AgentRequest writes
-- its result back as an is_agent review_messages row (ISI-7820), with the
-- request-changes re-run loop (ISI-8230/8232) and lazy-link (ISI-8256) all keyed
-- on a thread id. The FE already merges threads + comments into one Comments list
-- (ISI-8264 WS4), so there is NO user-facing duplication to remove; folding would
-- rewrite that loop's storage for zero user benefit and real regression risk.
-- Upgrade path if ever folded: migrate rows to comments (preserving is_agent),
-- repoint illustration_requests.thread_id at comment ids, then drop these tables.
CREATE TABLE IF NOT EXISTS booth.review_threads (
    id         TEXT        PRIMARY KEY,
    content_id TEXT        NOT NULL REFERENCES booth.contents(id) ON DELETE CASCADE,
    subject    TEXT        NOT NULL,
    status     TEXT        NOT NULL DEFAULT 'open',
    created_by TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS review_threads_content_idx ON booth.review_threads (content_id);

CREATE TABLE IF NOT EXISTS booth.review_messages (
    id             TEXT        PRIMARY KEY,
    thread_id      TEXT        NOT NULL REFERENCES booth.review_threads(id) ON DELETE CASCADE,
    author_subject TEXT        NOT NULL,
    body           TEXT        NOT NULL,
    is_agent       BOOLEAN     NOT NULL DEFAULT false,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS review_messages_thread_idx ON booth.review_messages (thread_id);
-- ISI-7820: deliverables an agent posts back into a thread are is_agent rows.
ALTER TABLE booth.review_messages ADD COLUMN IF NOT EXISTS is_agent BOOLEAN NOT NULL DEFAULT false;

-- ISI-8280 (spec §9 item 4): per-reviewer ship/no-ship verdicts. The ReviewPanel
-- was previously a façade — Approve / Request-changes only flipped the document
-- status and persisted nothing. Each submission APPENDS one row so the full
-- verdict history is retained; the panel surfaces the latest verdict per reviewer
-- (DISTINCT ON reviewer_subject). verdict is one of 'approved' |
-- 'changes-requested' | 'commented'. Dropping a draft drops its verdicts
-- (ON DELETE CASCADE), matching comments/threads/requests/revisions.
CREATE TABLE IF NOT EXISTS booth.review_verdicts (
    id               TEXT        PRIMARY KEY,
    content_id       TEXT        NOT NULL REFERENCES booth.contents(id) ON DELETE CASCADE,
    reviewer_subject TEXT        NOT NULL,
    verdict          TEXT        NOT NULL,
    note             TEXT        NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS review_verdicts_content_idx ON booth.review_verdicts (content_id, created_at DESC);

-- Agent requests + the assign-to-agent work queue (assigned_agent is the queue
-- key: GET /v1/agent-requests?assignee=…). The table keeps its original name
-- (illustration_requests) for back-compat; "kind" generalizes it (ISI-7820):
-- kind=design is the original illustration flow, thread_id links the request to
-- the review thread a mention was made in so the deliverable posts back there.
CREATE TABLE IF NOT EXISTS booth.illustration_requests (
    id             TEXT        PRIMARY KEY,
    content_id     TEXT        NOT NULL REFERENCES booth.contents(id) ON DELETE CASCADE,
    owner_subject  TEXT        NOT NULL,
    assigned_agent TEXT        NOT NULL,
    kind           TEXT        NOT NULL DEFAULT 'design',
    status         TEXT        NOT NULL DEFAULT 'requested',
    brief          TEXT        NOT NULL,
    anchor         JSONB,
    thread_id      TEXT        REFERENCES booth.review_threads(id) ON DELETE SET NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- Upgrade path for DBs created before ISI-7820 (ADD COLUMN IF NOT EXISTS is a
-- no-op once applied).
ALTER TABLE booth.illustration_requests ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'design';
ALTER TABLE booth.illustration_requests ADD COLUMN IF NOT EXISTS thread_id TEXT REFERENCES booth.review_threads(id) ON DELETE SET NULL;
-- ISI-8133 (S1): retry/failure bookkeeping for the fulfillment consumer. On a
-- failed fulfillment the consumer requeues the row (retry_count++) until a
-- caller-supplied cap, then parks it in the terminal 'failed' status recording
-- last_error. Additive + idempotent; pre-S1 rows read back retry_count=0 and a
-- NULL last_error (an empty string in the model).
ALTER TABLE booth.illustration_requests ADD COLUMN IF NOT EXISTS retry_count INT NOT NULL DEFAULT 0;
ALTER TABLE booth.illustration_requests ADD COLUMN IF NOT EXISTS last_error TEXT;
-- ISI-8207 (Phase 1 BE): a delivered design is a first-class asset, not a text
-- blob inside a review-thread comment. The asset's bytes live in booth.attachments
-- (below), served by URL; these columns carry the reference (asset_url) plus its
-- content type and pixel dimensions so the FE can render it without parsing a
-- comment body. Additive + idempotent; pre-ISI-8207 rows and text-only
-- deliverables read back empty/zero (back-compat).
ALTER TABLE booth.illustration_requests ADD COLUMN IF NOT EXISTS asset_url    TEXT NOT NULL DEFAULT '';
ALTER TABLE booth.illustration_requests ADD COLUMN IF NOT EXISTS asset_mime   TEXT NOT NULL DEFAULT '';
ALTER TABLE booth.illustration_requests ADD COLUMN IF NOT EXISTS asset_width  INT  NOT NULL DEFAULT 0;
ALTER TABLE booth.illustration_requests ADD COLUMN IF NOT EXISTS asset_height INT  NOT NULL DEFAULT 0;
-- ISI-8230: owner request-changes feedback on a delivered design. Each rework
-- round (delivered -> requested) APPENDS one {note,by,at} object to this JSONB
-- array so successive rounds stay visible rather than overwriting. Additive +
-- idempotent; pre-ISI-8230 rows read back NULL (an empty slice in the model).
ALTER TABLE booth.illustration_requests ADD COLUMN IF NOT EXISTS revision_notes JSONB;
-- ISI-8262 (WS2): a request dispatched from a COMMENT thread (assign-to-agent)
-- links back to the root comment here, so on delivery the agent reply posts as a
-- child comment and the comment is auto-resolved, and a reopen re-queues THIS row
-- (RequeueByComment). ON DELETE SET NULL so dropping a comment orphans the link
-- rather than cascading away the request. Additive + idempotent; NULL for every
-- pre-ISI-8262 (review-thread / illustration) request.
ALTER TABLE booth.illustration_requests ADD COLUMN IF NOT EXISTS comment_id TEXT REFERENCES booth.comments(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS illustration_requests_comment_idx
    ON booth.illustration_requests (comment_id);
CREATE INDEX IF NOT EXISTS illustration_requests_assignee_idx
    ON booth.illustration_requests (assigned_agent, status);
CREATE INDEX IF NOT EXISTS illustration_requests_owner_idx
    ON booth.illustration_requests (owner_subject);

-- ISI-8207 (Phase 1 BE): the blob store for delivered design assets. Image bytes
-- are persisted here and served by URL (GET /v1/attachments/{id}) so the asset is
-- a proper attachment, NOT base64 inlined into a comment/draft — which removes the
-- data-URL truncation bug class (ISI-8177). content_id scopes the blob to its draft
-- for §6.3 authorization and ON DELETE CASCADE so deleting a draft drops its assets
-- with it (matching comments/threads/requests/revisions). bytes is the raw image.
CREATE TABLE IF NOT EXISTS booth.attachments (
    id         TEXT        PRIMARY KEY,
    content_id TEXT        REFERENCES booth.contents(id) ON DELETE CASCADE,
    mime       TEXT        NOT NULL,
    width      INT         NOT NULL DEFAULT 0,
    height     INT         NOT NULL DEFAULT 0,
    bytes      BYTEA       NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS attachments_content_idx ON booth.attachments (content_id);

-- ISI-8063: lightweight pipeline-run records for recycle runs that never
-- deposit a draft (hard failures) or are still in flight (transient states).
-- The Requests view (B1, ISI-8055) lists runs by their deposited draft; a run
-- that errors out produces no Content row and so was invisible except as a
-- GitHub issue comment. The operator UPSERTs one row per GitHub origin
-- (repo+issue) at each state transition and DELETEs it once the run deposits a
-- draft (the Content row then represents the run). The Requests view merges the
-- survivors with deposited drafts, deduped on repo#issue. Keyed on (repo,
-- issue) so a webhook re-delivery (GitHub fires both opened and labeled)
-- refreshes the same record rather than piling up duplicates — the same
-- dedup-per-origin discipline the ingest seam uses for recycled drafts.
CREATE TABLE IF NOT EXISTS booth.pipeline_runs (
    repo          TEXT        NOT NULL,
    issue         INT         NOT NULL,
    state         TEXT        NOT NULL,
    stage         TEXT        NOT NULL DEFAULT '',
    error_text    TEXT        NOT NULL DEFAULT '',
    owner_subject TEXT        NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (repo, issue)
);
CREATE INDEX IF NOT EXISTS pipeline_runs_owner_idx ON booth.pipeline_runs (owner_subject);

-- ISI-8179 (S1): a Google-Docs-style revision history for content drafts. Every
-- edit that actually changes body_md captures a full snapshot here,
-- transactionally with the UpdateContent write, so history can never diverge
-- from the live body. revision_no is a per-document counter starting at 0 (the
-- baseline seeded at create, or lazily on the first edit of a pre-ISI-8179 row);
-- parent_revision_id records lineage so a non-destructive restore (which writes
-- a NEW head revision equal to an older snapshot) keeps the full ancestry.
-- author_subject/author_role attribute the edit (the editing session, or the
-- draft owner for a seeded baseline). ON DELETE CASCADE so deleting a draft
-- drops its history with it, matching comments/threads/requests.
CREATE TABLE IF NOT EXISTS booth.content_revisions (
    id                 TEXT        PRIMARY KEY,
    content_id         TEXT        NOT NULL REFERENCES booth.contents(id) ON DELETE CASCADE,
    revision_no        INT         NOT NULL,
    author_subject     TEXT        NOT NULL DEFAULT '',
    author_role        TEXT        NOT NULL DEFAULT '',
    body_md            TEXT        NOT NULL,
    parent_revision_id TEXT        REFERENCES booth.content_revisions(id) ON DELETE SET NULL,
    summary            TEXT        NOT NULL DEFAULT '',
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (content_id, revision_no)
);
CREATE INDEX IF NOT EXISTS content_revisions_content_idx ON booth.content_revisions (content_id, revision_no DESC);
`
