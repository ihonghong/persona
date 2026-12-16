import { conversationDeleted, onConversationDeleted } from "../../lib/conversation-deleted";
// A session's items: the newest page over HTTP, then live over the WebSocket (docs/protocol/protocol.md "Continuity of items").
import { startTransition, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { api, ApiError, credentialOwner, errorText, HubTimeoutError, isAbort, isNetworkFailure, READ_TIMEOUT_MS, sessionHistoryNotFound, sessionPath } from "../../lib/api";
import { noteItemsRead, PAGE, takeEarlyItems } from "../../lib/early-reads";
import { isProgramError } from "../../lib/network-failure";
import { sessionLoadError } from "../../lib/session-link";
import { getState, listenSession, markConversationDeleted, send, type ItemsEvent } from "../../lib/store";
import { afterPull, afterPush, FRESH_TALLY, newestItemAt, notLive as tallyNotLive, RevWatch, shouldPull, type StaleTally } from "../../lib/stale-page";
import { foldsNeedingBoundaryRecovery, insideFold, isUserInput, mergeItems, segments, withoutFolded } from "../../lib/turns";
import { isEcho, type Sent } from "../../lib/echo";
import { chosenManager } from "../../lib/manager-choice";
import { discardFeedCache, discardMemoryPage, feedCacheAfterClear, feedCacheRunner, feedCacheScope, feedCacheStale, readFeedCache, readMemoryPage, writeFeedCache, writeMemoryPage, type FeedCache, type FeedCacheLive } from "../../lib/feed-cache";
import type { BranchSummary, Item, ItemsPage } from "../../lib/types";
import { createTextThrottle, type TextThrottle } from "../../ui/stream/throttle";
import { unlandedLive } from "../../lib/live-text";

// The IndexedDB orchestration rides in the existing lazy reconcile chunk; register its runner when this view loads.
const feedCacheIDBSupported = () => typeof globalThis.indexedDB !== "undefined";
feedCacheRunner.run = (op, ...args) => op === 6 || feedCacheIDBSupported()
  ? loadReconcile().then((m) => m?.runFeedCacheSync(op, ...args)) : undefined;
import { injectedOf } from "../../lib/injected";
import { clearLive } from "../../lib/live";
import { endPull, pullKey as gateKeyOf, resetPullGatesForTests, startPull } from "../../lib/pull-gate";
import { archivedNow } from "../../lib/agent-archives";
import { createItemCoalescer, type ItemCoalescer } from "../../lib/item-coalescer";

type ReconcileModule = typeof import("../../lib/transcript-reconcile");
let cachedReconcile: ReconcileModule["reconcileHistoryTail"] | undefined;
let reconcileLoad: Promise<ReconcileModule | undefined> | undefined;

function loadReconcile(): Promise<ReconcileModule | undefined> {
  return reconcileLoad ??= import("../../lib/transcript-reconcile").then(
    (m) => {
      cachedReconcile = m.reconcileHistoryTail;
      return m;
    },
    () => {
      reconcileLoad = undefined;
      return undefined;
    },
  );
}

function preloadReconcile(): Promise<ReconcileModule["reconcileHistoryTail"] | undefined> {
  return loadReconcile().then((m) => m?.reconcileHistoryTail);
}


/** How often a page checks whether it is behind (a pure comparison; nothing is asked unless it is, lib/stale-page.ts). */
const STALE_TICK_MS = 2000;
// Give the reply item time to follow the idle status when the stream's end event is missing.
const IDLE_PREVIEW_GRACE_MS = 2000;
/** When each session was last asked for what its stream may have lost: kept across remounts, so reopening a page does not ask again at once. */
const lastPulls = new Map<string, number>();
/** After an older page fails, loadEarlier waits this long before asking again (scrolling at the top calls it on every tick), doubling up to the cap. */
const EARLIER_RETRY_MS = 3000;
const EARLIER_RETRY_MAX_MS = 30_000;
/** Coalesce live push cache writes so WS bursts do not serialize the main-chat cache on every frame. */
export const FEED_CACHE_SAVE_MS = 1000;
/** Batches at or above this size commit in a React transition so large backlog frames do not block input. */
const LARGE_ITEMS_BATCH_THRESHOLD = 100;
const MAX_OVERLAP_FRAMES = 64;
const MAX_OVERLAP_ITEMS = 2048;
const MAX_OVERLAP_BYTES = 256 * 1024;
const FOLLOWING_WINDOW_ITEMS = 128;
const MAX_BOUNDARY_FOLD_RECOVERIES = 8;

function overlapBytes(value: unknown, limit: number, depth = 0): number {
  if (typeof value === "string") return 8 + 2 * value.length;
  if (!value || typeof value !== "object") return 8;
  if (depth >= 16 || (Array.isArray(value) && value.length * 8 >= limit)) return limit;
  let size = 16;
  for (const key in value) {
    if (!Object.hasOwn(value, key)) continue;
    size += 8 + 2 * key.length;
    if (size >= limit) return limit;
    size += overlapBytes((value as Record<string, unknown>)[key], limit - size, depth + 1);
    if (size >= limit) return limit;
  }
  return size;
}

function followingWindowStart(rows: Item[], expanded: ReadonlyMap<string, { seq: number; through_seq: number } | undefined>): number {
  if (rows.length <= FOLLOWING_WINDOW_ITEMS) return 0;
  const cutsExpanded = (start: number) => {
    const first = rows[start].seq;
    for (const fold of expanded.values()) {
      if (fold && fold.through_seq >= first && (fold.seq < first || fold.seq === rows[start - 1].seq)) return true;
    }
    return false;
  };
  let turns = 0;
  for (let start = rows.length - 1; start >= rows.length - FOLLOWING_WINDOW_ITEMS; start--) {
    const row = rows[start];
    if (row.kind !== "text" || !isUserInput(row) || row.queued || row.wake || injectedOf(row)) continue;
    if (++turns < 2 || rows.length - start < FOLLOWING_WINDOW_ITEMS / 2) continue;
    while (start > 0 && rows[start - 1].seq === row.seq) start--;
    for (let index = 0; index < start; index++) {
      const older = rows[index];
      if (older.queued || (older.fold && older.fold.through_seq >= row.seq) ||
          (older.kind === "tool_use" && (older.tool_name === "Task" || older.tool_name === "Agent"))) return 0;
    }
    return start;
  }
  // No safe turn boundary (for example one very long turn): keep a hard newest window unless doing so would drop
  // a queued send, an open fold or a task whose live updates still need their visible owner.
  const start = rows.length - FOLLOWING_WINDOW_ITEMS;
  if (cutsExpanded(start)) return 0;
  const first = rows[start].seq;
  for (let index = 0; index < start; index++) {
    const older = rows[index];
    if (older.queued || (older.fold && older.fold.through_seq >= first) ||
        (older.kind === "tool_use" && (older.tool_name === "Task" || older.tool_name === "Agent"))) return 0;
  }
  return start;
}
/** Batches at or above this estimated payload size commit in a React transition so ~512 KiB WS chunks with fewer than 100 items do not freeze the main thread. */
export const LARGE_ITEMS_BYTES_THRESHOLD = 64 * 1024;

function estimateValueBytes(value: unknown, limit: number, depth = 0): number {
  if (limit <= 0 || value == null) return 0;
  if (typeof value === "string") return value.length;
  if (typeof value !== "object" || depth >= 4) return 0;
  let total = 0;
  for (const v of Array.isArray(value) ? value : Object.values(value)) {
    total += estimateValueBytes(v, limit - total, depth + 1);
    if (total >= limit) return total;
  }
  return total;
}

export function estimateBatchBytes(batch: Item[], limit = LARGE_ITEMS_BYTES_THRESHOLD): number {
  let total = 0;
  for (const item of batch) {
    total += (item.text?.length ?? 0) + (item.image?.data?.length ?? 0) + (item.fold?.latest_thinking?.text?.length ?? 0);
    if (total >= limit) return total;
    if (item.tool_input) total += estimateValueBytes(item.tool_input, limit - total);
    if (total >= limit) return total;
  }
  return total;
}

export function isLargeItemsBatch(batch: Item[]): boolean {
  return batch.length >= LARGE_ITEMS_BATCH_THRESHOLD ||
    estimateBatchBytes(batch, LARGE_ITEMS_BYTES_THRESHOLD) >= LARGE_ITEMS_BYTES_THRESHOLD;
}

// Independent newest-page reads still share one commit order across views of a session. Otherwise an older response
// can land after a newer one and roll its own view and the shared page cache back to a stale snapshot.
interface PageReadHub {
  committed: number;
  latestTicket: number;
  invalidThrough: number;
  reading: Set<AbortSignal>;
  listeners: Set<(page: ItemsPage, ticket: number) => void>;
  idle: Set<() => void>;
}
const pageReadHubs = new Map<string, PageReadHub>();
let nextPageReadTicket = 0;

function listenPageReads(key: string, listener: (page: ItemsPage, ticket: number) => void, onIdle: () => void): [PageReadHub, () => void] {
  let hub = pageReadHubs.get(key);
  if (!hub) {
    hub = { committed: 0, latestTicket: 0, invalidThrough: 0, reading: new Set(), listeners: new Set(), idle: new Set() };
    pageReadHubs.set(key, hub);
  }
  hub.listeners.add(listener);
  hub.idle.add(onIdle);
  return [hub, () => {
    hub.listeners.delete(listener);
    hub.idle.delete(onIdle);
    if (!hub.listeners.size && pageReadHubs.get(key) === hub) pageReadHubs.delete(key);
  }];
}

function finishPageRead(hub: PageReadHub, signal: AbortSignal): void {
  if (!hub.reading.delete(signal) || hub.reading.size > 0) return;
  for (const fn of [...hub.idle]) fn();
}

function publishPageRead(key: string, ticket: number, page: ItemsPage): void {
  const hub = pageReadHubs.get(key);
  if (!hub || hub.committed > ticket) return;
  hub.committed = ticket;
  for (const listener of [...hub.listeners]) listener(page, ticket);
  if (!page.fallback && hub.invalidThrough < ticket) hub.invalidThrough = 0;
}

function pageReadSuperseded(key: string, ticket: number): boolean {
  return (pageReadHubs.get(key)?.committed ?? 0) > ticket;
}

interface EarlierRead {
  controller: AbortController;
  promise: Promise<symbol | undefined>;
  page?: symbol;
}

export function waitForEarlierRetry(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const settle = () => {
      clearTimeout(timer);
      signal.removeEventListener("abort", settle);
      resolve();
    };
    const timer = window.setTimeout(settle, ms);
    signal.addEventListener("abort", settle, { once: true });
  });
}

/** Bounded short-backoff waits for retrying a failed newest-page `/items` read when empty or unanchored. */
export const ITEMS_AUTO_RETRY_DELAYS_MS = [2_000, 5_000, 10_000] as const;

export type ItemsErrorKind = "timeout" | "failed" | "unavailable";

/** Classifies a newest-page `/items` error for user copy and bounded auto-retry eligibility. */
export function classifyItemsError(e: unknown): { kind: ItemsErrorKind; retryable: boolean } {
  if (isAbort(e) || isProgramError(e)) return { kind: "failed", retryable: false };
  if (isNotLoaded(e)) return { kind: "unavailable", retryable: false };
  if (e instanceof HubTimeoutError) return { kind: "timeout", retryable: true };
  if (isNetworkFailure(e)) return { kind: "failed", retryable: true };
  if (e instanceof ApiError) {
    if (e.code === "conversation_deleted") return { kind: "unavailable", retryable: false };
    if (e.code === "timeout" || e.status === 504 || e.status === 408) return { kind: "timeout", retryable: true };
    if (e.code === "assistant_offline" || e.code === "agent_stopped") return { kind: "unavailable", retryable: false };
    if (e.status === 429 || (e.status >= 500 && e.status < 600)) return { kind: "failed", retryable: true };
    if (e.status >= 400 && e.status < 500) return { kind: "unavailable", retryable: false };
    return { kind: "failed", retryable: false };
  }
  if (e instanceof Error && /\b(timed?\s*out|timeout)\b/i.test(e.message)) {
    return { kind: "timeout", retryable: true };
  }
  return { kind: "failed", retryable: false };
}

/** The first page refused because reading it would start the agent: one its engine let go (Paseo's closed and archived
 *  agents), which only a watched chat reads (docs/integrations/paseo.md "Content", #8132). The subscribe that follows
 *  loads it, and its backlog brings the page. */
const isNotLoaded = (e: unknown) => e instanceof ApiError && e.code === "not_loaded";

/** Tests only: forget the asks, as a fresh page load does (each sync case starts its clock at the same moment again). */
export function resetStalePullsForTests() {
  lastPulls.clear();
  resetPullGatesForTests();
}

export interface Transcript {
  items: Item[];
  /** Identity of the currently loaded history, independent of how many earlier pages are visible. */
  history?: string;
  clearFloorSeq?: number;
  beforeClear?: boolean;
  applyClear?: (history: string, floor: number) => void;
  /** Monotonic counter bumped whenever a full-page replacement commits (e.g. history rewrite or gap-fill fallback). */
  replaceEpoch?: number;
  /** Monotonic counter bumped when a history token rotates via non-destructive tail reconciliation. */
  reconcileEpoch?: number;
  /** Monotonic counter bumped whenever a newest-page read without a fallback commits. */
  pageEpoch?: number;
  /** True when live pushes or after_seq pulls arrived/recovered after the last newest-page read without a fallback. */
  liveUpdatedAfterPage?: boolean;
  /** A history rewrite / full-page replacement is currently in flight. */
  replacing?: boolean;
  loading: boolean;
  /** The hub's first page came or failed: until then a cached page says nothing about what went in since. */
  firstRead: boolean;
  /** The first page settled. Call when the timeline has a visible message. */
  onFirstVisibleItems?: () => void;
  /** The latest page came from a degraded durable-history fallback (`ItemsPage.fallback`) and may lag behind live items. */
  partial?: boolean;
  error: string;
  /** Error from the newest-page `/items` read (distinct from `loadEarlier` paging errors). */
  pageError?: string;
  /** Classified kind of `pageError` for clear timeout vs failure messaging. */
  pageErrorKind?: ItemsErrorKind;
  /** True once a non-fallback newest tail page or authoritative replay has anchored this view. */
  anchored?: boolean;
  /** True while a bounded automatic retry of the newest `/items` page is currently in flight. */
  retrying?: boolean;
  /** True while a bounded automatic retry timer is waiting to fire. */
  autoRetryPending?: boolean;
  hasMore: boolean;
  loadingEarlier: boolean;
  /** Identifies the last older page applied to items. */
  earlierPage?: symbol;
  /** Returns the page's identity if older items were queued. Navigation may wait out a failed read's backoff. */
  loadEarlier: (options?: { waitForRetry?: boolean; beforeClear?: boolean }) => Promise<symbol | undefined>;
  expandFold: (fold: Item) => Promise<boolean | void>;
  /** The reply as it is written, before the transcript has it: the headless assistant's, or an agent's as Claude shows it
   *  (a Claude session Persona started; docs/integrations/claude-integration.md "Live replies"). "" for none. */
  streaming: string;
  /** The stream ended while its final transcript item is still on the way. */
  streamEnded?: boolean;
  /** Transcript cursor when the reply preview arrived. A newer user echo belongs to a different turn. */
  streamEndedThrough?: number;
  /** The stream keeps losing items (the page got them by asking): say so, with a reload. */
  notLive: boolean;
  /** A user-triggered reload is currently in flight. */
  reloading?: boolean;
  /** Detached rewound branches at the tail when no replacement message has been sent yet (#18238). */
  tailBranches?: BranchSummary[];
  /** Cached items are older than the session list's rev/updated_at and the background sync has not settled yet. */
  cacheRefreshing?: boolean;
  reload: () => void;
  /** Silent background page read (no spinner or WS resubscribe unless history changed). */
  refresh?: () => Promise<void> | void;
}

/** One delta: the reply so far is throttled; "" (the turn's end) goes out at once and drops what was pending. */
export function applyDelta(t: TextThrottle, text: string): void {
  if (text) t.push(text);
  else t.flush("");
}

export interface TranscriptCache {
  scope: string;
  manager?: string;
  /** Main conversation: its page is also mirrored in localStorage (feed-cache.ts), while other conversations only
   *  use the shared memory page and IndexedDB store. */
  main?: boolean;
}

/** Without `cache` the page comes from this tab's memory, then its mirrored IndexedDB page. */
function cachedPage(mid: string, sid: string, cache?: TranscriptCache): FeedCache | null {
  if (!cache) return readMemoryPage(feedCacheScope(), mid, sid);
  const page = readMemoryPage(cache.scope, mid, sid) ?? (cache.main !== false ? readFeedCache(cache.scope) : null);
  return page?.machineID === mid && page.sessionID === sid && (page.manager ?? "") === (cache.manager ?? "") ? page : null;
}

/** The sidebar store's live row for this session: rev, updated_at and any clear boundary known to the client. */
function liveSessionMeta(mid: string, sid: string, opts: { rev?: number; updatedAt?: string; clearFloorSeq?: number }): FeedCacheLive {
  const row = getState().sessions[mid]?.find((session) => session.session_id === sid) as { rev?: number; updated_at?: string; clear_floor_seq?: number } | undefined;
  return { rev: opts.rev ?? row?.rev, updatedAt: opts.updatedAt ?? row?.updated_at, clearFloorSeq: opts.clearFloorSeq ?? row?.clear_floor_seq };
}

/** `updatedAt` and `rev`: the session's `updated_at` and `rev` from the list (a subagent's `updated_at` from its parent's;
 *  it has no rev), what the stale-page check compares; the hub's `revs` event moves the rev too.
 *  `assistant`: a Persona conversation hands the preview over to the latest saved reply. An Agent's transcript
 *  replaces its live words by their start. */
const NO_TAIL_BRANCHES: BranchSummary[] = [];

export function useTranscript(mid: string, sid: string, opts: {
  starting?: boolean;
  updatedAt?: string;
  rev?: number;
  /** The session's live clear boundary, when the sidebar store knows it. */
  clearFloorSeq?: number;
  cache?: TranscriptCache;
  assistant?: boolean;
  idle?: boolean;
  /** The optimistic input where a new preview would appear. */
  pendingInput?: () => Sent | undefined;
  readOnly?: boolean;
  onNewestItemsRequested?: () => void;
  onFirstItemsRead?: () => void;
  isFollowing?: () => boolean;
} = {}): Transcript {
  const [initialState] = useState(() => {
    const raw = cachedPage(mid, sid, opts.cache);
    const page = raw ? feedCacheAfterClear(raw, liveSessionMeta(mid, sid, opts).clearFloorSeq) : null;
    return { page, raw: page ? raw : null };
  });
  const initial = initialState.page;
  const hydratedRaw = useRef<FeedCache | null>(initialState.raw);
  const [items, setItems] = useState<Item[]>(initial?.items ?? []);
  const [loading, setLoading] = useState(!initial);
  const [firstRead, setFirstRead] = useState(false);
  const [onFirstVisibleItems, setOnFirstVisibleItems] = useState<() => void>();
  const pendingFirstItemsRead = useRef<() => void>(undefined);
  const [partial, setPartial] = useState(false);
  const [error, setError] = useState("");
  const [pageError, setPageError] = useState("");
  const [pageErrorKind, setPageErrorKind] = useState<ItemsErrorKind | undefined>(undefined);
  const [anchored, setAnchored] = useState(false);
  const [retrying, setRetrying] = useState(false);
  const [autoRetryPending, setAutoRetryPending] = useState(false);
  // The latest page's read is unanswered or said its computer can't find this history (#11450): no older page is read,
  // which would answer an empty one, end paging and take the error away.
  const historyMissing = useRef(false);
  const [hasMore, setHasMore] = useState(initial?.hasMore ?? false);
  const hasMoreRef = useRef(hasMore);
  const updateHasMore = useCallback((next: boolean) => {
    hasMoreRef.current = next;
    setHasMore(next);
  }, []);
  const [loadingEarlier, setLoadingEarlier] = useState(false);
  const [earlierPage, setEarlierPage] = useState<symbol>();
  const [replaceEpoch, setReplaceEpoch] = useState(0);
  const [reconcileEpoch, setReconcileEpoch] = useState(0);
  const [pageEpoch, setPageEpoch] = useState(0);
  const [liveUpdatedAfterPage, setLiveUpdatedAfterPage] = useState(false);
  const [streaming, setStreaming] = useState("");
  const [streamEndedThrough, setStreamEndedThrough] = useState<number>();
  const settleIdlePreview = useRef<((preview: string) => void) | undefined>(undefined);
  const reread = useRef<(silent?: boolean) => Promise<void>>(() => Promise.resolve());
  const replacing = useRef(false);
  const [isReplacing, setIsReplacing] = useState(false);
  const setReplacing = useCallback((next: boolean) => {
    replacing.current = next;
    setIsReplacing(next);
  }, []);
  const [notLive, setNotLive] = useState(false);
  const [reloading, setReloading] = useState(false);
  const [tailBranches, setTailBranches] = useState<BranchSummary[]>(NO_TAIL_BRANCHES);
  const cacheScope = opts.cache?.scope;
  const cacheManager = opts.cache?.manager ?? "";
  const cacheMain = opts.cache?.main !== false;
  const memoryScope = cacheScope ? null : feedCacheScope();
  const discardCached = () => {
    if (!cacheScope) discardMemoryPage(memoryScope, mid, sid);
    else if (cacheMain) discardFeedCache(cacheScope, mid, sid);
    else discardMemoryPage(cacheScope, mid, sid);
  };
  // This is only the latest page and its live additions, never older pages or expanded folds.
  const snapshot = useRef<{ scope: string; page: FeedCache } | null>(initial && cacheScope ? { scope: cacheScope, page: initial } : null);
  const updatedAt = useRef(opts.updatedAt);
  updatedAt.current = opts.updatedAt;
  const rev = useRef(opts.rev);
  rev.current = opts.rev;
  const revWatch = useRef<RevWatch | null>(null); // the shown conversation's, for the list's rev as it changes
  const covered = useRef(0); // the last transcript line we have without a gap
  const committedWatermark = useRef<number | undefined>(undefined);
  const history = useRef("");
  const clearFloor = useRef(initial?.clearFloorSeq);
  const [beforeClear, setBeforeClear] = useState(false);
  const expandedClear = useRef(false);
  const beforeClearCursor = useRef<number | undefined>(undefined);
  const acceptClear = useRef<(history: string, floor: number) => void>(() => {});
  const applyClear = useCallback((history: string, floor: number) => acceptClear.current(history, floor), []);
  const itemsRef = useRef<Item[]>([]);
  itemsRef.current = items;
  const following = useRef(opts.isFollowing);
  following.current = opts.isFollowing;
  const pendingInput = useRef(opts.pendingInput);
  pendingInput.current = opts.pendingInput;
  const trimAfterPush = useRef(false);
  const trimmedSequence = useRef<number | undefined>(undefined);
  const recoverWindow = useRef<(sequence: number, recovered: Item[]) => void>(() => {});
  const trimVisible = useRef<(rows: Item[]) => void>(undefined);
  const activeSessionKey = useRef("");
  const preservedSameSession = useRef<{ key: string; items: Item[]; history: string; hasMore: boolean; clearFloor?: number; cut?: number } | null>(null);
  const gapTimer = useRef<number | undefined>(undefined);
  // Bumped whenever the shown conversation starts over (another session, or the file was rewritten): an older page or a
  // fold asked for before that is dropped when it lands, so it never merges into the conversation shown by then.
  const generation = useRef(0);
  const earlierInFlight = useRef<EarlierRead | null>(null);
  const expanded = useRef(new Map<string, NonNullable<Item["fold"]> & { seq: number }>());
  const autoExpandedFolds = useRef(new Set<string>());
  const foldReads = useRef(new Set<Promise<ItemsPage>>());
  const foldControllers = useRef(new Set<AbortController>());
  const rewrite = useRef<(history?: string) => void>(() => {}); // the effect's cache invalidation, shared with older-page reads below
  // The back-off after a failed older page: when loadEarlier may ask again, and how long the last wait was.
  const earlierRetryAt = useRef(0);
  const earlierWait = useRef(0);
  // The live text (the whole message so far: the assistant's about every 80 ms, an agent's a batch of lines at a time;
  // "" when it ends) re-renders the chat at most once per throttle interval (ui/stream/throttle.ts), the last one never
  // dropped; the end and the reply's item at once. Only the newest items touch it: an older page or an opened fold is
  // never the reply being written.
  const deltas = useRef<TextThrottle>(null!);
  deltas.current ??= createTextThrottle(setStreaming);
  const assistant = Boolean(opts.assistant);
  // Read-only audit views page over HTTP but never subscribe/unsubscribe or otherwise act as the visible chat.
  const readOnly = opts.readOnly === true;
  // an agent's last delta as it came, and what of it the page shows (lib/live-text.ts)
  const liveRaw = useRef("");
  const liveShown = useRef("");
  const coalescer = useRef<ItemCoalescer | null>(null);

  const apply = useCallback((batch: Item[], after?: () => void) => {
    if (!batch.length) {
      after?.();
      return;
    }
    if (isLargeItemsBatch(batch)) {
      startTransition(() => {
        setItems((have) => mergeItems(have, batch));
        after?.();
      });
      return;
    }
    setItems((have) => mergeItems(have, batch));
    after?.();
  }, []);

  const invalidateHistoryReads = useCallback((clearExpanded = true) => {
    generation.current++;
    foldReads.current.clear();
    for (const controller of foldControllers.current) controller.abort();
    foldControllers.current.clear();
    autoExpandedFolds.current.clear();
    if (clearExpanded) expanded.current.clear();
    const earlier = earlierInFlight.current;
    earlierInFlight.current = null;
    earlier?.controller.abort();
    earlierRetryAt.current = 0;
    earlierWait.current = 0;
  }, []);

  useLayoutEffect(() => {
    // A caller arriving after HTTP completes but before these items commit still joins that page.
    if (earlierPage && earlierInFlight.current?.page === earlierPage) earlierInFlight.current = null;
  }, [earlierPage]);

  useLayoutEffect(() => {
    let dead = false;
    let pageRequest = 0;
    let firstPageRead = true;
    let onFirstItemsRead = opts.onFirstItemsRead;
    let onNewestItemsRequested = opts.onNewestItemsRequested;
    const finishFirstItemsRead = () => {
      if (dead || !onFirstItemsRead) return;
      const callback = onFirstItemsRead;
      onFirstItemsRead = undefined;
      pendingFirstItemsRead.current = undefined;
      setOnFirstVisibleItems(undefined);
      callback();
    };
    let subscribed = false;
    let pendingResubscribe = false;
    let refused: number | undefined;
    let replacementReplay: ItemsEvent | undefined;
    let pendingDelta: string | undefined;
    let pendingEnd = false;
    let savePending = false;
    let saveTimer: number | undefined;
    let saveIdle: number | undefined;
    const cancelSave = () => {
      savePending = false;
      if (saveTimer !== undefined) {
        clearTimeout(saveTimer);
        saveTimer = undefined;
      }
      if (saveIdle !== undefined) {
        window.cancelIdleCallback?.(saveIdle);
        saveIdle = undefined;
      }
    };
    setReplacing(false);
    const pageReadKey = sessionPath(mid, sid);
    const ctl = new AbortController();
    let activePageCtl: AbortController | undefined;
    let autoRetryCtl: AbortController | undefined;
    let autoRetryTimer: number | undefined;
    let autoRetryAttempts = 0;
    let autoRetryEligible = false;
    let autoRetryDeferred = false;
    let autoRetryInFlight = false;
    let autoRetryRunId = 0;
    let lastFailureRetryable = false;
    let resumeRetryUsed = false;
    let hasPageError = false;
    let pullCtl: AbortController | undefined;
    let pendingGapFill = false;
    const clearAutoRetryTimer = () => {
      if (autoRetryTimer !== undefined) {
        clearTimeout(autoRetryTimer);
        autoRetryTimer = undefined;
      }
    };
    const stopAutoRetry = (resetAttempts = true) => {
      clearAutoRetryTimer();
      autoRetryEligible = false;
      autoRetryDeferred = false;
      if (resetAttempts) autoRetryAttempts = 0;
      if (!dead) setAutoRetryPending(false);
      if (autoRetryCtl) {
        const current = autoRetryCtl;
        autoRetryCtl = undefined;
        current.abort();
      }
      if (autoRetryInFlight) {
        autoRetryRunId++;
        autoRetryInFlight = false;
        if (!dead) setRetrying(false);
      }
    };
    let afterCoalescedItems: (() => void) | undefined;
    const itemCoalescer = createItemCoalescer((batch) => {
      const after = afterCoalescedItems;
      afterCoalescedItems = undefined;
      apply(batch, after);
    });
    coalescer.current = itemCoalescer;
    // Older pages and folds still on their way were asked for from what is shown now: they must not land on what replaces it.
    const disownReads = (clearExpanded = true) => {
      invalidateHistoryReads(clearExpanded);
      setEarlierPage(undefined);
      setLoadingEarlier(false);
    };
    const offDeleted = onConversationDeleted((machine, session) => {
      if (machine !== mid || session !== sid) return;
      dead = true;
      stopAutoRetry(true);
      clearTimeout(refused);
      refused = undefined;
      cancelSave();
      clearTimeout(emptyConfirmTimer);
      emptyConfirmTimer = undefined;
      emptyConfirmKey = "";
      pendingGapFill = false;
      if (activePageCtl) {
        finishPageRead(pageHub, activePageCtl.signal);
        activePageCtl.abort();
        activePageCtl = undefined;
      }
      pullCtl?.abort();
      ctl.abort();
      itemCoalescer.cancel();
      if (coalescer.current === itemCoalescer) coalescer.current = null;
      disownReads();
      snapshot.current = null;
      preservedSameSession.current = null;
      setItems([]);
      setTailBranches(NO_TAIL_BRANCHES);
      setStreaming("");
      deltas.current.cancel();
      if (!readOnly) send({ type: "unsubscribe", machine_id: mid, session_id: sid });
    });
    disownReads();
    const live = liveSessionMeta(mid, sid, { rev: rev.current, updatedAt: updatedAt.current, clearFloorSeq: opts.clearFloorSeq });
    const dropCachedPage = () => {
      discardCached();
      snapshot.current = null;
    };
    const kept = snapshot.current;
    const rawCached = cacheScope && kept?.scope === cacheScope && kept.page.machineID === mid && kept.page.sessionID === sid && (kept.page.manager ?? "") === cacheManager
      ? kept.page : cachedPage(mid, sid, opts.cache);
    const cached = rawCached ? feedCacheAfterClear(rawCached, live.clearFloorSeq) : null;
    if (rawCached && !cached) dropCachedPage();
    hydratedRaw.current = cached ? rawCached : null;
    const sessionKey = `${cacheScope ?? memoryScope ?? feedCacheScope() ?? ""}\0${cacheManager}\0${mid}\0${sid}`;
    const sameSession = activeSessionKey.current === sessionKey && preservedSameSession.current?.key === sessionKey
      ? preservedSameSession.current : null;
    activeSessionKey.current = sessionKey;
    preservedSameSession.current = null;
    const preserved = sameSession ? {
      items: sameSession.items,
      history: sameSession.history,
      hasMore: sameSession.hasMore,
      clearFloorSeq: sameSession.clearFloor,
      cut: sameSession.cut,
    } : null;
    const seed = preserved ?? cached;
    let seedPage: FeedCache | null = cached;
    let seedItems: Item[] = seed?.items ?? [];
    trimmedSequence.current = preserved?.cut;
    setItems(seed?.items ?? []);
    setTailBranches(NO_TAIL_BRANCHES);
    setLoading(!seed);
    setFirstRead(false);
    setOnFirstVisibleItems(undefined);
    setPartial(false);
    setPageEpoch(0);
    setReconcileEpoch(0);
    setLiveUpdatedAfterPage(false);
    setError("");
    setPageError("");
    setPageErrorKind(undefined);
    setAnchored(false);
    setRetrying(false);
    setAutoRetryPending(false);
    historyMissing.current = false;
    updateHasMore(seed?.hasMore ?? false);
    setStreamEndedThrough(undefined);
    deltas.current.flush("");
    liveRaw.current = liveShown.current = "";
    covered.current = (seed as FeedCache | null)?.coveredSeq ?? 0;
    committedWatermark.current = undefined;
    history.current = seed?.history ?? "";
    clearFloor.current = seed?.clearFloorSeq;
    expandedClear.current = false;
    autoExpandedFolds.current.clear();
    beforeClearCursor.current = undefined;
    setBeforeClear(false);
    setNotLive(false);
    setReloading(false);
    let tally: StaleTally = FRESH_TALLY;
    let lastArrival = Date.now();
    let visibleSince = 0;
    let reloadInFlight: Promise<void> | null = null;
    let emptyConfirmTimer: number | undefined;
    let emptyConfirmKey = "";
    let hasTailBranches = false;
    const applyTailBranches = (next: BranchSummary[]) => {
      const normalized = next.length ? next : NO_TAIL_BRANCHES;
      hasTailBranches = normalized.length > 0;
      setTailBranches(normalized);
    };
    let ready = false; // the newest read has settled
    let authoritative = false; // a newest page was actually received for this history
    const setAuthoritative = (next: boolean) => {
      authoritative = next;
      if (!dead) setAnchored(next);
    };
    const needsTailRecovery = () => !dead && (itemsRef.current.length === 0 || !authoritative);
    const isPageHidden = () =>
      typeof document !== "undefined" && (document.hidden === true || document.visibilityState === "hidden");
    const isBrowserOffline = () => typeof navigator !== "undefined" && navigator.onLine === false;
    const isHiddenOrOffline = () => isPageHidden() || isBrowserOffline();
    let everAuthoritative = false; // stays true after any non-fallback snapshot in this mount
    let partialPage = false; // the newest committed page came from a degraded durable fallback
    let pulling = false;
    let checkedFor: string | undefined;
    // An ordinary first read covers the revision known at mount. An early page may predate it.
    const mountedRev = rev.current;
    const revs = new RevWatch(mountedRev);
    revWatch.current = revs;
    const pullKey = `${mid}/${sid}`;
    let latest = seedItems;
    let latestMore = seed?.hasMore ?? false;
    const forgetCachedPage = () => {
      dropCachedPage();
    };
    let prefixReplay: { through: number; nextFrom: number } | undefined;
    type PendingFrame = { items: Item[]; from?: number; to?: number; first?: number; last?: number; more?: boolean };
    let pendingFrames: (PendingFrame & { ticket: number; bytes: number })[] = [];
    let pendingItemCount = 0;
    let pendingBytes = 0;
    let pendingHistory = "";
    // The first read was refused as not_loaded (isNotLoaded): the chat keeps loading until the subscribe's items come,
    // instead of showing the refusal for the second or three the load takes (#8321). It shows the refusal, with Retry,
    // only when none came within a read's time (this timer): past the hub's own limits for a backlog (the watch's, then
    // the read's), so a backlog the hub could not read shows then too.
    const endRefused = (error = "") => {
      clearTimeout(refused);
      refused = undefined;
      if (dead) return;
      setError(error);
      hasPageError = Boolean(error);
      setPageError(error);
      setPageErrorKind(error ? "unavailable" : undefined);
      setLoading(false);
      setFirstRead(true);
    };
    const recovered = (restored?: Item[]) => {
      if (restored?.some(row => row.seq === trimmedSequence.current)) trimmedSequence.current = undefined;
      historyMissing.current = false;
      hasPageError = false;
      lastFailureRetryable = false;
      resumeRetryUsed = false;
      stopAutoRetry(true);
      setError("");
      setPageError("");
      setPageErrorKind(undefined);
    };
    const markPartial = (gapFill = false) => {
      partialPage = true;
      setPartial(true);
      setNotLive(true);
      if (gapFill) {
        cancelSave();
        if (covered.current > 0) queueGapFill();
      }
    };
    const clearPending = (nextHistory = "", throughTicket = Infinity) => {
      replacementReplay = undefined;
      pendingFrames = pendingFrames.filter(frame => frame.ticket > throughTicket);
      pendingItemCount = pendingFrames.reduce((count, frame) => count + frame.items.length, 0);
      pendingBytes = pendingFrames.reduce((count, frame) => count + frame.bytes, 0);
      pendingHistory = nextHistory;
      pendingDelta = undefined;
      pendingEnd = false;
    };
    // The newest page may start after everything the cached one holds, with turns missing between them: showing both
    // would hide that hole, so the page takes over and older history loads on scroll.
    const skipsCached = (page: Item[]) => page.length > 0 && page[0].seq > (seedItems.at(-1)?.seq ?? Infinity);
    const save = () => {
      // A window cut inside one sequence is recoverable through Load earlier, but must not become a fresh cache page.
      if (trimmedSequence.current !== undefined) return;
      const stampedAt = Date.now();
      const page: FeedCache = {
        machineID: mid, sessionID: sid, items: latest, hasMore: latestMore, history: history.current || undefined,
        clearFloorSeq: clearFloor.current, coveredSeq: covered.current,
        rev: revs.value ?? rev.current, updatedAt: stampedAt,
      };
      const scope = cacheScope ?? memoryScope;
      if (!scope) return;
      const assistantState = getState().assistant;
      if (cacheScope) {
        if ((chosenManager() ?? "") !== cacheManager
          || (cacheMain && assistantState && (assistantState.main !== sid || assistantState.machine_id !== mid))) return;
        page.manager = cacheManager;
        snapshot.current = { scope: cacheScope, page };
      }
      writeMemoryPage(scope, page);
      void feedCacheRunner.run?.(4, scope, page, covered.current, page.rev, stampedAt);
      if (cacheScope && cacheMain) writeFeedCache(cacheScope, page);
    };
    const flushSave = () => {
      const pending = savePending;
      cancelSave();
      if (!pending || dead || replacing.current || !ready) return;
      save();
    };
    const scheduleSave = () => {
      savePending = true;
      if (saveTimer !== undefined || saveIdle !== undefined) return;
      saveTimer = window.setTimeout(() => {
        saveTimer = undefined;
        if (!savePending || dead || replacing.current || !ready) return;
        if (typeof window.requestIdleCallback === "function") {
          saveIdle = window.requestIdleCallback(() => {
            saveIdle = undefined;
            flushSave();
          }, { timeout: FEED_CACHE_SAVE_MS });
        } else {
          flushSave();
        }
      }, FEED_CACHE_SAVE_MS);
    };
    const recordPending = (e: Pick<ItemsEvent, "items" | "from_seq" | "to_seq" | "more_after">) => {
      const ticket = pageHub.latestTicket;
      if (!pageHub.reading.size || ticket <= Math.max(pageHub.committed, pageHub.invalidThrough)) return;
      const b = e.items ?? [];
      if (b.length || e.from_seq !== undefined || e.to_seq !== undefined || e.more_after) {
        const bytes = overlapBytes(b, MAX_OVERLAP_BYTES - pendingBytes + 1);
        if (pendingFrames.length >= MAX_OVERLAP_FRAMES || pendingItemCount + b.length > MAX_OVERLAP_ITEMS || pendingBytes + bytes > MAX_OVERLAP_BYTES) {
          pageHub.invalidThrough = ticket;
          pendingFrames = [];
          pendingItemCount = 0;
          pendingBytes = 0;
          return;
        }
        let first: number | undefined;
        let last: number | undefined;
        for (const item of b) {
          if (first === undefined || item.seq < first) first = item.seq;
          if (last === undefined || item.seq > last) last = item.seq;
        }
        pendingFrames.push({ ticket, bytes, items: b, from: e.from_seq, to: e.to_seq, first, last, more: e.more_after });
        pendingItemCount += b.length;
        pendingBytes += bytes;
      }
    };
    const remember = (batch: Item[], gap = false) => {
      latest = mergeItems(latest, batch);
      trimAfterPush.current = batch.length > 0 && !gap;
      if (gap) cancelSave();
      else if (ready) scheduleSave(); // a page with a hole is not kept: the fill saves once it is closed
    };
    trimVisible.current = (rows) => {
      if (!trimAfterPush.current) return;
      trimAfterPush.current = false;
      if (!ready || !authoritative || partialPage || replacing.current || earlierInFlight.current || foldReads.current.size || expandedClear.current ||
          !following.current?.() || pendingGapFill || gapTimer.current !== undefined || pageHub.reading.size) return;
      const start = followingWindowStart(rows, expanded.current);
      if (!start) return;
      const tail = rows.slice(start);
      const first = tail[0].seq;
      trimmedSequence.current = rows[start - 1].seq === first ? first : undefined;
      setItems(have => have === rows ? tail : have);
      updateHasMore(true);
      for (const [id, fold] of expanded.current) if (fold && fold.through_seq < first) expanded.current.delete(id);
      const keep = new Set(tail.map(row => row.id));
      if (latest.some(row => !keep.has(row.id))) {
        latest = latest.filter(row => keep.has(row.id));
        latestMore = true;
        scheduleSave();
      }
    };
    recoverWindow.current = (sequence, recovered) => {
      if (trimmedSequence.current !== sequence) return;
      latest = mergeItems(latest, recovered.filter(row => row.seq === sequence));
      // The trim already made latestMore true; older recovered pages intentionally stay outside this newest-page cache.
      trimmedSequence.current = undefined;
      scheduleSave();
    };
    // Keep this session's last committed view on screen while the new history is read. Old answers to
    // page, fold and gap reads cannot join it. The socket keeps collecting pushes for the replacement.
    const rewritten = (nextHistory = "") => {
      trimmedSequence.current = undefined;
      disownReads(false);
      stopAutoRetry(true);
      cancelSave();
      itemCoalescer.cancel();
      setReplacing(true);
      setAuthoritative(false);
      ready = false;
      latest = [];
      prefixReplay = undefined;
      clearPending(nextHistory);
      void preloadReconcile();
      pendingGapFill = false;
      pullCtl?.abort();
      clearTimeout(gapTimer.current);
      gapTimer.current = undefined;
      dropCachedPage();
      void readPage(!subscribed);
    };
    rewrite.current = rewritten;

    // The live text against the newest items, after they changed (`batch`) or a delta came: the assistant's ends at
    // its reply's item; an agent's shows what of its message the latest one does not hold (lib/live-text.ts).
    const isTurnWork = (i: Item) =>
      i.role === "assistant" || i.kind === "tool_use" || i.kind === "tool_result" || i.kind === "thinking" || i.kind === "fold";
    const isAssistantAnswer = (i: Item) =>
      i.role === "assistant" && i.kind === "text" && Boolean(i.text?.trim());
    const savedReply = (rows: readonly Item[], prior?: Item) => {
      // Narration before later work belongs in the tool summary. A late tool result by itself can
      // follow a finished reply. The item cursor can also advance without carrying the reply.
      const tail = rows.findLast((i) => isAssistantAnswer(i) || i.kind === "tool_use" ||
        i.kind === "thinking" || i.kind === "fold" || i.wake || (!i.queued && !i.withdrawn && isUserInput(i)));
      return tail && isAssistantAnswer(tail) && !tail.narration && !tail.codex_heartbeat_quiet &&
        (tail.id !== prior?.id || tail.text !== prior?.text) ? tail : undefined;
    };
    let liveThrough = 0;
    let liveEnded = false;
    let liveInput: string | undefined;
    let liveInputClientMsgId: string | undefined;
    let livePendingInput: Sent | undefined;
    let livePriorAnswer: Item | undefined;
    const echoesPendingInput = (sent: Sent | undefined, input: Item, rows: Item[]) => {
      if (!sent) return false;
      if (input.client_msg_id && sent.id) return input.client_msg_id === sent.id;
      // Without a tag on both sides, use the sending bubble's words, attachments and time check.
      const record = input.id.split("#")[0];
      const blocks = rows.filter((item) => !item.queued && !item.withdrawn &&
        isUserInput(item) && item.id.split("#")[0] === record);
      const user = segments(blocks).at(-1)?.user;
      return user !== undefined && isEcho(sent, user);
    };
    const forgetLive = () => {
      liveEnded = false;
      liveInput = undefined;
      liveInputClientMsgId = undefined;
      livePendingInput = undefined;
      livePriorAnswer = undefined;
      liveRaw.current = liveShown.current = "";
    };
    const publishLive = () => {
      deltas.current.flush(liveShown.current);
      setStreamEndedThrough(liveEnded ? liveThrough : undefined);
    };
    const commitLiveWithItems = (batch: Item[]) => {
      afterCoalescedItems = publishLive;
      itemCoalescer.push(batch, true);
      // With no buffered items, the coalescer has nothing to publish.
      if (afterCoalescedItems) {
        afterCoalescedItems = undefined;
        publishLive();
      }
    };
    const endLive = () => {
      forgetLive();
      publishLive();
    };
    const noteLiveEnd = (how: "end delta" | "reply item" | "fallback") => {
      if (assistant) console.debug(`[live] ${mid}/${sid}: live text ended by ${how}`);
    };
    const settleLive = (how: "end delta" | "fallback") => {
      // A replay can arrive after its reply. Compare against the rendered transcript so retiring it
      // cannot get ahead of a saved item that is still queued for a React transition.
      const reply = assistant && !livePendingInput ? savedReply(itemsRef.current) : undefined;
      const alreadySaved = Boolean(reply && !unlandedLive(liveRaw.current, [reply]));
      if (alreadySaved) endLive();
      else {
        liveEnded = true;
        publishLive();
      }
      noteLiveEnd(how);
      return alreadySaved;
    };
    settleIdlePreview.current = (preview) => {
      // The stream throttle may already hold newer text than the value that armed this timer.
      if (dead || liveShown.current !== preview || liveEnded) return;
      if (settleLive("fallback")) return;
      // A newest-page read can recover a missing reply even at an already covered sequence.
      if (replacing.current || pageHub.reading.size) return;
      void reread.current(true);
    };
    // Preserve an active or ended live preview across a history rotation (such as tail graduation)
    // when the replacement page still ends on the same unanswered turn.
    const reconcileLiveOnReplace = (nextItems: Item[], pageToSeq: number, cleared: boolean) => {
      if (cleared || !liveRaw.current || !nextItems.length || pendingDelta) return endLive();
      const lastInputIdx = nextItems.findLastIndex((i) => !i.queued && !i.withdrawn && isUserInput(i));
      if (lastInputIdx < 0) return endLive();
      const lastInput = nextItems[lastInputIdx];
      const inputMessage = lastInput.id.split("#")[0];
      const tail = nextItems.slice(lastInputIdx + 1);
      const pendingEcho = echoesPendingInput(livePendingInput, lastInput, nextItems);
      if (livePendingInput !== undefined && !pendingEcho) {
        if (lastInput.seq <= liveThrough) return;
        return endLive();
      }
      const matchesInput = liveInput === undefined
        ? (!liveEnded || pendingEcho || tail.some(isTurnWork))
        : (inputMessage === liveInput || (liveInputClientMsgId !== undefined && lastInput.client_msg_id === liveInputClientMsgId));
      const answered = assistant ? savedReply(tail, livePriorAnswer) : !unlandedLive(liveRaw.current, nextItems);
      if (!matchesInput || answered) return endLive();
      liveInput = inputMessage;
      liveInputClientMsgId = lastInput.client_msg_id ?? (pendingEcho ? livePendingInput?.id : undefined);
      livePendingInput = undefined;
      livePriorAnswer = savedReply(tail);
      liveThrough = Math.max(pageToSeq, nextItems.at(-1)?.seq ?? lastInput.seq);
      if (liveEnded) setStreamEndedThrough(liveThrough);
    };
    // Update the projection now; its publication shares the items' React priority.
    const matchLiveItems = (batch: Item[]): boolean => {
      if (!liveRaw.current || !batch.length) return false;
      let updated = false;
      // A preview without an input can claim a late echo. Once bound, the next input supersedes it,
      // even when the previous turn's end marker has not arrived yet.
      const input = batch.findLast((i) => i.seq > liveThrough && !i.queued && !i.withdrawn && isUserInput(i));
      if (input) {
        const message = input.id.split("#")[0];
        const pendingEcho = echoesPendingInput(livePendingInput, input, latest);
        const anotherInput = livePendingInput !== undefined ? !pendingEcho :
          message !== liveInput && (liveInput !== undefined ||
            (liveEnded && !batch.some((i) => i.seq >= input.seq && i.id !== input.id && isTurnWork(i))));
        if (anotherInput) {
          forgetLive();
          return true;
        }
        liveInput = message;
        liveInputClientMsgId = input.client_msg_id ?? (pendingEcho ? livePendingInput?.id : undefined);
        livePendingInput = undefined;
        livePriorAnswer = undefined;
        liveThrough = input.seq;
        updated = liveEnded;
      }
      if (assistant) {
        const reply = savedReply(latest, livePriorAnswer);
        if (reply && batch.some((i) => i.id === reply.id)) {
          forgetLive();
          noteLiveEnd("reply item");
          return true;
        }
        return updated;
      }
      const want = unlandedLive(liveRaw.current, latest);
      if (!want) {
        forgetLive();
        return true;
      }
      if (want === liveShown.current) return updated;
      liveShown.current = want;
      return true;
    };
    const onDelta = (text: string) => {
      if (dead) return;
      if (replacing.current) {
        if (text) pendingDelta = text;
        pendingEnd = !text;
        return;
      }
      lastArrival = Date.now();
      if (text && tally !== FRESH_TALLY) {
        tally = afterPush(tally);
        if (!partialPage) setNotLive(false);
      }
      if (!text) {
        if (!liveRaw.current || liveEnded) return;
        // The end marker settles the preview's activity. The saved reply or a newer turn owns its removal.
        settleLive("end delta");
        return;
      }
      if (liveEnded && text === liveRaw.current) return;
      if (!liveRaw.current || liveEnded) {
        liveThrough = Math.max(covered.current, latest.at(-1)?.seq ?? 0);
        const boundary = latest.findLast((item) => !item.queued && !item.withdrawn &&
          (isUserInput(item) || isAssistantAnswer(item)));
        livePendingInput = pendingInput.current?.();
        liveInput = !livePendingInput && boundary && isUserInput(boundary) ? boundary.id.split("#")[0] : undefined;
        liveInputClientMsgId = liveInput ? boundary?.client_msg_id : undefined;
        livePriorAnswer = boundary && !isUserInput(boundary) ? boundary : undefined;
      }
      liveEnded = false;
      setStreamEndedThrough(undefined);
      liveRaw.current = text;
      const want = assistant ? text : unlandedLive(text, latest);
      const shown = liveShown.current;
      liveShown.current = want;
      if (!want) forgetLive();
      if (want !== text) {
        if (want !== shown) commitLiveWithItems([]);
        else itemCoalescer.flush();
      } else if (want !== shown) {
        applyDelta(deltas.current, want);
      }
    };
    const replayLive = (text: string | undefined, ended: boolean, read: Item[] = []) => {
      // The replacement page can already contain the reply whose terminal snapshot was buffered during the read.
      if (text) {
        const outgoing = pendingInput.current?.();
        const input = outgoing && read.findLast((item) => !item.queued && !item.withdrawn && isUserInput(item));
        const sameTurn = !outgoing || (input && echoesPendingInput(outgoing, input, read));
        const reply = ended && assistant && sameTurn ? savedReply(read) : undefined;
        if (!reply || unlandedLive(text, [reply])) onDelta(text);
      }
      if (ended) onDelta("");
    };

    const subscribe = () => {
      if (readOnly || dead || conversationDeleted(mid, sid)) return;
      pendingResubscribe = false;
      send({ type: "subscribe", machine_id: mid, session_id: sid, since_seq: (!replacing.current && covered.current) || undefined, lazy_images: true, fold_work: true });
      subscribed = true;
    };

    // Items after what we have, a page at a time (past 8 the newest page is cheaper); how many of them were new.
    const pull = async (): Promise<number> => {
      const version = pageRequest;
      const sent = revs.sending();
      const sig = (pullCtl = new AbortController()).signal;
      let fresh = 0;
      for (let n = 0; n < 8 && !dead && !sig.aborted; n++) {
        const p = await api<ItemsPage>(`${pageReadKey}/items?after_seq=${covered.current}&lazy_images=1`, { signal: sig, dedupe: false });
        if (dead || version !== pageRequest || sig.aborted) return fresh;
        const isFallback = Boolean(p.fallback);
        if (p.history && history.current && p.history !== history.current) {
          if (isFallback) { markPartial(); return fresh; }
          rewritten(p.history);
          return fresh;
        }
        const got = p.items ?? [];
        // Not what the stream brought while this was on its way or already delivered past a gap: not a miss.
        const knownIds = new Set(latest.map((i) => i.id));
        fresh += got.filter((i) => i.seq > covered.current && !knownIds.has(i.id)).length;
        remember(got, Boolean(p.more_after) || isFallback);
        if (got.length) {
          itemCoalescer.flush();
          apply(got, matchLiveItems(got) ? publishLive : undefined);
          setLiveUpdatedAfterPage(true);
        }
        if (p.to_seq) covered.current = Math.max(covered.current, p.to_seq);
        lastArrival = Date.now();
        if (isFallback) { markPartial(); return fresh; }
        if (!p.more_after) {
          const recoveredPartial = partialPage;
          partialPage = false;
          setPartial(false);
          setAuthoritative(true);
          everAuthoritative = true;
          recovered();
          revs.answered(sent);
          if (recoveredPartial) {
            setLiveUpdatedAfterPage(true);
            if (!got.length) scheduleSave();
            if (!tallyNotLive(tally)) setNotLive(false);
          }
          return fresh;
        }
      }
      if (!dead && version === pageRequest && !sig.aborted) rewritten(history.current);
      return fresh;
    };
    // Every automatic read of what came after goes through the session's gate (lib/pull-gate.ts): one at a time across
    // this tab's views of the session, and after a failure the next waits longer (#13677).
    const gateKey = gateKeyOf("after", mid, sid);
    const pullBlocked = () => dead || !ready || replacing.current || pageHub.reading.size > 0;
    const gatedPull = (): Promise<number> | undefined => {
      if (pullBlocked() || startPull(gateKey, Date.now()) > 0) return undefined;
      return pull().then(
        (fresh) => { endPull(gateKey, "ok", Date.now()); return fresh; },
        (e: unknown) => { endPull(gateKey, isAbort(e) ? "aborted" : "failed", Date.now()); throw e; },
      );
    };
    const queueGapFill = () => {
      if (dead || replacing.current) return;
      // Defer gap fills discovered while any readPage() is in flight (including commitPage() itself) until reads settle.
      if (!ready || pageHub.reading.size > 0) {
        pendingGapFill = true;
        return;
      }
      pendingGapFill = false;
      // Schedule once per gap so frequent pushes cannot postpone the fill.
      gapTimer.current ??= window.setTimeout(() => {
        gapTimer.current = undefined;
        if (dead || replacing.current) return;
        if (!ready || pageHub.reading.size > 0) {
          pendingGapFill = true;
          return;
        }
        void gatedPull()?.catch(() => {});
      }, 1500);
    };
    const keepExpanded = (batch: Item[]) => batch.filter(i => {
      const open = expanded.current.get(i.id);
      return !open || !i.fold || open.through_seq !== i.fold.through_seq || open.through_id !== i.fold.through_id;
    });

    // The safety net (lib/stale-page.ts): the list says the transcript grew past what we hold and no push came. Not while
    // a refused first read waits for the backlog, while any view of this session is already running readPage(), or before
    // a first page/replay established an authoritative cursor (avoiding after_seq=0 full scans after a slow timeout).
    const checkStale = () => {
      if (pullBlocked() || refused || (!authoritative && !covered.current)) return;
      const now = Date.now();
      const asked = updatedAt.current;
      if (!shouldPull({
        updatedAt: asked, lastItemAt: newestItemAt(itemsRef.current), revUnread: revs.unread || partialPage, revMovedAt: revs.movedAt, lastArrival,
        visibleSince, lastPull: lastPulls.get(pullKey) ?? 0, checkedFor, now, visible: document.visibilityState === "visible", pulling,
      })) return;
      // An archived session gets no new lines: nothing to catch up on, and on a slow link every ask costs (#13677).
      if (archivedNow(mid, sid)) return;
      const asking = gatedPull();
      if (!asking) return; // another view of it is asking, or the last ask failed and the wait is not over
      lastPulls.set(pullKey, now);
      pulling = true;
      asking
        .then((fresh) => {
          if (!partialPage) checkedFor = asked;
          tally = afterPull(tally, partialPage ? "failed" : fresh > 0 ? "found" : "empty", Date.now());
        })
        .catch((e) => {
          if (!isAbort(e)) tally = afterPull(tally, "failed", Date.now());
        })
        .finally(() => {
          pulling = false;
          // The next ask is timed from when this one ended: a slow ask (29.5 s) no longer lets the next go at once.
          lastPulls.set(pullKey, Date.now());
          if (!dead) setNotLive(partialPage || tallyNotLive(tally));
        });
    };
    const runAutoRetry = async () => {
      if (dead || reloadInFlight || autoRetryInFlight || pageHub.reading.size > 0 || !needsTailRecovery()) return;
      const runId = ++autoRetryRunId;
      autoRetryInFlight = true;
      setRetrying(true);
      try {
        await readPage(!subscribed, { autoRetry: true });
      } finally {
        if (autoRetryRunId === runId && autoRetryInFlight) {
          autoRetryInFlight = false;
          if (!dead) setRetrying(false);
        }
      }
    };
    const scheduleAutoRetry = () => {
      clearAutoRetryTimer();
      if (dead || !autoRetryEligible || !needsTailRecovery()) {
        if (!dead) setAutoRetryPending(false);
        return;
      }
      if (autoRetryAttempts >= ITEMS_AUTO_RETRY_DELAYS_MS.length) {
        autoRetryEligible = false;
        autoRetryDeferred = false;
        setAutoRetryPending(false);
        return;
      }
      if (isHiddenOrOffline()) {
        autoRetryDeferred = true;
        setAutoRetryPending(false);
        return;
      }
      autoRetryDeferred = false;
      const delay = ITEMS_AUTO_RETRY_DELAYS_MS[autoRetryAttempts];
      setAutoRetryPending(true);
      autoRetryTimer = window.setTimeout(() => {
        autoRetryTimer = undefined;
        if (dead || !autoRetryEligible || !needsTailRecovery()) {
          if (!dead) setAutoRetryPending(false);
          return;
        }
        if (isHiddenOrOffline()) {
          autoRetryDeferred = true;
          setAutoRetryPending(false);
          return;
        }
        if (reloadInFlight || autoRetryInFlight) {
          setAutoRetryPending(false);
          return;
        }
        if (pageHub.reading.size > 0) {
          autoRetryDeferred = true;
          setAutoRetryPending(false);
          return;
        }
        autoRetryAttempts++;
        setAutoRetryPending(false);
        void runAutoRetry();
      }, delay);
    };
    const pauseAutoRetry = () => {
      if (autoRetryTimer !== undefined || autoRetryEligible) {
        clearAutoRetryTimer();
        autoRetryDeferred = true;
        if (!dead) setAutoRetryPending(false);
      }
    };
    const tryResumeAutoRetry = () => {
      if (dead || isHiddenOrOffline() || !needsTailRecovery()) return;
      if (autoRetryTimer !== undefined || reloadInFlight || autoRetryInFlight || pageHub.reading.size > 0) return;
      if (autoRetryDeferred && autoRetryEligible && autoRetryAttempts < ITEMS_AUTO_RETRY_DELAYS_MS.length) {
        autoRetryDeferred = false;
        autoRetryAttempts++;
        void runAutoRetry();
        return;
      }
      if (lastFailureRetryable && !autoRetryEligible && autoRetryAttempts >= ITEMS_AUTO_RETRY_DELAYS_MS.length && !resumeRetryUsed) {
        resumeRetryUsed = true;
        void runAutoRetry();
      }
    };
    const staleTimer = window.setInterval(checkStale, STALE_TICK_MS);
    const onVisibility = () => {
      if (isPageHidden()) {
        flushSave();
        pauseAutoRetry();
      } else {
        visibleSince = Date.now();
        tryResumeAutoRetry();
      }
    };
    const onOnline = () => {
      tryResumeAutoRetry();
    };
    const onOffline = () => {
      pauseAutoRetry();
    };
    document.addEventListener("visibilitychange", onVisibility);
    window.addEventListener("pagehide", flushSave);
    window.addEventListener("online", onOnline);
    window.addEventListener("offline", onOffline);

    const onItems = (event: ItemsEvent) => {
      if (dead) return;
      let e = event;
      const known = replacing.current ? pendingHistory : history.current;
      if (clearFloor.current !== undefined && (e.clear_floor_seq ?? -1) < clearFloor.current && e.history !== known) return;
      if (e.clear_floor_seq !== undefined && e.clear_floor_seq !== clearFloor.current) {
        if (e.has_more === undefined || e.fallback || e.more_after) {
          if (e.history) acceptClear.current(e.history, e.clear_floor_seq);
          return;
        }
      }
      if (e.history && known && e.history !== known) {
        if (e.fallback && itemsRef.current.length > 0) { markPartial(true); return; }
        if (!replacing.current && e.has_more !== undefined && !e.fallback && !e.more_after && !(e.from_seq === 0 && e.has_more)) {
          commitPage(e, true);
          if (pageHub.reading.size) pendingHistory = e.history;
          endRefused();
          return;
        }
        rewritten(e.history);
      }
      if (replacing.current) {
        if (e.history) pendingHistory = e.history;
        // A replay counted back from the end can stand in for the replacement's page, so it must name that
        // history. Older nodes tag no span (hub itemSpan): their pre-page backlog (from_seq 0, possibly empty)
        // may still describe the superseded file, and accepting it would flash the kept view back to old items
        // and merge them into the replacement as pending pushes. Split at the frame budget, only the first
        // chunk carries has_more while every chunk keeps backlog, so that flag drops the continuations too.
        // The replacement's own page or a replay carrying its token settles the history.
        if ((e.has_more !== undefined || e.backlog) && !e.history) return;
        recordPending(e);
        if (pageHub.latestTicket > pageHub.invalidThrough && e.has_more !== undefined && !e.fallback && !e.more_after && !(e.from_seq === 0 && e.has_more)) replacementReplay = e;
        if (ready && replacementReplay) {
          // A failed/refused GET may recover from the authoritative newest page on the socket.
          commitPage(replacementReplay, true);
          endRefused();
        }
        return;
      }
      if (e.has_more === undefined) {
        // Older or un-upgraded nodes can replay the raw transcript from zero across many frames (either under the
        // same history token or continuing a history-switch replay after the folded latest page committed). Keep the
        // loaded partial window and folds contiguous, ignore gapped early replay frames, and accept any new tail.
        const latestFirstSeq = latest[0]?.seq ?? itemsRef.current[0]?.seq;
        const windowFirstSeq = itemsRef.current[0]?.seq ?? latest[0]?.seq;
        const sameHistory = !e.history || !history.current || e.history === history.current;
        if (sameHistory && windowFirstSeq !== undefined) {
          const raw = e.items ?? [];
          let rawMin: number | undefined;
          let rawMax: number | undefined;
          for (const item of raw) {
            if (rawMin === undefined || item.seq < rawMin) rawMin = item.seq;
            if (rawMax === undefined || item.seq > rawMax) rawMax = item.seq;
          }
          const throughBase = covered.current || latest.at(-1)?.seq || itemsRef.current.at(-1)?.seq || 0;
          if (!e.backlog && e.from_seq === 0 && latestFirstSeq !== undefined) {
            prefixReplay = rawMin !== undefined && rawMin < latestFirstSeq && throughBase > 0
              ? { through: throughBase, nextFrom: 0 }
              : undefined;
          }
          if (prefixReplay && e.from_seq === prefixReplay.nextFrom) {
            const through = prefixReplay.through;
            const tail = raw.filter((item) => item.seq > through);
            prefixReplay = e.to_seq !== undefined && e.to_seq > e.from_seq && e.to_seq < through
              ? { through, nextFrom: e.to_seq }
              : undefined;
            if (!tail.length && (e.to_seq === undefined || e.to_seq <= covered.current)) return;
            e = { ...e, items: tail };
          } else if (hasMoreRef.current) {
            const frameEnd = rawMax ?? e.to_seq;
            // While older history is unloaded (has_more=true), ignore early replay continuation frames that end
            // strictly before the loaded window so they cannot create a middle gap or drag historyFrom backward.
            if (frameEnd !== undefined && frameEnd < windowFirstSeq) {
              if (e.to_seq !== undefined && e.to_seq < throughBase) {
                prefixReplay = { through: throughBase, nextFrom: e.to_seq };
              }
              return;
            }
            if (rawMin !== undefined && rawMin < windowFirstSeq) {
              const cutoff = e.from_seq !== undefined && e.from_seq < windowFirstSeq && throughBase > 0 ? throughBase : windowFirstSeq - 1;
              const tail = raw.filter((item) => item.seq > cutoff);
              if (e.to_seq !== undefined && e.to_seq < throughBase) {
                prefixReplay = { through: throughBase, nextFrom: e.to_seq };
              }
              if (!tail.length && (e.to_seq === undefined || e.to_seq <= covered.current)) return;
              e = { ...e, items: tail };
            }
          }
        }
      }
      const batch = e.items ?? [];
      if (e.fallback && itemsRef.current.length > 0 && e.has_more !== undefined && batch.length > 0 && batch[batch.length - 1].seq < itemsRef.current[0].seq) {
        markPartial(true);
        return;
      }
      if (e.history) history.current = e.history;
      if (!ready && e.history) pendingHistory = e.history;
      if (refused) endRefused(); // the watch brings the chat its first read could not
      let visible = batch;
      const replay = e.has_more !== undefined && authoritative;
      let replacedCache = false;
      let commitReplay: (() => void) | undefined;
      if (e.has_more !== undefined) {
        latestMore = e.has_more;
        historyMissing.current = false;
        if (!e.fallback) recovered(batch);
        // The first replay can stand in for a failed read. Later replays describe only the newest two turns.
        const skips = !replay && !everAuthoritative && skipsCached(batch);
        replacedCache = skips;
        if (skips) itemCoalescer.cancel();
        else itemCoalescer.flush();
        if (skips) disownReads();
        latest = skips ? [] : withoutFolded(latest, batch);
        if (replay) visible = keepExpanded(batch);
        if (!e.fallback) {
          setAuthoritative(true);
          everAuthoritative = true;
          if (e.committed_to_seq !== undefined) committedWatermark.current = e.committed_to_seq;
        }
        if (skips || visible.length) {
          const update = (have: Item[]) => mergeItems(skips ? [] : withoutFolded(have, visible), visible);
          commitReplay = () => {
            if (!replay) updateHasMore(latestMore);
            if (skips) setReplaceEpoch((n) => n + 1);
            setItems(update);
          };
        } else if (!replay) {
          updateHasMore(latestMore);
        }
      }
      const gap = !replacedCache && covered.current > 0 && ((e.from_seq ?? covered.current) > covered.current || (replay && batch.length > 0 && batch[0].seq > covered.current + 1));
      const clearedPartial = partialPage && !e.fallback && !gap && !e.more_after && e.has_more !== undefined;
      if (e.fallback) {
        partialPage = true;
        setPartial(true);
        setNotLive(true);
        cancelSave();
      } else if (clearedPartial) {
        partialPage = false;
        setPartial(false);
      }
      recordPending(e);
      remember(e.items ?? [], gap || partialPage);
      const liveHandoff = matchLiveItems(batch);
      if (commitReplay) {
        const commitItems = commitReplay;
        const commit = () => {
          commitItems();
          if (liveHandoff) publishLive();
        };
        if (isLargeItemsBatch(visible)) startTransition(commit);
        else commit();
      }
      lastArrival = Date.now();
      if (e.items?.length && tally !== FRESH_TALLY) {
        tally = afterPush(tally); // the stream works
      }
      if (!partialPage && !gap && !tallyNotLive(tally) && (clearedPartial || e.items?.length || e.has_more !== undefined)) {
        setNotLive(false);
      }
      const tail = (e as ItemsPage).tail_branches;
      if (tail !== undefined) applyTailBranches(tail);
      else if (e.has_more === undefined && batch.some((i) => isUserInput(i) && !i.queued)) {
        const hadTail = hasTailBranches;
        applyTailBranches(NO_TAIL_BRANCHES);
        if (hadTail) void reread.current(true);
      }
      if (e.has_more === undefined) {
        if (batch.length) setLiveUpdatedAfterPage(true);
        if (liveHandoff) commitLiveWithItems(visible);
        else itemCoalescer.push(visible);
      }
      const canAdvanceCovered = authoritative || covered.current > 0 || e.has_more !== undefined || (e.from_seq === 0 && !e.more_after);
      if (!gap && e.to_seq && (ready || authoritative) && canAdvanceCovered) {
        covered.current = Math.max(replacedCache ? 0 : covered.current, e.to_seq);
      }
      if (gap || e.more_after || (e.fallback && covered.current > 0)) queueGapFill();
    };

    const off = listenSession(mid, sid, {
      items: onItems,
      delta: onDelta,
      rev: (r) => {
        if (!dead) revs.heard(r, Date.now());
      },
      // Every hello (the first one too) resubscribes from what the chat has. Before the first page is in that is
      // nothing: a subscribe without since_seq has the hub read and send that whole page again, while the read
      // below is on its way (a page load opens the socket and reads at once). The read subscribes when it is done.
      watchCursor: () => subscribed && !dead && !replacing.current ? covered.current : undefined,
      reconnected: () => {
        if (ready || replacing.current) {
          subscribe();
          // A shorter, rewritten file may have no rows after our old cursor.
          if (ready) void readPage(false);
        } else if (subscribed) {
          pendingResubscribe = true;
        }
      },
    });

    function commitPage(p: ItemsPage, fromWs = false, ticket?: number) {
      const isFallback = Boolean(p.fallback);
      const batch = p.items ?? [];
      const changed = Boolean(p.history && history.current && p.history !== history.current);
      if (clearFloor.current !== undefined && (p.clear_floor_seq ?? -1) < clearFloor.current && p.history !== history.current) return;
      const clearChanged = p.clear_floor_seq !== undefined && p.clear_floor_seq !== clearFloor.current;
      if (clearChanged) {
        clearFloor.current = p.clear_floor_seq;
        expandedClear.current = false;
        beforeClearCursor.current = undefined;
        setBeforeClear(false);
        dropCachedPage();
      }
      if (!clearChanged && isFallback && itemsRef.current.length > 0 && (
        changed ||
        (p.history && pendingHistory && p.history !== pendingHistory) ||
        (!replacing.current && batch.length > 0 && batch[batch.length - 1].seq < itemsRef.current[0].seq)
      )) {
        setReplacing(false);
        if (!latest.length) latest = itemsRef.current;
        clearPending("", ticket);
        historyMissing.current = false;
        markPartial(true);
        return;
      }
      const hadAuthoritativeHistory = authoritative || everAuthoritative;
      const active = authoritative && !replacing.current && !changed && !clearChanged;
      const skips = !hadAuthoritativeHistory && !active && (skipsCached(batch) || (Boolean(p.has_more) && batch.length > 0 && latest.length > 0 && batch[0].seq > latest[latest.length - 1].seq));
      const replace = replacing.current || changed || clearChanged || (!batch.length && !isFallback && !expandedClear.current) || skips;
      const nextHasMore = replace || !active ? Boolean(p.has_more) : hasMoreRef.current;
      const pageFirstSeq = batch[0]?.seq;
      let windowFirstSeq = pageFirstSeq;
      if (!replace) {
        const existingFirst = itemsRef.current[0]?.seq ?? latest[0]?.seq;
        if (existingFirst !== undefined && (windowFirstSeq === undefined || existingFirst < windowFirstSeq)) {
          windowFirstSeq = existingFirst;
        }
      }
      const pageTo = p.to_seq ?? Math.max(0, ...batch.map((i) => i.seq));
      const keepPushes = !(clearChanged || (changed && !replacing.current && pendingHistory !== p.history));
      let pushes: Item[] = [];
      const spans: Omit<PendingFrame, "items">[] = [];
      let pendingReplayNext: number | undefined;
      let frames = pendingFrames;
      if (ticket !== undefined && frames.some(frame => frame.ticket < ticket)) {
        if (changed && pendingHistory === p.history) {
          const pageIds = new Set(batch.map(item => item.id));
          frames = frames.map(frame => frame.ticket >= ticket ? frame : { ...frame, items: frame.items.filter(item => !pageIds.has(item.id)) });
        } else frames = frames.filter(frame => frame.ticket >= ticket);
      }
      if (keepPushes && frames.length) {
        if (nextHasMore && windowFirstSeq !== undefined) {
          // A partial newest page (has_more=true) cannot merge earlier pre-window replay chunks (e.g. a multi-frame
          // from_seq=0 replay carrying the new history): merging them opens a middle gap and pulls historyFrom back.
          let replayNext: number | undefined;
          for (const frame of frames) {
            const frameEnd = frame.to ?? frame.last;
            const startsPrefix = frame.from === 0 && ((frame.first !== undefined && frame.first < windowFirstSeq) || (frameEnd !== undefined && frameEnd < windowFirstSeq));
            const continuesPrefix = (replayNext !== undefined && frame.from === replayNext) || (frame.from !== undefined && frame.from < windowFirstSeq);
            if (startsPrefix || continuesPrefix) {
              const tail = frame.items.filter((i) => i.seq > pageTo);
              if (tail.length) pushes = mergeItems(pushes, tail);
              if (tail.length || (frame.to !== undefined && (frame.to > pageTo || (frame.to === pageTo && frame.more)))) {
                spans.push({ from: pageTo, to: frame.to ?? tail.at(-1)?.seq, first: tail[0]?.seq, last: tail.at(-1)?.seq, more: frame.more });
              }
              replayNext = frame.to !== undefined && frame.to > (frame.from ?? -1) ? frame.to : undefined;
              continue;
            }
            if (frameEnd !== undefined && frameEnd < windowFirstSeq) {
              if (frame.to !== undefined) replayNext = frame.to;
              continue;
            }
            const kept = frame.items.filter((i) => i.seq >= windowFirstSeq);
            if (kept.length) pushes = mergeItems(pushes, kept);
            if (kept.length || (frame.to !== undefined && frame.to >= windowFirstSeq) || (frame.from !== undefined && frame.from >= windowFirstSeq)) {
              spans.push({
                from: frame.from !== undefined ? Math.max(frame.from, windowFirstSeq) : undefined,
                to: frame.to,
                first: kept[0]?.seq,
                last: kept.at(-1)?.seq,
                more: frame.more,
              });
            }
          }
          pendingReplayNext = replayNext;
        } else {
          for (const frame of frames) {
            if (frame.items.length) pushes = mergeItems(pushes, frame.items);
            spans.push({ from: frame.from, to: frame.to, first: frame.first, last: frame.last, more: frame.more });
          }
        }
      }
      const tailPushes = pageFirstSeq !== undefined ? pushes.filter((i) => i.seq >= pageFirstSeq) : pushes;
      const omitCommittedFallback = fromWs || Boolean(p.history?.includes(":projected:"));
      const incomingCommitted = !isFallback
        ? (p.committed_to_seq ?? (!omitCommittedFallback && (batch.length || p.to_seq !== undefined) ? pageTo : undefined))
        : undefined;

      const resolveSpans = (initialCovered: number, list: Omit<PendingFrame, "items">[]): { nextCovered: number; pendingGap: boolean } => {
        let nextCovered = initialCovered;
        let pendingGap = false;
        if (!list.length) return { nextCovered, pendingGap };
        list.sort((a, b) => (a.from ?? (a.first !== undefined ? a.first - 1 : 0)) - (b.from ?? (b.first !== undefined ? b.first - 1 : 0)));
        for (const s of list) {
          if (s.from !== undefined) {
            if (s.from > nextCovered) { pendingGap = true; break; }
            if (s.to !== undefined) nextCovered = Math.max(nextCovered, s.to);
          } else if (s.first !== undefined) {
            if (s.first > nextCovered + 1) { pendingGap = true; break; }
            nextCovered = Math.max(nextCovered, s.to ?? s.last ?? 0);
          } else if (s.to !== undefined && s.to > nextCovered) {
            pendingGap = true; break;
          }
          if (s.more) pendingGap = true;
        }
        return { nextCovered, pendingGap };
      };

      if (
        (replacing.current || changed) &&
        !isFallback && !clearChanged &&
        !skips &&
        hadAuthoritativeHistory &&
        batch.length > 0 &&
        itemsRef.current.length > 0
      ) {
        if (!cachedReconcile) void preloadReconcile();
        const reconciled = cachedReconcile?.({
          prevItems: itemsRef.current,
          prevHistory: history.current,
          prevCommittedToSeq: committedWatermark.current,
          prevHasMore: hasMoreRef.current,
          expanded: expanded.current,
          page: p,
          pushes: tailPushes,
        });
        if (reconciled?.reconciled) {
          itemCoalescer.cancel();
          for (const [foldId, fold] of [...expanded.current.entries()]) {
            if (!fold || fold.through_seq > reconciled.overlapEnd) expanded.current.delete(foldId);
          }
          setItems(() => reconciled.items);
          if (p.tail_branches !== undefined) applyTailBranches(p.tail_branches);
          else applyTailBranches(NO_TAIL_BRANCHES);
          latest = mergeItems(batch, withoutFolded(tailPushes, batch));
          latestMore = Boolean(p.has_more);
          updateHasMore(reconciled.nextHasMore);
          const nextHistory = p.history || pendingHistory || history.current;
          const rotated = Boolean(nextHistory && history.current && nextHistory !== history.current);
          history.current = nextHistory;
          if (p.committed_to_seq !== undefined) committedWatermark.current = p.committed_to_seq;
          else if (!omitCommittedFallback) committedWatermark.current = reconciled.incomingCommitted;
          else if (rotated) committedWatermark.current = undefined;
          setReconcileEpoch((n) => n + 1);
          reconcileLiveOnReplace(latest, pageTo, false);
          setReplacing(false);
          partialPage = false;
          setPartial(false);
          setAuthoritative(true);
          everAuthoritative = true;
          setPageEpoch((n) => n + 1);
          setLiveUpdatedAfterPage(false);
          recovered(batch);
          const hadDelta = pendingDelta;
          const hadEnd = pendingEnd;
          clearPending("", ticket);
          // Graduated exported sequences can be lower than temporary synthetic tail sequences.
          const { nextCovered, pendingGap } = resolveSpans(pageTo, spans);
          prefixReplay = reconciled.nextHasMore && pendingReplayNext !== undefined && pendingReplayNext < nextCovered
            ? { through: nextCovered, nextFrom: pendingReplayNext }
            : undefined;
          if (pendingGap) {
            covered.current = nextCovered;
            cancelSave();
            queueGapFill();
          } else {
            pendingGapFill = false;
            cancelSave();
            covered.current = nextCovered;
            save();
            if (!tallyNotLive(tally)) setNotLive(false);
          }
          if (matchLiveItems(batch)) publishLive();
          replayLive(hadDelta, hadEnd, batch);
          return;
        }
      }
      if (
        !fromWs &&
        !isFallback &&
        !clearChanged &&
        !expandedClear.current &&
        hadAuthoritativeHistory &&
        itemsRef.current.length > 0 &&
        batch.length === 0 &&
        pushes.length === 0 &&
        !p.history?.endsWith(":cut:0")
      ) {
        const confirmKey = `${p.history ?? ""}|${p.to_seq ?? 0}`;
        if (emptyConfirmKey !== confirmKey) {
          emptyConfirmKey = confirmKey;
          const hadDelta = pendingDelta;
          const hadEnd = pendingEnd;
          clearPending("", ticket);
          setNotLive(true);
          setReplacing(false);
          clearTimeout(emptyConfirmTimer);
          emptyConfirmTimer = window.setTimeout(() => {
            emptyConfirmTimer = undefined;
            if (!dead) void readPage(false);
          }, 350);
          replayLive(hadDelta, hadEnd);
          return;
        }
      }
      emptyConfirmKey = "";
      clearTimeout(emptyConfirmTimer);
      emptyConfirmTimer = undefined;
      const buffered = replace ? (itemCoalescer.cancel(), []) : itemCoalescer.drain();
      const gap = active && !replace && batch.length > 0 && batch[0].seq > covered.current + 1;
      if (replace) disownReads();
      if (replacing.current || changed || clearChanged || skips || (replace && !batch.length && !isFallback && itemsRef.current.length > 0)) {
        setReplaceEpoch((n) => n + 1);
      }
      const refreshed = (have: Item[], page: Item[]) => mergeItems(mergeItems(replace ? [] : withoutFolded(have, page), page), withoutFolded(pushes, page));
      const visible = active ? keepExpanded(batch) : batch;
      setItems(have => refreshed(buffered.length ? mergeItems(have, buffered) : have, visible));
      if (p.tail_branches !== undefined) applyTailBranches(p.tail_branches);
      else if (replace) applyTailBranches(NO_TAIL_BRANCHES);
      latest = refreshed(latest, batch);
      latestMore = Boolean(p.has_more);
      if (replace || !active) updateHasMore(latestMore);
      const nextHistory = p.history || pendingHistory || history.current;
      const rotated = Boolean(nextHistory && history.current && nextHistory !== history.current);
      history.current = nextHistory;
      if (incomingCommitted !== undefined) committedWatermark.current = incomingCommitted;
      else if ((replace || rotated) && !isFallback && (fromWs || p.history?.includes(":projected:"))) committedWatermark.current = undefined;
      if (replacing.current || changed || clearChanged) reconcileLiveOnReplace(latest, pageTo, clearChanged);
      setReplacing(false);
      partialPage = isFallback;
      setPartial(isFallback);
      historyMissing.current = false;
      if (!isFallback) {
        setAuthoritative(true);
        everAuthoritative = true;
        setPageEpoch((n) => n + 1);
        setLiveUpdatedAfterPage(false);
        if (history.current && !cachedReconcile) void preloadReconcile();
        recovered(batch);
      }
      const hadDelta = pendingDelta;
      const hadEnd = pendingEnd;
      clearPending("", clearChanged ? undefined : ticket);
      const { nextCovered, pendingGap: resolvedPendingGap } = !isFallback
        ? resolveSpans(Math.max(replace ? 0 : covered.current, pageTo), spans)
        : { nextCovered: Math.max(replace ? 0 : covered.current, pageTo), pendingGap: false };
      let pendingGap = resolvedPendingGap;
      if (replace) {
        prefixReplay = pendingReplayNext !== undefined && pendingReplayNext < nextCovered
          ? { through: nextCovered, nextFrom: pendingReplayNext }
          : undefined;
      } else if (pendingReplayNext !== undefined && pendingReplayNext < nextCovered) {
        prefixReplay = { through: nextCovered, nextFrom: pendingReplayNext };
      }
      if (!isFallback && !replace && !hadAuthoritativeHistory && !active && seedItems.some((i) => i.seq <= nextCovered) && latest.some((i) => i.seq > nextCovered + 1)) pendingGap = true;
      if (isFallback) {
        setNotLive(true);
        cancelSave();
        covered.current = nextCovered;
        if (covered.current > 0) queueGapFill();
      } else if (gap || pendingGap) {
        if (!gap) covered.current = nextCovered;
        cancelSave();
        queueGapFill();
      } else {
        pendingGapFill = false;
        cancelSave();
        covered.current = nextCovered;
        save();
        if (!tallyNotLive(tally)) setNotLive(false);
      }
      if (matchLiveItems(batch)) publishLive();
      replayLive(hadDelta, hadEnd, batch);
    }

    acceptClear.current = (nextHistory, floor) => {
      if (dead || (clearFloor.current !== undefined && floor < clearFloor.current) || history.current === nextHistory) return;
      // The receipt is authoritative for the boundary. Read the live tail again in case another device has sent since.
      commitPage({ items: [], history: nextHistory, clear_floor_seq: floor, from_seq: floor, to_seq: floor, has_more: false });
      void readPage(true);
    };
    const [pageHub, offPageReads] = listenPageReads(pageReadKey, (p, ticket) => {
      if (dead) return;
      if (!p.fallback && pendingHistory && p.history && pendingHistory !== p.history) {
        rewritten(); // Take a fresh snapshot after both conflicting observations.
        return;
      }
      commitPage(p, false, ticket);
      if (pageHub.invalidThrough && !p.fallback && authoritative && !replacing.current) {
        queueGapFill();
      }
    }, () => {
      if (dead) return;
      if (!replacing.current && (!pendingHistory || pendingHistory === history.current)) clearPending();
      if (pageHub.invalidThrough > pageHub.committed) {
        pageHub.committed = pageHub.invalidThrough;
        void readPage(!subscribed);
        return;
      }
      if (pendingGapFill && !pullBlocked()) queueGapFill();
      if (autoRetryDeferred && autoRetryEligible && !isHiddenOrOffline() && needsTailRecovery() && autoRetryTimer === undefined && !reloadInFlight && !autoRetryInFlight) {
        scheduleAutoRetry();
      }
    });

    async function readPage(openWatch = true, options?: { forceResubscribe?: boolean; autoRetry?: boolean }) {
      const isFirstPageRead = firstPageRead;
      firstPageRead = false;
      const cachedCursor = isFirstPageRead && !options?.autoRetry && !replacing.current && seedPage?.history && seedPage.coveredSeq !== undefined
        ? { history: seedPage.history, covered: seedPage.coveredSeq } : undefined;
      let reconciling = false;
      const before = history.current;
      const version = ++pageRequest;
      const ticket = ++nextPageReadTicket;
      clearAutoRetryTimer();
      setAutoRetryPending(false);
      if (!options?.autoRetry && autoRetryCtl) {
        const current = autoRetryCtl;
        autoRetryCtl = undefined;
        current.abort();
        if (autoRetryInFlight) {
          autoRetryRunId++;
          autoRetryInFlight = false;
          setRetrying(false);
        }
      }
      const pageCtl = new AbortController();
      const prevPageCtl = activePageCtl;
      activePageCtl = pageCtl;
      if (prevPageCtl && !prevPageCtl.signal.aborted) prevPageCtl.abort();
      if (options?.autoRetry) autoRetryCtl = pageCtl;
      const onOuterAbort = () => pageCtl.abort();
      if (ctl.signal.aborted) pageCtl.abort();
      else ctl.signal.addEventListener("abort", onOuterAbort, { once: true });
      ready = false;
      pendingGapFill = false;
      pullCtl?.abort();
      clearTimeout(gapTimer.current);
      gapTimer.current = undefined;
      historyMissing.current = true;
      if (!options?.autoRetry && !itemsRef.current.length && !seedItems.length && !liveRaw.current) setLoading(true);
      clearTimeout(refused);
      refused = undefined;
      if (dead) {
        ctl.signal.removeEventListener("abort", onOuterAbort);
        if (activePageCtl === pageCtl) activePageCtl = undefined;
        if (autoRetryCtl === pageCtl) autoRetryCtl = undefined;
        return;
      }
      if (replacing.current || history.current) void preloadReconcile();
      let autoAborted = false;
      let receivedItems = false;
      pageHub.latestTicket = ticket;
      pageHub.reading.add(pageCtl.signal);
      try {
        // A foreground read without deduplication reaches fetch synchronously.
        let sent = 0;
        let asked: string | undefined;
        const read = () => {
          sent = revs.sending();
          asked = updatedAt.current;
          return api<ItemsPage>(`${pageReadKey}/items?${PAGE}`, { signal: pageCtl.signal, dedupe: false });
        };
        const early = isFirstPageRead && !options?.autoRetry
          ? takeEarlyItems(pageReadKey, credentialOwner(), { replacing: replacing.current }) : undefined;
        if (isFirstPageRead) noteItemsRead(pageReadKey);
        let usedEarly = Boolean(early);
        const page = early ? early.catch((error: unknown) => {
          if (pageCtl.signal.aborted) throw error;
          usedEarly = false;
          return read();
        }) : cachedCursor ? (reconciling = true, (() => {
          sent = revs.sending();
          asked = updatedAt.current;
          return api<ItemsPage>(`${pageReadKey}/items?after_seq=${cachedCursor.covered}&lazy_images=1`, { signal: pageCtl.signal, dedupe: false });
        })()) : read();
        const requested = onNewestItemsRequested;
        onNewestItemsRequested = undefined;
        requested?.();
        let p = await page;
        if (dead || version !== pageRequest) return;
        if (reconciling && cachedCursor) {
          const next = await feedCacheRunner.run!(6, cachedCursor, p, clearFloor.current, latest, latestMore) as 0 | ItemsPage | null;
          if (next === 0) {
            // History reset, clear boundary or a skipped range: drop the cached page and take a full page.
            forgetCachedPage();
            seedItems = []; latest = []; latestMore = false;
            history.current = ""; clearFloor.current = undefined; covered.current = 0;
            setItems([]); updateHasMore(false);
            p = await read();
            if (dead || version !== pageRequest) return;
          } else if (next) {
            p = next;
            if (p.more_after) queueGapFill();
          }
        }
        if (ticket <= pageHub.invalidThrough) {
          if (openWatch && !subscribed) subscribe();
          return;
        }
        receivedItems = Boolean(p.items?.length);
        publishPageRead(pageReadKey, ticket, p);
        if (dead || version !== pageRequest) return;
        if (p.fallback || emptyConfirmTimer !== undefined) {
          setNotLive(true);
          if (p.fallback && hasPageError && autoRetryEligible && needsTailRecovery()) scheduleAutoRetry();
        } else {
          if (usedEarly) {
            // The early request may predate even the revision known at mount. Check it once regardless of timestamps.
            if (mountedRev !== undefined) revs.markUnread(Date.now());
          } else {
            revs.answered(sent);
            checkedFor = asked;
            tally = FRESH_TALLY;
          }
          setNotLive(false);
        }
      } catch (e) {
        if (dead || version !== pageRequest) return;
        if (options?.autoRetry && pageCtl.signal.aborted) {
          autoAborted = true;
        } else if (e instanceof ApiError && e.code === "conversation_deleted") {
          if (!pageReadSuperseded(pageReadKey, ticket)) markConversationDeleted(mid, sid);
          return;
        } else if (ticket > pageHub.invalidThrough && !pageReadSuperseded(pageReadKey, ticket)) {
          if (opts.starting) recovered();
          // A subscribe may already have supplied the page while the HTTP read was pending.
          if (replacing.current && replacementReplay) {
            commitPage(replacementReplay, true);
            endRefused();
          } else {
            if (replacing.current) {
              setReplacing(false);
              if (!latest.length && itemsRef.current.length) latest = itemsRef.current;
              setNotLive(true);
            }
            if (!opts.starting) {
              const text = sessionLoadError(errorText(e));
              historyMissing.current = sessionHistoryNotFound(e);
              if (isNotLoaded(e)) {
                lastFailureRetryable = false;
                stopAutoRetry(true);
                refused = window.setTimeout(() => endRefused(text), READ_TIMEOUT_MS);
              } else {
                const { kind, retryable } = classifyItemsError(e);
                hasPageError = true;
                setError(text);
                setPageError(text);
                setPageErrorKind(kind);
                if (retryable && needsTailRecovery()) {
                  lastFailureRetryable = true;
                  autoRetryEligible = true;
                  scheduleAutoRetry();
                } else {
                  lastFailureRetryable = false;
                  stopAutoRetry(true);
                }
              }
            }
          }
        }
      } finally {
        ctl.signal.removeEventListener("abort", onOuterAbort);
        if (activePageCtl === pageCtl) activePageCtl = undefined;
        if (autoRetryCtl === pageCtl) autoRetryCtl = undefined;
        if (!dead && version === pageRequest) {
          hydratedRaw.current = null;
          if (onFirstItemsRead && !pageCtl.signal.aborted) {
            if (!receivedItems || historyMissing.current) finishFirstItemsRead();
            else {
              pendingFirstItemsRead.current = finishFirstItemsRead;
              setOnFirstVisibleItems(() => finishFirstItemsRead);
            }
          }
          if (!refused) { setLoading(false); setFirstRead(true); }
          lastArrival = Date.now();
          ready = true;
        }
        finishPageRead(pageHub, pageCtl.signal);
      }
      if (!dead && version === pageRequest && (pendingResubscribe || (!autoAborted && (openWatch || before !== history.current)))) {
        if (options?.forceResubscribe && subscribed && !readOnly && !conversationDeleted(mid, sid)) {
          send({ type: "unsubscribe", machine_id: mid, session_id: sid });
          subscribed = false;
        }
        subscribe();
      }
    }
    let pendingSilent = false;
    let pendingSilentPromise: Promise<void> | null = null;
    let resolvePendingSilent: (() => void) | null = null;
    reread.current = (silent = false) => {
      if (dead) return Promise.resolve();
      if (reloadInFlight) {
        if (silent) {
          pendingSilent = true;
          if (!pendingSilentPromise) {
            pendingSilentPromise = new Promise<void>((resolve) => {
              resolvePendingSilent = resolve;
            });
          }
          return pendingSilentPromise;
        }
        return reloadInFlight;
      }
      if (!silent) {
        resumeRetryUsed = false;
        stopAutoRetry(true);
        setReloading(true);
      }
      const run = readPage(!silent, silent ? undefined : { forceResubscribe: true }).finally(() => {
        if (reloadInFlight === run) reloadInFlight = null;
        if (!dead && !silent) setReloading(false);
        if (!dead && pendingSilent) {
          pendingSilent = false;
          const done = resolvePendingSilent;
          pendingSilentPromise = null;
          resolvePendingSilent = null;
          void reread.current(true).finally(() => done?.());
        } else if (resolvePendingSilent) {
          const done = resolvePendingSilent;
          pendingSilentPromise = null;
          resolvePendingSilent = null;
          done();
        }
      });
      reloadInFlight = run;
      return run;
    };
    const idbScope = cacheScope ?? memoryScope;
    if ((seed as FeedCache | null)?.coveredSeq === undefined && idbScope && feedCacheIDBSupported()) {
      void (feedCacheRunner.run!(5, idbScope, mid, sid, cacheManager ?? "") as Promise<FeedCache | null>).then((page) => {
        if (dead) return;
        const resolvedLive = liveSessionMeta(mid, sid, { rev: rev.current, updatedAt: updatedAt.current, clearFloorSeq: opts.clearFloorSeq });
        const livePage = page ? feedCacheAfterClear(page, resolvedLive.clearFloorSeq) : null;
        if (page && !livePage) dropCachedPage();
        if (page && livePage) {
          seedPage = livePage; seedItems = latest = livePage.items ?? []; latestMore = livePage.hasMore ?? false;
          setItems(seedItems); setLoading(false); updateHasMore(latestMore);
          history.current = livePage.history ?? ""; clearFloor.current = livePage.clearFloorSeq; covered.current = livePage.coveredSeq ?? 0;
          hydratedRaw.current = page;
        }
        void readPage();
      }, () => {
        if (!dead) void readPage();
      });
    } else {
      void readPage();
    }

    return () => {
      trimAfterPush.current = false;
      trimVisible.current = undefined;
      recoverWindow.current = () => {};
      flushSave();
      preservedSameSession.current = !dead && itemsRef.current.length > 0 ? {
        key: sessionKey,
        items: itemsRef.current,
        history: history.current,
        hasMore: hasMoreRef.current,
        clearFloor: clearFloor.current,
        cut: trimmedSequence.current,
      } : null;
      trimmedSequence.current = undefined;
      dead = true;
      pendingFirstItemsRead.current = undefined;
      stopAutoRetry(true);
      clearTimeout(emptyConfirmTimer);
      emptyConfirmTimer = undefined;
      resolvePendingSilent?.();
      pendingSilentPromise = null;
      resolvePendingSilent = null;
      invalidateHistoryReads();
      pendingGapFill = false;
      if (activePageCtl) {
        finishPageRead(pageHub, activePageCtl.signal);
        activePageCtl.abort();
        activePageCtl = undefined;
      }
      pullCtl?.abort();
      ctl.abort();
      offDeleted();
      off();
      offPageReads();
      clearTimeout(refused);
      itemCoalescer.cancel();
      settleIdlePreview.current = undefined;
      if (coalescer.current === itemCoalescer) coalescer.current = null;
      deltas.current.cancel();
      clearTimeout(gapTimer.current);
      gapTimer.current = undefined; // the next session's first gap starts its own
      clearInterval(staleTimer);
      document.removeEventListener("visibilitychange", onVisibility);
      window.removeEventListener("pagehide", flushSave);
      window.removeEventListener("online", onOnline);
      window.removeEventListener("offline", onOffline);
      clearLive(mid, sid);
      if (!readOnly) send({ type: "unsubscribe", machine_id: mid, session_id: sid });
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [mid, sid, cacheScope, memoryScope, cacheManager, assistant, readOnly, invalidateHistoryReads, updateHasMore]);

  useLayoutEffect(() => { trimVisible.current?.(items); }, [items]);

  useLayoutEffect(() => {
    if (!opts.idle || !streaming || streamEndedThrough !== undefined) return;
    const timer = window.setTimeout(() => settleIdlePreview.current?.(streaming), IDLE_PREVIEW_GRACE_MS);
    return () => clearTimeout(timer);
  }, [mid, sid, opts.idle, streaming, streamEndedThrough]);

  useEffect(() => {
    if (!hasMore) onFirstVisibleItems?.();
  }, [hasMore, onFirstVisibleItems]);

  // After the effect above, which starts each conversation's watch from the rev it has then.
  useEffect(() => {
    revWatch.current?.heard(opts.rev, Date.now());
  }, [opts.rev]);

  const loadEarlier = useCallback<Transcript["loadEarlier"]>((options) => {
    if (replacing.current || conversationDeleted(mid, sid)) return Promise.resolve(undefined);
    if (earlierInFlight.current) return earlierInFlight.current.promise;
    const delay = earlierRetryAt.current - Date.now();
    const floor = clearFloor.current;
    const crossingClear = options?.beforeClear === true && floor !== undefined && !expandedClear.current && !hasMoreRef.current;
    const before = crossingClear ? floor + 1 : expandedClear.current ? beforeClearCursor.current : itemsRef.current[0]?.seq;
    const recoverSequence = !crossingClear && !expandedClear.current && trimmedSequence.current === before;
    if (before === undefined || (!crossingClear && !hasMoreRef.current) || historyMissing.current || (delay > 0 && !options?.waitForRetry)) return Promise.resolve(undefined);
    const read: EarlierRead = { controller: new AbortController(), promise: Promise.resolve(undefined) };
    earlierInFlight.current = read;
    setLoadingEarlier(true);
    read.promise = (async () => {
      const { signal } = read.controller;
      const current = () => earlierInFlight.current === read && !signal.aborted && !historyMissing.current;
      try {
        if (delay > 0) await waitForEarlierRetry(delay, signal);
        if (!current() || (!crossingClear && !hasMoreRef.current)) return;
        const include = crossingClear || expandedClear.current ? "include_before_clear=1&" : "";
        const p = await api<ItemsPage>(`${sessionPath(mid, sid)}/items?${PAGE}&${include}before_seq=${recoverSequence ? before + 1 : before}`, { signal });
        if (!current()) return;
        if (p.history && history.current && p.history !== history.current) {
          if (p.fallback) {
            setPartial(true);
            setNotLive(true);
            pendingFirstItemsRead.current?.();
            return;
          }
          rewrite.current(p.history);
          return;
        }
        const older = p.items ?? [];
        if (include) {
          const next = p.from_seq !== undefined ? p.from_seq + 1 : older[0]?.seq;
          if (p.has_more && (next === undefined || next >= before)) throw new Error("Transcript page did not move back");
          beforeClearCursor.current = p.has_more ? next : undefined;
        }
        if (crossingClear) {
          expandedClear.current = true;
          setBeforeClear(true);
        }
        const held = new Set(itemsRef.current.map(row => row.id));
        const prepended = older.some((item) => !held.has(item.id));
        if (prepended) read.page = Symbol();
        const commitEarlierPage = () => {
          if (read.page) setEarlierPage(read.page);
        };
        if (older.length) {
          coalescer.current?.flush();
          trimAfterPush.current = false;
          apply(older, commitEarlierPage);
        } else {
          commitEarlierPage();
        }
        updateHasMore(Boolean(p.has_more));
        if (recoverSequence) recoverWindow.current(before, older);
        setError("");
        earlierRetryAt.current = 0;
        earlierWait.current = 0;
        if (read.page) return read.page;
      } catch (e) {
        if (!current()) return;
        pendingFirstItemsRead.current?.();
        // Kept in state for the caller to show; the next try waits instead of firing on every scroll tick.
        earlierWait.current = Math.min(earlierWait.current ? earlierWait.current * 2 : EARLIER_RETRY_MS, EARLIER_RETRY_MAX_MS);
        earlierRetryAt.current = Date.now() + earlierWait.current;
        setError(sessionLoadError(errorText(e)));
      } finally {
        if (earlierInFlight.current === read) {
          if (!read.page) earlierInFlight.current = null;
          setLoadingEarlier(false);
        }
      }
    })();
    return read.promise;
  }, [mid, sid, apply, updateHasMore]);

  const expandFold = useCallback(
    async (fold: Item): Promise<boolean> => {
      if (replacing.current) return false;
      if (!fold.fold) return true;
      const gen = generation.current;
      const controller = new AbortController();
      foldControllers.current.add(controller);
      let from = fold.seq;
      const out: Item[] = [];
      let complete = false;
      try {
        for (let n = 0; n < 20; n++) {
          const include = clearFloor.current !== undefined && fold.seq <= clearFloor.current ? "&include_before_clear=1" : "";
          const read = api<ItemsPage>(`${sessionPath(mid, sid)}/items?from_seq=${from}&through_seq=${fold.fold.through_seq}&lazy_images=1${include}`, { signal: controller.signal });
          foldReads.current.add(read);
          const p = await read.finally(() => foldReads.current.delete(read));
          if (gen !== generation.current) return false;
          const batch = p.items ?? [];
          out.push(...batch);
          if (!p.more || !batch.length) {
            complete = !p.more;
            break;
          }
          from = batch[batch.length - 1].seq + 1;
        }
      } finally {
        foldControllers.current.delete(controller);
      }
      // from_seq..through_seq is line-granular, so boundary lines can carry blocks of an adjacent fold (#13859).
      const expandedItems = out.filter((i) => insideFold(i, fold));
      const resolved = complete && expandedItems.length > 0;
      if (resolved) expanded.current.set(fold.id, { ...fold.fold, seq: fold.seq });
      if (expandedItems.length) {
        coalescer.current?.flush();
        trimAfterPush.current = false;
        apply(expandedItems);
      }
      // The closeout's evidence reader needs to know a capped or superseded read; existing fold UI keeps the partial steps.
      return resolved;
    },
    [mid, sid, apply],
  );

  // Silently recover folds that span a real user follow-up boundary or hide a prior user-facing reply before a
  // follow-up on reload (#32887). This only populates transcript items; work drawers stay collapsed by default (Rule 2).
  useEffect(() => {
    if (!anchored || isReplacing || !items.length) return;
    if (autoExpandedFolds.current.size >= MAX_BOUNDARY_FOLD_RECOVERIES) return;
    const candidates = foldsNeedingBoundaryRecovery(items);
    if (!candidates.length) return;
    for (const fold of candidates) {
      if (autoExpandedFolds.current.size >= MAX_BOUNDARY_FOLD_RECOVERIES) break;
      const key = `${fold.id}:${fold.seq}:${fold.fold?.through_seq ?? ""}:${fold.fold?.through_id ?? ""}`;
      if (autoExpandedFolds.current.has(key)) continue;
      autoExpandedFolds.current.add(key);
      void expandFold(fold).catch(() => {});
    }
  }, [items, anchored, isReplacing, expandFold]);

  const cacheRefreshing = hydratedRaw.current !== null && feedCacheStale(hydratedRaw.current, liveSessionMeta(mid, sid, { rev: rev.current, updatedAt: updatedAt.current, clearFloorSeq: opts.clearFloorSeq }));
  return { items, history: history.current, clearFloorSeq: clearFloor.current, beforeClear, applyClear, replaceEpoch, reconcileEpoch, pageEpoch, liveUpdatedAfterPage, replacing: isReplacing, loading, firstRead, onFirstVisibleItems, partial, error, pageError, pageErrorKind, anchored, retrying, autoRetryPending, hasMore, loadingEarlier, earlierPage,
    loadEarlier, expandFold, streaming, streamEnded: streamEndedThrough !== undefined, streamEndedThrough, notLive, reloading, tailBranches, cacheRefreshing,
    reload: () => { void reread.current(false); }, refresh: () => reread.current(true) };
}
