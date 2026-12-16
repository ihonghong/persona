import { conversationDeleted, onConversationDeleted } from "./conversation-deleted";
// One main conversation's newest page, for rendering before the hub answers. This is never a source of authority.
import { BASE } from "./base";
import { credentialEpoch } from "./credential-epoch";
import type { AssistantInfo, Item } from "./types";
import { injectedOf } from "./injected";
import { hasPrivateRefusal, publicRefusalItem } from "./refusal-public";
import { taskCalls } from "./task-association";

const PREFIX = "persona.feedCache.v1:";
export const FEED_CACHE_MAX_BYTES = 256 * 1024;
export const FEED_CACHE_MAX_ITEMS = 200;
/** Per-session budget for the in-memory mirror and IndexedDB pages; the store-wide LRU cap is 50 MiB. */
export const FEED_CACHE_MAX_SESSION_BYTES = 4 << 20;
export const FEED_CACHE_MAX_SESSION_ITEMS = 2000;
const DATA_IMAGE_URI = /data:image\/[^\s;,]+;base64,[^\s"'<>)]*/gi;
const DATA_IMAGE_TEST = /data:image\/[^\s;,]+;base64,/i;
const encoder = new TextEncoder();

export interface FeedCache {
  machineID: string;
  sessionID: string;
  manager?: string;
  items: Item[];
  hasMore: boolean;
  history?: string;
  clearFloorSeq?: number;
  /** The last transcript line this cached page covers continuously (the sync cursor). */
  coveredSeq?: number;
  /** The session rev this page was read at. */
  rev?: number;
  /** When this cached page was last written, in milliseconds. */
  updatedAt?: number;
}

// This 64-bit FNV-1a fingerprint avoids copying the token into another storage key; it is not a security
// boundary, since persona.token already stores the credential in the same localStorage. feedCacheScope clears
// all cached feeds when the hub or account identity changes, so cache partitioning needs no cryptographic hash.
export function fingerprint(value: string): string {
  let hash = 0xcbf29ce484222325n;
  for (const byte of encoder.encode(value)) hash = BigInt.asUintN(64, (hash ^ BigInt(byte)) * 0x100000001b3n);
  return hash.toString(16).padStart(16, "0");
}

/** Includes the proxy prefix: two hubs behind the same origin must not share their cached conversation. */
export function feedCacheKey(hub: string, token: string, deviceID = "", epoch = ""): string | null {
  if (!token) return null;
  // A saved device id can be stale after pasting a different jd_ token or pairing against an older hub.
  return `${PREFIX}${fingerprint(hub)}:${fingerprint(JSON.stringify(epoch ? [deviceID, token, epoch] : [deviceID, token]))}`;
}

let generation = 0;
let identity = "";
let key: string | null = null;

/** Capture before starting a read. Its in-memory generation also fences logout followed by the same login. */
export function feedCacheScope(): string | null {
  try {
    const token = localStorage.getItem("persona.token") ?? "";
    const deviceID = localStorage.getItem("persona.tokenId") ?? "";
    const hub = location.origin + BASE;
    const epoch = credentialEpoch();
    const now = JSON.stringify([hub, token, deviceID, epoch]);
    if (identity !== now) {
      if (identity) clearFeedCache();
      identity = now;
      key = feedCacheKey(hub, token, deviceID, epoch);
    }
    return key ? `${key}.${generation}` : null;
  } catch {
    return null;
  }
}

/** Sign-out and credential replacement remove every cached feed of this origin, including other proxy prefixes. */
export function clearFeedCache(): void {
  generation++;
  clearMemoryPages();
  try {
    for (let i = localStorage.length - 1; i >= 0; i--) {
      const stored = localStorage.key(i);
      if (stored?.startsWith(PREFIX)) localStorage.removeItem(stored);
    }
  } catch { /* Storage can be disabled or full; caching must never prevent signing out. */ }
  syncRun(0);
}

const storageKey = (scope: string) => scope.slice(0, scope.lastIndexOf("."));

/** Another cache's key under the same hub and sign-in (lib/extension-slots.ts, lib/extension-view-cache.ts), null once
 *  `scope` is not the current one: it starts with the feed's, so signing out or new credentials remove it too. */
export const scopedKey = (scope: string | null, name: string) => (scope && scope === feedCacheScope() ? `${storageKey(scope)}:${name}` : null);

export function discardFeedCache(scope: string | null, mid?: string, sid?: string): void {
  if (!scope || scope !== feedCacheScope()) return;
  let raw: string | null = null;
  try { raw = localStorage.getItem(storageKey(scope)); localStorage.removeItem(storageKey(scope)); } catch { /* Best effort. */ }
  if (mid && sid) memoryPages.delete(memoryKey(scope, mid, sid));
  syncRun(1, scope, raw, mid, sid);
}

function exceedsMaxBytes(raw: string): boolean {
  if (raw.length > FEED_CACHE_MAX_BYTES) return true;
  if (raw.length * 3 <= FEED_CACHE_MAX_BYTES) return false;
  return encoder.encode(raw).length > FEED_CACHE_MAX_BYTES;
}

const object = (value: unknown): value is Record<string, unknown> => !!value && typeof value === "object" && !Array.isArray(value);
const strings = (value: Record<string, unknown>, fields: string[]) => fields.every((field) => value[field] === undefined || typeof value[field] === "string");
const numbers = (value: Record<string, unknown>, fields: string[]) => fields.every((field) => value[field] === undefined || (typeof value[field] === "number" && Number.isFinite(value[field])));
export function validItem(value: unknown): value is Item {
  if (!object(value) || typeof value.id !== "string" || !value.id || !Number.isSafeInteger(value.seq)) return false;
  if (!["user", "assistant", "system"].includes(String(value.role))) return false;
  if (!["text", "thinking", "tool_use", "tool_result", "notice", "image", "fold", "recap"].includes(String(value.kind))) return false;
  if (!strings(value, ["text", "ts", "tool_use_id", "tool_name", "from", "client_msg_id", "source_fingerprint"]) || !numbers(value, ["full_size"])) return false;
  if (["is_error", "queued", "wake"].some((field) => value[field] !== undefined && typeof value[field] !== "boolean")) return false;
  if (value.tool_input !== undefined && !object(value.tool_input)) return false;
  const sub = (key: string, check: (v: Record<string, unknown>) => boolean) =>
    value[key] === undefined || (object(value[key]) && check(value[key] as Record<string, unknown>));
  const list = (v: Record<string, unknown>, key: string, check: (x: Record<string, unknown>) => boolean) =>
    v[key] === undefined || (Array.isArray(v[key]) && (v[key] as unknown[]).every((x) => object(x) && check(x)));
  if (!sub("image", (v) => typeof v.mime === "string" && numbers(v, ["size", "width", "height"])
    && (v.lazy === undefined || typeof v.lazy === "boolean"))) return false;
  if (!sub("compact", (v) => strings(v, ["trigger"]) && numbers(v, ["pre_tokens"])
    && (v.notes === undefined || (Array.isArray(v.notes) && v.notes.every((note) => typeof note === "string"))))) return false;
  if (!sub("source", (v) => typeof v.kind === "string" && strings(v, ["conversation_id", "title"]))) return false;
  if (!sub("injected", (v) => typeof v.kind === "string" && typeof v.line === "string"
    && strings(v, ["state", "title", "machine", "todo_id", "detail"]))) return false;
  if (!sub("task", (v) => typeof v.kind === "string" && typeof v.status === "string"
    && strings(v, ["title", "task_id", "tool_use_id", "output_file", "detail"]) && numbers(v, ["exit_code"]))) return false;
  if (!sub("fold", (v) => {
    if (![v.items, v.tools, v.thoughts, v.through_seq].every(Number.isFinite) || !strings(v, ["until", "through_id"])) return false;
    if (!list(v, "images", (x) => strings(x, ["item_id", "tool_use_id", "tool", "source", "path", "machine", "mime"])
      && numbers(x, ["size", "width", "height"]))) return false;
    if (!list(v, "tasks", (x) => strings(x, ["replace", "source_item_id", "source_tool_use_id"]) && numbers(x, ["source_seq"])
      && Array.isArray(x.entries) && x.entries.every((entry) => object(entry) && typeof entry.id === "string"
        && strings(entry, ["subject", "description", "status"])))) return false;
    return v.changes == null || (Array.isArray(v.changes) && v.changes.every((change) => object(change) && typeof change.path === "string"
      && typeof change.add === "number" && typeof change.del === "number" && Number.isFinite(change.add) && Number.isFinite(change.del)
      && typeof change.exact === "boolean"));
  })) return false;
  return true;
}

export function validFeed(value: unknown): value is FeedCache {
  return object(value) && typeof value.machineID === "string" && !!value.machineID && typeof value.sessionID === "string" && !!value.sessionID
    && (value.manager === undefined || typeof value.manager === "string") && (value.history === undefined || typeof value.history === "string")
    && typeof value.hasMore === "boolean" && Array.isArray(value.items) && value.items.length <= FEED_CACHE_MAX_ITEMS && value.items.every(validItem)
    && numbers(value, ["clearFloorSeq", "coveredSeq", "rev", "updatedAt"]);
}

/** Live session metadata from the sidebar store compared with a cached page. */
export interface FeedCacheLive {
  rev?: number;
  updatedAt?: string;
  clearFloorSeq?: number;
}

/** True when the session list moved past the cached page: its rev advanced, `updated_at` is materially newer, or the
 *  clear boundary advanced. Unknown live metadata never marks a page stale. */
export function feedCacheStale(page: FeedCache, live: FeedCacheLive): boolean {
  const updated = live.updatedAt ? Date.parse(live.updatedAt) : NaN;
  return (live.rev !== undefined && live.rev > 0 && (page.rev ?? 0) < live.rev)
    || (Number.isFinite(updated) && (page.updatedAt === undefined ? page.rev === undefined : updated > page.updatedAt + 1000))
    || (live.clearFloorSeq ?? 0) > (page.clearFloorSeq ?? 0);
}

/** Drops cached items at or before the clear boundary. Returns null when no post-clear cached item remains, so cleared
 *  history is never shown. */
export function feedCacheAfterClear(page: FeedCache, floor?: number): FeedCache | null {
  const clear = Math.max(page.clearFloorSeq ?? floor ?? -1, floor ?? -1);
  if (clear < 0) return page;
  const items = page.items.filter((item) => item.seq > clear);
  if (page.items.length > 0 && !items.length) return null;
  return { ...page, items, clearFloorSeq: clear };
}

// Keep lazy image metadata, including dimensions, so the normal image component can load bytes from the hub.
export function withoutImageBodies(this: Record<string, unknown>, name: string, value: unknown): unknown {
  if (name === "image" && object(value)) {
    const { data: _data, ...metadata } = value;
    return { ...metadata, lazy: true };
  }
  if (name === "data" && (this.type === "base64" || String(this.mime ?? this.media_type ?? "").startsWith("image/"))) return undefined;
  if (typeof value === "string") return value.length >= 19 && DATA_IMAGE_TEST.test(value) ? value.replace(DATA_IMAGE_URI, "[image omitted]") : value;
  return value;
}

function serializePage(page: FeedCache): string | null {
  let remaining = FEED_CACHE_MAX_BYTES;
  const tooLarge = Symbol();
  try {
    const raw = JSON.stringify(page, function (name, value) {
      const clean = withoutImageBodies.call(this, name, value);
      if (clean !== undefined) {
        remaining -= 1 + (typeof clean === "string" ? clean.length : 0) + (Array.isArray(this) ? 0 : name.length);
        if (remaining < 0) throw tooLarge;
      }
      return clean;
    });
    return exceedsMaxBytes(raw) ? null : raw;
  } catch (err) {
    if (err === tooLarge) return null;
    throw err;
  }
}

export function readFeedCache(scope: string | null = feedCacheScope()): FeedCache | null {
  if (!scope || scope !== feedCacheScope()) return null;
  let raw: string | null;
  try {
    raw = localStorage.getItem(storageKey(scope));
  } catch {
    return null;
  }
  if (raw === null) return null;
  try {
    if (!raw || exceedsMaxBytes(raw)) {
      discardFeedCache(scope);
      return null;
    }
    const parsed: unknown = JSON.parse(raw);
    if (!validFeed(parsed) || conversationDeleted(parsed.machineID, parsed.sessionID)) {
      discardFeedCache(scope);
      return null;
    }
    // A record with embedded image bytes was not written by this version. Never hydrate an unsanitized record.
    // Nor one an older version wrote with a refusal record's whole line in it (#2528): it is never shown again.
    if (JSON.stringify(parsed, withoutImageBodies) !== JSON.stringify(parsed) || containsCredential(raw) || parsed.items.some(hasPrivateRefusal)) {
      discardFeedCache(scope);
      return null;
    }
    return parsed;
  } catch {
    discardFeedCache(scope);
    return null;
  }
}

export function containsCredential(raw: string): boolean {
  let token = "";
  try {
    token = localStorage.getItem("persona.token") ?? "";
  } catch {
    return false;
  }
  return !!token && [token, encodeURIComponent(token), JSON.stringify(token).slice(1, -1)].some((value) => raw.includes(value));
}

const userQuestion = (item: Item) => item.role === "user" && item.kind === "text" && !item.queued && !item.wake && !injectedOf(item);

// A retained report must not lose the earlier launch it belongs under. Extend the contiguous prefix, including that
// call's user turn, rather than caching a detached call that would break paging coverage.
function extendReportStart(items: Item[], start: number, earliest: number): number | null {
  let calls: Map<string, string> | undefined;
  const needed = new Set<string>();
  for (let at = items.length - 1; at >= 0 && (at >= start || needed.size); at--) {
    if (at < earliest) return null;
    const item = items[at];
    if (item.task?.kind === "agent") {
      const call = item.tool_use_id || item.task.tool_use_id || (calls ??= taskCalls(earliest ? items.slice(earliest) : items)).get(item.id);
      if (!call && earliest) return null;
      if (call) needed.add(call);
    }
    if (item.kind === "tool_use" && (item.tool_name === "Agent" || item.tool_name === "Task") && needed.delete(item.tool_use_id ?? "") && at < start) {
      start = at;
      while (start > 0 && !userQuestion(items[start])) {
        if (start <= earliest) return null;
        start--;
      }
    }
  }
  return start;
}

function windowStart(items: Item[], start: number, earliest: number): number {
  const extended = extendReportStart(items, start, earliest);
  if (extended === null) return -1;
  start = extended;
  while (start > 0 && start < items.length && items[start].seq === items[start - 1].seq) {
    if (start <= earliest) return -1;
    start--;
  }
  return start;
}

function turnsStart(items: Item[], turns: number, maxItems: number): number {
  const earliest = Math.max(0, items.length - maxItems);
  let start = items.length, found = 0;
  while (start > 0 && found < turns) {
    if (start <= earliest) return -1;
    if (userQuestion(items[--start])) found++;
  }
  return windowStart(items, start, earliest);
}

function tailStart(items: Item[], size: number, maxItems: number): number {
  const earliest = Math.max(0, items.length - maxItems);
  let start = Math.max(0, items.length - size);
  while (start < items.length && start > 0 && items[start].seq === items[start - 1].seq) start++;
  return start >= items.length ? -1 : windowStart(items, start, earliest);
}

/** Newest two turns, then one turn, then progressively smaller newest item tails; whichever first fits the caller's
 *  item count and byte budget is cached with `hasMore` set when older items were left out. */
function feedCacheStarts(items: Item[], maxItems: number): number[] {
  const starts: number[] = [];
  const add = (start: number) => {
    if (start >= 0 && !starts.includes(start)) starts.push(start);
  };
  add(turnsStart(items, 2, maxItems));
  add(turnsStart(items, 1, maxItems));
  for (let size = Math.min(maxItems, items.length); size > 0; size = size > 1 ? size >> 1 : 0) add(tailStart(items, size, maxItems));
  return starts;
}

export type FeedItemCleaner = (items: Item[]) => Item[] | null;

function cleanCacheItems(items: Item[]): Item[] | null {
  try {
    return JSON.parse(JSON.stringify(items.map(publicRefusalItem), withoutImageBodies)) as Item[];
  } catch {
    return null;
  }
}

/** Build the first cache page whose slice fits `fits`, degrading from two turns to one turn to a bounded item tail. */
export function selectFeedCachePage(
  value: FeedCache,
  maxItems: number,
  fits: (page: FeedCache) => boolean,
  clean: FeedItemCleaner = (items) => items.map(publicRefusalItem),
): FeedCache | null {
  if (conversationDeleted(value.machineID, value.sessionID)) return null;
  const items = value.items;
  const starts = items.length ? feedCacheStarts(items, maxItems) : [0];
  for (const start of starts) {
    const cleaned = clean(start ? items.slice(start) : items);
    if (!cleaned) continue;
    const page: FeedCache = {
      machineID: value.machineID, sessionID: value.sessionID, manager: value.manager,
      items: cleaned, hasMore: value.hasMore || start > 0, history: value.history,
      clearFloorSeq: value.clearFloorSeq, coveredSeq: value.coveredSeq, rev: value.rev, updatedAt: value.updatedAt,
    };
    if (fits(page)) return page;
  }
  return null;
}

export function writeFeedCache(scope: string | null, value: FeedCache): boolean {
  if (conversationDeleted(value.machineID, value.sessionID)) return false;
  if (!scope || scope !== feedCacheScope()) return false;
  try {
    const chosen: { raw?: string } = {};
    const page = selectFeedCachePage(value, FEED_CACHE_MAX_ITEMS, (candidate) => {
      const raw = serializePage(candidate);
      if (raw === null) return false;
      chosen.raw = raw;
      return true;
    });
    if (!page || chosen.raw === undefined) return false;
    if (containsCredential(chosen.raw)) return false;
    localStorage.setItem(storageKey(scope), chosen.raw);
    return true;
  } catch {
    return false;
  }
}

// Multi-session local-first pages live in IndexedDB (lib/feed-cache-idb.ts, orchestrated lazily by
// lib/feed-cache-sync.ts). The chat view installs the lazy runner; these tiny hooks keep the first screen lean.
/** Installed by the app when it loads the chat view: runs one lazy IndexedDB cache operation. */
export const feedCacheRunner: { run?: (op: number, ...args: unknown[]) => unknown } = {};

function syncRun(op: 0 | 1 | 2 | 3, ...args: unknown[]): void {
  feedCacheRunner.run?.(op, ...args);
}

// Every other chat's newest page, for reopening it at once while the hub refreshes it. Memory only, unlike the main
// conversation's above. The key starts with the scope, so another hub or login never matches an entry.
export const MEMORY_PAGES = 20;
export const memoryPages = new Map<string, FeedCache>();
const memoryKey = (scope: string, mid: string, sid: string) => JSON.stringify([scope, mid, sid]);

export function clearMemoryPages(): void {
  memoryPages.clear();
}

export function readMemoryPage(scope: string | null, mid: string, sid: string): FeedCache | null {
  if (conversationDeleted(mid, sid)) return null;
  if (!scope || scope !== feedCacheScope()) return null;
  const key = memoryKey(scope, mid, sid);
  const page = memoryPages.get(key);
  if (!page) return null;
  // A Map iterates in insertion order: the first key is always the least recently used.
  memoryPages.delete(key);
  memoryPages.set(key, page);
  return page;
}

export function discardMemoryPage(scope: string | null, mid: string, sid: string): void {
  if (scope) {
    memoryPages.delete(memoryKey(scope, mid, sid));
    syncRun(2, scope, mid, sid);
  }
}

function fitsMemoryBudget(page: FeedCache): boolean {
  let remaining = FEED_CACHE_MAX_SESSION_BYTES;
  function fits(value: unknown, depth: number): boolean {
    remaining -= 16 + (typeof value === "string" ? value.length * 2 : 0);
    if (remaining < 0 || depth > 32) return false;
    if (value && typeof value === "object") {
      for (const name in value) {
        remaining -= 2 * name.length;
        if (!fits((value as Record<string, unknown>)[name], depth + 1)) return false;
      }
    }
    return true;
  }
  return fits(page, 0);
}

/** An empty page is not kept: it would stand in for the loading state with nothing to show. A replacement that
 *  cannot be prepared leaves any existing valid snapshot in place. */
export function writeMemoryPage(scope: string | null, value: FeedCache): void {
  if (conversationDeleted(value.machineID, value.sessionID)) return;
  if (!scope || scope !== feedCacheScope()) return;
  const key = memoryKey(scope, value.machineID, value.sessionID);
  if (!value.items.length) {
    memoryPages.delete(key);
    return;
  }
  const page = selectFeedCachePage(value, FEED_CACHE_MAX_SESSION_ITEMS, fitsMemoryBudget, cleanCacheItems);
  if (!page) return;
  memoryPages.delete(key);
  memoryPages.set(key, page);
  if (memoryPages.size > MEMORY_PAGES) memoryPages.delete(memoryPages.keys().next().value!);
}

/** A confirmed main stays on its routing node when the new-chat default changes. */
export function mainConversationMachine(assistant: AssistantInfo | null | undefined): string | undefined {
  if (!assistant?.main) return assistant?.machine_id;
  return assistant.main_machine_id ||
    assistant.conversations.find((c) => c.session_id === assistant.main)?.machine_id ||
    assistant.machine_id;
}

// Do not retain a deleted transcript, including writes from an unmounting chat.
onConversationDeleted((mid, sid) => {
  for (const [key, page] of memoryPages) if (page.machineID === mid && page.sessionID === sid) memoryPages.delete(key);
  syncRun(3, mid, sid);
  const scope = feedCacheScope();
  if (!scope) return;
  try {
    const raw = localStorage.getItem(storageKey(scope));
    const page = raw ? JSON.parse(raw) as FeedCache : null;
    if (page?.machineID === mid && page.sessionID === sid) discardFeedCache(scope);
  } catch { /* A missing cache never blocks deletion. */ }
});
