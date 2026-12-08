package dispatch

// Fulfillment is the second runtime path behind this package (ISI-8134, story
// S2 of ISI-8130). Where a recycle WorkOrder ends in a GitHub PR, a review
// request — an @mention of an agent on a /content draft (ISI-7820) — ends in
// PROSE posted back into the review thread. The two share the Dispatcher's
// "one order in, one actor runs it" shape but nothing else: a fulfillment order
// carries no repo, no issue number, no PR target, and no token, because the
// content/review/@mention path never touches git.
//
// This file adds the fulfillment order shape (AC1), a prose Deliverable, the
// Fulfiller seam S3's consumer loop injects a fake behind (AC3), and the
// publish-free ContentFulfiller that invokes the pipeline Writer directly —
// up to but NOT including PR assembly (AC2). The fulfiller returns the prose as
// a value; it never posts to the thread or the DB itself, so tenancy
// enforcement stays in one place (S3, the consumer).

import (
	"context"
	"errors"
	"fmt"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline"
)

// FulfillmentOrder is the review-request-shaped unit a Fulfiller runs (ISI-8134
// AC1). It mirrors the persisted AgentRequest (app/content) an operator consumer
// claims, projected to exactly what an actor needs — and is deliberately
// DISTINCT from the recycle WorkOrder: there is no Repo, IssueNumber, PRTarget,
// or Token here, because fulfillment returns prose to a review thread and never
// opens a PR or clones a repo.
type FulfillmentOrder struct {
	// RequestID is the claimed AgentRequest row the deliverable answers. The
	// fulfiller only echoes it for correlation; S3's consumer owns the row.
	RequestID string
	// ContentID is the /content draft the request was made against. It is the
	// correlation key for S3's thread callback; the fulfiller does NOT load the
	// draft body (it must not touch the DB — separation keeps tenancy in S3).
	ContentID string
	// ThreadID is the peer-review thread the mention was made in, when any. The
	// fulfiller carries it through so S3 posts the deliverable back into the
	// same thread; the fulfiller never writes to it.
	ThreadID string
	// Kind types the discipline (content | review | generic are fulfilled here;
	// design is S4, rejected with a typed error — see ErrNotContentKind).
	Kind appcontent.AgentRequestKind
	// AssignedAgent is the agent persona working the item (the §6.3 clause-2
	// owner of the work). Carried for correlation/observability.
	AssignedAgent string
	// Brief is the free-text instruction the mention carried — the writer's
	// primary prompt context (AC2).
	Brief string
	// Anchor pins the request to a text range of the draft body, when the
	// mention was anchored to a span. Its Quote is the inline content context
	// the fulfiller threads to the writer WITHOUT loading the draft from the DB.
	Anchor *appcontent.Anchor
	// RevisionNotes is the append-only history of owner request-changes rounds
	// on this request (ISI-8230 / WS1), threaded here so a rework run regenerates
	// AGAINST the critique rather than from scratch (ISI-8232 / WS2). Empty on the
	// first (round-0) fulfillment; oldest-first on each rework. The media
	// fulfiller folds it into the actor's work-order notes (mediaBrief) so the
	// Graphic Designer skill sees the reviewer feedback. The prose fulfiller
	// ignores it (content rework is a separate concern).
	RevisionNotes []appcontent.RevisionNote
}

// Deliverable is what a Fulfiller produced for one order — the value S3's
// consumer posts back into the review thread. A content/review fulfiller fills
// Prose (generated text); a media fulfiller (design-kind, ISI-8131) fills
// AssetURL (the generated illustration). The consumer renders whichever is set
// into the IsAgent ReviewMessage. Title and Model are optional provenance
// metadata (the writer's draft title and the concrete model the gateway served).
type Deliverable struct {
	// Prose is the generated text body (content/review kinds). Ready for S3 to
	// post as-is; empty for a design deliverable.
	Prose string
	// AssetURL is the generated illustration's URL (design kind, ISI-8131). The
	// consumer posts it into the thread as a markdown image; empty for a prose
	// deliverable.
	AssetURL string
	// Title is the draft title the writer extracted, when any. Optional.
	Title string
	// Model is the concrete model/alias the gateway served (Mix.ModelUsed), for
	// provenance. Optional.
	Model string
}

// Fulfiller runs one FulfillmentOrder and returns a prose Deliverable (ISI-8134
// AC3). It mirrors how ContentStrategy takes a ContentPipeline: a small
// interface S3's consumer loop injects a fake behind. It is deliberately NOT
// dispatch.Strategy — a Strategy.Run returns only an error (its deliverable is
// a side-effecting PR); a Fulfiller returns the prose to its caller.
type Fulfiller interface {
	// Fulfill runs the order and returns the prose deliverable. Any writer or
	// gateway error is returned VERBATIM (AC4) so S3 can requeue the request.
	Fulfill(ctx context.Context, order FulfillmentOrder) (Deliverable, error)
}

// ErrNotContentKind is returned (wrapped with the offending kind) when a
// FulfillmentOrder of a kind the content fulfiller does not handle is routed
// here — notably Kind=design, which is an illustration request owned by the
// media/substrate path (S4), not a prose path. Callers can test for it with
// errors.Is so S3 routes design requests elsewhere rather than requeuing.
var ErrNotContentKind = errors.New("dispatch: not a content kind")

// Prose is the pipeline stage contract the ContentFulfiller drives: the
// writer, invoked up to but NOT including PR assembly. pipeline.Writer (the
// subtask-F *writer.Writer) satisfies it; naming the subset the fulfiller needs
// keeps it unit-testable with a fake writer (AC5) and documents that fulfillment
// never reaches the analyzer (no repo checkout) or the assembler (no PR).
type Prose = pipeline.Writer

// ContentFulfiller fulfills content/review/generic orders by invoking the
// writer directly and returning its Mix body as prose — the publish-free path
// (ISI-8134 AC2). It assembles NO PR, uses NO GitHub token, and checks out NO
// repo: the Brief is the instruction and the Anchor quote is the only content
// context (loading the draft body is S3's job, not the actor's).
type ContentFulfiller struct {
	// Writer is the pipeline Writer stage. Required.
	Writer Prose
}

// Fulfill invokes the writer on the order's Brief (+ anchor content context)
// and returns the generated Mix body as a prose Deliverable. It rejects a
// non-content kind (e.g. design) with ErrNotContentKind, and returns any writer
// error verbatim (AC4). The model is left to the gateway default (ModelName
// empty), matching the recycle runContext.
func (f ContentFulfiller) Fulfill(ctx context.Context, order FulfillmentOrder) (Deliverable, error) {
	if f.Writer == nil {
		return Deliverable{}, fmt.Errorf("dispatch: content fulfiller has no writer wired")
	}
	switch order.Kind {
	case appcontent.KindContent, appcontent.KindReview, appcontent.KindGeneric:
		// handled below
	default:
		// design (S4) and any unknown kind are not prose — return a typed error
		// so S3 routes rather than requeues.
		return Deliverable{}, fmt.Errorf("%w: %q", ErrNotContentKind, order.Kind)
	}

	mix, err := f.Writer.Write(ctx, fulfillRunContext(order), fulfillSample(order))
	if err != nil {
		// Verbatim (AC4): no wrapping, no swallowing — S3 inspects/requeues it.
		return Deliverable{}, err
	}
	return Deliverable{Prose: mix.Markdown, Title: mix.Title, Model: mix.ModelUsed}, nil
}

// fulfillRunContext maps a FulfillmentOrder to the writer RunContext. The Brief
// is the run's Notes (the free-text angle/instruction the writer conditions on),
// and ModelName is intentionally empty so the LiteLLM gateway default resolves
// it — matching runContext (the recycle path). There is no Repo/IssueNumber/
// SourcePath/OutputFormat routing here: fulfillment is prose, not a
// format-routed recycle, so those stay zero and the injected writer supplies
// whatever style the review path needs.
func fulfillRunContext(order FulfillmentOrder) pipeline.RunContext {
	return pipeline.RunContext{
		Notes: order.Brief,
		// ModelName intentionally empty: gateway default (matches runContext).
	}
}

// fulfillSample builds the analyzer-free Sample the writer conditions on. The
// fulfiller never runs the analyzer (no repo checkout), so the only content
// context it has is the anchor quote — the span the mention was attached to.
// SourcePath records the originating draft for provenance; Body carries the
// quoted span (empty for an unanchored mention, which is fine — the Brief still
// drives generation).
func fulfillSample(order FulfillmentOrder) pipeline.Sample {
	s := pipeline.Sample{SourcePath: order.ContentID}
	if order.Anchor != nil {
		s.Body = order.Anchor.Quote
	}
	return s
}
