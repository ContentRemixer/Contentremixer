package memkeys

import (
	"context"
	"log/slog"
	"strings"
	"time"
)

// facts.go is the typed contentremixer fact model over the raw B1 Client
// (ISI-8453 / WS B2). The pipeline hands the Recorder a domain event at a
// transition — a deliverable produced, a decision taken, reviewer feedback —
// and the Recorder builds the MemKeys envelope (source kind, entity keys,
// canonical fact.type, full body) and Stores it best-effort.
//
// # Conceptual → canonical mapping (B2 finalization of contract §2.5)
//
// The issue frames three conceptual fact kinds — deliverable, decision,
// feedback. MemKeys' canonical fact.type vocabulary is a closed set
// (docs/architecture.md; the FactDecision/FactOutcome/… constants in types.go):
// decision | outcome | observation | learning | context. B2 maps the
// conceptual triad onto that vocabulary so the server never rejects an unknown
// type, and preserves the conceptual distinction + the specific pipeline event
// in fact.subject and the structured body:
//
//	deliverable → outcome      (a work artifact was produced: draft, asset, publish)
//	decision    → decision     (a choice was taken: approve)
//	feedback    → observation  (a reviewer's recorded critique that drives rework)
//
// source.kind is run_settle for all of them (work-done facts, contract §2.5).
//
// # Entity keying (B2 finalization; fixed keyset, ISI-8452 / ISI-8460)
//
// The canonical keyset is fixed (project|issue|pr|agent|run|thread|service|
// counterpart_agent) — there is NO content key, so the issue's wished-for
// entity.content cannot be a key in v1 (same class of gap as wing/devrel). B2's
// resolution, consistent with the ISI-8452 (a) stopgap:
//
//   - Content.ID is carried in the fact BODY (authoritative provenance, always),
//     never silently dropped, so a per-content read is a body filter today and
//     becomes a keyed read once ISI-8460 (c2 generic entity.labels{}) lands and
//     content moves to entity.labels.content.
//   - Keyed entity.* assignments use only semantically-honest canonical keys:
//     entity.project (= base "contentremixer", with the wing folded into its
//     value namespace per the (a) stopgap: "contentremixer/<wing>"),
//     entity.issue / entity.run / entity.pr where the transition knows them.
//
// # Retention / redaction (contract §3 decision #3; coordinate with B6)
//
// The board chose to store full bodies. That carries a privacy caveat for the
// free-text members (reviewer feedback, prose drafts), owned by WS B6
// (ISI-8456). B2 provides the seam: BodyFilter is applied to every free-text
// body before it leaves the process. B6 now plugs RedactSecrets in as the
// NewRecorder default (see redact.go) — credential-shaped substrings are
// scrubbed before storage — without touching any write point. A caller can set
// r.BodyFilter = nil to store verbatim.
//
// # Best-effort / fail-open
//
// Every record is fire-and-forget: the Store error is logged and swallowed. A
// MemKeys outage MUST NOT fail a content run — memory is augmentation, never the
// critical path (contract §5). A nil *Recorder is a valid no-op, so an
// unconfigured deployment (no MEMKEYS_* env) simply does not record and callers
// need no nil-guard.

// Pipeline event labels — the specific transition a fact records. They ride in
// fact.subject (and body.event) so the conceptual→canonical type collapse never
// loses which transition fired.
const (
	EventWriterDraftDelivered = "writer_draft_delivered"
	EventMediaAssetDelivered  = "media_asset_delivered"
	EventReviewRequestChanges = "review_request_changes"
	EventPublished            = "published"
	EventApproved             = "approved"
)

// Project is the default entity.project base: the MemKeys tenant floor is the
// JWT company_id, and project scopes within it. A wing folds into the value
// namespace (ISI-8452 stopgap a), so the effective project may be
// "contentremixer/<wing>".
const Project = "contentremixer"

// storer is the subset of *Client the Recorder needs, named so a test can
// substitute a fake without a live server.
type storer interface {
	Store(ctx context.Context, env Envelope) (*StoreResult, error)
}

// Recorder is the typed contentremixer fact model. The zero value is unusable;
// build one with NewRecorder. A nil *Recorder is a valid no-op.
type Recorder struct {
	client  storer
	project string
	log     *slog.Logger
	// BodyFilter redacts a free-text body before it is stored. nil = identity
	// (full body). This is B6's (ISI-8456) plug point; see the package doc.
	BodyFilter func(string) string
	now        func() time.Time
}

// NewRecorder builds a Recorder over a MemKeys client. project is the
// entity.project base ("" defaults to Project); log may be nil (no logging).
//
// BodyFilter defaults to RedactSecrets (WS B6 / ISI-8456): every free-text body
// is secret-scrubbed before storage, honoring the full-body privacy caveat
// (contract §3 decision #3). A caller that wants verbatim storage can set
// r.BodyFilter = nil after construction.
func NewRecorder(client storer, project string, log *slog.Logger) *Recorder {
	if strings.TrimSpace(project) == "" {
		project = Project
	}
	return &Recorder{client: client, project: project, log: log, now: time.Now, BodyFilter: RedactSecrets}
}

// Target carries what a transition knows about the content being recorded.
// Unknown fields stay zero and are omitted. ContentID is the authoritative
// provenance handle and is always written to the body; Issue/Run/PR become
// honest canonical entity keys; Wing folds into entity.project (ISI-8452 a).
type Target struct {
	ContentID string // the /content draft id — always recorded in the body
	Issue     string // originating issue ("owner/name#N" / "ISI-…"), when known
	Run       string // per-execution run or request id, when known
	PR        string // publishing PR url/number, when known
	Wing      string // devrel/wing; folded into entity.project per ISI-8452 (a)
	Agent     string // working persona (advisory; server overwrites from principal)
}

// Body is the human- and machine-readable fact payload. Summary is a short
// one-line description; Text is the full free-text body (reviewer feedback, the
// prose draft, …) stored verbatim per decision #3 and passed through BodyFilter;
// Detail is optional structured metadata (model, asset url, status, …).
type Body struct {
	Summary string
	Text    string
	Detail  map[string]any
}

// Deliverable records a work artifact that was produced (draft done, media asset
// delivered, content published) → fact.type outcome.
func (r *Recorder) Deliverable(ctx context.Context, event string, t Target, b Body) {
	r.record(ctx, FactOutcome, event, t, b)
}

// Decision records a choice taken in the pipeline (e.g. approve) → fact.type
// decision.
func (r *Recorder) Decision(ctx context.Context, event string, t Target, b Body) {
	r.record(ctx, FactDecision, event, t, b)
}

// Feedback records a reviewer's critique that drives rework (request-changes /
// reject) → fact.type observation. The rework reason is the full body.
func (r *Recorder) Feedback(ctx context.Context, event string, t Target, b Body) {
	r.record(ctx, FactObservation, event, t, b)
}

func (r *Recorder) record(ctx context.Context, factType, event string, t Target, b Body) {
	if r == nil || r.client == nil {
		return // no-op: unconfigured deployment
	}

	text := b.Text
	if r.BodyFilter != nil {
		text = r.BodyFilter(text)
	}
	// The body is structured so content_id survives even though there is no
	// content entity key (see package doc), and a reader gets both a one-line
	// summary and the full text.
	body := map[string]any{"event": event}
	if s := strings.TrimSpace(t.ContentID); s != "" {
		body["content_id"] = s
	}
	if s := strings.TrimSpace(b.Summary); s != "" {
		body["summary"] = s
	}
	if strings.TrimSpace(text) != "" {
		body["text"] = text
	}
	for k, v := range b.Detail {
		// Reserved keys win; a caller cannot clobber the envelope's own fields.
		if _, taken := body[k]; !taken && k != "event" && k != "content_id" {
			body[k] = v
		}
	}

	env := Envelope{
		Source: Source{Kind: SourceRunSettle, EmittedAt: r.clock()},
		Entity: Entity{
			Project: r.projectFor(t.Wing),
			Issue:   strings.TrimSpace(t.Issue),
			Run:     strings.TrimSpace(t.Run),
			PR:      strings.TrimSpace(t.PR),
			Agent:   strings.TrimSpace(t.Agent),
		},
		Fact: Fact{
			Type:    factType,
			Subject: r.subject(event, t),
			Body:    body,
		},
	}

	if _, err := r.client.Store(ctx, env); err != nil {
		// Best-effort: log and continue. Never propagate — a memory write must
		// not fail the content run that triggered it.
		if r.log != nil {
			r.log.Warn("memkeys: recording fact failed (continuing)",
				slog.String("event", event),
				slog.String("type", factType),
				slog.String("content_id", t.ContentID),
				slog.Bool("retriable", Retriable(err)),
				slog.Any("err", err))
		}
	}
}

// projectFor folds a wing into the entity.project value namespace (ISI-8452
// stopgap a): "contentremixer/<wing>". An empty wing keeps the base.
func (r *Recorder) projectFor(wing string) string {
	if w := strings.Trim(strings.TrimSpace(wing), "/"); w != "" {
		return r.project + "/" + w
	}
	return r.project
}

// subject is the supersession grain: event scoped to the most specific stable
// handle we have (content, else run). v1 never supersedes, but a stable subject
// makes later supersession and de-dup natural.
func (r *Recorder) subject(event string, t Target) string {
	switch {
	case strings.TrimSpace(t.ContentID) != "":
		return event + ":" + strings.TrimSpace(t.ContentID)
	case strings.TrimSpace(t.Run) != "":
		return event + ":" + strings.TrimSpace(t.Run)
	default:
		return event
	}
}

func (r *Recorder) clock() time.Time {
	if r.now != nil {
		return r.now().UTC()
	}
	return time.Now().UTC()
}
