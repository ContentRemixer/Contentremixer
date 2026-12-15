import { useCallback, useEffect, useMemo, useState } from "react";
import { useNavigate } from "react-router-dom";
import {
  Badge,
  Button,
  Card,
  Dialog,
  DialogContent,
  DialogBody,
  DialogFooter,
  Field,
  Input,
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
  Textarea,
  useToast,
} from "../../ui";
import type { BadgeTone } from "../../ui";
import { PlusIcon, SparkleIcon } from "../../components/icons";
import { FullScreenLoader } from "../../components/Loader";
import { api, ApiError } from "../../app/api";
import { contentApi } from "./api";
import { timeAgo } from "./time";
import type { Content, ContentSource, ContentStatus } from "./types";
import {
  DEFAULT_FACETS,
  anyUntargeted,
  facetsAreDefault,
  filterSortContent,
  targetRepoOptions,
  type ContentFacets,
  type SortKey,
} from "./facets";

const statusMeta: Record<ContentStatus, { label: string; tone: BadgeTone }> = {
  draft: { label: "Draft", tone: "neutral" },
  in_review: { label: "In review", tone: "warning" },
  approved: { label: "Approved", tone: "success" },
  published: { label: "Published", tone: "primary" },
};

const sourceMeta: Record<ContentSource, { label: string; tone: BadgeTone }> = {
  manual: { label: "Manual", tone: "neutral" },
  recycle: { label: "Recycle", tone: "info" },
};

// The Phase-2 "an agent is working here" pill (ISI-8311 WS1; mocks ISI-8308
// Mock 1). Info-tone badge with the shared agent-activity visual language — a
// live ring (pulsing dot, stilled under prefers-reduced-motion) + the ✦ sparkle
// glyph — showing the live in-flight run count for one document. Rendered ONLY
// on rows with ≥1 active run; idle rows render nothing (no empty pill, no
// "0 agents"), so the caller must gate on count > 0 before mounting this.
function AgentsWorkingBadge({ count }: { count: number }) {
  return (
    <Badge
      tone="info"
      title={`${count} agent${count === 1 ? "" : "s"} working on this document`}
    >
      <span className="relative flex h-2 w-2" aria-hidden>
        <span className="absolute inline-flex h-full w-full animate-ping rounded-pill bg-sky-500 opacity-75 motion-reduce:hidden" />
        <span className="relative inline-flex h-2 w-2 rounded-pill bg-sky-500" />
      </span>
      <SparkleIcon size={12} />
      {count} agent{count === 1 ? "" : "s"} working
    </Badge>
  );
}

const STATUS_ORDER: ContentStatus[] = ["draft", "in_review", "approved", "published"];
const sortLabels: Record<SortKey, string> = {
  updated: "Recently updated",
  title: "Title A–Z",
  status: "Status",
};

type Option = { value: string; label: string };

function FacetSelect({
  label,
  value,
  onChange,
  options,
}: {
  label: string;
  value: string;
  onChange: (v: string) => void;
  options: Option[];
}) {
  return (
    <label className="flex min-w-[9.5rem] flex-col gap-1 text-xs font-medium text-text-muted">
      {label}
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger className="h-9 text-sm font-normal text-text">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {options.map((o) => (
            <SelectItem key={o.value} value={o.value}>
              {o.label}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </label>
  );
}

export function ContentListPage() {
  const navigate = useNavigate();
  const { toast } = useToast();
  const [items, setItems] = useState<Content[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [facets, setFacets] = useState<ContentFacets>(DEFAULT_FACETS);
  // Per-document in-flight agent-run counts (ISI-8310 aggregate → ISI-8311 badge),
  // indexed by contentId. A doc absent from the map (or 0) is idle → no pill.
  const [activeByDoc, setActiveByDoc] = useState<Map<string, number>>(new Map());

  const [open, setOpen] = useState(false);
  const [title, setTitle] = useState("");
  const [bodyMd, setBodyMd] = useState("");
  const [creating, setCreating] = useState(false);

  const reload = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const [list, runs] = await Promise.all([
        contentApi.list(),
        // The badge is a secondary signal — a failed aggregate must not blank the
        // whole list, so degrade to "no agents working" rather than erroring out.
        contentApi
          .activeRuns()
          .catch(() => ({ total: 0, queued: 0, running: 0, docs: [] })),
      ]);
      setItems(list);
      setActiveByDoc(new Map(runs.docs.map((d) => [d.contentId, d.total])));
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Failed to load content.");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void reload();
  }, [reload]);

  const repos = useMemo(() => targetRepoOptions(items), [items]);
  const hasUntargeted = useMemo(() => anyUntargeted(items), [items]);
  const visible = useMemo(() => filterSortContent(items, facets), [items, facets]);

  const set = <K extends keyof ContentFacets>(key: K) => (v: string) =>
    setFacets((f) => ({ ...f, [key]: v as ContentFacets[K] }));

  const targetOptions: Option[] = [
    { value: "all", label: "Any target" },
    ...(hasUntargeted ? [{ value: "none", label: "No target" }] : []),
    ...repos.map((r) => ({ value: r, label: r })),
  ];

  async function create() {
    const t = title.trim();
    if (!t || creating) return;
    setCreating(true);
    try {
      const doc = await api.post<Content>("/v1/content", { title: t, bodyMd });
      setOpen(false);
      setTitle("");
      setBodyMd("");
      navigate(`/content/${doc.id}`);
    } catch (err) {
      toast({
        tone: "warning",
        title: "Could not create document",
        description: err instanceof ApiError ? err.message : "Please try again.",
      });
      setCreating(false);
    }
  }

  if (loading) return <FullScreenLoader label="Loading content…" />;

  const filtering = !facetsAreDefault(facets);

  return (
    <section className="flex flex-col gap-5">
      <header className="flex items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold text-text">Content</h1>
          <p className="mt-1 text-sm text-text-muted">
            Draft, review, and request illustrations before publishing.
          </p>
        </div>
        <Button iconLeft={<PlusIcon size={16} />} onClick={() => setOpen(true)}>
          New document
        </Button>
      </header>

      {!error && items.length > 0 && (
        <div className="flex flex-wrap items-end gap-3">
          <FacetSelect
            label="Status"
            value={facets.status}
            onChange={set("status")}
            options={[
              { value: "all", label: "Any status" },
              ...STATUS_ORDER.map((s) => ({ value: s, label: statusMeta[s].label })),
            ]}
          />
          <FacetSelect
            label="Source"
            value={facets.source}
            onChange={set("source")}
            options={[
              { value: "all", label: "Any source" },
              { value: "manual", label: sourceMeta.manual.label },
              { value: "recycle", label: sourceMeta.recycle.label },
            ]}
          />
          <FacetSelect
            label="Findings"
            value={facets.findings}
            onChange={set("findings")}
            options={[
              { value: "all", label: "Any findings" },
              { value: "unresolved", label: "Unresolved findings" },
              { value: "clean", label: "No findings" },
            ]}
          />
          <FacetSelect
            label="Target repo"
            value={facets.target}
            onChange={set("target")}
            options={targetOptions}
          />
          <FacetSelect
            label="Sort"
            value={facets.sort}
            onChange={set("sort")}
            options={(Object.keys(sortLabels) as SortKey[]).map((k) => ({
              value: k,
              label: sortLabels[k],
            }))}
          />
          {filtering && (
            <Button variant="ghost" className="h-9" onClick={() => setFacets(DEFAULT_FACETS)}>
              Clear filters
            </Button>
          )}
        </div>
      )}

      {error ? (
        <div className="rounded-lg border border-border bg-surface p-4 text-sm text-text-muted">
          {error}{" "}
          <button className="text-primary underline" onClick={() => void reload()}>
            Retry
          </button>
        </div>
      ) : items.length === 0 ? (
        <div className="rounded-lg border border-dashed border-border px-6 py-16 text-center">
          <p className="text-sm font-medium text-text">No documents yet</p>
          <p className="mt-1 text-sm text-text-muted">Create your first document to get started.</p>
          <Button className="mt-4" iconLeft={<PlusIcon size={16} />} onClick={() => setOpen(true)}>
            New document
          </Button>
        </div>
      ) : visible.length === 0 ? (
        <div className="rounded-lg border border-dashed border-border px-6 py-16 text-center">
          <p className="text-sm font-medium text-text">No documents match these filters</p>
          <p className="mt-1 text-sm text-text-muted">Try widening or clearing the filters.</p>
          <Button className="mt-4" variant="secondary" onClick={() => setFacets(DEFAULT_FACETS)}>
            Clear filters
          </Button>
        </div>
      ) : (
        <ul className="grid gap-3 sm:grid-cols-2">
          {visible.map((c) => {
            const meta = statusMeta[c.status];
            const src = sourceMeta[c.source] ?? sourceMeta.manual;
            const unresolved = (c.scrubFindings ?? []).filter((f) => !f.waived).length;
            const working = activeByDoc.get(c.id) ?? 0;
            return (
              <li key={c.id}>
                <Card
                  interactive
                  onClick={() => navigate(`/content/${c.id}`)}
                  className="h-full cursor-pointer p-4"
                >
                  <div className="flex items-start justify-between gap-2">
                    <h2 className="min-w-0 flex-1 truncate font-medium text-text">{c.title}</h2>
                    <Badge tone={meta.tone} dot>
                      {meta.label}
                    </Badge>
                  </div>
                  <div className="mt-2 flex flex-wrap items-center gap-1.5">
                    <Badge tone={src.tone}>{src.label}</Badge>
                    {working > 0 && <AgentsWorkingBadge count={working} />}
                    {unresolved > 0 && (
                      <Badge tone="warning">
                        {unresolved} finding{unresolved === 1 ? "" : "s"}
                      </Badge>
                    )}
                    {c.targetRepo && (
                      <span className="truncate text-xs text-text-muted" title={c.targetRepo}>
                        → {c.targetRepo}
                      </span>
                    )}
                  </div>
                  <p className="mt-2 text-xs text-text-muted">
                    {c.owner} · updated {timeAgo(c.updatedAt)}
                  </p>
                </Card>
              </li>
            );
          })}
        </ul>
      )}

      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent title="New document" description="Start a draft. You can edit and request review next.">
          <DialogBody className="flex flex-col gap-4">
            <Field label="Title" required>
              {({ id, invalid }) => (
                <Input
                  id={id}
                  invalid={invalid}
                  autoFocus
                  value={title}
                  onChange={(e) => setTitle(e.target.value)}
                  placeholder="e.g. Kubernetes show notes"
                />
              )}
            </Field>
            <Field label="Body" hint="Markdown — headings, lists, code, and emphasis.">
              {({ id }) => (
                <Textarea
                  id={id}
                  rows={8}
                  value={bodyMd}
                  onChange={(e) => setBodyMd(e.target.value)}
                  placeholder={"# Intro\n\nWrite your draft here…"}
                />
              )}
            </Field>
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" onClick={() => setOpen(false)}>
              Cancel
            </Button>
            <Button loading={creating} disabled={!title.trim()} onClick={create}>
              Create document
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </section>
  );
}
