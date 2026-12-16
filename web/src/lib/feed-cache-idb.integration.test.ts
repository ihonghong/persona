// @vitest-environment jsdom
import { IDBFactory } from "fake-indexeddb";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "./types";

const item = (seq: number, role: Item["role"] = "assistant", text = `Message ${seq}`): Item => ({
  id: `item-${seq}`, seq, role, kind: "text", text,
});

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

const waitFor = async (check: () => Promise<boolean>) => {
  for (let i = 0; i < 100; i++) {
    if (await check()) return true;
    await new Promise((resolve) => setTimeout(resolve, 5));
  }
  return false;
};

let cache: typeof import("./feed-cache");
let sync: typeof import("./feed-cache-sync");
let deleted: typeof import("./conversation-deleted");

beforeEach(async () => {
  vi.resetModules();
  vi.stubGlobal("indexedDB", new IDBFactory());
  localStorage.clear();
  localStorage.setItem("persona.token", "token-demo");
  localStorage.setItem("persona.tokenId", "device-demo");
  cache = await import("./feed-cache");
  sync = await import("./feed-cache-sync");
  cache.feedCacheRunner.run = (op, ...args) => { void sync.runFeedCacheSync(op, ...args); };
  deleted = await import("./conversation-deleted");
});

afterEach(() => {
  localStorage.clear();
  vi.unstubAllGlobals();
});

const page = (patch: Partial<import("./feed-cache").FeedCache> = {}) => ({
  machineID: "machine-demo",
  sessionID: "agent-demo",
  manager: "manager-demo",
  items: [item(1, "user", "Question"), item(2)],
  hasMore: true,
  history: "history-demo",
  clearFloorSeq: 0,
  coveredSeq: 2,
  rev: 4,
  updatedAt: Date.now(),
  ...patch,
});

describe("feed-cache IndexedDB integration", () => {
  it("persists a page larger than the old 256 KiB sync localStorage limit with its cursors", async () => {
    const scope = cache.feedCacheScope()!;
    const large = page({ items: [item(1, "user", "Question"), item(2, "assistant", "x".repeat(cache.FEED_CACHE_MAX_BYTES + 4096))] });
    expect(await sync.writeCachedFeedPage(scope, large)).toBe(true);
    // The tab's memory keeps the page for immediate switches.
    expect(cache.readMemoryPage(scope, "machine-demo", "agent-demo")?.coveredSeq).toBe(2);

    vi.resetModules();
    localStorage.setItem("persona.token", "token-demo");
    localStorage.setItem("persona.tokenId", "device-demo");
    const freshSync = await import("./feed-cache-sync");
    const hydrated = await freshSync.hydrateCachedFeedPage(scope, "machine-demo", "agent-demo");
    expect(hydrated?.history).toBe("history-demo");
    expect(hydrated?.coveredSeq).toBe(2);
    expect(hydrated?.clearFloorSeq).toBe(0);
    expect(hydrated?.rev).toBe(4);
    expect(typeof hydrated?.updatedAt).toBe("number");
    expect(hydrated?.items[1].text).toHaveLength(cache.FEED_CACHE_MAX_BYTES + 4096);
  });

  it("keeps sessions and credentials isolated and wipes the store on sign-out or credential change", async () => {
    const scope = cache.feedCacheScope()!;
    await sync.writeCachedFeedPage(scope, page());
    await sync.writeCachedFeedPage(scope, page({ sessionID: "other-demo" }));
    expect(await idbCount()).toBe(2);

    localStorage.setItem("persona.token", "token-other");
    const nextScope = cache.feedCacheScope()!;
    expect(nextScope).not.toBe(scope);
    expect(await sync.hydrateCachedFeedPage(scope, "machine-demo", "agent-demo")).toBeNull();
    expect(await waitFor(async () => (await idbCount()) === 0)).toBe(true);
    expect(await sync.hydrateCachedFeedPage(nextScope, "machine-demo", "agent-demo")).toBeNull();

    await sync.writeCachedFeedPage(nextScope, page({ sessionID: "after-login" }));
    expect(await idbCount()).toBe(1);
    cache.clearFeedCache();
    expect(await waitFor(async () => (await idbCount()) === 0)).toBe(true);
    expect(cache.readMemoryPage(scope, "machine-demo", "agent-demo")).toBeNull();
  });

  it("removes a conversation's cached page on deletion and a single page on history reset", async () => {
    const scope = cache.feedCacheScope()!;
    await sync.writeCachedFeedPage(scope, page());
    await sync.writeCachedFeedPage(scope, page({ sessionID: "kept-demo" }));
    deleted.rememberConversationDeleted("machine-demo", "agent-demo");
    expect(await waitFor(async () => (await idbCount()) === 1)).toBe(true);
    expect(await sync.hydrateCachedFeedPage(scope, "machine-demo", "kept-demo")).not.toBeNull();
    cache.discardMemoryPage(scope, "machine-demo", "kept-demo");
    expect(await waitFor(async () => (await idbCount()) === 0)).toBe(true);
  });

  it("rejects a stored record containing a credential or inline image data", async () => {
    const scope = cache.feedCacheScope()!;
    const bad = page({ items: [item(1, "user", "token=token-demo")] });
    expect(await sync.writeCachedFeedPage(scope, bad)).toBe(false);
    expect(await idbCount()).toBe(0);
    await sync.writeCachedFeedPage(scope, page());
    expect(await sync.hydrateCachedFeedPage(scope, "machine-demo", "agent-demo")).not.toBeNull();
  });

  it("persists heavy two-turn pages and their freshness metadata, and keeps the existing page when nothing fits", async () => {
    const scope = cache.feedCacheScope()!;
    const turn = (base: number) => [
      item(base, "user", "Question"),
      ...Array.from({ length: 99 }, (_, i) => item(base + i + 1, "assistant", `reply-${i}-${"x".repeat(1400)}`)),
    ];
    const heavy = page({ items: [...turn(1), ...turn(200)], hasMore: false, rev: 11, updatedAt: 2222, coveredSeq: 299 });
    expect(await sync.writeCachedFeedPage(scope, heavy)).toBe(true);
    expect(cache.readMemoryPage(scope, "machine-demo", "agent-demo")).toMatchObject({ rev: 11, updatedAt: 2222, coveredSeq: 299 });
    vi.resetModules();
    localStorage.setItem("persona.token", "token-demo");
    localStorage.setItem("persona.tokenId", "device-demo");
    const freshSync = await import("./feed-cache-sync");
    const hydrated = await freshSync.hydrateCachedFeedPage(scope, "machine-demo", "agent-demo");
    expect(hydrated?.items).toHaveLength(200);
    expect(hydrated?.rev).toBe(11);
    expect(hydrated?.updatedAt).toBe(2222);

    const huge = page({ items: [item(1, "user", "x".repeat(cache.FEED_CACHE_MAX_SESSION_BYTES + 1))], rev: 12 });
    expect(await freshSync.writeCachedFeedPage(scope, huge)).toBe(false);
    expect((await freshSync.hydrateCachedFeedPage(scope, "machine-demo", "agent-demo"))?.rev).toBe(11);
  });
});
