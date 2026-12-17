import { useEffect, useMemo, useState } from "react";
import {
  Button,
  Dialog,
  DialogContent,
  DialogBody,
  DialogFooter,
  Field,
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
  Textarea,
  useToast,
} from "../../ui";
import { ApiError } from "../../app/api";
import { contentApi } from "./api";
import { DEFAULT_ILLUSTRATION_ASSIGNEE } from "./types";
import type { Anchor, IllustrationRequest } from "./types";
import { FALLBACK_OPTION, mediaOptions } from "./mediaAssignees";
import type { MediaOption } from "./mediaAssignees";

// "Request media" flow (plan §3.2 B3, generalized by ISI-8354 WS-8): a DevRel
// describes what they need and it is filed as an agent request to a media
// persona's work queue. The "Assign to" field is a dropdown of the directory's
// fulfillable media personas (Graphic Designer → a design request, Video Creator
// → a video request), defaulting to the Graphic Designer; the selected persona's
// capability determines the request `kind`. An optional text anchor carries the
// selected passage so the agent knows where the asset belongs.

export interface RequestIllustrationDialogProps {
  contentId: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** Passage the request is anchored to (from a reader selection). */
  anchor?: Anchor;
  onCreated: (req: IllustrationRequest) => void;
}

export function RequestIllustrationDialog({
  contentId,
  open,
  onOpenChange,
  anchor,
  onCreated,
}: RequestIllustrationDialogProps) {
  const { toast } = useToast();
  const [brief, setBrief] = useState("");
  const [options, setOptions] = useState<MediaOption[]>([FALLBACK_OPTION]);
  const [assignee, setAssignee] = useState(DEFAULT_ILLUSTRATION_ASSIGNEE);
  const [busy, setBusy] = useState(false);

  // Reset the form each time the dialog opens, and (re)load the directory so the
  // dropdown reflects the live, fulfillable media personas.
  useEffect(() => {
    if (!open) return;
    setBrief("");
    setAssignee(DEFAULT_ILLUSTRATION_ASSIGNEE);
    setBusy(false);
    let live = true;
    contentApi
      .mentionDirectory()
      .then((d) => {
        if (!live) return;
        setOptions(mediaOptions(d.agents));
      })
      .catch(() => {
        // Degrade to the Graphic Designer design flow rather than blocking the
        // request on a directory outage (mirrors ISI-8205).
        if (live) setOptions([FALLBACK_OPTION]);
      });
    return () => {
      live = false;
    };
  }, [open]);

  const selected = useMemo(
    () => options.find((o) => o.name === assignee) ?? options[0] ?? FALLBACK_OPTION,
    [options, assignee],
  );

  async function submit() {
    const trimmed = brief.trim();
    if (!trimmed || busy) return;
    setBusy(true);
    try {
      const req = await contentApi.requestIllustration({
        contentId,
        brief: trimmed,
        anchor,
        assignedAgent: selected.name,
        kind: selected.kind,
      });
      onCreated(req);
      toast({
        tone: "success",
        title: selected.kind === "video" ? "Video requested" : "Illustration requested",
        description: `Assigned to ${req.assignedAgent}.`,
      });
      onOpenChange(false);
    } catch (err) {
      toast({
        tone: "warning",
        title: "Could not file the request",
        description: err instanceof ApiError ? err.message : "Please try again.",
      });
      setBusy(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        title="Request a visual"
        description="Describe what you need. It is filed to the assigned agent's work queue."
      >
        <DialogBody className="flex flex-col gap-4">
          {anchor?.quote ? (
            <div className="flex gap-2 border-l-2 border-accent/50 pl-3">
              <p className="line-clamp-3 text-sm italic text-text-muted">“{anchor.quote}”</p>
            </div>
          ) : null}

          <Field label="Brief" required>
            {({ id, invalid }) => (
              <Textarea
                id={id}
                invalid={invalid}
                autoFocus
                rows={4}
                value={brief}
                onChange={(e) => setBrief(e.target.value)}
                placeholder="e.g. A hero diagram showing the recycle pipeline, brand palette, 16:9."
              />
            )}
          </Field>

          <Field label="Assign to" hint="Pick the agent that should create the asset.">
            {({ id }) => (
              <Select value={selected.name} onValueChange={setAssignee}>
                <SelectTrigger id={id} className="h-9 text-sm font-normal text-text">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {options.map((o) => (
                    <SelectItem key={o.name} value={o.name}>
                      {o.name}
                      {o.kind === "video" ? " (video)" : " (design)"}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}
          </Field>
        </DialogBody>

        <DialogFooter>
          <Button variant="ghost" onClick={() => onOpenChange(false)}>
            Cancel
          </Button>
          <Button loading={busy} disabled={!brief.trim()} onClick={submit}>
            {selected.kind === "video" ? "Request video" : "Request illustration"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
