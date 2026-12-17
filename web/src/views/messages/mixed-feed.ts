// The Messages page's unified feed: interleaves conversations from any number of enabled `contributes.messaging`
// sources (plus legacy Lark fallback when a hub lacks /api/v1/messaging), personal AI assistants (lib/agents.ts),
// and optional active coding Agents (lib/store.ts) by latest message/activity time. Pure logic; Messages.tsx draws it.
//
// Paging boundary rule: while any visible messaging source still has another unloaded page, items from other streams
// older than the oldest loaded conversation of that paginated source wait until the next page loads, so older items
// do not jump ahead of newer conversations on page 2. With no next page (or while searching) every matching item shows.
import { matchesQuery, type AgentSession } from "../../lib/agents";
import { resolveCodingAgentAvatar, resolveHostingEngine } from "../../lib/coding-agent-avatar";
import { sessionPreview, sessionTitle } from "../../lib/format";
import type { MessagingConversation, MessagingSource } from "../../lib/messaging-sources";
import { agentKey as codingPinKey } from "../../lib/pins";
import type { Session } from "../../lib/types";
import { filterConversations, type LarkConversation } from "./legacy-lark-chats";

/** Which conversations the page lists: all, one messaging source (`source:<id>`), legacy lark, AI assistants, or coding Agents. */
export type FeedFilter = "all" | "lark" | "agents" | "coding" | `source:${string}`;
export const FEED_FILTERS: readonly FeedFilter[] = ["all", "lark", "agents", "coding"];

export const sourceFilter = (sourceId: string): FeedFilter => `source:${sourceId}`;
export const sourceFilterId = (f: FeedFilter): string | undefined =>
  f.startsWith("source:") ? f.slice("source:".length) : undefined;

export interface MessagingFeedConversation {
  source: MessagingSource;
  account?: string;
  conversation: MessagingConversation;
}

export type FeedItem =
  | { kind: "lark"; key: string; at: number; chat: LarkConversation }
  | { kind: "messaging"; key: string; at: number; source: MessagingSource; account?: string; conversation: MessagingConversation }
  | { kind: "agent"; key: string; at: number; session: AgentSession }
  | { kind: "coding"; key: string; at: number; session: Session };

/** A row's key in the list and in `data-chat`: legacy Lark chat id as-is, generic sources and Agents under distinct prefixes. */
export const messagingKey = (sourceId: string, conversationId: string) => `source:${sourceId}/${conversationId}`;
export const agentKey = (id: string) => `agent:${id}`;
export const codingKey = (mid: string, sid: string) => `coding:${mid}/${sid}`;
export const codingSessionKey = (s: Pick<Session, "machine_id" | "session_id">) => codingPinKey(s);

/** The opened conversation route in `/messages/...`:
 * - `/messages/source/<sourceId>/<conversationId>`: generic `contributes.messaging` conversation (3 segments under `source/`)
 * - `/messages/coding/<mid>/<sid>`: coding Agent (3 segments under `coding/`)
 * - `/messages/agent/<sessionId>`: personal AI assistant (2 segments under `agent/`)
 * - `/messages/<feedId>`: legacy Lark chat (1 segment)
 */
export type MessagesTarget =
  | { kind: "lark"; id: string }
  | { kind: "messaging"; sourceId: string; id: string }
  | { kind: "agent"; id: string }
  | { kind: "coding"; mid: string; sid: string };

export function messagesTarget(path: readonly string[]): MessagesTarget | undefined {
  if (path[0] === "source" && path[1] && path[2] && path.length === 3) {
    return { kind: "messaging", sourceId: path[1], id: path[2] };
  }
  if (path[0] === "coding" && path[1] && path[2] && path.length === 3) {
    return { kind: "coding", mid: path[1], sid: path[2] };
  }
  if (path[0] === "agent" && path[1] && path.length === 2) return { kind: "agent", id: path[1] };
  if (path[0] && path.length === 1) return { kind: "lark", id: path[0] };
  return undefined;
}

export const targetKey = (t: MessagesTarget | undefined) => (
  !t ? undefined
    : t.kind === "messaging" ? messagingKey(t.sourceId, t.id)
      : t.kind === "agent" ? agentKey(t.id)
        : t.kind === "coding" ? codingKey(t.mid, t.sid)
          : t.id
);

/** A conversation's timestamp in ms; 0 when missing or unparseable. */
export function larkTime(c: Pick<LarkConversation, "updated_at">): number {
  const ms = Date.parse(c.updated_at);
  return Number.isFinite(ms) && ms > 0 ? ms : 0;
}

export function messagingTime(c: Pick<MessagingConversation, "updated_at">): number {
  if (!c.updated_at) return 0;
  const ms = Date.parse(c.updated_at);
  return Number.isFinite(ms) && ms > 0 ? ms : 0;
}

/** A coding Agent's latest activity time (ms); 0 when it has none that parses. */
export function codingTime(s: Pick<Session, "updated_at" | "started_at">): number {
  const raw = s.updated_at || s.started_at || "";
  if (!raw) return 0;
  const ms = Date.parse(raw);
  return Number.isFinite(ms) && ms > 0 ? ms : 0;
}

const agentTime = (s: Pick<AgentSession, "rankTimeMs">) => (s.rankTimeMs > 0 ? s.rankTimeMs : 0);
const larkItem = (chat: LarkConversation): FeedItem => ({ kind: "lark", key: chat.id, at: larkTime(chat), chat });
const messagingItem = (x: MessagingFeedConversation): FeedItem => ({
  kind: "messaging",
  key: messagingKey(x.source.id, x.conversation.id),
  at: messagingTime(x.conversation),
  source: x.source,
  account: x.account,
  conversation: x.conversation,
});
const agentItem = (session: AgentSession): FeedItem => ({ kind: "agent", key: agentKey(session.id), at: agentTime(session), session });
const codingItem = (session: Session): FeedItem => ({
  kind: "coding",
  key: codingKey(session.machine_id, session.session_id),
  at: codingTime(session),
  session,
});

/** Non-archived, top-level coding Agent sessions eligible for the Messages mixed feed. */
export function eligibleCodingSessions(sessions: readonly Session[]): Session[] {
  return sessions.filter((s) =>
    !s.assistant
    && !s.archived
    && !s.deleted
    && !s.is_subagent
    && !s.folded_under
    && !s.hidden_by_directory,
  );
}

/** Merge store `sessions` (complete rows) and `sessionSummaries` (paged list deltas) into one deduplicated list of active coding Agents. */
export function collectCodingSessions(sessions: Record<string, Session[]>, summaries: readonly Session[]): Session[] {
  const byKey = new Map<string, Session>();
  for (const s of summaries) byKey.set(codingSessionKey(s), s);
  for (const list of Object.values(sessions)) {
    for (const s of list) {
      const k = codingSessionKey(s);
      const prev = byKey.get(k);
      if (!prev || (s.updated_at ?? "") >= (prev.updated_at ?? "")) byKey.set(k, s);
    }
  }
  return eligibleCodingSessions([...byKey.values()]);
}

/** Whether a generic messaging conversation matches a search query (name, preview, sender, or source name). */
export function matchesMessagingQuery(x: MessagingFeedConversation, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  const { conversation: c, source } = x;
  return [c.name, c.preview, c.preview_sender, source.name].some(
    (v) => typeof v === "string" && v.toLowerCase().includes(q),
  );
}

/** Whether a coding Agent matches a search query by title, path, preview, model, agent, engine, or machine name. */
export function matchesCodingQuery(
  s: Session,
  query: string,
  meta?: { machine?: string; engine?: string },
): boolean {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  const avatar = resolveCodingAgentAvatar(s);
  const engine = meta?.engine ?? resolveHostingEngine(s)?.name ?? "";
  const hay = [
    sessionTitle(s),
    s.title,
    s.cwd,
    sessionPreview(s),
    s.last_text,
    s.activity,
    s.agent,
    s.agent_label,
    s.model,
    avatar.label,
    engine,
    meta?.machine,
    s.machine_id,
  ];
  return hay.some((v) => typeof v === "string" && v.toLowerCase().includes(q));
}

function compareFeedItems(a: FeedItem, b: FeedItem): number {
  return b.at - a.at || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0);
}

/** Non-Lark items newest first (ties by key, so the order holds across refreshes). */
function newestMixed(
  agents: readonly AgentSession[],
  coding: readonly Session[],
  messaging: readonly MessagingFeedConversation[] = [],
): FeedItem[] {
  const all: FeedItem[] = [
    ...messaging.map(messagingItem),
    ...agents.map(agentItem),
    ...coding.map(codingItem),
  ];
  return all.sort(compareFeedItems);
}

/** `lark` in its own order with `agents`, `coding`, and generic `messaging` items put in by latest activity time. */
export function interleave(
  lark: readonly LarkConversation[],
  agents: readonly AgentSession[],
  coding: readonly Session[] = [],
  messaging: readonly MessagingFeedConversation[] = [],
): FeedItem[] {
  const rest = newestMixed(agents, coding, messaging);
  const out: FeedItem[] = [];
  let i = 0;
  for (const c of lark) {
    const at = larkTime(c);
    while (i < rest.length && rest[i]!.at > at) out.push(rest[i++]!);
    out.push(larkItem(c));
  }
  while (i < rest.length) out.push(rest[i++]!);
  return out;
}

/** The oldest time among the loaded Lark chats: Agents older than it wait for the next page. */
export function pageBoundary(lark: readonly LarkConversation[]): number {
  let min = Number.POSITIVE_INFINITY;
  for (const c of lark) min = Math.min(min, larkTime(c));
  return min;
}

/** The oldest time among loaded rows of a generic messaging source. */
export function sourcePageBoundary(rows: readonly MessagingConversation[]): number {
  let min = Number.POSITIVE_INFINITY;
  for (const c of rows) min = Math.min(min, messagingTime(c));
  return min;
}

export interface MessagingSourceSlice {
  source: MessagingSource;
  account?: string;
  pinned: readonly MessagingConversation[];
  rows: readonly MessagingConversation[];
  more: boolean;
}

export interface FeedInput {
  /** Legacy Lark pinned chats and loaded rows (used when the hub does not expose /api/v1/messaging). */
  larkPinned: readonly LarkConversation[];
  larkRows: readonly LarkConversation[];
  /** Whether legacy Lark has another page after the loaded ones. */
  larkMore: boolean;
  /** Enabled generic `contributes.messaging` sources and their loaded conversations. */
  sources?: readonly MessagingSourceSlice[];
  agents: readonly AgentSession[];
  /** The ids of the pinned Agents (AgentPrefs.pins), in the user's order. */
  agentPins: readonly string[];
  /** Whether personal Agents are listed at all (the AI assistants mix switch). */
  mix: boolean;
  /** Active coding Agent sessions from the hub store. */
  coding?: readonly Session[];
  /** Pinned coding Agent keys (`machine_id/session_id`, from `store.pins.sessions`). */
  codingPins?: readonly string[];
  /** Whether coding Agents are listed in Messages (off by default). */
  codingMix?: boolean;
  /** Optional machine/engine display metadata for coding Agent search matching. */
  codingMeta?: (s: Session) => { machine?: string; engine?: string };
  filter: FeedFilter;
  query: string;
}

export interface Feed {
  pinned: FeedItem[];
  rows: FeedItem[];
  /** Whether more legacy Lark pages are to be read for this view. */
  pagesLarkMore: boolean;
  /** Source IDs of generic messaging sources that still have more pages to load for this view. */
  pagesMoreSources: string[];
}

/** The page's shelf of pinned conversations and its list, mixed by the latest message/activity. */
export function arrangeFeed(x: FeedInput): Feed {
  const codingMix = Boolean(x.codingMix);
  const pickedSourceId = sourceFilterId(x.filter);
  const sources = x.sources ?? [];

  const showLark = !pickedSourceId && (x.filter !== "agents" || !x.mix) && (x.filter !== "coding" || !codingMix);
  const showAgents = !pickedSourceId && x.mix && x.filter !== "lark" && x.filter !== "coding";
  const showCoding = !pickedSourceId && codingMix && x.filter !== "lark" && x.filter !== "agents";
  const visibleSources = pickedSourceId
    ? sources.filter((s) => s.source.id === pickedSourceId)
    : x.filter === "all"
      ? sources
      : [];

  const pins = new Set(x.agentPins);
  const agents = showAgents ? x.agents : [];
  const pinnedAgents = x.agentPins.flatMap((id) => agents.find((s) => s.id === id) ?? []);
  const restAgents = agents.filter((s) => !pins.has(s.id));

  const codingPinList = x.codingPins ?? [];
  const codingPinSet = new Set(codingPinList);
  const coding = showCoding ? eligibleCodingSessions(x.coding ?? []) : [];
  const codingByKey = new Map(coding.map((s) => [codingSessionKey(s), s]));
  const pinnedCoding = codingPinList.flatMap((k) => codingByKey.get(k) ?? []);
  const restCoding = coding.filter((s) => !codingPinSet.has(codingSessionKey(s)));

  const larkPinned = showLark ? x.larkPinned : [];
  const larkRows = showLark ? x.larkRows : [];

  const sourcePinned: MessagingFeedConversation[] = [];
  const sourceRest: MessagingFeedConversation[] = [];
  for (const slice of visibleSources) {
    const pinnedIds = new Set<string>();
    for (const c of slice.pinned) {
      if (!c?.id || pinnedIds.has(c.id)) continue;
      pinnedIds.add(c.id);
      sourcePinned.push({ source: slice.source, account: slice.account, conversation: c });
    }
    for (const c of slice.rows) {
      if (!c?.id || pinnedIds.has(c.id)) continue;
      sourceRest.push({ source: slice.source, account: slice.account, conversation: c });
    }
  }

  const q = x.query.trim();
  if (q) {
    const lark = filterConversations([...larkPinned, ...larkRows], q);
    const matchedMessaging = [...sourcePinned, ...sourceRest].filter((m) => matchesMessagingQuery(m, q));
    const matchedAgents = agents.filter((s) => matchesQuery(s, q));
    const matchedCoding = coding.filter((s) => matchesCodingQuery(s, q, x.codingMeta?.(s)));
    return {
      pinned: [],
      rows: interleave(lark, matchedAgents, matchedCoding, matchedMessaging),
      pagesLarkMore: false,
      pagesMoreSources: [],
    };
  }

  const pinned = interleave(larkPinned, pinnedAgents, pinnedCoding, sourcePinned);

  // Compute pagination boundaries: if any active paginated source still has a next page, items from other
  // streams older than its oldest loaded row wait for that page (preserving stable ordering on load-more).
  const moreSources = visibleSources.filter((s) => s.more);
  const hasLarkMore = showLark && x.larkMore;
  const anyMore = hasLarkMore || moreSources.length > 0;

  let bound = Number.NEGATIVE_INFINITY;
  let waiting = false;
  if (hasLarkMore) {
    if (!larkRows.length) waiting = true;
    else bound = Math.max(bound, pageBoundary(larkRows));
  }
  for (const s of moreSources) {
    const nonPinnedRows = s.rows.filter((c) => !s.pinned.some((p) => p.id === c.id));
    if (!nonPinnedRows.length) waiting = true;
    else bound = Math.max(bound, sourcePageBoundary(nonPinnedRows));
  }

  const keepByBound = (at: number) => !waiting && (!anyMore || (at > 0 && at >= bound));
  const shownAgents = anyMore ? restAgents.filter((s) => keepByBound(agentTime(s))) : restAgents;
  const shownCoding = anyMore ? restCoding.filter((s) => keepByBound(codingTime(s))) : restCoding;
  const shownMessaging = anyMore && visibleSources.length > 1
    ? sourceRest.filter((m) => {
        const slice = visibleSources.find((s) => s.source.id === m.source.id);
        // Never hide rows belonging to a paginated source itself; only gate rows from other sources older than the boundary.
        return slice?.more ? true : keepByBound(messagingTime(m.conversation));
      })
    : sourceRest;

  return {
    pinned,
    rows: interleave(larkRows, shownAgents, shownCoding, shownMessaging),
    pagesLarkMore: hasLarkMore,
    pagesMoreSources: moreSources.map((s) => s.source.id),
  };
}

/** The second line of an Agent's row: its latest message, "Me: …" for the user's own. */
export function agentPreview(s: Pick<AgentSession, "previewText" | "previewIsMine">, mine: (text: string) => string): string {
  const text = s.previewText?.replace(/\s+/g, " ").trim() ?? "";
  if (!text) return "";
  return s.previewIsMine ? mine(text) : text;
}
