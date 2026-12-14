// Unit tests for the model-backed graphic generator (ISI-8298). Pure — the chat
// call is injected, so NO network and NO model. Run: node --test
import assert from "node:assert/strict";
import { test } from "node:test";

import {
  CHAT_PATH,
  intentFor,
  buildMessages,
  extractSvg,
  assertSafeSvg,
  validateStructural,
  chatComplete,
  generateSvg,
} from "./lib/svggen.mjs";

const DIAGRAM = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1200 630"><rect width="1200" height="630" fill="#1A1235"/><rect x="80" y="250" width="200" height="100" rx="12" fill="#7C3AED"/><line x1="280" y1="300" x2="480" y2="300" stroke="#fff"/><text x="180" y="300" fill="#fff">App</text></svg>`;
const TEXTCARD = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1200 630"><rect width="1200" height="630" fill="#1A1235"/><text x="80" y="120" fill="#fff">A headline</text><text x="80" y="200" fill="#fff">some brief body text with no shapes at all</text></svg>`;

test("intentFor routes brief keywords to a visual form", () => {
  assert.equal(intentFor("Diagram the system architecture of the API"), "diagram");
  assert.equal(intentFor("Flowchart of the review process with a decision"), "flowchart");
  assert.equal(intentFor("A hopeful concept hero about shipping"), "illustration");
});

test("buildMessages carries system rules, few-shots, brief, anchor, and revision critique", () => {
  const msgs = buildMessages({
    brief: "Diagram the pipeline",
    anchor: "the ingestion funnel",
    feedback: "Make the collector violet",
  });
  assert.equal(msgs[0].role, "system");
  assert.ok(/ContentRemixer Graphic Designer/.test(msgs[0].content));
  assert.ok(msgs.length >= 6, "system + >=2 few-shot pairs + user");
  const user = msgs[msgs.length - 1];
  assert.equal(user.role, "user");
  assert.ok(user.content.includes("Diagram the pipeline"));
  assert.ok(user.content.includes("the ingestion funnel"), "anchor folded in");
  assert.ok(user.content.includes("REVISION"), "rework flagged");
  assert.ok(user.content.includes("Make the collector violet"), "critique folded in");
  assert.ok(/Best form for this brief: diagram/.test(user.content), "routed intent hint");
});

test("extractSvg pulls the SVG from a bare, fenced, or prose-wrapped response", () => {
  assert.ok(extractSvg(DIAGRAM).startsWith("<svg"));
  assert.ok(extractSvg("Here you go:\n```svg\n" + DIAGRAM + "\n```").startsWith("<svg"));
  assert.ok(extractSvg("blah " + DIAGRAM + " trailing").endsWith("</svg>"));
  assert.throws(() => extractSvg("I cannot draw that."), /no <svg>/);
  assert.throws(() => extractSvg(""), /no <svg>/);
});

test("assertSafeSvg fails closed on script or external resources", () => {
  assert.doesNotThrow(() => assertSafeSvg(DIAGRAM));
  assert.throws(() => assertSafeSvg(DIAGRAM.replace("</svg>", "<script>x()</script></svg>")), /script/);
  assert.throws(
    () => assertSafeSvg(DIAGRAM.replace("</svg>", '<image href="https://evil/x.png"/></svg>')),
    /external resource/,
  );
  assert.throws(
    () => assertSafeSvg(DIAGRAM.replace("fill=\"#1A1235\"", "fill=\"url(//evil/x)\"")),
    /external resource/,
  );
});

test("validateStructural rejects a predominantly-text card, accepts real shapes", () => {
  assert.doesNotThrow(() => validateStructural(DIAGRAM));
  assert.throws(() => validateStructural(TEXTCARD), /no structural shapes/);
});

test("chatComplete posts to the gateway chat path and returns the completion", async () => {
  let seen;
  const out = await chatComplete(
    { endpoint: "http://litellm:4000/", apiKey: "sk-x", model: "gpt-img", messages: [{ role: "user", content: "hi" }] },
    async (url, opts) => {
      seen = { url, opts };
      return { ok: true, status: 200, json: async () => ({ choices: [{ message: { content: DIAGRAM } }] }) };
    },
  );
  assert.equal(out, DIAGRAM);
  assert.equal(seen.url, "http://litellm:4000" + CHAT_PATH, "trailing slash trimmed, chat path appended");
  assert.equal(seen.opts.headers.Authorization, "Bearer sk-x");
  const body = JSON.parse(seen.opts.body);
  assert.equal(body.model, "gpt-img");
  assert.ok(Array.isArray(body.messages));
});

test("chatComplete fails closed on missing config, non-2xx, and empty completion", async () => {
  await assert.rejects(chatComplete({ endpoint: "", model: "m", messages: [] }), /no LITELLM_ENDPOINT/);
  await assert.rejects(chatComplete({ endpoint: "http://x", model: "", messages: [] }), /no MEDIA_IMAGE_MODEL/);
  await assert.rejects(
    chatComplete({ endpoint: "http://x", model: "m", messages: [] }, async () => ({
      ok: false,
      status: 500,
      text: async () => "boom",
    })),
    /image model 500/,
  );
  await assert.rejects(
    chatComplete({ endpoint: "http://x", model: "m", messages: [] }, async () => ({
      ok: true,
      status: 200,
      json: async () => ({ choices: [{ message: { content: "   " } }] }),
    })),
    /empty completion/,
  );
});

test("generateSvg returns a validated SVG from the (injected) model", async () => {
  const svg = await generateSvg(
    { imageModel: "m", llmEndpoint: "http://x", llmKey: "k" },
    { brief: "Diagram the API", anchor: "", feedback: "" },
    { chat: async () => "```svg\n" + DIAGRAM + "\n```" },
  );
  assert.ok(svg.startsWith("<svg"));
  assert.ok(svg.includes("<line"));
});

test("generateSvg fails closed when the model returns a text-only card (ISI-8298 AC3)", async () => {
  await assert.rejects(
    generateSvg(
      { imageModel: "m", llmEndpoint: "http://x" },
      { brief: "x", anchor: "", feedback: "" },
      { chat: async () => TEXTCARD },
    ),
    /no structural shapes/,
  );
});

test("generateSvg fails closed when the model refuses (no SVG)", async () => {
  await assert.rejects(
    generateSvg(
      { imageModel: "m", llmEndpoint: "http://x" },
      { brief: "x", anchor: "", feedback: "" },
      { chat: async () => "Sorry, I can't." },
    ),
    /no <svg>/,
  );
});
