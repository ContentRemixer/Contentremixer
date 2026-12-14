// svggen.mjs — the REAL graphic generator for the `graphic` skill (ISI-8298).
//
// Replaces the deterministic captioned-card placeholder (lib/card.mjs) with a
// model-backed path: given the brief (+ anchor, + rework critique) it asks an
// OpenAI-compatible chat model — routed through the in-cluster LiteLLM gateway,
// the SAME gateway the prose writer uses (app/internal/litellm) — to emit a
// standalone `<svg>` DIAGRAM, FLOWCHART, or flat ILLUSTRATION, then hands the
// SVG back to generate.mjs's existing rasterize→publish→report pipeline verbatim.
//
// WHY SVG and not Mermaid: the deliverable is a RASTERIZED PNG posted into the
// review thread, and SVG is the vector form that rasterizes losslessly through
// the Chromium we already launch (rasterizeSvg) with ZERO new rendering infra.
// Mermaid is a *source* format that needs its own JS renderer bundled into the
// hardened actor image; the three intents the brief routes on (architecture →
// node/edge diagram, logic → flowchart, concept → illustration) are all directly
// expressible as SVG, so we take the lazy, infra-free form.
// ponytail: Mermaid output is a deliberate non-goal here (ceiling: no bundled
// mermaid renderer in the image). Upgrade path = add `mermaid` to package.json
// and render mermaid→svg inside the existing Playwright page before rasterizing.
//
// SYSTEM PROMPT = the design-skill guidance. The skills/ tree is NOT baked into
// the media-actor image (Dockerfile build context is tools/, not the repo root),
// so the visual-design skill's rules are mirrored INLINE below rather than read
// from skills/visual-design/SKILL.md at runtime. Keep the two in sync.
//
// FAIL-CLOSED (AC3, ErrNoAsset contract): a configured-credential run that
// produces no parseable <svg>, a structurally-empty "text card", or an unsafe
// SVG (script / external fetch) THROWS — the orchestrator never reports, the Job
// fails, the row stays parked. The captioned card is the fallback ONLY when no
// model credential is configured (generate.mjs run()), never a silent cover for
// a bad model response.

// The LiteLLM gateway chat-completions path — matches app/internal/litellm
// ChatPath so the actor talks to the same OpenAI-compatible front door.
export const CHAT_PATH = "/v1/chat/completions";

// Default per-call budget. Diagram synthesis is a single short completion;
// 60s is generous and still fails closed rather than hanging the Job.
export const DEFAULT_LLM_TIMEOUT_MS = 60_000;

// Brand palette + hard rules, distilled from skills/visual-design/SKILL.md.
// Kept inline because skills/ is not in the actor image (see header).
const DESIGN_RULES = `You are the ContentRemixer Graphic Designer. You output ONE standalone SVG that illustrates the brief — a technical diagram, a flowchart, or a flat concept illustration — NOT a text card.

Brand palette (use 2–3, no more): violet #7C3AED, magenta #EC4899, orange #F97316, on a dark #1A1235 or light #F5F3FF ground. Neutral ink #E8E4F5 on dark, #2A1A4A on light.

Match the visual to the brief's intent:
- Architecture / components / systems → a node+edge DIAGRAM: labelled boxes connected by arrows.
- A process / decision / "how it flows" → a FLOWCHART: steps as boxes, decisions as diamonds, verb-labelled arrows ("sends", "rejects").
- A concept / emotion / hero → a flat ILLUSTRATION built from vector shapes (rect/circle/path), 2–3 brand colours.

Hard rules:
- Return ONLY the SVG, nothing else. Start with <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1200 630"> and end with </svg>.
- The picture must be made of SHAPES (rect, circle, ellipse, line, polyline, polygon, path). Text appears ONLY as short labels on those shapes — never paragraphs of prose on a background. If you cannot illustrate it with shapes, you are doing it wrong.
- Label every box and every arrow. Verb-label arrows.
- Max 7 primary boxes; if the brief needs more, group them.
- NO <script>, NO external resources (no http(s):// or // or file: hrefs, no <image> pointing off-document). Everything inline and self-contained.
- Flat, modern, legible. No gradients-as-decoration overload, no stock clichés.`;

// Two compact few-shot exemplars: a node+edge architecture diagram and a
// decision flowchart. They anchor the model on "shapes with short labels",
// the brand palette, and the strict SVG-only output envelope.
const FEWSHOT = [
  {
    role: "user",
    content: "Brief: Diagram how the OTLP collector drops PII before exporting telemetry to the backend.",
  },
  {
    role: "assistant",
    content: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1200 630"><rect width="1200" height="630" fill="#1A1235"/><rect x="80" y="250" width="240" height="120" rx="12" fill="#7C3AED"/><text x="200" y="316" fill="#E8E4F5" font-family="sans-serif" font-size="26" text-anchor="middle">App (OTLP)</text><rect x="480" y="250" width="240" height="120" rx="12" fill="#EC4899"/><text x="600" y="306" fill="#1A1235" font-family="sans-serif" font-size="24" text-anchor="middle">Collector</text><text x="600" y="338" fill="#1A1235" font-family="sans-serif" font-size="18" text-anchor="middle">PII scrub</text><rect x="880" y="250" width="240" height="120" rx="12" fill="#F97316"/><text x="1000" y="316" fill="#1A1235" font-family="sans-serif" font-size="24" text-anchor="middle">Backend</text><line x1="320" y1="310" x2="480" y2="310" stroke="#E8E4F5" stroke-width="3" marker-end="url(#a)"/><line x1="720" y1="310" x2="880" y2="310" stroke="#E8E4F5" stroke-width="3" marker-end="url(#a)"/><text x="400" y="296" fill="#E8E4F5" font-family="sans-serif" font-size="18" text-anchor="middle">sends spans</text><text x="800" y="296" fill="#E8E4F5" font-family="sans-serif" font-size="18" text-anchor="middle">exports clean</text><defs><marker id="a" markerWidth="10" markerHeight="10" refX="8" refY="3" orient="auto"><path d="M0,0 L8,3 L0,6 Z" fill="#E8E4F5"/></marker></defs></svg>`,
  },
  {
    role: "user",
    content: "Brief: Flowchart of the content review gate: a draft is either delivered or sent back for changes.",
  },
  {
    role: "assistant",
    content: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1200 630"><rect width="1200" height="630" fill="#F5F3FF"/><rect x="500" y="60" width="200" height="90" rx="12" fill="#7C3AED"/><text x="600" y="112" fill="#F5F3FF" font-family="sans-serif" font-size="24" text-anchor="middle">Draft</text><polygon points="600,220 760,330 600,440 440,330" fill="#EC4899"/><text x="600" y="338" fill="#F5F3FF" font-family="sans-serif" font-size="22" text-anchor="middle">Review?</text><rect x="120" y="500" width="240" height="90" rx="12" fill="#F97316"/><text x="240" y="552" fill="#2A1A4A" font-family="sans-serif" font-size="22" text-anchor="middle">Request changes</text><rect x="840" y="500" width="240" height="90" rx="12" fill="#7C3AED"/><text x="960" y="552" fill="#F5F3FF" font-family="sans-serif" font-size="22" text-anchor="middle">Deliver</text><line x1="600" y1="150" x2="600" y2="220" stroke="#2A1A4A" stroke-width="3"/><line x1="480" y1="370" x2="300" y2="500" stroke="#2A1A4A" stroke-width="3"/><text x="360" y="450" fill="#2A1A4A" font-family="sans-serif" font-size="18">rejected</text><line x1="720" y1="370" x2="900" y2="500" stroke="#2A1A4A" stroke-width="3"/><text x="820" y="450" fill="#2A1A4A" font-family="sans-serif" font-size="18">approved</text></svg>`,
  },
];

// STRUCTURAL_TAGS are the SVG primitives that make a picture a picture. An SVG
// with none of them (only <text> on a <rect> ground) is the very "text card"
// this generator exists to stop shipping.
const STRUCTURAL_TAGS = ["path", "circle", "ellipse", "line", "polyline", "polygon"];

// intentFor is a cheap keyword router that nudges the user prompt toward the
// right visual form. It is advisory (the system prompt already teaches the
// model to route); the hint just sharpens weak briefs. Pure + deterministic.
export function intentFor(brief, anchor = "") {
  const t = `${brief} ${anchor}`.toLowerCase();
  if (/\b(flow|flowchart|process|step|decision|workflow|pipeline stage|if |when )/.test(t)) {
    return "flowchart";
  }
  if (/\b(architecture|diagram|system|component|service|api|data flow|sequence|topology|schema)\b/.test(t)) {
    return "diagram";
  }
  return "illustration";
}

// buildMessages assembles the chat request: the design-rules system prompt, the
// few-shot exemplars, then the real brief with the routed intent hint and any
// rework critique. anchor/feedback are optional. Pure.
export function buildMessages({ brief, anchor = "", feedback = "" }) {
  const intent = intentFor(brief, anchor);
  const parts = [`Brief: ${brief}`];
  if (anchor) parts.push(`This illustrates the anchored passage: "${anchor}".`);
  if (feedback) {
    parts.push(
      `This is a REVISION. The reviewer requested these changes — apply them, do not re-draw the original verbatim:\n${feedback}`,
    );
  }
  parts.push(`Best form for this brief: ${intent}. Return ONLY the SVG.`);
  return [
    { role: "system", content: DESIGN_RULES },
    ...FEWSHOT,
    { role: "user", content: parts.join("\n\n") },
  ];
}

// extractSvg pulls the <svg>…</svg> out of a model response that may be wrapped
// in prose or a ```svg fence. Throws (fail closed) when there is no SVG root.
export function extractSvg(text) {
  const s = String(text ?? "");
  const m = s.match(/<svg[\s\S]*?<\/svg>/i);
  if (!m) throw new Error("graphic: model returned no <svg> (fail closed)");
  return m[0].trim();
}

// assertSafeSvg rejects the two ways a hallucinated/adversarial SVG could reach
// out of the sandbox when the raster browser loads it: embedded script, and any
// reference to an off-document resource (which the networkidle screenshot would
// try to fetch). Model output is a trust boundary — fail closed, do not sanitize
// and ship. Data-URI embeds are allowed (self-contained).
export function assertSafeSvg(svg) {
  if (/<script[\s>]/i.test(svg)) throw new Error("graphic: SVG contains <script> (fail closed)");
  // Any href/src/url() pointing at a network or filesystem scheme.
  if (/(href|src)\s*=\s*["']?\s*(https?:|\/\/|file:|ftp:)/i.test(svg)) {
    throw new Error("graphic: SVG references an external resource (fail closed)");
  }
  if (/url\(\s*['"]?\s*(https?:|\/\/|file:)/i.test(svg)) {
    throw new Error("graphic: SVG references an external resource (fail closed)");
  }
}

// validateStructural enforces the core contract: the output must be a PICTURE,
// not text on a background. It must carry at least one structural primitive
// (path/circle/line/…) — a bare <rect> ground plus <text> is NOT enough, since
// that is exactly the captioned-card shape. Throws (fail closed) otherwise.
export function validateStructural(svg) {
  const has = STRUCTURAL_TAGS.some((tag) => new RegExp(`<${tag}[\\s/>]`, "i").test(svg));
  if (!has) {
    throw new Error(
      "graphic: SVG has no structural shapes — predominantly text (fail closed, ErrNoAsset)",
    );
  }
}

// chatComplete is the default OpenAI-compatible call against the LiteLLM gateway.
// Injectable fetchFn for tests. Throws on non-2xx or an empty completion.
export async function chatComplete({ endpoint, apiKey, model, messages, timeoutMs }, fetchFn = fetch) {
  if (!endpoint) throw new Error("graphic: no LITELLM_ENDPOINT for the image model");
  if (!model) throw new Error("graphic: no MEDIA_IMAGE_MODEL configured");
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs || DEFAULT_LLM_TIMEOUT_MS);
  try {
    const headers = { "Content-Type": "application/json" };
    if (apiKey) headers.Authorization = "Bearer " + apiKey;
    const res = await fetchFn(endpoint.replace(/\/$/, "") + CHAT_PATH, {
      method: "POST",
      headers,
      body: JSON.stringify({ model, messages, temperature: 0.4 }),
      signal: controller.signal,
    });
    if (!res.ok) {
      const detail = await safeText(res);
      throw new Error(`graphic: image model ${res.status}: ${detail}`);
    }
    const json = await res.json();
    const content = json?.choices?.[0]?.message?.content;
    if (!content || !String(content).trim()) {
      throw new Error("graphic: image model returned an empty completion (fail closed)");
    }
    return String(content);
  } finally {
    clearTimeout(timer);
  }
}

// generateSvg is the model-backed generator stage: build messages → call the
// model → extract, safety-check, and structurally validate the SVG. Every step
// is fail-closed, so a configured run NEVER degrades to a text card — it throws
// and the Job fails (generate.mjs only falls back to the card when no model
// credential is configured at all). `deps.chat` is injectable for tests.
export async function generateSvg(cfg, { brief, anchor, feedback }, deps = {}) {
  const chat = deps.chat || chatComplete;
  const messages = buildMessages({ brief, anchor, feedback });
  const raw = await chat({
    endpoint: cfg.llmEndpoint,
    apiKey: cfg.llmKey,
    model: cfg.imageModel,
    messages,
    timeoutMs: cfg.llmTimeoutMs,
  });
  const svg = extractSvg(raw);
  assertSafeSvg(svg);
  validateStructural(svg);
  return svg;
}

async function safeText(res) {
  try {
    return (await res.text()).slice(0, 200);
  } catch {
    return "<no body>";
  }
}
