package approve

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
)

// --- Faithful port of the website parser (format-fidelity oracle) ------------
//
// These mirror isItObservable/isitobservable-website scripts/publish-issue.ts
// (parseForm + the buildArticle/buildNews required-field checks) so the test
// asserts Booth emits exactly what the website's own CI will accept. If the
// website form contract changes, this port — and the serializer it guards —
// must change with it. Verified against that repo's main on 2026-12-04.

var reFormSplit = regexp.MustCompile(`(?m)^###[ \t]+`)

// oracleParseForm reproduces scripts/publish-issue.ts parseForm().
func oracleParseForm(body string) map[string]string {
	out := map[string]string{}
	parts := reFormSplit.Split(body, -1)
	for _, part := range parts[1:] {
		nl := strings.IndexByte(part, '\n')
		var label, value string
		if nl == -1 {
			label, value = part, ""
		} else {
			label, value = part[:nl], part[nl+1:]
		}
		label = strings.TrimSpace(label)
		value = strings.TrimSpace(value)
		if value == "_No response_" {
			value = ""
		}
		out[label] = value
	}
	return out
}

// oracleArticleOK / oracleNewsOK apply the website's required-field validation.
func oracleArticleOK(t *testing.T, f map[string]string) {
	t.Helper()
	req := func(k string) {
		if strings.TrimSpace(f[k]) == "" {
			t.Fatalf("website parser would reject: article %q is empty (have %#v)", k, f)
		}
	}
	req("Title")
	req("Category")
	req("Short description")
	req("Body / source notes")
	if !validCategories[f["Category"]] {
		t.Fatalf("website parser would reject: unknown Category %q", f["Category"])
	}
}

func oracleNewsOK(t *testing.T, f map[string]string) {
	t.Helper()
	if s := f["News stream"]; s != "OTel News" && s != "CloudNative News" {
		t.Fatalf("website parser would reject: unknown News stream %q", s)
	}
	if !regexp.MustCompile(`\d`).MatchString(f["Issue number"]) {
		t.Fatalf("website parser would reject: Issue number %q not an int", f["Issue number"])
	}
	for _, k := range []string{"Title", "Canonical source URL", "Short description", "Body"} {
		if strings.TrimSpace(f[k]) == "" {
			t.Fatalf("website parser would reject: news %q is empty", k)
		}
	}
	if u := f["Canonical source URL"]; !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		t.Fatalf("website parser would reject: source URL %q not http(s)", u)
	}
}

// --- Serializer / builder fidelity -------------------------------------------

func TestBuildIssueForm_ArticleRoundTrips(t *testing.T) {
	c := appcontent.Content{
		Title: "fallback title",
		BodyMD: strings.Join([]string{
			"---",
			"publishMode: issue-form",
			"contentType: article",
			"title: Tracing a Go service with OpenTelemetry",
			"category: OpenTelemetry",
			"youtubeId: dQw4w9WgXcQ",
			"tags: tracing, go, otel",
			"publishDate: 2026-12-04",
			"description: A hands-on walkthrough of instrumenting a Go service end to end.",
			"featured: yes",
			"---",
			"",
			"# Intro",
			"",
			"The body markdown that becomes the article.",
		}, "\n"),
	}
	form, err := buildIssueForm(c)
	if err != nil {
		t.Fatalf("buildIssueForm: %v", err)
	}
	if form == nil {
		t.Fatal("expected an issue-form publish, got nil (legacy path)")
	}
	if want := []string{"publish", "content:article"}; strings.Join(form.Labels, ",") != strings.Join(want, ",") {
		t.Fatalf("labels = %v, want %v", form.Labels, want)
	}
	for _, l := range form.Labels {
		if strings.HasPrefix(l, "recycle:") {
			t.Fatalf("must NOT set recycle:* label, got %q", l)
		}
	}
	if !strings.HasPrefix(form.Title, "[Article] ") {
		t.Fatalf("issue title = %q", form.Title)
	}

	f := oracleParseForm(form.Body)
	oracleArticleOK(t, f)
	if f["Title"] != "Tracing a Go service with OpenTelemetry" {
		t.Fatalf("Title field = %q (front-matter title must win over draft Title)", f["Title"])
	}
	if f["Category"] != "OpenTelemetry" {
		t.Fatalf("Category = %q", f["Category"])
	}
	if f["YouTube video ID"] != "dQw4w9WgXcQ" {
		t.Fatalf("YouTube video ID = %q", f["YouTube video ID"])
	}
	if f["Featured on home?"] != "yes" {
		t.Fatalf("Featured = %q", f["Featured on home?"])
	}
	if !strings.Contains(f["Body / source notes"], "becomes the article") {
		t.Fatalf("body not carried: %q", f["Body / source notes"])
	}
	// The YAML front-matter must NOT leak into the issue-form body.
	if strings.Contains(form.Body, "publishMode") || strings.Contains(form.Body, "contentType") {
		t.Fatalf("front-matter leaked into issue body:\n%s", form.Body)
	}
}

func TestBuildIssueForm_NewsRoundTrips(t *testing.T) {
	c := appcontent.Content{
		BodyMD: strings.Join([]string{
			"---",
			"publishMode: issue-form",
			"contentType: news",
			"title: OTel News #42",
			"newsStream: OTel News",
			"issueNumber: 42",
			"sourceUrl: https://example.com/otel-news/42",
			"publishDate: 2026-12-04",
			"description: This week in OpenTelemetry.",
			"---",
			"",
			"- A happened",
			"- B shipped",
		}, "\n"),
	}
	form, err := buildIssueForm(c)
	if err != nil {
		t.Fatalf("buildIssueForm: %v", err)
	}
	if form == nil {
		t.Fatal("expected an issue-form publish, got nil")
	}
	if strings.Join(form.Labels, ",") != "publish,content:news" {
		t.Fatalf("labels = %v", form.Labels)
	}
	f := oracleParseForm(form.Body)
	oracleNewsOK(t, f)
	if f["News stream"] != "OTel News" || f["Issue number"] != "42" {
		t.Fatalf("news fields wrong: %#v", f)
	}
	if !strings.Contains(f["Body"], "B shipped") {
		t.Fatalf("news body not carried: %q", f["Body"])
	}
}

func TestBuildIssueForm_LegacyDraftTakesPRPath(t *testing.T) {
	// No front-matter at all.
	if form, err := buildIssueForm(appcontent.Content{BodyMD: "# Just markdown\n"}); err != nil || form != nil {
		t.Fatalf("plain markdown should be legacy path, got form=%v err=%v", form, err)
	}
	// Front-matter present but not an issue-form directive (e.g. Astro front-matter).
	fm := "---\ntitle: X\ndraft: false\n---\nbody\n"
	if form, err := buildIssueForm(appcontent.Content{BodyMD: fm}); err != nil || form != nil {
		t.Fatalf("non-issue-form front-matter should be legacy path, got form=%v err=%v", form, err)
	}
}

func TestBuildIssueForm_FailsClosed(t *testing.T) {
	base := func(lines ...string) appcontent.Content {
		return appcontent.Content{BodyMD: "---\npublishMode: issue-form\n" + strings.Join(lines, "\n") + "\n---\nbody text\n"}
	}
	cases := map[string]appcontent.Content{
		"missing contentType":  base("title: T"),
		"unknown contentType":  base("contentType: podcast", "title: T"),
		"article no category":  base("contentType: article", "title: T", "description: d"),
		"article bad category": base("contentType: article", "title: T", "category: Nonsense", "description: d"),
		"article no desc":      base("contentType: article", "title: T", "category: Security"),
		"news bad stream":      base("contentType: news", "title: T", "newsStream: Nope", "issueNumber: 1", "sourceUrl: https://x", "description: d"),
		"news no issue num":    base("contentType: news", "title: T", "newsStream: OTel News", "sourceUrl: https://x", "description: d"),
		"news bad url":         base("contentType: news", "title: T", "newsStream: OTel News", "issueNumber: 1", "sourceUrl: ftp://x", "description: d"),
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := buildIssueForm(c)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
		})
	}
}

func TestBuildIssueForm_EmptyBodyFailsClosed(t *testing.T) {
	c := appcontent.Content{BodyMD: "---\npublishMode: issue-form\ncontentType: article\ntitle: T\ncategory: Security\ndescription: d\n---\n   \n"}
	if _, err := buildIssueForm(c); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty body must fail closed, got %v", err)
	}
}

// --- End-to-end through the publish gate -------------------------------------

func issueFormDraft() appcontent.Content {
	return appcontent.Content{
		ID:           "c-if",
		OwnerSubject: "henrik",
		Title:        "ignored",
		Status:       appcontent.ContentInReview,
		TargetRepo:   "isItObservable/isitobservable-website",
		// No TargetPath — the website computes its own path.
		Origin: &appcontent.Origin{Repo: "henrikrexed/Otel-News", Issue: 7},
		BodyMD: strings.Join([]string{
			"---",
			"publishMode: issue-form",
			"contentType: article",
			"title: Instrumenting with OpenTelemetry",
			"category: OpenTelemetry",
			"description: A short description.",
			"---",
			"Body content.",
		}, "\n"),
	}
}

func TestPublishDraft_IssueFormPath(t *testing.T) {
	drafts := &fakeDrafts{draft: issueFormDraft()}
	pub := &fakePublisher{}
	pub.createIssue.url = "https://github.com/isItObservable/isitobservable-website/issues/99"
	aud := &capAudit{}
	g := NewDraftGate(drafts, pub, aud)

	out, err := g.PublishDraft(context.Background(), sess(), "c-if")
	if err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	if pub.pubCalls != 0 {
		t.Fatalf("direct-PR Publish must NOT run for an issue-form draft (got %d)", pub.pubCalls)
	}
	if pub.createIssue.calls != 1 {
		t.Fatalf("want 1 CreateIssue call, got %d", pub.createIssue.calls)
	}
	if pub.createIssue.repo != "isItObservable/isitobservable-website" {
		t.Fatalf("issue repo = %q", pub.createIssue.repo)
	}
	if strings.Join(pub.createIssue.labels, ",") != "publish,content:article" {
		t.Fatalf("labels = %v", pub.createIssue.labels)
	}
	if out.PRURL != pub.createIssue.url {
		t.Fatalf("result url = %q", out.PRURL)
	}
	// Back-fill records the published status + the issue URL as the tracking link.
	if drafts.backfill == nil || drafts.backfill.Status == nil || *drafts.backfill.Status != appcontent.ContentPublished {
		t.Fatalf("expected published back-fill, got %+v", drafts.backfill)
	}
	if drafts.backfill.PRURL == nil || *drafts.backfill.PRURL != pub.createIssue.url {
		t.Fatalf("expected issue URL back-fill")
	}
	// Origin comment lands on the recycle source issue, not the website repo.
	if pub.commentCall.calls != 1 || pub.commentCall.repo != "henrikrexed/Otel-News" || pub.commentCall.issue != 7 {
		t.Fatalf("origin comment wrong: %+v", pub.commentCall)
	}
	if aud.last.Decision != "allow" || aud.last.Verb != verbPublish {
		t.Fatalf("audit: %+v", aud.last)
	}
}

func TestPublishDraft_IssueFormScrubGateBlocks(t *testing.T) {
	d := issueFormDraft()
	d.ScrubFindings = []appcontent.ScrubFinding{{Rule: "aws-key", Severity: appcontent.SeverityBlock}}
	drafts := &fakeDrafts{draft: d}
	pub := &fakePublisher{}
	g := NewDraftGate(drafts, pub, &capAudit{})

	_, err := g.PublishDraft(context.Background(), sess(), "c-if")
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("want ErrBlocked, got %v", err)
	}
	if pub.createIssue.calls != 0 {
		t.Fatalf("scrub gate must block before CreateIssue, got %d calls", pub.createIssue.calls)
	}
}

func TestPublishDraft_IssueFormMalformedIs400(t *testing.T) {
	d := issueFormDraft()
	d.BodyMD = "---\npublishMode: issue-form\ncontentType: article\ntitle: T\n---\nbody\n" // no category/description
	drafts := &fakeDrafts{draft: d}
	pub := &fakePublisher{}
	g := NewDraftGate(drafts, pub, &capAudit{})

	_, err := g.PublishDraft(context.Background(), sess(), "c-if")
	if !errors.Is(err, ErrBadRequest) {
		t.Fatalf("want ErrBadRequest, got %v", err)
	}
	if pub.createIssue.calls != 0 {
		t.Fatalf("malformed draft must 400 before any GitHub call, got %d", pub.createIssue.calls)
	}
}
