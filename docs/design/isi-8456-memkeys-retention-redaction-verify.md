# ISI-8456 (WS B6) — MemKeys retention / redaction verification

**Status:** verified 2026-12-20 · Author: Architect (Winston)
**Epic:** ISI-8444 (Option-B MemKeys) · **Depends on:** B1 ISI-8449, B2 ISI-8453
**Scope of this doc:** plan decision #3 — "store full content bodies" — carries a
privacy caveat. This verifies (1) MemKeys durability/backup matches the content
store, and (2) redaction of free-text bodies holds.

---

## 1. What B6 shipped alongside this verification

- **Observability** (`app/memkeys/metrics.go`): `contentremixer.memkeys.request.{total,duration}`
  on the single network chokepoint (`Client.do`), labelled `operation`
  (store|fetch|search|traverse), `kind` (write|read), `outcome` (ok|error) and —
  on error — a bounded taxonomy `code`. Wired to the existing OTLP meter provider
  the same no-op-until-exporter way as `fulfill`/`gitsource` (ISI-8137). This is
  the fail-open visibility: the Recorder swallows a write error, but the error
  counter still fires, so a silent MemKeys outage is observable.
- **Redaction** (`app/memkeys/redact.go`): `RedactSecrets` is now the
  `NewRecorder` default `BodyFilter`. Every free-text body is secret-scrubbed
  before it leaves the process.
- **Tests**: fail-open paths for B1 client (transport failure, 401/501 taxonomy,
  `Retriable`) and B2 write points (store error swallowed, nil recorder no-op)
  were already covered by B1/B2; B6 adds metric-recording tests (write/read ×
  ok/fail), the error→label classification table, and redaction tests. Package
  coverage 90.9%. **B3 recall tests follow when B3 (ISI-8454) merges** — recall
  code is not on `main` yet, so its fail-open coverage lands with that WS.

---

## 2. Durability / backup — does MemKeys match the content store?

Checked live on `k8squad-test` 2026-12-20.

| | Content store (authoritative) | MemKeys (augmentation) |
|---|---|---|
| Engine | Postgres / pgvector | Postgres / pgvector |
| Workload | `statefulset/pgvector` (ns `contentremixer`), 1 replica | `statefulset/memkeys-postgres` (ns `memkeys`), 1 replica |
| Volume | PVC `pgvector-data-pgvector-0`, 5Gi, `local-path`, RWO | PVC `data-memkeys-postgres-0`, 2Gi, `local-path`, RWO |
| Reclaim policy | `local-path` → Delete | `local-path` → Delete |
| Backup CronJob | **none** | **none** |

**Verdict: durability matches.** MemKeys storage is the *same shape* as the
content store — single-replica Postgres on a `local-path` PVC, no automated
backup — so MemKeys introduces **no weaker durability guarantee** than the data
the org already trusts to the content store.

Two honest caveats, neither a B6 blocker:

1. **Neither store is backed up.** `local-path` is node-local with reclaim=Delete;
   a node loss loses the volume. This is a *pre-existing, shared* gap, not
   something MemKeys adds. If the org wants durable content, that is a content-store
   decision (a `pg_dump` CronJob to the `nfs-csi` default class, which *is*
   reclaim=Retain) and MemKeys should ride the same policy. Tracked as a note on
   the epic, not gated here.
2. **MemKeys needs *less* durability, not more.** By contract (§5, and the
   fail-open design in `facts.go`) memory is augmentation, never the critical
   path: losing MemKeys data degrades writer-conditioning recall quality but
   never loses a content deliverable. So "matches the content store" is already
   *above* the bar MemKeys requires.

---

## 3. Redaction — does it hold?

**Policy.** Full bodies are stored on purpose (decision #3) — the whole point is
to remember the draft, the decision, the feedback. The privacy risk is not the
intended payload; it is a **secret a human pastes by accident** into a free-text
field (a token in a "here's the failing request" review note, a key in a pasted
stack trace). `RedactSecrets` targets exactly that: credential-*shaped*
substrings, leaving ordinary prose and the content draft itself intact.

**What it catches** (see `redact.go`, verified by `redact_test.go`):

- GitHub tokens — classic `ghp_…`, fine-grained `github_pat_…`, and the
  `gho_/ghs_/ghr_/ghu_` family.
- AWS access key ids — `AKIA…`/`ASIA…`.
- JWT / compact JWS (three base64url segments) — the exact shape of a MemKeys
  HS256 run token, so a pasted one cannot be re-stored.
- PEM `-----BEGIN … PRIVATE KEY-----` blocks.
- Labelled secrets — `password|secret|api_key|access_token|…` `=`/`:` value;
  the label is kept, the value masked, so a reader learns *what* was present
  without seeing it.

**Where it applies.** `NewRecorder` wires `RedactSecrets` as the default
`BodyFilter`; `record()` runs it on the free-text `Body.Text` of **every** write
point (deliverable / decision / feedback) before building the envelope. Proven
end-to-end by `TestRecorderDefaultRedacts`: a token pasted into request-changes
feedback is masked while the surrounding prose survives. A deployment that wants
verbatim storage must opt out explicitly (`r.BodyFilter = nil`).

**Known ceiling** (marked `ponytail:` in `redact.go`): it is pattern-based, not
an exhaustive secret scanner — it covers the token shapes we actually mint and
consume, not every conceivable secret. A miss is no worse than the prior state
(nil filter = full body), so this is strictly a tightening. Upgrade path: add
patterns as new credential shapes appear, or swap in an entropy detector if
false negatives bite.

**Structured `Body.Detail`** (model ids, asset urls, status) is *not* redacted —
it is machine metadata from the pipeline, not human free-text, and carries no
secret-paste risk. If a future caller puts untrusted text in `Detail`, redaction
should be extended to cover it; noted, not currently a path.

---

## 4. Residual items (not B6 blockers)

- **B3 recall fail-open tests** — land with ISI-8454 (recall not on `main` yet).
- **Backup policy for content store + MemKeys** — shared pre-existing gap; an
  org-level decision, flagged on epic ISI-8444.
- **Retention/TTL** — MemKeys is bitemporal (supersession closes prior
  versions); there is no hard-delete/TTL in v1. If a right-to-erasure or
  retention-window requirement appears, it is a MemKeys-server feature, not a
  contentremixer-client one.
