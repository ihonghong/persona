/**
 * Pure TypeScript contract and helpers for multi-provider meeting joining and
 * ahead-of-time booking (`schema/wire/meetings.schema.json`, `#33039`, `#33134`).
 * Zero ArkUI / `@kit.*` imports and ArkTS-strict compliant.
 */

export const MEETINGS_JOIN_FEATURE: string = 'meetings_join';
export const MEETINGS_UPCOMING_PATH: string = '/api/v1/meetings/upcoming';
export const MEETINGS_CALENDAR_GRANT_PATH: string = '/api/v1/meetings/calendar-grant';
export const MEETINGS_JOIN_PATH: string = '/api/v1/meetings/join';
export const MEETINGS_JOINS_PREFIX: string = '/api/v1/meetings/joins/';
export const MEETINGS_BOOKINGS_PATH: string = '/api/v1/meetings/bookings';
export const MEETINGS_PASSCODE_MAX_LENGTH: number = 64;
export const MEETINGS_POLL_INTERVAL_MS: number = 15000;
export const MEETINGS_BOOKING_MAX_DAYS_AHEAD: number = 366;
export const MEETINGS_UPCOMING_MIN_DAYS: number = 1;
export const MEETINGS_UPCOMING_MAX_DAYS: number = 38;

export type MeetingCalendarAccessValue = 'ready' | 'needs_grant' | 'unavailable' | 'unknown';
export type MeetingJoinStateValue = 'joined' | 'waiting' | 'failed' | 'cancelled' | 'unknown';
export type MeetingJoinActionValue = 'none' | 'passcode' | 'provider_settings';
export type MeetingBookingRepeatValue = 'once' | 'series';
export type MeetingBookingSourceValue = 'owner' | 'chat' | 'rule';
export type MeetingsErrorCodeValue =
  | 'invalid_request'
  | 'forbidden'
  | 'meetings_off'
  | 'not_found'
  | 'calendar_failed'
  | 'calendar_grant_unavailable'
  | 'unavailable'
  | 'booking_changed'
  | 'limit_reached'
  | 'unknown';

export interface MeetingProviderView {
  readonly provider: string;
  readonly calendar: MeetingCalendarAccessValue;
  readonly grantPending: boolean;
  readonly grantLink: string;
}

export interface MeetingOccurrenceView {
  readonly provider: string;
  readonly eventId: string;
  readonly title: string;
  readonly start: string;
  readonly end: string;
  readonly meetingDisplay: string;
  readonly isOrganizer: boolean;
  readonly organizerName: string;
  readonly inProgress: boolean;
  readonly isPrivate: boolean;
  readonly repeating: boolean;
  readonly bookingId: string;
  readonly bookingRepeat: MeetingBookingRepeatValue | '';
  readonly overlaps: readonly string[];
  readonly overlapFirst: boolean;
  readonly joinState: MeetingJoinStateValue | '';
}

export interface MeetingsUpcomingView {
  readonly providers: readonly MeetingProviderView[];
  readonly events: readonly MeetingOccurrenceView[];
  readonly until: string;
}

export interface MeetingJoinView {
  readonly provider: string;
  readonly joinId: string;
  readonly state: MeetingJoinStateValue;
  readonly recordingId: string;
  readonly reason: string;
  readonly message: string;
  readonly giveUpAt: string;
  readonly retryable: boolean;
  readonly action: MeetingJoinActionValue;
}

export interface MeetingBookingOccurrenceView {
  readonly eventId: string;
  readonly start: string;
  readonly end: string;
  readonly joinId: string;
  readonly joinState: MeetingJoinStateValue | '';
}

export interface MeetingBookingView {
  readonly id: string;
  readonly provider: string;
  readonly repeat: MeetingBookingRepeatValue;
  readonly source: MeetingBookingSourceValue;
  readonly title: string;
  readonly isPrivate: boolean;
  readonly meetingDisplay: string;
  readonly createdAt: string;
  readonly next: MeetingBookingOccurrenceView | null;
  readonly overlaps: readonly string[];
  readonly overlapFirst: boolean;
  readonly passcodeUnreadable: boolean;
}

export interface MeetingBookingsView {
  readonly bookings: readonly MeetingBookingView[];
}

const KNOWN_CALENDAR: readonly MeetingCalendarAccessValue[] = ['ready', 'needs_grant', 'unavailable'];
const KNOWN_JOIN_STATES: readonly MeetingJoinStateValue[] = ['joined', 'waiting', 'failed', 'cancelled'];
const KNOWN_ERROR_CODES: readonly MeetingsErrorCodeValue[] = [
  'invalid_request',
  'forbidden',
  'meetings_off',
  'not_found',
  'calendar_failed',
  'calendar_grant_unavailable',
  'unavailable',
  'booking_changed',
  'limit_reached'
];

function asRecord(raw: Object | undefined | null): Record<string, Object> | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  return raw as Record<string, Object>;
}

function readText(rec: Record<string, Object> | null, key: string): string {
  if (!rec) return '';
  const value = rec[key];
  return typeof value === 'string' ? value.trim() : '';
}

function readBool(rec: Record<string, Object> | null, key: string): boolean {
  if (!rec) return false;
  return rec[key] === true;
}

function readStringArray(rec: Record<string, Object> | null, key: string): string[] {
  if (!rec || !Array.isArray(rec[key])) return [];
  const rawList = rec[key] as Object[];
  const out: string[] = [];
  for (let i = 0; i < rawList.length; i += 1) {
    if (typeof rawList[i] === 'string') {
      const clean = (rawList[i] as string).trim();
      if (clean) out.push(clean);
    }
  }
  return out;
}

function decodeCalendarAccess(raw: string): MeetingCalendarAccessValue {
  for (let i = 0; i < KNOWN_CALENDAR.length; i += 1) {
    if (KNOWN_CALENDAR[i] === raw) return KNOWN_CALENDAR[i];
  }
  return 'unknown';
}

function decodeJoinState(raw: string): MeetingJoinStateValue {
  for (let i = 0; i < KNOWN_JOIN_STATES.length; i += 1) {
    if (KNOWN_JOIN_STATES[i] === raw) return KNOWN_JOIN_STATES[i];
  }
  return 'unknown';
}

function decodeJoinAction(raw: string): MeetingJoinActionValue {
  if (raw === 'passcode' || raw === 'provider_settings') return raw;
  return 'none';
}

function decodeBookingRepeat(raw: string): MeetingBookingRepeatValue {
  return raw === 'series' ? 'series' : 'once';
}

function decodeBookingSource(raw: string): MeetingBookingSourceValue {
  if (raw === 'chat' || raw === 'rule') return raw;
  // Unknown booking sources render as owner per schema contract.
  return 'owner';
}

/** Checks if the connected hub exposes unified meetings joining & booking. */
export function isMeetingsJoinSupported(features: readonly string[] | undefined | null): boolean {
  return Array.isArray(features) && features.includes(MEETINGS_JOIN_FEATURE);
}

/** Builds `GET /api/v1/meetings/upcoming` URL with optional `days` (1..38) and `from`. */
export function meetingsUpcomingPath(days?: number, fromIso?: string): string {
  const params: string[] = [];
  if (days !== undefined && Number.isFinite(days)) {
    const clamped = Math.max(MEETINGS_UPCOMING_MIN_DAYS, Math.min(MEETINGS_UPCOMING_MAX_DAYS, Math.round(days)));
    params.push('days=' + String(clamped));
  }
  const cleanFrom = (fromIso || '').trim();
  if (cleanFrom) {
    params.push('from=' + encodeURIComponent(cleanFrom));
  }
  return params.length > 0 ? MEETINGS_UPCOMING_PATH + '?' + params.join('&') : MEETINGS_UPCOMING_PATH;
}

/** Builds `GET /api/v1/meetings/joins/{id}` / `DELETE /api/v1/meetings/joins/{id}` path. */
export function meetingsJoinPollPath(joinId: string): string {
  const clean = (joinId || '').trim();
  return clean ? MEETINGS_JOINS_PREFIX + encodeURIComponent(clean) : '';
}

/** Builds `DELETE /api/v1/meetings/bookings/{id}?repeat=once|series`. */
export function meetingsBookingCancelPath(bookingId: string, repeat: MeetingBookingRepeatValue): string {
  const clean = (bookingId || '').trim();
  if (!clean) return '';
  const safeRepeat = repeat === 'series' ? 'series' : 'once';
  return MEETINGS_BOOKINGS_PATH + '/' + encodeURIComponent(clean) + '?repeat=' + safeRepeat;
}

/** Builds `POST /api/v1/meetings/bookings/{id}/skip`. */
export function meetingsBookingSkipPath(bookingId: string): string {
  const clean = (bookingId || '').trim();
  return clean ? MEETINGS_BOOKINGS_PATH + '/' + encodeURIComponent(clean) + '/skip' : '';
}

/** Validates RFC 3339 start timestamps for ahead-of-time booking (within 366 days). */
export function isValidBookingStartIso(startIso: string, nowMs: number = Date.now()): boolean {
  const clean = (startIso || '').trim();
  if (!clean || clean.length < 16) return false;
  const parsed = Date.parse(clean);
  if (!Number.isFinite(parsed)) return false;
  const maxMs = nowMs + MEETINGS_BOOKING_MAX_DAYS_AHEAD * 24 * 60 * 60 * 1000;
  return parsed <= maxMs;
}

/** Request payload for `POST /api/v1/meetings/calendar-grant`. */
export function buildMeetingCalendarGrantRequest(provider: string): Record<string, Object> | null {
  const cleanProvider = (provider || '').trim();
  if (!cleanProvider) return null;
  return { provider: cleanProvider };
}

/** Request payload for joining a calendar occurrence via `POST /api/v1/meetings/join`. */
export function buildMeetingJoinEventRequest(
  provider: string,
  eventId: string,
  passcode: string = ''
): Record<string, Object> | null {
  const cleanProvider = (provider || '').trim();
  const cleanEventId = (eventId || '').trim();
  if (!cleanProvider || !cleanEventId) return null;
  if (passcode.length > MEETINGS_PASSCODE_MAX_LENGTH) return null;
  const body: Record<string, Object> = {
    provider: cleanProvider,
    event_id: cleanEventId
  };
  if (passcode.length > 0) {
    body['passcode'] = passcode;
  }
  return body;
}

/** Request payload for joining a pasted link or typed number via `POST /api/v1/meetings/join`. */
export function buildMeetingJoinInputRequest(
  rawInput: string,
  passcode: string = '',
  provider: string = ''
): Record<string, Object> | null {
  const cleanInput = (rawInput || '').trim();
  if (!cleanInput) return null;
  if (passcode.length > MEETINGS_PASSCODE_MAX_LENGTH) return null;
  const body: Record<string, Object> = {
    input: cleanInput
  };
  const cleanProvider = (provider || '').trim();
  if (cleanProvider) {
    body['provider'] = cleanProvider;
  }
  if (passcode.length > 0) {
    body['passcode'] = passcode;
  }
  return body;
}

/** Request payload for booking a calendar occurrence (`once` or `series`). */
export function buildMeetingBookingEventRequest(
  provider: string,
  eventId: string,
  repeat: MeetingBookingRepeatValue,
  passcode: string = ''
): Record<string, Object> | null {
  const cleanProvider = (provider || '').trim();
  const cleanEventId = (eventId || '').trim();
  if (!cleanProvider || !cleanEventId) return null;
  if (passcode.length > MEETINGS_PASSCODE_MAX_LENGTH) return null;
  const body: Record<string, Object> = {
    provider: cleanProvider,
    event_id: cleanEventId,
    repeat: repeat === 'series' ? 'series' : 'once'
  };
  if (passcode.length > 0) {
    body['passcode'] = passcode;
  }
  return body;
}

/** Request payload for booking a pasted link or typed meeting number at `startIso`. */
export function buildMeetingBookingTypedRequest(
  rawInput: string,
  startIso: string,
  passcode: string = '',
  provider: string = '',
  nowMs: number = Date.now()
): Record<string, Object> | null {
  const cleanInput = (rawInput || '').trim();
  const cleanStart = (startIso || '').trim();
  if (!cleanInput || !isValidBookingStartIso(cleanStart, nowMs)) return null;
  if (passcode.length > MEETINGS_PASSCODE_MAX_LENGTH) return null;
  const body: Record<string, Object> = {
    input: cleanInput,
    start: cleanStart
  };
  const cleanProvider = (provider || '').trim();
  if (cleanProvider) {
    body['provider'] = cleanProvider;
  }
  if (passcode.length > 0) {
    body['passcode'] = passcode;
  }
  return body;
}

/** Request payload for `POST /api/v1/meetings/bookings/{id}/skip`. */
export function buildMeetingBookingSkipRequest(eventId: string = ''): Record<string, Object> {
  const cleanEventId = (eventId || '').trim();
  if (!cleanEventId) return {};
  return { event_id: cleanEventId };
}

/** Parses `GET /api/v1/meetings/upcoming`. */
export function parseMeetingsUpcoming(raw: Object | undefined | null): MeetingsUpcomingView {
  const rec = asRecord(raw);
  const providers: MeetingProviderView[] = [];
  if (rec && Array.isArray(rec['providers'])) {
    const items = rec['providers'] as Object[];
    for (let i = 0; i < items.length; i += 1) {
      const p = asRecord(items[i]);
      if (!p) continue;
      const providerId = readText(p, 'provider');
      if (!providerId) continue;
      const calendar = decodeCalendarAccess(readText(p, 'calendar'));
      const grantPending = calendar === 'needs_grant' && readBool(p, 'grant_pending');
      providers.push({
        provider: providerId,
        calendar: calendar,
        grantPending: grantPending,
        grantLink: grantPending ? readText(p, 'grant_link') : ''
      });
    }
  }
  const events: MeetingOccurrenceView[] = [];
  if (rec && Array.isArray(rec['events'])) {
    const items = rec['events'] as Object[];
    for (let i = 0; i < items.length; i += 1) {
      const ev = asRecord(items[i]);
      if (!ev) continue;
      const provider = readText(ev, 'provider');
      const eventId = readText(ev, 'event_id');
      const start = readText(ev, 'start');
      if (!provider || !eventId || !start) continue;
      const bookingId = readText(ev, 'booking_id');
      const rawBookingRepeat = readText(ev, 'booking_repeat');
      const rawJoinState = readText(ev, 'join_state');
      events.push({
        provider: provider,
        eventId: eventId,
        title: readText(ev, 'title'),
        start: start,
        end: readText(ev, 'end'),
        meetingDisplay: readText(ev, 'meeting_display'),
        isOrganizer: readBool(ev, 'is_organizer'),
        organizerName: readText(ev, 'organizer_name'),
        inProgress: readBool(ev, 'in_progress'),
        isPrivate: readBool(ev, 'private'),
        repeating: readBool(ev, 'repeating'),
        bookingId: bookingId,
        bookingRepeat: bookingId && rawBookingRepeat ? decodeBookingRepeat(rawBookingRepeat) : (bookingId ? 'once' : ''),
        overlaps: readStringArray(ev, 'overlaps'),
        overlapFirst: readBool(ev, 'overlap_first'),
        joinState: rawJoinState ? decodeJoinState(rawJoinState) : ''
      });
    }
  }
  return {
    providers: providers,
    events: events,
    until: readText(rec, 'until')
  };
}

/** Parses `POST /api/v1/meetings/calendar-grant` response (`link`). */
export function parseMeetingCalendarGrantLink(raw: Object | undefined | null): string {
  return readText(asRecord(raw), 'link');
}

/** Parses `MeetingJoin`. */
export function parseMeetingJoin(raw: Object | undefined | null): MeetingJoinView {
  const rec = asRecord(raw);
  return {
    provider: readText(rec, 'provider'),
    joinId: readText(rec, 'join_id'),
    state: decodeJoinState(readText(rec, 'state')),
    recordingId: readText(rec, 'recording_id'),
    reason: readText(rec, 'reason'),
    message: readText(rec, 'message'),
    giveUpAt: readText(rec, 'give_up_at'),
    retryable: readBool(rec, 'retryable'),
    action: decodeJoinAction(readText(rec, 'action'))
  };
}

/** Parses one `MeetingBooking`. */
export function parseMeetingBooking(raw: Object | undefined | null): MeetingBookingView | null {
  const rec = asRecord(raw);
  if (!rec) return null;
  const id = readText(rec, 'id');
  const provider = readText(rec, 'provider');
  if (!id || !provider) return null;
  let next: MeetingBookingOccurrenceView | null = null;
  const nextRec = asRecord(rec['next'] as Object);
  if (nextRec) {
    const start = readText(nextRec, 'start');
    if (start) {
      const rawJoinState = readText(nextRec, 'join_state');
      next = {
        eventId: readText(nextRec, 'event_id'),
        start: start,
        end: readText(nextRec, 'end'),
        joinId: readText(nextRec, 'join_id'),
        joinState: rawJoinState ? decodeJoinState(rawJoinState) : ''
      };
    }
  }
  return {
    id: id,
    provider: provider,
    repeat: decodeBookingRepeat(readText(rec, 'repeat')),
    source: decodeBookingSource(readText(rec, 'source')),
    title: readText(rec, 'title'),
    isPrivate: readBool(rec, 'private'),
    meetingDisplay: readText(rec, 'meeting_display'),
    createdAt: readText(rec, 'created_at'),
    next: next,
    overlaps: readStringArray(rec, 'overlaps'),
    overlapFirst: readBool(rec, 'overlap_first'),
    passcodeUnreadable: readBool(rec, 'passcode_unreadable')
  };
}

/** Parses `MeetingBookings` (`bookings: [...]`). */
export function parseMeetingBookings(raw: Object | undefined | null): MeetingBookingsView {
  const rec = asRecord(raw);
  const bookings: MeetingBookingView[] = [];
  if (rec && Array.isArray(rec['bookings'])) {
    const items = rec['bookings'] as Object[];
    for (let i = 0; i < items.length; i += 1) {
      const parsed = parseMeetingBooking(items[i]);
      if (parsed) bookings.push(parsed);
    }
  }
  return { bookings: bookings };
}

/** Decodes `MeetingsError.code`. */
export function decodeMeetingsErrorCode(raw: string): MeetingsErrorCodeValue {
  const clean = (raw || '').trim();
  for (let i = 0; i < KNOWN_ERROR_CODES.length; i += 1) {
    if (KNOWN_ERROR_CODES[i] === clean) return KNOWN_ERROR_CODES[i];
  }
  return 'unknown';
}

/** Hides meetings UI when hub reports `forbidden` or `meetings_off`. */
export function shouldHideMeetingsForError(code: MeetingsErrorCodeValue): boolean {
  return code === 'forbidden' || code === 'meetings_off';
}

/** Renders a provider id as a small human label while passing unknown IDs verbatim. */
export function formatProviderLabel(providerId: string): string {
  const clean = (providerId || '').trim();
  if (!clean) return '';
  if (clean === 'feishu') return 'Feishu';
  if (clean === 'lark') return 'Lark';
  if (clean === 'zoom') return 'Zoom';
  if (clean === 'teams') return 'Teams';
  if (clean === 'tencent' || clean === 'wemeet') return 'Tencent Meeting';
  return clean;
}

/** Never leak private calendar event titles to shared surfaces, notifications, or widgets. */
export function sanitizeSharedMeetingTitle(title: string, isPrivate: boolean, fallbackTitle: string): string {
  if (isPrivate) return fallbackTitle;
  const clean = (title || '').trim();
  return clean || fallbackTitle;
}

/** Whether a booked or upcoming overlapping meeting will defer to an earlier booking. */
export function needsBookingOverlapNotice(overlaps: readonly string[], overlapFirst: boolean): boolean {
  return overlaps.length > 0 && !overlapFirst;
}

/** True only when calendar is `needs_grant` and no grant is already pending. */
export function shouldOfferCalendarGrant(status: MeetingProviderView): boolean {
  return status.calendar === 'needs_grant' && !status.grantPending;
}

/** Returns existing authorization link if pending; never issue a new grant request when present. */
export function resolveGrantResumeLink(status: MeetingProviderView): string {
  if (status.calendar !== 'needs_grant' || !status.grantPending) return '';
  return status.grantLink;
}

/** Validates HTTP(S) external grant URLs before handing to OS browser launch. */
export function isSafeExternalGrantUrl(rawUrl: string): boolean {
  const clean = (rawUrl || '').trim().toLowerCase();
  return clean.startsWith('https://') || clean.startsWith('http://');
}
