# content-operator Helm chart

Helm chart for the ContentRemixer Phase-1 operator (design §7). Authored from
the `deploy/base` kustomize manifests as **C4 of the ISI-7093 CI umbrella**
([ISI-7116](https://.../ISI-7116)); it is the packaging prerequisite for the
OCI chart publish (C5).

## What it installs

| Resource | Object(s) |
|----------|-----------|
| CRDs | `modelprofiles.contentremixer.io`, `referencerepos.contentremixer.io`, `devrelpersonas.contentremixer.io` (from `crds/`) |
| Namespace | `contentremixer` (toggle `namespace.create`) |
| Operator | ServiceAccount, ClusterRole + ClusterRoleBinding, Deployment |
| Admission webhook | `operator-admission` Service, `ValidatingWebhookConfiguration`, cert-manager Issuer + Certificate |
| GitHub delivery | `operator-webhook` Service (:8443) |
| LiteLLM gateway | `litellm` Deployment + Service (`litellm.enabled`) |
| Booth web UI / API | `booth` Deployment + Service + ServiceAccount (×2) + Role + RoleBinding (`booth.enabled`, on by default); booth `HTTPRoute` added when `exposure.enabled` |
| Exposure (opt-in) | kgateway `Gateway` + `HTTPRoute` + serving cert (`exposure.enabled`) |

### Cluster prerequisites

- **cert-manager** — for the admission serving cert (`certManager.enabled`, on by default).
- **kgateway + MetalLB** — only if `exposure.enabled=true`.
- **Secrets created out-of-band** — `github-pat`, `github-webhook`, booth's `booth-auth` + `pgvector-credentials`, and the LiteLLM per-model API keys (+ optional master key). Never in the repo/chart (design §8). See [LiteLLM gateway](#litellm-gateway) and `../../README.md`.

## Install

```sh
# Secrets first (see deploy/README.md), then:
helm install cr deploy/charts/content-operator --namespace contentremixer --create-namespace

# Pin a specific operator image:
helm install cr deploy/charts/content-operator \
  --set operator.image.repository=ghcr.io/contentremixer/content-operator \
  --set operator.image.tag=sha-7fdf9483ab28
```

> `helm install`/`helm upgrade` install the `crds/` CRDs automatically. Note the
> standard Helm caveat: CRDs in `crds/` are **not upgraded** on `helm upgrade`
> and are not deleted on `helm uninstall` — manage CRD version bumps explicitly.
> `helm template` omits them unless you pass `--include-crds`.

## Key values

| Key | Default | Purpose |
|-----|---------|---------|
| `operator.image.repository` | `ghcr.io/contentremixer/content-operator` | Operator image repo |
| `operator.image.tag` | `""` → `.Chart.AppVersion` (`sha-7fdf9483ab28`) | Operator image tag |
| `operator.replicas` | `1` | Manager replicas (leader-elected) |
| `operator.resources` | 100m/128Mi → 500m/256Mi | Manager requests/limits |
| `namespace.create` | `true` | Emit the Namespace object |
| `rbac.create` / `serviceAccount.create` | `true` | RBAC + SA |
| `certManager.enabled` | `true` | Issuer + admission serving Certificate |
| `litellm.enabled` / `litellm.image.tag` | `true` / `main-v1.82.3` | LiteLLM gateway |
| `litellm.models` | one `default` placeholder (override `apiBase`) | Model routing; renders `litellm-config` + `MODEL_KEY_*` env. `[]` → ModelProfile-controller (dynamic) path |
| `litellm.masterKeySecretRef.name` | `""` (keyless) | Optional master-key Secret (secretKeyRef only — never plaintext) |
| `booth.enabled` / `booth.image.tag` | `true` / `sha-e554c6631b6e` | Booth web UI / API (needs `booth-auth` + `pgvector-credentials` Secrets) |
| `booth.insecureCookie` | `false` | Drop the session cookie Secure flag for plain-HTTP LAN exposure |
| `exposure.enabled` | `false` | kgateway Gateway + HTTPRoute + cert (+ booth route when `booth.enabled`) |
| `exposure.address` | `""` | Pinned MetalLB IP for the Gateway |

Full list with comments: [`values.yaml`](./values.yaml).

## Equivalence with kustomize

`helm template cr deploy/charts/content-operator --include-crds` renders the
same resource set as `kubectl kustomize deploy/base` (15 objects: 3 CRDs +
Namespace + SA + ClusterRole + ClusterRoleBinding + 3 Services + 2 Deployments +
Issuer + Certificate + ValidatingWebhookConfiguration). Intentional differences:

1. **Image repository default** is `ghcr.io/contentremixer/content-operator`
   (ISI-7093 plan rev2, accepted) vs the legacy `.../operator` the base still
   declares. Override `operator.image.repository` to match the base exactly.
2. **Image tag** defaults to the pinned `appVersion` (`sha-7fdf9483ab28`) vs the
   base's `:latest`.
3. Helm adds the conventional `helm.sh/chart` and `app.kubernetes.io/managed-by`
   labels to every object (selectors are unaffected — they key only on
   `app.kubernetes.io/name`).

The `exposure.*` block (off by default) reproduces the `k8squad-test` overlay's
kgateway + MetalLB Gateway/HTTPRoute/cert when enabled.

> **Booth** (`booth.enabled`, on by default) adds the booth Deployment + Service
> + ServiceAccount (×2) + Role + RoleBinding, mirroring `deploy/base/booth/*`
> and the overlay knobs (`booth.insecureCookie`, `booth.scraperImage`). Its
> `HTTPRoute` renders only when `exposure.enabled`. Booth needs the out-of-band
> `booth-auth` (bcrypt user store — fail-closed) and `pgvector-credentials`
> Secrets; `litellm-credentials` is optional. Disable it (`booth.enabled=false`,
> as `ci/ct-values.yaml` does) for a self-contained chart-test install. The
> kustomize-vs-helm object count above is pre-existing drift (base also ships
> postgres + booth + 7 CRDs) — WS-4 (ISI-8638) reconciles the full inventory.

## LiteLLM gateway

On by default (`litellm.enabled`). The gateway needs a `litellm-config`
ConfigMap mounted at `/etc/litellm`, rendered by ONE of two mutually-exclusive
paths — otherwise the pod stays **Pending**:

- **Static (chart-rendered, default)** — `litellm.models` is non-empty, so the
  chart renders `litellm-config` + the per-model `MODEL_KEY_*` env from the
  values. The pod is **Ready at install** with no operator dependency (the
  ModelProfile controller only reconciles once ModelProfile CRs exist, so it
  stays dormant and never fights this config). The shipped default is a single
  `default` placeholder — **real installs must override `litellm.models[].apiBase`**
  and add `apiKeyRef`s for keyed providers.
- **Dynamic (controller-rendered)** — set `litellm.models: []` to defer routing
  to the ModelProfile controller; apply `ModelProfile` CRs out-of-band and it
  renders `litellm-config` + env at runtime (matches the live k8squad reference).

Do **not** use both: adding a ModelProfile while `litellm.models` is set makes
the controller overwrite the chart-rendered ConfigMap and env.

**Required out-of-band Secrets** (never in the repo — `secretKeyRef` only):

```sh
# One Secret per keyed provider referenced by litellm.models[].apiKeyRef:
kubectl -n contentremixer create secret generic openai-apikey --from-literal=key=sk-...
# Optional — only if litellm.masterKeySecretRef.name is set:
kubectl -n contentremixer create secret generic litellm-master --from-literal=masterkey=...
```

A referenced-but-missing API-key Secret holds the pod in
`CreateContainerConfigError` (fail-closed) — create the Secrets before install.
Keyless backends (e.g. a local Ollama) omit `apiKeyRef` and need no Secret.

## Verify locally

```sh
helm lint deploy/charts/content-operator
helm template cr deploy/charts/content-operator --include-crds | kubeconform -strict -ignore-missing-schemas -summary
```
