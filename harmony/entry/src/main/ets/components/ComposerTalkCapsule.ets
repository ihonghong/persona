import { i18n } from '@kit.LocalizationKit';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { Motion } from '../design/Motion';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import {
  ComposerFieldPress,
  TALK_FIELD_HOLD_DELAY_MS,
  TALK_PREVIEW_MAX_LINES,
  TalkCapsulePhase,
  TalkCapsuleStateMachine,
  TalkReleaseOutcome,
  TalkReleaseZone
} from '../core/TalkCapsuleState';
import { toastCenter } from '../models/ToastCenter';
import { Haptics } from '../platform/Haptics';
import { DictationListener, NativeDictation } from '../platform/NativeDictation';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct ComposerHoldHint {
  @Param queued: boolean = false;
  @Param pressed: boolean = false;
  @Param minHeight: number = Tokens.touch;

  build() {
    Row({ space: 4 }) {
      SymbolGlyph($r('sys.symbol.mic'))
        .fontSize('14vp')
        .fontColor([Colors.secondary])
      Text(tr(this.queued ? 'talk_hold_to_add_note' : 'talk_hold_to_transcribe'))
        .fontSize(Tokens.typeSize('secondary', nativeEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
        .flexShrink(1)
    }
    .width('100%')
    .constraintSize({ minHeight: this.minHeight })
    .justifyContent(FlexAlign.Center)
    .alignItems(VerticalAlign.Center)
    .padding({ left: Tokens.spaceS, right: Tokens.spaceS })
    .borderRadius(Tokens.radiusCapsule)
    .backgroundColor(this.pressed ? Colors.pressOverlay : Colors.control)
    .hitTestBehavior(HitTestMode.None)
    .accessibilityLevel('no')
    .id('chat.composer.hold_hint')
  }
}

@ComponentV2
export struct ComposerTalkModeButton {
  @Param modeOn: boolean = false;
  @Param ink: ResourceColor = Colors.ink;
  @Param target: number = Tokens.controlBar;
  @Param symbolSize: number = 22;
  @Param active: boolean = true;
  @Event onToggle: () => void = () => {};

  build() {
    Button({ type: ButtonType.Circle }) {
      SymbolGlyph(this.modeOn ? $r('sys.symbol.keyboard') : $r('sys.symbol.waveform'))
        .fontSize(String(this.symbolSize) + 'vp')
        .fontWeight(FontWeight.Medium)
        .fontColor([this.ink])
    }
    .attributeModifier(ButtonStyles.quiet)
    .width(this.target)
    .height(this.target)
    .padding(0)
    .responseRegion(ButtonStyles.touchRegion(Math.max(Tokens.controlBar, this.target)))
    .accessibilityText(tr(this.modeOn ? 'talk_capsule_switch_keyboard' : 'talk_capsule_switch_hold'))
    .bindTips(tr(this.modeOn ? 'talk_capsule_switch_keyboard' : 'talk_capsule_switch_hold'))
    .enabled(this.active)
    .onClick(() => {
      Haptics.tap();
      this.onToggle();
    })
    .id('composer.talk.toggle')
  }
}

@ComponentV2
export struct ComposerTalkFloatingBubble {
  @Param visible: boolean = false;
  @Param phase: TalkCapsulePhase = 'idle';
  @Param zone: TalkReleaseZone = 'release-send';
  @Param heard: string = '';
  @Param transcribing: boolean = false;
  @Param pulseStep: number = 0;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private readonly waveHeights: number[] = [8, 16, 22, 14, 10];

  private bubbleTint(): ResourceColor {
    if (this.zone === 'slide-up-cancel') return Colors.dangerWash;
    if (this.zone === 'slide-up-right-edit') return Colors.aiWash;
    return Colors.toastSurface;
  }

  private pillInk(target: TalkReleaseZone): ResourceColor {
    if (this.zone !== target) return Colors.secondary;
    return target === 'slide-up-cancel' ? Colors.danger : Colors.ai;
  }

  private pillFill(target: TalkReleaseZone): ResourceColor {
    if (this.zone !== target) return Colors.control;
    return target === 'slide-up-cancel' ? Colors.dangerWash : Colors.aiWash;
  }

  private pillBorder(target: TalkReleaseZone): ResourceColor {
    if (this.zone !== target) return Colors.hairlineGlass;
    return target === 'slide-up-cancel' ? Colors.danger : Colors.ai;
  }

  private waveBarHeight(index: number): number {
    const base = this.waveHeights[index % this.waveHeights.length];
    const delta = ((this.pulseStep + index) % 3) * 4;
    return this.phase === 'holding' ? Math.min(26, base + delta) : 6;
  }

  build() {
    if (this.visible) {
      Column({ space: Tokens.spaceS }) {
        Row({ space: Tokens.spaceM }) {
          Row({ space: Tokens.spaceXs }) {
            ForEach([0, 1, 2, 3, 4], (idx: number) => {
              Rect()
                .width(3)
                .height(this.waveBarHeight(idx))
                .borderRadius(Tokens.radiusCapsule)
                .fill(this.zone === 'slide-up-cancel' ? Colors.danger : this.zone === 'slide-up-right-edit' ? Colors.ai : Colors.link)
                .animation(nativeEnvironment.reduceMotion ? undefined : { duration: 180, curve: Curve.EaseInOut })
            }, (idx: number) => String(idx))
          }
          .height(26)
          .alignItems(VerticalAlign.Center)
          .accessibilityLevel('no')

          Text(this.heard.trim() ? this.heard.trim() : tr(this.transcribing ? 'talk_capsule_transcribing' : 'talk_capsule_speak_now'))
            .fontSize(Tokens.typeSize(this.heard.trim() ? 'bodyUi' : 'secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale(this.heard.trim() ? 'bodyUi' : 'secondary'))
            .maxFontScale(Tokens.typeMaxScale(this.heard.trim() ? 'bodyUi' : 'secondary'))
            .fontColor(this.heard.trim() ? Colors.ink : Colors.secondary)
            .maxLines(this.heard.trim() ? TALK_PREVIEW_MAX_LINES : 1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
            .id('composer.talk.preview')
        }
        .width('100%')
        .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
        .backgroundColor(this.bubbleTint())
        .backgroundBlurStyle(BlurStyle.COMPONENT_THICK)
        .borderRadius(Tokens.radiusSheetCard)
        .border({
          width: PhoneStyle.surfaceEdgeWidth(0.75),
          color: PhoneStyle.floatingBorder(this.env.dark),
          radius: Tokens.radiusSheetCard
        })
        .shadow(PhoneStyle.heroElevation(this.env.dark))

        if (!this.transcribing) {
          Row({ space: Tokens.spaceM }) {
            Row({ space: Tokens.spaceXs }) {
              SymbolGlyph($r('sys.symbol.xmark'))
                .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor([this.pillInk('slide-up-cancel')])
              Text(tr(this.zone === 'slide-up-cancel' ? 'talk_capsule_release_cancel' : 'talk_capsule_slide_cancel'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontColor(this.pillInk('slide-up-cancel'))
                .maxLines(1)
            }
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
            .backgroundColor(this.pillFill('slide-up-cancel'))
            .borderRadius(Tokens.radiusCapsule)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.75), color: this.pillBorder('slide-up-cancel'), radius: Tokens.radiusCapsule })
            .scale({
              x: this.zone === 'slide-up-cancel' && !this.env.reduceMotion ? 1.06 : 1,
              y: this.zone === 'slide-up-cancel' && !this.env.reduceMotion ? 1.06 : 1
            })
            .animation(Motion.state(this.env.reduceMotion))
            .id('composer.talk.target.cancel')

            Blank().layoutWeight(1)

            Row({ space: Tokens.spaceXs }) {
              SymbolGlyph(Symbols.edit)
                .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor([this.pillInk('slide-up-right-edit')])
              Text(tr(this.zone === 'slide-up-right-edit' ? 'talk_capsule_release_edit' : 'talk_capsule_slide_edit'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontColor(this.pillInk('slide-up-right-edit'))
                .maxLines(1)
            }
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
            .backgroundColor(this.pillFill('slide-up-right-edit'))
            .borderRadius(Tokens.radiusCapsule)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.75), color: this.pillBorder('slide-up-right-edit'), radius: Tokens.radiusCapsule })
            .scale({
              x: this.zone === 'slide-up-right-edit' && !nativeEnvironment.reduceMotion ? 1.06 : 1,
              y: this.zone === 'slide-up-right-edit' && !nativeEnvironment.reduceMotion ? 1.06 : 1
            })
            .animation(Motion.state(nativeEnvironment.reduceMotion))
            .id('composer.talk.target.edit')
          }
          .width('100%')
          .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
        }
      }
      .width('100%')
      .hitTestBehavior(HitTestMode.None)
      .transition(Motion.fadeScale(nativeEnvironment.reduceMotion, 0.96))
      .id('composer.talk.floating')
    }
  }
}

@ComponentV2
export struct ComposerTalkCapsuleButton {
  @Require @Param owner: string;
  @Param draft: string = '';
  @Param queued: boolean = false;
  @Param active: boolean = true;
  @Param demo: boolean = false;
  @Param language: string = 'default';
  @Param minHeight: number = Tokens.controlBar;
  @Event chooseLanguage: () => string = () => '';
  @Event onStateChange: (
    visible: boolean,
    phase: TalkCapsulePhase,
    zone: TalkReleaseZone,
    heard: string,
    transcribing: boolean,
    pulseStep: number
  ) => void = () => {};
  @Event onSendText: (text: string, owner: string) => void = () => {};
  @Event onEditText: (text: string, owner: string) => void = () => {};
  @Event onAbandonText: (text: string, owner: string) => void = () => {};
  @Event onSwitchKeyboard: () => void = () => {};

  @Local private phase: TalkCapsulePhase = 'idle';
  @Local private zone: TalkReleaseZone = 'release-send';
  @Local private heard: string = '';
  @Local private transcribing: boolean = false;
  @Local private pulseStep: number = 0;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private readonly machine: TalkCapsuleStateMachine = new TalkCapsuleStateMachine();
  private dictation: NativeDictation | undefined;
  private pulseTimer: number = -1;
  private startX: number = 0;
  private startY: number = 0;
  private holdingTouch: boolean = false;
  private activeRunId: number = 0;
  private heldOwner: string = '';

  @Monitor('owner', 'active')
  ownerOrActiveChanged(): void {
    if (this.heldOwner && this.owner !== this.heldOwner) {
      this.cancelSilently();
      return;
    }
    if (!this.active) {
      this.abandonInternal();
    }
  }

  aboutToDisappear(): void {
    this.stopPulse();
    this.abandonInternal();
  }

  private startPulse(): void {
    this.stopPulse();
    this.pulseTimer = setInterval(() => {
      this.pulseStep = (this.pulseStep + 1) % 6;
      this.publishState();
    }, 220);
  }

  private stopPulse(): void {
    if (this.pulseTimer !== -1) {
      clearInterval(this.pulseTimer);
      this.pulseTimer = -1;
    }
  }

  private publishState(): void {
    const visible = this.machine.isActive() || this.transcribing;
    this.phase = this.machine.phase;
    this.zone = this.machine.zone;
    this.heard = this.machine.heard;
    this.onStateChange(visible, this.phase, this.zone, this.heard, this.transcribing, this.pulseStep);
  }

  private cancelSilently(): void {
    this.holdingTouch = false;
    this.transcribing = false;
    this.heldOwner = '';
    this.stopPulse();
    const run = this.dictation;
    this.dictation = undefined;
    this.machine.cancelActive();
    run?.cancel();
    this.publishState();
  }

  private abandonInternal(): void {
    if (!this.machine.isActive() && !this.holdingTouch && !this.transcribing) return;
    this.holdingTouch = false;
    this.transcribing = false;
    this.stopPulse();
    const run = this.dictation;
    this.dictation = undefined;
    const owner = this.heldOwner || this.owner;
    this.heldOwner = '';
    const preserved = this.machine.abandonHold(this.heard, Tokens.maxMessage);
    run?.cancel();
    this.publishState();
    if (preserved !== this.draft) {
      this.onAbandonText(preserved, owner);
    }
  }

  private beginHold(x: number, y: number): void {
    if (!this.active || this.holdingTouch || this.transcribing) return;
    if (this.demo) {
      Haptics.error();
      toastCenter.info(tr('talk_capsule_demo_unavailable'));
      return;
    }
    const selectedLanguage = this.chooseLanguage() || this.language;
    if (selectedLanguage === 'keyboard') {
      toastCenter.info(tr('phone_dictation_keyboard_language'));
      this.onSwitchKeyboard();
      return;
    }
    const language = selectedLanguage === 'default' ? i18n.System.getSystemLanguage() : selectedLanguage;
    const context = this.getUIContext().getHostContext();
    if (!context) {
      this.machine.beginHold(this.draft, false, 'phone_dictation_unavailable');
      toastCenter.info(tr('phone_dictation_unavailable'));
      this.machine.clearUnavailable();
      return;
    }
    if (!this.machine.beginHold(this.draft, true)) return;

    this.holdingTouch = true;
    this.startX = x;
    this.startY = y;
    this.transcribing = false;
    const runId = this.machine.runId;
    this.activeRunId = runId;
    const owner = this.owner;
    this.heldOwner = owner;
    Haptics.tap();
    this.startPulse();
    this.publishState();

    const valid = (): boolean => this.active && this.owner === owner && this.heldOwner === owner && this.activeRunId === runId;
    const listener: DictationListener = {
      listening: (): void => {},
      preview: (text: string): void => {
        if (!valid()) return;
        this.machine.updatePreview(text, runId);
        this.publishState();
      },
      completed: (text: string): void => {
        if (!valid()) return;
        this.stopPulse();
        this.dictation = undefined;
        this.heldOwner = '';
        if (this.transcribing) {
          this.transcribing = false;
          const outcome = this.machine.releaseHold(text, Tokens.maxMessage);
          this.publishState();
          this.applyReleaseOutcome(outcome, owner);
        } else {
          const preserved = this.machine.abandonHold(text, Tokens.maxMessage);
          this.holdingTouch = false;
          this.publishState();
          if (preserved !== this.draft) this.onAbandonText(preserved, owner);
        }
      },
      failed: (key: string): void => {
        if (!valid()) return;
        this.stopPulse();
        this.dictation = undefined;
        this.heldOwner = '';
        const wasTranscribing = this.transcribing;
        this.holdingTouch = false;
        this.transcribing = false;
        if (wasTranscribing && this.machine.heard.trim()) {
          const outcome = this.machine.releaseHold(this.machine.heard, Tokens.maxMessage);
          this.publishState();
          this.applyReleaseOutcome(outcome, owner);
          return;
        }
        this.machine.failHold(key);
        this.publishState();
        toastCenter.error(tr(key || 'phone_dictation_unavailable'));
        this.machine.clearUnavailable();
      },
      cancelled: (): void => {
        if (this.activeRunId === runId) {
          this.stopPulse();
          this.holdingTouch = false;
          this.transcribing = false;
          this.heldOwner = '';
          this.dictation = undefined;
          this.machine.cancelActive();
          this.publishState();
        }
      }
    };
    const run = new NativeDictation(listener, owner);
    this.dictation = run;
    run.start(context, language);
  }

  private moveHold(x: number, y: number): void {
    if (!this.holdingTouch || !this.machine.isActive()) return;
    const prevZone = this.machine.zone;
    const nextZone = this.machine.moveHold(x - this.startX, y - this.startY);
    if (nextZone !== prevZone) {
      Haptics.selection();
    }
    this.publishState();
  }

  private endHold(): void {
    if (!this.holdingTouch) return;
    this.holdingTouch = false;
    const zone = this.machine.zone;
    const owner = this.heldOwner || this.owner;
    Haptics.tap();
    if (zone === 'slide-up-cancel') {
      this.stopPulse();
      this.heldOwner = '';
      const run = this.dictation;
      this.dictation = undefined;
      this.machine.releaseHold('');
      run?.cancel();
      this.publishState();
      return;
    }
    if (!this.dictation) {
      this.stopPulse();
      this.heldOwner = '';
      const outcome = this.machine.releaseHold(this.machine.heard, Tokens.maxMessage);
      this.publishState();
      this.applyReleaseOutcome(outcome, owner);
      return;
    }
    this.transcribing = true;
    this.publishState();
    this.dictation.finish();
  }

  private applyReleaseOutcome(outcome: TalkReleaseOutcome, owner: string): void {
    if (outcome.empty) {
      toastCenter.info(tr('talk_capsule_hold_hint'));
      return;
    }
    if (outcome.action === 'cancel') return;
    if (outcome.action === 'edit') {
      this.onEditText(outcome.text, owner);
    } else {
      this.onSendText(outcome.text, owner);
    }
  }

  private capsuleTitle(): string {
    if (this.transcribing) return tr('talk_capsule_transcribing');
    if (this.machine.isActive()) {
      if (this.zone === 'slide-up-cancel') return tr('talk_capsule_release_cancel');
      if (this.zone === 'slide-up-right-edit') return tr('talk_capsule_release_edit');
      return tr(this.queued ? 'talk_capsule_release_queue' : 'talk_capsule_release_send');
    }
    return tr(this.queued ? 'talk_capsule_hold_queue' : 'talk_capsule_hold');
  }

  private capsuleFill(): ResourceColor {
    if (this.zone === 'slide-up-cancel' && this.machine.isActive()) return Colors.dangerWash;
    if (this.zone === 'slide-up-right-edit' && this.machine.isActive()) return Colors.aiWash;
    if (this.machine.isActive()) return this.queued ? Colors.control : Colors.selection;
    return Colors.control;
  }

  private capsuleInk(): ResourceColor {
    if (this.zone === 'slide-up-cancel' && this.machine.isActive()) return Colors.danger;
    if (this.zone === 'slide-up-right-edit' && this.machine.isActive()) return Colors.ai;
    return Colors.ink;
  }

  build() {
    Row({ space: Tokens.spaceXs }) {
      SymbolGlyph(this.zone === 'slide-up-cancel' && this.machine.isActive()
        ? $r('sys.symbol.xmark')
        : this.zone === 'slide-up-right-edit' && this.machine.isActive()
          ? Symbols.edit
          : $r('sys.symbol.mic'))
        .fontSize(this.env.isCompactSlab ? '16vp' : '17vp')
        .fontColor([this.capsuleInk()])
      Text(this.capsuleTitle())
        .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontWeight(600)
        .fontColor(this.capsuleInk())
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
        .flexShrink(1)
        .textAlign(TextAlign.Center)
    }
    .width('100%')
    .constraintSize({ minWidth: 160, minHeight: Tokens.controlCompact })
    .margin({ top: 3, bottom: 3 })
    .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
    .justifyContent(FlexAlign.Center)
    .alignItems(VerticalAlign.Center)
    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
    .clip(true)
    .backgroundColor(this.capsuleFill())
    .borderRadius(Tokens.radiusCapsule)
    .border({
      width: this.machine.isActive() ? PhoneStyle.surfaceEdgeWidth(1) : 0,
      color: this.machine.isActive()
        ? (this.queued && this.zone === 'release-send' ? Colors.secondary : this.capsuleInk())
        : Color.Transparent,
      radius: Tokens.radiusCapsule
    })
    .accessibilityText(this.capsuleTitle())
    .accessibilityDescription(tr('talk_capsule_hold_hint'))
    .onTouch((event: TouchEvent) => {
      if (!this.active) return;
      const t = event.touches[0];
      if (!t) return;
      if (event.type === TouchType.Down) {
        this.beginHold(t.windowX, t.windowY);
      } else if (event.type === TouchType.Move) {
        this.moveHold(t.windowX, t.windowY);
      } else if (event.type === TouchType.Up) {
        this.endHold();
      } else if (event.type === TouchType.Cancel) {
        this.abandonInternal();
      }
    })
    .id('composer.talk.capsule')
  }
}

export interface ComposerFieldHoldCallbacks {
  owner: () => string;
  draft: () => string;
  active: () => boolean;
  demo: () => boolean;
  language: () => string;
  chooseLanguage: () => string;
  hostContext: () => Object | undefined;
  onStateChange: (
    visible: boolean,
    phase: TalkCapsulePhase,
    zone: TalkReleaseZone,
    heard: string,
    transcribing: boolean,
    pulseStep: number
  ) => void;
  onSendText: (text: string, owner: string) => void;
  onEditText: (text: string, owner: string) => void;
  onAbandonText: (text: string, owner: string) => void;
  onSwitchKeyboard: () => void;
}

/**
 * Direct long-press hold-to-talk controller for the collapsed composer bar (`ComposerFieldHoldCatcher` parity).
 * Pressing and holding on the collapsed text bar transitions smoothly into the floating talk capsule overlay
 * without toggling persistent capsule mode first.
 */
export class ComposerFieldHoldCatcher {
  private readonly machine: TalkCapsuleStateMachine = new TalkCapsuleStateMachine();
  private dictation: NativeDictation | undefined = undefined;
  private pulseTimer: number = -1;
  private pulseStep: number = 0;
  private startX: number = 0;
  private startY: number = 0;
  private holding: boolean = false;
  private transcribing: boolean = false;
  private activeRunId: number = 0;
  private heldOwner: string = '';

  isActive(): boolean {
    return this.holding || this.transcribing || this.machine.isActive();
  }

  private stopPulse(): void {
    if (this.pulseTimer !== -1) {
      clearInterval(this.pulseTimer);
      this.pulseTimer = -1;
    }
  }

  private publish(cb: ComposerFieldHoldCallbacks): void {
    const visible = this.machine.isActive() || this.transcribing;
    cb.onStateChange(visible, this.machine.phase, this.machine.zone, this.machine.heard, this.transcribing, this.pulseStep);
  }

  begin(x: number, y: number, cb: ComposerFieldHoldCallbacks): boolean {
    if (!cb.active() || this.holding || this.transcribing) return false;
    if (cb.demo()) {
      Haptics.error();
      toastCenter.info(tr('talk_capsule_demo_unavailable'));
      return false;
    }
    const selectedLanguage = cb.chooseLanguage() || cb.language();
    if (selectedLanguage === 'keyboard') {
      toastCenter.info(tr('phone_dictation_keyboard_language'));
      cb.onSwitchKeyboard();
      return false;
    }
    const language = selectedLanguage === 'default' ? i18n.System.getSystemLanguage() : selectedLanguage;
    const context = cb.hostContext();
    if (!context) {
      toastCenter.info(tr('phone_dictation_unavailable'));
      return false;
    }
    if (!this.machine.beginHold(cb.draft(), true)) return false;

    this.holding = true;
    this.startX = x;
    this.startY = y;
    this.transcribing = false;
    const runId = this.machine.runId;
    this.activeRunId = runId;
    const owner = cb.owner();
    this.heldOwner = owner;
    Haptics.tap();
    this.stopPulse();
    this.pulseTimer = setInterval(() => {
      this.pulseStep = (this.pulseStep + 1) % 6;
      this.publish(cb);
    }, 220);
    this.publish(cb);

    const valid = (): boolean => cb.active() && cb.owner() === owner && this.heldOwner === owner && this.activeRunId === runId;
    const listener: DictationListener = {
      listening: (): void => {},
      preview: (text: string): void => {
        if (!valid()) return;
        this.machine.updatePreview(text, runId);
        this.publish(cb);
      },
      completed: (text: string): void => {
        if (!valid()) return;
        this.stopPulse();
        this.dictation = undefined;
        this.heldOwner = '';
        if (this.transcribing) {
          this.transcribing = false;
          const outcome = this.machine.releaseHold(text, Tokens.maxMessage);
          this.publish(cb);
          this.applyOutcome(outcome, owner, cb);
        } else {
          const preserved = this.machine.abandonHold(text, Tokens.maxMessage);
          this.holding = false;
          this.publish(cb);
          if (preserved !== cb.draft()) cb.onAbandonText(preserved, owner);
        }
      },
      failed: (key: string): void => {
        if (!valid()) return;
        this.stopPulse();
        this.dictation = undefined;
        this.heldOwner = '';
        const wasTranscribing = this.transcribing;
        this.holding = false;
        this.transcribing = false;
        if (wasTranscribing && this.machine.heard.trim()) {
          const outcome = this.machine.releaseHold(this.machine.heard, Tokens.maxMessage);
          this.publish(cb);
          this.applyOutcome(outcome, owner, cb);
          return;
        }
        this.machine.failHold(key);
        this.publish(cb);
        toastCenter.error(tr(key || 'phone_dictation_unavailable'));
        this.machine.clearUnavailable();
      },
      cancelled: (): void => {
        if (this.activeRunId === runId) {
          this.stopPulse();
          this.holding = false;
          this.transcribing = false;
          this.heldOwner = '';
          this.dictation = undefined;
          this.machine.cancelActive();
          this.publish(cb);
        }
      }
    };
    const run = new NativeDictation(listener, owner);
    this.dictation = run;
    run.start(context, language);
    return true;
  }

  move(x: number, y: number, cb: ComposerFieldHoldCallbacks): void {
    if (!this.holding || !this.machine.isActive()) return;
    const prevZone = this.machine.zone;
    const nextZone = this.machine.moveHold(x - this.startX, y - this.startY);
    if (nextZone !== prevZone) Haptics.selection();
    this.publish(cb);
  }

  end(cb: ComposerFieldHoldCallbacks): void {
    if (!this.holding) return;
    this.holding = false;
    const zone = this.machine.zone;
    const owner = this.heldOwner || cb.owner();
    Haptics.tap();
    if (zone === 'slide-up-cancel') {
      this.stopPulse();
      this.heldOwner = '';
      const run = this.dictation;
      this.dictation = undefined;
      this.machine.releaseHold('');
      run?.cancel();
      this.publish(cb);
      return;
    }
    if (!this.dictation) {
      this.stopPulse();
      this.heldOwner = '';
      const outcome = this.machine.releaseHold(this.machine.heard, Tokens.maxMessage);
      this.publish(cb);
      this.applyOutcome(outcome, owner, cb);
      return;
    }
    this.transcribing = true;
    this.publish(cb);
    this.dictation.finish();
  }

  cancel(cb?: ComposerFieldHoldCallbacks): void {
    if (!this.isActive()) return;
    this.holding = false;
    this.transcribing = false;
    this.stopPulse();
    const run = this.dictation;
    this.dictation = undefined;
    const owner = this.heldOwner || (cb ? cb.owner() : '');
    this.heldOwner = '';
    const preserved = this.machine.abandonHold(this.machine.heard, Tokens.maxMessage);
    run?.cancel();
    if (cb) {
      this.publish(cb);
      if (preserved !== cb.draft()) cb.onAbandonText(preserved, owner);
    }
  }

  private applyOutcome(outcome: TalkReleaseOutcome, owner: string, cb: ComposerFieldHoldCallbacks): void {
    if (outcome.empty) {
      toastCenter.info(tr('talk_capsule_hold_hint'));
      return;
    }
    if (outcome.action === 'cancel') return;
    if (outcome.action === 'edit') cb.onEditText(outcome.text, owner);
    else cb.onSendText(outcome.text, owner);
  }
}

/**
 * Coordinates the collapsed unfocused composer whole-field tap vs 220ms hold-to-transcribe gesture (`#25814`),
 * driving visual pressed feedback, slop detection, and delegation into `ComposerFieldHoldCatcher`.
 */
export class CollapsedFieldHoldController {
  readonly press: ComposerFieldPress = new ComposerFieldPress();
  private timer: number = -1;
  private touchX: number = 0;
  private touchY: number = 0;

  clearTimer(): void {
    if (this.timer !== -1) {
      clearTimeout(this.timer);
      this.timer = -1;
    }
  }

  cancel(setPressed: (pressed: boolean) => void, catcher: ComposerFieldHoldCatcher, callbacks: ComposerFieldHoldCallbacks, notifyCoordinator: boolean = true): void {
    this.clearTimer();
    setPressed(false);
    const outcome = this.press.cancel();
    if (notifyCoordinator && outcome.kind === 'abandon') {
      catcher.cancel(callbacks);
    }
  }

  handleTouch(
    event: TouchEvent,
    enabled: () => boolean,
    setPressed: (pressed: boolean) => void,
    onStopEditing: () => void,
    onTapFocus: () => void,
    catcher: ComposerFieldHoldCatcher,
    makeCallbacks: () => ComposerFieldHoldCallbacks
  ): void {
    const touch = event.touches?.[0] ?? event.changedTouches?.[0];
    const x = touch ? touch.windowX : this.touchX;
    const y = touch ? touch.windowY : this.touchY;
    if (event.type === TouchType.Down) {
      if (!enabled()) return;
      this.clearTimer();
      this.touchX = x;
      this.touchY = y;
      this.press.begin(x, y);
      setPressed(this.press.pressedLook);
      this.timer = setTimeout(() => {
        this.timer = -1;
        if (!enabled()) {
          setPressed(false);
          this.press.reset();
          return;
        }
        if (this.press.hold(this.touchX, this.touchY)) {
          setPressed(false);
          onStopEditing();
          Haptics.tap();
          catcher.begin(this.touchX, this.touchY, makeCallbacks());
        } else {
          setPressed(this.press.pressedLook);
        }
      }, TALK_FIELD_HOLD_DELAY_MS);
      return;
    }
    if (event.type === TouchType.Move) {
      this.touchX = x;
      this.touchY = y;
      if (this.press.stage === 'holding') {
        catcher.move(x, y, makeCallbacks());
      } else {
        const drifted = this.press.move(x, y);
        if (drifted) this.clearTimer();
        setPressed(this.press.pressedLook);
      }
      return;
    }
    if (event.type === TouchType.Up) {
      this.clearTimer();
      setPressed(false);
      const outcome = this.press.up(x, y);
      if (outcome.kind === 'tap' && enabled()) {
        onTapFocus();
      } else if (outcome.kind === 'release') {
        catcher.end(makeCallbacks());
      }
      return;
    }
    if (event.type === TouchType.Cancel) {
      this.cancel(setPressed, catcher, makeCallbacks(), true);
    }
  }
}
