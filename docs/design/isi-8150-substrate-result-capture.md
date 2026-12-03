---
issue: ISI-8150
parent: ISI-8131
rollout_blocker_for: ISI-8148
author: Story Writer
status: plan-in-review
date: 2026-12-03
spec: docs/design/isi-8125-review-request-fulfillment.md
contract: docs/substrate/control-plane-contract.md
---

# ISI-8150 — Substrate actor result-reporting + media-actor graphic emission: epic & story breakdown

Rollout prerequisite surfaced by ISI-8148 (deploy of the ISI-8131 P2 design-kind
fulfillment path). Flipping `--substrate-endpoint` + `--media-actor-image` on the
operator is **not sufficient** today: the end-to-end asset-capture path is
unimplemented, so flipping the flags drives design rows from safely-**parked** to
**failed**. This document pins the architecture that closes the two gaps and
decomposes it into implementation-ready stories for the Developer agent.

## Shared context (read before any story)

Grounding facts, verified against `main` @ `5b2c987` (branch
`feat/isi-8131-media-fulfillment`):

- **Consumer routing** (`app/internal/fulfill/consumer.go:139`): `fulfillerFor`
  routes `KindDesign` → `MediaFulfiller`; `nil` MediaFulfiller ⇒ **park** (no
  dispatch). `mediaWired()` is `MediaFulfiller != nil`; the parked gauge
  (`pollOnce`, line 190) counts design rows **only while unwired**. Once wired,
  design rows are actively fulfilled and `fulfillment.parked{kind=design}` → 0.
- **MediaFulfiller.Fulfill** (`app/internal/dispatch/media_fulfiller.go:76`)
  spawns a `template=media, skill=graphic` actor via `awaitActor`, reads
  `res.AssetURL`, and **fails closed with `ErrNoAsset`** when the terminal asset
  URL is blank → consumer requeues → capped → `failed`.
- **The capture gap.** `awaitActor` (`app/internal/dispatch/substrate.go:124`)
  returns `st.Result` on `succeeded`. `handleStatus`
  (`app/internal/substrate/server.go:91`) sets `a.Result = res` only from
  `runtime.Observe`. `K8sRuntime.Observe` (`runtime.go:135`) returns the
  **already-stored** `a.Result` (nil for real Jobs) on Job success — nothing
  writes a Result from Job output. Server routes (`server.go:35`) have **no
  actor→control-plane result endpoint**. `Result{AssetURL,PRURL}`
  (`contract.go:93`) is set only by `fakeRuntime` in tests. ⇒ every real design
  fulfillment returns `ErrNoAsset`. Same root cause blocks the recycle media flip
  (`SubstrateStrategy`, `prUrl`).
- **The skill gap.** The published `ghcr.io/contentremixer/media-actor` image
  (`tools/media-actor/Dockerfile.media`, context `tools/`) bakes **only**
  `demo-recorder` (ISI-7388) + `video-designer` (ISI-7396). There is **no
  `graphic` skill** and no code that emits an `assetUrl` or calls the control
  plane.
- **Actor env today** (`runtime.go:67`): actors receive `ACTOR_ID`,
  `ACTOR_TEMPLATE`, `ACTOR_SKILL`, `WORKORDER_*` (incl. `WORKORDER_NOTES` =
  brief + anchor), `MEMORY_*`, and an optional `GITHUB_TOKEN` SecretRef. There is
  **no callback URL and no callback credential** injected.
- **Store** (`app/internal/substrate/store.go:17`): `Create/Get/Update/Delete/Ping`
  over `Actor`. Postgres = `pgstore.go` (production), `MemStore` = tests. No blob
  storage today.

## Architecture decisions (the three the issue asks us to decide)

### AD-1 — Result capture: actor-initiated callback (`POST /v1/actors/{id}/result`)

The actor reports its own terminal Result to the control plane as its last step
before exit-0. This matches the ADR-4 layering (the actor advances its own
`working → done`; the control plane owns only spawn/suspend) and the issue's
recommended action. Rejected alternative: the control plane scraping Job output
(terminationMessage / ConfigMap) — k8s-coupled, racy, and duplicates the status
poll the control plane already runs.

- **Endpoint:** `POST /v1/actors/{id}/result`, accepted **only while the actor is
  `running`** (idempotent: a second report after terminal state → `409`). Body is
  either JSON `{assetUrl?, prUrl?, error?}` **or** `multipart/form-data` with an
  `asset` file part (illustration bytes) + a `meta` JSON part. On an `asset`
  upload the control plane persists the blob, mints
  `assetUrl = <public-base>/v1/assets/{assetId}`, sets `Result.AssetURL`, and
  transitions the actor to `succeeded`. A JSON `error` transitions to `failed`.
- **`handleStatus` + `Observe` unchanged in spirit:** `Observe` already returns
  the stored `a.Result` on Job success — the report having written it first is
  the fix. A succeeded Job whose actor never reported keeps `Result == nil`, so
  `MediaFulfiller`'s existing `ErrNoAsset` fail-closed still catches wiring bugs.
  (Edge: if `Observe` flips `succeeded` before the report lands, the status still
  returns the reported Result on the next poll because the report writes the
  store directly; define the actor contract as **report-then-exit**.)

### AD-2 — Asset hosting: on our own substrate (control-plane blob + capability URL)

The generated illustration needs a durable, browser-fetchable URL for the
`IsAgent` markdown-image ReviewMessage. **Decision: host it on our own substrate**
— the control plane stores the blob and serves it at
`GET /v1/assets/{assetId}` — consistent with the ISI-8125 ruling (orchestrate on
OUR substrate, no third-party hop). Rejected alternatives: external object
storage (S3/GCS/MinIO — new infra, new credentials, new egress), and
commit-to-repo raw URLs (pollutes a content repo with binary blobs, needs a repo
+ PAT the control plane doesn't hold for review-request fulfillment).

- **Blob store:** a new `substrate.assets` table (id, content_type, bytes,
  created_at) + `Store.PutAsset/GetAsset`; `MemStore` grows an in-memory map for
  tests. (If storing bytes in Postgres proves undesirable at scale, a PVC-backed
  store is a drop-in behind the same two methods — out of scope for the walking
  skeleton.)
- **`assetId`** is an unguessable opaque id (16 random bytes, like `newActorID`).
  `GET /v1/assets/{assetId}` is **unauthenticated by design** — it is a
  **capability URL** (the id is the secret): the browser rendering the Admin
  review thread fetches it with no session, exactly as it would any external
  image `src`. The public base (`--substrate-public-base` / `SUBSTRATE_PUBLIC_BASE`)
  must be an edge-reachable origin (the existing Tailscale Funnel / ingress), not
  the ClusterIP, so the asset renders in a browser outside the cluster.

### AD-3 — Callback auth: shared bearer token projected as a SecretRef

`POST /v1/actors/{id}/result` is a **mutating** endpoint — it must not be
spoofable. **Decision: a shared bearer token**, projected into every actor pod
from a Secret (never a literal, per contract §3.1) and verified by the control
plane. The actor also proves it owns `{id}` by carrying its own `ACTOR_ID` (the
path must equal the env). Rejected for the walking skeleton: per-actor minted
tokens / mTLS (v1 hardening — captured as S5). Network: a `NetworkPolicy` allows
egress from actor pods to the control-plane Service; the actor reaches it via a
new `SUBSTRATE_CALLBACK_URL` env (the ClusterIP Service `:8080`, **not** the
CrashLooping agentgateway front door — see "Secondary" below).

## Definition of done (from the issue)

A design-kind illustration request on draft #9 flows
`requested → in_progress → delivered` with the asset posted as an `IsAgent`
markdown-image ReviewMessage, and `fulfillment.parked{kind=design}` drops to 0.
Once this lands + media-actor is republished (digest-pinned), ISI-8148 flips the
operator flags (prep staged in its thread).

## Story breakdown

Critical path for the DoD: **S1 → S2 → S3 → S4 → S6**. S5 is a hardening
follow-up (not on the DoD path). S4 and S5 are owner/credential-gated.

### S1 — Control-plane result-report endpoint + asset blob store (data + HTTP)
*Package `app/internal/substrate`. No actor/infra changes. Head of the chain.*

- **AC1 (GWT):** Given an actor in state `running`, When `POST /v1/actors/{id}/result`
  arrives with a `multipart/form-data` body carrying an `asset` file part, Then
  the control plane persists the blob via `Store.PutAsset`, sets
  `Result.AssetURL = <public-base>/v1/assets/{assetId}`, transitions the actor to
  `succeeded`, persists it, and returns `200` with the minted `assetUrl`.
- **AC2 (GWT):** Given the same endpoint with a JSON body `{"prUrl":"…"}`, When it
  arrives while `running`, Then `Result.PRURL` is set and the actor transitions to
  `succeeded` (the recycle-media peer path; **unblocks the `SubstrateStrategy`
  `prUrl` flip** too).
- **AC3 (GWT):** Given a JSON body `{"error":"…"}`, When it arrives while `running`,
  Then the actor transitions to `failed` with that error and returns `200`.
- **AC4 (GWT, fail-closed idempotency):** Given an actor already in a terminal
  state (`succeeded`/`failed`), When a result report arrives, Then the control
  plane returns `409` and does not mutate the stored Result.
- **AC5 (GWT, auth):** Given a request missing or carrying a wrong bearer token
  (when a report token is configured), When it arrives, Then the control plane
  returns `401` and does not mutate state. Given the `{id}` path does not exist,
  Then `404`.
- **AC6 (GWT, asset serve):** Given an asset persisted by AC1, When
  `GET /v1/assets/{assetId}` is requested with **no** auth, Then the stored bytes
  are returned with the stored `Content-Type` (capability URL, AD-2). An unknown
  id → `404`.
- **Technical notes:** add `Store.PutAsset(ctx, assetID, contentType string, data []byte) error`
  and `GetAsset(ctx, assetID) (contentType string, data []byte, err error)` to
  the `Store` interface, `MemStore` (map), and `pgstore.go` (new
  `substrate.assets` table + DDL in the pgstore schema path). Mint `assetId` with
  the `newActorID`-style 16-byte random helper. Config on `Server`: an optional
  report-token and the public base (constructor or fields; thread from
  `app/cmd/substrate/main.go` env in S2). Route registration in `Handler()`
  (`server.go:33`). Enforce `running`-only transition in the handler, mirroring
  `handleStatus`'s state guard. **Do not** change `Observe`'s success branch — it
  already returns the stored `a.Result`.
- **Tests:** extend `server_test.go` (all six ACs incl. 401/409/404) and
  `store_test.go`/`pgstore_test.go` (PutAsset/GetAsset round-trip). `make vet test`
  on `app/`.
- **Dependencies:** none. **Owner:** Developer (Claude Code).

### S2 — Actor callback plumbing: runtime env + substrate cmd config + NetworkPolicy
*Packages `app/internal/substrate` (runtime), `app/cmd/substrate`, `deploy/base/substrate`.*

- **AC1 (GWT):** Given `K8sRuntime.Spawn` builds an actor Job, When the control
  plane is configured with a callback URL + report-token SecretRef, Then the Job's
  pod env carries `SUBSTRATE_CALLBACK_URL`, `ACTOR_ID` (already present), and an
  `ACTOR_REPORT_TOKEN` projected **from a Secret** (never a literal — mirror the
  `GITHUB_TOKEN` SecretRef block, `runtime.go:82`).
- **AC2 (GWT):** Given the substrate cmd boots, When `SUBSTRATE_CALLBACK_URL`,
  `SUBSTRATE_PUBLIC_BASE`, and `SUBSTRATE_REPORT_TOKEN_SECRET` (name/key) env are
  set, Then they are threaded into `NewServer`/`K8sRuntime`; When unset, the
  endpoint still serves but reports are accepted without a token (dev) and
  `assetUrl` falls back to the request host — **document the prod requirement**.
- **AC3 (GWT, network):** Given actor pods run in the substrate namespace, When a
  `NetworkPolicy` is applied, Then egress from pods labelled
  `app.kubernetes.io/name=substrate-actor` to the control-plane Service `:8080` is
  allowed (and default-deny elsewhere is preserved if one exists). Manifest under
  `deploy/base/substrate/`.
- **Technical notes:** `TokenSecretRef` already exists on `Actor` for the git PAT;
  add a **separate** report-token SecretRef carried on the runtime (control-plane
  config, not per-spawn — the same token for all actors). Point the callback at the
  **ClusterIP Service** (`substrate-control-plane:8080`), not the agentgateway
  front door (CrashLoopBackOff, see Secondary).
- **Tests:** extend `runtime_test.go` (env assertion incl. the SecretRef shape).
- **Dependencies:** S1 (endpoint + config surface must exist). **Owner:** Developer.

### S3 — media-actor `graphic` skill: walking-skeleton generator + asset emission
*New `tools/graphic-designer/` (Node, sibling under `tools/`, baked by S4).*

- **AC1 (GWT):** Given the actor runs with `ACTOR_SKILL=graphic`,
  `WORKORDER_NOTES` (brief + anchor), `ACTOR_ID`, `SUBSTRATE_CALLBACK_URL`, and
  `ACTOR_REPORT_TOKEN`, When the skill runs, Then it generates a **deterministic**
  illustration from the brief+anchor (walking skeleton: an SVG rendered to PNG —
  e.g. a captioned card keyed on the brief; **no model credentials required**),
  `POST`s the bytes as a `multipart` `asset` to
  `${SUBSTRATE_CALLBACK_URL}/v1/actors/${ACTOR_ID}/result` with the bearer token,
  and exits 0 **after** a `200` (report-then-exit, AD-1).
- **AC2 (GWT, fail path):** Given generation or the callback fails, When the skill
  cannot report an asset, Then it `POST`s `{"error":"…"}` (or exits non-zero so the
  Job fails) — never exits 0 with no report (which would strand the actor at
  `succeeded`/nil and trip `ErrNoAsset`).
- **AC3:** A `smoke.mjs` that renders a fixture brief to a PNG and asserts a
  non-empty buffer + correct content-type (no network), mirroring
  `demo-recorder/smoke.mjs` / `video-designer/smoke.mjs`.
- **Technical notes:** pure Node + the already-baked deps where possible (the
  Playwright base can rasterize an SVG via a headless page → PNG screenshot, which
  avoids adding a native image lib; or a pure-JS SVG→PNG). Keep the generative
  model backend **out** of this story (S5). Read env, don't hardcode. The launcher
  command will be `node graphic-designer/generate.mjs` (wired by the image CMD /
  the operator's spawn — confirm against how `template=media` dispatches skill →
  command; if the image has no ENTRYPOINT the actor command is set per-skill).
- **Dependencies:** S1 (the endpoint contract it calls). **Owner:** Developer.

### S4 — Republish media-actor image with the graphic skill (digest-pinned)
*`tools/media-actor/Dockerfile.media` + the publish workflow. **Owner-gated.***

- **AC1:** Dockerfile bakes `graphic-designer/` (COPY layer sibling to
  `demo-recorder/` + `video-designer/`, matching the existing pattern,
  `Dockerfile.media:51-73`), with any extra npm deps in their own cached layer.
- **AC2:** `media-actor-image-publish.yml` publishes multi-arch, cosign-signed,
  and the **new digest** is handed to ISI-8148 (operator `--media-actor-image`)
  and to this doc.
- **Dependencies:** S3 (the skill source must exist to bake). **Blocked on:** the
  image-publish owner/credential (same gate as ISI-7395). **Owner:** Developer
  authors the Dockerfile diff; **publish = owner**. Name the owner in the issue.

### S5 — Harden: v1 generative backend + per-actor callback auth *(follow-up, off the DoD path)*

- Swap S3's deterministic generator for a real image-gen model (gated by an env
  like `MEDIA_IMAGE_MODEL`, fallback to the deterministic path when unset). Replace
  the shared bearer with per-actor minted tokens or mTLS. **Blocked on:** model
  credential provisioning (owner). Create as a child with the named owner once S3
  lands; do not block the DoD on it.

### S6 — E2E verification + unpark handback to ISI-8148
- **AC1:** On `k8squad-test` (control plane pointed at the ClusterIP Service, S2),
  a design request on draft #9 flows `requested → in_progress → delivered` with the
  asset posted as an `IsAgent` markdown-image ReviewMessage.
- **AC2:** `fulfillment.parked{kind=design}` reads 0 after the media path is wired.
- **AC3:** Hand back to ISI-8148 to flip `--substrate-endpoint` +
  `--media-actor-image` (prep staged there). **Dependencies:** S1–S4 merged +
  image republished. **Owner:** Developer / rollout.

## Secondary (not blocking, carried for the rollout)

The `substrate` agentgateway front-door Gateway pod (`substrate-655cdccf7c-ctrpt`)
is in **CrashLoopBackOff** (121 restarts / 9h) on `k8squad-test`. The operator can
bypass it by pointing `SUBSTRATE_ENDPOINT` at the `substrate-control-plane`
ClusterIP Service (`:8080`, 1/1 ready) directly — which is also where S2 points the
actor callback. The agentgateway path needs a separate fix if it is meant to be the
front door; file/track separately, do **not** fold into this issue (platform
boundary: document, don't repair).

## Traceability

| Story | Closes | Unblocks |
|-------|--------|----------|
| S1 | Gap 1 (capture endpoint + asset store) | S2, S3; also `SubstrateStrategy` `prUrl` |
| S2 | Gap 1 (actor→CP network/auth path) | S3 runtime, S6 |
| S3 | Gap 2 (graphic skill + emission) | S4 |
| S4 | Gap 2 (republished image) | S6, ISI-8148 |
| S5 | hardening | — |
| S6 | DoD (parked→0, delivered) | ISI-8148 flag flip |
