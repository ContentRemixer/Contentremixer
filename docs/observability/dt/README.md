# ContentRemixer — Dynatrace SLOs & Alerts (ISI-8346 / ISI-8323 C4)

Observability-as-code for the ISI-8323 plan **§6 Alerting / SLOs**. These are the SLO and
Davis-anomaly-detector definitions that turn the Phase-1 instruments into monitored objectives
and the ISI-8318 silent-no-op into a firing alert.

> **Status: authored & DQL-validated, NOT YET APPLIED (blocked).** Every DQL here passes
> `dtctl verify query` for syntax. They are **dormant templates**: all three SLO signals and
> the alert queries reference metrics that are **not yet live in DT** (`oat05854`, the `prod` dtctl context — the tenant the cluster is configured to use per the board, 2026-12-16).
> Applying them now would create no-data objects. They land as a quick `dtctl apply` the moment
> the upstream chain deploys. See **Dependencies** below.

## Dependency chain (why this is blocked)

**Target DT tenant: `oat05854` (`prod` dtctl context).** Per the board (2026-12-16) the
k8squad-test cluster is configured to use `oat05854`, so all C4 objects (and the C1–C3
dashboards) are built there. NOTE a routing caveat: as of 2026-12-16 `oat05854` carries the
cluster's k8s/operator infra metrics (`controller_runtime.*`, `go_godebug.*`, envoy, capi) but
**no `contentremixer.*` custom OTLP metrics**; those (the 3 pre-existing operator signals
`fulfillment.parked`/`fulfillment.queue_depth`/`persona.chunk_count`) are currently visible on
`meo7740d`, not `oat05854`. So the app's OTLP egress and `oat05854` are not yet aligned — see
the egress action below.

C4 depends on **C1** (Health dashboard defines the signals), which depends on **B2** (deploy to
k8squad-test) → **B1** (collector) → the Phase-1 instruments. **None** of the C4
signals exist yet in `oat05854`:

| C4 SLO / alert | Needs metric | Child | Owner |
|---|---|---|---|
| Dispatch satisfiability + guard | `contentremixer.dispatch.requests_total{outcome}` | A1 | Architect |
| Booth availability + p95 | `http.server.request.duration`, `http.response.status_code` | A5 | Architect |
| Media actor success | `contentremixer.substrate.actors.spawned_total`, `contentremixer.media.run_total`, `contentremixer.substrate.result.received_total` | A3, A4 | Architect |

All three then require **B1** (collector multi-service intake + sampling, DevOps) and **B2**
(deploy operator+substrate+booth OTLP env to k8squad-test, DevOps) before any metric reaches DT.

**Egress alignment (DevOps, B2):** the collector's `DT_OTLP_ENDPOINT` (the out-of-band
`dynatrace-otlp` Secret; repo shows only `REPLACE_ENV_ID`) must target **`oat05854`** so the
A1/A3/A4/A5 signals land in the tenant where these SLOs/alerts and the C1–C3 dashboards live.
Today the app's custom OTLP is visible on `meo7740d`, not `oat05854`.

**Unblock = A1/A3/A4/A5 (Architect) land → B1/B2 (DevOps) deploy **with OTLP egress pointed at
`oat05854`** → C1 built → apply + run the acceptance test below.**

## Files

```
slo/dispatch-satisfiability.slo.yaml   SLO: 1 - unsatisfiable/total ≥ 99.9%   (A1)
slo/booth-availability.slo.yaml        SLO: non-5xx ratio ≥ 99.9%             (A5)
slo/media-actor-success.slo.yaml       SLO: delivered/spawned ≥ 99%           (A3,A4)
alerts/dispatch-unsatisfiable-guard.anomaly.yaml   ANY unsatisfiable/no_handler in 5m  (A1) ← acceptance target
alerts/booth-5xx-availability.anomaly.yaml         5xx ratio > 0.1% for 5m             (A5)
alerts/booth-latency-p95.anomaly.yaml              p95 > 1.5s budget for 5m            (A5)
alerts/substrate-result-failure.anomaly.yaml       result outcome failure/auth_rejected (A3)
alerts/substrate-spawn-no-result-gap.anomaly.yaml  spawned ≫ results ~15m (crash loop)  (A3,A4)
```

## Apply (after B2 deploys and C1 confirms the signals)

```bash
for f in slo/*.slo.yaml alerts/*.anomaly.yaml; do
  dtctl --context prod diff  -f "$f"     # inspect create/update
  dtctl --context prod apply -f "$f" --plain
done
```

**First-apply checks** (cheap, do them once):
1. Confirm the DT metric key form for the OTLP counters. OTLP `*_total` sums may ingest with a
   different suffix/delta handling than the raw name; adjust `sum(...)` targets if `dtctl query`
   on the indicator returns no rows while data is flowing.
2. Confirm `http.response.status_code` and `service.name=="contentremixer-booth"` are the actual
   DT attribute/value forms from the booth otelhttp exporter; fix the booth filters if not.
3. Round-trip each applied object with `dtctl get slo <id> -o yaml` / `dtctl get settings <id>`
   to capture the normalized field casing for future edits.

## Acceptance test — synthetic failure injection (the ISI-8318 guard)

The C4 acceptance is: *"alerts fire on synthetic failure injection for the dispatch-satisfiability
guard."* Once A1 is deployed:

1. Inject one unsatisfiable dispatch — assign a comment to a MEDIA persona the ContentFulfiller
   cannot satisfy (the exact ISI-8318 repro), or seed an `illustration_requests` row that resolves
   to `outcome=no_handler`. This increments
   `contentremixer.dispatch.requests_total{outcome="rejected_unsatisfiable"|"no_handler"}`.
2. Verify the counter moved:
   ```bash
   dtctl --context prod query 'timeseries n=sum(contentremixer.dispatch.requests_total,
     filter:{in(outcome,array("rejected_unsatisfiable","no_handler"))}), from:now()-15m' -o json --plain
   ```
3. Within ~5m the `dispatch-unsatisfiable-guard` detector raises a Davis problem
   (`event.name = "ContentRemixer dispatch unsatisfiable (ISI-8318 guard)"`). Confirm:
   ```bash
   dtctl --context prod query 'fetch events | filter dt.davis.is_root_cause or event.name
     == "ContentRemixer dispatch unsatisfiable (ISI-8318 guard)" | sort timestamp desc | limit 5' -o json --plain
   ```
4. Guard trips at **any** occurrence (`violatingSamples:1`) — satisfiability < 100% in the window.

## Tuning notes

- Targets (99.9 / 99.9 / 99) and the p95 budget (1.5s), the gap tolerance (2), and windows are
  initial values from plan §6; retune against the live distributions when C2 (Performance) lands.
- All detectors set `alertOnMissingData:false` so dormancy produces no false alerts.
- Cardinality: alert `by:{}` dimensions are bounded enums only (kind/target/outcome), per plan §3.
