import { useCallback, useEffect, useMemo, useState } from "react";
import { useNavigate } from "react-router-dom";
import { Badge, Button, Card } from "../../ui";
import type { BadgeTone } from "../../ui";
import { RefreshIcon, ExternalLinkIcon } from "../../components/icons";
import { FullScreenLoader } from "../../components/Loader";
import { ApiError } from "../../app/api";
import { contentApi } from "../content/api";
import { timeAgo } from "../content/time";
import type { Content, PipelineRun, ScrubFinding } from "../content/types";

// Requests / pipeline-run view (ISI-8055 B1 + ISI-8063, plan ISI-8048 Workstream
// B — the "I don't see anything in the webui" gap). A generation run is a
// recycle:* job that turns a GitHub issue into a ContentDraft: the operator
// pipeline analyzes the source, writes the draft, scrubs it for secrets/PII, and
// DEPOSITS it into /content (C2, ISI-7969). Most runs surface here keyed on that
// deposited draft (the recycle-sourced subset of GET /v1/content — the Content
// row carries source/origin/status/scrubFindings, server-authoritative and
// §6.3-gated, so an Admin sees every run and a DevRel sees runs under their own
// subject).
//
// But a run that HARD-FAILS (analyzer/writer/checker errors) deposits no draft,
// and an in-flight run has not deposited one yet — neither has a Content row.
// ISI-8063 persists those as lightweight pipeline-run records (GET
// /v1/pipeline-runs) the operator UPSERTs per state transition and deletes once
// a draft lands. We merge both sources here, deduped on repo#issue: a deposited
// draft always wins (the backend deletes the run record on deposit, so overlap
// is only a transient race), and the surviving run records surface the failures
// and in-flight runs that were previously visible only as a GitHub issue comment.

const unresolved = (c: Content): ScrubFinding[] =>
  (c.scrubFindings ?? []).filter((f) => !f.waived);

interface RunStatus {
  label: string;
  tone: BadgeTone;
}

// A unified row: either a deposited draft (the common, successful case) or a
// pipeline-run record for a run that produced no draft (failed / in flight).
type Row =
  | { kind: "draft"; key: string; updatedAt: string; content: Content }
  | { kind: "run"; key: string; updatedAt: string; run: PipelineRun };

// originKey is the repo#issue dedup key shared by drafts and run records.
const originKey = (repo: string, issue?: number): string => `${repo}#${issue ?? 0}`;

// runStatus derives the pipeline-run status a reader cares about from the
// deposited draft. A fresh recycle draft lands as "draft" (deposited, ready for
// review); unwaived scrub findings make it "Blocked" because they gate the
// approval→publish action (fail-closed, ISI-7970) regardless of draft status;
// approval/publish are the terminal successes C3 drives.
function runStatus(c: Content): RunStatus {
  if (c.status === "published") return { label: "Published", tone: "success" };
  if (unresolved(c).length > 0) return { label: "Blocked — violations", tone: "warning" };
  if (c.status === "approved") return { label: "Approved", tone: "success" };
  if (c.status === "in_review") return { label: "In review", tone: "info" };
  return { label: "Deposited", tone: "neutral" }; // draft, no blocking findings
}

// recordStatus badges a run that produced no draft. BadgeTone has no danger
// tone, so a failure reuses "warning" (same as a blocked draft) — the "Failed"
// label plus the stage/error below carry the distinction.
function recordStatus(r: PipelineRun): RunStatus {
  if (r.state === "failed") return { label: "Failed", tone: "warning" };
  return { label: "Running", tone: "info" };
}

// issueHref links the source issue to GitHub when the origin is issue-scoped.
// repo is "owner/name"; issue 0/absent means the run was not issue-scoped.
function issueHref(repo: string, issue?: number): string | null {
  if (!repo || !issue) return null;
  return `https://github.com/${repo}/issues/${issue}`;
}

export function RequestsPage() {
  const navigate = useNavigate();
  const [drafts, setDrafts] = useState<Content[]>([]);
  const [records, setRecords] = useState<PipelineRun[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const reload = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      // Both sources in parallel; listRuns is Admin-scoped (platform-owned
      // recycle runs), so a DevRel simply gets an empty record set.
      const [all, runs] = await Promise.all([contentApi.list(), contentApi.listRuns()]);
      setDrafts(all.filter((c) => c.source === "recycle"));
      setRecords(runs);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Failed to load runs.");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void reload();
  }, [reload]);

  // Merge drafts + run records, deduped on repo#issue (a deposited draft wins),
  // newest first. Blocked drafts and failed runs are the ones needing attention.
  const rows = useMemo<Row[]>(() => {
    const draftOrigins = new Set(
      drafts.map((c) => (c.origin ? originKey(c.origin.repo, c.origin.issue) : "")).filter(Boolean),
    );
    const draftRows: Row[] = drafts.map((c) => ({
      kind: "draft",
      key: c.id,
      updatedAt: c.updatedAt,
      content: c,
    }));
    const runRows: Row[] = records
      .filter((r) => !draftOrigins.has(originKey(r.repo, r.issue)))
      .map((r) => ({ kind: "run", key: originKey(r.repo, r.issue), updatedAt: r.updatedAt, run: r }));
    return [...draftRows, ...runRows].sort((a, b) => b.updatedAt.localeCompare(a.updatedAt));
  }, [drafts, records]);

  const blockedCount = useMemo(
    () => drafts.filter((c) => unresolved(c).length > 0).length,
    [drafts],
  );
  const failedCount = useMemo(
    () => rows.filter((r) => r.kind === "run" && r.run.state === "failed").length,
    [rows],
  );

  if (loading) return <FullScreenLoader label="Loading runs…" />;

  return (
    <section className="flex flex-col gap-5">
      <header className="flex items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold text-text">Requests</h1>
          <p className="mt-1 text-sm text-text-muted">
            Generation runs that recycle a GitHub issue into a draft — source, status, the scrub
            violations that gate publishing, and runs that failed before depositing a draft.
          </p>
        </div>
        <Button variant="ghost" iconLeft={<RefreshIcon size={16} />} onClick={() => void reload()}>
          Refresh
        </Button>
      </header>

      {error ? (
        <div className="rounded-lg border border-border bg-surface p-4 text-sm text-text-muted">
          {error}{" "}
          <button className="text-primary underline" onClick={() => void reload()}>
            Retry
          </button>
        </div>
      ) : rows.length === 0 ? (
        <div className="rounded-lg border border-dashed border-border px-6 py-16 text-center">
          <p className="text-sm font-medium text-text">No generation runs yet</p>
          <p className="mt-1 text-sm text-text-muted">
            Recycled drafts from GitHub issues appear here once a <code>recycle:*</code> run
            deposits one — or earlier, if a run fails before it does.
          </p>
        </div>
      ) : (
        <>
          <p className="text-xs text-text-muted">
            {rows.length} run{rows.length === 1 ? "" : "s"}
            {blockedCount > 0 ? ` · ${blockedCount} blocked by violations` : ""}
            {failedCount > 0 ? ` · ${failedCount} failed` : ""}
          </p>
          <ul className="flex flex-col gap-3">
            {rows.map((row) =>
              row.kind === "draft" ? (
                <DraftRow key={row.key} c={row.content} onOpen={() => navigate(`/content/${row.content.id}`)} />
              ) : (
                <RunRecordRow key={row.key} r={row.run} />
              ),
            )}
          </ul>
        </>
      )}
    </section>
  );
}

function DraftRow({ c, onOpen }: { c: Content; onOpen: () => void }) {
  const st = runStatus(c);
  const findings = unresolved(c);
  const href = issueHref(c.origin?.repo ?? "", c.origin?.issue);
  return (
    <li>
      <Card className="p-4">
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div className="min-w-0">
            <div className="flex items-center gap-2">
              <Badge tone={st.tone} dot>
                {st.label}
              </Badge>
              <span className="truncate text-sm font-medium text-text">{c.title}</span>
            </div>
            <p className="mt-1 text-xs text-text-muted">
              {c.origin?.repo ? (
                href ? (
                  <a
                    className="inline-flex items-center gap-1 text-primary hover:underline"
                    href={href}
                    target="_blank"
                    rel="noreferrer"
                  >
                    {c.origin.repo}#{c.origin.issue}
                    <ExternalLinkIcon size={12} />
                  </a>
                ) : (
                  <span>{c.origin.repo}</span>
                )
              ) : (
                <span>unknown source</span>
              )}
              {" · updated "}
              {timeAgo(c.updatedAt)}
            </p>
          </div>
          <Button size="sm" variant="ghost" onClick={onOpen}>
            Open draft
          </Button>
        </div>

        {findings.length > 0 ? (
          <ul className="mt-3 flex flex-col gap-1 border-t border-border pt-3">
            {findings.map((f, i) => (
              <li key={`${f.rule}-${i}`} className="text-xs text-text-muted">
                <span className="font-medium text-text">{f.rule}</span>
                {f.severity ? <> (<span className="uppercase">{f.severity}</span>)</> : null}
                {f.message ? <>: {f.message}</> : null}
              </li>
            ))}
          </ul>
        ) : null}
      </Card>
    </li>
  );
}

// RunRecordRow renders a run that produced no draft (ISI-8063): a hard failure
// or an in-flight run. There is no draft to open; the stage and (for failures)
// the error are the whole story.
function RunRecordRow({ r }: { r: PipelineRun }) {
  const st = recordStatus(r);
  const href = issueHref(r.repo, r.issue);
  const title = r.state === "failed" ? "Generation run failed" : "Generation run in progress";
  return (
    <li>
      <Card className="p-4">
        <div className="min-w-0">
          <div className="flex items-center gap-2">
            <Badge tone={st.tone} dot>
              {st.label}
            </Badge>
            <span className="truncate text-sm font-medium text-text">{title}</span>
          </div>
          <p className="mt-1 text-xs text-text-muted">
            {r.repo ? (
              href ? (
                <a
                  className="inline-flex items-center gap-1 text-primary hover:underline"
                  href={href}
                  target="_blank"
                  rel="noreferrer"
                >
                  {r.repo}#{r.issue}
                  <ExternalLinkIcon size={12} />
                </a>
              ) : (
                <span>{r.repo}</span>
              )
            ) : (
              <span>unknown source</span>
            )}
            {r.stage ? <> · {r.stage}</> : null}
            {" · updated "}
            {timeAgo(r.updatedAt)}
          </p>
        </div>

        {r.error ? (
          <pre className="mt-3 overflow-x-auto whitespace-pre-wrap break-words border-t border-border pt-3 text-xs text-text-muted">
            {r.error}
          </pre>
        ) : null}
      </Card>
    </li>
  );
}
