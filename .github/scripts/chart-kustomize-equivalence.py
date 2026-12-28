#!/usr/bin/env python3
"""ISI-8509-f — Helm chart <-> kustomize overlay equivalence guard.

Proves the content-remixer Helm chart (k8squad preset) renders the SAME cluster
state as today's `kubectl kustomize deploy/overlays/k8squad-test`, MINUS the two
things rev2 intentionally drops:

  * ksquad-run-gc            — k8squad-specific terminal-run GC (ksquad.io is
                               the k8squad product CRD, not ours).
  * substrate-control-plane  — the in-house substrate control plane; rev2
                               targets the UPSTREAM Agent Substrate.

Two checks:
  1. INVENTORY PARITY (hard gate): the set of (kind, namespace, name) rendered
     by Helm == the filtered overlay set. Any missing/extra resource fails.
  2. NORMALISED FIELD DIFF (golden gate): per shared resource, strip provenance
     metadata that Helm/kustomize each add differently (helm.sh/chart,
     managed-by, config checksums), normalise image tags/digests, then diff.
     The residual is compared against a committed golden baseline so an
     unreviewed drift fails CI; the baseline is documented in
     docs/design/isi-8530-chart-kustomize-equivalence.md.

Usage:
  chart-kustomize-equivalence.py --helm helm.yaml --kustomize kz.yaml \
      [--golden expected.diff] [--write-golden]

Exit 0 == equivalent; non-zero == regression (inventory or unreviewed diff).
"""
import argparse
import copy
import difflib
import sys

import yaml

# Sanctioned exclusions from the kustomize side (plan rev2 §6). Keyed loosely:
# any resource whose name is in SUBSTRATE_NAMES, or that lives in / is named
# ksquad-run-gc, is dropped before comparison.
SUBSTRATE_NAMES = {
    "substrate-control-plane",        # Deployment / Service / ServiceAccount
    "substrate",                      # Gateway / HTTPRoute
    "substrate-agentgateway",         # GatewayParameters + the ISI-8584
                                      # standalone agentgateway Deployment/Service
    "substrate-agentgateway-config",  # ISI-8584 agentgateway static-config ConfigMap
}
GC_MARKER = "ksquad-run-gc"

# Cluster-scoped kinds have no namespace; everything else is namespaced. The
# overlay's configMapGenerator emits its ConfigMaps WITHOUT a namespace (the
# kustomization has no `namespace:` directive), so they land in whatever
# `kubectl apply` targets; the chart namespaces them explicitly. Canonicalise an
# absent namespace to the install namespace for namespaced kinds so that benign
# under-specification is not read as a resource-set regression.
CLUSTER_SCOPED = {
    "Namespace",
    "CustomResourceDefinition",
    "ClusterRole",
    "ClusterRoleBinding",
    "ValidatingWebhookConfiguration",
    "MutatingWebhookConfiguration",
}

# Provenance-only label keys Helm injects (kustomize does not). Dropping them
# everywhere (metadata + pod template + selectors) makes the label maps align.
PROVENANCE_LABELS = {
    "helm.sh/chart",
    "app.kubernetes.io/managed-by",
    "app.kubernetes.io/version",
    "app.kubernetes.io/instance",
}
# Annotation keys that are render-engine bookkeeping, not cluster intent.
PROVENANCE_ANNOTATIONS = {
    "checksum/config",
}


def load_stream(path, namespace):
    docs = []
    for d in yaml.safe_load_all(open(path)):
        if not d or not d.get("kind"):
            continue
        # Canonicalise an absent namespace on namespaced kinds to the install ns.
        if d["kind"] not in CLUSTER_SCOPED:
            md = d.setdefault("metadata", {})
            if not md.get("namespace"):
                md["namespace"] = namespace
        docs.append(d)
    return docs


def rkey(doc):
    md = doc.get("metadata", {})
    return (doc.get("kind"), md.get("namespace") or "", md.get("name"))


def is_excluded(doc):
    _, ns, name = rkey(doc)
    if ns == GC_MARKER or name == GC_MARKER:
        return True
    if name in SUBSTRATE_NAMES:
        return True
    return False


def normalise(obj):
    """Recursively strip render-engine provenance and normalise image refs."""
    if isinstance(obj, dict):
        for lkey in ("labels", "matchLabels"):
            v = obj.get(lkey)
            if isinstance(v, dict):
                for k in PROVENANCE_LABELS:
                    v.pop(k, None)
        ann = obj.get("annotations")
        if isinstance(ann, dict):
            for k in PROVENANCE_ANNOTATIONS:
                ann.pop(k, None)
            if not ann:
                obj.pop("annotations", None)
        # Normalise container image tags/digests (deployment-time pins drift).
        if "image" in obj and isinstance(obj["image"], str):
            obj["image"] = normalise_image(obj["image"])
        for v in obj.values():
            normalise(v)
    elif isinstance(obj, list):
        for v in obj:
            normalise(v)
    return obj


def normalise_image(ref):
    # ghcr.io/x/y:tag@sha256:... -> ghcr.io/x/y:<pinned>
    repo = ref.split("@", 1)[0]
    # strip the tag but keep the registry host's :port if any (no '/' after ':')
    slash = repo.rfind("/")
    colon = repo.rfind(":")
    if colon > slash:
        repo = repo[:colon]
    return repo + ":<pinned>"


def render(doc):
    d = normalise(copy.deepcopy(doc))
    return yaml.safe_dump(d, default_flow_style=False, sort_keys=True)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--helm", required=True)
    ap.add_argument("--kustomize", required=True)
    ap.add_argument("--golden")
    ap.add_argument("--write-golden", action="store_true")
    ap.add_argument("--namespace", default="contentremixer",
                    help="install namespace; absent ns on namespaced kinds "
                         "canonicalises to this")
    args = ap.parse_args()

    helm = {rkey(d): d for d in load_stream(args.helm, args.namespace)}
    kust = {rkey(d): d for d in load_stream(args.kustomize, args.namespace)
            if not is_excluded(d)}

    # ---- Check 1: inventory parity -------------------------------------------
    missing = sorted(set(kust) - set(helm))     # in overlay, not in chart
    extra = sorted(set(helm) - set(kust))        # in chart, not in overlay
    inv_ok = not missing and not extra
    print(f"inventory: helm={len(helm)} overlay(filtered)={len(kust)}")
    if missing:
        print("\nMISSING from chart (Layer-B regression):")
        for k in missing:
            print(f"  - {k[0]}/{k[1] or '-'}/{k[2]}")
    if extra:
        print("\nEXTRA in chart (not in overlay):")
        for k in extra:
            print(f"  + {k[0]}/{k[1] or '-'}/{k[2]}")
    if inv_ok:
        print("inventory parity: OK (identical resource set after exclusions)")

    # ---- Check 2: normalised field diff --------------------------------------
    diff_lines = []
    for key in sorted(set(helm) & set(kust)):
        h = render(helm[key]).splitlines(keepends=True)
        k = render(kust[key]).splitlines(keepends=True)
        if h != k:
            label = f"{key[0]}/{key[1] or '-'}/{key[2]}"
            diff_lines.extend(
                difflib.unified_diff(
                    k, h, fromfile=f"overlay:{label}", tofile=f"chart:{label}"
                )
            )
    actual = "".join(diff_lines)

    if args.write_golden and args.golden:
        with open(args.golden, "w") as fh:
            fh.write(actual)
        print(f"\nwrote golden baseline -> {args.golden} ({len(diff_lines)} lines)")
        return 0 if inv_ok else 1

    golden = ""
    if args.golden:
        try:
            with open(args.golden) as fh:
                golden = fh.read()
        except FileNotFoundError:
            golden = ""

    diff_ok = actual == golden
    if diff_ok:
        n = len([l for l in diff_lines if l.startswith(("+", "-")) and not l.startswith(("+++", "---"))])
        print(f"\nnormalised field diff: matches golden baseline ({n} documented residual lines)")
    else:
        print("\nnormalised field diff DRIFTED from golden baseline:")
        for line in difflib.unified_diff(
            golden.splitlines(keepends=True), actual.splitlines(keepends=True),
            fromfile="golden", tofile="actual",
        ):
            sys.stdout.write(line)
        print("\n(If this drift is intended, re-run with --write-golden and "
              "update docs/design/isi-8530-chart-kustomize-equivalence.md.)")

    return 0 if (inv_ok and diff_ok) else 1


if __name__ == "__main__":
    sys.exit(main())
