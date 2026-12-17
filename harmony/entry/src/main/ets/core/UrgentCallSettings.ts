/**
 * Pure TypeScript Urgent Call Settings helpers aligned with
 * `apple/Persona/Calls/UrgentCallWire.swift`,
 * `apple/Persona/Views/Settings/UrgentCallSettingsView.swift`,
 * `web/src/views/settings/UrgentCallRingSettings.tsx`, and
 * `server/internal/assistant/urgentcall/urgent_call.go`.
 * Zero ArkUI dependencies so host `node --test` suites can import directly.
 */

export const BUILTIN_URGENT_RULE_IDS: readonly string[] = ['money_loss', 'harm', 'agent_disaster'];
export const URGENT_CAP_MIN = 1;
export const URGENT_CAP_MAX = 10;
export const URGENT_CAP_DEFAULT = 3;
export const URGENT_RETRY_MIN = 1;
export const URGENT_RETRY_MAX = 30;
export const URGENT_RETRY_DEFAULT = 3;
export const URGENT_RULES_MAX = 20;
export const URGENT_RULE_TEXT_MAX = 200;
export const URGENT_RULE_ID_MAX = 40;
export const URGENT_TRIGGER_ONCALL = 'oncall';
export const URGENT_ONCALL_PUSH_WINDOW_MIN = 2;
export const URGENT_ONCALL_PUSH_WINDOW_DEFAULT = 3;
export const URGENT_ONCALL_PUSH_WINDOW_MAX = 5;
export const URGENT_TRUSTED_LIST_MAX = 32;
export const URGENT_TRUSTED_ENTRY_MAX = 80;
export const URGENT_CALL_UNDO_TIGHTEN_PATH = '/api/v1/assistant/urgent-call/undo-tighten';

export interface UrgentCallRule {
  readonly id: string;
  readonly text?: string;
  readonly builtin?: boolean;
  readonly disabled?: boolean;
}

export interface UrgentQuietHours {
  readonly start: string;
  readonly end: string;
}

export interface UrgentCallTriggerConfig {
  readonly enabled: boolean;
  readonly push_window_minutes: number;
  readonly min_severity: string;
  readonly trusted_senders: string[];
  readonly trusted_chats: string[];
  readonly rawUnknown?: Record<string, Object>;
}

export interface UrgentCallAutoTighten {
  readonly id: string;
  readonly rule_id: string;
  readonly change: string;
  readonly applied_at: string;
  readonly previous_min_severity?: string;
  readonly current_min_severity?: string;
  readonly previous_push_window_minutes?: number;
  readonly current_push_window_minutes?: number;
}

export interface OncallSourceCandidate {
  readonly app_id: string;
  readonly name: string;
  readonly chat_id?: string;
  readonly chat_name?: string;
  readonly last_seen?: string;
}

export interface UrgentCallSettings {
  readonly enabled: boolean;
  readonly rules: UrgentCallRule[];
  readonly daily_cap: number;
  readonly quiet: UrgentQuietHours | null;
  readonly retry_minutes: number;
  /** Present only when hub exposes `ring_computers`; omitted on older hubs so server keeps prior value. */
  readonly ring_computers?: boolean;
  /** Present only when hub exposes per-trigger config; preserved across saves (S8 preserves unknown keys). */
  readonly triggers?: Record<string, UrgentCallTriggerConfig>;
  readonly oncall_p0_break_quiet?: boolean;
  /** Read-only server-managed records of automatic rule tightenings (S7: never emitted in PUT payload). */
  readonly auto_tightenings?: UrgentCallAutoTighten[];
}

export interface UrgentCallSettingsAnswer {
  readonly settings: UrgentCallSettings;
  readonly builtin: string[];
  readonly today?: number;
  readonly can_write: boolean;
  readonly oncall_candidates?: OncallSourceCandidate[];
}

export interface UrgentCallValidation {
  readonly valid: boolean;
  readonly errorKey: string;
}

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function hasOwn(rec: Record<string, Object>, key: string): boolean {
  return Object.keys(rec).includes(key);
}

function readString(rec: Record<string, Object>, key: string, fallback: string = ''): string {
  const value = rec[key];
  return typeof value === 'string' ? value : fallback;
}

function readInt(rec: Record<string, Object>, key: string): number | undefined {
  const value = rec[key];
  if (typeof value !== 'number' || !Number.isFinite(value)) return undefined;
  return Math.trunc(value);
}

export function runeSlice(value: string, maxRunes: number): string {
  if (maxRunes <= 0 || !value) return '';
  const runes = Array.from(value);
  return runes.length <= maxRunes ? value : runes.slice(0, maxRunes).join('');
}

export function runeLength(value: string): number {
  return value ? Array.from(value).length : 0;
}

/**
 * Returns the whitespace-collapsed Unicode scalar length before 200-char clipping,
 * so editors can highlight over-limit drafts accurately.
 */
export function collapsedRuleLength(text: string): number {
  const collapsed = text.trim().replace(/\s+/g, ' ');
  return runeLength(collapsed);
}

/**
 * Normalizes an urgent-call rule text: collapses whitespace runs into single spaces, trims,
 * and caps to `URGENT_RULE_TEXT_MAX` Unicode code points.
 */
export function normalizeRuleText(text: string): string {
  const collapsed = text.trim().replace(/\s+/g, ' ');
  return runeSlice(collapsed, URGENT_RULE_TEXT_MAX);
}

/**
 * Validates strict 24-hour `HH:MM` clock strings (`00:00`..`23:59`).
 */
export function isValidClockHHMM(value: string): boolean {
  return /^([01]\d|2[0-3]):[0-5]\d$/.test(value);
}

/**
 * Validates urgent-call quiet hours: `null` is valid (off), otherwise both `start` and `end`
 * must be valid `HH:MM` strings and `start !== end`.
 */
export function isValidQuietHours(quiet: UrgentQuietHours | null | undefined): boolean {
  if (quiet === null || quiet === undefined) return true;
  return isValidClockHHMM(quiet.start) && isValidClockHHMM(quiet.end) && quiet.start !== quiet.end;
}

export function clockToMinutes(clock: string): number {
  if (!isValidClockHHMM(clock)) return 0;
  const parts = clock.split(':');
  return Number(parts[0]) * 60 + Number(parts[1]);
}

export function minutesToClock(totalMinutes: number): string {
  const normalized = ((Math.trunc(totalMinutes) % 1440) + 1440) % 1440;
  const hour = String(Math.floor(normalized / 60)).padStart(2, '0');
  const minute = String(normalized % 60).padStart(2, '0');
  return hour + ':' + minute;
}

function parseStringList(rawList: Object | undefined): string[] {
  if (!Array.isArray(rawList)) return [];
  const entries: string[] = [];
  for (const item of rawList as Object[]) {
    if (typeof item === 'string') {
      const clean = (item as string).trim();
      if (clean && !entries.includes(clean)) entries.push(clean);
    }
  }
  return entries;
}

function parseTriggerConfig(key: string, rawCfg: Object | undefined): UrgentCallTriggerConfig | undefined {
  if (!rawCfg || typeof rawCfg !== 'object' || Array.isArray(rawCfg)) return undefined;
  const rec = asRecord(rawCfg);
  if (key !== URGENT_TRIGGER_ONCALL) {
    return {
      enabled: rec['enabled'] === true,
      push_window_minutes: readInt(rec, 'push_window_minutes') ?? URGENT_ONCALL_PUSH_WINDOW_DEFAULT,
      min_severity: readString(rec, 'min_severity').trim(),
      trusted_senders: parseStringList(rec['trusted_senders']),
      trusted_chats: parseStringList(rec['trusted_chats']),
      rawUnknown: rec
    };
  }
  const rawWin = readInt(rec, 'push_window_minutes');
  const win = rawWin !== undefined && rawWin >= URGENT_ONCALL_PUSH_WINDOW_MIN && rawWin <= URGENT_ONCALL_PUSH_WINDOW_MAX
    ? rawWin
    : URGENT_ONCALL_PUSH_WINDOW_DEFAULT;
  const rawSev = readString(rec, 'min_severity').trim().toUpperCase();
  const sev = rawSev === 'P0' || rawSev === 'P1' ? rawSev : 'P1';
  return {
    enabled: rec['enabled'] === true,
    push_window_minutes: win,
    min_severity: sev,
    trusted_senders: parseStringList(rec['trusted_senders']),
    trusted_chats: parseStringList(rec['trusted_chats'])
  };
}

function parseAutoTightenList(rawList: Object | undefined): UrgentCallAutoTighten[] {
  if (!Array.isArray(rawList)) return [];
  const entries: UrgentCallAutoTighten[] = [];
  for (const item of rawList as Object[]) {
    if (!item || typeof item !== 'object' || Array.isArray(item)) continue;
    const rec = asRecord(item);
    const ruleId = readString(rec, 'rule_id').trim();
    const change = readString(rec, 'change').trim();
    if (!ruleId && !change) continue;
    entries.push({
      id: readString(rec, 'id').trim(),
      rule_id: ruleId,
      change: change,
      applied_at: readString(rec, 'applied_at').trim(),
      previous_min_severity: readString(rec, 'previous_min_severity').trim() || undefined,
      current_min_severity: readString(rec, 'current_min_severity').trim() || undefined,
      previous_push_window_minutes: readInt(rec, 'previous_push_window_minutes'),
      current_push_window_minutes: readInt(rec, 'current_push_window_minutes')
    });
  }
  return entries;
}

function parseOncallCandidates(rawList: Object | undefined): OncallSourceCandidate[] {
  if (!Array.isArray(rawList)) return [];
  const entries: OncallSourceCandidate[] = [];
  for (const item of rawList as Object[]) {
    if (!item || typeof item !== 'object' || Array.isArray(item)) continue;
    const rec = asRecord(item);
    const appId = readString(rec, 'app_id').trim() || readString(rec, 'sender_app').trim() || readString(rec, 'id').trim();
    const name = readString(rec, 'name').trim() || readString(rec, 'sender_name').trim() || appId;
    if (!appId && !name) continue;
    entries.push({
      app_id: appId,
      name: name,
      chat_id: readString(rec, 'chat_id').trim() || undefined,
      chat_name: readString(rec, 'chat_name').trim() || undefined,
      last_seen: readString(rec, 'last_seen').trim() || undefined
    });
  }
  return entries;
}

function parseRule(rawRule: Object | undefined | null): UrgentCallRule | undefined {
  const rec = asRecord(rawRule);
  const id = readString(rec, 'id').trim();
  if (!id) return undefined;
  const text = normalizeRuleText(readString(rec, 'text'));
  const builtin = BUILTIN_URGENT_RULE_IDS.includes(id) || rec['builtin'] === true;
  const disabled = rec['disabled'] === true;
  if (disabled) {
    if (text && builtin) return { id, text, builtin: true, disabled: true };
    if (text) return { id, text, builtin: false, disabled: true };
    if (builtin) return { id, builtin: true, disabled: true };
    return { id, builtin: false, disabled: true };
  }
  if (text && builtin) return { id, text, builtin: true };
  if (text) return { id, text, builtin: false };
  if (builtin) return { id, builtin: true };
  return { id, builtin: false };
}

/**
 * Parses `GET` or `PUT /api/v1/assistant/urgent-call` response JSON.
 */
export function parseUrgentCallSettingsAnswer(raw: Object | undefined | null): UrgentCallSettingsAnswer | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const rec = asRecord(raw);
  const settingsRaw = rec['settings'];
  if (!settingsRaw || typeof settingsRaw !== 'object' || Array.isArray(settingsRaw)) return undefined;
  const setRec = asRecord(settingsRaw);

  const rules: UrgentCallRule[] = [];
  const rawRules = setRec['rules'];
  if (Array.isArray(rawRules)) {
    for (const item of rawRules as Object[]) {
      const parsed = parseRule(item);
      if (parsed) rules.push(parsed);
    }
  }

  const rawCap = readInt(setRec, 'daily_cap');
  const dailyCap = rawCap !== undefined && rawCap >= URGENT_CAP_MIN && rawCap <= URGENT_CAP_MAX
    ? rawCap
    : URGENT_CAP_DEFAULT;

  const rawRetry = readInt(setRec, 'retry_minutes');
  const retryMinutes = rawRetry !== undefined && rawRetry >= URGENT_RETRY_MIN && rawRetry <= URGENT_RETRY_MAX
    ? rawRetry
    : URGENT_RETRY_DEFAULT;

  let quiet: UrgentQuietHours | null = null;
  const rawQuiet = setRec['quiet'];
  if (rawQuiet && typeof rawQuiet === 'object' && !Array.isArray(rawQuiet)) {
    const qRec = asRecord(rawQuiet);
    const start = readString(qRec, 'start').trim();
    const end = readString(qRec, 'end').trim();
    if (isValidClockHHMM(start) && isValidClockHHMM(end) && start !== end) {
      quiet = { start, end };
    }
  }

  const hasRingComputers = hasOwn(setRec, 'ring_computers') && typeof setRec['ring_computers'] === 'boolean';
  const rawTriggers = setRec['triggers'];
  let triggers: Record<string, UrgentCallTriggerConfig> | undefined = undefined;
  if (rawTriggers && typeof rawTriggers === 'object' && !Array.isArray(rawTriggers)) {
    const trigRec = asRecord(rawTriggers);
    const parsedTriggers: Record<string, UrgentCallTriggerConfig> = {};
    let hasAnyTrigger = false;
    for (const key of Object.keys(trigRec)) {
      const cfg = parseTriggerConfig(key, trigRec[key]);
      if (cfg) {
        parsedTriggers[key] = cfg;
        hasAnyTrigger = true;
      }
    }
    if (hasAnyTrigger) triggers = parsedTriggers;
  }
  const p0BreakQuiet = hasOwn(setRec, 'oncall_p0_break_quiet') && typeof setRec['oncall_p0_break_quiet'] === 'boolean'
    ? (setRec['oncall_p0_break_quiet'] === true)
    : undefined;
  const hasAutoTightenings = hasOwn(setRec, 'auto_tightenings') && Array.isArray(setRec['auto_tightenings']);
  const autoTightenings = hasAutoTightenings ? parseAutoTightenList(setRec['auto_tightenings']) : undefined;

  const settings: UrgentCallSettings = {
    enabled: setRec['enabled'] === true,
    rules,
    daily_cap: dailyCap,
    quiet,
    retry_minutes: retryMinutes,
    ring_computers: hasRingComputers ? (setRec['ring_computers'] === true) : undefined,
    triggers: triggers,
    oncall_p0_break_quiet: p0BreakQuiet,
    auto_tightenings: autoTightenings
  };

  const builtin: string[] = [];
  if (Array.isArray(rec['builtin'])) {
    for (const item of rec['builtin'] as Object[]) {
      if (typeof item === 'string' && item.trim()) builtin.push(item.trim());
    }
  }
  const finalBuiltin = builtin.length ? builtin : BUILTIN_URGENT_RULE_IDS.slice();

  const rawToday = readInt(rec, 'today');
  const today = rawToday !== undefined ? Math.max(0, rawToday) : undefined;
  const canWrite = hasOwn(rec, 'can_write') ? rec['can_write'] !== false : true;
  const hasCandidates = hasOwn(rec, 'oncall_candidates') && Array.isArray(rec['oncall_candidates']);
  const oncallCandidates = hasCandidates ? parseOncallCandidates(rec['oncall_candidates']) : undefined;

  return {
    settings,
    builtin: finalBuiltin,
    today,
    can_write: canWrite,
    oncall_candidates: oncallCandidates
  };
}

/**
 * Serializes `UrgentCallSettings` for `PUT /api/v1/assistant/urgent-call`,
 * preserving `retry_minutes`, `ring_computers`, `rule.disabled`, `triggers` (including unknown keys S8),
 * and `oncall_p0_break_quiet`, while omitting read-only `auto_tightenings` (server S7).
 */
export function serializeUrgentCallSettings(settings: UrgentCallSettings): Record<string, Object> {
  const serializedRules: Record<string, Object>[] = settings.rules.map((rule: UrgentCallRule): Record<string, Object> => {
    const row: Record<string, Object> = {};
    row['id'] = rule.id;
    if (rule.text) row['text'] = rule.text;
    if (rule.builtin !== undefined) row['builtin'] = rule.builtin;
    if (rule.disabled === true) row['disabled'] = true;
    return row;
  });

  const payload: Record<string, Object> = {};
  payload['enabled'] = settings.enabled === true;
  payload['rules'] = serializedRules;
  payload['daily_cap'] = settings.daily_cap;
  if (settings.quiet) {
    const q: Record<string, Object> = {};
    q['start'] = settings.quiet.start;
    q['end'] = settings.quiet.end;
    payload['quiet'] = q;
  } else {
    const nullHolder = JSON.parse('{"quiet":null}') as Record<string, Object>;
    payload['quiet'] = nullHolder['quiet'];
  }
  payload['retry_minutes'] = settings.retry_minutes;
  if (typeof settings.ring_computers === 'boolean') {
    payload['ring_computers'] = settings.ring_computers;
  }
  if (settings.triggers) {
    const trigPayload: Record<string, Object> = {};
    for (const key of Object.keys(settings.triggers)) {
      const cfg = settings.triggers[key];
      if (!cfg) continue;
      if (key !== URGENT_TRIGGER_ONCALL && cfg.rawUnknown) {
        trigPayload[key] = cfg.rawUnknown;
      } else {
        const entry: Record<string, Object> = {};
        entry['enabled'] = cfg.enabled === true;
        entry['push_window_minutes'] = cfg.push_window_minutes;
        entry['min_severity'] = cfg.min_severity;
        entry['trusted_senders'] = cfg.trusted_senders.slice();
        entry['trusted_chats'] = cfg.trusted_chats.slice();
        trigPayload[key] = entry;
      }
    }
    payload['triggers'] = trigPayload;
  }
  if (typeof settings.oncall_p0_break_quiet === 'boolean') {
    payload['oncall_p0_break_quiet'] = settings.oncall_p0_break_quiet;
  }
  return payload;
}

export function missingBuiltinRuleIds(rules: readonly UrgentCallRule[]): string[] {
  return BUILTIN_URGENT_RULE_IDS.filter((id: string): boolean => !rules.some((r: UrgentCallRule) => r.id === id));
}

function copyWithRules(settings: UrgentCallSettings, rules: UrgentCallRule[]): UrgentCallSettings {
  return {
    enabled: settings.enabled,
    rules,
    daily_cap: settings.daily_cap,
    quiet: settings.quiet,
    retry_minutes: settings.retry_minutes,
    ring_computers: settings.ring_computers,
    triggers: settings.triggers,
    oncall_p0_break_quiet: settings.oncall_p0_break_quiet,
    auto_tightenings: settings.auto_tightenings
  };
}

/**
 * Restores all built-in rules in their default wording at the top while keeping custom rules,
 * matching `UrgentCallWire.swift:restoringBuiltins()`.
 */
export function restoreBuiltinRules(settings: UrgentCallSettings): UrgentCallSettings {
  const custom = settings.rules.filter((r: UrgentCallRule) => !BUILTIN_URGENT_RULE_IDS.includes(r.id));
  const builtins: UrgentCallRule[] = BUILTIN_URGENT_RULE_IDS.map((id: string): UrgentCallRule => ({
    id,
    builtin: true
  }));
  const combined = builtins.concat(custom).slice(0, URGENT_RULES_MAX);
  return copyWithRules(settings, combined);
}

export function newUrgentRuleId(existing: readonly UrgentCallRule[] = []): string {
  for (let attempt = 0; attempt < 16; attempt++) {
    const candidate = 'r_' + Math.floor(Math.random() * 0xffffff).toString(16).padStart(6, '0');
    if (!existing.some((r: UrgentCallRule) => r.id === candidate)) return candidate;
  }
  return 'r_' + Date.now().toString(36).slice(-6);
}

export function addUrgentRule(
  settings: UrgentCallSettings,
  rawText: string,
  explicitId?: string
): UrgentCallSettings {
  const text = normalizeRuleText(rawText);
  if (!text || settings.rules.length >= URGENT_RULES_MAX) return settings;
  const id = (explicitId || newUrgentRuleId(settings.rules)).trim();
  if (!id || settings.rules.some((r: UrgentCallRule) => r.id === id)) return settings;
  const builtin = BUILTIN_URGENT_RULE_IDS.includes(id);
  const next = settings.rules.concat([{ id, text, builtin }]);
  return copyWithRules(settings, next);
}

export function updateUrgentRule(
  settings: UrgentCallSettings,
  id: string,
  rawText: string
): UrgentCallSettings {
  const text = normalizeRuleText(rawText);
  if (!text) return settings;
  let changed = false;
  const next = settings.rules.map((rule: UrgentCallRule): UrgentCallRule => {
    if (rule.id !== id) return rule;
    changed = true;
    const builtin = BUILTIN_URGENT_RULE_IDS.includes(rule.id) || rule.builtin === true;
    if (rule.disabled === true) {
      return { id: rule.id, text, builtin, disabled: true };
    }
    return { id: rule.id, text, builtin };
  });
  return changed ? copyWithRules(settings, next) : settings;
}

export function removeUrgentRule(settings: UrgentCallSettings, id: string): UrgentCallSettings {
  const next = settings.rules.filter((rule: UrgentCallRule) => rule.id !== id);
  return next.length === settings.rules.length ? settings : copyWithRules(settings, next);
}

export function validateUrgentCallSettings(settings: UrgentCallSettings): UrgentCallValidation {
  if (!Number.isInteger(settings.daily_cap) || settings.daily_cap < URGENT_CAP_MIN || settings.daily_cap > URGENT_CAP_MAX) {
    return { valid: false, errorKey: 'urgent_call_error_cap' };
  }
  if (!Number.isInteger(settings.retry_minutes) || settings.retry_minutes < URGENT_RETRY_MIN || settings.retry_minutes > URGENT_RETRY_MAX) {
    return { valid: false, errorKey: 'urgent_call_error_retry' };
  }
  if (!isValidQuietHours(settings.quiet)) {
    return { valid: false, errorKey: 'urgent_call_error_quiet' };
  }
  if (settings.rules.length > URGENT_RULES_MAX) {
    return { valid: false, errorKey: 'urgent_call_error_too_many_rules' };
  }
  const seen = new Set<string>();
  for (const rule of settings.rules) {
    const id = rule.id.trim();
    if (!id || id.length > URGENT_RULE_ID_MAX || seen.has(id)) {
      return { valid: false, errorKey: 'urgent_call_error_rule' };
    }
    seen.add(id);
    const text = normalizeRuleText(rule.text || '');
    if (runeLength(text) > URGENT_RULE_TEXT_MAX) {
      return { valid: false, errorKey: 'urgent_call_error_rule_too_long' };
    }
    const isBuiltin = BUILTIN_URGENT_RULE_IDS.includes(id);
    if (!isBuiltin && !text) {
      return { valid: false, errorKey: 'urgent_call_error_rule' };
    }
  }
  const oncall = settings.triggers ? settings.triggers[URGENT_TRIGGER_ONCALL] : undefined;
  if (oncall) {
    if (!Number.isInteger(oncall.push_window_minutes) ||
      oncall.push_window_minutes < URGENT_ONCALL_PUSH_WINDOW_MIN ||
      oncall.push_window_minutes > URGENT_ONCALL_PUSH_WINDOW_MAX) {
      return { valid: false, errorKey: 'urgent_call_error_oncall_window' };
    }
    if (oncall.min_severity !== 'P0' && oncall.min_severity !== 'P1') {
      return { valid: false, errorKey: 'urgent_call_error_oncall_severity' };
    }
    if (oncall.trusted_senders.length > URGENT_TRUSTED_LIST_MAX ||
      oncall.trusted_chats.length > URGENT_TRUSTED_LIST_MAX) {
      return { valid: false, errorKey: 'urgent_call_error_oncall_list' };
    }
    for (const sender of oncall.trusted_senders) {
      const clean = sender.trim();
      if (!clean || runeLength(clean) > URGENT_TRUSTED_ENTRY_MAX || clean.startsWith('ou_')) {
        return { valid: false, errorKey: 'urgent_call_error_oncall_sender' };
      }
    }
    for (const chat of oncall.trusted_chats) {
      const clean = chat.trim();
      if (!clean || runeLength(clean) > URGENT_TRUSTED_ENTRY_MAX) {
        return { valid: false, errorKey: 'urgent_call_error_oncall_list' };
      }
    }
  }
  return { valid: true, errorKey: '' };
}

export function oncallTriggerOf(settings: UrgentCallSettings | undefined): UrgentCallTriggerConfig | undefined {
  if (!settings || !settings.triggers) return undefined;
  return settings.triggers[URGENT_TRIGGER_ONCALL];
}

export function oncallInactiveReasonKey(settings: UrgentCallSettings | undefined): string {
  const oncall = oncallTriggerOf(settings);
  if (!oncall) return '';
  if (!oncall.enabled) return 'urgent_call_oncall_inactive_disabled';
  if (oncall.trusted_senders.length === 0) return 'urgent_call_oncall_inactive_no_senders';
  return '';
}

export function buildUndoTightenBody(entryId: string = '', ruleId: string = ''): Record<string, Object> {
  const payload: Record<string, Object> = {};
  const cleanId = entryId.trim();
  const cleanRule = ruleId.trim();
  if (cleanId) payload['id'] = cleanId;
  if (cleanRule) payload['rule_id'] = cleanRule;
  return payload;
}
