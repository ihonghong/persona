// @vitest-environment jsdom
import { act, createRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { currentLanguage, initI18n } from "../../i18n";
import { lineOfItem } from "../../lib/chat-search";
import { displayLines, type DisplayLine, type FeedItem } from "../../lib/feed";
import { splitBackgroundActivity } from "../../lib/quiet-activity";
import { reset } from "../../lib/store";
import { emptyTaskIndex } from "../../lib/tasks";
import { chatLines } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { groupAssistantLines, type BackgroundFoldLine } from "../assistant/Handoff";
import { ChatContext } from "./chat-context";
import { BackgroundFoldGroup, summarizeBackgroundGroup } from "./BackgroundFoldGroup";
import { forgetExpanded } from "./expanded";
import { forgetReveals, revealItem, undoReveals } from "./search-reveal";
import { VirtualTranscriptRows } from "./virtual/VirtualTranscriptRows";
import type { VirtualTranscriptController, VirtualTranscriptRow } from "./virtual/types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
window.matchMedia ??= ((media: string) => ({
  matches: false, media, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
})) as typeof window.matchMedia;

const at = (iso: string) => iso;
const supervisionInput = (id: string, seq: number, ts: string): Item => ({
  id, seq, ts, role: "user", kind: "text",
  // i18n-ignore: fixed synthetic supervision protocol marker
  text: '📋 督办：你派出去的任务有 1 个要你处理\n<persona-supervision level="triage" />\n这是 Persona 的督办消息\nInspect fictional task.',
  source: { kind: "supervision" },
});
const relayInput = (id: string, seq: number, ts: string, title = "Release desk"): Item => ({
  id, seq, ts, role: "user", kind: "text",
  text: `<persona-context kind="context" title="来自对话「${title}」" url="">\n这条消息不是用户本人发的，是 Persona 的另一段对话（side-1）用 conversation_send 发来的，第 1 跳（最多 3 跳）。\n按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 side-1；只是确认收到就不要回，免得两段对话来回发。\n</persona-context>\nFictional relay update.`,
  source: { kind: "conversation", conversation_id: "side-1", title },
});
const answer = (id: string, seq: number, ts: string, text: string): Item => ({
  id, seq, ts, role: "assistant", kind: "text", text,
});
const ownerMsg = (id: string, seq: number, ts: string, text: string): Item => ({
  id, seq, ts, role: "user", kind: "text", text, client_msg_id: `owner-${seq}`,
});

function buildFoldLines(items: Item[], opts: { live?: boolean } = {}): BackgroundFoldLine[] {
  return chatLines(items, { background: true, main: true, pushGrading: true, foldRoutineRelayReplies: true, live: opts.live })
    .filter((l): l is BackgroundFoldLine => l.kind === "supervision" && l.foldCategory !== undefined);
}

const origLang = currentLanguage();
let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("zh-Hans");
  forgetExpanded();
  forgetReveals();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  forgetExpanded();
  forgetReveals();
  reset();
  vi.useRealTimers();
  await initI18n(origLang);
});

function renderGroup(
  lines: readonly BackgroundFoldLine[],
  opts: { scope?: string; id?: string; feedByLine?: ReadonlyMap<string, readonly FeedItem[]> } = {},
) {
  const scope = opts.scope ?? "mac/s1:";
  const id = opts.id ?? lines[0]!.id;
  act(() => root.render(
    <ChatContext.Provider value={{ tasks: emptyTaskIndex(), subagents: [], scope }}>
      <BackgroundFoldGroup id={id} lines={lines} feedByLine={opts.feedByLine} mid="mac" sid="s1" expandFold={async () => {}} />
    </ChatContext.Provider>,
  ));
}

const toggleBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="background-fold-toggle"]')!;

describe("BackgroundFoldGroup", () => {
  const threeRoundItems: Item[] = [
    supervisionInput("s1-u#0", 1, at("2026-12-08T09:10:00Z")),
    { id: "s1-tu#0", seq: 2, ts: at("2026-12-08T09:10:02Z"), role: "assistant", kind: "tool_use", tool_use_id: "c1", tool_name: "Read", tool_input: { file_path: "/tmp/fictional.txt" } },
    { id: "s1-tr#0", seq: 3, ts: at("2026-12-08T09:10:03Z"), role: "user", kind: "tool_result", tool_use_id: "c1", text: "ok" },
    answer("s1-a#0", 4, at("2026-12-08T09:10:10Z"), "First supervision conclusion."),
    supervisionInput("s2-u#0", 5, at("2026-12-08T09:20:00Z")),
    answer("s2-a#0", 6, at("2026-12-08T09:20:05Z"), "Second supervision conclusion."),
    relayInput("r1-u#0", 7, at("2026-12-08T09:30:00Z")),
    answer("r1-a#0", 8, at("2026-12-08T09:30:12Z"), "Relay sync archived."),
  ];

  it("stays collapsed by default with zero expanded DOM nodes and restrained single-line summary", async () => {
    const foldLines = buildFoldLines(threeRoundItems);
    expect(foldLines).toHaveLength(3);
    const feed: FeedItem[] = [{ id: "f-routed", kind: "routed", conversation: "s1", at: at("2026-12-08T09:10:05Z"), body: { from: "assistant", text: "Routed internal note" } }];
    const split = splitBackgroundActivity(foldLines, feed);
    const feedByLine = new Map(split.activity.map((e) => [e.line.id, e.feed]));

    renderGroup(foldLines, { feedByLine });

    const btn = toggleBtn();
    expect(btn.getAttribute("aria-expanded")).toBe("false");
    expect(btn.className).toContain("touch-hit");
    expect(btn.className).toContain("pointer-coarse:min-h-11");
    expect(btn.className).toContain("text-ink-3");
    expect(btn.textContent).toContain("后台汇报 · 3 条（督办 2 · 对话同步 1）");
    expect(host.querySelector("[data-background-fold-body]")).toBeNull();
    expect(host.querySelector("[data-supervision]")).toBeNull();
    expect(host.textContent).not.toContain("First supervision conclusion.");
    expect(host.textContent).not.toContain("Relay sync archived.");
    expect(host.textContent).not.toContain("Routed internal note");

    // Single round and running round summaries + en/ja localization
    const single = buildFoldLines([relayInput("only-u#0", 1, at("2026-12-08T09:40:00Z")), answer("only-a#0", 2, at("2026-12-08T09:40:05Z"), "Done")]);
    expect(summarizeBackgroundGroup(single)).toBe("后台汇报 · 对话同步");
    const running = buildFoldLines([...threeRoundItems, relayInput("live-u#0", 9, at("2026-12-08T09:45:00Z"))], { live: true });
    expect(summarizeBackgroundGroup(running)).toBe("后台处理中 · 4 条汇报");
    renderGroup(running);
    expect(host.querySelector('[data-shape="arc"]')).not.toBeNull();

    await initI18n("en");
    expect(summarizeBackgroundGroup(foldLines)).toBe("Background reports · 3 (Supervision 2 · Conversation sync 1)");
    expect(summarizeBackgroundGroup(single)).toBe("Background report · Conversation sync");
    expect(summarizeBackgroundGroup(running)).toBe("Working in the background · 4 reports");

    await initI18n("ja");
    expect(summarizeBackgroundGroup(foldLines)).toBe("バックグラウンド報告 · 3件（進捗チェック 2 · 会話同期 1）");
    expect(summarizeBackgroundGroup(single)).toBe("バックグラウンド報告 · 会話同期");
    expect(summarizeBackgroundGroup(running)).toBe("バックグラウンド処理中 · 4件の報告");
  });

  it("shows that supervision has recorded progress when another segment starts in the same round", () => {
    const input = supervisionInput("input#0", 1, "2026-12-08T09:50:00Z");
    renderGroup(buildFoldLines([input], { live: true }));
    act(() => toggleBtn().click());
    const row = () => host.querySelector('[data-supervision="running"]');
    expect(row()?.textContent).toContain("正在后台处理…");

    renderGroup(buildFoldLines([
      input,
      answer("progress#0", 2, "2026-12-08T09:50:10Z", "The first check is complete."),
      { id: "wake#-1", seq: 3, ts: "2026-12-08T09:50:20Z", role: "system", kind: "notice", wake: true, text: "Background task updated" },
      { id: "t1#0", seq: 4, ts: "2026-12-08T09:50:21Z", role: "assistant", kind: "tool_use", tool_use_id: "running", tool_name: "Read" },
    ], { live: true }));

    expect(host.querySelectorAll("[data-supervision]")).toHaveLength(1);
    expect(row()?.textContent).toContain("已有进展");
    expect(row()?.textContent).not.toContain("The first check is complete.");
  });

  it("expands on click to reveal all rounds, feed cards and tool steps, then collapses cleanly on second click", async () => {
    vi.useFakeTimers();
    const foldLines = buildFoldLines(threeRoundItems);
    const feed: FeedItem[] = [{ id: "f-routed", kind: "routed", conversation: "s1", at: at("2026-12-08T09:10:05Z"), body: { from: "assistant", text: "Routed internal note" } }];
    const split = splitBackgroundActivity(foldLines, feed);
    const feedByLine = new Map(split.activity.map((e) => [e.line.id, e.feed]));

    renderGroup(foldLines, { feedByLine });
    act(() => toggleBtn().click());

    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");
    const body = host.querySelector("[data-background-fold-body]");
    expect(body).not.toBeNull();
    expect(host.querySelectorAll("[data-background-fold-item]")).toHaveLength(3);
    expect(host.querySelector('[data-activity-feed="routed"]')).not.toBeNull();

    // Open the first inner SupervisionLine to verify full reply and collapsed tool steps (2.3 rule preserved)
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-supervision] > button")!.click();
      await vi.dynamicImportSettled();
    });
    expect(host.querySelector("[data-answer]")?.textContent).toBe("First supervision conclusion.");
    expect(host.querySelector('[data-work-group] > button')?.getAttribute("aria-expanded")).toBe("false");

    // Second click collapses and lazy body unmounts after Collapse settles
    act(() => toggleBtn().click());
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("false");
    act(() => { vi.advanceTimersByTime(500); });
    expect(host.querySelector("[data-background-fold-body]")).toBeNull();
  });

  it("shows readable one-line outcomes and reserves accent mentions for supervision roles", () => {
    const time = at("2026-12-08T09:30:00Z");
    const lines = buildFoldLines([
      supervisionInput("s1-u#0", 1, time),
      { id: "s1-tu#0", seq: 2, role: "assistant", kind: "tool_use", tool_use_id: "c1", tool_name: "supervision_finish", tool_input: { visibility: "silent", summary: "**Recorded** [PR #42](https://example.com/pull/42)" } },
      { id: "s1-tr#0", seq: 3, role: "user", kind: "tool_result", tool_use_id: "c1", text: '{"visibility":"silent"}' },
      supervisionInput("s2-u#0", 4, time),
      { id: "s2-tu#0", seq: 5, role: "assistant", kind: "tool_use", tool_use_id: "c2", tool_name: "task_review", tool_input: { verdict: "accepted" } },
      { id: "s2-tr#0", seq: 6, role: "user", kind: "tool_result", tool_use_id: "c2", text: '{"background":true,"task_title":"Release notes"}' },
      { id: "n-u#0", seq: 7, role: "user", kind: "text", text: "Internal notice", source: { kind: "notice", title: "Persona" } },
      answer("n-a#0", 8, time, "**Update published.**"),
    ]);
    expect(lines).toHaveLength(3);
    renderGroup(lines);
    expect(toggleBtn().textContent).toContain("后台汇报 · 3 条（督办 2 · 任务通知 1）");
    act(() => toggleBtn().click());

    const headers = [...host.querySelectorAll<HTMLButtonElement>("[data-supervision] > button")];
    expect(headers.map((row) => row.textContent)).toEqual([
      "@督办巡检 · Recorded PR #42", "@督办巡检 · 已验收：Release notes", "任务通知 · Update published.",
    ]);
    expect(headers.every((row) => row.classList.contains("pointer-coarse:min-h-11"))).toBe(true);
    expect(headers[0].querySelector("span.bg-accent-tint")?.textContent).toBe("@督办巡检");
    expect(headers[2].querySelector("span.bg-inset")?.textContent).toBe("任务通知");
    expect(host.textContent).not.toContain("@Persona");
    expect(host.querySelector("[data-supervision-trace]")).toBeNull();
  });

  it("mounts an offscreen group for a reveal issued before the window mounts and releases each member pin separately", async () => {
    const lines = buildFoldLines(threeRoundItems);
    const owner = lineOfItem(lines, threeRoundItems, "r1-a#0");
    expect(owner).toBe(lines[2]!.id);
    const controller = createRef<VirtualTranscriptController>();
    const rows: VirtualTranscriptRow[] = Array.from({ length: 60 }, (_, i) => ({ key: String(i), estimate: 120, node: null }));
    const id = lines[0]!.id;
    rows[30] = {
      key: id, members: lines, kind: "background_group",
      node: <BackgroundFoldGroup id={id} lines={lines} mid="mac" sid="s1" expandFold={async () => {}} />,
    };
    const scope = "mac/s1:";
    const draw = (revealLineId?: string) => root.render(
      <ChatContext.Provider value={{ tasks: emptyTaskIndex(), subagents: [], scope }}>
        <VirtualTranscriptRows rows={rows} scroller={host} controllerRef={controller}
          measurements={{ sessionKey: "mac/s1", widthBucket: 20 }} revealLineId={revealLineId} />
      </ChatContext.Provider>,
    );
    revealItem(scope, "r1-a#0");
    await act(async () => draw(owner));
    await act(async () => { await vi.dynamicImportSettled(); });
    const virtual = controller.current!;
    expect(lines.map((line) => virtual.indexOfLine(line.id))).toEqual([30, 30, 30]);
    expect(virtual.offsetOfLine(owner!)).toBeGreaterThan(0);
    expect(virtual.mountedElement(owner!)).toBe(virtual.mountedElement(id));
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector(`[data-line="${owner}"]`)?.textContent).toContain("Relay sync archived.");
    await act(async () => { undoReveals(); draw(); });
    // Expanded controls retain their own pin until the observer sees the disclosure close.
    await act(async () => { await new Promise(requestAnimationFrame); });
    expect(host.querySelector("[data-background-fold-group]")).toBeNull();
    await act(async () => virtual.pinLine(lines[1]!.id));
    expect(virtual.isMounted(owner!)).toBe(true);
    await act(async () => { virtual.pinLine(owner!); virtual.unpinLine(lines[1]!.id); });
    expect(virtual.isMounted(id)).toBe(true);
    await act(async () => virtual.unpinLine(owner!));
    expect(virtual.isMounted(id)).toBe(false);
  });

  it("auto-expands via useReveal on in-chat search hit and closes on undoReveals", async () => {
    const foldLines = buildFoldLines(threeRoundItems);
    renderGroup(foldLines, { scope: "mac/s1:" });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("false");

    // Different scope must not expand this group
    act(() => { revealItem("mac/other:", "r1-a#0"); });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("false");

    // Matching scope + hidden item id opens group and inner SupervisionLine
    await act(async () => {
      revealItem("mac/s1:", "r1-a#0");
      await vi.dynamicImportSettled();
    });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-background-fold-body]")).not.toBeNull();
    expect(host.textContent).toContain("Relay sync archived.");

    // undoReveals closes it back
    act(() => { undoReveals(); });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("false");
  });

  it("isolates expansion state per scope and guards against ABA session-switch and unmount races", async () => {
    const foldLines = buildFoldLines(threeRoundItems);
    const id = foldLines[0]!.id;

    // Open in session A via user click
    renderGroup(foldLines, { scope: "mac/sessionA:", id });
    act(() => toggleBtn().click());
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");

    // Switch to session B with identical group id -> must be collapsed (zero cross-session leak)
    renderGroup(foldLines, { scope: "mac/sessionB:", id });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("false");

    // Trigger reveal in session B -> opens B and registers undo bound to B's generation
    await act(async () => {
      revealItem("mac/sessionB:", "s1-a#0");
      await vi.dynamicImportSettled();
    });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");

    // ABA switch: B -> A -> B (without calling undoReveals in between)
    renderGroup(foldLines, { scope: "mac/sessionA:", id });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");
    renderGroup(foldLines, { scope: "mac/sessionB:", id });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");

    // Firing the stale undo from the earlier B mount must NOT clobber the re-entered B generation
    act(() => { undoReveals(); });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");

    // Unmount cleanup: reveal on fresh scope C, unmount, then fire undoReveals -> no error and no state clobber
    renderGroup(foldLines, { scope: "mac/sessionC:", id });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("false");
    await act(async () => {
      revealItem("mac/sessionC:", "s1-a#0");
      await vi.dynamicImportSettled();
    });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");
    await act(async () => root.unmount());
    expect(() => act(() => { undoReveals(); })).not.toThrow();
    // Re-create root and verify C stayed true (unmounted undo did not mutate C's persisted state)
    root = createRoot(host);
    renderGroup(foldLines, { scope: "mac/sessionC:", id });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");
  });
});

describe("groupAssistantLines background coalescing across empty day dividers", () => {
  it("merges consecutive background rounds across an empty calendar day without leaving an orphan day divider", () => {
    const items: Item[] = [
      ownerMsg("u1#0", 1, at("2026-11-01T10:00:00Z"), "Day 1 request"),
      answer("a1#0", 2, at("2026-11-01T10:00:10Z"), "Day 1 reply"),
      supervisionInput("bg1#0", 3, at("2026-11-01T15:00:00Z")),
      answer("bg1-a#0", 4, at("2026-11-01T15:00:10Z"), "Bg 1"),
      relayInput("bg2#0", 5, at("2026-11-02T10:00:00Z")),
      answer("bg2-a#0", 6, at("2026-11-02T10:00:10Z"), "Bg 2"),
      ownerMsg("u2#0", 7, at("2026-11-03T10:00:00Z"), "Day 3 request"),
      answer("a2#0", 8, at("2026-11-03T10:00:10Z"), "Day 3 reply"),
    ];
    const lines = chatLines(items, { background: true, main: true, pushGrading: true, foldRoutineRelayReplies: true });
    const disp = displayLines(lines, []);
    const grouped = groupAssistantLines(disp);
    expect(grouped.map((g) => (g.kind === "day" ? g.id : g.kind === "background_group" ? `bg:${g.lines.length}` : g.kind))).toEqual([
      "day-2026-11-01",
      "chat",
      "bg:2",
      "day-2026-11-03",
      "chat",
    ]);
  });

  it("preserves the bridged day divider when visible owner content follows on that same day", () => {
    const items: Item[] = [
      ownerMsg("u1#0", 1, at("2026-11-01T10:00:00Z"), "Day 1 request"),
      answer("a1#0", 2, at("2026-11-01T10:00:10Z"), "Day 1 reply"),
      supervisionInput("bg1#0", 3, at("2026-11-01T15:00:00Z")),
      answer("bg1-a#0", 4, at("2026-11-01T15:00:10Z"), "Bg 1"),
      relayInput("bg2#0", 5, at("2026-11-02T08:00:00Z")),
      answer("bg2-a#0", 6, at("2026-11-02T08:00:10Z"), "Bg 2"),
      ownerMsg("u2#0", 7, at("2026-11-02T10:00:00Z"), "Day 2 request"),
      answer("a2#0", 8, at("2026-11-02T10:00:10Z"), "Day 2 reply"),
    ];
    const lines = chatLines(items, { background: true, main: true, pushGrading: true, foldRoutineRelayReplies: true });
    const grouped = groupAssistantLines(displayLines(lines, []));
    expect(grouped.map((g) => (g.kind === "day" ? g.id : g.kind === "background_group" ? `bg:${g.lines.length}` : g.kind))).toEqual([
      "day-2026-11-01",
      "chat",
      "bg:2",
      "day-2026-11-02",
      "chat",
    ]);
  });

  it("drops a trailing empty day divider after coalesced tail background rounds and splits on visible cards", () => {
    const items: Item[] = [
      supervisionInput("bg1#0", 1, at("2026-11-01T15:00:00Z")),
      answer("bg1-a#0", 2, at("2026-11-01T15:00:10Z"), "Bg 1"),
      relayInput("bg2#0", 3, at("2026-11-02T09:00:00Z")),
      answer("bg2-a#0", 4, at("2026-11-02T09:00:10Z"), "Bg 2"),
    ];
    const lines = chatLines(items, { background: true, main: true, pushGrading: true, foldRoutineRelayReplies: true });
    const grouped = groupAssistantLines(displayLines(lines, []));
    expect(grouped.map((g) => (g.kind === "day" ? g.id : g.kind === "background_group" ? `bg:${g.lines.length}` : g.kind))).toEqual([
      "day-2026-11-01",
      "bg:2",
    ]);

    // A visible decision/message feed card between background rounds keeps two distinct groups
    const card: FeedItem = { id: "card-1", conversation: "s1", at: at("2026-11-01T18:00:00Z"), kind: "message", body: { text: "Needs decision" } };
    const splitByCard = groupAssistantLines(displayLines(lines, [card]));
    expect(splitByCard.filter((g) => g.kind === "background_group")).toHaveLength(2);

    // Legacy supervision lines without foldCategory stay ordinary chat rows
    const legacy = chatLines([supervisionInput("leg#0", 1, at("2026-11-01T15:00:00Z")), answer("leg-a#0", 2, at("2026-11-01T15:00:10Z"), "Ok")], { main: false });
    const legacyDisp: DisplayLine[] = [{ kind: "chat", id: legacy[0]!.id, line: legacy[0]! }];
    expect(groupAssistantLines(legacyDisp)).toEqual(legacyDisp);
  });
});
