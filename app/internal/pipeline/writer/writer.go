// Package writer implements pipeline subtask F (ISI-7081, design §3
// consumer 3 + §4 Writer): generation driven by outputFormat — it resolves the
// format style guide from a ContentStyle CR (ISI-7965; since the W5 cutover the
// CRD is the SOLE style source — one CR per output format — and the
// transitional repo styles/<outputFormat>.md fallback has been removed),
// conditions on the analyzer Sample brief (source meta.yaml + body) and the run
// Notes, and emits the Mix (draft + output meta.yaml with the Sample-clearance
// source refs, design §5).
//
// Style selection (design §3 consumer 3): one ContentStyle CR per output
// format supplies the guide, resolved through the StyleResolver seam:
//
//	blog         → ContentStyle spec.outputFormat: blog
//	short        → ContentStyle spec.outputFormat: short
//	tutorial     → ContentStyle spec.outputFormat: tutorial
//	teleprompter → ContentStyle spec.outputFormat: teleprompter
//
// The output-format set is closed (it mirrors the ReferenceRepo
// LabelRoute.OutputFormat CRD enum, design §2.2); an unknown format, an unwired
// resolver, a resolver error, or an empty guide fails closed. The persona/author
// voice card is Phase 2 per design §3.
//
// Model calls go through the injectable Generator (the concrete default is
// the LiteLLM gateway client, internal/litellm, via LiteLLMGenerator). An
// empty GenerateRequest.Model lets the gateway default resolve it; the
// response's echoed model wins Mix.ModelUsed, falling back to the requested
// alias, then "default" — matching the Sample-clearance rendering
// "default (… via LiteLLM)" (§5).
package writer

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/ContentRemixer/Contentremixer/app/internal/litellm"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline"
)

// Output formats (mirrors the ReferenceRepo LabelRoute.OutputFormat CRD
// enum, design §2.2). Adding a format = create a ContentStyle CR for it,
// extend the enum, `make manifests` (documented in design §2.2a).
const (
	FormatBlog         = "blog"
	FormatShort        = "short"
	FormatTutorial     = "tutorial"
	FormatTeleprompter = "teleprompter"
)

// validFormats is the closed Phase-1 output-format set.
var validFormats = map[string]bool{
	FormatBlog:         true,
	FormatShort:        true,
	FormatTutorial:     true,
	FormatTeleprompter: true,
}

// DefaultModelUsed is recorded in Mix.ModelUsed when neither the generator
// nor the run names a model — the gateway default
// (general_settings.default_model) resolved the request.
const DefaultModelUsed = "default"

// StyleFS abstracts read access to the reference repository checkout for
// skill-pack files (skills/<dir>/SKILL.md). analyzer.LocalFS satisfies it
// structurally; the abstraction keeps the writer testable against fixture
// trees (stages never import each other, design §4). The style guide no longer
// comes from the repo — it is resolved from a ContentStyle CR (ISI-7965 W5) —
// so this FS serves only the additive skill-pack layer.
type StyleFS interface {
	// ReadFile returns the contents of the repo-relative file name.
	ReadFile(name string) ([]byte, error)
}

// GenerateRequest is one model call: the alias to serve (empty = gateway
// default) and the two prompt parts.
type GenerateRequest struct {
	// Model is the LiteLLM alias; empty means the gateway default.
	Model string
	// System carries the style-guide instructions.
	System string
	// Prompt carries the Sample brief + Notes.
	Prompt string
}

// GenerateResponse is the model completion. Model echoes the concrete
// model the gateway served (for Sample clearance) and may be empty when
// the generator cannot report it.
type GenerateResponse struct {
	// Content is the completion text.
	Content string
	// Model is the served model/alias, when known.
	Model string
}

// Generator performs the model call. Production wiring:
// LiteLLMGenerator(*litellm.Client); tests inject stubs.
type Generator interface {
	Generate(ctx context.Context, req GenerateRequest) (GenerateResponse, error)
}

// GeneratorFunc adapts a function to Generator.
type GeneratorFunc func(ctx context.Context, req GenerateRequest) (GenerateResponse, error)

// Generate implements Generator.
func (f GeneratorFunc) Generate(ctx context.Context, req GenerateRequest) (GenerateResponse, error) {
	return f(ctx, req)
}

// LiteLLMGenerator adapts a LiteLLM gateway client to Generator.
func LiteLLMGenerator(c *litellm.Client) Generator {
	return GeneratorFunc(func(ctx context.Context, req GenerateRequest) (GenerateResponse, error) {
		content, model, err := c.Complete(ctx, req.Model, req.System, req.Prompt)
		if err != nil {
			return GenerateResponse{}, err
		}
		return GenerateResponse{Content: content, Model: model}, nil
	})
}

// PersonaOverlay is the persona voice overlay the conditioner supplies for a
// run (design §5.1): the deterministic self-description anchor plus the
// retrieved top-k voice exemplars. The zero value (no self-description, no
// exemplars) is the Phase-1 style-only prompt — weaving it changes nothing.
type PersonaOverlay struct {
	// SelfDescription is DevRelPersona.spec.selfDescription — the deterministic
	// half of conditioning. It anchors the voice even when retrieval is empty
	// or degraded and is woven into the system prompt after the style guide.
	SelfDescription string
	// Exemplars are the top-k owner-scoped voice chunks (the retrieval half),
	// woven into the user prompt as tone references only.
	Exemplars []Exemplar
	// Degraded is true when retrieval was unavailable or returned nothing; the
	// run still proceeds (RAG is additive, never a gate — §5.4). It is carried
	// for observability (the §4.6 outcome ladder) and does not alter the prompt.
	Degraded bool
}

// Exemplar is one retrieved voice chunk used as a tone reference (design §5.1).
type Exemplar struct {
	// Text is the chunk body — a tone/register reference, never a fact source.
	Text string
	// SourceURL traces the exemplar to its ingested reference (provenance).
	SourceURL string
	// Score is the cosine similarity of the exemplar to the retrieval seed.
	Score float64
}

// PersonaConditioner supplies the persona voice overlay for a run (design
// §5.1). Nil on the Writer => Phase-1 behaviour (style-only). Implemented by
// internal/pipeline/persona over internal/rag/retrieve backed by a
// VectorStore; tests inject stubs.
//
// BEST-EFFORT: Condition returns an empty overlay (not an error) when the run
// has no persona or retrieval finds nothing, and degrades to style-only
// (overlay.Degraded=true) on a retrieval/store error. A recycle run never
// blocks on RAG (§2.3 step 5 / §5.4) — the writer treats a Condition error as
// a degrade, not a failure.
type PersonaConditioner interface {
	Condition(ctx context.Context, rc pipeline.RunContext, s pipeline.Sample) (PersonaOverlay, error)
}

// Writer is the subtask-F implementation of pipeline.Writer.
var _ pipeline.Writer = (*Writer)(nil)

type Writer struct {
	// FS provides read access to the skill-pack files
	// (skills/<dir>/SKILL.md) in the reference repo checkout. Required —
	// the additive skill-pack layer reads through it (the style guide now
	// comes from the ContentStyle CR, not the repo).
	FS StyleFS
	// Generate performs the model call. Required — Phase 1 wires the
	// LiteLLM gateway client via LiteLLMGenerator; tests inject fixtures.
	Generate Generator
	// Conditioner supplies the persona voice overlay (design §5). Optional:
	// nil (or an empty rc.PersonaName) is the Phase-1 style-only path,
	// byte-for-byte unchanged. When set and the run names a persona, the
	// overlay is woven into the prompts additively (never replacing the style
	// guide) and best-effort — a Condition error degrades to style-only, it
	// never fails the write (§5.4).
	Conditioner PersonaConditioner
	// Styles resolves the output-format style guide from ContentStyle CRs
	// (ISI-7965). Required for recycle runs: since the W5 cutover the CRD is
	// the SOLE style source — there is no repo fallback — so a nil resolver,
	// a resolver error, or an empty guide fails the write closed.
	Styles StyleResolver
	// Now clocks the generated timestamp in Mix.Meta. Defaults to
	// time.Now; injectable for deterministic tests.
	Now func() time.Time
}

// Write implements pipeline.Writer: load the style guide, condition on the
// Sample + Notes, generate, and assemble the Mix with clearance refs.
func (w *Writer) Write(ctx context.Context, rc pipeline.RunContext, s pipeline.Sample) (pipeline.Mix, error) {
	if w == nil || w.FS == nil {
		return pipeline.Mix{}, fmt.Errorf("writer: no filesystem configured (skill packs)")
	}
	if w.Generate == nil {
		return pipeline.Mix{}, fmt.Errorf("writer: no generator configured (wire the LiteLLM gateway client via LiteLLMGenerator)")
	}
	format := strings.TrimSpace(rc.OutputFormat)
	if format == "" {
		return pipeline.Mix{}, fmt.Errorf("writer: empty outputFormat in run context (issue %d)", rc.IssueNumber)
	}
	if !validFormats[format] {
		return pipeline.Mix{}, fmt.Errorf("writer: unsupported outputFormat %q (want one of blog, short, tutorial, teleprompter)", rc.OutputFormat)
	}
	if strings.TrimSpace(s.Body) == "" {
		return pipeline.Mix{}, fmt.Errorf("writer: sample from %q has an empty body; nothing to recycle", s.SourcePath)
	}

	// Style resolution (ISI-7965): the ContentStyle CR is the SOLE style
	// source since the W5 cutover — the transitional repo styles/<format>.md
	// fallback has been removed. Fail-closed: a missing resolver, a resolver
	// error, or an empty guide fails the write.
	style, styleSource, err := w.resolveStyle(ctx, rc, format)
	if err != nil {
		return pipeline.Mix{}, err
	}
	styleLabel := styleSource
	if styleLabel == "" {
		// Defensive: the resolver always returns a non-empty source now (the
		// CRD is the sole style source since W5), but keep a neutral label so
		// the system-prompt style header is never blank.
		styleLabel = "contentstyle:" + format
	}

	// Skill packs (ISI-7394 dynamic registry): additive writer guidance from
	// skills/<dir>/SKILL.md, selected by the run's Skill name (or the format
	// default when unset) and composed in order. Degrade, never fail — mirrors
	// the persona conditioner's enhancement-not-a-gate semantics (§5.4).
	skill := strings.TrimSpace(rc.Skill)
	if skill == "" {
		skill = defaultSkillForFormat(format)
	}
	// rc.SkillPacks (ISI-7803) is the selected Agent's configured packs; when set
	// it overrides the catalog composition for this skill. Empty => catalog
	// default, byte-for-byte unchanged.
	packs := resolveSkillPacks(w.FS, skill, rc.SkillPacks)

	// Persona conditioning (design §5): additive to the style-only prompt and
	// best-effort. Only runs when a conditioner is wired AND the run names a
	// persona; a Condition error degrades to style-only (overlay stays zero)
	// and never fails the write — RAG is an enhancement, not a gate (§5.4).
	var overlay PersonaOverlay
	if w.Conditioner != nil && strings.TrimSpace(rc.PersonaName) != "" {
		overlay, err = w.Conditioner.Condition(ctx, rc, s)
		if err != nil {
			// Degrade, do not fail: the Phase-1 style-only prompt still runs.
			overlay = PersonaOverlay{Degraded: true}
		}
	}

	resp, err := w.Generate.Generate(ctx, GenerateRequest{
		Model:  strings.TrimSpace(rc.ModelName),
		System: systemPrompt(format, styleLabel, style, packs, overlay),
		Prompt: userPrompt(rc, s, overlay),
	})
	if err != nil {
		return pipeline.Mix{}, fmt.Errorf("writer: generating %s mix from %q: %w", format, s.SourcePath, err)
	}
	draft := strings.TrimSpace(resp.Content)
	if draft == "" {
		return pipeline.Mix{}, fmt.Errorf("writer: model returned an empty completion for %q (format %s)", s.SourcePath, format)
	}
	title := leadingTitle(draft)
	if title == "" {
		return pipeline.Mix{}, fmt.Errorf("writer: draft for %q does not lead with a \"# <title>\" heading (format %s)", s.SourcePath, format)
	}

	modelUsed := resp.Model
	if modelUsed == "" {
		modelUsed = strings.TrimSpace(rc.ModelName)
	}
	if modelUsed == "" {
		modelUsed = DefaultModelUsed
	}
	now := time.Now()
	if w.Now != nil {
		now = w.Now()
	}

	return pipeline.Mix{
		OutputFormat: format,
		Title:        title,
		Markdown:     draft,
		Meta:         mixMeta(now, rc, s, modelUsed, title, draft, styleSource),
		ModelUsed:    modelUsed,
	}, nil
}

// resolveStyle resolves the style guide for the run's output format from the
// ContentStyle CR source (ISI-7965). The CRD is the SOLE style source since
// the W5 cutover — the transitional repo styles/<format>.md fallback was
// removed — so resolution is fail-closed: a nil resolver, a resolver error, or
// an empty guide fails the write rather than silently sourcing a repo file.
//
// The returned source is the resolver's provenance label
// ("contentstyle:<ns>/<name>"), defaulting to the generic "contentstyle" when
// the resolver leaves it empty. It is echoed in the system-prompt style block
// and recorded in Mix.Meta["style_source"] so run provenance stays traceable.
func (w *Writer) resolveStyle(ctx context.Context, rc pipeline.RunContext, format string) (guide, source string, err error) {
	if w.Styles == nil {
		return "", "", fmt.Errorf("writer: no ContentStyle resolver configured (the CRD is the sole style source since ISI-7965 W5)")
	}
	sg, serr := w.Styles.ResolveStyleGuide(ctx, rc, format)
	if serr != nil {
		return "", "", fmt.Errorf("writer: resolving ContentStyle guide for %q: %w", format, serr)
	}
	g := strings.TrimSpace(sg.Guide)
	if g == "" {
		return "", "", fmt.Errorf("writer: ContentStyle resolver returned an empty guide for %q: %w", format, ErrNoContentStyle)
	}
	src := strings.TrimSpace(sg.Source)
	if src == "" {
		src = "contentstyle"
	}
	return g, src, nil
}

// systemPrompt binds the style guide into the model's instructions. When the
// persona overlay carries a self-description, a `persona self-description`
// block is appended AFTER the style guide (design §5.3): the deterministic
// voice anchor that applies even when retrieval is empty/degraded. Precedence
// is explicit — style guide outranks the persona voice — so the overlay never
// overrides a correct-format draft.
func systemPrompt(format, styleSource, style string, packs []loadedPack, overlay PersonaOverlay) string {
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "You are the ContentRemixer writer agent. Produce a %s-format Mix (a recycled derivative of the source provided in the user message).\n", format)
	_, _ = fmt.Fprintf(&b, "Follow this style guide exactly — it is the definition of a correct %s draft:\n\n--- %s ---\n%s\n--- end of style guide ---\n", format, styleSource, style)
	if len(packs) > 0 {
		b.WriteString("Apply these writing skill packs on top of the style guide — on any conflict the style guide wins:\n")
		for _, p := range packs {
			_, _ = fmt.Fprintf(&b, "\n--- %s ---\n%s\n--- end of skill pack ---\n", p.name, p.body)
		}
	}
	if sd := strings.TrimSpace(overlay.SelfDescription); sd != "" {
		_, _ = fmt.Fprintf(&b, "\nWrite as this specific DevRel persona. Their voice:\n\n--- persona self-description ---\n%s\n--- end of persona self-description ---\n", sd)
		b.WriteString("The style guide outranks the persona voice: never break the required format to match the voice.\n")
	}
	b.WriteString("Rules:\n- Output ONLY the finished draft as Markdown, with no preamble or explanation.\n- The first line must be the H1 title heading: \"# <title>\".\n- Reuse the substance of the source; do not invent facts, numbers, or quotes.\n- No marketing voice.\n")
	// ISI-8052 (A2): standing scrub-rule / placeholder instruction. This is the
	// prevention layer — a format-agnostic restatement of every styles/*.md
	// "Scrub rules" header — so the model is told to emit placeholders on EVERY
	// run regardless of which style guide served it. A deterministic post-write
	// redact pass (checker.RedactBlocks) is the fail-safe when the model ignores
	// it, but keeping the instruction here means most drafts arrive already
	// clean and need no redaction.
	b.WriteString("- Never emit a real secret, API key, token, tenant/customer/account ID, IP address, or internal/cluster hostname — not even one that appears in the source. Substitute a placeholder in angle brackets instead: `<API_KEY>`, `<TENANT_ID>`, `<IP_ADDRESS>`, `<CLUSTER-DNS>`, or a descriptive `<PLACEHOLDER>`. This is a public repository.\n")
	return b.String()
}

// userPrompt carries the Sample brief (meta.yaml summary + body) and the
// run Notes (angle/audience guidance from the issue form). When the persona
// overlay carries exemplars, a `voice exemplars` block is appended (design
// §5.3) — tone references ONLY: the no-invented-facts / reuse-the-source rules
// from the system prompt still bind, so exemplars must not leak as content.
func userPrompt(rc pipeline.RunContext, s pipeline.Sample, overlay PersonaOverlay) string {
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "Input format: %s\n", s.DetectedInput)
	_, _ = fmt.Fprintf(&b, "Output format: %s\n", rc.OutputFormat)
	_, _ = fmt.Fprintf(&b, "Recycle issue #%d\n", rc.IssueNumber)
	if t := metaString(s.Meta, "title"); t != "" {
		_, _ = fmt.Fprintf(&b, "Source title: %s\n", t)
	}
	if a := metaString(s.Meta, "author"); a != "" {
		_, _ = fmt.Fprintf(&b, "Source author: %s\n", a)
	}
	if tags := metaTags(s.Meta); len(tags) > 0 {
		_, _ = fmt.Fprintf(&b, "Source tags: %s\n", strings.Join(tags, ", "))
	}
	if notes := strings.TrimSpace(rc.Notes); notes != "" {
		_, _ = fmt.Fprintf(&b, "\nAngle / audience notes from the issue:\n%s\n", notes)
	}
	if ex := overlay.Exemplars; len(ex) > 0 {
		b.WriteString("\n--- voice exemplars (do not copy facts, match tone/register) ---\n")
		b.WriteString("These are prior writings by the persona. Mirror their tone, rhythm, and register ONLY — do not reuse their facts, numbers, or claims; the source body above is the sole source of substance.\n")
		for i, e := range ex {
			if t := strings.TrimSpace(e.Text); t != "" {
				_, _ = fmt.Fprintf(&b, "\nExemplar %d:\n%s\n", i+1, t)
			}
		}
		b.WriteString("--- end of voice exemplars ---\n")
	}
	_, _ = fmt.Fprintf(&b, "\nSource body:\n\n%s\n", s.Body)
	_, _ = fmt.Fprintf(&b, "\nWrite the %s draft now.\n", rc.OutputFormat)
	return b.String()
}

// mixMeta builds the output meta.yaml map: Mix identity, source-derived
// fields carried over, the source block, and the sample_clearance block
// (design §5 — source path, source commit, model, input → output, recycle
// issue), so clearance survives outside the PR.
func mixMeta(now time.Time, rc pipeline.RunContext, s pipeline.Sample, modelUsed, title, draft, styleSource string) map[string]any {
	meta := map[string]any{
		"title":         title,
		"output_format": rc.OutputFormat,
		"generated":     now.UTC().Format(time.RFC3339),
		"source": map[string]any{
			"path":         s.SourcePath,
			"commit":       s.SourceCommit,
			"input_format": s.DetectedInput,
		},
		"sample_clearance": map[string]any{
			"source_path":   s.SourcePath,
			"source_commit": s.SourceCommit,
			"model":         modelUsed,
			"input_format":  s.DetectedInput,
			"output_format": rc.OutputFormat,
			"recycle_issue": rc.IssueNumber,
		},
	}
	// style_source (ISI-7965): provenance of the guide this run rendered
	// against — "contentstyle:<ns>/<name>" from the ContentStyle CR (the sole
	// style source since the W5 cutover). The resolver always sets a source,
	// so this key is present on every run.
	if styleSource != "" {
		meta["style_source"] = styleSource
	}
	if a := metaString(s.Meta, "author"); a != "" {
		meta["author"] = a
	}
	if tags := metaTags(s.Meta); len(tags) > 0 {
		meta["tags"] = tags
	}
	if notes := strings.TrimSpace(rc.Notes); notes != "" {
		meta["notes"] = notes
	}
	// SEO meta description (ISI-7805, skills/seo/SKILL.md): derive a real
	// description from the draft so the warn-only seo-meta checker rule
	// evaluates substance instead of firing blindly on every run (it reads a
	// key the writer never set). Best-effort: a draft with no usable prose
	// simply leaves the key unset — degrade, never fail.
	if desc := metaDescription(draft); desc != "" {
		meta["description"] = desc
	}
	return meta
}

// metaDescription derives an SEO meta description from the draft body
// (skills/seo/SKILL.md: a 140-160 char verb + payoff summary). It drops the H1
// title, every other heading, and fenced code blocks, then greedily packs the
// leading prose words up to a 160-char ceiling — the first prose usually IS the
// intent summary, so this lands in the 140-160 window for any real draft. When
// the body is too sparse to reach 140 chars it returns the best available text:
// a short-but-real description still beats the blind warning the checker fired
// when the key was always absent, and seoMetaCheck then flags the genuine
// shortfall rather than a phantom one.
//
// ponytail: whole-word packing from body prose, O(n) over the draft. Upgrade
// path is parsing a model-emitted SEO/frontmatter block if the writer output
// contract ever carries one.
func metaDescription(draft string) string {
	var prose []string
	inFence := false
	for _, line := range strings.Split(draft, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence || trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		prose = append(prose, stripInlineMarkdown(trimmed))
	}
	words := strings.Fields(strings.Join(prose, " "))
	if len(words) == 0 {
		return ""
	}
	// Budget is counted in RUNES, not bytes (ISI-7805 review note / ISI-7806:
	// "chars" means runes end-to-end, matching seoMetaCheck and the SEO
	// optimizer; em-dash/accent-heavy prose would otherwise pack short).
	const maxLen = 160
	var b strings.Builder
	n := 0 // runes written so far
	for _, w := range words {
		wr := utf8.RuneCountInString(w)
		add := wr
		if n > 0 {
			add++ // the joining space
		}
		if n+add > maxLen {
			break
		}
		if n > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(w)
		n += add
	}
	// A single leading word longer than the ceiling: hard-cap on a rune
	// boundary so the description stays non-empty and valid UTF-8.
	if b.Len() == 0 {
		r := []rune(words[0])
		if len(r) > maxLen {
			r = r[:maxLen]
		}
		return string(r)
	}
	return b.String()
}

// stripInlineMarkdown reduces a prose line to plain text for the meta
// description: link syntax collapses to its anchor text (dropping the URL that
// would otherwise blow the length budget), images are removed, and
// emphasis/code markers are stripped. Intentionally light — descriptions are
// advisory.
func stripInlineMarkdown(s string) string {
	s = mdImageRe.ReplaceAllString(s, "")
	s = mdLinkRe.ReplaceAllString(s, "$1")
	// Reference-style links [text][ref] and [text][] collapse to their anchor
	// text too (ISI-7805 review note): the P0 version only handled inline
	// [text](url), so a reference label would otherwise leak "[text][ref]"
	// literally into the description.
	s = mdRefLinkRe.ReplaceAllString(s, "$1")
	return strings.NewReplacer("**", "", "__", "", "`", "").Replace(s)
}

var (
	mdImageRe   = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	mdLinkRe    = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	mdRefLinkRe = regexp.MustCompile(`\[([^\]]+)\]\[[^\]]*\]`)
)

// RenderMetaYAML serializes a Mix meta map the way the PR assembler
// (subtask H) writes recycled/<slug>/meta.yaml.
func RenderMetaYAML(meta map[string]any) (string, error) {
	b, err := yaml.Marshal(meta)
	if err != nil {
		return "", fmt.Errorf("writer: rendering meta.yaml: %w", err)
	}
	return string(b), nil
}

// leadingTitle returns the H1 text when the draft leads with an H1 title
// (the writer's output contract), else "". A draft that does not lead with
// "# title" fails closed in Write.
func leadingTitle(draft string) string {
	for _, line := range strings.Split(draft, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "# ") {
			return ""
		}
		return strings.TrimSpace(strings.TrimPrefix(line, "# "))
	}
	return ""
}

// metaString returns meta.<key> as a non-empty string, or "".
func metaString(meta map[string]any, key string) string {
	s, _ := meta[key].(string)
	return strings.TrimSpace(s)
}

// metaTags returns meta.tags as a clean string slice, or nil.
func metaTags(meta map[string]any) []string {
	raw, ok := meta["tags"].([]any)
	if !ok {
		return nil
	}
	tags := make([]string, 0, len(raw))
	for _, t := range raw {
		if s, ok := t.(string); ok && strings.TrimSpace(s) != "" {
			tags = append(tags, strings.TrimSpace(s))
		}
	}
	if len(tags) == 0 {
		return nil
	}
	return tags
}
