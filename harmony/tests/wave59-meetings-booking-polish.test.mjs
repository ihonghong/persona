import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolve } from 'node:path';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ets') && specifier === '../platform/HubTransport') {
      return { url: 'wave59:http-client', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (existsSync(new URL(base.href + '.ts'))) return { url: base.href + '.ts', shortCircuit: true };
      if (existsSync(new URL(base.href + '.ets'))) return { url: base.href + '.ets', shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'wave59:http-client') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'failed', resultUnknown = false, resultPending = false, userMessage = '') {
              super(code);
              this.status = status;
              this.code = code;
              this.resultUnknown = resultUnknown;
              this.resultPending = resultPending;
              this.userMessage = userMessage;
            }
          }
        `
      };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const cleaned = readFileSync(new URL(url), 'utf8')
      .replace(/@ObservedV2\s*/g, '')
      .replace(/@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(cleaned), shortCircuit: true };
  }
});

const meetings = await import('../entry/src/main/ets/core/MeetingsBooking.ts');
const { MeetingsBookingModel } = await import('../entry/src/main/ets/models/MeetingsBookingModel.ets');
const { HttpFailure } = await import('wave59:http-client');

const repoRoot = resolve(import.meta.dirname, '../..');
const harmonyRoot = resolve(repoRoot, 'harmony');
const etsRoot = resolve(harmonyRoot, 'entry/src/main/ets');
const resRoot = resolve(harmonyRoot, 'entry/src/main/resources');

test('Part A/B1: MeetingsBooking parses every case from spec/fixtures/meetings/values.json', () => {
  const fixtureRaw = readFileSync(resolve(repoRoot, 'spec/fixtures/meetings/values.json'), 'utf8');
  const fixture = JSON.parse(fixtureRaw);
  const byName = new Map(fixture.cases.map((c) => [c.name, c.expected.value]));

  const upcoming = meetings.parseMeetingsUpcoming(byName.get('upcoming'));
  assert.equal(upcoming.providers.length, 1);
  assert.equal(upcoming.providers[0].provider, 'feishu');
  assert.equal(upcoming.providers[0].calendar, 'ready');
  assert.equal(upcoming.events.length, 2);
  assert.equal(upcoming.events[0].title, 'Weekly sync');
  assert.equal(upcoming.events[0].repeating, true);
  assert.equal(upcoming.events[0].bookingId, '0b7e3c52-9d1a-4f60-8e2b-6c5d4a3b2f10');
  assert.deepEqual(upcoming.events[1].overlaps, ['0b7e3c52-9d1a-4f60-8e2b-6c5d4a3b2f10']);
  assert.equal(meetings.needsBookingOverlapNotice(upcoming.events[1].overlaps, upcoming.events[1].overlapFirst), true);

  const needsGrant = meetings.parseMeetingsUpcoming(byName.get('upcoming_needs_grant'));
  assert.equal(needsGrant.providers[0].calendar, 'needs_grant');
  assert.equal(needsGrant.providers[0].grantPending, true);
  assert.equal(needsGrant.providers[0].grantLink, 'https://accounts.example.com/device?code=ABCD');
  assert.equal(meetings.shouldOfferCalendarGrant(needsGrant.providers[0]), false);
  assert.equal(meetings.resolveGrantResumeLink(needsGrant.providers[0]), 'https://accounts.example.com/device?code=ABCD');

  const series = meetings.parseMeetingBooking(byName.get('booking_series'));
  assert.ok(series);
  assert.equal(series.repeat, 'series');
  assert.equal(series.source, 'owner');
  assert.equal(series.next?.eventId, 'a1b2c3d4-0000-4000-8000-000000000001_1765785600');

  const handed = meetings.parseMeetingBooking(byName.get('booking_handed_over'));
  assert.ok(handed);
  assert.equal(handed.source, 'chat');
  assert.equal(handed.next?.joinId, '7c1d2e3f-4a5b-4c6d-8e7f-90a1b2c3d4e5');

  const emptyBookings = meetings.parseMeetingBookings(byName.get('bookings'));
  assert.equal(emptyBookings.bookings.length, 0);

  const waitingJoin = meetings.parseMeetingJoin(byName.get('join_waiting'));
  assert.equal(waitingJoin.state, 'waiting');
  assert.equal(waitingJoin.giveUpAt, '2026-12-16T03:30:00Z');

  const joined = meetings.parseMeetingJoin(byName.get('join_joined'));
  assert.equal(joined.state, 'joined');
  assert.equal(joined.recordingId, '7c1d2e3f-4a5b-4c6d-8e7f-90a1b2c3d4e5');

  const failedPasscode = meetings.parseMeetingJoin(byName.get('join_failed_passcode'));
  assert.equal(failedPasscode.state, 'failed');
  assert.equal(failedPasscode.action, 'passcode');
  assert.equal(failedPasscode.retryable, true);

  assert.equal(meetings.parseMeetingCalendarGrantLink(byName.get('grant_link')), 'https://accounts.example.com/device?code=ABCD');
  const errCode = meetings.decodeMeetingsErrorCode(byName.get('refused_off').code);
  assert.equal(errCode, 'meetings_off');
  assert.equal(meetings.shouldHideMeetingsForError(errCode), true);
  assert.equal(meetings.shouldHideMeetingsForError(meetings.decodeMeetingsErrorCode('forbidden')), true);
  assert.equal(meetings.shouldHideMeetingsForError(meetings.decodeMeetingsErrorCode('unavailable')), false);
});

test('Part B2: Request builders, URL helpers, privacy guards, and unknown source/provider fallbacks', () => {
  assert.equal(meetings.isMeetingsJoinSupported(['meetings_join']), true);
  assert.equal(meetings.isMeetingsJoinSupported(['lark_meeting_join']), false);

  assert.equal(meetings.meetingsUpcomingPath(0), '/api/v1/meetings/upcoming?days=1');
  assert.equal(meetings.meetingsUpcomingPath(99, '2026-12-29T08:00:00Z'),
    '/api/v1/meetings/upcoming?days=38&from=2026-12-29T08%3A00%3A00Z');
  assert.equal(meetings.meetingsJoinPollPath('id with space'), '/api/v1/meetings/joins/id%20with%20space');
  assert.equal(meetings.meetingsBookingCancelPath('bk1', 'series'), '/api/v1/meetings/bookings/bk1?repeat=series');
  assert.equal(meetings.meetingsBookingSkipPath('bk1'), '/api/v1/meetings/bookings/bk1/skip');

  const tooLongPass = 'x'.repeat(65);
  assert.equal(meetings.buildMeetingJoinInputRequest('123456789', tooLongPass), null);
  assert.deepEqual(meetings.buildMeetingBookingEventRequest('feishu', 'ev1', 'series'), {
    provider: 'feishu',
    event_id: 'ev1',
    repeat: 'series'
  });

  const nowMs = Date.parse('2026-12-16T00:00:00Z');
  assert.deepEqual(
    meetings.buildMeetingBookingTypedRequest('https://vc.feishu.cn/j/123456789', '2026-12-18T09:00:00Z', '', '', nowMs),
    { input: 'https://vc.feishu.cn/j/123456789', start: '2026-12-18T09:00:00Z' }
  );
  assert.equal(
    meetings.buildMeetingBookingTypedRequest('https://vc.feishu.cn/j/123456789', '2028-02-01T00:00:00Z', '', '', nowMs),
    null
  );

  // Unknown source maps to owner per schema, unknown provider renders verbatim, private title is masked for shared surfaces
  const unknownBooking = meetings.parseMeetingBooking({
    id: 'bk-unknown',
    provider: 'acme_vc',
    repeat: 'once',
    source: 'future_source',
    title: 'Secret Board',
    private: true,
    created_at: '2026-12-16T00:00:00Z'
  });
  assert.equal(unknownBooking?.source, 'owner');
  assert.equal(meetings.formatProviderLabel('acme_vc'), 'acme_vc');
  assert.equal(meetings.formatProviderLabel('feishu'), 'Feishu');
  assert.equal(meetings.sanitizeSharedMeetingTitle('Secret Board', true, 'Private meeting'), 'Private meeting');
  assert.equal(meetings.isSafeExternalGrantUrl('https://accounts.example.com/auth'), true);
  assert.equal(meetings.isSafeExternalGrantUrl('javascript:alert(1)'), false);
});

test('Part B3: MeetingsBookingModel concurrency guards, loadMoreUpcoming, retryLastJoin, and error hiding', async () => {
  const calls = [];
  const mockModel = {
    connected: true,
    demo: false,
    features: ['meetings_join'],
    connectionGeneration: () => 1,
    scope: () => 'hub-a',
    owns: (gen, scope) => gen === 1 && scope === 'hub-a',
    repo: () => ({
      call: async (path, method, body) => {
        calls.push({ path, method, body });
        if (path.startsWith('/api/v1/meetings/upcoming') && method === 'GET') {
          if (!path.includes('from=')) {
            return {
              providers: [{ provider: 'feishu', calendar: 'ready' }],
              events: [{ provider: 'feishu', event_id: 'ev1', title: 'Sync 1', start: '2026-12-17T02:00:00Z', end: '2026-12-17T03:00:00Z', repeating: true }],
              until: '2026-12-31T00:00:00Z'
            };
          }
          return {
            providers: [{ provider: 'feishu', calendar: 'ready' }],
            events: [{ provider: 'feishu', event_id: 'ev2', title: 'Sync 2', start: '2027-01-02T02:00:00Z', end: '2027-01-02T03:00:00Z' }],
            until: '2027-01-14T00:00:00Z'
          };
        }
        if (path === '/api/v1/meetings/bookings' && method === 'GET') {
          return { bookings: [] };
        }
        if (path === '/api/v1/meetings/bookings' && method === 'POST') {
          return { id: 'bk1', provider: 'feishu', repeat: 'series', source: 'owner', created_at: '2026-12-17T00:00:00Z' };
        }
        if (path === '/api/v1/meetings/join' && method === 'POST') {
          if (!body?.passcode) {
            return { provider: 'feishu', state: 'failed', reason: 'password_required', message: 'Passcode needed', retryable: true, action: 'passcode' };
          }
          return { provider: 'feishu', join_id: 'j1', state: 'joined', recording_id: 'rec1' };
        }
        throw new HttpFailure(409, 'meetings_off', false, false, 'Disabled');
      }
    })
  };

  const bm = new MeetingsBookingModel();
  await bm.refresh(mockModel);
  assert.equal(bm.loading, false);
  assert.equal(bm.events.length, 1);
  assert.equal(bm.until, '2026-12-31T00:00:00Z');

  // Booking triggers internal refresh without breaking outer mutation guard (submittingBooking must reset false)
  const created = await bm.bookOccurrence(mockModel, 'feishu', 'ev1', 'series');
  assert.ok(created);
  assert.equal(bm.submittingBooking, false);
  assert.equal(bm.loading, false);

  await bm.loadMoreUpcoming(mockModel);
  assert.equal(bm.events.length, 2);
  assert.equal(bm.events[1].eventId, 'ev2');
  assert.equal(bm.until, '2027-01-14T00:00:00Z');

  // Join failure -> retryLastJoin with passcode succeeds
  const firstJoin = await bm.joinOccurrence(mockModel, 'feishu', 'ev1');
  assert.equal(firstJoin?.state, 'failed');
  assert.equal(firstJoin?.action, 'passcode');
  const retriedJoin = await bm.retryLastJoin(mockModel, '4321');
  assert.equal(retriedJoin?.state, 'joined');
  assert.equal(retriedJoin?.recordingId, 'rec1');

  // meetings_off hides UI availability
  await bm.skipBookingOccurrence(mockModel, 'bk1');
  assert.equal(bm.hiddenByError, true);
  assert.equal(bm.isAvailable(mockModel), false);
});

test('Part B4/C/D: 4-locale key parity, Mate X7 polish, ArkTS warning fixes, and schema codegen', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = locales.map((loc) => {
    const raw = JSON.parse(readFileSync(resolve(resRoot, loc, 'element/wave59_meetings_booking.json'), 'utf8'));
    assert.ok(Array.isArray(raw.string) && raw.string.length >= 36, `${loc} should have >=36 strings`);
    for (const entry of raw.string) {
      assert.ok(typeof entry.name === 'string' && entry.name.length > 0);
      assert.ok(typeof entry.value === 'string' && entry.value.trim().length > 0);
    }
    return new Set(raw.string.map((s) => s.name));
  });
  for (let i = 1; i < keySets.length; i += 1) {
    assert.deepEqual([...keySets[i]].sort(), [...keySets[0]].sort(), `${locales[i]} locale keys mismatch base`);
  }

  const wireSrc = readFileSync(resolve(etsRoot, 'models/MeetingsWire.ets'), 'utf8');
  assert.match(wireSrc, /export interface MeetingsUpcoming/);
  assert.match(wireSrc, /export interface MeetingBooking/);

  const knowledgeSrc = readFileSync(resolve(etsRoot, 'components/KnowledgeWorkspacePage.ets'), 'utf8');
  assert.match(knowledgeSrc, /MeetingsBookingSection\(\{/);
  assert.match(knowledgeSrc, /isMeetingsJoinSupported\(this\.model\.features\)/);

  const viewCardSrc = readFileSync(resolve(etsRoot, 'components/AssistantViewCard.ets'), 'utf8');
  assert.match(viewCardSrc, /hasDuplicateLeadingHeaderTitle/);

  const overlaySrc = readFileSync(resolve(etsRoot, 'components/ShellOverlayHost.ets'), 'utf8');
  assert.match(overlaySrc, /this\.isWide \? \(this\.model\.demo \? 46 : 12\)/);

  const bookingUiSrc = readFileSync(resolve(etsRoot, 'components/MeetingsBookingSection.ets'), 'utf8');
  assert.doesNotMatch(bookingUiSrc, /\bButton\s*\(/);
  assert.doesNotMatch(bookingUiSrc, /\.onClick\s*\(/);

  const primSrc = readFileSync(resolve(etsRoot, 'components/AssistantV14Primitives.ets'), 'utf8');
  assert.match(primSrc, /@Monitor\('item', 'env\.dark'\)/);
});
