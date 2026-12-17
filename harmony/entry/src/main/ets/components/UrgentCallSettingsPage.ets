import {
  addUrgentRule,
  clockToMinutes,
  collapsedRuleLength,
  minutesToClock,
  missingBuiltinRuleIds,
  normalizeRuleText,
  oncallInactiveReasonKey,
  oncallTriggerOf,
  parseUrgentCallSettingsAnswer,
  removeUrgentRule,
  restoreBuiltinRules,
  serializeUrgentCallSettings,
  updateUrgentRule,
  URGENT_CAP_MAX,
  URGENT_CAP_MIN,
  URGENT_RETRY_MAX,
  URGENT_RETRY_MIN,
  URGENT_RULES_MAX,
  URGENT_RULE_TEXT_MAX,
  validateUrgentCallSettings
} from '../core/UrgentCallSettings';
import type {
  OncallSourceCandidate,
  UrgentCallAutoTighten,
  UrgentCallRule,
  UrgentCallSettings,
  UrgentCallSettingsAnswer,
  UrgentQuietHours
} from '../core/UrgentCallSettings';
import { Colors } from '../design/Colors';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { PersonaSectionLabel, PersonaSheetHeader, PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneSectionTitle, PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { toastCenter } from '../models/ToastCenter';
import { urgentCallCenter } from '../models/UrgentCallCenter';
import { Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { HttpFailure } from '../platform/HubTransport';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

const URGENT_CALL_PATH: string = '/api/v1/assistant/urgent-call';
const URGENT_CALL_TEST_PATH: string = '/api/v1/assistant/urgent-call/test';
const RETRY_PRESETS: number[] = [1, 3, 5, 10, 15, 30];

@ComponentV2
export struct UrgentCallSettingsPage {
  @Require @Param model: ClientModel;
  @Param active: boolean = true;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private loading: boolean = false;
  @Local private saving: boolean = false;
  @Local private testing: boolean = false;
  @Local private unsupported: boolean = false;
  @Local private error: string = '';
  @Local private settings: UrgentCallSettings | undefined = undefined;
  @Local private today: number | undefined = undefined;
  @Local private canWrite: boolean = true;
  @Local private oncallCandidates: OncallSourceCandidate[] = [];
  @Local private ruleEditorOpen: boolean = false;
  @Local private editingRuleId: string = '';
  @Local private ruleDraft: string = '';

  private mounted: boolean = false;
  private loadSequence: number = 0;
  private writeSequence: number = 0;

  aboutToAppear(): void {
    this.mounted = true;
    this.loadSettings();
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.loadSequence++;
    this.writeSequence++;
  }

  @Monitor('active')
  onActiveChanged(): void {
    if (this.active && this.mounted) this.loadSettings();
  }

  @Monitor('model.profile', 'model.connected')
  onOwnerChanged(): void {
    if (this.active && this.mounted) this.loadSettings();
  }

  private async loadSettings(): Promise<void> {
    if (!this.mounted || !this.active) return;
    const owner = this.model;
    if (!owner.connected && !owner.demo) return;
    const seq = ++this.loadSequence;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    this.loading = true;
    this.error = '';
    this.unsupported = false;
    try {
      const raw = await owner.repo().call(URGENT_CALL_PATH, 'GET', {}, '',
        (): boolean => this.mounted && this.active && this.model === owner && owner.owns(generation, scope));
      if (!this.mounted || !this.active || this.model !== owner || !owner.owns(generation, scope) || seq !== this.loadSequence) return;
      const parsed = parseUrgentCallSettingsAnswer(raw);
      if (!parsed) {
        this.error = 'failed';
        return;
      }
      this.applyAnswer(parsed);
    } catch (failure) {
      if (!this.mounted || !this.active || this.model !== owner || !owner.owns(generation, scope) || seq !== this.loadSequence) return;
      if (failure instanceof HttpFailure && failure.status === 404) {
        this.unsupported = true;
        this.settings = undefined;
        this.error = '';
      } else {
        this.error = this.errorKeyOf(failure as Error);
      }
    } finally {
      if (this.mounted && seq === this.loadSequence) this.loading = false;
    }
  }

  private applyAnswer(answer: UrgentCallSettingsAnswer): void {
    this.settings = answer.settings;
    this.today = answer.today;
    this.canWrite = answer.can_write;
    this.oncallCandidates = answer.oncall_candidates ? answer.oncall_candidates.slice() : [];
  }

  private errorKeyOf(failure: Error): string {
    if (failure instanceof HttpFailure) {
      if (failure.resultPending) return 'pending';
      if (failure.resultUnknown) return 'result_unknown';
      if (failure.userMessage) return failure.userMessage;
      if (failure.status === 401 || failure.status === 403) return 'permission_denied';
    }
    return failure.message === 'offline' ? 'offline' : 'failed';
  }

  private withUpdatedFlag(
    current: UrgentCallSettings,
    field: 'enabled' | 'ring_computers' | 'daily_cap' | 'retry_minutes' | 'quiet',
    value: Object | null
  ): UrgentCallSettings {
    const baseRing = current.ring_computers;
    const nextEnabled = field === 'enabled' ? value === true : current.enabled;
    const nextCap = field === 'daily_cap' ? Number(value) : current.daily_cap;
    const nextRetry = field === 'retry_minutes' ? Number(value) : current.retry_minutes;
    const nextQuiet: UrgentQuietHours | null = field === 'quiet'
      ? (value ? (value as UrgentQuietHours) : null)
      : current.quiet;
    const nextRing = field === 'ring_computers' ? (value === true) : baseRing;
    if (typeof nextRing === 'boolean') {
      return {
        enabled: nextEnabled,
        rules: current.rules,
        daily_cap: nextCap,
        quiet: nextQuiet,
        retry_minutes: nextRetry,
        ring_computers: nextRing,
        triggers: current.triggers,
        oncall_p0_break_quiet: current.oncall_p0_break_quiet,
        auto_tightenings: current.auto_tightenings
      };
    }
    return {
      enabled: nextEnabled,
      rules: current.rules,
      daily_cap: nextCap,
      quiet: nextQuiet,
      retry_minutes: nextRetry,
      triggers: current.triggers,
      oncall_p0_break_quiet: current.oncall_p0_break_quiet,
      auto_tightenings: current.auto_tightenings
    };
  }

  private async saveSettings(next: UrgentCallSettings): Promise<void> {
    const current = this.settings;
    const owner = this.model;
    if (!current || !this.canWrite || (!owner.connected && !owner.demo)) return;
    const check = validateUrgentCallSettings(next);
    if (!check.valid) {
      toastCenter.error(tr(check.errorKey));
      return;
    }
    const payload = serializeUrgentCallSettings(next);
    if (JSON.stringify(payload) === JSON.stringify(serializeUrgentCallSettings(current))) return;

    const seq = ++this.writeSequence;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    this.settings = next;
    this.saving = true;
    this.error = '';

    try {
      const raw = await owner.repo().call(
        URGENT_CALL_PATH,
        'PUT',
        payload,
        'urgent-call-' + String(Date.now()),
        (): boolean => this.mounted && this.active && this.model === owner && owner.owns(generation, scope)
      );
      if (!this.mounted || !this.active || this.model !== owner || !owner.owns(generation, scope) || seq !== this.writeSequence) return;
      const parsed = parseUrgentCallSettingsAnswer(raw);
      if (parsed) {
        this.applyAnswer(parsed);
      }
    } catch (failure) {
      if (!this.mounted || !this.active || this.model !== owner || !owner.owns(generation, scope) || seq !== this.writeSequence) return;
      this.settings = current;
      const msgKey = this.errorKeyOf(failure as Error);
      this.error = msgKey;
      toastCenter.error(trError(msgKey));
    } finally {
      if (this.mounted && seq === this.writeSequence) this.saving = false;
    }
  }

  private async sendTestCall(): Promise<void> {
    const owner = this.model;
    if (this.testing || !this.canWrite || (!owner.connected && !owner.demo)) return;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    this.testing = true;
    try {
      const raw = await owner.repo().call(
        URGENT_CALL_TEST_PATH,
        'POST',
        {},
        'urgent-call-test-' + String(Date.now()),
        (): boolean => this.mounted && this.active && this.model === owner && owner.owns(generation, scope)
      );
      if (!this.mounted || !this.active || this.model !== owner || !owner.owns(generation, scope)) return;
      const devices = Wire.number(raw, 'devices', 0);
      const callObj = Wire.object(raw, 'call');
      const callId = Wire.text(callObj, 'id').trim();
      if (devices > 0) {
        toastCenter.success(tr('urgent_call_test_sent').replace('{count}', String(devices)));
        if (owner.demo && callId) {
          urgentCallCenter.ringIncoming(owner, callId).catch(() => {});
        }
      } else {
        toastCenter.info(tr('urgent_call_test_no_devices'));
      }
    } catch (failure) {
      if (!this.mounted || !this.active || this.model !== owner || !owner.owns(generation, scope)) return;
      toastCenter.error(trError(this.errorKeyOf(failure as Error)));
    } finally {
      if (this.mounted) this.testing = false;
    }
  }

  private ruleLabel(rule: UrgentCallRule): string {
    if (rule.text && rule.text.trim()) return rule.text.trim();
    if (rule.id === 'money_loss') return tr('urgent_call_rule_money_loss');
    if (rule.id === 'harm') return tr('urgent_call_rule_harm');
    if (rule.id === 'agent_disaster') return tr('urgent_call_rule_agent_disaster');
    return rule.id;
  }

  private openAddRule(): void {
    if (!this.canWrite || !this.settings || this.settings.rules.length >= URGENT_RULES_MAX) return;
    this.editingRuleId = '';
    this.ruleDraft = '';
    this.ruleEditorOpen = true;
  }

  private openEditRule(rule: UrgentCallRule): void {
    if (!this.canWrite) return;
    this.editingRuleId = rule.id;
    this.ruleDraft = this.ruleLabel(rule);
    this.ruleEditorOpen = true;
  }

  private commitRuleDraft(): void {
    const current = this.settings;
    if (!current || !this.canWrite) return;
    const normalized = normalizeRuleText(this.ruleDraft);
    if (!normalized) {
      toastCenter.error(tr('urgent_call_error_rule'));
      return;
    }
    this.ruleEditorOpen = false;
    const next = this.editingRuleId
      ? updateUrgentRule(current, this.editingRuleId, normalized)
      : addUrgentRule(current, normalized);
    this.saveSettings(next);
  }

  private retryOptions(currentRetry: number): number[] {
    const out = RETRY_PRESETS.slice();
    if (currentRetry >= URGENT_RETRY_MIN && currentRetry <= URGENT_RETRY_MAX && !out.includes(currentRetry)) {
      out.push(currentRetry);
      out.sort((a: number, b: number): number => a - b);
    }
    return out;
  }

  private retrySelectOptions(currentRetry: number): SelectOption[] {
    return this.retryOptions(currentRetry).map((mins: number): SelectOption => ({
      value: tr('urgent_call_minutes_unit').replace('{n}', String(mins))
    }));
  }

  private pickQuietClock(which: 'start' | 'end'): void {
    const current = this.settings;
    if (!current || !current.quiet || !this.canWrite) return;
    const sourceClock = which === 'start' ? current.quiet.start : current.quiet.end;
    const mins = clockToMinutes(sourceClock);
    const seed = new Date();
    seed.setHours(Math.floor(mins / 60), mins % 60, 0, 0);
    this.getUIContext().showTimePickerDialog({
      selected: seed,
      useMilitaryTime: true,
      onAccept: (result: TimePickerResult): void => {
        const latest = this.settings;
        if (!latest || !latest.quiet || !this.canWrite) return;
        const h = result.hour ?? Math.floor(mins / 60);
        const m = result.minute ?? (mins % 60);
        const picked = minutesToClock(h * 60 + m);
        const nextQuiet: UrgentQuietHours = which === 'start'
          ? { start: picked, end: latest.quiet.end } as UrgentQuietHours
          : { start: latest.quiet.start, end: picked } as UrgentQuietHours;
        if (nextQuiet.start === nextQuiet.end) {
          toastCenter.error(tr('urgent_call_error_quiet'));
          return;
        }
        this.saveSettings(this.withUpdatedFlag(latest, 'quiet', nextQuiet));
      }
    });
  }

  @Builder
  private ruleEditorSheet() {
    Column({ space: Tokens.section }) {
      PersonaSheetHeader({
        title: tr(this.editingRuleId ? 'urgent_call_edit_rule' : 'urgent_call_add_rule'),
        closeIdentity: 'urgent_call.rule_editor.close',
        trailingLabel: tr('save'),
        trailingIdentity: 'urgent_call.rule_editor.save',
        showDivider: true,
        onClose: () => { this.ruleEditorOpen = false; },
        onTrailing: () => { this.commitRuleDraft(); }
      })
      Column({ space: Tokens.gap }) {
        TextArea({ text: this.ruleDraft, placeholder: tr('urgent_call_rule_placeholder') })
          .height(Tokens.inputExpanded)
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink)
          .placeholderColor(Colors.secondary)
          .backgroundColor(Colors.surface)
          .borderRadius(Tokens.radiusControl)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusControl })
          .padding(Tokens.spaceM)
          .onChange((value: string) => { this.ruleDraft = value; })
          .id('urgent_call.rule_editor.input')
        Row() {
          Text(tr('urgent_call_rule_hint'))
            .layoutWeight(1)
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
          Text(String(collapsedRuleLength(this.ruleDraft)) + ' / ' + String(URGENT_RULE_TEXT_MAX))
            .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(collapsedRuleLength(this.ruleDraft) > URGENT_RULE_TEXT_MAX ? Colors.danger : Colors.secondary)
        }.width('100%').alignItems(VerticalAlign.Top)
      }.padding({ left: Tokens.page, right: Tokens.page, bottom: Tokens.page })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.grouped)
  }

  build() {
    List({ space: Tokens.section }) {
      if (this.loading && !this.settings) {
        ListItem() {
          Row() { LoadingProgress().width(Tokens.touch).height(Tokens.touch) }
            .width('100%')
            .justifyContent(FlexAlign.Center)
            .padding(Tokens.page)
        }
      }

      if (this.unsupported) {
        ListItem() {
          Column({ space: Tokens.gap }) {
            PersonaSectionLabel({ text: tr('urgent_calls_title') })
            Text(tr('urgent_call_unsupported'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
              .fontColor(Colors.secondary)
              .width('100%')
          }
          .width('100%')
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
          .id('urgent_call.unsupported')
        }
      } else if (this.error && !this.settings) {
        ListItem() {
          Column({ space: Tokens.gap }) {
            Text(trError(this.error))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.danger)
              .width('100%')
            Button(tr('retry'), { buttonStyle: ButtonStyleMode.TEXTUAL })
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .onClick(() => { Haptics.tap(); this.loadSettings(); })
              .id('urgent_call.retry_load')
          }
          .width('100%')
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
        }
      } else if (this.settings) {
        if (!this.canWrite) {
          ListItem() {
            Text(tr('urgent_call_readonly'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.working)
              .width('100%')
              .padding(Tokens.spaceM)
              .backgroundColor(Colors.workingWash)
              .borderRadius(Tokens.radiusControl)
              .id('urgent_call.readonly')
          }
        }

        // Master switch + optional Ring Computers Too
        ListItem() {
          Column() {
            Row({ space: Tokens.inset }) {
              SymbolGlyph($r('sys.symbol.waveform_circle'))
                .fontSize('20vp')
                .fontColor([Colors.danger])
                .accessibilityLevel('no')
              Column({ space: 2 }) {
                Text(tr('urgent_call_enabled'))
                  .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontColor(Colors.ink)
                  .width('100%')
                Text(tr('urgent_call_enabled_hint'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                  .fontColor(Colors.secondary)
                  .width('100%')
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              Toggle({ type: ToggleType.Switch, isOn: this.settings.enabled })
                .selectedColor(Colors.positive)
                .enabled(this.canWrite)
                .accessibilityText(tr('urgent_call_enabled'))
                .onChange((on: boolean) => {
                  const current = this.settings;
                  if (current && on !== current.enabled) {
                    Haptics.selection();
                    this.saveSettings(this.withUpdatedFlag(current, 'enabled', on));
                  }
                })
                .id('urgent_call.enabled')
            }
            .width('100%')
            .constraintSize({ minHeight: 58 })
            .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })

            if (typeof this.settings.ring_computers === 'boolean') {
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
              Row({ space: Tokens.inset }) {
                SymbolGlyph($r('sys.symbol.desktop'))
                  .fontSize('20vp')
                  .fontColor([Colors.teal])
                  .accessibilityLevel('no')
                Column({ space: 2 }) {
                  Text(tr('urgent_call_ring_computers'))
                    .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .fontColor(Colors.ink)
                    .width('100%')
                  Text(tr('urgent_call_ring_computers_hint'))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                    .fontColor(Colors.secondary)
                    .width('100%')
                }.layoutWeight(1).alignItems(HorizontalAlign.Start)
                Toggle({ type: ToggleType.Switch, isOn: this.settings.ring_computers === true })
                  .selectedColor(Colors.positive)
                  .enabled(this.canWrite)
                  .accessibilityText(tr('urgent_call_ring_computers'))
                  .onChange((on: boolean) => {
                    const current = this.settings;
                    if (current && on !== current.ring_computers) {
                      Haptics.selection();
                      this.saveSettings(this.withUpdatedFlag(current, 'ring_computers', on));
                    }
                  })
                  .id('urgent_call.ring_computers')
              }
              .width('100%')
              .constraintSize({ minHeight: 58 })
              .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
            }
          }
          .width('100%')
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
        }

        if (this.settings.enabled) {
          // Rules section
          ListItem() {
            Column({ space: Tokens.gap }) {
              PhoneSectionTitle({ text: tr('urgent_call_rules_header') })
              Column() {
                ForEach(this.settings.rules, (rule: UrgentCallRule, index: number) => {
                  Column() {
                    Row({ space: Tokens.spaceS }) {
                      Button({ type: ButtonType.Normal }) {
                        Column({ space: 2 }) {
                          Text(this.ruleLabel(rule))
                            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                            .minFontScale(Tokens.typeMinScale('bodyUi'))
                            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                            .lineHeight(Tokens.typeLineHeightVp('bodyUi', this.env.fontScale, this.env.isCompactSlab))
                            .fontColor(rule.disabled === true ? Colors.secondary : Colors.ink)
                            .width('100%')
                            .textAlign(TextAlign.Start)
                          if (rule.disabled === true) {
                            Text(tr('urgent_call_rule_paused_badge'))
                              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                              .minFontScale(Tokens.typeMinScale('caption'))
                              .maxFontScale(Tokens.typeMaxScale('caption'))
                              .fontColor(Colors.working)
                              .width('100%')
                              .textAlign(TextAlign.Start)
                          }
                        }
                        .width('100%')
                      }
                      .buttonStyle(ButtonStyleMode.TEXTUAL)
                      .backgroundColor(Color.Transparent)
                      .layoutWeight(1)
                      .enabled(this.canWrite)
                      .onClick(() => { Haptics.tap(); this.openEditRule(rule); })

                      if (this.canWrite) {
                        Button({ type: ButtonType.Circle }) {
                          SymbolGlyph($r('sys.symbol.trash')).fontSize('15vp').fontColor([Colors.danger])
                        }
                        .attributeModifier(ButtonStyles.icon)
                        .accessibilityText(tr('delete'))
                        .onClick(() => {
                          Haptics.tap();
                          if (this.settings) this.saveSettings(removeUrgentRule(this.settings, rule.id));
                        })
                        .id('urgent_call.rule.delete.' + rule.id)
                      }
                    }
                    .width('100%')
                    .padding({ left: Tokens.page, right: Tokens.spaceS, top: Tokens.spaceS, bottom: Tokens.spaceS })
                    .constraintSize({ minHeight: Tokens.touch })
                    .id('urgent_call.rule.' + rule.id)

                    if (index < (this.settings?.rules.length ?? 0) - 1 || this.canWrite) {
                      Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
                    }
                  }
                }, (rule: UrgentCallRule) => rule.id + ':' + (rule.text || '') + ':' + (rule.disabled ? '1' : '0'))

                if (this.canWrite) {
                  Button({ type: ButtonType.Normal }) {
                    Row({ space: Tokens.spaceS }) {
                      SymbolGlyph($r('sys.symbol.plus')).fontSize('16vp').fontColor([Colors.link]).accessibilityLevel('no')
                      Text(tr('urgent_call_add_rule'))
                        .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('bodyUi'))
                        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                        .fontColor(Colors.link)
                        .layoutWeight(1)
                    }.width('100%').constraintSize({ minHeight: Tokens.touch })
                  }
                  .buttonStyle(ButtonStyleMode.TEXTUAL)
                  .backgroundColor(Color.Transparent)
                  .width('100%')
                  .padding({ left: Tokens.page, right: Tokens.page })
                  .enabled(this.settings.rules.length < URGENT_RULES_MAX)
                  .onClick(() => { Haptics.tap(); this.openAddRule(); })
                  .id('urgent_call.add_rule')

                  if (missingBuiltinRuleIds(this.settings.rules).length > 0) {
                    Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
                    Button({ type: ButtonType.Normal }) {
                      Row({ space: Tokens.spaceS }) {
                        SymbolGlyph($r('sys.symbol.arrow_counterclockwise')).fontSize('16vp').fontColor([Colors.link]).accessibilityLevel('no')
                        Text(tr('urgent_call_restore_defaults'))
                          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                          .minFontScale(Tokens.typeMinScale('bodyUi'))
                          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                          .fontColor(Colors.link)
                          .layoutWeight(1)
                      }.width('100%').constraintSize({ minHeight: Tokens.touch })
                    }
                    .buttonStyle(ButtonStyleMode.TEXTUAL)
                    .backgroundColor(Color.Transparent)
                    .width('100%')
                    .padding({ left: Tokens.page, right: Tokens.page })
                    .onClick(() => {
                      Haptics.tap();
                      if (this.settings) this.saveSettings(restoreBuiltinRules(this.settings));
                    })
                    .id('urgent_call.restore_defaults')
                  }
                }
              }
              .width('100%')
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
              .shadow(PhoneStyle.cardElevation(this.env.dark))

              Text(tr('urgent_call_rules_footer'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.secondary)
                .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
                .width('100%')
            }.width('100%').alignItems(HorizontalAlign.Start)
          }

          // Daily limit, Today badge & Retry selector
          ListItem() {
            Column({ space: Tokens.gap }) {
              PhoneSectionTitle({ text: tr('urgent_call_limits_header') })
              Column() {
                Row({ space: Tokens.inset }) {
                  Text(tr('urgent_call_cap_label'))
                    .layoutWeight(1)
                    .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .fontColor(Colors.ink)
                  Row({ space: Tokens.spaceS }) {
                    Button({ type: ButtonType.Circle }) {
                      SymbolGlyph($r('sys.symbol.minus')).fontSize('14vp').fontColor([Colors.ink])
                    }
                    .attributeModifier(ButtonStyles.icon)
                    .accessibilityText(tr('a11y_decrease_daily_cap'))
                    .enabled(this.canWrite && this.settings.daily_cap > URGENT_CAP_MIN)
                    .onClick(() => {
                      Haptics.selection();
                      const current = this.settings;
                      if (current && current.daily_cap > URGENT_CAP_MIN) {
                        this.saveSettings(this.withUpdatedFlag(current, 'daily_cap', current.daily_cap - 1));
                      }
                    })
                    .id('urgent_call.cap.minus')

                    Text(String(this.settings.daily_cap))
                      .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('cardTitle'))
                      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                      .fontWeight(FontWeight.Medium)
                      .fontFeature(Tokens.tabularNumerals)
                      .fontColor(Colors.ink)
                      .constraintSize({ minWidth: 28 })
                      .textAlign(TextAlign.Center)
                      .id('urgent_call.cap.value')

                    Button({ type: ButtonType.Circle }) {
                      SymbolGlyph($r('sys.symbol.plus')).fontSize('14vp').fontColor([Colors.ink])
                    }
                    .attributeModifier(ButtonStyles.icon)
                    .accessibilityText(tr('a11y_increase_daily_cap'))
                    .enabled(this.canWrite && this.settings.daily_cap < URGENT_CAP_MAX)
                    .onClick(() => {
                      Haptics.selection();
                      const current = this.settings;
                      if (current && current.daily_cap < URGENT_CAP_MAX) {
                        this.saveSettings(this.withUpdatedFlag(current, 'daily_cap', current.daily_cap + 1));
                      }
                    })
                    .id('urgent_call.cap.plus')
                  }.id('urgent_call.cap')
                }
                .width('100%')
                .constraintSize({ minHeight: 54 })
                .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXs })

                if (typeof this.today === 'number') {
                  Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
                  Row({ space: Tokens.inset }) {
                    Text(tr('urgent_call_today_label'))
                      .layoutWeight(1)
                      .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('cardTitle'))
                      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                      .fontColor(Colors.ink)
                    PersonaStatusPill({
                      tone: this.today >= this.settings.daily_cap ? 'danger' : 'neutral',
                      label: String(this.today) + ' / ' + String(this.settings.daily_cap),
                      identity: 'urgent_call.today'
                    })
                  }
                  .width('100%')
                  .constraintSize({ minHeight: 50 })
                  .padding({ left: Tokens.page, right: Tokens.page })
                }

                Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
                Row({ space: Tokens.inset }) {
                  Text(tr('urgent_call_retry_label'))
                    .layoutWeight(1)
                    .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .fontColor(Colors.ink)
                  Select(this.retrySelectOptions(this.settings.retry_minutes))
                    .attributeModifier(SelectStyles.inline)
                    .selected(Math.max(0, this.retryOptions(this.settings.retry_minutes).indexOf(this.settings.retry_minutes)))
                    .value(tr('urgent_call_minutes_unit').replace('{n}', String(this.settings.retry_minutes)))
                    .enabled(this.canWrite)
                    .onSelect((index: number) => {
                      const current = this.settings;
                      if (!current) return;
                      const chosen = this.retryOptions(current.retry_minutes)[index];
                      if (chosen !== undefined && chosen !== current.retry_minutes) {
                        Haptics.selection();
                        this.saveSettings(this.withUpdatedFlag(current, 'retry_minutes', chosen));
                      }
                    })
                    .id('urgent_call.retry')
                }
                .width('100%')
                .constraintSize({ minHeight: 54 })
                .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
              }
              .width('100%')
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
              .shadow(PhoneStyle.cardElevation(this.env.dark))

              Text(tr('urgent_call_limits_footer').replace('{minutes}', String(this.settings.retry_minutes)))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.secondary)
                .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
                .width('100%')
            }.width('100%').alignItems(HorizontalAlign.Start)
          }

          // Quiet Hours
          ListItem() {
            Column({ space: Tokens.gap }) {
              PhoneSectionTitle({ text: tr('urgent_call_quiet_header') })
              Column() {
                Row({ space: Tokens.inset }) {
                  SymbolGlyph($r('sys.symbol.moon')).fontSize('18vp').fontColor([Colors.indigo]).accessibilityLevel('no')
                  Column({ space: 2 }) {
                    Text(tr('urgent_call_quiet_toggle'))
                      .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('cardTitle'))
                      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                      .fontColor(Colors.ink)
                      .width('100%')
                    if (!this.settings.quiet) {
                      Text(tr('urgent_call_quiet_off_hint'))
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontColor(Colors.secondary)
                        .width('100%')
                    }
                  }.layoutWeight(1).alignItems(HorizontalAlign.Start)
                  Toggle({ type: ToggleType.Switch, isOn: this.settings.quiet !== null })
                    .selectedColor(Colors.positive)
                    .enabled(this.canWrite)
                    .accessibilityText(tr('urgent_call_quiet_toggle'))
                    .onChange((on: boolean) => {
                      const current = this.settings;
                      if (!current) return;
                      const wasOn = current.quiet !== null;
                      if (on === wasOn) return;
                      Haptics.selection();
                      const defaultQuiet: UrgentQuietHours | null = on ? ({ start: '23:00', end: '07:00' } as UrgentQuietHours) : null;
                      this.saveSettings(this.withUpdatedFlag(current, 'quiet', defaultQuiet));
                    })
                    .id('urgent_call.quiet')
                }
                .width('100%')
                .constraintSize({ minHeight: 54 })
                .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXs })

                if (this.settings.quiet) {
                  Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
                  Button({ type: ButtonType.Normal }) {
                    Row({ space: Tokens.inset }) {
                      Text(tr('urgent_call_quiet_start'))
                        .layoutWeight(1)
                        .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('cardTitle'))
                        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                        .fontColor(Colors.ink)
                      Text(this.settings.quiet.start)
                        .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('bodyUi'))
                        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                        .fontFeature(Tokens.tabularNumerals)
                        .fontColor(Colors.link)
                    }.width('100%').constraintSize({ minHeight: Tokens.touch })
                  }
                  .buttonStyle(ButtonStyleMode.TEXTUAL)
                  .backgroundColor(Color.Transparent)
                  .width('100%')
                  .padding({ left: Tokens.page, right: Tokens.page })
                  .enabled(this.canWrite)
                  .onClick(() => { Haptics.tap(); this.pickQuietClock('start'); })
                  .id('urgent_call.quiet.start')

                  Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.page })
                  Button({ type: ButtonType.Normal }) {
                    Row({ space: Tokens.inset }) {
                      Text(tr('urgent_call_quiet_end'))
                        .layoutWeight(1)
                        .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('cardTitle'))
                        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                        .fontColor(Colors.ink)
                      Text(this.settings.quiet.end)
                        .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('bodyUi'))
                        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                        .fontFeature(Tokens.tabularNumerals)
                        .fontColor(Colors.link)
                    }.width('100%').constraintSize({ minHeight: Tokens.touch })
                  }
                  .buttonStyle(ButtonStyleMode.TEXTUAL)
                  .backgroundColor(Color.Transparent)
                  .width('100%')
                  .padding({ left: Tokens.page, right: Tokens.page })
                  .enabled(this.canWrite)
                  .onClick(() => { Haptics.tap(); this.pickQuietClock('end'); })
                  .id('urgent_call.quiet.end')
                }
              }
              .width('100%')
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
              .shadow(PhoneStyle.cardElevation(this.env.dark))

              Text(tr('urgent_call_quiet_footer'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.secondary)
                .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
                .width('100%')
            }.width('100%').alignItems(HorizontalAlign.Start)
          }

          if (oncallTriggerOf(this.settings)) {
            ListItem() {
              Column({ space: Tokens.gap }) {
                PhoneSectionTitle({ text: tr('urgent_call_oncall_header') })
                Column({ space: Tokens.spaceXs }) {
                  Row({ space: Tokens.inset }) {
                    Text(tr('urgent_call_oncall_status_label'))
                      .layoutWeight(1)
                      .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('cardTitle'))
                      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                      .fontColor(Colors.ink)
                    PersonaStatusPill({
                      tone: oncallTriggerOf(this.settings)?.enabled ? 'teal' : 'neutral',
                      label: tr(oncallTriggerOf(this.settings)?.enabled ? 'urgent_call_status_on' : 'urgent_call_status_off'),
                      identity: 'urgent_call.oncall.status'
                    })
                  }
                  .width('100%')
                  Text(
                    tr('urgent_call_oncall_summary')
                      .replace('{severity}', oncallTriggerOf(this.settings)?.min_severity || 'P1')
                      .replace('{minutes}', String(oncallTriggerOf(this.settings)?.push_window_minutes ?? 3))
                      .replace('{count}', String(oncallTriggerOf(this.settings)?.trusted_senders.length ?? 0))
                  )
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                    .width('100%')
                  if (oncallInactiveReasonKey(this.settings)) {
                    Text(tr(oncallInactiveReasonKey(this.settings)))
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.working)
                      .width('100%')
                      .id('urgent_call.oncall.inactive_reason')
                  }
                  if (this.oncallCandidates.length > 0) {
                    Text(tr('urgent_call_oncall_candidates').replace('{count}', String(this.oncallCandidates.length)))
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.link)
                      .width('100%')
                      .id('urgent_call.oncall.candidates')
                  }
                }
                .width('100%')
                .padding(Tokens.page)
                .backgroundColor(Colors.surface)
                .borderRadius(PhoneStyle.cardRadius)
                .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
                .shadow(PhoneStyle.cardElevation(this.env.dark))
              }.width('100%').alignItems(HorizontalAlign.Start)
            }
          }

          if ((this.settings.auto_tightenings?.length ?? 0) > 0) {
            ListItem() {
              Column({ space: Tokens.gap }) {
                PhoneSectionTitle({ text: tr('urgent_call_auto_tighten_header') })
                Column({ space: Tokens.spaceXs }) {
                  Text(tr('urgent_call_auto_tighten_summary').replace('{count}', String(this.settings.auto_tightenings?.length ?? 0)))
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.ink)
                    .width('100%')
                  ForEach(this.settings.auto_tightenings || [], (rec: UrgentCallAutoTighten) => {
                    Text(rec.rule_id + ' · ' + rec.change)
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.secondary)
                      .width('100%')
                  }, (rec: UrgentCallAutoTighten) => rec.id + ':' + rec.rule_id + ':' + rec.change)
                }
                .width('100%')
                .padding(Tokens.page)
                .backgroundColor(Colors.surface)
                .borderRadius(PhoneStyle.cardRadius)
                .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
                .shadow(PhoneStyle.cardElevation(this.env.dark))
                .id('urgent_call.auto_tightenings')
              }.width('100%').alignItems(HorizontalAlign.Start)
            }
          }

          // Test Call + honest Hub-sync status footnote
          ListItem() {
            Column({ space: Tokens.gap }) {
              Button({ type: ButtonType.Normal }) {
                Row({ space: Tokens.spaceS }) {
                  SymbolGlyph($r('sys.symbol.waveform_circle')).fontSize('18vp').fontColor([Colors.link]).accessibilityLevel('no')
                  Text(tr('urgent_call_test'))
                    .layoutWeight(1)
                    .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.link)
                  if (this.testing) {
                    LoadingProgress().width(18).height(18)
                  }
                }.width('100%').constraintSize({ minHeight: 52 })
              }
              .buttonStyle(ButtonStyleMode.TEXTUAL)
              .width('100%')
              .padding({ left: Tokens.page, right: Tokens.page })
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
              .shadow(PhoneStyle.cardElevation(this.env.dark))
              .enabled(this.canWrite && !this.testing)
              .onClick(() => { Haptics.tap(); this.sendTestCall(); })
              .id('urgent_call.test')

              Text(tr('urgent_call_sync_note'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.secondary)
                .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
                .width('100%')
                .id('urgent_call.sync_note')
            }.width('100%').alignItems(HorizontalAlign.Start)
          }
        }
      }
    }
    .width('100%')
    .height('100%')
    .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: 28 })
    .backgroundColor(Colors.grouped)
    .bindSheet($$this.ruleEditorOpen, this.ruleEditorSheet(), {
      height: SheetSize.MEDIUM,
      showClose: false,
      dragBar: true,
      backgroundColor: Colors.sheetBackground
    })
  }
}
