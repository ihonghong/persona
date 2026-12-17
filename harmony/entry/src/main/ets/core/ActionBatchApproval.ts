/**
 * Pure domain protocol helpers for approving an exact batch of personal Lark messages once (#33796).
 *
 * Aligns with `server/internal/proto/action_batch.go`,
 * `server/internal/assistant/actionbatchhost/host.go`, and `server/internal/proto/larksent.go`.
 * Zero ArkUI or `@kit.*` imports so Node host tests and ArkTS can import directly.
 */

export const PROPOSE_EXTERNAL_ACTIONS_TOOL: string = 'propose_external_actions';
export const ACTION_BATCH_MAX_ITEMS: number = 8;
export const ACTION_BATCH_MAX_DISPLAY_CHARS: number = 12000;

export interface ActionBatchDisplayItem {
  readonly index: number;
  readonly headerLine: string;
  readonly detailLines: string[];
  readonly rawBlock: string;
}

export interface ActionBatchCardView {
  readonly isActionBatch: boolean;
  readonly summaryHeader: string;
  readonly items: ActionBatchDisplayItem[];
  readonly itemCount: number;
  readonly expiresAt: string;
  readonly expiresAtMs: number;
  readonly expired: boolean;
  readonly remainingMs: number;
  readonly fullSummary: string;
}

export interface ActionBatchCountdown {
  readonly key: string;
  readonly minutes: number;
  readonly seconds: number;
}

export interface ActionBatchSentReceipt {
  readonly interactionId: string;
  readonly batchItem: number;
  readonly account: string;
  readonly command: string;
  readonly method: string;
  readonly path: string;
  readonly text: string;
  readonly messageRef: string;
}

const NUMBERED_ITEM_RE: RegExp = /^(\d+)\.\s+([\s\S]*)$/;

function asRec(value: Object | undefined | null): Record<string, Object> {
  if (value === undefined || value === null || typeof value !== 'object' || Array.isArray(value)) {
    return {};
  }
  return value as Record<string, Object>;
}

function readString(rec: Record<string, Object>, key: string): string {
  const val = rec[key];
  return typeof val === 'string' ? (val as string) : '';
}

function unwrapRawInteraction(raw: Record<string, Object> | undefined | null): Record<string, Object> {
  const root = asRec(raw);
  const nested = asRec(root['interaction']);
  return Object.keys(nested).length > 0 ? nested : root;
}

/** True only when an interaction is an app-authenticated `propose_external_actions` owner proposal. */
export function isActionBatchProposalInteraction(raw: Record<string, Object> | undefined | null): boolean {
  const ix = unwrapRawInteraction(raw);
  return readString(ix, 'kind').trim() === 'permission' &&
    readString(ix, 'tool_name').trim() === PROPOSE_EXTERNAL_ACTIONS_TOOL &&
    ix['owner_proposal'] === true;
}

function padTwoDigits(n: number): string {
  return n < 10 ? '0' + String(n) : String(n);
}

/** Formats an RFC3339 batch `expires_at` timestamp cleanly as `YYYY-MM-DD HH:MM UTC` (falling back to trimmed raw input). */
export function formatActionBatchExpiresLabel(expiresAtIso: string): string {
  const clean = (expiresAtIso || '').trim();
  if (!clean) return '';
  const ms = Date.parse(clean);
  if (!Number.isFinite(ms)) return clean;
  const d = new Date(ms);
  return String(d.getUTCFullYear()) + '-' +
    padTwoDigits(d.getUTCMonth() + 1) + '-' +
    padTwoDigits(d.getUTCDate()) + ' ' +
    padTwoDigits(d.getUTCHours()) + ':' +
    padTwoDigits(d.getUTCMinutes()) + ' UTC';
}

/** True only when an explicit RFC3339 expires_at timestamp is finite and has been reached or passed. */
export function isActionBatchExpired(expiresAtIso: string, nowMs: number = Date.now()): boolean {
  const clean = (expiresAtIso || '').trim();
  if (!clean) return false;
  const expiresMs = Date.parse(clean);
  return Number.isFinite(expiresMs) && nowMs >= expiresMs;
}

export function formatActionBatchRemainingLabel(remainingMs: number): ActionBatchCountdown {
  if (!Number.isFinite(remainingMs) || remainingMs <= 0) {
    return { key: 'action_batch_expired_badge', minutes: 0, seconds: 0 };
  }
  const totalSeconds = Math.max(0, Math.ceil(remainingMs / 1000));
  const minutes = Math.floor(totalSeconds / 60);
  const seconds = totalSeconds % 60;
  return {
    key: 'action_batch_countdown',
    minutes,
    seconds
  };
}

/** Parses server-rendered exact batch summary into un-truncated item cards preserving account, target, reply context, and quoted body. */
export function parseActionBatchSummary(
  summary: string,
  expiresAtIso: string,
  nowMs: number = Date.now()
): ActionBatchCardView {
  const normalized = (summary || '').replace(/\r\n?/g, '\n').trim();
  const paragraphs = normalized ? normalized.split(/\n\s*\n/) : [];
  let summaryHeader = '';
  const items: ActionBatchDisplayItem[] = [];

  for (let i = 0; i < paragraphs.length; i += 1) {
    const block = paragraphs[i].trim();
    if (!block) continue;
    const match = NUMBERED_ITEM_RE.exec(block);
    if (!match) {
      if (!summaryHeader && items.length === 0) {
        summaryHeader = block;
      } else if (items.length > 0) {
        const last = items[items.length - 1];
        const combinedDetails = last.detailLines.concat(block.split('\n').map((line: string) => line.trim()).filter((line: string) => line.length > 0));
        items[items.length - 1] = {
          index: last.index,
          headerLine: last.headerLine,
          detailLines: combinedDetails,
          rawBlock: last.rawBlock + '\n\n' + block
        };
      }
      continue;
    }
    const parsedIndex = Math.max(1, parseInt(match[1], 10));
    const blockLines = block.split('\n');
    const firstLine = (blockLines[0] || '').trim();
    const restLines = blockLines.slice(1).map((line: string) => line.trimEnd()).filter((line: string) => line.length > 0);
    items.push({
      index: parsedIndex,
      headerLine: firstLine,
      detailLines: restLines,
      rawBlock: block
    });
  }

  const cleanExpiresAt = (expiresAtIso || '').trim();
  const parsedExpiresMs = cleanExpiresAt ? Date.parse(cleanExpiresAt) : Number.NaN;
  const expiresAtMs = Number.isFinite(parsedExpiresMs) ? parsedExpiresMs : 0;
  const expired = Number.isFinite(parsedExpiresMs) && nowMs >= parsedExpiresMs;
  const remainingMs = Number.isFinite(parsedExpiresMs) ? Math.max(0, parsedExpiresMs - nowMs) : 0;

  return {
    isActionBatch: true,
    summaryHeader,
    items,
    itemCount: items.length,
    expiresAt: cleanExpiresAt,
    expiresAtMs,
    expired,
    remainingMs,
    fullSummary: normalized
  };
}

/** Builds a clean single-use resolution payload without `always`, `edited_text`, `selected_sender`, `action`, `answers`, or `values`. */
export function buildActionBatchResolvePayload(allow: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['allow'] = allow === true;
  return payload;
}

/** Parses `lark.sent` audit receipt attribution emitted for an approved batch item. */
export function parseLarkSentBatchReceipt(raw: Record<string, Object> | undefined | null): ActionBatchSentReceipt | undefined {
  const rec = asRec(raw);
  const letThrough = asRec(rec['let_through']);
  const batchItemRaw = letThrough['batch_item'];
  const batchItem = typeof batchItemRaw === 'number' && Number.isFinite(batchItemRaw as number)
    ? Math.trunc(batchItemRaw as number)
    : 0;
  const interactionId = readString(letThrough, 'interaction_id').trim();
  if (batchItem < 1 || !interactionId) return undefined;
  return {
    interactionId,
    batchItem,
    account: readString(rec, 'account').trim(),
    command: readString(rec, 'command').trim(),
    method: readString(rec, 'method').trim(),
    path: readString(rec, 'path').trim(),
    text: readString(rec, 'text'),
    messageRef: readString(rec, 'message_ref').trim()
  };
}
