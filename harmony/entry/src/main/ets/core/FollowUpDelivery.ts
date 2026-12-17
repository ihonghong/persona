/**
 * Pure TypeScript follow-up delivery rules for Queue vs Steer across Assistant and coding Agents (#32511).
 * Mirrors `web/src/views/chat/follow-up-delivery.ts`, `android/core/domain/FollowUpDelivery.kt`,
 * and `server/internal/proto/session.go` (`BlocksSteer`).
 * Zero ArkUI dependencies so Node test runners can import directly.
 */

export type FollowUpDeliveryMode = 'send' | 'immediate' | 'queue';
export type FollowUpOverride = 'immediate' | 'queue';

export interface FollowUpTurnOptions {
  readonly launcher?: string;
  readonly model?: string;
  readonly effort?: string;
  readonly permissionMode?: string;
}

export interface FollowUpDeliveryOptions {
  readonly assistant: boolean;
  readonly interject: boolean;
  readonly interjectAvailable?: boolean;
  readonly backgroundEnded: boolean;
  readonly heldBackground: boolean;
  readonly cardWaits: boolean;
  readonly controlOrEdit?: boolean;
  readonly next?: FollowUpTurnOptions;
}

export interface FollowUpSendPlan {
  /** Whether the outgoing message should optimistically treat the send as queueing. */
  readonly queueing: boolean;
  /** Explicit `steer` wire field for POST /api/v1/sessions/{mid}/{sid}/messages (`undefined` omits it). */
  readonly steer?: boolean;
}

export interface FollowUpToggleGuard {
  readonly readOnly?: boolean;
  readonly enabled?: boolean;
  readonly blocked?: boolean;
}

function asRecord(value: Object | undefined | null): Record<string, Object> | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function textField(data: Record<string, Object>, key: string): string {
  const value = data[key];
  return typeof value === 'string' ? value.trim() : '';
}

function boolField(data: Record<string, Object>, key: string): boolean {
  return data[key] === true;
}

function numberField(data: Record<string, Object>, key: string): number {
  const value = data[key];
  return typeof value === 'number' && Number.isFinite(value) ? value : 0;
}

function hasObjectField(data: Record<string, Object>, key: string): boolean {
  const value = asRecord(data[key]);
  return value !== undefined && Object.keys(value).length > 0;
}

/** Parses `interject_background` from GET/PUT /api/v1/assistant; returns `null` on older hubs omitting it. */
export function parseInterjectBackground(raw: Record<string, Object> | undefined | null): boolean | null {
  const data = asRecord(raw);
  if (!data || typeof data['interject_background'] !== 'boolean') return null;
  return data['interject_background'] === true;
}

/** Builds a sparse PUT /api/v1/assistant payload updating only `interject_background`. */
export function buildInterjectBackgroundPayload(enabled: boolean): Record<string, Object> {
  const body: Record<string, Object> = {};
  body['interject_background'] = enabled;
  return body;
}

/** Strict confirmation for PUT /api/v1/assistant: requires matching boolean echo and manager owner when given. */
export function confirmInterjectBackgroundResponse(
  result: Record<string, Object> | undefined | null,
  expected: boolean,
  expectedManager: string = '',
): boolean {
  const data = asRecord(result);
  if (!data) return false;
  const parsed = parseInterjectBackground(data);
  if (parsed !== expected) return false;
  const wantedManager = expectedManager.trim();
  const actualManager = textField(data, 'manager');
  if (wantedManager && actualManager && actualManager !== wantedManager) return false;
  return true;
}

/** Resolves effective activity state matching `web/src/lib/format.ts` (`activityOf`) and `AgentState.of`. */
export function followUpActivityOf(sessionData: Record<string, Object> | undefined | null): string {
  const data = asRecord(sessionData);
  if (!data) return 'unknown';
  const state = textField(data, 'state');
  if (state) return state;
  const status = textField(data, 'status');
  if (status === 'blocked') return 'needs_you';
  if (status === 'working') return 'working';
  if (status === 'offline') return 'offline';
  if (status === 'idle' || status === 'done' || status === 'interrupted') return 'idle';
  return 'unknown';
}

/** True when the session currently has user-owned native queued messages ahead of the next send. */
export function hasNativeQueue(sessionData: Record<string, Object> | undefined | null): boolean {
  const data = asRecord(sessionData);
  if (!data) return false;
  const queued = Array.isArray(data['queued']) ? (data['queued'] as Object[]).length : 0;
  const relayed = Math.max(0, Math.floor(numberField(data, 'queued_relayed')));
  return queued > relayed;
}

/** True when a session row reports working only because of background tasks or waiting commands. */
export function isBackgroundOnlySession(sessionData: Record<string, Object> | undefined | null): boolean {
  const data = asRecord(sessionData);
  if (!data) return false;
  const view = asRecord(data['view']);
  const reason = view ? asRecord(view['reason']) : undefined;
  return boolField(data, 'background_working') ||
    boolField(data, 'background_waiting') ||
    (reason !== undefined && textField(reason, 'kind') === 'background');
}

/** True when an undelivered assistant message is blocked by running background tasks. */
export function hasHeldBackgroundWait(sessionData: Record<string, Object> | undefined | null): boolean {
  const data = asRecord(sessionData);
  if (!data || !Array.isArray(data['undelivered'])) return false;
  const rows = data['undelivered'] as Object[];
  for (let i = 0; i < rows.length; i++) {
    const item = asRecord(rows[i]);
    if (!item) continue;
    const state = textField(item, 'state');
    const reason = textField(item, 'reason');
    const computer = textField(item, 'computer');
    const blocker = textField(item, 'blocker');
    if (state === 'waiting' && !reason && !computer && blocker === 'background_tasks') return true;
  }
  return false;
}

/** The writing capabilities and legacy native queues the hub exposes on Agent rows. */
export function agentQueuesFollowUp(sessionData: Record<string, Object> | undefined | null): boolean {
  const data = asRecord(sessionData);
  if (!data) return false;
  if (hasNativeQueue(data)) return true;
  const caps = asRecord(data['capabilities']);
  if (caps && (caps['queue_edit'] === true || caps['queue_send_now'] === true)) return true;
  const spaceKind = textField(data, 'space_kind');
  const agent = textField(data, 'agent').toLowerCase();
  const sourceKind = textField(data, 'source_kind');
  return spaceKind === 'codex_app' || agent === 'agy' || (sourceKind !== 'runtime' && (!agent || agent === 'claude'));
}

function canonicalLauncher(value: string | undefined): string {
  return (value || '').trim().toLowerCase();
}

function changesTurnOptions(data: Record<string, Object>, next: FollowUpTurnOptions | undefined): boolean {
  if (!next) return false;
  const currentLauncher = canonicalLauncher(textField(data, 'launcher') || textField(data, 'agent'));
  const nextLauncher = canonicalLauncher(next.launcher);
  const nextModel = (next.model || '').trim();
  const nextEffort = (next.effort || '').trim();
  const nextPerm = (next.permissionMode || '').trim();
  const currentPerm = textField(data, 'permission_mode');
  return Boolean(
    (nextLauncher && currentLauncher && nextLauncher !== currentLauncher) ||
    (nextModel && nextModel !== textField(data, 'model') && nextModel !== textField(data, 'requested_model')) ||
    (nextEffort && nextEffort !== textField(data, 'effort')) ||
    (nextPerm && currentPerm && nextPerm !== currentPerm)
  );
}

/** Older hubs can flag an idle row as needs_you solely for expired receipts. Those inputs left the queue. */
function onlyExpiredReceipts(data: Record<string, Object>): boolean {
  const status = textField(data, 'status');
  if (status !== 'idle' && status !== 'done') return false;
  const view = asRecord(data['view']);
  const reason = view ? asRecord(view['reason']) : undefined;
  const queued = Array.isArray(data['queued']) ? (data['queued'] as Object[]) : [];
  const undelivered = Array.isArray(data['undelivered']) ? (data['undelivered'] as Object[]) : [];
  if (
    boolField(data, 'starting') ||
    textField(data, 'state') === 'working' ||
    boolField(data, 'background_working') ||
    boolField(data, 'background_waiting') ||
    numberField(data, 'pending_interactions') > 0 ||
    (reason !== undefined && textField(reason, 'kind') === 'cards') ||
    !!textField(data, 'attention_reason') ||
    hasObjectField(data, 'pending_switch') ||
    boolField(data, 'switching') ||
    boolField(data, 'bypass_pending') ||
    boolField(data, 'pending_input') ||
    queued.length > 0 ||
    undelivered.length === 0
  ) {
    return false;
  }
  for (let i = 0; i < undelivered.length; i++) {
    const item = asRecord(undelivered[i]);
    if (!item || textField(item, 'state') !== 'failed' || textField(item, 'reason') !== 'receipt_expired') {
      return false;
    }
  }
  return true;
}

function isCompactionRunning(data: Record<string, Object>): boolean {
  const compaction = asRecord(data['compaction']);
  return compaction !== undefined && textField(compaction, 'state') === 'running';
}

/**
 * Strict safety guard: returns true while a busy session is waiting on user attention,
 * compaction, launcher/permission switch, or held background tasks, where follow-ups MUST
 * stay queued and NEVER send `steer: true`.
 */
export function isFollowUpSafetyGuarded(
  sessionData: Record<string, Object> | undefined | null,
  heldBackground: boolean = false,
  cardWaits: boolean = false,
): boolean {
  const data = asRecord(sessionData);
  if (!data) return false;
  const state = followUpActivityOf(data);
  if (isCompactionRunning(data) || (cardWaits && state !== 'offline')) return true;
  if (textField(data, 'status') === 'blocked') return true;
  if (state === 'needs_you') return !(!heldBackground && onlyExpiredReceipts(data));
  if (state === 'working' && (heldBackground || hasHeldBackgroundWait(data))) return true;
  return numberField(data, 'pending_interactions') > 0 ||
    hasObjectField(data, 'pending_switch') ||
    boolField(data, 'bypass_pending');
}

/** Whether a busy follow-up in this session may steer the active turn via the single `steer` wire field. */
export function canSteerFollowUp(
  sessionData: Record<string, Object> | undefined | null,
  opts: FollowUpDeliveryOptions,
): boolean {
  const data = asRecord(sessionData);
  if (!data) return false;
  if (isFollowUpSafetyGuarded(data, opts.heldBackground, opts.cardWaits)) return false;
  if (followUpActivityOf(data) !== 'working' || opts.backgroundEnded || isBackgroundOnlySession(data)) return false;
  if (hasNativeQueue(data)) return false;
  if (opts.assistant && (boolField(data, 'guest') || textField(data, 'origin') === 'inbox' || changesTurnOptions(data, opts.next))) {
    return false;
  }
  return true;
}

/** Pre-send UI prediction from the visible session row and unified `interject_background` preference. */
export function followUpDeliveryMode(
  sessionData: Record<string, Object> | undefined | null,
  opts: FollowUpDeliveryOptions,
): FollowUpDeliveryMode {
  const data = asRecord(sessionData);
  if (!data) return 'send';
  const state = followUpActivityOf(data);
  if (isCompactionRunning(data) || (opts.cardWaits && state !== 'offline')) return 'queue';
  if (textField(data, 'status') === 'blocked') return 'queue';
  if (state === 'needs_you') return !opts.heldBackground && onlyExpiredReceipts(data) ? 'send' : 'queue';
  if (state !== 'working') return 'send';
  if (opts.heldBackground || hasHeldBackgroundWait(data)) return 'queue';
  if (opts.backgroundEnded || isBackgroundOnlySession(data)) return 'send';
  if (numberField(data, 'pending_interactions') > 0 || hasObjectField(data, 'pending_switch') || boolField(data, 'bypass_pending')) {
    return 'queue';
  }
  if (opts.interject && canSteerFollowUp(data, opts)) return 'immediate';
  if (!opts.assistant) {
    if (agentQueuesFollowUp(data)) return 'queue';
    return textField(data, 'agent').toLowerCase() === 'codex' ? 'immediate' : 'send';
  }
  return 'queue';
}

/**
 * Resolves optimistic queueing state and the single `steer` wire field for `POST .../messages`.
 * Never sets `steer: true` when safety guards or turn constraints disallow steering, and
 * omits `steer` on older hubs that do not expose `interject_background`.
 */
export function followUpSendPlan(
  sessionData: Record<string, Object> | undefined | null,
  opts: FollowUpDeliveryOptions & {
    readonly override?: FollowUpOverride;
    readonly sendNow?: boolean;
    readonly controlOrEdit?: boolean;
  },
): FollowUpSendPlan {
  if (opts.controlOrEdit) return { queueing: false };
  const mode = followUpDeliveryMode(sessionData, opts);
  const steerable = canSteerFollowUp(sessionData, opts);
  const interjectAvailable = opts.interjectAvailable !== false;

  if (!steerable) {
    return { queueing: mode === 'queue' && !opts.sendNow };
  }
  if (opts.override === 'immediate') {
    return { queueing: false, steer: true };
  }
  if (opts.override === 'queue') {
    return { queueing: true, steer: false };
  }
  if (!interjectAvailable) {
    return { queueing: mode === 'queue' && !opts.sendNow };
  }
  if (opts.interject && mode === 'immediate') {
    return { queueing: false, steer: true };
  }
  if (!opts.interject && mode === 'queue') {
    return { queueing: true, steer: false };
  }
  return { queueing: mode === 'queue' && !opts.sendNow };
}

/**
 * Whether the compact Queue / Steer toggle should appear in the HarmonyOS composer.
 * Hidden when idle, safety-guarded, read-only, blocked, on older hubs omitting `interject_background`,
 * or on direct unqueued sessions that do not switch between Queue and Steer.
 */
export function showsFollowUpModeToggle(
  sessionData: Record<string, Object> | undefined | null,
  opts: FollowUpDeliveryOptions,
  guard: FollowUpToggleGuard = {},
): boolean {
  const data = asRecord(sessionData);
  if (!data) return false;
  if (opts.interjectAvailable === false) return false;
  if (guard.readOnly === true || guard.enabled === false || guard.blocked === true) return false;
  return canSteerFollowUp(data, opts) && (opts.assistant || agentQueuesFollowUp(data));
}
