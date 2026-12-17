import type { ActionBatchCardView, ActionBatchDisplayItem } from '../core/OutboundSenders';
import { formatActionBatchExpiresLabel } from '../core/OutboundSenders';
import { Colors } from '../design/Colors';
import { PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct ActionBatchApprovalCard {
  @Require @Param view: ActionBatchCardView;
  @Param compact: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private badgeText(): string {
    if (this.view.expired) {
      return tr('action_batch_expired_badge');
    }
    return tr('action_batch_count_badge').replace('{count}', String(this.view.itemCount));
  }

  private expirySummary(): string {
    if (!this.view.expiresAt) return '';
    if (this.view.expired) return tr('action_batch_expired_notice');
    return tr('action_batch_expires_at').replace('{when}', formatActionBatchExpiresLabel(this.view.expiresAt));
  }

  build() {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceS }) {
        Text(tr('action_batch_title'))
          .fontSize(Tokens.typeSize('sectionHeader', this.compact))
          .minFontScale(Tokens.typeMinScale('sectionHeader'))
          .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .layoutWeight(1)
        PersonaStatusPill({
          label: this.badgeText(),
          tone: this.view.expired ? 'danger' : 'needs'
        })
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)

      if (this.expirySummary()) {
        Text(this.expirySummary())
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(this.view.expired ? Colors.danger : Colors.secondary)
          .wordBreak(WordBreak.BREAK_WORD)
          .width('100%')
          .id('interaction.permission.action_batch.expiry')
      }

      if (this.view.summaryHeader) {
        Text(this.view.summaryHeader)
          .fontSize(Tokens.typeSize('secondary', this.compact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.ink)
          .wordBreak(WordBreak.BREAK_WORD)
          .width('100%')
      }

      if (this.view.items.length > 0) {
        Column({ space: Tokens.spaceXs }) {
          ForEach(this.view.items, (item: ActionBatchDisplayItem) => {
            Column({ space: Tokens.spaceXxs }) {
              Text(item.headerLine)
                .fontSize(Tokens.typeSize('bodyUi', this.compact))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .wordBreak(WordBreak.BREAK_WORD)
                .width('100%')
              ForEach(item.detailLines, (line: string, lineIndex: number) => {
                Text(line)
                  .fontSize(Tokens.typeSize('secondary', this.compact))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.secondary)
                  .wordBreak(WordBreak.BREAK_WORD)
                  .width('100%')
                  .id('interaction.permission.action_batch.item.' + String(item.index) + '.line.' + String(lineIndex))
              }, (line: string, lineIndex: number) => String(item.index) + ':' + String(lineIndex) + ':' + line)
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.subtle)
            .borderRadius(Tokens.radiusControl)
            .id('interaction.permission.action_batch.item.' + String(item.index))
          }, (item: ActionBatchDisplayItem) => String(item.index) + ':' + item.headerLine)
        }
        .width('100%')
      } else if (this.view.fullSummary) {
        Text(this.view.fullSummary)
          .fontSize(Tokens.typeSize('secondary', this.compact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.ink)
          .wordBreak(WordBreak.BREAK_WORD)
          .width('100%')
      }

      Text(tr('action_batch_once_hint'))
        .fontSize(Tokens.typeSize('caption', this.compact))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.tertiary)
        .wordBreak(WordBreak.BREAK_WORD)
        .width('100%')
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .padding(Tokens.spaceM)
    .backgroundColor(Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: PhoneStyle.cardBorder(this.env.dark),
      radius: PhoneStyle.cardRadius
    })
    .id('interaction.permission.action_batch')
  }
}
