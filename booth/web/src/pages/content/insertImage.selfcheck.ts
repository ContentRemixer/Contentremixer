// Runnable self-check for insert-into-draft (ISI-8210, UX spec §2.3).
// No test framework in this SPA, so this is a standalone assert script:
//   npx tsx src/pages/content/insertImage.selfcheck.ts
// It fails loudly (throws) if the image-block insertion regresses.

import { imageToken, insertImageIntoBody, videoToken, insertVideoIntoBody } from "./insertImage";

function eq(got: string, want: string, label: string) {
  if (got !== want) {
    throw new Error(`${label}\n  got:  ${JSON.stringify(got)}\n  want: ${JSON.stringify(want)}`);
  }
}

const URL = "/v1/attachments/abc";

// Token sanitising: a ] or newline in the alt must not break the single-line token.
eq(imageToken("a ] b\nc", URL), `![a  b c](${URL})`, "alt sanitised (strip ], collapse newline)");
eq(imageToken("  hero diagram  ", URL), `![hero diagram](${URL})`, "alt trimmed");

// End-of-draft: appended as its own block after one blank line.
eq(
  insertImageIntoBody("# Title\n\nFirst para.", "alt", URL, null),
  `# Title\n\nFirst para.\n\n![alt](${URL})\n`,
  "end: own block, trailing newline",
);

// Anchor mid-body: lands after the line containing the offset, blank line each side.
const body = "Line one.\nLine two illustrates it.\nLine three.";
const anchorEnd = body.indexOf("illustrates"); // inside line two
eq(
  insertImageIntoBody(body, "alt", URL, anchorEnd),
  `Line one.\nLine two illustrates it.\n\n![alt](${URL})\n\nLine three.`,
  "anchor: after containing line, blank line both sides",
);

// Anchor on the final line: tail case, no trailing double-blank.
eq(
  insertImageIntoBody("Only line.", "alt", URL, 3),
  `Only line.\n\n![alt](${URL})\n`,
  "anchor on last line → tail",
);

// Idempotent-ish seam: a trailing run of newlines collapses to exactly one blank line.
eq(
  insertImageIntoBody("Para.\n\n\n", "alt", URL, null),
  `Para.\n\n![alt](${URL})\n`,
  "no 3+ newline runs at the seam",
);

// Empty draft: token is the whole body.
eq(insertImageIntoBody("", "alt", URL, null), `![alt](${URL})\n`, "empty draft");

// --- video token (ISI-8366, WS-7) ------------------------------------------
// Raw <video> HTML block; alt/url sanitised so a stray " can't break the tag.
eq(
  videoToken('demo "reel"\nnow', URL),
  `<video controls src="${URL}" aria-label="demo reel now"></video>`,
  "video alt sanitised (strip \", collapse newline)",
);
// Inserted as its own block, same seam logic as images.
eq(
  insertVideoIntoBody("# Title\n\nFirst para.", "clip", URL, null),
  `# Title\n\nFirst para.\n\n<video controls src="${URL}" aria-label="clip"></video>\n`,
  "video: own block, trailing newline",
);

console.log("insertImage.selfcheck: OK");
