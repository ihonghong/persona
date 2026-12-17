// Generic client interface and stores for `contributes.messaging` sources (/api/v1/messaging/{source}/…).
// Vendor-neutral: any extension implementing the minimal profile (GET /status, GET /conversations,
// GET /conversations/{id}/messages) plugs into Persona's Messages tab without custom client code.
// Optional capabilities (send, read, pinned, accounts, threads, reactions, chat_pins, etc.) are strictly gated.
import { useEffect, useSyncExternalStore } from "react";
import { api, ApiError, enc, errorText } from "./api";
import type {
  MessagingAccount,
  MessagingAccounts,
  MessagingConversation,
  MessagingConversationPage,
  MessagingMe,
  MessagingMessagePage,
  MessagingOutgoing,
  MessagingReadReport,
  MessagingSendReceipt,
  MessagingSource,
  MessagingSources,
  MessagingStatus,
} from "./extension-wire";
import { BASE } from "./base";
import { sameValue } from "./stable-lines";
import { onHubEvent, useStore } from "./store";

export type {
  MessagingAccount,
  MessagingAccounts,
  MessagingConversation,
  MessagingConversationPage,
  MessagingMe,
  MessagingMessagePage,
  MessagingOutgoing,
  MessagingReadReport,
  MessagingSendReceipt,
  MessagingSource,
  MessagingSources,
  MessagingStatus,
};

export const MESSAGING_FEATURE = "messaging";
export const MESSAGING_PAGE_LIMIT = 60;

/** Resolved capability flags for a messaging source. */
export interface MessagingCapabilityFlags {
  canSend: boolean;
  canRead: boolean;
  isReadOnly: boolean;
  hasAccounts: boolean;
  hasPinned: boolean;
  hasMentions: boolean;
  hasAttachments: boolean;
  hasAttachmentReplies: boolean;
  hasThreads: boolean;
  hasTopics: boolean;
  hasReactions: boolean;
  hasReadReceipts: boolean;
  hasChatPins: boolean;
  hasProfiles: boolean;
  hasURLPreviews: boolean;
}

const LEGACY_WRITE_CAPS = ["mentions", "attachments", "attachment_replies", "reactions", "chat_pins"] as const;

/**
 * Resolves a source's declared capabilities into concrete UI and request gates.
 * - `read_only` always disables sending.
 * - `send` explicitly enables sending.
 * - Backward compatibility for v1 sources written before `send` existed: if neither `send` nor `read_only` is
 *   declared, legacy write capabilities or `composer_modes` keep sending enabled; minimal sources with empty
 *   capabilities (or only read-side capabilities such as `pinned`/`accounts`) are treated as read-only.
 */
export function resolveMessagingCapabilities(
  source: Pick<MessagingSource, "capabilities" | "composer_modes">,
): MessagingCapabilityFlags {
  const caps = new Set(source.capabilities ?? []);
  const explicitReadOnly = caps.has("read_only");
  const hasLegacyWrite = LEGACY_WRITE_CAPS.some((c) => caps.has(c)) || Boolean(source.composer_modes?.length);
  const canSend = !explicitReadOnly && (caps.has("send") || hasLegacyWrite);
  const canRead = caps.has("read") || hasLegacyWrite;
  return {
    canSend,
    canRead,
    isReadOnly: !canSend,
    hasAccounts: caps.has("accounts"),
    hasPinned: caps.has("pinned"),
    hasMentions: canSend && caps.has("mentions"),
    hasAttachments: canSend && caps.has("attachments"),
    hasAttachmentReplies: canSend && caps.has("attachment_replies"),
    hasThreads: caps.has("threads"),
    hasTopics: caps.has("topics"),
    hasReactions: caps.has("reactions"),
    hasReadReceipts: caps.has("read_receipts"),
    hasChatPins: caps.has("chat_pins"),
    hasProfiles: caps.has("profiles"),
    hasURLPreviews: caps.has("url_previews"),
  };
}

/** Builds a tokenless hub URL for a relative media path under a messaging source. */
export function messagingMediaUrl(sourceId: string, path: string, account?: string): string {
  if (!path) return "";
  if (path.startsWith("https://") || path.startsWith("http://")) return path;
  if (path.startsWith("/api/v1/")) return BASE + path;
  const clean = path.replace(/^\/+/, "");
  const sep = clean.includes("?") ? "&" : "?";
  const withAcc = account ? `${clean}${sep}account=${enc(account)}` : clean;
  return `${BASE}/api/v1/messaging/${enc(sourceId)}/${withAcc}`;
}

/** Resolves a tokenless avatar URL for a messaging conversation or person (prefers hub-derived avatar_url). */
export function messagingAvatarUrl(
  sourceId: string,
  row: { avatar?: string; avatar_url?: string },
  account?: string,
): string | undefined {
  if (row.avatar_url) return BASE + row.avatar_url;
  if (!row.avatar) return undefined;
  return messagingMediaUrl(sourceId, row.avatar, account);
}

/**
 * Generic provider interface for a messaging source.
 * Minimal profile requires only `status`, `conversations`, and `messages`.
 * Optional methods are only present / called when declared in `capabilities`.
 */
export interface MessagingSourceProvider {
  readonly source: MessagingSource;
  readonly capabilities: MessagingCapabilityFlags;
  status(account?: string): Promise<MessagingStatus>;
  conversations(opts?: { cursor?: string; limit?: number; account?: string }): Promise<MessagingConversationPage>;
  messages(
    conversationId: string,
    opts?: { before?: string; after?: string; around?: string; limit?: number; topic?: boolean; account?: string },
  ): Promise<MessagingMessagePage>;
  pinned?(account?: string): Promise<MessagingConversationPage>;
  accounts?(): Promise<MessagingAccounts>;
  me?(account?: string): Promise<MessagingMe>;
  send?(conversationId: string, outgoing: MessagingOutgoing, account?: string): Promise<MessagingSendReceipt>;
  markRead?(conversationId: string, report: MessagingReadReport, account?: string): Promise<void>;
  mediaUrl(path: string, account?: string): string;
}

function buildQuery(params: Record<string, string | number | boolean | undefined>): string {
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === "" || v === false) continue;
    sp.set(k, v === true ? "1" : String(v));
  }
  const s = sp.toString();
  return s ? `?${s}` : "";
}

/** Creates a hub-backed MessagingSourceProvider for `/api/v1/messaging/{source.id}/…`. */
export function createHubMessagingProvider(source: MessagingSource): MessagingSourceProvider {
  const capabilities = resolveMessagingCapabilities(source);
  const base = `/messaging/${enc(source.id)}`;
  // Keep an in-flight built-in send on the same service if the user disables it in another tab.
  const firstParty = source.id === "collab" && source.extension === source.id ? source.id : undefined;

  const provider: MessagingSourceProvider = {
    source,
    capabilities,
    status: (account) => api<MessagingStatus>(`${base}/status${buildQuery({ account })}`),
    conversations: (opts) =>
      api<MessagingConversationPage>(
        `${base}/conversations${buildQuery({
          cursor: opts?.cursor,
          limit: opts?.limit ?? MESSAGING_PAGE_LIMIT,
          account: opts?.account,
        })}`,
      ),
    messages: (conversationId, opts) =>
      api<MessagingMessagePage>(
        `${base}/conversations/${enc(conversationId)}/messages${buildQuery({
          before: opts?.before,
          after: opts?.after,
          around: opts?.around,
          limit: opts?.limit ?? 40,
          topic: opts?.topic ? "1" : undefined,
          account: opts?.account,
        })}`,
      ),
    me: (account) => api<MessagingMe>(`${base}/me${buildQuery({ account })}`),
    mediaUrl: (path, account) => messagingMediaUrl(source.id, path, account),
  };

  if (capabilities.hasPinned) {
    provider.pinned = (account) => api<MessagingConversationPage>(`${base}/pinned${buildQuery({ account })}`);
  }
  if (capabilities.hasAccounts) {
    provider.accounts = () => api<MessagingAccounts>(`${base}/accounts`);
  }
  if (capabilities.canSend) {
    provider.send = (conversationId, outgoing, account) =>
      api<MessagingSendReceipt>(`${base}/conversations/${enc(conversationId)}/messages${buildQuery({ account, first_party: firstParty })}`, {
        method: "POST",
        body: JSON.stringify(outgoing),
      });
  }
  if (capabilities.canRead) {
    provider.markRead = async (conversationId, report, account) => {
      await api<unknown>(`${base}/conversations/${enc(conversationId)}/read${buildQuery({ account, first_party: firstParty })}`, {
        method: "POST",
        body: JSON.stringify(report),
      });
    };
  }

  return provider;
}

// ── Discovered sources store ─────────────────────────────

export interface MessagingSourcesState {
  sources: MessagingSource[];
  loaded: boolean;
  loading: boolean;
  error?: string;
}

class MessagingSourcesStore {
  private s: MessagingSourcesState = { sources: [], loaded: false, loading: false };
  private listeners = new Set<() => void>();
  private inflight: Promise<MessagingSource[]> | null = null;

  get state(): MessagingSourcesState {
    return this.s;
  }

  subscribe = (l: () => void) => {
    this.listeners.add(l);
    return () => {
      this.listeners.delete(l);
    };
  };

  private set(patch: Partial<MessagingSourcesState>) {
    this.s = { ...this.s, ...patch };
    this.listeners.forEach((l) => l());
  }

  async refresh(): Promise<MessagingSource[]> {
    if (this.inflight) return this.inflight;
    this.set({ loading: true });
    const req = (async () => {
      try {
        const res = await api<MessagingSources>("/messaging");
        const next = Array.isArray(res?.sources) ? res.sources : [];
        const sources = sameValue(this.s.sources, next) ? this.s.sources : next;
        this.set({ sources, loaded: true, loading: false, error: undefined });
        return sources;
      } catch (e) {
        // Older hubs without /api/v1/messaging return 404: treat cleanly as no generic messaging sources.
        if (e instanceof ApiError && e.status === 404) {
          this.set({ sources: [], loaded: true, loading: false, error: undefined });
          return [];
        }
        this.set({ loaded: true, loading: false, error: errorText(e) });
        return this.s.sources;
      } finally {
        this.inflight = null;
      }
    })();
    this.inflight = req;
    return req;
  }

  reset() {
    this.inflight = null;
    this.s = { sources: [], loaded: false, loading: false };
    this.listeners.forEach((l) => l());
  }
}

export const messagingSourcesStore = new MessagingSourcesStore();

/** Reads and subscribes to the hub's discovered `contributes.messaging` sources. */
export function useMessagingSources(active = true): MessagingSourcesState {
  const hasMessaging = useStore((s) => s.features.includes(MESSAGING_FEATURE));
  const featuresLoaded = useStore((s) => s.loaded || s.features.length > 0);
  const state = useSyncExternalStore(messagingSourcesStore.subscribe, () => messagingSourcesStore.state);

  useEffect(() => {
    if (!active) return;
    if (featuresLoaded && !hasMessaging) {
      if (messagingSourcesStore.state.sources.length || !messagingSourcesStore.state.loaded) {
        void messagingSourcesStore.refresh();
      }
      return;
    }
    void messagingSourcesStore.refresh();
    return onHubEvent("hello", () => void messagingSourcesStore.refresh());
  }, [active, hasMessaging, featuresLoaded]);

  return state;
}

// ── Per-source conversation store ────────────────────────

export interface SourceProblem {
  kind: "not_signed_in" | "not_configured" | "other";
  text: string;
}

export interface SourceConversationsState {
  source: MessagingSource;
  capabilities: MessagingCapabilityFlags;
  account?: string;
  accounts: MessagingAccount[];
  rows: MessagingConversation[];
  pinned: MessagingConversation[];
  cursor?: string;
  pages: number;
  loaded: boolean;
  loading: boolean;
  loadingMore: boolean;
  status?: MessagingStatus;
  problem?: SourceProblem;
  moreProblem?: string;
}

function mergeSourceRows(
  have: readonly MessagingConversation[],
  batch: readonly MessagingConversation[],
): MessagingConversation[] {
  const seen = new Set<string>();
  const out: MessagingConversation[] = [];
  for (const c of [...have, ...batch]) {
    if (!c?.id || seen.has(c.id)) continue;
    seen.add(c.id);
    out.push(c);
  }
  return out;
}

function keepUnchangedRows(
  prev: MessagingConversation[],
  next: MessagingConversation[],
): MessagingConversation[] {
  if (!prev.length) return next;
  const old = new Map(prev.map((c) => [c.id, c]));
  let same = prev.length === next.length;
  const out = next.map((c, i) => {
    const was = old.get(c.id);
    const kept = was && sameValue(was, c) ? was : c;
    if (kept !== prev[i]) same = false;
    return kept;
  });
  return same ? prev : out;
}

function classifySourceProblem(e: unknown): SourceProblem {
  if (e instanceof ApiError) {
    if (e.code === "not_signed_in") return { kind: "not_signed_in", text: e.message || "Sign in required on the hub machine." };
    if (e.status === 404) return { kind: "not_configured", text: e.message || "Messaging source is not available." };
  }
  return { kind: "other", text: errorText(e) };
}

/** Manages one messaging source's conversations, optional pinned list, optional account list, and pagination. */
export class SourceConversationsStore {
  private s: SourceConversationsState;
  private listeners = new Set<() => void>();
  private revision = 0;
  private again = false;

  constructor(private readonly provider: MessagingSourceProvider) {
    this.s = {
      source: provider.source,
      capabilities: provider.capabilities,
      accounts: [],
      rows: [],
      pinned: [],
      pages: 1,
      loaded: false,
      loading: false,
      loadingMore: false,
    };
  }

  get state(): SourceConversationsState {
    return this.s;
  }

  get sourceProvider(): MessagingSourceProvider {
    return this.provider;
  }

  subscribe = (l: () => void) => {
    this.listeners.add(l);
    return () => {
      this.listeners.delete(l);
    };
  };

  private set(patch: Partial<SourceConversationsState>) {
    this.s = { ...this.s, ...patch };
    this.listeners.forEach((l) => l());
  }

  selectAccount(accountId: string | undefined) {
    if (accountId === this.s.account) return;
    this.revision += 1;
    this.set({
      account: accountId,
      rows: [],
      pinned: [],
      cursor: undefined,
      pages: 1,
      loaded: false,
      problem: undefined,
      moreProblem: undefined,
    });
    void this.refresh();
  }

  async refresh(): Promise<void> {
    if (this.s.loading || this.s.loadingMore) {
      this.again = true;
      return;
    }
    do {
      this.again = false;
      const request = ++this.revision;
      this.set({ loading: true });
      try {
        let accounts = this.s.accounts;
        let account = this.s.account;
        if (this.provider.capabilities.hasAccounts && this.provider.accounts) {
          try {
            const acc = await this.provider.accounts();
            accounts = acc.accounts ?? [];
            if (!account && acc.default) account = acc.default;
          } catch {
            // keep last known account list
          }
        }

        let rows: MessagingConversation[] = [];
        let cursor: string | undefined;
        const seen = new Set<string>();
        let read = 0;
        do {
          const p = await this.provider.conversations({ cursor, limit: MESSAGING_PAGE_LIMIT, account });
          if (p.account && !account) account = p.account;
          rows = mergeSourceRows(rows, p.conversations ?? []);
          read += 1;
          cursor = p.next_cursor || undefined;
          if (cursor && seen.has(cursor)) cursor = undefined;
          if (cursor) seen.add(cursor);
        } while (cursor && read < this.s.pages);

        let pinned: MessagingConversation[] = [];
        if (this.provider.capabilities.hasPinned && this.provider.pinned) {
          try {
            const p = await this.provider.pinned(account);
            pinned = keepUnchangedRows(this.s.pinned, p.conversations ?? []);
          } catch {
            pinned = this.s.pinned;
          }
        }

        let status = this.s.status;
        try {
          status = await this.provider.status(account);
        } catch {
          // status is advisory when conversations already succeeded
        }

        if (request !== this.revision) {
          this.set({ loading: false });
          continue;
        }
        rows = keepUnchangedRows(this.s.rows, rows);
        this.set({
          account,
          accounts,
          rows,
          pinned,
          cursor,
          pages: Math.max(read, 1),
          loaded: true,
          loading: false,
          status,
          problem: undefined,
          moreProblem: undefined,
        });
      } catch (e) {
        if (request !== this.revision) {
          this.set({ loading: false });
          continue;
        }
        const problem = classifySourceProblem(e);
        if (problem.kind === "not_signed_in") {
          this.set({ rows: [], pinned: [], cursor: undefined, pages: 1, loaded: true, loading: false, problem });
        } else {
          this.set({ loaded: true, loading: false, problem });
        }
      }
    } while (this.again);
  }

  async more(): Promise<void> {
    const { cursor, account } = this.s;
    if (!cursor || this.s.loading || this.s.loadingMore) return;
    const request = this.revision;
    this.set({ loadingMore: true, moreProblem: undefined });
    try {
      const p = await this.provider.conversations({ cursor, limit: MESSAGING_PAGE_LIMIT, account });
      if (request !== this.revision) {
        this.set({ loadingMore: false });
        return;
      }
      const next = p.next_cursor && p.next_cursor !== cursor ? p.next_cursor : undefined;
      this.set({
        rows: mergeSourceRows(this.s.rows, p.conversations ?? []),
        cursor: next,
        pages: this.s.pages + 1,
        loadingMore: false,
      });
    } catch (e) {
      this.set({ loadingMore: false });
      if (request !== this.revision) return;
      this.set({ moreProblem: errorText(e) });
    }
    if (this.again) await this.refresh();
  }
}

const sourceStores = new Map<string, SourceConversationsStore>();

/** Returns the tab's conversation store for a discovered messaging source. */
export function sourceConversationsFor(source: MessagingSource): SourceConversationsStore {
  let store = sourceStores.get(source.id);
  if (!store || !sameValue(store.state.source, source)) {
    store = new SourceConversationsStore(createHubMessagingProvider(source));
    sourceStores.set(source.id, store);
  }
  return store;
}

export function resetSourceConversationsForTest(): void {
  sourceStores.clear();
  messagingSourcesStore.reset();
}
