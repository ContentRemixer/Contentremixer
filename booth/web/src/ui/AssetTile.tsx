import { useState } from "react";
import { cx } from "./cx";
import { Dialog, DialogContent, DialogBody } from "./Dialog";
import { Button } from "./Button";
import { ExpandIcon, ImageOffIcon, ExternalLinkIcon, RefreshIcon } from "../components/icons";

// Shared delivered-design preview tile + lightbox (ISI-8209, UX spec §1/§3/§4).
// One component renders the letterboxed image everywhere a design surfaces today
// and shows nothing: the illustration-request card, a review-thread comment, and
// the draft markdown reader. Letterbox (object-contain over bg-surface-2) keeps
// every aspect legible inside a narrow rail without cropping; clicking the tile
// opens a focus-trapped lightbox (Dialog = Radix → Esc, scroll-lock, focus
// return to the triggering button, per spec §5.3).
//
// ISI-8366 (WS-7): a delivered Video Creator asset (assetMime video/*) renders
// with native <video controls> instead of <img>. The video branch keeps the
// letterbox shell but drops the click-to-expand button + lightbox — the browser
// controls own the clicks, so a wrapping button would hijack play/seek.

export interface AssetTileProps {
  /** Fetchable asset URL — same-origin /v1/attachments/{id}, http(s), or a
   * small data: URL. Oversized data: URLs are refused (see note below). */
  url: string;
  /** Accessible description — used for the <img> alt / <video> aria-label and
   * the expand aria-label. Falls back to the request brief at the call site. */
  alt: string;
  /** Asset mime (ISI-8366). A `video/*` mime switches the tile to a native
   * <video> player; anything else (or absent) renders an <img>. */
  mime?: string;
  /** Intrinsic px, when known: reserves the aspect box (no CLS) + <img> sizing. */
  width?: number;
  height?: number;
  /** Lightbox title; falls back to alt. */
  filename?: string;
  className?: string;
}

// Legacy ISI-8202/ISI-8177 rows inline base64 in the body; a multi-hundred-KB
// data: URL must not be painted into the reader. New rows use real URLs. 64KB
// of decoded image ≈ ~88KB of base64 text; cap on the raw string length.
const DATA_URL_MAX = 88 * 1024;

export function AssetTile({ url, alt, mime, width, height, filename, className }: AssetTileProps) {
  const [status, setStatus] = useState<"loading" | "ok" | "error">("loading");
  const [open, setOpen] = useState(false);
  const [bust, setBust] = useState(0);

  const isVideo = (mime ?? "").toLowerCase().startsWith("video/");
  const isData = url.startsWith("data:");
  const oversize = isData && url.length > DATA_URL_MAX;
  // Cache-bust on retry so the browser refetches a transiently-failed URL; data:
  // URLs can't be busted, so retry just resets the load state.
  const src = bust && !isData ? `${url}${url.includes("?") ? "&" : "?"}cb=${bust}` : url;

  function retry() {
    setStatus("loading");
    setBust((b) => b + 1);
  }

  // --- Failed-to-load / oversize fallback (spec §4) -------------------------
  if (oversize || status === "error") {
    return (
      <span className={cx("block", className)}>
        <span className="flex aspect-video w-full flex-col items-center justify-center gap-2 rounded-md border border-border bg-surface-2 p-4 text-center">
          <ImageOffIcon size={22} className="text-text-muted" aria-hidden />
          <span className="text-xs text-text-muted">
            {oversize ? "Large inline image omitted" : isVideo ? "Video unavailable" : "Image unavailable"}
          </span>
          <span className="flex items-center gap-2">
            {!oversize ? (
              <Button variant="ghost" size="sm" iconLeft={<RefreshIcon size={13} />} onClick={retry}>
                Retry
              </Button>
            ) : null}
            <a
              href={url}
              target="_blank"
              rel="noreferrer"
              className="inline-flex items-center gap-1 text-xs text-primary hover:underline"
            >
              <ExternalLinkIcon size={13} /> Open original
            </a>
          </span>
        </span>
      </span>
    );
  }

  // --- Video player (ISI-8366) ---------------------------------------------
  // Native <video controls> inside the same letterbox shell. No click-to-expand
  // wrapper: the browser controls own the pointer, so a surrounding button would
  // swallow play/seek. "Open original" still gives a full-size escape hatch.
  if (isVideo) {
    return (
      <span className={cx("block", className)}>
        <span className="relative block aspect-video w-full overflow-hidden rounded-md border border-border bg-surface-2">
          <video
            src={src}
            controls
            preload="metadata"
            aria-label={alt}
            onLoadedMetadata={() => setStatus("ok")}
            onError={() => setStatus("error")}
            className="h-full w-full bg-black object-contain"
          />
        </span>
        <span className="mt-1 flex items-center justify-end">
          <a
            href={url}
            target="_blank"
            rel="noreferrer"
            className="inline-flex items-center gap-1 text-xs text-primary hover:underline"
          >
            <ExternalLinkIcon size={13} /> Open original
          </a>
        </span>
      </span>
    );
  }

  // --- Preview tile (loading → ok), click to expand -------------------------
  return (
    <span className={cx("block", className)}>
      <button
        type="button"
        aria-label={`Expand image: ${alt}`}
        aria-busy={status === "loading"}
        onClick={() => setOpen(true)}
        className="group relative block aspect-video w-full overflow-hidden rounded-md border border-border bg-surface-2 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary"
      >
        {status === "loading" ? (
          <span className="absolute inset-0 animate-pulse bg-surface-2 motion-reduce:animate-none" aria-hidden />
        ) : null}
        <img
          src={src}
          alt={alt}
          width={width}
          height={height}
          onLoad={() => setStatus("ok")}
          onError={() => setStatus("error")}
          className={cx(
            "h-full w-full object-contain transition-opacity",
            status === "ok" ? "opacity-100" : "opacity-0",
          )}
        />
        <span
          aria-hidden
          className="absolute right-1 top-1 rounded bg-surface/80 p-1 text-text-muted opacity-0 backdrop-blur transition-opacity group-hover:opacity-100 group-focus-visible:opacity-100"
        >
          <ExpandIcon size={14} />
        </span>
      </button>

      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent title={filename || alt} className="w-[min(94vw,56rem)]">
          <DialogBody>
            <img
              src={src}
              alt={alt}
              className="mx-auto max-h-[80vh] w-auto max-w-full rounded-md object-contain"
            />
            <div className="mt-3 flex items-center justify-between gap-3">
              <p className="min-w-0 flex-1 truncate text-sm text-text-muted">{alt}</p>
              <a
                href={url}
                target="_blank"
                rel="noreferrer"
                className="inline-flex shrink-0 items-center gap-1 text-sm text-primary hover:underline"
              >
                <ExternalLinkIcon size={14} /> Open original
              </a>
            </div>
          </DialogBody>
        </DialogContent>
      </Dialog>
    </span>
  );
}
