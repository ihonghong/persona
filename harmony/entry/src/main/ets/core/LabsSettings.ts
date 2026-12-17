/**
 * Assistant-scoped Labs settings, task attention preferences,
 * optimistic-lock conflict detection, explicit `X-Persona-Manager` headers,
 * and `labs_seen` state helpers aligned with:
 * - `server/internal/assistant/profile.go`
 * - `server/internal/assistant/profile_write.go`
 * - `web/src/lib/settings/task-attention.ts`
 * - `web/src/lib/labs-seen.ts`
 *
 * Pure TypeScript with zero ArkUI imports so host tests can import directly.
 */

export type TodosV2AutoSeen = 'off' | 'subtasks' | 'all_autonomous';
export type VisualAnswersDensity = 'auto' | 'compact' | 'text_only';

export const LAB_ID_TIMELINE_HIGHLIGHTS: string = 'timeline_highlights';
export * from './CollabGroups.ts';
export const LAB_ID_INTELLIGENT_UI_V1: string = 'intelligent_ui_v1';
export const LAB_ID_OWNER_WORDS_TRIAGE: string = 'owner_words_triage_enabled';
export const LAB_ID_VERIFY_DRAWER: string = 'verify_drawer';
export const VERIFY_DRAWER_STORAGE_KEY: string = 'persona.labs.verify_drawer';
export const LAB_ID_SIDEBAR_DERIVED_NAV: string = 'sidebar-derived-nav';
export const SIDEBAR_DERIVED_NAV_STORAGE_KEY: string = 'persona.labs.sidebar_derived_nav';
export const WORKSPACE_NAMING_VERSION: string = 'workspace-naming/v1';
export const TODOS_V2_MANAGER_HEADER: string = 'X-Persona-Manager';

export const TODOS_V2_AUTO_SEEN_OPTIONS: readonly TodosV2AutoSeen[] = ['off', 'subtasks', 'all_autonomous'];
export const VISUAL_ANSWERS_DENSITY_OPTIONS: readonly VisualAnswersDensity[] = ['auto', 'compact', 'text_only'];
export const TODOS_V2_PENDING_REVIEW_SLA_OPTIONS: readonly number[] = [0, 12, 24, 48];
export const TODOS_V2_CAN_WAIT_SLA_OPTIONS: readonly number[] = [0, 24, 48, 72];
export const TODOS_V2_DIGEST_WINDOW_OPTIONS: readonly number[] = [0, 30, 60, 120];

export interface TodosV2QuietHoursRange {
  readonly start: string;
  readonly end: string;
}

export interface ResolvedTodosV2AttentionPrefs {
  readonly todos_v2_auto_seen: TodosV2AutoSeen;
  readonly todos_v2_pending_review_sla_hours: number;
  readonly todos_v2_can_wait_sla_hours: number;
  readonly todos_v2_fold_children: boolean;
  readonly todos_v2_quiet_hours: string;
  readonly todos_v2_digest_window_minutes: number;
}

export interface TodosV2AttentionPrefsPatch {
  readonly todos_v2_auto_seen?: TodosV2AutoSeen;
  readonly todos_v2_pending_review_sla_hours?: number;
  readonly todos_v2_can_wait_sla_hours?: number;
  readonly todos_v2_fold_children?: boolean;
  readonly todos_v2_quiet_hours?: string;
  readonly todos_v2_digest_window_minutes?: number;
}

const QUIET_HOURS_RE: RegExp = /^([01]\d|2[0-3]):([0-5]\d)-([01]\d|2[0-3]):([0-5]\d)$/;

export function defaultTodosV2AttentionPrefs(): ResolvedTodosV2AttentionPrefs {
  return {
    todos_v2_auto_seen: 'all_autonomous',
    todos_v2_pending_review_sla_hours: 24,
    todos_v2_can_wait_sla_hours: 48,
    todos_v2_fold_children: true,
    todos_v2_quiet_hours: '',
    todos_v2_digest_window_minutes: 0
  };
}

export function isValidTodosV2QuietHours(raw: string): boolean {
  if (raw === '') return true;
  const match = QUIET_HOURS_RE.exec(raw);
  if (!match) return false;
  return `${match[1]}:${match[2]}` !== `${match[3]}:${match[4]}`;
}

export function parseTodosV2QuietHours(raw: string): TodosV2QuietHoursRange | null {
  const trimmed = (raw || '').trim();
  if (!trimmed || !isValidTodosV2QuietHours(trimmed)) return null;
  const match = QUIET_HOURS_RE.exec(trimmed);
  if (!match) return null;
  return { start: `${match[1]}:${match[2]}`, end: `${match[3]}:${match[4]}` };
}

export function resolveTodosV2AttentionPrefs(
  raw: Record<string, Object> | undefined,
  previous?: ResolvedTodosV2AttentionPrefs
): ResolvedTodosV2AttentionPrefs {
  const base = previous || defaultTodosV2AttentionPrefs();
  if (!raw) return base;

  const autoRaw = raw['todos_v2_auto_seen'];
  const autoSeen: TodosV2AutoSeen = typeof autoRaw === 'string' &&
    (TODOS_V2_AUTO_SEEN_OPTIONS as readonly string[]).includes(autoRaw)
    ? (autoRaw as TodosV2AutoSeen)
    : base.todos_v2_auto_seen;

  const pendingRaw = raw['todos_v2_pending_review_sla_hours'];
  const pendingReview = typeof pendingRaw === 'number' && Number.isInteger(pendingRaw) &&
    TODOS_V2_PENDING_REVIEW_SLA_OPTIONS.includes(pendingRaw)
    ? pendingRaw
    : base.todos_v2_pending_review_sla_hours;

  const canWaitRaw = raw['todos_v2_can_wait_sla_hours'];
  const canWait = typeof canWaitRaw === 'number' && Number.isInteger(canWaitRaw) &&
    TODOS_V2_CAN_WAIT_SLA_OPTIONS.includes(canWaitRaw)
    ? canWaitRaw
    : base.todos_v2_can_wait_sla_hours;

  const foldRaw = raw['todos_v2_fold_children'];
  const foldChildren = typeof foldRaw === 'boolean' ? foldRaw : base.todos_v2_fold_children;

  const quietRaw = raw['todos_v2_quiet_hours'];
  const quietHours = typeof quietRaw === 'string' && isValidTodosV2QuietHours(quietRaw.trim())
    ? quietRaw.trim()
    : base.todos_v2_quiet_hours;

  const digestRaw = raw['todos_v2_digest_window_minutes'];
  const digestWindow = typeof digestRaw === 'number' && Number.isInteger(digestRaw) &&
    TODOS_V2_DIGEST_WINDOW_OPTIONS.includes(digestRaw)
    ? digestRaw
    : base.todos_v2_digest_window_minutes;

  return {
    todos_v2_auto_seen: autoSeen,
    todos_v2_pending_review_sla_hours: pendingReview,
    todos_v2_can_wait_sla_hours: canWait,
    todos_v2_fold_children: foldChildren,
    todos_v2_quiet_hours: quietHours,
    todos_v2_digest_window_minutes: digestWindow
  };
}

export function isTimelineHighlightsSupported(raw: Record<string, Object> | undefined): boolean {
  if (!raw) return false;
  return typeof raw['timeline_highlights'] === 'boolean';
}

/**
 * Assistant Labs `timeline_highlights` defaults to `false` when omitted by older hubs.
 */
export function resolveTimelineHighlightsEnabled(raw: Record<string, Object> | undefined, fallback: boolean = false): boolean {
  if (!raw) return fallback;
  const flag = raw['timeline_highlights'];
  if (typeof flag === 'boolean') return flag;
  return fallback;
}

export function buildTimelineHighlightsTogglePayload(value: boolean, expected: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['timeline_highlights'] = value;
  payload['expected_timeline_highlights'] = expected;
  return payload;
}

/** A full snapshot without the field is an older hub. Events may carry a partial patch. */
export function collaborationRolesFlag(
  raw: Record<string, Object>, fullSnapshot: boolean, previous: boolean | null
): boolean | null {
  const flag = raw['collaboration_roles'];
  if (typeof flag === 'boolean') return flag;
  return fullSnapshot ? null : previous;
}

export function buildCollaborationRolesTogglePayload(value: boolean, expected: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['collaboration_roles'] = value;
  payload['expected_collaboration_roles'] = expected;
  return payload;
}

export function isIntelligentUIV1Supported(raw: Record<string, Object> | undefined): boolean {
  if (!raw) return false;
  return typeof raw['intelligent_ui_v1'] === 'boolean';
}

/**
 * Assistant Labs `intelligent_ui_v1` defaults to `false` when omitted by older hubs,
 * keeping existing visual containers unchanged until opted in.
 */
export function resolveIntelligentUIV1Enabled(raw: Record<string, Object> | undefined, fallback: boolean = false): boolean {
  if (!raw) return fallback;
  const flag = raw['intelligent_ui_v1'];
  if (typeof flag === 'boolean') return flag;
  return fallback;
}

export function buildIntelligentUIV1TogglePayload(value: boolean, expected: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['intelligent_ui_v1'] = value;
  payload['expected_intelligent_ui_v1'] = expected;
  return payload;
}

export function isVisualAnswersDensitySupported(raw: Record<string, Object> | undefined): boolean {
  if (!raw) return false;
  const val = raw['visual_answers_density'];
  return typeof val === 'string' && (VISUAL_ANSWERS_DENSITY_OPTIONS as readonly string[]).includes(val);
}

/**
 * Assistant `visual_answers_density` defaults to `'auto'` when omitted or unknown.
 */
export function resolveVisualAnswersDensity(
  raw: Record<string, Object> | undefined,
  fallback: VisualAnswersDensity = 'auto'
): VisualAnswersDensity {
  if (!raw) return fallback;
  const val = raw['visual_answers_density'];
  if (typeof val === 'string' && (VISUAL_ANSWERS_DENSITY_OPTIONS as readonly string[]).includes(val)) {
    return val as VisualAnswersDensity;
  }
  return fallback;
}

export function buildVisualAnswersDensityPayload(
  value: VisualAnswersDensity,
  expected: VisualAnswersDensity
): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['visual_answers_density'] = value;
  payload['expected_visual_answers_density'] = expected;
  return payload;
}

export function buildTodosV2AttentionPatchPayload(patch: TodosV2AttentionPrefsPatch): Record<string, Object> {
  const payload: Record<string, Object> = {};
  if (patch.todos_v2_auto_seen !== undefined &&
    (TODOS_V2_AUTO_SEEN_OPTIONS as readonly string[]).includes(patch.todos_v2_auto_seen)) {
    payload['todos_v2_auto_seen'] = patch.todos_v2_auto_seen;
  }
  if (patch.todos_v2_pending_review_sla_hours !== undefined &&
    TODOS_V2_PENDING_REVIEW_SLA_OPTIONS.includes(patch.todos_v2_pending_review_sla_hours)) {
    payload['todos_v2_pending_review_sla_hours'] = patch.todos_v2_pending_review_sla_hours;
  }
  if (patch.todos_v2_can_wait_sla_hours !== undefined &&
    TODOS_V2_CAN_WAIT_SLA_OPTIONS.includes(patch.todos_v2_can_wait_sla_hours)) {
    payload['todos_v2_can_wait_sla_hours'] = patch.todos_v2_can_wait_sla_hours;
  }
  if (patch.todos_v2_fold_children !== undefined) {
    payload['todos_v2_fold_children'] = patch.todos_v2_fold_children;
  }
  if (patch.todos_v2_quiet_hours !== undefined) {
    const trimmed = patch.todos_v2_quiet_hours.trim();
    if (isValidTodosV2QuietHours(trimmed)) {
      payload['todos_v2_quiet_hours'] = trimmed;
    }
  }
  if (patch.todos_v2_digest_window_minutes !== undefined &&
    TODOS_V2_DIGEST_WINDOW_OPTIONS.includes(patch.todos_v2_digest_window_minutes)) {
    payload['todos_v2_digest_window_minutes'] = patch.todos_v2_digest_window_minutes;
  }
  return payload;
}

export function managerHeader(managerId: string): Record<string, string> {
  const clean = (managerId || '').trim();
  const headers: Record<string, string> = {};
  if (clean) headers[TODOS_V2_MANAGER_HEADER] = clean;
  return headers;
}

export function isConfigurationConflict(status: number, code: string = ''): boolean {
  return status === 409 || code.trim() === 'configuration_conflict';
}

export function parseLabsSeen(raw: Record<string, Object> | undefined): string[] | null {
  if (!raw) return null;
  const list = raw['labs_seen'];
  if (!Array.isArray(list)) return null;
  const out: string[] = [];
  for (const entry of list as Object[]) {
    if (typeof entry === 'string') {
      const id = entry.trim();
      if (id && !out.includes(id)) out.push(id);
    }
  }
  return out;
}

export function mergeLabsSeenIds(existing: readonly string[], additions: readonly string[]): string[] {
  const merged: string[] = [];
  for (const id of existing) {
    const clean = (id || '').trim();
    if (clean && !merged.includes(clean)) merged.push(clean);
  }
  for (const id of additions) {
    const clean = (id || '').trim();
    if (clean && !merged.includes(clean)) merged.push(clean);
  }
  return merged;
}

export function missingLabsSeenIds(seen: readonly string[] | null, visible: readonly string[]): string[] {
  const known = seen || [];
  const missing: string[] = [];
  for (const id of visible) {
    const clean = (id || '').trim();
    if (clean && !known.includes(clean) && !missing.includes(clean)) missing.push(clean);
  }
  return missing;
}

export function buildLabsSeenPayload(ids: readonly string[]): Record<string, Object> {
  const clean: string[] = [];
  for (const id of ids) {
    const trimmed = (id || '').trim();
    if (trimmed && !clean.includes(trimmed)) clean.push(trimmed);
  }
  const payload: Record<string, Object> = {};
  payload['labs_seen'] = clean;
  return payload;
}

export function assistantProfilePathForManager(managerId: string): string {
  const clean = (managerId || '').trim();
  return '/api/v1/assistant' + (clean ? '?manager=' + encodeURIComponent(clean) : '');
}

export function isOwnerWordsTriageSupported(raw: Record<string, Object> | undefined): boolean {
  if (!raw) return false;
  return typeof raw['owner_words_triage_enabled'] === 'boolean';
}

/** Module-owned `owner_words_triage_enabled` defaults to `false` when omitted or disabled. */
export function resolveOwnerWordsTriageEnabled(raw: Record<string, Object> | undefined, fallback: boolean = false): boolean {
  if (!raw) return fallback;
  const flag = raw['owner_words_triage_enabled'];
  if (typeof flag === 'boolean') return flag;
  return fallback;
}

export function buildOwnerWordsTriageTogglePayload(value: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['owner_words_triage_enabled'] = value;
  return payload;
}

const verifyDrawerListeners: Set<(enabled: boolean) => void> = new Set();

export function subscribeVerifyDrawerChange(listener: (enabled: boolean) => void): () => void {
  verifyDrawerListeners.add(listener);
  return (): void => {
    verifyDrawerListeners.delete(listener);
  };
}

export function notifyVerifyDrawerChange(enabled: boolean): void {
  verifyDrawerListeners.forEach((listener: (enabled: boolean) => void) => {
    try {
      listener(enabled);
    } catch (_) {}
  });
}

export function parseVerifyDrawerEnabled(raw: string): boolean {
  const clean = (raw || '').trim().toLowerCase();
  return clean === '1' || clean === 'true';
}

export function serializeVerifyDrawerEnabled(enabled: boolean): string {
  return enabled ? '1' : '0';
}

export function visualAnswersDensityLabelKey(density: VisualAnswersDensity): string {
  return 'labs_visual_answers_density_' + density;
}

// ── Orchestration Policy (#25505, two tiers since #29028), Manual Read (#7517), Repos & Skills (#25481/#25512) ──

/** The two tiers a client offers: Conservative (`guided`, the default) and Autonomous (`autonomous`). */
export type OrchestrationPolicyTier = 'guided' | 'autonomous';
export const ORCHESTRATION_POLICY_TIERS: readonly OrchestrationPolicyTier[] = ['guided', 'autonomous'];
/** Retired by #29028. An older hub may still report it; it is parsed and shown as Conservative, never offered or written. */
export const LEGACY_ORCHESTRATION_MODEL_LED = 'model_led';
/** `orchestration_policy_notice` when the hub moved a stored or written `model_led` to `guided` (#29028). */
export const MODEL_LED_RETIRED_NOTICE = 'model_led_retired';

export function isKnownOrchestrationPolicy(raw: string | undefined | null): boolean {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  return clean === LEGACY_ORCHESTRATION_MODEL_LED || (ORCHESTRATION_POLICY_TIERS as readonly string[]).includes(clean);
}

/** The tier to show for a reported policy: `autonomous` stays Autonomous; `guided` and the retired `model_led` are Conservative. */
export function displayedOrchestrationPolicy(raw: string | undefined | null): OrchestrationPolicyTier {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  return clean === 'autonomous' ? 'autonomous' : 'guided';
}

export function orchestrationPolicyTitleKey(tier: string): string {
  return (tier || '').trim() === 'autonomous' ? 'orchestration_policy_autonomous' : 'orchestration_policy_guided';
}

export function orchestrationPolicyDescKey(tier: string): string {
  return (tier || '').trim() === 'autonomous' ? 'orchestration_policy_desc_autonomous' : 'orchestration_policy_desc_guided';
}

export function requiresAutonomousConfirmation(targetTier: string): boolean {
  return (targetTier || '').trim() === 'autonomous';
}

/**
 * Whether tapping `target` writes anything. The selected tier does nothing, except that an older hub still on the
 * retired `model_led` (shown as Conservative) can be moved to `guided` by tapping Conservative.
 */
export function orchestrationTierChangeNeeded(reported: string | undefined | null, target: OrchestrationPolicyTier): boolean {
  const clean = typeof reported === 'string' ? reported.trim() : '';
  return clean !== target;
}

export function buildOrchestrationPolicyPayload(
  targetTier: OrchestrationPolicyTier,
  confirmAutonomous: boolean = false
): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['orchestration_policy'] = targetTier;
  if (targetTier === 'autonomous' && confirmAutonomous) {
    payload['confirm_autonomous'] = true;
  }
  return payload;
}

/** True when the hub's reply says a stored or written `model_led` became `guided`, so the page tells the owner once. */
export function hasModelLedRetiredNotice(raw: Record<string, Object> | null | undefined): boolean {
  return !!raw && typeof raw['orchestration_policy_notice'] === 'string' &&
    (raw['orchestration_policy_notice'] as string).trim() === MODEL_LED_RETIRED_NOTICE;
}

/**
 * The three prompt-slimming switches the hub keeps as their own settings (#29028). The hub reports each one's
 * effective value: under Autonomous it is on (the tier turns them on without rewriting what was saved), otherwise
 * what was saved. An older hub leaves them out, and the rows stay hidden.
 */
export const PROMPT_SLIM_FIELDS: readonly string[] = ['prompt_runtime_slim', 'prompt_context_dedup', 'prompt_worker_slim'];

export interface PromptSlimRow {
  readonly field: string;
  readonly on: boolean;
  /** Under Autonomous a switch the hub reports on is read-only. A hub from before #29028 may let a saved `false`
   *  win under Autonomous: that switch stays editable, because there what is saved is what applies. */
  readonly locked: boolean;
}

export function promptSlimRows(raw: Record<string, Object> | null | undefined): PromptSlimRow[] {
  if (!raw) return [];
  const autonomous = displayedOrchestrationPolicy(typeof raw['orchestration_policy'] === 'string'
    ? raw['orchestration_policy'] as string : '') === 'autonomous';
  const rows: PromptSlimRow[] = [];
  for (const field of PROMPT_SLIM_FIELDS) {
    const value = raw[field];
    if (typeof value !== 'boolean') continue;
    rows.push({ field, on: value, locked: autonomous && value });
  }
  return rows;
}

export function promptSlimLabelKey(field: string): string {
  return 'orchestration_' + field;
}

export function promptSlimHintKey(field: string): string {
  return 'orchestration_' + field + '_hint';
}

export function buildPromptSlimPayload(field: string, on: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload[field] = on === true;
  return payload;
}

export function isAutonomousConfirmationRequiredError(status: number, code: string = ''): boolean {
  return status === 400 && (code || '').trim() === 'autonomous_confirmation_required';
}

function asRec(raw: Object | null | undefined): Record<string, Object> | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  return raw as Record<string, Object>;
}

function recStr(rec: Record<string, Object> | null, key: string): string {
  if (!rec) return '';
  const val = rec[key];
  if (typeof val === 'string') return val.trim();
  if (typeof val === 'number' || typeof val === 'boolean') return String(val);
  return '';
}

function recInt(rec: Record<string, Object> | null, key: string): number {
  if (!rec) return 0;
  const val = rec[key];
  return typeof val === 'number' && Number.isFinite(val) ? Math.trunc(val) : 0;
}

function recBool(rec: Record<string, Object> | null, key: string): boolean {
  return !!rec && rec[key] === true;
}

function recStrArray(rec: Record<string, Object> | null, key: string): string[] {
  if (!rec || !Array.isArray(rec[key])) return [];
  const out: string[] = [];
  for (const item of rec[key] as Object[]) {
    if (typeof item === 'string' && item.trim()) out.push(item.trim());
  }
  return out;
}

export interface ReadSettingsState {
  readonly manual: boolean;
  readonly can_write: boolean;
}

export function parseReadSettingsResponse(raw: Record<string, Object> | null | undefined): ReadSettingsState {
  const obj = asRec(raw);
  return {
    manual: recBool(obj, 'manual'),
    can_write: recBool(obj, 'can_write')
  };
}

export function buildReadSettingsUpdatePayload(manual: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['manual'] = manual;
  return payload;
}

// ── Repositories Catalog Models & Helpers (#25481, #25512) ──

export interface RepositoryCatalogItem {
  readonly id: string;
  readonly provider: string;
  readonly instance_url: string;
  readonly path: string;
  readonly canonical_url: string;
  readonly name: string;
  readonly aliases: string[];
  readonly purpose: string;
  readonly clone_url: string;
  readonly provider_name: string;
  readonly task_workflow: string;
  readonly agent_check_url: string;
  readonly verification_status: string;
  readonly verified_at: string;
}

export interface RepositoryProviderInfo {
  readonly id: string;
  readonly name: string;
  readonly builtin: boolean;
  readonly state: string;
  readonly source_kind: string;
}

export interface RepositoryCatalogState {
  readonly manager: string;
  readonly catalog_revision: number;
  readonly repositories: RepositoryCatalogItem[];
  readonly supports_repository_references: boolean;
}

export interface RepositoryPreviewResult {
  readonly manager: string;
  readonly provider: string;
  readonly instance_url: string;
  readonly path: string;
  readonly canonical_url: string;
  readonly provider_name: string;
  readonly name: string;
  readonly agent_check_url: string;
}

export function parseRepositoryCatalogResponse(raw: Record<string, Object> | null | undefined): RepositoryCatalogState {
  const obj = asRec(raw);
  const rows = obj && Array.isArray(obj['repositories']) ? (obj['repositories'] as Object[]) : [];
  const repositories: RepositoryCatalogItem[] = [];
  for (const row of rows) {
    const r = asRec(row);
    const id = recStr(r, 'id');
    if (!r || !id) continue;
    repositories.push({
      id,
      provider: recStr(r, 'provider'),
      instance_url: recStr(r, 'instance_url'),
      path: recStr(r, 'path'),
      canonical_url: recStr(r, 'canonical_url'),
      name: recStr(r, 'name'),
      aliases: recStrArray(r, 'aliases'),
      purpose: recStr(r, 'purpose'),
      clone_url: recStr(r, 'clone_url'),
      provider_name: recStr(r, 'provider_name'),
      task_workflow: recStr(r, 'task_workflow'),
      agent_check_url: recStr(r, 'agent_check_url'),
      verification_status: recStr(r, 'verification_status'),
      verified_at: recStr(r, 'verified_at')
    });
  }
  return {
    manager: recStr(obj, 'manager'),
    catalog_revision: recInt(obj, 'catalog_revision'),
    repositories,
    supports_repository_references: recBool(obj, 'supports_repository_references')
  };
}

export function parseRepositoryProvidersResponse(raw: Record<string, Object> | null | undefined): RepositoryProviderInfo[] {
  const obj = asRec(raw);
  const rows = obj && Array.isArray(obj['providers']) ? (obj['providers'] as Object[]) : [];
  const out: RepositoryProviderInfo[] = [];
  for (const row of rows) {
    const p = asRec(row);
    const id = recStr(p, 'id');
    if (!p || !id) continue;
    out.push({
      id,
      name: recStr(p, 'name') || id,
      builtin: recBool(p, 'builtin'),
      state: recStr(p, 'state'),
      source_kind: recStr(p, 'source_kind')
    });
  }
  return out;
}

export function parseRepositoryPreviewResponse(raw: Record<string, Object> | null | undefined): RepositoryPreviewResult | undefined {
  const obj = asRec(raw);
  const identity = asRec(obj ? obj['identity'] : undefined);
  if (!obj || !identity) return undefined;
  return {
    manager: recStr(obj, 'manager'),
    provider: recStr(identity, 'provider'),
    instance_url: recStr(identity, 'instance_url'),
    path: recStr(identity, 'path'),
    canonical_url: recStr(identity, 'canonical_url'),
    provider_name: recStr(obj, 'provider_name'),
    name: recStr(obj, 'name'),
    agent_check_url: recStr(obj, 'agent_check_url')
  };
}

export function parseRepositoryAliases(raw: string): string[] {
  const parts = (raw || '').split(/[,\uFF0C\n]+/);
  const seen = new Set<string>();
  const out: string[] = [];
  for (const part of parts) {
    const trimmed = part.trim();
    if (trimmed && !seen.has(trimmed)) {
      seen.add(trimmed);
      out.push(trimmed);
    }
  }
  return out;
}

export function repositoryVerificationBadgeKey(entry: RepositoryCatalogItem): string {
  const status = (entry.verification_status || '').trim().toLowerCase();
  if (status === 'verified') return 'repos_verified';
  if (status === 'unverified') return 'repos_unverified';
  if (status === 'reference' || entry.provider === 'reference') return 'repos_reference';
  if (entry.verified_at) return 'repos_verified';
  return '';
}

export function buildRepositorySavePayload(opts: {
  url: string;
  provider?: string;
  name?: string;
  aliases?: string;
  purpose?: string;
  workflow?: 'isolated' | 'shared_branch';
  saveAsReference?: boolean;
  isEditing?: boolean;
}): Record<string, Object> {
  const body: Record<string, Object> = {};
  body['url'] = (opts.url || '').trim();
  const cleanProvider = (opts.provider || '').trim();
  if (opts.saveAsReference) {
    body['save_mode'] = 'reference';
  } else if (cleanProvider && cleanProvider !== 'reference') {
    body['provider'] = cleanProvider;
  }
  const cleanName = (opts.name || '').trim();
  if (cleanName) body['name'] = cleanName;
  const aliases = parseRepositoryAliases(opts.aliases || '');
  if (aliases.length > 0) body['aliases'] = aliases;
  const cleanPurpose = (opts.purpose || '').trim();
  if (cleanPurpose) body['purpose'] = cleanPurpose;
  if (opts.workflow === 'shared_branch') {
    body['task_workflow'] = 'shared_branch';
  } else if (opts.isEditing) {
    body['task_workflow'] = 'isolated';
  }
  return body;
}

// ── Skills Catalog & ZIP Import Helpers (#25481, #25512) ──

export type SkillSourceBucket = 'workspace' | 'user' | 'builtin' | 'extension' | 'other';

export interface CLISkillItem {
  readonly id: string;
  readonly name: string;
  readonly description: string;
  readonly source: string;
  readonly bucket: SkillSourceBucket;
  readonly location: string;
}

export interface CLISkillCatalogResult {
  readonly catalog_version: number;
  readonly skills: CLISkillItem[];
  readonly complete: boolean;
}

export interface SharedSkillItem {
  readonly id: string;
  readonly name: string;
  readonly description: string;
  readonly source: string;
}

export interface SharedSkillsInventoryResult {
  readonly machine_id: string;
  readonly machine: string;
  readonly skills: SharedSkillItem[];
}

export interface SharedSkillImportResult {
  readonly environment: string;
  readonly machine: string;
  readonly status: string;
  readonly name: string;
  readonly description: string;
  readonly destination: string;
  readonly files: number;
  readonly bytes: number;
  readonly reference: string;
  readonly recovery: string;
}

export function classifySkillSource(raw: string): { readonly bucket: SkillSourceBucket; readonly location: string } {
  const trimmed = (raw || '').trim();
  const parts = trimmed.split(' · ');
  const head = (parts[0] || trimmed).trim().toLowerCase();
  const loc = parts.slice(1).join(' · ').trim();
  if (head === 'project' || head === 'repo' || head === 'workspace' || head.startsWith('project')) {
    return { bucket: 'workspace', location: loc };
  }
  if (head === 'user' || head === 'mine' || head === 'home') {
    return { bucket: 'user', location: loc };
  }
  if (head === 'extension' || head === 'plugin') {
    return { bucket: 'extension', location: loc };
  }
  if (head === 'builtin' || head === 'built-in' || head === 'system' || head === 'admin') {
    return { bucket: 'builtin', location: loc };
  }
  return { bucket: 'other', location: loc };
}

export function parseCLISkillCatalogResponse(raw: Record<string, Object> | null | undefined): CLISkillCatalogResult {
  const obj = asRec(raw);
  const rows = obj && Array.isArray(obj['skills']) ? (obj['skills'] as Object[]) : [];
  const skills: CLISkillItem[] = [];
  for (let i = 0; i < rows.length; i++) {
    const s = asRec(rows[i]);
    if (!s) continue;
    const name = recStr(s, 'name') || recStr(s, 'id');
    const id = recStr(s, 'id') || (name + ':' + String(i));
    if (!name) continue;
    const src = recStr(s, 'source');
    const classified = classifySkillSource(src);
    skills.push({
      id,
      name,
      description: recStr(s, 'description'),
      source: src,
      bucket: classified.bucket,
      location: classified.location
    });
  }
  return {
    catalog_version: recInt(obj, 'catalog_version'),
    skills,
    complete: recBool(obj, 'complete')
  };
}

export function parseSharedSkillsInventoryResponse(raw: Record<string, Object> | null | undefined): SharedSkillsInventoryResult {
  const obj = asRec(raw);
  const rows = obj && Array.isArray(obj['skills']) ? (obj['skills'] as Object[]) : [];
  const skills: SharedSkillItem[] = [];
  for (let i = 0; i < rows.length; i++) {
    const s = asRec(rows[i]);
    if (!s) continue;
    const name = recStr(s, 'name') || recStr(s, 'id');
    const id = recStr(s, 'id') || (name + ':' + String(i));
    if (!name) continue;
    skills.push({
      id,
      name,
      description: recStr(s, 'description'),
      source: recStr(s, 'source')
    });
  }
  return {
    machine_id: recStr(obj, 'machine_id'),
    machine: recStr(obj, 'machine'),
    skills
  };
}

export function parseSharedSkillImportResult(raw: Record<string, Object> | null | undefined): SharedSkillImportResult | undefined {
  const obj = asRec(raw);
  if (!obj) return undefined;
  return {
    environment: recStr(obj, 'environment'),
    machine: recStr(obj, 'machine'),
    status: recStr(obj, 'status'),
    name: recStr(obj, 'name'),
    description: recStr(obj, 'description'),
    destination: recStr(obj, 'destination'),
    files: recInt(obj, 'files'),
    bytes: recInt(obj, 'bytes'),
    reference: recStr(obj, 'reference'),
    recovery: recStr(obj, 'recovery')
  };
}

export const MAX_SKILL_IMPORT_ZIP_BYTES: number = 4 * 1024 * 1024;

/** Exact JSON contract for `POST /api/v1/skills/import` (`skillImportInput` with `DisallowUnknownFields`). */
export function buildSkillImportPreviewPayload(archiveBase64: string): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['op'] = 'preview';
  payload['archive'] = archiveBase64;
  return payload;
}

export function buildSkillImportInstallPayload(
  reference: string,
  archiveBase64: string,
  environment: string = ''
): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['op'] = 'install';
  payload['reference'] = reference;
  payload['archive'] = archiveBase64;
  const cleanEnv = (environment || '').trim();
  if (cleanEnv) payload['environment'] = cleanEnv;
  return payload;
}

export function buildSkillImportRefOpPayload(
  op: 'cancel' | 'undo',
  reference: string,
  environment: string = ''
): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['op'] = op;
  payload['reference'] = reference;
  const cleanEnv = (environment || '').trim();
  if (cleanEnv) payload['environment'] = cleanEnv;
  return payload;
}

// ── Derived Sidebar Navigation & Todo Lineage Labs Gate (#25967) and Unified Workspace Settings (#25975) ──

let sidebarDerivedNavState: boolean = false;
const sidebarDerivedNavListeners: Set<(enabled: boolean) => void> = new Set();

export function parseSidebarDerivedNavEnabled(raw: string | undefined | null): boolean {
  const clean = (raw || '').trim().toLowerCase();
  return clean === '1' || clean === 'true';
}

export function serializeSidebarDerivedNavEnabled(enabled: boolean): string {
  return enabled ? '1' : '0';
}

export function isSidebarDerivedNavEnabled(): boolean {
  return sidebarDerivedNavState;
}

export function setSidebarDerivedNavEnabled(enabled: boolean): void {
  const next = enabled === true;
  sidebarDerivedNavState = next;
  sidebarDerivedNavListeners.forEach((listener: (val: boolean) => void) => {
    try {
      listener(next);
    } catch (_) {}
  });
}

export function subscribeSidebarDerivedNav(listener: (enabled: boolean) => void): () => void {
  sidebarDerivedNavListeners.add(listener);
  return (): void => {
    sidebarDerivedNavListeners.delete(listener);
  };
}

export function resetSidebarDerivedNavForTests(): void {
  sidebarDerivedNavState = false;
  sidebarDerivedNavListeners.clear();
}

export interface SidebarDerivedNavFieldDescriptor {
  readonly id: string;
  readonly kind: 'toggle';
  readonly defaultValue: boolean;
  readonly titleKey: string;
  readonly descriptionKey: string;
}

export interface SidebarDerivedNavDocument {
  readonly schema_version: string;
  readonly id: string;
  readonly field: string;
  readonly defaultValue: boolean;
  readonly value: boolean;
  readonly titleKey: string;
  readonly descriptionKey: string;
  readonly scopeKey: string;
  readonly activationKey: string;
  readonly rollbackKey: string;
}

export function buildSidebarDerivedNavDocument(enabled: boolean): SidebarDerivedNavDocument {
  return {
    schema_version: 'configuration/v1',
    id: LAB_ID_SIDEBAR_DERIVED_NAV,
    field: 'derived_nav',
    defaultValue: false,
    value: enabled === true,
    titleKey: 'labs_sidebar_derived_nav_title',
    descriptionKey: 'labs_sidebar_derived_nav_hint',
    scopeKey: 'labs_scope_this_device',
    activationKey: 'labs_sidebar_derived_nav_activation',
    rollbackKey: 'labs_sidebar_derived_nav_rollback'
  };
}

export interface WorkspaceNamingManagerInfo {
  readonly manager?: string;
  readonly workspace_naming_version?: string;
}

/**
 * Shows unified Workspace Naming inside Assistant / Persona settings when the active manager
 * matches `WORKSPACE_NAMING_VERSION` (`#25975`), independent of task-workspace module flags.
 */
export function shouldShowWorkspaceNamingSection(
  info: WorkspaceNamingManagerInfo | undefined | null,
  activeManager: string
): boolean {
  if (!info) return false;
  const infoMgr = (info.manager || '').trim();
  const targetMgr = (activeManager || '').trim();
  if (!infoMgr || infoMgr !== targetMgr) return false;
  return (info.workspace_naming_version || '').trim() === WORKSPACE_NAMING_VERSION;
}

/** Returns unified Task Workspace summary wording (`#25975`: direction notes & task notifications, without split workspace naming). */
export function resolveTaskWorkspaceSettingsHintKey(workspaceModuleActive: boolean): string {
  return workspaceModuleActive ? 'assistant_task_workspace_moved_hint' : 'assistant_task_workspace_enable_hint';
}

export interface LegacySettingsRedirect {
  readonly tab: string;
  readonly anchor: string;
}

/** Maps legacy `?tab=task-workspace#workspace-naming|workspace-preference` redirects onto unified Persona settings (`#25975`). */
export function resolveLegacySettingsRedirect(tab: string, anchor: string): LegacySettingsRedirect | null {
  const cleanTab = (tab || '').trim();
  const cleanAnchor = (anchor || '').trim().replace(/^#/, '');
  if (cleanTab === 'task-workspace' && (cleanAnchor === 'workspace-naming' || cleanAnchor === 'workspace-preference')) {
    return { tab: 'persona', anchor: cleanAnchor };
  }
  return null;
}

/** Resolves Harmony settings route strings (including legacy `task-workspace#workspace-*` links) via `resolveLegacySettingsRedirect`. */
export function resolveSettingsRouteTarget(rawPage: string): string {
  const clean = (rawPage || '').trim();
  if (!clean) return clean;
  const hashIndex = clean.indexOf('#');
  const queryTab = clean.startsWith('?tab=') ? clean.slice(5) : clean;
  const tabPart = hashIndex >= 0 ? queryTab.slice(0, queryTab.indexOf('#')) : queryTab;
  const anchorPart = hashIndex >= 0 ? clean.slice(hashIndex + 1) : '';
  const redirect = resolveLegacySettingsRedirect(tabPart, anchorPart);
  if (redirect && redirect.tab === 'persona') return 'assistant';
  return clean;
}

