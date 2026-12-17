import type { InboxHandoffDestination, InboxHandoffTarget } from '../core/InboxActions';
import { handoffUnavailableLabelKey, listInboxHandoffDestinations } from '../core/InboxActions';
import { Colors } from '../design/Colors';
import { SelectStyles } from '../design/Controls';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { InboxWorkspace } from '../models/InboxWorkspace';
import { nativeEnvironment } from '../platform/NativeEnvironment';
import { Disclosure } from './Disclosure';

@ComponentV2
export struct InboxHandoffDestinationPicker {
  @Require @Param workspace: InboxWorkspace;
  @Param compact: boolean = true;

  private isSelected(kind: 'main' | 'new' | 'conversation' | 'agent', dest?: InboxHandoffDestination): boolean {
    const cur = this.workspace.handoffDestination;
    if (!cur || cur.kind !== kind) return false;
    if (!dest) return true;
    return cur.machine_id === dest.machine_id && cur.session_id === dest.session_id;
  }

  private asTarget(dest: InboxHandoffDestination): InboxHandoffTarget {
    return {
      kind: dest.kind,
      machine_id: dest.machine_id,
      session_id: dest.session_id,
      title: dest.title || tr(dest.kind === 'conversation' ? 'inbox_handoff_untitled_chat' : 'inbox_handoff_agent_label')
    };
  }

  private currentChatList(): InboxHandoffDestination[] {
    return listInboxHandoffDestinations(
      this.workspace.handoffChats,
      this.workspace.handoffMoreOpen,
      this.workspace.handoffSearchQuery
    );
  }

  private currentAgentList(): InboxHandoffDestination[] {
    return listInboxHandoffDestinations(
      this.workspace.handoffAgents,
      this.workspace.handoffMoreOpen,
      this.workspace.handoffSearchQuery
    );
  }

  private pickTargetsList(): InboxHandoffTarget[] {
    const targets: InboxHandoffTarget[] = [
      { kind: 'main', machine_id: '', session_id: '', title: tr('inbox_handoff_target_main') },
      { kind: 'new', machine_id: '', session_id: '', title: tr('inbox_handoff_target_new') }
    ];
    for (const chat of this.workspace.handoffChats) {
      if (!chat.reason) targets.push(this.asTarget(chat));
    }
    for (const ag of this.workspace.handoffAgents) {
      if (!ag.reason) targets.push(this.asTarget(ag));
    }
    return targets;
  }

  private destinationSelectItems(): SelectOption[] {
    const selectItems: SelectOption[] = [
      { value: tr('inbox_handoff_target_main') },
      { value: tr('inbox_handoff_target_new') }
    ];
    const chatsLabel = tr('inbox_handoff_tab_chats');
    for (const chat of this.workspace.handoffChats) {
      if (!chat.reason) {
        const label = chat.title || tr('inbox_handoff_untitled_chat');
        selectItems.push({ value: chatsLabel + ' · ' + label });
      }
    }
    const agentsLabel = tr('inbox_handoff_tab_agents');
    for (const ag of this.workspace.handoffAgents) {
      if (!ag.reason) {
        const label = ag.title || tr('inbox_handoff_agent_label');
        selectItems.push({ value: agentsLabel + ' · ' + label });
      }
    }
    return selectItems;
  }

  @Builder destinationSummaryRow(dest: InboxHandoffDestination) {
    Row({ space: Tokens.spaceS }) {
      Column({ space: Tokens.spaceXxs }) {
        Text(dest.title || tr(dest.kind === 'conversation' ? 'inbox_handoff_untitled_chat' : 'inbox_handoff_agent_label'))
          .fontSize(Tokens.typeSize('secondary', this.compact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium)
          .fontColor(dest.reason ? Colors.tertiary : Colors.ink)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
        if (dest.hit_snippet || dest.machine_title) {
          Text(dest.hit_snippet || dest.machine_title)
            .fontSize(Tokens.typeSize('caption', this.compact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
      }.layoutWeight(1).alignItems(HorizontalAlign.Start)
      if (dest.reason) {
        Text(tr(handoffUnavailableLabelKey(dest.reason)))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
      } else if (this.isSelected(dest.kind, dest)) {
        Text(tr('inbox_handoff_selected_mark'))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.link)
      }
    }
    .width('100%')
    .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
    .backgroundColor(this.isSelected(dest.kind, dest) ? Colors.selectedFilterFill : Colors.surface)
    .borderRadius(Tokens.radiusControl)
    .id('inbox.handoff.dest.' + dest.kind + '.' + dest.session_id)
  }

  build() {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceXs }) {
        Text(tr('inbox_handoff_target_prefix'))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
        Text(this.workspace.handoffDestination?.title || tr(this.workspace.handoffDestinationTitleKey()))
          .fontSize(Tokens.typeSize('secondary', this.compact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium)
          .fontColor(this.workspace.handoffRequiresChoice ? Colors.danger : Colors.ink)
          .layoutWeight(1)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
        if (this.workspace.handoffLastTime) {
          Text(tr('inbox_handoff_last_time'))
            .fontSize(Tokens.typeSize('caption', this.compact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.link)
        }
      }.width('100%').alignItems(VerticalAlign.Center).id('inbox.handoff.destination.header')

      if (this.workspace.handoffRestoreNotice) {
        Text(tr(this.workspace.handoffRestoreNotice))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.danger)
          .width('100%')
          .id('inbox.handoff.restore.notice')
      }

      Select(this.destinationSelectItems())
        .attributeModifier(SelectStyles.inline)
        .value(this.workspace.handoffDestination?.title || tr(this.workspace.handoffDestinationTitleKey()))
        .enabled(!['pending', 'unknown'].includes(this.workspace.writeState))
        .onSelect((index: number) => {
          const picked = this.pickTargetsList()[index];
          if (picked) this.workspace.selectHandoffDestination(picked);
        })
        .id('inbox.handoff.destination.select')

      if (this.workspace.handoffDestinationsLoading) {
        Text(tr('loading'))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
      }

      Disclosure({
        open: this.workspace.handoffMoreOpen,
        label: tr(this.workspace.handoffMoreOpen ? 'back' : 'inbox_handoff_more_conversations'),
        fullWidth: true,
        compact: this.compact,
        viewId: 'inbox.handoff.more.toggle',
        onToggle: () => {
          const next = !this.workspace.handoffMoreOpen;
          this.workspace.handoffMoreOpen = next;
          if (!next) this.workspace.handoffSearchQuery = '';
        }
      })

      if (this.workspace.handoffMoreOpen) {
        Search({
          value: this.workspace.handoffSearchQuery,
          placeholder: tr('inbox_handoff_search_chats')
        })
          .width('100%')
          .constraintSize({ minHeight: Tokens.controlBar })
          .textFont({ size: Tokens.cappedFontVp('bodyUi', nativeEnvironment.fontScale, this.compact) })
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', nativeEnvironment.fontScale, this.compact) })
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .onChange((v: string) => { this.workspace.handoffSearchQuery = v; })
          .id('inbox.handoff.search')
      }

      Text(tr('inbox_handoff_tab_chats'))
        .fontSize(Tokens.typeSize('caption', this.compact))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.secondary)
        .width('100%')
      if (this.currentChatList().length === 0) {
        Text(tr('inbox_handoff_no_more_conversations'))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      } else {
        ForEach(this.currentChatList(), (dest: InboxHandoffDestination) => {
          this.destinationSummaryRow(dest)
        }, (dest: InboxHandoffDestination) => dest.machine_id + '/' + dest.session_id + '|' + dest.reason)
      }

      Text(tr('inbox_handoff_tab_agents'))
        .fontSize(Tokens.typeSize('caption', this.compact))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.secondary)
        .width('100%')
      if (this.currentAgentList().length === 0) {
        Text(tr('inbox_handoff_no_more_agents'))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      } else {
        ForEach(this.currentAgentList(), (dest: InboxHandoffDestination) => {
          this.destinationSummaryRow(dest)
        }, (dest: InboxHandoffDestination) => dest.machine_id + '/' + dest.session_id + '|' + dest.reason)
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }
}
