import { canonicalPersonaLink } from './WireCompatibility.ts';

export interface AssistantCardSpan {
  key: string;
  start: number;
  end: number;
  complete: boolean;
  valid: boolean;
  fallback: string;
}

export class AssistantMessagePart {
  id: string;
  text: string;
  cardKey: string;
  constructor(id: string, text: string = '', cardKey: string = '') { this.id = id; this.text = text; this.cardKey = cardKey; }
}

/** Keep surrounding Markdown and the server's opaque block identity in their original order. */
export function assistantMessageParts(text: string, spans: AssistantCardSpan[], unavailable: string): AssistantMessagePart[] {
  const result: AssistantMessagePart[] = [];
  let cursor = 0;
  for (const span of spans) {
    if (!Number.isSafeInteger(span.start) || !Number.isSafeInteger(span.end) || span.start < cursor || span.end < span.start || span.end > text.length)
      return [new AssistantMessagePart('text:0', text)];
    if (span.start > cursor) result.push(new AssistantMessagePart('text:' + String(cursor), text.slice(cursor, span.start)));
    if (span.complete && span.valid) result.push(new AssistantMessagePart('card:' + span.key, '', span.key));
    else result.push(new AssistantMessagePart('fallback:' + span.key, span.fallback || unavailable));
    cursor = span.end;
  }
  if (cursor < text.length) result.push(new AssistantMessagePart('text:' + String(cursor), text.slice(cursor)));
  return result;
}

// ============================================================================
// Wave 42B2 Shared Card / Tray Pure Logic Helpers (#25855, #25898, #25931, #24067, #24032, #22425)
// Zero ArkUI / .ets imports so Node unit tests and ArkTS both execute verbatim.
// ============================================================================

function asObj(raw: Object | null | undefined): Record<string, Object> | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  return raw as Record<string, Object>;
}

function asStr(raw: Object | undefined): string {
  return typeof raw === 'string' ? raw : '';
}

function asNum(raw: Object | undefined, fallback: number = 0): number {
  return typeof raw === 'number' && Number.isFinite(raw) ? raw : fallback;
}

function asBool(raw: Object | undefined): boolean {
  return raw === true;
}

function asArr(raw: Object | undefined): Object[] {
  return Array.isArray(raw) ? (raw as Object[]) : [];
}

function cleanOneLine(raw: string): string {
  if (!raw) return '';
  return raw
    .split(/\r?\n/)
    .map((line: string) => line.trim())
    .filter((line: string) => line.length > 0)
    .join(' ');
}

function parseTimeMs(raw: string): number {
  if (!raw) return 0;
  const parsed = Date.parse(raw);
  return Number.isFinite(parsed) ? parsed : 0;
}

// ----------------------------------------------------------------------------
// 1. In Progress Row Steps & Task Roots Folding (#25855)
// ----------------------------------------------------------------------------

export type RowStepsSource = 'steps' | 'subtasks';
export type RowStepsChecklistStatus = 'done' | 'in_progress' | 'pending' | 'skipped' | 'failed';

export interface RowStepsCount {
  readonly value: number;
  readonly total: number;
  readonly source: RowStepsSource;
}

export interface RowStepsSubtask {
  readonly id: string;
  readonly title: string;
  readonly state: string;
}

export interface RowStepsChecklistItem {
  readonly text: string;
  readonly status: RowStepsChecklistStatus;
}

export interface RowStepsModel {
  readonly count?: RowStepsCount;
  readonly countLabel: string;
  readonly subtasks: readonly RowStepsSubtask[];
  readonly checklist: readonly RowStepsChecklistItem[];
  readonly summary: string;
  readonly original: string;
  readonly opens: boolean;
}

export interface RowStepsCountLabels {
  readonly stepFormat: string;     // e.g. "Step {value}/{total}"
  readonly subtasksFormat: string; // e.g. "Subtasks {value}/{total}"
}

export const DEFAULT_ROW_STEPS_COUNT_LABELS: RowStepsCountLabels = {
  stepFormat: 'Step {value}/{total}',
  subtasksFormat: 'Subtasks {value}/{total}'
};

export interface RowStepsBuildInput {
  readonly todo: Object;
  readonly todos: readonly Object[];
  readonly leadSession?: Object | null;
  readonly statusOf: (todo: Object) => string;
  readonly usageLimit?: boolean;
  readonly labels?: RowStepsCountLabels;
}

export interface FoldRunningTaskResult {
  readonly roots: ReadonlyMap<string, string>;
  readonly visibleRootIds: ReadonlySet<string>;
  readonly foldedCount: number;
}

/**
 * Each In Progress task's highest ancestor among `runningIds`, walking `part_of` through non-running ancestors
 * (`ActionTrayContent.taskRoots` / `trayTaskRoots`, `#25855`). Members of a cycle stay their own; a tail reaching
 * a cycle joins its first listed member.
 */
export function foldRunningTaskIds(
  runningIds: readonly string[],
  parentOf: (id: string) => string | undefined
): FoldRunningTaskResult {
  const roots = new Map<string, string>();
  const uniqueIds: string[] = [];
  for (let i = 0; i < runningIds.length; i++) {
    const id = (runningIds[i] || '').trim();
    if (id && !roots.has(id)) {
      roots.set(id, id);
      uniqueIds.push(id);
    }
  }
  if (uniqueIds.length <= 1) {
    return {
      roots,
      visibleRootIds: new Set<string>(uniqueIds),
      foldedCount: 0
    };
  }
  const up = (id: string): string => (parentOf(id) || '').trim();
  for (let i = 0; i < uniqueIds.length; i++) {
    const id = uniqueIds[i];
    const path: string[] = [id];
    let root = id;
    let next = up(id);
    while (next) {
      const cycleIdx = path.indexOf(next);
      if (cycleIdx >= 0) {
        if (cycleIdx === 0) {
          root = id;
        } else {
          let found = root;
          for (let k = cycleIdx; k < path.length; k++) {
            if (roots.has(path[k])) {
              found = path[k];
              break;
            }
          }
          root = found;
        }
        break;
      }
      path.push(next);
      if (roots.has(next)) {
        root = next;
      }
      next = up(next);
    }
    roots.set(id, root);
  }
  const visibleRootIds = new Set<string>();
  let foldedCount = 0;
  for (let i = 0; i < runningIds.length; i++) {
    const id = (runningIds[i] || '').trim();
    if (!id) continue;
    if ((roots.get(id) || id) === id) {
      visibleRootIds.add(id);
    } else {
      foldedCount++;
    }
  }
  return { roots, visibleRootIds, foldedCount };
}

function stepOrder(state: string): number {
  switch (state) {
    case 'done': return 0;
    case 'working': return 1;
    case 'waiting':
    case 'needs_you':
    case 'interrupted':
    case 'usage_limit': return 3;
    case 'unread':
    case 'followup': return 4;
    case 'not_started': return 5;
    case 'failed': return 6;
    default: return 5;
  }
}

function normalizeChecklistStatus(rawStatus: string): RowStepsChecklistStatus {
  const s = rawStatus.trim().toLowerCase();
  if (s === 'done' || s === 'completed') return 'done';
  if (s === 'in_progress' || s === 'running' || s === 'active') return 'in_progress';
  if (s === 'failed' || s === 'error') return 'failed';
  if (s === 'skipped') return 'skipped';
  return 'pending';
}

function validRowStepsCount(value: number, total: number, source: RowStepsSource): RowStepsCount | undefined {
  if (!Number.isFinite(value) || !Number.isFinite(total)) return undefined;
  const v = Math.floor(value);
  const t = Math.floor(total);
  if (t <= 0 || v < 0 || v > t) return undefined;
  return { value: v, total: t, source };
}

export function formatRowStepsCountLabel(
  count: RowStepsCount | undefined,
  labels: RowStepsCountLabels = DEFAULT_ROW_STEPS_COUNT_LABELS
): string {
  if (!count) return '';
  const tpl = count.source === 'subtasks' ? labels.subtasksFormat : labels.stepFormat;
  return tpl
    .replace('{value}', String(count.value))
    .replace('{total}', String(count.total));
}

export function buildTodoRowSteps(input: RowStepsBuildInput): RowStepsModel {
  const todoObj = asObj(input.todo);
  const todoId = asStr(todoObj?.['id']).trim();
  const labels = input.labels || DEFAULT_ROW_STEPS_COUNT_LABELS;

  // Build parent -> non-cancelled children adjacency map
  const under = new Map<string, Record<string, Object>[]>();
  const rawList = input.todos;
  for (let i = 0; i < rawList.length; i++) {
    const child = asObj(rawList[i]);
    if (!child) continue;
    const cid = asStr(child['id']).trim();
    const partOf = asStr(child['part_of']).trim();
    if (!cid || !partOf || partOf === cid) continue;
    const existing = under.get(partOf);
    if (existing) existing.push(child);
    else under.set(partOf, [child]);
  }

  // BFS every descendant through subtasks of subtasks once
  const descendants: Record<string, Object>[] = [];
  const seen = new Set<string>(todoId ? [todoId] : []);
  const queue: Record<string, Object>[] = (todoId && under.get(todoId)) ? [...(under.get(todoId) as Record<string, Object>[])] : [];
  while (queue.length > 0) {
    const child = queue.shift() as Record<string, Object>;
    const cid = asStr(child['id']).trim();
    if (!cid || seen.has(cid)) continue;
    seen.add(cid);
    const cancelledAt = asStr(child['cancelled_at']).trim();
    const statusField = asStr(child['status']).trim();
    if (!cancelledAt && statusField !== 'cancelled') {
      descendants.push(child);
    }
    const grandchildren = under.get(cid);
    if (grandchildren) {
      for (let g = 0; g < grandchildren.length; g++) queue.push(grandchildren[g]);
    }
  }

  const subtaskEntries: { item: RowStepsSubtask; createdMs: number }[] = [];
  for (let i = 0; i < descendants.length; i++) {
    const sub = descendants[i];
    const sid = asStr(sub['id']).trim();
    const st = input.statusOf(sub);
    subtaskEntries.push({
      item: {
        id: sid,
        title: asStr(sub['title']).trim(),
        state: st
      },
      createdMs: parseTimeMs(asStr(sub['created_at']))
    });
  }
  subtaskEntries.sort((a, b) => {
    const oa = stepOrder(a.item.state);
    const ob = stepOrder(b.item.state);
    if (oa !== ob) return oa - ob;
    if (a.createdMs !== b.createdMs) return a.createdMs - b.createdMs;
    return a.item.id < b.item.id ? -1 : (a.item.id > b.item.id ? 1 : 0);
  });
  const subtasks = subtaskEntries.map((entry) => entry.item);

  const lead = asObj(input.leadSession);
  const plan = asObj(lead?.['plan']);
  const rawPlanItems = asArr(plan?.['items']);
  const checklist: RowStepsChecklistItem[] = [];
  if (subtasks.length === 0) {
    for (let i = 0; i < rawPlanItems.length; i++) {
      const it = asObj(rawPlanItems[i]);
      if (!it) continue;
      const text = cleanOneLine(asStr(it['title']) || asStr(it['text']) || asStr(it['step']));
      if (!text) continue;
      checklist.push({
        text,
        status: normalizeChecklistStatus(asStr(it['status']))
      });
    }
  }

  let count: RowStepsCount | undefined = undefined;
  if (subtasks.length > 0) {
    const doneSubtasks = subtasks.filter((s: RowStepsSubtask) => s.state === 'done').length;
    count = { value: doneSubtasks, total: subtasks.length, source: 'subtasks' };
  } else {
    const supervision = asObj(todoObj?.['supervision']);
    const progress = asObj(supervision?.['progress']);
    const progStep = asNum(progress?.['step'], -1);
    const progSteps = asNum(progress?.['steps'], -1);
    count = validRowStepsCount(progStep, progSteps, 'steps');
    if (!count && plan) {
      const planTotal = asNum(plan['total'], checklist.length);
      const planDone = asNum(
        plan['done'],
        checklist.filter((c: RowStepsChecklistItem) => c.status === 'done').length
      );
      count = validRowStepsCount(planDone, planTotal, 'steps');
    }
  }

  const summary = cleanOneLine(asStr(lead?.['activity_summary']));
  const planCurrent = cleanOneLine(asStr(plan?.['current']));
  const activityObj = asObj(lead?.['activity']);
  const leadLast = cleanOneLine(asStr(lead?.['last_text']) || asStr(activityObj?.['text']));
  const words = planCurrent || leadLast;
  const quoted = cleanOneLine(asStr(lead?.['activity_original'])) || (summary ? '' : words);
  const saidByItem = checklist.some(
    (c: RowStepsChecklistItem) => c.status === 'in_progress' && cleanOneLine(c.text) === quoted
  );
  const original = saidByItem ? '' : quoted;
  const usageLimit = input.usageLimit === true;
  const opens = subtasks.length > 0 || (!usageLimit && (checklist.length > 0 || original.length > 0));

  return {
    count,
    countLabel: formatRowStepsCountLabel(count, labels),
    subtasks,
    checklist,
    summary,
    original,
    opens
  };
}

/** Joins the row's step/subtask count with its summary/detail line (`"Step 3/5 · Running tests"`). */
export function formatRowStepsLine(steps: RowStepsModel | undefined, detail: string): string {
  const parts: string[] = [];
  if (steps && steps.countLabel) parts.push(steps.countLabel);
  const body = cleanOneLine((steps && steps.summary) ? steps.summary : detail);
  if (body) parts.push(body);
  return parts.join(' · ');
}

/**
 * Finished row freshness for the Finished badge (`#25855` / `#25668`): true when never opened (`!seen_at`)
 * or seen before the task finished.
 */
export function isFreshFinishedTodo(todo: Object, fallbackFinishedAtMs: number = 0): boolean {
  const obj = asObj(todo);
  if (!obj) return false;
  const seenMs = parseTimeMs(asStr(obj['seen_at']));
  const doneMs = parseTimeMs(asStr(obj['done_at']));
  const supervision = asObj(obj['supervision']);
  const reviews = asArr(supervision?.['reviews']);
  const lastReview = reviews.length > 0 ? asObj(reviews[reviews.length - 1]) : null;
  const reviewAcceptedMs = (asStr(supervision?.['state']) === 'accepted' && asStr(lastReview?.['verdict']) === 'accepted')
    ? parseTimeMs(asStr(lastReview?.['at']))
    : 0;
  const delivery = asObj(obj['delivery']);
  const deliveryMs = asStr(delivery?.['state']) === 'live' ? parseTimeMs(asStr(delivery?.['at'])) : 0;
  const finishedMs = Math.max(doneMs, reviewAcceptedMs, deliveryMs, fallbackFinishedAtMs);
  if (finishedMs <= 0) return false;
  if (seenMs <= 0) return true;
  return seenMs < finishedMs;
}

// ----------------------------------------------------------------------------
// 2. Superseded Failed Starts, Covered Plan Handoffs, & Plain Failure Words (#25898, #25931)
// ----------------------------------------------------------------------------

export interface SupersededTarget {
  readonly id: string;
  readonly title: string;
}

export interface SupersededInfo {
  readonly todoId?: string;
  readonly todoTitle?: string;
  readonly text: string;
}

export interface SupersededCopyStrings {
  readonly coveredByTitle: string; // "Covered by “{title}”"
  readonly coveredByOther: string; // "Covered by another task"
}

export const DEFAULT_SUPERSEDED_COPY: SupersededCopyStrings = {
  coveredByTitle: 'Covered by “{title}”',
  coveredByOther: 'Covered by another task'
};

/** Extracts the first `#NN` issue reference (`2`–`7` ASCII digits not followed by word chars). */
export function extractIssueNumber(title: string): string {
  const m = /(?:^|[^A-Za-z0-9_])#(\d{2,7})(?![A-Za-z0-9_])/.exec(title || '');
  return m ? m[1] : '';
}

function normalizeWorkTitle(title: string): string {
  if (!title) return '';
  let out = '';
  const lower = title.toLowerCase();
  for (let i = 0; i < lower.length; i++) {
    const ch = lower[i];
    // Keep letters and numbers across scripts, drop whitespace/punctuation/symbols
    if (/[\p{L}\p{N}]/u.test(ch)) out += ch;
  }
  return out;
}

/**
 * Work-identity keys across plans (`pr:`, `issue:`, or normalized `title:` >= 6 chars).
 * Intentionally omits `plan_id` so an active sibling in a multi-task plan never masks an unrelated
 * failed task in the same plan (`#25898`).
 */
export function todoWorkIdentityKeys(todo: Object): string[] {
  const obj = asObj(todo);
  if (!obj) return [];
  const keys: string[] = [];
  let pr = asStr(obj['pr_url']).trim();
  const cut = pr.search(/[?#]/);
  if (cut >= 0) pr = pr.slice(0, cut);
  while (pr.endsWith('/')) pr = pr.slice(0, -1);
  if (pr) keys.push('pr:' + pr.toLowerCase());
  const title = asStr(obj['title']);
  const issue = extractIssueNumber(title);
  if (issue) keys.push('issue:' + issue);
  const norm = normalizeWorkTitle(title);
  if (Array.from(norm).length >= 6) keys.push('title:' + norm);
  return keys;
}

/** Related keys within a row/closed group, including `plan_id`. */
export function todoRelatedKeys(todo: Object): string[] {
  const keys = todoWorkIdentityKeys(todo);
  const obj = asObj(todo);
  const planId = asStr(obj?.['plan_id']).trim();
  if (planId) keys.push('plan:' + planId);
  return keys;
}

function viewIsSuperseded(viewObj: Record<string, Object> | null): boolean {
  if (!viewObj) return false;
  if (asStr(viewObj['reason']) === 'superseded') return true;
  const line = asObj(viewObj['line']);
  return asStr(line?.['key']) === 'superseded';
}

function isCancelledForSupersede(td: Record<string, Object>, viewObj: Record<string, Object> | null): boolean {
  return Boolean(asStr(td['cancelled_at']).trim()) ||
    asStr(td['status']) === 'cancelled' ||
    asStr(viewObj?.['reason']) === 'canceled';
}

function isFailedStartForSupersede(td: Record<string, Object>, viewObj: Record<string, Object> | null): boolean {
  return Boolean(asStr(td['start_error']).trim()) ||
    asStr(viewObj?.['reason']) === 'failed_start' ||
    viewIsSuperseded(viewObj);
}

function isFinishedReplacement(td: Record<string, Object>, viewObj: Record<string, Object> | null): boolean {
  return !isCancelledForSupersede(td, viewObj) &&
    !isFailedStartForSupersede(td, viewObj) &&
    (Boolean(asStr(td['done_at']).trim()) || asStr(viewObj?.['phase']) === 'done');
}

function isSomedayForSupersede(td: Record<string, Object>, viewObj: Record<string, Object> | null, nowMs: number): boolean {
  if (asStr(viewObj?.['section']) === 'someday') return true;
  const untilMs = parseTimeMs(asStr(td['someday_until']));
  return untilMs > 0 && nowMs < untilMs;
}

function isOpenReplacement(td: Record<string, Object>, viewObj: Record<string, Object> | null, nowMs: number): boolean {
  if (isCancelledForSupersede(td, viewObj) ||
    isFailedStartForSupersede(td, viewObj) ||
    asStr(td['kind']) === 'concern' ||
    isSomedayForSupersede(td, viewObj, nowMs)) {
    return false;
  }
  return !asStr(td['done_at']).trim() && asStr(viewObj?.['phase']) !== 'done';
}

function betterSupersedingTodo(
  a: Record<string, Object>,
  b: Record<string, Object>,
  views: Record<string, Object> | undefined
): boolean {
  const ua = parseTimeMs(asStr(a['updated_at']));
  const ub = parseTimeMs(asStr(b['updated_at']));
  if (ua !== ub) return ua > ub;
  const aid = asStr(a['id']);
  const bid = asStr(b['id']);
  const aDone = isFinishedReplacement(a, views ? asObj(views[aid]) : null);
  const bDone = isFinishedReplacement(b, views ? asObj(views[bid]) : null);
  if (aDone !== bDone) return aDone;
  return aid < bid;
}

function buildTodoUnion(
  todos: readonly Record<string, Object>[],
  keysOf: (td: Record<string, Object>) => string[],
  include: (td: Record<string, Object>) => boolean
): Map<string, string> {
  const parent = new Map<string, string>();
  for (let i = 0; i < todos.length; i++) {
    const id = asStr(todos[i]['id']).trim();
    if (id) parent.set(id, id);
  }
  const find = (id: string): string => {
    let r = id;
    while (parent.has(r) && parent.get(r) !== r) r = parent.get(r) as string;
    parent.set(id, r);
    return r;
  };
  const owner = new Map<string, string>();
  for (let i = 0; i < todos.length; i++) {
    const td = todos[i];
    const id = asStr(td['id']).trim();
    if (!id || !include(td)) continue;
    const keys = keysOf(td);
    for (let k = 0; k < keys.length; k++) {
      const key = keys[k];
      const existing = owner.get(key);
      if (existing) {
        const ra = find(id);
        const rb = find(existing);
        parent.set(ra, rb);
      } else {
        owner.set(key, id);
      }
    }
  }
  const roots = new Map<string, string>();
  for (let i = 0; i < todos.length; i++) {
    const id = asStr(todos[i]['id']).trim();
    if (id) roots.set(id, find(id));
  }
  return roots;
}

/**
 * Two-pass superseded failed-start matcher (`#25898`, omitting `plan_id` across open/active replacements):
 * 1. Open or finished non-failed replacement matching on `todoWorkIdentityKeys` (`pr:`, `issue:`, `title:`).
 * 2. Closed non-failed replacement matching on `todoRelatedKeys` (including `plan_id`) when the failed start is closed.
 */
export function findSupersededFailedStartTargets(
  todos: readonly Object[],
  views?: Record<string, Object>,
  nowMs: number = Date.now()
): Map<string, SupersededTarget> {
  const list: Record<string, Object>[] = [];
  for (let i = 0; i < todos.length; i++) {
    const obj = asObj(todos[i]);
    if (obj && asStr(obj['id']).trim()) list.push(obj);
  }
  const viewOf = (td: Record<string, Object>): Record<string, Object> | null => {
    const id = asStr(td['id']).trim();
    return views && id ? asObj(views[id]) : null;
  };

  const workRoots = buildTodoUnion(list, todoWorkIdentityKeys, (td) => {
    const viewObj = viewOf(td);
    return !isCancelledForSupersede(td, viewObj) &&
      !(!asStr(td['done_at']).trim() && asStr(td['kind']) === 'concern') &&
      (isFailedStartForSupersede(td, viewObj) || !isSomedayForSupersede(td, viewObj, nowMs));
  });

  const bestByRoot = (
    roots: Map<string, string>,
    qualifies: (td: Record<string, Object>) => boolean
  ): Map<string, Record<string, Object>> => {
    const best = new Map<string, Record<string, Object>>();
    for (let i = 0; i < list.length; i++) {
      const td = list[i];
      if (!qualifies(td)) continue;
      const id = asStr(td['id']).trim();
      const root = roots.get(id) || id;
      const prev = best.get(root);
      if (!prev || betterSupersedingTodo(td, prev, views)) {
        best.set(root, td);
      }
    }
    return best;
  };

  const workCover = bestByRoot(workRoots, (td) => {
    const v = viewOf(td);
    return isOpenReplacement(td, v, nowMs) || isFinishedReplacement(td, v);
  });

  const closedRoots = buildTodoUnion(list, todoRelatedKeys, (td) => {
    const v = viewOf(td);
    return !isCancelledForSupersede(td, v) &&
      (Boolean(asStr(td['done_at']).trim()) || isFinishedReplacement(td, v));
  });

  const closedCover = bestByRoot(closedRoots, (td) => isFinishedReplacement(td, viewOf(td)));

  const out = new Map<string, SupersededTarget>();
  for (let i = 0; i < list.length; i++) {
    const td = list[i];
    const id = asStr(td['id']).trim();
    const v = viewOf(td);
    if (!isFailedStartForSupersede(td, v) || isCancelledForSupersede(td, v)) continue;
    const wc = workCover.get(workRoots.get(id) || id);
    if (wc && asStr(wc['id']).trim() !== id) {
      out.set(id, { id: asStr(wc['id']).trim(), title: asStr(wc['title']).trim() });
      continue;
    }
    if (asStr(td['done_at']).trim()) {
      const cc = closedCover.get(closedRoots.get(id) || id);
      if (cc && asStr(cc['id']).trim() !== id) {
        out.set(id, { id: asStr(cc['id']).trim(), title: asStr(cc['title']).trim() });
      }
    }
  }
  return out;
}

export function findSupersededFailedStarts(
  todos: readonly Object[],
  views?: Record<string, Object>,
  nowMs: number = Date.now()
): Set<string> {
  const targets = findSupersededFailedStartTargets(todos, views, nowMs);
  const out = new Set<string>(targets.keys());
  for (let i = 0; i < todos.length; i++) {
    const td = asObj(todos[i]);
    if (!td) continue;
    const id = asStr(td['id']).trim();
    if (!id) continue;
    const v = views ? asObj(views[id]) : null;
    if (!isCancelledForSupersede(td, v) && viewIsSuperseded(v)) {
      out.add(id);
    }
  }
  return out;
}

/**
 * Calm status summary and optional navigable covering target for a superseded failed start (`#25898`).
 * Never leaks raw todo IDs in its text when title lookup falls short.
 */
export function resolveSupersededSummary(input: {
  readonly view?: Object | null;
  readonly superseded?: boolean;
  readonly target?: SupersededTarget | null;
  readonly titleOf?: (id: string) => string | undefined;
  readonly copy?: SupersededCopyStrings;
}): SupersededInfo | undefined {
  const viewObj = asObj(input.view);
  const rawLine = asObj(viewObj?.['line']);
  const line = asStr(rawLine?.['key']) === 'superseded' ? rawLine : null;
  const isViewSuperseded = viewIsSuperseded(viewObj);
  if (!line && !isViewSuperseded && !input.superseded && !input.target) {
    return undefined;
  }
  const lineArgs = asObj(line?.['args']);
  const rawLineId = asStr(lineArgs?.['todo_id']).trim();
  const rawTargetId = (input.target?.id || '').trim();
  const todoId = rawLineId || rawTargetId || undefined;
  const rawLineTitle = asStr(lineArgs?.['todo_title']).trim();
  const lookupTitle = todoId && input.titleOf ? (input.titleOf(todoId) || '').trim() : '';
  const targetTitle = (input.target?.title || '').trim();
  const todoTitle = rawLineTitle || lookupTitle || targetTitle || undefined;
  const copy = input.copy || DEFAULT_SUPERSEDED_COPY;
  const text = todoTitle
    ? copy.coveredByTitle.replace('{title}', todoTitle)
    : copy.coveredByOther;
  return { todoId, todoTitle, text };
}

export function parseTodoUrlId(rawUrl: string): string {
  const clean = (rawUrl || '').trim();
  if (!clean) return '';
  const m = /^persona:\/\/task\/([^/?#]+)/i.exec(canonicalPersonaLink(clean));
  if (!m) return '';
  try {
    return decodeURIComponent(m[1]).trim();
  } catch (_) {
    return m[1].trim();
  }
}

export interface PlanSettledCoveredTask {
  readonly taskTitle: string;
  readonly todoId?: string;
  readonly todoTitle?: string;
  readonly todoUrl?: string;
  readonly skipped: boolean;
  readonly text: string;
}

export interface PlanSettledSummary {
  readonly dispatchedCount: number;
  readonly failedTasks: readonly Object[];
  readonly coveredTasks: readonly PlanSettledCoveredTask[];
  readonly headerText: string;
}

export interface PlanSettledCopyStrings {
  readonly startedTasksFormat: string; // "Started {count} tasks" / "Started 1 task" or plain fallback
  readonly coveredCountFormat: string; // "{count} covered"
  readonly coveredByTitle: string;     // "Covered by “{title}”"
  readonly coveredByOther: string;     // "Covered by another task"
  readonly skippedText: string;        // "Skipped"
}

export const DEFAULT_PLAN_SETTLED_COPY: PlanSettledCopyStrings = {
  startedTasksFormat: 'Started {count} tasks',
  coveredCountFormat: '{count} covered',
  coveredByTitle: 'Covered by “{title}”',
  coveredByOther: 'Covered by another task',
  skippedText: 'Skipped'
};

/** Classifies a started plan's tasks into dispatched count, uncovered genuine failures, and calm covered/skipped items (`#25898`). */
export function summarizeSettledPlan(input: {
  readonly plan: Object;
  readonly todos: readonly Object[];
  readonly views?: Record<string, Object>;
  readonly nowMs?: number;
  readonly copy?: PlanSettledCopyStrings;
}): PlanSettledSummary {
  const planObj = asObj(input.plan);
  const copy = input.copy || DEFAULT_PLAN_SETTLED_COPY;
  const byId = new Map<string, Record<string, Object>>();
  let needsSupersede = false;
  for (let i = 0; i < input.todos.length; i++) {
    const td = asObj(input.todos[i]);
    if (!td) continue;
    const tid = asStr(td['id']).trim();
    if (tid) byId.set(tid, td);
    if (asStr(td['start_error']).trim()) needsSupersede = true;
  }
  if (!needsSupersede && input.views) {
    const viewVals = Object.values(input.views);
    for (let i = 0; i < viewVals.length; i++) {
      if (viewIsSuperseded(asObj(viewVals[i]))) {
        needsSupersede = true;
        break;
      }
    }
  }
  const targets = needsSupersede
    ? findSupersededFailedStartTargets(input.todos, input.views, input.nowMs)
    : new Map<string, SupersededTarget>();

  const rawTasks = asArr(planObj?.['tasks']);
  let dispatchedCount = 0;
  const failedTasks: Object[] = [];
  const coveredTasks: PlanSettledCoveredTask[] = [];
  const supersededCopy: SupersededCopyStrings = {
    coveredByTitle: copy.coveredByTitle,
    coveredByOther: copy.coveredByOther
  };

  for (let i = 0; i < rawTasks.length; i++) {
    const task = asObj(rawTasks[i]);
    if (!task) continue;
    const taskTitle = asStr(task['title']).trim();
    const skipped = asBool(task['skipped']);
    const coveredBy = asObj(task['covered_by']);
    if (skipped || coveredBy) {
      const rawTodoId = asStr(coveredBy?.['todo_id']).trim();
      const rawUrl = asStr(coveredBy?.['todo_url']).trim();
      const parsedId = rawTodoId || parseTodoUrlId(rawUrl);
      const rawTitle = asStr(coveredBy?.['todo_title']).trim();
      const lookupTitle = parsedId ? asStr(byId.get(parsedId)?.['title']).trim() : '';
      const todoTitle = rawTitle || lookupTitle || undefined;
      let text = copy.skippedText;
      if (todoTitle) {
        text = copy.coveredByTitle.replace('{title}', todoTitle);
      } else if (parsedId || rawUrl) {
        text = copy.coveredByOther;
      }
      coveredTasks.push({
        taskTitle,
        todoId: parsedId || undefined,
        todoTitle,
        todoUrl: rawUrl || undefined,
        skipped,
        text
      });
      continue;
    }

    dispatchedCount++;
    const tid = asStr(task['todo_id']).trim();
    const errorText = asStr(task['error']).trim();
    const todo = tid ? byId.get(tid) : undefined;
    const todoView = (tid && input.views) ? asObj(input.views[tid]) : null;
    const hasStartFailure = Boolean(errorText || (todo && asStr(todo['start_error']).trim()) || viewIsSuperseded(todoView));
    if (tid && hasStartFailure) {
      const info = resolveSupersededSummary({
        view: todoView,
        superseded: targets.has(tid),
        target: targets.get(tid) || null,
        titleOf: (id: string) => {
          const t = byId.get(id);
          return t ? asStr(t['title']) : undefined;
        },
        copy: supersededCopy
      });
      if (info) {
        coveredTasks.push({
          taskTitle,
          todoId: info.todoId,
          todoTitle: info.todoTitle,
          skipped: false,
          text: info.text
        });
        continue;
      }
    }

    if (errorText) {
      failedTasks.push(task);
    }
  }

  let headerText: string;
  if (dispatchedCount > 0) {
    headerText = copy.startedTasksFormat.replace('{count}', String(dispatchedCount));
  } else if (coveredTasks.length === 1) {
    headerText = coveredTasks[0].text;
  } else if (coveredTasks.length > 1) {
    headerText = copy.coveredCountFormat.replace('{count}', String(coveredTasks.length));
  } else {
    headerText = copy.startedTasksFormat.replace('{count}', String(dispatchedCount));
  }

  return {
    dispatchedCount,
    failedTasks,
    coveredTasks,
    headerText
  };
}

export type StartFailureCause = 'connectionLost' | 'offline' | 'timedOut' | 'notAllowed' | 'needsUpdate';

export interface StartFailureLineStrings {
  readonly connectionLost: string;
  readonly offline: string;
  readonly timedOut: string;
  readonly notAllowed: string;
  readonly needsUpdate: string;
  readonly didnTStart: string;
  readonly didnTStartReason: string; // "Didn't start: {reason}"
  readonly didnTStartDetails: string;
}

export const DEFAULT_START_FAILURE_STRINGS: StartFailureLineStrings = {
  connectionLost: 'The connection to this computer dropped',
  offline: 'This computer is offline',
  timedOut: 'It took too long to start',
  notAllowed: "This computer didn't allow it",
  needsUpdate: 'Persona on this computer needs an update',
  didnTStart: "Didn't start.",
  didnTStartReason: "Didn't start: {reason}",
  didnTStartDetails: "Didn't start. Open it for details."
};

export function classifyStartFailureCause(raw: string): StartFailureCause | undefined {
  const t = (raw || '').toLowerCase();
  const tokens = t.split(/[^a-z]+/).filter((w: string) => w.length > 0);
  const hasAny = (terms: readonly string[]): boolean => terms.some((term: string) => t.includes(term));
  if (hasAny(['connection closed', 'connection reset', 'connection lost', 'broken pipe', 'node exited', '连接断了', '接続が切れ']) || tokens.includes('eof')) {
    return 'connectionLost';
  }
  if (hasAny(['deadline exceeded', 'timed out', 'timeout', '超时', 'タイムアウト'])) {
    return 'timedOut';
  }
  if (hasAny(['permission denied', 'unauthorized', 'unauthorised', 'forbidden', 'access denied', 'publickey', 'authentication failed'])) {
    return 'notAllowed';
  }
  // A bare "incompatible" also names a runtime/channel or launcher/model pair the resolver refuses
  // ("launch refused (channel_unavailable: incompatible)"); that is not an old Persona. Only protocol/version wording
  // is the node's age.
  if (hasAny(['unknown method', 'version mismatch', 'protocol version', 'protocol incompatible'])) {
    return 'needsUpdate';
  }
  if (hasAny(['offline', 'not connected', 'no route', 'unreachable', 'connection refused', 'no such host', 'could not resolve', 'its computer is unavailable', '离线', '不在线', 'オフライン'])) {
    return 'offline';
  }
  return undefined;
}

export function readsAsHumanSentence(text: string): boolean {
  if (!text) return false;
  if (/[\u3040-\u30FF\u4E00-\u9FFF]/.test(text)) return true;
  const first = text[0];
  const last = text[text.length - 1];
  return first >= 'A' && first <= 'Z' && text.includes(' ') && '.!?'.includes(last);
}

const CONTINUATION_WRAPPER_RE = /^continues:\s+cannot\s+(?:stop agent [^/\s]+\/\S+ on to-do \S+|confirm agent [^/\s]+\/\S+ stopped):(?=\s|$)/;

/** Plain-language cause of a start failure without exposing raw RPC errors or internal IDs (`#25931`, `StartFailureWords`). */
export function startFailurePlainReason(
  raw: string,
  strings: StartFailureLineStrings = DEFAULT_START_FAILURE_STRINGS
): string {
  let text = (raw || '').trim();
  if (text.startsWith('continues:')) {
    const m = CONTINUATION_WRAPPER_RE.exec(text);
    if (!m) return '';
    text = text.slice(m[0].length).trim();
  }
  if (!text) return '';
  const sentence = readsAsHumanSentence(text);
  const causeText = sentence ? text.replace(/"(?:[^"\\]|\\.)*"/g, '') : text;
  const cause = classifyStartFailureCause(causeText);
  if (cause) return strings[cause];
  return sentence ? text : '';
}

/** Card line for an unstarted failed task/slot: keeps raw errors like `Unavailable` in Details (`#25931`). */
export function startFailureCardLine(
  raw: string,
  canOpenDetails: boolean,
  strings: StartFailureLineStrings = DEFAULT_START_FAILURE_STRINGS
): string {
  const reason = startFailurePlainReason(raw, strings);
  if (reason) return strings.didnTStartReason.replace('{reason}', reason);
  return canOpenDetails ? strings.didnTStartDetails : strings.didnTStart;
}

export function startFailureRowLine(
  raw: string,
  strings: StartFailureLineStrings = DEFAULT_START_FAILURE_STRINGS
): string {
  return startFailurePlainReason(raw, strings) || strings.didnTStartDetails;
}

export interface UnstartedHandoffMeta {
  readonly kind: 'covered' | 'failed' | 'closed_early' | 'gone' | 'placement_wait' | 'starting';
  readonly text: string;
}

/**
 * Resolves the status line for an unstarted plan task / handoff card (`#25898`, `#25931`):
 * covered/skipped/superseded settles calmly before failure or starting states, and raw failure codes never appear on cards.
 */
export function resolvePlanUnstartedMeta(input: {
  readonly task?: Object | null;
  readonly todo?: Object | null;
  readonly view?: Object | null;
  readonly supersededTarget?: SupersededTarget | null;
  readonly titleOf?: (id: string) => string | undefined;
  readonly hasLoadedTodos: boolean;
  readonly skippedText?: string;
  readonly supersededCopy?: SupersededCopyStrings;
  readonly failureStrings?: StartFailureLineStrings;
}): UnstartedHandoffMeta {
  const taskObj = asObj(input.task);
  const todoObj = asObj(input.todo);
  const supCopy = input.supersededCopy || DEFAULT_SUPERSEDED_COPY;
  const failStrings = input.failureStrings || DEFAULT_START_FAILURE_STRINGS;

  const supInfo = resolveSupersededSummary({
    view: input.view,
    superseded: Boolean(input.supersededTarget),
    target: input.supersededTarget || null,
    titleOf: input.titleOf,
    copy: supCopy
  });
  if (supInfo) {
    return { kind: 'covered', text: supInfo.text };
  }

  const skipped = asBool(taskObj?.['skipped']);
  const coveredBy = asObj(taskObj?.['covered_by']);
  if (skipped || coveredBy) {
    const covId = asStr(coveredBy?.['todo_id']).trim() || parseTodoUrlId(asStr(coveredBy?.['todo_url']));
    const covTitle = asStr(coveredBy?.['todo_title']).trim() || (covId && input.titleOf ? (input.titleOf(covId) || '').trim() : '');
    if (covTitle) return { kind: 'covered', text: supCopy.coveredByTitle.replace('{title}', covTitle) };
    if (covId || asStr(coveredBy?.['todo_url']).trim()) return { kind: 'covered', text: supCopy.coveredByOther };
    if (skipped) return { kind: 'covered', text: input.skippedText || 'Skipped' };
    return { kind: 'covered', text: supCopy.coveredByOther };
  }

  const todoId = asStr(taskObj?.['todo_id']).trim() || asStr(todoObj?.['id']).trim();
  const canOpen = Boolean(todoId);
  const rawFailure = asStr(todoObj?.['start_error']).trim() || asStr(taskObj?.['error']).trim();
  if (rawFailure) {
    return { kind: 'failed', text: startFailureCardLine(rawFailure, canOpen, failStrings) };
  }

  if (todoObj && asStr(todoObj['done_at']).trim()) {
    return { kind: 'closed_early', text: '' };
  }
  if (!todoObj && todoId && input.hasLoadedTodos) {
    return { kind: 'gone', text: '' };
  }
  const placementWait = asStr(taskObj?.['placement_wait']).trim();
  if (placementWait) {
    return { kind: 'placement_wait', text: placementWait };
  }
  return { kind: 'starting', text: '' };
}

// ----------------------------------------------------------------------------
// 3. Visual Evidence, Comment/Image Envelopes, & Readability (#24067, #24032, #22425)
// ----------------------------------------------------------------------------

export interface VisualEvidenceScreenshot {
  readonly index: number;
  readonly id: string;
  readonly imageUrl: string;
  readonly previewUrl: string;
  readonly label: string;
  readonly caption: string;
  readonly hasFetchableImage: boolean;
}

export function safeVisualPreviewUrl(raw: string): string {
  const clean = (raw || '').trim();
  if (!clean) return '';
  if (/[\x00-\x1F\x7F]/.test(clean)) return '';
  const lower = clean.toLowerCase();
  if (!lower.startsWith('https://') && !lower.startsWith('http://')) return '';
  if (/%0[ad]/i.test(clean)) return '';
  return clean;
}

/**
 * Extracts up to 4 sanitized visual evidence screenshots from `ask.visual_evidence.screenshots` (`#24067`),
 * validating the authenticated Hub todo image path `/api/v1/todos/{id}/images/decision-...` and safe preview URLs.
 */
export function extractVisualEvidenceScreenshots(
  ask: Object | null | undefined,
  todoId: string,
  defaultLabelFormat: string = 'Image {n}'
): VisualEvidenceScreenshot[] {
  const askObj = asObj(ask);
  const ve = asObj(askObj?.['visual_evidence']);
  const rawShots = asArr(ve?.['screenshots']).slice(0, 4);
  if (rawShots.length === 0) return [];
  const cleanId = (todoId || '').trim();
  const prefix = cleanId ? `/api/v1/todos/${encodeURIComponent(cleanId)}/images/decision-` : '';
  const out: VisualEvidenceScreenshot[] = [];

  for (let i = 0; i < rawShots.length; i++) {
    const ss = asObj(rawShots[i]);
    if (!ss) continue;
    const rawImageUrl = asStr(ss['image_url']).trim();
    const validApiPath = Boolean(prefix) &&
      rawImageUrl.startsWith(prefix) &&
      /^[-0-9T:.Z]+$/.test(rawImageUrl.slice(prefix.length));
    const previewUrl = safeVisualPreviewUrl(asStr(ss['preview_url']));
    const label = asStr(ss['label']).trim() || defaultLabelFormat.replace('{n}', String(i + 1));
    const caption = asStr(ss['caption']).trim();
    out.push({
      index: i,
      id: 'decision-visual-' + String(i),
      imageUrl: validApiPath ? rawImageUrl : '',
      previewUrl,
      label,
      caption,
      hasFetchableImage: validApiPath || previewUrl.length > 0
    });
  }
  return out;
}

const IMAGE_EXTENSIONS: readonly string[] = [
  '.png', '.jpg', '.jpeg', '.gif', '.webp', '.bmp', '.heic', '.heif', '.avif', '.svg', '.tif', '.tiff'
];

export function isMachinePathRef(path: string): boolean {
  const clean = (path || '').trim();
  if (!clean) return false;
  if (clean.startsWith('~/')) return clean.length > 2;
  if (clean.startsWith('/')) {
    const parts = clean.split('/').filter((seg: string) => seg.length > 0);
    return parts.length >= 2;
  }
  return /^[A-Za-z]:[\\/]/.test(clean);
}

export function isImageFilePath(path: string): boolean {
  const clean = (path || '').trim().toLowerCase();
  const baseCut = clean.split(/[?#]/)[0];
  return IMAGE_EXTENSIONS.some((ext: string) => baseCut.endsWith(ext));
}

export function isMachineImageRef(path: string): boolean {
  return isMachinePathRef(path) && isImageFilePath(path);
}

export function fileBaseName(path: string): string {
  const clean = (path || '').trim().replace(/[\\/]+$/, '');
  if (!clean) return '';
  const idx = Math.max(clean.lastIndexOf('/'), clean.lastIndexOf('\\'));
  return idx >= 0 ? clean.slice(idx + 1) : clean;
}

export interface DecisionPathRef {
  readonly start: number;
  readonly end: number;
  readonly path: string;
}

const DECISION_PATH_RE = /(?:^|[^A-Za-z0-9_/:.\-~])((?:~\/|\/)[A-Za-z0-9_.@+\-\u00C0-\u024F\u3040-\u30FF\u4E00-\u9FFF]+(?:\/[A-Za-z0-9_.@+\-\u00C0-\u024F\u3040-\u30FF\u4E00-\u9FFF]+)+)(?![A-Za-z0-9_/\-])/g;

export function findDecisionPathRefs(text: string, limit: number = 40): DecisionPathRef[] {
  if (!text) return [];
  const out: DecisionPathRef[] = [];
  const re = new RegExp(DECISION_PATH_RE.source, 'g');
  let m: RegExpExecArray | null;
  while ((m = re.exec(text)) !== null) {
    const full = m[0];
    const path = m[1];
    const offsetInFull = full.indexOf(path);
    const start = m.index + (offsetInFull >= 0 ? offsetInFull : 0);
    const trimmedPath = path.replace(/(?<=[^./])\.+$/, '');
    if (trimmedPath && isMachineImageRef(trimmedPath)) {
      out.push({ start, end: start + trimmedPath.length, path: trimmedPath });
      if (out.length >= limit) break;
    }
  }
  return out;
}

function cleanCommentQuotePrefix(text: string): string {
  if (!text) return '';
  return text.replace(/^(?:>[ \t]*)?Comment \d+[ \t]+>[ \t]*Selected text:[ \t]*(?:>[ \t]*){0,2}/gm, '');
}

export interface ParsedDecisionProse {
  readonly text: string;
  readonly imagePaths: readonly string[];
  readonly detachedPaths: readonly string[];
}

/**
 * Strips serialized `[Image attached: ...]` and `Comment N > Selected text:` envelopes from decision text,
 * shortens inline machine image paths to basenames, and returns unique image paths (`#22425` `DecisionContent`).
 */
export function parseDecisionProse(text: string, sourceText?: string): ParsedDecisionProse {
  const pictures = new Set<string>();
  const stripEnvelopes = (raw: string): string => {
    return (raw || '').replace(/\[Image attached:\s*([^\]\r\n]+)\]/g, (all: string, rawPath: string) => {
      const p = (rawPath || '').trim();
      if (!isMachineImageRef(p)) return all;
      pictures.add(p);
      return '';
    });
  };

  let prose = text || '';
  if (sourceText && prose.includes(sourceText)) {
    const cleanedSource = cleanCommentQuotePrefix(stripEnvelopes(sourceText)).trim();
    prose = prose.split(sourceText).join(cleanedSource);
  }
  prose = cleanCommentQuotePrefix(stripEnvelopes(prose));

  const refs = findDecisionPathRefs(prose);
  const inlinePaths = new Set<string>();
  let out = '';
  let cursor = 0;
  for (let i = 0; i < refs.length; i++) {
    const ref = refs[i];
    if (ref.start < cursor) continue;
    pictures.add(ref.path);
    inlinePaths.add(ref.path);
    out += prose.slice(cursor, ref.start) + fileBaseName(ref.path);
    cursor = ref.end;
  }
  out += prose.slice(cursor);

  const imagePaths = Array.from(pictures);
  const detachedPaths = imagePaths.filter((p: string) => !inlinePaths.has(p));
  return {
    text: out.replace(/\n{3,}/g, '\n\n').trim(),
    imagePaths,
    detachedPaths
  };
}

/**
 * Direct tray decision prose remains readable without 2–4 line clamping unless >2000 chars (`#22425` / `#24032`).
 */
export function shouldClampDecisionText(text: string, dock: boolean = false): boolean {
  if (!text) return false;
  return dock ? text.length > 0 : text.length > 2000;
}
