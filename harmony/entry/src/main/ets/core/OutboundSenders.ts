/**
 * Pure domain protocol helpers for outbound sender selection, editable approval text,
 * Inbox/Messaging `/senders` caching, mention sanitization, and `delivered == "unknown"` idempotency.
 *
 * Aligns with `server/internal/proto/interaction.go`, `web/src/views/chat/outbound-sender.tsx`,
 * `web/src/views/inbox/outbound-senders.ts`, `apple/Shared/OutboundSenders.swift`, and
 * `android/core/domain/.../OutboundSenderSelection.kt`.
 *
 * Zero ArkUI or platform dependencies so host `node --test` suites can import directly.
 */

import { draftSha256, normalizeDraftLineEndings } from './DraftSha256.ts';

export { draftSha256, normalizeDraftLineEndings };
export * from './ActionBatchApproval.ts';

export const SENDERS_TTL_MS: number = 30_000;
export const MAX_SENDERS_CACHE_ENTRIES: number = 100;
export const MAX_DENY_REASON_LENGTH: number = 4000;

export type OutboundIdentity = 'bot' | 'user' | string;
export type OutboundChatScope = 'group' | 'owner_dm' | 'bot_dm' | 'unknown' | '';

export interface SenderOption {
  readonly key: string;
  readonly label: string;
  readonly detail: string;
  readonly connector: string;
  readonly identity: string;
  readonly chatScope: string;
  readonly disabled: boolean;
  readonly available: boolean;
  readonly unavailableReason: string;
  readonly hint: string;
}

export interface OutboundSendersSnapshot {
  readonly options: readonly SenderOption[];
  readonly defaultSender: string;
}

export interface OutboundMention {
  readonly ref: string;
  readonly name: string;
}

export interface RawMentionInput {
  readonly ref?: string;
  readonly userId?: string;
  readonly user_id?: string;
  readonly name?: string;
}

export interface OutboundSenderState {
  readonly scopeKey: string;
  readonly options: readonly SenderOption[];
  readonly defaultKey: string;
  readonly selectedKey: string;
  readonly explicitKey: string;
  readonly loading: boolean;
  readonly loadFailed: boolean;
  readonly hasOptions: boolean;
  readonly hasEnabled: boolean;
  readonly selected: SenderOption | undefined;
  readonly effectiveSelected: SenderOption | undefined;
  readonly effectiveKey: string;
  readonly isSelectedDisabled: boolean;
  readonly needsExplicitPick: boolean;
  readonly allUnavailable: boolean;
  readonly canSend: boolean;
  readonly isPersonalIdentity: boolean;
  readonly unavailableReason: string;
  readonly hintText: string;
}

export interface PermissionAnsweredEcho {
  readonly outcomeKey: string;
  readonly senderLabel: string;
  readonly denyReason: string;
  readonly edited: boolean;
  readonly always: boolean;
}

export const EMPTY_SENDERS_SNAPSHOT: OutboundSendersSnapshot = {
  options: [],
  defaultSender: ''
};

export const SENDER_INVALIDATION_CODES: readonly string[] = [
  'invalid_sender_selection',
  'outbound_sender_changed',
  'inbox_bot_not_in_chat',
  'inbox_source_signed_out'
];

export const MESSAGING_INVALIDATION_EXTRA_CODES: readonly string[] = [
  'outbound_send_refused',
  'outbound_send_unavailable'
];

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (value === undefined || value === null || typeof value !== 'object' || Array.isArray(value)) {
    return {};
  }
  return value as Record<string, Object>;
}

function readStr(rec: Record<string, Object>, key: string): string {
  const value = rec[key];
  return typeof value === 'string' ? value : '';
}

function readBool(rec: Record<string, Object>, key: string): boolean {
  return rec[key] === true;
}

function hasKey(rec: Record<string, Object>, key: string): boolean {
  return Object.keys(rec).includes(key);
}

/** Parses one wire `SenderOption` object, supporting both `disabled: true` and `available: false`. */
export function parseSenderOption(raw: Object | undefined | null): SenderOption | undefined {
  const rec = asRecord(raw);
  const label = readStr(rec, 'label');
  const key = readStr(rec, 'key');
  if (!label && !key) return undefined;
  const disabled = readBool(rec, 'disabled') || rec['available'] === false;
  return {
    key: key,
    label: label || key,
    detail: readStr(rec, 'detail'),
    connector: readStr(rec, 'connector'),
    identity: readStr(rec, 'identity'),
    chatScope: readStr(rec, 'chat_scope'),
    disabled: disabled,
    available: !disabled,
    unavailableReason: readStr(rec, 'unavailable_reason'),
    hint: readStr(rec, 'hint')
  };
}

/** Parses an array of wire `SenderOption` objects. */
export function parseSenderOptions(raw: Object | undefined | null): SenderOption[] {
  if (!Array.isArray(raw)) return [];
  const items = raw as Object[];
  const out: SenderOption[] = [];
  for (let i = 0; i < items.length; i++) {
    const parsed = parseSenderOption(items[i]);
    if (parsed) out.push(parsed);
  }
  return out;
}

/** Parses `GET /api/v1/inbox/{id}/senders` or `/messaging/{source}/conversations/{id}/senders`. */
export function parseSendersResponse(raw: Record<string, Object> | undefined | null): OutboundSendersSnapshot {
  const rec = asRecord(raw);
  const options = parseSenderOptions(rec['options']);
  const defaultSender = readStr(rec, 'default_sender');
  return { options: options, defaultSender: defaultSender };
}

/** Stable signature for detecting option availability/label/hint/reason changes across refreshes. */
export function senderOptionsSignature(options: readonly SenderOption[]): string {
  if (options.length === 0) return '';
  const parts: string[] = [];
  for (let i = 0; i < options.length; i++) {
    const o = options[i];
    parts.push([
      o.key,
      o.label,
      o.detail,
      o.connector,
      o.identity,
      o.chatScope,
      o.disabled ? '1' : '0',
      o.unavailableReason,
      o.hint
    ].join('\u001e'));
  }
  return parts.join('\u001f');
}

/**
 * Resolves outbound sender selection strictly enforcing Non-Auto-Promotion:
 * - When `defaultSender` is empty or unmatched in `options`, nothing is silently preselected.
 * - When `defaultSender` points to a disabled option, it remains selected so its `unavailableReason`
 *   is displayed while `canSend` stays `false`; never auto-promotes to `user` or any other option.
 * - While `loading` is true, `canSend` is always `false` to prevent blind sends before `/senders` lands.
 * - `isPersonalIdentity` and `hintText` are always computed independently and never mask each other.
 */
export function resolveOutboundSenderState(
  options: readonly SenderOption[],
  defaultSender: string = '',
  explicitKey: string = '',
  loading: boolean = false,
  scopeKey: string = '',
  loadFailed: boolean = false
): OutboundSenderState {
  const list = options;
  const hasOptions = list.length > 0;
  let defaultKey = '';
  if (hasOptions && defaultSender) {
    for (let i = 0; i < list.length; i++) {
      if (list[i].key && list[i].key === defaultSender) {
        defaultKey = defaultSender;
        break;
      }
    }
  }

  let validExplicit = '';
  if (hasOptions && explicitKey) {
    for (let i = 0; i < list.length; i++) {
      if (list[i].key && list[i].key === explicitKey && !list[i].disabled) {
        validExplicit = explicitKey;
        break;
      }
    }
  }

  const selectedKey = hasOptions ? (validExplicit || defaultKey) : '';
  let selected: SenderOption | undefined = undefined;
  let hasEnabled = false;
  let firstUnavailableReason = '';
  for (let i = 0; i < list.length; i++) {
    const opt = list[i];
    if (opt.key && !opt.disabled) hasEnabled = true;
    if (opt.key === selectedKey && selectedKey) selected = opt;
    if (!firstUnavailableReason && opt.disabled && opt.unavailableReason.trim()) {
      firstUnavailableReason = opt.unavailableReason.trim();
    }
  }

  const effectiveSelected = selected && !selected.disabled && selected.key.trim().length > 0 ? selected : undefined;
  const blockedByLoadFailure = loadFailed && !hasOptions;
  const effectiveKey = !loading && !blockedByLoadFailure && hasOptions && effectiveSelected ? effectiveSelected.key : '';
  const isSelectedDisabled = selected !== undefined && selected.disabled;
  const allUnavailable = hasOptions && !hasEnabled;
  const needsExplicitPick = hasOptions && hasEnabled && (selected === undefined || isSelectedDisabled);
  const canSend = !loading && !blockedByLoadFailure && (!hasOptions || effectiveSelected !== undefined);
  const isPersonalIdentity = effectiveSelected !== undefined && effectiveSelected.identity === 'user';
  const hintText = effectiveSelected ? effectiveSelected.hint.trim() : '';
  const unavailableReason = isSelectedDisabled && selected && selected.unavailableReason.trim()
    ? selected.unavailableReason.trim()
    : (allUnavailable ? firstUnavailableReason : '');

  return {
    scopeKey: scopeKey,
    options: list,
    defaultKey: defaultKey,
    selectedKey: selectedKey,
    explicitKey: validExplicit,
    loading: loading,
    loadFailed: blockedByLoadFailure,
    hasOptions: hasOptions,
    hasEnabled: hasEnabled,
    selected: selected,
    effectiveSelected: effectiveSelected,
    effectiveKey: effectiveKey,
    isSelectedDisabled: isSelectedDisabled,
    needsExplicitPick: needsExplicitPick,
    allUnavailable: allUnavailable,
    canSend: canSend,
    isPersonalIdentity: isPersonalIdentity,
    unavailableReason: unavailableReason,
    hintText: hintText
  };
}

/** Validates an explicit user pick; returns the option key only when it exists and is available. */
export function pickAvailableSenderKey(options: readonly SenderOption[], candidateKey: string): string {
  const clean = (candidateKey || '').trim();
  if (!clean) return '';
  for (let i = 0; i < options.length; i++) {
    if (options[i].key === clean && !options[i].disabled) return options[i].key;
  }
  return '';
}

/** Localized i18n key explaining why submission is currently blocked by sender state, or empty string if allowed. */
export function senderBlockingReasonKey(state: OutboundSenderState, forApproval: boolean): string {
  if (state.loading) return 'outbound_sender_loading';
  if (state.loadFailed) return 'outbound_sender_load_failed';
  if (state.allUnavailable) {
    return forApproval ? 'outbound_sender_all_unavailable_allow' : 'outbound_sender_all_unavailable_send';
  }
  if (state.isSelectedDisabled) {
    return forApproval ? 'outbound_sender_pick_other_allow' : 'outbound_sender_pick_other_send';
  }
  if (state.needsExplicitPick) {
    return forApproval ? 'outbound_sender_pick_required_allow' : 'outbound_sender_pick_required_send';
  }
  return '';
}

/** Localized scope chip key for a `SenderOption.chatScope`. */
export function senderChatScopeKey(scope: string): string {
  if (scope === 'owner_dm') return 'outbound_scope_owner_dm';
  if (scope === 'bot_dm') return 'outbound_scope_bot_dm';
  if (scope === 'group') return 'outbound_scope_group';
  return '';
}

/**
 * Builds an occurrence-scoped state key for permission cards so edited text, sender choice,
 * and voice-lint acknowledgement stay strictly isolated per card instance.
 */
export function permissionOccurrenceKey(
  machine: string,
  session: string,
  id: string,
  createdAt: string,
  options: readonly SenderOption[],
  defaultSender: string,
  hasEditableText: boolean,
  editableText: string,
  draftSha256Value: string = '',
  hardBlockSignature: string = ''
): string {
  return [
    machine,
    session,
    id,
    createdAt,
    defaultSender,
    hasEditableText ? '1' : '0',
    editableText,
    senderOptionsSignature(options),
    draftSha256Value,
    hardBlockSignature
  ].join('\u0000');
}

/** Whether `Always allow` may be offered on a permission card. */
export function permissionOffersAlways(
  hasSenderOptions: boolean,
  hasEditableText: boolean,
  textEdited: boolean,
  hasDenyReason: boolean,
  baseOffersAlways: boolean,
  hasHardBlocks: boolean = false
): boolean {
  if (hasSenderOptions || hasEditableText || textEdited || hasDenyReason || hasHardBlocks) return false;
  return baseOffersAlways;
}

/** Whether the edited outbound text differs from the server-provided original text (CRLF-normalized). */
export function isPermissionTextEdited(
  hasEditableText: boolean,
  originalText: string,
  draftText: string | undefined
): boolean {
  if (!hasEditableText || draftText === undefined) return false;
  return normalizeDraftLineEndings(draftText) !== normalizeDraftLineEndings(originalText);
}

/** Whether an edited outbound text is blank (whitespace-only) and must block Allow. */
export function isPermissionEditedTextBlank(
  hasEditableText: boolean,
  originalText: string,
  draftText: string | undefined
): boolean {
  if (!isPermissionTextEdited(hasEditableText, originalText, draftText)) return false;
  return (draftText || '').trim().length === 0;
}

/** Whether exact-phrase owner approval remains allowed given sender and text-edit state. */
export function canUsePermissionOwnerPhrase(
  phrase: string,
  canAllow: boolean,
  hasSenderOptions: boolean,
  defaultSender: string,
  selectedKey: string,
  textEdited: boolean
): boolean {
  if (!phrase || !canAllow || textEdited) return false;
  if (hasSenderOptions) {
    return !!defaultSender && selectedKey === defaultSender;
  }
  return true;
}

/** Extracts answered echo components for a resolved permission interaction. */
export function permissionAnsweredEcho(
  options: readonly SenderOption[],
  defaultSender: string,
  resolution: Record<string, Object>
): PermissionAnsweredEcho | undefined {
  if (!hasKey(resolution, 'allow')) return undefined;
  const allow = resolution['allow'] === true;
  if (allow) {
    const always = resolution['always'] === true;
    const editedText = readStr(resolution, 'edited_text');
    const edited = editedText.trim().length > 0;
    const selectedKey = readStr(resolution, 'selected_sender') || (options.length > 0 ? defaultSender : '');
    let senderLabel = '';
    if (selectedKey && options.length > 0) {
      for (let i = 0; i < options.length; i++) {
        if (options[i].key === selectedKey) {
          senderLabel = options[i].label.trim();
          break;
        }
      }
    }
    const outcomeKey = always ? 'decision_always_allowed' : (edited ? 'decision_allowed_edited' : 'decision_allowed');
    return {
      outcomeKey: outcomeKey,
      senderLabel: senderLabel,
      denyReason: '',
      edited: edited,
      always: always
    };
  }
  const reason = (readStr(resolution, 'message') || readStr(resolution, 'feedback')).trim();
  return {
    outcomeKey: reason ? 'decision_denied_reason' : 'decision_denied',
    senderLabel: '',
    denyReason: reason,
    edited: false,
    always: false
  };
}

/** Whether a raw source string supports outbound `/senders` selection. */
export function isEligibleSenderSource(source: string): boolean {
  return source === 'lark' || source === 'larkcli';
}

/**
 * Mirrors server `extractInboxOutboundSpec` and Web `isEligibleInboxSenderItem`:
 * only open IM inbox items with a replyable target query `GET /api/v1/inbox/{id}/senders`.
 */
export function isEligibleInboxSenderDetail(detail: Record<string, Object>, isDone: boolean): boolean {
  if (isDone) return false;
  if (Object.keys(asRecord(detail['mail'])).length > 0) return false;
  if (Object.keys(asRecord(detail['doc'])).length > 0) return false;
  if (Object.keys(asRecord(detail['moment'])).length > 0) return false;
  const source = readStr(detail, 'source');
  const connector = asRecord(detail['connector']);
  const hasConnector = Object.keys(connector).length > 0;
  if (source === 'lark') {
    if (hasConnector) return false;
    const lark = asRecord(detail['lark']);
    return readStr(lark, 'feed_id').trim().length > 0;
  }
  if (source === 'larkcli') {
    return readBool(connector, 'can_reply') && readStr(connector, 'thread').trim().length > 0;
  }
  return false;
}

/**
 * Whether the active sender switches away from the conversation's native default channel
 * (requiring `POST /api/v1/messaging/{source}/conversations/{id}/outbound`).
 */
export function isAlternateMessagingSender(state: OutboundSenderState, currentSource: string): boolean {
  if (!state.hasOptions || !state.effectiveSelected) return false;
  const selected = state.effectiveSelected;
  if (!state.defaultKey) return true;
  if (selected.key !== state.defaultKey || selected.connector !== currentSource) return true;
  for (let i = 0; i < state.options.length; i++) {
    const opt = state.options[i];
    if (opt.connector === currentSource && opt.identity !== selected.identity) return true;
  }
  return false;
}

/**
 * Sanitizes and deduplicates structured mentions for outbound messages:
 * drops blank refs, refs containing whitespace, blank names, names containing `@`,
 * duplicate refs (case-insensitive for `all`), and duplicate display names.
 */
export function sanitizeOutboundMentions(raw: readonly RawMentionInput[]): OutboundMention[] {
  if (!raw || raw.length === 0) return [];
  const out: OutboundMention[] = [];
  const seenRefs = new Set<string>();
  const seenNames = new Set<string>();
  for (let i = 0; i < raw.length; i++) {
    const entry = raw[i];
    const refRaw = entry.ref || entry.userId || entry.user_id || '';
    const ref = refRaw.trim();
    const name = (entry.name || '').trim();
    if (!ref || /\s/.test(ref) || !name || name.includes('@')) continue;
    const dedupeRef = ref.toLowerCase() === 'all' ? 'all' : ref;
    if (seenRefs.has(dedupeRef) || seenNames.has(name)) continue;
    seenRefs.add(dedupeRef);
    seenNames.add(name);
    out.push({ ref: ref, name: name });
  }
  return out;
}

/** Parses untrusted JSON mention entries into sanitized `OutboundMention[]`. */
export function parseOutboundMentions(raw: Object | undefined | null): OutboundMention[] {
  if (!Array.isArray(raw)) return [];
  const items = raw as Object[];
  const inputs: RawMentionInput[] = [];
  for (let i = 0; i < items.length; i++) {
    const rec = asRecord(items[i]);
    inputs.push({
      ref: readStr(rec, 'ref') || readStr(rec, 'user_id') || readStr(rec, 'userId'),
      name: readStr(rec, 'name')
    });
  }
  return sanitizeOutboundMentions(inputs);
}

/** Builds `GET /api/v1/inbox/{id}/senders` with optional `manager` and integer `version` query params. */
export function buildInboxSendersPath(itemId: string, managerId: string = '', version?: number): string {
  const params: string[] = [];
  const cleanManager = managerId.trim();
  if (cleanManager) params.push('manager=' + encodeURIComponent(cleanManager));
  if (version !== undefined && Number.isInteger(version) && version >= 0) {
    params.push('version=' + String(version));
  }
  return '/api/v1/inbox/' + encodeURIComponent(itemId) + '/senders' + (params.length > 0 ? '?' + params.join('&') : '');
}

/**
 * Builds `GET /api/v1/messaging/{source}/conversations/{id}/senders`.
 * Trims `account` and `replyTo`, and strictly omits `reply_to` and `thread` when `replyTo` is blank.
 */
export function buildMessagingSendersPath(
  source: string,
  conversationId: string,
  managerId: string = '',
  account: string = '',
  replyTo: string = '',
  thread: boolean = false
): string {
  const params: string[] = [];
  const cleanManager = managerId.trim();
  const cleanAccount = account.trim();
  const cleanReplyTo = replyTo.trim();
  if (cleanManager) params.push('manager=' + encodeURIComponent(cleanManager));
  if (cleanAccount) params.push('account=' + encodeURIComponent(cleanAccount));
  if (cleanReplyTo) {
    params.push('reply_to=' + encodeURIComponent(cleanReplyTo));
    if (thread) params.push('thread=1');
  }
  return '/api/v1/messaging/' + encodeURIComponent(source) + '/conversations/' + encodeURIComponent(conversationId) +
    '/senders' + (params.length > 0 ? '?' + params.join('&') : '');
}

/** Builds `POST /api/v1/messaging/{source}/conversations/{id}/outbound`. */
export function buildMessagingOutboundPath(
  source: string,
  conversationId: string,
  managerId: string = ''
): string {
  const cleanManager = managerId.trim();
  return '/api/v1/messaging/' + encodeURIComponent(source) + '/conversations/' + encodeURIComponent(conversationId) +
    '/outbound' + (cleanManager ? '?manager=' + encodeURIComponent(cleanManager) : '');
}

/**
 * Builds the JSON body for `POST /api/v1/messaging/{source}/conversations/{id}/outbound`.
 * Includes `account` in the JSON body (required by `server/internal/extmgr/messaging_outbound.go`),
 * strictly omits `reply_to` and `thread` when `replyTo` is blank, and attaches sanitized `mentions`.
 */
export function buildMessagingOutboundBody(
  clientId: string,
  text: string,
  selectedSender: string,
  replyTo: string = '',
  thread: boolean = false,
  mentions: readonly RawMentionInput[] = [],
  account: string = ''
): Record<string, Object> {
  const body: Record<string, Object> = {};
  body['client_id'] = clientId;
  body['text'] = text;
  body['selected_sender'] = selectedSender;
  const cleanAccount = account.trim();
  if (cleanAccount) body['account'] = cleanAccount;
  const cleanReplyTo = replyTo.trim();
  if (cleanReplyTo) {
    body['reply_to'] = cleanReplyTo;
    if (thread) body['thread'] = true;
  }
  const cleanMentions = sanitizeOutboundMentions(mentions);
  if (cleanMentions.length > 0) {
    const wireMentions: Record<string, Object>[] = [];
    for (let i = 0; i < cleanMentions.length; i++) {
      const m: Record<string, Object> = {};
      m['ref'] = cleanMentions[i].ref;
      m['name'] = cleanMentions[i].name;
      wireMentions.push(m);
    }
    body['mentions'] = wireMentions;
  }
  return body;
}

/** Extracts `delivered` status (`"unknown"`, `"none"`, `"yes"`, or `""`) from a raw JSON error body. */
export function extractDeliveredState(rawBody: string): string {
  if (!rawBody || rawBody.length > 65536) return '';
  try {
    const parsed = asRecord(JSON.parse(rawBody) as Object);
    return readStr(parsed, 'delivered').trim().toLowerCase();
  } catch (_) {
    return '';
  }
}

/** Extracts raw server `error` message from a JSON body for error classification (never displayed directly). */
function extractRawErrorText(rawBody: string): string {
  if (!rawBody || rawBody.length > 65536) return '';
  try {
    const parsed = asRecord(JSON.parse(rawBody) as Object);
    return readStr(parsed, 'error') || readStr(parsed, 'detail') || '';
  } catch (_) {
    return '';
  }
}

/** Returns true when a failure carries `delivered == "unknown"` (ambiguous delivery; must preserve client_id and cache). */
export function isDeliveredUnknown(rawBody: string, resultUnknown: boolean = false): boolean {
  const delivered = extractDeliveredState(rawBody);
  if (delivered === 'unknown') return true;
  if (delivered === 'none') return false;
  return resultUnknown;
}

export function isSenderInvalidationCode(code: string): boolean {
  return !!code && SENDER_INVALIDATION_CODES.includes(code);
}

/**
 * True when an inbox `/reply` or `/suggestion` failure means cached `/inbox/{id}/senders` options may be stale.
 * Strictly returns `false` when `delivered == "unknown"`, and never treats arbitrary `503 inbox_send_unrecorded`
 * (`delivered == "none"`) as sender invalidation.
 */
export function shouldInvalidateInboxSenders(
  code: string,
  delivered: string = '',
  status: number = 0,
  hadSenderSelection: boolean = false
): boolean {
  if (delivered === 'unknown') return false;
  if (isSenderInvalidationCode(code)) return true;
  return status === 400 && hadSenderSelection;
}

/**
 * True when a messaging `/outbound` failure means cached `/senders` options should be invalidated.
 * Strictly returns `false` when `delivered == "unknown"`, and never treats arbitrary `503 inbox_send_unrecorded`
 * (`delivered == "none"`) as sender invalidation.
 */
export function shouldInvalidateMessagingSenders(
  code: string,
  delivered: string = '',
  status: number = 0,
  hadSenderSelection: boolean = false
): boolean {
  if (delivered === 'unknown') return false;
  if (isSenderInvalidationCode(code) || (!!code && MESSAGING_INVALIDATION_EXTRA_CODES.includes(code))) return true;
  return status === 400 && hadSenderSelection;
}

/** Maps known sender-selection, edited-text, and voice-gate protocol errors onto localized i18n keys. */
export function outboundSenderErrorKey(status: number, code: string, rawBody: string = '', message: string = ''): string {
  if (code === 'invalid_sender_selection') return 'outbound_error_invalid_sender';
  if (code === 'outbound_sender_changed') return 'outbound_error_sender_changed';
  if (code === 'inbox_bot_not_in_chat') return 'outbound_error_bot_not_in_chat';
  if (code === 'inbox_source_signed_out') return 'outbound_error_source_signed_out';
  if (code === 'outbound_send_refused') return 'outbound_error_send_refused';
  if (code === 'outbound_send_unavailable') return 'outbound_error_send_unavailable';
  if (code === 'invalid_edited_text') return 'outbound_error_edited_text';
  if (code === 'voice_lint_ack_required' || (!code && message === 'voice_lint_ack_required')) return 'voice_lint_ack_required';
  if (code === 'approved_text_mismatch' || (!code && message === 'approved_text_mismatch')) return 'approved_text_mismatch';
  if (code === 'invalid_edit_reason' || (!code && message === 'invalid_edit_reason')) return 'invalid_edit_reason';
  if (status === 400) {
    const lowered = (extractRawErrorText(rawBody) + ' ' + message).toLowerCase();
    if (lowered.includes('selected_sender') || lowered.includes('sender_options') || (lowered.includes('sender') && lowered.includes('unavailable'))) {
      return 'outbound_error_invalid_sender';
    }
    if (lowered.includes('edited_text')) {
      return 'outbound_error_edited_text';
    }
  }
  return '';
}

interface CacheSlot {
  readonly fetchedAt: number;
  readonly snapshot: OutboundSendersSnapshot;
}

interface InFlightSlot {
  readonly token: number;
  readonly promise: Promise<OutboundSendersSnapshot | null>;
}

/**
 * 30-second TTL cache + in-flight deduplication + prefix invalidation for Inbox & Messaging `/senders`.
 *
 * - `peek(key)` returns a fresh cached snapshot synchronously for frame-1 UI state.
 * - `load(key, fetch, force)` returns `null` (fail-open) on 404/405 unsupported hubs, and rethrows transient
 *   network/5xx errors without clearing or overwriting any prior non-empty snapshot held by the caller.
 */
export class OutboundSendersCache {
  private readonly entries: Map<string, CacheSlot> = new Map();
  private readonly inFlight: Map<string, InFlightSlot> = new Map();
  private readonly now: () => number;
  private nextToken: number = 0;
  private _revision: number = 0;

  constructor(now: () => number = (): number => Date.now()) {
    this.now = now;
  }

  get revision(): number {
    return this._revision;
  }

  static inboxKey(scope: string, manager: string, itemId: string, version?: number): string {
    const ver = version !== undefined && Number.isInteger(version) && version >= 0 ? String(version) : '';
    return ['inbox', scope.trim(), manager.trim(), itemId.trim(), ver].join('\u0000');
  }

  static inboxPrefix(scope: string, manager: string, itemId: string): string {
    return ['inbox', scope.trim(), manager.trim(), itemId.trim(), ''].join('\u0000');
  }

  static messagingKey(
    scope: string,
    manager: string,
    source: string,
    conversationId: string,
    account: string = '',
    replyTo: string = '',
    thread: boolean = false
  ): string {
    const cleanReplyTo = replyTo.trim();
    const effectiveThread = cleanReplyTo.length > 0 && thread;
    return [
      'messaging',
      scope.trim(),
      manager.trim(),
      source.trim(),
      conversationId.trim(),
      account.trim(),
      cleanReplyTo,
      effectiveThread ? '1' : '0'
    ].join('\u0000');
  }

  static messagingPrefix(scope: string, manager: string, source: string, conversationId: string): string {
    return ['messaging', scope.trim(), manager.trim(), source.trim(), conversationId.trim(), ''].join('\u0000');
  }

  /** Synchronous fresh cache read for frame-1 rendering and anti-blind-send guards. */
  peek(key: string): OutboundSendersSnapshot | null {
    const slot = this.entries.get(key);
    if (!slot) return null;
    if (this.now() - slot.fetchedAt >= SENDERS_TTL_MS) {
      this.entries.delete(key);
      return null;
    }
    return slot.snapshot;
  }

  private write(key: string, snapshot: OutboundSendersSnapshot): void {
    this.entries.delete(key);
    while (this.entries.size >= MAX_SENDERS_CACHE_ENTRIES) {
      const oldest = this.entries.keys().next().value;
      if (oldest === undefined) break;
      this.entries.delete(oldest);
    }
    this.entries.set(key, { fetchedAt: this.now(), snapshot: snapshot });
  }

  /**
   * Loads `/senders` with 30s TTL caching and in-flight deduplication.
   * `isUnsupported(error)` identifies 404/405 legacy hubs that should fail-open (`null`).
   * Transient errors reject so callers retain any prior non-empty snapshot.
   */
  load(
    key: string,
    fetcher: () => Promise<Record<string, Object>>,
    isUnsupported: (error: Object) => boolean,
    force: boolean = false
  ): Promise<OutboundSendersSnapshot | null> {
    if (!force) {
      const hit = this.peek(key);
      if (hit !== null) return Promise.resolve(hit);
      const pending = this.inFlight.get(key);
      if (pending) return pending.promise;
    } else {
      this.inFlight.delete(key);
    }

    const token = ++this.nextToken;
    const generation = this._revision;
    const promise = fetcher().then(
      (raw: Record<string, Object>): OutboundSendersSnapshot | null => {
        const snapshot = parseSendersResponse(raw);
        const current = this.inFlight.get(key);
        if (current && current.token === token) {
          this.inFlight.delete(key);
          if (this._revision === generation) {
            this.write(key, snapshot);
          }
        }
        return snapshot;
      },
      (error: Object): Promise<OutboundSendersSnapshot | null> | OutboundSendersSnapshot | null => {
        const current = this.inFlight.get(key);
        const ownsFlight = current !== undefined && current.token === token;
        if (ownsFlight) {
          this.inFlight.delete(key);
        }
        if (isUnsupported(error)) {
          if (ownsFlight && this._revision === generation) {
            this.write(key, EMPTY_SENDERS_SNAPSHOT);
          }
          return null;
        }
        return Promise.reject(error);
      }
    );

    this.inFlight.set(key, { token: token, promise: promise });
    return promise;
  }

  invalidatePrefix(prefix: string): void {
    for (const key of Array.from(this.entries.keys())) {
      if (key.startsWith(prefix)) this.entries.delete(key);
    }
    for (const key of Array.from(this.inFlight.keys())) {
      if (key.startsWith(prefix)) this.inFlight.delete(key);
    }
    this._revision++;
  }

  invalidateInbox(scope: string, manager: string, itemId: string): void {
    this.invalidatePrefix(OutboundSendersCache.inboxPrefix(scope, manager, itemId));
  }

  invalidateMessaging(scope: string, manager: string, source: string, conversationId: string): void {
    this.invalidatePrefix(OutboundSendersCache.messagingPrefix(scope, manager, source, conversationId));
  }

  clear(): void {
    this.entries.clear();
    this.inFlight.clear();
    this._revision++;
  }
}
