// @vitest-environment jsdom
import { IDBFactory } from "fake-indexeddb";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, ItemsPage } from "../../lib/types";
import type { listenSession } from "../../lib/store";

interface Pending {
  path: string;
  resolve: (page: ItemsPage) => void;
  reject: (reason: Error) => void;
}
const calls: Pending[] = [];
type Listener = Parameters<typeof listenSession>[2];
vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  api: (path: string) => new Promise((resolve, reject) => calls.push({ path, resolve, reject })),
}));
vi.mock("../../lib/store", async (original) => ({
  ...(await original<typeof import("../../lib/store")>()),
  listenSession: (_mid: string, _sid: string, _next: Listener) => () => {},
  send: () => {},
}));

import { clearMemoryPages } from "../../lib/feed-cache";
import { getState } from "../../lib/store";
import { resetManagerChoice } from "../../lib/manager-choice";
import { resetStalePullsForTests, useTranscript, type Transcript } from "./useTranscript";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let shown: Transcript;
let renders: { loading: boolean; ids: string[] }[];
const item = (id: string, seq: number, role: Item["role"] = "assistant", text = id): Item => ({ id, seq, role, kind: "text", text, ts: "2026-11-15T10:00:00Z" });

function Probe({ sid = "agent", updatedAt, rev, clearFloorSeq }: { sid?: string; updatedAt?: string; rev?: number; clearFloorSeq?: number }) {
  shown = useTranscript("m", sid, { updatedAt, rev, clearFloorSeq });
  renders.push({ loading: shown.loading, ids: shown.items.map((row) => row.id) });
  return <div>{shown.items.map((row) => row.text).join("|")}</div>;
}
const render = (sid = "agent", opts: { updatedAt?: string; rev?: number; clearFloorSeq?: number } = {}) => act(async () => root.render(<Probe sid={sid} {...opts} />));
const answer = (page: ItemsPage, index = 0) => act(async () => calls.splice(index, 1)[0].resolve(page));
const ids = () => shown.items.map((row) => row.id);

async function idbCount(): Promise<number> {
  return new Promise((resolve) => {
    const request = indexedDB.open("persona-feed-cache", 1);
    request.onerror = () => resolve(-1);
    request.onupgradeneeded = () => {
      const db = request.result;
      const store = db.createObjectStore("pages", { keyPath: ["scope", "machineID", "sessionID"] });
      store.createIndex("byAge", ["lastUsed", "bytes"]);
      store.createIndex("bySession", ["machineID", "sessionID"]);
      store.createIndex("byScope", "scope");
    };
    request.onsuccess = () => {
      const db = request.result;
      const tx = db.transaction("pages", "readonly");
      const count = tx.objectStore("pages").count();
      count.onsuccess = () => { const n = count.result; db.close(); resolve(n); };
      count.onerror = () => { db.close(); resolve(-1); };
    };
  });
}

async function waitFor(check: () => boolean | Promise<boolean>) {
  for (let i = 0; i < 200; i++) {
    if (await check()) return;
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 5)); });
  }
  throw new Error("condition not met");
}

async function hideAndFlush() {
  const spy = vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
  const hiddenSpy = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
  act(() => { document.dispatchEvent(new Event("visibilitychange")); });
  spy.mockRestore();
  hiddenSpy.mockRestore();
}

const unmount = () => act(() => root.unmount());
const mount = () => { root = createRoot(document.createElement("div")); renders = []; };

beforeEach(async () => {
  vi.stubGlobal("indexedDB", new IDBFactory());
  resetStalePullsForTests();
  resetManagerChoice();
  Object.assign(getState(), { assistant: null });
  localStorage.clear();
  localStorage.setItem("persona.token", "test-credential");
  clearMemoryPages();
  const idb = await import("../../lib/feed-cache-idb");
  await idb.clearFeedCacheIDB();
  calls.length = 0;
  renders = [];
  mount();
});

afterEach(async () => {
  await unmount();
  localStorage.clear();
  Object.assign(getState(), { assistant: null });
  resetManagerChoice();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("multi-session IndexedDB transcript cache", () => {
  it("hydrates a cached page from IndexedDB and silently reconciles it with after_seq", async () => {
    await render("agent");
    await waitFor(() => calls.length === 1);
    const first: ItemsPage = { history: "h1", items: [item("q1", 1, "user"), item("a1", 2)], to_seq: 2, has_more: true };
    await answer(first);
    expect(ids()).toEqual(["q1", "a1"]);
    await hideAndFlush();
    await waitFor(async () => (await idbCount()) === 1);
    await unmount();
    clearMemoryPages(); // simulate a reload: the synchronous mirror and memory are gone.
    calls.length = 0;
    renders = [];
    mount();

    await render("agent");
    await waitFor(() => ids().join(",") === "q1,a1");
    expect(shown.loading).toBe(false);
    await waitFor(() => calls.length === 1);
    expect(calls[0].path).toContain("/items?after_seq=2&lazy_images=1");

    await answer({ history: "h1", items: [item("a2", 3)], to_seq: 3, from_seq: 2 });
    expect(ids()).toEqual(["q1", "a1", "a2"]);
    await hideAndFlush();
    const feed = await import("../../lib/feed-cache");
    const sync = await import("../../lib/feed-cache-sync");
    await waitFor(async () => (await sync.hydrateCachedFeedPage(feed.feedCacheScope(), "m", "agent"))?.coveredSeq === 3);
    const record = await sync.hydrateCachedFeedPage(feed.feedCacheScope(), "m", "agent");
    expect(record?.history).toBe("h1");
  });

  it("wipes the cached page on a history reset and falls back to a full page read", async () => {
    await render("agent");
    await waitFor(() => calls.length === 1);
    await answer({ history: "h1", items: [item("q1", 1, "user"), item("a1", 2)], to_seq: 2, has_more: true });
    await hideAndFlush();
    await waitFor(async () => (await idbCount()) === 1);
    await unmount();
    clearMemoryPages();
    calls.length = 0;
    renders = [];
    mount();

    await render("agent");
    await waitFor(() => ids().join(",") === "q1,a1");
    await waitFor(() => calls.length === 1);
    expect(calls[0].path).toContain("after_seq=2");
    await answer({ history: "h2", items: [item("new", 1, "user")], to_seq: 1 });
    await waitFor(async () => (await idbCount()) === 0);
    expect(shown.items).toEqual([]);
    await waitFor(() => calls.length === 1);
    expect(calls[0].path).toContain("turns=2");
    await answer({ history: "h2", items: [item("fresh", 1, "user")], to_seq: 1, has_more: false });
    expect(ids()).toEqual(["fresh"]);
  });

  it("renders a mirrored page synchronously at 0ms when switching sessions back", async () => {
    await render("agent");
    await waitFor(() => calls.length === 1);
    await answer({ history: "h-agent", items: [item("agent-q", 1, "user"), item("agent-a", 2)], to_seq: 2, has_more: false });
    await hideAndFlush();
    await waitFor(async () => (await idbCount()) === 1);
    await unmount();
    calls.length = 0;
    renders = [];
    mount();

    await render("other");
    await waitFor(() => calls.length === 1);
    await answer({ history: "h-other", items: [item("other-q", 1, "user")], to_seq: 1, has_more: false });
    calls.length = 0;
    renders = [];
    mount();
    // The page was mirrored by IndexedDB writes; switching back renders it at once, then reconciles.
    await render("agent");
    expect(renders[0]).toEqual({ loading: false, ids: ["agent-q", "agent-a"] });
    expect(calls[0]?.path).toContain("after_seq=2");
  });

  it("wipes IndexedDB through the registered runner on sign-out", async () => {
    await render("agent");
    await waitFor(() => calls.length === 1);
    await answer({ history: "h1", items: [item("q1", 1, "user"), item("a1", 2)], to_seq: 2, has_more: false });
    await hideAndFlush();
    await waitFor(async () => (await idbCount()) === 1);
    const feed = await import("../../lib/feed-cache");
    feed.clearFeedCache();
    await waitFor(async () => (await idbCount()) === 0);
  });

  it("hydrates a stale IndexedDB page with cacheRefreshing until after_seq settles", async () => {
    const feed = await import("../../lib/feed-cache");
    const sync = await import("../../lib/feed-cache-sync");
    const scope = feed.feedCacheScope()!;
    expect(await sync.writeCachedFeedPage(scope, {
      machineID: "m", sessionID: "agent", items: [item("q1", 1, "user"), item("a1", 2)],
      hasMore: true, history: "h1", coveredSeq: 2, rev: 4, updatedAt: 1000, clearFloorSeq: 0,
    })).toBe(true);
    feed.clearMemoryPages();
    calls.length = 0;
    renders = [];
    mount();
    await render("agent", { rev: 9, updatedAt: new Date(60_000).toISOString() });
    await waitFor(() => ids().join(",") === "q1,a1");
    expect(shown.loading).toBe(false);
    expect(shown.cacheRefreshing).toBe(true);
    await waitFor(() => calls.length === 1);
    expect(calls[0].path).toContain("after_seq=2");
    await answer({ history: "h1", items: [item("a2", 3)], to_seq: 3, from_seq: 2 });
    await waitFor(() => ids().join(",") === "q1,a1,a2");
    await waitFor(() => shown.cacheRefreshing === false);
  });

  it("drops cached items at once when the live clear boundary is above the cached page", async () => {
    const feed = await import("../../lib/feed-cache");
    const sync = await import("../../lib/feed-cache-sync");
    const scope = feed.feedCacheScope()!;
    expect(await sync.writeCachedFeedPage(scope, {
      machineID: "m", sessionID: "agent", items: [item("q1", 1, "user"), item("a1", 2)],
      hasMore: false, history: "h1", coveredSeq: 2, rev: 4, updatedAt: 1000, clearFloorSeq: 0,
    })).toBe(true);
    feed.clearMemoryPages();
    calls.length = 0;
    renders = [];
    mount();
    await render("agent", { clearFloorSeq: 10 });
    expect(ids()).toEqual([]);
    expect(shown.loading).toBe(true);
    await waitFor(() => calls.length === 1);
    expect(calls[0].path).toContain("turns=2");
  });
});
