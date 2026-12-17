import { LengthMetrics } from '@kit.ArkUI';
import { formatCallElapsed } from '../core/VoiceBarLogic';
import type { UrgentCallTranscriptLine } from '../core/UrgentCallSession';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { IconActions } from '../design/IconActions';
import { PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { UrgentCallCenter, urgentCallCenter } from '../models/UrgentCallCenter';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct UrgentCallScreen {
  @Local private urgent: UrgentCallCenter = urgentCallCenter;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private typedInput: string = '';

  private topSafeInsetVp(): number {
    if (this.env.safeTopPx > 0) {
      try { return Math.max(Tokens.page, this.getUIContext().px2vp(this.env.safeTopPx) + Tokens.spaceS); } catch (_) {}
    }
    return Tokens.page;
  }

  private bottomSafeInsetVp(): number {
    if (this.env.safeBottomPx > 0 && this.env.windowHeightPx > 0) {
      try {
        const inset = Math.max(0, this.getUIContext().px2vp(this.env.windowHeightPx - this.env.safeBottomPx));
        return Math.max(Tokens.page, inset + Tokens.spaceS);
      } catch (_) {}
    }
    return Tokens.page;
  }

  private phaseLabel(): string {
    if (this.urgent.held) return tr('voicebar_status_on_hold');
    if (this.urgent.phase === 'ringing') return tr('urgent_call_state_ringing');
    if (this.urgent.phase === 'connecting') return tr('voicebar_status_connecting');
    if (this.urgent.phase === 'speaking') return tr('urgent_call_state_speaking');
    if (this.urgent.phase === 'confirming') return tr('urgent_call_state_confirming');
    if (this.urgent.phase === 'ended') return tr('urgent_call_state_ended');
    if (this.urgent.muted) return tr('voicebar_status_muted');
    return tr('urgent_call_state_listening');
  }

  private submitTyped(): void {
    const text = this.typedInput.trim();
    if (!text) return;
    Haptics.tap();
    this.typedInput = '';
    this.urgent.submitSpokenOrTyped(text).catch(() => {});
  }

  @Builder ringingBody() {
    Column({ space: Tokens.spaceL }) {
      Blank().layoutWeight(1)
      Stack({ alignContent: Alignment.Center }) {
        Circle()
          .width(124)
          .height(124)
          .fill(this.urgent.activeReviewId ? Colors.selection : Colors.dangerWash)
        Circle()
          .width(84)
          .height(84)
          .fill(this.urgent.activeReviewId ? Colors.link : Colors.danger)
        SymbolGlyph($r('sys.symbol.waveform_circle'))
          .fontSize('36vp')
          .fontColor([Colors.onAction])
      }
      .width(124)
      .height(124)

      Row({ space: Tokens.spaceXs }) {
        PersonaStatusPill({
          label: tr(this.urgent.activeReviewId ? 'weekly_review_call_title' : 'urgent_call_badge'),
          tone: this.urgent.activeReviewId ? 'working' : 'danger'
        })
        if (this.urgent.activeCall?.context_packet?.severity) {
          PersonaStatusPill({
            label: this.urgent.activeCall.context_packet.severity,
            tone: this.urgent.activeCall.context_packet.severity === 'P0' ? 'danger' : 'working'
          })
        }
      }

      Text(this.urgent.activeCall?.title || tr('urgent_call_default_caller'))
        .fontSize(Tokens.typeSize('pageTitle', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('pageTitle'))
        .maxFontScale(Tokens.typeMaxScale('pageTitle'))
        .fontWeight(FontWeight.Bold)
        .fontColor(Colors.ink)
        .textAlign(TextAlign.Center)
        .width('100%')
        .id('urgent.call.ringing.title')

      if (this.urgent.activeCall?.happening || this.urgent.activeCall?.body) {
        Text(this.urgent.activeCall?.happening || this.urgent.activeCall?.body || '')
          .fontSize(Tokens.typeSize('bodyReading', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .fontColor(Colors.secondary)
          .textAlign(TextAlign.Center)
          .width('100%')
      }

      if (!this.urgent.systemCallUiActive) {
        Text(tr('urgent_call_inapp_fallback_note'))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .textAlign(TextAlign.Center)
          .width('100%')
      }

      Blank().layoutWeight(1)

      Row({ space: Tokens.spaceL }) {
        Column({ space: Tokens.spaceXs }) {
          Button({ type: ButtonType.Circle }) {
            SymbolGlyph(IconActions.symbol('voice_end'))
              .fontSize('26vp')
              .fontColor([Colors.onAction])
          }
          .buttonStyle(ButtonStyleMode.EMPHASIZED)
          .backgroundColor(Colors.danger)
          .width(64)
          .height(64)
          .padding(0)
          .accessibilityText(tr('urgent_call_decline'))
          .onClick(() => {
            Haptics.warning();
            this.urgent.declineCall().catch(() => {});
          })
          .id('urgent.call.decline')
          Text(tr('urgent_call_decline'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
        }
        .alignItems(HorizontalAlign.Center)

        Blank().layoutWeight(1)

        Column({ space: Tokens.spaceXs }) {
          Button({ type: ButtonType.Circle }) {
            SymbolGlyph($r('sys.symbol.phone_fill'))
              .fontSize('26vp')
              .fontColor([Colors.onAction])
          }
          .buttonStyle(ButtonStyleMode.EMPHASIZED)
          .backgroundColor(Colors.positive)
          .width(64)
          .height(64)
          .padding(0)
          .accessibilityText(tr('urgent_call_answer'))
          .onClick(() => {
            Haptics.impactMedium();
            this.urgent.answerCall().catch(() => {});
          })
          .id('urgent.call.answer')
          Text(tr('urgent_call_answer'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
        }
        .alignItems(HorizontalAlign.Center)
      }
      .width('100%')
      .padding({ left: Tokens.spaceL, right: Tokens.spaceL, bottom: Tokens.spaceL })
    }
    .width('100%')
    .height('100%')
  }

  @Builder activeCallBody() {
    Column({ space: Tokens.gap }) {
      // Header
      Row({ space: Tokens.spaceS }) {
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph(Symbols.down)
            .fontSize('18vp')
            .fontColor([Colors.ink])
        }
        .attributeModifier(ButtonStyles.icon)
        .accessibilityText(tr('urgent_call_minimize'))
        .onClick(() => {
          Haptics.tap();
          this.urgent.minimize();
        })
        .id('urgent.call.minimize')

        Column({ space: 2 }) {
          Text(this.urgent.activeCall?.title || tr('urgent_call_default_caller'))
            .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(FontWeight.Bold)
            .fontColor(Colors.ink)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .id('urgent.call.title')
          Text(tr(this.urgent.activeReviewId ? 'weekly_review_call_title' : 'urgent_call_badge'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(this.urgent.activeReviewId ? Colors.link : Colors.danger)
          if (this.urgent.callMode === 'walkie_talkie' && !!this.urgent.activeCall?.context_packet) {
            Text(tr('urgent_call_fallback_badge'))
              .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.secondary)
              .id('urgent.call.fallback.badge')
          }
        }
        .layoutWeight(1)
        .alignItems(HorizontalAlign.Start)

        Text(formatCallElapsed(this.urgent.elapsedSeconds))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(Colors.secondary)
          .id('urgent.call.timer')
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)

      // Scrollable matter + decision card + confirm gate + captions
      Scroll() {
        Column({ space: Tokens.gap }) {
          if (this.urgent.activeCall) {
            Column({ space: Tokens.spaceXs }) {
              Text(tr('urgent_call_why_header'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .width('100%')
              if (this.urgent.activeCall.rule && this.urgent.activeCall.rule.text) {
                Text(this.urgent.activeCall.rule.text)
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.danger)
                  .width('100%')
              }
              if (this.urgent.activeCall.happening || this.urgent.activeCall.body) {
                Text(this.urgent.activeCall.happening || this.urgent.activeCall.body)
                  .fontSize(Tokens.typeSize('bodyReading', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyReading'))
                  .maxFontScale(Tokens.typeMaxScale('bodyReading'))
                  .fontColor(Colors.ink)
                  .width('100%')
              }
              if (this.urgent.activeCall.context_packet?.source_ref) {
                Text(this.urgent.activeCall.context_packet.source_ref)
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .width('100%')
              }
            }
            .width('100%')
            .padding(Tokens.page)
            .backgroundColor(Colors.surface)
            .borderRadius(Tokens.radiusCard)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
          }

          // Mandatory Confirm Read-Back Gate
          if (this.urgent.pendingDecision) {
            Column({ space: Tokens.gap }) {
              Text(tr('urgent_call_confirm_banner').replace('{choice}', this.urgent.pendingDecision.said))
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontWeight(FontWeight.Bold)
                .fontColor(Colors.ink)
                .width('100%')
              Text(tr('urgent_call_confirm_hint'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .width('100%')
              Row({ space: Tokens.gap }) {
                Button(tr('cancel'))
                  .attributeModifier(ButtonStyles.secondary)
                  .layoutWeight(1)
                  .onClick(() => {
                    Haptics.tap();
                    this.urgent.cancelPending();
                  })
                  .id('urgent.call.confirm.cancel')
                Button(tr('confirm'))
                  .attributeModifier(ButtonStyles.primary)
                  .layoutWeight(1)
                  .onClick(() => {
                    Haptics.impactMedium();
                    this.urgent.confirmPending().catch(() => {});
                  })
                  .id('urgent.call.confirm.ok')
              }
              .width('100%')
            }
            .width('100%')
            .padding(Tokens.page)
            .backgroundColor(Colors.selection)
            .borderRadius(Tokens.radiusCard)
            .border({ width: 1, color: Colors.link, radius: Tokens.radiusCard })
            .id('urgent.call.confirm.gate')
          } else if (this.urgent.activeCard && this.urgent.activeCard.answerableHere) {
            Column({ space: Tokens.spaceS }) {
              if (this.urgent.activeCard.kind === 'question') {
                if (this.urgent.activeCard.question) {
                  Text(this.urgent.activeCard.question)
                    .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.ink)
                    .width('100%')
                }
                ForEach(this.urgent.activeCard.options.slice(), (option: string) => {
                  Button(option)
                    .attributeModifier(ButtonStyles.secondary)
                    .width('100%')
                    .onClick(() => {
                      Haptics.tap();
                      this.urgent.chooseOption(option);
                    })
                    .id('urgent.call.option.' + option.slice(0, 24))
                }, (option: string) => option)
              } else if (this.urgent.activeCard.kind === 'permission' || this.urgent.activeCard.kind === 'plan') {
                if (this.urgent.activeCard.summary) {
                  Text(this.urgent.activeCard.summary)
                    .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontColor(Colors.ink)
                    .width('100%')
                }
                Row({ space: Tokens.gap }) {
                  Button(tr('reject'))
                    .attributeModifier(ButtonStyles.secondary)
                    .layoutWeight(1)
                    .onClick(() => {
                      Haptics.tap();
                      this.urgent.decideApproval(false);
                    })
                    .id('urgent.call.reject')
                  Button(tr('approve'))
                    .attributeModifier(ButtonStyles.primary)
                    .layoutWeight(1)
                    .onClick(() => {
                      Haptics.impactMedium();
                      this.urgent.decideApproval(true);
                    })
                    .id('urgent.call.approve')
                }
                .width('100%')
              }
            }
            .width('100%')
            .padding(Tokens.page)
            .backgroundColor(Colors.surface)
            .borderRadius(Tokens.radiusCard)
            .id('urgent.call.card')
          }

          // Live Captions
          if (this.urgent.lines.length > 0) {
            Column({ space: Tokens.spaceS }) {
              ForEach(this.urgent.lines, (line: UrgentCallTranscriptLine) => {
                Column({ space: 2 }) {
                  Text(line.who === 'persona' ? tr('persona') : tr('voice_you'))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(line.who === 'owner' ? Colors.link : Colors.secondary)
                    .width('100%')
                  Text(line.text)
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.ink)
                    .width('100%')
                }
                .width('100%')
                .padding(Tokens.inset)
                .backgroundColor(Colors.surface)
                .borderRadius(Tokens.radiusCard)
              }, (line: UrgentCallTranscriptLine) => String(line.id) + ':' + line.who)
            }
            .width('100%')
            .id('urgent.call.captions')
          }
        }
        .width('100%')
      }
      .layoutWeight(1)
      .width('100%')

      // Live speech preview banner (kept separate from typedInput so ASR partials never leak into typed draft)
      if (this.urgent.listeningSpeech && this.urgent.speechPreview) {
        Text(this.urgent.speechPreview)
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.link)
          .maxLines(2)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .width('100%')
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
          .backgroundColor(Colors.selection)
          .borderRadius(Tokens.radiusControl)
          .id('urgent.call.speech.preview')
      }

      // Speech / Typed Reply Bar
      Row({ space: Tokens.spaceXs }) {
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph(this.urgent.listeningSpeech ? IconActions.symbol('voice_interrupt') : $r('sys.symbol.mic_fill'))
            .fontSize('18vp')
            .fontColor([this.urgent.listeningSpeech ? Colors.onAction : Colors.link])
        }
        .buttonStyle(this.urgent.listeningSpeech ? ButtonStyleMode.EMPHASIZED : ButtonStyleMode.NORMAL)
        .backgroundColor(this.urgent.listeningSpeech ? Colors.danger : Colors.control)
        .width(Tokens.touch)
        .height(Tokens.touch)
        .padding(0)
        .enabled(!this.urgent.muted && !this.urgent.held)
        .accessibilityText(tr(this.urgent.listeningSpeech ? 'stop' : 'urgent_call_speak'))
        .onClick(() => {
          Haptics.tap();
          if (this.urgent.listeningSpeech) this.urgent.stopListeningTurn();
          else this.urgent.startListeningTurn();
        })
        .id('urgent.call.speak')

        TextInput({
          text: this.typedInput,
          placeholder: tr(this.urgent.pendingDecision ? 'urgent_call_confirm_input_placeholder' : 'urgent_call_reply_placeholder')
        })
          .layoutWeight(1)
          .constraintSize({ minHeight: Tokens.touch })
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink)
          .placeholderColor(Colors.tertiary)
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusCapsule)
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .onChange((val: string) => { this.typedInput = val; })
          .onSubmit(() => this.submitTyped())
          .id('urgent.call.input')

        Button({ type: ButtonType.Circle }) {
          SymbolGlyph(Symbols.send).fontSize('16vp').fontColor([Colors.onAction])
        }
        .attributeModifier(ButtonStyles.iconPrimary)
        .enabled(this.typedInput.trim().length > 0)
        .accessibilityText(tr('send'))
        .onClick(() => this.submitTyped())
        .id('urgent.call.send')
      }
      .width('100%')

      // Status + Round Footer Controls
      Text(this.phaseLabel())
        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.secondary)
        .textAlign(TextAlign.Center)
        .width('100%')
        .id('urgent.call.state')

      Flex({
        wrap: FlexWrap.Wrap,
        justifyContent: FlexAlign.SpaceEvenly,
        space: { main: LengthMetrics.vp(Tokens.spaceM), cross: LengthMetrics.vp(Tokens.spaceS) }
      }) {
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph(IconActions.symbol(this.urgent.muted ? 'voice_unmute' : 'voice_mute'))
            .fontSize('20vp')
            .fontColor([this.urgent.muted ? Colors.onAction : Colors.ink])
        }
        .buttonStyle(this.urgent.muted ? ButtonStyleMode.EMPHASIZED : ButtonStyleMode.NORMAL)
        .backgroundColor(this.urgent.muted ? Colors.link : Colors.control)
        .width(52)
        .height(52)
        .padding(0)
        .accessibilityText(tr(this.urgent.muted ? 'voice_unmute' : 'voice_mute'))
        .onClick(() => {
          Haptics.tap();
          this.urgent.setMuted(!this.urgent.muted);
        })
        .id('urgent.call.mute')

        Button({ type: ButtonType.Circle }) {
          SymbolGlyph($r('sys.symbol.speaker_wave_2'))
            .fontSize('20vp')
            .fontColor([this.urgent.speakerOn ? Colors.onAction : Colors.ink])
        }
        .buttonStyle(this.urgent.speakerOn ? ButtonStyleMode.EMPHASIZED : ButtonStyleMode.NORMAL)
        .backgroundColor(this.urgent.speakerOn ? Colors.link : Colors.control)
        .width(52)
        .height(52)
        .padding(0)
        .accessibilityText(tr('urgent_call_speaker'))
        .onClick(() => {
          Haptics.tap();
          this.urgent.setSpeaker(!this.urgent.speakerOn);
        })
        .id('urgent.call.speaker')

        Button({ type: ButtonType.Circle }) {
          SymbolGlyph(this.urgent.held ? $r('sys.symbol.play_fill') : $r('sys.symbol.pause_fill'))
            .fontSize('20vp')
            .fontColor([this.urgent.held ? Colors.onAction : Colors.ink])
        }
        .buttonStyle(this.urgent.held ? ButtonStyleMode.EMPHASIZED : ButtonStyleMode.NORMAL)
        .backgroundColor(this.urgent.held ? Colors.working : Colors.control)
        .width(52)
        .height(52)
        .padding(0)
        .accessibilityText(tr(this.urgent.held ? 'urgent_call_resume' : 'urgent_call_hold'))
        .onClick(() => {
          Haptics.tap();
          this.urgent.setHeld(!this.urgent.held);
        })
        .id('urgent.call.hold')

        Button({ type: ButtonType.Circle }) {
          SymbolGlyph(IconActions.symbol('voice_end'))
            .fontSize('22vp')
            .fontColor([Colors.onAction])
        }
        .buttonStyle(ButtonStyleMode.EMPHASIZED)
        .backgroundColor(Colors.danger)
        .width(52)
        .height(52)
        .padding(0)
        .accessibilityText(tr('voice_end'))
        .onClick(() => {
          Haptics.warning();
          this.urgent.hangUp().catch(() => {});
        })
        .id('urgent.call.hangup')
      }
      .width('100%')
      .padding({ bottom: Tokens.spaceS })
    }
    .width('100%')
    .height('100%')
  }

  build() {
    if (this.urgent.overlayVisible && this.urgent.activeCall) {
      Column() {
        if (this.urgent.phase === 'ringing') {
          this.ringingBody()
        } else {
          this.activeCallBody()
        }
      }
      .width('100%')
      .height('100%')
      .padding({ left: Tokens.page, right: Tokens.page, top: this.topSafeInsetVp(), bottom: this.bottomSafeInsetVp() })
      .backgroundColor(Colors.canvas)
      .zIndex(90)
      .id('urgent.call.screen')
    }
  }
}
