import { Badge, Button } from "../../ui";
import type { BadgeTone } from "../../ui";
import { findingBlocks, SEVERITY_WARN, type ScrubFinding } from "./types";

// ScrubFindingsPanel renders the secret/PII-scrub annotations on a draft as a
// review surface (C4, ISI-7972) — NOT a silent block. A block-severity finding
// gates the approval→publish action; a reviewer resolves it (by fixing the body,
// which a C2 re-scrub drops) or explicitly waives it here. A warn-severity
// finding is advisory and never blocks (ISI-8053). The waive decision is
// attributed (waivedBy) for the §6.4 audit trail.

// A blocking finding reads as a warning; an advisory (warn) finding reads as
// info so a reviewer can tell at a glance what actually gates publish.
function toneFor(severity?: string): BadgeTone {
  return severity === SEVERITY_WARN ? "info" : "warning";
}

export interface ScrubFindingsPanelProps {
  findings: ScrubFinding[];
  /** Index currently being waived (spinner / disabled), or null. */
  busyIndex: number | null;
  onWaive: (index: number, rule: string) => void;
  /** Focus a finding's anchor in the reader (highlights it). */
  onFocus?: (index: number) => void;
}

export function ScrubFindingsPanel({ findings, busyIndex, onWaive, onFocus }: ScrubFindingsPanelProps) {
  const blocking = findings.filter(findingBlocks).length;

  return (
    <section className="rounded-lg border border-border bg-surface shadow-card">
      <header className="flex items-center justify-between gap-3 border-b border-border px-4 py-3">
        <div className="flex items-center gap-2">
          <h3 className="text-sm font-semibold text-text">Scrub findings</h3>
          {findings.length === 0 ? (
            <Badge tone="success" dot>
              Clear
            </Badge>
          ) : blocking > 0 ? (
            <Badge tone="warning" dot>
              {blocking} to resolve
            </Badge>
          ) : (
            <Badge tone="success" dot>
              No blockers
            </Badge>
          )}
        </div>
      </header>

      {findings.length === 0 ? (
        <p className="px-4 py-6 text-center text-sm text-text-muted">
          No secret/PII findings. This draft is clear to publish.
        </p>
      ) : (
        <ul className="divide-y divide-border">
          {findings.map((f, i) => (
            <li key={`${f.rule}:${i}`} className="flex flex-col gap-1.5 px-4 py-3">
              <div className="flex flex-wrap items-center gap-2">
                <Badge tone={toneFor(f.severity)} dot>
                  {f.severity || "finding"}
                </Badge>
                <code className="rounded bg-surface-2 px-1 py-0.5 font-mono text-[0.8em] text-text">{f.rule}</code>
                {f.waived ? (
                  <span className="text-[11px] text-text-muted">waived by {f.waivedBy || "a reviewer"}</span>
                ) : null}
              </div>
              {f.message ? <p className="text-sm text-text-muted">{f.message}</p> : null}
              {f.anchor?.quote ? (
                <button
                  type="button"
                  onClick={onFocus ? () => onFocus(i) : undefined}
                  className="self-start truncate rounded border-l-2 border-warn/50 bg-surface-2 px-2 py-1 text-left text-xs italic text-text-muted hover:text-text"
                  title="Show in document"
                >
                  “{f.anchor.quote}”
                </button>
              ) : null}
              <div className="mt-0.5">
                {f.waived ? (
                  <Badge tone="neutral">Waived</Badge>
                ) : (
                  <Button
                    variant="secondary"
                    size="sm"
                    disabled={busyIndex !== null}
                    onClick={() => onWaive(i, f.rule)}
                  >
                    {busyIndex === i ? "Waiving…" : "Waive"}
                  </Button>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

export default ScrubFindingsPanel;
