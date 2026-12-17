/**
 * Pure TypeScript state, routing, filtering, and notice presentation helpers for folding
 * Assistant Notifications into the Inbox `History` tab (`#23116`, aligned with `#23035` and `#23097`).
 * Zero ArkUI dependencies so host `node --test` suites can import directly.
 */

import type {
  AssistantNotificationEntry,
  AssistantNotificationsFilter,
  UnifiedHistoryItem
} from './AssistantNotifications';
import type { InteractionAnsweredVia } from './SupervisionFleet';
import { localCalendarDayKey } from './TimeRule';

export type InboxWorkspaceTab = 'inbox' | 'history';

export type HistoryKindFilter = 'all' | 'notifications' | 'decisions' | 'cards' | 'scheduled';

export type HistoryStatusFilter = HistoryKindFilter;

export const DEFAULT_HISTORY_FILTER: HistoryKindFilter = 'all';

export const HISTORY_FILTER_OPTIONS: readonly HistoryKindFilter[] = [
  'all',
  'notifications',
  'decisions',
  'cards',
  'scheduled'
];

export interface InboxHistoryRequest {
  readonly tab: InboxWorkspaceTab;
  readonly focus?: string;
  readonly token: number;
}

export interface InboxHistoryRouteTarget {
  readonly tab: InboxWorkspaceTab;
  readonly focus?: string;
}

export type InboxNoticeTone = 'neutral' | 'danger';

export interface InboxTodoForwardPresentation {
  readonly status: string;
  readonly labelKey: string;
  readonly reasonKey: string;
  readonly rawReason: string;
  readonly tone: InboxNoticeTone;
}

const TODO_FORWARD_STATUS_KEYS: Readonly<Record<string, string>> = {
  'forwarded': 'inbox_forward_forwarded',
  'queued': 'inbox_forward_queued',
  'resumed': 'inbox_forward_resumed',
  'fallback': 'inbox_forward_fallback',
  'failed': 'inbox_forward_failed'
};

const TODO_FORWARD_REASON_KEYS: Readonly<Record<string, string>> = {
  'parked': 'inbox_forward_reason_parked',
  'no bound agent on to-do': 'inbox_forward_reason_unlinked',
  'no_live_agent': 'inbox_forward_reason_unavailable',
  'no usable bound agent': 'inbox_forward_reason_unavailable',
  'stopped': 'inbox_forward_reason_stopped',
  'the bound Agent is stopped': 'inbox_forward_reason_stopped',
  'offline': 'inbox_forward_reason_offline'
};

function trimmed(value: string | undefined | null): string {
  return (value || '').trim();
}

function decodeSegment(raw: string): string {
  try {
    return decodeURIComponent(raw.replace(/\+/g, '%20')).trim();
  } catch (_) {
    return raw.trim();
  }
}

function parseQueryMap(search: string): Map<string, string> {
  const out = new Map<string, string>();
  const clean = search.startsWith('?') ? search.slice(1) : search;
  if (!clean) return out;
  for (const pair of clean.split('&')) {
    if (!pair) continue;
    const eq = pair.indexOf('=');
    const key = decodeSegment(eq >= 0 ? pair.slice(0, eq) : pair);
    const val = decodeSegment(eq >= 0 ? pair.slice(eq + 1) : '');
    if (key && !out.has(key)) out.set(key, val);
  }
  return out;
}

export function defaultInboxTab(): InboxWorkspaceTab {
  return 'inbox';
}

export function resolveInboxTabOnNavigation(request?: InboxHistoryRequest | null): InboxWorkspaceTab {
  return request && request.tab === 'history' ? 'history' : 'inbox';
}

export function shouldShowInboxSearchAndActions(tab: InboxWorkspaceTab): boolean {
  return tab === 'inbox';
}

export function resolveInboxHistoryXiaoYiDestination(
  dest: string,
  focus?: string
): InboxHistoryRouteTarget | null {
  const cleanDest = trimmed(dest).toLowerCase();
  const cleanFocus = trimmed(focus);
  if (cleanDest === 'notifications' || cleanDest === 'inbox_history' || cleanDest === 'inbox-history') {
    return cleanFocus ? { tab: 'history', focus: cleanFocus } : { tab: 'history' };
  }
  if (cleanDest === 'inbox') {
    return { tab: 'inbox' };
  }
  return null;
}

/**
 * Parses `/notifications`, `/notifications/<id>`, `/inbox?view=history&focus=<id>`,
 * `/inbox`, and `persona://open?...` variants targeting Inbox or Inbox › History.
 */
export function parseInboxHistoryRoute(raw: string): InboxHistoryRouteTarget | null {
  const value = trimmed(raw);
  if (!value || /[\u0000-\u001f\u007f]/.test(value)) return null;

  const hashIdx = value.indexOf('#');
  const withoutHash = hashIdx >= 0 ? value.slice(0, hashIdx) : value;
  const queryIdx = withoutHash.indexOf('?');
  const pathPart = queryIdx >= 0 ? withoutHash.slice(0, queryIdx) : withoutHash;
  const searchPart = queryIdx >= 0 ? withoutHash.slice(queryIdx + 1) : '';
  const query = parseQueryMap(searchPart);

  if (/^persona:\/\//i.test(pathPart)) {
    const rest = pathPart.slice('persona://'.length);
    const slashIdx = rest.indexOf('/');
    const host = (slashIdx >= 0 ? rest.slice(0, slashIdx) : rest).toLowerCase();
    if (host !== 'open') return null;
    const subSegments = (slashIdx >= 0 ? rest.slice(slashIdx + 1) : '')
      .split('/')
      .filter((part: string) => part.length > 0);
    const focusParam = trimmed(query.get('focus'));
    const destParam = trimmed(query.get('dest')).toLowerCase();
    const viewParam = trimmed(query.get('view')).toLowerCase();

    if (subSegments[0]?.toLowerCase() === 'notifications' && subSegments.length <= 2) {
      const pathFocus = subSegments[1] ? decodeSegment(subSegments[1]) : '';
      const focus = focusParam || pathFocus;
      return focus ? { tab: 'history', focus } : { tab: 'history' };
    }
    if (destParam === 'inbox' && viewParam === 'history') {
      return focusParam ? { tab: 'history', focus: focusParam } : { tab: 'history' };
    }
    if (destParam) {
      return resolveInboxHistoryXiaoYiDestination(destParam, focusParam);
    }
    if (subSegments[0]?.toLowerCase() === 'inbox' && subSegments.length === 1) {
      return viewParam === 'history'
        ? (focusParam ? { tab: 'history', focus: focusParam } : { tab: 'history' })
        : { tab: 'inbox' };
    }
    return null;
  }

  let pathname = pathPart;
  if (/^https?:\/\//i.test(pathPart)) {
    const schemeEnd = pathPart.indexOf('://') + 3;
    const nextSlash = pathPart.indexOf('/', schemeEnd);
    pathname = nextSlash >= 0 ? pathPart.slice(nextSlash) : '/';
  } else if (!pathPart.startsWith('/')) {
    return null;
  }

  const segments = pathname.split('/').filter((part: string) => part.length > 0);
  if (segments.length === 0) return null;

  const root = segments[0].toLowerCase();
  if (root === 'notifications' && segments.length <= 2) {
    const focus = trimmed(query.get('focus')) || (segments[1] ? decodeSegment(segments[1]) : '');
    return focus ? { tab: 'history', focus } : { tab: 'history' };
  }
  if (root === 'inbox' && segments.length === 1) {
    const view = trimmed(query.get('view')).toLowerCase();
    if (view === 'history') {
      const focus = trimmed(query.get('focus'));
      return focus ? { tab: 'history', focus } : { tab: 'history' };
    }
    return { tab: 'inbox' };
  }
  return null;
}

/**
 * Unresolved Needs-You cards and waiting decisions live in Needs-You / Inbox, never in History.
 */
export function isWaitingNeedsYouHistoryEntry(
  entry: AssistantNotificationEntry,
  waitingIds: ReadonlySet<string>
): boolean {
  const rec = entry.record;
  const kind = trimmed(rec?.kind).toLowerCase();
  if (!entry.isHandled && (kind === 'needs_user' || kind === 'interaction')) {
    return true;
  }
  if (waitingIds.size === 0) return false;
  if (waitingIds.has(entry.id)) return true;
  if (rec) {
    if (waitingIds.has(rec.id)) return true;
    if ((kind === 'needs_user' || kind === 'interaction') && rec.todo_id && waitingIds.has(rec.todo_id)) {
      return true;
    }
  }
  return false;
}

export function excludeWaitingNeedsYouEntries(
  entries: readonly AssistantNotificationEntry[],
  waitingIds?: ReadonlySet<string>
): AssistantNotificationEntry[] {
  const waiting = waitingIds || new Set<string>();
  return entries.filter((entry: AssistantNotificationEntry) => !isWaitingNeedsYouHistoryEntry(entry, waiting));
}

/**
 * Filters legacy notification entries by Wave 37D kind or legacy status while excluding
 * still-waiting Needs-You cards.
 */
export function filterHistoryEntries(
  entries: readonly AssistantNotificationEntry[],
  filter: HistoryKindFilter | AssistantNotificationsFilter,
  waitingIds?: ReadonlySet<string>
): AssistantNotificationEntry[] {
  const visible = excludeWaitingNeedsYouEntries(entries, waitingIds);
  if (filter === 'scheduled') {
    return visible.filter((entry: AssistantNotificationEntry) => entry.isRoutine);
  }
  if (filter === 'notifications') {
    return visible.filter((entry: AssistantNotificationEntry) => {
      const k = trimmed(entry.record?.kind).toLowerCase();
      return !entry.isRoutine && k !== 'needs_user' && k !== 'interaction';
    });
  }
  if (filter === 'decisions') {
    return visible.filter((entry: AssistantNotificationEntry) => trimmed(entry.record?.kind).toLowerCase() === 'needs_user');
  }
  if (filter === 'cards') {
    return visible.filter((entry: AssistantNotificationEntry) => trimmed(entry.record?.kind).toLowerCase() === 'interaction');
  }
  if (filter === 'unhandled') {
    return visible.filter((entry: AssistantNotificationEntry) => !entry.isHandled && !entry.intercept && entry.canAck);
  }
  if (filter === 'handled') {
    return visible.filter((entry: AssistantNotificationEntry) => entry.isHandled);
  }
  return visible;
}

export type HistorySemanticTone = 'ok' | 'failed' | 'notice' | 'neutral';

export interface HistorySingleRow {
  readonly kind: 'single';
  readonly id: string;
  readonly item: UnifiedHistoryItem;
  readonly timestampMs: number;
}

export interface HistoryRoutineRunRow {
  readonly kind: 'run';
  readonly id: string;
  readonly taskTitle: string;
  readonly items: readonly UnifiedHistoryItem[];
  readonly at: string;
  readonly timestampMs: number;
  readonly taskId?: string;
}

export type HistoryDisplayRow = HistorySingleRow | HistoryRoutineRunRow;

export interface HistoryDayGroup {
  readonly dayKey: string;
  readonly at: string;
  readonly timestampMs: number;
  readonly isToday: boolean;
  readonly rows: readonly HistoryDisplayRow[];
}

export function historyKindLabelKey(kind: HistoryKindFilter): string {
  switch (kind) {
    case 'notifications':
      return 'history_kind_notifications';
    case 'decisions':
      return 'history_kind_decisions';
    case 'cards':
      return 'history_kind_cards';
    case 'scheduled':
      return 'history_kind_scheduled';
    default:
      return 'history_kind_all';
  }
}

export function historyRowTypeLabelKey(item: UnifiedHistoryItem): string {
  switch (item.kind) {
    case 'needs_user':
      return 'history_row_type_decision';
    case 'interaction':
      return 'history_row_type_card';
    case 'routine_push':
      return 'history_row_type_scheduled';
    default:
      return 'history_row_type_notification';
  }
}

export function matchesHistoryKind(item: UnifiedHistoryItem, filter: HistoryKindFilter): boolean {
  switch (filter) {
    case 'notifications':
      return item.kind === 'notify_user';
    case 'decisions':
      return item.kind === 'needs_user';
    case 'cards':
      return item.kind === 'interaction';
    case 'scheduled':
      return item.kind === 'routine_push';
    default:
      return true;
  }
}

export function matchesHistorySearch(
  item: UnifiedHistoryItem,
  query: string,
  translate?: (key: string) => string
): boolean {
  const q = trimmed(query).toLowerCase();
  if (!q) return true;

  const fallbackTitle = translate ? translate(item.untitledFallbackKey) : '';
  const mainChatLabel = item.sourceIsMainChat && translate ? translate('history_details_main_chat') : '';
  const haystacks: string[] = [
    item.title,
    fallbackTitle,
    item.summary,
    item.sourceLabel,
    mainChatLabel,
    item.outcomeInline ?? '',
    item.raw ?? ''
  ];

  if (item.outcomeKind && translate) {
    haystacks.push(translate(`history_outcome_${item.outcomeKind}`));
  }
  if (item.answers) {
    for (let i = 0; i < item.answers.length; i += 1) {
      haystacks.push(item.answers[i].label);
      if (item.answers[i].answer) haystacks.push(item.answers[i].answer ?? '');
    }
  }
  for (let i = 0; i < item.extraLines.length; i += 1) {
    haystacks.push(item.extraLines[i]);
  }

  for (let i = 0; i < haystacks.length; i += 1) {
    if (haystacks[i] && haystacks[i].toLowerCase().indexOf(q) >= 0) {
      return true;
    }
  }
  return false;
}

export function filterHistoryItems(
  items: readonly UnifiedHistoryItem[],
  filter: HistoryKindFilter,
  query: string = '',
  translate?: (key: string) => string
): UnifiedHistoryItem[] {
  const cleanQuery = trimmed(query);
  if (filter === 'all' && !cleanQuery) {
    return items.slice();
  }
  return items.filter((item: UnifiedHistoryItem) =>
    matchesHistoryKind(item, filter) && matchesHistorySearch(item, cleanQuery, translate)
  );
}

export function historyItemTone(item: UnifiedHistoryItem): HistorySemanticTone {
  if (
    item.deliveryBadge?.tone === 'danger' ||
    item.fallbackBadge?.tone === 'danger' ||
    (item.kind === 'routine_push' && (item.runPhase === 'failed' || (!item.runPhase && item.runStatus === 'failed')))
  ) {
    return 'failed';
  }
  if (item.kind === 'routine_push') {
    if (item.runPhase) {
      return item.runPhase === 'succeeded' && !item.held ? 'ok' : 'neutral';
    }
    return item.runStatus === 'ok' && !item.held ? 'ok' : 'neutral';
  }
  if (item.kind === 'notify_user') {
    return item.held ? 'neutral' : 'notice';
  }
  if (
    item.outcomeKind === 'allowed' ||
    item.outcomeKind === 'accepted' ||
    item.outcomeKind === 'done' ||
    item.outcomeKind === 'resolved' ||
    (!item.outcomeKind && (item.stateKind === 'answered' || item.stateKind === 'answered_by_assistant'))
  ) {
    return 'ok';
  }
  return 'neutral';
}

function isFoldableRoutineRun(item: UnifiedHistoryItem): boolean {
  if (item.kind !== 'routine_push' || item.held) return false;
  return item.runPhase ? item.runPhase === 'succeeded' : item.runStatus === 'ok';
}

function routineRunTaskKey(item: UnifiedHistoryItem): string {
  const taskId = trimmed(item.taskId);
  if (taskId) return 'id:' + taskId;
  const label = trimmed(item.sourceLabel) || trimmed(item.title);
  return label ? 'name:' + label : '';
}

/**
 * Collapses >= 2 consecutive successful non-held scheduled task runs from the same task
 * inside the same local calendar day into a single expandable group row.
 */
export function mergeRoutineRuns(
  items: readonly UnifiedHistoryItem[],
  timeZone?: string
): HistoryDisplayRow[] {
  const out: HistoryDisplayRow[] = [];
  let streak: UnifiedHistoryItem[] = [];
  let streakTaskKey = '';
  let streakDayKey = '';

  const flush = (): void => {
    if (streak.length === 0) return;
    if (streak.length >= 2) {
      const first = streak[0];
      out.push({
        kind: 'run',
        id: 'run:' + first.id,
        taskTitle: trimmed(first.sourceLabel) || trimmed(first.title),
        items: streak.slice(),
        at: first.at,
        timestampMs: first.timestampMs,
        taskId: first.taskId
      });
    } else {
      const only = streak[0];
      out.push({
        kind: 'single',
        id: only.id,
        item: only,
        timestampMs: only.timestampMs
      });
    }
    streak = [];
    streakTaskKey = '';
    streakDayKey = '';
  };

  for (let i = 0; i < items.length; i += 1) {
    const item = items[i];
    if (!isFoldableRoutineRun(item)) {
      flush();
      out.push({
        kind: 'single',
        id: item.id,
        item,
        timestampMs: item.timestampMs
      });
      continue;
    }

    const taskKey = routineRunTaskKey(item);
    const dayKey = localCalendarDayKey(item.timestampMs, timeZone);
    if (
      streak.length > 0 &&
      taskKey &&
      taskKey === streakTaskKey &&
      dayKey &&
      dayKey === streakDayKey
    ) {
      streak.push(item);
    } else {
      flush();
      streak = [item];
      streakTaskKey = taskKey;
      streakDayKey = dayKey;
    }
  }
  flush();
  return out;
}

/** Groups merged History rows by local calendar day (preserving newest-first order). */
export function groupHistoryByDay(
  items: readonly UnifiedHistoryItem[],
  nowMs: number = Date.now(),
  timeZone?: string
): HistoryDayGroup[] {
  const rows = mergeRoutineRuns(items, timeZone);
  const todayKey = localCalendarDayKey(nowMs, timeZone);
  const groups: HistoryDayGroup[] = [];

  for (let i = 0; i < rows.length; i += 1) {
    const row = rows[i];
    const prev = groups.length > 0 ? groups[groups.length - 1] : null;
    const dayKey = localCalendarDayKey(row.timestampMs, timeZone) || (prev ? prev.dayKey : (todayKey || 'unknown'));
    const rowAt = row.kind === 'run' ? row.at : row.item.at;
    if (prev && prev.dayKey === dayKey) {
      (prev.rows as HistoryDisplayRow[]).push(row);
    } else {
      groups.push({
        dayKey,
        at: rowAt,
        timestampMs: row.timestampMs,
        isToday: Boolean(todayKey && dayKey === todayKey),
        rows: [row]
      });
    }
  }
  return groups;
}

export function resolveFocusedHistoryItemId(
  items: readonly UnifiedHistoryItem[],
  focus: string | undefined | null
): string {
  const target = trimmed(focus);
  if (!target) return '';
  for (let i = 0; i < items.length; i += 1) {
    const item = items[i];
    if (
      item.id === target ||
      item.id === `ix:${target}` ||
      item.id === `todo:${target}` ||
      item.id === `decision:${target}` ||
      item.notificationId === target ||
      item.todoId === target ||
      item.runId === target
    ) {
      return item.id;
    }
  }
  return '';
}

export function findRunHoldingItemId(
  days: readonly HistoryDayGroup[],
  itemId: string
): string {
  const target = trimmed(itemId);
  if (!target) return '';
  for (let d = 0; d < days.length; d += 1) {
    const rows = days[d].rows;
    for (let r = 0; r < rows.length; r += 1) {
      const row = rows[r];
      if (row.kind !== 'run') continue;
      for (let i = 0; i < row.items.length; i += 1) {
        if (row.items[i].id === target) {
          return row.id;
        }
      }
    }
  }
  return '';
}

export function formatAnsweredViaText(
  via: InteractionAnsweredVia | undefined,
  translate: (key: string) => string
): string {
  if (!via) return '';
  if (via.kind === 'device') {
    const device = trimmed(via.device);
    if (device) {
      return translate('history_answered_on_device').replace('{device}', device);
    }
    return translate('history_answered_on_unnamed_device');
  }
  if (via.kind === 'extension') {
    const ext = trimmed(via.extension);
    return ext ? translate('history_answered_by_extension').replace('{extension}', ext) : '';
  }
  if (via.kind === 'channel') {
    const raw = trimmed(via.channel);
    const lower = raw.toLowerCase();
    const label = (lower === 'lark' || lower === 'feishu')
      ? translate('history_channel_lark')
      : raw;
    return label ? translate('history_answered_in_channel').replace('{channel}', label) : '';
  }
  if (via.kind === 'token') {
    return translate('history_answered_without_device');
  }
  return '';
}

export function formatOutcomeText(
  outcomeKind: string | undefined,
  outcomeInline: string | undefined,
  answers: readonly { readonly label: string; readonly answer?: string }[] | undefined,
  translate: (key: string) => string
): string {
  if (answers && answers.length > 1) {
    const pairs: string[] = [];
    for (let i = 0; i < answers.length; i += 1) {
      const a = answers[i];
      if (a.answer) {
        pairs.push(
          translate('history_answer_pair')
            .replace('{question}', a.label)
            .replace('{answer}', a.answer)
        );
      } else {
        pairs.push(a.label);
      }
    }
    if (pairs.length > 0) return pairs.join(' · ');
  }
  const inline = trimmed(outcomeInline);
  if (inline) return inline;
  if (!outcomeKind) return '';
  return translate(`history_outcome_${outcomeKind}`);
}

export function resolveFocusedHistoryEntryId(
  entries: readonly AssistantNotificationEntry[],
  focus: string | undefined | null
): string {
  const target = trimmed(focus);
  if (!target) return '';
  const match = entries.find((entry: AssistantNotificationEntry) =>
    entry.id === target || entry.record?.id === target
  );
  return match ? match.id : '';
}

/**
 * Normal fallback, parked, scheduled, and Inbox relay notices use neutral chrome;
 * only explicit failed deliveries use danger styling (#23097).
 */
export function classifyInboxNoticeTone(status: string): InboxNoticeTone {
  const normalized = trimmed(status).toLowerCase();
  if (normalized === 'failed' || normalized === 'refused' || normalized === 'delivery_failed') {
    return 'danger';
  }
  return 'neutral';
}

export function resolveTodoForwardPresentation(
  rawForward: Object | undefined | null
): InboxTodoForwardPresentation | null {
  if (!rawForward || typeof rawForward !== 'object' || Array.isArray(rawForward)) {
    return null;
  }
  const rec = rawForward as Record<string, Object>;
  const rawStatus = typeof rec['status'] === 'string' ? trimmed(rec['status'] as string).toLowerCase() : '';
  if (!rawStatus) return null;
  const labelKey = TODO_FORWARD_STATUS_KEYS[rawStatus];
  if (!labelKey) return null;

  const rawReason = typeof rec['reason'] === 'string' ? trimmed(rec['reason'] as string) : '';
  const reasonKey = rawReason ? (TODO_FORWARD_REASON_KEYS[rawReason] || '') : '';
  return {
    status: rawStatus,
    labelKey,
    reasonKey,
    rawReason,
    tone: classifyInboxNoticeTone(rawStatus)
  };
}
