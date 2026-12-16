import { useEffect, useState } from "react";
import {
  Avatar,
  AssetTile,
  Badge,
  Button,
  Dialog,
  DialogContent,
  DialogBody,
  DialogFooter,
  Tooltip,
} from "../../ui";
import type { BadgeTone } from "../../ui";
import { PlusIcon, LayersIcon } from "../../components/icons";
import { Spinner } from "../../components/Loader";
import { timeAgo } from "./time";
import { isActiveRun, runPhaseLabel, formatElapsed } from "./inflight";
import type { IllustrationRequest, IllustrationStatus } from "./types";

// Illustration-requests rail (plan §3.2 B3): the "request illustration" work
// items filed against this document, each assigned to an agent (default Graphic
// Designer). The requester can accept a delivery or cancel an open request;
// status transitions go through PATCH /v1/illustration-requests/{id}.

const statusMeta: Record<IllustrationStatus, { label: string; tone: BadgeTone }> = {
  requested: { label: "Requested", tone: "info" },
  in_progress: { label: "In progress", tone: "warning" },
  delivered: { label: "Delivered", tone: "primary" },
  accepted: { label: "Accepted", tone: "success" },
  cancelled: { label: "Cancelled", tone: "neutral" },
  failed: { label: "Failed", tone: "warning" },
};

// Preview meta line below the tile (UX spec §1): "PNG · 1024×768" / "MP4". The
// subtype after the "type/" prefix is shown for both images and videos (ISI-8366);
// segments are omitted when unknown; byteSize is not carried by the BE asset
// contract today.
function assetMeta(r: IllustrationRequest): string {
  const parts: string[] = [];
  if (r.assetMime) parts.push(r.assetMime.replace(/^\w+\//, "").toUpperCase());
  if (r.assetWidth && r.assetHeight) parts.push(`${r.assetWidth}×${r.assetHeight}`);
  return parts.join(" · ");
}

export interface IllustrationListProps {
  requests: IllustrationRequest[];
  busyId: string | null;
  /** Whether the draft body accepts edits (ISI-8181 gate). Insert embeds into
   * bodyMd, so it is disabled when the draft is locked (approved/published). */
  editable: boolean;
  onUpdateStatus: (id: string, status: IllustrationStatus) => void;
  onRequestNew: () => void;
  /** Open the insert-into-draft dialog for a delivered/accepted design (ISI-8210). */
  onInsert: (req: IllustrationRequest) => void;
  /** Open the request-changes dialog for a delivered design (ISI-8233 WS3). */
  onRequestChanges: (req: IllustrationRequest) => void;
}

export function IllustrationList({
  requests,
  busyId,
  editable,
  onUpdateStatus,
  onRequestNew,
  onInsert,
  onRequestChanges,
}: IllustrationListProps) {
  // Confirm before rejecting a delivered design: cancelling discards the asset
  // the agent produced, so it is the one illustration action we gate behind a
  // prompt. Local state keeps the whole flow inside this rail (the PATCH itself
  // is the same delivered→cancelled transition the parent already owns).
  const [rejectTarget, setRejectTarget] = useState<IllustrationRequest | null>(null);
  // In-flight signalling (ISI-8314, Mock 4): the running cards show a live
  // elapsed clock, so tick a `now` every second while any request is working.
  // The timer only runs while something is in flight — a settled queue stops it.
  const inFlight = requests.filter((r) => isActiveRun(r.status)).length;
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (inFlight === 0) return;
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, [inFlight]);
  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-center justify-between gap-2">
        <Button
          variant="secondary"
          size="sm"
          iconLeft={<PlusIcon size={15} />}
          onClick={onRequestNew}
        >
          Request illustration
        </Button>
        {/* Header count of live work (Mock 4): "N in flight" while any request
            is queued/running. Absent (idle) otherwise. */}
        {inFlight > 0 ? (
          <Badge tone="info" dot>
            {inFlight} in flight
          </Badge>
        ) : null}
      </div>

      {requests.length === 0 ? (
        <p className="rounded-lg border border-dashed border-border px-4 py-8 text-center text-sm text-text-muted">
          No illustration requests yet.
        </p>
      ) : (
        requests.map((r) => {
          const meta = statusMeta[r.status];
          const open = r.status === "requested" || r.status === "in_progress";
          const notes = r.revisionNotes ?? [];
          // "Reworking": the owner sent the design back and the agent has not
          // re-delivered yet (status is back at requested/in_progress AND at
          // least one request-changes round exists). The status enum has no
          // dedicated rework state (ISI-8230 reuses "requested"), so this is a
          // display-only overlay driven by the revision-notes history.
          const reworking = notes.length > 0 && open;
          return (
            <div
              key={r.id}
              className="flex flex-col gap-2 rounded-lg border border-border bg-surface-raised p-3 shadow-card"
            >
              <div className="flex items-start justify-between gap-2">
                <p className="min-w-0 flex-1 whitespace-pre-wrap break-words text-sm text-text">{r.brief}</p>
                <div className="flex shrink-0 items-center gap-1.5">
                  {notes.length > 0 ? <Badge tone="neutral">Round {notes.length + 1}</Badge> : null}
                  <Badge tone={reworking ? "warning" : meta.tone} dot>
                    {reworking
                      ? r.status === "in_progress"
                        ? "Reworking"
                        : "Changes requested"
                      : meta.label}
                  </Badge>
                </div>
              </div>

              {reworking ? (
                <p className="text-xs text-text-muted">
                  Reworking — {r.assignedAgent} is revising.
                </p>
              ) : null}

              {r.anchor?.quote ? (
                <p className="line-clamp-2 border-l-2 border-accent/40 pl-2 text-xs italic text-text-muted">
                  “{r.anchor.quote}”
                </p>
              ) : null}

              {/* Running card (ISI-8314, Mock 4 note 2): while an agent works a
                  request that has not yet delivered an asset, a pulsing skeleton
                  stands in for the thumbnail, with an "Agent working…" chip (the
                  same info chip as the comment lifecycle, Mock 3) and a live
                  "<agent> · queued → running · MM:SS" elapsed line. Once the
                  design lands the real thumbnail below replaces the skeleton. */}
              {open && !r.assetUrl ? (
                <div className="mt-1 flex items-center gap-3">
                  <span
                    className="h-16 w-16 shrink-0 animate-pulse rounded-md border border-border bg-surface-2 motion-reduce:animate-none"
                    aria-hidden
                  />
                  <div className="flex min-w-0 flex-col gap-1">
                    <span className="inline-flex items-center gap-1.5">
                      <Spinner size={13} />
                      <Badge tone="info" dot>
                        Agent working…
                      </Badge>
                    </span>
                    <span className="text-xs text-text-muted">
                      {r.assignedAgent} <span aria-hidden>·</span> {runPhaseLabel(r.status)}{" "}
                      <span aria-hidden>·</span> {formatElapsed(r.createdAt, now)}
                    </span>
                  </div>
                </div>
              ) : null}

              {r.assetUrl ? (
                <>
                  <AssetTile
                    url={r.assetUrl}
                    alt={r.brief}
                    mime={r.assetMime}
                    width={r.assetWidth}
                    height={r.assetHeight}
                    className="mt-1"
                  />
                  {assetMeta(r) ? (
                    <p className="text-[11px] text-text-muted">{assetMeta(r)}</p>
                  ) : null}
                </>
              ) : null}

              {/* Change-request history (ISI-8233 WS3, UX spec ISI-8231):
                  collapsed by default; newest round first. Rendered whenever any
                  rework round exists, regardless of current status, so an
                  already-redelivered design still shows why it was reworked. */}
              {notes.length > 0 ? (
                <details className="text-xs">
                  <summary className="cursor-pointer select-none text-text-muted hover:text-text">
                    Change requests ({notes.length})
                  </summary>
                  <ul className="mt-2 flex flex-col gap-2">
                    {notes
                      .map((n, i) => ({ n, i }))
                      .reverse()
                      .map(({ n, i }) => (
                        <li key={i} className="border-l-2 border-border pl-2">
                          <p className="whitespace-pre-wrap break-words text-text">{n.note}</p>
                          <p className="mt-0.5 text-[11px] text-text-muted">
                            {n.by} <span aria-hidden>·</span> {timeAgo(n.at)}
                          </p>
                        </li>
                      ))}
                  </ul>
                </details>
              ) : null}

              <div className="flex items-center justify-between gap-2">
                <span className="flex items-center gap-1.5 text-xs text-text-muted">
                  <Avatar name={r.assignedAgent} size="sm" agent />
                  {r.assignedAgent}
                  <span aria-hidden>·</span>
                  {timeAgo(r.createdAt)}
                </span>

                <div className="flex flex-wrap items-center justify-end gap-2">
                  {/* Request changes (ISI-8233 WS3): send a delivered design back
                      for rework (delivered→requested carrying feedback, ISI-8230).
                      Ghost, left of Insert/Accept. Shown for any delivered design
                      regardless of draft lock (ISI-8240) — the BE permits the
                      owner transition on locked drafts and enforces owner-only
                      (403 for others), mirroring Accept/Reject. Not editable-gated
                      like Insert, which writes into the locked bodyMd. */}
                  {r.status === "delivered" ? (
                    <Button
                      variant="ghost"
                      size="sm"
                      loading={busyId === r.id}
                      onClick={() => onRequestChanges(r)}
                    >
                      Request changes
                    </Button>
                  ) : null}
                  {/* Reject (ISI-8240): discard a delivered design (delivered→
                      cancelled). Ghost in the row; the destructive confirm uses
                      the danger button. Shown for delivered regardless of draft
                      lock; owner-only is enforced server-side (403). */}
                  {r.status === "delivered" ? (
                    <Button
                      variant="ghost"
                      size="sm"
                      loading={busyId === r.id}
                      onClick={() => setRejectTarget(r)}
                    >
                      Reject
                    </Button>
                  ) : null}
                  {/* Insert into draft (ISI-8210, spec §2.1): offered once a
                      design exists — secondary next to Accept while delivered,
                      and the primary action once accepted (re-insertable into a
                      later revision). Gated on the draft being editable; when
                      locked the button is disabled with a tooltip. */}
                  {(r.status === "delivered" || r.status === "accepted") && r.assetUrl ? (
                    editable ? (
                      <Button
                        variant={r.status === "accepted" ? "primary" : "secondary"}
                        size="sm"
                        iconLeft={<LayersIcon size={14} />}
                        disabled={busyId === r.id}
                        onClick={() => onInsert(r)}
                      >
                        Insert
                      </Button>
                    ) : (
                      <Tooltip content="Draft is locked — open an editable revision to insert.">
                        <span>
                          <Button variant="secondary" size="sm" iconLeft={<LayersIcon size={14} />} disabled>
                            Insert
                          </Button>
                        </span>
                      </Tooltip>
                    )
                  ) : null}
                  {r.status === "delivered" ? (
                    <Button
                      size="sm"
                      loading={busyId === r.id}
                      onClick={() => onUpdateStatus(r.id, "accepted")}
                    >
                      Accept
                    </Button>
                  ) : null}
                  {open ? (
                    <Button
                      variant="ghost"
                      size="sm"
                      loading={busyId === r.id}
                      onClick={() => onUpdateStatus(r.id, "cancelled")}
                    >
                      Cancel
                    </Button>
                  ) : null}
                </div>
              </div>
            </div>
          );
        })
      )}

      {/* Reject confirm (ISI-8240): a delivered design represents work the agent
          produced, so discarding it (delivered→cancelled) is gated behind this
          prompt. The PATCH is the same transition the parent owns via
          onUpdateStatus; busy ties to the card's busyId. */}
      <Dialog open={rejectTarget !== null} onOpenChange={(o) => !o && setRejectTarget(null)}>
        <DialogContent
          title="Reject this design?"
          description={`This discards the delivered design from ${
            rejectTarget?.assignedAgent ?? "the agent"
          }. This cannot be undone — request changes instead to send it back for rework.`}
        >
          <DialogBody>
            {rejectTarget?.assetUrl ? (
              <AssetTile url={rejectTarget.assetUrl} alt={rejectTarget.brief} className="max-w-xs" />
            ) : null}
          </DialogBody>
          <DialogFooter>
            <Button
              variant="ghost"
              disabled={rejectTarget ? busyId === rejectTarget.id : false}
              onClick={() => setRejectTarget(null)}
            >
              Keep design
            </Button>
            <Button
              variant="danger"
              loading={rejectTarget ? busyId === rejectTarget.id : false}
              onClick={() => {
                if (rejectTarget) {
                  onUpdateStatus(rejectTarget.id, "cancelled");
                  setRejectTarget(null);
                }
              }}
            >
              Reject design
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}
