import { common } from '@kit.AbilityKit';
import { Colors } from '../design/Colors';
import { IconActions } from '../design/IconActions';
import { ButtonStyles } from '../design/Controls';
import { PersonaSectionLabel } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { Symbols } from '../design/Symbols';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { TokenFormat } from '../core/TokenUsage';
import {
  FLEET_CRITICAL_PERCENT,
  FLEET_CPU_WARNING_PERCENT,
  FLEET_MEMORY_WARNING_PERCENT
} from '../core/ResourcesCore';
import type {
  ResourcesFleetException,
  ResourcesSection
} from '../core/ResourcesCore';
import type {
  KBSegmentKind,
  OverviewAttentionMetricsData,
  OverviewDigestData,
  OverviewDigestItem,
  OverviewDigestReason,
  OverviewKnowledgeSegment,
  OverviewKnowledgeSummary,
  OverviewNeedsYouItem,
  OverviewScheduleItem
} from '../core/OverviewCore';
import { ClientModel } from '../models/ClientModel';
import { OverviewModel } from '../models/OverviewModel';
import {
  scheduledRunPhaseLabelKey,
  scheduledRunPhaseTone
} from '../core/ScheduledRunOutcomes';
import type { ScheduledRunPhase } from '../core/ScheduledRunOutcomes';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct OverviewPage {
  @Require @Param model: ClientModel;
  @Param active: boolean = true;
  @Event onNavigate: (kind: string, primary: string, secondary: string) => void = () => {};
  @Event onOpenResources: (section: ResourcesSection) => void = () => {};
  @Event onOpenTodos: (todoId?: string) => void = () => {};
  @Event onOpenKnowledge: () => void = () => {};
  @Event onOpenSchedules: () => void = () => {};
  @Event onOpenNotifications: () => void = () => {};
  @Event onOpenSession: (machineId: string, sessionId: string) => void = () => {};
  @Event onOpenChat: () => void = () => {};

  private triggerOpenResources(section: ResourcesSection): void {
    this.onNavigate('resources', section, '');
    this.onOpenResources(section);
  }
  private triggerOpenTodos(todoId: string = ''): void {
    this.onNavigate('todos', todoId, '');
    this.onOpenTodos(todoId || undefined);
  }
  private triggerOpenKnowledge(): void {
    this.onNavigate('knowledge', '', '');
    this.onOpenKnowledge();
  }
  private triggerOpenSchedules(): void {
    this.onNavigate('schedules', '', '');
    this.onOpenSchedules();
  }
  private triggerOpenNotifications(): void {
    this.onNavigate('notifications', '', '');
    this.onOpenNotifications();
  }
  private triggerOpenSession(machineId: string, sessionId: string): void {
    this.onNavigate('session', machineId, sessionId);
    this.onOpenSession(machineId, sessionId);
  }
  private triggerOpenChat(): void {
    this.onNavigate('chat', '', '');
    this.onOpenChat();
  }

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private overview: OverviewModel = new OverviewModel();
  @Local private paneWidth: number = 0;

  @Computed get isCompact(): boolean { return this.env.isCompactSlab || Tokens.isCompactWidth(this.paneWidth); }

  private refreshOverview(force: boolean = false): void {
    const ctx = this.getUIContext().getHostContext() as common.Context | undefined;
    this.overview.refresh(this.model, force, ctx).catch(() => undefined);
  }

  aboutToAppear(): void {
    this.refreshOverview(false);
  }

  @Monitor('model.connected', 'model.profile', 'model.demo', 'active')
  onScopeChanged(): void {
    if (this.active) {
      this.refreshOverview(false);
    }
  }

  private sidePadding(): number {
    return this.isCompact ? Tokens.spaceM : Tokens.spaceL;
  }

  private greetingText(): string {
    if (this.overview.greetingPeriod === 'morning') return tr('overview_greeting_morning');
    if (this.overview.greetingPeriod === 'afternoon') return tr('overview_greeting_afternoon');
    return tr('overview_greeting_evening');
  }

  private todayDateText(): string {
    const now = new Date();
    try {
      return now.toLocaleDateString(undefined, { weekday: 'short', month: 'short', day: 'numeric' });
    } catch (_) {
      return (now.getMonth() + 1) + '/' + now.getDate();
    }
  }

  private subtitleText(): string {
    return tr('overview_subtitle_summary')
      .replace('{todos}', String(this.overview.openTodosCount))
      .replace('{online}', String(this.overview.computers.fleet.onlineCount))
      .replace('{total}', String(this.overview.computers.fleet.totalCount));
  }

  private formatClockMs(ms: number | null): string {
    if (ms === null || !Number.isFinite(ms)) return tr('overview_today_all_day');
    const d = new Date(ms);
    return String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
  }

  private paceText(): string {
    const ahead = this.overview.tokens.today.aheadPercent;
    if (ahead === null) return '';
    if (ahead > 5) return tr('resources_tile_pace_more').replace('{percent}', String(Math.abs(ahead)));
    if (ahead < -5) return tr('resources_tile_pace_less').replace('{percent}', String(Math.abs(ahead)));
    return tr('resources_tile_pace_same');
  }

  private paceColor(): ResourceColor {
    const ahead = this.overview.tokens.today.aheadPercent;
    if (ahead === null) return Colors.secondary;
    if (ahead > 5) return Colors.working;
    if (ahead < -5) return Colors.positive;
    return Colors.secondary;
  }

  private fleetStatusText(): string {
    const f = this.overview.computers.fleet;
    if (f.totalCount === 0) return tr('overview_computers_none');
    if (f.criticalCount > 0) return tr('overview_computers_crit_count').replace('{count}', String(f.criticalCount));
    if (f.busyCount > 0) return tr('overview_computers_busy_count').replace('{count}', String(f.busyCount));
    if (f.offlineCount > 0) return tr('overview_computers_offline_count').replace('{count}', String(f.offlineCount));
    return tr('overview_computers_all_normal');
  }

  private exceptionColor(item: ResourcesFleetException): ResourceColor {
    if (item.kind === 'critical') return Colors.danger;
    if (item.kind === 'warning') return Colors.working;
    return Colors.secondary;
  }

  private exceptionMetric(item: ResourcesFleetException): string {
    if (item.kind === 'offline') return tr('offline');
    if (item.cpuPercent >= FLEET_CRITICAL_PERCENT || item.cpuPercent >= FLEET_CPU_WARNING_PERCENT) {
      return 'CPU ' + String(Math.round(item.cpuPercent)) + '%';
    }
    if (item.memoryPercent >= FLEET_CRITICAL_PERCENT || item.memoryPercent >= FLEET_MEMORY_WARNING_PERCENT) {
      return 'MEM ' + String(Math.round(item.memoryPercent)) + '%';
    }
    return String(Math.round(Math.max(item.cpuPercent, item.memoryPercent))) + '%';
  }

  private kbSegmentColor(kind: KBSegmentKind): ResourceColor {
    if (kind === 'docs') return Colors.link;
    if (kind === 'meetings' || kind === 'recordings') return Colors.ai;
    if (kind === 'people') return Colors.teal;
    if (kind === 'topics') return Colors.positive;
    if (kind === 'projects') return Colors.working;
    return Colors.secondary;
  }

  private reasonChipText(reason: OverviewDigestReason): string {
    if (!reason.code) return reason.textFallback;
    let label = '';
    if (reason.code === 'owner_decision_waiting_age') label = tr('overview_digest_reason_owner_decision_waiting_age');
    else if (reason.code === 'acceptance_waiting_age') label = tr('overview_digest_reason_acceptance_waiting_age');
    else if (reason.code === 'irreversible') label = tr('overview_digest_reason_irreversible');
    else if (reason.code === 'overdue') label = tr('overview_digest_reason_overdue');
    else if (reason.code === 'lifecycle_expired') label = tr('overview_digest_reason_lifecycle_expired');
    else if (reason.code === 'lifecycle_needs_recheck') label = tr('overview_digest_reason_lifecycle_needs_recheck');
    else if (reason.code === 'recipient_invalid') label = tr('overview_digest_reason_recipient_invalid');
    else if (reason.code === 'blocks_children') {
      label = reason.count > 0
        ? tr('overview_digest_reason_blocks_children').replace('{count}', String(reason.count))
        : tr('overview_digest_reason_blocks_children_plain');
    } else if (reason.code === 'p0_card') label = tr('overview_digest_reason_p0_card');
    else if (reason.code === 'p1_card') label = tr('overview_digest_reason_p1_card');
    else if (reason.code === 'priority_high') label = tr('overview_digest_reason_priority_high');
    else if (reason.code === 'deterministic_backoff') {
      label = reason.count > 0
        ? tr('overview_digest_reason_deterministic_backoff').replace('{count}', String(reason.count))
        : tr('overview_digest_reason_deterministic_backoff_plain');
    } else {
      label = reason.textFallback || reason.code;
    }
    if (reason.durationValue > 0 && reason.durationUnit) {
      const dur = tr('overview_digest_duration_' + reason.durationUnit).replace('{count}', String(reason.durationValue));
      return label + ' · ' + dur;
    }
    return label;
  }

  @Builder summaryPill(label: string, accent: boolean, action: () => void, identity: string) {
    Button({ type: ButtonType.Capsule }) {
      Text(label)
        .fontSize(Tokens.typeSize('caption', this.isCompact))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontFeature(Tokens.tabularNumerals)
        .fontWeight(FontWeight.Medium)
        .fontColor(accent ? Colors.link : Colors.ink)
        .maxLines(1)
    }
    .constraintSize({ minHeight: 34 })
    .responseRegion({ x: 0, y: -5, width: '100%', height: Tokens.controlBar })
    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
    .margin({ right: Tokens.spaceS, top: Tokens.spaceXs })
    .backgroundColor(accent ? Colors.selection : Colors.control)
    .accessibilityText(label)
    .onClick(() => {
      Haptics.selection();
      action();
    })
    .id(identity)
  }

  @Builder computersTile() {
    Button({ type: ButtonType.Normal }) {
      Column({ space: Tokens.spaceXs }) {
        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph(Symbols.machine)
            .fontSize('15vp')
            .fontColor([this.overview.computers.fleet.anyCritical ? Colors.danger : Colors.working])
          Text(tr('overview_tile_computers'))
            .fontSize(Tokens.typeSize('caption', this.isCompact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.secondary)
            .layoutWeight(1)
            .maxLines(1)
        }
        .width('100%')

        Text(
          this.overview.computers.fleet.totalCount > 0
            ? String(this.overview.computers.fleet.onlineCount) + '/' + String(this.overview.computers.fleet.totalCount)
            : '—'
        )
          .fontSize(Tokens.typeSize('metricCompact', this.isCompact))
          .minFontScale(Tokens.typeMinScale('metricCompact'))
          .maxFontScale(Tokens.typeMaxScale('metricCompact'))
          .fontWeight(FontWeight.Bold)
          .fontColor(this.overview.computers.fleet.anyCritical ? Colors.danger : Colors.ink)
          .fontFeature(Tokens.tabularNumerals)
          .maxLines(1)

        if (this.overview.computers.cpuTrend.length > 0) {
          Row({ space: 1 }) {
            ForEach(this.overview.computers.cpuTrend, (frac: number, _idx: number) => {
              Column() {
                Blank().layoutWeight(1)
                Row()
                  .width('100%')
                  .height(Math.max(2, Math.round(frac * 16)))
                  .backgroundColor(Colors.working)
                  .borderRadius(1)
              }
              .layoutWeight(1)
              .height(16)
            }, (frac: number, idx: number) => String(idx) + ':' + String(Math.round(frac * 100)))
          }
          .width('100%')
        } else if (this.overview.computers.fleet.cpuPercent !== null) {
          Text(
            'CPU ' + String(Math.round(this.overview.computers.fleet.cpuPercent ?? 0)) + '% · MEM ' +
              String(Math.round(this.overview.computers.fleet.memoryPercent ?? 0)) + '%'
          )
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .fontFeature(Tokens.tabularNumerals)
            .maxLines(1)
        } else {
          Blank().height(16)
        }

        if (this.overview.computers.previewExceptions.length > 0) {
          Column({ space: 2 }) {
            ForEach(this.overview.computers.previewExceptions, (item: ResourcesFleetException) => {
              Row({ space: 4 }) {
                Circle().width(6).height(6).fill(this.exceptionColor(item))
                Text(item.name)
                  .fontSize(Tokens.typeSize('label', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontColor(Colors.ink)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
                  .layoutWeight(1)
                Text(this.exceptionMetric(item))
                  .fontSize(Tokens.typeSize('label', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontColor(this.exceptionColor(item))
                  .fontFeature(Tokens.tabularNumerals)
              }.width('100%')
            }, (item: ResourcesFleetException) => item.id + ':' + item.kind)
          }.width('100%')
        } else {
          Text(this.fleetStatusText())
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .maxLines(1)
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
    }
    .layoutWeight(1)
    .constraintSize({ minHeight: 118 })
    .padding(Tokens.spaceM)
    .backgroundColor(Colors.sheetCard)
    .borderRadius(PhoneStyle.cardRadius)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .accessibilityText(
      tr('overview_tile_computers') + ': ' +
        (this.overview.computers.fleet.totalCount > 0
          ? String(this.overview.computers.fleet.onlineCount) + '/' + String(this.overview.computers.fleet.totalCount)
          : '0') +
        ', ' + this.fleetStatusText()
    )
    .onClick(() => {
      Haptics.selection();
      this.triggerOpenResources('computers');
    })
    .id('overview.tile.computers')
  }

  @Builder tokensTile() {
    Button({ type: ButtonType.Normal }) {
      Column({ space: Tokens.spaceXs }) {
        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph(Symbols.health)
            .fontSize('15vp')
            .fontColor([Colors.link])
          Text(tr('overview_tile_tokens'))
            .fontSize(Tokens.typeSize('caption', this.isCompact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.secondary)
            .layoutWeight(1)
            .maxLines(1)
        }
        .width('100%')

        Text(TokenFormat.count(this.overview.tokens.today.todayTokens))
          .fontSize(Tokens.typeSize('metricCompact', this.isCompact))
          .minFontScale(Tokens.typeMinScale('metricCompact'))
          .maxFontScale(Tokens.typeMaxScale('metricCompact'))
          .fontWeight(FontWeight.Bold)
          .fontColor(Colors.ink)
          .fontFeature(Tokens.tabularNumerals)
          .maxLines(1)

        if (this.paceText()) {
          Text(this.paceText())
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(this.paceColor())
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        } else if (this.overview.tokens.today.projected > 0) {
          Text(tr('overview_tiles_projected').replace('{count}', TokenFormat.count(this.overview.tokens.today.projected)))
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        } else {
          Blank().height(16)
        }

        if (this.overview.tokens.tightestQuota) {
          Text(
            tr('overview_tokens_tightest').replace('{percent}', String(this.overview.tokens.tightestQuota?.remainingPercent ?? 0))
          )
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(this.overview.tokens.tightestQuota?.tone === 'danger' ? Colors.danger : Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        } else {
          Text(tr('resources_tab_usage'))
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .maxLines(1)
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
    }
    .layoutWeight(1)
    .constraintSize({ minHeight: 118 })
    .padding(Tokens.spaceM)
    .backgroundColor(Colors.sheetCard)
    .borderRadius(PhoneStyle.cardRadius)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .accessibilityText(
      tr('overview_tile_tokens') + ': ' + TokenFormat.count(this.overview.tokens.today.todayTokens) +
        (this.paceText() ? ', ' + this.paceText() : '')
    )
    .onClick(() => {
      Haptics.selection();
      this.triggerOpenResources('usage');
    })
    .id('overview.tile.tokens')
  }

  @Builder knowledgeTile() {
    this.knowledgeTileCard(this.overview.knowledge)
  }

  @Builder knowledgeTileCard(kb: OverviewKnowledgeSummary | null) {
    Button({ type: ButtonType.Normal }) {
      Column({ space: Tokens.spaceXs }) {
        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph($r('sys.symbol.books_vertical_fill'))
            .fontSize('15vp')
            .fontColor([Colors.ai])
          Text(tr('overview_tile_knowledge'))
            .fontSize(Tokens.typeSize('caption', this.isCompact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.secondary)
            .layoutWeight(1)
            .maxLines(1)
        }
        .width('100%')

        if (kb && kb.available) {
          Text(tr('overview_kb_entries').replace('{count}', String(kb.total)))
            .fontSize(Tokens.typeSize('metricCompact', this.isCompact))
            .minFontScale(Tokens.typeMinScale('metricCompact'))
            .maxFontScale(Tokens.typeMaxScale('metricCompact'))
            .fontWeight(FontWeight.Bold)
            .fontColor(Colors.ink)
            .fontFeature(Tokens.tabularNumerals)
            .maxLines(1)

          if (kb.segments.length > 0) {
            Row({ space: 2 }) {
              ForEach(kb.segments.slice(0, 5), (seg: OverviewKnowledgeSegment) => {
                Blank()
                  .height(5)
                  .layoutWeight(Math.max(1, Math.round(seg.share * 100)))
                  .backgroundColor(this.kbSegmentColor(seg.kind))
                  .borderRadius(2)
              }, (seg: OverviewKnowledgeSegment) => seg.kind + ':' + String(seg.count))
            }
            .width('100%')
            .height(5)
            .clip(true)
          } else {
            Blank().height(5)
          }

          Text(
            kb.fromStatsEndpoint
              ? (kb.indexReady ? tr('overview_kb_ready') : tr('overview_kb_building'))
              : tr('knowledge')
          )
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(kb.indexReady ? Colors.positive : Colors.secondary)
            .maxLines(1)
        } else {
          Text('—')
            .fontSize(Tokens.typeSize('metricCompact', this.isCompact))
            .minFontScale(Tokens.typeMinScale('metricCompact'))
            .maxFontScale(Tokens.typeMaxScale('metricCompact'))
            .fontWeight(FontWeight.Bold)
            .fontColor(Colors.tertiary)
          Blank().height(5)
          Text(this.overview.knowledgeLoaded ? tr('overview_kb_unavailable') : tr('resources_tile_loading'))
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .maxLines(1)
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
    }
    .layoutWeight(1)
    .constraintSize({ minHeight: 112 })
    .padding(Tokens.spaceM)
    .backgroundColor(Colors.sheetCard)
    .borderRadius(PhoneStyle.cardRadius)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .accessibilityText(
      tr('overview_tile_knowledge') + ': ' +
        (kb && kb.available
          ? tr('overview_kb_entries').replace('{count}', String(kb.total))
          : (this.overview.knowledgeLoaded ? tr('overview_kb_unavailable') : tr('resources_tile_loading')))
    )
    .onClick(() => {
      Haptics.selection();
      this.triggerOpenKnowledge();
    })
    .id('overview.tile.knowledge')
  }

  @Builder calendarTile() {
    this.calendarTileCard(this.overview.calendar.nextEvent)
  }

  @Builder calendarTileCard(nextEvent: OverviewScheduleItem | null) {
    Button({ type: ButtonType.Normal }) {
      Column({ space: Tokens.spaceXs }) {
        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph(Symbols.calendar)
            .fontSize('15vp')
            .fontColor([Colors.teal])
          Text(tr('overview_tile_calendar'))
            .fontSize(Tokens.typeSize('caption', this.isCompact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.secondary)
            .layoutWeight(1)
            .maxLines(1)
        }
        .width('100%')

        if (nextEvent) {
          Text(nextEvent.title)
            .fontSize(Tokens.typeSize('cardTitle', this.isCompact))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(FontWeight.Bold)
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })

          Text(
            (this.overview.calendar.ongoing ? tr('overview_calendar_ongoing') + ' · ' : '') +
              this.formatClockMs(nextEvent.startMs)
          )
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(this.overview.calendar.ongoing ? Colors.positive : Colors.secondary)
            .fontFeature(Tokens.tabularNumerals)
            .maxLines(1)

          if (this.overview.calendar.upcomingCount > 1) {
            Text(tr('overview_calendar_more').replace('{count}', String(this.overview.calendar.upcomingCount - 1)))
              .fontSize(Tokens.typeSize('label', this.isCompact))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.secondary)
              .maxLines(1)
          } else {
            Blank().height(14)
          }
        } else {
          Text(tr('overview_calendar_clear'))
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.secondary)
            .maxLines(2)
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
    }
    .layoutWeight(1)
    .constraintSize({ minHeight: 112 })
    .padding(Tokens.spaceM)
    .backgroundColor(Colors.sheetCard)
    .borderRadius(PhoneStyle.cardRadius)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .accessibilityText(
      tr('overview_tile_calendar') + ': ' + (nextEvent ? nextEvent.title : tr('overview_calendar_clear'))
    )
    .onClick(() => {
      Haptics.selection();
      this.triggerOpenSchedules();
    })
    .id('overview.tile.calendar')
  }

  @Builder digestSectionCard() {
    this.digestSectionCardInner(this.overview.digest)
  }

  @Builder digestSectionCardInner(digest: OverviewDigestData | null) {
    if (digest && digest.items.length > 0) {
      Column({ space: Tokens.spaceS }) {
        PersonaSectionLabel({ text: tr('overview_digest_section') })
        Column({ space: Tokens.spaceS }) {
          ForEach(digest.items, (item: OverviewDigestItem) => {
            Button({ type: ButtonType.Normal }) {
              Column({ space: 4 }) {
                Row({ space: Tokens.spaceS }) {
                  Text(item.title)
                    .fontSize(Tokens.typeSize('secondary', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.ink)
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                    .layoutWeight(1)
                  SymbolGlyph(Symbols.expand)
                    .fontSize('12vp')
                    .fontColor([Colors.tertiary])
                }.width('100%')

                if (item.summary) {
                  Text(item.summary)
                    .fontSize(Tokens.typeSize('caption', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                }

                if (item.reasons.length > 0) {
                  Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
                    ForEach(item.reasons, (reason: OverviewDigestReason, rIdx: number) => {
                      Text(this.reasonChipText(reason))
                        .fontSize(Tokens.typeSize('label', this.isCompact))
                        .minFontScale(Tokens.typeMinScale('label'))
                        .maxFontScale(Tokens.typeMaxScale('label'))
                        .fontColor(Colors.link)
                        .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, top: 2, bottom: 2 })
                        .margin({ right: Tokens.spaceXs, top: 2 })
                        .backgroundColor(Colors.selection)
                        .borderRadius(Tokens.radiusControl)
                    }, (reason: OverviewDigestReason, rIdx: number) => item.id + ':' + String(rIdx) + ':' + reason.code)
                  }.width('100%')
                } else if (item.reasonChips.length > 0) {
                  Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
                    ForEach(item.reasonChips, (chip: string) => {
                      Text(chip)
                        .fontSize(Tokens.typeSize('label', this.isCompact))
                        .minFontScale(Tokens.typeMinScale('label'))
                        .maxFontScale(Tokens.typeMaxScale('label'))
                        .fontColor(Colors.link)
                        .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, top: 2, bottom: 2 })
                        .margin({ right: Tokens.spaceXs, top: 2 })
                        .backgroundColor(Colors.selection)
                        .borderRadius(Tokens.radiusControl)
                    }, (chip: string) => item.id + ':' + chip)
                  }.width('100%')
                }
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
            }
            .width('100%')
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.sheetCard)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
            .shadow(PhoneStyle.cardElevation(this.env.dark))
            .accessibilityText(item.title + (item.summary ? ', ' + item.summary : ''))
            .onClick(() => {
              Haptics.tap();
              if (item.taskId) {
                this.triggerOpenSchedules();
              } else if (item.todoId) {
                this.triggerOpenTodos(item.todoId);
              } else if (item.sessionId) {
                this.triggerOpenSession(item.machineId, item.sessionId);
              } else if (item.conversationId) {
                this.triggerOpenChat();
              } else if (item.kind === 'quota' || item.category === 'resources') {
                this.triggerOpenResources('quotas');
              } else {
                this.triggerOpenChat();
              }
            })
            .id('overview.digest.item.' + item.id)
          }, (item: OverviewDigestItem) => item.id + ':' + item.title)
        }.width('100%')
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .id('overview.digest.section')
    }
  }

  @Builder attentionCard() {
    this.attentionCardInner(this.overview.attention)
  }

  @Builder attentionCardInner(attention: OverviewAttentionMetricsData | null) {
    if (attention) {
      Column({ space: Tokens.spaceS }) {
        PersonaSectionLabel({ text: tr('overview_attention_section') })
        Row({ space: Tokens.spaceS }) {
          Column({ space: 2 }) {
            Text(String(attention.days7.intercepted))
              .fontSize(Tokens.typeSize('metricCompact', this.isCompact))
              .minFontScale(Tokens.typeMinScale('metricCompact'))
              .maxFontScale(Tokens.typeMaxScale('metricCompact'))
              .fontWeight(FontWeight.Bold)
              .fontColor(Colors.ink)
              .fontFeature(Tokens.tabularNumerals)
            Text(tr('overview_attention_intercepted'))
              .fontSize(Tokens.typeSize('label', this.isCompact))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.secondary)
          }
          .layoutWeight(1)
          .alignItems(HorizontalAlign.Start)

          Column({ space: 2 }) {
            Text(String(attention.days7.held))
              .fontSize(Tokens.typeSize('metricCompact', this.isCompact))
              .minFontScale(Tokens.typeMinScale('metricCompact'))
              .maxFontScale(Tokens.typeMaxScale('metricCompact'))
              .fontWeight(FontWeight.Bold)
              .fontColor(Colors.ink)
              .fontFeature(Tokens.tabularNumerals)
            Text(tr('overview_attention_held'))
              .fontSize(Tokens.typeSize('label', this.isCompact))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.secondary)
          }
          .layoutWeight(1)
          .alignItems(HorizontalAlign.Start)

          Column({ space: 2 }) {
            Text(String(attention.days7.handledTodos))
              .fontSize(Tokens.typeSize('metricCompact', this.isCompact))
              .minFontScale(Tokens.typeMinScale('metricCompact'))
              .maxFontScale(Tokens.typeMaxScale('metricCompact'))
              .fontWeight(FontWeight.Bold)
              .fontColor(Colors.positive)
              .fontFeature(Tokens.tabularNumerals)
            Text(tr('overview_attention_handled'))
              .fontSize(Tokens.typeSize('label', this.isCompact))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.secondary)
          }
          .layoutWeight(1)
          .alignItems(HorizontalAlign.Start)
        }
        .width('100%')
        .padding(Tokens.spaceL)
        .backgroundColor(Colors.sheetCard)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .id('overview.attention.section')
    }
  }

  @Builder needsYouSection() {
    Column({ space: Tokens.spaceS }) {
      PersonaSectionLabel({ text: tr('overview_needs_you_section') })
      if (this.overview.needsYou.length === 0) {
        Text(tr('overview_needs_you_empty'))
          .fontSize(Tokens.typeSize('secondary', this.isCompact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .width('100%')
          .padding(Tokens.spaceM)
          .backgroundColor(Colors.sheetCard)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
      } else {
        Column({ space: 0 }) {
          ForEach(this.overview.needsYou, (item: OverviewNeedsYouItem, idx: number) => {
            Column() {
              Button({ type: ButtonType.Normal }) {
                Row({ space: Tokens.spaceS }) {
                  Circle().width(8).height(8).fill(item.urgent ? Colors.danger : Colors.working)
                  Column({ space: 2 }) {
                    Text(item.title)
                      .fontSize(Tokens.typeSize('secondary', this.isCompact))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.ink)
                      .maxLines(1)
                      .textOverflow({ overflow: TextOverflow.Ellipsis })
                    if (item.subtitle) {
                      Text(item.subtitle)
                        .fontSize(Tokens.typeSize('caption', this.isCompact))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontColor(Colors.secondary)
                        .maxLines(1)
                        .textOverflow({ overflow: TextOverflow.Ellipsis })
                    }
                  }
                  .layoutWeight(1)
                  .alignItems(HorizontalAlign.Start)
                  SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.tertiary])
                }
                .width('100%')
                .alignItems(VerticalAlign.Center)
              }
              .width('100%')
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
              .backgroundColor(Color.Transparent)
              .accessibilityText(item.title + (item.subtitle ? ', ' + item.subtitle : ''))
              .onClick(() => {
                Haptics.tap();
                if (item.kind === 'interaction' && item.sessionId) {
                  this.triggerOpenSession(item.machineId, item.sessionId);
                } else {
                  this.triggerOpenTodos(item.todoId);
                }
              })
              .id('overview.needs.' + item.id)

              if (idx < this.overview.needsYou.length - 1) {
                Divider().strokeWidth(0.5).color(Colors.divider).margin({ left: Tokens.spaceM, right: Tokens.spaceM })
              }
            }.width('100%')
          }, (item: OverviewNeedsYouItem) => item.id + ':' + String(item.urgent))
        }
        .width('100%')
        .backgroundColor(Colors.sheetCard)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .id('overview.needs_you.section')
  }

  @Builder nowDividerRow() {
    Row({ space: Tokens.spaceS }) {
      Circle().width(6).height(6).fill(Colors.link)
      Text(tr('overview_today_now'))
        .fontSize(Tokens.typeSize('label', this.isCompact))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontWeight(FontWeight.Bold)
        .fontColor(Colors.link)
      Row().layoutWeight(1).height(1).backgroundColor(Colors.link)
    }
    .width('100%')
    .padding({ top: Tokens.spaceXs, bottom: Tokens.spaceXs })
    .id('overview.today.now')
  }

  @Builder todayTimelineSection() {
    Column({ space: Tokens.spaceS }) {
      PersonaSectionLabel({ text: tr('overview_today_section') })
      if (this.overview.calendar.timelineItems.length === 0) {
        Text(tr('overview_today_empty'))
          .fontSize(Tokens.typeSize('secondary', this.isCompact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .width('100%')
          .padding(Tokens.spaceM)
          .backgroundColor(Colors.sheetCard)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
      } else {
        Column({ space: Tokens.spaceXs }) {
          ForEach(this.overview.calendar.timelineItems, (item: OverviewScheduleItem, idx: number) => {
            Column({ space: Tokens.spaceXs }) {
              if (idx === this.overview.calendar.nowDividerIndex) {
                this.nowDividerRow()
              }
              Button({ type: ButtonType.Normal }) {
                Row({ space: Tokens.spaceS }) {
                  Text(item.allDay ? tr('overview_today_all_day') : this.formatClockMs(item.startMs))
                    .fontSize(Tokens.typeSize('caption', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(item.ongoing ? Colors.positive : Colors.secondary)
                    .fontFeature(Tokens.tabularNumerals)
                    .width(52)

                  Column({ space: 2 }) {
                    Text(item.title)
                      .fontSize(Tokens.typeSize('secondary', this.isCompact))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .fontWeight(item.ongoing ? FontWeight.Bold : FontWeight.Medium)
                      .fontColor(Colors.ink)
                      .maxLines(1)
                      .textOverflow({ overflow: TextOverflow.Ellipsis })
                    if (item.source === 'routine' && item.routineOutcomePhase) {
                      Text(tr(scheduledRunPhaseLabelKey(item.routineOutcomePhase)))
                        .fontSize(Tokens.typeSize('label', this.isCompact))
                        .minFontScale(Tokens.typeMinScale('label'))
                        .maxFontScale(Tokens.typeMaxScale('label'))
                        .fontColor(this.routinePhaseColor(item.routineOutcomePhase))
                        .maxLines(1)
                        .textOverflow({ overflow: TextOverflow.Ellipsis })
                    } else if (item.detail) {
                      Text(item.detail)
                        .fontSize(Tokens.typeSize('label', this.isCompact))
                        .minFontScale(Tokens.typeMinScale('label'))
                        .maxFontScale(Tokens.typeMaxScale('label'))
                        .fontColor(Colors.secondary)
                        .maxLines(1)
                        .textOverflow({ overflow: TextOverflow.Ellipsis })
                    }
                  }
                  .layoutWeight(1)
                  .alignItems(HorizontalAlign.Start)
                }
                .width('100%')
                .alignItems(VerticalAlign.Center)
              }
              .width('100%')
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
              .backgroundColor(Colors.sheetCard)
              .borderRadius(PhoneStyle.cardRadius)
              .border({
                width: PhoneStyle.surfaceEdgeWidth(0.5),
                color: item.ongoing ? Colors.positive : PhoneStyle.cardBorder(this.env.dark),
                radius: PhoneStyle.cardRadius
              })
              .accessibilityText((item.allDay ? tr('overview_today_all_day') : this.formatClockMs(item.startMs)) + ', ' + item.title)
              .onClick(() => {
                Haptics.tap();
                if (item.source === 'todo') this.triggerOpenTodos(item.targetId);
                else if (item.source === 'routine') this.triggerOpenSchedules();
                else this.triggerOpenChat();
              })
              .id('overview.today.item.' + item.id)
            }.width('100%')
          }, (item: OverviewScheduleItem) => item.id + ':' + String(item.ongoing) + ':' + (item.routineOutcomePhase || ''))

          if (this.overview.calendar.nowDividerIndex >= this.overview.calendar.timelineItems.length) {
            this.nowDividerRow()
          }
        }.width('100%')
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .id('overview.today.section')
  }

  private routinePhaseColor(phase: ScheduledRunPhase): ResourceColor {
    const tone = scheduledRunPhaseTone(phase);
    if (tone === 'positive') return Colors.positive;
    if (tone === 'danger') return Colors.danger;
    if (tone === 'warning') return Colors.needs;
    if (tone === 'progress') return Colors.link;
    return Colors.secondary;
  }

  build() {
    Scroll() {
      Column({ space: Tokens.spaceL }) {
        Column({ space: Tokens.spaceXs }) {
          Row({ space: Tokens.spaceS }) {
            Column({ space: 2 }) {
              Text(this.todayDateText())
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
              Text(this.greetingText())
                .fontSize(Tokens.typeSize('display', this.isCompact))
                .minFontScale(Tokens.typeMinScale('display'))
                .maxFontScale(Tokens.typeMaxScale('display'))
                .fontWeight(FontWeight.Bold)
                .fontColor(Colors.ink)
            }
            .layoutWeight(1)
            .alignItems(HorizontalAlign.Start)

            Button({ type: ButtonType.Circle }) {
              if (this.overview.loading) {
                LoadingProgress().width(18).height(18)
              } else {
                SymbolGlyph(IconActions.symbol('refresh'))
                  .fontSize(Tokens.symbolFont)
                  .fontColor([Colors.ink])
              }
            }
            .attributeModifier(ButtonStyles.icon)
            .accessibilityText(tr('refresh'))
            .bindTips(tr('refresh'))
            .enabled(!this.overview.loading)
            .onClick(() => {
              Haptics.tap();
              this.refreshOverview(true);
            })
            .id('overview.refresh')
          }.width('100%')

          Text(this.subtitleText())
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary)
            .fontFeature(Tokens.tabularNumerals)

          Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
            this.summaryPill(
              tr('overview_pill_needs_you').replace('{count}', String(this.overview.needsYou.length)),
              this.overview.needsYou.length > 0,
              () => { this.triggerOpenTodos(); },
              'overview.pill.needs_you'
            )
            this.summaryPill(
              tr('overview_pill_open_tasks').replace('{count}', String(this.overview.openTodosCount)),
              false,
              () => { this.triggerOpenTodos(); },
              'overview.pill.open_tasks'
            )
            if (this.overview.recentNotificationsCount > 0) {
              this.summaryPill(
                tr('overview_pill_notifications').replace('{count}', String(this.overview.recentNotificationsCount)),
                false,
                () => { this.triggerOpenNotifications(); },
                'overview.pill.notifications'
              )
            }
          }.width('100%')
        }
        .width('100%')
        .alignItems(HorizontalAlign.Start)

        if (this.env.fontScale >= 2.0 || (this.paneWidth > 0 && this.paneWidth < 360)) {
          Column({ space: Tokens.spaceM }) {
            Row() { this.computersTile() }.width('100%')
            Row() { this.tokensTile() }.width('100%')
            if (this.model.knowledgePageVisible()) {
              Row() { this.knowledgeTile() }.width('100%')
            }
            Row() { this.calendarTile() }.width('100%')
          }.width('100%')
        } else {
          Column({ space: Tokens.spaceM }) {
            Row({ space: Tokens.spaceM }) {
              this.computersTile()
              this.tokensTile()
            }
            .width('100%')
            .alignItems(VerticalAlign.Top)

            Row({ space: Tokens.spaceM }) {
              if (this.model.knowledgePageVisible()) {
                this.knowledgeTile()
              }
              this.calendarTile()
            }
            .width('100%')
            .alignItems(VerticalAlign.Top)
          }.width('100%')
        }

        this.digestSectionCard()
        this.attentionCard()
        this.needsYouSection()
        this.todayTimelineSection()

        Text(tr('overview_readonly_note'))
          .fontSize(Tokens.typeSize('label', this.isCompact))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.tertiary)
      }
      .width('100%')
      .padding({ left: this.sidePadding(), right: this.sidePadding(), top: Tokens.spaceM, bottom: Tokens.spaceXl })
      .alignItems(HorizontalAlign.Start)
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.canvas)
    .align(Alignment.TopStart)
    .onAreaChange((_old: Area, area: Area) => {
      const w = Number(area.width);
      if (Number.isFinite(w) && w > 0 && Math.abs(w - this.paneWidth) > 0.5) {
        this.paneWidth = w;
      }
    })
    .id('overview.page')
  }
}
