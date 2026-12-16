// @vitest-environment jsdom
import { IDBFactory } from "fake-indexeddb";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FeedCache } from "./feed-cache";
import type { Item } from "./types";

function item(seq: number, text = `Message ${seq}`, role: Item["role"] = "assistant"): Item {
  return { id: `item-${seq}`, seq, role, kind: "text", text };
}

function page(patch: Partial<FeedCache> = {}): FeedCache {
  return {
    machineID: "machine-demo",
    sessionID: "session-demo",
    items: [item(1, "Question", "user"), item(2)],
    hasMore: false,
    history: "history-demo",
    clearFloorSeq: 0,
    coveredSeq: 2,
    rev: 7,
    updatedAt: 12345,
    ...patch,
  };
}

let idb: typeof import("./feed-cache-idb");

beforeEach(async () => {
  vi.resetModules();
  vi.stubGlobal("indexedDB", new IDBFactory());
  idb = await import("./feed-cache-idb");
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("multi-session IndexedDB feed cache", () => {
  it("round-trips pages and sync cursors per scope and per session across module reloads", async () => {
    const source = page({ manager: "manager-demo", hasMore: true, clearFloorSeq: 4, coveredSeq: 22, rev: 9, updatedAt: 777 });
    expect(await idb.writeFeedCachePage("scope-a", source)).toBe(true);
    expect(await idb.writeFeedCachePage("scope-b", page({ sessionID: "other", history: "other-history" }))).toBe(true);

    vi.resetModules();
    const reopened = await import("./feed-cache-idb");
    expect(await reopened.readFeedCachePage("scope-a", "machine-demo", "session-demo")).toEqual(source);
    expect(await reopened.readFeedCachePage("scope-b", "machine-demo", "session-demo")).toBeNull();
    expect(await reopened.readFeedCachePage("scope-a", "machine-demo", "other")).toBeNull();
    const other = await reopened.readFeedCachePage("scope-b", "machine-demo", "other");
    expect(other?.history).toBe("other-history");
  });

  it("evicts least recently used entries by the entry bound and refreshes recency on read", async () => {
    for (let i = 0; i < idb.FEED_CACHE_IDB_MAX_ENTRIES; i++) {
      expect(await idb.writeFeedCachePage("scope-a", page({
        machineID: "machine", sessionID: `s${i}`, items: [item(1, `page ${i}`)], history: `h${i}`,
      }))).toBe(true);
    }
    expect(await idb.writeFeedCachePage("scope-a", page({
      machineID: "machine", sessionID: "newest", items: [item(1, "newest")], history: "newest",
    }))).toBe(true);
    expect(await idb.readFeedCachePage("scope-a", "machine", "s0")).toBeNull();
    expect(await idb.readFeedCachePage("scope-a", "machine", "s1")).not.toBeNull();

    // Reading s1 makes it the newest, so inserting another page evicts s2 instead.
    expect(await idb.readFeedCachePage("scope-a", "machine", "s1")).not.toBeNull();
    expect(await idb.writeFeedCachePage("scope-a", page({
      machineID: "machine", sessionID: "newest-2", items: [item(1, "newest-2")], history: "newest-2",
    }))).toBe(true);
    expect(await idb.readFeedCachePage("scope-a", "machine", "s1")).not.toBeNull();
    expect(await idb.readFeedCachePage("scope-a", "machine", "s2")).toBeNull();
  });

  it("deletes one session across scopes, deletes a scope, and clears every record", async () => {
    await idb.writeFeedCachePage("scope-a", page());
    await idb.writeFeedCachePage("scope-b", page());
    await idb.writeFeedCachePage("scope-a", page({ sessionID: "kept" }));
    await idb.deleteFeedCacheConversation("machine-demo", "session-demo");
    expect(await idb.readFeedCachePage("scope-a", "machine-demo", "session-demo")).toBeNull();
    expect(await idb.readFeedCachePage("scope-b", "machine-demo", "session-demo")).toBeNull();
    expect(await idb.readFeedCachePage("scope-a", "machine-demo", "kept")).not.toBeNull();

    await idb.writeFeedCachePage("scope-b", page({ sessionID: "kept-b" }));
    await idb.deleteFeedCacheScope("scope-a");
    expect(await idb.readFeedCachePage("scope-a", "machine-demo", "kept")).toBeNull();
    expect(await idb.readFeedCachePage("scope-b", "machine-demo", "kept-b")).not.toBeNull();

    await idb.clearFeedCacheIDB();
    expect(await idb.readFeedCachePage("scope-b", "machine-demo", "kept-b")).toBeNull();
  });

  it("rejects corrupt records and oversized entries instead of hydrating them", async () => {
    expect(await idb.writeFeedCachePage("scope-a", page({ items: [{ id: "bad", seq: "bad" } as unknown as Item] }))).toBe(false);
    expect(await idb.readFeedCachePage("scope-a", "machine-demo", "session-demo")).toBeNull();

    await idb.writeFeedCachePage("scope-a", page());
    // Corrupt the record through a raw connection.
    await new Promise<void>((resolve, reject) => {
      const request = indexedDB.open(idb.FEED_CACHE_IDB_NAME, 1);
      request.onerror = () => reject(request.error);
      request.onsuccess = () => {
        const db = request.result;
        const tx = db.transaction(idb.FEED_CACHE_IDB_STORE, "readwrite");
        tx.objectStore(idb.FEED_CACHE_IDB_STORE).put({
          scope: "scope-a", machineID: "machine-demo", sessionID: "session-demo",
          items: [{ id: "bad", seq: "bad" }], hasMore: false, bytes: 10, lastUsed: 1,
        });
        tx.oncomplete = () => { db.close(); resolve(); };
        tx.onerror = () => { db.close(); reject(tx.error); };
      };
    });
    expect(await idb.readFeedCachePage("scope-a", "machine-demo", "session-demo")).toBeNull();
    // A subsequent read confirms the corrupt record was removed.
    expect(await idb.readFeedCachePage("scope-a", "machine-demo", "session-demo")).toBeNull();
  });

  it("fences an in-flight write after a clear", async () => {
    let current = true;
    const writing = idb.writeFeedCachePage("scope-a", page(), () => current);
    current = false;
    const clearing = idb.clearFeedCacheIDB();
    await Promise.all([writing, clearing]);
    expect(await idb.readFeedCachePage("scope-a", "machine-demo", "session-demo")).toBeNull();
  });

  it("degrades quietly when indexedDB is unavailable or blocked", async () => {
    vi.resetModules();
    vi.stubGlobal("indexedDB", undefined);
    const noIdb = await import("./feed-cache-idb");
    expect(await noIdb.writeFeedCachePage("scope-a", page())).toBe(false);
    expect(await noIdb.readFeedCachePage("scope-a", "machine-demo", "session-demo")).toBeNull();
    await expect(noIdb.clearFeedCacheIDB()).resolves.toBeUndefined();
  });

  it("caches heavy pages with graceful degradation and never deletes an existing record when a replacement cannot be prepared", async () => {
    const turn = (base: number) => [
      item(base, "User " + base, "user"),
      ...Array.from({ length: 124 }, (_, i) => item(base + i + 1, `reply-${base}-${i}`)),
    ];
    const heavyItems = [...turn(1), ...turn(200)];
    expect(heavyItems.length).toBe(250);
    expect(await idb.writeFeedCachePage("scope-a", page({ items: heavyItems }))).toBe(true);
    expect(await idb.readFeedCachePage("scope-a", "machine-demo", "session-demo")).toMatchObject({
      items: heavyItems, hasMore: false, rev: 7, updatedAt: 12345,
    });

    // Two turns larger than the per-session budget degrade to the newest one turn with hasMore.
    const big = "x".repeat(Math.floor(idb.FEED_CACHE_IDB_MAX_SESSION_BYTES / 2) + 1024);
    const overBudget = [
      item(1, "Q1", "user"), item(2, big), item(3, "Q2", "user"), item(4, big),
    ];
    expect(await idb.writeFeedCachePage("scope-a", page({ items: overBudget }))).toBe(true);
    const degraded = await idb.readFeedCachePage("scope-a", "machine-demo", "session-demo");
    expect(degraded?.items.map((row) => row.seq)).toEqual([3, 4]);
    expect(degraded?.hasMore).toBe(true);
    expect(degraded?.rev).toBe(7);

    // Nothing can be prepared for a single item above the per-session budget: the previous record stays.
    expect(await idb.writeFeedCachePage("scope-a", page({
      items: [item(1, "x".repeat(idb.FEED_CACHE_IDB_MAX_SESSION_BYTES + 1), "assistant")],
      rev: 99,
    }))).toBe(false);
    expect((await idb.readFeedCachePage("scope-a", "machine-demo", "session-demo"))?.rev).toBe(7);
  });

  it("degrades more than the item cap to a bounded newest item tail with hasMore", async () => {
    const total = idb.FEED_CACHE_IDB_MAX_ITEMS + 50;
    const items = Array.from({ length: total }, (_, index) => item(index + 1, `row-${index}`, index === 0 ? "user" : "assistant"));
    expect(await idb.writeFeedCachePage("scope-a", page({ items }))).toBe(true);
    const read = await idb.readFeedCachePage("scope-a", "machine-demo", "session-demo");
    expect(read?.items).toHaveLength(idb.FEED_CACHE_IDB_MAX_ITEMS);
    expect(read?.items.at(-1)?.seq).toBe(total);
    expect(read?.hasMore).toBe(true);
  });
});
