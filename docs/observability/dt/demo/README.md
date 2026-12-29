# ContentRemixer + K8squad — Demo Observability Dashboard (ISI-8656 / parent ISI-8652)

The saved Dynatrace view for the **Jan 6 2027 Dynatrace-director demo**. The observability story is
the demo's differentiator: both CR and K8squad are OTel-instrumented and the lab collector exports to
the Dynatrace **lab tenant `meo7740d`** (`dtctl` context `k8squad`).

> **Status: authored & per-query DQL-validated, NOT YET DEPLOYED (blocked on telemetry).**
> Every tile query passes `dtctl query` for syntax. The dashboard is a one-command deploy the moment
> real actor-run telemetry lands in `meo7740d`. It is **not** deployed yet because the tenant is
> currently a telemetry blackout (see below) and the `dt-app-dashboards` deploy validator gates on
> non-empty data. We will **not** seed synthetic/fabricated spans for a Dynatrace-director audience —
> the demo must show real actor-run traces.

## What it shows

| Section | Tiles | Backed by |
|---|---|---|
| **A — Actor-Run Golden Path** | dispatch requests by outcome, dispatch p95, fulfillment outcomes (donut), actor-run span types, total dispatches | `contentremixer.dispatch.requests_total{contentremixer.dispatch.outcome}`, `contentremixer.dispatch.duration`, `dispatch.fulfill` spans |
| **B — Actor-Run Traces** | recent `dispatch.fulfill` spans (kind/target/outcome/duration/trace.id), recent CR spans (all) | `fetch spans` in ns `contentremixer` |
| **C — Service / Agent-Orchestration Overview** | spans by service, span activity over time by service | `fetch spans ... by:{service.name}` — **auto-captures K8squad agents + MemKeys** when they export |
| **D — RAG / Execution-Memory Pipeline** | rag store up, rag retrieve matches, GenAI gateway p95 | `contentremixer.rag.*`, `gen_ai.client.operation.duration` |
| **E — Logs & Infra Health** | unsatisfiable dispatch logs, pod phase by namespace | `dispatch.unsatisfiable` WARN log carrier, `k8s.pod.phase` |

## Verified telemetry inventory (from CR instrumentation code, 2026-12-29)

- **Spans:** `DevRelPersona.Reconcile`, `dispatch.fulfill`, `persona.condition`, `rag.chunk`,
  `rag.embed`, `rag.retrieve.embed`, `rag.scrape`, `rag.store.query`, `rag.store.upsert`.
  `dispatch.fulfill` attrs: `contentremixer.dispatch.{kind,target,outcome,request_id,thread_id,reason}`.
- **Metrics:** `contentremixer.dispatch.requests_total`, `contentremixer.dispatch.duration`,
  `contentremixer.persona.*`, `contentremixer.rag.*`, `gen_ai.client.operation.duration`,
  `db.client.operation.duration`.
- **Logs:** `dispatch.unsatisfiable` WARN carrier (the ISI-8318 silent-no-op made visible).

## ⚠ Instrumentation gaps vs. the ISI-8656 deliverable

The deliverable names two panels with **no backing telemetry in the CR codebase today**:

1. **Golden-path rule-injection events** — not emitted as any span/metric/log by CR. This is a
   K8squad / agentsubstrate concept; needs instrumentation on that side (owner: Architect, ISI-8323 lane A).
2. **MemKeys execution-memory calls** — the CR-side MemKeys client (`app/internal/memkeys`) has no
   tracing; the MemKeys Rust service's OTel export is unconfirmed. Panel **C** will surface MemKeys
   spans automatically **if** the service exports OTel to the lab collector; otherwise this needs
   MemKeys-side instrumentation.

Until those land, the demo narrative for rule-injection / MemKeys rides on panel C (service overview)
plus the RAG / execution-memory pipeline (panel D). Escalated to parent ISI-8652 as a demo-scope decision.

## Blocked on — the telemetry must flow first

As of 2026-12-29 the lab tenant `meo7740d` has **only 3 `DevRelPersona.Reconcile` spans (Dec 24,
pre-teardown)**, 0 logs/24h, and no live collector output — the fresh 1.37 vanilla cluster
(ISI-8651 reprovision) is not yet emitting. The collector config (`deploy/overlays/k8squad-test/
collector/otel-collector-config.yaml`) is **correct**: traces/metrics/logs pipelines all export to
`otlphttp/dynatrace` (memory_limiter first, batch last, tail_sampling + PII redaction present).

**Unblock = collector live on the fresh cluster + CR backend wired (ISI-8625) + one real actor-run
producing `dispatch.fulfill` spans.** The critical-path chain is ISI-8647 → ISI-8645 → **ISI-8625**
→ ISI-8621 (finalize-export) → ISI-8623.

## Deploy (one command, the moment telemetry lands)

```bash
dtctl config use-context k8squad   # lab tenant meo7740d — where the demo collector exports
bash /path/to/dt-app-dashboards/scripts/deploy_dashboard.sh \
  docs/observability/dt/demo/demo-observability.dashboard.json
```

The deploy script validates (all queries must return data) then `dtctl apply`s. On success it prints
the dashboard URL — **bookmark it as the one-click demo view** (deliverable 3) and capture fallback
screenshots during the Jan 5 rehearsal (deliverable 4).

### Tenant alignment note

This dashboard targets **`meo7740d`** (the demo collector's `DT_OTLP_ENDPOINT`). The sibling
SLO/alert IaC in `../slo` + `../alerts` was retargeted to `oat05854` (ISI-8346). For the demo,
keep the collector egress and this dashboard on the **same** tenant (`meo7740d`); if the demo egress
moves, re-point both.
