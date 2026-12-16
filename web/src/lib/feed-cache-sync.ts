// Lazy multi-session IndexedDB feed cache orchestration. This module is loaded on demand (lib/feed-cache.ts and
// lib/useTranscript.ts use dynamic imports), keeping it out of the first screen's bytes.
import type { FeedCache } from "./feed-cache";
import { containsCredential, feedCacheScope, memoryPages, validFeed, validItem, withoutImageBodies, writeMemoryPage } from "./feed-cache";
import { conversationDeleted } from "./conversation-deleted";
import { hasPrivateRefusal } from "./refusal-public";
import type { Item, ItemsPage } from "./types";
import { mergeItems, withoutFolded } from "./turns";

type IDBModule = typeof import("./feed-cache-idb");
let idbLoad: Promise<IDBModule | undefined> | undefined;
/** Clear the multi-session store and every in-flight writer's fence. */
export async function clearFeedCacheSync(): Promise<void> {
  const idb = await loadIDB();
  await idb?.clearFeedCacheIDB();
}

/** Remove one scope's IndexedDB pages (the target session when known, else the whole scope). */
export async function discardFeedCacheSync(scope: string, raw: string | null, mid?: string, sid?: string): Promise<void> {
  let machine = mid ?? "", session = sid ?? "";
  try {
    const page = raw ? JSON.parse(raw) as FeedCache : null;
    if (page?.machineID && page?.sessionID) { machine = page.machineID; session = page.sessionID; }
  } catch { /* malformed record: remove the whole scope */ }
  const idbScope = currentIDBScope(scope);
  const idb = await loadIDB();
  if (machine && session) await idb?.deleteFeedCachePage(idbScope, machine, session);
  else await idb?.deleteFeedCacheScope(idbScope);
}

/** Remove one cached page. */
export async function deleteCachedPage(scope: string, mid: string, sid: string): Promise<void> {
  const idbScope = currentIDBScope(scope);
  const idb = await loadIDB();
  await idb?.deleteFeedCachePage(idbScope, mid, sid);
}

/** Remove every cached page of one conversation. */
export async function deleteCachedConversation(mid: string, sid: string): Promise<void> {
  const idb = await loadIDB();
  await idb?.deleteFeedCacheConversation(mid, sid);
}

/** Warm the store without reading anything. */
export function preloadFeedCacheIDB(): void {
  void loadIDB();
}

function idbSupported(): boolean {
  return typeof globalThis.indexedDB !== "undefined";
}

function loadIDB(): Promise<IDBModule | undefined> {
  if (!idbSupported()) return Promise.resolve(undefined);
  idbLoad ??= import("./feed-cache-idb").catch(() => {
    idbLoad = undefined;
    return undefined;
  });
  return idbLoad;
}

function currentIDBScope(scope: string): string {
  return scope;
}

function rememberMemoryPage(scope: string | null, page: FeedCache): void {
  if (!scope || scope !== feedCacheScope() || conversationDeleted(page.machineID, page.sessionID)) return;
  const key = JSON.stringify([scope, page.machineID, page.sessionID]);
  memoryPages.delete(key);
  memoryPages.set(key, page);
  if (memoryPages.size > 20) memoryPages.delete(memoryPages.keys().next().value!);
}

function validPage(value: FeedCache, max: number): boolean {
  return !!value && typeof value === "object" && Array.isArray(value.items) && value.items.length <= max
    && value.items.every(validItem)
    && validFeed({ ...value, items: value.items.slice(0, 200) });
}

function numbersOK(page: FeedCache): boolean {
  return [page.clearFloorSeq, page.coveredSeq, page.rev, page.updatedAt].every((v) => v === undefined || (typeof v === "number" && Number.isFinite(v)));
}

function validateFeedPage(page: FeedCache): FeedCache | null {
  if (!validPage(page, 2000) || !numbersOK(page) || conversationDeleted(page.machineID, page.sessionID)) return null;
  let raw: string;
  try { raw = JSON.stringify(page); } catch { return null; }
  if (JSON.stringify(page, withoutImageBodies) !== raw) return null;
  if (containsCredential(raw) || page.items.some(hasPrivateRefusal)) return null;
  return page;
}

/** Persist a session's recent page and sync cursors under scope; the tab memory updates for immediate switches. */
export async function writeCachedFeedPage(
  scope: string | null, value: FeedCache, coveredSeq?: number, rev?: number, updatedAt?: number,
): Promise<boolean> {
  if (!scope || scope !== feedCacheScope() || conversationDeleted(value.machineID, value.sessionID)) return false;
  const source: FeedCache = { ...value };
  if (coveredSeq !== undefined) source.coveredSeq = coveredSeq;
  if (rev !== undefined) source.rev = rev;
  if (updatedAt !== undefined) source.updatedAt = updatedAt;
  const idbScope = currentIDBScope(scope);
  const idb = await loadIDB();
  if (!idb) {
    writeMemoryPage(scope, source);
    return false;
  }
  if (scope !== feedCacheScope() || conversationDeleted(source.machineID, source.sessionID)) return false;
  const prepared = idb.prepareFeedCachePage(idbScope, source);
  const page = prepared && validateFeedPage(prepared);
  if (!page || scope !== feedCacheScope() || conversationDeleted(page.machineID, page.sessionID)) return false;
  rememberMemoryPage(scope, page);
  try {
    return await idb.writePreparedFeedCachePage(idbScope, page, () => scope === feedCacheScope() && !conversationDeleted(page.machineID, page.sessionID));
  } catch {
    return false;
  }
}

/** Load a session's cached page from IndexedDB for the current credential scope. */
export async function hydrateCachedFeedPage(scope: string | null, mid: string, sid: string, manager?: string): Promise<FeedCache | null> {
  if (!scope || scope !== feedCacheScope() || conversationDeleted(mid, sid) || !idbSupported()) return null;
  const idbScope = currentIDBScope(scope);
  const idb = await loadIDB();
  if (!idb || scope !== feedCacheScope() || conversationDeleted(mid, sid)) return null;
  try {
    const page = await idb.readFeedCachePage(idbScope, mid, sid, () => scope === feedCacheScope() && !conversationDeleted(mid, sid));
    if (!page || scope !== feedCacheScope() || conversationDeleted(mid, sid)) return null;
    const valid = validateFeedPage(page);
    if (!valid || (manager !== undefined && (valid.manager ?? "") !== manager)) {
      if (!valid) void idb.deleteFeedCachePage(idbScope, mid, sid).catch(() => {});
      return null;
    }
    rememberMemoryPage(scope, valid);
    return valid;
  } catch {
    return null;
  }
}

function reconcileCachedResponse(
  cached: { history: string; covered: number }, page: ItemsPage, clearFloor: number | undefined, latest: Item[], latestMore: boolean,
): 0 | ItemsPage | null {
  if (page.fallback) return null;
  const got = page.items ?? [];
  if ((page.history && page.history !== cached.history) || (page.clear_floor_seq !== undefined && page.clear_floor_seq !== clearFloor)
    || (got.length > 0 && got[0].seq > cached.covered + 1)) return 0;
  page.items = got.length ? mergeItems(withoutFolded(latest, got), got) : latest;
  page.history = page.history || cached.history;
  page.has_more = latestMore;
  page.to_seq = Math.max(cached.covered, page.to_seq ?? 0);
  return page;
}

/** Run one feed-cache operation requested by the tiny first-screen hooks. */
export async function runFeedCacheSync(op: number, ...args: unknown[]): Promise<FeedCache | null | boolean | void | ItemsPage | 0> {
  if (op === 0) await clearFeedCacheSync();
  else if (op === 1) await discardFeedCacheSync(args[0] as string, args[1] as string | null, args[2] as string | undefined, args[3] as string | undefined);
  else if (op === 2) await deleteCachedPage(args[0] as string, args[1] as string, args[2] as string);
  else if (op === 3) await deleteCachedConversation(args[0] as string, args[1] as string);
  else if (op === 4) return writeCachedFeedPage(args[0] as string | null, args[1] as FeedCache, args[2] as number | undefined, args[3] as number | undefined, args[4] as number | undefined);
  else if (op === 5) return hydrateCachedFeedPage(args[0] as string | null, args[1] as string, args[2] as string, args[3] as string | undefined);
  else if (op === 6) return reconcileCachedResponse(args[0] as { history: string; covered: number }, args[1] as ItemsPage, args[2] as number | undefined, args[3] as Item[], args[4] as boolean);
}
