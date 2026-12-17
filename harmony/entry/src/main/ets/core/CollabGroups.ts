/**
 * Pure domain helpers for group collaboration (#18605, #24839, #33909, #34099).
 *
 * Aligns with `web/src/lib/collab.ts`, `web/src/views/messages/CollabGroupModal.tsx`,
 * `web/src/views/messages/CollabThread.tsx`, and `web/src/views/settings/CollabSettingsRows.tsx`.
 * Zero ArkUI or `@kit.*` imports so Node host tests and ArkTS can import directly.
 */

export const COLLAB_SOURCE_ID: string = 'collab';
export const COLLAB_MAX_MEMBERS: number = 32;
export const COLLAB_SETTING_PATH: string = '/api/v1/settings/collab';
export const COLLAB_LARK_SETTING_PATH: string = '/api/v1/settings/collab/lark';
export const COLLAB_GROUPS_PATH: string = '/api/v1/collab/groups';

export type CollabEndpointKind = 'human_device' | 'persona_conversation' | 'coding_a2a' | 'ensemble_relay';
export type CollabMemberKind = 'human' | 'persona_agent' | 'coding_agent' | 'leader_agent' | 'personal_agent';
export type CollabMemberRole = 'owner' | 'chair' | 'member' | 'reviewer' | 'observer';
export type CollabRunStatus = 'queued' | 'running' | 'paused' | 'waiting_decision' | 'converged' | 'stopped' | 'aborted';
export type CollabPolicyMode = 'linear' | 'roundtable' | 'review_panel' | 'debate' | 'pipeline';
export type CollabSeatId = 'architect' | 'implementer' | 'reviewer' | 'verifier';
export type CollabAnnotationKind = 'comment' | 'critique' | 'evidence' | 'objection';
export type CollabMessageKind = 'statement' | 'handoff' | 'chair_summary' | 'system' | 'relay_draft';
export type CollabLarkMode = 'chat' | 'topic';
export type CollabCandidateKind = 'persona' | 'coding' | 'ensemble';
export type CollabLarkActionKind =
  | 'enable_requests'
  | 'disable'
  | 'set_template'
  | 'approve_request'
  | 'reject_request'
  | 'revoke_binding'
  | 'share_summary'
  | 'discard_summary';

export interface CollabSeatDef {
  readonly id: CollabSeatId;
  readonly role: CollabMemberRole;
}

export const COLLAB_SEATS: readonly CollabSeatDef[] = [
  { id: 'architect', role: 'chair' },
  { id: 'implementer', role: 'member' },
  { id: 'reviewer', role: 'reviewer' },
  { id: 'verifier', role: 'reviewer' }
];

export interface CollabAgentRef {
  readonly machine: string;
  readonly session: string;
}

export interface CollabBinding {
  readonly endpoint_kind: string;
  readonly conversation_id?: string;
  readonly agent_ref?: CollabAgentRef;
  readonly capabilities?: string[];
}

export interface CollabMember {
  readonly group_id: string;
  readonly participant_id: string;
  readonly display_name: string;
  readonly avatar?: string;
  readonly kind: string;
  readonly role: string;
  readonly binding: CollabBinding;
  readonly joined_at: string;
}

export interface CollabPolicy {
  readonly mode: string;
  readonly chair_id?: string;
  readonly participant_order?: string[];
}

export interface CollabGroup {
  readonly id: string;
  readonly name: string;
  readonly topic?: string;
  readonly visibility: string;
  readonly pinned?: boolean;
  readonly default_policy: CollabPolicy;
  readonly active_run_id?: string;
  readonly epoch: number;
  readonly created_at: string;
  readonly updated_at: string;
}

export interface CollabTurn {
  readonly run_id: string;
  readonly epoch: number;
  readonly turn_id: string;
  readonly speaker_id: string;
  readonly round: number;
}

export interface CollabRun {
  readonly id: string;
  readonly group_id: string;
  readonly topic?: string;
  readonly status: string;
  readonly roundtable_phase?: string;
  readonly policy: CollabPolicy;
  readonly epoch: number;
  readonly current_round: number;
  readonly causal_hops: number;
  readonly active_turn?: CollabTurn;
  readonly pending_queue?: string[];
  readonly stop_reason?: string;
  readonly started_at: string;
  readonly updated_at: string;
}

export interface CollabAnnotation {
  readonly id: string;
  readonly actor_id: string;
  readonly kind: string;
  readonly target_revision: number;
  readonly text: string;
  readonly created_at: string;
}

export interface CollabMessage {
  readonly id: string;
  readonly group_id: string;
  readonly run_id?: string;
  readonly turn_id?: string;
  readonly round?: number;
  readonly epoch: number;
  readonly position: number;
  readonly revision: number;
  readonly sender_id: string;
  readonly sender_name: string;
  readonly sender_kind: string;
  readonly kind: string;
  readonly text: string;
  readonly mentions?: string[];
  readonly reply_to?: string;
  readonly evidence_refs?: string[];
  readonly annotations?: CollabAnnotation[];
  readonly returned_after_takeover?: boolean;
  readonly created_at: string;
}

export interface CollabBudget {
  readonly group_id: string;
  readonly max_group_hops: number;
  readonly used_group_hops: number;
  readonly max_group_tokens: number;
  readonly used_group_tokens: number;
  readonly max_run_tokens: number;
  readonly used_run_tokens: number;
}

export interface CollabGroupDetail {
  readonly group: CollabGroup;
  readonly members: CollabMember[];
  readonly active_run?: CollabRun;
  readonly runs: CollabRun[];
  readonly messages: CollabMessage[];
  readonly budget?: CollabBudget;
}

export interface CollabMemberInput {
  readonly participant_id: string;
  readonly display_name: string;
  readonly kind: CollabMemberKind;
  readonly role: CollabMemberRole;
  readonly binding: CollabBinding;
}

export interface CollabSetting {
  readonly enabled: boolean;
  readonly writable: boolean;
}

export interface CollabLarkRequest {
  readonly id: string;
  readonly chat_id: string;
  readonly chat_name?: string;
  readonly root_id: string;
  readonly mode: CollabLarkMode;
  readonly topic: string;
  readonly members: string[];
}

export interface CollabLarkSummary {
  readonly id: string;
  readonly text: string;
}

export interface CollabLarkBinding {
  readonly id: string;
  readonly chat_id: string;
  readonly chat_name?: string;
  readonly root_id: string;
  readonly mode: CollabLarkMode;
  readonly group_id: string;
  readonly summary?: CollabLarkSummary;
  readonly delivery_failed?: boolean;
}

export interface CollabLarkSetting {
  readonly enabled: boolean;
  readonly template_group_id: string;
  readonly topics: number;
  readonly requests?: CollabLarkRequest[];
  readonly bindings?: CollabLarkBinding[];
}

export interface CollabSeatCandidate {
  readonly key: string;
  readonly kind: CollabCandidateKind;
  readonly label: string;
  readonly machine: string;
  readonly session: string;
}

export interface CollabMention {
  readonly user_id: string;
  readonly name: string;
}

export interface CollabLateReplySplit {
  readonly shown: CollabMessage[];
  readonly late: CollabMessage[];
}

const KNOWN_RUN_STATUSES: readonly string[] = [
  'queued',
  'running',
  'paused',
  'waiting_decision',
  'converged',
  'stopped',
  'aborted'
];

function asRec(value: Object | undefined | null): Record<string, Object> | undefined {
  if (value === undefined || value === null || typeof value !== 'object' || Array.isArray(value)) {
    return undefined;
  }
  return value as Record<string, Object>;
}

function asStr(rec: Record<string, Object> | undefined, key: string, fallback: string = ''): string {
  if (!rec) return fallback;
  const val = rec[key];
  return typeof val === 'string' ? (val as string) : fallback;
}

function asBool(rec: Record<string, Object> | undefined, key: string, fallback: boolean = false): boolean {
  if (!rec) return fallback;
  const val = rec[key];
  return typeof val === 'boolean' ? (val as boolean) : fallback;
}

function asInt(rec: Record<string, Object> | undefined, key: string, fallback: number = 0): number {
  if (!rec) return fallback;
  const val = rec[key];
  return typeof val === 'number' && Number.isFinite(val as number) ? Math.trunc(val as number) : fallback;
}

function asStringList(raw: Object | undefined): string[] {
  if (!Array.isArray(raw)) return [];
  const items: string[] = [];
  for (const entry of raw as Object[]) {
    if (typeof entry === 'string') items.push(entry as string);
  }
  return items;
}

export function parseCollabSetting(raw: Object | undefined | null): CollabSetting | undefined {
  const rec = asRec(raw);
  if (!rec || typeof rec['enabled'] !== 'boolean') return undefined;
  return {
    enabled: rec['enabled'] === true,
    writable: rec['writable'] !== false
  };
}

function parseCollabLarkMode(raw: string): CollabLarkMode {
  return raw.trim() === 'topic' ? 'topic' : 'chat';
}

export function parseCollabLarkSetting(raw: Object | undefined | null): CollabLarkSetting | undefined {
  const rec = asRec(raw);
  if (!rec || typeof rec['enabled'] !== 'boolean') return undefined;
  const reqRows = Array.isArray(rec['requests']) ? (rec['requests'] as Object[]) : undefined;
  let parsedRequests: CollabLarkRequest[] | undefined = undefined;
  if (reqRows !== undefined) {
    parsedRequests = [];
    for (const item of reqRows) {
      const r = asRec(item);
      if (!r) continue;
      const id = asStr(r, 'id').trim();
      if (!id) continue;
      parsedRequests.push({
        id,
        chat_id: asStr(r, 'chat_id').trim(),
        chat_name: asStr(r, 'chat_name').trim() || undefined,
        root_id: asStr(r, 'root_id').trim(),
        mode: parseCollabLarkMode(asStr(r, 'mode')),
        topic: asStr(r, 'topic'),
        members: asStringList(r['members'])
      });
    }
  }
  const bindRows = Array.isArray(rec['bindings']) ? (rec['bindings'] as Object[]) : undefined;
  let parsedBindings: CollabLarkBinding[] | undefined = undefined;
  if (bindRows !== undefined) {
    parsedBindings = [];
    for (const item of bindRows) {
      const b = asRec(item);
      if (!b) continue;
      const id = asStr(b, 'id').trim();
      if (!id) continue;
      const sumObj = asRec(b['summary']);
      const sumId = asStr(sumObj, 'id').trim();
      const summary: CollabLarkSummary | undefined = sumObj && sumId
        ? { id: sumId, text: asStr(sumObj, 'text') }
        : undefined;
      parsedBindings.push({
        id,
        chat_id: asStr(b, 'chat_id').trim(),
        chat_name: asStr(b, 'chat_name').trim() || undefined,
        root_id: asStr(b, 'root_id').trim(),
        mode: parseCollabLarkMode(asStr(b, 'mode')),
        group_id: asStr(b, 'group_id').trim(),
        summary,
        delivery_failed: b['delivery_failed'] === true ? true : undefined
      });
    }
  }
  return {
    enabled: rec['enabled'] === true,
    template_group_id: asStr(rec, 'template_group_id').trim(),
    topics: Math.max(0, asInt(rec, 'topics', 0)),
    requests: parsedRequests,
    bindings: parsedBindings
  };
}

function parseCollabPolicy(raw: Object | undefined): CollabPolicy {
  const rec = asRec(raw);
  const participantOrder = Array.isArray(rec?.['participant_order'])
    ? asStringList(rec?.['participant_order'])
    : undefined;
  return {
    mode: asStr(rec, 'mode', 'roundtable').trim() || 'roundtable',
    chair_id: asStr(rec, 'chair_id').trim() || undefined,
    participant_order: participantOrder
  };
}

function parseCollabBinding(raw: Object | undefined): CollabBinding {
  const rec = asRec(raw);
  const refObj = asRec(rec?.['agent_ref']);
  const machine = asStr(refObj, 'machine').trim();
  const session = asStr(refObj, 'session').trim();
  const agentRef: CollabAgentRef | undefined = machine || session ? { machine, session } : undefined;
  return {
    endpoint_kind: asStr(rec, 'endpoint_kind').trim(),
    conversation_id: asStr(rec, 'conversation_id').trim() || undefined,
    agent_ref: agentRef,
    capabilities: Array.isArray(rec?.['capabilities']) ? asStringList(rec?.['capabilities']) : undefined
  };
}

function parseCollabMember(raw: Object | undefined): CollabMember | undefined {
  const rec = asRec(raw);
  if (!rec) return undefined;
  const participantId = asStr(rec, 'participant_id').trim();
  if (!participantId) return undefined;
  return {
    group_id: asStr(rec, 'group_id').trim(),
    participant_id: participantId,
    display_name: asStr(rec, 'display_name'),
    avatar: asStr(rec, 'avatar').trim() || undefined,
    kind: asStr(rec, 'kind').trim(),
    role: asStr(rec, 'role').trim(),
    binding: parseCollabBinding(rec['binding']),
    joined_at: asStr(rec, 'joined_at').trim()
  };
}

function parseCollabRun(raw: Object | undefined): CollabRun | undefined {
  const rec = asRec(raw);
  if (!rec) return undefined;
  const id = asStr(rec, 'id').trim();
  if (!id) return undefined;
  const turnObj = asRec(rec['active_turn']);
  const activeTurn: CollabTurn | undefined = turnObj && asStr(turnObj, 'turn_id').trim()
    ? {
      run_id: asStr(turnObj, 'run_id').trim(),
      epoch: asInt(turnObj, 'epoch', 0),
      turn_id: asStr(turnObj, 'turn_id').trim(),
      speaker_id: asStr(turnObj, 'speaker_id').trim(),
      round: asInt(turnObj, 'round', 0)
    }
    : undefined;
  return {
    id,
    group_id: asStr(rec, 'group_id').trim(),
    topic: asStr(rec, 'topic').trim() || undefined,
    status: asStr(rec, 'status').trim(),
    roundtable_phase: asStr(rec, 'roundtable_phase').trim() || undefined,
    policy: parseCollabPolicy(rec['policy']),
    epoch: asInt(rec, 'epoch', 0),
    current_round: asInt(rec, 'current_round', 0),
    causal_hops: asInt(rec, 'causal_hops', 0),
    active_turn: activeTurn,
    pending_queue: Array.isArray(rec['pending_queue']) ? asStringList(rec['pending_queue']) : undefined,
    stop_reason: asStr(rec, 'stop_reason').trim() || undefined,
    started_at: asStr(rec, 'started_at').trim(),
    updated_at: asStr(rec, 'updated_at').trim()
  };
}

function parseCollabMessage(raw: Object | undefined): CollabMessage | undefined {
  const rec = asRec(raw);
  if (!rec) return undefined;
  const id = asStr(rec, 'id').trim();
  if (!id) return undefined;
  const annRows = Array.isArray(rec['annotations']) ? (rec['annotations'] as Object[]) : undefined;
  let annotations: CollabAnnotation[] | undefined = undefined;
  if (annRows !== undefined) {
    annotations = [];
    for (const entry of annRows) {
      const a = asRec(entry);
      if (!a) continue;
      const aid = asStr(a, 'id').trim();
      if (!aid) continue;
      annotations.push({
        id: aid,
        actor_id: asStr(a, 'actor_id').trim(),
        kind: asStr(a, 'kind').trim(),
        target_revision: asInt(a, 'target_revision', 0),
        text: asStr(a, 'text'),
        created_at: asStr(a, 'created_at').trim()
      });
    }
  }
  const roundRaw = rec['round'];
  const roundNum = typeof roundRaw === 'number' && Number.isFinite(roundRaw as number)
    ? Math.trunc(roundRaw as number)
    : undefined;
  return {
    id,
    group_id: asStr(rec, 'group_id').trim(),
    run_id: asStr(rec, 'run_id').trim() || undefined,
    turn_id: asStr(rec, 'turn_id').trim() || undefined,
    round: roundNum,
    epoch: asInt(rec, 'epoch', 0),
    position: asInt(rec, 'position', 0),
    revision: asInt(rec, 'revision', 0),
    sender_id: asStr(rec, 'sender_id').trim(),
    sender_name: asStr(rec, 'sender_name'),
    sender_kind: asStr(rec, 'sender_kind').trim(),
    kind: asStr(rec, 'kind').trim(),
    text: asStr(rec, 'text'),
    mentions: Array.isArray(rec['mentions']) ? asStringList(rec['mentions']) : undefined,
    reply_to: asStr(rec, 'reply_to').trim() || undefined,
    evidence_refs: Array.isArray(rec['evidence_refs']) ? asStringList(rec['evidence_refs']) : undefined,
    annotations,
    returned_after_takeover: rec['returned_after_takeover'] === true ? true : undefined,
    created_at: asStr(rec, 'created_at').trim()
  };
}

function parseCollabBudget(raw: Object | undefined): CollabBudget | undefined {
  const rec = asRec(raw);
  if (!rec) return undefined;
  const groupId = asStr(rec, 'group_id').trim();
  if (!groupId && typeof rec['max_group_hops'] !== 'number') return undefined;
  return {
    group_id: groupId,
    max_group_hops: asInt(rec, 'max_group_hops', 0),
    used_group_hops: asInt(rec, 'used_group_hops', 0),
    max_group_tokens: asInt(rec, 'max_group_tokens', 0),
    used_group_tokens: asInt(rec, 'used_group_tokens', 0),
    max_run_tokens: asInt(rec, 'max_run_tokens', 0),
    used_run_tokens: asInt(rec, 'used_run_tokens', 0)
  };
}

export function parseCollabGroup(raw: Object | undefined | null): CollabGroup | undefined {
  const rec = asRec(raw);
  if (!rec) return undefined;
  const id = asStr(rec, 'id').trim();
  if (!id) return undefined;
  return {
    id,
    name: asStr(rec, 'name'),
    topic: asStr(rec, 'topic').trim() || undefined,
    visibility: asStr(rec, 'visibility').trim(),
    pinned: asBool(rec, 'pinned') ? true : undefined,
    default_policy: parseCollabPolicy(rec['default_policy']),
    active_run_id: asStr(rec, 'active_run_id').trim() || undefined,
    epoch: asInt(rec, 'epoch', 0),
    created_at: asStr(rec, 'created_at').trim(),
    updated_at: asStr(rec, 'updated_at').trim()
  };
}

export function parseCollabGroupList(raw: Object | undefined | null): CollabGroup[] {
  const rec = asRec(raw);
  const rows = rec && Array.isArray(rec['groups']) ? (rec['groups'] as Object[]) : [];
  const groups: CollabGroup[] = [];
  for (const row of rows) {
    const g = parseCollabGroup(row);
    if (g) groups.push(g);
  }
  return groups;
}

export function parseCollabGroupDetail(raw: Object | undefined | null): CollabGroupDetail | undefined {
  const rec = asRec(raw);
  if (!rec) return undefined;
  const group = parseCollabGroup(rec['group']);
  if (!group) return undefined;
  const members: CollabMember[] = [];
  if (Array.isArray(rec['members'])) {
    for (const item of rec['members'] as Object[]) {
      const m = parseCollabMember(item);
      if (m) members.push(m);
    }
  }
  const runs: CollabRun[] = [];
  if (Array.isArray(rec['runs'])) {
    for (const item of rec['runs'] as Object[]) {
      const r = parseCollabRun(item);
      if (r) runs.push(r);
    }
  }
  const messages: CollabMessage[] = [];
  if (Array.isArray(rec['messages'])) {
    for (const item of rec['messages'] as Object[]) {
      const msg = parseCollabMessage(item);
      if (msg) messages.push(msg);
    }
  }
  return {
    group,
    members,
    active_run: parseCollabRun(rec['active_run']),
    runs,
    messages,
    budget: parseCollabBudget(rec['budget'])
  };
}

export function buildSetCollabEnabledPayload(enabled: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['enabled'] = enabled === true;
  return payload;
}

/** Builds a tagged CollabLarkChange payload preserving per-request approval without blanket grants. */
export function buildCollabLarkChangePayload(action: CollabLarkActionKind, value: string = ''): Record<string, Object> {
  const payload: Record<string, Object> = {};
  switch (action) {
    case 'enable_requests':
      payload['enable_requests'] = true;
      payload['template_group_id'] = value;
      return payload;
    case 'disable':
      payload['enabled'] = false;
      return payload;
    case 'set_template':
      payload['template_group_id'] = value;
      return payload;
    case 'approve_request':
      payload['approve_request'] = value;
      return payload;
    case 'reject_request':
      payload['reject_request'] = value;
      return payload;
    case 'revoke_binding':
      payload['revoke_binding'] = value;
      return payload;
    case 'share_summary':
      payload['share_summary'] = value;
      return payload;
    case 'discard_summary':
      payload['discard_summary'] = value;
      return payload;
  }
}

export function buildCreateCollabGroupPayload(
  name: string,
  topic: string,
  members: readonly CollabMemberInput[]
): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['name'] = name.trim();
  const cleanTopic = topic.trim();
  if (cleanTopic) payload['topic'] = cleanTopic;
  const serializedMembers: Record<string, Object>[] = [];
  for (const m of members) {
    const bindingPayload: Record<string, Object> = {};
    bindingPayload['endpoint_kind'] = m.binding.endpoint_kind;
    if (m.binding.conversation_id) bindingPayload['conversation_id'] = m.binding.conversation_id;
    if (m.binding.agent_ref) {
      const refPayload: Record<string, Object> = {};
      refPayload['machine'] = m.binding.agent_ref.machine;
      refPayload['session'] = m.binding.agent_ref.session;
      bindingPayload['agent_ref'] = refPayload;
    }
    const row: Record<string, Object> = {};
    row['participant_id'] = m.participant_id;
    row['display_name'] = m.display_name;
    row['kind'] = m.kind;
    row['role'] = m.role;
    row['binding'] = bindingPayload;
    serializedMembers.push(row);
  }
  payload['members'] = serializedMembers;
  return payload;
}

/** True if seatId is unused and allowed for candidateKind (Ensemble cannot chair a roundtable). */
export function canAssignCollabSeat(
  seatId: CollabSeatId,
  candidateKind: CollabCandidateKind,
  takenSeats: readonly string[]
): boolean {
  const def = COLLAB_SEATS.find((s: CollabSeatDef) => s.id === seatId);
  if (!def) return false;
  if (takenSeats.includes(def.id)) return false;
  if (def.role === 'chair' && candidateKind === 'ensemble') return false;
  return true;
}

export function collabSeatMemberInput(
  seatId: CollabSeatId | '',
  seatLabel: string,
  candidate: CollabSeatCandidate,
  position: number = 1
): CollabMemberInput {
  const def = seatId ? COLLAB_SEATS.find((s: CollabSeatDef) => s.id === seatId) : undefined;
  const rawName = def && seatLabel.trim() ? seatLabel.trim() + ' · ' + candidate.label : candidate.label;
  const displayName = Array.from(rawName).slice(0, 200).join('');
  const participantId = def ? def.id : 'member' + String(position);
  const role: CollabMemberRole = def ? def.role : 'member';
  if (candidate.kind === 'persona') {
    return {
      participant_id: participantId,
      display_name: displayName,
      kind: 'persona_agent',
      role,
      binding: { endpoint_kind: 'persona_conversation', conversation_id: candidate.session }
    };
  }
  if (candidate.kind === 'ensemble') {
    return {
      participant_id: participantId,
      display_name: displayName,
      kind: 'personal_agent',
      role,
      binding: { endpoint_kind: 'ensemble_relay', conversation_id: candidate.session }
    };
  }
  return {
    participant_id: participantId,
    display_name: displayName,
    kind: 'coding_agent',
    role,
    binding: {
      endpoint_kind: 'coding_a2a',
      agent_ref: { machine: candidate.machine, session: candidate.session }
    }
  };
}

export function splitCollabLateReplies(messages: readonly CollabMessage[]): CollabLateReplySplit {
  const shown: CollabMessage[] = [];
  const late: CollabMessage[] = [];
  for (const m of messages) {
    if (m.returned_after_takeover) late.push(m);
    else shown.push(m);
  }
  return { shown, late };
}

export function mentionableCollabMembers(members: readonly CollabMember[]): CollabMember[] {
  return members.filter((m: CollabMember) => m.kind !== 'human' && m.role !== 'observer');
}

export function extractCollabMentions(text: string, members: readonly CollabMember[]): CollabMention[] {
  const names = new Map<string, string>();
  for (const m of mentionableCollabMembers(members)) {
    names.set(m.participant_id, m.display_name);
  }
  const found: CollabMention[] = [];
  const seen = new Set<string>();
  const re = /(^|[^\w@])@([\w-]+)/g;
  let match = re.exec(text || '');
  while (match) {
    const id = match[2];
    const name = names.get(id);
    if (name !== undefined && !seen.has(id)) {
      seen.add(id);
      found.push({ user_id: id, name });
    }
    match = re.exec(text || '');
  }
  return found;
}

/** Keeps private Ensemble conversation IDs out of rendered group member names. */
export function safeCollabMemberLabel(member: CollabMember | undefined, fallbackAgentLabel: string): string {
  if (!member) return fallbackAgentLabel;
  if (member.binding.endpoint_kind !== 'ensemble_relay') return member.display_name || fallbackAgentLabel;
  const name = (member.display_name || '').trim();
  const id = (member.binding.conversation_id || '').trim();
  if (!name || (id && name.includes(id))) return fallbackAgentLabel;
  return name;
}

export function collabRunStatusLabelKey(status: string): string {
  const clean = (status || '').trim();
  if (!KNOWN_RUN_STATUSES.includes(clean)) return 'collab_run_unknown';
  if (clean === 'aborted') return 'collab_run_stopped';
  return 'collab_run_' + clean;
}

export function collabDispatchFailureKey(stopReason: string | undefined): string {
  switch ((stopReason || '').trim()) {
    case 'dispatch_denied':
      return 'collab_dispatch_denied';
    case 'dispatch_failed':
      return 'collab_dispatch_failed';
    case 'dispatch_interrupted':
      return 'collab_dispatch_interrupted';
    default:
      return '';
  }
}

/** Matches an in-person `collab_send` owner permission card against the active turn permit. */
export function isCollabTurnApprovalCard(
  rawInteraction: Record<string, Object> | undefined | null,
  run: CollabRun | undefined
): boolean {
  const turn = run?.active_turn;
  if (!run || !turn || run.status !== 'running') return false;
  const rec = asRec(rawInteraction);
  if (!rec) return false;
  if (asStr(rec, 'kind') !== 'permission' ||
    asStr(rec, 'tool_name') !== 'collab_send' ||
    rec['private'] !== true ||
    !!asStr(rec, 'mirror_of') ||
    rec['outward_write'] !== true ||
    asStr(rec, 'decision_class') !== 'in_person' ||
    asStr(rec, 'machine_id') !== '' ||
    asStr(rec, 'session_id') !== '') {
    return false;
  }
  const inputObj = asRec(rec['tool_input']);
  const permit = asRec(inputObj?.['permit']);
  if (!permit) return false;
  return asStr(permit, 'group_id') === run.group_id &&
    asStr(permit, 'run_id') === run.id &&
    asStr(permit, 'turn_id') === turn.turn_id &&
    asInt(permit, 'epoch', -1) === turn.epoch &&
    asStr(permit, 'speaker_id') === turn.speaker_id;
}

export function collabGroupPath(groupId: string): string {
  return COLLAB_GROUPS_PATH + '/' + encodeURIComponent(groupId);
}

export function collabRunActionPath(
  groupId: string,
  runId: string,
  action: 'pause' | 'stop' | 'summary'
): string {
  return collabGroupPath(groupId) + '/runs/' + encodeURIComponent(runId) + '/' + action;
}

export function collabGroupActionPath(groupId: string, action: 'takeover' | 'roundtable'): string {
  return collabGroupPath(groupId) + '/' + action;
}

export function collabMessageActionPath(
  groupId: string,
  messageId: string,
  action: 'annotations' | 'request-revision' | 'relay'
): string {
  return collabGroupPath(groupId) + '/messages/' + encodeURIComponent(messageId) + '/' + action;
}

export function collabLarkPendingReviewCount(setting: CollabLarkSetting | undefined): number {
  if (!setting) return 0;
  const reqCount = setting.requests ? setting.requests.length : 0;
  let sumCount = 0;
  if (setting.bindings) {
    for (const b of setting.bindings) {
      if (b.summary && b.summary.id) sumCount += 1;
    }
  }
  return reqCount + sumCount;
}
