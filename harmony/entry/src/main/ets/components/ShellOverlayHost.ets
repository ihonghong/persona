/**
 * Global shell overlay stack extracted from Index.ets (#23046).
 *
 * Preserves exact Z-order layering (90 > 85 > 50 > 40 > 30 > 20), theme wrapping,
 * transparent pass-through hit testing, and all child UI identifiers.
 */

import { ClientModel } from '../models/ClientModel';
import { DeviceFeatures } from '../models/DeviceFeatures';
import { DeviceLook } from '../models/DeviceLook';
import { UrgentCallCenter } from '../models/UrgentCallCenter';
import { ResourceRow } from '../models/Wire';
import { nativeLookTheme } from '../design/LookTheme';
import { Tokens } from '../design/Tokens';
import { NativeEnvironment } from '../platform/NativeEnvironment';
import { NativeClipboardOfferWatcher } from '../platform/NativeClipboardOffer';
import { ClipboardOfferBanner } from './ClipboardOfferBanner';
import { FloatingToastOverlay } from './FloatingToastOverlay';
import { ComputerScreenPipOverlay } from './ComputerScreenPipOverlay';
import { PhoneMessageLiftHost, PhoneMessageLiftHostLayer } from './PhoneMessageLift';
import { CallReturnPill } from './CallReturnPill';
import { ShortcutCheatSheetHud } from './ShortcutCheatSheetHud';
import { UrgentCallScreen } from './UrgentCallScreen';

@ComponentV2
export struct ShellOverlayHost {
  @Require @Param model: ClientModel;
  @Require @Param look: DeviceLook;
  @Require @Param environment: NativeEnvironment;
  @Require @Param clipboardOffer: NativeClipboardOfferWatcher;
  @Require @Param messageLift: PhoneMessageLiftHost;
  @Require @Param deviceState: DeviceFeatures;
  @Require @Param urgentCalls: UrgentCallCenter;
  @Param isWide: boolean = false;
  @Param supportsInspector: boolean = false;
  @Param compactNavInset: number = 0;
  @Param toastBottomOffset: number = 90;
  @Param viewingActiveVoiceChat: boolean = false;
  @Param shortcutHudOpen: boolean = false;
  @Event onClipboardSend: () => void = () => {};
  @Event onClipboardInsert: () => void = () => {};
  @Event onRestorePip: (row: ResourceRow) => void = () => {};
  @Event onReturnVoice: () => void = () => {};
  @Event onReturnWeeklyReview: (reviewId: string, callId: string) => void = () => {};
  @Event onCloseShortcutHud: () => void = () => {};

  build() {
    Stack({ alignContent: Alignment.TopStart }) {
      Column() {
        if (this.clipboardOffer.activeOffer && !this.clipboardOffer.inlineComposerFocused) {
          Column() {
            ClipboardOfferBanner({
              offer: this.clipboardOffer.activeOffer!,
              busy: this.clipboardOffer.busy,
              onSendToMachine: () => this.onClipboardSend(),
              onInsertToChat: () => this.onClipboardInsert(),
              onDismiss: () => { this.clipboardOffer.dismiss(); }
            })
          }
          .width('100%')
          .padding({ left: 16, right: 16, top: this.isWide ? 12 : Math.max(54, this.compactNavInset + 50), bottom: 6 })
          .alignItems(HorizontalAlign.Center)
          .hitTestBehavior(HitTestMode.Transparent)
        }
        FloatingToastOverlay({
          reconnecting: !!this.model.profile.id && !this.model.demo && !this.model.connected,
          topOffset: this.isWide ? 14 : Math.max(58, this.compactNavInset + 56),
          dockedBottom: !this.isWide,
          bottomOffset: this.toastBottomOffset
        })
      }
      .width('100%')
      .height('100%')
      .alignItems(HorizontalAlign.Center)
      .justifyContent(this.isWide ? FlexAlign.Start : FlexAlign.End)
      .hitTestBehavior(HitTestMode.Transparent)
      .zIndex(20)

      Stack() {
        ComputerScreenPipOverlay({
          topOffset: this.isWide ? 20 : Math.max(58, this.compactNavInset + 56),
          bottomOffset: this.toastBottomOffset + 16,
          onRestore: (row: ResourceRow): void => {
            this.onRestorePip(row);
          }
        })
      }
      .width('100%')
      .height('100%')
      .hitTestBehavior(HitTestMode.Transparent)
      .zIndex(30)

      if (this.messageLift.current) {
        Column() {
          WithTheme({
            theme: nativeLookTheme(this.look, this.model.style, this.environment.dark),
            colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT
          }) {
            PhoneMessageLiftHostLayer({ content: this.messageLift.current!.content })
          }
        }
        .width('100%')
        .height('100%')
        .zIndex(40)
      }

      if (this.model.profile.id && !this.urgentCalls.overlayVisible &&
        ((this.deviceState.voiceActive && !this.viewingActiveVoiceChat) ||
          this.urgentCalls.hasMinimizedCall() ||
          this.urgentCalls.remoteLiveCalls().length > 0 ||
          (['opening', 'still_opening', 'binding'].includes(this.deviceState.starterCallPhase) && !this.deviceState.voiceActive))) {
        Column() {
          CallReturnPill({
            showVoicePill: this.deviceState.voiceActive && !this.viewingActiveVoiceChat,
            onReturnVoice: () => this.onReturnVoice(),
            onReturnUrgent: () => {
              if (this.urgentCalls.activeReviewId) {
                this.onReturnWeeklyReview(this.urgentCalls.activeReviewId, this.urgentCalls.activeReviewCallId);
              } else {
                this.urgentCalls.restore();
              }
            },
            onEndRemoteLiveCall: (callId: string) => {
              this.urgentCalls.endLiveCall(this.model, callId).catch(() => {});
            }
          })
        }
        .width('100%')
        .padding({ left: Tokens.page, right: Tokens.page, top: this.isWide ? (this.model.demo ? 46 : 12) : Math.max(52, this.compactNavInset + 50) })
        .alignItems(HorizontalAlign.Center)
        .position({ x: 0, y: 0 })
        .hitTestBehavior(HitTestMode.Transparent)
        .zIndex(50)
      }

      if (this.shortcutHudOpen) {
        Column() {
          WithTheme({
            theme: nativeLookTheme(this.look, this.model.style, this.environment.dark),
            colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT
          }) {
            ShortcutCheatSheetHud({
              supportsInspector: this.isWide && this.supportsInspector,
              isWide: this.isWide,
              onClose: () => this.onCloseShortcutHud()
            })
          }
        }
        .width('100%')
        .height('100%')
        .zIndex(85)
      }

      if (this.urgentCalls.overlayVisible) {
        Column() {
          WithTheme({
            theme: nativeLookTheme(this.look, this.model.style, this.environment.dark),
            colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT
          }) {
            UrgentCallScreen()
          }
        }
        .width('100%')
        .height('100%')
        .zIndex(90)
      }
    }
    .width('100%')
    .height('100%')
    .hitTestBehavior(HitTestMode.Transparent)
  }
}
