package dispatch

import (
	"context"
	"strings"
	"testing"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/writer"
)

// captureGen is a stub writer.Generator that records the request and returns a
// canned completion — standing in for the LiteLLM gateway so the test exercises
// the REAL writer.ProseWriter (not a fake Fulfiller) without a network call.
type captureGen struct {
	got   writer.GenerateRequest
	reply string
}

func (g *captureGen) Generate(_ context.Context, req writer.GenerateRequest) (writer.GenerateResponse, error) {
	g.got = req
	return writer.GenerateResponse{Content: g.reply, Model: "stub-model"}, nil
}

// TestContentFulfiller_OverProseWriter is the ISI-8277 regression guard: it
// wires the production ContentFulfiller over the production writer.ProseWriter
// (the real wired seam, not a fake Fulfiller) and proves the prose path
// completes for every prose kind WITHOUT an OutputFormat/ContentStyle — the
// exact condition under which the old recycle-writer wiring failed closed.
func TestContentFulfiller_OverProseWriter(t *testing.T) {
	for _, kind := range []appcontent.AgentRequestKind{
		appcontent.KindContent, appcontent.KindReview, appcontent.KindGeneric,
	} {
		t.Run(string(kind), func(t *testing.T) {
			gen := &captureGen{reply: "Here is the revised intro paragraph."}
			f := ContentFulfiller{Writer: &writer.ProseWriter{Generate: gen}}

			// A real fulfillment order: a brief + the live draft body, and NOTE
			// there is no OutputFormat field at all — the recycle writer would
			// have rejected this before generating. (ISI-8263 fields included so
			// the enriched context actually reaches the writer prompt.)
			order := FulfillmentOrder{
				RequestID:     "comreq-42",
				ContentID:     "content-7",
				Kind:          kind,
				AssignedAgent: "content-writer",
				Brief:         "Tighten the opening paragraph.",
				CurrentBody:   "# Draft\n\nThe opening paragraph is too long and meandering.",
			}

			got, err := f.Fulfill(context.Background(), order)
			if err != nil {
				t.Fatalf("Fulfill(%s) over ProseWriter returned error (regression — recycle gate?): %v", kind, err)
			}
			if got.Prose != gen.reply {
				t.Fatalf("Prose = %q, want %q", got.Prose, gen.reply)
			}
			if got.Model != "stub-model" {
				t.Fatalf("Model = %q, want the gateway-reported model", got.Model)
			}
			// The brief and the draft body must both reach the model so the agent
			// can actually act on the request.
			if !strings.Contains(gen.got.Prompt, order.Brief) {
				t.Errorf("generator prompt missing the brief: %q", gen.got.Prompt)
			}
			if !strings.Contains(gen.got.Prompt, "opening paragraph is too long") {
				t.Errorf("generator prompt missing the draft body: %q", gen.got.Prompt)
			}
		})
	}
}

// TestContentFulfiller_InjectsMemoryContext asserts the ISI-8454 (WS B3)
// recalled prior-work block reaches the generator prompt — the writer-
// conditioning contract. An empty MemoryContext (fail-open / cold run) must add
// nothing (the pre-B3 prompt), so both cases are checked.
func TestContentFulfiller_InjectsMemoryContext(t *testing.T) {
	const memory = "## Memory: prior work for this content\n### Prior decisions (honor these)\n- ship as a how-to"

	t.Run("present", func(t *testing.T) {
		gen := &captureGen{reply: "ok"}
		f := ContentFulfiller{Writer: &writer.ProseWriter{Generate: gen}}
		_, err := f.Fulfill(context.Background(), FulfillmentOrder{
			Kind:          appcontent.KindContent,
			Brief:         "Write the intro.",
			MemoryContext: memory,
		})
		if err != nil {
			t.Fatalf("Fulfill: %v", err)
		}
		if !strings.Contains(gen.got.Prompt, "ship as a how-to") {
			t.Errorf("recalled memory not injected into prompt:\n%s", gen.got.Prompt)
		}
	})

	t.Run("empty-is-cold", func(t *testing.T) {
		gen := &captureGen{reply: "ok"}
		f := ContentFulfiller{Writer: &writer.ProseWriter{Generate: gen}}
		_, err := f.Fulfill(context.Background(), FulfillmentOrder{
			Kind:  appcontent.KindContent,
			Brief: "Write the intro.",
			// MemoryContext empty (fail-open / first run)
		})
		if err != nil {
			t.Fatalf("Fulfill: %v", err)
		}
		if strings.Contains(gen.got.Prompt, "Memory: prior work") {
			t.Errorf("empty memory should add no section:\n%s", gen.got.Prompt)
		}
	})
}

// TestProseWriter_NoFormatGate asserts the ProseWriter does not inherit the
// recycle writer's format gate: an empty RunContext.OutputFormat must succeed.
// This is the unit-level twin of the integration guard above.
func TestProseWriter_NoFormatGate(t *testing.T) {
	gen := &captureGen{reply: "A fine answer."}
	w := &writer.ProseWriter{Generate: gen}

	mix, err := w.Write(context.Background(),
		pipeline.RunContext{Notes: "What is the thesis?"}, // OutputFormat empty on purpose
		pipeline.Sample{SourcePath: "content-7", Body: "The thesis is X."})
	if err != nil {
		t.Fatalf("Write with empty OutputFormat failed (regression): %v", err)
	}
	if mix.Markdown != gen.reply {
		t.Fatalf("Markdown = %q, want %q", mix.Markdown, gen.reply)
	}
}

// TestProseWriter_EmptyInstruction keeps the one real guard the writer imposes:
// nothing to act on → error (rather than prompting the model with "").
func TestProseWriter_EmptyInstruction(t *testing.T) {
	w := &writer.ProseWriter{Generate: &captureGen{reply: "unused"}}
	if _, err := w.Write(context.Background(),
		pipeline.RunContext{}, pipeline.Sample{}); err == nil {
		t.Fatal("expected an error for an empty instruction, got nil")
	}
}
