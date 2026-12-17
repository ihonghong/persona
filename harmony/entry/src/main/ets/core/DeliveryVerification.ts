/**
 * Pure domain helpers for reading structured task `delivery_verification` checks and Hub GitHub auth status.
 *
 * Aligns with `web/src/lib/delivery-verification.ts` and `web/src/lib/useDeliveryGateAuthStatus.ts` (#33647, #33714).
 * Zero ArkUI or `@kit.*` imports so Node host tests and ArkTS can import directly.
 */

export type DeliveryCheckKind = 'pr' | 'gate' | 'commit' | string;
export type DeliveryCheckStatus = 'verified' | 'mismatch' | 'unverified' | string;

export interface DeliveryCheck {
  readonly kind: DeliveryCheckKind;
  readonly status: DeliveryCheckStatus;
  readonly summary: string;
  readonly reason?: string;
  readonly subject?: string;
  readonly repository?: string;
  readonly url?: string;
  readonly source?: string;
  readonly pr_state?: string;
  readonly gate_state?: string;
  readonly observed_at?: string;
}

export interface DeliveryVerification {
  readonly schema_version?: number;
  readonly checked_at?: string;
  readonly binding?: string;
  readonly checks?: DeliveryCheck[];
}

export interface PRAuthReadFailure {
  readonly checks: DeliveryCheck[];
  readonly urls: string[];
  readonly summary?: string;
  readonly checkedAt?: string;
}

export type NormalizedGitHubAuthState = 'ready' | 'missing' | 'error';

export interface NormalizedGitHubAuthStatus {
  readonly state: NormalizedGitHubAuthState;
  readonly reason?: string;
  readonly checked_at?: string;
}

export interface DeliveryVerificationCheckHolder {
  readonly verdict?: string;
  readonly at?: string;
  readonly delivery_verification?: DeliveryVerification;
}

export interface DeliveryVerificationSupervision {
  readonly check?: DeliveryVerificationCheckHolder;
  readonly reviews?: readonly DeliveryVerificationCheckHolder[];
}

export interface DeliveryVerificationTaskLike {
  readonly done_at?: string;
  readonly cancelled_at?: string;
  readonly phase?: string;
  readonly delivery_gate?: string;
  readonly check?: DeliveryVerificationCheckHolder;
  readonly supervision?: DeliveryVerificationSupervision;
  readonly delivery_verification?: DeliveryVerification;
}

export const DELIVERY_GATE_MODES: readonly string[] = ['off', 'merged', 'live'];
export const GITHUB_CONNECTOR_AUTH_PATH: string = '/api/v1/connectors/github/auth';

export const GITHUB_AUTH_MISSING_REASONS: readonly string[] = [
  'auth_missing',
  'authentication_missing',
  'authentication_unavailable',
  'auth_required',
  'authentication_required',
  'not_logged_in',
  'not_signed_in',
  'pr_auth_missing',
  'pr_authentication_missing',
  'pr_auth_unavailable',
  'github_auth_missing',
  'github_authentication_missing',
  'github_auth_unavailable',
  'github_authentication_unavailable',
  'github_auth_required',
  'github_authentication_required',
  'github_not_logged_in',
  'github_not_signed_in',
  'github_token_missing',
  'github_credentials_missing'
];

// i18n-ignore: canonical server GitHub authentication failure message matcher
const GITHUB_AUTH_MISSING_SUMMARY: RegExp = /github\b.{0,32}(?:auth(?:entication)?|token|credential|unconfigured|not\s+configured|sign[- ]?in|login)|(?:missing|no|without|unavailable|lack(?:s|ing)?)\b.{0,24}github\b.{0,24}(?:auth(?:entication)?|token|credential)|github\s*(?:认证|鉴权|授权|令牌)|(?:缺少|未配置|无可用).{0,12}github/i;
// i18n-ignore: canonical server generic authentication missing message matcher
const AUTH_MISSING_SUMMARY: RegExp = /authentication unavailable|not logged in|not signed in|authentication required|credentials? (?:are )?(?:missing|unavailable)|(?:missing|no) (?:authentication|credentials?)|token (?:is )?(?:missing|unavailable)|认证不可用|未登录|缺少认证|未配置认证/i;
const GITHUB_PR_REF: RegExp = /(?:^|\/\/)(?:www\.)?github\.com(?::\d+)?(?:[/?#]|$)/i;

function asRecord(value: Object | undefined | null): Record<string, Object> | undefined {
  if (value === undefined || value === null || typeof value !== 'object' || Array.isArray(value)) {
    return undefined;
  }
  return value as Record<string, Object>;
}

function cleanString(value: Object | undefined | null): string | undefined {
  if (typeof value !== 'string') return undefined;
  const trimmed = (value as string).trim();
  return trimmed ? trimmed : undefined;
}

function parseTimestamp(at: string | undefined): number {
  if (!at) return Number.NaN;
  return Date.parse(at);
}

/** Validates an untrusted wire payload into a DeliveryVerification object, or returns undefined if absent/invalid. */
export function parseDeliveryVerification(raw: Object | undefined | null): DeliveryVerification | undefined {
  const obj = asRecord(raw);
  if (!obj || !Array.isArray(obj['checks'])) return undefined;
  const parsedChecks: DeliveryCheck[] = [];
  for (const entry of obj['checks'] as Object[]) {
    const c = asRecord(entry);
    if (!c) continue;
    const status = cleanString(c['status']);
    if (!status) continue;
    const kind = cleanString(c['kind']) || 'pr';
    const rawSummary = c['summary'];
    const summary = typeof rawSummary === 'string' ? (rawSummary as string).trim() : '';
    const check: DeliveryCheck = {
      kind,
      status,
      summary,
      reason: cleanString(c['reason']),
      subject: cleanString(c['subject']),
      repository: cleanString(c['repository']),
      url: cleanString(c['url']),
      source: cleanString(c['source']),
      pr_state: cleanString(c['pr_state']),
      gate_state: cleanString(c['gate_state']),
      observed_at: cleanString(c['observed_at'])
    };
    parsedChecks.push(check);
  }
  const checkedAt = cleanString(obj['checked_at']);
  const binding = cleanString(obj['binding']);
  const schemaRaw = obj['schema_version'];
  const schemaVersion = typeof schemaRaw === 'number' && Number.isFinite(schemaRaw as number)
    ? Math.trunc(schemaRaw as number)
    : undefined;
  return {
    schema_version: schemaVersion,
    checked_at: checkedAt,
    binding,
    checks: parsedChecks
  };
}

function pickFreshestDeliveryReport(candidates: readonly (DeliveryVerification | undefined)[]): DeliveryVerification | undefined {
  const valid: DeliveryVerification[] = [];
  for (const candidate of candidates) {
    if (candidate && Array.isArray(candidate.checks) && candidate.checks.length > 0) {
      valid.push(candidate);
    }
  }
  if (valid.length === 0) return undefined;
  let best = valid[0];
  let bestTime = parseTimestamp(best.checked_at);
  for (let i = 1; i < valid.length; i += 1) {
    const next = valid[i];
    const nextTime = parseTimestamp(next.checked_at);
    if (!Number.isNaN(nextTime) && (Number.isNaN(bestTime) || nextTime > bestTime)) {
      best = next;
      bestTime = nextTime;
    }
  }
  return best;
}

/** Extracts the active DeliveryVerification report directly from raw task and detail response objects. */
export function parseDeliveryVerificationFromTaskObject(
  taskObj: Record<string, Object> | undefined | null,
  rootObj?: Record<string, Object> | null
): DeliveryVerification | undefined {
  const candidates: (DeliveryVerification | undefined)[] = [];
  const collect = (holder: Record<string, Object> | undefined): void => {
    if (!holder) return;
    candidates.push(parseDeliveryVerification(holder['delivery_verification']));
    const checkObj = asRecord(holder['check']);
    if (checkObj) candidates.push(parseDeliveryVerification(checkObj['delivery_verification']));
    const supObj = asRecord(holder['supervision']);
    if (supObj) {
      const supCheck = asRecord(supObj['check']);
      if (supCheck) candidates.push(parseDeliveryVerification(supCheck['delivery_verification']));
      const reviews = supObj['reviews'];
      if (Array.isArray(reviews) && reviews.length > 0) {
        const lastReview = asRecord(reviews[reviews.length - 1] as Object);
        if (lastReview) candidates.push(parseDeliveryVerification(lastReview['delivery_verification']));
      }
    }
  };
  collect(taskObj || undefined);
  collect(rootObj || undefined);
  return pickFreshestDeliveryReport(candidates);
}

/** Selects the active DeliveryVerification report from supervision.check, task.check, or the latest supervision review. */
export function taskDeliveryVerification(
  task: DeliveryVerificationTaskLike | undefined | null
): DeliveryVerification | undefined {
  if (!task) return undefined;
  const reviews = task.supervision?.reviews;
  const latestReview = reviews && reviews.length > 0 ? reviews[reviews.length - 1] : undefined;
  return pickFreshestDeliveryReport([
    task.delivery_verification,
    task.supervision?.check?.delivery_verification,
    task.check?.delivery_verification,
    latestReview?.delivery_verification
  ]);
}

function isGitHubPRCheck(check: DeliveryCheck): boolean {
  const source = cleanString(check.source)?.toLowerCase() || '';
  if (source === 'gitlab') return false;
  if (source === 'github') return true;
  const refs = [check.url, check.subject, check.repository];
  for (const ref of refs) {
    if (ref && GITHUB_PR_REF.test(ref)) return true;
  }
  return false;
}

/** True only for a GitHub PR with an explicit authentication-missing reason or message. */
export function isPRAuthMissingCheck(check: DeliveryCheck | undefined | null): boolean {
  if (!check) return false;
  if (check.status !== 'unverified') return false;
  const kind = (check.kind || '').trim().toLowerCase();
  if (kind && kind !== 'pr') return false;
  if (!isGitHubPRCheck(check)) return false;
  const reason = (cleanString(check.reason) || '').toLowerCase();
  if (reason && GITHUB_AUTH_MISSING_REASONS.includes(reason)) return true;
  const summary = cleanString(check.summary) || '';
  return GITHUB_AUTH_MISSING_SUMMARY.test(summary) || AUTH_MISSING_SUMMARY.test(summary);
}

/** Extracts an active GitHub authentication failure while PR delivery verification is in effect. */
export function findPRAuthReadFailure(
  task: DeliveryVerificationTaskLike | undefined | null,
  assistantDeliveryGate?: string
): PRAuthReadFailure | null {
  if (!task) return null;
  if (task.done_at || task.cancelled_at || task.phase === 'done' || task.phase === 'cancelled') return null;
  const taskGate = cleanString(task.delivery_gate)?.toLowerCase();
  const activeGate = taskGate || cleanString(assistantDeliveryGate)?.toLowerCase() || '';
  if (activeGate === 'off') return null;
  const report = taskDeliveryVerification(task);
  if (!report || !report.checks || report.checks.length === 0) return null;
  const failed: DeliveryCheck[] = [];
  for (const check of report.checks) {
    if (isPRAuthMissingCheck(check)) failed.push(check);
  }
  if (failed.length === 0) return null;
  const urls: string[] = [];
  for (const check of failed) {
    const ref = cleanString(check.url) || cleanString(check.subject);
    if (ref && !urls.includes(ref)) urls.push(ref);
  }
  return {
    checks: failed,
    urls,
    summary: cleanString(failed[0].summary),
    checkedAt: cleanString(report.checked_at)
  };
}

/** Normalizes optional Hub github_auth_status; returns null for absent or unknown values so older Hubs degrade cleanly. */
export function parseGitHubAuthStatus(raw: Object | undefined | null): NormalizedGitHubAuthStatus | null {
  const obj = asRecord(raw);
  if (!obj) return null;
  const rawState = obj['state'];
  if (rawState !== 'ready' && rawState !== 'missing' && rawState !== 'error') return null;
  return {
    state: rawState as NormalizedGitHubAuthState,
    reason: cleanString(obj['reason']),
    checked_at: cleanString(obj['checked_at'])
  };
}

function connectorMissingRepoScope(rawMissing: Object | undefined): boolean {
  if (!Array.isArray(rawMissing)) return false;
  for (const item of rawMissing as Object[]) {
    const rec = asRecord(item);
    if (rec && cleanString(rec['scope']) === 'repo') return true;
  }
  return false;
}

/** Derives only certain states from the existing connector auth read; transient or unknown states stay hidden. */
export function githubAuthStatusFromConnector(raw: Object | undefined | null): NormalizedGitHubAuthStatus | null {
  const auth = asRecord(raw);
  if (!auth) return null;
  if (connectorMissingRepoScope(auth['missing'])) return { state: 'missing' };
  const source = cleanString(auth['source']);
  if (source === 'machine') {
    const targetMachine = cleanString(auth['machine']) || '';
    const rawMachines = Array.isArray(auth['machines']) ? (auth['machines'] as Object[]) : [];
    let selected: Record<string, Object> | undefined = undefined;
    for (const entry of rawMachines) {
      const m = asRecord(entry);
      if (m && cleanString(m['id']) === targetMachine) {
        selected = m;
        break;
      }
    }
    if (!selected) return { state: 'missing' };
    const state = cleanString(selected['state']);
    if (state === 'signed_in') {
      return { state: connectorMissingRepoScope(selected['missing']) ? 'missing' : 'ready' };
    }
    if (state === 'not_signed_in' || state === 'no_gh') return { state: 'missing' };
    return null;
  }
  if (source === 'device' && auth['scopes_known'] === true) return { state: 'ready' };
  return null;
}

/** Prefers Hub's `github_auth_status` projection on assistant profile; falls back to connector read on older Hubs. */
export function resolveEffectiveGitHubAuthStatus(
  assistantData: Record<string, Object> | undefined | null,
  fallback: NormalizedGitHubAuthStatus | null
): NormalizedGitHubAuthStatus | null {
  if (assistantData && Object.keys(assistantData).includes('github_auth_status')) {
    return parseGitHubAuthStatus(assistantData['github_auth_status']);
  }
  return fallback;
}

export function normalizeDeliveryGate(raw: string | undefined | null): string {
  const clean = typeof raw === 'string' ? raw.trim().toLowerCase() : '';
  return DELIVERY_GATE_MODES.includes(clean) ? clean : '';
}

export function deliveryGateLabelKey(gate: string): string {
  const normalized = normalizeDeliveryGate(gate);
  if (normalized === 'off') return 'delivery_gate_off';
  if (normalized === 'live') return 'delivery_gate_live';
  return 'delivery_gate_merged';
}

export function buildDeliveryGatePayload(gate: string): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['delivery_gate'] = gate;
  return payload;
}
