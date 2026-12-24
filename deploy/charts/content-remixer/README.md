# content-remixer Helm chart

The standalone umbrella chart for **Content Remixer** (ISI-8509, plan rev2) —
install the whole platform on any cluster, with no dependency on the k8squad
kustomize overlay.

> **Status.** The chart content is complete: the **operator half** (manager +
> ModelProfile/ReferenceRepo controllers, admission webhook, GitHub delivery
> receiver) + the **seven `contentremixer.io` CRDs** (ISI-8509-a), the
> **upstream Agent Substrate dependency seam** (`agentSubstrate.*`; ISI-8509-b),
> the **app data plane** — Booth, Postgres/pgvector, LiteLLM (ISI-8509-c), and
> **pluggable exposure + cert-manager + observability + memkeys** (ISI-8509-d).
> **ISI-8509-e** adds the **`values.schema.json`** validation contract and this
> documentation; **ISI-8509-f** the lint/kubeconform/ct + kustomize-equivalence
> CI; and **ISI-8509-g** the **publish workflow** — OCI push to
> `ghcr.io/contentremixer/charts/content-remixer` on a `v*` tag plus a
> chart-releaser GitHub Pages Helm repo (see
> [Installing from a published release](#installing-from-a-published-release)).
> The chart folds in and supersedes the former `deploy/charts/content-operator`
> chart.

## Kubernetes version

- **This chart:** `kubeVersion: ">=1.27.0-0"` — the templates only use core,
  cert-manager, `admissionregistration.k8s.io/v1`, Gateway API and
  `networking.k8s.io/v1` APIs, so the chart lints and renders on a 1.27+ CI kind
  cluster.
- **Deploy-time prerequisite (ISI-8509-b):** the **upstream Agent Substrate**
  that Content Remixer runs its media/design fulfillment on requires
  **Kubernetes >= 1.37** (`PodCertificateRequest` + `ClusterTrustBundle`). A
  real install target must therefore be **1.37+**. This is a runtime
  prerequisite, **not** enforced by the chart's `kubeVersion` (which is kept at
  1.27 so the chart still lints/renders on CI kind — the 1.37 requirement is on
  the substrate you install alongside it, see "Agent Substrate" below).

## What this installs

| Resource | Kind | Gate |
|---|---|---|
| Namespace | `Namespace` | `namespace.create` |
| 7 CRDs | `CustomResourceDefinition` (`contentremixer.io`) | always (`crds/`) |
| Operator | `Deployment` | always |
| Operator SA | `ServiceAccount` | `serviceAccount.create` |
| Operator RBAC | `ClusterRole` + `ClusterRoleBinding` | `rbac.create` |
| Admission Service | `Service` (`operator-admission`, :443→9443) | `webhook.enabled` |
| ValidatingWebhookConfiguration | `ValidatingWebhookConfiguration` | `webhook.enabled` |
| Operator serving cert | cert-manager `Issuer` + `Certificate` | `certManager.enabled` |
| GitHub delivery Service | `Service` (`operator-webhook`, :8443) | `githubWebhookService.enabled` |
| Skill-pack pre-seed | init container `checkout-skill-seed` | `operator.skillSeed.enabled` (default **off**) |
| Media actor seam | upstream `ActorTemplate` + `WorkerPool` + `EgressPolicy` | `agentSubstrate.mediaFulfillment.enabled` (default **off**; forward-compatible, ISI-8430) |
| Booth | `Deployment` + `Service` (:8080) | `booth.enabled` (default on) |
| Booth SAs | `ServiceAccount` ×2 (`booth` + `booth-scraper`) | `booth.enabled` |
| Booth RBAC | namespaced `Role` + `RoleBinding` | `booth.enabled` && `rbac.create` |
| Postgres/pgvector | `StatefulSet` + headless `Service` (:5432) | `postgres.enabled` (default on; `false` = BYO external DB) |
| LiteLLM | `Deployment` + `Service` (:4000) | `litellm.enabled` (default on) |
| ModelProfiles | `ModelProfile` CRs | `modelProfiles.install` (default **off** — homelab model wiring stays in the overlay) |
| Exposure | Gateway API `Gateway`+`HTTPRoute`s **or** `Ingress` | `exposure.mode` = `gateway-api` \| `ingress` (default `none` = nothing) |
| Exposure serving cert | cert-manager `Certificate` | `exposure.tls.certManager.enabled` (default on when exposed) |
| OTel Collector | `Deployment`+`Service`+`SA`+`ClusterRole/Binding`+`NetworkPolicy`+config `ConfigMap` | `observability.enabled` (default **off**) |
| postgres-exporter | `Deployment`+`Service` | `observability.enabled` && `observability.postgresExporter.enabled` |
| MemKeys egress NP | `NetworkPolicy` | `observability.enabled` && `observability.memkeysNetworkPolicy.enabled` (default **off** — see caveat) |

> **LiteLLM config is controller-rendered.** The chart ships **no** static
> `litellm-config` ConfigMap — the ModelProfile controller renders it from all
> `ModelProfile`s at runtime and rolls the Deployment via a config-checksum
> annotation (design §7). Same contract as `deploy/base/litellm`.

> **`BOOTH_SCRAPER_IMAGE` is an env string, not an image.** The scrape-review
> Job launcher reads it to template its pods; set `booth.scraperImage` to a
> published scrape-job tag to enable scraping (empty => the env is omitted and
> Launch refuses with a clear error; list/approve still work).

> **BYO Postgres.** Set `postgres.enabled=false` to skip the in-cluster
> StatefulSet + Service; the app then reads the DSN straight from
> `postgres.credentialsSecret` (point its `DSN` key at your external,
> pgvector-enabled database).

> **No LoadBalancer IP is ever templated.** The repo is public and the LAN
> topology stays private — pin the LB address out of band on the generated
> Service (e.g. the `metallb.universe.tf/loadBalancerIPs` annotation), exactly
> as the k8squad overlay does.

> **MemKeys egress NetworkPolicy is off by default.** The `contentremixer`
> namespace has no default-deny-egress baseline, so selecting these pods for
> Egress would flip them to default-deny and drop **every other** destination
> (DNS, pgvector, the gateway, OTLP, GitHub, the API server) — an outage. Enable
> it **only** as part of introducing a namespace-wide default-deny-egress
> baseline together with the companion allows.

## Values schema

The chart ships a **`values.schema.json`** (JSON Schema draft-07) that `helm
lint`, `helm template` and `helm install` validate the coalesced values against.
It guards the settings whose misconfiguration is silent or fatal:

- **Required image coordinates** — `imageRegistry` non-empty (every inheriting
  first-party image prefixes it), and the fully-pinned upstream images
  (`litellm.image.repository`/`tag`, `observability.collector.image`,
  `observability.postgresExporter.image`) non-empty.
- **Agent Substrate version pin** — `agentSubstrate.version` is a `const`
  (`1.1.0`) matching the `Chart.yaml` annotation, so the values seam cannot
  drift from the documented install order.
- **Exposure mode enum** — `exposure.mode` ∈ `{gateway-api, ingress, none}`,
  with `hostname` required for `ingress` and `gateway.className` required for
  `gateway-api`.
- **Substrate endpoint when media fulfillment is enabled** — if
  `agentSubstrate.mediaFulfillment.enabled=true`, then both
  `agentSubstrate.apiEndpoint` and the media actor image
  (`agentSubstrate.mediaFulfillment.actorTemplate.image`) must be non-empty.
- **Storage size pattern** — `postgres.storageSize` must be a valid Kubernetes
  `resource.Quantity` (e.g. `5Gi`).

The schema is intentionally **not** `additionalProperties:false`: undocumented
`--set` keys remain allowed; it only constrains the values above. Bumping the
Agent Substrate pin is therefore a deliberate three-line edit — `Chart.yaml`
annotations, `values.yaml` default, and the `const` in `values.schema.json`.

## Quick start

```sh
# cert-manager must be present for the admission serving cert.
helm install cr deploy/charts/content-remixer \
  --namespace contentremixer --create-namespace
```

## Installing from a published release

The chart is published on two channels by
`.github/workflows/content-remixer-chart-publish.yml` (ISI-8509-g). Pick either
— both install the identical chart. **cert-manager must already be present** for
the admission serving cert, and the install target must be **Kubernetes 1.37+**
if you also run the Agent Substrate data plane (see below).

**(b) OCI artifact — released on a `v*` tag.** The chart version is the tag
without its leading `v`; the chart is signed keyless (cosign → Fulcio → Rekor).

```sh
# Install a pinned version straight from the OCI registry (no `helm repo add`):
helm install cr oci://ghcr.io/contentremixer/charts/content-remixer \
  --version 1.2.3 \
  --namespace contentremixer --create-namespace

# Optional — verify the signature before installing:
cosign verify ghcr.io/contentremixer/charts/content-remixer:1.2.3 \
  --certificate-identity-regexp 'https://github.com/ContentRemixer/.*' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

**(a) GitHub Pages Helm repo — released from the version pinned in `Chart.yaml`
on every push to `main`.** chart-releaser packages that version, cuts a
`content-remixer-<version>` GitHub Release, and refreshes `index.yaml` on the
`gh-pages` branch.

```sh
helm repo add content-remixer https://contentremixer.github.io/Contentremixer
helm repo update
helm install cr content-remixer/content-remixer \
  --version 1.2.3 \
  --namespace contentremixer --create-namespace
```

> **One-time admin step for the Pages channel.** chart-releaser creates and
> pushes the `gh-pages` branch on its own, but **GitHub Pages must be enabled**
> for the repo with source = the `gh-pages` branch for `index.yaml` to be served
> over HTTP (Settings → Pages). Until that is flipped the OCI channel (b) is the
> consumable path. Cutting a new Pages release = bump `version:` in `Chart.yaml`
> and merge to `main` (publishes are idempotent — an existing version is
> skipped).

## Secrets (out-of-band, never committed)

Every Secret below is created out of band (from your secret manager, never the
repo). Shape-only `*.example.yaml` files live in `deploy/secrets/` and are
scanned by gitleaks — keep their values as obvious placeholders.

| Secret (value key) | Keys | Example file | Consumer |
|---|---|---|---|
| `github-pat` (`operator.skillSeed.tokenSecret`) | `token` | `github-pat.example.yaml` | Operator PAT (delivery, skill-seed clone) |
| `github-app` (`operator.githubApp.secretName`) | `GITHUB_APP_ID`, `GITHUB_APP_PRIVATE_KEY` | `github-app.example.yaml` | Operator GitHub App auth (optional — PAT-only works without it) |
| `github-webhook` | `hmac` | `github-webhook.example.yaml` | GitHub delivery HMAC verification |
| `pgvector-credentials` (`postgres.credentialsSecret`) | `POSTGRES_USER`, `POSTGRES_PASSWORD`, `POSTGRES_DB`, `DSN` | `pgvector-credentials.example.yaml` | pgvector StatefulSet init + operator/booth DSN (`postgres.dsnKey`) |
| `booth-auth` (`booth.authSecret`) | `BOOTH_SESSION_KEY`, `BOOTH_ADMIN_USERNAME`, `BOOTH_ADMIN_BCRYPT_HASH` (+ optional DevRel seed keys) | `booth-auth.example.yaml` | Booth auth — Booth fails **closed** (`CreateContainerConfigError`) until it exists |
| `litellm-credentials` (`booth.litellmApiKeySecret`) | `apikey` (`booth.litellmApiKeyKey`) | `models.example.yaml` | Booth → LiteLLM API key (optional; keyless Phase-1 gateway) |
| `agent-substrate-token` (`agentSubstrate.tokenSecret`) | `token` | `agent-substrate-token.example.yaml` | **New (rev2):** token-file auth for the upstream Substrate API; read by the operator once the ISI-8430 dispatcher wire lands. Replaces the retired in-house `substrate-store`/`substrate-result`. |
| `postgres-exporter-credentials` (`observability.postgresExporter.credentialsSecret`) | `DSN` (`observability.postgresExporter.dsnKey`) | `postgres-exporter-credentials.example.yaml` | postgres-exporter's dedicated **read-only** monitoring DSN (role `cr_exporter`) |
| `<observability.otlpAuthHeaderSecret>` | `<observability.otlpAuthHeaderKey>` | — | OTLP exporter auth header (e.g. a Dynatrace `Api-Token …` value); injected as env, never templated in clear |

```sh
# Minimum to boot the operator + data plane:
kubectl -n contentremixer create secret generic github-pat     --from-literal=token=...
kubectl -n contentremixer create secret generic github-webhook --from-literal=hmac=...
PGPASS="$(openssl rand -hex 24)"   # URL-safe: it is embedded in the DSN URI
kubectl -n contentremixer create secret generic pgvector-credentials \
  --from-literal=POSTGRES_USER=contentremixer --from-literal=POSTGRES_PASSWORD="$PGPASS" \
  --from-literal=POSTGRES_DB=contentremixer \
  --from-literal=DSN="postgres://contentremixer:${PGPASS}@pgvector.contentremixer.svc:5432/contentremixer?sslmode=disable"
kubectl -n contentremixer create secret generic booth-auth \
  --from-literal=BOOTH_SESSION_KEY=... --from-literal=BOOTH_ADMIN_USERNAME=admin \
  --from-literal=BOOTH_ADMIN_BCRYPT_HASH='$2y$...'
```

## Values reference

Defaults live in `values.yaml` (per-key comments there). The common knobs:

### Global

| Value | Default | Purpose |
|---|---|---|
| `namespace.name` / `namespace.create` | `contentremixer` / `true` | Install namespace; emit the `Namespace` object |
| `imageRegistry` | `ghcr.io/contentremixer` | Prefix for first-party images with empty `repository` |
| `embedDim` | `1024` | Accept-time embed/pgvector vector dimension (homelab bge-m3) |
| `commonLabels` | `{}` | Extra labels on every object |

### Operator

| Value | Default | Purpose |
|---|---|---|
| `operator.image.repository` / `.tag` | `""` / `""` | Empty => `<imageRegistry>/content-operator` / `.Chart.AppVersion` |
| `operator.replicas` | `1` | Manager replicas |
| `operator.extraEnv` | `[]` | Extra manager env (e.g. `EMBED_DIM`, namespace overrides) |
| `operator.githubApp.enabled` / `.secretName` | `true` / `github-app` | Optional GitHub App auth (PAT-only works without it) |
| `operator.skillSeed.enabled` | `false` | Best-effort skill-pack pre-seed init container (overlay concern; off = base-equivalent) |
| `rbac.create` | `true` | Operator ClusterRole/Binding |
| `serviceAccount.create` / `.name` | `true` / `""` | Operator SA (name defaults to `operator.name`) |
| `webhook.enabled` / `.failurePolicy` | `true` / `Fail` | Admission webhook + Service |
| `certManager.enabled` / `.issuerName` | `true` / `contentremixer-selfsigned` | Self-signed Issuer + admission serving Certificate |
| `githubWebhookService.enabled` | `true` | GitHub delivery receiver Service (:8443) |

### Data plane

| Value | Default | Purpose |
|---|---|---|
| `postgres.enabled` | `true` | In-cluster pgvector StatefulSet + Service (`false` = BYO external DB) |
| `postgres.credentialsSecret` / `.dsnKey` | `pgvector-credentials` / `DSN` | Creds Secret + DSN key |
| `postgres.storageSize` | `5Gi` | PVC size (schema-validated Quantity) |
| `postgres.storageClassName` | `""` | PVC StorageClass (empty = cluster default) |
| `postgres.image.digest` | pinned | pgvector digest pin (bump in a reviewed PR) |
| `litellm.enabled` | `true` | LiteLLM gateway Deployment + Service (:4000) |
| `litellm.image.repository` / `.tag` | `ghcr.io/berriai/litellm` / `main-v1.82.3` | Upstream image — fully pinned (no inherit) |
| `booth.enabled` | `true` | Booth Deployment + Service (:8080) |
| `booth.image.repository` / `.tag` | `""` / `sha-f3a372a6ec1c` | Empty repo => `<imageRegistry>/booth`; tag pinned independently |
| `booth.authSecret` | `booth-auth` | Auth Secret (Booth fails closed without it) |
| `booth.scraperImage` | `""` | `BOOTH_SCRAPER_IMAGE` env **string** (empty = scraping disabled) |
| `modelProfiles.install` / `.profiles` | `false` / `[]` | Optional live-only ModelProfile CRs (homelab model wiring) |

### Agent Substrate (Layer A)

| Value | Default | Purpose |
|---|---|---|
| `agentSubstrate.install` | `false` | Emit the 6-step install-order reminder in NOTES (does not bundle the substrate) |
| `agentSubstrate.version` | `1.1.0` | Pinned upstream version (`const` in `values.schema.json`) |
| `agentSubstrate.apiEndpoint` | `ate-api-server.ate-system.svc:8080` | gRPC Substrate API (dispatch target, ISI-8430) |
| `agentSubstrate.tokenSecret` | `agent-substrate-token` | Token-file auth Secret name |
| `agentSubstrate.apiVersion` | `substrate.ate.dev/v1alpha1` | API group/version of the run-contract CRDs |
| `agentSubstrate.mediaFulfillment.enabled` | `false` | Render ActorTemplate/WorkerPool/EgressPolicy seam (forward-compatible) |
| `agentSubstrate.mediaFulfillment.actorTemplate.image` | `""` | Media actor image — **required when enabled** (was `MEDIA_ACTOR_IMAGE`) |
| `agentSubstrate.mediaFulfillment.workerPool.replicas` | `4` | Pool size (mirrors live `FULFILL_CONCURRENCY`) |
| `agentSubstrate.mediaFulfillment.egressPolicy.enabled` | `true` | Render the per-actor EgressPolicy |

### Exposure

| Value | Default | Purpose |
|---|---|---|
| `exposure.mode` | `none` | `gateway-api` \| `ingress` \| `none` (mutually exclusive) |
| `exposure.hostname` | `""` | Public DNS host + TLS SAN (**required** for `ingress`) |
| `exposure.webhookPath` | `/github/webhook` | Delivery-receiver path prefix (wins over Booth's `/`) |
| `exposure.tls.enabled` / `.secretName` | `true` / `github-webhook-tls` | Terminate TLS; serving-cert Secret |
| `exposure.tls.certManager.enabled` / `.issuerName` | `true` / `""` | Issue the cert from a (Cluster)Issuer; empty = the operator's self-signed Issuer. `false` = BYO Secret (no Certificate) |
| `exposure.gateway.className` / `.name` | `""` / `contentremixer` | GatewayClass (**required** for `gateway-api`) + Gateway name |
| `exposure.gateway.boothTimeout` | `300s` | Booth route upstream timeout (the O6→O7 synthesize is a single ~60s+ LLM call) |
| `exposure.ingress.className` | `""` | IngressClass (empty = cluster default) |

### Observability

| Value | Default | Purpose |
|---|---|---|
| `observability.enabled` | `false` | Master switch for the whole observability stack |
| `observability.otlpEndpoint` | `""` | OTLP/HTTP egress endpoint. **Empty = `debug` exporter** (collected + dropped, no backend) |
| `observability.otlpAuthHeaderSecret` / `.otlpAuthHeaderKey` | `""` / `""` | Optional OTLP auth header (env-injected, never in clear) |
| `observability.resourceAttributes` | `{service.namespace: contentremixer}` | Resource attrs upserted onto every signal |
| `observability.collector.logCollection` | `true` | filelog receiver (hostPath `/var/log/pods`); single-replica sees co-scheduled pods only |
| `observability.postgresExporter.enabled` | `true` | DB vantage (`pg_up`, stats); needs its read-only DSN Secret |
| `observability.memkeysNetworkPolicy.enabled` | `false` | MemKeys egress NP — **off by default** (no default-deny baseline → flipping it = outage) |
| `observability.networkPolicy.enabled` | `true` | Collector/exporter ingress-lock NetworkPolicies |

## Agent Substrate (Layer A) — pinned prerequisite

Content Remixer's media/design fulfillment runs on the **upstream Agent
Substrate** (`github.com/agent-substrate/substrate` — CNCF, co-maintained by
Google + Solo.io), pinned to **v1.1.0**. The chart treats the substrate as a
**documented, version-pinned prerequisite with a values seam** (`agentSubstrate.*`),
**not** a hard-bundled Helm subchart: it spans four namespaces, requires
Kubernetes **≥ 1.37** (`PodCertificateRequest` + `ClusterTrustBundle`), and has
a strict cross-namespace install order with a crash-loop failure mode (kagent
crash-loops if the Substrate API is unreachable) that Helm subchart ordering
cannot guarantee. Declaring the substrate charts as Helm `dependencies:` would
also break offline `helm template`/`ct` (Helm requires every declared dependency
fetched into `charts/` even when its `condition` is false). The authoritative
pin lives in **`Chart.yaml` annotations** (`contentremixer.io/agent-substrate-*`)
and is mirrored by the `agentSubstrate.version` `const` in `values.schema.json`.

### Install order (once per cluster)

Install the pinned charts in this exact order — kagent crash-loops if the
Substrate API is not already serving:

```sh
# 1. kagent CRDs
helm install kagent-crds       oci://ghcr.io/kagent-dev/kagent/helm/kagent-crds           --version 1.1.0 -n kagent --create-namespace
# 2. substrate CRDs
helm install substrate-crds    oci://ghcr.io/kagent-dev/substrate/helm/substrate-crds      --version 1.1.0 -n ate-system --create-namespace
# 3. pod-certificate controller
helm install substrate-podcert oci://ghcr.io/kagent-dev/substrate/helm/substrate-podcert   --version 1.1.0 -n podcertificate-controller-system --create-namespace
# 4. atelet (node agent)
helm install substrate-atelet  oci://ghcr.io/kagent-dev/substrate/helm/substrate-atelet    --version 1.1.0 -n ate-system
# 5. substrate control/data plane (ate-api-server, atenet-router)
helm install substrate         oci://ghcr.io/kagent-dev/substrate/helm/substrate           --version 1.1.0 -n ate-system
# 6. kagent build/run layer
helm install kagent            oci://ghcr.io/kagent-dev/kagent/helm/kagent                 --version 1.1.0 -n kagent
```

Then point Content Remixer at the Substrate API and provide its token:

```sh
kubectl -n contentremixer create secret generic agent-substrate-token --from-file=token=./substrate.token
helm upgrade cr deploy/charts/content-remixer -n contentremixer \
  --set agentSubstrate.apiEndpoint=ate-api-server.ate-system.svc:8080
```

> `agentSubstrate.install=true` is a convenience flag that only emits an
> install-order reminder in `NOTES.txt`; it does **not** pull or order the
> upstream charts for you (see the subchart-ordering caveat above). Run the six
> `helm install` commands above.
>
> **Maturity caveat (upstream):** the Agent Substrate is early — its security
> hardening / authorization is experimental and GPUs are temporarily
> unsupported.

### Media fulfillment seam (`agentSubstrate.mediaFulfillment`)

When `agentSubstrate.mediaFulfillment.enabled=true`, the chart renders an
upstream **`ActorTemplate`** + **`WorkerPool`** (+ optional **`EgressPolicy`**)
for CR's media/design actor. This is **forward-compatible and OFF by default**:
CR's operator cannot dispatch Actor runs onto them until the app-side dispatcher
re-wire lands in **epic ISI-8430** (ISI-8429 confirmed no Substrate client
exists in the app today). When enabled, `values.schema.json` requires both
`agentSubstrate.apiEndpoint` and `agentSubstrate.mediaFulfillment.actorTemplate.image`
to be non-empty. The run-contract CRD apiVersion is a value
(`agentSubstrate.apiVersion`, default `substrate.ate.dev/v1alpha1`) confirmed
against the pinned v1.1.0 CRDs in ISI-8430.

## Exposure

How the GitHub delivery receiver (`operator-webhook:8443`) and Booth (`:8080`)
are published outside the cluster. `helm template` renders **at most one**
mode's objects, keyed off `exposure.mode`:

- **`gateway-api`** — a Gateway API `Gateway` + `HTTPRoute`s
  (kgateway/Istio/Contour/…). Requires `exposure.gateway.className`. The
  more-specific webhook route wins over Booth's `/` by Gateway API path
  precedence.
- **`ingress`** — a generic `networking.k8s.io/v1` `Ingress` (nginx/traefik/…).
  Requires `exposure.hostname`. Longest-prefix wins for the webhook path.
- **`none`** (default) — render nothing; expose out of band (port-forward, a
  pre-existing Ingress/Gateway, Tailscale Funnel, …).

TLS is supplied either by cert-manager (`exposure.tls.certManager.enabled`,
default — reuses the operator's self-signed Issuer unless you point `issuerName`
at a real ACME/CA (Cluster)Issuer) or BYO (`=false` — you create
`exposure.tls.secretName` of type `kubernetes.io/tls`; the chart renders no
Certificate). No IP SAN is ever emitted. **No LoadBalancer IP is templated** —
pin it out of band on the LB Service (see the caveat above).

## Observability

The in-cluster OTel Collector + DB/infra vantages (ported from the k8squad
collector + postgres-exporter overlays), entirely gated by
`observability.enabled` (default **off**, so the chart installs cleanly with no
telemetry backend). When on it renders the Collector (Deployment + Service + SA
+ ClusterRole/Binding + NetworkPolicy + a generated config ConfigMap),
optionally the postgres-exporter DB vantage, and optionally the MemKeys egress
NetworkPolicy. `otlpEndpoint=''` swaps the real exporter for the `debug` exporter
(telemetry collected and dropped), so the Collector renders and runs on any
cluster with no backend wired. See the MemKeys-egress-NetworkPolicy outage
caveat above before enabling `observability.memkeysNetworkPolicy`.

## CRD upgrades

Helm installs `crds/` on first install but **does not upgrade** them. On a CRD
schema bump, apply them explicitly:

```sh
kubectl apply -f deploy/charts/content-remixer/crds/
```

## Equivalence with kustomize

`helm template` with the default values renders the same resource set as
`kubectl kustomize deploy/base`, with these intentional differences:

1. The operator image defaults to `ghcr.io/contentremixer/content-operator`
   (the ISI-7093 published name) rather than the legacy `.../operator:latest`
   placeholder in `deploy/base`. Override via `operator.image.repository`.
2. The `checkout-skill-seed` init container (a k8squad-overlay concern) is
   **off by default** (`operator.skillSeed.enabled=false`), matching the
   `deploy/base` operator half.
3. The in-house `substrate-control-plane` and `ksquad-run-gc` are **removed**
   (plan rev2 §6.1/§6.2): media fulfillment moves onto the upstream Agent
   Substrate seam, and the hourly run-GC stopgap is dropped.

The full automated overlay-equivalence diff (minus those removed pieces) is the
**ISI-8509-f** child's job.
