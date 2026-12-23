# content-remixer Helm chart

The standalone umbrella chart for **Content Remixer** (ISI-8509, plan rev2).

> **Status.** This revision installs the **operator half** (manager +
> ModelProfile/ReferenceRepo controllers, admission webhook, GitHub delivery
> receiver), the **seven `contentremixer.io` CRDs** (ISI-8509-a), and the
> **upstream Agent Substrate dependency seam** (`agentSubstrate.*` values +
> forward-compatible `templates/agent-substrate/`; ISI-8509-b), and the
> **app data plane** — Booth, Postgres/pgvector, LiteLLM (ISI-8509-c). Exposure,
> cert-manager-for-exposure, observability, and memkeys are added by the sibling
> children **ISI-8509-d..-g**. It folds in the former
> `deploy/charts/content-operator` chart, which this chart supersedes.

## Kubernetes version

- **This chart:** `kubeVersion: ">=1.27.0-0"` — the operator templates only use
  core, cert-manager, and `admissionregistration.k8s.io/v1` APIs, so the chart
  lints and renders on a 1.27+ CI kind cluster.
- **Deploy-time prerequisite (ISI-8509-b):** the **upstream Agent Substrate**
  that Content Remixer will run on requires **Kubernetes >= 1.37**
  (`PodCertificateRequest` + `ClusterTrustBundle`). A real install target must
  be 1.37+. This is a runtime prerequisite, **not** enforced by the chart's
  `kubeVersion`.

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
| Serving cert | cert-manager `Issuer` + `Certificate` | `certManager.enabled` |
| GitHub delivery Service | `Service` (`operator-webhook`, :8443) | `githubWebhookService.enabled` |
| Skill-pack pre-seed | init container `checkout-skill-seed` | `operator.skillSeed.enabled` (default off) |
| Media actor seam | upstream `ActorTemplate` + `WorkerPool` + `EgressPolicy` | `agentSubstrate.mediaFulfillment.enabled` (default off; forward-compatible, ISI-8430) |
| Booth | `Deployment` + `Service` (:8080) | `booth.enabled` (default on) |
| Booth SAs | `ServiceAccount` ×2 (`booth` + `booth-scraper`) | `booth.enabled` |
| Booth RBAC | namespaced `Role` + `RoleBinding` | `booth.enabled` && `rbac.create` |
| Postgres/pgvector | `StatefulSet` + headless `Service` (:5432) | `postgres.enabled` (default on; `false` = BYO external DB) |
| LiteLLM | `Deployment` + `Service` (:4000) | `litellm.enabled` (default on) |
| ModelProfiles | `ModelProfile` CRs | `modelProfiles.install` (default **off** — homelab model wiring stays in the overlay) |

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

## Quick start

```sh
# cert-manager must be present for the admission serving cert.
helm install cr deploy/charts/content-remixer \
  --namespace contentremixer --create-namespace
```

Out-of-band Secrets (never committed) — see `deploy/README.md`:

```sh
kubectl -n contentremixer create secret generic github-pat     --from-literal=token=...
kubectl -n contentremixer create secret generic github-webhook --from-literal=hmac=...
# Data plane (ISI-8509-c): pgvector creds (user/password/db + the full DSN booth
# and the operator read) and Booth auth (fails CLOSED until this exists).
kubectl -n contentremixer create secret generic pgvector-credentials \
  --from-literal=POSTGRES_USER=... --from-literal=POSTGRES_PASSWORD=... \
  --from-literal=POSTGRES_DB=... --from-literal=DSN=postgres://...
kubectl -n contentremixer create secret generic booth-auth \
  --from-literal=BOOTH_SESSION_KEY=... --from-literal=BOOTH_ADMIN_USERNAME=admin \
  --from-literal=BOOTH_ADMIN_BCRYPT_HASH='$2y$...'
```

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
pin lives in **`Chart.yaml` annotations** (`contentremixer.io/agent-substrate-*`).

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
exists in the app today). This child (ISI-8509-b) ships **only the chart seam**,
no app code. The run-contract CRD apiVersion is a value
(`agentSubstrate.apiVersion`, default `substrate.ate.dev/v1alpha1`) confirmed
against the pinned v1.1.0 CRDs in ISI-8430.

| Value | Default | Purpose |
|---|---|---|
| `agentSubstrate.install` | `false` | Emit the 6-step install-order reminder (does not bundle the substrate) |
| `agentSubstrate.version` | `1.1.0` | Pinned upstream version (constrained by `values.schema.json` in -e) |
| `agentSubstrate.apiEndpoint` | `ate-api-server.ate-system.svc:8080` | gRPC Substrate API the operator dispatches to (ISI-8430) |
| `agentSubstrate.tokenSecret` | `agent-substrate-token` | Token-file auth Secret name (out-of-band) |
| `agentSubstrate.apiVersion` | `substrate.ate.dev/v1alpha1` | API group/version of the run-contract CRDs |
| `agentSubstrate.mediaFulfillment.enabled` | `false` | Render ActorTemplate/WorkerPool/EgressPolicy seam |
| `agentSubstrate.mediaFulfillment.actorTemplate.image` | `""` | Media actor image (required when enabled; was `MEDIA_ACTOR_IMAGE`) |
| `agentSubstrate.mediaFulfillment.workerPool.replicas` | `4` | Pool size (mirrors live `FULFILL_CONCURRENCY`) |
| `agentSubstrate.mediaFulfillment.egressPolicy.enabled` | `true` | Render the per-actor EgressPolicy |

## CRD upgrades

Helm installs `crds/` on first install but **does not upgrade** them. On a CRD
schema bump, apply them explicitly:

```sh
kubectl apply -f deploy/charts/content-remixer/crds/
```

## Equivalence with kustomize

`helm template` with the default values renders the same operator resource set
as `kubectl kustomize deploy/base` (operator half), with two intentional
differences:

1. The operator image defaults to `ghcr.io/contentremixer/content-operator`
   (the ISI-7093 published name) rather than the legacy `.../operator:latest`
   placeholder in `deploy/base`. Override via `operator.image.repository`.
2. The `checkout-skill-seed` init container (a k8squad-overlay concern) is
   **off by default** (`operator.skillSeed.enabled=false`), matching the
   `deploy/base` operator half. The full overlay-equivalence diff (minus the
   removed in-house `substrate-control-plane` and `ksquad-run-gc`) is the
   ISI-8509-f child's job.
