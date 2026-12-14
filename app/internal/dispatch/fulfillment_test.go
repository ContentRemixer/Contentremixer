package dispatch

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline"
)

// fakeWriter is the injected pipeline.Writer (AC3/AC5): it captures the exact
// RunContext/Sample the fulfiller passed and returns a canned Mix or error, so
// the test asserts the Brief/anchor mapping and the publish-free return path
// without a live gateway.
type fakeWriter struct {
	gotRC     pipeline.RunContext
	gotSample pipeline.Sample
	mix       pipeline.Mix
	err       error
	calls     int
}

func (w *fakeWriter) Write(_ context.Context, rc pipeline.RunContext, s pipeline.Sample) (pipeline.Mix, error) {
	w.calls++
	w.gotRC = rc
	w.gotSample = s
	return w.mix, w.err
}

// TestContentFulfiller_HappyPath proves AC2: a content/review/generic order
// invokes the writer on the Brief (+ anchor quote) and returns the Mix body as
// prose, with the model left to the gateway default (ModelName empty).
func TestContentFulfiller_HappyPath(t *testing.T) {
	for _, kind := range []appcontent.AgentRequestKind{
		appcontent.KindContent, appcontent.KindReview, appcontent.KindGeneric,
	} {
		t.Run(string(kind), func(t *testing.T) {
			w := &fakeWriter{mix: pipeline.Mix{
				Markdown:  "# Tightened intro\n\nHere is the revised opening.",
				Title:     "Tightened intro",
				ModelUsed: "claude-sonnet",
			}}
			f := ContentFulfiller{Writer: w}

			order := FulfillmentOrder{
				RequestID:     "req-1",
				ContentID:     "content-42",
				ThreadID:      "thread-7",
				Kind:          kind,
				AssignedAgent: "agent://devrel-writer",
				Brief:         "Tighten this intro for platform engineers.",
				Anchor:        &appcontent.Anchor{Start: 10, End: 40, Quote: "the original opening paragraph"},
			}

			got, err := f.Fulfill(context.Background(), order)
			if err != nil {
				t.Fatalf("Fulfill: unexpected error: %v", err)
			}
			want := Deliverable{
				Prose: "# Tightened intro\n\nHere is the revised opening.",
				Title: "Tightened intro",
				Model: "claude-sonnet",
			}
			if got != want {
				t.Fatalf("Deliverable mismatch:\n got  %+v\n want %+v", got, want)
			}
			// AC2: Brief threads to the writer as the run Notes, the anchor quote
			// is the content context (Sample.Body), and the model is the gateway
			// default (ModelName empty — matches runContext).
			if w.gotRC.Notes != order.Brief {
				t.Fatalf("Brief did not thread to RunContext.Notes: got %q, want %q", w.gotRC.Notes, order.Brief)
			}
			if w.gotRC.ModelName != "" {
				t.Fatalf("ModelName must be empty (gateway default), got %q", w.gotRC.ModelName)
			}
			if w.gotSample.Body != order.Anchor.Quote {
				t.Fatalf("anchor quote did not thread to Sample.Body: got %q, want %q", w.gotSample.Body, order.Anchor.Quote)
			}
			if w.gotSample.SourcePath != order.ContentID {
				t.Fatalf("ContentID did not thread to Sample.SourcePath: got %q, want %q", w.gotSample.SourcePath, order.ContentID)
			}
		})
	}
}

// TestContentFulfiller_UnanchoredMention proves an order with no Anchor still
// fulfills: the Brief drives generation and Sample.Body is simply empty.
func TestContentFulfiller_UnanchoredMention(t *testing.T) {
	w := &fakeWriter{mix: pipeline.Mix{Markdown: "A fresh paragraph."}}
	f := ContentFulfiller{Writer: w}

	got, err := f.Fulfill(context.Background(), FulfillmentOrder{
		Kind:  appcontent.KindContent,
		Brief: "Draft a closing call-to-action.",
	})
	if err != nil {
		t.Fatalf("Fulfill: unexpected error: %v", err)
	}
	if got.Prose != "A fresh paragraph." {
		t.Fatalf("prose = %q, want %q", got.Prose, "A fresh paragraph.")
	}
	if w.gotSample.Body != "" {
		t.Fatalf("unanchored order must leave Sample.Body empty, got %q", w.gotSample.Body)
	}
}

// TestContentFulfiller_EnrichedContext proves ISI-8263 (WS3): an order carrying
// the current body, the original snapshot, and the conversation threads them to
// the writer — the current body becomes Sample.Body (the material), and the
// Notes compose the Brief, the anchored span, the original document, and the
// transcript. This is the WS3 acceptance at the fulfiller seam.
func TestContentFulfiller_EnrichedContext(t *testing.T) {
	w := &fakeWriter{mix: pipeline.Mix{Markdown: "# Done"}}
	f := ContentFulfiller{Writer: w}

	order := FulfillmentOrder{
		ContentID:    "content-42",
		Kind:         appcontent.KindGeneric,
		Brief:        "Tighten the intro.",
		Anchor:       &appcontent.Anchor{Quote: "the opening paragraph"},
		CurrentBody:  "# Live draft\n\nThe current body.",
		OriginalBody: "# Original\n\nThe first body.",
		Conversation: []ConversationTurn{
			{Author: "devrel@x", Body: "please tighten this"},
			{Author: "Content Writer", Body: "first attempt"},
		},
	}
	if _, err := f.Fulfill(context.Background(), order); err != nil {
		t.Fatalf("Fulfill: unexpected error: %v", err)
	}
	// The current body is the material.
	if w.gotSample.Body != order.CurrentBody {
		t.Fatalf("current body did not thread to Sample.Body:\n got  %q\n want %q", w.gotSample.Body, order.CurrentBody)
	}
	// The Notes carry every enrichment the agent needs.
	notes := w.gotRC.Notes
	for _, want := range []string{
		order.Brief,
		order.Anchor.Quote,
		"The first body.",               // original document
		"devrel@x: please tighten this", // conversation, authored + ordered
		"Content Writer: first attempt",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("Notes missing %q\n--- notes ---\n%s", want, notes)
		}
	}
}

// TestContentFulfiller_WriterErrorPropagates proves AC4: a writer/gateway error
// is returned verbatim (same error value, not wrapped) so S3 can requeue.
func TestContentFulfiller_WriterErrorPropagates(t *testing.T) {
	sentinel := errors.New("gateway: 503 model overloaded")
	w := &fakeWriter{err: sentinel}
	f := ContentFulfiller{Writer: w}

	got, err := f.Fulfill(context.Background(), FulfillmentOrder{
		Kind:  appcontent.KindReview,
		Brief: "Review for accuracy.",
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("writer error not propagated verbatim: got %v", err)
	}
	if err != sentinel { //nolint:errorlint // AC4 requires the exact value, unwrapped.
		t.Fatalf("writer error was wrapped, must be verbatim: got %v", err)
	}
	if got != (Deliverable{}) {
		t.Fatalf("expected zero Deliverable on error, got %+v", got)
	}
}

// TestContentFulfiller_DesignKindRejected proves AC5: a design-kind order routed
// to the content fulfiller returns a typed "not a content kind" error (design
// is S4), and the writer is never invoked.
func TestContentFulfiller_DesignKindRejected(t *testing.T) {
	w := &fakeWriter{mix: pipeline.Mix{Markdown: "should not be produced"}}
	f := ContentFulfiller{Writer: w}

	_, err := f.Fulfill(context.Background(), FulfillmentOrder{
		Kind:  appcontent.KindDesign,
		Brief: "Draw a diagram.",
	})
	if !errors.Is(err, ErrNotContentKind) {
		t.Fatalf("design kind must return ErrNotContentKind, got %v", err)
	}
	if w.calls != 0 {
		t.Fatalf("writer must not be invoked for a design kind, calls = %d", w.calls)
	}
}

// TestContentFulfiller_NoWriterWired guards the misconfiguration: a fulfiller
// with no writer returns a clear error rather than panicking on a nil call.
func TestContentFulfiller_NoWriterWired(t *testing.T) {
	_, err := ContentFulfiller{}.Fulfill(context.Background(), FulfillmentOrder{Kind: appcontent.KindContent})
	if err == nil {
		t.Fatal("expected an error when no writer is wired")
	}
}

// TestFulfillmentOrder_DistinctFromWorkOrder proves AC1: the fulfillment order
// carries NONE of the recycle WorkOrder's GitHub-PR fields — no Repo,
// IssueNumber, PRTarget, or Token — so a fulfillment path can never
// accidentally inherit the recycle→PR assumptions.
func TestFulfillmentOrder_DistinctFromWorkOrder(t *testing.T) {
	ty := reflect.TypeOf(FulfillmentOrder{})
	for _, banned := range []string{"Repo", "IssueNumber", "PRTarget", "Token", "Inputs"} {
		if _, ok := ty.FieldByName(banned); ok {
			t.Fatalf("FulfillmentOrder must not carry recycle field %q", banned)
		}
	}
	// And it carries the review-request fields it is supposed to.
	for _, want := range []string{"RequestID", "ContentID", "ThreadID", "Kind", "AssignedAgent", "Brief", "Anchor", "RevisionNotes", "CurrentBody", "OriginalBody", "Conversation"} {
		if _, ok := ty.FieldByName(want); !ok {
			t.Fatalf("FulfillmentOrder missing expected field %q", want)
		}
	}
}

// TestContentFulfiller_IsFulfiller is a compile-time guard that ContentFulfiller
// satisfies the Fulfiller seam S3 injects a fake behind (AC3).
func TestContentFulfiller_IsFulfiller(t *testing.T) {
	var _ Fulfiller = ContentFulfiller{}
}
