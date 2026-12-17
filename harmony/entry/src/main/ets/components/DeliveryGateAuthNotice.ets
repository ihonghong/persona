import type { NormalizedGitHubAuthStatus, PRAuthReadFailure } from '../core/TasksKernel';
import { Colors } from '../design/Colors';
import { PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { Disclosure } from './Disclosure';

@ComponentV2
export struct TaskPRAuthFailureNotice {
  @Require @Param failure: PRAuthReadFailure;
  @Param compact: boolean = false;
  @Local private urlsOpen: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  build() {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceS }) {
        SymbolGlyph($r('sys.symbol.exclamationmark_triangle'))
          .fontSize('15vp')
          .fontColor([Colors.needs])
          .accessibilityLevel('no')
        Text(tr('delivery_pr_auth_title'))
          .fontSize(Tokens.typeSize('sectionHeader', this.compact))
          .minFontScale(Tokens.typeMinScale('sectionHeader'))
          .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .wordBreak(WordBreak.BREAK_WORD)
          .layoutWeight(1)
        PersonaStatusPill({ label: tr('delivery_pr_auth_badge'), tone: 'needs' })
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)

      Text(tr('delivery_pr_auth_body'))
        .fontSize(Tokens.typeSize('secondary', this.compact))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary)
        .wordBreak(WordBreak.BREAK_WORD)
        .width('100%')

      if (this.failure.summary) {
        Text(this.failure.summary)
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.tertiary)
          .wordBreak(WordBreak.BREAK_WORD)
          .width('100%')
      }

      if (this.failure.urls.length > 0) {
        Disclosure({
          open: this.urlsOpen,
          label: tr('delivery_pr_auth_affected_prs').replace('{count}', String(this.failure.urls.length)),
          compact: true,
          fullWidth: true,
          viewId: 'core_tasks.detail.delivery_pr_auth.urls',
          onToggle: () => {
            this.urlsOpen = !this.urlsOpen;
          }
        }) {
          Column({ space: Tokens.spaceXxs }) {
            ForEach(this.failure.urls, (url: string) => {
              Text(url)
                .fontFamily('monospace')
                .fontSize(Tokens.typeSize('caption', this.compact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .wordBreak(WordBreak.BREAK_WORD)
                .width('100%')
            }, (url: string) => url)
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceS)
          .backgroundColor(Colors.subtle)
          .borderRadius(Tokens.radiusControl)
        }
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .padding(Tokens.spaceL)
    .backgroundColor(Colors.needsWash)
    .borderRadius(PhoneStyle.cardRadius)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: PhoneStyle.cardBorder(this.env.dark),
      radius: PhoneStyle.cardRadius
    })
    .id('core_tasks.detail.delivery_pr_auth_notice')
  }
}

@ComponentV2
export struct DeliveryGateAuthStatusNotice {
  @Require @Param deliveryGate: string;
  @Param authStatus: NormalizedGitHubAuthStatus | null = null;
  @Param compact: boolean = false;

  build() {
    if (this.authStatus && this.authStatus.state === 'ready') {
      Row({ space: Tokens.spaceS }) {
        PersonaStatusPill({ label: tr('delivery_gate_github_auth_ready'), tone: 'teal' })
      }
      .width('100%')
      .padding({ top: Tokens.spaceXxs })
      .id('settings.delivery_gate.github_auth.ready')
    } else if (this.authStatus && this.deliveryGate !== 'off') {
      Column({ space: Tokens.spaceXs }) {
        Row({ space: Tokens.spaceS }) {
          SymbolGlyph($r('sys.symbol.exclamationmark_triangle'))
            .fontSize('14vp')
            .fontColor([Colors.needs])
            .accessibilityLevel('no')
          Text(tr(this.authStatus.state === 'error'
            ? 'delivery_gate_github_auth_error'
            : 'delivery_gate_github_auth_missing'))
            .fontSize(Tokens.typeSize('caption', this.compact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .wordBreak(WordBreak.BREAK_WORD)
            .layoutWeight(1)
        }
        .width('100%')
        .alignItems(VerticalAlign.Top)

        Text(tr('delivery_gate_github_auth_workaround'))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .wordBreak(WordBreak.BREAK_WORD)
          .width('100%')

        if (this.authStatus.reason) {
          Text(this.authStatus.reason)
            .fontSize(Tokens.typeSize('label', this.compact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.tertiary)
            .wordBreak(WordBreak.BREAK_WORD)
            .width('100%')
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .padding(Tokens.spaceM)
      .backgroundColor(Colors.needsWash)
      .borderRadius(Tokens.radiusControl)
      .id('settings.delivery_gate.github_auth.warning')
    }
  }
}
