import { test as base, expect, type Locator, type Page, type WebSocketRoute } from "@playwright/test";
import type { FeedItem } from "../../src/lib/feed";
import type { Item } from "../../src/lib/types";
import { AT, MACHINE, MAIN_ID, MAIN_SESSION, PNG_1X1 } from "./fixtures/mock-hub";

type TranscriptItem = Item & { ts: string };
type StreamSessionState = "working" | "idle" | "needs_you";

function buildConversationItems(turnsCount: number): TranscriptItem[] {
  const items: TranscriptItem[] = [];
  for (let i = 1; i <= turnsCount; i++) {
    const seqBase = (i - 1) * 4 + 1;
    const tId = `t${i}#0`;
    items.push({
      id: `u${i}#0`,
      seq: seqBase,
      role: "user",
      kind: "text",
      text: `Question ${i}: verify long conversation scroll anchor.`,
      ts: AT,
    });
    if (i % 5 === 0) {
      items.push({
        id: `fold-${i}`,
        seq: seqBase + 1,
        role: "assistant",
        kind: "fold",
        ts: AT,
        fold: { items: 1, tools: 1, thoughts: 0, through_seq: seqBase + 1, through_id: tId },
      });
    }
    items.push({
      id: `a${i}#0`,
      seq: seqBase + 2,
      role: "assistant",
      kind: "text",
      text:
        `Answer ${i}:\n\n` +
        Array(3)
          .fill("Detailed response block to ensure realistic multi-line transcript height and deferred segment behavior.")
          .join("\n\n"),
      ts: AT,
    });
  }
  return items;
}

interface HarnessController {
  page: Page;
  pushWs: (payload: Record<string, unknown>) => void;
  appendItems: (items: TranscriptItem[]) => void;
  setSessionState: (state: StreamSessionState) => void;
  setServerState: (next: {
    history?: string;
    newestPageItems?: TranscriptItem[];
    toSeq?: number;
    committedToSeq?: number;
    totalTurns?: number;
    hasMoreOnNewest?: boolean;
  }) => void;
  beforeSeqRequests: number[];
}

type OpenLongChatFn = (opts?: {
  path?: string;
  language?: "en" | "zh-Hans" | "ja";
  reducedMotion?: "reduce" | "no-preference";
  totalTurns?: number;
  initialTailTurns?: number;
  theme?: "light" | "dark";
  viewport?: { width: number; height: number };
  loadOlder?: (items: TranscriptItem[]) => Promise<TranscriptItem[]>;
  feed?: Promise<FeedItem[]>;
}) => Promise<HarnessController>;

const test = base.extend<{ openLongChat: OpenLongChatFn }>({
  openLongChat: async ({ page }, use) => {
    const pageErrors: string[] = [];
    const consoleErrors: string[] = [];
    page.on("pageerror", (err) => pageErrors.push(String(err)));
    page.on("console", (msg) => {
      if (msg.type() === "error") consoleErrors.push(msg.text());
    });

    const openLongChat: OpenLongChatFn = async (opts = {}) => {
      const {
        path = `/persona/${MAIN_ID}`,
        language = "en",
        reducedMotion = "no-preference",
        totalTurns = 65,
        initialTailTurns = 55,
        theme = "light",
        viewport = { width: 1440, height: 900 },
        loadOlder,
        feed,
      } = opts;

      await page.setViewportSize(viewport);
      await page.emulateMedia({ colorScheme: theme, reducedMotion });

      await page.addInitScript(
        ({ langArg, themeArg }) => {
          localStorage.setItem("persona.token", "mock");
          localStorage.setItem("persona.language", langArg);
          localStorage.setItem("persona.theme", themeArg);
        },
        { langArg: language, themeArg: theme },
      );

      const allItems = buildConversationItems(totalTurns);
      const splitTurn = Math.max(0, totalTurns - initialTailTurns);
      const firstTailTurnStartIdx = allItems.findIndex((it) => it.id === `u${splitTurn + 1}#0`);
      const tailItemsInitial = firstTailTurnStartIdx >= 0 ? allItems.slice(firstTailTurnStartIdx) : allItems;
      const olderItems = firstTailTurnStartIdx > 0 ? allItems.slice(0, firstTailTurnStartIdx) : [];

      let history = "agy:h1";
      let newestPageItems = [...tailItemsInitial];
      let toSeq = allItems.at(-1)?.seq ?? 0;
      let committedToSeq: number | undefined;
      let totalInputs = totalTurns;
      let hasMoreOnNewest = olderItems.length > 0;
      const beforeSeqRequests: number[] = [];
      let wsConn: WebSocketRoute | undefined;
      let session = MAIN_SESSION;

      const currentInputs = () =>
        Array.from({ length: totalInputs }, (_, idx) => ({
          id: `u${idx + 1}#0`,
          seq: idx * 4 + 1,
        }));

      await page.unrouteAll({ behavior: "ignoreErrors" });
      await page.route(/^https?:\/\/(?!127\.0\.0\.1|localhost|\[::1\])/, (route) => route.abort());
      await page.route("**/api/v1/**", async (route) => {
        const reqUrl = new URL(route.request().url());
        const apiPath = reqUrl.pathname.replace(/^.*\/api\/v1/, "");
        if (/\/file(?:\/|$)/.test(apiPath)) {
          return route.fulfill({ status: 200, contentType: "image/png", body: PNG_1X1 });
        }
        if (route.request().method() !== "GET") {
          return route.fulfill({ status: 200, contentType: "application/json", body: "{}" });
        }

        if (apiPath === `/sessions/${MACHINE.id}/${MAIN_ID}/items`) {
          if (reqUrl.searchParams.get("user_inputs") === "1") {
            return route.fulfill({
              status: 200,
              contentType: "application/json",
              body: JSON.stringify({
                total: totalInputs,
                history,
                inputs: currentInputs(),
              }),
            });
          }
          const beforeSeqRaw = reqUrl.searchParams.get("before_seq");
          if (beforeSeqRaw) {
            const beforeSeq = Number(beforeSeqRaw);
            beforeSeqRequests.push(beforeSeq);
            const batch = olderItems.filter((it) => it.seq < beforeSeq);
            return route.fulfill({
              status: 200,
              contentType: "application/json",
              body: JSON.stringify({
                items: loadOlder ? await loadOlder(batch) : batch,
                history,
                has_more: false,
              }),
            });
          }
          const afterSeqRaw = reqUrl.searchParams.get("after_seq");
          if (afterSeqRaw) {
            const afterSeq = Number(afterSeqRaw);
            const batch = newestPageItems.filter((it) => it.seq > afterSeq);
            return route.fulfill({
              status: 200,
              contentType: "application/json",
              body: JSON.stringify({
                items: batch,
                history,
                from_seq: afterSeq,
                to_seq: toSeq,
                ...(committedToSeq !== undefined ? { committed_to_seq: committedToSeq } : {}),
                more_after: false,
              }),
            });
          }
          return route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify({
              items: newestPageItems,
              history,
              from_seq: hasMoreOnNewest ? (newestPageItems[0]?.seq ?? 1) - 1 : 0,
              to_seq: toSeq,
              ...(committedToSeq !== undefined ? { committed_to_seq: committedToSeq } : {}),
              has_more: hasMoreOnNewest,
            }),
          });
        }

        let data: unknown = {};
        if (apiPath === "/machines") data = { machines: [MACHINE] };
        else if (apiPath === "/sessions") data = { sessions: [session], total: 1, has_more: false };
        else if (apiPath === "/interactions") data = { interactions: [] };
        else if (apiPath === "/assistant") {
          data = { machine_id: MACHINE.id, main: MAIN_ID, conversations: [session], tasks: [], memory: [] };
        } else if (apiPath.endsWith("/feed")) {
          data = { items: feed ? await feed : [], plans: {}, task_cards: [] };
        } else if (apiPath === "/todos" || apiPath === "/extensions" || apiPath === "/managers") {
          data = { todos: [], extensions: [], managers: [] };
        } else if (
          apiPath === `/sessions/${MACHINE.id}/${MAIN_ID}` ||
          apiPath === `/sessions/${MACHINE.id}/${MAIN_ID}/info`
        ) {
          data = apiPath.endsWith("/info") ? session : { session };
        }

        return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(data) });
      });

      await page.routeWebSocket("**/api/v1/ws**", (ws) => {
        wsConn = ws;
        ws.send(JSON.stringify({ type: "hello", server_version: "demo", hub_name: "Demo hub", features: [] }));
        ws.send(JSON.stringify({ type: "machines", machines: [MACHINE] }));
        ws.send(JSON.stringify({ type: "sessions", machine_id: MACHINE.id, sessions: [MAIN_SESSION] }));
        ws.onMessage((msg) => {
          const text = String(msg);
          if (text.includes("app_ping")) ws.send(JSON.stringify({ type: "pong" }));
        });
      });

      await page.goto(path);
      await page.locator("[data-chat-scroll] section[data-segment]").first().waitFor({ state: "attached" });
      await page.evaluate(() => document.fonts.ready);
      await expect.poll(() => Boolean(wsConn)).toBe(true);

      return {
        page,
        beforeSeqRequests,
        pushWs: (payload) => wsConn?.send(JSON.stringify(payload)),
        appendItems: (items) => {
          const fromSeq = toSeq;
          toSeq = items.at(-1)?.seq ?? toSeq;
          newestPageItems = [...newestPageItems, ...items];
          wsConn?.send(JSON.stringify({
            type: "items", machine_id: MACHINE.id, session_id: MAIN_ID, history,
            from_seq: fromSeq, to_seq: toSeq, items,
          }));
        },
        setSessionState: (state) => {
          session = { ...session, state, status: state, updated_at: new Date().toISOString() };
          wsConn?.send(JSON.stringify({ type: "session", session }));
        },
        setServerState: (next) => {
          if (next.history !== undefined) history = next.history;
          if (next.newestPageItems !== undefined) newestPageItems = next.newestPageItems;
          if (next.toSeq !== undefined) toSeq = next.toSeq;
          if ("committedToSeq" in next) committedToSeq = next.committedToSeq;
          if (next.totalTurns !== undefined) totalInputs = next.totalTurns;
          if (next.hasMoreOnNewest !== undefined) hasMoreOnNewest = next.hasMoreOnNewest;
        },
      };
    };

    await use(openLongChat);
    expect(pageErrors, "Unexpected pageerror during chat scroll test").toEqual([]);
    expect(consoleErrors, "Unexpected console.error during chat scroll test").toEqual([]);
  },
});

function holdResponse() {
  let release!: () => void;
  const ready = new Promise<void>((resolve) => { release = resolve; });
  return { ready, release };
}

const olderNotices: FeedItem[] = Array.from({ length: 42 }, (_, i) => ({
  id: `history-notice-${i}`,
  conversation: MAIN_ID,
  at: new Date(Date.parse(AT) - (42 - i) * 60_000).toISOString(),
  kind: "notice",
  body: { text: `Earlier activity ${i + 1}` },
}));

const recentNotice: FeedItem = {
  id: "recent-notice", conversation: MAIN_ID, at: AT, kind: "notice",
  body: { text: "Recent activity already loaded" },
};

function bottomGap(scroller: Locator) {
  return scroller.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop);
}

function messageOffset(scroller: Locator, id: string) {
  return scroller.locator(`[data-line="seg:${id}"] > section`).evaluate((el) =>
    el.getBoundingClientRect().top - el.closest("[data-chat-scroll]")!.getBoundingClientRect().top,
  );
}

function virtualCount(scroller: Locator) {
  return scroller.evaluate((el) => Number(el.querySelector<HTMLElement>("[data-virtual-transcript]")?.dataset.virtualCount ?? 0));
}

async function scrollToReadingPosition(scroller: Locator, top: number) {
  await scroller.evaluate((el, top) => {
    el.dispatchEvent(new WheelEvent("wheel", { deltaY: top - el.scrollTop, bubbles: true }));
    el.scrollTop = top;
    el.dispatchEvent(new Event("scroll"));
  }, top);
}

const STREAM_START = "Opening paragraph.";
const STREAM_END = "Closing paragraph.";
const READING_PARAGRAPH = "The paragraph I am reading.";
const RICH_REPLY = [
  STREAM_START,
  ...Array.from({ length: 30 }, (_, i) => i === 16 ? READING_PARAGRAPH :
    `Example ${i + 1} describes how to label, pack, and store supplies so the next person can find everything quickly.`),
  "1. Label each box.\n2. Keep a list of the contents.\n3. Store the boxes on a shelf.",
  "```javascript\nconst boxes = [1, 2, 3];\nboxes.forEach((box) => pack(box));\n```",
  STREAM_END,
].join("\n\n");
const FINAL_PARAGRAPH = "The last streamed paragraph.";
const FINAL_CHUNK = [
  "```mermaid\nflowchart TD\n  A[Gather supplies] --> B[Pack box]\n  B --> C[Label box]\n  C --> D[Store box]\n```",
  "See the picture at `/sample/storage-map.png`.",
  FINAL_PARAGRAPH,
].join("\n\n");

function pushDelta(ctrl: HarnessController, text: string) {
  ctrl.pushWs({ type: "delta", machine_id: MACHINE.id, session_id: MAIN_ID, text });
}

function answerItem(seq: number, text: string): TranscriptItem {
  return { id: "stream-result#0", seq, ts: AT, role: "assistant", kind: "text", text, model: "demo-model" };
}

async function openStreamingWork(ctrl: HarnessController) {
  const input: TranscriptItem = { id: "stream-input#0", seq: 33, ts: AT, role: "user", kind: "text", text: "Prepare a storage guide" };
  const tools: TranscriptItem[] = Array.from({ length: 9 }, (_, i) => ({
    id: `stream-tool-${i}#0`, seq: 34 + i, ts: AT, role: "assistant", kind: "tool_use",
    tool_use_id: `call-${i}`, tool_name: i === 0 ? "WebFetch" : i % 2 ? "Read" : "Edit",
    tool_input: i === 0 ? { url: "https://example.com/storage", prompt: "Summarize the guide." } : { file_path: `guide-${i}.txt` },
  }));
  const result: TranscriptItem = {
    id: "stream-tool-result#0", seq: 43, ts: AT, role: "user", kind: "tool_result", tool_use_id: "call-0", text: "Storage guide.",
  };
  ctrl.appendItems([input, ...tools, result]);
  ctrl.setSessionState("working");

  const turn = ctrl.page.locator('section[data-comment-turn="stream-input#0"]');
  const group = turn.locator('[data-work-group="live"]').first();
  const disclosure = group.locator('button[aria-expanded="false"]').first();
  await expect(disclosure).toBeVisible();
  await disclosure.click();
  await expect(group.locator('button[aria-expanded="true"]').first()).toBeVisible();
  pushDelta(ctrl, RICH_REPLY);
  const paragraph = turn.getByText(STREAM_END, { exact: true });
  await expect(paragraph).toBeVisible();
  // Confirm the streaming answer is using the live disclosure's slot before the portal has to move.
  await expect(group.getByText(STREAM_END, { exact: true })).toBeAttached();
  const scroller = ctrl.page.locator("[data-chat-scroll]");
  const jumpPill = ctrl.page.locator("[data-jump-pill]");
  await expect.poll(async () => (await bottomGap(scroller)) <= 2 || await jumpPill.isVisible()).toBe(true);
  if (await jumpPill.isVisible()) await jumpPill.click();
  await expect.poll(() => bottomGap(scroller)).toBeLessThanOrEqual(2);
  await expect(jumpPill).toHaveCount(0);
  return turn;
}

interface ReplyFrame {
  time: number;
  phase: string;
  top: number;
  range: number;
  gap: number;
  pill: boolean;
  answerCount: number;
  answerSpan: number | null;
  inSavedTurn: boolean;
  anchorOffset: number | null;
}

interface ReplyFrameProbe {
  frames: ReplyFrame[];
  phase: string;
  stop: () => void;
}

declare global {
  interface Window {
    replyFrameProbe: ReplyFrameProbe;
  }
}

async function recordReplyFrames(scroller: Locator) {
  await scroller.evaluate((el, markers) => {
    let request = 0;
    const probe: ReplyFrameProbe = {
      phase: "before completion",
      frames: [],
      stop: () => {
        cancelAnimationFrame(request);
        resize.disconnect();
      },
    };
    window.replyFrameProbe = probe;
    const sample = (time: number): ReplyFrame => {
      const paragraphs = Array.from(el.querySelectorAll("[data-answer] p"));
      const ends = paragraphs.filter((p) => p.textContent === markers.end && p.getClientRects().length);
      const answer = ends[0]?.closest("[data-answer]");
      const start = paragraphs.find((p) => p.textContent === markers.start && answer?.contains(p));
      const anchor = paragraphs.find((p) => p.textContent === markers.anchor && answer?.contains(p));
      const range = Math.max(0, el.scrollHeight - el.clientHeight);
      const top = el.scrollTop;
      return {
        time,
        phase: probe.phase,
        top,
        range,
        gap: Math.max(0, range - top),
        pill: Boolean(document.querySelector("[data-jump-pill]")),
        answerCount: ends.length,
        answerSpan: start ? ends[0].getBoundingClientRect().bottom - start.getBoundingClientRect().top : null,
        inSavedTurn: Boolean(answer?.closest("section[data-segment]")),
        anchorOffset: anchor ? anchor.getBoundingClientRect().top - el.getBoundingClientRect().top : null,
      };
    };
    // Measure each rAF, then refresh that sample after the app's resize compensation in the same rendering step.
    // This also keeps async DOM commits between frames out of the previous frame's observation.
    const resize = new ResizeObserver(() => {
      const last = probe.frames.at(-1);
      if (last) Object.assign(last, sample(last.time));
    });
    resize.observe(el);
    resize.observe(el.firstElementChild!);
    const frame = (time: number) => {
      probe.frames.push(sample(time));
      request = requestAnimationFrame(frame);
    };
    request = requestAnimationFrame(frame);
  }, { start: STREAM_START, end: STREAM_END, anchor: READING_PARAGRAPH });
}

async function nextReplyPhase(page: Page, phase: string, minFrames = 6, minMs = 0) {
  await page.waitForFunction(({ minFrames, minMs }) => {
    const { frames, phase } = window.replyFrameProbe;
    const currentFrames = frames.filter((frame) => frame.phase === phase);
    return currentFrames.length >= minFrames &&
      currentFrames.at(-1)!.time - currentFrames[0].time >= minMs;
  }, { minFrames, minMs });
  await page.evaluate((phase) => { window.replyFrameProbe.phase = phase; }, phase);
}

async function finishReplyFrames(page: Page) {
  await nextReplyPhase(page, "complete");
  const frames = await page.evaluate(() => {
    const probe = window.replyFrameProbe;
    probe.stop();
    return probe.frames;
  });
  await test.info().attach("scroll frames", { body: JSON.stringify(frames), contentType: "application/json" });
  return frames;
}

function expectReplyContinuity(frames: ReplyFrame[]) {
  const minimumSpan = frames[0].answerSpan! - 2;
  expect(minimumSpan, "The stream must span multiple screens before it ends").toBeGreaterThan(900);
  const interrupted = frames.filter((f) => f.answerCount !== 1 || f.answerSpan === null || f.answerSpan < minimumSpan);
  expect(interrupted.slice(0, 5), `Reply continuity failed in ${interrupted.length} frames`).toEqual([]);
}

function expectFollowedEveryFrame(frames: ReplyFrame[]) {
  const detached = frames.filter((f) => f.gap > 2 || f.pill);
  expect(detached.slice(0, 5), `Following failed in ${detached.length} frames`).toEqual([]);
  const maxUpwardJumpPx = Math.max(0, ...frames.slice(1).map((frame, index) => {
    const previous = frames[index]!;
    // Cancel the scroll-range change when the work summary folds. Scroll metrics round to whole CSS pixels.
    return Math.abs(frame.range - frame.top) <= 1 ? 0 : previous.top - frame.top + frame.range - previous.range;
  }));
  expect(maxUpwardJumpPx, "Uncompensated upward movement").toBe(0);
}

test.describe("main chat history scroll anchor", () => {
  for (const withNewMessage of [false, true]) {
    test(`keeps the latest reading position when an empty history page reveals activity (new message: ${withNewMessage})`, async ({
      page, openLongChat,
    }) => {
      const older = holdResponse();
      const ctrl = await openLongChat({
        totalTurns: 7, initialTailTurns: 5, feed: Promise.resolve([...olderNotices, recentNotice]),
        loadOlder: async () => { await older.ready; return []; },
      });
      const scroller = page.locator("[data-chat-scroll]");
      await expect(scroller.getByText("Recent activity already loaded")).toBeAttached();
      await expect.poll(() => bottomGap(scroller)).toBeLessThanOrEqual(1);
      await scrollToReadingPosition(scroller, 180);
      await expect(scroller.locator("[data-loading-earlier]")).toBeVisible();

      if (withNewMessage) {
        ctrl.pushWs({
          type: "items", machine_id: MACHINE.id, session_id: MAIN_ID,
          history: "agy:h1", from_seq: 27, to_seq: 28,
          items: [{ id: "live#0", seq: 28, role: "user", kind: "text", ts: AT, text: "New live message" }],
        });
        await expect(scroller.getByText("New live message", { exact: true })).toBeAttached();
        // The browser can update scrollTop before React gets the scroll event.
        await scroller.evaluate((el) => {
          el.addEventListener("scroll", (event) => event.stopImmediatePropagation(), { capture: true });
          el.scrollTop = 40;
        });
      } else {
        await scrollToReadingPosition(scroller, 40);
      }
      const offset = await messageOffset(scroller, "u3#0");
      await expect(scroller.getByText("Question 3:", { exact: false })).toBeInViewport();
      older.release();
      await expect.poll(() => virtualCount(scroller)).toBeGreaterThanOrEqual(olderNotices.length + 1 + 5);
      await expect(scroller.locator("[data-loading-earlier]")).toHaveCount(0);
      expect(ctrl.beforeSeqRequests).toContain(9);
      await expect.poll(async () => Math.abs(await messageOffset(scroller, "u3#0") - offset)).toBeLessThan(1);
    });
  }

  test("keeps the visible message when older activity arrives after a populated history page", async ({ page, openLongChat }) => {
    const older = holdResponse();
    const feed = holdResponse();
    await openLongChat({
      totalTurns: 7, initialTailTurns: 5, feed: feed.ready.then(() => olderNotices),
      loadOlder: async (items) => { await older.ready; return items; },
    });
    const scroller = page.locator("[data-chat-scroll]");
    await expect.poll(() => bottomGap(scroller)).toBeLessThanOrEqual(1);
    await scrollToReadingPosition(scroller, 40);
    await expect(scroller.locator("[data-loading-earlier]")).toBeVisible();
    const offsetBeforePage = await messageOffset(scroller, "u3#0");
    older.release();
    await expect(scroller.getByText("Question 1:", { exact: false })).toBeAttached();
    await expect.poll(async () => Math.abs(await messageOffset(scroller, "u3#0") - offsetBeforePage)).toBeLessThan(1);

    // A reader can move again before the separate activity response comes back.
    const top = await scroller.evaluate((el) => el.scrollTop);
    await scrollToReadingPosition(scroller, top + 50);
    const offset = await messageOffset(scroller, "u3#0");
    feed.release();
    await expect.poll(() => virtualCount(scroller)).toBeGreaterThanOrEqual(olderNotices.length + 7);
    await expect.poll(async () => Math.abs(await messageOffset(scroller, "u3#0") - offset)).toBeLessThan(1);
  });

  test("preserves the visible exchange when prepending into an existing virtual window", async ({ openLongChat }) => {
    const older = holdResponse();
    const { page } = await openLongChat({
      totalTurns: 65, initialTailTurns: 55,
      loadOlder: async (items) => { await older.ready; return items; },
    });
    const scroller = page.locator("[data-chat-scroll]");
    await expect.poll(() => virtualCount(scroller)).toBeGreaterThanOrEqual(55);
    await expect.poll(() => bottomGap(scroller)).toBeLessThanOrEqual(1);
    await scrollToReadingPosition(scroller, 100);
    await expect(scroller.locator("[data-loading-earlier]")).toBeVisible();
    await expect(scroller.getByText("Question 11:", { exact: false })).toBeInViewport();
    const offset = await messageOffset(scroller, "u11#0");
    older.release();
    await expect.poll(() => virtualCount(scroller)).toBeGreaterThanOrEqual(65);
    await expect.poll(async () => Math.abs(await messageOffset(scroller, "u11#0") - offset)).toBeLessThanOrEqual(2);
  });

  for (const scrolling of [false, true]) {
    test(`keeps the visible message when deferred history cards render (scrolling: ${scrolling})`, async ({ page, openLongChat }) => {
      const older = holdResponse();
      const cardModule = holdResponse();
      const calls: FeedItem[] = olderNotices.slice(0, 24).map(({ id, at, conversation }) => ({
        id, at, conversation, kind: "urgent_call",
        body: { id, title: `Earlier call ${id}`, state: "ended" },
      }));
      await openLongChat({
        totalTurns: 7, initialTailTurns: 5, feed: Promise.resolve([...calls, recentNotice]),
        loadOlder: async () => { await older.ready; return []; },
      });
      const cardChunk = /\/assets\/UrgentCallLine-[^/]+\.js$/;
      await page.route(cardChunk, async (route) => {
        await cardModule.ready;
        await route.continue();
      });
      const scroller = page.locator("[data-chat-scroll]");
      await expect(scroller.getByText("Recent activity already loaded")).toBeAttached();
      await expect.poll(() => bottomGap(scroller)).toBeLessThanOrEqual(1);
      await scrollToReadingPosition(scroller, 40);
      await expect(scroller.locator("[data-loading-earlier]")).toBeVisible();
      const offset = await messageOffset(scroller, "u3#0");
      const transcriptCount = () => virtualCount(scroller);
      const beforeCards = await transcriptCount();
      const requested = page.waitForRequest((request) => cardChunk.test(request.url()));
      if (scrolling) {
        await scroller.evaluate((el) => {
          const content = el.querySelector("[data-chat-content]")!;
          const count = () => Number(el.querySelector<HTMLElement>("[data-virtual-transcript]")?.dataset.virtualCount ?? 0);
          const start = count();
          const observer = new MutationObserver(() => {
            if (count() <= start) return;
            observer.disconnect();
            // Deliver the scroll event right after the older cards join the transcript, before resize observers settle it.
            el.scrollTop += 10;
            el.dispatchEvent(new Event("scroll"));
          });
          observer.observe(content, { childList: true, subtree: true, attributes: true, attributeFilter: ["data-virtual-count"] });
        });
      }
      older.release();
      await requested;
      const cards = scroller.getByRole("button", { name: /Earlier call/ });
      await expect(cards).toHaveCount(0);
      cardModule.release();
      // The older cards join the virtual transcript above the visible exchange; the reading anchor keeps that exchange
      // at the same offset while the rows around it mount, measure and conform.
      await expect.poll(transcriptCount).toBeGreaterThan(beforeCards);
      await expect.poll(async () => Math.abs(await messageOffset(scroller, "u3#0") - offset + (scrolling ? 10 : 0))).toBeLessThan(1);
      // Only the cards near the viewport are mounted; scrolling up mounts the older ones too, never all 24 at once.
      await scrollToReadingPosition(scroller, 0);
      await expect.poll(async () => cards.count()).toBeGreaterThan(0);
      expect(await cards.count()).toBeLessThan(calls.length);
    });
  }

  test("keeps a paragraph in place when its partially visible reply grows above it", async ({ page, openLongChat }) => {
    await openLongChat({ totalTurns: 5, initialTailTurns: 5 });
    const scroller = page.locator("[data-chat-scroll]");
    await expect.poll(() => bottomGap(scroller)).toBeLessThanOrEqual(1);
    await scrollToReadingPosition(scroller, 180);
    const turn = scroller.locator('[data-line="seg:u1#0"] > section');
    const paragraph = turn.getByText(/^Detailed response block/).last();
    await expect(paragraph).toBeInViewport();
    const offset = () => paragraph.evaluate((el) =>
      el.getBoundingClientRect().top - el.closest("[data-chat-scroll]")!.getBoundingClientRect().top,
    );
    const before = await offset();
    await turn.evaluate((section) => {
      // Model a delayed attachment adding height above the visible paragraph within the existing exchange.
      const attachment = document.createElement("div");
      attachment.style.flex = "0 0 160px";
      section.prepend(attachment);
    });
    await expect.poll(async () => Math.abs(await offset() - before)).toBeLessThan(1);
  });

  test("anchors a newly rendered paragraph before the first compensated scroll event", async ({ page, openLongChat }) => {
    const markdown = holdResponse();
    await page.context().route(/\/assets\/Markdown-[^/]+\.js$/, async (route) => {
      await markdown.ready;
      await route.continue();
    });
    await openLongChat({ totalTurns: 5, initialTailTurns: 5 });
    const scroller = page.locator("[data-chat-scroll]");
    await expect.poll(() => bottomGap(scroller)).toBeLessThanOrEqual(1);
    await scrollToReadingPosition(scroller, 180);
    const turn = scroller.locator('[data-line="seg:u1#0"] > section');
    await turn.evaluate((section) => {
      const view = section.closest<HTMLElement>("[data-chat-scroll]")!;
      // The chat's resize observer compensates for the plain-to-rich transition.
      // Model an attachment arriving before the browser delivers that scroll event.
      const observer = new ResizeObserver(() => {
        const paragraph = section.querySelector("[data-answer] p:last-of-type");
        if (!paragraph) return;
        observer.disconnect();
        const attachment = document.createElement("div");
        attachment.dataset.beforeAttachment = String(paragraph.getBoundingClientRect().top);
        attachment.style.flex = "0 0 160px";
        section.prepend(attachment);
        view.dispatchEvent(new Event("scroll"));
      });
      observer.observe(section);
    });
    markdown.release();
    const attachment = turn.locator("[data-before-attachment]");
    await expect(attachment).toBeAttached();
    await expect.poll(() => attachment.evaluate((el) => Math.abs(
      el.parentElement!.querySelector("[data-answer] p:last-of-type")!.getBoundingClientRect().top
      - Number(el.getAttribute("data-before-attachment")),
    ))).toBeLessThan(1);
  });

  test("fills a short first page while keeping the latest messages in view", async ({ page, openLongChat }) => {
    const older = holdResponse();
    const ctrl = await openLongChat({
      totalTurns: 3, initialTailTurns: 1,
      loadOlder: async (items) => { await older.ready; return items; },
    });
    const scroller = page.locator("[data-chat-scroll]");
    await expect(scroller.locator("[data-loading-earlier]")).toBeVisible();
    expect(await scroller.evaluate((el) => el.scrollHeight - el.clientHeight)).toBe(0);
    older.release();
    await expect(scroller.getByText("Question 1:", { exact: false })).toBeAttached();
    await expect.poll(() => bottomGap(scroller)).toBeLessThanOrEqual(1);
    await expect(scroller.getByText("Answer 3:", { exact: false })).toBeInViewport();
    expect(ctrl.beforeSeqRequests).toEqual([9]);
  });
});

test.describe("chat-scroll-stability real Chromium regression suite", () => {
  test("follows every frame through the final rich chunk, work collapse, and saved reply hydration", async ({ openLongChat }) => {
    const ctrl = await openLongChat({ totalTurns: 8, reducedMotion: "no-preference" });
    const { page } = ctrl;
    const scroller = page.locator("[data-chat-scroll]");
    const mermaidModule = holdResponse();
    let mermaidRequested = false;
    await page.route(/\/Mermaid-[^/]+\.js$/, async (route) => {
      mermaidRequested = true;
      await mermaidModule.ready;
      await route.continue();
    });
    const fileStat = holdResponse();
    await page.route("**/stat?**", async (route) => {
      await fileStat.ready;
      await route.fulfill({ json: { stats: [{ path: "/sample/storage-map.png", kind: "file", size: PNG_1X1.length }] } });
    });
    const turn = await openStreamingWork(ctrl);
    await recordReplyFrames(scroller);
    try {
      const text = `${RICH_REPLY}\n\n${FINAL_CHUNK}`;
      await nextReplyPhase(page, "final chunk");
      pushDelta(ctrl, text);
      await expect(turn.getByText(FINAL_PARAGRAPH, { exact: true })).toBeVisible();
      await expect.poll(() => mermaidRequested).toBe(true);

      await nextReplyPhase(page, "empty delta and idle");
      pushDelta(ctrl, "");
      ctrl.setSessionState("idle");
      await expect(turn.locator('[data-work-group="live"]')).toHaveCount(0);
      await expect(turn.locator('[data-work-group="done"] button[aria-expanded="false"]').first()).toBeAttached();
      const paragraph = turn.getByText(READING_PARAGRAPH, { exact: true });
      const beforeSave = await paragraph.elementHandle();
      await nextReplyPhase(page, "saved reply");
      ctrl.appendItems([answerItem(44, text)]);
      await expect(turn.locator('[data-answer][data-items="stream-result#0"]')).toBeVisible();
      await expect(turn.locator("[data-reply-bar]:not([data-reply-bar=loading])")).toBeAttached();
      await expect(turn.locator("[data-reply-model]")).toBeAttached();
      await expect(turn.locator("[data-turn-sources]")).toBeAttached();

      await nextReplyPhase(page, "diagram and attachment hydration");
      mermaidModule.release();
      fileStat.release();
      await expect(turn.locator("[data-mermaid-diagram] svg")).toBeVisible();
      await expect(turn.locator("pre .hljs-keyword").first()).toBeAttached();
      await expect(turn.locator("[data-reply-files] img")).toBeVisible();
      await expect(turn.locator("[data-work-detail]")).toHaveCount(0);
      const frames = await finishReplyFrames(page);
      expectReplyContinuity(frames);
      expectFollowedEveryFrame(frames);
      expect(await paragraph.evaluate((element, previous) => element === previous, beforeSave),
        "A paragraph in a later streaming chunk should survive final Markdown rendering").toBe(true);
    } finally {
      mermaidModule.release();
      fileStat.release();
    }
  });

  test("holds the pending reply through Needs you, an empty delta, and a late prompt echo", async ({ openLongChat }) => {
    const ctrl = await openLongChat({ totalTurns: 8, theme: "dark", reducedMotion: "reduce" });
    const { page } = ctrl;
    const scroller = page.locator("[data-chat-scroll]");
    await page.route("**/messages", (route) => route.fulfill({ json: { ok: true } }));
    const input = "Prepare a guide for the next shift";
    const composer = page.locator("main textarea").last();
    await composer.fill(input);
    const sent = page.waitForRequest((request) => request.method() === "POST" && new URL(request.url()).pathname.endsWith("/messages"));
    await composer.press("Enter");
    const { client_msg_id } = (await sent).postDataJSON() as { client_msg_id: string };
    expect(client_msg_id).toBeTruthy();
    ctrl.setSessionState("working");
    pushDelta(ctrl, RICH_REPLY);
    const reply = scroller.getByText(STREAM_END, { exact: true });
    await expect(reply).toBeVisible();
    // The user message has not echoed, so the live answer is outside every persisted turn.
    expect(await reply.evaluate((p) => p.closest("section[data-segment]") === null)).toBe(true);
    await expect.poll(() => bottomGap(scroller)).toBeLessThanOrEqual(2);
    await recordReplyFrames(scroller);

    await nextReplyPhase(page, "needs you");
    ctrl.setSessionState("needs_you");
    await nextReplyPhase(page, "empty delta");
    pushDelta(ctrl, "");
    await nextReplyPhase(page, "prompt echo");
    ctrl.appendItems([{ id: "stream-input#0", seq: 33, ts: AT, role: "user", kind: "text", text: input, client_msg_id }]);
    const turn = scroller.locator('section[data-comment-turn="stream-input#0"]');
    await expect(turn.getByText(input, { exact: true })).toBeAttached();
    await nextReplyPhase(page, "saved reply");
    ctrl.appendItems([answerItem(34, RICH_REPLY)]);
    await expect(turn.locator('[data-answer][data-items="stream-result#0"]')).toBeVisible();
    await expect(turn.getByText(STREAM_END, { exact: true })).toBeVisible();
    const frames = await finishReplyFrames(page);
    expectReplyContinuity(frames);
    expectFollowedEveryFrame(frames);
    expect(frames.some((frame) => frame.phase === "prompt echo" && frame.inSavedTurn)).toBe(true);
  });

  for (const motion of ["no-preference", "reduce"] as const) {
    test(`keeps a paragraph inside a tall live reply in place while work above it collapses (reducedMotion=${motion})`, async ({
      openLongChat,
    }) => {
      const ctrl = await openLongChat({ totalTurns: 8, reducedMotion: motion });
      const { page } = ctrl;
      const scroller = page.locator("[data-chat-scroll]");
      const turn = await openStreamingWork(ctrl);
      const paragraph = turn.getByText(READING_PARAGRAPH, { exact: true });
      const readingTop = await paragraph.evaluate((el) => {
        const viewport = el.closest("[data-chat-scroll]")!;
        return viewport.scrollTop + el.getBoundingClientRect().top - viewport.getBoundingClientRect().top - 4;
      });
      await scrollToReadingPosition(scroller, readingTop);
      await expect(page.locator("[data-jump-pill]")).toBeVisible();
      await expect(paragraph).toBeInViewport();
      expect(await turn.evaluate((el) => el.getBoundingClientRect().top - el.closest("[data-chat-scroll]")!.getBoundingClientRect().top)).toBeLessThan(-200);

      await recordReplyFrames(scroller);
      await nextReplyPhase(page, "idle before saved reply");
      ctrl.setSessionState("idle");
      // No empty delta here. The idle-preview recovery threshold must also retain the reply.
      await nextReplyPhase(page, "saved reply", 6, 2200);
      ctrl.appendItems([answerItem(44, RICH_REPLY)]);
      await expect(turn.locator('[data-answer][data-items="stream-result#0"]')).toBeVisible();
      await expect(turn.locator('[data-work-group="done"] button[aria-expanded="false"]').first()).toBeAttached();
      await expect(turn.locator("[data-work-detail]")).toHaveCount(0);
      const frames = await finishReplyFrames(page);
      const targetOffset = frames[0].anchorOffset!;
      expect(Math.abs(targetOffset - 4)).toBeLessThanOrEqual(2);
      const moved = frames.filter((f) => f.anchorOffset === null || Math.abs(f.anchorOffset - targetOffset) > 2 || !f.pill);
      expect(moved.slice(0, 5), `Reading anchor moved in ${moved.length} frames`).toEqual([]);
      expectReplyContinuity(frames);
    });

    test(`stays pinned on idle stream bursts, margin clicks, and blur; jumps to bottom monotonically under active streaming (reducedMotion=${motion})`, async ({
      openLongChat,
    }) => {
      const ctrl = await openLongChat({ reducedMotion: motion });
      const { page } = ctrl;
      const scroller = page.locator("[data-chat-scroll]");

      // Verify the bidirectional virtual window is active (> 40 exchanges, fewer mounted).
      await page.waitForFunction(() => Number(document.querySelector<HTMLElement>("[data-chat-scroll] [data-virtual-transcript]")?.dataset.virtualCount ?? 0) >= 45);
      const windowed = await scroller.evaluate((el) => {
        const list = el.querySelector<HTMLElement>("[data-virtual-transcript]")!;
        return Number(list.dataset.virtualMounted) < Number(list.dataset.virtualCount);
      });
      expect(windowed).toBe(true);

      // 1. Click wide empty dark centering margin (outside NavRail gutter & content column) + blur + rapid streaming bursts.
      const box = await scroller.boundingBox();
      expect(box).not.toBeNull();
      await page.mouse.click(box!.x + 80, box!.y + 200);
      await page.evaluate(() => window.dispatchEvent(new Event("blur")));

      const liveUserSeq = 261;
      ctrl.pushWs({
        type: "items",
        machine_id: MACHINE.id,
        session_id: MAIN_ID,
        history: "agy:h1",
        from_seq: 260,
        to_seq: liveUserSeq,
        items: [{ id: "u66#0", seq: liveUserSeq, role: "user", kind: "text", text: "Active turn", ts: AT }],
      });
      for (let k = 1; k <= 5; k++) {
        ctrl.pushWs({
          type: "delta",
          machine_id: MACHINE.id,
          session_id: MAIN_ID,
          text: `Streaming paragraph ${k}\n` + "word ".repeat(k * 8),
        });
        await page.waitForTimeout(40);
      }

      await expect(page.locator("[data-jump-pill]")).toHaveCount(0);
      const bottomGap = await scroller.evaluate((el) => Math.abs(el.scrollHeight - el.scrollTop - el.clientHeight));
      expect(bottomGap).toBeLessThanOrEqual(4);

      // 2. Scroll to top (< 250px) so earlier turns load, then verify jump pill is visible near top.
      await scroller.hover();
      await scroller.evaluate((el) => {
        el.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
        el.scrollTop = 120;
      });
      await expect.poll(() => virtualCount(scroller)).toBeGreaterThanOrEqual(65);
      ctrl.beforeSeqRequests.length = 0;

      await scroller.evaluate((el) => {
        el.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
        el.scrollTop = 90;
      });
      await expect(scroller.getByText("Question 1:", { exact: false }).first()).toBeVisible();
      // Let older turns near the top finish mounting/measuring before probing the jump itself.
      await page.waitForTimeout(250);
      ctrl.beforeSeqRequests.length = 0;
      const pill = page.locator("[data-jump-pill]");
      await expect(pill).toBeVisible();

      // Install per-frame rAF probe BEFORE clicking Jump Pill, while streaming chunks every 45ms.
      await scroller.evaluate((el) => {
        const w = window as unknown as {
          __jumpProbe?: { tops: number[]; reversals: number; done: boolean };
        };
        const state = { tops: [el.scrollTop], reversals: 0, done: false };
        w.__jumpProbe = state;
        let idle = 0;
        const tick = () => {
          const cur = el.scrollTop;
          const prev = state.tops[state.tops.length - 1]!;
          if (cur < prev - 2) state.reversals++;
          state.tops.push(cur);
          const gap = Math.abs(el.scrollHeight - cur - el.clientHeight);
          if (gap <= 3 && !document.querySelector("[data-jump-pill]")) idle++;
          else idle = 0;
          if (idle >= 5 || state.tops.length >= 300) {
            state.done = true;
            return;
          }
          requestAnimationFrame(tick);
        };
        requestAnimationFrame(tick);
      });

      const streamTimer = setInterval(() => {
        ctrl.pushWs({
          type: "delta",
          machine_id: MACHINE.id,
          session_id: MAIN_ID,
          text: `Live update at ${Date.now()}\n` + "token ".repeat(24),
        });
      }, 45);
      try {
        await pill.click();
        await page.waitForFunction(
          () => (window as unknown as { __jumpProbe?: { done: boolean } }).__jumpProbe?.done === true,
          { timeout: 10_000 },
        );
      } finally {
        clearInterval(streamTimer);
      }

      const probe = await page.evaluate(
        () => (window as unknown as { __jumpProbe: { tops: number[]; reversals: number } }).__jumpProbe,
      );
      expect(probe.reversals, `Expected monotonic jump without backward oscillation; tops=${probe.tops.slice(0, 15)}`).toBe(0);
      expect(ctrl.beforeSeqRequests, "Jumping to end from top must not fire loadEarlier requests").toEqual([]);
      await expect(pill).toHaveCount(0);
      const finalGap = await scroller.evaluate((el) => Math.abs(el.scrollHeight - el.scrollTop - el.clientHeight));
      expect(finalGap).toBeLessThanOrEqual(4);
    });
  }

  test("preserves loaded older turns, reading viewport anchor, and NavRail on projected tail graduation", async ({
    openLongChat,
  }) => {
    const allItems = buildConversationItems(65);
    const ctrl = await openLongChat({ reducedMotion: "no-preference", totalTurns: 65, initialTailTurns: 55 });
    const { page } = ctrl;
    const scroller = page.locator("[data-chat-scroll]");
    const rail = page.locator("[data-nav-rail]");
    await expect(rail).toBeVisible();
    const initialTicks = await rail.locator("button[data-tick]").count();
    expect(initialTicks).toBeGreaterThanOrEqual(10);

    // The rail is also present on the lazy preview. Start the paging gesture on the
    // settled virtual list so that the requested position refers to all 55 turns.
    await expect.poll(() => virtualCount(scroller)).toBeGreaterThanOrEqual(55);
    await expect.poll(() => bottomGap(scroller)).toBeLessThanOrEqual(1);
    await scrollToReadingPosition(scroller, 100);
    await expect.poll(() => virtualCount(scroller)).toBeGreaterThanOrEqual(65);

    await scrollToReadingPosition(scroller, 0);
    await expect(scroller.getByText("Question 1:", { exact: false }).first()).toBeVisible();

    // A windowed transcript mounts Question 15 only once the view is near it: step down until it is in the window.
    for (let y = 0; y < 12_000; y += 400) {
      const found = await page.evaluate((top) => {
        const sc = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
        sc.scrollTop = top;
        sc.dispatchEvent(new Event("scroll"));
        return [...document.querySelectorAll<HTMLElement>("[data-user-bubble]")].some((el) => el.textContent?.includes("Question 15:"));
      }, y);
      if (found) break;
      await page.evaluate(() => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
    }
    await scroller.evaluate(() => {
      const target = [...document.querySelectorAll<HTMLElement>("[data-user-bubble]")].find((el) =>
        el.textContent?.includes("Question 15:"),
      );
      target?.scrollIntoView({ block: "start" });
      const sc = document.querySelector<HTMLElement>("[data-chat-scroll]");
      sc?.dispatchEvent(new Event("scroll"));
    });
    await page.waitForTimeout(250);

    const anchorBefore = await page.evaluate(() => {
      const sc = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
      const el = [...document.querySelectorAll<HTMLElement>("[data-user-bubble]")].find((x) =>
        x.textContent?.includes("Question 15:"),
      )!;
      return el.getBoundingClientRect().top - sc.getBoundingClientRect().top;
    });

    // Live turn 66 streams synthetic seqs 261..265 under agy:h1.
    const prevCommitted = allItems.at(-1)!.seq;
    ctrl.pushWs({
      type: "items",
      machine_id: MACHINE.id,
      session_id: MAIN_ID,
      history: "agy:h1",
      from_seq: prevCommitted,
      to_seq: 265,
      items: [
        { id: "u66#0", seq: 261, role: "user", kind: "text", text: "Background turn", ts: AT },
        { id: "syn#1", seq: 263, role: "assistant", kind: "text", text: "Synthetic thinking", ts: AT },
        { id: "a66#0", seq: 265, role: "assistant", kind: "text", text: "Synthetic answer", ts: AT },
      ],
    });
    await page.waitForTimeout(150);

    // Export graduates turn 66 -> agy:h2 with only newest 2 turns in HTTP response and shrunk tail seq (265 -> 263).
    const graduatedTail: TranscriptItem[] = [
      ...allItems.slice(-3),
      { id: "u66#0", seq: 261, role: "user", kind: "text", text: "Background turn", ts: AT },
      { id: "a66#0", seq: 263, role: "assistant", kind: "text", text: "Exported final background answer", ts: AT },
    ];
    const ticksBefore = await page.evaluate(() => document.querySelectorAll("[data-nav-rail] button[data-tick]").length);
    ctrl.setServerState({
      history: "agy:h2",
      newestPageItems: graduatedTail,
      toSeq: 263,
      committedToSeq: undefined,
      totalTurns: 66,
      hasMoreOnNewest: true,
    });
    ctrl.pushWs({
      type: "items",
      machine_id: MACHINE.id,
      session_id: MAIN_ID,
      history: "agy:h2",
      from_seq: 0,
      to_seq: 263,
      items: [],
    });

    // The exported tail answer sits outside the mounted window while the reader stays on Question 15: the rail's new
    // tick is the virtualizer-visible sign that the graduated history has been applied.
    await expect.poll(async () => page.evaluate(() => document.querySelectorAll("[data-nav-rail] button[data-tick]").length)).toBeGreaterThan(ticksBefore);
    await page.waitForTimeout(150);

    const afterState = await page.evaluate(() => {
      const sc = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
      const list = sc.querySelector<HTMLElement>("[data-virtual-transcript]");
      const virtualCount = Number(list?.dataset.virtualCount ?? 0);
      const q15 = [...document.querySelectorAll<HTMLElement>("[data-user-bubble]")].find((x) =>
        x.textContent?.includes("Question 15:"),
      );
      const anchorTop = q15 ? q15.getBoundingClientRect().top - sc.getBoundingClientRect().top : NaN;
      const railTicks = document.querySelectorAll("[data-nav-rail] button[data-tick]").length;
      return { virtualCount, anchorTop, railTicks };
    });

    // Earlier turns stay loaded (the virtualizer knows them all) while only the window around Question 15 is mounted.
    expect(afterState.virtualCount).toBeGreaterThanOrEqual(60);
    expect(Math.abs(afterState.anchorTop - anchorBefore)).toBeLessThanOrEqual(2);
    expect(afterState.railTicks).toBeGreaterThanOrEqual(initialTicks);
    // Visit both ends to check the actual projected content after the anchor assertion.
    await scroller.evaluate((el) => { el.scrollTop = 0; });
    await expect(scroller.getByText("Question 1:", { exact: false }).first()).toBeVisible();
    await scroller.evaluate((el) => { el.scrollTop = el.scrollHeight; });
    await expect(scroller.getByText("Exported final background answer").first()).toBeVisible();
  });

  test("consumes one-shot ?at= deep link so reloading after returning to bottom stays at latest messages", async ({
    openLongChat,
  }) => {
    const ctrl = await openLongChat({
      path: `/persona/${MAIN_ID}?at=${encodeURIComponent("u46#0")}`,
      reducedMotion: "reduce",
      totalTurns: 65,
      initialTailTurns: 20,
    });
    const { page } = ctrl;

    // Wait for landing and verify `?at=` was cleaned from address bar.
    await page.waitForFunction(() => !new URL(window.location.href).searchParams.has("at"));
    expect(new URL(page.url()).searchParams.has("at")).toBe(false);

    const pill = page.locator("[data-jump-pill]");
    await expect(pill).toBeVisible();
    await pill.click();
    await expect(pill).toHaveCount(0);

    await page.reload();
    await page.locator("[data-chat-scroll] section[data-segment]").first().waitFor({ state: "attached" });
    await page.waitForTimeout(150);

    expect(new URL(page.url()).searchParams.has("at")).toBe(false);
    await expect(pill).toHaveCount(0);
    const gap = await page.locator("[data-chat-scroll]").evaluate((el) =>
      Math.abs(el.scrollHeight - el.scrollTop - el.clientHeight),
    );
    expect(gap).toBeLessThanOrEqual(4);
  });

  for (const lang of ["en", "zh-Hans", "ja"] as const) {
    test(`renders localized jump pill and returns cleanly to bottom (${lang})`, async ({ openLongChat }) => {
      const { page } = await openLongChat({
        language: lang,
        reducedMotion: "no-preference",
        totalTurns: 20,
        initialTailTurns: 20,
      });
      const scroller = page.locator("[data-chat-scroll]");
      await expect.poll(() => bottomGap(scroller)).toBeLessThanOrEqual(1);
      await scroller.evaluate((el) => {
        el.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
        el.scrollTop = 200;
      });
      const pill = page.locator("[data-jump-pill]");
      await expect(pill).toBeVisible();
      await pill.click();
      await expect(pill).toHaveCount(0);
      await expect
        .poll(() => scroller.evaluate((el) => Math.abs(el.scrollHeight - el.scrollTop - el.clientHeight)), { timeout: 5_000 })
        .toBeLessThanOrEqual(4);
    });
  }
});
