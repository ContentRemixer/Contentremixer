#!/usr/bin/env python3
"""assert-collector-policies.py — ISI-8341 (plan §5) structural policy gate.

`validate-collector-config.sh` proves every configured component EXISTS in the
contrib distro. This complements it by proving the pipeline's non-negotiable
*invariants* hold — the ones a plain `validate` cannot see because they are about
ordering and semantics, not component presence:

  1. memory_limiter is FIRST and batch is LAST in every pipeline (strategy §8).
  2. k8sattributes is present and resourcedetection is absent (in-cluster only).
  3. redaction/pii never runs on the metrics pipeline; transform/cardinality runs
     ONLY on metrics; tail_sampling runs ONLY on traces.
  4. Failure-mode traces are provably retained: tail_sampling carries keep-100%
     string_attribute policies for dispatch.outcome in {rejected_unsatisfiable,
     no_handler} and for result.outcome=failure, and NO tail_sampling policy and
     NO `filter`/`drop` processor on the traces pipeline can sample them away.
  5. The single egress is otlphttp/dynatrace (no second backend).

Exit non-zero (with a human-readable reason) on the first violated invariant.
Run from anywhere; resolves the config relative to the repo. Needs PyYAML.
"""
import os
import sys

try:
    import yaml
except ImportError:  # pragma: no cover
    sys.exit("ERROR: PyYAML is required (pip install pyyaml)")

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
COLLECTOR_DIR = os.path.join(ROOT, "deploy", "overlays", "k8squad-test", "collector")
# Every collector config in the overlay must hold the invariants. The main
# Collector carries traces/metrics/logs; the ISI-8348 per-node log agent carries
# only logs — the traces-only checks (4/4b) are skipped where there is no traces
# pipeline, but ordering/placement/single-egress apply to both.
CONFIGS = [
    os.path.join(COLLECTOR_DIR, "otel-collector-config.yaml"),
    os.path.join(COLLECTOR_DIR, "logs-daemonset-config.yaml"),
]

errors: list[str] = []


def check(config_path: str) -> None:
    tag = os.path.basename(config_path)

    def fail(msg: str) -> None:
        errors.append(f"[{tag}] {msg}")

    with open(config_path, encoding="utf-8") as fh:
        cfg = yaml.safe_load(fh)

    pipelines = cfg.get("service", {}).get("pipelines", {})
    if not pipelines:
        fail("no service.pipelines")
        return

    # 1. memory_limiter first / batch last in every pipeline.
    for name, pipe in pipelines.items():
        procs = pipe.get("processors", []) or []
        if not procs:
            fail(f"pipeline {name!r} has no processors")
            continue
        if procs[0] != "memory_limiter":
            fail(f"pipeline {name!r}: memory_limiter must be FIRST, got {procs[0]!r}")
        if procs[-1] != "batch":
            fail(f"pipeline {name!r}: batch must be LAST, got {procs[-1]!r}")

    processors = cfg.get("processors", {})

    # 2. k8sattributes present; resourcedetection absent.
    if not any(p == "k8sattributes" or p.startswith("k8sattributes/") for p in processors):
        fail("k8sattributes processor is required (in-cluster enrichment)")
    if any(p == "resourcedetection" or p.startswith("resourcedetection/") for p in processors):
        fail("resourcedetection must NOT be configured (k8sattributes only)")

    # 3. pipeline-placement invariants.
    metrics_procs = pipelines.get("metrics", {}).get("processors", []) or []
    traces_procs = pipelines.get("traces", {}).get("processors", []) or []
    logs_procs = pipelines.get("logs", {}).get("processors", []) or []

    if any(p.startswith("redaction") for p in metrics_procs):
        fail("redaction/pii must NOT run on the metrics pipeline")
    if any(p.startswith("transform/cardinality") for p in traces_procs + logs_procs):
        fail("transform/cardinality is metrics-only (it would strip trace attrs)")
    if any(p.startswith("tail_sampling") for p in metrics_procs + logs_procs):
        fail("tail_sampling is traces-only")

    # 4. Failure-mode retention — only where a traces pipeline exists (the log
    #    agent has none; traces stay on the main Collector).
    if "traces" in pipelines:
        ts_key = next((p for p in traces_procs if p.startswith("tail_sampling")), None)
        if ts_key is None:
            fail("traces pipeline must run tail_sampling")
        else:
            ts = processors.get(ts_key, {}) or {}
            policies = ts.get("policies", []) or []

            def string_values(attr_key: str) -> set[str]:
                """Union of string_attribute values across policies keyed on attr_key."""
                vals: set[str] = set()
                for pol in policies:
                    if pol.get("type") == "string_attribute":
                        sa = pol.get("string_attribute", {}) or {}
                        if sa.get("key") == attr_key:
                            vals.update(sa.get("values", []) or [])
                return vals

            dispatch_vals = string_values("dispatch.outcome")
            for required in ("rejected_unsatisfiable", "no_handler"):
                if required not in dispatch_vals:
                    fail(
                        f"tail_sampling must keep dispatch.outcome={required!r} "
                        "(failure mode must never be sampled away)"
                    )
            if "failure" not in string_values("result.outcome"):
                fail("tail_sampling must keep result.outcome='failure' (substrate failure mode)")

        # 4b. No drop/filter processor on the traces pipeline could remove kept traces.
        for p in traces_procs:
            base = p.split("/", 1)[0]
            if base in ("filter", "drop"):
                fail(f"traces pipeline must not carry a {base!r} processor that could drop failure traces")

    # 5. Single Dynatrace egress on every pipeline.
    for name, pipe in pipelines.items():
        exporters = pipe.get("exporters", []) or []
        if exporters != ["otlphttp/dynatrace"]:
            fail(f"pipeline {name!r} egress must be exactly [otlphttp/dynatrace], got {exporters}")


for config in CONFIGS:
    if not os.path.isfile(config):
        errors.append(f"[{os.path.basename(config)}] config not found at {config}")
        continue
    check(config)

if errors:
    print("FAIL: collector policy invariants violated:", file=sys.stderr)
    for e in errors:
        print(f"  - {e}", file=sys.stderr)
    sys.exit(1)

print("OK: collector policy invariants hold across all configs "
      "(ordering, placement, failure-mode retention, single egress).")
