import { LengthMetrics } from '@kit.ArkUI';
import { ClientModel } from '../models/ClientModel';
import { ChatMessage } from '../models/Wire';
import { TurnChangeSet } from '../core/WorkPresentation';
import { claudeTakeoverReasonMessageKey } from '../core/ClaudeTakeover';
import { formatHeldStatusLine } from '../core/HeldMessagePresentation';
import { Colors } from '../design/Colors';
import { Tokens } from '../design/Tokens';
import { ButtonStyles } from '../design/Controls';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Haptics } from '../platform/Haptics';
import { canDirectSendSuggestion, ComposerSuggestionChip } from '../core/NextSuggestions';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { TurnReviewSheet } from './TurnReviewSheet';
import { HeldBackgroundBlockerRow } from './ConversationFallbackSlot';
import { OfflineQueueBanner } from './OfflineQueueBanner';

@ComponentV2
export struct ConversationTurnReviewHost {
  @Require @Param model: ClientModel;
  @Require @Param changes: TurnChangeSet;
  @Param machineId: string = '';
  @Param cwd: string = '';
  @Param canReview: boolean = false;
  @Param initialTargetPath: string = '';
  @Event onOpenFile: (path: string) => void = (_p: string) => {};
  @Event onClose: () => void = () => {};

  build() {
    TurnReviewSheet({
      model: this.model,
      changes: this.changes,
      machineId: this.machineId,
      cwd: this.cwd,
      canReview: this.canReview,
      initialTargetPath: this.initialTargetPath,
      onOpenFile: (path: string): void => this.onOpenFile(path),
      onClose: (): void => this.onClose()
    })
  }
}

@ComponentV2
export struct ConversationHeldStatusRow {
  @Require @Param model: ClientModel;
  @Require @Param message: ChatMessage;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Event onRetryHeld: (message: ChatMessage) => void = (_m: ChatMessage) => {};
  @Event onCancelHeld: (message: ChatMessage) => void = (_m: ChatMessage) => {};

  build() {
    Column({ space: Tokens.fine }) {
      if (this.model.heldBlockerFor(this.message)?.blocker === 'background_tasks') {
        HeldBackgroundBlockerRow({
          model: this.model,
          message: this.message,
          blocker: this.model.heldBlockerFor(this.message)!
        })
      } else {
        Row({ space: Tokens.spaceXs }) {
          if (this.message.held!.queued && this.message.held!.state !== 'failed') {
            SymbolGlyph($r('sys.symbol.clock')).fontSize('13vp').fontColor([Colors.secondary]).accessibilityLevel('no')
          }
          Text(formatHeldStatusLine(this.message.held!, tr))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(this.message.held!.state === 'failed'
              ? Colors.danger
              : (this.message.held!.queued ? Colors.secondary : Colors.working))
            .constraintSize({ maxWidth: '100%' })
            .id('chat.held.status.' + this.message.held!.id)
        }.alignItems(VerticalAlign.Center).justifyContent(FlexAlign.End).constraintSize({ maxWidth: '100%' })
      }
      if (this.model.heldRetryPending(this.message)) {
        Text(tr('agent_delivery_updating'))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .constraintSize({ maxWidth: '100%' })
          .id('chat.held.update.' + this.message.held!.id)
      }
      Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.End, alignContent: FlexAlign.Center }) {
        if (this.model.offersHeldAction(this.message, true)) {
          Button(tr('retry')).buttonStyle(ButtonStyleMode.TEXTUAL)
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .constraintSize({ minHeight: Tokens.touch, minWidth: Tokens.touch })
            .enabled(this.model.canActOnHeld(this.message, true))
            .accessibilityText(tr('retry'))
            .onClick(() => this.onRetryHeld(this.message))
            .id('chat.held.retry.' + this.message.held!.id)
        }
        if (this.model.offersHeldAction(this.message, false)) {
          Button(tr('cancel')).buttonStyle(ButtonStyleMode.TEXTUAL)
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .constraintSize({ minHeight: Tokens.touch, minWidth: Tokens.touch })
            .enabled(this.model.canActOnHeld(this.message, false))
            .accessibilityText(tr('cancel'))
            .onClick(() => this.onCancelHeld(this.message))
            .id('chat.held.cancel.' + this.message.held!.id)
        }
      }.width('100%')
    }.alignItems(HorizontalAlign.End).width('100%')
  }
}

@ComponentV2
export struct ConversationClaudeTakeoverPanel {
  @Require @Param model: ClientModel;
  @Param takingOver: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Event onTakeOver: () => void = () => {};
  @Event onForkFallback: () => void = () => {};

  build() {
    Column({ space: Tokens.spaceXs }) {
      Row({ space: Tokens.gap }) {
        if (this.model.claudeTakeoverCanResume()) {
          Button(tr('claude_takeover_action'))
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .attributeModifier(ButtonStyles.secondary)
            .constraintSize({ minHeight: Tokens.controlBar })
            .enabled(!this.takingOver)
            .accessibilityText(tr('claude_takeover_action'))
            .onClick(() => this.onTakeOver())
            .id('chat.claude_takeover')
        }
        if (this.model.claudeTakeoverCanForkFallback()) {
          Button(tr('claude_takeover_fork_action'))
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .attributeModifier(this.model.claudeTakeoverCanResume() ? ButtonStyles.quiet : ButtonStyles.secondary)
            .constraintSize({ minHeight: Tokens.controlBar })
            .enabled(!this.takingOver)
            .accessibilityText(tr('claude_takeover_fork_action'))
            .onClick(() => this.onForkFallback())
            .id('chat.claude_takeover.fork')
        }
      }
      .width('100%')
      .justifyContent(FlexAlign.Center)
      if (!this.model.claudeTakeoverCanResume() && this.model.claudeTakeoverCapability()) {
        Text(tr(claudeTakeoverReasonMessageKey(this.model.claudeTakeoverCapability()!.reason)))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .textAlign(TextAlign.Center)
          .padding({ left: Tokens.page, right: Tokens.page })
          .id('chat.claude_takeover.reason')
      }
    }.width('100%')
  }
}

@ComponentV2
export struct ConversationOfflineQueueHost {
  @Require @Param model: ClientModel;
  @Param sending: boolean = false;
  @Param canStageDraft: boolean = false;

  build() {
    if (!this.model.demo && (this.model.offlineQueueItems.length > 0 || !this.model.connected)) {
      OfflineQueueBanner({
        items: this.model.offlineQueueItems,
        connected: this.model.connected,
        canSendOnline: this.model.canSendOfflineQueuedNow() && !this.sending,
        optIn: this.model.offlineQueueOptIn,
        canStageDraft: this.canStageDraft,
        busy: this.model.offlineQueueBusy || this.sending,
        onToggleOptIn: (enabled: boolean) => { void this.model.setOfflineQueueOptIn(enabled); },
        onStageDraft: () => { void this.model.queueOfflineMessage(this.model.draft, false); },
        onEditItem: (id: string) => { void this.model.editOfflineQueueItem(id); },
        onRemoveItem: (id: string) => { void this.model.removeOfflineQueueItem(id); },
        onSendNow: (id: string) => { void this.model.sendOfflineQueueItemNow(id); },
        onToggleAutoSend: (id: string, enabled: boolean) => { void this.model.toggleOfflineItemAutoSend(id, enabled); }
      })
    }
  }
}

@ComponentV2
export struct ConversationSuggestionChipsBar {
  @Require @Param suggestions: ComposerSuggestionChip[];
  @Param availableWidth: number = 360;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Event onFill: (chip: ComposerSuggestionChip) => void = (_chip: ComposerSuggestionChip) => {};
  @Event onSendNow: (chip: ComposerSuggestionChip) => void = (_chip: ComposerSuggestionChip) => {};

  @Builder
  private chipMenu(chip: ComposerSuggestionChip) {
    Menu() {
      if (canDirectSendSuggestion(chip)) {
        MenuItem({ content: tr('suggestion_send_now') })
          .onClick(() => this.onSendNow(chip))
          .id('chat.suggestion.send_now')
      }
      MenuItem({ content: tr('suggestion_fill_in') })
        .onClick(() => this.onFill(chip))
        .id('chat.suggestion.fill_in')
    }
  }

  build() {
    if (this.suggestions.length > 0) {
      Stack({ alignContent: Alignment.End }) {
        Scroll() {
          Row({ space: Tokens.spaceS }) {
            ForEach(this.suggestions, (chip: ComposerSuggestionChip, index: number) => {
              Button({ type: ButtonType.Capsule }) {
                Row({ space: Tokens.spaceS }) {
                  SymbolGlyph($r('sys.symbol.wand_and_stars'))
                    .fontSize(Tokens.cappedFontVp('secondary', this.env.fontScale, this.env.isCompactSlab))
                    .fontColor([Colors.ai])
                  Text(chip.text)
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.ink)
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                    .constraintSize({ maxWidth: Math.min(300, Math.max(220, Math.round(this.availableWidth * 0.68))) })
                  Text(tr('suggestion_use'))
                    .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.link)
                    .maxLines(1)
                }
                .alignItems(VerticalAlign.Center)
              }
              .constraintSize({ minHeight: Tokens.controlCompact })
              .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
              .backgroundColor(Colors.aiWash)
              .border({
                width: PhoneStyle.surfaceEdgeWidth(0.5),
                color: PhoneStyle.cardBorder(this.env.dark),
                radius: Tokens.radiusCapsule
              })
              .accessibilityText(chip.text)
              .accessibilityDescription(tr(canDirectSendSuggestion(chip) ? 'suggestion_hint_safe' : 'suggestion_hint_risky'))
              .onClick(() => this.onFill(chip))
              .bindContextMenu(this.chipMenu(chip), ResponseType.LongPress)
              .id('chat.suggestion.' + String(index))
            }, (chip: ComposerSuggestionChip, index: number) => String(index) + ':' + chip.text + ':' + String(chip.risky))
          }
          .padding({ left: Tokens.spaceXs, right: 20 })
        }
        .scrollable(ScrollDirection.Horizontal)
        .scrollBar(BarState.Off)
        .width('100%')
        .id('chat.suggestions')

        Row()
          .width(24)
          .height(Tokens.controlCompact)
          .linearGradient({
            direction: GradientDirection.Right,
            colors: [
              [Colors.canvasFogStart, 0],
              [Colors.canvas, 1]
            ]
          })
          .hitTestBehavior(HitTestMode.None)
          .accessibilityLevel('no')
          .id('chat.suggestions.edge_fade')
      }
      .width('100%')
    }
  }
}

@ComponentV2
export struct ConversationItemsLoadErrorBanner {
  @Require @Param model: ClientModel;
  @Local private env: NativeEnvironment = nativeEnvironment;

  build() {
    Column() {
      Row({ space: Tokens.spaceS }) {
        Column({ space: Tokens.spaceXxs }) {
          Text(tr(this.model.itemsPageError))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.danger)
            .width('100%')
            .id('chat.items.error.headline')
          if (this.model.itemsPageErrorDetail) {
            Text(this.model.itemsPageErrorDetail)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
              .id('chat.items.error.detail')
          }
          if (this.model.itemsAutoRetryPending && !this.model.itemsRetrying) {
            Text(tr('items_auto_retrying'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
              .id('chat.items.error.auto_retrying')
          }
        }
        .layoutWeight(1)
        .alignItems(HorizontalAlign.Start)

        Button(tr(this.model.itemsRetrying ? 'items_retrying' : 'retry'), { type: ButtonType.Capsule })
          .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.danger)
          .backgroundColor(Colors.surface)
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .enabled(!this.model.itemsRetrying && this.model.connected)
          .onClick(() => {
            Haptics.tap();
            void this.model.retryTranscriptLoad();
          })
          .id('chat.items.error.retry')
      }
      .width('100%')
      .padding(Tokens.inset)
      .backgroundColor(Colors.dangerWash)
      .borderRadius(Tokens.radiusCard)
      .border({
        width: PhoneStyle.surfaceEdgeWidth(0.5),
        color: Colors.hairlineGlass,
        radius: Tokens.radiusCard
      })
      .alignItems(VerticalAlign.Center)
      .id('chat.items.error.banner')
    }
    .width('100%')
    .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
  }
}

