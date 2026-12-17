import type { ChildCard } from '../core/ChildCards';
import { LengthMetrics } from '@kit.ArkUI';
import type { CollaborationCall } from '../core/CollaborationTranscript';
import { collaborationRoleLabel } from '../core/CollaborationRoles';
import { otherEngineName } from '../core/AssistantModelSwitchLogic';
import { replyModelName } from '../core/EngineSwitch';
import type { ClientModel } from '../models/ClientModel';
import { ButtonStyles } from '../design/Controls';
import { DisclosureChevron } from './Disclosure';
import { HandoffActions, HandoffText } from './CompactHandoffPanel';
import {
  formatWorkflowDuration,
  workflowAgentDetail,
  workflowAgentRunState,
  workflowAgentTitle,
  workflowCountsLabel,
  workflowElapsedSeconds,
  workflowNowInfo,
  workflowOutcome,
  workflowPhaseBlockRows,
  workflowPhaseBlocks,
  workflowRunId,
  workflowTally,
  workflowTitle
} from '../core/WorkflowCards';
import type {
  SubagentItem,
  WorkflowAgent,
  WorkflowPhaseBlock,
  WorkflowPhaseRows,
  WorkflowRun,
  WorkflowTally
} from '../core/WorkflowCards';
import { Colors } from '../design/Colors';
import { Motion } from '../design/Motion';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

function formatCompactTokens(tokens: number): string {
  if (tokens < 1000) return String(tokens) + ' tok';
  if (tokens < 1000000) return (tokens / 1000).toFixed(tokens >= 10000 ? 0 : 1) + 'k tok';
  return (tokens / 1000000).toFixed(1) + 'M tok';
}

@ComponentV2
export struct CollaborationRoleRow {
  @Require @Param call: CollaborationCall;
  @Require @Param model: ClientModel;
  @Require @Param identity: string;
  @Require @Param current: () => boolean;
  @Param canAct: boolean = false;
  @Event onOpenAgent: (machine: string, session: string) => void = () => {};
  @Local private open: boolean = false;

  aboutToAppear(): void {
    // The display name falls back through the owning Assistant's catalog, so ask for it once when the card appears.
    if (this.model.chatCollaborationRolesEnabled() && !this.model.collaborationRoleCatalog) {
      void this.model.loadCollaborationRoles();
    }
  }

  /** Recorded display name first, then the role catalog, then the handle, then the generic collaborator label. */
  private roleMention(): string {
    const label = collaborationRoleLabel(this.call.handle, this.call.presetDisplayName,
      this.model.collaborationRoleCatalog);
    if (!label) return tr('collab_transcript_collaborator');
    return label.startsWith('@') ? label : '@' + label;
  }

  private stateKey(): string {
    return this.call.status === 'running' ? 'working' : this.call.status === 'failed' ? 'work_tool_failed' : 'done';
  }

  private titleText(): string {
    return this.call.description || this.roleMention();
  }

  private execution(): string {
    const speed = this.call.speed === 'fast' ? tr('collab_transcript_speed_fast') :
      this.call.speed === 'standard' ? tr('collab_transcript_speed_standard') : this.call.speed;
    const engine = this.call.engine ? (otherEngineName(this.call.engine) || this.call.engine) : '';
    return [engine, replyModelName(this.call.model), speed].filter(value => !!value).join(' · ');
  }

  private statusColor(): ResourceColor {
    return this.call.status === 'failed' ? Colors.danger :
      this.call.status === 'running' ? Colors.working : Colors.positive;
  }

  private statusIcon(): Resource {
    return this.call.status === 'failed' ? $r('sys.symbol.exclamationmark_circle_fill') :
      this.call.status === 'running' ? $r('sys.symbol.clock') : $r('sys.symbol.checkmark_circle_fill');
  }

  @Builder header() {
    Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
      Row({ space: Tokens.spaceS }) {
        SymbolGlyph(this.statusIcon()).fontSize('15vp').fontColor([this.statusColor()]).flexShrink(0)
        Column({ space: Tokens.spaceXxs }) {
          Text(this.titleText())
            .fontSize(Tokens.typeSize('secondary', nativeEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
          Row({ space: Tokens.spaceXs }) {
            Text(this.roleMention())
              .fontSize(Tokens.typeSize('label', nativeEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.link)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
            if (this.execution()) {
              Text('· ' + this.execution())
                .fontSize(Tokens.typeSize('label', nativeEnvironment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .fontColor(Colors.secondary)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .layoutWeight(1)
            }
          }.width('100%').alignItems(VerticalAlign.Center)
        }.layoutWeight(1).alignItems(HorizontalAlign.Start)
        Text(tr(this.stateKey()))
          .fontSize(Tokens.typeSize('caption', nativeEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(this.statusColor())
          .maxLines(1)
        DisclosureChevron({ open: this.open })
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)
      .constraintSize({ minHeight: Tokens.controlTouch })
      .padding(Tokens.spaceS)
    }
    .width('100%')
    .padding(0)
    .backgroundColor(Color.Transparent)
    .accessibilityText([this.titleText(), this.roleMention(), this.execution(), tr(this.stateKey())]
      .filter((value: string): boolean => !!value).join(' · '))
    .accessibilityStateDescription(tr(this.open ? 'control_expanded' : 'control_collapsed'))
    .onClick((): void => { this.open = !this.open; })
    .id('chat.collaboration.toggle.' + this.identity)
  }

  build() {
    Column({ space: 0 }) {
      this.header()
      if (this.open) {
        Divider().color(Colors.divider)
        Column({ space: Tokens.spaceXs }) {
          if (this.call.description) HandoffText({ value: this.call.description, tone: Colors.ink })
          if (this.execution()) HandoffText({ value: this.execution() })
          if (this.call.resultText) HandoffText({ value: this.call.resultText, selectable: true })
          ForEach(this.call.reports, (report: string) => {
            HandoffText({ value: report, selectable: true })
          }, (report: string, index: number) => this.identity + ':' + String(index) + ':' + report)
          if (this.canAct && this.call.session) {
            Button(tr('collab_transcript_open_agent'))
              .attributeModifier(ButtonStyles.quiet)
              .onClick(() => { if (this.current()) this.onOpenAgent(this.call.machine, this.call.session); })
          }
          if (this.canAct && this.call.todo && this.call.status !== 'running') {
            HandoffActions({ model: this.model, todo: this.call.todo,
              machine: this.call.machine || this.model.selected.machine, current: this.current })
          }
        }
        .width('100%')
        .padding({ left: Tokens.inset, right: Tokens.inset, top: Tokens.spaceXs, bottom: Tokens.inset })
        .alignItems(HorizontalAlign.Start)
      }
    }
    .width('100%')
    .backgroundColor(Colors.subtle)
    .border({ width: Tokens.divider, color: Colors.divider, radius: Tokens.radiusControl })
    .clip(true)
    .id('chat.collaboration.' + this.identity)
  }
}

@ComponentV2
export struct WorkflowCallCard {
  @Require @Param run: WorkflowRun;
  @Param compact: boolean = false;
  @Event onOpenAgent: (sessionId: string) => void = (_sessionId: string): void => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private expanded: boolean = false;
  @Local private expandedPhases: string[] = [];
  @Local private nowMs: number = Date.now();
  private timer: number = -1;

  aboutToAppear(): void {
    this.syncTimer();
  }

  aboutToDisappear(): void {
    this.stopTimer();
  }

  @Monitor('run')
  runStateChanged(): void {
    this.syncTimer();
  }

  private stopTimer(): void {
    if (this.timer !== -1) {
      clearInterval(this.timer);
      this.timer = -1;
    }
  }

  private syncTimer(): void {
    if (this.run.running) {
      this.nowMs = Date.now();
      if (this.timer === -1) {
        this.timer = setInterval((): void => {
          this.nowMs = Date.now();
        }, 1000);
      }
    } else {
      this.stopTimer();
    }
  }

  private isPhaseShowingAll(title: string): boolean {
    return this.expandedPhases.includes(title);
  }

  private togglePhaseAll(title: string): void {
    Haptics.tap();
    this.expandedPhases = this.isPhaseShowingAll(title)
      ? this.expandedPhases.filter((item: string) => item !== title)
      : this.expandedPhases.concat([title]);
  }

  private outcomeText(): string {
    const o = workflowOutcome(this.run);
    if (o === 'running') return tr('workflow_status_running');
    if (o === 'failed') return tr('workflow_status_failed');
    if (o === 'stopped') return tr('workflow_status_stopped');
    if (o === 'stalled') return tr('workflow_status_stalled');
    return tr('workflow_status_done');
  }

  private outcomeColor(): ResourceColor {
    const o = workflowOutcome(this.run);
    if (o === 'running') return Colors.working;
    if (o === 'failed') return Colors.danger;
    if (o === 'stalled') return Colors.needs;
    if (o === 'completed') return Colors.positive;
    return Colors.secondary;
  }

  private statusLine(): string {
    const now = workflowNowInfo(this.run);
    if (now) {
      if (now.phase && now.agent) {
        return tr('workflow_now_phase_agent').replace('{phase}', now.phase).replace('{agent}', now.agent);
      }
      if (now.phase) return tr('workflow_now_phase').replace('{phase}', now.phase);
      if (now.agent) return tr('workflow_running_agent').replace('{agent}', now.agent);
    }
    const o = workflowOutcome(this.run);
    if ((o === 'failed' || o === 'stalled') && this.run.error) return this.run.error;
    const blocks = workflowPhaseBlocks(this.run);
    const tally = workflowTally(this.run);
    const parts: string[] = [];
    if (blocks.length > 1) parts.push(this.run.phases.length > 0 ? String(this.run.phases.length) + ' phases' : String(blocks.length) + ' phases');
    if (tally.done > 0) parts.push(tr('workflow_done_count').replace('{count}', String(tally.done)));
    if (tally.failed > 0) parts.push(tr('workflow_failed_count').replace('{count}', String(tally.failed)));
    if (tally.stopped > 0) parts.push(tr('workflow_stopped_count').replace('{count}', String(tally.stopped)));
    return parts.length > 0 ? parts.join(' · ') : this.outcomeText();
  }

  private agentStatusIcon(agent: WorkflowAgent): Resource {
    const runState = workflowAgentRunState(agent);
    if (runState === 'running') return $r('sys.symbol.clock');
    if (runState === 'failed') return $r('sys.symbol.exclamationmark_circle_fill');
    if (runState === 'stopped') return $r('sys.symbol.circle');
    return $r('sys.symbol.checkmark_circle_fill');
  }

  private agentStatusColor(agent: WorkflowAgent): ResourceColor {
    const runState = workflowAgentRunState(agent);
    if (runState === 'running') return Colors.working;
    if (runState === 'failed') return Colors.danger;
    if (runState === 'stopped') return Colors.secondary;
    return Colors.positive;
  }

  private agentDetailText(agent: WorkflowAgent): string {
    return workflowAgentDetail(agent);
  }

  private agentTargetSession(agent: WorkflowAgent): string {
    return agent.session_id || '';
  }

  private phaseRowsFor(block: WorkflowPhaseBlock): WorkflowPhaseRows {
    return workflowPhaseBlockRows(block, this.isPhaseShowingAll(block.id));
  }

  private runTally(): WorkflowTally {
    return workflowTally(this.run);
  }

  @Builder progressMeter(tally: WorkflowTally) {
    if (tally.started > 0) {
      Row({ space: 1 }) {
        if (tally.done > 0) {
          Row().height(4).layoutWeight(tally.done).backgroundColor(Colors.positive).borderRadius(Tokens.radiusBadge)
        }
        if (tally.running > 0) {
          Row().height(4).layoutWeight(tally.running).backgroundColor(Colors.working).borderRadius(Tokens.radiusBadge)
        }
        if (tally.failed > 0) {
          Row().height(4).layoutWeight(tally.failed).backgroundColor(Colors.danger).borderRadius(Tokens.radiusBadge)
        }
        if (tally.stopped > 0) {
          Row().height(4).layoutWeight(tally.stopped).backgroundColor(Colors.divider).borderRadius(Tokens.radiusBadge)
        }
      }
      .width('100%')
      .height(4)
      .clip(true)
      .backgroundColor(Colors.control)
      .borderRadius(Tokens.radiusBadge)
    }
  }

  @Builder agentRow(agent: WorkflowAgent) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: Tokens.spaceS }) {
        SymbolGlyph(this.agentStatusIcon(agent))
          .fontSize('13vp')
          .fontColor([this.agentStatusColor(agent)])
          .flexShrink(0)
        Column({ space: 1 }) {
          Text(workflowAgentTitle(agent))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
          if (this.agentDetailText(agent)) {
            Text(this.agentDetailText(agent))
              .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.secondary)
              .maxLines(2)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
          }
        }.alignItems(HorizontalAlign.Start).layoutWeight(1)
        if (this.agentTargetSession(agent)) {
          SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.link]).flexShrink(0)
        }
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)
      .constraintSize({ minHeight: Tokens.controlBar })
      .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
    }
    .width('100%')
    .padding(0)
    .backgroundColor(Color.Transparent)
    .enabled(!!this.agentTargetSession(agent))
    .onClick((): void => {
      const targetSid = this.agentTargetSession(agent);
      if (targetSid) {
        Haptics.tap();
        this.onOpenAgent(targetSid);
      }
    })
    .id('workflow.agent.' + workflowRunId(this.run) + '.' + agent.id)
  }

  @Builder phaseSection(block: WorkflowPhaseBlock, showAll: boolean, info: WorkflowPhaseRows) {
    Column({ space: Tokens.spaceXs }) {
      Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXxs) } }) {
        Text(block.title || tr('workflow_no_phase'))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(block.current ? Colors.ink : Colors.secondary)
          .flexGrow(1)
        Text(String(block.done) + '/' + String(block.started))
          .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(Colors.secondary)
      }.width('100%')

      if (info.unlisted > 0) {
        Text(tr('workflow_unlisted_earlier').replace('{count}', String(info.unlisted)))
          .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.secondary)
      }
      ForEach(info.rows.slice(), (agent: WorkflowAgent) => {
        this.agentRow(agent)
      }, (agent: WorkflowAgent) => (agent.session_id || agent.id) + ':' + (agent.status || '') + ':' + String(agent.running) + ':' + (agent.model || '') + ':' + (agent.latest_tool?.name || '') + ':' + (agent.latest_tool?.summary || '') + ':' + (agent.last_text || ''))

      if (info.folded > 0 || (showAll && block.agents.length > info.rows.length)) {
        Button(showAll ? tr('workflow_phase_fewer') : tr('workflow_phase_more').replace('{count}', String(info.folded)), {
          type: ButtonType.Normal,
          buttonStyle: ButtonStyleMode.TEXTUAL
        })
          .constraintSize({ minHeight: Tokens.controlBar })
          .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.link)
          .onClick((): void => this.togglePhaseAll(block.id))
          .id('workflow.phase.toggle.' + block.id)
      }
    }
    .width('100%')
    .padding({ top: Tokens.spaceXs, bottom: Tokens.spaceXs })
  }

  build() {
    Column({ space: 0 }) {
      Button({ type: ButtonType.Normal }) {
        Column({ space: Tokens.spaceXs }) {
          Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXxs) } }) {
            Row({ space: Tokens.spaceS }) {
              SymbolGlyph($r('sys.symbol.arrow_triangle_merge'))
                .fontSize('15vp')
                .fontColor([this.outcomeColor()])
                .flexShrink(0)
              Text(workflowTitle(this.run))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .layoutWeight(1)
                .maxLines(2)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
            }
            .alignItems(VerticalAlign.Center)
            .flexBasis(180)
            .flexGrow(1)
            .flexShrink(1)
            if (workflowCountsLabel(this.run)) {
              Text(workflowCountsLabel(this.run))
                .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(this.outcomeColor())
                .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: 2, bottom: 2 })
                .backgroundColor(this.run.running ? Colors.workingWash : Colors.control)
                .borderRadius(Tokens.radiusCapsule)
            }
            if (workflowElapsedSeconds(this.run, this.nowMs) !== undefined) {
              Text(formatWorkflowDuration(workflowElapsedSeconds(this.run, this.nowMs)!))
                .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.secondary)
            }
            SymbolGlyph(Symbols.down)
              .fontSize('11vp')
              .fontColor([Colors.secondary])
              .rotate({ angle: this.expanded ? 0 : -90 })
              .animation(Motion.state(this.env.reduceMotion))
          }.width('100%')

          this.progressMeter(this.runTally())

          Text(this.statusLine())
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontColor(workflowOutcome(this.run) === 'failed' ? Colors.danger : (this.run.running ? Colors.ink : Colors.secondary))
            .width('100%')
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .width('100%')
        .constraintSize({ minHeight: Tokens.controlBar })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceM })
      }
      .width('100%')
      .padding(0)
      .backgroundColor(Color.Transparent)
      .onClick((): void => {
        Haptics.tap();
        Motion.run(this.getUIContext(), Motion.state(this.env.reduceMotion), () => {
          this.expanded = !this.expanded;
        });
      })
      .id('workflow.card.head.' + workflowRunId(this.run))

      if (this.expanded) {
        Divider().strokeWidth(Tokens.divider).color(Colors.divider)
        Column({ space: Tokens.spaceXs }) {
          ForEach(workflowPhaseBlocks(this.run), (block: WorkflowPhaseBlock) => {
            this.phaseSection(block, this.isPhaseShowingAll(block.id), this.phaseRowsFor(block))
          }, (block: WorkflowPhaseBlock) => block.id + ':' + (block.current ? '1' : '0') + ':' + (this.isPhaseShowingAll(block.id) ? '1' : '0') + ':' + String(block.started) + ':' + String(block.done) + ':' + String(block.running) + ':' + String(block.failed) + ':' + block.agents.map((a: WorkflowAgent) => (a.session_id || a.id) + ':' + (a.label || '') + ':' + (a.status || '') + ':' + String(a.running) + ':' + (a.model || '') + ':' + (a.latest_tool?.name || '') + ':' + (a.latest_tool?.summary || '')).join(','))
        }
        .width('100%')
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceS })
      }
    }
    .width('100%')
    .backgroundColor(Colors.surface)
    .borderRadius(Tokens.radiusCard)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .margin({ bottom: Tokens.spaceXs })
    .id('workflow.card.' + workflowRunId(this.run))
  }
}

@ComponentV2
export struct WorkflowSection {
  @Require @Param runs: WorkflowRun[];
  @Event onOpenAgent: (sessionId: string) => void = (_sessionId: string): void => {};
  @Local private env: NativeEnvironment = nativeEnvironment;

  build() {
    if (this.runs.length > 0) {
      Column({ space: Tokens.spaceS }) {
        Text(tr('workflow_section_title'))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.secondary)
          .width('100%')
        Repeat<WorkflowRun>(this.runs)
          .each((entry: RepeatItem<WorkflowRun>) => {
            WorkflowCallCard({
              run: entry.item,
              onOpenAgent: (sessionId: string): void => this.onOpenAgent(sessionId)
            })
          })
          .key((run: WorkflowRun) => workflowRunId(run))
      }
      .width('100%')
      .id('workflow.section')
    }
  }
}

@ComponentV2
export struct SubagentCard {
  @Require @Param subagent: SubagentItem;
  @Event onOpenAgent: (sessionId: string) => void = (_sessionId: string): void => {};
  @Local private env: NativeEnvironment = nativeEnvironment;

  private titleText(): string {
    return this.subagent.description || this.subagent.type || tr('subagent_card_title');
  }

  private subtitleText(): string {
    const tool = this.subagent.last_tool
      ? (this.subagent.last_tool.summary || this.subagent.last_tool.name)
      : '';
    const parts: string[] = [];
    if (this.subagent.model) parts.push(this.subagent.model);
    if (this.subagent.steps !== undefined && this.subagent.steps > 0) {
      parts.push(tr('subagent_steps_count').replace('{count}', String(this.subagent.steps)));
    }
    if (this.subagent.tokens !== undefined && this.subagent.tokens > 0) {
      parts.push(formatCompactTokens(this.subagent.tokens));
    }
    if (tool) parts.push(tool);
    else if (this.subagent.last_text) parts.push(this.subagent.last_text);
    if (parts.length === 0 && this.subagent.running) return tr('subagent_starting');
    return parts.join(' · ');
  }

  build() {
    Button({ type: ButtonType.Normal }) {
      Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
        Row({ space: Tokens.spaceS }) {
          SymbolGlyph(this.subagent.running ? $r('sys.symbol.clock') : $r('sys.symbol.checkmark_circle_fill'))
            .fontSize('16vp')
            .fontColor([this.subagent.running ? Colors.working : Colors.positive])
            .flexShrink(0)
          Column({ space: 2 }) {
            Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXxs) } }) {
              Text(this.titleText())
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .maxLines(2)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
              if (this.subagent.type) {
                Text(this.subagent.type)
                  .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontColor(Colors.secondary)
                  .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, top: 2, bottom: 2 })
                  .backgroundColor(Colors.control)
                  .borderRadius(Tokens.radiusCapsule)
              }
            }.width('100%')
            if (this.subtitleText()) {
              Text(this.subtitleText())
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .maxLines(2)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .width('100%')
            }
          }.alignItems(HorizontalAlign.Start).layoutWeight(1)
        }
        .alignItems(VerticalAlign.Center)
        .flexBasis(180)
        .flexGrow(1)
        .flexShrink(1)
        Row({ space: Tokens.spaceXxs }) {
          Text(tr('subagent_view_transcript'))
            .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.link)
          SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.link])
        }
      }
      .width('100%')
      .constraintSize({ minHeight: Tokens.controlBar })
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
    }
    .width('100%')
    .padding(0)
    .backgroundColor(Colors.surface)
    .borderRadius(Tokens.radiusCard)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .onClick((): void => {
      Haptics.tap();
      this.onOpenAgent(this.subagent.session_id);
    })
    .id('subagent.card.' + this.subagent.id)
  }
}

/** A child session (a Codex subagent, an Agent a Paseo Agent created) as a card in its parent's chat (core/ChildCards.ts).
 *  Its status follows the child's row, so the card changes in place as the child works, finishes, fails or stops. */
@ComponentV2
export struct ChildSessionCard {
  @Require @Param card: ChildCard;
  @Event onOpen: (machine: string, session: string) => void = (_machine: string, _session: string): void => {};
  @Local private env: NativeEnvironment = nativeEnvironment;

  private statusGlyph(): Resource {
    const status = this.card.status;
    return status === 'running' ? $r('sys.symbol.clock') : status === 'failed' ? $r('sys.symbol.exclamationmark_circle_fill') :
      status === 'stopped' ? Symbols.stop : $r('sys.symbol.checkmark_circle_fill');
  }
  private statusColor(): ResourceColor {
    const status = this.card.status;
    return status === 'running' ? Colors.working : status === 'failed' ? Colors.danger : status === 'stopped' ? Colors.secondary : Colors.positive;
  }
  private subtitleText(): string {
    const parts = [this.card.agent, this.card.model, this.card.lastText].filter((part: string) => !!part);
    return parts.length === 0 && this.card.status === 'running' ? tr('subagent_starting') : parts.join(' · ');
  }

  build() {
    Button({ type: ButtonType.Normal }) {
      Row({ space: Tokens.spaceS }) {
        SymbolGlyph(this.statusGlyph()).fontSize('16vp').fontColor([this.statusColor()]).flexShrink(0)
          .accessibilityText(tr('child_card_status_' + this.card.status))
        Column({ space: 2 }) {
          Text(this.card.title || tr('child_card_untitled'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium).fontColor(Colors.ink)
            .maxLines(2).textOverflow({ overflow: TextOverflow.Ellipsis })
          if (this.subtitleText()) {
            Text(this.subtitleText())
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(this.card.status === 'failed' ? Colors.danger : Colors.secondary)
              .maxLines(2).textOverflow({ overflow: TextOverflow.Ellipsis }).width('100%')
          }
        }.alignItems(HorizontalAlign.Start).layoutWeight(1)
        Text(tr('subagent_card_title'))
          .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.secondary)
          .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, top: 2, bottom: 2 })
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusCapsule)
          .flexShrink(0)
        SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.link]).flexShrink(0)
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)
      .constraintSize({ minHeight: Tokens.controlBar })
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
    }
    .width('100%')
    .padding(0)
    .backgroundColor(Colors.surface)
    .borderRadius(Tokens.radiusCard)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .accessibilityText([tr('subagent_card_title'), this.card.title || tr('child_card_untitled'), tr('child_card_status_' + this.card.status)].join(' · '))
    .onClick((): void => {
      Haptics.tap();
      this.onOpen(this.card.machine, this.card.session);
    })
    .id('child.card.' + this.card.machine + '.' + this.card.session)
  }
}
