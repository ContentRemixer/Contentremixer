// publish.mjs — asset hosting + result-report for the `video-designer` skill
// (ISI-8363 / WS-3). Mirrors the graphic skill's publish.mjs: the actor hosts
// the asset itself and POSTs a browser-fetchable URL to the result endpoint
// (report-then-exit, fail-closed). Kept local so this tool module stays
// self-contained (no cross-tool import).
//
// HOSTING: a review-request FulfillmentOrder carries no repo/PAT on the primary
// path (see graphic-designer/lib/publish.mjs for the full AD-2 rationale), so
// the default sink is an inline `data:video/mp4;base64,…` URL — self-contained,
// never 404s, renders inline in the review thread with no session. A short
// Shape (i) sting video of solid brand cards compresses to well under the cap.
// ASSET_SINK=git is the seam for committing the MP4 to a PUBLIC repo and
// reporting its raw URL when an external, linkable asset is preferred.
//
// Both sinks are fail-closed: any failure throws and the caller exits non-zero
// WITHOUT reporting, so MediaFulfiller sees ErrNoAsset and the request stays
// parked — never a bogus or blank asset URL.

// 8 MiB cap on the raw MP4 before encoding. A sting-only Shape (i) video is a
// few hundred KB at most; this is the backstop that fails a runaway render
// closed (e.g. a future long-form manifest) rather than inlining a multi-MB blob
// into the review thread / illustration_requests row.
//
// ponytail: an 8 MiB inline data URL is heavy for a thread. The real fix is a
// control-plane blob store / capability URL (ISI-8150 AD-2, still unbuilt) or
// ASSET_SINK=git. Until then the cap bounds the inline blob; raise it or flip
// the sink when a hosted-asset path lands.
//
// ISI-8365 (WS-6) resolution: the OBJECT STORE is the control plane's
// booth.attachments blob table — the data URL here is only the actor→control-
// plane TRANSPORT; the fulfill consumer decodes it once into that blob store
// (appcontent.BuildAsset, which adopts this video/mp4 envelope mime first-class)
// and the asset is then range-served from GET /v1/attachments/{id} for <video>
// seeking. A dedicated actor-side byte-upload endpoint (bypassing the inline
// transport for assets larger than this cap) is the AD-2 capability-URL build,
// deferred until a real brief exceeds the cap; ASSET_SINK=git is the interim
// escape hatch for a truly large, externally hosted asset.
export const MAX_VIDEO_BYTES = 8 * 1024 * 1024;

// mp4ToDataUrl encodes MP4 bytes as an inline data URL. Throws when the buffer
// is empty (nothing rendered) or exceeds the byte cap — both fail-closed.
export function mp4ToDataUrl(buffer) {
  if (!buffer || buffer.length === 0) {
    throw new Error("video-designer: empty MP4 buffer (nothing to publish)");
  }
  if (buffer.length > MAX_VIDEO_BYTES) {
    throw new Error(
      `video-designer: MP4 ${buffer.length}B exceeds cap ${MAX_VIDEO_BYTES}B (fail closed)`,
    );
  }
  return "data:video/mp4;base64," + Buffer.from(buffer).toString("base64");
}

// gitRawUrl derives the durable raw.githubusercontent URL for a committed path.
export function gitRawUrl({ repo, branch, path }) {
  return `https://raw.githubusercontent.com/${repo}/${branch}/${path}`;
}

// publishToGit commits the MP4 to repo@branch at path via the GitHub Contents
// API and returns the raw URL. Requires a token with contents:write on a PUBLIC
// repo. fetchFn is injectable for tests. Throws on any non-2xx — fail closed.
export async function publishToGit({ repo, branch, path, token, buffer }, fetchFn = fetch) {
  if (!repo || !token) {
    throw new Error("video-designer: ASSET_SINK=git needs ASSET_REPO and GITHUB_TOKEN");
  }
  const api = `https://api.github.com/repos/${repo}/contents/${path}`;
  const res = await fetchFn(api, {
    method: "PUT",
    headers: {
      Authorization: "Bearer " + token,
      Accept: "application/vnd.github+json",
      "Content-Type": "application/json",
    },
    body: JSON.stringify({
      message: `chore(video-designer): video asset ${path}`,
      content: Buffer.from(buffer).toString("base64"),
      branch,
    }),
  });
  if (!res.ok) {
    const detail = await safeText(res);
    throw new Error(`video-designer: git publish ${res.status}: ${detail}`);
  }
  return gitRawUrl({ repo, branch, path });
}

// publishAsset dispatches on the chosen sink and returns the asset URL.
export async function publishAsset(buffer, cfg, deps = {}) {
  const sink = (cfg.sink || "data").toLowerCase();
  if (sink === "data") return mp4ToDataUrl(buffer);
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
  throw new Error(`video-designer: unknown ASSET_SINK '${sink}' (expected data|git)`);
}

// reportResult POSTs {assetUrl} to the control plane with the shared bearer and
// resolves only on a 2xx — report-then-exit (AD-1). A missing endpoint or a
// non-2xx throws → fail closed (the Job fails, nothing is reported).
export async function reportResult({ endpoint, token, assetUrl }, fetchFn = fetch) {
  if (!endpoint) throw new Error("video-designer: no SUBSTRATE_RESULT_ENDPOINT to report to");
  if (!assetUrl) throw new Error("video-designer: refusing to report an empty assetUrl");
  const headers = { "Content-Type": "application/json" };
  if (token) headers.Authorization = "Bearer " + token;
  const res = await fetchFn(endpoint, {
    method: "POST",
    headers,
    body: JSON.stringify({ assetUrl }),
  });
  if (!res.ok) {
    const detail = await safeText(res);
    throw new Error(`video-designer: result report ${res.status}: ${detail}`);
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
