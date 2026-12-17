/**
 * Pure TypeScript contract for joining a Feishu / Lark meeting (`#32149`, `#32152`)
 * matching `schema/wire/lark-meeting-join.schema.json`.
 * Zero ArkUI imports and ArkTS-strict compliant.
 */

export const LARK_MEETING_JOIN_FEATURE: string = 'lark_meeting_join';
export const LARK_MEETING_UPCOMING_PATH: string = '/api/v1/meetings/lark/upcoming';
export const LARK_MEETING_JOIN_PATH: string = '/api/v1/meetings/lark/join';
export const LARK_MEETING_CALENDAR_GRANT_PATH: string = '/api/v1/meetings/lark/calendar-grant';
export const LARK_MEETING_CONFIGURE_PERMISSIONS_PATH: string = '/api/v1/bots/feishu/meetings/configure';
export const LARK_MEETING_POLL_INTERVAL_MS: number = 15000;
export const LARK_MEETING_PASSWORD_MAX_LENGTH: number = 64;

export type LarkMeetingJoinState = 'joined' | 'waiting' | 'failed' | 'cancelled' | 'unknown';

export type LarkMeetingJoinReason =
  | 'not_started'
  | 'meeting_not_found'
  | 'bot_busy'
  | 'meeting_full'
  | 'meeting_locked'
  | 'not_allowed'
  | 'security_blocked'
  | 'password_required'
  | 'password_wrong'
  | 'password_attempts'
  | 'agents_not_allowed'
  | 'no_permission'
  | 'meeting_unavailable'
  | 'rate_limited'
  | 'not_started_timeout'
  | 'join_failed'
  | 'unknown';

export type LarkCalendarAccess = 'ready' | 'needs_grant' | 'unavailable' | 'unknown';

export type LarkMeetingJoinAction = 'none' | 'password' | 'enable_permissions';

export type LarkMeetingJoinErrorCode =
  | 'invalid_meeting_no'
  | 'forbidden'
  | 'lark_meeting_join_off'
  | 'join_not_found'
  | 'lark_calendar_failed'
  | 'lark_calendar_grant_unavailable'
  | 'unknown';

export interface LarkMeetingJoinResult {
  readonly recordingId: string;
  readonly state: LarkMeetingJoinState;
  readonly reason: LarkMeetingJoinReason | '';
  readonly message: string;
  readonly giveUpAt: string;
  readonly retryable: boolean;
  readonly action: LarkMeetingJoinAction;
}

export interface LarkUpcomingMeeting {
  readonly eventId: string;
  readonly title: string;
  readonly start: string;
  readonly end: string;
  readonly meetingNo: string;
  readonly isOrganizer: boolean;
  readonly organizerName: string;
  readonly inProgress: boolean;
  readonly isPrivate: boolean;
}

export interface LarkUpcomingMeetingsResult {
  readonly calendar: LarkCalendarAccess;
  readonly events: readonly LarkUpcomingMeeting[];
  readonly grantPending: boolean;
  readonly grantLink: string;
}

export interface PersistedLarkMeetingJoin {
  readonly hubId: string;
  readonly manager: string;
  readonly recordingId: string;
  readonly meetingNo: string;
  readonly title: string;
  readonly state: LarkMeetingJoinState;
  readonly giveUpAt: string;
}

const KNOWN_STATES: readonly LarkMeetingJoinState[] = ['joined', 'waiting', 'failed', 'cancelled'];
const KNOWN_REASONS: readonly LarkMeetingJoinReason[] = [
  'not_started',
  'meeting_not_found',
  'bot_busy',
  'meeting_full',
  'meeting_locked',
  'not_allowed',
  'security_blocked',
  'password_required',
  'password_wrong',
  'password_attempts',
  'agents_not_allowed',
  'no_permission',
  'meeting_unavailable',
  'rate_limited',
  'not_started_timeout',
  'join_failed'
];
const KNOWN_CALENDAR: readonly LarkCalendarAccess[] = ['ready', 'needs_grant', 'unavailable'];
const KNOWN_ERROR_CODES: readonly LarkMeetingJoinErrorCode[] = [
  'invalid_meeting_no',
  'forbidden',
  'lark_meeting_join_off',
  'join_not_found',
  'lark_calendar_failed',
  'lark_calendar_grant_unavailable'
];

function asRecord(value: Object | undefined | null): Record<string, Object> | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function readText(raw: Record<string, Object> | undefined, key: string): string {
  if (!raw) return '';
  const val = raw[key];
  return typeof val === 'string' ? val.trim() : '';
}

function readBool(raw: Record<string, Object> | undefined, key: string): boolean {
  return !!raw && raw[key] === true;
}

export function isLarkMeetingJoinSupported(features: readonly string[] | undefined | null): boolean {
  return Array.isArray(features) && features.includes(LARK_MEETING_JOIN_FEATURE);
}

/**
 * Extracts a 9-digit Feishu / Lark meeting number from user input:
 * either 9 digits with optional spaces/dashes, or a URL whose path ends in `/j/<9 digits>`.
 */
export function extractLarkMeetingNumber(rawInput: string): string {
  const clean = (rawInput || '').trim();
  if (!clean) return '';
  const digitsOnly = clean.replace(/[\s-]+/g, '');
  if (/^\d{9}$/.test(digitsOnly)) {
    return digitsOnly;
  }
  const pathCandidate = clean.split('#')[0].split('?')[0].replace(/\/+$/, '');
  const match = /\/j\/(\d{9})$/i.exec(pathCandidate);
  return match ? match[1] : '';
}

export function buildLarkMeetingJoinRequest(
  rawMeetingNo: string,
  password: string = '',
  eventId: string = ''
): Record<string, Object> | null {
  const meetingNo = extractLarkMeetingNumber(rawMeetingNo);
  if (!meetingNo) return null;
  if (password.length > LARK_MEETING_PASSWORD_MAX_LENGTH) return null;
  const body: Record<string, Object> = {
    meeting_no: meetingNo
  };
  if (password.length > 0) {
    body['password'] = password;
  }
  const cleanEventId = eventId.trim();
  if (cleanEventId) {
    body['event_id'] = cleanEventId;
  }
  return body;
}

function decodeState(raw: string): LarkMeetingJoinState {
  for (let i = 0; i < KNOWN_STATES.length; i += 1) {
    if (KNOWN_STATES[i] === raw) return KNOWN_STATES[i];
  }
  return 'unknown';
}

function decodeReason(raw: string): LarkMeetingJoinReason | '' {
  if (!raw) return '';
  for (let i = 0; i < KNOWN_REASONS.length; i += 1) {
    if (KNOWN_REASONS[i] === raw) return KNOWN_REASONS[i];
  }
  return 'unknown';
}

function decodeAction(raw: string): LarkMeetingJoinAction {
  if (raw === 'password' || raw === 'enable_permissions') return raw;
  return 'none';
}

export function parseLarkMeetingJoin(raw: Object | undefined | null): LarkMeetingJoinResult {
  const rec = asRecord(raw);
  return {
    recordingId: readText(rec, 'recording_id'),
    state: decodeState(readText(rec, 'state')),
    reason: decodeReason(readText(rec, 'reason')),
    message: readText(rec, 'message'),
    giveUpAt: readText(rec, 'give_up_at'),
    retryable: readBool(rec, 'retryable'),
    action: decodeAction(readText(rec, 'action'))
  };
}

export function parseLarkUpcomingMeetings(raw: Object | undefined | null): LarkUpcomingMeetingsResult {
  const rec = asRecord(raw);
  const rawCalendar = readText(rec, 'calendar');
  let calendar: LarkCalendarAccess = 'unknown';
  for (let i = 0; i < KNOWN_CALENDAR.length; i += 1) {
    if (KNOWN_CALENDAR[i] === rawCalendar) {
      calendar = KNOWN_CALENDAR[i];
      break;
    }
  }
  const events: LarkUpcomingMeeting[] = [];
  if (rec && Array.isArray(rec['events'])) {
    const items = rec['events'] as Object[];
    for (let i = 0; i < items.length; i += 1) {
      const ev = asRecord(items[i]);
      if (!ev) continue;
      const eventId = readText(ev, 'event_id');
      const meetingNo = extractLarkMeetingNumber(readText(ev, 'meeting_no'));
      if (!eventId || !meetingNo) continue;
      events.push({
        eventId: eventId,
        title: readText(ev, 'title'),
        start: readText(ev, 'start'),
        end: readText(ev, 'end'),
        meetingNo: meetingNo,
        isOrganizer: readBool(ev, 'is_organizer'),
        organizerName: readText(ev, 'organizer_name'),
        inProgress: readBool(ev, 'in_progress'),
        isPrivate: readBool(ev, 'private')
      });
    }
  }
  const grantPending = readBool(rec, 'grant_pending');
  return {
    calendar: calendar,
    events: events,
    grantPending: grantPending,
    grantLink: grantPending ? readText(rec, 'grant_link') : ''
  };
}

export function decodeLarkMeetingJoinErrorCode(raw: string): LarkMeetingJoinErrorCode {
  const clean = (raw || '').trim();
  for (let i = 0; i < KNOWN_ERROR_CODES.length; i += 1) {
    if (KNOWN_ERROR_CODES[i] === clean) return KNOWN_ERROR_CODES[i];
  }
  return 'unknown';
}

export function shouldHideLarkMeetingJoinForError(code: LarkMeetingJoinErrorCode): boolean {
  return code === 'forbidden' || code === 'lark_meeting_join_off';
}

export function larkMeetingJoinPollPath(recordingId: string): string {
  const clean = recordingId.trim();
  return clean ? LARK_MEETING_JOIN_PATH + '/' + encodeURIComponent(clean) : '';
}

export function larkMeetingJoinStopPath(recordingId: string): string {
  const clean = recordingId.trim();
  return clean ? '/api/v1/recordings/' + encodeURIComponent(clean) + '/stop' : '';
}

/** Persist active/waiting join metadata across relaunch without ever storing passwords. */
export function serializePersistedLarkJoin(state: PersistedLarkMeetingJoin): string {
  return JSON.stringify({
    hub_id: state.hubId.trim(),
    manager: state.manager.trim(),
    recording_id: state.recordingId.trim(),
    meeting_no: extractLarkMeetingNumber(state.meetingNo),
    title: state.title.trim(),
    state: state.state,
    give_up_at: state.giveUpAt.trim()
  });
}

export function deserializePersistedLarkJoin(raw: string): PersistedLarkMeetingJoin | null {
  if (!raw || !raw.trim()) return null;
  try {
    const rec = asRecord(JSON.parse(raw) as Object);
    if (!rec) return null;
    const recordingId = readText(rec, 'recording_id');
    const hubId = readText(rec, 'hub_id');
    if (!recordingId || !hubId) return null;
    const st = decodeState(readText(rec, 'state'));
    if (st !== 'joined' && st !== 'waiting') return null;
    return {
      hubId: hubId,
      manager: readText(rec, 'manager'),
      recordingId: recordingId,
      meetingNo: extractLarkMeetingNumber(readText(rec, 'meeting_no')),
      title: readText(rec, 'title'),
      state: st,
      giveUpAt: readText(rec, 'give_up_at')
    };
  } catch (_) {
    return null;
  }
}
