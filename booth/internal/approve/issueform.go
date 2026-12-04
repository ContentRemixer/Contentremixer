package approve

import (
	"fmt"
	"strings"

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
//	contentType: article          # or: news
//	title: Tracing with OpenTelemetry   # optional; defaults to the draft Title
//	category: OpenTelemetry        # article only; one of the site categories
//	youtubeId: dQw4w9WgXcQ         # article only, optional
//	tags: tracing, metrics         # optional, comma-separated
//	publishDate: 2026-12-04        # optional, YYYY-MM-DD
//	description: One paragraph for the card and OG preview.
//	featured: yes                  # article only, optional (yes/no)
//	newsStream: OTel News          # news only: CloudNative News | OTel News
//	issueNumber: 42                # news only
//	sourceUrl: https://…           # news only (canonical source)
//	---
//	<markdown body — the article/news content>
//
// A draft WITHOUT `publishMode: issue-form` (no front-matter, or ordinary Astro
// front-matter) is published the legacy way: a direct file PR. So the adapter
// is fully backward compatible and self-describing — the destination repo is
// chosen by the DevRelPersona DeliveryRoute (ISI-8059), the *mechanism* and
// form fields by the draft itself.

// Website Issue Form field labels — the exact `### <label>` keys
// scripts/publish-issue.ts parses. Kept verbatim from
// isItObservable/isitobservable-website/.github/ISSUE_TEMPLATE/{article,news}.yml.
const (
	fTitle       = "Title"
	fCategory    = "Category"
	fYouTube     = "YouTube video ID"
	fTags        = "Tags"
	fPublishDate = "Publish date"
	fShortDesc   = "Short description"
	fArticleBody = "Body / source notes"
	fFeatured    = "Featured on home?"

	fNewsStream = "News stream"
	fIssueNum   = "Issue number"
	fSourceURL  = "Canonical source URL"
	fNewsBody   = "Body"
)

// publishIssueLabel fires the destination repo's publish-content.yml Action.
// contentTypeLabel selects the form the parser dispatches to. We deliberately
// do NOT set the `recycle:*` labels the same forms also carry — those drive the
// OTHER (homelab operator) engine, and only one engine may draft a given issue.
const publishIssueLabel = "publish"

// validCategories mirrors the Category dropdown in article.yml (kept in sync
// with the website's src/content/taxonomy.ts by its validate-templates.yml).
// scripts/publish-issue.ts maps these labels to collection ids, so a value
// outside this set makes the website build fail — we reject it here first.
var validCategories = map[string]bool{
	"Kubernetes":       true,
	"OpenTelemetry":    true,
	"CloudNative News": true,
	"OTel News":        true,
	"Security":         true,
}

// validNewsStreams mirrors the News stream dropdown in news.yml; the value
// selects the collection (cloudnative-news / otel-news).
var validNewsStreams = map[string]bool{
	"CloudNative News": true,
	"OTel News":        true,
}

// issueFormPublish is a ready-to-file website publish issue.
type issueFormPublish struct {
	Title    string   // issue title (cosmetic; the parser reads the Title field, not this)
	Body     string   // the "### <label>\n\n<value>" issue-form serialization
	Labels   []string // publish + content:<type>
	TypeHint string   // "article" | "news", for logging/results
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
// type, missing required field, bad category/stream) so the HTTP layer maps it
// to 400 BEFORE any GitHub call — the same failures the website parser would
// raise, caught one hop earlier.
func buildIssueForm(c appcontent.Content) (*issueFormPublish, error) {
	meta, body, ok := parseFrontMatter(c.BodyMD)
	if !ok || !strings.EqualFold(meta["publishmode"], "issue-form") {
		return nil, nil // legacy direct-PR draft
	}

	title := firstNonEmpty(meta["title"], c.Title)
	if title == "" {
		return nil, fmt.Errorf("publish: issue-form draft has no title: %w", ErrInvalid)
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return nil, fmt.Errorf("publish: issue-form draft has an empty body: %w", ErrInvalid)
	}

	switch strings.ToLower(strings.TrimSpace(meta["contenttype"])) {
	case "article":
		return buildArticleForm(title, body, meta)
	case "news":
		return buildNewsForm(title, body, meta)
	case "":
		return nil, fmt.Errorf("publish: issue-form draft missing contentType (article|news): %w", ErrInvalid)
	default:
		return nil, fmt.Errorf("publish: issue-form draft has unknown contentType %q: %w", meta["contenttype"], ErrInvalid)
	}
}

func buildArticleForm(title, body string, meta map[string]string) (*issueFormPublish, error) {
	category := strings.TrimSpace(meta["category"])
	if !validCategories[category] {
		return nil, fmt.Errorf("publish: article category %q is not one of the site categories: %w", category, ErrInvalid)
	}
	desc := strings.TrimSpace(meta["description"])
	if desc == "" {
		return nil, fmt.Errorf("publish: article needs a description (Short description): %w", ErrInvalid)
	}
	fields := []field{
		{fTitle, title},
		{fCategory, category},
		{fYouTube, strings.TrimSpace(meta["youtubeid"])},
		{fTags, strings.TrimSpace(meta["tags"])},
		{fPublishDate, strings.TrimSpace(meta["publishdate"])},
		{fShortDesc, desc},
		{fArticleBody, body},
		{fFeatured, normalizeYesNo(meta["featured"])},
	}
	return &issueFormPublish{
		Title:    "[Article] " + title,
		Body:     serializeForm(fields),
		Labels:   []string{publishIssueLabel, "content:article"},
		TypeHint: "article",
	}, nil
}

func buildNewsForm(title, body string, meta map[string]string) (*issueFormPublish, error) {
	stream := strings.TrimSpace(meta["newsstream"])
	if !validNewsStreams[stream] {
		return nil, fmt.Errorf("publish: news stream %q must be CloudNative News or OTel News: %w", stream, ErrInvalid)
	}
	issueNum := strings.TrimSpace(meta["issuenumber"])
	if !containsDigit(issueNum) {
		return nil, fmt.Errorf("publish: news issueNumber %q must contain a positive integer: %w", issueNum, ErrInvalid)
	}
	sourceURL := strings.TrimSpace(meta["sourceurl"])
	if !strings.HasPrefix(sourceURL, "http://") && !strings.HasPrefix(sourceURL, "https://") {
		return nil, fmt.Errorf("publish: news sourceUrl %q must be an http(s) URL: %w", sourceURL, ErrInvalid)
	}
	desc := strings.TrimSpace(meta["description"])
	if desc == "" {
		return nil, fmt.Errorf("publish: news needs a description (Short description): %w", ErrInvalid)
	}
	fields := []field{
		{fNewsStream, stream},
		{fIssueNum, issueNum},
		{fPublishDate, strings.TrimSpace(meta["publishdate"])},
		{fSourceURL, sourceURL},
		{fTitle, title},
		{fShortDesc, desc},
		{fNewsBody, body},
	}
	return &issueFormPublish{
		Title:    "[News] " + title,
		Body:     serializeForm(fields),
		Labels:   []string{publishIssueLabel, "content:news"},
		TypeHint: "news",
	}, nil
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
