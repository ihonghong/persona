// @vitest-environment jsdom
// Regression suite covering ChatView's single-owner scroll FSM, jump-to-latest under streaming,
// deferred window mount suppression, scrollbar hit-testing & blur guards, suppressAutoEarlier,
// and one-shot ?at= lifecycle across locales.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { currentLanguage, initI18n, type Lang } from "../../i18n";
import { jumpLabel } from "../../lib/disclosure";
import type { Item, Session } from "../../lib/types";

const state = vi.hoisted(() => {
  const resizeCallbacks: Array<(entries: ResizeObserverEntry[]) => void> = [];
  const ioInstances: Array<{
    callback: IntersectionObserverCallback;
    observed: Set<Element>;
  }> = [];
  return {
    fine: true,
    reducedMotion: false,
    resizeCallbacks,
    ioInstances,
  };
});

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.CSS ??= { escape: (s: string) => s.replace(/["\\]/g, "\\$&") };
  g.matchMedia = (q: string) => ({
    get matches() {
      if (q.includes("prefers-reduced-motion")) return state.reducedMotion;
      if (q.includes("pointer: fine")) return state.fine;
      return false;
    },
    addEventListener() {},
    removeEventListener() {},
  });
  g.ResizeObserver = class {
    constructor(cb: (entries: ResizeObserverEntry[]) => void) {
      state.resizeCallbacks.push(cb);
    }
    observe() {}
    unobserve() {}
    disconnect() {}
  };
  g.IntersectionObserver = class {
    observed = new Set<Element>();
    constructor(cb: IntersectionObserverCallback) {
      state.ioInstances.push({ callback: cb, observed: this.observed });
    }
    observe(el: Element) {
      this.observed.add(el);
    }
    unobserve(el: Element) {
      this.observed.delete(el);
    }
    disconnect() {
      this.observed.clear();
    }
    takeRecords() {
      return [];
    }
  };
});

const transcript = vi.hoisted(() => ({
  items: [] as Item[],
  history: "h1" as string | undefined,
  replaceEpoch: 0,
  reconcileEpoch: 0,
  pageEpoch: 0,
  liveUpdatedAfterPage: false,
  replacing: false,
  loading: false,
  firstRead: true,
  partial: false,
  error: "",
  hasMore: false,
  loadingEarlier: false,
  earlierPage: undefined as symbol | undefined,
  streaming: "",
  notLive: false,
  loadEarlier: (() => Promise.resolve(undefined)) as () => Promise<symbol | undefined>,
  expandFold: (() => Promise.resolve(false)) as () => Promise<boolean>,
  reload: () => {},
}));

vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("./NavRail", async (orig) => ({
  ...(await orig<typeof import("./NavRail")>()),
  NavRail: () => null,
}));
vi.mock("../../lib/panel", async (orig) => ({
  ...(await orig<typeof import("../../lib/panel")>()),
  usePanel: () => null,
}));
vi.mock("../assistant/Persona", () => ({
  usePersona: () => ({ name: "Persona" }),
}));

import { applyCompleteSessions, reset } from "../../lib/store";
import { navigate, useRoute } from "../../lib/router";
import { addQuote, setQuotes } from "../../lib/drafts";
import { jumpToComment } from "../../lib/comment-marks";
import { t } from "../../i18n";

const { ChatView } = await import("./ChatView");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let size = { scrollHeight: 0, clientHeight: 0, clientWidth: 1424, offsetWidth: 1440 };
let top = 0;
let scrollWrites: number[] = [];
let initialLang: Lang;

const row = {
  machine_id: "mac",
  session_id: "s1",
  title: "Main",
  cwd: "/code",
  status: "idle",
  state: "idle",
} as Session;

const baseItems: Item[] = [
  { id: "u1#0", seq: 1, ts: "2026-11-21T08:00:00Z", role: "user", kind: "text", text: "first question" },
  { id: "a1#0", seq: 2, ts: "2026-11-21T08:00:10Z", role: "assistant", kind: "text", text: "first answer" },
  { id: "u2#0", seq: 3, ts: "2026-11-21T08:01:00Z", role: "user", kind: "text", text: "latest question" },
  { id: "a2#0", seq: 4, ts: "2026-11-21T08:01:10Z", role: "assistant", kind: "text", text: "latest answer" },
];

beforeEach(() => {
  initialLang = currentLanguage();
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "performance"] });
  localStorage.clear();
  window.history.replaceState(null, "", "/s/mac/s1");
  state.fine = true;
  state.reducedMotion = false;
  state.resizeCallbacks.length = 0;
  state.ioInstances.length = 0;
  scrollWrites = [];
  top = 0;
  size = { scrollHeight: 4000, clientHeight: 800, clientWidth: 1424, offsetWidth: 1440 };

  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) =>
    window.setTimeout(() => cb(performance.now()), 16),
  );
  vi.stubGlobal("cancelAnimationFrame", (id: number) => clearTimeout(id));
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({})));
  Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, value: () => {} });

  vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(() => size.scrollHeight);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockImplementation(() => size.clientHeight);
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockImplementation(() => size.clientWidth);
  vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockImplementation(() => size.offsetWidth);
  vi.spyOn(HTMLElement.prototype, "scrollTop", "get").mockImplementation(() => top);
  vi.spyOn(HTMLElement.prototype, "scrollTop", "set").mockImplementation((v: number) => {
    const clamped = Math.max(0, Math.min(v, Math.max(0, size.scrollHeight - size.clientHeight)));
    top = clamped;
    scrollWrites.push(clamped);
  });

  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  setQuotes("mac/s1", []);
  reset();
  window.history.replaceState(null, "", "/");
  Reflect.deleteProperty(HTMLElement.prototype, "scrollIntoView");
  vi.restoreAllMocks();
  vi.clearAllTimers();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  if (currentLanguage() !== initialLang) {
    await initI18n(initialLang);
  }
});

describe("ChatView scroll FSM regression guards", () => {
  const render = (landAt?: string) =>
    act(() => root.render(<ChatView mid="mac" sid="s1" landAt={landAt} inPage />));

  const setupOpened = (extra: Partial<typeof transcript> = {}, landAt?: string) => {
    Object.assign(transcript, {
      items: [],
      history: "h1",
      replaceEpoch: 0,
      reconcileEpoch: 0,
      replacing: false,
      loading: true,
      firstRead: true,
      hasMore: false,
      loadingEarlier: false,
      earlierPage: undefined,
      streaming: "",
      loadEarlier: vi.fn(async () => undefined),
      ...extra,
    });
    act(() => applyCompleteSessions([row]));
    render(landAt);
    Object.assign(transcript, { items: extra.items ?? baseItems, loading: false });
    render(landAt);
    const sc = host.querySelector<HTMLElement>("[data-chat-scroll]")!;
    vi.spyOn(sc, "getBoundingClientRect").mockReturnValue({
      left: 0,
      right: 1440,
      top: 0,
      bottom: 800,
      width: 1440,
      height: 800,
      x: 0,
      y: 0,
      toJSON() {},
    } as DOMRect);
    act(() => sc.dispatchEvent(new Event("scroll")));
    return sc;
  };

  it("completes toEnd() monotonically without pinEnd vs glide thrashing or loadEarlier calls while streaming", async () => {
    const loadEarlier = vi.fn(async () => undefined);
    const sc = setupOpened({ hasMore: true, loadEarlier });
    expect(sc.scrollTop).toBe(3200);

    // Reader wheels up near the top (< 300px) so loadEarlierNearTop would trigger if unguarded.
    act(() => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
    });
    top = 120;
    act(() => sc.dispatchEvent(new Event("scroll")));
    expect(loadEarlier).toHaveBeenCalledTimes(1);
    loadEarlier.mockClear();

    const pill = host.querySelector<HTMLButtonElement>("[data-jump-pill]")!;
    expect(pill).toBeTruthy();

    // Reading has started preloading the glide. Finish that import before advancing the animation's fake clock.
    await act(async () => { await import("./glide"); });
    scrollWrites = [];
    act(() => pill.click());

    // Stream deltas and grow height every 32ms while jump animation is in flight.
    for (let step = 1; step <= 10; step++) {
      size = { ...size, scrollHeight: 4000 + step * 30 };
      Object.assign(transcript, { streaming: `streaming chunk ${step}` });
      render();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(32);
      });
    }
    // Never reversed upward mid-glide and never fired loadEarlier on departure from top.
    expect(scrollWrites.length).toBeGreaterThanOrEqual(2);
    for (let i = 1; i < scrollWrites.length; i++) {
      expect(scrollWrites[i]!).toBeGreaterThanOrEqual(scrollWrites[i - 1]! - 0.5);
    }
    expect(top).toBe(4300 - 800);
    expect(loadEarlier).not.toHaveBeenCalled();
    expect(host.querySelector("[data-jump-pill]")).toBeNull();
  });

  it("virtualizes a long chat: only the window's exchanges are in the DOM, and a jump to the end mounts no intermediate ones", async () => {
    const longItems: Item[] = Array.from({ length: 44 }, (_, i) => [
      { id: `lu${i}#0`, seq: i * 2 + 1, ts: "2026-11-21T08:00:00Z", role: "user", kind: "text", text: `Prompt ${i}` } as Item,
      { id: `la${i}#0`, seq: i * 2 + 2, ts: "2026-11-21T08:00:05Z", role: "assistant", kind: "text", text: `Reply ${i}` } as Item,
    ]).flat();
    size = { scrollHeight: 24_000, clientHeight: 800, clientWidth: 1424, offsetWidth: 1440 };
    const sc = setupOpened({ items: longItems });
    await act(async () => { await vi.dynamicImportSettled(); });

    const mountedRows = () => [...sc.querySelectorAll<HTMLElement>("[data-virtual-row]")].map((el) => el.dataset.line);
    expect(sc.querySelectorAll("[data-segment-placeholder]")).toHaveLength(0);
    expect(host.querySelector("[data-virtual-transcript]")).not.toBeNull();
    const initial = mountedRows();
    expect(initial.length).toBeGreaterThan(0);
    expect(initial.length).toBeLessThan(90);
    expect(initial).not.toContain("seg:lu0#0");
    expect(initial).toContain("seg:lu43#0");

    act(() => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
    });
    top = 150;
    act(() => sc.dispatchEvent(new Event("scroll")));

    const pill = host.querySelector<HTMLButtonElement>("[data-jump-pill]")!;
    act(() => pill.click());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(400);
    });
    // the browser fires scroll events for the glide's scrollTop writes
    act(() => sc.dispatchEvent(new Event("scroll")));
    act(() => sc.dispatchEvent(new Event("scroll")));

    const landed = mountedRows();
    expect(landed).toContain("seg:lu43#0");
    expect(landed).not.toContain("seg:lu0#0");
    expect(landed.length).toBeLessThan(90);
    expect(top).toBe(24_000 - 800);
  });

  it("ignores wide side-margin pointerdown, blur, and buttons:0 pointermove on uncompensated upward scroll, while real buttons:1 scrollbar drag detaches", async () => {
    const sc = setupOpened({ hasMore: true });

    // 1. Click in the wide empty margin next to the centered max-w-(--chat-stream-max) transcript (outside scrollbar track).
    act(() => {
      sc.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, clientX: 120, buttons: 1 }));
    });
    top = 2500;
    act(() => sc.dispatchEvent(new Event("scroll")));
    expect(host.querySelector("[data-jump-pill]")).toBeNull();

    // 2. Scrollbar press followed by window blur + uncompensated upward scroll (gap=200 > REPIN_AT_BOTTOM): must stay pinned.
    act(() => {
      sc.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, clientX: 1432, buttons: 1 }));
      window.dispatchEvent(new Event("blur"));
    });
    size = { ...size, scrollHeight: 3500 };
    top = 2500; // gap = 3500 - 2500 - 800 = 200
    act(() => sc.dispatchEvent(new Event("scroll")));
    expect(host.querySelector("[data-jump-pill]")).toBeNull();

    size = { ...size, scrollHeight: 4200 };
    for (const cb of state.resizeCallbacks) {
      act(() => cb([]));
    }
    expect(sc.scrollTop).toBe(4200 - 800);

    // 3. Scrollbar press followed by pointermove with buttons: 0 + uncompensated upward scroll: must stay pinned.
    act(() => {
      sc.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, clientX: 1432, buttons: 1 }));
      window.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, buttons: 0 }));
    });
    top = 2500;
    act(() => sc.dispatchEvent(new Event("scroll")));
    expect(host.querySelector("[data-jump-pill]")).toBeNull();
    size = { ...size, scrollHeight: 4400 };
    for (const cb of state.resizeCallbacks) {
      act(() => cb([]));
    }
    expect(sc.scrollTop).toBe(4400 - 800);

    // 4. Real active scrollbar drag (buttons: 1 without blur/pointerup) + upward scroll past dead zone & REPIN_AT_BOTTOM: MUST detach!
    act(() => {
      sc.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, clientX: 1432, buttons: 1 }));
    });
    top = 2500;
    act(() => sc.dispatchEvent(new Event("scroll")));
    expect(host.querySelector("[data-jump-pill]")).not.toBeNull();
    size = { ...size, scrollHeight: 4600 };
    for (const cb of state.resizeCallbacks) {
      act(() => cb([]));
    }
    expect(sc.scrollTop).toBe(2500);
  });

  it("recycles a long chat's exchanges while scrolling up and back down, keeping the live turn pinned", async () => {
    const longItems: Item[] = Array.from({ length: 44 }, (_, i) => [
      { id: `lu${i}#0`, seq: i * 2 + 1, ts: "2026-11-21T08:00:00Z", role: "user", kind: "text", text: `Prompt ${i}` } as Item,
      { id: `la${i}#0`, seq: i * 2 + 2, ts: "2026-11-21T08:00:05Z", role: "assistant", kind: "text", text: `Reply ${i}` } as Item,
    ]).flat();
    size = { scrollHeight: 24_000, clientHeight: 800, clientWidth: 1424, offsetWidth: 1440 };
    const sc = setupOpened({ items: longItems });
    await act(async () => { await vi.dynamicImportSettled(); });
    const mountedRows = () => [...sc.querySelectorAll<HTMLElement>("[data-virtual-row]")].map((el) => el.dataset.line);

    expect(mountedRows()).toContain("seg:lu43#0");
    expect(mountedRows()).not.toContain("seg:lu0#0");

    act(() => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
    });
    top = 150;
    act(() => sc.dispatchEvent(new Event("scroll")));
    const atTop = mountedRows();
    expect(atTop).toContain("seg:lu0#0");
    expect(atTop).not.toContain("seg:lu20#0");
    expect(atTop).not.toContain("seg:lu43#0");

    // back down: the pill returns; the end mounts again
    act(() => sc.dispatchEvent(new WheelEvent("wheel", { deltaY: 240, bubbles: true })));
    top = 24_000 - 800;
    act(() => sc.dispatchEvent(new Event("scroll")));
    await act(async () => vi.advanceTimersByTimeAsync(32));
    expect(mountedRows()).toContain("seg:lu43#0");
    expect(mountedRows()).not.toContain("seg:lu0#0");
  });

  it("clears disclosure anchor and UNFOLD_PAUSE timer on toEnd() and resets scrollMode cleanly on cancelNavigation/deliver/historyRewritten", async () => {
    const sc = setupOpened({ hasMore: true });

    // 1. Click a disclosure button inside scroller while at bottom; height grows so gap > 100 after UNFOLD_PAUSE -> JumpPill appears while anchor is still active.
    const btn = document.createElement("button");
    btn.setAttribute("aria-expanded", "false");
    btn.textContent = "Details";
    sc.append(btn);
    vi.spyOn(btn, "getBoundingClientRect").mockReturnValue({
      top: 300, bottom: 330, left: 0, right: 200, width: 200, height: 30, x: 0, y: 300, toJSON() {},
    } as DOMRect);
    act(() => {
      btn.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    size = { ...size, scrollHeight: 5000 };
    await act(async () => {
      await vi.advanceTimersByTimeAsync(320);
    });
    expect(host.querySelector("[data-jump-pill]")).not.toBeNull();

    // Click JumpPill while anchor.current is still alive: must clear anchor.current so ResizeObserver stays at bottom.
    act(() => host.querySelector<HTMLButtonElement>("[data-jump-pill]")!.click());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });
    expect(top).toBe(5000 - 800);

    // ResizeObserver tick after landing must stay at bottom (not pulled back up to btn).
    vi.spyOn(btn, "getBoundingClientRect").mockReturnValue({
      top: 100, bottom: 130, left: 0, right: 200, width: 200, height: 30, x: 0, y: 100, toJSON() {},
    } as DOMRect);
    for (const cb of state.resizeCallbacks) {
      act(() => cb([]));
    }
    expect(top).toBe(5000 - 800);

    // Clicking disclosure while at bottom and calling deliver() within < 300ms cancels UNFOLD_PAUSE resume timer too.
    act(() => {
      btn.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    size = { ...size, scrollHeight: 5200 };
    const boxQuick = host.querySelector("textarea")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(boxQuick, "Quick send");
      boxQuick.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.send")}"]`)!.click();
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(400);
    });
    for (const cb of state.resizeCallbacks) {
      act(() => cb([]));
    }
    expect(top).toBe(5200 - 800);
    expect(host.querySelector("[data-jump-pill]")).toBeNull();

    // 2. Interrupting toEnd() mid-glide via backToOrigin/cancelNavigation or deliver must not leave scrollMode stuck in jumping_to_end.
    act(() => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
    });
    top = 1200;
    act(() => sc.dispatchEvent(new Event("scroll")));
    act(() => host.querySelector<HTMLButtonElement>("[data-jump-pill]")!.click());

    // Send message mid-glide: deliver() calls cancelNavigation() + follow(true), pinning cleanly to bottom.
    const box = host.querySelector("textarea")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, "Send mid-glide");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.send")}"]`)!.click();
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(300);
    });
    expect(host.querySelector("[data-jump-pill]")).toBeNull();
    size = { ...size, scrollHeight: 5400 };
    for (const cb of state.resizeCallbacks) {
      act(() => cb([]));
    }
    expect(top).toBe(5400 - 800);

    // 3. History rewrite mid-glide also stops active glide cleanly.
    act(() => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
    });
    top = 1000;
    act(() => sc.dispatchEvent(new Event("scroll")));
    act(() => host.querySelector<HTMLButtonElement>("[data-jump-pill]")!.click());
    size = { ...size, scrollHeight: 3600 };
    Object.assign(transcript, { history: "h2", replaceEpoch: 1 });
    render();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(400);
    });
    expect(top).toBe(3600 - 800);
  });

  it("preserves kept.current.place against first.current bypass and cancels its 4s late timer on manual scroll", async () => {
    window.history.replaceState({ chatPlace: { end: false, line: "missing-line", offset: 24 } }, "", "/persona/s1");
    Object.assign(transcript, {
      items: [],
      history: "h1",
      replaceEpoch: 0,
      reconcileEpoch: 0,
      replacing: false,
      loading: true,
      firstRead: true,
      hasMore: false,
      loadingEarlier: false,
      streaming: "",
      loadEarlier: vi.fn(async () => undefined),
    });
    act(() => applyCompleteSessions([row]));
    act(() => root.render(<ChatView mid="mac" sid="s1" assistant inPage />));
    Object.assign(transcript, { items: baseItems, loading: false });
    act(() => root.render(<ChatView mid="mac" sid="s1" assistant inPage />));

    // Must NOT snap to bottom (3200) via first.current while waiting for missing kept line.
    const sc = host.querySelector<HTMLElement>("[data-chat-scroll]")!;
    expect(sc.scrollTop).toBe(0);
    expect(host.querySelector("[data-jump-pill]")).not.toBeNull();

    // User manually scrolls within 4s: late timer must be cancelled so 4s later does not snap to bottom.
    act(() => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
    });
    top = 420;
    act(() => sc.dispatchEvent(new Event("scroll")));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5000);
    });
    expect(sc.scrollTop).toBe(420);
    expect(host.querySelector("[data-jump-pill]")).not.toBeNull();
  });

  it("prevents cross-navigation ?at= clobber, re-triggers same ?at= via syncRouteAfterReplace, aborts on jump, and guards short-chat landing_target", async () => {
    // 1. Cross-navigation no-clobber: chat-1?at=u1#0 has async loadEarlier in flight; switch to chat-2?at=u9#0 before it resolves.
    let resolveEarlier!: (p: symbol | undefined) => void;
    const loadEarlierPending = vi.fn(() => new Promise<symbol | undefined>((resolve) => { resolveEarlier = resolve; }));
    window.history.replaceState(null, "", "/s/mac/s1?at=u1%230");
    Object.assign(transcript, {
      items: [baseItems[2]!, baseItems[3]!],
      history: "h1",
      replaceEpoch: 0,
      reconcileEpoch: 0,
      replacing: false,
      loading: false,
      firstRead: true,
      hasMore: true,
      loadingEarlier: false,
      streaming: "",
      loadEarlier: loadEarlierPending,
    });
    act(() => applyCompleteSessions([row, { ...row, session_id: "s2", title: "Second" }]));
    act(() => root.render(<ChatView mid="mac" sid="s1" landAt="u1#0" inPage />));
    await act(async () => {
      await vi.dynamicImportSettled();
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(loadEarlierPending).toHaveBeenCalledTimes(1);

    // Switch to s2?at=u9#0 before s1's loadEarlier resolves.
    window.history.replaceState(null, "", "/s/mac/s2?at=u9%230");
    Object.assign(transcript, { items: baseItems, hasMore: false, loadEarlier: vi.fn(async () => undefined) });
    act(() => root.render(<ChatView mid="mac" sid="s2" landAt="u9#0" inPage />));
    await act(async () => {
      resolveEarlier(undefined);
      await vi.advanceTimersByTimeAsync(200);
    });
    // s1's aborted landing must NOT strip ?at=u9#0 from s2 (though s2 itself consumes its own ?at= if landed; here u9#0 isn't in items yet or wait — s2 has u9#0 missing so s2's own landMessage finishes and strips u9#0 unless s2 is still loading!).
    // Test with s2 still loading so s2 hasn't finished yet!
    window.history.replaceState(null, "", "/s/mac/s1?at=u1%230");
    Object.assign(transcript, { items: [baseItems[2]!, baseItems[3]!], loading: false, hasMore: true, loadEarlier: loadEarlierPending });
    act(() => root.render(<ChatView mid="mac" sid="s1" landAt="u1#0" inPage />));
    await act(async () => {
      await vi.dynamicImportSettled();
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(loadEarlierPending).toHaveBeenCalledTimes(2);
    window.history.replaceState(null, "", "/s/mac/s2?at=u9%230");
    Object.assign(transcript, { items: [], loading: true, hasMore: false });
    act(() => root.render(<ChatView mid="mac" sid="s2" landAt="u9#0" inPage />));
    await act(async () => {
      resolveEarlier(undefined);
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(window.location.search).toBe("?at=u9%230");

    // 2. Abort in-flight ?at= landing when user clicks JumpPill mid-paging.
    window.history.replaceState(null, "", "/s/mac/s1?at=u1%230");
    let resolveAbortable!: (p: symbol | undefined) => void;
    const abortableLoad = vi.fn(() => new Promise<symbol | undefined>((resolve) => { resolveAbortable = resolve; }));
    const sc = setupOpened({ items: [baseItems[2]!, baseItems[3]!], hasMore: true, loadEarlier: abortableLoad }, "u1#0");
    await act(async () => {
      await vi.dynamicImportSettled();
      await vi.advanceTimersByTimeAsync(50);
    });
    act(() => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
    });
    top = 200;
    act(() => sc.dispatchEvent(new Event("scroll")));
    act(() => host.querySelector<HTMLButtonElement>("[data-jump-pill]")!.click());
    await act(async () => {
      Object.assign(transcript, { items: baseItems, hasMore: false });
      resolveAbortable(Symbol("page"));
      await vi.advanceTimersByTimeAsync(400);
    });
    expect(host.querySelector("[data-search-hit]")).toBeNull();
    expect(top).toBe(4000 - 800);

    // 3. Same-?at= re-navigation via useRoute() + syncRouteAfterReplace().
    function RoutedChat() {
      const r = useRoute();
      return <ChatView mid="mac" sid="s1" landAt={r.name === "session" ? r.at : undefined} inPage />;
    }
    window.history.replaceState(null, "", "/s/mac/s1?at=u1%230");
    Object.assign(transcript, { items: baseItems, loading: false, hasMore: false });
    act(() => root.render(<RoutedChat />));
    await act(async () => {
      await vi.dynamicImportSettled();
      await vi.advanceTimersByTimeAsync(400);
    });
    expect(window.location.search).toBe("");
    expect(host.querySelector("[data-search-hit]")).not.toBeNull();

    // Jump away, then navigate to the exact same ?at=u1#0 again: must re-trigger landing!
    act(() => host.querySelector<HTMLButtonElement>("[data-jump-pill]")!.click());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(400);
    });
    expect(host.querySelector("[data-jump-pill]")).toBeNull();

    act(() => {
      navigate({ name: "session", mid: "mac", sid: "s1", at: "u1#0" });
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(400);
    });
    expect(host.querySelector("[data-jump-pill]")).not.toBeNull();
    expect(window.location.search).toBe("");

    // 4. Short-chat (fitsViewport) ?at= landing protects landing_target against loadEarlierNearTop / onScroll auto-follow.
    size = { scrollHeight: 400, clientHeight: 800, clientWidth: 1424, offsetWidth: 1440 };
    top = 0;
    window.history.replaceState(null, "", "/s/mac/s1?at=u1%230");
    const shortLoad = vi.fn(async () => undefined);
    const shortSc = setupOpened({ items: baseItems, hasMore: true, loadEarlier: shortLoad }, "u1#0");
    await act(async () => {
      await vi.dynamicImportSettled();
      await vi.advanceTimersByTimeAsync(200);
    });
    act(() => shortSc.dispatchEvent(new Event("scroll")));
    expect(host.querySelector("[data-jump-pill]")).not.toBeNull();
  });

  it("consumes ?at= query param on landing completion, jump-to-bottom, and message send across locales", async () => {
    window.history.replaceState(null, "", "/s/mac/s1?at=u1%230");
    setupOpened({ loading: false }, "u1#0");
    await act(async () => {
      await vi.dynamicImportSettled();
    });
    for (let i = 0; i < 12; i++) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(50);
      });
    }
    expect(window.location.search).toBe("");

    // Set ?at= again, wheel away, click jump pill -> stripped & returns to bottom in each locale.
    const labels: string[] = [];
    for (const lang of ["en", "zh-Hans", "ja"] as const) {
      await initI18n(lang);
      render();
      const sc = host.querySelector<HTMLElement>("[data-chat-scroll]")!;
      window.history.replaceState(null, "", "/s/mac/s1?at=u1%230");
      act(() => {
        sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
      });
      top = 1500;
      act(() => sc.dispatchEvent(new Event("scroll")));
      const pill = host.querySelector<HTMLButtonElement>("[data-jump-pill]")!;
      labels.push(pill.textContent ?? "");
      expect(pill.textContent).toContain(jumpLabel(false));
      act(() => pill.click());
      await act(async () => {
        await vi.advanceTimersByTimeAsync(350);
      });
      expect(window.location.search).toBe("");
    }
    expect(new Set(labels).size).toBe(3);

    // Sending an ordinary message also strips any lingering ?at= param.
    window.history.replaceState(null, "", "/s/mac/s1?at=u1%230");
    const box = host.querySelector("textarea")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, "Hello again");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const sendBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.send")}"]`)!;
    await act(async () => sendBtn.click());
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(window.location.search).toBe("");
  });

  it("releases landing_target when landComment finds no target so followsAgain and loadEarlierNearTop recover", async () => {
    const sc = setupOpened({ loading: false, hasMore: false });
    await act(async () => {
      await vi.dynamicImportSettled();
      await vi.advanceTimersByTimeAsync(50);
    });
    let quoteId = "";
    act(() => {
      quoteId = addQuote("mac/s1", {
        text: "nonexistent quote passage",
        comment: { body: "orphan note" },
      }, false);
    });

    // Failed comment seek detaches via beginSeek(), and must release landing_target via endSeek() on !target.
    act(() => {
      expect(jumpToComment(quoteId)).toBe(true);
    });
    await act(async () => {
      await vi.dynamicImportSettled();
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(host.querySelector("[data-jump-pill]")).not.toBeNull();

    // Scrolling back down to bottom re-pins immediately via followsAgain (blocked if stuck in landing_target).
    top = 3000;
    act(() => sc.dispatchEvent(new Event("scroll")));
    expect(host.querySelector("[data-jump-pill]")).not.toBeNull();
    top = 4000 - 800;
    act(() => sc.dispatchEvent(new Event("scroll")));
    expect(host.querySelector("[data-jump-pill]")).toBeNull();

    // Also verify auto-load-earlier near top works after a failed comment seek when hasMore is true.
    const spy = vi.fn(async () => undefined);
    Object.assign(transcript, { hasMore: true, loadEarlier: spy });
    render();
    act(() => {
      sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
    });
    top = 1500;
    act(() => sc.dispatchEvent(new Event("scroll")));
    act(() => {
      expect(jumpToComment(quoteId)).toBe(true);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(100);
    });
    spy.mockClear();

    top = 40;
    act(() => sc.dispatchEvent(new Event("scroll")));
    expect(spy).toHaveBeenCalledTimes(1);
  });
});
