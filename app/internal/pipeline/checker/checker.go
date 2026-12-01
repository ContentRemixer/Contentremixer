// Package checker implements pipeline subtask G (ISI-7082, design §4
// "Checker / Mastering"): the fail-closed quality gate that runs over the
// final Mix before a PR is opened.
//
// It enforces four HARD scrub rules (severity "block") with deterministic
// matchers and one SOFT brand-voice rule (severity "warn"):
//
//	tenant-id         — tenant/company UUIDs and labelled tenant ids       (block)
//	token             — API keys, bearer tokens, PATs, JWTs, sk-/AKIA/gh*  (block)
//	ip                — RFC1918 + public IPv4 and IPv6 literals            (block)
//	internal-hostname — *.local/.internal/.lan/.svc[.cluster.local]/…      (block)
//	brand-voice       — marketing-voice phrases (styles/*.md say "no       (warn)
//	                    marketing voice")
//	ai-tells          — AI-writing vocabulary red flags                  (warn)
//	                    (skills/human-voice-review/SKILL.md, ISI-7183)
//	seo-meta          — deterministic SEO checks from skills/seo/SKILL.md (warn)
//	                    (ISI-7183 meta description/title; ISI-7807 adds
//	                    keyword placement, heading hierarchy, schema presence)
//
// FAIL-CLOSED semantics (design §4): a single block violation sets
// CheckResult.Passed = false and the run must open NO PR. warn violations are
// advisory and never flip Passed. The returned error is reserved for
// operational failures (there are none in Phase 1 — the matchers are pure),
// NOT for policy violations, which travel as Violations.
//
// Both Mix.Markdown and the flattened Mix.Meta are scanned (design §4: "run
// on the final Mix.Markdown *and* Mix.Meta") — a secret that leaks into the
// output meta.yaml is as blocking as one in the body.
//
// Evidence (Violation.Match) is always redacted/truncated so the blocked-run
// issue comment (posted on a public GitHub issue) never re-leaks the secret
// it just caught.
package checker

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline"
)

// Rule ids (design §4).
const (
	RuleTenantID         = "tenant-id"
	RuleToken            = "token"
	RuleIP               = "ip"
	RuleInternalHostname = "internal-hostname"
	RuleBrandVoice       = "brand-voice"
	RuleAITells          = "ai-tells"
	RuleSEOMeta          = "seo-meta"
)

// PolicyResolver resolves the live ScrubPolicy at Check time (ISI-8051) so an
// operator edit to the policy source (a ContentPolicy CR) takes effect without
// restarting the operator. A Resolve error is non-fatal: the Checker degrades
// to its construction-time policy (fail-open to safe defaults — the gate stays
// live; operational errors never fail a run, design §4).
type PolicyResolver interface {
	Resolve(ctx context.Context) (ScrubPolicy, error)
}

// Checker is the subtask-G implementation of pipeline.Checker. The built-in
// rule catalogue is fixed; a ScrubPolicy (ISI-8051) configures the allowlists
// and per-rule severities over it. New() installs DefaultScrubPolicy.
type Checker struct {
	policy   ScrubPolicy
	resolver PolicyResolver
}

var _ pipeline.Checker = (*Checker)(nil)

// New returns a Checker with the built-in default scrub policy: generic cluster
// DNS allowlisted, obvious secret placeholders ignored, native severities.
func New() *Checker { return &Checker{policy: DefaultScrubPolicy()} }

// NewWithPolicy returns a Checker whose static policy is p, used as-is (build it
// from DefaultScrubPolicy() and tweak — fields are NOT merged with the default).
func NewWithPolicy(p ScrubPolicy) *Checker { return &Checker{policy: p} }

// WithResolver attaches a live policy resolver and returns the Checker for
// chaining. Each Check then resolves the policy fresh (cache-served), falling
// back to the static policy on a resolver error.
func (c *Checker) WithResolver(r PolicyResolver) *Checker { c.resolver = r; return c }

// rule pairs a compiled matcher with its id and severity.
type rule struct {
	id       string
	severity string
	re       *regexp.Regexp
}

// blockRules are the hard, fail-closed scrub matchers. They are deliberately
// anchored on unambiguous shapes (prefixes, validated octets, DNS suffixes)
// rather than loose heuristics, so a clean draft passes (acceptance: "clean
// drafts pass") while planted secrets are caught (acceptance: "drafts with
// planted secrets/tenant IDs/IPs/internal hostnames are blocked").
var blockRules = []rule{
	// tenant-id: UUID (any version) and values labelled as a tenant/company id.
	{RuleTenantID, pipeline.SeverityBlock, regexp.MustCompile(
		`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)},
	{RuleTenantID, pipeline.SeverityBlock, regexp.MustCompile(
		`(?i)\b(?:tenant|company|org(?:anization)?|account|customer)[_-]?id\b\s*[:=]\s*"?[A-Za-z0-9][A-Za-z0-9._-]{5,}`)},

	// token: well-known secret shapes. Prefix-anchored so a bare 40-hex git
	// SHA in sample_clearance meta is NOT mistaken for a secret.
	{RuleToken, pipeline.SeverityBlock, regexp.MustCompile( // JWT
		`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)},
	{RuleToken, pipeline.SeverityBlock, regexp.MustCompile( // OpenAI-style
		`\bsk-[A-Za-z0-9_-]{16,}\b`)},
	{RuleToken, pipeline.SeverityBlock, regexp.MustCompile( // GitHub tokens
		`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36,}\b|\bgithub_pat_[A-Za-z0-9_]{20,}\b`)},
	{RuleToken, pipeline.SeverityBlock, regexp.MustCompile( // AWS access key id
		`\bAKIA[0-9A-Z]{16}\b`)},
	{RuleToken, pipeline.SeverityBlock, regexp.MustCompile( // Bearer header
		`(?i)\bbearer\s+[A-Za-z0-9._~+/-]{16,}=*`)},
	{RuleToken, pipeline.SeverityBlock, regexp.MustCompile( // labelled secret with opaque value
		`(?i)\b(?:api[_-]?key|secret|access[_-]?token|auth[_-]?token|password|passwd)\b\s*[:=]\s*"?[A-Za-z0-9+/_-]{12,}`)},

	// ip: IPv4 with validated 0-255 octets (so "1.31.0" k8s versions and
	// 4-part versions with an octet >255 do not match) + IPv6 literals that
	// require "::" or a full 8-group form (so HH:MM:SS clocks never match).
	{RuleIP, pipeline.SeverityBlock, ipv4Re},
	{RuleIP, pipeline.SeverityBlock, regexp.MustCompile( // full 8-group IPv6
		`(?i)\b(?:[0-9a-f]{1,4}:){7}[0-9a-f]{1,4}\b`)},
	// compressed IPv6 ("::"): require a real hextet adjacent to the "::" so
	// code like std::vec / boost:: does not match. Two forms: leading
	// hextet(s) then "::" (fe80::, 2001:db8::1) or "::" then trailing
	// hextet(s) (::1, ::ffff:1).
	{RuleIP, pipeline.SeverityBlock, regexp.MustCompile(
		`(?i)\b(?:[0-9a-f]{1,4}:)+:(?:[0-9a-f]{1,4}(?::[0-9a-f]{1,4})*)?|::[0-9a-f]{1,4}(?::[0-9a-f]{1,4})*\b`)},

	// internal-hostname: DNS names under internal suffixes, incl. k8s service
	// DNS. ponytail: scoped to suffix-anchored names — the design's "bare
	// service names" (a single unqualified token) cannot be matched
	// deterministically without blocking ordinary prose, so Phase 1 covers
	// the false-positive-safe suffixed subset; upgrade path is a configurable
	// internal-domain allow/deny list.
	{RuleInternalHostname, pipeline.SeverityBlock, regexp.MustCompile(
		`(?i)\b[a-z0-9]([a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*\.(?:local|internal|lan|home|corp|intranet|localdomain)\b`)},
	{RuleInternalHostname, pipeline.SeverityBlock, regexp.MustCompile( // k8s service DNS
		`(?i)\b[a-z0-9-]+\.[a-z0-9-]+\.svc(?:\.cluster\.local)?\b`)},
}

// RuleAutoRedact labels a warn-severity Violation recording that RedactBlocks
// substituted a placeholder for a block-severity leak before the gate ran
// (ISI-8052). It never blocks — it is an annotation so a reviewer sees that an
// auto-redaction happened and can polish the surrounding prose.
const RuleAutoRedact = "auto-redact"

// placeholders maps each block rule id to the teleprompter placeholder token
// (styles/*.md "Scrub rules": hosts and secrets as <PLACEHOLDER>) that stands
// in for a concrete value of that kind. A block rule WITHOUT an entry here is
// deliberately left untouched by RedactBlocks so it still trips the fail-closed
// gate — placeholder substitution is opt-in per rule, never a silent swallow.
var placeholders = map[string]string{
	RuleTenantID:         "<TENANT_ID>",
	RuleToken:            "<API_KEY>",
	RuleIP:               "<IP_ADDRESS>",
	RuleInternalHostname: "<CLUSTER-DNS>",
}

// RedactBlocks substitutes teleprompter placeholders for every block-severity
// match in m.Markdown and returns the redacted Mix plus one warn-severity
// Violation per distinct substitution (ISI-8052 A2, the root-cause fix).
//
// It reuses the SAME blockRules the gate enforces, so the body it returns is
// clean under those rules: a subsequent Check sees placeholders, not secrets,
// and so only genuinely un-mappable block hits (or leaks in Mix.Meta, which
// this pass does not touch) survive to flip Passed. The writer is also told to
// emit placeholders up front (writer.systemPrompt); this pass is the
// deterministic fail-safe for when the model emits a concrete value anyway.
//
// Meta is intentionally not rewritten: meta leaks are rare, structurally harder
// to rewrite safely, and the fail-closed gate already catches them — so leaving
// them to the gate keeps this pass's blast radius to model-authored prose.
//
// ISI-8051 integration (ISI-8074): the pass resolves and consults the SAME live
// ScrubPolicy the gate does, so the two never disagree about what is a leak. A
// hit the policy allowlists (e.g. a generic "*.svc.cluster.local" example) is
// left intact — placeholdering it here would over-redact a value Check lets
// through. Resolution mirrors Check exactly (resolver → static fallback), so an
// operator ContentPolicy edit reaches both passes together.
//
// ponytail: full-match replacement. For a LABELLED match ("password: hunter2…")
// the whole "label: value" span becomes the placeholder, dropping the label
// word; the secret is removed (the point) but the sentence may read tersely.
// Upgrade path is capture-group-aware replacement that keeps the label.
func (c *Checker) RedactBlocks(ctx context.Context, m pipeline.Mix) (pipeline.Mix, []pipeline.Violation) {
	md := m.Markdown
	if strings.TrimSpace(md) == "" {
		return m, nil
	}
	// Resolve the live policy exactly as Check does (resolver → static fallback;
	// a resolver error degrades to the static policy so the pass stays live).
	// cp.allow then clears precisely what Check would clear (ISI-8074).
	pol := c.policy
	if c.resolver != nil {
		if rp, err := c.resolver.Resolve(ctx); err == nil {
			pol = rp
		}
	}
	cp := pol.compile()

	var vs []pipeline.Violation
	seen := map[string]bool{} // dedupe identical (rule, evidence) across repeats
	for _, r := range blockRules {
		ph, ok := placeholders[r.id]
		if !ok {
			continue // no placeholder for this rule: leave it for the gate
		}
		md = r.re.ReplaceAllStringFunc(md, func(hit string) string {
			if cp.allow(r.id, hit) {
				return hit // policy allowlists this value: leave it intact, as Check will
			}
			key := r.id + "\x00" + hit
			if !seen[key] {
				seen[key] = true
				vs = append(vs, pipeline.Violation{
					Rule:     RuleAutoRedact,
					Match:    fmt.Sprintf("%s → %s (%s)", redact(r.id, hit), ph, r.id),
					Severity: pipeline.SeverityWarn,
					Where:    "markdown",
				})
			}
			return ph
		})
	}
	m.Markdown = md
	return m, vs
}

// warnRules are soft brand-voice matchers. ponytail: deterministic
// marketing-phrase blocklist stands in for the design's "tone check against
// styles/<format>.md"; a style-conditioned tone model is Phase 2. warn never
// blocks, so a miss here cannot wrongly open or close the gate.
var warnRules = []rule{
	{RuleBrandVoice, pipeline.SeverityWarn, marketingRe},
	{RuleAITells, pipeline.SeverityWarn, aiTellsRe},
}

// ipv4Re matches a dotted quad where every octet is 0-255.
var ipv4Re = regexp.MustCompile(
	`\b(?:(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\b`)

// marketingRe matches common marketing-voice phrases (word-boundary, case-
// insensitive).
var marketingRe = regexp.MustCompile(`(?i)\b(?:` + strings.Join([]string{
	`game[- ]?changer`, `game[- ]?changing`, `revolutionary`, `revolutionize`,
	`cutting[- ]?edge`, `best[- ]?in[- ]?class`, `world[- ]?class`,
	`state[- ]?of[- ]?the[- ]?art`, `seamless(?:ly)?`, `effortless(?:ly)?`,
	`blazing[- ]?fast`, `supercharge`, `unleash`, `unlock the (?:power|potential)`,
	`take it to the next level`, `paradigm shift`, `synergy`, `synergies`,
	`turnkey`, `one[- ]?stop[- ]?shop`, `delight(?:s|ing)? (?:your |our )?(?:customers|users)`,
	`industry[- ]?leading`, `must[- ]?have`, `look no further`,
}, `|`) + `)\b`)

// aiTellsRe matches the deterministic subset of the AI-writing vocabulary
// red flags from skills/human-voice-review/SKILL.md (ISI-7183): the phrases
// whose word-boundary match is unambiguous in any register. Phrases already
// covered by marketingRe (game-changer, seamless, "unlock the power", "look
// no further") are not duplicated; skill entries that need context to judge
// (metaphorical "navigate"/"landscape", structural tells, em-dash density)
// stay out of Phase 1 — a warn rule must never fire on clean prose.
var aiTellsRe = regexp.MustCompile(`(?i)\b(?:` + strings.Join([]string{
	`delves?`, `moreover`, `furthermore`, `in conclusion`,
	`it is important to note`, `leverage`, `robust`, `elevates?`,
	`embark`, `tapestry`, `in today.{0,2}s fast[- ]paced world`,
	`in the realm`, `whether you.{0,2}re`,
}, `|`) + `)\b`)

// Check implements pipeline.Checker: scan Markdown + flattened Meta, collect
// violations, and set Passed = (no block violation).
func (c *Checker) Check(ctx context.Context, m pipeline.Mix) (pipeline.CheckResult, error) {
	// Resolve the live policy; a resolver error degrades to the static policy so
	// the gate stays live (design §4: operational errors never fail a run).
	pol := c.policy
	if c.resolver != nil {
		if rp, err := c.resolver.Resolve(ctx); err == nil {
			pol = rp
		}
	}
	cp := pol.compile()

	var out []pipeline.Violation

	surfaces := []struct{ where, text string }{{"markdown", m.Markdown}}
	for _, kv := range flattenMeta(m.Meta) {
		surfaces = append(surfaces, struct{ where, text string }{"meta." + kv.path, kv.val})
	}

	for _, s := range surfaces {
		if strings.TrimSpace(s.text) == "" {
			continue
		}
		for _, r := range blockRules {
			out = append(out, cp.scan(r, s.where, s.text)...)
		}
		for _, r := range warnRules {
			out = append(out, cp.scan(r, s.where, s.text)...)
		}
	}

	// SEO skill (ISI-7183, skills/seo/SKILL.md): the two deterministic
	// checklist lines a machine can judge — meta description present and
	// 140-160 chars, title tag at most 60 chars. Warn-only by design: SEO
	// quality advises, it never blocks (fail-closed is reserved for leaks).
	out = append(out, seoMetaCheck(m)...)

	// Per-rule severity overrides (ISI-8051): remap or drop findings last, so an
	// operator can soften/silence any rule — including seo-meta — from config.
	out = cp.applyOverrides(out)

	passed := true
	for _, v := range out {
		if v.Severity == pipeline.SeverityBlock {
			passed = false
			break
		}
	}
	return pipeline.CheckResult{Passed: passed, Violations: out}, nil
}

// seoMetaCheck applies the deterministic subset of skills/seo/SKILL.md to the
// Mix. Every finding is SeverityWarn: the SEO skill advises on
// discoverability, it never gates a run (ISI-7807: SEO stays warn-only; the
// fail-closed gate is reserved for leaks).
func seoMetaCheck(m pipeline.Mix) []pipeline.Violation {
	var vs []pipeline.Violation
	warn := func(where, msg string) {
		vs = append(vs, pipeline.Violation{
			Rule:     RuleSEOMeta,
			Match:    msg,
			Severity: pipeline.SeverityWarn,
			Where:    where,
		})
	}

	// Metadata: description 140-160 chars, title tag <= 60. Length is counted
	// in RUNES, not bytes (ISI-7805 review note: "chars" means runes — an
	// em-dash/accent-heavy description measures short under a byte budget). The
	// SEO optimizer (ISI-7806) owns the same rune budget end-to-end.
	desc := firstMetaString(m.Meta, "description", "meta_description")
	if n := utf8.RuneCountInString(strings.TrimSpace(desc)); n < 140 || n > 160 {
		msg := "meta description missing (seo skill: 140-160 chars, verb + payoff)"
		if n > 0 {
			msg = fmt.Sprintf("meta description is %d chars (want 140-160)", n)
		}
		warn("meta.description", msg)
	}
	if n := utf8.RuneCountInString(strings.TrimSpace(m.Title)); n > 60 {
		warn("title", fmt.Sprintf("title is %d chars (want <= 60)", n))
	}

	// --- ISI-7807: keyword presence, heading hierarchy, schema presence. ---

	// Keyword placement (SKILL: "Primary keyword: title, H1, first 100 words").
	// Only opine when enriched metadata supplies the keyword (P1 SEOOptimizer):
	// no primary_keyword, no opinion, so plain P0 output never warns (acceptance:
	// no false positives on well-formed output).
	if kw := firstMetaString(m.Meta, "primary_keyword", "meta_keyword", "keyword"); kw != "" {
		lkw := strings.ToLower(strings.TrimSpace(kw))
		if !strings.Contains(strings.ToLower(m.Title), lkw) {
			warn("title", fmt.Sprintf("primary keyword %q absent from title (seo skill: keyword in title/H1)", kw))
		}
		if !strings.Contains(strings.ToLower(firstWords(m.Markdown, 100)), lkw) {
			warn("markdown", fmt.Sprintf("primary keyword %q absent from the first 100 words (seo skill: keyword early)", kw))
		}
	}

	// Heading hierarchy (SKILL: "One H1 only; descriptive H2/H3 hierarchy, no
	// level skips"). Parsed from the body, ignoring fenced code so a shell
	// "#!/bin/sh" or a python "# comment" inside ``` is never read as a heading.
	levels := headingLevels(m.Markdown)
	if n := countLevel(levels, 1); n != 1 {
		warn("markdown", fmt.Sprintf("found %d H1 headings (seo skill: exactly one H1)", n))
	}
	if skip := firstHeadingSkip(levels); skip != "" {
		warn("markdown", fmt.Sprintf("heading hierarchy skips a level (%s) (seo skill: no level skips)", skip))
	}

	// Schema presence (SKILL: "Schema.org: Article for posts, HowTo for
	// tutorials"). Only long-form published formats are expected to ship a
	// JSON-LD block; social/teleprompter output is not, so they never warn.
	if schemaExpected(m.OutputFormat) && !hasJSONLD(m) {
		warn("markdown", "no JSON-LD schema block (seo skill: Schema.org Article/HowTo for published posts)")
	}

	return vs
}

// firstMetaString returns the first non-empty string value among meta[keys...].
func firstMetaString(meta map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := meta[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// firstWords returns the first n whitespace-delimited words of s.
func firstWords(s string, n int) string {
	f := strings.Fields(s)
	if len(f) > n {
		f = f[:n]
	}
	return strings.Join(f, " ")
}

// atxHeadingRe matches a CommonMark ATX heading: up to 3 leading spaces, 1-6
// '#', then whitespace and at least one non-space char.
var atxHeadingRe = regexp.MustCompile(`^ {0,3}(#{1,6})\s+\S`)

// headingLevels returns the ATX heading levels (1-6) in document order,
// skipping fenced (``` / ~~~) code blocks.
func headingLevels(md string) []int {
	var out []int
	fenced := false
	for _, line := range strings.Split(md, "\n") {
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		if mm := atxHeadingRe.FindStringSubmatch(line); mm != nil {
			out = append(out, len(mm[1]))
		}
	}
	return out
}

func countLevel(levels []int, lvl int) int {
	n := 0
	for _, l := range levels {
		if l == lvl {
			n++
		}
	}
	return n
}

// firstHeadingSkip reports the first downward jump of more than one level
// (e.g. H2 straight to H4). Climbing back up (H3 -> H2) is allowed.
func firstHeadingSkip(levels []int) string {
	prev := 0
	for _, l := range levels {
		if prev != 0 && l > prev+1 {
			return fmt.Sprintf("H%d->H%d", prev, l)
		}
		prev = l
	}
	return ""
}

// schemaExpected reports whether a JSON-LD block is expected for this output
// format. ponytail: scoped to the long-form published formats the SEO skill
// names (posts, tutorials); upgrade path is a per-format schema-type config.
func schemaExpected(format string) bool {
	switch format {
	case "blog", "tutorial":
		return true
	}
	return false
}

// hasJSONLD reports whether the Mix carries a JSON-LD structured-data block,
// either inline in the body or attached as enriched metadata (P1).
func hasJSONLD(m pipeline.Mix) bool {
	if strings.Contains(strings.ToLower(m.Markdown), "application/ld+json") {
		return true
	}
	return firstMetaString(m.Meta, "schema", "json_ld", "jsonld", "structured_data") != ""
}

// redact turns a raw match into safe evidence. Secrets (tenant-id, token) are
// masked to a short prefix so the value cannot be reconstructed from the
// (public) issue comment; IPs, hostnames, and brand-voice phrases are shown
// in full (that IS the evidence) but length-capped.
func redact(rule, match string) string {
	match = strings.TrimSpace(match)
	switch rule {
	case RuleTenantID, RuleToken:
		// Keep enough to recognise the shape (e.g. "ghp_…", "sk-…") without
		// revealing the secret: first 4 chars, then a masked tail.
		head := match
		if len(head) > 4 {
			head = head[:4]
		}
		return head + "…[redacted]"
	default:
		const cap = 80
		if len(match) > cap {
			return match[:cap] + "…"
		}
		return match
	}
}

// metaKV is one flattened leaf of Mix.Meta.
type metaKV struct {
	path string
	val  string
}

// flattenMeta walks Mix.Meta into (dotted-path, string-value) leaves in a
// deterministic order so scan results are stable. Non-string scalars are
// stringified (an int issue number matches nothing; a stray string secret in
// a nested map is caught).
func flattenMeta(meta map[string]any) []metaKV {
	var out []metaKV
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch t := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				child := k
				if prefix != "" {
					child = prefix + "." + k
				}
				walk(child, t[k])
			}
		case []any:
			for i, e := range t {
				walk(fmt.Sprintf("%s[%d]", prefix, i), e)
			}
		case nil:
			// skip
		default:
			out = append(out, metaKV{path: prefix, val: fmt.Sprintf("%v", t)})
		}
	}
	walk("", meta)
	return out
}
