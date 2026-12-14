package writer

import (
	"context"
	"fmt"
	"strings"

	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline"
)

// ProseWriter is the fulfillment-path writer: it generates a free-form prose
// reply for the comment → agent → reply flow (ISI-8277). Unlike the recycle
// *Writer, it is NOT format-routed — it gates on neither rc.OutputFormat nor a
// ContentStyle guide, and it does not require the draft to lead with a "# "
// title heading, because a review reply is prose, not a styled recycle Mix.
//
// Wiring the recycle *Writer here (the pre-ISI-8277 bug) failed closed on EVERY
// content/review/generic request: fulfillRunContext never sets rc.OutputFormat,
// so the recycle writer returned "empty outputFormat" before generating
// anything and the comment never got a reply. ProseWriter is the Option-1 fix
// from ISI-8277 — a writer that satisfies the same pipeline.Writer seam the
// ContentFulfiller drives but conditions on exactly what the fulfillment path
// supplies.
//
// It conditions on rc.Notes (the composed Brief + anchored span + original
// document + conversation — ISI-8134 AC2 / ISI-8263 WS3) and s.Body (the live
// draft under review). The model call reuses the same Generator seam as the
// recycle writer, so production wiring is LiteLLMGenerator(*litellm.Client) and
// tests inject a stub.
type ProseWriter struct {
	// Generate performs the model call. Required.
	Generate Generator
}

var _ pipeline.Writer = (*ProseWriter)(nil)

// Write generates a prose reply from rc.Notes (+ s.Body context) and returns it
// as the Mix body. There is no OutputFormat / ContentStyle / title gating — a
// review reply is prose (see the type doc). The model and empty-completion
// handling mirror the recycle writer so provenance (Mix.ModelUsed) stays
// consistent across both paths.
func (w *ProseWriter) Write(ctx context.Context, rc pipeline.RunContext, s pipeline.Sample) (pipeline.Mix, error) {
	if w == nil || w.Generate == nil {
		return pipeline.Mix{}, fmt.Errorf("prose writer: no generator configured (wire the LiteLLM gateway client via LiteLLMGenerator)")
	}
	instruction := strings.TrimSpace(rc.Notes)
	if instruction == "" {
		// fulfillNotes always writes at least the Brief; an empty instruction
		// means the request carried no brief, no conversation, and no document —
		// there is genuinely nothing to act on, so fail rather than prompt the
		// model with an empty string.
		return pipeline.Mix{}, fmt.Errorf("prose writer: empty instruction (run context Notes) — nothing to fulfill")
	}

	resp, err := w.Generate.Generate(ctx, GenerateRequest{
		Model:  strings.TrimSpace(rc.ModelName),
		System: proseSystemPrompt(),
		Prompt: prosePrompt(instruction, s.Body),
	})
	if err != nil {
		return pipeline.Mix{}, fmt.Errorf("prose writer: generating reply for %q: %w", s.SourcePath, err)
	}
	draft := strings.TrimSpace(resp.Content)
	if draft == "" {
		return pipeline.Mix{}, fmt.Errorf("prose writer: model returned an empty completion for %q", s.SourcePath)
	}

	modelUsed := resp.Model
	if modelUsed == "" {
		modelUsed = strings.TrimSpace(rc.ModelName)
	}
	if modelUsed == "" {
		modelUsed = DefaultModelUsed
	}

	return pipeline.Mix{
		// Title is best-effort: a leading "# " heading when the model produced
		// one, "" otherwise — a review reply usually has no title, which is fine.
		Title:     leadingTitle(draft),
		Markdown:  draft,
		ModelUsed: modelUsed,
	}, nil
}

// proseSystemPrompt instructs the model to answer a reviewer's request on a
// content draft as plain Markdown prose. It deliberately imposes no format or
// style-guide contract — that is the recycle writer's job, not the review path's.
func proseSystemPrompt() string {
	return "You are a ContentRemixer agent replying to a reviewer's request on a content draft. " +
		"Address the instruction directly and concisely in Markdown prose. " +
		"If the request asks you to revise or rewrite the draft, return the revised text; " +
		"if it asks a question or for feedback, answer it. " +
		"Do not wrap your reply in code fences, and add a title heading only if the content genuinely warrants one."
}

// prosePrompt composes the user message from the instruction (rc.Notes, which
// already carries the Brief + enriched context) and the draft body under review
// (s.Body). The body is appended under its own heading only when present.
func prosePrompt(instruction, body string) string {
	var b strings.Builder
	b.WriteString(instruction)
	if strings.TrimSpace(body) != "" {
		b.WriteString("\n\n## Draft under review\n")
		b.WriteString(body)
	}
	return b.String()
}
