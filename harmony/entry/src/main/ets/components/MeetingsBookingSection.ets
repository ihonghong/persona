/**
 * Read-only Recordings tab overview of online-meeting calendar grant state,
 * active joins, booked meetings, and upcoming calendar occurrences (`meetings_join`).
 */
import { LengthMetrics } from '@kit.ArkUI';
import {
  formatProviderLabel,
  needsBookingOverlapNotice,
  type MeetingBookingView,
  type MeetingJoinView,
  type MeetingOccurrenceView,
  type MeetingProviderView
} from '../core/MeetingsBooking';
import { Colors } from '../design/Colors';
import { PhoneSectionTitle, PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { MeetingsBookingModel } from '../models/MeetingsBookingModel';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct MeetingsBookingSection {
  @Require @Param model: ClientModel;
  @Require @Param bookingsModel: MeetingsBookingModel;
  @Param compact: boolean = false;

  @Local private environment: NativeEnvironment = nativeEnvironment;

  aboutToAppear(): void {
    if (this.bookingsModel.isAvailable(this.model) && !this.bookingsModel.loading &&
      this.bookingsModel.providers.length === 0 && this.bookingsModel.bookings.length === 0) {
      void this.bookingsModel.refresh(this.model);
    }
  }

  private sourceBadgeText(source: string): string {
    if (source === 'chat') return tr('meetings_source_chat');
    if (source === 'rule') return tr('meetings_source_rule');
    return tr('meetings_source_owner');
  }

  @Builder
  private activeJoinCard(join: MeetingJoinView) {
    Column({ space: 8 }) {
      Row({ space: 8 }) {
        Text(formatProviderLabel(join.provider))
          .fontSize(Tokens.typeSize('label', this.compact))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.link)
          .padding({ left: 8, right: 8, top: 2, bottom: 2 })
          .borderRadius(Tokens.radiusCapsule)
          .backgroundColor(Colors.accentWell)
        Text(join.state === 'waiting'
          ? tr('meetings_join_state_waiting')
          : join.state === 'joined'
            ? tr('meetings_join_state_joined')
            : join.state === 'cancelled'
              ? tr('meetings_join_state_cancelled')
              : tr('meetings_join_state_failed'))
          .fontSize(Tokens.typeSize('bodyUi', this.compact))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontWeight(FontWeight.Medium)
          .fontColor(join.state === 'failed' ? Colors.danger : Colors.ink)
          .layoutWeight(1)
      }.width('100%').alignItems(VerticalAlign.Center)

      if (join.message) {
        Text(join.message)
          .fontSize(Tokens.typeSize('secondary', this.compact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(join.state === 'failed' ? Colors.danger : Colors.secondary)
          .width('100%')
      }

      if (join.state === 'waiting' && join.giveUpAt) {
        Text(tr('meetings_join_waiting_until').replace('{time}', join.giveUpAt))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(Colors.secondary)
          .width('100%')
      }
    }
    .width('100%')
    .padding(14)
    .borderRadius(PhoneStyle.cardRadius)
    .backgroundColor(Colors.surface)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
    .shadow(PhoneStyle.cardElevation(this.environment.dark))
    .id('meetings.join.active_card')
  }

  @Builder
  private calendarGrantRow(status: MeetingProviderView) {
    Column({ space: 2 }) {
      Text(formatProviderLabel(status.provider) + ' · ' + tr('meetings_calendar_access_title'))
        .fontSize(Tokens.typeSize('bodyUi', this.compact))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.ink)
      Text(status.grantPending ? tr('meetings_calendar_grant_pending') : tr('meetings_calendar_grant_needed'))
        .fontSize(Tokens.typeSize('caption', this.compact))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.secondary)
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .padding(14)
    .borderRadius(PhoneStyle.cardRadius)
    .backgroundColor(Colors.surface)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
    .id('meetings.grant.row.' + status.provider)
  }

  @Builder
  private bookingCard(booking: MeetingBookingView) {
    Column({ space: 6 }) {
      Flex({ direction: FlexDirection.Row, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(6) } }) {
        Text(booking.title || booking.meetingDisplay || formatProviderLabel(booking.provider))
          .fontSize(Tokens.typeSize('bodyUi', this.compact))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .maxLines(2)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .layoutWeight(1)
        Text(booking.repeat === 'series' ? tr('meetings_repeat_series') : tr('meetings_repeat_once'))
          .fontSize(Tokens.typeSize('label', this.compact))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.link)
          .padding({ left: 6, right: 6, top: 2, bottom: 2 })
          .borderRadius(Tokens.radiusCapsule)
          .backgroundColor(Colors.accentWell)
        Text(this.sourceBadgeText(booking.source))
          .fontSize(Tokens.typeSize('label', this.compact))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.secondary)
          .padding({ left: 6, right: 6, top: 2, bottom: 2 })
          .borderRadius(Tokens.radiusCapsule)
          .backgroundColor(Colors.v35Wash)
      }.width('100%')

      Text([formatProviderLabel(booking.provider), booking.meetingDisplay, booking.next?.start || ''].filter((s: string) => !!s).join(' · '))
        .fontSize(Tokens.typeSize('caption', this.compact))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(Colors.secondary)
        .width('100%')

      if (booking.passcodeUnreadable) {
        Text(tr('meetings_booking_passcode_unreadable'))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.danger)
          .width('100%')
      }

      if (needsBookingOverlapNotice(booking.overlaps, booking.overlapFirst)) {
        Text(tr('meetings_booking_overlap_deferred'))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      }
    }
    .width('100%')
    .padding(14)
    .borderRadius(PhoneStyle.cardRadius)
    .backgroundColor(Colors.surface)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
    .id('meetings.booking.row.' + booking.id)
  }

  @Builder
  private upcomingEventCard(ev: MeetingOccurrenceView) {
    Column({ space: 6 }) {
      Flex({ direction: FlexDirection.Row, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(6) } }) {
        Text(ev.title || ev.meetingDisplay || formatProviderLabel(ev.provider))
          .fontSize(Tokens.typeSize('bodyUi', this.compact))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .maxLines(2)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .layoutWeight(1)
        if (ev.bookingId) {
          Text(ev.bookingRepeat === 'series' ? tr('meetings_repeat_series') : tr('meetings_repeat_once'))
            .fontSize(Tokens.typeSize('label', this.compact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.link)
            .padding({ left: 6, right: 6, top: 2, bottom: 2 })
            .borderRadius(Tokens.radiusCapsule)
            .backgroundColor(Colors.accentWell)
        }
        Text(formatProviderLabel(ev.provider))
          .fontSize(Tokens.typeSize('label', this.compact))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.secondary)
          .padding({ left: 6, right: 6, top: 2, bottom: 2 })
          .borderRadius(Tokens.radiusCapsule)
          .backgroundColor(Colors.v35Wash)
      }.width('100%')

      Text([ev.start, ev.meetingDisplay, ev.organizerName].filter((s: string) => !!s).join(' · '))
        .fontSize(Tokens.typeSize('caption', this.compact))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(Colors.secondary)
        .width('100%')

      if (needsBookingOverlapNotice(ev.overlaps, ev.overlapFirst)) {
        Text(tr('meetings_booking_overlap_deferred'))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      }
    }
    .width('100%')
    .padding(14)
    .borderRadius(PhoneStyle.cardRadius)
    .backgroundColor(Colors.surface)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
    .id('meetings.upcoming.row.' + ev.eventId)
  }

  build() {
    Column({ space: 10 }) {
      PhoneSectionTitle({ text: tr('meetings_booking_section_title') })

      if (this.bookingsModel.errorText) {
        Text(this.bookingsModel.errorText)
          .fontSize(Tokens.typeSize('secondary', this.compact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.danger)
          .padding({ left: 14, right: 14, top: 8, bottom: 8 })
          .width('100%')
          .borderRadius(Tokens.radiusControl)
          .backgroundColor(Colors.dangerWash)
          .id('meetings.booking.error')
      }

      ForEach(this.bookingsModel.providers.filter((p: MeetingProviderView) => p.calendar === 'needs_grant'),
        (status: MeetingProviderView) => {
          this.calendarGrantRow(status);
        }, (status: MeetingProviderView) => status.provider + ':' + status.calendar + ':' + (status.grantPending ? '1' : '0'))

      if (this.bookingsModel.activeJoin) {
        this.activeJoinCard(this.bookingsModel.activeJoin)
      }

      if (this.bookingsModel.bookings.length > 0) {
        Text(tr('meetings_booked_heading'))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.secondary)
          .padding({ left: 4, top: 4 })
          .width('100%')
        ForEach(this.bookingsModel.bookings, (booking: MeetingBookingView) => {
          this.bookingCard(booking);
        }, (booking: MeetingBookingView) => booking.id + ':' + booking.repeat + ':' + (booking.next?.start || '') + ':' + (booking.passcodeUnreadable ? '1' : '0'))
      }

      if (this.bookingsModel.events.length > 0) {
        Text(tr('meetings_upcoming_heading'))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.secondary)
          .padding({ left: 4, top: 4 })
          .width('100%')
        ForEach(this.bookingsModel.events, (ev: MeetingOccurrenceView) => {
          this.upcomingEventCard(ev);
        }, (ev: MeetingOccurrenceView) => ev.provider + ':' + ev.eventId + ':' + ev.bookingId + ':' + ev.joinState)
      }
    }
    .width('100%')
    .id('meetings.booking.section')
  }
}
