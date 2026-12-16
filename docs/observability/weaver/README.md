# ContentRemixer telemetry — Weaver registry (O11y-1 / ISI-7158, ISI-8323)

This directory holds the [OpenTelemetry Weaver](https://github.com/open-telemetry/weaver)
semantic-convention registry for all custom `contentremixer.*` telemetry, plus the codegen
that emits type-safe Go stubs:

- **Phase-2 persona/RAG** (`contentremixer.persona.*`, `contentremixer.rag.*`) — O11y-1 /
  ISI-7158, seeded from the machine-readable observability spec
  [`../phase2-personas-rag.observability.yaml`](../phase2-personas-rag.observability.yaml)
  (ISI-7156, strategy §4.7/§3).
- **Phase-1 instrumentation** (`contentremixer.dispatch.*`, `contentremixer.run.*`,
  `contentremixer.substrate.*`, `contentremixer.media.*`) — ISI-8323 §4.1–§4.4, instrumented
  by A1–A4 and promoted into this registry by A6 (ISI-8340), mirroring the shipped
  instrumentation names exactly. Includes the span names (`dispatch.fulfill`,
  `substrate.spawn`, `substrate.result`, `media.actor.run`) and the `dispatch.unsatisfiable`
  WARN log event — the ISI-8318 silent-no-op carrier.

This registry is the authoritative source for all custom metric/span/log-event names, units,
instrument kinds, attribute enums and cardinality classes ("semantic conventions are
contracts"): the names are greppable constants, and a typo is a compile error.

## Layout

```
weaver/
├── registry/              # the semantic-convention registry (checked by `weaver registry check`)
│   ├── manifest.yaml       # registry manifest (definition_manifest/2.0)
│   ├── common.yaml         # shared persona/RAG attributes + bounded enums
│   ├── otel-referenced.yaml# OTel attrs referenced (not owned) by custom metrics
│   ├── persona.yaml        # contentremixer.persona.* metrics
│   ├── rag.yaml            # contentremixer.rag.* metrics
│   ├── dispatch.yaml       # contentremixer.dispatch.* metrics + span + unsatisfiable event (A1)
│   ├── run.yaml            # contentremixer.run.transitions_total (A2)
│   ├── substrate.yaml      # contentremixer.substrate.* metrics + spawn/result spans (A3)
│   └── media.yaml          # contentremixer.media.run_total + media.actor.run span (A4)
├── templates/go/          # Weaver codegen for the Go stubs
│   ├── weaver.yaml         # target config + JQ shaping filter (metrics, spans, events, attributes)
│   └── metricconv.go.j2    # MiniJinja template
└── generate.sh            # check + generate + gofmt
```

Generated output: [`app/internal/telemetry/metricconv/metricconv.go`](../../../app/internal/telemetry/metricconv/metricconv.go)
(`// Code generated … DO NOT EDIT`). The package is dependency-free (stdlib only): it
exposes metric-name constants (`MetricPersonaReconcileTotal`, `MetricDispatchRequestsTotal`, …),
span-name constants (`SpanDispatchFulfill`, …), log-event-name constants
(`EventDispatchUnsatisfiable`), attribute-key constants (`AttrResult`, `AttrDispatchOutcome`, …),
bounded enum types (`type Result string`, `type DispatchOutcome string`, …), and a `Metrics`
registry with a `Lookup` helper. The Phase-1 instrumentation references these constants
directly (`app/internal/dispatch/metrics.go`, `app/internal/fulfill/metrics.go`,
`app/internal/substrate/{metrics,server}.go`) — no stringly-typed names. Instrument/span/log
construction against an OTel meter/tracer is wired by each component's instrumentation
(persona/RAG: O11y-2/O11y-3; dispatch/run/substrate/media: ISI-8323 A1–A4) on top of them.

### Span & event groups

Span and event names are modelled as `type: span` / `type: event` groups. A span group's
on-the-wire name is its group `id` with the `span.` prefix stripped (so
`span.dispatch.fulfill` → the `SpanDispatchFulfill = "dispatch.fulfill"` constant); event
groups carry an explicit `name`. Their unbounded attributes (`dispatch.request_id`,
`dispatch.thread_id`, `substrate.actor_id`, `dispatch.reason`) get `Attr*` constants too but
are **span/log/exemplar-only** — never metric labels (cardinality policy below). The Node
`media.actor.run` span owns its own name constant on the tool side and emits bare attribute
keys (`media.model`, `outcome`, `asset.bytes`), documented on that group's `brief`.

## Validate & regenerate

Requires the Weaver CLI (`weaver >= 0.28.0`):

```sh
# gate (must pass):
weaver registry check -r docs/observability/weaver/registry --future

# regenerate the Go stubs:
docs/observability/weaver/generate.sh
```

## Cardinality policy (spec §3)

| attribute        | class          | notes                                                          |
| ---------------- | -------------- | -------------------------------------------------------------- |
| `persona_name`   | bounded-at-p2  | metric label only while DevRel count is small; series-budget capped |
| `owner_subject`  | bounded-at-p2  | pseudonymous OIDC sub; hashed where cross-tenant-visible; never in log body |
| `run.agent`      | bounded        | agent roster (ISI-8323 §4.2 Q4); metric label, series-budget capped |
| `media.model`    | bounded        | configured `MEDIA_IMAGE_MODEL` aliases; metric label           |
| `source_url`     | unbounded      | span/log/exemplar ONLY — rejected from metric pipelines        |
| `db.query.text`  | unbounded      | span-only, parameterized                                       |
| `chunk.id`       | unbounded      | span/log/exemplar only                                         |
| `dispatch.request_id`, `dispatch.thread_id`, `substrate.actor_id` | unbounded | span attribute ONLY — correlation ids, never metric labels |
| `dispatch.reason`    | unbounded (error string) | span + `dispatch.unsatisfiable` log event only |

`owner_subject`, `source_url`, `db.query.text`, `chunk.id`, `dispatch.request_id`,
`dispatch.thread_id`, `substrate.actor_id` and `dispatch.reason` are **not** metric attributes
and are therefore not emitted as metric labels by these stubs; they belong on spans/logs/exemplars
and (for the Phase-1 ids) are declared on the span/event groups so they still get `Attr*`
constants for consistent, typo-free use in span/log instrumentation.

## OTel-owned metrics (not redefined here)

The observability spec also lists metrics that follow upstream OpenTelemetry conventions and
are emitted by instrumentation libraries, not by hand. They are intentionally **not**
redefined in this registry (to avoid forking upstream semantics):

- `gen_ai.client.operation.duration`, `gen_ai.client.token.usage` (OTel gen_ai)
- `db.client.operation.duration`, `db.client.connection.{count,pending_requests,max}` (OTel db)

The two OTel attributes that custom metrics *do* reference (`gen_ai.request.model`,
`db.operation.name`) are mirrored in `otel-referenced.yaml` so the registry resolves and
`weaver registry check` passes offline without cloning the upstream semconv registry.
