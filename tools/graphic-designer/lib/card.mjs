// card.mjs — pure, deterministic illustration synthesis for the `graphic` skill.
//
// The walking-skeleton Graphic Designer (ISI-8152, confirmed semantics with the
// Graphic Designer agent): a design-kind review request carries a free-text
// brief + optional anchored span (WORKORDER_NOTES), and the deliverable is an
// ILLUSTRATION posted as a markdown image into the review thread. Until a real
// generative-image backend is wired (S5 / MEDIA_IMAGE_MODEL), the skill renders
// a brand "captioned card" keyed on the brief — a legible, on-brand placeholder
// that proves the whole capture→emit→report→render path end to end WITHOUT any
// model credentials.
//
// Palette (ISI-8369): the card carries the ContentRemixer brand palette shared
// with video-designer (tools/video-designer/lib/presets.mjs) and the
// visual-design / graphic skills — violet #7C3AED, magenta #EC4899, orange
// #F97316 on dark #1A1235. The top accent bar runs the signature tri-colour
// gradient; the kicker is magenta; title/body/footer use the light-violet
// family (#F5F3FF / #C9BEE8 / #9A86C9) for high contrast on the dark ground.
//
// Everything here is a PURE string function (no browser, no network, no fs) so
// generate.test.mjs can assert the SVG contract without Chromium. Rasterization
// (SVG → PNG) and delivery live behind injectable stages in generate.mjs.

// OG-image geometry: 1200x630 is the de-facto social/illustration canvas and
// renders crisply inline in the review thread.
export const CARD = { width: 1200, height: 630 };

// escapeXml makes arbitrary brief text safe to embed in SVG/XML text nodes. The
// five predefined XML entities — &<>"' — are the only characters that can break
// out of a text node or attribute, so escaping them is sufficient and total.
export function escapeXml(s) {
  return String(s ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&apos;");
}

// parseBrief splits WORKORDER_NOTES back into {brief, anchor, feedback} using
// the exact separators MediaFulfiller.mediaBrief writes, in the order it appends
// them: the brief, then "\n\nAnchored span: " (ISI-8152), then
// "\n\nRevision feedback:\n" (the owner's rework critique, ISI-8232 / WS2). The
// feedback section is strictly trailing, so it is peeled off FIRST (before the
// anchor) and the remainder is parsed exactly as before — a round-0 request with
// no feedback is byte-for-byte the pre-WS2 brief/anchor split. An unanchored,
// never-reworked request has neither separator → the whole string is the brief.
// Blank/undefined notes → all empty (the caller fails closed).
export function parseBrief(notes) {
  let raw = String(notes ?? "").trim();
  const fbSep = "\n\nRevision feedback:\n";
  let feedback = "";
  const f = raw.indexOf(fbSep);
  if (f !== -1) {
    feedback = raw.slice(f + fbSep.length).trim();
    raw = raw.slice(0, f).trim();
  }
  const sep = "\n\nAnchored span: ";
  const i = raw.indexOf(sep);
  if (i === -1) return { brief: raw, anchor: "", feedback };
  return { brief: raw.slice(0, i).trim(), anchor: raw.slice(i + sep.length).trim(), feedback };
}

// wrapText greedily packs words into lines of at most maxChars, hard-breaking a
// single word longer than maxChars so one runaway token can never overflow the
// canvas. Returns at most maxLines lines; the last is ellipsized when truncated.
export function wrapText(text, maxChars, maxLines = Infinity) {
  const words = String(text ?? "").trim().split(/\s+/).filter(Boolean);
  const lines = [];
  let line = "";
  const push = () => {
    if (line) lines.push(line);
    line = "";
  };
  for (let w of words) {
    while (w.length > maxChars) {
      push();
      lines.push(w.slice(0, maxChars));
      w = w.slice(maxChars);
    }
    const next = line ? line + " " + w : w;
    if (next.length > maxChars) {
      push();
      line = w;
    } else {
      line = next;
    }
  }
  push();
  if (lines.length <= maxLines) return lines;
  const kept = lines.slice(0, maxLines);
  kept[maxLines - 1] = kept[maxLines - 1].replace(/.{1}$/, "…");
  return kept;
}

// deriveTitle pulls a short headline from the brief: its first sentence/line,
// capped so it stays a single wrapped block. Empty brief → a neutral default.
export function deriveTitle(brief) {
  const first = String(brief ?? "").trim().split(/[\n.]/, 1)[0].trim();
  if (!first) return "Illustration";
  return first.length > 120 ? first.slice(0, 119).trimEnd() + "…" : first;
}

// buildCardSvg renders the deterministic illustration card as a standalone SVG
// string. Same inputs → byte-identical output (no clocks, no randomness), which
// is what makes the smoke + unit tests honest. The layout: a kicker label, the
// derived title, the brief body, an optional anchored-span quote, and a brand
// footer. Text is escaped and wrapped so any brief renders inside the canvas.
export function buildCardSvg({ brief, anchor, revision } = {}) {
  const { width: W, height: H } = CARD;
  // The kicker flips to signal a rework round (ISI-8232 / WS2) so a regenerated
  // card is visibly distinct from its round-0 predecessor; the reviewer's
  // requested changes themselves are folded into the brief body by the caller
  // (generate.mjs run) so the card regenerates against the critique.
  const kicker = revision ? "ILLUSTRATION · REVISION" : "ILLUSTRATION";
  const title = deriveTitle(brief);
  const titleLines = wrapText(title, 34, 3);
  const anchorLines = anchor ? wrapText(anchor, 72, 2) : [];

  const titleStartY = 196;
  const titleLineH = 64;
  const bodyStartY = titleStartY + titleLines.length * titleLineH + 40;
  const bodyLineH = 40;

  // Self-balancing body: fit the body to the vertical space above whatever sits
  // below it — the anchored-span box (top H-190) when a span is present, else the
  // footer (kept clear above H-72) — minus a 16px breathing gap. A tall (3-line)
  // title shrinks the budget; this guarantees the last body baseline always lands
  // above the anchor box / footer for ANY brief length, so body text can never be
  // painted over by the later-drawn anchor block. See ISI-8166.
  const bodyFloorY = anchorLines.length ? H - 190 : H - 72;
  const bodyMax = Math.max(1, Math.floor((bodyFloorY - bodyStartY - 16) / bodyLineH));
  const bodyLines = wrapText(brief, 68, bodyMax);

  const tspans = (lines, x, startY, lineH) =>
    lines
      .map((ln, i) => `<tspan x="${x}" y="${startY + i * lineH}">${escapeXml(ln)}</tspan>`)
      .join("");

  const anchorBlock = anchorLines.length
    ? `
    <rect x="80" y="${H - 190}" width="${W - 160}" height="96" rx="12" fill="#241640" stroke="#7C3AED"/>
    <text x="104" y="${H - 156}" font-family="ui-monospace, 'SF Mono', Menlo, monospace" font-size="20" fill="#F97316">ANCHORED SPAN</text>
    <text font-family="Georgia, 'Times New Roman', serif" font-size="24" font-style="italic" fill="#D7CEF0">${tspans(
        anchorLines,
        104,
        H - 120,
        30,
      )}</text>`
    : "";

  return `<svg xmlns="http://www.w3.org/2000/svg" width="${W}" height="${H}" viewBox="0 0 ${W} ${H}">
  <defs>
    <linearGradient id="bg" x1="0" y1="0" x2="1" y2="1">
      <stop offset="0" stop-color="#1A1235"/>
      <stop offset="1" stop-color="#2A1A4A"/>
    </linearGradient>
    <linearGradient id="accent" x1="0" y1="0" x2="1" y2="0">
      <stop offset="0" stop-color="#7C3AED"/>
      <stop offset="0.5" stop-color="#EC4899"/>
      <stop offset="1" stop-color="#F97316"/>
    </linearGradient>
  </defs>
  <rect width="${W}" height="${H}" fill="url(#bg)"/>
  <rect x="0" y="0" width="${W}" height="8" fill="url(#accent)"/>
  <text x="80" y="120" font-family="ui-monospace, 'SF Mono', Menlo, monospace" font-size="24" letter-spacing="4" fill="#EC4899">${escapeXml(kicker)}</text>
  <text font-family="'Segoe UI', system-ui, -apple-system, sans-serif" font-size="52" font-weight="700" fill="#F5F3FF">${tspans(
    titleLines,
    80,
    titleStartY,
    titleLineH,
  )}</text>
  <text font-family="'Segoe UI', system-ui, -apple-system, sans-serif" font-size="28" fill="#C9BEE8">${tspans(
    bodyLines,
    80,
    bodyStartY,
    bodyLineH,
  )}</text>${anchorBlock}
  <text x="80" y="${H - 44}" font-family="'Segoe UI', system-ui, sans-serif" font-size="22" fill="#9A86C9">ContentRemixer · Graphic Designer</text>
</svg>`;
}
