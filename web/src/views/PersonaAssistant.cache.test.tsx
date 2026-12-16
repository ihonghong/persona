// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { setToken } from "../lib/api";
import { clearFeedCache, feedCacheScope, writeFeedCache } from "../lib/feed-cache";
import {
  afterFirstMessages, deferMainRestCatalog, isFirstScreenGateOpen, openFirstScreenGate, startFirstScreenItemsCap,
} from "../lib/first-screen-gate";
import { chooseManager, resetManagerChoice } from "../lib/manager-choice";
import { getState, refreshAssistant, reset } from "../lib/store";
import { warmMarkdown } from "../ui/MarkdownOnDemand";
import { PersonaAssistant } from "./PersonaAssistant";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
vi.hoisted(() => {
  Object.assign(globalThis, {
    matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    ResizeObserver: class { observe() {} unobserve() {} disconnect() {} },
    IntersectionObserver: class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } },
  });
});
vi.mock("./chat/ChatView", () => ({
  ChatView: (p: { mid: string; sid: string; mainCache?: unknown; cache?: { main?: boolean }; onNewestItemsRequested?: () => void; onFirstItemsRead?: () => void; refreshError?: string; onRefresh?: () => void }) => (
    <div data-chat={`${p.mid}/${p.sid}`} data-cache={Boolean(p.cache || p.mainCache)} data-cache-main={String(p.cache?.main ?? Boolean(p.mainCache))} data-first-read={Boolean(p.onFirstItemsRead)}
      data-items-cap={p.onNewestItemsRequested === startFirstScreenItemsCap}>
      {p.refreshError}<button onClick={p.onRefresh}>Reload</button>
    </div>
  ),
}));
vi.mock("../lib/first-screen-gate", { spy: true });
vi.mock("../ui/MarkdownOnDemand", { spy: true });
// Keep the roster and the starter's persona art from making their own startup reads.
vi.mock("../lib/managers", async (load) => ({
  ...await load<typeof import("../lib/managers")>(), subscribeRoster: () => () => {}, useRoster: () => null,
}));
vi.mock("./assistant/Persona", async (load) => ({
  ...await load<typeof import("./assistant/Persona")>(), usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null,
}));
vi.mock("./assistant/Readiness", () => ({
  useReadinessGate: () => ({ readiness: null }), ReadinessCard: () => null, ChatOnlyNote: () => null, FailureCard: () => null,
}));
let host: HTMLDivElement;
let root: Root;
const render = (props: { sid?: string; fresh?: boolean } = {}) => act(() => root.render(<PersonaAssistant {...props} onToggleSidebar={() => {}} />));
beforeEach(() => {
  localStorage.clear();
  resetManagerChoice();
  reset();
  vi.mocked(openFirstScreenGate).mockClear();
  setToken("test-credential");
  writeFeedCache(feedCacheScope()!, { machineID: "hub", sessionID: "cached-main", items: [{ id: "one", seq: 1, role: "user", kind: "text", text: "Last visit" }], hasMore: true });
  vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetManagerChoice();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  vi.unstubAllEnvs();
});

it("warms Markdown at idle while the main conversation is still unknown", () => {
  clearFeedCache();
  vi.stubEnv("PROD", true);
  const warm = vi.mocked(warmMarkdown).mockReset().mockImplementation(() => {});
  const requestIdle = vi.fn((_run: () => void) => 1);
  vi.stubGlobal("requestIdleCallback", requestIdle);
  vi.stubGlobal("cancelIdleCallback", vi.fn());

  render();
  expect(host.querySelector("[data-chat]")).toBeNull();
  expect(requestIdle).toHaveBeenCalledOnce();
  expect(warm).not.toHaveBeenCalled();
  requestIdle.mock.calls[0][0]();
  expect(warm).toHaveBeenCalledOnce();
});

it("cancels the main-page warm-up on navigation and skips other conversation pages", () => {
  vi.stubEnv("PROD", true);
  const requestIdle = vi.fn(() => 1);
  const cancelIdle = vi.fn();
  vi.stubGlobal("requestIdleCallback", requestIdle);
  vi.stubGlobal("cancelIdleCallback", cancelIdle);

  render({ sid: "other" });
  render({ fresh: true });
  expect(requestIdle).not.toHaveBeenCalled();
  render();
  expect(requestIdle).toHaveBeenCalledOnce();
  render({ sid: "other" });
  expect(cancelIdle).toHaveBeenCalledWith(1);
  expect(requestIdle).toHaveBeenCalledOnce();
});

it("renders the cached main conversation before any hub response", () => {
  render();
  const chat = host.querySelector('[data-chat="hub/cached-main"]');
  expect(chat?.getAttribute("data-cache")).toBe("true");
  expect(chat?.getAttribute("data-first-read")).toBe("true");
  expect(chat?.getAttribute("data-items-cap")).toBe("true");
  expect(openFirstScreenGate).not.toHaveBeenCalled();
  expect(getState().assistant).toBeNull();
});

it("releases the sidebar at the absolute cap and the rest catalog when the main conversation becomes empty", async () => {
  clearFeedCache();
  vi.useFakeTimers();
  let resolveAssistant!: (response: Response) => void;
  const assistant = new Promise<Response>((resolve) => { resolveAssistant = resolve; });
  const fetcher = vi.fn((_input: RequestInfo | URL) => assistant);
  vi.stubGlobal("fetch", fetcher);
  const waiting = afterFirstMessages();
  const reading = refreshAssistant();
  render();

  await act(async () => vi.advanceTimersByTimeAsync(1_000));
  const catalogReady = vi.fn();
  void deferMainRestCatalog()!.then(catalogReady);
  await act(async () => vi.advanceTimersByTimeAsync(8_999));
  expect(fetcher.mock.calls.map(([url]) => url)).toEqual(["/api/v1/assistant"]);
  expect(host.querySelector("[data-chat]")).toBeNull();
  expect(openFirstScreenGate).not.toHaveBeenCalled();
  expect(isFirstScreenGateOpen()).toBe(false);
  await act(async () => vi.advanceTimersByTimeAsync(1));
  expect(isFirstScreenGateOpen()).toBe(true);
  await waiting;
  expect(catalogReady).not.toHaveBeenCalled();

  await act(async () => {
    resolveAssistant(Response.json({ machine_id: "new-hub", main: "new-main", conversations: [] }));
    await reading;
  });
  expect(host.querySelector('[data-chat="new-hub/new-main"]')).not.toBeNull();
  expect(catalogReady).not.toHaveBeenCalled();

  Object.assign(getState(), { assistant: { machine_id: "hub", main: "", conversations: [] } });
  render();
  await Promise.resolve();
  expect(host.querySelector('[data-chat]')).toBeNull();
  expect(openFirstScreenGate).toHaveBeenCalledOnce();
  expect(catalogReady).toHaveBeenCalledOnce();
});

it("keeps the cached main on failure and retries the assistant read", async () => {
  Object.assign(getState(), { assistantError: "Unavailable" });
  render();
  expect(host.querySelector('[data-chat="hub/cached-main"]')).not.toBeNull();
  expect(host.textContent).toContain("Unavailable");
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(Response.json({ machine_id: "new-hub", main: "new-main", conversations: [] }))));
  await act(async () => host.querySelector("button")!.click());
  expect(host.querySelector('[data-chat="new-hub/new-main"]')).not.toBeNull();
});

it("does not attach the first-screen signal when the main conversation is opened by its explicit link", () => {
  Object.assign(getState(), { assistant: { machine_id: "hub", main: "main-chat", conversations: [] } });
  render({ sid: "main-chat" });
  const chat = host.querySelector('[data-chat="hub/main-chat"]');
  expect(chat?.getAttribute("data-first-read")).toBe("false");
  expect(chat?.getAttribute("data-items-cap")).toBe("false");
});

it("loads an explicit conversation over HTTP before the socket reconnects", async () => {
  const fetcher = vi.fn((_input: RequestInfo | URL) => Promise.resolve(Response.json({ machine_id: "hub", conversations: [] })));
  vi.stubGlobal("fetch", fetcher);
  await act(async () => render({ sid: "restored-chat" }));
  expect(fetcher).toHaveBeenCalledTimes(1);
  expect(String(fetcher.mock.calls[0][0])).toBe("/api/v1/assistant");
  expect(host.querySelector('[data-chat="hub/restored-chat"]')).not.toBeNull();
  expect(getState().conn).not.toBe("online");
});

it("does not reuse the cache for another conversation, a new chat, or a different manager", () => {
  render({ sid: "other" });
  expect(host.querySelector('[data-chat]')).toBeNull();
  render({ fresh: true });
  expect(host.querySelector('[data-chat]')).toBeNull();
  act(() => chooseManager("other-manager"));
  render();
  expect(host.querySelector('[data-chat]')).toBeNull();
});

it("passes the unified multi-session cache to every Assistant conversation, not only main", () => {
  Object.assign(getState(), { assistant: { machine_id: "hub", main: "main-chat", conversations: [] } });
  for (const sid of ["pinned-chat", "direction-chat", "recent-chat"]) {
    render({ sid });
    const chat = host.querySelector(`[data-chat="hub/${sid}"]`);
    expect(chat?.getAttribute("data-cache")).toBe("true");
    expect(chat?.getAttribute("data-cache-main")).toBe("false");
  }
  render();
  const main = host.querySelector('[data-chat="hub/main-chat"]');
  expect(main?.getAttribute("data-cache")).toBe("true");
  expect(main?.getAttribute("data-cache-main")).toBe("true");
});

it("does not render cached content after logout", () => {
  setToken("");
  render();
  expect(host.querySelector('[data-chat]')).toBeNull();
});
