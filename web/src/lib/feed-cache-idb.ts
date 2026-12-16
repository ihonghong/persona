// Async multi-session IndexedDB backing for conversation feed pages. The lazy module holds each session's newest
// page and its sync cursors, bounded by bytes and entries with a least-recently-used eviction order. Every record is
// partitioned by the caller's feedCacheScope(), and clearing removes all rows so sign-out, credential changes,
// conversation deletion and history resets never leave a transcript behind.
import { FEED_CACHE_MAX_SESSION_BYTES, selectFeedCachePage, withoutImageBodies, type FeedCache, type FeedItemCleaner } from "./feed-cache";
import { publicRefusalItem } from "./refusal-public";
import type { Item } from "./types";

export const FEED_CACHE_IDB_NAME = "persona-feed-cache";
export const FEED_CACHE_IDB_STORE = "pages";
export const FEED_CACHE_IDB_MAX_BYTES = 50 * 1024 * 1024;
export const FEED_CACHE_IDB_MAX_ENTRIES = 500;
export const FEED_CACHE_IDB_MAX_ITEMS = 2000;
/** Per-session record budget; the store-wide LRU cap above is shared across sessions. */
export const FEED_CACHE_IDB_MAX_SESSION_BYTES = FEED_CACHE_MAX_SESSION_BYTES;

const VERSION = 1;
const BY_AGE = "byAge";
const BY_SESSION = "bySession";
const BY_SCOPE = "byScope";

interface StoredPage extends FeedCache {
  scope: string;
  bytes: number;
  lastUsed: number;
}

let connection: Promise<IDBDatabase | undefined> | undefined;
let connectionFactory: IDBFactory | undefined;
let wipeGeneration = 0;
let stampCounter = 0;

function stamp(): number {
  const now = Date.now();
  stampCounter = Math.max(now, stampCounter + 1);
  return stampCounter;
}

function database(): Promise<IDBDatabase | undefined> {
  const factory = globalThis.indexedDB;
  if (connection && connectionFactory === factory) return connection;
  if (connection) void connection.then((db) => db?.close()).catch(() => {});
  connectionFactory = factory;
  const opening = new Promise<IDBDatabase | undefined>((resolve) => {
    let request: IDBOpenDBRequest | undefined;
    try {
      request = globalThis.indexedDB?.open(FEED_CACHE_IDB_NAME, VERSION);
    } catch {
      request = undefined;
    }
    if (!request) { resolve(undefined); return; }
    let blocked = false;
    request.onupgradeneeded = () => {
      const db = request!.result;
      if (db.objectStoreNames.contains(FEED_CACHE_IDB_STORE)) db.deleteObjectStore(FEED_CACHE_IDB_STORE);
      const store = db.createObjectStore(FEED_CACHE_IDB_STORE, { keyPath: ["scope", "machineID", "sessionID"] });
      store.createIndex(BY_AGE, ["lastUsed", "bytes"]);
      store.createIndex(BY_SESSION, ["machineID", "sessionID"]);
      store.createIndex(BY_SCOPE, "scope");
    };
    request.onblocked = () => {
      blocked = true;
      resolve(undefined);
    };
    request.onerror = () => {
      clearConnection();
      resolve(undefined);
    };
    request.onsuccess = () => {
      const db = request!.result;
      if (blocked) { db.close(); return; }
      const close = () => {
        db.close();
        clearConnection();
      };
      db.onversionchange = close;
      db.onclose = clearConnection;
      resolve(db);
    };
  }).catch(() => {
    clearConnection();
    return undefined;
  });
  function clearConnection() {
    if (connection === opening) connection = undefined;
  }
  connection = opening;
  return opening;
}

function transact(db: IDBDatabase, mode: IDBTransactionMode, work: (store: IDBObjectStore) => void): Promise<void> {
  return new Promise((resolve, reject) => {
    let tx: IDBTransaction;
    try {
      tx = db.transaction(FEED_CACHE_IDB_STORE, mode);
    } catch (error) {
      reject(error);
      return;
    }
    let failed: unknown;
    tx.oncomplete = () => resolve();
    tx.onabort = () => reject(failed ?? tx.error ?? new Error("feed cache transaction aborted"));
    try {
      work(tx.objectStore(FEED_CACHE_IDB_STORE));
    } catch (error) {
      failed = error;
      try { tx.abort(); } catch { /* the transaction may already be aborted */ }
      reject(error);
    }
  });
}

const object = (value: unknown): value is Record<string, unknown> => !!value && typeof value === "object" && !Array.isArray(value);
const strings = (value: Record<string, unknown>, fields: string[]) => fields.every((field) => value[field] === undefined || typeof value[field] === "string");
const numbers = (value: Record<string, unknown>, fields: string[]) => fields.every((field) => value[field] === undefined || (typeof value[field] === "number" && Number.isFinite(value[field])));

function validItem(value: unknown): value is Item {
  if (!object(value) || typeof value.id !== "string" || !value.id || !Number.isSafeInteger(value.seq)) return false;
  if (!["user", "assistant", "system"].includes(String(value.role))) return false;
  if (!["text", "thinking", "tool_use", "tool_result", "notice", "image", "fold", "recap"].includes(String(value.kind))) return false;
  if (!strings(value, ["text", "ts", "tool_use_id", "tool_name", "from", "client_msg_id", "source_fingerprint"]) || !numbers(value, ["full_size"])) return false;
  if (["is_error", "queued", "wake"].some((field) => value[field] !== undefined && typeof value[field] !== "boolean")) return false;
  if (value.image !== undefined && (!object(value.image) || typeof value.image.mime !== "string"
    || !numbers(value.image, ["size", "width", "height"]) || (value.image.lazy !== undefined && typeof value.image.lazy !== "boolean"))) return false;
  if (value.tool_input !== undefined && !object(value.tool_input)) return false;
  if (value.compact !== undefined && (!object(value.compact) || !strings(value.compact, ["trigger"]) || !numbers(value.compact, ["pre_tokens"])
    || (value.compact.notes !== undefined && (!Array.isArray(value.compact.notes) || !value.compact.notes.every((note) => typeof note === "string"))))) return false;
  if (value.source !== undefined && (!object(value.source) || typeof value.source.kind !== "string"
    || !strings(value.source, ["conversation_id", "title"]))) return false;
  if (value.injected !== undefined && (!object(value.injected) || typeof value.injected.kind !== "string" || typeof value.injected.line !== "string"
    || !strings(value.injected, ["state", "title", "machine", "todo_id", "detail"]))) return false;
  if (value.task !== undefined && (!object(value.task) || typeof value.task.kind !== "string" || typeof value.task.status !== "string"
    || !strings(value.task, ["title", "task_id", "tool_use_id", "output_file", "detail"]) || !numbers(value.task, ["exit_code"]))) return false;
  if (value.fold !== undefined) {
    const fold = value.fold;
    if (!object(fold) || ![fold.items, fold.tools, fold.thoughts, fold.through_seq].every(Number.isFinite)) return false;
    if (!strings(fold, ["until", "through_id"])) return false;
    if (fold.images !== undefined && (!Array.isArray(fold.images) || !fold.images.every((image) => object(image)
      && strings(image, ["item_id", "tool_use_id", "tool", "source", "path", "machine", "mime"]) && numbers(image, ["size", "width", "height"])))) return false;
    if (fold.tasks !== undefined && (!Array.isArray(fold.tasks) || !fold.tasks.every((task) => object(task)
      && strings(task, ["replace", "source_item_id", "source_tool_use_id"]) && numbers(task, ["source_seq"])
      && Array.isArray(task.entries) && task.entries.every((entry) => object(entry) && typeof entry.id === "string"
        && strings(entry, ["subject", "description", "status"]))))) return false;
    if (fold.changes != null && (!Array.isArray(fold.changes) || !fold.changes.every((change) => object(change) && typeof change.path === "string"
      && typeof change.add === "number" && typeof change.del === "number" && Number.isFinite(change.add) && Number.isFinite(change.del)
      && typeof change.exact === "boolean"))) return false;
  }
  return true;
}

function pageFromRecord(value: unknown): FeedCache | null {
  if (!object(value)) return null;
  if (typeof value.scope !== "string" || !value.scope || typeof value.machineID !== "string" || !value.machineID
    || typeof value.sessionID !== "string" || !value.sessionID) return null;
  if (typeof value.bytes !== "number" || !Number.isFinite(value.bytes) || value.bytes < 0) return null;
  if (typeof value.lastUsed !== "number" || !Number.isFinite(value.lastUsed)) return null;
  if (typeof value.hasMore !== "boolean" || !Array.isArray(value.items) || value.items.length > FEED_CACHE_IDB_MAX_ITEMS || !value.items.every(validItem)) return null;
  if (value.manager !== undefined && typeof value.manager !== "string") return null;
  if (value.history !== undefined && typeof value.history !== "string") return null;
  if (!numbers(value, ["clearFloorSeq", "coveredSeq", "rev", "updatedAt"])) return null;
  const page: FeedCache = {
    machineID: value.machineID,
    sessionID: value.sessionID,
    items: value.items,
    hasMore: value.hasMore,
  };
  if (value.manager !== undefined) page.manager = value.manager as string;
  if (value.history !== undefined) page.history = value.history as string;
  if (value.clearFloorSeq !== undefined) page.clearFloorSeq = value.clearFloorSeq as number;
  if (value.coveredSeq !== undefined) page.coveredSeq = value.coveredSeq as number;
  if (value.rev !== undefined) page.rev = value.rev as number;
  if (value.updatedAt !== undefined) page.updatedAt = value.updatedAt as number;
  return page;
}

function stringBytes(value: string): number {
  let bytes = 0;
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code < 0x80) bytes += 1;
    else if (code < 0x800) bytes += 2;
    else if (code >= 0xd800 && code <= 0xdbff) { bytes += 4; i++; }
    else bytes += 3;
  }
  return bytes;
}

function estimateBytes(value: unknown, depth = 0): number {
  if (depth > 32) return 0;
  if (value === null || value === undefined) return 4;
  switch (typeof value) {
    case "string": return stringBytes(value) + 2;
    case "number": return 9;
    case "boolean": return 5;
    case "object": {
      if (Array.isArray(value)) {
        let total = 2;
        for (const entry of value) total += 1 + estimateBytes(entry, depth + 1);
        return total;
      }
      let total = 2;
      for (const [key, entry] of Object.entries(value as Record<string, unknown>)) {
        if (entry === undefined) continue;
        total += 4 + stringBytes(key) + estimateBytes(entry, depth + 1);
      }
      return total;
    }
    default: return 0;
  }
}

async function evictAfterWrite(store: IDBObjectStore): Promise<void> {
  const entries: { key: IDBValidKey; bytes: number }[] = [];
  const cursorReq = store.index(BY_AGE).openKeyCursor();
  cursorReq.onsuccess = () => {
    const cursor = cursorReq.result;
    if (!cursor) {
      let total = entries.reduce((sum, entry) => sum + entry.bytes, 0);
      let count = entries.length;
      let index = 0;
      try {
        while (index < entries.length && (total > FEED_CACHE_IDB_MAX_BYTES || count > FEED_CACHE_IDB_MAX_ENTRIES)) {
          const victim = entries[index++];
          store.delete(victim.key);
          total -= victim.bytes;
          count -= 1;
        }
      } catch {
        try { store.transaction.abort(); } catch { /* already aborted */ }
      }
      return;
    }
    const key = cursor.key as [number, number] | number[] | number;
    const bytes = Array.isArray(key) ? Number(key[1] ?? 0) : 0;
    entries.push({ key: cursor.primaryKey, bytes });
    cursor.continue();
  };
}

// Read one session's newest cached page and mark it as recently used.
export async function readFeedCachePage(
  scope: string, machineID: string, sessionID: string, current: () => boolean = () => true,
): Promise<FeedCache | null> {
  if (!scope || !machineID || !sessionID || !current()) return null;
  const db = await database();
  if (!db || !current()) return null;
  let page: FeedCache | null = null;
  try {
    await transact(db, "readwrite", (store) => {
      const request = store.get([scope, machineID, sessionID]);
      request.onsuccess = () => {
        const stored = request.result;
        if (stored === undefined) return;
        const parsed = pageFromRecord(stored);
        if (!parsed || (stored as StoredPage).scope !== scope || parsed.machineID !== machineID || parsed.sessionID !== sessionID) {
          store.delete([scope, machineID, sessionID]);
          return;
        }
        page = parsed;
        const touched: StoredPage = { scope, ...parsed, bytes: (stored as StoredPage).bytes, lastUsed: stamp() };
        store.put(touched);
      };
    });
  } catch {
    return null;
  }
  if (!current()) return null;
  return page;
}

function cleanItems(items: Item[]): Item[] | null {
  try {
    return JSON.parse(JSON.stringify(items.map(publicRefusalItem), withoutImageBodies)) as Item[];
  } catch {
    return null;
  }
}

function pageShapeValid(page: unknown): page is FeedCache {
  if (!object(page) || typeof page.machineID !== "string" || !page.machineID
    || typeof page.sessionID !== "string" || !page.sessionID) return false;
  if (typeof page.hasMore !== "boolean" || !Array.isArray(page.items) || !page.items.every(validItem)) return false;
  if (!numbers(page, ["clearFloorSeq", "coveredSeq", "rev", "updatedAt"])) return false;
  if (page.manager !== undefined && typeof page.manager !== "string") return false;
  if (page.history !== undefined && typeof page.history !== "string") return false;
  return true;
}

function pageFields(page: FeedCache): FeedCache {
  const clean: FeedCache = { machineID: page.machineID, sessionID: page.sessionID, items: page.items, hasMore: page.hasMore };
  if (page.manager !== undefined) clean.manager = page.manager;
  if (page.history !== undefined) clean.history = page.history;
  if (page.clearFloorSeq !== undefined) clean.clearFloorSeq = page.clearFloorSeq;
  if (page.coveredSeq !== undefined) clean.coveredSeq = page.coveredSeq;
  if (page.rev !== undefined) clean.rev = page.rev;
  if (page.updatedAt !== undefined) clean.updatedAt = page.updatedAt;
  return clean;
}

function recordFor(scope: string, page: FeedCache, lastUsed = 0): StoredPage {
  return { scope, ...pageFields(page), bytes: 0, lastUsed };
}

function preparedRecord(scope: string, page: unknown): { page: FeedCache; record: StoredPage } | null {
  if (typeof scope !== "string" || !scope || !pageShapeValid(page)) return null;
  const question = (item: Item) => item.role === "user" && item.kind === "text" && !item.queued && !item.wake && !item.injected;
  const questions = page.items.filter(question).length;
  const fullWindow = questions < 2 || (questions === 2 && question(page.items[0]));
  if (fullWindow && page.items.length <= FEED_CACHE_IDB_MAX_ITEMS) {
    const items = cleanItems(page.items);
    if (!items) return null;
    const direct = pageFields({ ...page, items });
    const record = recordFor(scope, direct, stamp());
    record.bytes = estimateBytes(record);
    if (record.bytes <= FEED_CACHE_IDB_MAX_SESSION_BYTES) return { page: direct, record };
  }
  // selectFeedCachePage degrades heavy turns (two turns -> one turn -> bounded item tail) before the per-session
  // byte budget rejects the page, so high-context conversations still get a usable tail.
  const clean = selectFeedCachePage(page, FEED_CACHE_IDB_MAX_ITEMS, (candidate) => {
    const probe = recordFor(scope, candidate);
    probe.bytes = estimateBytes(probe);
    return probe.bytes <= FEED_CACHE_IDB_MAX_SESSION_BYTES;
  }, cleanItems as FeedItemCleaner);
  if (!clean) return null;
  const record = recordFor(scope, clean, stamp());
  record.bytes = estimateBytes(record);
  return record.bytes <= FEED_CACHE_IDB_MAX_SESSION_BYTES ? { page: clean, record } : null;
}

/** Prepare the exact degraded page IndexedDB would store for `page` without writing it. */
export function prepareFeedCachePage(scope: string, page: FeedCache): FeedCache | null {
  return preparedRecord(scope, page)?.page ?? null;
}

async function writeRecord(record: StoredPage, current: () => boolean): Promise<boolean> {
  const generation = wipeGeneration;
  const db = await database();
  if (!db || generation !== wipeGeneration || !current()) return false;
  let written = false;
  try {
    await transact(db, "readwrite", (store) => {
      if (generation !== wipeGeneration || !current()) return;
      written = true;
      store.put(record);
      evictAfterWrite(store);
    });
  } catch {
    return false;
  }
  return written && current();
}

// Write one session's cached page, replacing its previous record and evicting least-recently-used records to keep
// the store within its byte and entry bounds. A page that cannot be prepared leaves any existing record untouched.
export async function writeFeedCachePage(
  scope: string, page: FeedCache, current: () => boolean = () => true,
): Promise<boolean> {
  if (!scope || !current()) return false;
  const prepared = preparedRecord(scope, page);
  if (!prepared) return false;
  return writeRecord(prepared.record, current);
}

/** Write a page already returned by `prepareFeedCachePage`, skipping a second sanitize/degrade pass. */
export async function writePreparedFeedCachePage(
  scope: string, page: FeedCache, current: () => boolean = () => true,
): Promise<boolean> {
  if (!scope || !current() || !pageShapeValid(page) || page.items.length > FEED_CACHE_IDB_MAX_ITEMS) return false;
  const record = recordFor(scope, page, stamp());
  record.bytes = estimateBytes(record);
  if (record.bytes > FEED_CACHE_IDB_MAX_SESSION_BYTES) return false;
  return writeRecord(record, current);
}

export async function deleteFeedCachePage(scope: string, machineID: string, sessionID: string): Promise<void> {
  if (!scope || !machineID || !sessionID) return;
  const db = await database();
  if (!db) return;
  try {
    await transact(db, "readwrite", (store) => { store.delete([scope, machineID, sessionID]); });
  } catch { /* best effort */ }
}

async function deleteByIndex(indexName: string, query: IDBValidKey): Promise<void> {
  const db = await database();
  if (!db) return;
  try {
    await transact(db, "readwrite", (store) => {
      const request = store.index(indexName).openKeyCursor(query);
      request.onsuccess = () => {
        const cursor = request.result;
        if (!cursor) return;
        store.delete(cursor.primaryKey);
        cursor.continue();
      };
    });
  } catch { /* best effort */ }
}

// Remove every cached page of one conversation across all credential scopes.
export async function deleteFeedCacheConversation(machineID: string, sessionID: string): Promise<void> {
  if (!machineID || !sessionID) return;
  await deleteByIndex(BY_SESSION, [machineID, sessionID]);
}

// Remove every cached page under one feed cache scope.
export async function deleteFeedCacheScope(scope: string): Promise<void> {
  if (!scope) return;
  await deleteByIndex(BY_SCOPE, scope);
}

// Wipe every cached page and fence in-flight writes from older generations.
export async function clearFeedCacheIDB(): Promise<void> {
  wipeGeneration++;
  const db = await database();
  if (!db) return;
  try {
    await transact(db, "readwrite", (store) => { store.clear(); });
  } catch { /* best effort */ }
}

export const clearFeedCacheDB = clearFeedCacheIDB;
export const deleteSessionFeedCache = deleteFeedCacheConversation;
export const readSessionFeedCache = readFeedCachePage;
export const writeSessionFeedCache = writeFeedCachePage;
