---
title: "ISI-8190 WS2 — Source onboarding + delivery routes (isItObservable publishing)"
issue: ISI-8190
parent: ISI-8178
status: decision-B-confirmed (2026-12-04); aligned to WS1 (ISI-8189, PR #193); decision-C open
author: Winston (Architect)
date: 2026-12-04
depends_on: [ISI-8188 (WS0 field contract), ISI-8059, ISI-8066, ISI-7887]
consumed_by: [ISI-8189 (WS1 Option-B adapter), ISI-8191 (WS3 teleprompter→blog), ISI-8192 (WS4 weekly routine)]
---

# WS2 — Source onboarding + delivery routes

Parent [ISI-8178](/ISI/issues/ISI-8178) §7; builds on the WS0 field contract
([ISI-8188](/ISI/issues/ISI-8188) → *Field Contract (blog + news + newsletter)*).
This document is the authoritative routing + source-onboarding design that WS1's
publish adapter and the WS3/WS4 content routines consume.

## 0. TL;DR

- The destination for **all** GitHub-repo streams is the single public repo
  `isItObservable/isitobservable-website`, written via the **Option B issue-form**
  bridge (booth creates a labeled issue → the website generates the file + PR).
- Because the website owns file path, branch and base, the existing `DeliveryRoute`
  model collapses under Option B: only **`DestinationRepo`** carries meaning;
  `PathTemplate` / `BranchPrefix` / `BaseBranch` are **inert** and must be left empty.
- The two routing knobs Option B actually needs — **content-type label** and
  **category** — are **per-item**, not per-source-repo, so they do **not** go on
  `DeliveryRoute`. Both are declared on the draft's front-matter (`contentType`,
  `category`) consumed by WS1's adapter; category varies per blog episode (fixed
  per news stream). This keeps the CRD unchanged (no schema churn for WS2).
- **Decision B** is adopted as **route 1 (ContentRemixer-as-generator)** per the
  WS0 recommendation and the ISI-8178 plan — the news repos are *not* onboarded as
  webhook sources; the weekly routine (WS4) generates and publishes via the news
  issue-form. This sidesteps the `henrikrexed/Cloud-Native-News` + `Otel-News`
  404/credential gap.
- **Decision C** (teleprompter/episode source location) is the one remaining open
  input: it fixes the blog stream's `sourceRepo`. News streams are fully specified
  now; the blog source is specified except for that key.

## 1. Why the original DeliveryRoute framing no longer fits 1:1

WS2's task and the ISI-8190 acceptance were written against the ISI-8059/8066
cross-repo-PR publisher, where the route stamps `TargetRepo`/`TargetPath`/
`BranchPrefix`/`BaseBranch` onto the `ContentDraft` and booth's `GitHubPublisher`
commits the file + opens the PR directly. WS0 established the website does **not**
accept that path; it accepts an **issue-form** (`publish-content.yml` →
`scripts/publish-issue.ts`). Under Option B:

| `DeliveryRoute` field | Option-B meaning | Verdict |
|---|---|---|
| `SourceRepo` | match key (source → this route) | **used** (match key only) |
| `DestinationRepo` | which repo booth opens the issue on | **used** — `isItObservable/isitobservable-website` |
| `PathTemplate` | — website computes `src/content/<collection>/<slug>.md` | **inert** — leave empty |
| `BranchPrefix` | — website uses `content/issue-<N>-<slug>` | **inert** — leave empty |
| `BaseBranch` | — website PR is always base `main` | **inert** — leave empty |

**Reconciliation of the ISI-8190 acceptance** ("recycle/deposit stamps the right
`TargetRepo`/`TargetPath`"): under Option B the **`TargetRepo` is still stamped and
still meaningful** — it is the repo booth targets the *issue* at. **`TargetPath` is
not used** by this stream (the website derives the file path from the form/labels),
so the deposit may leave it empty and the adapter must not depend on it. The
"correct category mapping" half of the acceptance is satisfied by §3 below, carried
per-item rather than per-route.

### Architecture decision: do **not** extend `DeliveryRoute`

Content-type and category are the live routing knobs, but neither is a stable
property of a *source repo*:

- **content-type** (`content:article` vs `content:news`) is declared **per-item on
  the draft** via a `contentType:` front-matter key, read by WS1's adapter
  (`booth/internal/approve/issueform.go`, ISI-8189). No route field needed.
  *(Supersedes an earlier guess that it derives from `Origin.Format`; WS1 as-built
  reads an explicit `contentType` front-matter value — see §5.)*
- **category** (`k8s|otel|cloudnative|otelnews|security`) is **fixed per news
  stream** but **varies per blog episode** (an episode may be Kubernetes, OTel, or
  Security). A per-source-repo constant cannot express the blog case, so category
  must be a **per-item** value: the news generator (WS4) stamps it per stream; the
  blog writer/recycle origin stamps it per episode. WS1's adapter reads it off the
  draft.

Putting either on `DeliveryRoute` would be a CRD change that is wrong for the blog
case and redundant for news. The route stays a pure source→destination marker.
This is the lazy-correct call: **zero CRD churn for WS2.**

## 2. Source onboarding (decision B = route 1, adopted)

WS0 confirmed `henrikrexed/Cloud-Native-News` + `Otel-News` are 404 / outside the
booth PAT's resource scope, so their emit format is unverifiable and a webhook
onboarding would be blocked on a credential/format gap. Two routes were offered
(WS0 §5); **route 1 is adopted**:

> **ContentRemixer is the news generator.** The weekly routine (WS4,
> [ISI-8192](/ISI/issues/ISI-8192)) produces each week's CloudNative-News and
> OTel-News issue and publishes it straight through the **news issue-form**
> (§3b of the WS0 contract). No website-side `ingest-news.ts` config, no private
> repo access, no new GitHub credential.

Consequences for onboarding:

- **News streams are NOT onboarded as ContentRemixer webhook sources** (no
  `GitHubSource`/webhook registration via ISI-7887). There is no inbound repo to
  receive webhooks from; the content originates inside ContentRemixer. The two
  streams are identified by **synthetic source keys** (below) so the pipeline's
  per-source accounting (dedup by `(repo, issue, format)`, ISI-8124; metrics) and
  any future route lookup still have a stable identity.
- **Teleprompter/episode → blog IS a real source**, but **where** the teleprompter
  scripts live is **decision C (open)**. Its onboarding reuses the ISI-7887 wizard
  once C is settled; until then the blog route's `sourceRepo` is a TODO.

If the board prefers **route 2** (keep the website-side generators), WS2 reopens:
obtain PAT scope + endpoints for the two private repos, confirm their JSON/RSS emit
shape, and set the website repo variables `NEWS_SOURCE_KIND` + `CLOUDNATIVE_NEWS_URL`/
`OTEL_NEWS_URL`. That path is blocked on the credential gap and is **not** adopted
here. (Hence the decision-B confirmation on ISI-8190.)

## 3. The authoritative routing + category map

Every row targets the one destination `isItObservable/isitobservable-website`
(base `main`, Option-B issue). Labels are set **explicitly** on the booth-created
issue (API-created issues do not inherit the form's default labels). **Never set
`recycle:*`** — that triggers the website's other (in-place drafting) engine and
both would react (WS0 §2).

| Stream | `sourceRepo` (match key) | Labels booth sets | Collection (website-derived) | `category` id | Per-item fields |
|---|---|---|---|---|---|
| Weekly **CloudNative News** | `henrikrexed/Cloud-Native-News` (synthetic; generator) | `publish`, `content:news` | `cloudnative-news` | `cloudnative` | `News stream="CloudNative News"`, `Issue number`, `Canonical source URL` (req), `Title`, `Short description`, `Body` |
| Weekly **OTel News** | `henrikrexed/Otel-News` (synthetic; generator) | `publish`, `content:news` | `otel-news` | `otelnews` | `News stream="OTel News"`, `Issue number`, `Canonical source URL` (req), `Title`, `Short description`, `Body` |
| **Episode teleprompter → blog** | **TBD — decision C** | `publish`, `content:article` | `videos` | per-episode: `k8s`\|`otel`\|`cloudnative`\|`otelnews`\|`security` | `Title`, `Category` (label form, see below), `YouTube video ID`, `Tags`, `Publish date`, `Short description`, `Body / source notes`, `Featured on home?` |

Notes:

- **Blog → `videos` collection, not `articles`** (WS0 §3a). The `videos` collection
  has no author field, so the blog path needs none.
- The **Category** dropdown on the article form takes the human **label**
  (`Kubernetes` / `OpenTelemetry` / `CloudNative News` / `OTel News` / `Security`);
  `publish-issue.ts` maps it to the id via `taxonomy.ts`. Booth emits the **label**
  in the issue body; the id column above is what the website stores. Verified live
  against `src/content/taxonomy.ts@main`:
  `k8s=Kubernetes, otel=OpenTelemetry, cloudnative=CloudNative News, otelnews=OTel News, security=Security`.
- The **news form has no Tags field** → `tags: []` always via this path; `type` +
  `category` are omitted on purpose and defaulted per feed by the website's Zod.
- **Category for blog is per-episode** and must be supplied by the draft. Default
  when unknown: fall back to the persona's `primaryContentKind`-adjacent topic or
  leave for human selection on the PR — WS3 ([ISI-8191](/ISI/issues/ISI-8191))
  owns how an episode's category is decided (e.g. from the episode's own tags).

## 4. Proposed DevRelPersona route table (runtime CR, not a deploy file)

Personas are created at runtime by the onboarding wizard / Admin (ISI-7887), not
as static deploy manifests, so this is the **proposed shape** the onboarding/Admin
write for Henrik's persona once WS1's adapter is live and decision C fixes the
teleprompter `sourceRepo`. All three routes resolve to the one website repo;
Option-B-inert fields are intentionally omitted.

```yaml
apiVersion: contentremixer.io/v1alpha1
kind: DevRelPersona
metadata:
  name: henrik-rexed            # owner-scoped; created via onboarding/Admin
  namespace: <persona-namespace>
spec:
  owner:
    subject: henrikrexed        # org owner; booth PAT already has admin+push on the dest
  primaryContentKind: video
  contentKinds: [video, blog]
  deliveryRoutes:
    # Weekly CloudNative News (generator; synthetic source key)
    - sourceRepo: henrikrexed/Cloud-Native-News
      destinationRepo: isItObservable/isitobservable-website
      # pathTemplate / branchPrefix / baseBranch intentionally omitted — inert under Option B
    # Weekly OTel News (generator; synthetic source key)
    - sourceRepo: henrikrexed/Otel-News
      destinationRepo: isItObservable/isitobservable-website
    # Episode teleprompter → blog — sourceRepo pending decision C
    # - sourceRepo: <decision-C>
    #   destinationRepo: isItObservable/isitobservable-website
```

`RouteResolver` (`app/internal/pipeline/persona/routes.go`) then resolves per
`(owner=henrikrexed, persona=henrik-rexed, sourceRepo)` → `isItObservable/
isitobservable-website`, satisfying the ISI-8190 acceptance ("routes resolve per
(owner, persona, sourceRepo) to the website repo"). Unmatched sources still fall
back to same-repo (never fails closed), so adding routes is safe and additive.

## 5. Upstream draft front-matter contract (as-built in WS1, ISI-8189)

WS1 shipped the adapter (`booth/internal/approve/issueform.go`, PR #193) and its
as-built contract **confirms this design**: the destination repo is chosen by the
`DeliveryRoute`, and the publish **mechanism + content-type + category are declared
per-item on the draft** via a leading front-matter block. The adapter is
self-describing — a draft *without* `publishMode: issue-form` is published the
legacy direct-file-PR way, so it is fully backward compatible.

**This is the glue WS2 owns:** the upstream content workstreams
([ISI-8191](/ISI/issues/ISI-8191) teleprompter→blog, [ISI-8192](/ISI/issues/ISI-8192)
weekly news, [ISI-8193](/ISI/issues/ISI-8193) newsletter) must author each draft's
`BodyMD` with exactly these keys so `issueform.go` emits a schema-correct issue:

```yaml
---
publishMode: issue-form        # REQUIRED to select Option B (else legacy file PR)
contentType: article           # article | news  → sets the content:<type> label
title: Tracing with OpenTelemetry   # optional; defaults to the draft Title
# --- article (content:article) only ---
category: OpenTelemetry        # Kubernetes | OpenTelemetry | CloudNative News | OTel News | Security
youtubeId: dQw4w9WgXcQ         # optional, bare id
tags: tracing, metrics         # optional, comma-separated
publishDate: 2026-12-04        # optional, YYYY-MM-DD
description: One paragraph for the card + OG preview.
featured: yes                  # optional, yes/no
# --- news (content:news) only ---
newsStream: OTel News          # CloudNative News | OTel News (selects the collection)
issueNumber: 42
sourceUrl: https://…           # canonical source (required for news)
---
<markdown body — the article/news content>
```

Adapter behaviour (verified in `issueform.go`):

1. **Destination repo** = resolved `DeliveryRoute.DestinationRepo` (ISI-8059); the
   adapter's own doc-comment states the destination repo is chosen by the
   DevRelPersona DeliveryRoute, the mechanism and form fields by the draft itself.
2. Labels `publish` + `content:article`/`content:news` from `contentType`; it
   deliberately does **not** set `recycle:*`.
3. Body serialized as `### <label>\n\n<value>` blocks using the exact WS0 §3a/§3b
   labels (constants `fTitle`, `fCategory`, `fNewsStream`, …).
4. `category` / `newsStream` validated against the live dropdowns (`validCategories`,
   `validNewsStreams`) — an out-of-set value is rejected in booth before it can fail
   the website build.
5. `PathTemplate`/`BranchPrefix`/`BaseBranch` unused (inert), as designed.

So WS2's category map in §3 is enforced at two points: the per-item front-matter the
content workstreams emit, and the adapter's dropdown validation. The route carries
only the destination.

## 6. Open items / dispositions

- **Decision B** — **CONFIRMED by the board 2026-12-04** (`confirmation:ISI-8190:design:v1`
  accepted). Route 1 (ContentRemixer-as-generator) is the adopted path; the news
  repos are not onboarded as webhook sources.
- **Decision C** — teleprompter/episode source location. **The one open input**
  that fixes the blog `sourceRepo` and unblocks its onboarding (and WS3). The board
  accepted the design confirmation but the acceptance channel carried no free text,
  so C is still unanswered → asked via a structured `ask_user_questions` on ISI-8190.
  Owner: board / Henrik.
- **Live CR creation** is a go-live step (WS6, [ISI-8194](/ISI/issues/ISI-8194)) /
  onboarding run — not applied from this repo. WS1 (ISI-8189) is merged/in-review
  (PR #193), so the consumer exists.
