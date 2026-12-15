import { test, expect, installApi, defaults, DEVREL, doc } from "./fixtures";

// B3 — content detail (W5): the document index and the reader with inline
// comments, peer-review threads, and the request-illustration flow (W4 API).
test.describe("B3 content", () => {
  test("empty library shows the empty state", async ({ page }) => {
    await installApi(page, defaults({ session: DEVREL })); // no content
    await page.goto("/content");
    await expect(page.getByRole("heading", { name: "Content", exact: true })).toBeVisible();
    await expect(page.getByText("No documents yet")).toBeVisible();
  });

  test("the library lists documents with status", async ({ page }) => {
    await installApi(page, defaults({ session: DEVREL, content: [doc()] }));
    await page.goto("/content");
    await expect(page.getByRole("heading", { name: "Kubernetes show notes" })).toBeVisible();
    await expect(page.getByText("Draft", { exact: true })).toBeVisible();
  });

  test("opening a document shows the reader, body, and review affordances", async ({ page }) => {
    const d = doc();
    await installApi(
      page,
      defaults({
        session: DEVREL,
        content: [d],
        contentDetail: { "doc-1": { doc: d, comments: [], reviews: [], illustrations: [] } },
      }),
    );
    await page.goto("/content");
    await page.getByRole("heading", { name: "Kubernetes show notes" }).click();
    await expect(page).toHaveURL(/\/content\/doc-1$/);
    await expect(page.getByRole("heading", { name: "Kubernetes show notes" })).toBeVisible();
    await expect(page.getByText("This is the draft body for review.")).toBeVisible();
    // Reader affordances: the status control and the three collaboration rails.
    // (Request-illustration lives in the text-selection toolbar, not a static button.)
    await expect(page.getByLabel("Document status")).toBeVisible();
    await expect(page.getByRole("tab", { name: /Comments/ })).toBeVisible();
    await expect(page.getByRole("tab", { name: /Review/ })).toBeVisible();
    await expect(page.getByRole("tab", { name: /Art/ })).toBeVisible();
  });

  // ISI-8128 regression: the floating comment/illustration toolbar must appear
  // for ANY reader selection, including ones that cross inline formatting, a
  // link, a line break, or an existing highlight. The old anchor resolver did
  // indexOf(selection.toString()) against raw bodyMd; the rendered DOM strips
  // markdown (**bold**→"bold", joins lines with a space) so such selections
  // never matched → indexOf -1 → no toolbar ("can't select a second time").
  // Selecting a whole paragraph's rendered contents and dispatching mouseup is
  // the smallest check that fails if offset resolution regresses.
  const BODY =
    "# Intro\n\nThis has **bold** text and a [link](https://example.com) here.\nSecond line follows.";

  // Reach the reader the way a reviewer does — navigate the list and click the
  // row — rather than a cold deep-link goto("/content/:id"), which does not
  // render the reader within the default timeout under `vite preview` (the
  // pattern every passing detail-page test above already uses).
  async function openReader(page: import("@playwright/test").Page) {
    await page.goto("/content");
    await page.getByRole("heading", { name: "Kubernetes show notes" }).click();
    await expect(page).toHaveURL(/\/content\/doc-1$/);
  }

  // Select the rendered contents of the paragraph containing `needle` and fire
  // a bubbling mouseup so React's onMouseUp resolves the live selection.
  async function selectParagraph(page: import("@playwright/test").Page, needle: string) {
    await page.evaluate((n) => {
      const p = [...document.querySelectorAll("p")].find((el) => el.textContent?.includes(n));
      if (!p) throw new Error(`no paragraph containing ${n}`);
      const range = document.createRange();
      range.selectNodeContents(p);
      const sel = window.getSelection()!;
      sel.removeAllRanges();
      sel.addRange(range);
      p.dispatchEvent(new MouseEvent("mouseup", { bubbles: true }));
    }, needle);
  }

  test("a selection crossing bold/link/line-break surfaces the toolbar", async ({ page }) => {
    const d = doc({ bodyMd: BODY });
    await installApi(
      page,
      defaults({
        session: DEVREL,
        content: [d],
        contentDetail: { "doc-1": { doc: d, comments: [], reviews: [], illustrations: [] } },
      }),
    );
    await openReader(page);
    await expect(page.getByText(/bold/)).toBeVisible();
    await selectParagraph(page, "This has");
    // Both toolbar actions must appear — the whole point of ISI-8128.
    await expect(page.getByRole("button", { name: "Comment" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Request illustration" })).toBeVisible();
  });

  test("a selection adjacent to an existing highlight still surfaces the toolbar", async ({ page }) => {
    const d = doc({ bodyMd: BODY });
    // Anchor a comment onto "bold" (raw offsets into bodyMd) so the reader renders
    // a <CommentMark> the new selection spans across. The comment must be a
    // complete Comment (author/createdAt/contentId) — CommentsRail renders an
    // author avatar initial, so a partial shape crashes the whole page.
    const start = BODY.indexOf("bold");
    const highlighted = [
      {
        id: "c1",
        contentId: "doc-1",
        author: "robin",
        body: "nit",
        anchor: { start, end: start + 4, quote: "bold" },
        resolved: false,
        createdAt: new Date(0).toISOString(),
      },
    ];
    await installApi(
      page,
      defaults({
        session: DEVREL,
        content: [d],
        contentDetail: { "doc-1": { doc: d, comments: highlighted, reviews: [], illustrations: [] } },
      }),
    );
    await openReader(page);
    // Readiness probe: a unique, un-highlighted line (/bold/ is now ambiguous —
    // it appears both in the reader CommentMark and the rail's quote).
    await expect(page.getByText("Second line follows.")).toBeVisible();
    await selectParagraph(page, "This has");
    await expect(page.getByRole("button", { name: "Comment" })).toBeVisible();
  });

  // ISI-8318 (supersedes the ISI-8205 variant): a review note only records a
  // verdict — it never dispatches — so the review-note composer must NOT offer
  // agents. That `@agent` surface looked like a request but silently dropped it
  // ("nothing happens"). The directory is still threaded through (people remain,
  // preserving the ISI-8205 plumbing guarantee); only agents are filtered, and
  // an inline hint points users to add a comment + Assign instead.
  test("typing @ in the review-note composer offers people but not agents", async ({ page }) => {
    const d = doc();
    await installApi(
      page,
      defaults({
        session: DEVREL,
        content: [d],
        contentDetail: { "doc-1": { doc: d, comments: [], reviews: [], illustrations: [] } },
        mentionDirectory: {
          agents: [
            { id: "graphic-designer", name: "Graphic Designer", role: "Agent", isAgent: true, produces: "media" },
            { id: "content-writer", name: "Content Writer", role: "Agent", isAgent: true, produces: "text" },
          ],
          people: [{ id: "priya", name: "Priya", role: "devrel", isAgent: false }],
        },
      }),
    );
    await openReader(page);
    await page.getByRole("tab", { name: /Review/ }).click();
    // The inline hint makes the review-vs-comments boundary explicit.
    await expect(page.getByText(/notify or dispatch an agent/)).toBeVisible();
    const note = page.getByPlaceholder("Leave a review note…");
    await note.click();
    await note.pressSequentially("@");
    // People are still offered (directory still threaded through, ISI-8205)…
    await expect(page.getByText("Priya")).toBeVisible();
    // …but no agent persona is — a review note can't dispatch one (ISI-8318).
    await expect(page.getByText("Content Writer")).toHaveCount(0);
    await expect(page.getByText("Graphic Designer")).toHaveCount(0);
  });

  // ISI-8205 regression: a failed directory load must be observable, not
  // silently swallowed — otherwise an empty popover looks identical whether the
  // fetch failed or the directory is genuinely empty. mentionDirectory:null →
  // the fixture 500s the endpoint; the page must surface the notice + a retry.
  test("a directory-load failure surfaces an observable notice", async ({ page }) => {
    const d = doc();
    await installApi(
      page,
      defaults({
        session: DEVREL,
        content: [d],
        contentDetail: { "doc-1": { doc: d, comments: [], reviews: [], illustrations: [] } },
        mentionDirectory: null,
      }),
    );
    await openReader(page);
    await expect(page.getByText(/@mention autocomplete is unavailable/)).toBeVisible();
    await expect(page.getByRole("button", { name: "Retry" })).toBeVisible();
  });
});
