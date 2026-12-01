import { useCallback, useEffect, useMemo, useState } from "react";
import { useNavigate } from "react-router-dom";
import { Badge, Button, Card } from "../../ui";
import type { BadgeTone } from "../../ui";
import { RefreshIcon, ExternalLinkIcon } from "../../components/icons";
import { FullScreenLoader } from "../../components/Loader";
import { ApiError } from "../../app/api";
import { contentApi } from "../content/api";
import { timeAgo } from "../content/time";
import type { Content, ScrubFinding } from "../content/types";

// Requests / pipeline-run view (ISI-8055 B1, plan ISI-8048 Workstream B — the
// "I don't see anything in the webui" gap). A generation run is a recycle:* job
// that turns a GitHub issue into a ContentDraft: the operator pipeline analyzes
// the source, writes the draft, scrubs it for secrets/PII, and DEPOSITS it into
// /content (C2, ISI-7969). Until now that run only surfaced as a comment on the
// GitHub issue; here it is a first-class list in Booth, keyed on the deposited
// draft, with its source issue, repo, run status, the scrub violations that gate
// publishing, and a link to the resulting draft.
//
// The data is the recycle-sourced subset of GET /v1/content — no new endpoint:
// the Content row already carries source/origin/status/scrubFindings (server is
// authoritative, §6.3-gated, so an Admin sees every run and a DevRel sees runs
// deposited under their own subject). The pre-deposit transient states
// (queued/generating/scrubbing) and hard-failure runs that never produce a
// draft are operator-side only and are not persisted to Booth; surfacing those
// needs a run-record the operator writes per transition (follow-up ISI-8063).

const unresolved = (c: Content): ScrubFinding[] =>
  (c.scrubFindings ?? []).filter((f) => !f.waived);

interface RunStatus {
  label: string;
  tone: BadgeTone;
}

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

// issueHref links the source issue to GitHub when the origin is issue-scoped.
// repo is "owner/name"; issue 0/absent means the run was not issue-scoped.
function issueHref(repo: string, issue?: number): string | null {
  if (!repo || !issue) return null;
  return `https://github.com/${repo}/issues/${issue}`;
}

export function RequestsPage() {
  const navigate = useNavigate();
  const [items, setItems] = useState<Content[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const reload = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const all = await contentApi.list();
      setItems(all.filter((c) => c.source === "recycle"));
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Failed to load runs.");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void reload();
  }, [reload]);

  // Newest run first; blocked runs are the ones a reviewer must act on.
  const runs = useMemo(
    () => [...items].sort((a, b) => b.updatedAt.localeCompare(a.updatedAt)),
    [items],
  );
  const blockedCount = useMemo(() => runs.filter((c) => unresolved(c).length > 0).length, [runs]);

  if (loading) return <FullScreenLoader label="Loading runs…" />;

  return (
    <section className="flex flex-col gap-5">
      <header className="flex items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold text-text">Requests</h1>
          <p className="mt-1 text-sm text-text-muted">
            Generation runs that recycle a GitHub issue into a draft — source, status, and the scrub
            violations that gate publishing.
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
      ) : runs.length === 0 ? (
        <div className="rounded-lg border border-dashed border-border px-6 py-16 text-center">
          <p className="text-sm font-medium text-text">No generation runs yet</p>
          <p className="mt-1 text-sm text-text-muted">
            Recycled drafts from GitHub issues appear here once a <code>recycle:*</code> run
            deposits one.
          </p>
        </div>
      ) : (
        <>
          <p className="text-xs text-text-muted">
            {runs.length} run{runs.length === 1 ? "" : "s"}
            {blockedCount > 0 ? ` · ${blockedCount} blocked by violations` : ""}
          </p>
          <ul className="flex flex-col gap-3">
            {runs.map((c) => {
              const st = runStatus(c);
              const findings = unresolved(c);
              const href = issueHref(c.origin?.repo ?? "", c.origin?.issue);
              return (
                <li key={c.id}>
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
                      <Button size="sm" variant="ghost" onClick={() => navigate(`/content/${c.id}`)}>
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
            })}
          </ul>
        </>
      )}
    </section>
  );
}
