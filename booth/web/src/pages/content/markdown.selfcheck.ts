// Runnable self-check for the markdown image token (ISI-8209, UX spec §3.3).
// No test framework in this SPA, so this is a standalone assert script:
//   npx tsx src/pages/content/markdown.selfcheck.ts
// It fails loudly (throws) if the anchor-safe `![alt](url)` token regresses.

import { isValidElement } from "react";
import type { ReactNode } from "react";
import { renderMarkdown } from "./markdown";
import { AssetTile } from "../../ui";

interface El {
  type: unknown;
  props: Record<string, unknown>;
}

// Flatten a rendered node tree into every React element it contains.
function collect(node: ReactNode, out: El[] = []): El[] {
  if (Array.isArray(node)) {
    node.forEach((n) => collect(n, out));
    return out;
  }
  if (isValidElement(node)) {
    const props = node.props as Record<string, unknown>;
    out.push({ type: node.type, props });
    collect(props.children as ReactNode, out);
  }
  return out;
}

function assert(cond: boolean, label: string): void {
  if (!cond) throw new Error(`FAIL ${label}`);
}

// --- image token wins over the bare-link token, atomic single data-off -------
{
  const body = "see ![a hero](/v1/attachments/x) end";
  const els = collect(renderMarkdown(body, { highlights: [] }));
  const tiles = els.filter((e) => e.type === AssetTile);
  assert(tiles.length === 1, "image → exactly one AssetTile");
  assert(tiles[0].props.url === "/v1/attachments/x", "AssetTile url from capture 2");
  assert(tiles[0].props.alt === "a hero", "AssetTile alt from capture 1");
  // No bare <a> link should be emitted for the `[a hero](url)` inside `![…]`.
  assert(!els.some((e) => e.type === "a"), "image token not also parsed as a link");
  // Atomic: the wrapper span carries ONE data-off = the token's first char (`!`).
  const wrapper = els.find(
    (e) =>
      e.type === "span" &&
      e.props["data-off"] !== undefined &&
      (e.props.children as { type?: unknown } | undefined)?.type === AssetTile,
  );
  assert(!!wrapper, "AssetTile wrapped in a data-off span");
  assert(wrapper!.props["data-off"] === body.indexOf("!"), "data-off points at the token's first char");
}

// --- a bare link still renders as a link, not an image -----------------------
{
  const els = collect(renderMarkdown("see [label](/u) end", { highlights: [] }));
  assert(!els.some((e) => e.type === AssetTile), "bare link → no AssetTile");
  const a = els.find((e) => e.type === "a");
  assert(!!a && a.props.href === "/u", "bare link → <a href>");
}

// --- video block (ISI-8366 WS-7): raw <video> tag → one video AssetTile ------
{
  const body =
    "intro\n\n<video controls src=\"/v1/attachments/clip\" aria-label=\"demo reel\"></video>\n\nafter";
  const els = collect(renderMarkdown(body, { highlights: [] }));
  const tiles = els.filter((e) => e.type === AssetTile);
  assert(tiles.length === 1, "video block → exactly one AssetTile");
  assert(tiles[0].props.url === "/v1/attachments/clip", "video AssetTile url from src");
  assert(tiles[0].props.alt === "demo reel", "video AssetTile alt from aria-label");
  assert(String(tiles[0].props.mime).startsWith("video/"), "video AssetTile carries a video mime");
  // Atomic: a single data-off span at the tag's first char ("<").
  const wrapper = els.find(
    (e) =>
      e.type === "span" &&
      e.props["data-off"] !== undefined &&
      (e.props.children as { type?: unknown } | undefined)?.type === AssetTile,
  );
  assert(!!wrapper, "video AssetTile wrapped in a data-off span");
  assert(wrapper!.props["data-off"] === body.indexOf("<video"), "data-off points at the <video tag start");
  // The raw tag text must NOT leak as a literal paragraph.
  assert(
    !els.some((e) => typeof e.props?.children === "string" && (e.props.children as string).includes("<video")),
    "raw <video> tag not rendered as literal text",
  );
}

// eslint-disable-next-line no-console
console.log("OK markdown image-token self-check");
