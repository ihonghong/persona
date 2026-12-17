/**
 * Hub state model for unified multi-provider meeting joining & booking ahead
 * (`schema/wire/meetings.schema.json`).
 */
import { HttpFailure } from '../platform/HubTransport';
import {
  buildMeetingBookingEventRequest,
  buildMeetingBookingSkipRequest,
  buildMeetingBookingTypedRequest,
  buildMeetingCalendarGrantRequest,
  buildMeetingJoinEventRequest,
  buildMeetingJoinInputRequest,
  decodeMeetingsErrorCode,
  isMeetingsJoinSupported,
  MEETINGS_BOOKINGS_PATH,
  MEETINGS_CALENDAR_GRANT_PATH,
  MEETINGS_JOIN_PATH,
  meetingsBookingCancelPath,
  meetingsBookingSkipPath,
  meetingsJoinPollPath,
  meetingsUpcomingPath,
  parseMeetingBooking,
  parseMeetingBookings,
  parseMeetingCalendarGrantLink,
  parseMeetingJoin,
  parseMeetingsUpcoming,
  resolveGrantResumeLink,
  shouldHideMeetingsForError,
  shouldOfferCalendarGrant,
  type MeetingBookingRepeatValue,
  type MeetingBookingView,
  type MeetingJoinView,
  type MeetingOccurrenceView,
  type MeetingProviderView,
  type MeetingsErrorCodeValue
} from '../core/MeetingsBooking';
import type { ClientModel } from './ClientModel';

interface LastJoinTarget {
  readonly provider: string;
  readonly eventId: string;
  readonly input: string;
}

@ObservedV2
export class MeetingsBookingModel {
  @Trace hiddenByError: boolean = false;
  @Trace providers: MeetingProviderView[] = [];
  @Trace events: MeetingOccurrenceView[] = [];
  @Trace bookings: MeetingBookingView[] = [];
  @Trace until: string = '';
  @Trace loading: boolean = false;
  @Trace loadingMore: boolean = false;
  @Trace submittingJoin: boolean = false;
  @Trace submittingBooking: boolean = false;
  @Trace mutatingBookingId: string = '';
  @Trace cancellingJoin: boolean = false;
  @Trace activeJoin: MeetingJoinView | null = null;
  @Trace lastGrantLink: string = '';
  @Trace errorText: string = '';
  @Trace lastErrorCode: MeetingsErrorCodeValue | '' = '';
  private refreshSerial: number = 0;
  private mutationSerial: number = 0;
  private lastJoinTarget: LastJoinTarget | null = null;

  isAvailable(model: ClientModel): boolean {
    return model.connected && !model.demo && isMeetingsJoinSupported(model.features) && !this.hiddenByError;
  }

  reset(): void {
    this.refreshSerial += 1;
    this.mutationSerial += 1;
    this.hiddenByError = false;
    this.providers = [];
    this.events = [];
    this.bookings = [];
    this.until = '';
    this.loading = false;
    this.loadingMore = false;
    this.submittingJoin = false;
    this.submittingBooking = false;
    this.mutatingBookingId = '';
    this.cancellingJoin = false;
    this.activeJoin = null;
    this.lastGrantLink = '';
    this.errorText = '';
    this.lastErrorCode = '';
    this.lastJoinTarget = null;
  }

  private captureRefreshGuard(model: ClientModel): () => boolean {
    const seq = ++this.refreshSerial;
    const gen = model.connectionGeneration();
    const scope = model.scope();
    return (): boolean => this.refreshSerial === seq && model.owns(gen, scope);
  }

  private captureMutationGuard(model: ClientModel): () => boolean {
    const seq = ++this.mutationSerial;
    const gen = model.connectionGeneration();
    const scope = model.scope();
    return (): boolean => this.mutationSerial === seq && model.owns(gen, scope);
  }

  private handleHttpError(error: Object): void {
    if (error instanceof HttpFailure) {
      const code = decodeMeetingsErrorCode(error.code || '');
      this.lastErrorCode = code;
      if (shouldHideMeetingsForError(code)) {
        this.hiddenByError = true;
      }
      this.errorText = error.userMessage || error.code || 'failed';
    } else if (error instanceof Error) {
      this.lastErrorCode = 'unknown';
      this.errorText = error.message || 'failed';
    } else {
      this.lastErrorCode = 'unknown';
      this.errorText = 'failed';
    }
  }

  async refresh(model: ClientModel, days: number = 14): Promise<void> {
    if (!model.connected || model.demo || !isMeetingsJoinSupported(model.features)) {
      this.reset();
      return;
    }
    const current = this.captureRefreshGuard(model);
    this.loading = true;
    this.errorText = '';
    this.lastErrorCode = '';
    try {
      const upcomingRes = await model.repo().call(meetingsUpcomingPath(days), 'GET', undefined, '', current);
      if (!current()) return;
      const upcoming = parseMeetingsUpcoming(upcomingRes);
      this.providers = upcoming.providers.slice();
      this.events = upcoming.events.slice();
      this.until = upcoming.until;
      const bookingsRes = await model.repo().call(MEETINGS_BOOKINGS_PATH, 'GET', undefined, '', current);
      if (!current()) return;
      this.bookings = parseMeetingBookings(bookingsRes).bookings.slice();
    } catch (error) {
      if (!current()) return;
      this.handleHttpError(error as Object);
    } finally {
      if (current()) this.loading = false;
    }
  }

  async loadMoreUpcoming(model: ClientModel, days: number = 14): Promise<void> {
    const prevUntil = this.until.trim();
    if (!prevUntil || !this.isAvailable(model)) return;
    const current = this.captureRefreshGuard(model);
    this.loadingMore = true;
    this.errorText = '';
    this.lastErrorCode = '';
    try {
      const res = await model.repo().call(meetingsUpcomingPath(days, prevUntil), 'GET', undefined, '', current);
      if (!current()) return;
      const upcoming = parseMeetingsUpcoming(res);
      const seen: Set<string> = new Set<string>();
      const merged: MeetingOccurrenceView[] = [];
      for (let i = 0; i < this.events.length; i += 1) {
        const ev = this.events[i];
        const key = ev.provider + ':' + ev.eventId;
        if (!seen.has(key)) {
          seen.add(key);
          merged.push(ev);
        }
      }
      for (let i = 0; i < upcoming.events.length; i += 1) {
        const ev = upcoming.events[i];
        const key = ev.provider + ':' + ev.eventId;
        if (!seen.has(key)) {
          seen.add(key);
          merged.push(ev);
        }
      }
      this.events = merged;
      if (upcoming.providers.length > 0) {
        this.providers = upcoming.providers.slice();
      }
      if (upcoming.events.length === 0 || !upcoming.until || upcoming.until === prevUntil) {
        this.until = '';
      } else {
        this.until = upcoming.until;
      }
    } catch (error) {
      if (!current()) return;
      this.handleHttpError(error as Object);
    } finally {
      if (current()) this.loadingMore = false;
    }
  }

  async requestCalendarGrant(model: ClientModel, status: MeetingProviderView): Promise<string> {
    if (!this.isAvailable(model)) return '';
    const existing = resolveGrantResumeLink(status);
    if (existing) {
      this.lastGrantLink = existing;
      return existing;
    }
    if (!shouldOfferCalendarGrant(status)) return '';
    const body = buildMeetingCalendarGrantRequest(status.provider);
    if (!body) return '';
    const current = this.captureMutationGuard(model);
    this.errorText = '';
    try {
      const res = await model.repo().call(MEETINGS_CALENDAR_GRANT_PATH, 'POST', body, '', current);
      if (!current()) return '';
      const link = parseMeetingCalendarGrantLink(res);
      if (link) {
        this.lastGrantLink = link;
      }
      return link;
    } catch (error) {
      if (!current()) return '';
      this.handleHttpError(error as Object);
      return '';
    }
  }

  async joinOccurrence(
    model: ClientModel,
    provider: string,
    eventId: string,
    passcode: string = ''
  ): Promise<MeetingJoinView | null> {
    const body = buildMeetingJoinEventRequest(provider, eventId, passcode);
    if (!body) {
      this.errorText = 'invalid_request';
      return null;
    }
    this.lastJoinTarget = { provider: provider.trim(), eventId: eventId.trim(), input: '' };
    return await this.submitJoin(model, body);
  }

  async joinByInput(
    model: ClientModel,
    rawInput: string,
    passcode: string = '',
    provider: string = ''
  ): Promise<MeetingJoinView | null> {
    const body = buildMeetingJoinInputRequest(rawInput, passcode, provider);
    if (!body) {
      this.errorText = 'invalid_request';
      return null;
    }
    this.lastJoinTarget = { provider: provider.trim(), eventId: '', input: rawInput.trim() };
    return await this.submitJoin(model, body);
  }

  async retryLastJoin(model: ClientModel, passcode: string = ''): Promise<MeetingJoinView | null> {
    const target = this.lastJoinTarget;
    if (!target) return null;
    if (target.eventId) {
      return await this.joinOccurrence(model, target.provider, target.eventId, passcode);
    }
    if (target.input) {
      return await this.joinByInput(model, target.input, passcode, target.provider);
    }
    return null;
  }

  private async submitJoin(model: ClientModel, body: Record<string, Object>): Promise<MeetingJoinView | null> {
    if (!this.isAvailable(model)) return null;
    const current = this.captureMutationGuard(model);
    this.submittingJoin = true;
    this.errorText = '';
    this.lastErrorCode = '';
    try {
      const res = await model.repo().call(MEETINGS_JOIN_PATH, 'POST', body, '', current);
      if (!current()) return null;
      const join = parseMeetingJoin(res);
      this.activeJoin = join;
      return join;
    } catch (error) {
      if (!current()) return null;
      this.handleHttpError(error as Object);
      return null;
    } finally {
      if (current()) this.submittingJoin = false;
    }
  }

  async pollActiveJoin(model: ClientModel): Promise<MeetingJoinView | null> {
    const joinId = this.activeJoin?.joinId || '';
    const path = meetingsJoinPollPath(joinId);
    if (!path || !model.connected) return null;
    const current = this.captureMutationGuard(model);
    try {
      const res = await model.repo().call(path, 'GET', undefined, '', current);
      if (!current()) return null;
      const updated = parseMeetingJoin(res);
      this.activeJoin = updated;
      return updated;
    } catch (error) {
      if (!current()) return null;
      if (error instanceof HttpFailure && error.status === 404 &&
        decodeMeetingsErrorCode(error.code || '') === 'not_found') {
        this.activeJoin = null;
        return null;
      }
      this.handleHttpError(error as Object);
      return this.activeJoin;
    }
  }

  async cancelActiveJoin(model: ClientModel): Promise<boolean> {
    const joinId = this.activeJoin?.joinId || '';
    const path = meetingsJoinPollPath(joinId);
    if (!path || !model.connected) return false;
    const current = this.captureMutationGuard(model);
    this.cancellingJoin = true;
    this.errorText = '';
    try {
      const res = await model.repo().call(path, 'DELETE', undefined, '', current);
      if (!current()) return false;
      this.activeJoin = parseMeetingJoin(res);
      return true;
    } catch (error) {
      if (!current()) return false;
      this.handleHttpError(error as Object);
      return false;
    } finally {
      if (current()) this.cancellingJoin = false;
    }
  }

  async bookOccurrence(
    model: ClientModel,
    provider: string,
    eventId: string,
    repeat: MeetingBookingRepeatValue,
    passcode: string = ''
  ): Promise<MeetingBookingView | null> {
    const body = buildMeetingBookingEventRequest(provider, eventId, repeat, passcode);
    if (!body) {
      this.errorText = 'invalid_request';
      return null;
    }
    return await this.submitBooking(model, body);
  }

  async bookTyped(
    model: ClientModel,
    rawInput: string,
    startIso: string,
    passcode: string = '',
    provider: string = ''
  ): Promise<MeetingBookingView | null> {
    const body = buildMeetingBookingTypedRequest(rawInput, startIso, passcode, provider);
    if (!body) {
      this.errorText = 'invalid_request';
      return null;
    }
    return await this.submitBooking(model, body);
  }

  private async submitBooking(model: ClientModel, body: Record<string, Object>): Promise<MeetingBookingView | null> {
    if (!this.isAvailable(model)) return null;
    const current = this.captureMutationGuard(model);
    this.submittingBooking = true;
    this.errorText = '';
    this.lastErrorCode = '';
    try {
      const res = await model.repo().call(MEETINGS_BOOKINGS_PATH, 'POST', body, '', current);
      if (!current()) return null;
      const booking = parseMeetingBooking(res);
      await this.refresh(model);
      return booking;
    } catch (error) {
      if (!current()) return null;
      this.handleHttpError(error as Object);
      return null;
    } finally {
      if (current()) this.submittingBooking = false;
    }
  }

  async cancelBooking(
    model: ClientModel,
    bookingId: string,
    repeat: MeetingBookingRepeatValue
  ): Promise<boolean> {
    const path = meetingsBookingCancelPath(bookingId, repeat);
    if (!path || !this.isAvailable(model)) return false;
    const current = this.captureMutationGuard(model);
    this.mutatingBookingId = bookingId;
    this.errorText = '';
    try {
      const res = await model.repo().call(path, 'DELETE', undefined, '', current);
      if (!current()) return false;
      this.bookings = parseMeetingBookings(res).bookings.slice();
      await this.refresh(model);
      return true;
    } catch (error) {
      if (!current()) return false;
      this.handleHttpError(error as Object);
      return false;
    } finally {
      if (current()) this.mutatingBookingId = '';
    }
  }

  async skipBookingOccurrence(
    model: ClientModel,
    bookingId: string,
    eventId: string = ''
  ): Promise<MeetingBookingView | null> {
    const path = meetingsBookingSkipPath(bookingId);
    if (!path || !this.isAvailable(model)) return null;
    const current = this.captureMutationGuard(model);
    this.mutatingBookingId = bookingId;
    this.errorText = '';
    try {
      const body = buildMeetingBookingSkipRequest(eventId);
      const res = await model.repo().call(path, 'POST', body, '', current);
      if (!current()) return null;
      const updated = parseMeetingBooking(res);
      await this.refresh(model);
      return updated;
    } catch (error) {
      if (!current()) return null;
      this.handleHttpError(error as Object);
      return null;
    } finally {
      if (current()) this.mutatingBookingId = '';
    }
  }
}
