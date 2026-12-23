# ISI-8445 — MemKeys integration contract for contentremixer (WS B0)

- **Epic:** ISI-8444 (MemKeys agent-memory in contentremixer, Option B)
- **Plan:** ISI-8439 §3
- **Author:** Architect (Winston)
- **Date:** 2026-12-19 (**rev 3**, 2026-12-23 ISI-8466 — `entity.labels` live, `entity.project` wing stopgap retired)

> **CORRECTION (board, 2026-12-19).** MemKeys is **not MemPalace**. MemKeys is our own
> open-source project — `https://github.com/MemKeys/memkeys` — a mature **attribute-based memory
> server** in Rust that **already exposes a networked HTTP API and MCP, backed by a shared
> Postgres+pgvector bitemporal store**, with a Helm chart, a k8s operator, and **an existing
> k8squad-test deploy**. Rev 1 of this doc assumed MemKeys==MemPalace (MCP-only, file-backed,
> "must build an API"). That premise was wrong and is discarded. B0 is therefore **not** a
> build-an-API task — it is "connect contentremixer cluster workloads to the deployed MemKeys
> instance." This doc records the real contract and the (small) remaining wiring.

---

## 1. Ground truth (verified 2026-12-19)

MemKeys is **deployed and live on k8squad-test** (ISI-6327 dogfood), the same cluster contentremixer
runs on:

- Namespace `memkeys`; exposed via a dedicated kgateway `memkeys-gw` at MetalLB VIP **`10.0.0.220`**;
  in-cluster service also reachable at `memkeys.memkeys.svc`.
- **Probed from the agent runtime:** `GET http://10.0.0.220/healthz` → **200**;
  `GET http://10.0.0.220/memory/facts?entity.project=contentremixer` → **401**
  `{"code":"unauthenticated","detail":"malformed token"}`. The networked memory API is up and
  token-gated exactly as documented.
- Chart install (pinned): `helm upgrade --install memkeys oci://ghcr.io/memkeys/charts/memkeys
  --version 0.3.0 -n memkeys -f deploy/k8squad-test/values.yaml`; image
  `ghcr.io/memkeys/memkeys-server:sha-ce85160`.
- Store: bundled `pgvector/pgvector:pg18` StatefulSet `memkeys-postgres` (ISI-6327).
- Semantic tier **on** (`MEMKEYS_SEMANTIC=1`); Ph1 uses the built-in deterministic HashEmbedder —
  Ph2 should point `MEMKEYS_EMBED_URL` at a real embedding model (cluster already runs litellm/
  agentgateway with `bge-m3`/`nomic`) for recall quality.

What this means for the epic: **B0's "expose a networked interface / service auth / shared durable
store" is satisfied by the deployed server.** No new API needs to be built in the MemKeys repo for
v1. (Repo write access is also a non-issue — the contentremixer PAT already has admin/push on
`MemKeys/memkeys`.)

## 2. Board decisions (ISI-8439 interaction `eb8eb122`, answered)

1. **We-build in the MemKeys repo** — satisfied: it *is* our repo and already runs; no build needed for v1.
2. **Single tenant**, scoped by `entity.labels.wing`. MemKeys tenant floor = the JWT `company_id`
   claim → one contentremixer tenant.
   - **✅ LIVE (updated 2026-12-23, ISI-8466).** The `(c2)` generic `entity.labels{}` strategy
     (board: *"C2 is the right option, handling this with labels is making memkeys generic"*) has
     **shipped on both sides**: MemKeys server **ISI-8463 (S2)** — the authoritative server-side
     source of truth — and the contentremixer Go client **ISI-8465 (S4)**. Wing scoping is now an
     `entity.labels.wing` keyed dimension. The `entity.project=contentremixer/<wing>` stopgap
     (option a) is **retired** — new facts carry `entity.project=contentremixer` (unqualified) plus
     `entity.labels.wing=<wing>`, and keyed reads scope on the label.
   - **History (F1, ISI-8450/ISI-8452):** the original canonical keyset was **fixed** (`project |
     issue | pr | agent | run | thread | service | counterpart_agent`) with **no `devrel`/`wing`
     entity key**. v1 shipped option (a) — fold wing into the `entity.project` value namespace
     (`contentremixer/<wing>`) — as a zero-server-change stopgap while (c2) was built. Rejected
     alternatives: (b) search `category` (search-scope-only, does not scope keyed reads) and
     (c1) one bespoke `wing`/`devrel` key per domain (a migration each time).
   - **Delivered shape (c2):** a generic client-assertable `entity.labels{}` map promoted onto the
     MemKeys keyed filter surface (one open-ended migration — JSONB + `btree_gin` on
     `entity_labels`, ISI-8460). New usage domains (wing/devrel, marketing, other product lines)
     need **no further schema change** — they assert their own `entity.labels.<k>` keys. The B1/B4
     client `Entity`/`Keys`/`Query` surface was widened for `entity.labels` in S4 (ISI-8465).
   - **Board steer (local-board, 2026-12-19): generality beyond the software-factory shape.** The
     board asked whether MemKeys handles metadata for usage sets *other than* a software factory,
     and if not, to consider MemKeys changes compatible with varied usage. Assessment against the
     canonical docs:
     - *Tenant isolation already generalizes* — the tenant floor is the JWT `company_id`
       (`architecture.md` §tenancy); any product/org is a distinct tenant for free.
     - *Arbitrary metadata content already works* — `fact.body` accepts free text or structured
       payload, and `attachments`/`subject`/`category[]` facets ride along.
     - *But the keyed scoping vocabulary is hard-coded to a factory ontology* —
       `project|issue|pr|agent|run|thread|service|counterpart_agent`, each with its own partial DB
       index (migration `0001_factstore`). A non-factory domain (devrel wing, marketing, a product
       line) has **no native keyed dimension** and must overload `entity.project` (option a) or
       wait for a schema migration. `category[]` is LLM-*derived* and search-scope-only, so it does
       not give client-asserted keyed scoping.
     - **Refined recommendation (delivered):** (a) served as the **v1 stopgap** (zero server change,
       unblocked B2), and **(c) was elevated to the strategic direction** per the board's reusability
       goal. Delivered (c) shape = **(c2) a generic client-assertable `entity.labels{}` map**
       promoted onto the keyed filter surface (one open-ended migration), rather than **(c1)**
       bolting on one bespoke `wing`/`devrel` key per domain. (c2) makes MemKeys reusable across
       usage sets without a schema change per domain. **Shipped: server ISI-8463 (S2), client
       ISI-8465 (S4); the (a) stopgap is retired (ISI-8466).**
3. **Store full content bodies** — `fact.body` accepts free text or structured payload (retention/
   redaction caveat handled downstream in B2/B6).
4. **Booth history panel in v1** — served by `GET /memory/facts` (keyed read) + the read-only
   Inspector SPA the server already bundles at `/`.

## 3. The contract (authoritative = MemKeys `docs/retrieval-contract.md`)

Four operations over two transports. Cluster workloads use **HTTP**. Canonical reference:
`MemKeys/memkeys:docs/retrieval-contract.md` (+ `docs/architecture.md` for the envelope); the
`entity.labels.<k>` keyed-scope surface is defined server-side in the MemKeys retrieval-contract
update from **ISI-8463 (S2)** — the authoritative source of truth for label semantics. B1 is
written against that doc; the shapes below are the summary B1 needs.

HTTP memory listener on port **3000** (behind the gateway VIP). All calls:
`Authorization: Bearer <HS256 JWT>` (see §4). Errors share one taxonomy
(`unauthenticated` / `forbidden` / `not_found` / `invalid` / `feature_disabled` / …) with
`{code, retriable, detail}` — identical over HTTP and MCP.

| Op | HTTP | Notes |
|----|------|-------|
| **Store** | `POST /memory/facts` + fact envelope | → `{fact_id, keyed, entity_keys_resolved, duplicate}`. Idempotent on repeat. Generic scope keys ride in a **nested `entity.labels{}` object** (JSON `"labels"`). |
| **Fetch** | `GET /memory/facts?entity.<k>=…&entity.labels.<k>=…&type=…&as_of=…&valid=current\|all&limit=…` | ≥1 `entity.*` key (incl. `entity.labels.<k>`), ANDed. `valid=current` collapses supersession; `as_of` = point-in-time replay. Also returns additive `applicable_linters`. |
| **Search** | `POST /memory/search` `{query, scope{entity.*,entity.labels.<k>,fact.type,category}, k, tiers, as_of}` | semantic, bounded to tenant floor; `501 feature_disabled` if semantic off. |
| **Traverse** | `POST /memory/graph/traverse` `{start{kind,id}, edges?, direction?, depth?, hydrate?}` | `start.id` is the composite node id `<tenant>\|<dotted-kind>\|<value>`. A label origin uses `kind="labels.<k>"` (**not** `entity.labels.<k>`; MemKeys ADR-0005 / ISI-8467 `NodeKind::Label` ⇒ wire `labels.<k>`) resolving to `<tenant>\|labels.<k>\|<value>`. |

**Authoritative `entity.labels.<k>` wire forms** (server = ISI-8463 S2; client = ISI-8465 S4):
Store → nested `"entity":{"labels":{"<k>":"<v>"}}`; Fetch → query param `entity.labels.<k>=<v>`;
Search → `scope.entity.labels.<k>`; Traverse → `start.kind="labels.<k>"`.

**Fact envelope (store):** producer sends a *raw* envelope; the server does the modeling (keys,
temporal validity, supersession, embeddings). Required = `source.kind`
(`gateway_flush`/`run_settle`/`a2a_exchange`/`telemetry_learning`), `source.emitted_at`, the one
per-source anchor key, and `fact.body`. `provenance` MUST be absent (server-stamped from the verified
principal). `fact.subject` required when `fact.supersedes` is set. See architecture doc for the
per-source required/allowed/server-enriched matrix.

For contentremixer, the mapping (live):
`entity.project=contentremixer` (unqualified — the `contentremixer/<wing>` stopgap is retired),
`entity.labels.wing=<wing>`, `entity.issue=<ISI-…>`, plus `entity.run`/`entity.pr` where known;
`source.kind=run_settle` for work-done facts; `fact.type=outcome|context`. Wing scoping on reads is
a keyed `entity.labels.wing` filter (Fetch/Search), not an `entity.project` value suffix.

## 4. Service auth for cluster workloads

MemKeys auth = **HS256 bearer JWT**, verified per request; tenant floor derived server-side from
claims (`agent-mcp-transport.md`, `configuration.md`):

| JWT claim | Becomes |
|---|---|
| `company_id` | tenant floor (all four ops scoped to it; never a request arg) |
| `sub` | `entity.agent` + provenance principal |
| `exp` | expiry, re-checked every call |

The signing secret is `MEMKEYS_RUN_TOKEN_SECRET`, held in k8s secret **`memkeys-run-token`**
(namespace `memkeys`). A contentremixer workload mints its own token (`openssl` HMAC, ~15 lines —
see `agent-mcp-transport.md`) with `company_id=<contentremixer tenant>`, `sub=<workload id>`,
short `exp`, and sends `Authorization: Bearer <token>`.

**This is the one genuinely-new B0 artifact and the remaining dependency:** contentremixer workloads
need **access to the same `MEMKEYS_RUN_TOKEN_SECRET`** to mint accepted tokens, plus **network
reachability** to the memory listener. Both are operational/DevOps:

1. **Issuer-secret access** — mirror `MEMKEYS_RUN_TOKEN_SECRET` into the contentremixer namespace
   (or a shared secret both consume). Rotating it rotates both sides.
2. **Egress/NetworkPolicy** — allow contentremixer namespace → `memkeys.memkeys.svc:3000`
   (or the `10.0.0.220` VIP). Fits epic WS **B5** (deploy egress/NetworkPolicy).

Least privilege: booth's token should be read-only-by-convention (fetch/traverse/search); operator
and media actors read-write. (v1 enforces tenant floor; finer per-SA roles are a MemKeys follow-up
if needed.)

## 5. B1 (Go client) — buildable now

The contract is fixed and the server is live, so B1 can be written and reviewed immediately;
only integration tests need the issuer secret (§4).

- Package `memkeys` in the contentremixer repo, `Client` over `net/http`; constructor takes base
  URL (`http://memkeys.memkeys.svc:3000` in-cluster) + a token source.
- One method per op mirroring §3: `Store(ctx, Envelope)`, `Fetch(ctx, Keys)`, `Search(ctx, Query)`,
  `Traverse(ctx, Start)`.
- Token source: mint HS256 JWT from `MEMKEYS_RUN_TOKEN_SECRET` per process/run, short TTL.
- **All calls best-effort:** short timeout (~2s), honor `retriable`, log-and-continue on error —
  a MemKeys outage MUST NOT fail a content run (memory is augmentation, never the critical path).
- Hand-written structs (small surface, no codegen).

## 6. Remaining B0 work and owners

| Item | Status | Owner |
|---|---|---|
| Networked API + shared bitemporal store | **DONE — exists, deployed, live-verified** | MemKeys (ours) |
| Contract documented for B1 | **DONE** (this doc + `retrieval-contract.md`) | Architect |
| HS256 service-token convention | **DONE** (defined §4) | Architect |
| Issuer-secret access to contentremixer workloads | **TODO** — mirror `memkeys-run-token` | DevOps (WS B5) |
| Egress/NetworkPolicy contentremixer→MemKeys:3000 | **TODO** | DevOps (WS B5) |
| Ph2: real embedder for recall quality | optional, later | DevOps/Architect |
| B1 Go client | ready to start | B1 child |

B0's design intent (networked endpoint + service-auth model + contract) is complete. The two TODO
rows are operational wiring that belongs to the deploy workstream (B5) and gate *integration*, not
the B1 client build.
