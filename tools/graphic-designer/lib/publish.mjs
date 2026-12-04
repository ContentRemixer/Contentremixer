// publish.mjs — asset hosting + result-report for the `graphic` skill.
//
// HOSTING DECISION (ISI-8152 AC2 — "decide host, document the choice").
//
// S1 (ISI-8151) shipped the result endpoint as URL-only JSON — `POST
// /v1/actors/{id}/result` with `{"assetUrl":"…"}` — and did NOT build the
// control-plane blob store / `GET /v1/assets/{id}` capability URL the ISI-8150
// design doc (AD-2) had assumed. So the actor cannot upload bytes; it must
// report a URL it hosts itself. Two constraints pin the walking-skeleton choice:
//
//   1. A review-request FulfillmentOrder carries NO repo/issue/PR and NO PAT
//      (dispatch/fulfillment.go) — so git-flushing to "the content/PR branch à
//      la demo-recorder ADR-4" is impossible on the primary path: there is no
//      repo to push to and (for a private repo) a raw.githubusercontent URL is
//      not browser-fetchable without a session anyway.
//   2. The asset is rendered by a browser in the Admin review thread with NO
//      session (the consumer emits `![illustration](<assetUrl>)`), exactly the
//      "capability URL" property AD-2 wanted.
//
// DECISION: default sink = an inline `data:image/png;base64,…` URL (`ASSET_SINK`
// unset or `data`). A data URL is maximally durable (self-contained, never
// 404s), needs ZERO new infra / repo / credential, and renders inline in the
// review thread with no session — the one host that satisfies the no-repo
// primary path fail-closed. The card is rasterized at a bounded resolution
// (generate.mjs RENDER_MAX_WIDTH, ISI-8177) so the base64 payload stays modest;
// MAX_DATA_URL_BYTES is the backstop cap so a runaway asset fails closed rather
// than bloating the thread/row.
//
// An optional `ASSET_SINK=git` commits the PNG to a PUBLIC repo via the GitHub
// Contents API (needs `ASSET_REPO`, `GITHUB_TOKEN`, optional `ASSET_BRANCH`) and
// reports the durable raw URL — the seam for when an external, linkable asset is
// preferred over an inline blob. Both sinks are fail-closed: any failure throws
// and the caller exits non-zero WITHOUT reporting, so `MediaFulfiller` sees
// `ErrNoAsset` and the design row stays parked — never a bogus URL.

// 512 KiB cap on the base64 data URL (ISI-8177). The primary bound on asset
// size is the render-resolution cap in generate.mjs (RENDER_MAX_WIDTH), which
// keeps a typical card's base64 payload well under this. This cap is the
// backstop safety margin: the original 256 KiB was tuned to a sparse
// walking-skeleton card and a rich real brief (246 KB PNG → 328 KB base64)
// tripped it, failing the whole fulfillment closed. 512 KiB leaves headroom for
// an unusually dense brief while still fail-closing a genuinely runaway
// rasterization rather than bloating the review thread / illustration_requests
// row with a multi-megabyte blob.
export const MAX_DATA_URL_BYTES = 512 * 1024;

// pngToDataUrl encodes PNG bytes as an inline data URL. Throws when the buffer
// is empty (nothing was rendered) or the encoded URL would exceed the cap —
// both are fail-closed: the caller must never report a blank or oversized asset.
export function pngToDataUrl(buffer) {
  if (!buffer || buffer.length === 0) {
    throw new Error("graphic: empty PNG buffer (nothing to publish)");
  }
  const url = "data:image/png;base64," + Buffer.from(buffer).toString("base64");
  if (url.length > MAX_DATA_URL_BYTES) {
    throw new Error(
      `graphic: data URL ${url.length}B exceeds cap ${MAX_DATA_URL_BYTES}B (fail closed)`,
    );
  }
  return url;
}

// gitRawUrl derives the durable raw.githubusercontent URL for a committed path.
export function gitRawUrl({ repo, branch, path }) {
  return `https://raw.githubusercontent.com/${repo}/${branch}/${path}`;
}

// publishToGit commits the PNG to repo@branch at path via the GitHub Contents
// API and returns the raw URL. Requires a token with contents:write on a PUBLIC
// repo (so the raw URL is browser-fetchable with no session). fetchFn is
// injectable for tests. Throws on any non-2xx — fail closed.
export async function publishToGit({ repo, branch, path, token, buffer }, fetchFn = fetch) {
  if (!repo || !token) throw new Error("graphic: ASSET_SINK=git needs ASSET_REPO and GITHUB_TOKEN");
  const api = `https://api.github.com/repos/${repo}/contents/${path}`;
  const res = await fetchFn(api, {
    method: "PUT",
    headers: {
      Authorization: "Bearer " + token,
      Accept: "application/vnd.github+json",
      "Content-Type": "application/json",
    },
    body: JSON.stringify({
      message: `chore(graphic): illustration asset ${path}`,
      content: Buffer.from(buffer).toString("base64"),
      branch,
    }),
  });
  if (!res.ok) {
    const detail = await safeText(res);
    throw new Error(`graphic: git publish ${res.status}: ${detail}`);
  }
  return gitRawUrl({ repo, branch, path });
}

// publishAsset dispatches on the chosen sink and returns the asset URL.
export async function publishAsset(buffer, cfg, deps = {}) {
  const sink = (cfg.sink || "data").toLowerCase();
  if (sink === "data") return pngToDataUrl(buffer);
  if (sink === "git") {
    return publishToGit(
      {
        repo: cfg.repo,
        branch: cfg.branch || "media-assets",
        path: cfg.assetPath,
        token: cfg.githubToken,
        buffer,
      },
      deps.fetchFn,
    );
  }
  throw new Error(`graphic: unknown ASSET_SINK '${sink}' (expected data|git)`);
}

// reportResult POSTs {assetUrl} to the control plane (ISI-8151) with the shared
// bearer and resolves only on a 2xx — "report-then-exit" (AD-1): the caller
// exits 0 ONLY after this resolves. endpoint is the FULL URL the runtime injects
// (SUBSTRATE_RESULT_ENDPOINT already includes /v1/actors/{id}/result). A missing
// endpoint or non-2xx throws → fail closed (the Job fails, nothing is reported).
export async function reportResult({ endpoint, token, assetUrl }, fetchFn = fetch) {
  if (!endpoint) throw new Error("graphic: no SUBSTRATE_RESULT_ENDPOINT to report to");
  if (!assetUrl) throw new Error("graphic: refusing to report an empty assetUrl");
  const headers = { "Content-Type": "application/json" };
  if (token) headers.Authorization = "Bearer " + token;
  const res = await fetchFn(endpoint, {
    method: "POST",
    headers,
    body: JSON.stringify({ assetUrl }),
  });
  if (!res.ok) {
    const detail = await safeText(res);
    throw new Error(`graphic: result report ${res.status}: ${detail}`);
  }
  return res.status;
}

async function safeText(res) {
  try {
    return (await res.text()).slice(0, 200);
  } catch {
    return "<no body>";
  }
}
