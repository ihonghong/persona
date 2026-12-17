/**
 * Pure TypeScript Scheduled Run Outcomes & Task Execution Preview (`#30116`, `#31559`, `#31885`, `#33650`).
 * Zero ArkUI imports so host `node --test` and ArkTS share the exact contract.
 */

export type ScheduledRunPhase =
  | 'accepted'
  | 'running'
  | 'unconfirmed'
  | 'succeeded'
  | 'failed'
  | 'skipped'
  | 'legacy_ran'
  | 'unknown';

export type ScheduledRunTone = 'positive' | 'progress' | 'warning' | 'danger' | 'neutral';

export interface DecodeScheduledRunPhaseOptions {
  readonly deliveryUnknown?: boolean;
  readonly quiet?: boolean;
  readonly ownerSkipped?: boolean;
  readonly conditionSkipped?: boolean;
  readonly ended?: boolean;
}

export interface ScheduledRunRecord {
  readonly id: string;
  readonly taskId: string;
  readonly title: string;
  readonly phase: ScheduledRunPhase;
  readonly rawPhase: string;
  readonly status: string;
  readonly deliveryUnknown: boolean;
  readonly at: string;
  readonly summary: string;
  readonly machineId: string;
  readonly sessionId: string;
  readonly originMachineId: string;
  readonly originSessionId: string;
  readonly quiet: boolean;
  readonly ownerSkipped: boolean;
  readonly conditionSkipped: boolean;
  readonly ended: boolean;
  readonly raw: Record<string, Object>;
}

export interface ScheduledRunChatTarget {
  readonly kind: 'execution' | 'source';
  readonly machineId: string;
  readonly sessionId: string;
  readonly labelKey: string;
}

export interface ScheduledTaskLastOutcome {
  readonly phase: ScheduledRunPhase;
  readonly tone: ScheduledRunTone;
  readonly labelKey: string;
  readonly at: string;
  readonly unresolved: boolean;
  readonly confirmedSuccess: boolean;
}

export interface ScheduleExecutionDisplay {
  readonly continuing: boolean;
  readonly modeLabel: string;
  readonly sourceTitle: string;
  readonly hasConfirmedExecution: boolean;
  readonly summaryLine: string;
}

function asRecord(value: Object | undefined | null): Record<string, Object> | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function readText(raw: Record<string, Object>, key: string): string {
  const val = raw[key];
  return typeof val === 'string' ? val.trim() : '';
}

function readBool(raw: Record<string, Object>, key: string): boolean {
  return raw[key] === true;
}

const KNOWN_EXPLICIT_PHASES: readonly ScheduledRunPhase[] = [
  'accepted',
  'running',
  'unconfirmed',
  'succeeded',
  'failed',
  'skipped'
];

export function decodeScheduledRunPhase(
  rawPhase?: string,
  rawStatus?: string,
  opts?: DecodeScheduledRunPhaseOptions
): ScheduledRunPhase {
  if (opts?.deliveryUnknown === true) {
    return 'unconfirmed';
  }
  const cleanPhase = (rawPhase || '').trim().toLowerCase();
  if (cleanPhase) {
    if ((KNOWN_EXPLICIT_PHASES as readonly string[]).includes(cleanPhase)) {
      return cleanPhase as ScheduledRunPhase;
    }
    return 'unknown';
  }
  if (opts?.ownerSkipped || opts?.conditionSkipped || opts?.ended) {
    return 'skipped';
  }
  const cleanStatus = (rawStatus || '').trim().toLowerCase();
  if (cleanStatus === 'skipped') return 'skipped';
  if (cleanStatus === 'failed' || cleanStatus === 'error') return 'failed';
  if (cleanStatus === 'ok') {
    return opts?.quiet === true ? 'succeeded' : 'legacy_ran';
  }
  if (cleanStatus === 'running') return 'running';
  if (cleanStatus === 'accepted') return 'accepted';
  return 'unknown';
}

export function isConfirmedScheduledSuccess(phase: ScheduledRunPhase): boolean {
  return phase === 'succeeded';
}

export function isUnresolvedScheduledPhase(phase: ScheduledRunPhase): boolean {
  return phase === 'accepted' || phase === 'running' || phase === 'unconfirmed' || phase === 'unknown';
}

export function scheduledRunPhaseTone(phase: ScheduledRunPhase): ScheduledRunTone {
  switch (phase) {
    case 'succeeded':
      return 'positive';
    case 'accepted':
    case 'running':
      return 'progress';
    case 'unconfirmed':
    case 'unknown':
      return 'warning';
    case 'failed':
      return 'danger';
    case 'skipped':
    case 'legacy_ran':
    default:
      return 'neutral';
  }
}

export function scheduledRunPhaseLabelKey(phase: ScheduledRunPhase): string {
  switch (phase) {
    case 'accepted':
      return 'scheduled_run_phase_accepted';
    case 'running':
      return 'scheduled_run_phase_running';
    case 'unconfirmed':
      return 'scheduled_run_phase_unconfirmed';
    case 'succeeded':
      return 'scheduled_run_phase_succeeded';
    case 'failed':
      return 'scheduled_run_phase_failed';
    case 'skipped':
      return 'scheduled_run_phase_skipped';
    case 'legacy_ran':
      return 'scheduled_run_phase_legacy_ran';
    default:
      return 'scheduled_run_phase_unknown';
  }
}

export function selectRawScheduleRunRows(raw: Record<string, Object> | undefined | null): Object[] {
  if (!raw) return [];
  const runStates = Array.isArray(raw['run_states']) ? (raw['run_states'] as Object[]) : null;
  const legacyRuns = Array.isArray(raw['runs']) ? (raw['runs'] as Object[]) : null;
  if (runStates && (runStates.length > 0 || !legacyRuns || legacyRuns.length === 0)) {
    return runStates;
  }
  return legacyRuns || [];
}

export function parseScheduledRunRecord(rec: Record<string, Object>): ScheduledRunRecord | null {
  const id = readText(rec, 'id') || readText(rec, 'run_id');
  if (!id) return null;
  const taskId = readText(rec, 'ref_id') || readText(rec, 'task_id');
  const title = readText(rec, 'title') || readText(rec, 'task_title');
  const rawPhase = readText(rec, 'phase');
  const status = readText(rec, 'status') || readText(rec, 'run_status');
  const deliveryUnknown = readBool(rec, 'delivery_unknown');
  const quiet = readBool(rec, 'quiet');
  const ownerSkipped = readBool(rec, 'owner_skipped');
  const conditionSkipped = readBool(rec, 'condition_skipped');
  const ended = readBool(rec, 'ended');
  const phase = decodeScheduledRunPhase(rawPhase, status, {
    deliveryUnknown,
    quiet,
    ownerSkipped,
    conditionSkipped,
    ended
  });
  const at =
    readText(rec, 'last_phase_at') ||
    readText(rec, 'ended_at') ||
    readText(rec, 'at') ||
    readText(rec, 'due') ||
    readText(rec, 'started_at');
  const summary = readText(rec, 'error') || readText(rec, 'summary') || readText(rec, 'body');
  return {
    id,
    taskId,
    title,
    phase,
    rawPhase,
    status,
    deliveryUnknown,
    at,
    summary,
    machineId: readText(rec, 'machine_id'),
    sessionId: readText(rec, 'session_id'),
    originMachineId: readText(rec, 'origin_machine_id'),
    originSessionId: readText(rec, 'origin_session_id'),
    quiet,
    ownerSkipped,
    conditionSkipped,
    ended,
    raw: rec
  };
}

export function extractScheduledRunRecords(raw: Record<string, Object> | undefined | null): ScheduledRunRecord[] {
  const rows = selectRawScheduleRunRows(raw);
  const out: ScheduledRunRecord[] = [];
  for (let i = 0; i < rows.length; i += 1) {
    const rec = asRecord(rows[i]);
    if (!rec) continue;
    const parsed = parseScheduledRunRecord(rec);
    if (parsed) out.push(parsed);
  }
  return out;
}

export function resolveScheduledRunChatTarget(input: {
  readonly machineId?: string;
  readonly sessionId?: string;
  readonly originMachineId?: string;
  readonly originSessionId?: string;
}): ScheduledRunChatTarget | null {
  const machineId = (input.machineId || '').trim();
  const sessionId = (input.sessionId || '').trim();
  if (machineId && sessionId) {
    return {
      kind: 'execution',
      machineId,
      sessionId,
      labelKey: 'scheduled_run_open_chat'
    };
  }
  if (!sessionId) {
    const originMachineId = (input.originMachineId || '').trim();
    const originSessionId = (input.originSessionId || '').trim();
    if (originMachineId && originSessionId) {
      return {
        kind: 'source',
        machineId: originMachineId,
        sessionId: originSessionId,
        labelKey: 'scheduled_run_open_source_chat'
      };
    }
  }
  return null;
}

export function resolveTaskLastOutcome(rawTask: Record<string, Object> | undefined | null): ScheduledTaskLastOutcome | null {
  if (!rawTask) return null;
  const rawPhase = readText(rawTask, 'last_phase');
  const rawStatus = readText(rawTask, 'last_status');
  const deliveryUnknown = readBool(rawTask, 'last_delivery_unknown') || readBool(rawTask, 'delivery_unknown');
  if (!rawPhase && !rawStatus && !deliveryUnknown) {
    return null;
  }
  const quiet = readBool(rawTask, 'last_quiet') || readBool(rawTask, 'quiet');
  const phase = decodeScheduledRunPhase(rawPhase, rawStatus, {
    deliveryUnknown,
    quiet
  });
  const at = readText(rawTask, 'last_phase_at') || readText(rawTask, 'last_run_at') || readText(rawTask, 'last_run');
  return {
    phase,
    tone: scheduledRunPhaseTone(phase),
    labelKey: scheduledRunPhaseLabelKey(phase),
    at,
    unresolved: isUnresolvedScheduledPhase(phase),
    confirmedSuccess: isConfirmedScheduledSuccess(phase)
  };
}

export function resolveScheduleExecutionSummary(
  rawTask: Record<string, Object> | undefined | null,
  translate: (key: string) => string
): ScheduleExecutionDisplay {
  if (!rawTask) {
    return {
      continuing: false,
      modeLabel: '',
      sourceTitle: '',
      hasConfirmedExecution: false,
      summaryLine: ''
    };
  }
  const exec = asRecord(rawTask['execution']);
  const execMode = exec ? readText(exec, 'mode').toLowerCase() : '';
  const continuing =
    execMode === 'continue' ||
    readBool(rawTask, 'continue_session') ||
    !!readText(rawTask, 'session_id') ||
    !!readText(rawTask, 'origin_session_id');
  if (!continuing) {
    return {
      continuing: false,
      modeLabel: '',
      sourceTitle: '',
      hasConfirmedExecution: false,
      summaryLine: ''
    };
  }
  const modeLabel = translate('schedule_execution_continue_chat');
  if (!exec) {
    return {
      continuing: true,
      modeLabel,
      sourceTitle: '',
      hasConfirmedExecution: false,
      summaryLine: modeLabel
    };
  }
  const sourceTitle = readText(exec, 'source_title');
  const computer = readText(exec, 'machine_name') || readText(exec, 'computer') || readText(exec, 'machine');
  const launcher = readText(exec, 'launcher') || readText(exec, 'agent');
  const model = readText(exec, 'model');
  const effort = readText(exec, 'effort');
  const parts: string[] = [modeLabel];
  if (sourceTitle) parts.push(sourceTitle);
  const details: string[] = [];
  if (computer) details.push(computer);
  if (launcher) details.push(launcher);
  if (model) details.push(model);
  if (effort) details.push(effort);
  if (details.length > 0) {
    parts.push(details.join(' · '));
  }
  return {
    continuing: true,
    modeLabel,
    sourceTitle,
    hasConfirmedExecution: details.length > 0 || exec['source_title'] !== undefined,
    summaryLine: parts.join(' · ')
  };
}
