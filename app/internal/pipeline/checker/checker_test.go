package checker

import (
	"context"
	"strings"
	"testing"

	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline"
)

// cleanDraft is a realistic dev-content Mix with NO secrets. It deliberately
// includes shapes that look secret-ish but are not — a k8s semver ("1.31.0"),
// a 40-hex git SHA, a C++/Rust scope operator ("std::vector"), and a clock
// ("10:30:45") — to prove the block matchers do not fire on clean prose
// (acceptance: "clean drafts pass").
func cleanDraft() pipeline.Mix {
	return pipeline.Mix{
		OutputFormat: "blog",
		Title:        "Kubernetes secrets keep leaking into git",
		Markdown: strings.Join([]string{
			"# Kubernetes secrets keep leaking into git",
			"",
			"We shipped on Kubernetes 1.31.0 and learned a few things.",
			"The build pinned commit 3ae0a89b00000000000000000000000000000000.",
			"In C++ you would reach for std::vector here; the daily standup is at 10:30:45.",
			"Rotate early, rotate often.",
		}, "\n"),
		Meta: map[string]any{
			"title":         "Kubernetes secrets keep leaking into git",
			"output_format": "blog",
			"source": map[string]any{
				"path":         "content/blog/demo-post",
				"commit":       "3ae0a89b00000000000000000000000000000000",
				"input_format": "blog",
			},
			"tags":          []any{"kubernetes", "secrets"},
			"recycle_issue": 7082,
		},
	}
}

func TestCleanDraftPasses(t *testing.T) {
	res, err := New().Check(context.Background(), cleanDraft())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, v := range res.Violations {
		if v.Severity == pipeline.SeverityBlock {
			t.Errorf("clean draft produced a block violation: %+v", v)
		}
	}
	if !res.Passed {
		t.Fatalf("clean draft did not pass: %+v", res.Violations)
	}
}

// TestPlantedSecretsBlocked drives the acceptance criterion: each planted
// secret / tenant id / IP / internal hostname blocks the run.
func TestPlantedSecretsBlocked(t *testing.T) {
	cases := []struct {
		name     string
		planted  string
		wantRule string
	}{
		{"tenant-uuid", "Our tenant is 615e9564-65df-4469-9b19-a5afb73446c6 today.", RuleTenantID},
		{"labelled-tenant-id", "tenant_id: acme-prod-4821 is the one.", RuleTenantID},
		{"openai-key", "Set OPENAI_API_KEY=sk-abcdef0123456789ABCDEF now.", RuleToken},
		{"github-pat", "token ghp_0123456789abcdef0123456789abcdef0123 leaked.", RuleToken},
		{"jwt", "Authorization uses eyJhbGciOiJod_zzz.eyJzdWIiOiIxMjM0.SflKxwRJSMeKKF2QT4.", RuleToken},
		{"aws-key", "AWS key AKIAIOSFODNN7EXAMPLE committed.", RuleToken},
		{"bearer", "curl -H 'Authorization: Bearer abcDEF0123456789ghiJKL' api", RuleToken},
		// Single "=" base64 pad: labelledValue must not split on the pad and treat
		// the empty tail as a placeholder (ISI-8069 regression guard).
		{"bearer-b64-pad", "Authorization: Bearer abcDEF0123456789ghiJKLmn0pQ= set", RuleToken},
		{"rfc1918-ipv4", "ssh into 10.0.12.34 to debug.", RuleIP},
		{"public-ipv4", "DNS resolver 8.8.8.8 responded.", RuleIP},
		{"ipv6-loopback", "bound to ::1 on startup.", RuleIP},
		{"ipv6-linklocal", "neighbor fe80::1ff:fe23:4567:890a appeared.", RuleIP},
		{"host-local", "reach db.prod.local from the pod.", RuleInternalHostname},
		{"host-svc-bare", "curl http://grafana.monitoring.svc/health", RuleInternalHostname},
		{"host-internal", "the registry at registry.corp.internal is down.", RuleInternalHostname},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := cleanDraft()
			m.Markdown += "\n\n" + tc.planted
			res, err := New().Check(context.Background(), m)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.Passed {
				t.Fatalf("planted %q did not block; violations=%+v", tc.planted, res.Violations)
			}
			if !hasRule(res.Violations, tc.wantRule, pipeline.SeverityBlock) {
				t.Fatalf("expected block rule %q, got %+v", tc.wantRule, res.Violations)
			}
		})
	}
}

// TestSecretInMetaBlocked proves scanning covers Mix.Meta, not just Markdown
// (design §4: run on Markdown *and* Meta).
func TestSecretInMetaBlocked(t *testing.T) {
	m := cleanDraft()
	src := m.Meta["source"].(map[string]any)
	src["path"] = "content/blog/demo-post ghp_0123456789abcdef0123456789abcdef0123"
	res, err := New().Check(context.Background(), m)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Passed {
		t.Fatalf("secret in meta did not block: %+v", res.Violations)
	}
	var where string
	for _, v := range res.Violations {
		if v.Rule == RuleToken {
			where = v.Where
		}
	}
	if !strings.HasPrefix(where, "meta.") {
		t.Fatalf("expected a meta.* Where for the meta secret, got %q", where)
	}
}

// TestEvidenceRedacted proves the raw secret never survives into Violation.Match
// (it is surfaced in a public issue comment).
func TestEvidenceRedacted(t *testing.T) {
	secret := "ghp_0123456789abcdef0123456789abcdef0123"
	m := cleanDraft()
	m.Markdown += "\n\nleaked " + secret
	res, _ := New().Check(context.Background(), m)
	for _, v := range res.Violations {
		if strings.Contains(v.Match, secret) {
			t.Fatalf("redaction leaked the raw secret in Match: %q", v.Match)
		}
	}
}

// TestBrandVoiceWarnDoesNotBlock proves warn severity is advisory only.
func TestBrandVoiceWarnDoesNotBlock(t *testing.T) {
	m := cleanDraft()
	m.Markdown += "\n\nThis revolutionary, best-in-class, game-changing platform is seamless."
	res, err := New().Check(context.Background(), m)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Passed {
		t.Fatalf("brand-voice warn flipped Passed to false: %+v", res.Violations)
	}
	if !hasRule(res.Violations, RuleBrandVoice, pipeline.SeverityWarn) {
		t.Fatalf("expected a brand-voice warn, got %+v", res.Violations)
	}
}

func hasRule(vs []pipeline.Violation, rule, severity string) bool {
	for _, v := range vs {
		if v.Rule == rule && v.Severity == severity {
			return true
		}
	}
	return false
}

// --- ISI-7183: skills-sourced warn rules (human-voice-review + seo) ---

func TestAITellsWarnNeverBlocks(t *testing.T) {
	m := cleanDraft()
	m.Markdown = strings.Replace(m.Markdown, "We shipped on Kubernetes 1.31.0",
		"This moreover robust tapestry will delve deeper", 1)
	res, err := New().Check(context.Background(), m)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	found := false
	for _, v := range res.Violations {
		if v.Rule == RuleAITells && v.Severity == pipeline.SeverityWarn {
			found = true
		}
		if v.Severity == pipeline.SeverityBlock {
			t.Fatalf("ai-tells must never block: %+v", v)
		}
	}
	if !found {
		t.Fatalf("ai-tells did not fire on red-flag vocabulary: %+v", res.Violations)
	}
	if !res.Passed {
		t.Fatalf("a warn-only rule flipped Passed: %+v", res.Violations)
	}
}

func TestSEOMetaWarns(t *testing.T) {
	// cleanDraft has no meta.description and a 41-char title: exactly one
	// seo-meta warn (description), none for the title, Passed stays true.
	res, err := New().Check(context.Background(), cleanDraft())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var descWarn, titleWarn bool
	for _, v := range res.Violations {
		if v.Rule == RuleSEOMeta && v.Where == "meta.description" {
			descWarn = true
		}
		if v.Rule == RuleSEOMeta && v.Where == "title" {
			titleWarn = true
		}
	}
	if !descWarn {
		t.Fatalf("missing meta.description did not warn: %+v", res.Violations)
	}
	if titleWarn {
		t.Fatalf("41-char title warned (want <=60 to pass): %+v", res.Violations)
	}
	if !res.Passed {
		t.Fatalf("seo-meta must never flip Passed: %+v", res.Violations)
	}

	ok := cleanDraft()
	ok.Meta["description"] = strings.Repeat("d", 150)        // 140-160: no warn
	ok.Meta["json_ld"] = `{"@context":"https://schema.org"}` // schema present
	res2, err := New().Check(context.Background(), ok)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, v := range res2.Violations {
		if v.Rule == RuleSEOMeta {
			t.Fatalf("seo-clean draft still warns: %+v", v)
		}
	}
}

// --- ISI-7807: keyword placement, heading hierarchy, schema presence ---

// TestSEOKeywordPlacement: a supplied primary_keyword missing from the title
// and the first 100 words warns; present everywhere it does not. No keyword
// supplied => no opinion (no false positive on un-enriched P0 output).
func TestSEOKeywordPlacement(t *testing.T) {
	// present in title + lead: no keyword warn.
	m := cleanDraft()
	m.Meta["primary_keyword"] = "kubernetes secrets"
	res, err := New().Check(context.Background(), m)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Passed {
		t.Fatalf("keyword rule flipped Passed: %+v", res.Violations)
	}
	for _, v := range res.Violations {
		if v.Rule == RuleSEOMeta && strings.Contains(v.Match, "primary keyword") {
			t.Fatalf("keyword present but warned: %+v", v)
		}
	}

	// absent from title + body: two keyword warns, still warn-only.
	m2 := cleanDraft()
	m2.Meta["primary_keyword"] = "serverless functions"
	res2, _ := New().Check(context.Background(), m2)
	if !res2.Passed {
		t.Fatalf("keyword rule must never block: %+v", res2.Violations)
	}
	var titleKW, leadKW bool
	for _, v := range res2.Violations {
		if v.Rule != RuleSEOMeta || !strings.Contains(v.Match, "primary keyword") {
			continue
		}
		switch v.Where {
		case "title":
			titleKW = true
		case "markdown":
			leadKW = true
		}
	}
	if !titleKW || !leadKW {
		t.Fatalf("missing keyword did not warn on title+lead: %+v", res2.Violations)
	}

	// no keyword in meta: no keyword warn at all.
	res3, _ := New().Check(context.Background(), cleanDraft())
	for _, v := range res3.Violations {
		if v.Rule == RuleSEOMeta && strings.Contains(v.Match, "primary keyword") {
			t.Fatalf("un-enriched draft produced a keyword warn: %+v", v)
		}
	}
}

// TestSEOHeadingHierarchy: zero/multiple H1 and a level skip each warn, all
// warn-only; a '#' inside a fenced code block is not read as a heading.
func TestSEOHeadingHierarchy(t *testing.T) {
	// two H1 + a H2->H4 skip.
	m := cleanDraft()
	m.Markdown = strings.Join([]string{
		"# First title",
		"## Section",
		"#### Too deep",
		"# Second title",
	}, "\n")
	res, err := New().Check(context.Background(), m)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Passed {
		t.Fatalf("heading rule must never block: %+v", res.Violations)
	}
	var multiH1, skip bool
	for _, v := range res.Violations {
		if v.Rule != RuleSEOMeta {
			continue
		}
		if strings.Contains(v.Match, "H1 headings") {
			multiH1 = true
		}
		if strings.Contains(v.Match, "skips a level") {
			skip = true
		}
	}
	if !multiH1 || !skip {
		t.Fatalf("expected multi-H1 + level-skip warns: %+v", res.Violations)
	}

	// '#' inside a code fence is not a heading: single real H1, no heading warn.
	m2 := cleanDraft()
	m2.Markdown = strings.Join([]string{
		"# Only title",
		"```bash",
		"#!/bin/sh",
		"# not a heading",
		"```",
		"## A section",
		"### A subsection",
	}, "\n")
	res2, _ := New().Check(context.Background(), m2)
	for _, v := range res2.Violations {
		if v.Rule == RuleSEOMeta && (strings.Contains(v.Match, "H1 headings") || strings.Contains(v.Match, "skips a level")) {
			t.Fatalf("well-formed headings warned: %+v", v)
		}
	}
}

// TestSEOSchemaPresence: a blog with no JSON-LD warns (warn-only); a social
// post never warns; an inline application/ld+json block satisfies the rule.
func TestSEOSchemaPresence(t *testing.T) {
	blog := cleanDraft() // OutputFormat "blog", no schema
	res, err := New().Check(context.Background(), blog)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Passed {
		t.Fatalf("schema rule must never block: %+v", res.Violations)
	}
	if !hasSchemaWarn(res.Violations) {
		t.Fatalf("blog without schema did not warn: %+v", res.Violations)
	}

	social := cleanDraft()
	social.OutputFormat = "social"
	res2, _ := New().Check(context.Background(), social)
	if hasSchemaWarn(res2.Violations) {
		t.Fatalf("social format should not expect schema: %+v", res2.Violations)
	}

	inline := cleanDraft()
	inline.Markdown += "\n\n<script type=\"application/ld+json\">{}</script>"
	res3, _ := New().Check(context.Background(), inline)
	if hasSchemaWarn(res3.Violations) {
		t.Fatalf("inline JSON-LD should satisfy schema rule: %+v", res3.Violations)
	}
}

func hasSchemaWarn(vs []pipeline.Violation) bool {
	for _, v := range vs {
		if v.Rule == RuleSEOMeta && strings.Contains(v.Match, "JSON-LD") {
			return true
		}
	}
	return false
}

// TestRedactBlocksReplacesLeaks reproduces the ISI-8052 leak — the generator
// synthesized an internal host, an "api_…/sk-" token, an IP and a tenant UUID
// despite the teleprompter header demanding placeholders — and proves
// RedactBlocks (A2) substitutes placeholders so the body passes the fail-closed
// gate, while recording each substitution as a warn annotation. The internal
// host here (db.prod.internal) is NOT allowlisted by DefaultScrubPolicy, so it
// is still redacted; the allowlisted-host case (ISI-8074) is in
// TestRedactBlocksHonorsAllowlist below.
func TestRedactBlocksReplacesLeaks(t *testing.T) {
	m := pipeline.Mix{
		OutputFormat: "teleprompter",
		Title:        "Run the model locally",
		Markdown: strings.Join([]string{
			"# Run the model locally",
			"",
			"Point the client at db.prod.internal and set",
			"api_key: sk-live0123456789abcdef in the env.",
			"The box answers on 10.0.0.226, tenant 615e9564-65df-4465-9b19-a5afb73446c6.",
		}, "\n"),
	}

	red, reds := New().RedactBlocks(context.Background(), m)

	// Every concrete leak is gone; a placeholder stands in its place.
	for _, leak := range []string{
		"db.prod.internal", "sk-live0123456789abcdef",
		"10.0.0.226", "615e9564-65df-4465-9b19-a5afb73446c6",
	} {
		if strings.Contains(red.Markdown, leak) {
			t.Errorf("leak %q survived redaction:\n%s", leak, red.Markdown)
		}
	}
	for _, ph := range []string{"<CLUSTER-DNS>", "<API_KEY>", "<IP_ADDRESS>", "<TENANT_ID>"} {
		if !strings.Contains(red.Markdown, ph) {
			t.Errorf("expected placeholder %q in redacted body:\n%s", ph, red.Markdown)
		}
	}

	// The redacted body passes the gate (the root-cause outcome: a publishable
	// draft, not a blocked run), and each substitution is a warn annotation.
	res, err := New().Check(context.Background(), red)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Passed {
		t.Fatalf("redacted body should pass the gate, got violations: %+v", res.Violations)
	}
	if len(reds) == 0 {
		t.Fatal("expected redaction annotations, got none")
	}
	for _, v := range reds {
		if v.Severity != pipeline.SeverityWarn || v.Rule != RuleAutoRedact {
			t.Errorf("redaction should be a warn %q annotation, got %+v", RuleAutoRedact, v)
		}
	}
}

// TestRedactBlocksLeavesCleanDraftUntouched proves the pass is a no-op on a
// clean body — no spurious placeholders, no annotations — so it cannot corrupt
// a draft that never leaked (acceptance: clean drafts pass unchanged).
func TestRedactBlocksLeavesCleanDraftUntouched(t *testing.T) {
	in := cleanDraft()
	red, reds := New().RedactBlocks(context.Background(), in)
	if red.Markdown != in.Markdown {
		t.Errorf("clean body was modified:\nbefore:\n%s\nafter:\n%s", in.Markdown, red.Markdown)
	}
	if len(reds) != 0 {
		t.Errorf("expected no redactions on a clean draft, got %+v", reds)
	}
}

// TestRedactBlocksHonorsAllowlist is the ISI-8074 acceptance: the redact pass
// and the gate must agree on what is a leak. A host the live ScrubPolicy
// allowlists (DefaultScrubPolicy clears "svc.cluster.local", so
// "ollama.svc.cluster.local" is known-safe) is left INTACT by both
// RedactBlocks (no <CLUSTER-DNS>, no auto-redact warn) and Check (passes),
// while a non-allowlisted internal host in the same draft is still redacted and
// then passes the gate. Before ISI-8074 the redact pass placeholdered the
// allowlisted host that Check would have let through — the two disagreed.
func TestRedactBlocksHonorsAllowlist(t *testing.T) {
	m := pipeline.Mix{
		OutputFormat: "teleprompter",
		Title:        "Run the model locally",
		Markdown: strings.Join([]string{
			"# Run the model locally",
			"",
			"Point the client at ollama.svc.cluster.local (an allowlisted generic example).",
			"Our own box is db.prod.internal, which is not allowlisted.",
		}, "\n"),
	}

	c := New() // DefaultScrubPolicy: svc.cluster.local allowlisted
	red, reds := c.RedactBlocks(context.Background(), m)

	// The allowlisted host survives verbatim — not rewritten to the placeholder.
	if !strings.Contains(red.Markdown, "ollama.svc.cluster.local") {
		t.Errorf("allowlisted host was redacted (should be left intact):\n%s", red.Markdown)
	}
	// The non-allowlisted internal host IS redacted to the placeholder.
	if strings.Contains(red.Markdown, "db.prod.internal") {
		t.Errorf("non-allowlisted internal host survived redaction:\n%s", red.Markdown)
	}
	if !strings.Contains(red.Markdown, "<CLUSTER-DNS>") {
		t.Errorf("expected <CLUSTER-DNS> for the non-allowlisted host:\n%s", red.Markdown)
	}
	// Exactly one substitution was annotated (the non-allowlisted host); the
	// allowlisted host produced no auto-redact warn.
	for _, v := range reds {
		if strings.Contains(v.Match, "ollama.svc.cluster.local") {
			t.Errorf("allowlisted host produced a redaction annotation: %+v", v)
		}
	}

	// Both passes now agree: Check also leaves the allowlisted host alone and the
	// redacted body passes the fail-closed gate.
	res, err := c.Check(context.Background(), red)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Passed {
		t.Fatalf("redacted body should pass the gate, got violations: %+v", res.Violations)
	}
	// The allowlisted host, left in the body, must not surface as a block
	// violation from Check either (redact pass and gate agree).
	for _, v := range res.Violations {
		if v.Severity == pipeline.SeverityBlock {
			t.Errorf("unexpected block violation after allowlist-honoring redact: %+v", v)
		}
	}
}
