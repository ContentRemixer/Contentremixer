package approve

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	_ "embed"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
)

// Option-B website-publish adapter (ISI-8189, parent ISI-8178 §3.1/§7).
//
// Instead of committing a file PR directly, a draft destined for a repo that
// publishes through GitHub Issue Forms (today: isItObservable/isitobservable-website)
// is shipped as a labelled *publish issue*. That repo's own Action
// (publish-content.yml → scripts/publish-issue.ts) turns the issue into a
// schema-correct content file and opens the review PR, so the final Astro
// front-matter stays owned by the website and can never drift from its Zod
// content-collection schema. Booth's job is only to emit the issue-form body
// that repo's parser expects.
//
// The draft declares this intent in a leading YAML-ish front-matter block on
// its BodyMD (authored upstream by the teleprompter→blog / weekly-news
// workstreams, ISI-8191/8192/8193):
//
//	---
//	publishMode: issue-form
//	contentType: article          # or: news | livestream
//	title: Tracing with OpenTelemetry   # optional; defaults to the draft Title
//	category: OpenTelemetry        # one of the site categories
//	youtubeId: dQw4w9WgXcQ         # optional
//	tags: tracing, metrics         # optional, comma-separated
//	publishDate: 2026-12-04        # optional, YYYY-MM-DD
//	description: One paragraph for the card and OG preview.  # article/news
//	featured: yes                  # article only, optional (yes/no)
//	newsStream: OTel News          # news only: CloudNative News | OTel News
//	issueNumber: 42                # news only
//	sourceUrl: https://…           # news only (canonical source)
//	startsAt: 2026-01-15T17:00:00Z # livestream only
//	status: scheduled              # livestream only: scheduled | live | past
//	registrationUrl: https://…     # livestream only, optional
//	---
//	<markdown body — the article/news content, or the livestream description>
//
// A draft WITHOUT `publishMode: issue-form` (no front-matter, or ordinary Astro
// front-matter) is published the legacy way: a direct file PR. So the adapter
// is fully backward compatible and self-describing — the destination repo is
// chosen by the DevRelPersona DeliveryRoute (ISI-8059), the *mechanism* and
// form fields by the draft itself.
//
// WS1a (ISI-8199) replaced the per-type hardcoded field sets PR #193 shipped
// with a config registry (publishregistry.json, embedded below). A new content
// type / label / destination field is now a registry edit, not booth code: the
// engine picks the spec for the draft's contentType, maps each front-matter key
// to its form label, runs the declared validators, and serializes the
// "### <label>" blocks scripts/publish-issue.ts parses back. The registry seeds
// article + news + livestream; livestream exists only to prove the serializer is
// zero-code-extensible (the website already ships livestream.yml).

// fieldSpec is one form field in registry order. Value source precedence:
//   - label == typeSpec.BodyField → the draft's markdown body
//   - Source == "titleOrDraft"     → front-matter[From], else the draft Title
//   - otherwise                    → front-matter[From] (empty if absent)
//
// Transform ("yesno") is applied before validation; Validate ("enum"|"int"|
// "url") runs only on a non-empty value, so an optional field stays optional.
type fieldSpec struct {
	From      string   `json:"from"`      // front-matter key (already lower-cased by the parser)
	Label     string   `json:"label"`     // exact `### <label>` the website parser reads
	Required  bool     `json:"required"`  // empty → ErrInvalid (fail closed before any GitHub call)
	Validate  string   `json:"validate"`  // "" | "enum" | "int" | "url"
	Enum      []string `json:"enum"`      // allowed values when Validate == "enum"
	Source    string   `json:"source"`    // "" | "titleOrDraft"
	Transform string   `json:"transform"` // "" | "yesno"
}

// typeSpec is one content type's publish contract.
type typeSpec struct {
	Labels      []string    `json:"labels"`      // issue labels; NEVER a recycle:* label (that drives the other engine)
	TitlePrefix string      `json:"titlePrefix"` // cosmetic issue-title prefix, e.g. "[Article] "
	BodyField   string      `json:"bodyField"`   // the field label that carries the draft body
	Fields      []fieldSpec `json:"fields"`      // emitted in this order
}

//go:embed publishregistry.json
var registryJSON []byte

// registry is the embedded default, parsed once at init. A malformed embed is a
// build-time constant error, so panicking here can only fire in CI, never prod.
var registry = mustLoadRegistry(registryJSON)

func mustLoadRegistry(raw []byte) map[string]typeSpec {
	var r map[string]typeSpec
	if err := json.Unmarshal(raw, &r); err != nil {
		panic("approve: invalid publishregistry.json: " + err.Error())
	}
	return r
}

// issueFormPublish is a ready-to-file website publish issue.
type issueFormPublish struct {
	Title    string   // issue title (cosmetic; the parser reads the Title field, not this)
	Body     string   // the "### <label>\n\n<value>" issue-form serialization
	Labels   []string // publish + content:<type>
	TypeHint string   // the registry content type, for logging/results
}

// field is one (label, value) pair emitted into the issue-form body in form
// order. An empty value is serialized as "_No response_" to mirror a real form
// submission (the parser normalizes it back to "").
type field struct {
	label string
	value string
}

// buildIssueForm returns the website publish issue for c, or (nil, nil) when c
// is not an issue-form draft (legacy direct-PR path). It fails CLOSED with
// ErrInvalid on a declared-but-malformed issue-form draft (unknown content
// type, missing required field, bad category/stream/url) so the HTTP layer maps
// it to 400 BEFORE any GitHub call — the same failures the website parser would
// raise, caught one hop earlier.
func buildIssueForm(c appcontent.Content) (*issueFormPublish, error) {
	meta, body, ok := parseFrontMatter(c.BodyMD)
	if !ok || !strings.EqualFold(meta["publishmode"], "issue-form") {
		return nil, nil // legacy direct-PR draft
	}

	ct := strings.ToLower(strings.TrimSpace(meta["contenttype"]))
	if ct == "" {
		return nil, fmt.Errorf("publish: issue-form draft missing contentType (%s): %w", registryTypes(), ErrInvalid)
	}
	spec, found := registry[ct]
	if !found {
		return nil, fmt.Errorf("publish: issue-form draft has unknown contentType %q (want %s): %w", meta["contenttype"], registryTypes(), ErrInvalid)
	}

	body = strings.TrimSpace(body)

	var issueTitle string
	fields := make([]field, 0, len(spec.Fields))
	for _, fs := range spec.Fields {
		val, err := resolveField(fs, spec.BodyField, meta, c.Title, body)
		if err != nil {
			return nil, err
		}
		if fs.Source == "titleOrDraft" {
			issueTitle = val
		}
		fields = append(fields, field{label: fs.Label, value: val})
	}

	return &issueFormPublish{
		Title:    spec.TitlePrefix + issueTitle,
		Body:     serializeForm(fields),
		Labels:   spec.Labels,
		TypeHint: ct,
	}, nil
}

// resolveField computes one field's value, applies its transform, and enforces
// its required/validate contract. It returns ErrInvalid on any violation.
func resolveField(fs fieldSpec, bodyField string, meta map[string]string, draftTitle, body string) (string, error) {
	var val string
	switch {
	case fs.Label == bodyField:
		val = body
	case fs.Source == "titleOrDraft":
		val = firstNonEmpty(meta[fs.From], draftTitle)
	default:
		val = strings.TrimSpace(meta[fs.From])
	}

	if fs.Transform == "yesno" {
		val = normalizeYesNo(val)
	}

	if fs.Required && strings.TrimSpace(val) == "" {
		return "", fmt.Errorf("publish: %s is required: %w", fs.Label, ErrInvalid)
	}

	if strings.TrimSpace(val) != "" {
		switch fs.Validate {
		case "enum":
			if !inEnum(val, fs.Enum) {
				return "", fmt.Errorf("publish: %s %q is not one of %v: %w", fs.Label, val, fs.Enum, ErrInvalid)
			}
		case "int":
			if !containsDigit(val) {
				return "", fmt.Errorf("publish: %s %q must contain a positive integer: %w", fs.Label, val, ErrInvalid)
			}
		case "url":
			if !strings.HasPrefix(val, "http://") && !strings.HasPrefix(val, "https://") {
				return "", fmt.Errorf("publish: %s %q must be an http(s) URL: %w", fs.Label, val, ErrInvalid)
			}
		}
	}
	return val, nil
}

func inEnum(v string, enum []string) bool {
	for _, e := range enum {
		if v == e {
			return true
		}
	}
	return false
}

// registryTypes lists the known content types, sorted, for error messages.
func registryTypes() string {
	types := make([]string, 0, len(registry))
	for t := range registry {
		types = append(types, t)
	}
	sort.Strings(types)
	return strings.Join(types, "|")
}

// serializeForm renders fields as the "### <label>\n\n<value>" blocks GitHub
// produces for a submitted Issue Form and scripts/publish-issue.ts parses back.
// An empty value becomes "_No response_" (the GitHub empty-field sentinel the
// parser maps to ""), so the output is byte-shaped like a real submission.
func serializeForm(fields []field) string {
	var b strings.Builder
	for i, f := range fields {
		if i > 0 {
			b.WriteString("\n\n")
		}
		v := f.value
		if strings.TrimSpace(v) == "" {
			v = "_No response_"
		}
		fmt.Fprintf(&b, "### %s\n\n%s", f.label, v)
	}
	b.WriteString("\n")
	return b.String()
}

// parseFrontMatter extracts a leading "---\n…\n---" YAML-ish block of scalar
// `key: value` lines (keys lower-cased) and returns it with the remaining body.
// It is intentionally minimal — only the flat scalar keys the issue-form
// contract uses — and never pulls in a YAML dependency. ok is false when there
// is no leading front-matter at all (a legacy draft), in which case meta is nil
// and body is the input unchanged.
func parseFrontMatter(md string) (meta map[string]string, body string, ok bool) {
	s := strings.TrimLeft(md, "\ufeff \t\r\n")
	if !strings.HasPrefix(s, "---") {
		return nil, md, false
	}
	// Require the opening fence to be its own line.
	nl := strings.IndexByte(s, '\n')
	if nl == -1 || strings.TrimSpace(s[3:nl]) != "" {
		return nil, md, false
	}
	rest := s[nl+1:]
	end := findClosingFence(rest)
	if end.start < 0 {
		return nil, md, false // unterminated → treat as no front-matter
	}
	block := rest[:end.start]
	body = rest[end.after:]

	meta = map[string]string{}
	for _, line := range strings.Split(block, "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		i := strings.IndexByte(line, ':')
		if i <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:i]))
		val := strings.TrimSpace(line[i+1:])
		val = strings.Trim(val, `"'`) // tolerate quoted scalars
		meta[key] = val
	}
	return meta, body, true
}

// fencePos locates a closing "---" line: start is its offset in the slice,
// after is the offset just past its trailing newline (or end of input).
type fencePos struct {
	start int
	after int
}

// findClosingFence returns the first line that is exactly "---" (ignoring
// surrounding whitespace). start < 0 when none exists.
func findClosingFence(s string) fencePos {
	off := 0
	for off <= len(s) {
		nl := strings.IndexByte(s[off:], '\n')
		var line string
		var lineEnd int
		if nl == -1 {
			line = s[off:]
			lineEnd = len(s)
		} else {
			line = s[off : off+nl]
			lineEnd = off + nl + 1
		}
		if strings.TrimSpace(strings.TrimRight(line, "\r")) == "---" {
			return fencePos{start: off, after: lineEnd}
		}
		if nl == -1 {
			break
		}
		off = off + nl + 1
	}
	return fencePos{start: -1, after: -1}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// normalizeYesNo mirrors the website's `featured` handling: anything but a
// case-insensitive "yes" is "no".
func normalizeYesNo(v string) string {
	if strings.EqualFold(strings.TrimSpace(v), "yes") {
		return "yes"
	}
	return "no"
}

func containsDigit(s string) bool {
	for _, r := range s {
		if r >= '0' && r <= '9' {
			return true
		}
	}
	return false
}
