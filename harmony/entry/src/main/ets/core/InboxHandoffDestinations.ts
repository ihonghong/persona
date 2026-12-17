/**
 * Pure domain logic for handing off Inbox items to existing conversations and Agents
 * (#26925, #33496, #34051):
 * - Offering & decoding `handoff_conversations=all&handoff_resume=1` with `handoff_unavailable`
 * - Agent availability classification including `capabilities.stop_cause` & resumable sessions
 * - Pin-first + blocked-duplicate-wins ordering, 5-row preview, and offered-only search filter
 * - Per-assistant `inbox.handOffBySource` memory (max 200) with explicit choice on failed restore
 * - Queue request (`POST /api/v1/inbox/{id}/handoff/queue`), receipt verification, and sticky `client_id` retry
 *
 * Zero ArkUI or platform imports so Node `node --test` suites can import directly.
 */

export const INBOX_HANDOFF_PREVIEW_LIMIT: number = 5;
export const INBOX_HANDOFF_MEMORY_LIMIT: number = 200;
export const INBOX_HANDOFF_MEMORY_KEY: string = 'inbox.handOffBySource';
export const INBOX_HANDOFF_BAR_PREF_KEY: string = 'inbox.handoff.lastTarget';
export const INBOX_HANDOFF_MEMORY_TAGS: readonly string[] = ['repo', 'chat', 'sender'];
export const INBOX_HANDOFF_TARGET_MAIN: string = 'main';
export const INBOX_HANDOFF_TARGET_NEW: string = 'new';
export const INBOX_HANDOFF_STOP_CAUSES: readonly string[] = ['user', 'exit', 'resume_failed', 'compact_failed'];

export type InboxHandoffDestinationKind = 'conversation' | 'agent';
export type InboxHandoffTargetKind = 'main' | 'new' | 'conversation' | 'agent';

export interface InboxHandoffAddress {
  readonly machine_id: string;
  readonly session_id: string;
}

export interface InboxHandoffDestination {
  readonly kind: InboxHandoffDestinationKind;
  readonly machine_id: string;
  readonly session_id: string;
  readonly title: string;
  readonly active_at: string;
  readonly reason: string;
  readonly pinned: boolean;
  readonly machine_title: string;
  readonly hit_snippet: string;
}

export interface InboxHandoffOffers {
  readonly targets: readonly InboxHandoffAddress[];
  readonly more: number;
  readonly conversations: readonly InboxHandoffDestination[];
  readonly more_conversations: number;
  readonly unavailable: readonly InboxHandoffDestination[];
}

export interface InboxHandoffTarget {
  readonly kind: InboxHandoffTargetKind;
  readonly machine_id: string;
  readonly session_id: string;
  readonly title: string;
}

export interface InboxHandoffMuteLike {
  readonly tag: string;
  readonly value: string;
}

export interface InboxHandoffMemoryEntry {
  readonly source: string;
  readonly target: string;
}

export interface InboxHandoffMemoryReadResult {
  readonly ok: boolean;
  readonly entries: readonly InboxHandoffMemoryEntry[];
}

export interface InboxHandoffMemoryRecallResult {
  readonly target: string | null;
  readonly isSourceMemory: boolean;
  readonly damaged: boolean;
}

export interface InboxHandoffMemoryResolution {
  readonly target: InboxHandoffTarget | null;
  readonly lastTime: boolean;
  readonly gone: boolean;
  readonly requiresExplicitChoice: boolean;
  readonly reasonKey: string;
}

export interface InboxHandoffSearchHit {
  readonly machine_id: string;
  readonly session_id: string;
  readonly snippet: string;
  readonly archived?: boolean;
}

export interface InboxHandoffMachineInput {
  readonly id: string;
  readonly title: string;
  readonly manager?: string;
  readonly online?: boolean;
  readonly pending?: boolean;
}

export interface InboxHandoffSessionInput {
  readonly machine_id: string;
  readonly session_id: string;
  readonly manager?: string;
  readonly title?: string;
  readonly cwd?: string;
  readonly updated_at?: string;
  readonly activity_at?: string;
  readonly assistant?: boolean;
  readonly is_agent_introduced?: boolean;
  readonly origin?: string;
  readonly deleted?: boolean;
  readonly archived?: boolean;
  readonly hidden_by_directory?: boolean;
  readonly folded_under?: string;
  readonly status?: string;
  readonly state?: string;
  readonly stopped?: boolean;
  readonly turn_error_kind?: string;
  readonly read_only_reason?: string;
  readonly capabilities_read?: boolean;
  readonly capabilities_send?: boolean;
  readonly capabilities_terminal?: boolean;
  readonly capabilities_stop_cause?: string;
}

export interface InboxHandoffQueueRequest {
  readonly session?: InboxHandoffAddress;
  readonly main?: boolean;
  readonly text: string;
  readonly version?: string;
  readonly title?: string;
  readonly mark_done: boolean;
  readonly client_id: string;
}

export interface InboxHandoffReceipt {
  readonly operation_id: string;
  readonly state: string;
  readonly session?: InboxHandoffAddress;
  readonly target?: InboxHandoffAddress;
  readonly error_detail: string;
  readonly error_code: string;
}

export interface InboxHandoffPendingAttempt {
  readonly itemKey: string;
  readonly ask: string;
  readonly targetKey: string;
  readonly text: string;
  readonly version: string;
  readonly clientId: string;
  readonly uncertain: boolean;
}

function asRec(raw: Object | undefined | null): Record<string, Object> | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  return raw as Record<string, Object>;
}

function asString(obj: Record<string, Object> | undefined, key: string): string {
  if (!obj) return '';
  const val = obj[key];
  return typeof val === 'string' ? val : '';
}

function asNumber(obj: Record<string, Object> | undefined, key: string): number {
  if (!obj) return 0;
  const val = obj[key];
  return typeof val === 'number' && Number.isFinite(val) ? Math.trunc(val) : 0;
}

function asBoolean(obj: Record<string, Object> | undefined, key: string, fallback: boolean): boolean {
  if (!obj) return fallback;
  const val = obj[key];
  return typeof val === 'boolean' ? val : fallback;
}

function asObjArray(obj: Record<string, Object> | undefined, key: string): Record<string, Object>[] {
  if (!obj) return [];
  const raw = obj[key];
  if (!Array.isArray(raw)) return [];
  const out: Record<string, Object>[] = [];
  for (const entry of raw as Object[]) {
    const rec = asRec(entry);
    if (rec) out.push(rec);
  }
  return out;
}

function segment(value: string): string {
  return encodeURIComponent(value);
}

function queryJoin(managerId: string, extras: readonly string[]): string {
  const parts: string[] = [];
  const cleanMgr = managerId.trim();
  if (cleanMgr) parts.push('manager=' + segment(cleanMgr));
  for (const part of extras) {
    if (part) parts.push(part);
  }
  return parts.length ? '?' + parts.join('&') : '';
}

export function inboxHandoffSessionPath(machineId: string, sessionId: string): string {
  const m = machineId.trim();
  const s = sessionId.trim();
  return m && s ? `${m}/${s}` : '';
}

export function splitInboxHandoffSessionPath(path: string): InboxHandoffAddress | null {
  const clean = path.trim();
  const slash = clean.indexOf('/');
  if (slash <= 0 || slash >= clean.length - 1) return null;
  return {
    machine_id: clean.slice(0, slash),
    session_id: clean.slice(slash + 1)
  };
}

export function inboxHandoffPagePath(itemId: string, managerId: string = ''): string {
  return '/api/v1/inbox/' + segment(itemId.trim()) +
    queryJoin(managerId, ['handoff_conversations=all', 'handoff_resume=1']);
}

export function inboxHandoffQueuePath(itemId: string, managerId: string = ''): string {
  return '/api/v1/inbox/' + segment(itemId.trim()) + '/handoff/queue' + queryJoin(managerId, []);
}

export function assistantTurnReceiptPath(clientId: string, managerId: string = ''): string {
  return '/api/v1/assistant/turns/' + segment(clientId.trim()) + queryJoin(managerId, []);
}

export function parseInboxHandoffAddress(raw: Object | undefined | null): InboxHandoffAddress | undefined {
  const obj = asRec(raw);
  if (!obj) return undefined;
  const machineId = asString(obj, 'machine_id').trim();
  const sessionId = asString(obj, 'session_id').trim();
  if (!machineId || !sessionId) return undefined;
  return { machine_id: machineId, session_id: sessionId };
}

function parseOfferedConversation(rec: Record<string, Object>, unavailable: boolean): InboxHandoffDestination | null {
  const machineId = asString(rec, 'machine_id').trim();
  const sessionId = asString(rec, 'session_id').trim();
  if (!machineId || !sessionId) return null;
  const rawReason = asString(rec, 'reason').trim();
  return {
    kind: 'conversation',
    machine_id: machineId,
    session_id: sessionId,
    title: asString(rec, 'title').trim(),
    active_at: asString(rec, 'active_at').trim() || asString(rec, 'updated_at').trim(),
    reason: unavailable ? (rawReason || 'unknown') : rawReason,
    pinned: false,
    machine_title: '',
    hit_snippet: ''
  };
}

export function parseInboxHandoffOffers(raw: Record<string, Object> | undefined | null): InboxHandoffOffers {
  const root = asRec(raw);
  const itemObj = asRec(root ? root['item'] : undefined) || root;
  const handoffObj = asRec(itemObj ? itemObj['handoff'] : undefined);

  const targets: InboxHandoffAddress[] = [];
  for (const row of asObjArray(handoffObj, 'targets')) {
    const addr = parseInboxHandoffAddress(row);
    if (addr) targets.push(addr);
  }

  const conversations: InboxHandoffDestination[] = [];
  for (const row of asObjArray(handoffObj, 'conversations')) {
    const parsed = parseOfferedConversation(row, false);
    if (parsed) conversations.push(parsed);
  }

  const unavailableRaw = itemObj && Array.isArray(itemObj['handoff_unavailable'])
    ? itemObj
    : root;
  const unavailable: InboxHandoffDestination[] = [];
  for (const row of asObjArray(unavailableRaw, 'handoff_unavailable')) {
    const parsed = parseOfferedConversation(row, true);
    if (parsed) unavailable.push(parsed);
  }

  return {
    targets,
    more: Math.max(0, asNumber(handoffObj, 'more')),
    conversations,
    more_conversations: Math.max(0, asNumber(handoffObj, 'more_conversations')),
    unavailable
  };
}

export function handoffOffersPermitAgent(
  offers: InboxHandoffOffers,
  machineId: string,
  sessionId: string
): boolean {
  if (offers.more > 0) return true;
  const mid = machineId.trim();
  const sid = sessionId.trim();
  if (!mid || !sid) return false;
  return offers.targets.some((t: InboxHandoffAddress): boolean => t.machine_id === mid && t.session_id === sid);
}

/**
 * Resolves the owning manager stamp: uses an explicit non-empty stamp when present,
 * otherwise falls back to the current default manager ID.
 */
export function resolveHandoffOwner(stamp: string | undefined, defaultManagerId: string | undefined): string {
  const cleanStamp = (stamp || '').trim();
  if (cleanStamp) return cleanStamp;
  return (defaultManagerId || '').trim();
}

export function handoffUnavailableLabelKey(reason: string): string {
  switch (reason.trim()) {
    case '': return '';
    case 'archived': return 'inbox_handoff_reason_archived';
    case 'stopped': return 'inbox_handoff_reason_stopped';
    case 'read_only': return 'inbox_handoff_reason_read_only';
    default: return 'inbox_handoff_reason_unavailable';
  }
}

export function evaluateAgentHandoffDestination(
  session: InboxHandoffSessionInput,
  machine: InboxHandoffMachineInput | undefined,
  owner: string,
  defaultManagerId: string,
  offers: InboxHandoffOffers
): InboxHandoffDestination | null {
  if (!machine || machine.pending === true) return null;
  const mid = session.machine_id.trim();
  const sid = session.session_id.trim();
  if (!mid || !sid || machine.id.trim() !== mid) return null;
  if (resolveHandoffOwner(machine.manager, defaultManagerId) !== owner) return null;
  if (resolveHandoffOwner(session.manager, defaultManagerId) !== owner) return null;
  if (session.assistant === true || session.is_agent_introduced === true || session.origin === 'agent_introduced') return null;
  if (session.deleted === true || session.hidden_by_directory === true) return null;
  if ((session.folded_under || '').trim() !== '') return null;
  if (session.capabilities_read === false) return null;

  const readOnly = (session.read_only_reason || '').trim();
  const cause = (session.capabilities_stop_cause || '').trim();
  const isOffline = machine.online === false || session.status === 'offline' || session.state === 'offline';
  let reason = '';

  if (session.archived === true) {
    reason = 'archived';
  } else if (
    INBOX_HANDOFF_STOP_CAUSES.includes(cause) ||
    session.turn_error_kind === 'stopped' ||
    readOnly === 'stopped' ||
    readOnly === 'agent_stopped' ||
    readOnly.startsWith('Agent 已停止') || // i18n-ignore: legacy node read_only_reason
    (!cause && session.stopped === true && session.capabilities_terminal === true)
  ) {
    reason = 'stopped';
  } else if (session.capabilities_send === false || readOnly !== '') {
    reason = 'read_only';
  } else {
    if (isOffline || !handoffOffersPermitAgent(offers, mid, sid)) return null;
  }

  const rawTitle = (session.title || '').trim();
  const cwdBase = (session.cwd || '').trim().split(/[\\/]/).filter((p: string): boolean => !!p).pop() || '';
  return {
    kind: 'agent',
    machine_id: mid,
    session_id: sid,
    title: rawTitle || cwdBase || sid,
    active_at: (session.updated_at || session.activity_at || '').trim(),
    reason,
    pinned: false,
    machine_title: machine.title.trim(),
    hit_snippet: ''
  };
}

function activeTimestampMs(iso: string): number {
  const clean = iso.trim();
  if (!clean) return Number.NEGATIVE_INFINITY;
  const parsed = Date.parse(clean);
  return Number.isFinite(parsed) ? parsed : Number.NEGATIVE_INFINITY;
}

/**
 * Deduplicates and orders destinations with pinned items leading in pin order, then most recently active.
 * A disabled/blocked duplicate always wins over a writable duplicate so stale caches never unlock a closed chat.
 */
export function orderInboxHandoffDestinations(
  rows: readonly InboxHandoffDestination[],
  pinKeys: readonly string[],
  pinKeyOf: (dest: InboxHandoffDestination) => string
): InboxHandoffDestination[] {
  const pinRank = new Map<string, number>();
  for (let i = 0; i < pinKeys.length; i++) {
    const k = pinKeys[i].trim();
    if (k && !pinRank.has(k)) pinRank.set(k, i);
  }

  const byPath = new Map<string, InboxHandoffDestination>();
  for (const row of rows) {
    const path = inboxHandoffSessionPath(row.machine_id, row.session_id);
    if (!path) continue;
    const prev = byPath.get(path);
    if (prev) {
      if (prev.reason !== '') continue;
      if (row.reason === '' && activeTimestampMs(prev.active_at) >= activeTimestampMs(row.active_at)) continue;
    }
    const pinned = pinRank.has(pinKeyOf(row));
    byPath.set(path, {
      kind: row.kind,
      machine_id: row.machine_id,
      session_id: row.session_id,
      title: row.title,
      active_at: row.active_at,
      reason: row.reason,
      pinned,
      machine_title: row.machine_title,
      hit_snippet: row.hit_snippet
    });
  }

  const uniqueRows: InboxHandoffDestination[] = [];
  byPath.forEach((value: InboxHandoffDestination) => uniqueRows.push(value));
  uniqueRows.sort((a: InboxHandoffDestination, b: InboxHandoffDestination): number => {
    const ra = pinRank.get(pinKeyOf(a));
    const rb = pinRank.get(pinKeyOf(b));
    if (ra !== undefined && rb !== undefined) return ra - rb;
    if (ra !== undefined) return -1;
    if (rb !== undefined) return 1;
    const ta = activeTimestampMs(a.active_at);
    const tb = activeTimestampMs(b.active_at);
    if (ta !== tb) return tb > ta ? 1 : -1;
    const pa = inboxHandoffSessionPath(a.machine_id, a.session_id);
    const pb = inboxHandoffSessionPath(b.machine_id, b.session_id);
    return pa < pb ? -1 : pa > pb ? 1 : 0;
  });
  return uniqueRows;
}

export function listInboxHandoffDestinations(
  orderedRows: readonly InboxHandoffDestination[],
  more: boolean,
  query: string = '',
  searchHits: readonly InboxHandoffSearchHit[] = []
): InboxHandoffDestination[] {
  const q = query.trim().toLocaleLowerCase();
  if (!more || !q) {
    const visible = orderedRows.filter((row: InboxHandoffDestination): boolean => row.pinned || row.reason === '');
    return more ? visible.slice(INBOX_HANDOFF_PREVIEW_LIMIT) : visible.slice(0, INBOX_HANDOFF_PREVIEW_LIMIT);
  }

  const hitMap = new Map<string, InboxHandoffSearchHit>();
  for (const hit of searchHits) {
    const path = inboxHandoffSessionPath(hit.machine_id, hit.session_id);
    if (path && !hitMap.has(path)) hitMap.set(path, hit);
  }

  const matched: InboxHandoffDestination[] = [];
  for (const row of orderedRows) {
    const path = inboxHandoffSessionPath(row.machine_id, row.session_id);
    const hit = hitMap.get(path);
    const textHit = row.title.toLocaleLowerCase().includes(q) || row.machine_title.toLocaleLowerCase().includes(q);
    if (!hit && !textHit) continue;
    matched.push({
      kind: row.kind,
      machine_id: row.machine_id,
      session_id: row.session_id,
      title: row.title,
      active_at: row.active_at,
      reason: hit?.archived === true ? 'archived' : row.reason,
      pinned: row.pinned,
      machine_title: row.machine_title,
      hit_snippet: hit ? hit.snippet : row.hit_snippet
    });
  }
  return matched;
}

// ---------------------------------------------------------------------------
// Per-Assistant Hand-Off Source Memory (`inbox.handOffBySource`)
// ---------------------------------------------------------------------------

export function inboxHandoffSourceKey(
  source: string,
  mutes: readonly InboxHandoffMuteLike[] | undefined | null,
  ownerManagerId: string = ''
): string | null {
  const cleanSource = (source || '').trim();
  if (!cleanSource || !mutes || !mutes.length) return null;
  for (const tag of INBOX_HANDOFF_MEMORY_TAGS) {
    const found = mutes.find((m: InboxHandoffMuteLike): boolean => m.tag === tag && !!m.value.trim());
    if (found) {
      const bare = `${cleanSource}|${tag}:${found.value.trim()}`;
      const mgr = ownerManagerId.trim();
      return mgr ? `${mgr}\u0000${bare}` : bare;
    }
  }
  return null;
}

export function formatStoredHandoffTarget(target: InboxHandoffTarget): string {
  if (target.kind === 'main') return INBOX_HANDOFF_TARGET_MAIN;
  if (target.kind === 'new') return INBOX_HANDOFF_TARGET_NEW;
  const path = inboxHandoffSessionPath(target.machine_id, target.session_id);
  if (!path) return '';
  return (target.kind === 'conversation' ? 'conversation:' : 'agent:') + path;
}

export function parseStoredHandoffTarget(stored: string | undefined | null): InboxHandoffTarget | null {
  const clean = (stored || '').trim();
  if (clean === INBOX_HANDOFF_TARGET_MAIN) {
    return { kind: 'main', machine_id: '', session_id: '', title: '' };
  }
  if (clean === INBOX_HANDOFF_TARGET_NEW) {
    return { kind: 'new', machine_id: '', session_id: '', title: '' };
  }
  if (clean.startsWith('conversation:')) {
    const addr = splitInboxHandoffSessionPath(clean.slice('conversation:'.length));
    if (!addr) return null;
    return { kind: 'conversation', machine_id: addr.machine_id, session_id: addr.session_id, title: '' };
  }
  if (clean.startsWith('agent:')) {
    const addr = splitInboxHandoffSessionPath(clean.slice('agent:'.length));
    if (!addr) return null;
    return { kind: 'agent', machine_id: addr.machine_id, session_id: addr.session_id, title: '' };
  }
  return null;
}

export function parseHandoffMemoryEntries(rawJson: string | undefined | null): InboxHandoffMemoryReadResult {
  const raw = (rawJson || '').trim();
  if (!raw) return { ok: true, entries: [] };
  let decoded: Object;
  try {
    decoded = JSON.parse(raw) as Object;
  } catch (_) {
    return { ok: false, entries: [] };
  }
  if (!Array.isArray(decoded)) return { ok: false, entries: [] };
  const parsed: InboxHandoffMemoryEntry[] = [];
  for (const entry of decoded as Object[]) {
    const rec = asRec(entry);
    if (!rec) return { ok: false, entries: [] };
    const source = rec['source'];
    const target = rec['target'];
    if (typeof source !== 'string' || typeof target !== 'string') return { ok: false, entries: [] };
    if (source && target) parsed.push({ source, target });
  }
  return { ok: true, entries: parsed.slice(0, INBOX_HANDOFF_MEMORY_LIMIT) };
}

export function recallHandoffMemory(
  entries: readonly InboxHandoffMemoryEntry[],
  source: string,
  mutes: readonly InboxHandoffMuteLike[] | undefined | null,
  ownerManagerId: string,
  isDefaultAssistant: boolean
): string | null {
  const scoped = inboxHandoffSourceKey(source, mutes, ownerManagerId);
  if (scoped) {
    const hit = entries.find((e: InboxHandoffMemoryEntry): boolean => e.source === scoped);
    if (hit) return hit.target;
  }
  if (isDefaultAssistant) {
    const bare = inboxHandoffSourceKey(source, mutes, '');
    if (bare) {
      const legacyHit = entries.find((e: InboxHandoffMemoryEntry): boolean => e.source === bare);
      if (legacyHit) return legacyHit.target;
    }
  }
  return null;
}

export function rememberHandoffMemory(
  entries: readonly InboxHandoffMemoryEntry[],
  sourceKey: string,
  storedTarget: string
): InboxHandoffMemoryEntry[] {
  const cleanKey = sourceKey.trim();
  const cleanTarget = storedTarget.trim();
  if (!cleanKey || !cleanTarget) return entries.slice(0, INBOX_HANDOFF_MEMORY_LIMIT);
  const next: InboxHandoffMemoryEntry[] = [{ source: cleanKey, target: cleanTarget }];
  for (const e of entries) {
    if (e.source !== cleanKey && next.length < INBOX_HANDOFF_MEMORY_LIMIT) {
      next.push(e);
    }
  }
  return next;
}

/**
 * Resolves a remembered destination while strictly preserving explicit user choice on failure:
 * a missing or disabled remembered session/conversation never silently falls back to Main chat.
 */
export function resolveRememberedHandoffTarget(
  stored: string | null | undefined,
  memoryDamaged: boolean,
  availableChats: readonly InboxHandoffDestination[],
  availableAgents: readonly InboxHandoffDestination[],
  unavailableChats: readonly InboxHandoffDestination[] = []
): InboxHandoffMemoryResolution {
  if (memoryDamaged) {
    return {
      target: null,
      lastTime: false,
      gone: true,
      requiresExplicitChoice: true,
      reasonKey: 'inbox_handoff_choose_another'
    };
  }
  if (stored === null || stored === undefined || stored === '') {
    return {
      target: { kind: 'main', machine_id: '', session_id: '', title: '' },
      lastTime: false,
      gone: false,
      requiresExplicitChoice: false,
      reasonKey: ''
    };
  }
  const parsed = parseStoredHandoffTarget(stored);
  if (!parsed) {
    return {
      target: null,
      lastTime: false,
      gone: true,
      requiresExplicitChoice: true,
      reasonKey: 'inbox_handoff_conversation_unavailable'
    };
  }
  if (parsed.kind === 'main' || parsed.kind === 'new') {
    return {
      target: parsed,
      lastTime: true,
      gone: false,
      requiresExplicitChoice: false,
      reasonKey: ''
    };
  }
  if (parsed.kind === 'conversation') {
    const live = availableChats.find((c: InboxHandoffDestination): boolean =>
      c.machine_id === parsed.machine_id && c.session_id === parsed.session_id && c.reason === '');
    if (live) {
      return {
        target: { kind: 'conversation', machine_id: live.machine_id, session_id: live.session_id, title: live.title },
        lastTime: true,
        gone: false,
        requiresExplicitChoice: false,
        reasonKey: ''
      };
    }
    const blocked = unavailableChats.find((c: InboxHandoffDestination): boolean =>
      c.machine_id === parsed.machine_id && c.session_id === parsed.session_id) ||
      availableChats.find((c: InboxHandoffDestination): boolean =>
        c.machine_id === parsed.machine_id && c.session_id === parsed.session_id && c.reason !== '');
    return {
      target: null,
      lastTime: false,
      gone: true,
      requiresExplicitChoice: true,
      reasonKey: blocked ? handoffUnavailableLabelKey(blocked.reason) : 'inbox_handoff_conversation_unavailable'
    };
  }
  const liveAgent = availableAgents.find((a: InboxHandoffDestination): boolean =>
    a.machine_id === parsed.machine_id && a.session_id === parsed.session_id && a.reason === '');
  if (liveAgent) {
    return {
      target: { kind: 'agent', machine_id: liveAgent.machine_id, session_id: liveAgent.session_id, title: liveAgent.title },
      lastTime: true,
      gone: false,
      requiresExplicitChoice: false,
      reasonKey: ''
    };
  }
  const blockedAgent = availableAgents.find((a: InboxHandoffDestination): boolean =>
    a.machine_id === parsed.machine_id && a.session_id === parsed.session_id && a.reason !== '');
  return {
    target: null,
    lastTime: false,
    gone: true,
    requiresExplicitChoice: true,
    reasonKey: blockedAgent ? handoffUnavailableLabelKey(blockedAgent.reason) : 'inbox_handoff_agent_unavailable'
  };
}

// ---------------------------------------------------------------------------
// Queue Payload, Receipt Verification & Uncertain Sticky Retry Client ID
// ---------------------------------------------------------------------------

export interface InboxHandoffQueueRequestOptions {
  readonly target: InboxHandoffTarget;
  readonly text: string;
  readonly version?: string;
  readonly markDone: boolean;
  readonly clientId: string;
}

export function buildInboxHandoffQueueRequest(opts: InboxHandoffQueueRequestOptions): InboxHandoffQueueRequest {
  const isConv = opts.target.kind === 'conversation';
  const session: InboxHandoffAddress | undefined = isConv
    ? { machine_id: opts.target.machine_id, session_id: opts.target.session_id }
    : undefined;
  return {
    session,
    main: opts.target.kind === 'main' ? true : undefined,
    text: opts.text,
    version: opts.version && opts.version.trim() ? opts.version.trim() : undefined,
    title: isConv && opts.target.title.trim() ? opts.target.title.trim() : undefined,
    mark_done: opts.markDone,
    client_id: opts.clientId.trim()
  };
}

export function serializeInboxHandoffQueueRequest(req: InboxHandoffQueueRequest): Record<string, Object> {
  const body: Record<string, Object> = {
    text: req.text,
    mark_done: req.mark_done,
    client_id: req.client_id
  };
  if (req.session) {
    body['session'] = {
      machine_id: req.session.machine_id,
      session_id: req.session.session_id
    };
  }
  if (req.main === true) body['main'] = true;
  if (req.version) body['version'] = req.version;
  if (req.title) body['title'] = req.title;
  return body;
}

export function parseInboxHandoffReceipt(raw: Record<string, Object> | undefined | null): InboxHandoffReceipt | null {
  const obj = asRec(raw);
  if (!obj) return null;
  const opId = asString(obj, 'operation_id').trim();
  const state = asString(obj, 'state').trim();
  if (!opId || !state) return null;
  const errObj = asRec(obj['error']);
  return {
    operation_id: opId,
    state,
    session: parseInboxHandoffAddress(obj['session']),
    target: parseInboxHandoffAddress(obj['target']),
    error_detail: asString(errObj, 'detail').trim(),
    error_code: asString(errObj, 'error').trim()
  };
}

function sameAddress(a: InboxHandoffAddress, b: InboxHandoffAddress): boolean {
  return a.machine_id === b.machine_id && a.session_id === b.session_id;
}

export function inboxHandoffReceiptMatches(
  receipt: InboxHandoffReceipt,
  request: InboxHandoffQueueRequest
): boolean {
  if (receipt.operation_id !== request.client_id) return false;
  if (!request.session) return true;
  if (receipt.target && !sameAddress(receipt.target, request.session)) return false;
  if (receipt.session && !sameAddress(receipt.session, request.session)) return false;
  if ((receipt.state === 'recording' || receipt.state === 'done') && !receipt.session) return false;
  return true;
}

export function inboxHandoffTargetIdentity(target: InboxHandoffTarget): string {
  const stored = formatStoredHandoffTarget(target);
  return stored || target.kind;
}

/**
 * Retains the `client_id` for a queued hand-off across uncertain network replies while the user
 * retries the exact same item, instruction text, and destination; clears if any changes.
 */
export class InboxHandoffPendingRetryTracker {
  private current: InboxHandoffPendingAttempt | null = null;

  clientIdFor(
    itemKey: string,
    ask: string,
    target: InboxHandoffTarget,
    text: string,
    version: string,
    createId: () => string
  ): string {
    const targetKey = inboxHandoffTargetIdentity(target);
    const existing = this.current;
    if (existing && existing.itemKey === itemKey && existing.ask === ask && existing.targetKey === targetKey) {
      return existing.clientId;
    }
    const id = createId().trim().toLowerCase();
    this.current = {
      itemKey,
      ask,
      targetKey,
      text,
      version,
      clientId: id,
      uncertain: false
    };
    return id;
  }

  markUncertain(clientId: string): void {
    if (this.current && this.current.clientId === clientId) {
      this.current = {
        itemKey: this.current.itemKey,
        ask: this.current.ask,
        targetKey: this.current.targetKey,
        text: this.current.text,
        version: this.current.version,
        clientId: this.current.clientId,
        uncertain: true
      };
    }
  }

  isUncertain(itemKey: string, ask: string, target: InboxHandoffTarget): boolean {
    const existing = this.current;
    if (!existing) return false;
    return existing.uncertain &&
      existing.itemKey === itemKey &&
      existing.ask === ask &&
      existing.targetKey === inboxHandoffTargetIdentity(target);
  }

  clear(): void {
    this.current = null;
  }

  snapshot(): InboxHandoffPendingAttempt | null {
    return this.current;
  }
}
