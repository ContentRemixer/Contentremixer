import { useState } from "react";
import {
  Badge,
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogFooter,
  Field,
  Input,
  Textarea,
  useToast,
} from "../../ui";
import { api, ApiError } from "../../app/api";
import { CrPanel, type CrObject } from "./CrPanel";

// Scrub rule ids + severities the ContentPolicy CRD enum accepts
// (app/api/v1alpha1/contentpolicy_types.go RuleSeverityOverride). Shown as a
// hint; the CRD OpenAPI is the real gate (a bad value is a 400 on save).
const SCRUB_RULES = [
  "tenant-id",
  "token",
  "ip",
  "internal-hostname",
  "brand-voice",
  "ai-tells",
  "seo-meta",
];
const SEVERITIES = ["block", "warn", "ignore"];

// Board-approved generic cluster-DNS allowance (ISI-8048 decision #2). A fresh
// ContentPolicy REPLACES the built-in defaults for the fields it sets, so an
// empty allowlist means "allow nothing" — seed this so a new policy is not
// accidentally stricter than the default.
const DEFAULT_ALLOWLIST = "svc.cluster.local";

// ContentPolicyTab is the Admin "Content policy" surface (ISI-8077): the single,
// GLOBAL scrub policy — allowlist / placeholder patterns / per-rule severity
// overrides the checker resolves at Check time. The webhook keeps it a singleton
// per namespace, so this is really a one-row table; list/create/delete ride the
// generic CrPanel and the scrub block is edited in a scoped row dialog, exactly
// like the ContentStyle guide editor (ISI-7965 W4).
export function ContentPolicyTab() {
  return (
    <CrPanel
      path="/v1/contentpolicies"
      title="Content policy"
      subtitle="The global scrub policy — hostname allowlist, secret placeholder patterns, and per-rule severity overrides for the publish gate. One policy per namespace (webhook-enforced)."
      createNote={'No content policy yet — the gate runs on built-in defaults. Use “New” to create one and tune it.'}
      columns={[
        {
          header: "Description",
          cell: (o) => str(o, "spec.description") || <span className="text-text-muted">—</span>,
        },
        { header: "Allowlist", cell: (o) => <Count arr={arr(o, "spec.scrub.internalHostnameAllowlist")} one="suffix" many="suffixes" /> },
        { header: "Placeholders", cell: (o) => <Count arr={arr(o, "spec.scrub.secretPlaceholderPatterns")} one="pattern" many="patterns" /> },
        { header: "Overrides", cell: (o) => <Count arr={arr(o, "spec.scrub.severityOverrides")} one="rule" many="rules" /> },
      ]}
      create={{
        fields: [
          {
            key: "name",
            label: "Name",
            required: true,
            hint: 'The CR name (one per namespace). Convention: "default".',
          },
          {
            key: "description",
            label: "Description",
            hint: "Human-readable summary shown in the list.",
          },
        ],
        build: (v) => ({
          metadata: { name: v.name || "default" },
          spec: {
            description: v.description || undefined,
            scrub: { internalHostnameAllowlist: [DEFAULT_ALLOWLIST] },
          },
        }),
      }}
      rowActions={(o, refresh) => (
        <EditContentPolicyButton policy={o} path="/v1/contentpolicies" onSaved={refresh} />
      )}
    />
  );
}

function Count({ arr, one, many }: { arr: unknown[]; one: string; many: string }) {
  if (!arr.length) return <span className="text-text-muted">none</span>;
  return (
    <span className="text-text-muted">
      {arr.length} {arr.length === 1 ? one : many}
    </span>
  );
}

// EditContentPolicyButton is the scoped scrub editor: description + three
// line-oriented fields (allowlist, placeholder patterns) and the severity
// overrides as `rule=severity` lines. GET→PUT round-trip so a fresh
// resourceVersion and every untouched field ride along (same contract as the
// ContentStyle guide editor).
function EditContentPolicyButton({
  policy,
  path,
  onSaved,
}: {
  policy: CrObject;
  path: string;
  onSaved: () => void;
}) {
  const { toast } = useToast();
  const [open, setOpen] = useState(false);
  const [description, setDescription] = useState("");
  const [allowlist, setAllowlist] = useState("");
  const [patterns, setPatterns] = useState("");
  const [overrides, setOverrides] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  const name = policy.metadata.name;

  function openDialog() {
    setDescription(str(policy, "spec.description"));
    setAllowlist(arr(policy, "spec.scrub.internalHostnameAllowlist").join("\n"));
    setPatterns(arr(policy, "spec.scrub.secretPlaceholderPatterns").join("\n"));
    setOverrides(
      arr(policy, "spec.scrub.severityOverrides")
        .map((o) => {
          const r = (o as Record<string, unknown>)?.rule;
          const s = (o as Record<string, unknown>)?.severity;
          return r && s ? `${r}=${s}` : "";
        })
        .filter(Boolean)
        .join("\n"),
    );
    setErr(null);
    setBusy(false);
    setOpen(true);
  }

  async function submit() {
    setBusy(true);
    setErr(null);
    try {
      const current = await api.get<CrObject>(`${path}/${encodeURIComponent(name)}`);
      const scrub: Record<string, unknown> = {
        ...((current.spec?.scrub as Record<string, unknown>) ?? {}),
      };
      scrub.internalHostnameAllowlist = lines(allowlist);
      scrub.secretPlaceholderPatterns = lines(patterns);
      scrub.severityOverrides = parseOverrides(overrides);
      await api.put(`${path}/${encodeURIComponent(name)}`, {
        ...current,
        spec: {
          ...(current.spec ?? {}),
          description: description || undefined,
          scrub,
        },
      });
      toast({ title: "Saved content policy", tone: "success" });
      setOpen(false);
      onSaved();
    } catch (e) {
      setErr(e instanceof ApiError ? e.message : e instanceof Error ? e.message : "request failed");
      setBusy(false);
    }
  }

  return (
    <>
      <Button size="sm" onClick={openDialog}>
        Edit policy
      </Button>
      {open && (
        <Dialog open onOpenChange={(o) => !o && setOpen(false)}>
          <DialogContent title="Scrub policy">
            <DialogBody className="space-y-4">
              <p className="text-sm text-text-muted">
                Each field <strong>replaces</strong> the built-in default for that rule — an empty allowlist
                means “allow nothing”. Keep <Badge tone="info">{DEFAULT_ALLOWLIST}</Badge> to preserve the
                generic cluster-DNS allowance.
              </p>
              <Field label="Description">
                {({ id }) => (
                  <Input id={id} value={description} onChange={(e) => setDescription(e.target.value)} />
                )}
              </Field>
              <Field
                label="Internal hostname allowlist"
                hint="One DNS suffix per line. Case-insensitive; matches a name that equals or ends with the suffix."
              >
                {({ id }) => (
                  <Textarea
                    id={id}
                    rows={4}
                    className="font-mono text-xs"
                    value={allowlist}
                    onChange={(e) => setAllowlist(e.target.value)}
                  />
                )}
              </Field>
              <Field
                label="Secret placeholder patterns"
                hint="One case-insensitive regex per line; a match on a labelled finding's value marks it an obvious placeholder and suppresses it."
              >
                {({ id }) => (
                  <Textarea
                    id={id}
                    rows={4}
                    className="font-mono text-xs"
                    value={patterns}
                    onChange={(e) => setPatterns(e.target.value)}
                  />
                )}
              </Field>
              <Field
                label="Severity overrides"
                hint={`One "rule=severity" per line. Rules: ${SCRUB_RULES.join(", ")}. Severity: ${SEVERITIES.join(", ")}.`}
              >
                {({ id }) => (
                  <Textarea
                    id={id}
                    rows={4}
                    className="font-mono text-xs"
                    placeholder={"token=warn\nseo-meta=ignore"}
                    value={overrides}
                    onChange={(e) => setOverrides(e.target.value)}
                  />
                )}
              </Field>
              {err && <p className="text-sm text-warn">{err}</p>}
            </DialogBody>
            <DialogFooter>
              <Button variant="ghost" onClick={() => setOpen(false)} disabled={busy}>
                Cancel
              </Button>
              <Button onClick={submit} loading={busy}>
                Save
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>
      )}
    </>
  );
}

// lines splits a textarea into trimmed, non-empty lines.
function lines(s: string): string[] {
  return s
    .split("\n")
    .map((l) => l.trim())
    .filter(Boolean);
}

// parseOverrides turns "rule=severity" lines into the CRD struct array. Lines
// without a "=" are dropped; the CRD enum rejects any bad rule/severity on save.
function parseOverrides(s: string): Array<{ rule: string; severity: string }> {
  return lines(s)
    .map((l) => {
      const i = l.indexOf("=");
      if (i < 0) return null;
      const rule = l.slice(0, i).trim();
      const severity = l.slice(i + 1).trim();
      return rule && severity ? { rule, severity } : null;
    })
    .filter((o): o is { rule: string; severity: string } => o !== null);
}

// str reads a dotted path off a raw CR and coerces it to a display string.
function str(o: CrObject, path: string): string {
  const v = dig(o, path);
  return v == null ? "" : String(v);
}

// arr reads a dotted path and returns it as an array (empty when absent).
function arr(o: CrObject, path: string): unknown[] {
  const v = dig(o, path);
  return Array.isArray(v) ? v : [];
}

function dig(o: CrObject, path: string): unknown {
  return path.split(".").reduce<unknown>((acc, k) => {
    if (acc && typeof acc === "object" && k in (acc as Record<string, unknown>)) {
      return (acc as Record<string, unknown>)[k];
    }
    return undefined;
  }, o);
}
