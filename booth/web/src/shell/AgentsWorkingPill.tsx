import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../app/api";
import { cx } from "../ui/cx";
import { SparkleIcon } from "../components/icons";
import { useDismissable } from "./useDismissable";

// Global "agents working" affordance (ISI-8312, Phase-2 WS2 of ISI-8257, plan
// §10 / mock ISI-8308 Mock 2). A tenant-wide topbar pill that reads the WS0
// aggregate (GET /v1/active-runs, ISI-8310) and shows how many agent runs are
// in flight across the whole tenant, on every screen. Resting = quiet "no
// agents working" (no ring, not clickable). Active = info/sky pill with a live
// ring; click opens a popover of the live documents (what + where) that
// deep-links into each doc's surface. The one visual language shared with the
// per-thread chip and content-list badge: info/sky + ✦ sparkle + live ring =
// "an agent is busy here".

// Mirror of app/content.ActiveRunsSummary (the WS0 contract). Docs is never
// null (the server encodes [] when idle); it arrives most-active-first.
interface ActiveRunDoc {
  contentId: string;
  title: string;
  owner: string;
  total: number;
  queued: number;
  running: number;
}
interface ActiveRunsSummary {
  total: number;
  queued: number;
  running: number;
  docs: ActiveRunDoc[];
}

const EMPTY: ActiveRunsSummary = { total: 0, queued: 0, running: 0, docs: [] };
const POLL_MS = 5000;

// Live indicator: a solid sky dot with an expanding ping behind it — the "live
// ring" the mock calls for, reused as the active signal everywhere Phase-2
// surfaces "an agent is working".
function LiveDot() {
  return (
    <span className="relative flex h-2 w-2" aria-hidden="true">
      <span className="absolute inline-flex h-full w-full animate-ping rounded-pill bg-sky-500 opacity-75" />
      <span className="relative inline-flex h-2 w-2 rounded-pill bg-sky-500" />
    </span>
  );
}

// Per-doc phase chip in the popover: running runs read "N working" (sparkle),
// queued-only docs read "Queued". Running + Queued == Total by construction, so
// one line captures the state without a second count.
function PhaseChip({ doc }: { doc: ActiveRunDoc }) {
  if (doc.running > 0) {
    return (
      <span className="inline-flex shrink-0 items-center gap-1 rounded-pill border border-sky-500/20 bg-sky-500/10 px-2 py-0.5 text-[11px] font-medium text-sky-600 dark:text-sky-400">
        <SparkleIcon size={11} />
        {doc.running} working
      </span>
    );
  }
  return (
    <span className="inline-flex shrink-0 items-center rounded-pill border border-border bg-surface-2 px-2 py-0.5 text-[11px] font-medium text-text-muted">
      Queued
    </span>
  );
}

export function AgentsWorkingPill() {
  const { ref, open, setOpen, toggle } = useDismissable<HTMLDivElement>();
  const [summary, setSummary] = useState<ActiveRunsSummary>(EMPTY);

  // Poll the tenant-wide aggregate. Only overwrite on success so a transient
  // network blip never flickers the pill, and pause while the tab is hidden —
  // this runs on every screen for the app's whole lifetime, so it stays a good
  // citizen. A 401 is handled centrally by the api wrapper (session-expired).
  useEffect(() => {
    let alive = true;
    const load = () => {
      if (typeof document !== "undefined" && document.hidden) return;
      api
        .get<ActiveRunsSummary>("/v1/active-runs")
        .then((s) => {
          if (alive) setSummary(s ?? EMPTY);
        })
        .catch(() => {
          /* keep last-good; central 401 handling covers auth loss */
        });
    };
    load();
    const timer = window.setInterval(load, POLL_MS);
    const onVisible = () => {
      if (!document.hidden) load();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      alive = false;
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, []);

  const active = summary.total > 0;

  // Close the popover if work drains while it is open (the trigger drops back to
  // its quiet resting form, which has nothing to show).
  useEffect(() => {
    if (!active && open) setOpen(false);
  }, [active, open, setOpen]);

  // Resting: a quiet, muted, non-interactive hint. Visible so "resting vs
  // active" is legible, but recessed so an idle tenant adds no topbar noise.
  if (!active) {
    return (
      <span
        className="hidden items-center gap-1.5 rounded-pill px-2.5 py-1 text-xs font-medium text-text-muted sm:inline-flex"
        aria-live="polite"
      >
        <SparkleIcon size={13} className="opacity-40" />
        No agents working
      </span>
    );
  }

  const label = `${summary.total} ${summary.total === 1 ? "agent" : "agents"} working`;

  return (
    <div className="relative" ref={ref}>
      <button
        type="button"
        onClick={toggle}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-label={label}
        className={cx(
          "inline-flex items-center gap-2 rounded-pill border px-2.5 py-1 text-xs font-medium transition-colors",
          "border-sky-500/20 bg-sky-500/10 text-sky-600 hover:bg-sky-500/20 dark:text-sky-400",
        )}
      >
        <LiveDot />
        <SparkleIcon size={13} />
        <span>{label}</span>
      </button>

      {open ? (
        <div
          role="menu"
          className="absolute right-0 z-30 mt-2 w-80 overflow-hidden rounded-lg border border-border bg-surface-raised shadow-card"
        >
          <div className="border-b border-border px-4 py-3">
            <div className="text-sm font-semibold text-text">Agents working</div>
            <div className="mt-0.5 text-xs text-text-muted">
              {label} across {summary.docs.length}{" "}
              {summary.docs.length === 1 ? "document" : "documents"}
            </div>
          </div>
          <ul className="max-h-96 overflow-y-auto py-1">
            {summary.docs.map((doc) => (
              <li key={doc.contentId}>
                <Link
                  to={`/content/${doc.contentId}`}
                  role="menuitem"
                  onClick={() => setOpen(false)}
                  className="flex items-center gap-3 px-4 py-2.5 hover:bg-surface-2"
                >
                  <span className="min-w-0 flex-1">
                    <span className="block truncate text-sm font-medium text-text">
                      {doc.title || "Untitled draft"}
                    </span>
                    <span className="block truncate text-xs text-text-muted">{doc.owner}</span>
                  </span>
                  <PhaseChip doc={doc} />
                </Link>
              </li>
            ))}
          </ul>
        </div>
      ) : null}
    </div>
  );
}
