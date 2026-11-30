// Style resolution seam (ISI-7965): the writer resolves the output-format
// style guide through this interface. Since the W5 cutover it is the sole
// style source — there is no repo-file fallback behind it.
package writer

import (
	"context"

	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline"
)

// StyleGuide is one resolved output-format style guide (ISI-7965 W2).
type StyleGuide struct {
	// Guide is the markdown style-guide body the writer binds into the
	// system prompt. Non-empty when ResolveStyleGuide returns nil.
	Guide string
	// Source is the provenance label echoed in the system-prompt style
	// block and recorded in Mix.Meta["style_source"], e.g.
	// "contentstyle:contentremixer/blog-style". Implementations must set
	// it; an empty label degrades to the generic "contentstyle".
	Source string
}

// StyleResolver resolves the style guide for one run (ISI-7965: the
// ContentStyle CR source is the SOLE style-guide source since the W5 cutover —
// the transitional repo styles/<format>.md fallback was removed).
//
// Required on the Writer for recycle runs and invoked per run with the
// RunContext threading the output format. FAIL-CLOSED: a resolver error or a
// missing/empty CR fails the write — there is no second source to fall back to.
type StyleResolver interface {
	// ResolveStyleGuide returns the guide for the run's output format
	// (format is the trimmed rc.OutputFormat). A resolver that yields no
	// guide returns a non-nil error; the writer then fails the run closed.
	ResolveStyleGuide(ctx context.Context, rc pipeline.RunContext, format string) (StyleGuide, error)
}

// StyleResolverFunc adapts a function to StyleResolver (tests inject stubs).
type StyleResolverFunc func(ctx context.Context, rc pipeline.RunContext, format string) (StyleGuide, error)

// ResolveStyleGuide implements StyleResolver.
func (f StyleResolverFunc) ResolveStyleGuide(ctx context.Context, rc pipeline.RunContext, format string) (StyleGuide, error) {
	return f(ctx, rc, format)
}
