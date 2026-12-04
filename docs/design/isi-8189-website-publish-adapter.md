# ISI-8189 — Website publish adapter (Option B issue-form)

Parent [ISI-8178](../../). Plan rev 2 §3.1 + §7. **Option B is locked.**
WS0 field contract: [ISI-8188]. Status: implemented in booth (`booth/internal/approve`).

## Problem

On ContentRemixer approval, a draft destined for the isitobservable.com site must be
published **without ContentRemixer owning the final content format**. The website already
has a complete, trusted pipeline:

```
issue (labels: publish + content:<type>)  →  publish-content.yml (on: issues [opened,labeled])
  →  scripts/publish-issue.ts  →  generates src/content/<collection>/<slug>.md  →  opens review PR
  →  human merges  →  deploy.yml  →  live
```

So instead of opening a cross-repo **file PR** directly (the legacy path), Booth files a
**labelled publish issue** whose body is the GitHub Issue-Form serialization the website's
own parser expects. The website generates the Astro front-matter and the PR; format fidelity
is enforced by the website's own CI (`astro check`, `validate-templates.yml` Zod schema), and
can never drift from ContentRemixer.

## Mechanism selection — self-describing drafts

The publish **mechanism** is chosen by the draft, not by per-repo config (we do not hardcode
or env-list destination repos — cf. the rejected `RECYCLE_REPO` hardcode, ISI-8123 T1). A draft
opts into the issue-form path with a leading YAML-ish front-matter block on its `BodyMD`:

```markdown
---
publishMode: issue-form
contentType: article          # or: news
title: Tracing a Go service with OpenTelemetry   # optional; defaults to the draft Title
category: OpenTelemetry        # article only; one of the site categories
youtubeId: dQw4w9WgXcQ         # article only, optional
tags: tracing, go, otel         # optional, comma-separated
publishDate: 2026-12-04        # optional, YYYY-MM-DD (website defaults to today)
description: One paragraph for the card and OG preview.   # required (Short description)
featured: yes                  # article only, optional (yes/no)
newsStream: OTel News          # news only: CloudNative News | OTel News
issueNumber: 42                # news only
sourceUrl: https://…           # news only (Canonical source URL)
---
<markdown body — becomes "Body / source notes" (article) or "Body" (news)>
```

- **No front-matter, or ordinary front-matter without `publishMode: issue-form`** → the legacy
  direct-PR path is unchanged (fully backward compatible).
- `publishMode: issue-form` but a malformed/missing field (unknown `contentType`, bad `category`,
  non-http `sourceUrl`, …) → **fails closed with `ErrInvalid` → HTTP 400 before any GitHub call**.
  These are exactly the failures `scripts/publish-issue.ts` would raise, caught one hop earlier.

Booth emits **form fields keyed by the website's form labels**, not Astro front-matter. The
front-matter block is a Booth-internal "publish intent" and is stripped from the issue body.

## What Booth sends

`POST /repos/<dest>/issues` with:

- **title** `[Article] <title>` / `[News] <title>` (cosmetic — the parser reads the `Title`
  *field*, not the issue title).
- **labels** `["publish", "content:article"]` / `["publish", "content:news"]`.
  We deliberately do **not** set the `recycle:*` labels the same forms also carry — those drive
  the *other* (homelab operator) engine, and only one engine may draft a given issue (design §2/§7).
- **body** the `### <label>\n\n<value>` block serialization (empty optionals rendered as
  `_No response_`, mirroring a real submission). Field labels are copied **verbatim** from the
  website forms and centralised in `booth/internal/approve/issueform.go`.

### Label pre-creation (non-obvious)

GitHub auto-creates an Issue Form's labels **only on an interactive UI submit**. Via the REST API
a non-existent label name is silently dropped — which would leave the `publish` trigger off and the
issue inert. (`publish`, `content:article`, `content:news` were confirmed **absent** as repo labels
on 2026-12-04.) So `CreateIssue` **ensures each label exists first** (idempotent create, 422 =
already-exists = success) before filing the issue.

## DeliveryRoute wiring

The **destination repo** is chosen by the `DevRelPersona` `DeliveryRoute` (ISI-8059), which already
supports a cross-repo destination with no schema change. The required route entry (data config,
created during WS2 source onboarding — [ISI-8190]) is:

```yaml
deliveryRoutes:
  - sourceRepo: henrikrexed/Otel-News            # (or Cloud-Native-News, or the teleprompter source)
    destinationRepo: isItObservable/isitobservable-website
    # pathTemplate/branchPrefix/baseBranch are IGNORED on the issue-form path
    # (the website computes its own collection path and opens its own branch).
```

`Content.TargetRepo` (stamped from the route at deposit) = where the publish issue is filed.
`Content.TargetPath` is **not required** on the issue-form path (the website owns the path); the
publish gate relaxes its path guard accordingly. No new CRD field, no model column, no migration —
mechanism lives in the draft, destination in the existing route.

Credential: Booth's single `BOOTH_GITHUB_TOKEN` (origin PAT = `henrikrexed`, org owner) already has
admin/push on the public `isItObservable/isitobservable-website` (WS0). Migrate to a GitHub App
(ISI-7836) later; non-blocking.

## Publish gate flow (`DraftGate.PublishDraft`)

```
resolve + §6.3 owner gate
 → already published? → idempotent no-op (returns recorded issue URL)
 → state guard (in_review | approved)
 → buildIssueForm(draft)            # parse+validate front-matter; (nil ⇒ legacy PR path)
 → target guard (repo required; path required only for the PR path)
 → scrub gate (UnresolvedFindings)  # BOTH paths — no secret leaks into the publish issue either
 → issue-form:  CreateIssue → back-fill {status: published, prUrl: <issue URL>} → comment origin (soft) → audit
    direct-PR:   Publish (commit + PR) → back-fill → comment origin (soft) → audit
```

The issue URL is recorded in `prUrl` as the draft's tracking link (there is no PR yet — the website
opens it). Idempotency on re-publish is the existing `status == published` early return (filing the
issue itself is not naturally idempotent).

## Newsletter — out of scope here (WS0 divergence)

WS0 found the **newsletter is Buttondown ("The Friday Briefing"), not a website collection/form**.
There is therefore **no website form/generator to extend** for the newsletter, and WS1 scopes none.
Newsletter send is a direct Buttondown API adapter — reshaped onto **WS5 ([ISI-8193])**, not here.
The `news.yml` form this adapter targets produces the website **news collections**
(`cloudnative-news`/`otel-news`), which are blog-side, not the email newsletter.

## Format-fidelity acceptance

The website's own CI (`check.yml` → `astro check`; `validate-templates.yml` → Zod) is the authoritative
gate and runs on the **real PR** the website opens — verified end-to-end in **WS6 ([ISI-8194])**.
Offline, `issueform_test.go` proves Booth's output is parseable and schema-shaped by porting the
website's `parseForm` + `buildArticle`/`buildNews` required-field checks as a test oracle (verified
against that repo's `main` on 2026-12-04) and asserting article + news bodies round-trip through it.

## Files

- `booth/internal/approve/issueform.go` — front-matter parse, field validation, form serialization.
- `booth/internal/approve/publish.go` — `Publisher.CreateIssue` + label pre-creation.
- `booth/internal/approve/publish_store.go` — `DraftGate` issue-form branch (`publishIssueForm`).
- `booth/internal/approve/issueform_test.go` — fidelity oracle + fail-closed + end-to-end tests.
