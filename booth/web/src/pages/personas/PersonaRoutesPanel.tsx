import { useCallback, useEffect, useMemo, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { Button, Card, CardBody, CardHeader, useToast } from "../../ui";
import { ApiError, api } from "../../app/api";
import { useAuth } from "../../app/auth";
import type { CrObject } from "../admin/CrPanel";
import { getPersona, updatePersona } from "./api";
import { emptyRoute, fromSpec, RoutesFields, toSpec, validateRoutes } from "./DeliveryRoutesEditor";
import type { DeliveryRoute, DevRelPersona } from "./types";

// C3 — Per-DevRel delivery-route table (ISI-8061). Add/edit/remove the routes
// that map a recycled draft's source repo to the destination repo + path/branch
// the publishing PR targets. The model + deposit-time resolution are C1
// (ISI-8059); this surface only edits spec.deliveryRoutes with full-PUT
// semantics (the complete spec round-trips with only deliveryRoutes replaced,
// so references/contentFormatTargets/owner are preserved). The §6.3 store +
// admission webhook stay authoritative.
//
// Credential validation (board ask): a referenced repo "has credentials" when a
// Ready ReferenceRepo CR covers it. We best-effort list ReferenceRepos and warn
// (advisory, never fail-closed — mirrors the route fallback policy) on repos
// outside that set. The inventory is only trustworthy for an Admin: List on the
// AdminOnly referencerepos kind returns 200 + an EMPTY array for a DevRel (not
// 403/404 — the store scopes by owner, and no DevRel owns an Admin CR). Trusting
// that empty list would paint every route "no credentials found". So cred
// warnings are gated on the Admin role; a DevRel sees the "hidden" degrade path
// (credKnown=false). End-to-end coverage across every src+dest repo is C2's job
// (ISI-8060).

// seedRows makes the editor obviously editable from a zero-route persona
// (ISI-8089): when nothing is stored, show one blank editable row so the
// fields are visible immediately rather than muted "no routes" text that reads
// as a dead page. toSpec drops the blank row, so this never changes what saves
// and `dirty` stays false until the user actually types — mirrors
// ReferenceRepoForm's `repo ? toRoutes(repo) : [emptyRoute()]` idiom.
function seedRows(stored: DeliveryRoute[]): DeliveryRoute[] {
  return stored.length ? stored : [emptyRoute()];
}

// readyReferenceRepos returns the set of "owner/name" repos backed by a Ready
// ReferenceRepo, and whether the inventory could be read at all.
async function readyReferenceRepos(): Promise<{ repos: Set<string>; known: boolean }> {
  try {
    const list = await api.get<CrObject[]>("/v1/referencerepos");
    const repos = new Set<string>();
    for (const o of list) {
      const repo = typeof o.spec?.repo === "string" ? o.spec.repo.trim() : "";
      if (repo && isReady(o)) repos.add(repo);
    }
    return { repos, known: true };
  } catch {
    // 403 (not an Admin), 404 (Booth without the store), or transport error:
    // the credential inventory is unknown, so suppress all cred warnings.
    return { repos: new Set(), known: false };
  }
}

// isReady reads status.conditions[type=Ready].status == "True" off a CrObject.
function isReady(o: CrObject): boolean {
  const conds = (o.status?.conditions as unknown[]) ?? [];
  return conds.some((c) => {
    const cond = (c ?? {}) as Record<string, unknown>;
    return cond.type === "Ready" && cond.status === "True";
  });
}

export function PersonaRoutesPanel() {
  const { name = "" } = useParams();
  const { toast } = useToast();
  const { session } = useAuth();
  const isAdmin = session?.role === "Admin";
  const [persona, setPersona] = useState<DevRelPersona | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [rows, setRows] = useState<DeliveryRoute[]>([]);
  const [saving, setSaving] = useState(false);
  const [credRepos, setCredRepos] = useState<Set<string>>(new Set());
  const [credKnown, setCredKnown] = useState(false);

  const load = useCallback(() => {
    setError(null);
    getPersona(name)
      .then((p) => {
        setPersona(p);
        setRows(seedRows(fromSpec(p.spec.deliveryRoutes)));
      })
      .catch((err) => setError(err instanceof ApiError ? err.message : "Failed to load persona"));
    // Credential inventory is best-effort and independent of the persona load.
    // Only an Admin gets a meaningful list (a DevRel gets 200 + empty, which we
    // must NOT treat as "nothing has credentials") — so skip the fetch entirely
    // for non-admins and keep credKnown=false (the hidden degrade path).
    if (isAdmin) {
      readyReferenceRepos().then(({ repos, known }) => {
        setCredRepos(repos);
        setCredKnown(known);
      });
    } else {
      setCredRepos(new Set());
      setCredKnown(false);
    }
  }, [name, isAdmin]);

  useEffect(load, [load]);

  // Dirty compares the normalised (saved) shape of the editor against what is
  // stored, so blank "Add route" rows the user never filled in don't count.
  const dirty = useMemo(() => {
    if (!persona) return false;
    return JSON.stringify(toSpec(rows)) !== JSON.stringify(toSpec(fromSpec(persona.spec.deliveryRoutes)));
  }, [rows, persona]);

  async function save() {
    if (!persona) return;
    const cleaned = toSpec(rows);
    const invalid = validateRoutes(cleaned);
    if (invalid) {
      toast({ tone: "warning", title: "Fix the routes first", description: invalid });
      return;
    }
    setSaving(true);
    try {
      const updated = await updatePersona(name, {
        ...persona,
        spec: {
          ...persona.spec,
          deliveryRoutes: cleaned.length === 0 ? undefined : cleaned,
        },
      });
      setPersona(updated);
      setRows(seedRows(fromSpec(updated.spec.deliveryRoutes)));
      toast({ title: "Delivery routes saved", tone: "success" });
    } catch (err) {
      toast({
        tone: "warning",
        title: "Could not save delivery routes",
        description: err instanceof ApiError ? err.message : "Unexpected error",
      });
    } finally {
      setSaving(false);
    }
  }

  if (error) {
    return (
      <div className="flex flex-col items-center gap-3 py-12">
        <p className="text-sm text-text-muted">{error}</p>
        <Button variant="secondary" size="sm" onClick={load}>
          Retry
        </Button>
      </div>
    );
  }

  if (!persona) {
    return <div className="py-12 text-center text-sm text-text-muted">Loading persona…</div>;
  }

  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold text-text">Delivery routes — {name}</h1>
          <p className="mt-1 text-sm text-text-muted">
            Where this persona&apos;s recycled drafts publish. Each route sends one source
            repo&apos;s drafts to a destination repo; an unmatched source publishes back to itself.
          </p>
          <p className="mt-1 text-sm">
            <Link to={`/personas/${encodeURIComponent(name)}`} className="text-primary hover:underline">
              ← Back to persona
            </Link>
          </p>
        </div>
        <div className="flex gap-2">
          <Button variant="secondary" onClick={load}>
            Reset
          </Button>
          <Button loading={saving} disabled={!dirty} onClick={save}>
            Save changes
          </Button>
        </div>
      </header>

      <Card>
        <CardHeader
          title="Routes"
          subtitle="Source → destination mappings. Many sources may share one destination; same-repo (source = destination) is valid. Path and branch fields are optional overrides for the publishing PR."
        />
        <CardBody>
          <RoutesFields routes={rows} onChange={setRows} credRepos={credRepos} credKnown={credKnown} />
          {credKnown ? (
            <p className="mt-4 text-xs text-text-muted">
              A “no credentials found” badge means no Ready reference repo covers that repo yet — the
              route still saves (publishing may fail until credentials are configured).
            </p>
          ) : (
            <p className="mt-4 text-xs text-text-muted">
              Credential status is hidden (reference-repo inventory is admin-only). Routes still save
              and validate.
            </p>
          )}
        </CardBody>
      </Card>
    </div>
  );
}
