import { Badge, Button, Field, Input } from "../../ui";
import type { DeliveryRoute } from "./types";

// Shared delivery-route editing primitives (ISI-8061/C3). Mirrors the
// labelRoutes editor (admin/LabelRoutesEditor) so there is ONE routes-editor
// idiom in the Booth: a controlled rows component the parent owns and persists
// via a full-object PUT. The model + resolution live in C1
// (app/api/v1alpha1/devrelpersona_types.go: DeliveryRoute / ResolveDeliveryRoute);
// this surface only edits spec.deliveryRoutes. The server stays authoritative —
// the §6.3 persona store gates writes and the admission webhook
// (app/internal/webhook/devrelpersona_webhook.go) re-validates every route's
// sourceRepo/destinationRepo. The client checks below only mirror that for fast
// feedback, plus an advisory credential hint that has no webhook equivalent.

export function emptyRoute(): DeliveryRoute {
  return { sourceRepo: "", destinationRepo: "", pathTemplate: "", branchPrefix: "", baseBranch: "" };
}

// fromSpec normalises the persona's stored routes into editor rows (all string
// fields present so the controlled inputs never see undefined).
export function fromSpec(routes: DeliveryRoute[] | undefined): DeliveryRoute[] {
  return (routes ?? []).map((r) => ({
    sourceRepo: r.sourceRepo ?? "",
    destinationRepo: r.destinationRepo ?? "",
    pathTemplate: r.pathTemplate ?? "",
    branchPrefix: r.branchPrefix ?? "",
    baseBranch: r.baseBranch ?? "",
  }));
}

// toSpec serialises editor rows into the CRD shape: trims every field and drops
// fully-blank rows (a row with neither source nor destination is just an unused
// "Add route" the user never filled in). Optional path/branch fields are
// omitted when empty so the stored object stays minimal and matches a
// GitOps-authored one byte-for-byte.
export function toSpec(routes: DeliveryRoute[]): DeliveryRoute[] {
  return routes
    .map((r) => ({
      sourceRepo: r.sourceRepo.trim(),
      destinationRepo: r.destinationRepo.trim(),
      pathTemplate: (r.pathTemplate ?? "").trim(),
      branchPrefix: (r.branchPrefix ?? "").trim(),
      baseBranch: (r.baseBranch ?? "").trim(),
    }))
    .filter((r) => r.sourceRepo !== "" || r.destinationRepo !== "")
    .map((r) => {
      const out: DeliveryRoute = { sourceRepo: r.sourceRepo, destinationRepo: r.destinationRepo };
      if (r.pathTemplate) out.pathTemplate = r.pathTemplate;
      if (r.branchPrefix) out.branchPrefix = r.branchPrefix;
      if (r.baseBranch) out.baseBranch = r.baseBranch;
      return out;
    });
}

// looksLikeRepo mirrors the webhook guard (devrelpersona_webhook.go): a single
// slash with non-empty, slash-free owner and name.
export function looksLikeRepo(s: string): boolean {
  const t = s.trim();
  const i = t.indexOf("/");
  if (i <= 0 || i === t.length - 1) return false;
  return !t.slice(i + 1).includes("/");
}

// validateRoutes mirrors the webhook + resolver semantics: both repos must be
// plausible "owner/name" slugs, and each sourceRepo appears at most once (the
// resolver keys on sourceRepo and takes the first match, so a duplicate source
// is a silent dead row). Returns null when savable. Many→one (shared
// destination) and same-repo F→F are intentionally allowed.
export function validateRoutes(routes: DeliveryRoute[]): string | null {
  const seen = new Set<string>();
  for (const r of routes) {
    const src = r.sourceRepo.trim();
    const dst = r.destinationRepo.trim();
    if (!src || !dst) return "Every route needs both a source and a destination repo.";
    if (!looksLikeRepo(src)) return `Source "${src}" must be a GitHub owner/name repo.`;
    if (!looksLikeRepo(dst)) return `Destination "${dst}" must be a GitHub owner/name repo.`;
    if (seen.has(src)) return `Source "${src}" is routed more than once — each source maps to one destination.`;
    seen.add(src);
  }
  return null;
}

// RoutesFields renders the delivery-route rows with add/remove controls. It is
// a controlled component: the parent owns the routes array and persists it.
// `credRepos` is the set of "owner/name" repos known to have credentials (a
// Ready ReferenceRepo); when provided, a filled repo cell outside the set gets
// an advisory warning badge. `credKnown` is false when the caller could not
// load the credential inventory (e.g. a DevRel without admin read) — then no
// warnings render, matching the "degrade, don't assume" rule.
export function RoutesFields({
  routes,
  onChange,
  credRepos,
  credKnown,
}: {
  routes: DeliveryRoute[];
  onChange: (next: DeliveryRoute[]) => void;
  credRepos: Set<string>;
  credKnown: boolean;
}) {
  function patch(i: number, next: Partial<DeliveryRoute>) {
    onChange(routes.map((r, j) => (j === i ? { ...r, ...next } : r)));
  }
  function addRoute() {
    onChange([...routes, emptyRoute()]);
  }
  function removeRoute(i: number) {
    onChange(routes.filter((_, j) => j !== i));
  }

  function credWarn(repo: string): boolean {
    const t = repo.trim();
    return credKnown && looksLikeRepo(t) && !credRepos.has(t);
  }

  return (
    <div className="space-y-4">
      {routes.length === 0 ? (
        <p className="text-sm text-text-muted">
          No delivery routes — drafts publish back to their source repo. Add a route to send a
          source repo&apos;s drafts to a different destination.
        </p>
      ) : (
        <div className="space-y-4">
          {routes.map((r, i) => (
            <div key={i} className="rounded-md border border-border p-3">
              <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                <Field label="Source repo">
                  {({ id }) => (
                    <div className="space-y-1">
                      <Input
                        id={id}
                        value={r.sourceRepo}
                        placeholder="isitobservable/storyboards"
                        onChange={(e) => patch(i, { sourceRepo: e.target.value })}
                      />
                      {credWarn(r.sourceRepo) && (
                        <Badge tone="warning" title="No Ready ReferenceRepo with credentials matches this repo">
                          no credentials found
                        </Badge>
                      )}
                    </div>
                  )}
                </Field>
                <Field label="Destination repo">
                  {({ id }) => (
                    <div className="space-y-1">
                      <Input
                        id={id}
                        value={r.destinationRepo}
                        placeholder="ContentRemixer/website"
                        onChange={(e) => patch(i, { destinationRepo: e.target.value })}
                      />
                      {credWarn(r.destinationRepo) && (
                        <Badge tone="warning" title="No Ready ReferenceRepo with credentials matches this repo">
                          no credentials found
                        </Badge>
                      )}
                    </div>
                  )}
                </Field>
                <Field label="Path template">
                  {({ id }) => (
                    <Input
                      id={id}
                      value={r.pathTemplate ?? ""}
                      placeholder="blog/{slug}/index.md (optional)"
                      onChange={(e) => patch(i, { pathTemplate: e.target.value })}
                    />
                  )}
                </Field>
                <div className="grid grid-cols-2 gap-2">
                  <Field label="Branch prefix">
                    {({ id }) => (
                      <Input
                        id={id}
                        value={r.branchPrefix ?? ""}
                        placeholder="optional"
                        onChange={(e) => patch(i, { branchPrefix: e.target.value })}
                      />
                    )}
                  </Field>
                  <Field label="Base branch">
                    {({ id }) => (
                      <Input
                        id={id}
                        value={r.baseBranch ?? ""}
                        placeholder="optional"
                        onChange={(e) => patch(i, { baseBranch: e.target.value })}
                      />
                    )}
                  </Field>
                </div>
              </div>
              <div className="mt-2 flex justify-end">
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={() => removeRoute(i)}
                  aria-label={`Remove route ${i + 1}`}
                >
                  Remove
                </Button>
              </div>
            </div>
          ))}
        </div>
      )}
      <Button variant="secondary" size="sm" onClick={addRoute}>
        + Add {routes.length === 0 ? "route" : "another route"}
      </Button>
    </div>
  );
}
