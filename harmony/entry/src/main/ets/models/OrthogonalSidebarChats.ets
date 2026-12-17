import { sortByConversationOrder } from '../core/ConversationOrder';
import { conversationPinsOrthogonal, effectiveConversationPins } from '../core/ConversationPins';
import type { ConversationPin } from '../core/ConversationPins';
import {
  AllChatGroup,
  allAssistantChatGroups,
  assistantChatSource,
  assistantChatState,
  assistantSidebarChats,
  orderedOpenConversationRows,
  ScheduledChatOrigins,
  SidebarChats
} from './AssistantRecentChats';
import { ResourceRow, Wire } from './Wire';

function isAside(data: Record<string, Object>): boolean {
  return Wire.text(data, 'origin').trim() === 'aside';
}

function updatedStamp(row: ResourceRow): number {
  const value = Wire.text(row.readData(), 'updated_at');
  const stamp = Date.parse(value);
  const fraction = value.match(/:\d{2}\.\d{3}(\d+)/);
  return Number.isFinite(stamp) ? stamp + (fraction ? Number('0.' + fraction[1]) : 0) : Number.NEGATIVE_INFINITY;
}

function newestFirst(rows: ResourceRow[]): ResourceRow[] {
  const activity = new Map<ResourceRow, number>();
  for (const row of rows) activity.set(row, updatedStamp(row));
  return rows.sort((a: ResourceRow, b: ResourceRow) => {
    const first = activity.get(a)!, second = activity.get(b)!;
    if (first !== second) return second - first;
    const left = a.session || a.id, right = b.session || b.id;
    return left < right ? -1 : left > right ? 1 : 0;
  });
}

/**
 * Orthogonal-pin-aware sidebar projection. When `conversation_pins_orthogonal` is active,
 * omits the standalone Directions section (`directions = []`), keeps pinned directions in
 * `pinned` alongside ordinary pinned chats in `pinned_conversations` order, and lets
 * unpinned directions flow into `recent`. On legacy hubs, delegates to `assistantSidebarChats`.
 */
export function orthogonalSidebarChats(
  conversations: ResourceRow[],
  main: string,
  mainMachine: string,
  options: Record<string, Object>,
  history: ScheduledChatOrigins,
  group: string,
  manager: string,
  order: readonly string[] = [],
  runningIds?: ReadonlySet<string>
): SidebarChats {
  if (!conversationPinsOrthogonal(options)) {
    return assistantSidebarChats(conversations, main, mainMachine, options, history, group, manager, order, runningIds);
  }
  const result = new SidebarChats();
  const leaders = new Set<string>(Wire.strings(options, 'leaders'));
  const background = Wire.text(options, 'background_supervisor');
  const pinEntries = effectiveConversationPins(options);
  const pinnedById = new Map<string, ConversationPin>();
  for (const pin of pinEntries) pinnedById.set(pin.conversation_id, pin);
  const showScheduled = Wire.bool(options, 'recent_task_chats');
  const pinnedRows = new Map<string, ResourceRow>();
  for (const row of conversations) {
    const id = row.session || row.id;
    if (!id || (row.group && row.group !== group) || (row.manager && row.manager !== manager) ||
      (id === main && (!mainMachine || row.machine === mainMachine))) continue;
    const data = row.data();
    if (Wire.bool(data, 'archived') || isAside(data)) continue;
    const pin = pinnedById.get(id);
    if (pin && id !== main && id !== background) {
      const existing = pinnedRows.get(id);
      if (!existing || (pin.machine_id && row.machine === pin.machine_id && existing.machine !== pin.machine_id)) {
        pinnedRows.set(id, row);
      }
      continue;
    }
    if (!showScheduled && !leaders.has(id) && (id === background || assistantChatSource(row, history) === 'task')) continue;
    result.recent.push(row);
  }
  for (const pin of pinEntries) {
    const row = pinnedRows.get(pin.conversation_id);
    if (row) {
      result.pinned.push(row);
      pinnedRows.delete(pin.conversation_id);
    }
  }
  const ordered = sortByConversationOrder(newestFirst(result.recent), order, (row: ResourceRow): string => row.session || row.id);
  result.recent = runningIds ? ordered.filter((row: ResourceRow, index: number) => {
    const state = assistantChatState(row);
    return index < 5 || runningIds.has(row.session || row.id) || state === 'working' || state === 'running';
  }) : ordered.slice(0, 5);
  return result;
}

/**
 * Orthogonal-pin-aware All Chats filter groups. Adds the `'directions'` filter chip
 * ("Directions") after `'mine'` when `orthogonal` is true.
 */
export function orthogonalAllAssistantChatGroups(
  conversations: ResourceRow[],
  main: string,
  mainMachine: string,
  group: string,
  manager: string,
  supportsOrigin: boolean,
  history: ScheduledChatOrigins,
  order: readonly string[] = [],
  leaders: readonly string[] = [],
  orthogonal: boolean = false
): AllChatGroup[] {
  const base = allAssistantChatGroups(conversations, main, mainMachine, group, manager, supportsOrigin, history, order);
  if (!orthogonal) return base;
  const all = orderedOpenConversationRows(conversations, main, mainMachine, group, manager, order);
  const leaderSet = new Set<string>(leaders);
  const directionRows = all.filter((row: ResourceRow) => leaderSet.has(row.session || row.id));
  const out: AllChatGroup[] = [];
  for (const item of base) {
    out.push(item);
    if (item.id === 'mine') out.push(new AllChatGroup('directions', directionRows));
  }
  return out;
}
