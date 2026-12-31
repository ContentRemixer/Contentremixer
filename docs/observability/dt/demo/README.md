# ContentRemixer + K8squad — Demo Observability Dashboard (ISI-8656 / parent ISI-8652)

The saved Dynatrace view for the **Jan 6 2027 Dynatrace-director demo**. The observability story is
the demo's differentiator: CR is OTel-instrumented and the lab collector exports to the Dynatrace
**lab tenant `meo7740d`** (`dtctl` context `k8squad`).

> **Status: DEPLOYED & LIVE (2026-12-29).**
> Dashboard id `0ada4d76-9615-4e36-b8bf-7cfd3fcef2a8`
> URL: https://meo7740d.dev.apps.dynatracelabs.com/ui/apps/dynatrace.dashboards/dashboard/0ada4d76-9615-4e36-b8bf-7cfd3fcef2a8
> All 13 data tiles validated against real actor-run telemetry (`VALIDATION SUCCEEDED`).

## Telemetry path (deliverable 1 — confirmed)

CR operator → OTLP gRPC → collector `otel-collector.bench-observability` → `otlphttp/dynatrace` →
`meo7740d`. Fixed via **ISI-8666** (ProxOps added the DT exporter + out-of-band `dynatrace-otlp`
Secret; the collector had been `debug`-only, silently discarding telemetry). Verified: `dispatch.fulfill`,
`dispatch.run.spawn`, `DevRelPersona.Reconcile`, `persona.condition` spans + CR metrics land in DT.

## What it shows (13 tiles, 4 sections)

| Section | Tiles |
|---|---|
| **A — Actor-Run Golden Path** | dispatches by content kind, dispatch targets, dispatch outcomes, actor-run span types, dispatch duration p95 |
| **B — Actor-Run Traces** | recent `dispatch.fulfill` spans (kind/target/outcome/duration/trace.id), recent CR spans (all) |
| **C — Live Dispatch / Fulfillment Metrics** | live dispatch runs, fulfillment queue depth by kind, concurrency in-flight |
| **D — Persona Grounding & Service Overview** | persona index chunk count, spans by service, span activity over time |

## Deployed-image signal inventory (verified in `meo7740d`, 2026-12-29)

The **deployed operator image emits a different signal set than earlier code** — the dashboard is
built against what is actually emitted:

- **Spans:** `dispatch.fulfill` (attrs `contentremixer.dispatch.{kind,target,outcome}`),
  `dispatch.run.spawn` (kind), `DevRelPersona.Reconcile`, `persona.condition`. Service
  `contentremixer-operator`, ns `contentremixer`.
- **Metrics:** `contentremixer.dispatch.run.live`, `contentremixer.fulfillment.concurrency.in_flight`,
  `contentremixer.fulfillment.queue_depth{contentremixer.fulfillment.kind}`,
  `contentremixer.fulfillment.parked`, `contentremixer.persona.chunk_count`,
  `contentremixer.persona.phase`.
- **NOT emitted by the deployed image** (so intentionally not tiled): `contentremixer.dispatch.requests_total`/
  `.duration`, all `contentremixer.rag.*`, `gen_ai.*`, `db.client.*`, and the `dispatch.unsatisfiable`
  log carrier (0 records). The bench collector also has **no `k8s_cluster` receiver**, so k8s infra
  metrics don't flow through it.

## ⚠ Instrumentation gaps vs. the original deliverable (open — ISI-8652 scope decision)

1. **Golden-path rule-injection events** — not emitted by CR.
2. **MemKeys execution-memory calls** — CR-side client untraced; MemKeys Rust OTel unconfirmed.
   Panel **Spans by service** surfaces them automatically if the service exports to the lab collector.

## Fallback (deliverable 4)

`fallback/*.json` are DQL result snapshots of the hero tiles (captured 2026-12-29) — a data-level
fallback if the live tenant flakes. **Projector-tested visual screenshots are captured at the Jan 5
rehearsal** (requires an interactive browser session with a logged-in DT tenant; not possible from the
headless agent runtime).

## Re-deploy / update (download-first)

```bash
dtctl config use-context k8squad
# UPDATE (preserve UI edits): download first, then deploy the downloaded file
dtctl get dashboard 0ada4d76-9615-4e36-b8bf-7cfd3fcef2a8 -o json --plain > demo-observability.dashboard.json
bash /path/to/dt-app-dashboards/scripts/deploy_dashboard.sh demo-observability.dashboard.json
```

This repo copy is the initial deployment; if the dashboard is edited in the DT UI, re-download before
editing here to avoid overwriting UI changes.
