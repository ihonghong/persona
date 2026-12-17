/**
 * Pure domain projection & wire parsing for collaboration role pipeline stage evidence
 * and parallel review outcomes (#33956):
 * - Matching pipeline document & summary snapshots without mixing stale completion marks
 * - Parallel verification seat progress (`passed` / `changes` / `failed` / `running` / `pending`)
 * - Active stop status projection for interrupted / usage-limited / failed stages (#33033)
 * - Latest vs prior receipt matching across rework rounds & rework packet projection
 *
 * Zero ArkUI or platform imports so Node `node --test` suites can import directly.
 */

export const ROLE_PIPELINE_SEAT_STATE_LIST: readonly string[] = [
  'pending',
  'running',
  'passed',
  'changes',
  'failed'
];

export interface RolePipelinePersonalAgent {
  readonly account_id: string;
  readonly session_key: string;
  readonly name: string;
  readonly background: boolean;
}

export interface RolePipelineVerifySeat {
  readonly role: string;
  readonly state: string;
  readonly session_id: string;
  readonly machine_id: string;
  readonly head: string;
  readonly summary: string;
  readonly findings: readonly string[];
  readonly started_at: string;
}

export interface RolePipelineStage {
  readonly id: string;
  readonly kind: string;
  readonly role: string;
  readonly runtime: string;
  readonly model: string;
  readonly launcher: string;
  readonly worktree: boolean;
  readonly readonly: boolean;
  readonly prompt: string;
  readonly parallel_roles: readonly string[];
  readonly verify_seats: readonly RolePipelineVerifySeat[];
  readonly personal_agent?: RolePipelinePersonalAgent;
}

export interface RolePipelineAttempt {
  readonly stage_index: number;
  readonly role: string;
  readonly kind: string;
  readonly round: number;
  readonly head: string;
  readonly artifact_ref: string;
  readonly verdict: string;
  readonly summary: string;
  readonly findings: readonly string[];
  readonly rework_to_stage?: number;
  readonly accepted: boolean;
  readonly reason: string;
  readonly at: string;
}

export interface RolePipelineRework {
  readonly from_stage: number;
  readonly to_stage: number;
  readonly round: number;
  readonly findings: readonly string[];
  readonly head: string;
  readonly artifact_ref: string;
  readonly summary: string;
  readonly at: string;
}

export interface RolePipelineSessionRef {
  readonly stage_index: number;
  readonly machine_id: string;
  readonly session_id: string;
}

export interface RolePipelinePersonalTurn {
  readonly id: string;
  readonly session_key: string;
  readonly waiting: boolean;
}

export interface RolePipelineDocument {
  readonly todo_id: string;
  readonly title: string;
  readonly stages: readonly RolePipelineStage[];
  readonly max_rework_rounds: number;
  readonly state: string;
  readonly current: number;
  readonly rework_rounds: number;
  readonly attempts: readonly RolePipelineAttempt[];
  readonly reworks: readonly RolePipelineRework[];
  readonly stage_heads: readonly string[];
  readonly stage_sessions: readonly RolePipelineSessionRef[];
  readonly personal_turn?: RolePipelinePersonalTurn;
  readonly created_at: string;
  readonly updated_at: string;
  readonly revision: number;
}

export interface RolePipelineSummarySeatView {
  readonly role: string;
  readonly state: string;
}

export interface RolePipelineSummaryStageView {
  readonly id: string;
  readonly kind: string;
  readonly role: string;
  readonly runtime: string;
  readonly done: boolean;
  readonly current: boolean;
  readonly sent_back: boolean;
  readonly verify_seats: readonly RolePipelineSummarySeatView[];
}

export interface RolePipelineSummaryView {
  readonly state: string;
  readonly current: number;
  readonly total: number;
  readonly rework_rounds: number;
  readonly max_rework_rounds: number;
  readonly stages: readonly RolePipelineSummaryStageView[];
  readonly last_head: string;
  readonly last_artifact: string;
  readonly last_finding: string;
  readonly updated_at: string;
}

export type RolePipelineWorkflowTone = 'teal' | 'working' | 'needs' | 'danger' | 'neutral';

export interface RolePipelineWorkflowRow {
  readonly rowKey: string;
  readonly index: number;
  readonly stage: RolePipelineStage;
  readonly seat?: RolePipelineVerifySeat;
  readonly parallel: boolean;
  readonly titleKey: string;
  readonly roleTitle: string;
  readonly who: string;
  readonly statusKey: string;
  readonly tone: RolePipelineWorkflowTone;
}

export interface RolePipelineProgressCount {
  readonly done: number;
  readonly total: number;
}

export interface RolePipelineGroupProgress {
  readonly ended: number;
  readonly total: number;
  readonly head: string;
  readonly shortHead: string;
}

export interface RolePipelineRowDetailProjection {
  readonly latestAttempt?: RolePipelineAttempt;
  readonly priorAttempts: readonly RolePipelineAttempt[];
  readonly reworkPackets: readonly RolePipelineRework[];
  readonly fallbackHead: string;
  readonly deliveryUnconfirmed: boolean;
  readonly sessionMachineId: string;
  readonly sessionId: string;
}

function asRec(raw: Object | undefined | null): Record<string, Object> | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  return raw as Record<string, Object>;
}

function asString(obj: Record<string, Object> | undefined, key: string): string {
  if (!obj) return '';
  const v = obj[key];
  return typeof v === 'string' ? v : '';
}

function asInt(obj: Record<string, Object> | undefined, key: string, fallback: number = 0): number {
  if (!obj) return fallback;
  const v = obj[key];
  return typeof v === 'number' && Number.isFinite(v) ? Math.trunc(v) : fallback;
}

function asBool(obj: Record<string, Object> | undefined, key: string, fallback: boolean = false): boolean {
  if (!obj) return fallback;
  const v = obj[key];
  return typeof v === 'boolean' ? v : fallback;
}

function asStrArray(obj: Record<string, Object> | undefined, key: string): string[] {
  if (!obj) return [];
  const raw = obj[key];
  if (!Array.isArray(raw)) return [];
  const out: string[] = [];
  for (const item of raw as Object[]) {
    if (typeof item === 'string' && item.trim()) out.push(item.trim());
  }
  return out;
}

function asRecArray(obj: Record<string, Object> | undefined, key: string): Record<string, Object>[] {
  if (!obj) return [];
  const raw = obj[key];
  if (!Array.isArray(raw)) return [];
  const out: Record<string, Object>[] = [];
  for (const item of raw as Object[]) {
    const rec = asRec(item);
    if (rec) out.push(rec);
  }
  return out;
}

export function rolePipelinePath(todoId: string): string {
  return '/api/v1/todos/' + encodeURIComponent(todoId.trim()) + '/pipeline';
}

export function shortCommitHead(head: string | undefined): string {
  return (head || '').trim().slice(0, 10);
}

export function parseRolePipelineSummary(raw: Object | undefined | null): RolePipelineSummaryView | undefined {
  const obj = asRec(raw);
  if (!obj) return undefined;
  const state = asString(obj, 'state').trim();
  const rawStages = asRecArray(obj, 'stages');
  if (!state && rawStages.length === 0) return undefined;
  const stages: RolePipelineSummaryStageView[] = [];
  for (const s of rawStages) {
    const seats: RolePipelineSummarySeatView[] = [];
    for (const seatObj of asRecArray(s, 'verify_seats')) {
      const role = asString(seatObj, 'role').trim();
      const seatState = asString(seatObj, 'state').trim();
      if (role) seats.push({ role, state: seatState });
    }
    stages.push({
      id: asString(s, 'id').trim(),
      kind: asString(s, 'kind').trim(),
      role: asString(s, 'role').trim(),
      runtime: asString(s, 'runtime').trim(),
      done: asBool(s, 'done', false),
      current: asBool(s, 'current', false),
      sent_back: asBool(s, 'sent_back', false),
      verify_seats: seats
    });
  }
  return {
    state,
    current: asInt(obj, 'current', 0),
    total: asInt(obj, 'total', stages.length),
    rework_rounds: asInt(obj, 'rework_rounds', 0),
    max_rework_rounds: asInt(obj, 'max_rework_rounds', 0),
    stages,
    last_head: asString(obj, 'last_head').trim(),
    last_artifact: asString(obj, 'last_artifact').trim(),
    last_finding: asString(obj, 'last_finding').trim(),
    updated_at: asString(obj, 'updated_at').trim()
  };
}

export function parseRolePipelineDocument(raw: Record<string, Object> | undefined | null): RolePipelineDocument | undefined {
  const root = asRec(raw);
  if (!root) return undefined;
  const obj = asRec(root['pipeline']) || root;
  const todoId = asString(obj, 'todo_id').trim();
  const state = asString(obj, 'state').trim();
  const rawStages = asRecArray(obj, 'stages');
  if (!todoId && !state && rawStages.length === 0) return undefined;

  const stages: RolePipelineStage[] = [];
  for (const s of rawStages) {
    const seats: RolePipelineVerifySeat[] = [];
    for (const seatObj of asRecArray(s, 'verify_seats')) {
      const seatRole = asString(seatObj, 'role').trim();
      if (!seatRole) continue;
      seats.push({
        role: seatRole,
        state: asString(seatObj, 'state').trim(),
        session_id: asString(seatObj, 'session_id').trim(),
        machine_id: asString(seatObj, 'machine_id').trim(),
        head: asString(seatObj, 'head').trim(),
        summary: asString(seatObj, 'summary').trim(),
        findings: asStrArray(seatObj, 'findings'),
        started_at: asString(seatObj, 'started_at').trim()
      });
    }
    const paObj = asRec(s['personal_agent']);
    const personalAgent: RolePipelinePersonalAgent | undefined = paObj && asString(paObj, 'account_id').trim()
      ? {
          account_id: asString(paObj, 'account_id').trim(),
          session_key: asString(paObj, 'session_key').trim(),
          name: asString(paObj, 'name').trim(),
          background: asBool(paObj, 'background', false)
        }
      : undefined;
    stages.push({
      id: asString(s, 'id').trim(),
      kind: asString(s, 'kind').trim(),
      role: asString(s, 'role').trim(),
      runtime: asString(s, 'runtime').trim(),
      model: asString(s, 'model').trim(),
      launcher: asString(s, 'launcher').trim(),
      worktree: asBool(s, 'worktree', false),
      readonly: asBool(s, 'readonly', false),
      prompt: asString(s, 'prompt'),
      parallel_roles: asStrArray(s, 'parallel_roles'),
      verify_seats: seats,
      personal_agent: personalAgent
    });
  }

  const attempts: RolePipelineAttempt[] = [];
  for (const a of asRecArray(obj, 'attempts')) {
    const reworkVal = a['rework_to_stage'];
    attempts.push({
      stage_index: asInt(a, 'stage_index', 0),
      role: asString(a, 'role').trim(),
      kind: asString(a, 'kind').trim(),
      round: asInt(a, 'round', 1),
      head: asString(a, 'head').trim(),
      artifact_ref: asString(a, 'artifact_ref').trim(),
      verdict: asString(a, 'verdict').trim(),
      summary: asString(a, 'summary').trim(),
      findings: asStrArray(a, 'findings'),
      rework_to_stage: typeof reworkVal === 'number' && Number.isFinite(reworkVal) ? Math.trunc(reworkVal) : undefined,
      accepted: asBool(a, 'accepted', true),
      reason: asString(a, 'reason').trim(),
      at: asString(a, 'at').trim()
    });
  }

  const reworks: RolePipelineRework[] = [];
  for (const r of asRecArray(obj, 'reworks')) {
    reworks.push({
      from_stage: asInt(r, 'from_stage', 0),
      to_stage: asInt(r, 'to_stage', 0),
      round: asInt(r, 'round', 1),
      findings: asStrArray(r, 'findings'),
      head: asString(r, 'head').trim(),
      artifact_ref: asString(r, 'artifact_ref').trim(),
      summary: asString(r, 'summary').trim(),
      at: asString(r, 'at').trim()
    });
  }

  const stageSessions: RolePipelineSessionRef[] = [];
  for (const ss of asRecArray(obj, 'stage_sessions')) {
    const mid = asString(ss, 'machine_id').trim();
    const sid = asString(ss, 'session_id').trim();
    if (mid && sid) {
      stageSessions.push({
        stage_index: asInt(ss, 'stage_index', 0),
        machine_id: mid,
        session_id: sid
      });
    }
  }

  const ptObj = asRec(obj['personal_turn']);
  const personalTurn: RolePipelinePersonalTurn | undefined = ptObj && asString(ptObj, 'id').trim()
    ? {
        id: asString(ptObj, 'id').trim(),
        session_key: asString(ptObj, 'session_key').trim(),
        waiting: asBool(ptObj, 'waiting', false)
      }
    : undefined;

  return {
    todo_id: todoId,
    title: asString(obj, 'title').trim(),
    stages,
    max_rework_rounds: asInt(obj, 'max_rework_rounds', 0),
    state,
    current: asInt(obj, 'current', 0),
    rework_rounds: asInt(obj, 'rework_rounds', 0),
    attempts,
    reworks,
    stage_heads: asStrArray(obj, 'stage_heads'),
    stage_sessions: stageSessions,
    personal_turn: personalTurn,
    created_at: asString(obj, 'created_at').trim(),
    updated_at: asString(obj, 'updated_at').trim(),
    revision: asInt(obj, 'revision', 0)
  };
}

/**
 * Only returns `summary` when it matches the exact same snapshot version and stage/seat layout
 * as `pipeline` so stale completion flags never bleed into an updated pipeline.
 */
export function matchingRolePipelineSummary(
  pipeline: RolePipelineDocument,
  summary: RolePipelineSummaryView | undefined
): RolePipelineSummaryView | undefined {
  if (!summary) return undefined;
  if (
    summary.updated_at !== pipeline.updated_at ||
    summary.state !== pipeline.state ||
    summary.current !== pipeline.current ||
    summary.rework_rounds !== pipeline.rework_rounds ||
    summary.total !== pipeline.stages.length ||
    summary.stages.length !== summary.total
  ) {
    return undefined;
  }
  for (let i = 0; i < summary.stages.length; i++) {
    const s = summary.stages[i];
    const stage = pipeline.stages[i];
    if (s.id !== stage.id || s.role !== stage.role || s.kind !== stage.kind) return undefined;
    if (s.verify_seats.length > 0) {
      if (s.verify_seats.length !== stage.verify_seats.length) return undefined;
      for (let j = 0; j < s.verify_seats.length; j++) {
        if (s.verify_seats[j].role !== stage.verify_seats[j].role || s.verify_seats[j].state !== stage.verify_seats[j].state) {
          return undefined;
        }
      }
    }
  }
  return summary;
}

export function canShowPipelineStageDone(summary: RolePipelineSummaryView, index: number): boolean {
  const stage = summary.stages[index];
  if (!stage) return false;
  return !stage.current && !stage.sent_back && (
    index < summary.current ||
    (index === summary.current && (summary.state === 'completed' || summary.state === 'pending_review'))
  );
}

export function computeRolePipelineProgress(
  pipeline: RolePipelineDocument,
  summary: RolePipelineSummaryView | undefined
): RolePipelineProgressCount | undefined {
  const matched = matchingRolePipelineSummary(pipeline, summary);
  if (!matched) return undefined;
  let doneCount = 0;
  for (let i = 0; i < matched.stages.length; i++) {
    const s = matched.stages[i];
    if (s.done) {
      if (!canShowPipelineStageDone(matched, i)) return undefined;
      doneCount++;
    }
  }
  return { done: doneCount, total: matched.total };
}

export type RolePipelineStopReason = 'interrupted' | 'usage_limit' | 'failed';

/**
 * Surfaces the task's active stop state (`interrupted` / `usage_limit` / `failed`) when a
 * pipeline is still in `ready`, `running`, or `rework` (#33033).
 */
export function rolePipelineStopState(
  pipelineState: string,
  taskStatusOrIdleReason: string
): RolePipelineStopReason | undefined {
  if (pipelineState !== 'ready' && pipelineState !== 'running' && pipelineState !== 'rework') {
    return undefined;
  }
  const clean = taskStatusOrIdleReason.trim();
  if (clean === 'interrupted' || clean === 'usage_limit' || clean === 'failed') {
    return clean;
  }
  return undefined;
}

export function rolePipelineSeatStateKey(state: string): string {
  switch (state) {
    case 'pending': return 'workflow_seat_pending';
    case 'running': return 'workflow_seat_running';
    case 'passed': return 'workflow_seat_passed';
    case 'changes': return 'workflow_seat_changes';
    case 'failed': return 'workflow_seat_failed';
    default: return 'workflow_stage_unknown';
  }
}

export function rolePipelineStageKindKey(kind: string): string {
  switch (kind) {
    case 'investigate': return 'workflow_kind_investigate';
    case 'design': return 'workflow_kind_design';
    case 'implement': return 'workflow_kind_implement';
    case 'verify': return 'workflow_kind_verify';
    case 'review': return 'workflow_kind_review';
    case 'custom': return 'workflow_kind_custom';
    default: return 'workflow_stage_unknown';
  }
}

export function rolePipelineStateKey(state: string): string {
  switch (state) {
    case 'ready': return 'workflow_state_ready';
    case 'running': return 'workflow_state_running';
    case 'rework': return 'workflow_state_rework';
    case 'pending_review': return 'workflow_state_pending_review';
    case 'completed': return 'workflow_state_completed';
    case 'needs_user': return 'workflow_state_needs_user';
    case 'cancelled': return 'workflow_state_cancelled';
    default: return 'workflow_stage_unknown';
  }
}

export function rolePipelineReceiptVerdictKey(attempt: RolePipelineAttempt): string {
  if (!attempt.accepted) return 'workflow_receipt_refused';
  if (attempt.kind === 'blocked') return 'workflow_status_blocked';
  if (attempt.verdict === 'changes') return 'workflow_receipt_changes';
  if (attempt.verdict === 'pass') return 'workflow_receipt_pass';
  return 'workflow_receipt_received';
}

export function computeParallelGroupProgress(stage: RolePipelineStage): RolePipelineGroupProgress | undefined {
  const seats = stage.verify_seats;
  if (!seats || seats.length === 0 || seats.length > 4) return undefined;
  const head = seats[0].head;
  if (!head) return undefined;
  if (stage.parallel_roles.length > 0 && stage.parallel_roles.length !== seats.length) return undefined;
  const seenRoles = new Set<string>();
  let ended = 0;
  for (const s of seats) {
    if (s.head !== head) return undefined;
    if (stage.parallel_roles.length > 0 && !stage.parallel_roles.includes(s.role)) return undefined;
    if (!ROLE_PIPELINE_SEAT_STATE_LIST.includes(s.state)) return undefined;
    if (seenRoles.has(s.role)) return undefined;
    seenRoles.add(s.role);
    if (s.state === 'passed' || s.state === 'failed' || s.state === 'changes') ended++;
  }
  return { ended, total: seats.length, head, shortHead: shortCommitHead(head) };
}

function seatTone(state: string): RolePipelineWorkflowTone {
  if (state === 'passed') return 'teal';
  if (state === 'changes') return 'needs';
  if (state === 'failed') return 'danger';
  if (state === 'running') return 'working';
  return 'neutral';
}

export function buildRolePipelineWorkflowRows(
  pipeline: RolePipelineDocument,
  summary: RolePipelineSummaryView | undefined,
  stopState?: RolePipelineStopReason
): RolePipelineWorkflowRow[] {
  const matched = matchingRolePipelineSummary(pipeline, summary);
  const rows: RolePipelineWorkflowRow[] = [];

  for (let index = 0; index < pipeline.stages.length; index++) {
    const stage = pipeline.stages[index];
    const projection = matched ? matched.stages[index] : undefined;
    const isCurrent = index === pipeline.current;
    const seats = stage.verify_seats.slice(0, 4);
    const parallel = seats.length > 1;
    const who = !parallel ? (stage.personal_agent?.name || stage.role) : '';
    const titleKey = parallel
      ? (stage.kind === 'review' ? 'workflow_review_summary' : 'workflow_verify_summary')
      : rolePipelineStageKindKey(stage.kind);

    let statusKey = '';
    let tone: RolePipelineWorkflowTone = 'neutral';
    if (isCurrent && stopState) {
      statusKey = stopState === 'interrupted'
        ? 'core_tasks_phase_interrupted'
        : stopState === 'usage_limit'
          ? 'core_tasks_wait_usage_limit'
          : 'failed';
      tone = stopState === 'usage_limit' ? 'needs' : 'danger';
    } else if (isCurrent && (pipeline.state === 'needs_user' || pipeline.personal_turn?.waiting)) {
      statusKey = 'workflow_awaiting_agent';
      tone = 'needs';
    } else if (isCurrent && (pipeline.state === 'running' || pipeline.state === 'ready' || pipeline.state === 'rework')) {
      statusKey = rolePipelineStateKey(pipeline.state);
      tone = pipeline.state === 'rework' ? 'needs' : 'working';
    } else if (projection?.sent_back) {
      statusKey = 'workflow_seat_changes';
      tone = 'needs';
    } else if (matched && projection?.done && canShowPipelineStageDone(matched, index)) {
      statusKey = 'workflow_state_completed';
      tone = 'teal';
    } else if (isCurrent && pipeline.state === 'cancelled') {
      statusKey = 'workflow_state_cancelled';
      tone = 'neutral';
    }

    if (parallel) {
      for (const seat of seats) {
        rows.push({
          rowKey: stage.id + '::' + seat.role,
          index,
          stage,
          seat,
          parallel: false,
          titleKey: '',
          roleTitle: seat.role,
          who: '',
          statusKey: rolePipelineSeatStateKey(seat.state),
          tone: seatTone(seat.state)
        });
      }
    }

    rows.push({
      rowKey: stage.id,
      index,
      stage,
      parallel,
      titleKey,
      roleTitle: '',
      who,
      statusKey,
      tone
    });
  }

  return rows;
}

export function projectRolePipelineRowDetail(
  row: RolePipelineWorkflowRow,
  pipeline: RolePipelineDocument
): RolePipelineRowDetailProjection {
  const seat = row.seat;
  const stage = row.stage;
  const index = row.index;

  const receipts: RolePipelineAttempt[] = [];
  for (let i = pipeline.attempts.length - 1; i >= 0; i--) {
    const a = pipeline.attempts[i];
    if (a.stage_index === index && (!seat || a.role === seat.role)) {
      receipts.push(a);
    }
  }

  const candidate = !row.parallel && !seat && receipts.length > 0 && receipts[0].role === stage.role
    ? receipts[0]
    : undefined;
  const latestAttempt = candidate && (
    candidate.round === pipeline.rework_rounds + 1 ||
    (
      index < pipeline.current &&
      candidate.round <= pipeline.rework_rounds &&
      pipeline.reworks.length === pipeline.rework_rounds &&
      pipeline.reworks.every((r: RolePipelineRework): boolean => r.round < candidate.round || r.to_stage > index)
    )
  )
    ? candidate
    : undefined;

  const priorAttempts = latestAttempt ? receipts.slice(1) : receipts;

  const reworkPackets: RolePipelineRework[] = [];
  if (row.parallel) {
    for (let i = pipeline.reworks.length - 1; i >= 0; i--) {
      if (pipeline.reworks[i].from_stage === index) reworkPackets.push(pipeline.reworks[i]);
    }
  }

  const fallbackHead = !latestAttempt && receipts.length === 0 && pipeline.rework_rounds === 0 && index < pipeline.stage_heads.length
    ? pipeline.stage_heads[index]
    : '';
  const deliveryUnconfirmed = index === pipeline.current && !!pipeline.personal_turn?.id && !pipeline.personal_turn.session_key;

  let sessionMachineId = '';
  let sessionId = '';
  if (!row.parallel && !stage.personal_agent) {
    if (seat && seat.machine_id && seat.session_id) {
      sessionMachineId = seat.machine_id;
      sessionId = seat.session_id;
    } else {
      for (let i = pipeline.stage_sessions.length - 1; i >= 0; i--) {
        const s = pipeline.stage_sessions[i];
        if (s.stage_index === index && s.machine_id && s.session_id) {
          sessionMachineId = s.machine_id;
          sessionId = s.session_id;
          break;
        }
      }
    }
  }

  return {
    latestAttempt,
    priorAttempts,
    reworkPackets,
    fallbackHead,
    deliveryUnconfirmed,
    sessionMachineId,
    sessionId
  };
}
