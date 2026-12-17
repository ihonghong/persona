import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { test as base, expect, type Page, type WebSocketRoute } from "@playwright/test";
import type { Item } from "../../src/lib/types";
import { AT, MACHINE, MAIN_ID, MAIN_SESSION } from "./fixtures/mock-hub";

type TranscriptItem = Item & { ts: string };

/** Optional directory for the light / dark review screenshots outside the checkout. */
const SHOTS = process.env.PERSONA_VIRTUAL_SHOTS_DIR;

async function shot(page: Page, name: string) {
  if (!SHOTS) return;
  await expect(page.locator('[data-chat-scroll] a[href="https://example.com/60"]')).toBeVisible();
  mkdirSync(SHOTS, { recursive: true });
  await page.screenshot({ path: join(SHOTS, name) });
  const scale = await page.addStyleTag({ content: ":root { --chat-body: 2rem !important; --chat-secondary: 1.875rem !important; }" });
  await page.screenshot({ path: join(SHOTS, name.replace(".png", "-large.png")) });
  await scale.evaluate((style) => style.remove());
}

function longReply(): string {
  // 48 top-level paragraphs, over 64 KiB: past Markdown's 64 KiB long-reply block-virtualization threshold.
  const base = "lorem ipsum dolor sit amet consectetur adipiscing elit sed do eiusmod tempor incididunt ut labore. ".repeat(14);
  return Array.from({ length: 48 }, (_, i) => `Paragraph ${i + 1}: ${base}`).join("\n\n");
}

function conversation(turns: number, opts: { longReplyTurn?: number } = {}): TranscriptItem[] {
  const items: TranscriptItem[] = [];
  for (let i = 1; i <= turns; i++) {
    items.push({ id: `u${i}#0`, seq: i * 2 - 1, role: "user", kind: "text", text: `Question ${i}: verify the virtual transcript window.`, ts: AT });
    items.push({
      id: `a${i}#0`,
      seq: i * 2,
      role: "assistant",
      kind: "text",
      text: opts.longReplyTurn === i
        ? longReply()
        : `Answer ${i}:\n\n${Array(3).fill("Detailed response block to give each exchange a real height inside the virtual transcript window.").join("\n\n")}\n\n[docs](https://example.com/${i})`,
      ts: AT,
    });
  }
  return items;
}

interface Controller {
  page: Page;
  pushWs: (payload: Record<string, unknown>) => void;
}

type OpenVirtualChat = (opts?: { path?: string; theme?: "light" | "dark"; items?: TranscriptItem[] }) => Promise<Controller>;

const test = base.extend<{ openVirtualChat: OpenVirtualChat }>({
  openVirtualChat: async ({ page }, use) => {
    const pageErrors: string[] = [];
    const consoleErrors: string[] = [];
    page.on("pageerror", (err) => pageErrors.push(String(err)));
    page.on("console", (msg) => {
      if (msg.type() === "error") consoleErrors.push(msg.text());
    });

    const openVirtualChat: OpenVirtualChat = async (opts = {}) => {
      const { path = `/persona/${MAIN_ID}`, theme = "light", items = conversation(60) } = opts;
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "no-preference" });
      await page.addInitScript(({ themeArg }) => {
        localStorage.setItem("persona.token", "mock");
        localStorage.setItem("persona.language", "en");
        localStorage.setItem("persona.theme", themeArg);
      }, { themeArg: theme });

      let wsConn: WebSocketRoute | undefined;
      await page.route(/^https?:\/\/(?!127\.0\.0\.1|localhost|\[::1\])/, (route) => route.abort());
      await page.route("**/api/v1/**", async (route) => {
        const reqUrl = new URL(route.request().url());
        const apiPath = reqUrl.pathname.replace(/^.*\/api\/v1/, "");
        if (route.request().method() !== "GET") {
          return route.fulfill({ status: 200, contentType: "application/json", body: "{}" });
        }
        if (apiPath === `/sessions/${MACHINE.id}/${MAIN_ID}/items`) {
          if (reqUrl.searchParams.get("user_inputs") === "1") {
            const inputs = items.filter((it) => it.role === "user").map((it) => ({ id: it.id, seq: it.seq }));
            return route.fulfill({
              status: 200,
              contentType: "application/json",
              body: JSON.stringify({ total: inputs.length, history: "h1", inputs }),
            });
          }
          return route.fulfill({
            status: 200,
            contentType: "application/json",
            body: JSON.stringify({ items, history: "h1", from_seq: 0, to_seq: items.at(-1)?.seq ?? 0, has_more: false }),
          });
        }
        let data: unknown = {};
        if (apiPath === "/machines") data = { machines: [MACHINE] };
        else if (apiPath === "/sessions") data = { sessions: [MAIN_SESSION], total: 1, has_more: false };
        else if (apiPath === "/interactions") data = { interactions: [] };
        else if (apiPath === "/assistant") data = { machine_id: MACHINE.id, main: MAIN_ID, conversations: [MAIN_SESSION], tasks: [], memory: [] };
        else if (apiPath.endsWith("/feed")) data = { items: [], plans: {}, task_cards: [] };
        else if (apiPath === "/todos" || apiPath === "/extensions" || apiPath === "/managers") data = { todos: [], extensions: [], managers: [] };
        else if (apiPath === `/sessions/${MACHINE.id}/${MAIN_ID}` || apiPath === `/sessions/${MACHINE.id}/${MAIN_ID}/info`) {
          data = apiPath.endsWith("/info") ? MAIN_SESSION : { session: MAIN_SESSION };
        }
        return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(data) });
      });
      await page.routeWebSocket("**/api/v1/ws**", (ws) => {
        wsConn = ws;
        ws.send(JSON.stringify({ type: "hello", server_version: "demo", hub_name: "Demo hub", features: [] }));
        ws.send(JSON.stringify({ type: "machines", machines: [MACHINE] }));
        ws.send(JSON.stringify({ type: "sessions", machine_id: MACHINE.id, sessions: [MAIN_SESSION] }));
        ws.onMessage((msg) => {
          if (String(msg).includes("app_ping")) ws.send(JSON.stringify({ type: "pong" }));
        });
      });

      await page.goto(path);
      // The bidirectional virtualizer chunk is imported on demand once the transcript crosses its row threshold.
      await page.locator("[data-chat-scroll] [data-virtual-transcript]").first().waitFor({ state: "attached" });
      await page.evaluate(() => document.fonts.ready);
      await expect.poll(() => Boolean(wsConn)).toBe(true);
      return { page, pushWs: (payload) => wsConn?.send(JSON.stringify(payload)) };
    };

    await use(openVirtualChat);
    expect(pageErrors, "Unexpected pageerror during chat virtual scroll test").toEqual([]);
    expect(consoleErrors, "Unexpected console.error during chat virtual scroll test").toEqual([]);
  },
});

interface WindowMetrics {
  count: number;
  mounted: number;
  rows: number;
  text: string;
}

function metrics(page: Page): Promise<WindowMetrics> {
  return page.evaluate(() => {
    const sc = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
    const list = sc.querySelector<HTMLElement>("[data-virtual-transcript]");
    return {
      count: Number(list?.dataset.virtualCount ?? 0),
      mounted: Number(list?.dataset.virtualMounted ?? 0),
      rows: sc.querySelectorAll("[data-virtual-row]").length,
      text: sc.textContent ?? "",
    };
  });
}

async function scrollChatTo(page: Page, top: number) {
  await page.evaluate((y) => {
    const sc = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
    // A script's scroll alone does not leave the pinned end; the reader's wheel does.
    if (y < sc.scrollTop) sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
    sc.scrollTop = y;
    sc.dispatchEvent(new Event("scroll"));
  }, top);
}

const countAtLeast = (page: Page, n: number) => expect.poll(async () => (await metrics(page)).count, { timeout: 10_000 }).toBeGreaterThanOrEqual(n);

test.describe("chat bidirectional virtual scrolling", () => {
  test("desktop: bounded DOM, recycles rows both directions, and keeps the reading anchor", async ({ openVirtualChat }) => {
    const { page } = await openVirtualChat({});
    await countAtLeast(page, 60);

    const atEnd = await metrics(page);
    expect(atEnd.mounted).toBeGreaterThan(0);
    expect(atEnd.mounted).toBeLessThan(atEnd.count);
    expect(atEnd.rows).toBe(atEnd.mounted);
    expect(atEnd.text).toContain("Question 60:");
    expect(atEnd.text).not.toContain("Question 1:");
    await shot(page, "virtual-desktop-light.png");

    await scrollChatTo(page, 0);
    await expect.poll(async () => (await metrics(page)).text).toContain("Question 1:");
    const atTop = await metrics(page);
    expect(atTop.mounted).toBeGreaterThan(0);
    expect(atTop.mounted).toBeLessThan(atTop.count);
    expect(atTop.text).not.toContain("Question 60:");

    await scrollChatTo(page, 1e9);
    await expect.poll(async () => (await metrics(page)).text).toContain("Question 60:");
    const back = await metrics(page);
    expect(back.mounted).toBeLessThan(back.count);
    expect(back.rows).toBe(back.mounted);
    expect(back.text).not.toContain("Question 1:");

    // A mid-transcript row sits still once the window around it has measured and settled.
    const midTop = await page.evaluate(() => Math.round(document.querySelector<HTMLElement>("[data-chat-scroll]")!.scrollHeight * 0.5));
    await scrollChatTo(page, midTop);
    await expect.poll(async () => page.evaluate(() => {
      const sc = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
      const r = sc.getBoundingClientRect();
      return [...sc.querySelectorAll<HTMLElement>("[data-virtual-row]")].some((el) => {
        const b = el.getBoundingClientRect();
        return Boolean(el.dataset.line) && b.bottom > r.top + 8 && b.top < r.top + 8;
      });
    })).toBe(true);
    // The row crossing the viewport's top edge is the reading anchor: measuring rows below it must not move it.
    const sample = await page.evaluate(() => {
      const sc = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
      const r = sc.getBoundingClientRect();
      const rows = [...sc.querySelectorAll<HTMLElement>("[data-virtual-row]")];
      const row = rows.find((el) => {
        const b = el.getBoundingClientRect();
        return Boolean(el.dataset.line) && b.bottom > r.top + 8 && b.top < r.top + 8;
      }) ?? rows[0];
      return row ? { line: row.dataset.line ?? "", offset: row.getBoundingClientRect().top - r.top } : null;
    });
    expect(sample).not.toBeNull();
    await page.waitForTimeout(250);
    const settled = await page.evaluate((line) => {
      const sc = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
      const row = sc.querySelector<HTMLElement>(`[data-virtual-row][data-line="${CSS.escape(line)}"]`);
      return row ? { offset: row.getBoundingClientRect().top - sc.getBoundingClientRect().top, mounted: Number(sc.querySelector<HTMLElement>("[data-virtual-transcript]")?.dataset.virtualMounted ?? 0) } : null;
    }, sample!.line);
    expect(settled).not.toBeNull();
    expect(Math.abs(settled!.offset - sample!.offset)).toBeLessThanOrEqual(2);
    const mid = await metrics(page);
    expect(Math.max(atTop.rows, mid.rows, back.rows)).toBeLessThanOrEqual(12);
    test.info().annotations.push({ type: "metrics", description: JSON.stringify({
      total: mid.count, mounted: [atEnd.rows, atTop.rows, back.rows, mid.rows],
      anchorDrift: Math.abs(settled!.offset - sample!.offset),
    }) });
  });

  test("desktop: a tenfold history increase keeps the same row budget", async ({ openVirtualChat }) => {
    const { page } = await openVirtualChat({ items: conversation(600) });
    await countAtLeast(page, 600);
    const samples: number[] = [];
    for (const fraction of [1, 0, 0.25, 0.75, 0.5, 1]) {
      const y = await page.locator("[data-chat-scroll]").evaluate((el, f) => (el.scrollHeight - el.clientHeight) * f, fraction);
      await scrollChatTo(page, y);
      await expect.poll(() => page.locator("[data-virtual-row]:visible").evaluateAll((rows) =>
        rows.some((row) => {
          const r = row.getBoundingClientRect();
          return r.top <= innerHeight / 2 && r.bottom >= innerHeight / 2 - 16;
        }))).toBe(true);
      const sample = await metrics(page);
      expect(sample.rows).toBeLessThanOrEqual(12);
      samples.push(sample.rows);
    }
    test.info().annotations.push({ type: "metrics", description: JSON.stringify({ turns: 600, mounted: samples }) });
  });

  test("desktop dark: same bounded virtual window", async ({ openVirtualChat }) => {
    const { page } = await openVirtualChat({ theme: "dark" });
    await countAtLeast(page, 60);
    const end = await metrics(page);
    expect(end.mounted).toBeLessThan(end.count);
    await shot(page, "virtual-desktop-dark.png");
  });

  test("desktop: a deep link reveals a distant item and keeps it visible as measurements settle", async ({ openVirtualChat }) => {
    const { page } = await openVirtualChat({ path: `/persona/${MAIN_ID}?at=${encodeURIComponent("u12#0")}` });
    const question = page.locator("[data-user-bubble]").filter({ hasText: "Question 12:" });
    await expect(question).toBeInViewport();
    await expect(page.locator("[data-jump-pill]")).toBeVisible();
    // The pinned row may intersect the viewport during seek. Centering and the
    // highlight mark the actual landing, after which its offset must hold.
    await expect(page.locator('[data-line="seg:u12#0"] [data-search-hit]')).toBeInViewport();
    const offsets = await question.evaluate(async (el) => {
      const positions = [];
      for (let i = 0; i < 12; i++) {
        await new Promise(requestAnimationFrame);
        positions.push(el.getBoundingClientRect().top);
      }
      return positions;
    });
    expect(Math.max(...offsets) - Math.min(...offsets)).toBeLessThanOrEqual(2);
    await expect(question).toBeInViewport();
  });

  test("desktop: selection and focus pin their exchange until released", async ({ openVirtualChat }) => {
    const { page } = await openVirtualChat({});
    await countAtLeast(page, 60);

    const selected = await page.evaluate(() => {
      const sc = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
      const rows = [...sc.querySelectorAll<HTMLElement>("[data-virtual-row]")];
      const row = rows[rows.length - 1]!;
      const link = row.querySelector<HTMLElement>("a");
      link?.focus();
      const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT);
      let node: Text | null = null;
      while (walker.nextNode()) {
        const t = walker.currentNode as Text;
        if (t.textContent && t.textContent.trim().length > 8) {
          node = t;
          break;
        }
      }
      if (!node) return null;
      const range = document.createRange();
      range.setStart(node, 0);
      range.setEnd(node, Math.min(6, node.textContent!.length));
      const sel = window.getSelection()!;
      sel.removeAllRanges();
      sel.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
      return { line: row.dataset.line ?? "" };
    });
    expect(selected).not.toBeNull();
    await page.waitForTimeout(150);

    await scrollChatTo(page, 0);
    await expect.poll(async () => (await metrics(page)).text).toContain("Question 1:");
    const pinned = await page.evaluate((line) => Boolean(document.querySelector(`[data-virtual-row][data-line="${CSS.escape(line)}"]`)), selected!.line);
    expect(pinned).toBe(true);
    const m = await metrics(page);
    expect(m.mounted).toBeLessThan(m.count);

    await page.evaluate(() => {
      window.getSelection()?.removeAllRanges();
      (document.activeElement as HTMLElement | null)?.blur();
      document.dispatchEvent(new Event("selectionchange"));
    });
    await page.waitForTimeout(150);
    await scrollChatTo(page, 0);
    await expect.poll(async () => {
      return page.evaluate((line) => Boolean(document.querySelector(`[data-virtual-row][data-line="${CSS.escape(line)}"]`)), selected!.line);
    }).toBe(false);
  });

  test("desktop: the live streaming exchange stays mounted while scrolled up", async ({ openVirtualChat }) => {
    const { page, pushWs } = await openVirtualChat({});
    await countAtLeast(page, 60);
    pushWs({
      type: "items",
      machine_id: MACHINE.id,
      session_id: MAIN_ID,
      history: "h1",
      from_seq: 120,
      to_seq: 121,
      items: [{ id: "u61#0", seq: 121, role: "user", kind: "text", text: "Live follow-up question", ts: AT }],
    });
    await expect.poll(async () => (await metrics(page)).text).toContain("Live follow-up question");
    // A streaming delta makes that last exchange the live one (pinned wherever the reader scrolls).
    pushWs({ type: "delta", machine_id: MACHINE.id, session_id: MAIN_ID, text: "Streaming reply paragraph." });
    await expect.poll(async () => (await metrics(page)).text).toContain("Streaming reply paragraph.");
    await scrollChatTo(page, 0);
    await expect.poll(async () => (await metrics(page)).text).toContain("Question 1:");
    const m = await metrics(page);
    expect(m.text).toContain("Live follow-up question");
    expect(m.mounted).toBeLessThan(m.count);
  });

  test("desktop: nested and multiline definitions resolve in a finished oversized reply", async ({ openVirtualChat }) => {
    const items = conversation(60);
    items.at(-1)!.text = [
      "> [walk]: https://example.com/walk",
      "[field\nguide]: https://example.com/guide",
      longReply(),
      "See [the walk][walk] and [the guide][field guide].",
    ].join("\n\n");
    const { page } = await openVirtualChat({ items });
    const reply = page.locator('[data-line="seg:u60#0"]');
    await expect(reply.getByRole("link", { name: "the walk" })).toHaveAttribute("href", "https://example.com/walk");
    await expect(reply.getByRole("link", { name: "the guide" })).toHaveAttribute("href", "https://example.com/guide");
  });

  for (const theme of ["light", "dark"] as const) {
    test(`desktop: a virtual gallery reaches an unmounted picture (${theme})`, async ({ openVirtualChat }) => {
      const items = conversation(60);
      const photo = (id: number) => `![Landscape ${id}](https://img.example.com/${id}.svg)`;
      items.at(-1)!.text = [photo(1), longReply(), "Two evening views", photo(2), photo(3)].join("\n\n");
      const { page } = await openVirtualChat({ items, theme });
      await page.route("https://img.example.com/**", (route) => {
        const dusk = route.request().url().endsWith("3.svg");
        return route.fulfill({
          contentType: "image/svg+xml",
          body: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 400 400">
            <rect width="400" height="400" fill="${dusk ? "#42557a" : "#ecac84"}"/>
            <circle cx="${dusk ? 115 : 265}" cy="120" r="48" fill="#fff1c2"/>
            <path d="M0 290L150 145L320 335L400 225V400H0Z" fill="#536d76"/>
            <path d="M0 325L130 285L310 180L400 285V400H0Z" fill="#203b48"/>
          </svg>`,
        });
      });
      const gallery = page.locator("[data-virtual-blocks] [data-reply-images]");
      await expect(gallery).toHaveCount(1);
      await gallery.locator('[data-reply-picture="asked"]').click();
      await expect(gallery.locator('[data-reply-picture="loaded"]')).toHaveCount(2);
      await expect(page.locator('[data-reply-picture-src$="/1.svg"]')).toHaveCount(0);
      if (SHOTS) {
        mkdirSync(SHOTS, { recursive: true });
        await page.screenshot({ path: join(SHOTS, `gallery-${theme}.png`), animations: "disabled" });
      }
      await gallery.getByRole("button", { name: "Landscape 2" }).click();
      await expect(page.getByRole("dialog")).toContainText("2 / 3");
      await page.keyboard.press("ArrowLeft");
      await expect(page.getByRole("dialog")).toContainText("1 / 3");
    });
  }

  test("desktop: an oversized reply windows its top-level Markdown blocks", async ({ openVirtualChat }) => {
    const { page } = await openVirtualChat({ items: conversation(60, { longReplyTurn: 60 }) });
    await countAtLeast(page, 60);
    await expect.poll(async () => page.locator("[data-virtual-blocks]").count()).toBeGreaterThan(0);
    const blocks = await page.evaluate(() => {
      const list = document.querySelector<HTMLElement>("[data-chat-scroll] [data-virtual-blocks]")!;
      return { mounted: list.querySelectorAll("[data-vblock]").length, text: list.textContent ?? "" };
    });
    expect(blocks.text).toContain("Paragraph 48:");
    expect(blocks.mounted).toBeGreaterThan(0);
    expect(blocks.mounted).toBeLessThan(48);
    // Scroll from the end of the reply back to its first paragraph: the block window recycles.
    const firstParagraph = await page.evaluate(() => {
      const sc = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
      const row = sc.querySelector<HTMLElement>('[data-line="seg:u60#0"]')!;
      return sc.scrollTop + row.getBoundingClientRect().top - sc.getBoundingClientRect().top;
    });
    await scrollChatTo(page, firstParagraph);
    await expect.poll(async () => page.evaluate(() => document.querySelector<HTMLElement>("[data-chat-scroll] [data-virtual-blocks]")?.textContent?.includes("Paragraph 1:") ?? false), { timeout: 10_000 }).toBe(true);
    const top = await page.evaluate(() => {
      const list = document.querySelector<HTMLElement>("[data-chat-scroll] [data-virtual-blocks]")!;
      return { mounted: list.querySelectorAll("[data-vblock]").length, text: list.textContent ?? "" };
    });
    expect(top.mounted).toBeGreaterThan(0);
    expect(top.mounted).toBeLessThan(48);
    expect(top.text).toContain("Paragraph 1:");
    expect(top.text).not.toContain("Paragraph 48:");
    test.info().annotations.push({ type: "metrics", description: JSON.stringify({
      chars: longReply().length, paragraphs: 48, mounted: [blocks.mounted, top.mounted],
    }) });
  });
});

test.describe("touch phone virtual scrolling", () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true, deviceScaleFactor: 2 });

  test("touch: the same bounded bidirectional window recycles rows", async ({ openVirtualChat }) => {
    const { page } = await openVirtualChat({});
    await countAtLeast(page, 60);

    const atEnd = await metrics(page);
    expect(atEnd.mounted).toBeGreaterThan(0);
    expect(atEnd.mounted).toBeLessThan(atEnd.count);
    expect(atEnd.rows).toBe(atEnd.mounted);
    expect(atEnd.text).toContain("Question 60:");
    expect(atEnd.text).not.toContain("Question 1:");

    // Use actual finger events. Measure both the drag and the native fling before any scripted scroll.
    const cdp = await page.context().newCDPSession(page);
    const scroller = page.locator("[data-chat-scroll]");
    const position = () => scroller.evaluate((el) => el.scrollTop);
    await expect.poll(async () => scroller.evaluate((el) => el.scrollHeight - el.scrollTop - el.clientHeight)).toBeLessThanOrEqual(1);
    const before = await position();
    // Keep swipe velocity independent of round trips to the browser. Sample at
    // touchend in the page, before a busy test runner can miss the entire fling.
    const atRelease = scroller.evaluate((el) => new Promise<number>((resolve) => {
      el.addEventListener("touchend", () => resolve(el.scrollTop), { once: true, passive: true });
    }));
    const start = Date.now() / 1000 - 0.1;
    await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", timestamp: start, touchPoints: [{ x: 195, y: 200 }] });
    for (let step = 1; step <= 9; step++) {
      await cdp.send("Input.dispatchTouchEvent", {
        type: "touchMove", timestamp: start + step / 100, touchPoints: [{ x: 195, y: 200 + step * 45 }],
      });
    }
    await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", timestamp: start + 0.1, touchPoints: [] });
    const released = await atRelease;
    expect(before - released).toBeGreaterThan(100);
    await expect.poll(position).toBeLessThan(released - 60);
    const fling = released - await position();
    await scroller.evaluate((el) => new Promise<void>((resolve) => {
      let last = el.scrollTop;
      let still = 0;
      const tick = () => {
        still = last === el.scrollTop ? still + 1 : 0;
        last = el.scrollTop;
        if (still >= 5) resolve();
        else requestAnimationFrame(tick);
      };
      requestAnimationFrame(tick);
    }));
    await scrollChatTo(page, 0);
    await expect.poll(async () => (await metrics(page)).text).toContain("Question 1:");
    const atTop = await metrics(page);
    expect(atTop.mounted).toBeGreaterThan(0);
    expect(atTop.mounted).toBeLessThan(atTop.count);
    expect(atTop.rows).toBe(atTop.mounted);
    expect(atTop.text).not.toContain("Question 60:");

    await scrollChatTo(page, 1e9);
    await expect.poll(async () => (await metrics(page)).text).toContain("Question 60:");
    const back = await metrics(page);
    expect(back.mounted).toBeLessThan(back.count);
    expect(back.text).not.toContain("Question 1:");
    expect(Math.max(atEnd.rows, atTop.rows, back.rows)).toBeLessThanOrEqual(12);
    test.info().annotations.push({ type: "metrics", description: JSON.stringify({
      total: back.count, mounted: [atEnd.rows, atTop.rows, back.rows], drag: before - released, fling,
    }) });
    await shot(page, "virtual-touch-light.png");
  });

  test("touch dark: same bounded virtual window", async ({ openVirtualChat }) => {
    const { page } = await openVirtualChat({ theme: "dark" });
    await countAtLeast(page, 60);
    const end = await metrics(page);
    expect(end.mounted).toBeLessThan(end.count);
    await shot(page, "virtual-touch-dark.png");
  });
});
