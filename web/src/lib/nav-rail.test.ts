import { describe, expect, it } from "vitest";
import { chatLines } from "./turns";
import type { Item } from "./types";
import {
  NAV_RAIL_PREVIEW_MAX,
  activeNavRailOffset,
  filterInternalReviewInputs,
  indexedNavTicks,
  navRailExcerpt,
  navRailMark,
  navRailPreview,
  navRailTicks,
  parseNavRailInput,
  planNavRailTicks,
  withInputPreview,
} from "./nav-rail";
import { NAV_RAIL_METRICS as M } from "../ui/nav-rail-metrics";

const u = (seq: number, text: string, extra: Partial<Item> = {}): Item => ({ id: `u${seq}#0`, seq, role: "user", kind: "text", text, ...extra });
const a = (seq: number, text: string): Item => ({ id: `a${seq}#0`, seq, role: "assistant", kind: "text", text });
const ask = (n: number, q: string, answer = `第 ${n} 个回答：改好了，测试也过了。`): Item[] => [u(n * 2 - 1, q), a(n * 2, answer)];

describe("navRailTicks", () => {
  it("makes one tick per question of yours, with the answer's start", () => {
    const lines = chatLines([...ask(1, "第一个问题"), ...ask(2, "第二个问题"), ...ask(3, "第三个问题"), ...ask(4, "第四个问题")]);
    const ticks = navRailTicks(lines);
    expect(ticks.map((x) => x.preview)).toEqual(["第一个问题", "第二个问题", "第三个问题", "第四个问题"]);
    expect(ticks.map((x) => x.answerExcerpt)).toEqual([1, 2, 3, 4].map((n) => `第 ${n} 个回答：改好了，测试也过了。`));
    expect(ticks.map((x) => x.id)).toEqual(lines.filter((l) => l.kind === "segment" && l.seg.user).map((l) => l.id));
  });

  it("skips injected lines, messages from others, loop wake-ups and lines that are not turns", () => {
    const wake: Item = { id: "w#0", seq: 90, role: "assistant", kind: "notice", wake: true, text: "后台任务完成" };
    const items = [
      ...ask(1, "第一个问题"),
      u(3, "替我记一下这件事", { injected: { line: "scheduled: 定时任务", kind: "task" } }),
      ...ask(2, "第二个问题"),
      u(7, "另一个会话发来的", { from: "session-b" }),
      ...ask(3, "第三个问题"),
      u(11, "/loop 继续盯着"),
      u(13, "第四个问题"), // its answer has not arrived yet
      wake,
    ];
    const ticks = navRailTicks(chatLines(items));
    expect(ticks.map((x) => x.preview)).toEqual(["第一个问题", "第二个问题", "第三个问题", "第四个问题"]);
    // a question not answered yet has a tick with no excerpt; the wake itself is not a turn
    expect(ticks[3].answerExcerpt).toBeUndefined();
  });

  it("excludes routed internal card-review turns so folded groups leave no dead rail target", () => {
    const items = [
      ...ask(1, "My real question"),
      u(3, "请审核这张内部卡片（agent_permission）。interaction_id=ix_1"),
      a(4, "Reviewed one."),
      u(5, "请审核这张内部卡片（agent_question）。interaction_id=ix_2"),
      a(6, "Reviewed two."),
    ];
    const ticks = navRailTicks(chatLines(items));
    expect(ticks.map((x) => x.preview)).toEqual(["My real question"]);
  });

  it("keeps a question that is only pictures or picked contexts, counting the attachments", () => {
    const img: Item = { id: "u1#1", seq: 2, role: "user", kind: "image", image: { mime: "image/png", lazy: true } };
    const lines = chatLines([
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "" } as Item,
      img,
      a(3, "看到了"),
      ...ask(2, "第二个问题"),
      ...ask(3, "第三个问题"),
      ...ask(4, "第四个问题"),
    ]);
    const ticks = navRailTicks(lines);
    expect(ticks[0]).toMatchObject({ preview: "", attachmentsOnly: 1, answerExcerpt: "看到了" });
  });

  it("falls back to visible follow-up text in the same exchange, without tool or injected payloads", () => {
    const lines = chatLines([u(1, "Explain the result")]);
    const line = lines[0];
    if (line.kind !== "segment") throw new Error("Expected an exchange");
    line.seg.steps = [
      { kind: "thinking", id: "private", item: { id: "private", seq: 2, role: "assistant", kind: "thinking", text: "Private reasoning" } },
      { kind: "notice", id: "wake", item: { id: "wake", seq: 3, role: "assistant", kind: "notice", text: "Wake text", wake: true } },
      { kind: "text", id: "relay", item: { id: "relay", seq: 4, role: "assistant", kind: "text", text: "Other exchange", from: "other-session" } },
      { kind: "text", id: "empty", item: { id: "empty", seq: 5, role: "assistant", kind: "text", text: "<!-- hidden -->" } },
      { kind: "notice", id: "progress", item: { id: "progress", seq: 6, role: "assistant", kind: "notice", text: "**Preparing the comparison.**" } },
    ];
    expect(navRailTicks(lines)[0].answerExcerpt).toBe("Preparing the comparison.");
    line.seg.answer = a(7, "The final answer wins.");
    expect(navRailTicks(lines)[0].answerExcerpt).toBe("The final answer wins.");
    line.seg.answer = undefined;
    line.seg.steps = line.seg.steps.slice(0, 4);
    expect(navRailTicks(lines)[0].answerExcerpt).toBeUndefined();
  });

  it("drops a question with no words and nothing attached", () => {
    const lines = chatLines([...ask(1, "第一个问题"), { id: "u3#0", seq: 3, role: "user", kind: "text", text: "" } as Item, ...ask(2, "第二个问题"), ...ask(3, "第三个问题")]);
    expect(navRailTicks(lines).map((x) => x.preview)).toEqual(["第一个问题", "第二个问题", "第三个问题"]);
  });
});

describe("navRailPreview", () => {
  it("takes the first own line, skipping quote blocks", () => {
    expect(navRailPreview("> 引用的原文\n> 第二行\n这是我的问题\n还有下文")).toBe("这是我的问题");
  });

  it("falls back to the quote's first line when the message is all quote", () => {
    expect(navRailPreview("> 只有引用\n> 没有别的")).toBe("只有引用");
  });

  it("skips leading blank lines and caps the line", () => {
    expect(navRailPreview("\n\n  \n问题")).toBe("问题");
    const long = "字".repeat(NAV_RAIL_PREVIEW_MAX + 5);
    const out = navRailPreview(long);
    expect(out).toHaveLength(NAV_RAIL_PREVIEW_MAX);
    expect(out.endsWith("…")).toBe(true);
  });

  it("cuts on whole characters: an emoji at the cut goes entirely", () => {
    // the emoji is two UTF-16 units, at NAV_RAIL_PREVIEW_MAX - 2 and NAV_RAIL_PREVIEW_MAX - 1
    const line = "a".repeat(NAV_RAIL_PREVIEW_MAX - 2) + "😀" + "b".repeat(20);
    expect(navRailPreview(line)).toBe("a".repeat(NAV_RAIL_PREVIEW_MAX - 2) + "…");
    // one unit earlier it fits whole
    expect(navRailPreview("a".repeat(NAV_RAIL_PREVIEW_MAX - 3) + "😀" + "b".repeat(20))).toBe("a".repeat(NAV_RAIL_PREVIEW_MAX - 3) + "😀…");
  });

  it("extracts concrete comment notes and accompanying queries instead of bare Comment 1", () => {
    const commentOnly = [
      "> Comment 1",
      "> Selected text:",
      "> > Retry three times",
      ">",
      "> Use exponential backoff instead",
    ].join("\n");
    expect(parseNavRailInput(commentOnly)).toEqual({
      preview: "",
      comments: ["Use exponential backoff instead"],
    });
    expect(navRailPreview(commentOnly)).toBe("Use exponential backoff instead");

    const multiCommentAndQuery = [
      "> Earlier quoted passage",
      "",
      "> Comment 1",
      "> Selected text:",
      "> > First line",
      ">",
      "> Tighten the intro",
      "",
      "> Code comment 2",
      "> File: web/src/ui/nav-rail-metrics.ts:8-9",
      "> ```ts",
      "> tickPitch: 8,",
      "> ```",
      ">",
      "> Widen pitch to 12px",
      "",
      "Please update the unit tests too.",
    ].join("\n");
    expect(parseNavRailInput(multiCommentAndQuery)).toEqual({
      preview: "Please update the unit tests too.",
      comments: ["Tighten the intro", "Widen pitch to 12px"],
    });

    const fallbackWithoutNote = [
      "> Comment 1",
      "> Selected text:",
      "> > Selected fallback excerpt",
      "",
      "> Code comment 2",
      "> File: web/src/lib/nav-rail.ts:84-89",
      "> ```ts",
      "> const preview = navRailPreview(text);",
      "> ```",
      "",
      "> Element comment 3",
      "> Page: http://localhost:5173/chat",
      "> Element: nav.rail",
      "> Component: NavRail (src/views/chat/NavRail.tsx:137)",
      "> ```html",
      "> <nav class=\"rail\"></nav>",
      "> ```",
    ].join("\n");
    expect(parseNavRailInput(fallbackWithoutNote)).toEqual({
      preview: "",
      comments: [
        "Selected fallback excerpt",
        "web/src/lib/nav-rail.ts:84-89",
        "NavRail",
      ],
    });

    // Loaded comment-only ticks keep comments without duplicating the server preview into title.
    const commentItem = u(1, commentOnly);
    const replyItem = a(2, "Switched to exponential backoff.");
    const index = {
      history: "h1",
      total: 2,
      inputs: [
        { id: "u1#0", seq: 1, preview: "Use exponential backoff instead", answer: "Switched to exponential backoff." },
        { id: "u3#0", seq: 3, preview: "Please apply · Use 12px pitch", answer: "Applied." },
      ],
    };
    const ticks = indexedNavTicks(index, chatLines([commentItem, replyItem]), [commentItem, replyItem]);
    expect(ticks[0]).toMatchObject({
      preview: "",
      comments: ["Use exponential backoff instead"],
      answerExcerpt: "Switched to exponential backoff.",
    });
    expect(ticks[1]).toMatchObject({
      preview: "Please apply · Use 12px pitch",
      answerExcerpt: "Applied.",
    });

    // Lazy preview fallback never regresses to bare "Comment 1" even if raw comment markdown arrives.
    const unloaded = withInputPreview(
      { id: "seg:u9#0", preview: "", ordinal: 9, loadPreview: true },
      { id: "u9#0", seq: 9, preview: commentOnly, answer: "Done." },
    );
    expect(unloaded).toMatchObject({
      preview: "",
      comments: ["Use exponential backoff instead"],
      answerExcerpt: "Done.",
    });
  });
});

describe("navRailExcerpt", () => {
  it("strips Markdown marks and folds the answer into one capped line", () => {
    const raw = "## 看完了\n\n**整体没问题**，有三处建议：\n\n- `WeatherClient` 的重试没有上限\n- 缓存的 key 只用了城市名\n\n[见这里](https://example.com/x) 的讨论。\n<!-- a marker -->";
    expect(navRailExcerpt(raw)).toBe("看完了 整体没问题，有三处建议： WeatherClient 的重试没有上限 缓存的 key 只用了城市名 见这里 的讨论。");
    expect(navRailExcerpt("  \n\n")).toBe("");
  });

  it("caps the excerpt at its limit", () => {
    expect(navRailExcerpt("答".repeat(500))).toHaveLength(200);
  });

  it("cuts on whole characters: an emoji at the limit goes entirely", () => {
    // the emoji is two UTF-16 units, at 199 and 200; a long answer is read from its head, a short one whole
    for (const tail of ["b".repeat(20), "b".repeat(1100) + "\nmore"]) {
      expect(navRailExcerpt("a".repeat(199) + "😀" + tail)).toBe("a".repeat(199));
      expect(navRailExcerpt("a".repeat(198) + "😀" + tail)).toBe("a".repeat(198) + "😀");
    }
  });
});

describe("navRailMark", () => {
  it("keeps idle marks short and gives the current input a distinct resting mark", () => {
    for (const count of [1, 2, 25, 240]) {
      for (const current of [null, 0, Math.floor(count / 2), count - 1]) {
        for (let index = 0; index < count; index++) {
          expect(navRailMark(index, count, current, null)).toEqual({
            state: index === current ? "current" : "idle",
            width: index === current ? M.currentWidth : M.tickWidth,
            height: index === current ? M.currentHeight : M.tickHeight,
            opacity: index === current ? 1 : M.tailOpacity,
          });
        }
      }
    }
  });

  it("forms symmetric, smoothly shortening and fading shoulders around a preview", () => {
    let previous = navRailMark(12, 25, null, 12);
    expect(previous.width).toBe(M.hoverWidth);
    expect(previous.height).toBe(M.hoverHeight);
    for (let distance = 1; distance <= 12; distance++) {
      const left = navRailMark(12 - distance, 25, null, 12);
      const right = navRailMark(12 + distance, 25, null, 12);
      expect(left).toEqual(right);
      expect(left.width).toBeLessThanOrEqual(previous.width);
      expect(left.opacity).toBeLessThanOrEqual(previous.opacity);
      previous = left;
    }
    expect(previous.width).toBeLessThan(7);
    expect(previous.opacity).toBeLessThan(M.tailOpacity + 0.02);
  });

  it("moves the bell with hover without independently widening the viewport owner's marker", () => {
    const hover = navRailMark(8, 25, 12, 8);
    expect(hover.state).toBe("hover");
    expect(hover.width).toBe(M.hoverWidth);
    for (const current of [0, 7, 9, 12, 24]) {
      const mark = navRailMark(current, 25, current, 8);
      expect(mark.state).toBe("current");
      expect(mark.opacity).toBe(1);
      expect(mark.width).toBe(navRailMark(current, 25, null, 8).width);
    }
    expect(navRailMark(24, 25, 24, 8).width).toBeCloseTo(M.tickWidth);
    expect(navRailMark(12, 25, 12, 12).width).toBe(M.currentHoverWidth);
    expect(navRailMark(12, 25, 12, 12).height).toBeGreaterThan(M.currentHeight);
  });

  it("keeps the other mark short in a two-input preview", () => {
    expect(navRailMark(1, 2, null, 0).width).toBeLessThan(10);
    expect(navRailMark(0, 1, 0, 0).width).toBe(M.currentHoverWidth);
  });
});

describe("planNavRailTicks", () => {
  it("uses one 12 px row per input while the ticks fit", () => {
    expect(planNavRailTicks(10, 200)).toEqual({ start: 0, pitch: 12, count: 10, content: 120, viewport: 120 });
    expect(planNavRailTicks(0, 0)).toEqual({ start: 0, pitch: 12, count: 0, content: 0, viewport: 0 });
  });

  it("compresses to a 10 px pitch in a short pane", () => {
    expect(planNavRailTicks(20, 200)).toEqual({ start: 0, pitch: 10, count: 20, content: 200, viewport: 200 });
  });

  it("mounts only the viewport plus overscan while every input has a scroll position", () => {
    for (let focus = 0; focus < 1000; focus++) {
      const plan = planNavRailTicks(1000, 200, focus * M.minTickPitch);
      expect(plan.content).toBe(1000 * M.minTickPitch);
      expect(plan.viewport).toBe(200);
      expect(plan.count).toBeLessThanOrEqual(Math.ceil(plan.viewport / plan.pitch) + M.overscan * 2 + 1);
      expect(plan.start).toBeLessThanOrEqual(focus);
      expect(plan.start + plan.count).toBeGreaterThan(focus);
    }
  });
});

describe("activeNavRailOffset", () => {
  it("tracks the last input above the viewport from cached offsets", () => {
    const offsets = [{ index: 0, top: 100 }, { index: 2, top: 300 }, { index: 4, top: 900 }];
    expect(activeNavRailOffset(offsets, 50)).toBe(0);
    expect(activeNavRailOffset(offsets, 300)).toBe(2);
    expect(activeNavRailOffset(offsets, 800)).toBe(2);
    expect(activeNavRailOffset(offsets, 1500)).toBe(4);
    expect(activeNavRailOffset([], 100)).toBeNull();
  });
});

describe("indexedNavTicks excludes internal card-review inputs", () => {
  const reviewText = "请审核这张内部卡片（agent_permission）。interaction_id=ix_1";
  it("filters review inputs from current lines but keeps real unloaded history inputs", () => {
    const items = [
      u(1, "My real question"),
      a(2, "Answer one."),
      u(3, reviewText),
      a(4, "Reviewed."),
    ];
    const index = {
      history: "h1",
      total: 3,
      inputs: [
        { id: "u1#0", seq: 1, preview: "My real question" },
        { id: "u3#0", seq: 3, preview: reviewText },
        { id: "u9#0", seq: 9 },
      ],
    };
    const ticks = indexedNavTicks(index as never, chatLines(items), items);
    expect(ticks.map((t) => t.id)).toEqual(["seg:u1#0", "seg:u9#0"]);
    expect(ticks.map((t) => t.ordinal)).toEqual([1, 2]);
    expect(ticks.some((t) => t.id === "seg:u3#0")).toBe(false);
    // the genuinely unloaded history item is retained for lazy preview
    expect(ticks[1]?.loadPreview).toBe(true);
  });

  it("filters review inputs coming from retained history lines too", () => {
    const current = [u(1, "Current question"), a(2, "Current answer.")];
    const retainedItems = [u(5, reviewText), a(6, "Reviewed old.")];
    const retainedLines = chatLines(retainedItems);
    const index = {
      history: "h1",
      total: 2,
      inputs: [
        { id: "u1#0", seq: 1, preview: "Current question" },
        { id: "u5#0", seq: 5, preview: reviewText },
      ],
    };
    const ticks = indexedNavTicks(index as never, chatLines(current), current, { lines: retainedLines, items: retainedItems });
    expect(ticks.map((t) => t.id)).toEqual(["seg:u1#0"]);
  });

  it("derives one filtered index (total recomputed) aligned with ticks and preview positions", () => {
    const reviewText2 = "请审核这张内部卡片（agent_question）。";
    // Current lines own the two review inputs; the other three are real inputs (one unloaded history).
    const items = [
      u(1, "Loaded question"), a(2, "Answer."),
      u(3, reviewText), a(4, "Reviewed one."),
      u(5, reviewText2), a(6, "Reviewed two."),
    ];
    const lines = chatLines(items);
    const index = {
      history: "h1",
      total: 5,
      inputs: [
        { id: "u1#0", seq: 1, preview: "Loaded question" },
        { id: "u3#0", seq: 3, preview: reviewText },
        { id: "u7#0", seq: 7 }, // real unloaded history input (no preview excerpt)
        { id: "u5#0", seq: 5, preview: reviewText2 },
        { id: "u9#0", seq: 9 }, // another real unloaded history input
      ],
    };
    const filtered = filterInternalReviewInputs(index as never, lines);
    expect(filtered.total).toBe(3);
    expect(filtered.inputs.map((i) => i.id)).toEqual(["u1#0", "u7#0", "u9#0"]);

    const ticks = indexedNavTicks(filtered, lines, items);
    expect(ticks).toHaveLength(3);
    // useInputPreviews indexes filtered.inputs[at] with the tick position: every position must resolve.
    ticks.forEach((tick, at) => {
      expect(filtered.inputs[at]).toBeTruthy();
      expect(`seg:${filtered.inputs[at]!.id}`).toBe(tick.id);
    });
    // The first previewable unloaded position is present, not an undefined target.
    const firstUnloaded = ticks.findIndex((t) => t.loadPreview);
    expect(firstUnloaded).toBeGreaterThanOrEqual(0);
    expect(filtered.inputs[firstUnloaded]).toBeTruthy();
  });
});
