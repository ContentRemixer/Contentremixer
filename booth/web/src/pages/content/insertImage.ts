// Insert-into-draft embed (ISI-8210, UX spec §2.3). Builds the new bodyMd when a
// reviewer embeds an accepted design as a standard markdown image. The image is
// always written as its own block (blank line before and after) so the ISI-8209
// renderer paints it as a figure, never glued mid-paragraph.
//
// Two placements (spec §2.2):
//   • "anchor"  — insert at the end of the line that contains the request's
//                 anchor.end, so the image lands AFTER the sentence it
//                 illustrates (not mid-word).
//   • "end"     — append to the end of the draft (atOffset === null).
//
// The resulting string flows through the ISI-8181 editable-draft PUT with
// expectUpdatedAt CAS; ISI-8180's remap engine shifts comment/finding anchors
// that sit after the insertion point (the insert is an ordinary body edit).

/** Markdown image token for an asset. Alt is sanitised so it can never break
 * the single-line `![alt](url)` token the renderer parses (no `]`, no newline). */
export function imageToken(alt: string, url: string): string {
  const safeAlt = alt.replace(/[\r\n]+/g, " ").replace(/\]/g, "").trim();
  return `![${safeAlt}](${url})`;
}

/** Raw-HTML video token for a delivered Video Creator asset (ISI-8366, WS-7).
 * Markdown has no video embed, so a `<video>` tag is written as its own block;
 * the ISI-8209 renderer paints it with native controls and the ISI-8220 publish
 * rewrite repoints the src into the repo, so it also plays in the shipped
 * article. Both the url and the aria-label are placed in double-quoted
 * attributes, so any `"`, `<` or `>` in them is stripped to keep the single-line
 * tag the renderer (and the publish regex) parse intact; the label also loses
 * newlines. */
export function videoToken(alt: string, url: string): string {
  const safeAlt = alt.replace(/[\r\n]+/g, " ").replace(/["<>]/g, "").trim();
  const safeUrl = url.replace(/["<>]/g, "");
  return `<video controls src="${safeUrl}" aria-label="${safeAlt}"></video>`;
}

/**
 * Return bodyMd with `token` inserted as its own block.
 * @param atOffset bodyMd offset to anchor at (typically anchor.end); null = end of draft.
 */
export function insertBlockIntoBody(body: string, token: string, atOffset: number | null): string {
  // End-of-draft, or an anchor on the final line, both land at the tail.
  let lineEnd: number;
  if (atOffset === null) {
    lineEnd = body.length;
  } else {
    const clamped = Math.max(0, Math.min(atOffset, body.length));
    const nl = body.indexOf("\n", clamped);
    lineEnd = nl === -1 ? body.length : nl;
  }

  // Trim the seam so we always get exactly one blank line on each side, never a
  // run of 3+ newlines and never a glued paragraph.
  const before = body.slice(0, lineEnd).replace(/\s+$/, "");
  const rest = body.slice(lineEnd).replace(/^\s+/, "");
  const tail = rest.length ? `\n\n${rest}` : "\n";
  return before.length ? `${before}\n\n${token}${tail}` : `${token}${tail}`;
}

/** Insert a delivered design as a markdown image block. */
export function insertImageIntoBody(
  body: string,
  alt: string,
  url: string,
  atOffset: number | null,
): string {
  return insertBlockIntoBody(body, imageToken(alt, url), atOffset);
}

/** Insert a delivered video as a raw `<video>` HTML block (ISI-8366, WS-7). */
export function insertVideoIntoBody(
  body: string,
  alt: string,
  url: string,
  atOffset: number | null,
): string {
  return insertBlockIntoBody(body, videoToken(alt, url), atOffset);
}
