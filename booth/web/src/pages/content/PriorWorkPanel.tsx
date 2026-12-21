import { useEffect, useState } from "react";

import { Badge, Button } from "../../ui";
import type { BadgeTone } from "../../ui";
import { Spinner } from "../../components/Loader";
import { ApiError } from "../../app/api";
import { contentApi } from "./api";
import { timeAgo } from "./time";
import type { PriorWorkItem } from "./types";

// PriorWorkPanel is the read-only MemKeys work-done history for a draft
// (ISI-8455 WS B4): deliverables produced, reviewer feedback that drove rework,
// and decisions/publishes, newest-first. It fetches once on open — this is
// historical data, so no polling. MemKeys is augmentation, never the critical
// path: an unwired or unreachable server degrades to a quiet "history
// unavailable" note, never an error that blocks the page.
// See docs/design/isi-8455-booth-prior-work-panel.md.

// Each conceptual kind reads at a glance: a deliverable is progress (info), a
// decision is a settled gate (success), feedback is a change request (warning).
const kindMeta: Record<string, { label: string; tone: BadgeTone }> = {
  deliverable: { label: "Deliverable", tone: "info" },
  decision: { label: "Decision", tone: "success" },
  feedback: { label: "Feedback", tone: "warning" },
};

function metaFor(kind: string): { label: string; tone: BadgeTone } {
  return kindMeta[kind] ?? { label: kind || "Fact", tone: "neutral" };
}

export interface PriorWorkPanelProps {
  contentId: string;
}

export function PriorWorkPanel({ contentId }: PriorWorkPanelProps) {
  const [items, setItems] = useState<PriorWorkItem[] | null>(null);
  const [available, setAvailable] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);

  useEffect(() => {
    let live = true;
    setLoading(true);
    setError(null);
    contentApi
      .priorWork(contentId)
      .then((res) => {
        if (!live) return;
        setItems(res.items ?? []);
        setAvailable(res.available);
      })
      .catch((e) => {
        if (!live) return;
        setError(e instanceof ApiError ? e.message : "Could not load prior work.");
      })
      .finally(() => {
        if (live) setLoading(false);
      });
    return () => {
      live = false;
    };
  }, [contentId]);

  return (
    <section className="rounded-lg border border-border bg-surface shadow-card">
      <header className="flex items-center justify-between gap-3 border-b border-border px-4 py-3">
        <div className="flex items-center gap-2">
          <h3 className="text-sm font-semibold text-text">Prior work</h3>
          {items && items.length > 0 ? (
            <Badge tone="neutral">{items.length}</Badge>
          ) : null}
        </div>
        {loading ? <Spinner size={14} /> : null}
      </header>

      {error ? (
        <div className="flex items-center justify-between gap-2 px-4 py-6">
          <p className="text-sm text-warn">{error}</p>
          <Button variant="ghost" size="sm" onClick={() => setItems(null)}>
            Retry
          </Button>
        </div>
      ) : loading && !items ? (
        <p className="px-4 py-6 text-center text-sm text-text-muted">Loading history…</p>
      ) : !available ? (
        <p className="px-4 py-6 text-center text-sm text-text-muted">
          Work history is unavailable — the memory service is not connected.
        </p>
      ) : !items || items.length === 0 ? (
        <p className="px-4 py-6 text-center text-sm text-text-muted">
          No prior work recorded yet. Deliverables, feedback, and publishes for
          this draft will appear here.
        </p>
      ) : (
        <ul className="divide-y divide-border">
          {items.map((it) => (
            <PriorWorkRow key={it.id} item={it} />
          ))}
        </ul>
      )}
    </section>
  );
}

function PriorWorkRow({ item }: { item: PriorWorkItem }) {
  const [open, setOpen] = useState(false);
  const meta = metaFor(item.kind);
  const detail = item.detail ?? {};
  const detailKeys = Object.keys(detail);

  return (
    <li className="flex flex-col gap-1.5 px-4 py-3">
      <div className="flex flex-wrap items-center gap-2">
        <Badge tone={meta.tone} dot>
          {meta.label}
        </Badge>
        <span className="text-sm font-medium text-text">{item.summary || item.event}</span>
        <span className="ml-auto text-xs text-text-muted">{timeAgo(item.eventTime)}</span>
      </div>

      <p className="text-xs text-text-muted">
        {item.event}
        {item.agent ? ` · ${item.agent}` : ""}
      </p>

      {item.text ? (
        <div className="text-sm text-text">
          {open ? (
            <p className="whitespace-pre-wrap">{item.text}</p>
          ) : (
            <p className="line-clamp-2 whitespace-pre-wrap text-text-muted">{item.text}</p>
          )}
          {item.text.length > 140 ? (
            <button
              type="button"
              className="mt-1 text-xs font-medium text-primary hover:underline"
              onClick={() => setOpen((v) => !v)}
            >
              {open ? "Show less" : "Show more"}
            </button>
          ) : null}
        </div>
      ) : null}

      {detailKeys.length > 0 ? (
        <dl className="mt-0.5 flex flex-wrap gap-x-4 gap-y-0.5 text-xs text-text-muted">
          {detailKeys.map((k) => (
            <div key={k} className="flex gap-1">
              <dt className="font-medium">{k}</dt>
              <dd className="max-w-[16rem] truncate">{String(detail[k])}</dd>
            </div>
          ))}
        </dl>
      ) : null}
    </li>
  );
}
