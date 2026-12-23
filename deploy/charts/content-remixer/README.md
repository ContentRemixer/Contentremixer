# content-remixer Helm chart

The standalone umbrella chart for **Content Remixer** (ISI-8509, plan rev2).

> **Scaffold status (ISI-8509-a).** This revision installs the **operator half**
> (manager + ModelProfile/ReferenceRepo controllers, admission webhook, GitHub
> delivery receiver) and the **seven `contentremixer.io` CRDs**. Booth,
> Postgres/pgvector, LiteLLM, exposure, cert-manager-for-exposure,
> observability, memkeys, and the **upstream Agent Substrate** values seam are
> added by the sibling children **ISI-8509-b..-g**. It folds in the former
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
```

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
