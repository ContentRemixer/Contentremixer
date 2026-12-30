# ISI-8509-f — Helm chart ⇄ kustomize equivalence

Part of the standalone Helm chart epic (ISI-8509, plan rev2 §6). This documents
the **no-Layer-B-regression** proof for `deploy/charts/content-remixer`: that
installing the chart with the k8squad preset produces the same cluster state the
homelab runs today via `kubectl apply -k deploy/overlays/k8squad-test`.

## What is compared

```
helm template cr deploy/charts/content-remixer --include-crds \
    -f deploy/charts/content-remixer/ci/k8squad-values.yaml
```

vs.

```
kubectl kustomize deploy/overlays/k8squad-test
```

**minus two things rev2 intentionally drops** from the overlay:

| Excluded from the overlay side | Why |
| --- | --- |
| `ksquad-run-gc` (Namespace, ServiceAccount, ClusterRole, ClusterRoleBinding, CronJob) | k8squad-specific terminal-run GC. `ksquad.io` is the k8squad product's CRD, not ours; it has no place in a portable chart (plan §6.2). |
| in-house `substrate-control-plane` (Deployment, Service, ServiceAccount + `substrate` Gateway/HTTPRoute + `substrate-agentgateway` GatewayParameters/Deployment/Service/`substrate-agentgateway-config` ConfigMap) | rev2 targets the **upstream Agent Substrate**, so the chart never ships the in-house control plane. Media fulfillment moves to the gated `agentSubstrate.*` seam (ISI-8430). The ISI-8584 standalone agentgateway proxy (Deployment + Service + static-config ConfigMap) is part of this in-house substrate layer and is excluded for the same reason (`SUBSTRATE_NAMES`). |

## How the guard works

`.github/scripts/chart-kustomize-equivalence.py` (run by the `equivalence` job
in `.github/workflows/content-remixer-chart-ci.yml`) applies **two checks**:

1. **Inventory parity (hard gate).** The set of `(kind, namespace, name)`
   rendered by the chart must equal the filtered overlay set exactly. Any
   missing resource (a Layer-B regression) or extra resource fails CI. An absent
   namespace on a namespaced kind is canonicalised to the install namespace
   (`contentremixer`) first, because kustomize's `configMapGenerator` emits the
   `otel-collector-config` / `otel-logs-config` ConfigMaps without one.

2. **Normalised field diff (golden gate).** For every shared resource the script
   strips render-engine provenance that Helm and kustomize each add differently
   — the `helm.sh/chart` / `app.kubernetes.io/managed-by` labels and
   `checksum/config` annotations — and normalises container image tags/digests
   to `:<pinned>` (deploy-time pins drift and are not part of topology). The
   residual is compared against the committed golden baseline
   `deploy/charts/content-remixer/ci/k8squad-equivalence.golden.diff`. CI fails
   if the residual *changes*, forcing any chart/overlay drift to be re-reviewed
   and the golden regenerated.

Run locally:

```sh
helm template cr deploy/charts/content-remixer --include-crds \
    -f deploy/charts/content-remixer/ci/k8squad-values.yaml > /tmp/helm.yaml
kubectl kustomize deploy/overlays/k8squad-test > /tmp/kustomize.yaml
python3 .github/scripts/chart-kustomize-equivalence.py \
    --helm /tmp/helm.yaml --kustomize /tmp/kustomize.yaml \
    --golden deploy/charts/content-remixer/ci/k8squad-equivalence.golden.diff
```

Regenerate the golden after an intended change (and update this doc):

```sh
python3 .github/scripts/chart-kustomize-equivalence.py \
    --helm /tmp/helm.yaml --kustomize /tmp/kustomize.yaml \
    --golden deploy/charts/content-remixer/ci/k8squad-equivalence.golden.diff \
    --write-golden
```

## Result

**Inventory parity: exact.** 43 resources on each side after the exclusions.

Reaching exact inventory required three chart changes, all in this child:

- **`otel-logs` per-node log DaemonSet + config** (`observability.logsAgent`),
  ported from the overlay (ISI-8348). The chart's observability group had only
  the single main Collector; on a multi-node cluster its filelog silently misses
  producers on other nodes. The preset sets `collector.logCollection=false` +
  `logsAgent.enabled=true` so there is exactly one filelog path cluster-wide.
- **Independent cert SAN** (`exposure.tls.certManager.dnsNames`). The chart had
  conflated the serving-cert SAN with the route/listener host (`exposure.hostname`).
  The overlay decouples them — host-less routes, cert SAN `recycler.k8squad.test`
  — and forcing the host onto the routes would be a behavioural change. The new
  value lets the cert carry a host while the Gateway/HTTPRoutes stay host-less.
- **Re-vendored `agents` CRD.** The chart's copy was stale, missing the `video`
  enum value (ISI-8354). Re-copied from `deploy/base/crds/`.
- **`booth.extraEnv` seam** (mirrors `operator.extraEnv`) so deployment-specific
  booth env (OTEL export, `BOOTH_INSECURE_COOKIE`) is expressible.

**Normalised field diff: documented residual, no functional regression.** Every
remaining difference falls into one of these classes:

| Class | Where | Nature |
| --- | --- | --- |
| Richer labels | Gateway, HTTPRoutes, Certificate, ValidatingWebhookConfiguration, pgvector PVC | The chart's `componentLabels` helper adds `app.kubernetes.io/name` + `/component`; the overlay's raw manifests set only `part-of`. Extra labels, no behaviour change. |
| Explicit `imagePullPolicy` | every workload | The chart emits `imagePullPolicy: IfNotPresent` explicitly; the overlay relies on the Kubernetes default (identical for tagged images). |
| OTLP backend wiring | `otel-collector` / `otel-logs` Deployments + the `otel-collector-config` / `otel-logs-config` ConfigMaps | The overlay injects `DT_OTLP_ENDPOINT` + `DT_API_TOKEN` env from the out-of-band `dynatrace-otlp` Secret and references `${env:…}` in the config. The chart models egress declaratively (`observability.otlpEndpoint` value + optional `otlpAuthHeaderSecret`). The preset leaves `otlpEndpoint` empty (so the render needs no backend and no tenant URL is committed), which selects the `debug` exporter; real egress is wired per-deploy. Functionally equivalent, textually different. |
| Comment stripping | both collector ConfigMaps + the skill-seed init script | Helm renders the config/script bodies without the overlay's inline `#` comments. The executable content is identical. |
| Env ordering | booth / operator containers | `extraEnv` appends after the chart's owned env; the overlay interleaves. Same vars, different order. |
| **Sanctioned rev2 deltas** | `otel-collector-ingress` NetworkPolicy; operator env | The collector NP drops the removed `substrate-control-plane` producer. The operator loses `SUBSTRATE_ENDPOINT` / `MEDIA_ACTOR_IMAGE` / `MEDIA_IMAGE_MODEL` / `FULFILL_CONCURRENCY` / `DISPATCH_BACKEND` — the media/substrate dispatch env, relocated to the gated `agentSubstrate.*` seam (ISI-8430). `DISPATCH_BACKEND=agentsubstrate` (ISI-8612) GitOps-persists the ISI-8602 WS-7 flip on the k8squad-test overlay; the chart selects the backend declaratively through the gated seam rather than a raw env, so it stays an overlay-only residual here. These are the intended consequence of removing the in-house substrate-control-plane. |
| Booth GitHub App publisher env (ISI-8690) | `booth` Deployment | The overlay adds `GITHUB_APP_ID` / `GITHUB_APP_PRIVATE_KEY` (from the `github-app` Secret, `optional:true`) + `BOOTH_GITHUB_INSTALL_MAP` so booth can mint per-destination App installation tokens and publish cross-org (`isItObservable/isitobservable-website`). This wiring landed on the base/overlay + the `content-operator` chart (today's deploy path); the rev2 `content-remixer` chart does not yet expose a `booth.github.*` seam, so the env is an overlay-only residual. All three are gracefully inert when absent (booth falls back to the single `BOOTH_GITHUB_TOKEN`), so the chart still installs a working booth. Chart-side parity is a roadmap follow-up; cross-org publish is best-effort per ISI-8677. |

All first-party connection env the operator and booth need to run — `PGVECTOR_DSN`,
`LITELLM_ENDPOINT` / `LITELLM_DEFAULT_MODEL` / `LITELLM_API_KEY`, the `OTEL_*`
export set, `EMBED_DIM`, `RECYCLE_CHECKOUT_PATH`, the `checkout-skill-seed`
initContainer, `BOOTH_SCRAPER_IMAGE` — **is present and matches** the overlay
(the preset supplies the deployment-specific values through `operator.extraEnv` /
`booth.extraEnv` / `operator.skillSeed`). The chart therefore installs a working
content-remixer with no loss of Layer-B capability.

**`BOOTH_GITHUB_TOKEN` — overlay-only residual (ISI-8679).** The k8squad-test
overlay wires `BOOTH_GITHUB_TOKEN` (optional secretKeyRef on the out-of-band
`booth-github-token` Secret) onto the booth Deployment so booth's DraftGate /
dual-approval reflector mount the review→validate→PR terminal actions
(`POST /v1/content/{id}/publish`, `POST /v1/approve`). The generic
content-remixer chart leaves the publisher credential to a per-deploy value and
does not render the env in the k8squad preset, so it reads as an overlay-only
residual in the golden baseline — the same class as `BOOTH_SCRAPER_IMAGE` /
`MEDIA_ACTOR_IMAGE`. `optional: true` keeps both sides degrade-never when the
Secret is absent. The equivalent first-class knob lives on the `content-operator`
chart (`booth.githubToken.*`); durable token refresh is tracked in ISI-8682.

## Golden regeneration history

- **2026-12-30 (ISI-8680 / ISI-8683).** The overlay's operator `MEDIA_ACTOR_IMAGE`
  was bumped from the graphic-only build (`sha256:1350209e…`) to the post-exit-fix
  video runtime (`sha256:6230dcbf…`, tag `sha-f43ec3c6be8d`). That value is an
  overlay-only residual (the chart relocates it to the gated `agentSubstrate.*`
  ActorTemplate seam, see the *Sanctioned rev2 deltas* row), so the change is a
  single-line digest update inside the documented residual block. Inventory parity
  is unchanged (helm=43, overlay=43). Golden regenerated with `--write-golden`; the
  only resulting diff is that one `MEDIA_ACTOR_IMAGE` value line.
- **2026-12-30 (ISI-8679).** The overlay's booth Deployment gained
  `BOOTH_GITHUB_TOKEN` (publisher credential, see the residual note above),
  merged on top of the ISI-8690/8691 booth `GITHUB_APP_ID` /
  `GITHUB_APP_PRIVATE_KEY` env (PR #338). The generic chart does not render any
  of these on booth under the k8squad preset (the preset runs the operator
  PAT-only, so no `github-app` env on either side), so all three are overlay-only
  residual lines in the booth Deployment diff. Inventory parity is unchanged
  (helm=43, overlay=43). Golden regenerated with `--write-golden` (396 residual
  lines).
