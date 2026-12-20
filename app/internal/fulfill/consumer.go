// Package fulfill is the operator-side control loop that turns queued agent
// requests into delivered prose on our own substrate (ISI-8135, story S3 of
// ISI-8130). It is the third runtime path behind the operator: where the
// recycle WorkOrder ends in a GitHub PR, a fulfillment request — an @mention of
// an agent on a /content draft (ISI-7820) — ends in PROSE posted back into the
// request's review thread, with capped retries on failure.
//
// The loop ticks, lists `requested` rows (S1 ListIllustrationRequests), claims
// each ATOMICALLY (S1 ClaimRequest — the double-dispatch guard, so the loop is
// correct WITHOUT leader election), runs the matching actor (S2 Fulfiller), and
// posts the deliverable back into the request's thread after a tenancy check.
// Failure routes through S1 RequeueWithRetry (transient → re-queued; cap →
// failed). Design-kind requests run the substrate media actor via the
// MediaFulfiller when it is wired (S4 / ISI-8131), and are PARKED (never
// claimed, left `requested`) when it is not — the safe fail-closed default.
//
// The TENANCY check — a deliverable MUST NOT cross a ThreadID/content boundary —
// lives in exactly one place: deliver() below. S2 never enforces it (a Fulfiller
// returns prose as a value and never touches the DB), so this callback is the
// sole gate.
package fulfill

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"golang.org/x/sync/errgroup"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch"
	"github.com/ContentRemixer/Contentremixer/app/memkeys"
)

const (
	// DefaultPollInterval is how often the loop lists `requested` rows when no
	// interval is configured. Fulfillment is not latency-critical (a human asked
	// and is waiting on the order of seconds-to-minutes), so a modest interval
	// keeps the queue read cheap.
	DefaultPollInterval = 30 * time.Second
	// DefaultMaxRetries is the capped-retry budget handed to S1 RequeueWithRetry:
	// a transient fulfiller failure is retried this many times before the row
	// moves to the terminal `failed` status.
	DefaultMaxRetries = 3
	// DefaultConcurrency bounds how many claimed rows a single poll dispatches at
	// once (ISI-8422): the pool size IS the concurrent-actor (Job) cap. 4 is a
	// conservative floor against a one-media-worker node (~1–2 vCPU + 1–2Gi
	// Chromium per actor); tune up via FULFILL_CONCURRENCY once real media-worker
	// capacity is measured (scope §5, staged rollout). 1 reproduces the old serial
	// loop exactly.
	DefaultConcurrency = 4
)

// Store is the S1 data-layer surface the consumer needs — a narrow subset of
// *app/content.Store so the loop is unit-testable behind a fake (AC8). The
// atomic ClaimRequest / RequeueWithRetry / MarkDelivered trio (ISI-8133) is the
// whole concurrency contract: the loop holds no locks.
type Store interface {
	// ListIllustrationRequests lists rows matching the filter (the loop filters
	// to Status=requested).
	ListIllustrationRequests(ctx context.Context, f appcontent.RequestFilter) ([]appcontent.IllustrationRequest, error)
	// ClaimRequest atomically moves a row requested → in_progress and reports
	// whether THIS call won the claim. Only a claimed row is dispatched.
	ClaimRequest(ctx context.Context, id string) (bool, error)
	// RequeueWithRetry records a failed fulfillment and either re-queues the row
	// (retry_count < max) or moves it to `failed`, returning the resulting status.
	RequeueWithRetry(ctx context.Context, id, errMsg string, maxRetries int) (appcontent.IllustrationStatus, error)
	// MarkDelivered moves a claimed row in_progress → delivered.
	MarkDelivered(ctx context.Context, id string) (bool, error)
	// GetThread loads one thread (for the tenancy re-assertion before posting).
	GetThread(ctx context.Context, id string) (appcontent.ReviewThread, error)
	// GetContent loads the live draft (its body_md is the "current document"
	// enrichment context, ISI-8263 / WS3).
	GetContent(ctx context.Context, id string) (appcontent.Content, error)
	// GetRevision loads one captured snapshot by document + revision_no; rev 0 is
	// the baseline ("original document" context, ISI-8263 / WS3). Returns
	// appcontent.ErrNotFound when the draft has no such revision.
	GetRevision(ctx context.Context, contentID string, revisionNo int) (appcontent.Revision, error)
	// ListComments lists one document's comments oldest-first; the consumer
	// filters them to the assigned comment thread (root + replies) for the
	// conversation context (ISI-8263 / WS3).
	ListComments(ctx context.Context, contentID string) ([]appcontent.Comment, error)
	// InsertMessage appends the deliverable into the request's thread. It is
	// idempotent by message id (ON CONFLICT DO NOTHING), which the loop relies on
	// for a crash-safe post-then-mark delivery.
	InsertMessage(ctx context.Context, m appcontent.ReviewMessage) error
	// InsertComment appends the deliverable as a reply in a COMMENT thread
	// (ISI-8262 WS2: a request dispatched from a comment assignment). It is
	// idempotent by comment id (ON CONFLICT DO NOTHING), so a crash-safe
	// post-then-resolve-then-mark delivery never double-posts.
	InsertComment(ctx context.Context, c appcontent.Comment) error
	// SetCommentResolved flips a comment's resolved flag (ISI-8262): on delivery
	// of a comment-dispatched request the loop auto-resolves the comment. It is
	// naturally idempotent (a repeated SET resolved=true is a no-op).
	SetCommentResolved(ctx context.Context, id, contentID string, resolved bool) (appcontent.Comment, error)
	// InsertAttachment stores a design deliverable's bytes as a blob served by
	// URL (ISI-8207/8208). Keyed on a deterministic id (asset-<requestID>) so a
	// retried delivery UPSERTs the same row rather than leaking duplicate blobs.
	InsertAttachment(ctx context.Context, a appcontent.Attachment) error
	// SetRequestAsset stamps the first-class asset reference (served URL + mime +
	// dims) onto the request row so automated designs land on the SAME field an
	// agent-delivered design does (ISI-8208), instead of only a markdown-image
	// comment the FE cannot reliably render.
	SetRequestAsset(ctx context.Context, id string, a appcontent.AssetRef) error
}

// Consumer is the fulfillment control loop. It is a controller-runtime
// Runnable (Start(ctx) error) so main.go adds it under the manager's context,
// which drives shutdown (AC7) and — because the operator runs leader-elected —
// scopes it to the leader. Leadership is a BONUS, not a requirement: the atomic
// claim (S1) makes the loop safe even if two replicas run it.
type Consumer struct {
	// Store is the S1 data layer. Required.
	Store Store
	// Fulfiller runs a claimed content/review/generic order and returns prose
	// (S2). Required.
	Fulfiller dispatch.Fulfiller
	// MediaFulfiller runs a claimed design-kind (illustration) order on the
	// substrate media actor and returns its asset URL (S4 / ISI-8131). A nil
	// MediaFulfiller is the fail-closed default: design rows are PARKED (left
	// `requested`, never claimed, no retry consumed) until main.go wires the
	// substrate endpoint + media-actor image. Optional.
	MediaFulfiller dispatch.Fulfiller
	// PollInterval is the tick period; zero → DefaultPollInterval.
	PollInterval time.Duration
	// MaxRetries is the capped-retry budget; zero → DefaultMaxRetries.
	MaxRetries int
	// Concurrency bounds how many claimed rows one poll dispatches concurrently
	// (ISI-8422): the pool size IS the concurrent-actor cap, so a burst can never
	// spawn more than this many media Jobs at once. Zero → DefaultConcurrency; 1
	// reproduces the pre-ISI-8422 serial loop. The atomic ClaimRequest already
	// guards double-dispatch, so the pool adds no new locking.
	Concurrency int
	// Log is the structured logger. Zero value (logr.Logger{}) is a safe no-op.
	Log logr.Logger
	// Metrics is the S5 observability layer (ISI-8137). A nil *Metrics is a valid
	// no-op; nil → DefaultMetrics() (itself a no-op until an OTLP exporter is
	// wired), so an unset field still instruments in production.
	Metrics *Metrics
	// DispatchMetrics is the dispatch-decision observability layer (ISI-8335 /
	// plan §4.1). The consumer only records the no_handler (park) outcome here —
	// the dispatched/unsatisfiable/error outcomes are recorded by the
	// dispatch.InstrumentedFulfiller wrapper around each fulfiller. A nil value is
	// a valid no-op; nil → dispatch.DefaultMetrics().
	DispatchMetrics *dispatch.Metrics
	// Now returns the current time for the claim→deliver latency measurement;
	// zero → time.Now. Injected so tests can assert a deterministic duration.
	Now func() time.Time
	// Facts records a work-done fact in MemKeys when a deliverable is delivered
	// (ISI-8453 / WS B2) — the agent prose reply or the media asset. A nil
	// *memkeys.Recorder is a valid no-op (unconfigured deployment), and the record
	// is best-effort / fail-open: it is never allowed to fail the fulfillment.
	Facts *memkeys.Recorder
	// Memory reads prior facts for the request's content + DevRel BEFORE the
	// fulfiller generates (ISI-8454 / WS B3) and injects them into the work order
	// so the agent is conditioned on earlier decisions, feedback, and deliverables.
	// A nil *memkeys.Recaller is a valid no-op (unconfigured deployment), and the
	// read is best-effort / fail-open: a miss or outage never blocks generation.
	Memory *memkeys.Recaller
}

// Start runs the loop until ctx is cancelled (AC7). It ticks on PollInterval,
// draining the `requested` queue each tick. A nil error on return means a clean
// ctx-driven shutdown; the manager treats that as success.
func (c *Consumer) Start(ctx context.Context) error {
	interval := c.PollInterval
	if interval <= 0 {
		interval = DefaultPollInterval
	}
	c.Log.Info("fulfillment consumer started", "pollInterval", interval, "maxRetries", c.maxRetries())
	t := time.NewTicker(interval)
	defer t.Stop()
	// Drain once at boot so a request queued before start is not delayed a full
	// interval, then on every tick.
	c.pollOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			c.Log.Info("fulfillment consumer stopping", "reason", ctx.Err())
			return nil
		case <-t.C:
			c.pollOnce(ctx)
		}
	}
}

// maxRetries resolves the configured cap or the default.
func (c *Consumer) maxRetries() int {
	if c.MaxRetries <= 0 {
		return DefaultMaxRetries
	}
	return c.MaxRetries
}

// concurrency resolves the configured worker-pool size (≥1) or the default. It
// is both the dispatch parallelism and the concurrent-actor (Job) cap.
func (c *Consumer) concurrency() int {
	if c.Concurrency <= 0 {
		return DefaultConcurrency
	}
	return c.Concurrency
}

// fulfillerFor resolves the fulfiller for a request kind, or nil when the row
// must be PARKED. The media kinds (design illustrations and — since ISI-8360 /
// WS-2 — video) run on the MediaFulfiller (S4 / ISI-8131) iff it is wired — nil
// there means park (fail-closed). content/review/generic always run the prose
// Fulfiller.
func (c *Consumer) fulfillerFor(kind appcontent.AgentRequestKind) dispatch.Fulfiller {
	if kind == appcontent.KindDesign || kind == appcontent.KindVideo {
		return c.MediaFulfiller // nil => park until the media path is wired
	}
	return c.Fulfiller
}

// mediaWired reports whether the substrate media path is configured. When false,
// design rows are parked (not dispatched), which the S5 parked-count gauge
// reflects (see pollOnce).
func (c *Consumer) mediaWired() bool {
	return c.MediaFulfiller != nil
}

// metrics resolves the configured *Metrics or the process-wide default. The
// default is a no-op until main.go wires an OTLP exporter, so an unset Metrics
// field is still safe and still instrumented in production.
func (c *Consumer) metrics() *Metrics {
	if c.Metrics != nil {
		return c.Metrics
	}
	return DefaultMetrics()
}

// dispatchMetrics resolves the configured dispatch *Metrics or the process-wide
// default (a no-op until an OTLP exporter is wired). Used only for the no_handler
// (park) outcome; the other outcomes are recorded by the InstrumentedFulfiller.
func (c *Consumer) dispatchMetrics() *dispatch.Metrics {
	if c.DispatchMetrics != nil {
		return c.DispatchMetrics
	}
	return dispatch.DefaultMetrics()
}

// now resolves the injected clock or time.Now.
func (c *Consumer) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// pollOnce lists the `requested` queue and handles each row (AC1). It is the
// unit-test entry point (consumer_test.go calls it directly, avoiding ticker
// timing). A list error is logged and the tick is skipped — a later tick
// retries; one bad poll never kills the loop.
func (c *Consumer) pollOnce(ctx context.Context) {
	reqs, err := c.Store.ListIllustrationRequests(ctx, appcontent.RequestFilter{Status: appcontent.IllustrationRequested})
	if err != nil {
		c.Log.Error(err, "fulfillment poll: list requested failed")
		return
	}
	// S5 (ISI-8137): publish the instantaneous queue snapshot — depth by kind and
	// the design-kind parked count (the P2 gate signal) — once per poll, before
	// any row is claimed, so the gauges read true queue state. design rows are
	// listed-then-skipped (never excluded in the query) precisely so this hook can
	// see them (see handleRow / consumer.go park comment). The parked count is
	// design rows ONLY while the media actor is unwired: once wired (S4 /
	// ISI-8131) design rows are actively fulfilled, not parked, so the gauge drops
	// to zero and stops signalling a gate that no longer exists.
	depthByKind := make(map[appcontent.AgentRequestKind]int, len(reqs))
	parked := 0
	mediaWired := c.mediaWired()
	for _, r := range reqs {
		depthByKind[r.Kind]++
		if (r.Kind == appcontent.KindDesign || r.Kind == appcontent.KindVideo) && !mediaWired {
			parked++
		}
	}
	c.metrics().ObserveQueue(ctx, depthByKind, parked)

	// ISI-8422: dispatch the drain through a bounded worker pool instead of the
	// pre-8422 serial loop (effective concurrency = 1, the 10-reviewer-burst
	// bottleneck). errgroup.SetLimit(C) caps in-flight handleRow goroutines at C,
	// so g.Go blocks once C rows are running — that blocking IS the backpressure
	// and the concurrent-actor (Job) cap. No new locking: the atomic ClaimRequest
	// (S1) already guards double-dispatch across the pool AND across replicas.
	//
	// fairOrder interleaves owners so one reviewer's burst can't monopolise the C
	// slots ahead of another owner's older row (scope §3 fairness). g.Wait() bounds
	// a poll to its own drain, so ticks never overlap.
	g := new(errgroup.Group)
	g.SetLimit(c.concurrency())
	for _, r := range fairOrder(reqs) {
		if ctx.Err() != nil { // honor shutdown mid-drain (AC7)
			break
		}
		row := r // handleRow runs in its own goroutine; pass the row by value
		g.Go(func() error {
			c.handleRow(ctx, row)
			return nil // handleRow is total; it never returns an error to abort siblings
		})
	}
	_ = g.Wait() // handleRow never errors; wait only to bound the poll to its drain
}

// fairOrder reorders a poll's `requested` snapshot for fair draining (ISI-8422
// scope §3): per-owner round-robin, oldest-first within each owner, with owners
// themselves ordered by their oldest pending row. The effect is that the single
// oldest row overall drains first while a 10-row burst from one owner is
// interleaved with every other owner's rows rather than occupying the first 10
// pool slots — no single-owner starvation. Pure, deterministic, and cheap
// (one poll's rows), so it needs no SQL change and leaves ListIllustrationRequests'
// ordering (used by the Admin/UI read) untouched.
//
// ponytail: fairness is round-robin + FIFO only. A first-class request priority
// (scope §3's "ORDER BY priority DESC") is deferred until there is a way to SET
// one — the illustration_requests table has no priority column and nothing
// writes it today, so adding one now would be dead weight. Upgrade path: add the
// column + a sort key here ahead of CreatedAt.
func fairOrder(reqs []appcontent.IllustrationRequest) []appcontent.IllustrationRequest {
	if len(reqs) < 2 {
		return reqs
	}
	byOwner := make(map[string][]appcontent.IllustrationRequest)
	var owners []string
	for _, r := range reqs {
		if _, seen := byOwner[r.OwnerSubject]; !seen {
			owners = append(owners, r.OwnerSubject)
		}
		byOwner[r.OwnerSubject] = append(byOwner[r.OwnerSubject], r)
	}
	for _, o := range owners {
		g := byOwner[o]
		sort.SliceStable(g, func(i, j int) bool { return g[i].CreatedAt.Before(g[j].CreatedAt) })
		byOwner[o] = g
	}
	// Owners drain in order of their oldest pending row, so the globally-oldest
	// row leads round 1.
	sort.SliceStable(owners, func(i, j int) bool {
		return byOwner[owners[i]][0].CreatedAt.Before(byOwner[owners[j]][0].CreatedAt)
	})
	out := make([]appcontent.IllustrationRequest, 0, len(reqs))
	for len(out) < len(reqs) {
		for _, o := range owners {
			g := byOwner[o]
			if len(g) == 0 {
				continue
			}
			out = append(out, g[0])
			byOwner[o] = g[1:]
		}
	}
	return out
}

// handleRow processes one `requested` row: park-or-claim → fulfill → deliver /
// requeue, under a per-row recover so a single panicking row cannot kill the
// loop (AC7). It is deliberately total: every path either delivers, requeues,
// or logs-and-returns, so a claimed row never gets stuck in_progress silently.
func (c *Consumer) handleRow(ctx context.Context, req appcontent.IllustrationRequest) {
	defer func() {
		if p := recover(); p != nil {
			c.Log.Error(fmt.Errorf("panic: %v", p), "fulfillment: recovered from panic handling row", "requestID", req.ID)
		}
	}()

	// Resolve the fulfiller for this kind. A nil fulfiller means PARK: the row
	// stays `requested` (untouched, no retry consumed) — the design-kind
	// fail-closed path when the substrate media actor is not wired (S4 AC3 /
	// ISI-8131; was P1's AC2). Listing-then-skipping (rather than excluding in the
	// claim query) is deliberate: it keeps the S1 store surface frozen AND gives
	// S5 a parked-count observability hook a query-level exclusion would hide.
	fulfiller := c.fulfillerFor(req.Kind)
	if fulfiller == nil {
		// ISI-8335: a parked row is dispatched to NO target — the no_handler half
		// of the ISI-8318 silent-no-op class. Count it so a design row stuck behind
		// an unwired media path is a visible, alertable counter rather than a silent
		// return.
		c.dispatchMetrics().RecordNoHandler(ctx, req.Kind)
		c.Log.Info("fulfillment: design request parked pending media actor (S4)",
			"requestID", req.ID, "contentID", req.ContentID)
		return
	}

	// AC1: only a successfully-claimed row dispatches. The status predicate in
	// ClaimRequest is the double-dispatch guard — a row already claimed by a
	// concurrent tick/replica returns claimed=false and is skipped.
	claimed, err := c.Store.ClaimRequest(ctx, req.ID)
	if err != nil {
		c.Log.Error(err, "fulfillment: claim failed", "requestID", req.ID)
		return
	}
	if !claimed {
		return // lost the race, or the row moved on — neither is ours to run
	}
	// S5 (ISI-8137): the claim→dispatch→deliver latency clock starts the instant
	// THIS tick wins the claim (a lost claim above is not ours to time).
	claimedAt := c.now()
	// ISI-8422: a claimed row is an actor in flight — the gauge rises on claim and
	// falls when this row finishes (deliver / requeue / panic-recover), so it reads
	// the live pool occupancy, bounded by Concurrency. Only claimed rows count; a
	// parked or lost-claim row returned above and is not in flight.
	c.metrics().AddInFlight(ctx, 1)
	defer c.metrics().AddInFlight(ctx, -1)
	// S5 (ISI-8336): the claim is the requested→in_progress run-lifecycle
	// transition; record it by agent and kind.
	c.metrics().RecordTransition(ctx, req.AssignedAgent, req.Kind, appcontent.IllustrationRequested, appcontent.IllustrationInProgress)
	c.Log.Info("fulfillment: claimed request",
		"requestID", req.ID, "kind", req.Kind, "assignedAgent", req.AssignedAgent, "threadID", req.ThreadID)

	// ISI-8263 (WS3): load the enriched context — the live document, its original
	// (first-revision) snapshot, and the assigned comment thread's conversation —
	// so the agent runs with real context, not just the Brief + anchor quote. This
	// is FAIL-OPEN (a load error leaves a piece empty and is logged), unlike the
	// fail-closed delivery gate: missing context must never block a fulfillment.
	currentBody, originalBody, conversation := c.loadFulfillmentContext(ctx, req)

	// ISI-8454 (WS B3): recall prior facts for this content + DevRel and inject
	// them so the agent generates conditioned on earlier decisions, reviewer
	// feedback, and already-delivered work (dedup). The Brief is the semantic
	// query. Fail-open: a nil recaller or a MemKeys miss returns "" and the
	// fulfillment proceeds cold, exactly as before B3.
	memoryContext := c.recall(ctx, req)

	order := dispatch.FulfillmentOrder{
		RequestID:     req.ID,
		ContentID:     req.ContentID,
		ThreadID:      req.ThreadID,
		Kind:          req.Kind,
		AssignedAgent: req.AssignedAgent,
		Brief:         req.Brief,
		Anchor:        req.Anchor,
		// ISI-8232 (WS2): thread the owner's rework feedback (ISI-8230) so a
		// re-claimed delivered→requested row regenerates against the critique.
		// Empty on the first fulfillment; populated once the owner has requested
		// changes at least once.
		RevisionNotes: req.RevisionNotes,
		// ISI-8263 (WS3): the document + original + conversation context.
		CurrentBody:  currentBody,
		OriginalBody: originalBody,
		Conversation: conversation,
		// ISI-8454 (WS B3): recalled prior-work conditioning (fail-open "").
		MemoryContext: memoryContext,
	}
	deliverable, err := fulfiller.Fulfill(ctx, order)
	if err != nil {
		c.requeue(ctx, req, claimedAt, fmt.Errorf("fulfill: %w", err))
		return
	}
	if err := c.deliver(ctx, req, deliverable); err != nil {
		c.requeue(ctx, req, claimedAt, err)
		return
	}
	// ISI-8453 (WS B2): record the produced work artifact in MemKeys. Best-effort
	// / fail-open — a memory write must never undo a delivered fulfillment.
	c.recordDeliverable(ctx, req, deliverable)
	// S5: a delivered row closes its claim→deliver latency with the delivered
	// outcome, and records the in_progress→delivered run-lifecycle transition
	// (ISI-8336).
	c.metrics().RecordOutcome(ctx, req.Kind, OutcomeDelivered, c.now().Sub(claimedAt).Seconds())
	c.metrics().RecordTransition(ctx, req.AssignedAgent, req.Kind, appcontent.IllustrationInProgress, appcontent.IllustrationDelivered)
}

// loadFulfillmentContext loads the WS3 (ISI-8263) enrichment the order carries
// into the agent's prompt: the live draft body (the "document"), the first
// captured revision (the "original document"), and — for a comment-dispatched
// request (ISI-8262) — the assigned comment thread's conversation. It is
// FAIL-OPEN: a load failure for any piece is logged and that piece is left
// empty, so enrichment degrades gracefully and never blocks the fulfillment the
// Brief + anchor can still drive. A revision ErrNotFound is normal (a draft with
// no baseline) and logged at a lower key, not as an error.
func (c *Consumer) loadFulfillmentContext(ctx context.Context, req appcontent.IllustrationRequest) (currentBody, originalBody string, conversation []dispatch.ConversationTurn) {
	if cnt, err := c.Store.GetContent(ctx, req.ContentID); err != nil {
		c.Log.Error(err, "fulfillment: load current draft body for context failed (continuing)",
			"requestID", req.ID, "contentID", req.ContentID)
	} else {
		currentBody = cnt.BodyMD
	}

	// Revision 0 is the baseline snapshot (ISI-8179). A draft that predates
	// revision capture, or was never edited, has none — a normal, non-error case.
	if rev, err := c.Store.GetRevision(ctx, req.ContentID, 0); err != nil {
		if !errors.Is(err, appcontent.ErrNotFound) {
			c.Log.Error(err, "fulfillment: load original revision for context failed (continuing)",
				"requestID", req.ID, "contentID", req.ContentID)
		}
	} else {
		originalBody = rev.BodyMD
	}

	// The conversation is the assigned COMMENT thread (ISI-8262 dispatch): the
	// root comment and all its replies. A review-thread or bare request carries no
	// CommentID and gets no conversation (the anchor + brief drive it, as before).
	if req.CommentID != "" {
		if comments, err := c.Store.ListComments(ctx, req.ContentID); err != nil {
			c.Log.Error(err, "fulfillment: load comment conversation for context failed (continuing)",
				"requestID", req.ID, "contentID", req.ContentID, "commentID", req.CommentID)
		} else {
			conversation = conversationForComment(req.CommentID, comments)
		}
	}
	return currentBody, originalBody, conversation
}

// conversationForComment projects the one assigned thread out of a document's
// flat comment list: the root comment and every reply to it (parent == root),
// preserving the store's oldest-first order (root sorts first by created_at).
func conversationForComment(rootID string, all []appcontent.Comment) []dispatch.ConversationTurn {
	var turns []dispatch.ConversationTurn
	for _, cm := range all {
		if cm.ID == rootID || cm.ParentID == rootID {
			turns = append(turns, dispatch.ConversationTurn{Author: cm.AuthorSubject, Body: cm.Body})
		}
	}
	return turns
}

// deliver posts the deliverable into the request's thread (with the tenancy
// re-assertion, AC3) and advances the row to `delivered` (AC3/AC4). It is the
// SOLE tenancy gate: a deliverable must never cross a ThreadID/content boundary.
func (c *Consumer) deliver(ctx context.Context, req appcontent.IllustrationRequest, d dispatch.Deliverable) error {
	// ISI-8208: a design deliverable persists its generated image onto the
	// request's FIRST-CLASS asset field (the same field an agent-delivered design
	// lands on, ISI-8207) BEFORE the thread post and the status move — same
	// fail-closed ordering as the thread post: a store failure leaves the row
	// un-delivered (requeued) rather than "delivered" with no asset. Both writes
	// are idempotent (blob id + stamp are keyed on the request), so a retried
	// delivery re-stamps cleanly. The served URL it returns replaces the raw
	// (truncation-prone, ISI-8177) data-URL in the thread markdown image.
	assetURL, err := c.storeDesignAsset(ctx, req, d)
	if err != nil {
		return err
	}

	if req.CommentID != "" {
		// ISI-8262 (WS2): a request dispatched from a comment assignment delivers
		// back into that COMMENT thread, not a review thread. Post the deliverable
		// as a reply (child of the root comment) and auto-resolve the comment —
		// BOTH before MarkDelivered, same fail-closed ordering as the thread path:
		// a failure here leaves the row in_progress (requeued) rather than
		// "delivered" with no reply / an un-resolved comment. The reply id is keyed
		// on the request AND the rework round (count of revision notes) so a re-run
		// after a reopen (RequeueByComment) posts a FRESH reply while a retry within
		// the same round stays idempotent (InsertComment is ON CONFLICT DO NOTHING).
		reply := appcontent.Comment{
			ID:            fmt.Sprintf("fulfill-comment-%s-%d", req.ID, len(req.RevisionNotes)),
			ContentID:     req.ContentID,
			AuthorSubject: req.AssignedAgent,
			Body:          deliverableBody(d, assetURL),
			ParentID:      req.CommentID,
		}
		if err := c.Store.InsertComment(ctx, reply); err != nil {
			return fmt.Errorf("insert deliverable reply: %w", err)
		}
		if _, err := c.Store.SetCommentResolved(ctx, req.CommentID, req.ContentID, true); err != nil {
			return fmt.Errorf("auto-resolve comment: %w", err)
		}
		c.Log.Info("fulfillment: posted deliverable reply + auto-resolved comment",
			"requestID", req.ID, "commentID", req.CommentID, "model", d.Model)
	} else if req.ThreadID != "" {
		// AC3 tenancy: re-assert the thread still belongs to this request's
		// content immediately before posting, and REFUSE on mismatch. This is the
		// review-critical invariant — enforced here and nowhere else.
		thread, err := c.Store.GetThread(ctx, req.ThreadID)
		if err != nil {
			return fmt.Errorf("get thread %q: %w", req.ThreadID, err)
		}
		if thread.ContentID != req.ContentID {
			return fmt.Errorf("tenancy refusal: thread %q belongs to content %q but request %q targets content %q",
				req.ThreadID, thread.ContentID, req.ID, req.ContentID)
		}
		// Deterministic id keyed on the request AND the rework round (count of
		// owner request-changes notes, ISI-8230) makes the post idempotent WITHIN a
		// round — if InsertMessage succeeds but MarkDelivered then fails and the row
		// is re-fulfilled, the ON CONFLICT (id) DO NOTHING insert never double-posts
		// — while a RE-delivery after a send-back (delivered → requested → …) posts a
		// FRESH message rather than being swallowed as a duplicate of round 0. A
		// re-claim of the SAME round (transient requeue, no new feedback) keeps the
		// same round index, so it stays idempotent.
		msg := appcontent.ReviewMessage{
			ID:            fmt.Sprintf("fulfill-%s-%d", req.ID, len(req.RevisionNotes)),
			ThreadID:      req.ThreadID,
			AuthorSubject: req.AssignedAgent,
			Body:          deliverableBody(d, assetURL),
			IsAgent:       true,
		}
		if err := c.Store.InsertMessage(ctx, msg); err != nil {
			return fmt.Errorf("insert deliverable message: %w", err)
		}
		c.Log.Info("fulfillment: posted deliverable to thread",
			"requestID", req.ID, "threadID", req.ThreadID, "model", d.Model)
	} else {
		// AC4: a request with no thread still advances to `delivered` (it surfaces
		// in the queue read / review UI); no thread post, no nil-thread crash.
		c.Log.Info("fulfillment: request has no thread; advancing to delivered without a post",
			"requestID", req.ID, "contentID", req.ContentID)
	}

	ok, err := c.Store.MarkDelivered(ctx, req.ID)
	if err != nil {
		return fmt.Errorf("mark delivered: %w", err)
	}
	if !ok {
		// The row left in_progress since we claimed it (cancelled / re-claimed).
		// Not a retryable failure — the deliverable is already posted idempotently.
		c.Log.Info("fulfillment: row no longer in_progress at delivery; leaving as-is", "requestID", req.ID)
	}
	return nil
}

// recordDeliverable logs the delivered work artifact as a MemKeys deliverable
// fact (ISI-8453 / WS B2). A media (design/video) deliverable records the asset;
// a content/review deliverable records the agent's prose. The request id is the
// per-execution run key; Content.ID rides in the body (there is no content
// entity key — see memkeys/facts.go). A nil Facts recorder makes this a no-op.
func (c *Consumer) recordDeliverable(ctx context.Context, req appcontent.IllustrationRequest, d dispatch.Deliverable) {
	t := memkeys.Target{ContentID: req.ContentID, Run: req.ID, Agent: req.AssignedAgent}
	detail := map[string]any{"kind": string(req.Kind)}
	if d.Model != "" {
		detail["model"] = d.Model
	}
	if d.AssetURL != "" {
		detail["asset_url"] = d.AssetURL
		c.Facts.Deliverable(ctx, memkeys.EventMediaAssetDelivered, t,
			memkeys.Body{Summary: "delivered " + string(req.Kind) + " asset", Detail: detail})
		return
	}
	c.Facts.Deliverable(ctx, memkeys.EventWriterDraftDelivered, t,
		memkeys.Body{Summary: d.Title, Text: d.Prose, Detail: detail})
}

// recall reads prior facts for the request's content + DevRel and returns a
// conditioning block to inject into the work order (ISI-8454 / WS B3). The Brief
// is the semantic-search query. A nil Memory recaller is a no-op returning "";
// the read is best-effort / fail-open inside the Recaller, so this never errors
// and never blocks the fulfillment — the worst case is an empty block (cold
// generation, exactly the pre-B3 behavior). The Target mirrors recordDeliverable
// so recall keys exactly what the write side wrote.
func (c *Consumer) recall(ctx context.Context, req appcontent.IllustrationRequest) string {
	t := memkeys.Target{ContentID: req.ContentID, Run: req.ID, Agent: req.AssignedAgent}
	return c.Memory.Recall(ctx, t, req.Brief)
}

// storeDesignAsset persists a design deliverable's image onto the request's
// first-class asset field (ISI-8208) and returns the served URL the thread
// markdown image should reference. A prose deliverable (no AssetURL) is a no-op
// returning "". The default media actor emits an inline data: URL — decoded to a
// blob here (via the shared appcontent.BuildAsset the agent-delivery gate also
// uses, so both paths land byte-identical assets) and served by
// GET /v1/attachments/{id}; a non-default ASSET_SINK emits an already
// browser-fetchable URL, which is stamped onto the field directly (no blob).
func (c *Consumer) storeDesignAsset(ctx context.Context, req appcontent.IllustrationRequest, d dispatch.Deliverable) (string, error) {
	if d.AssetURL == "" {
		return "", nil // prose deliverable — nothing to store
	}
	if !strings.HasPrefix(d.AssetURL, "data:") {
		// External sink: the URL is already browser-fetchable, so record it
		// directly — there is no inline blob to decode or serve.
		if err := c.Store.SetRequestAsset(ctx, req.ID, appcontent.AssetRef{URL: d.AssetURL}); err != nil {
			return "", fmt.Errorf("stamp design asset: %w", err)
		}
		return d.AssetURL, nil
	}
	att, ref, err := appcontent.BuildAsset(req.ID, req.ContentID, d.AssetURL, "", 0, 0)
	if err != nil {
		// A succeeded actor that returned undecodable bytes is a wiring bug; treat
		// it as a transient fulfillment failure (requeue → capped → failed) rather
		// than delivering a broken asset.
		return "", fmt.Errorf("build design asset: %w", err)
	}
	if err := c.Store.InsertAttachment(ctx, att); err != nil {
		return "", fmt.Errorf("insert design asset: %w", err)
	}
	if err := c.Store.SetRequestAsset(ctx, req.ID, ref); err != nil {
		return "", fmt.Errorf("stamp design asset: %w", err)
	}
	return ref.URL, nil
}

// deliverableBody renders a Deliverable into the review-thread message body. A
// prose deliverable posts its text as-is; a design deliverable posts a markdown
// image so the review UI renders the illustration inline. assetURL is the
// first-class served URL from storeDesignAsset (ISI-8208) — a stable, short
// /v1/attachments/{id} link rather than the raw, truncation-prone data URL
// (ISI-8177). It degrades to the deliverable's own AssetURL only if nothing was
// stored. When both prose and an image are set (not expected today) the image
// follows the prose.
func deliverableBody(d dispatch.Deliverable, assetURL string) string {
	body := d.Prose
	if assetURL == "" {
		assetURL = d.AssetURL
	}
	if assetURL != "" {
		img := "![illustration](" + assetURL + ")"
		if body == "" {
			body = img
		} else {
			body = body + "\n\n" + img
		}
	}
	return body
}

// requeue records a failed fulfillment via S1 RequeueWithRetry (AC5): a
// transient failure re-appears at `requested` for a later tick; after the cap
// the row is `failed` with last_error set (visible in the queue read / review
// UI). A failure is logged at error (exhausted) or warn (will retry).
func (c *Consumer) requeue(ctx context.Context, req appcontent.IllustrationRequest, claimedAt time.Time, cause error) {
	status, err := c.Store.RequeueWithRetry(ctx, req.ID, cause.Error(), c.maxRetries())
	if err != nil {
		// The row left in_progress out from under us (cancelled / re-claimed), or
		// the store errored. Nothing safe to do but log.
		c.Log.Error(err, "fulfillment: requeue failed", "requestID", req.ID, "cause", cause.Error())
		return
	}
	// S5 (ISI-8137): close the claim→deliver latency with the resolved outcome and
	// — on the terminal branch — bump the by-kind retry-exhaustion count.
	elapsed := c.now().Sub(claimedAt).Seconds()
	// Both branches log at error (AC7: failure at warn/error — logr has no warn
	// level), distinguished by message: a terminal `failed` vs a will-retry.
	switch status {
	case appcontent.IllustrationFailed:
		c.metrics().RecordOutcome(ctx, req.Kind, OutcomeFailed, elapsed)
		c.metrics().RecordRetryExhausted(ctx, req.Kind)
		// S5 (ISI-8336): retry exhaustion is the in_progress→failed terminal
		// transition. A transient requeue (default branch) returns the row to
		// `requested`, which is not a `to` value of this counter, so it is not
		// recorded here — it stays visible via OutcomeRequeued on the total counter.
		c.metrics().RecordTransition(ctx, req.AssignedAgent, req.Kind, appcontent.IllustrationInProgress, appcontent.IllustrationFailed)
		c.Log.Error(cause, "fulfillment: request failed after exhausting retries",
			"requestID", req.ID, "maxRetries", c.maxRetries())
	default:
		c.metrics().RecordOutcome(ctx, req.Kind, OutcomeRequeued, elapsed)
		c.Log.Error(cause, "fulfillment: request requeued after transient failure (will retry)",
			"requestID", req.ID, "status", string(status))
	}
}
