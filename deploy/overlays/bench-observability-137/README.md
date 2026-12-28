# Benchmark observability — collector + semconv-proxy (ISI-8580)

Step 3 of the board re-sequencing on [ISI-8577]: stand up an OpenTelemetry
Collector **fronted by the [semconv-proxy]** in the agentsubstrate benchmark
environment so the [ISI-8536] benchmark re-eval ([ISI-8581]) runs its telemetry
through it, exercising the proxy's three new features on real traffic.

Deploy target: the dedicated 1.37 cluster **`k8squad-test-137`** (v1.37.2) — the
same cluster as the stabilized substrate (`deploy/overlays/agent-substrate-1.37`,
[ISI-8579] done). Namespace: **`bench-observability`**.

## Topology

```
benchmark workload / substrate ──OTLP──▶ semconv-proxy ──OTLP/HTTP──▶ otel-collector ──▶ backend
        (OTEL_EXPORTER_OTLP_ENDPOINT)     (:4317 grpc / :4318 http)   (:4318)            (debug; DT opt)
                                          enforce + detect + assist
```

The semconv-proxy is the **front door** (matches the ticket's "collector fronted
by the semconv-proxy"). It applies the three features, then forwards to the
collector behind it, which does the final export.

> **Forwarder port gotcha:** the proxy's forwarder speaks OTLP/**HTTP** (`POST
> /v1/{signal}`), so `backend-endpoint` is the collector's **4318**, not 4317.
> The upstream README's `:4317` example yields `malformed HTTP response` against
> a gRPC listener.

## Ingest endpoint for the benchmark ([ISI-8581])

Point the benchmark workload's OTLP exporter at the proxy:

```
OTEL_EXPORTER_OTLP_ENDPOINT=semconv-proxy.bench-observability.svc.cluster.local:4317        # gRPC
OTEL_EXPORTER_OTLP_ENDPOINT=http://semconv-proxy.bench-observability.svc.cluster.local:4318 # HTTP
```

Use OTLP **protobuf** (the SDK default). OTLP/JSON currently bypasses the
enforcement extractor (`proto: illegal wireType` → fail-open, no detection).

## Apply

```bash
# out-of-band secret first (DeepSeek key for FEATURE 3; public repo, not committed)
kubectl --kubeconfig ~/.config/capmox/k8squad-test-137.kubeconfig \
  -n bench-observability create secret generic semconv-proxy-assist --from-literal=api-key='sk-...'

kubectl --kubeconfig ~/.config/capmox/k8squad-test-137.kubeconfig \
  apply -k deploy/overlays/bench-observability-137
```

The proxy still runs and features 1+2 engage without the secret; only feature 3
(assist) needs it.

## The three features — verification evidence (2026-12-27)

Driven with `telemetrygen` (protobuf OTLP) + a direct assist call.

| # | Feature | Evidence | Status |
|---|---------|----------|--------|
| 1 | **Cardinality enforcement** | `enforcement stage enabled mode=enforce cardinality_action=drop healthy=1`; `semconv_proxy_dictionary_entries 7`, `cardinality_budget_utilization` live; signals evaluated against budget (`enforcement_actions_total{action="pass"}`). `/api/v1/suggestions` surfaced live cardinality/deprecation findings (e.g. `db.system`→`db.system.name`). | ✅ engaged |
| 2 | **Sensitive-data protection** | 25 PII-laden log records → `sensitive_detections_total{sensitivity="pii"} 25`, `{="secret"} 25`, `{="token"} 25` (email, SSN, AWS key, JWT, Bearer all detected). | ✅ detect engaged |
| 3 | **ML-assisted pipeline generation** | `POST /api/v1/builder/assist` → HTTP 200, `model":"deepseek-chat"`, PII-redacted `safe_intent`, validate-loop ran, draft config emitted. End-to-end BYO-LLM round-trip (DeepSeek, direct egress). | ✅ engaged |

### Known limitation — redaction *promotion* (upstream viper bug)

Feature 2 **detects** on all classes but runs **report-only** (detect, don't
mutate). Promoting a rule to `redact`/`block` needs
`enforcement.sensitive-data.actions: {pii.email: redact, ...}`, but the built-in
rule ids are **dotted** and viper's `.` key delimiter collapses a dotted *map
key* into nested maps — the config file cannot carry them (they decode to
`actions[pii][email]` and are dropped). Same bug blocks per-attribute
`cardinality.budgets` with dotted attr names (we use the flat `default-budget`
instead). Redaction promotion is blocked on an upstream fix (viper
`KeyDelimiter` or a direct YAML decode of the enforcement block). Detection
engages regardless. Tracked as the ISI-8580 upstream follow-up.

## Backend

Ships to a `debug` sink by default so the stack is green on any cluster with no
backend secret. To send benchmark telemetry to Dynatrace, provision the
`dynatrace-otlp` Secret and uncomment the `otlphttp/dynatrace` exporter in
`collector.yaml` (block + pipeline refs).

## Teardown (after the re-eval)

```bash
kubectl --kubeconfig ~/.config/capmox/k8squad-test-137.kubeconfig delete ns bench-observability
```

[semconv-proxy]: https://github.com/henrikrexed/semconv-proxy
[ISI-8536]: ../../../docs/design/isi-8536-benchmark-gate.md
[ISI-8577]: https://linear.app/ISI/issue/ISI-8577
[ISI-8579]: https://linear.app/ISI/issue/ISI-8579
[ISI-8581]: https://linear.app/ISI/issue/ISI-8581
