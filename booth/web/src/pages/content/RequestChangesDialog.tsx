import { useEffect, useState } from "react";
import {
  Button,
  Dialog,
  DialogContent,
  DialogBody,
  DialogFooter,
  Field,
  Textarea,
  AssetTile,
} from "../../ui";
import type { IllustrationRequest } from "./types";

// Request-changes dialog (ISI-8233 WS3, UX spec ISI-8231). Opened from a
// delivered design's "Request changes" action. Captures the required rework
// feedback, then hands it back — the parent owns the PATCH (delivered→requested
// carrying the note, ISI-8230) so the request-state update sits with the other
// illustration mutations and a failure toast keeps the dialog open. Mirrors
// InsertDesignDialog's parent-owns-the-write shape.

// Soft cap mirroring the UX spec; the server imposes no hard limit, so this is
// a composer guard rail, not a validation boundary.
const FEEDBACK_MAX = 2000;

export interface RequestChangesDialogProps {
  /** The delivered request to send back; null keeps the dialog closed. */
  request: IllustrationRequest | null;
  busy: boolean;
  onOpenChange: (open: boolean) => void;
  onConfirm: (feedback: string) => void;
}

export function RequestChangesDialog({
  request,
  busy,
  onOpenChange,
  onConfirm,
}: RequestChangesDialogProps) {
  const [feedback, setFeedback] = useState("");

  // Reset the note each time a new request opens the dialog.
  useEffect(() => {
    if (request) setFeedback("");
  }, [request]);

  const open = request !== null;
  const trimmed = feedback.trim();
  const canSubmit = trimmed.length > 0 && !busy;
  // revisionNotes is the count of prior rework rounds, so the round this
  // feedback opens is that count + 1 (initial delivery is round 1).
  const round = (request?.revisionNotes?.length ?? 0) + 1;

  return (
    <Dialog open={open} onOpenChange={(o) => !o && onOpenChange(false)}>
      <DialogContent
        title="Request changes"
        description={`Send this design back to ${
          request?.assignedAgent ?? "the agent"
        } for rework (round ${round}).`}
      >
        <DialogBody className="flex flex-col gap-4">
          {request?.assetUrl ? (
            <AssetTile
              url={request.assetUrl}
              alt={request.brief}
              mime={request.assetMime}
              className="max-w-xs"
            />
          ) : null}
          {request?.brief ? (
            <p className="line-clamp-2 border-l-2 border-accent/40 pl-2 text-xs italic text-text-muted">
              {request.brief}
            </p>
          ) : null}

          <Field
            label="What needs to change?"
            required
            hint="Shared with the agent and added to the request's change history."
            error={trimmed.length === 0 ? "Describe the changes you need." : undefined}
          >
            {({ id, invalid }) => (
              <Textarea
                id={id}
                invalid={invalid}
                autoFocus
                rows={4}
                maxLength={FEEDBACK_MAX}
                value={feedback}
                onChange={(e) => setFeedback(e.target.value)}
                placeholder="e.g. Use the brand palette and make the diagram 16:9."
              />
            )}
          </Field>
        </DialogBody>

        <DialogFooter>
          <Button variant="ghost" disabled={busy} onClick={() => onOpenChange(false)}>
            Cancel
          </Button>
          <Button loading={busy} disabled={!canSubmit} onClick={() => onConfirm(trimmed)}>
            Request changes
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
