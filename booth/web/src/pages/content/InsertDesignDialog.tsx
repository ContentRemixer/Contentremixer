import { useEffect, useState } from "react";
import {
  Button,
  Dialog,
  DialogContent,
  DialogBody,
  DialogFooter,
  Field,
  Input,
  AssetTile,
} from "../../ui";
import { isVideoMime } from "./types";
import type { IllustrationRequest } from "./types";

// Insert-into-draft dialog (ISI-8210, UX spec §2.2). Opened from an accepted (or
// delivered) design's "Insert" action. Captures the required alt text and the
// placement, then hands them back — the parent owns the CAS-guarded body write
// so the save sits with the other content mutations (and a 409 reuses the
// existing reload dialog).

export type InsertPlacement = "anchor" | "end";

export interface InsertDesignDialogProps {
  /** The request to embed; null keeps the dialog closed. */
  request: IllustrationRequest | null;
  busy: boolean;
  onOpenChange: (open: boolean) => void;
  onConfirm: (alt: string, placement: InsertPlacement) => void;
}

export function InsertDesignDialog({ request, busy, onOpenChange, onConfirm }: InsertDesignDialogProps) {
  const [alt, setAlt] = useState("");
  const [placement, setPlacement] = useState<InsertPlacement>("end");

  // Placement "At the request's anchor" is only meaningful when the request
  // carries a live (non-stale) anchor into the current body (spec §2.2).
  const hasAnchor = Boolean(request?.anchor && request.anchor.stale !== true);

  // Seed the form each time a new request opens the dialog: prefill alt from the
  // brief (there is no separate authored alt in the serialized asset contract),
  // and default placement to the anchor when one exists, else end-of-draft.
  useEffect(() => {
    if (!request) return;
    setAlt(request.brief.trim());
    setPlacement(hasAnchor ? "anchor" : "end");
  }, [request, hasAnchor]);

  const open = request !== null;
  const canInsert = alt.trim().length > 0 && !busy;
  // A delivered Video Creator asset (video/*, ISI-8366 WS-7) embeds as a <video>
  // block, not a markdown image; the dialog copy follows the asset kind.
  const video = isVideoMime(request?.assetMime);
  const noun = video ? "video" : "image";

  return (
    <Dialog open={open} onOpenChange={(o) => !o && onOpenChange(false)}>
      <DialogContent
        title={`Insert ${noun} into draft`}
        description={
          video
            ? "Embeds the delivered video as a playable block in the draft body."
            : "Embeds the design as a markdown image in the draft body."
        }
      >
        <DialogBody className="flex flex-col gap-4">
          {request?.assetUrl ? (
            <AssetTile
              url={request.assetUrl}
              alt={alt || request.brief}
              mime={request.assetMime}
              className="max-w-xs"
            />
          ) : null}

          <Field
            label="Alt text"
            required
            hint={`Describes the ${noun} for readers and screen readers.`}
            error={alt.trim().length === 0 ? "Alt text is required." : undefined}
          >
            {({ id, invalid }) => (
              <Input
                id={id}
                invalid={invalid}
                autoFocus
                value={alt}
                onChange={(e) => setAlt(e.target.value)}
                placeholder="e.g. Hero diagram of the recycle pipeline"
              />
            )}
          </Field>

          <fieldset className="flex flex-col gap-2">
            <legend className="mb-1 text-sm font-medium text-text">Placement</legend>
            {hasAnchor ? (
              <label className="flex items-start gap-2 text-sm text-text">
                <input
                  type="radio"
                  name="insert-placement"
                  className="mt-0.5 accent-primary"
                  checked={placement === "anchor"}
                  onChange={() => setPlacement("anchor")}
                />
                <span>
                  At the request’s anchor
                  {request?.anchor?.quote ? (
                    <span className="mt-0.5 block line-clamp-1 text-xs italic text-text-muted">
                      “{request.anchor.quote}”
                    </span>
                  ) : null}
                </span>
              </label>
            ) : null}
            <label className="flex items-center gap-2 text-sm text-text">
              <input
                type="radio"
                name="insert-placement"
                className="accent-primary"
                checked={placement === "end"}
                onChange={() => setPlacement("end")}
              />
              End of draft
            </label>
          </fieldset>
        </DialogBody>

        <DialogFooter>
          <Button variant="ghost" disabled={busy} onClick={() => onOpenChange(false)}>
            Cancel
          </Button>
          <Button loading={busy} disabled={!canInsert} onClick={() => onConfirm(alt.trim(), placement)}>
            Insert {noun}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
