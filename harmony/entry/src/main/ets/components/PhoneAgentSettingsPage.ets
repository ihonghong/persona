import { LengthMetrics } from '@kit.ArkUI';
import {
  autonomyAuditErrorKey,
  buildAutopullIdleDirectionsPayload,
  classifyAutonomyAuditError,
  isAutopullIdleDirectionsSupported,
  resolveAutopullIdleDirections
} from '../core/AutonomyAudit';
import {
  isAssistantProfileOwnerEditable,
  isGovernanceGuardField
} from '../core/AutomationGovernanceGuards';
import {
  assistantProfilePathForManager,
  buildOrchestrationPolicyPayload,
  buildPromptSlimPayload,
  buildReadSettingsUpdatePayload,
  displayedOrchestrationPolicy,
  hasModelLedRetiredNotice,
  isAutonomousConfirmationRequiredError,
  isKnownOrchestrationPolicy,
  managerHeader,
  ORCHESTRATION_POLICY_TIERS,
  type OrchestrationPolicyTier,
  orchestrationPolicyDescKey,
  orchestrationPolicyTitleKey,
  orchestrationTierChangeNeeded,
  parseReadSettingsResponse,
  type PromptSlimRow,
  promptSlimHintKey,
  promptSlimLabelKey,
  promptSlimRows,
  type ReadSettingsState,
  requiresAutonomousConfirmation
} from '../core/LabsSettings';
import { Tokens } from '../design/Tokens';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { Colors } from '../design/Colors';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { PersonaSheetHeader, PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneSectionTitle, PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { ClientModel } from '../models/ClientModel';
import { HubRepository } from '../models/HubRepository';
import {
  PhoneAgentSettings,
  AgentSettingTextDraft,
  agentSettingValue,
  cleanAgentFolder,
  FOLLOW_FIELD_HINTS,
  FOLLOW_FIELDS
} from '../models/PhoneAgentSettings';
import { settingsV2StateStore } from '../models/SettingsV2State';
import { toastCenter } from '../models/ToastCenter';
import { ResourceRow, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { orchestrationNoticePreference, OrchestrationNoticePreference } from '../platform/OrchestrationNoticePreference';
import { HttpFailure } from '../platform/HubTransport';
import {
  buildDeliveryGatePayload,
  DELIVERY_GATE_MODES,
  deliveryGateLabelKey,
  GITHUB_CONNECTOR_AUTH_PATH,
  githubAuthStatusFromConnector,
  normalizeDeliveryGate,
  resolveEffectiveGitHubAuthStatus,
  type NormalizedGitHubAuthStatus
} from '../core/TasksKernel';
import { AgentCommunicationScopesCard } from './AgentCommunicationScopesCard';
import { CollabGroupsStatusCard } from './CollabGroupsStatusCard';
import { DeliveryGateAuthStatusNotice } from './DeliveryGateAuthNotice';
import { DiscoveredLaunchersSection } from './SettingsV2Subpages';
import { AutonomyAuditSheet } from './AutonomyAuditSheet';

@ComponentV2
export struct PhoneAgentSettingsPage {
  @Require @Param model:ClientModel;
  @Require @Param page:string;
  @Local private environment:NativeEnvironment = nativeEnvironment;
  @Local form:PhoneAgentSettings = new PhoneAgentSettings();
  @Local textDraft:AgentSettingTextDraft = new AgentSettingTextDraft();
  private ownerContext:string = '';
  private govMounted:boolean = false;
  @Local draft:string = '';
  @Local folderAction:string = 'block';
  @Local private policySaving:boolean = false;
  @Local private policyError:string = '';
  @Local private autonomousConfirmOpen:boolean = false;
  @Local private promptSlimSaving:string = '';
  @Local private promptSlimError:string = '';
  @Local private notice:OrchestrationNoticePreference = orchestrationNoticePreference;
  @Local private readSettingsLoading:boolean = false;
  @Local private readSettingsSaving:boolean = false;
  @Local private readSettingsUnsupported:boolean = false;
  @Local private readSettingsError:string = '';
  @Local private readSettings:ReadSettingsState = { manual: false, can_write: true };
  @Local private autopullSaving:boolean = false;
  @Local private autopullError:string = '';
  @Local private autonomyAuditOpen:boolean = false;
  @Local private deliveryGateSaving:boolean = false;
  @Local private deliveryGateError:string = '';
  @Local private githubAuthFallback:NormalizedGitHubAuthStatus | null = null;
  private githubAuthSeq:number = 0;
  private lastGithubAuthKey:string = '';

  aboutToAppear():void {
    this.govMounted = true;
    this.notice.load(this.getUIContext().getHostContext());
    this.open();
  }
  aboutToDisappear():void { this.govMounted = false; this.githubAuthSeq++; this.textDraft.close(); this.form.close(); }
  @Monitor('page','model.profile','model.connected') reset():void { this.open(); }
  @Monitor('form.data')
  onFormDataChanged():void {
    if (!this.govMounted || this.page !== 'phone_agent_followup') return;
    void this.maybeLoadGitHubAuthFallback();
  }
  @Monitor('model.assistantSettingsRevision')
  onAssistantSettingsRevisionChanged():void {
    if (!this.govMounted || !this.model.connected || this.model.demo) return;
    if (this.page === 'phone_agent_followup') {
      void this.loadReadSettings();
      this.form.open(this.model, this.page, this.form.machine).catch(() => undefined);
    }
  }
  private textTarget():string { return JSON.stringify([this.model.scope(),this.page,this.form.machine]); }
  private open(machine:string=''):void {
    const current=JSON.stringify([this.model.scope(),this.page]), sameOwner=this.ownerContext===current;
    if (!sameOwner || (machine && machine!==this.form.machine)) this.textDraft.close();
    this.ownerContext=current; this.draft=''; this.folderAction='block';
    this.policyError = ''; this.promptSlimError = ''; this.readSettingsError = '';
    this.deliveryGateError = ''; this.githubAuthFallback = null; this.lastGithubAuthKey = ''; this.githubAuthSeq++;
    if (!this.model.connected) { this.form.close(); this.form.error='offline'; return; }
    this.form.open(this.model,this.page,machine || (sameOwner ? this.form.machine : '')).catch(() => undefined);
    if (this.page === 'phone_agent_followup' && !this.model.demo) {
      void this.loadReadSettings();
    }
  }
  private activeManager():string { return (this.model.profile.manager || this.model.rosterDefaultId || '').trim(); }
  private currentOrchestrationPolicy():string { return Wire.text(this.form.data, 'orchestration_policy'); }

  private currentDeliveryGate():string {
    return normalizeDeliveryGate(Wire.text(this.form.data, 'delivery_gate')) || 'merged';
  }

  private effectiveGitHubAuthStatus():NormalizedGitHubAuthStatus | null {
    return resolveEffectiveGitHubAuthStatus(this.form.data, this.githubAuthFallback);
  }

  private async maybeLoadGitHubAuthFallback():Promise<void> {
    if (!this.govMounted || (!this.model.connected && !this.model.demo) || this.page !== 'phone_agent_followup') return;
    if (typeof this.form.data['delivery_gate'] !== 'string' || Wire.has(this.form.data, 'github_auth_status')) {
      return;
    }
    const manager = this.activeManager();
    const requestKey = JSON.stringify([this.model.scope(), manager, this.form.data['delivery_gate']]);
    if (requestKey === this.lastGithubAuthKey) return;
    this.lastGithubAuthKey = requestKey;
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const seq = ++this.githubAuthSeq;
    try {
      const res = await owner.repo().call(
        GITHUB_CONNECTOR_AUTH_PATH,
        'GET',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        managerHeader(manager)
      );
      if (!this.govMounted || seq !== this.githubAuthSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      this.githubAuthFallback = githubAuthStatusFromConnector(res);
    } catch (_) {
      if (!this.govMounted || seq !== this.githubAuthSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      this.githubAuthFallback = null;
    }
  }

  private deliveryGateSelectItems():SelectOption[] {
    return DELIVERY_GATE_MODES.map((mode:string):SelectOption => ({
      value: tr(deliveryGateLabelKey(mode))
    } as SelectOption));
  }

  private async saveDeliveryGate(nextGate:string):Promise<void> {
    if (this.deliveryGateSaving || (!this.model.connected && !this.model.demo)) return;
    if (nextGate === this.currentDeliveryGate()) return;
    const manager = this.activeManager();
    this.deliveryGateSaving = true;
    this.deliveryGateError = '';
    try {
      const res = await this.model.repo().call(
        assistantProfilePathForManager(manager),
        'PUT',
        buildDeliveryGatePayload(nextGate),
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        managerHeader(manager)
      );
      if (!this.govMounted) return;
      const echoed = normalizeDeliveryGate(Wire.text(res, 'delivery_gate'));
      if (echoed !== nextGate) {
        this.deliveryGateError = tr('delivery_gate_unconfirmed');
        return;
      }
      this.form.data = res;
      settingsV2StateStore.ingestAssistantRecord(this.model, res);
      this.model.refreshAssistantSettings().catch(() => undefined);
      toastCenter.success(tr('saved'));
    } catch (err) {
      if (!this.govMounted) return;
      this.deliveryGateError = trError(err instanceof Error ? err.message : String(err));
    } finally {
      if (this.govMounted) this.deliveryGateSaving = false;
    }
  }

  private async saveAutopullIdleDirections(nextValue:boolean):Promise<void> {
    if (this.autopullSaving || !this.model.connected || this.model.demo) return;
    const manager = this.activeManager();
    this.autopullSaving = true;
    this.autopullError = '';
    try {
      const res = await this.model.repo().call(
        assistantProfilePathForManager(manager),
        'PUT',
        buildAutopullIdleDirectionsPayload(nextValue),
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        managerHeader(manager)
      );
      if (!this.govMounted) return;
      this.form.data = res;
      settingsV2StateStore.ingestAssistantRecord(this.model, res);
      this.model.refreshAssistantSettings().catch(() => undefined);
      toastCenter.success(tr('saved'));
    } catch (err) {
      if (!this.govMounted) return;
      if (err instanceof HttpFailure) {
        const kind = classifyAutonomyAuditError(err.status, err.code || '', err.rawBody || '');
        const key = autonomyAuditErrorKey(kind);
        if (kind !== 'failed' && key) {
          this.autopullError = tr(key);
        } else if (err.userMessage) {
          this.autopullError = err.userMessage;
        } else {
          const translated = err.code ? trError(err.code) : '';
          this.autopullError = translated && translated !== tr('failed') ? translated : tr('autonomy_error_failed');
        }
      } else {
        this.autopullError = trError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      if (this.govMounted) this.autopullSaving = false;
    }
  }

  @Builder autonomyAuditSheetBuilder() {
    AutonomyAuditSheet({
      model: this.model,
      managerOverride: this.activeManager(),
      onClose: () => { this.autonomyAuditOpen = false; }
    })
  }

  private async loadReadSettings():Promise<void> {
    if (!this.govMounted || !this.model.connected || this.model.demo) return;
    let repo: HubRepository;
    try { repo = this.model.repo(); } catch (_) { return; }
    this.readSettingsLoading = true;
    this.readSettingsUnsupported = false;
    this.readSettingsError = '';
    try {
      const res = await repo.call('/api/v1/read-settings', 'GET');
      if (!this.govMounted) return;
      this.readSettings = parseReadSettingsResponse(res);
    } catch (err) {
      if (!this.govMounted) return;
      if (err instanceof HttpFailure && err.status === 404) {
        this.readSettingsUnsupported = true;
      } else {
        this.readSettingsError = trError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      if (this.govMounted) this.readSettingsLoading = false;
    }
  }

  private async saveManualMarkRead(nextManual:boolean):Promise<void> {
    if (this.readSettingsSaving || this.readSettingsUnsupported || !this.readSettings.can_write || !this.model.connected || this.model.demo) return;
    const prev = this.readSettings.manual;
    this.readSettingsSaving = true;
    this.readSettingsError = '';
    this.readSettings = { manual: nextManual, can_write: this.readSettings.can_write };
    try {
      const res = await this.model.repo().call(
        '/api/v1/read-settings',
        'PUT',
        buildReadSettingsUpdatePayload(nextManual)
      );
      if (!this.govMounted) return;
      this.readSettings = parseReadSettingsResponse(res);
      toastCenter.success(tr('saved'));
    } catch (err) {
      if (!this.govMounted) return;
      this.readSettings = { manual: prev, can_write: this.readSettings.can_write };
      this.readSettingsError = trError(err instanceof Error ? err.message : String(err));
    } finally {
      if (this.govMounted) this.readSettingsSaving = false;
    }
  }

  private async applyOrchestrationPolicy(target:OrchestrationPolicyTier, confirmAutonomous:boolean = false):Promise<void> {
    if (this.policySaving || !this.model.connected || this.model.demo) return;
    const manager = this.activeManager();
    this.policySaving = true;
    this.policyError = '';
    try {
      const res = await this.model.repo().call(
        assistantProfilePathForManager(manager),
        'PUT',
        buildOrchestrationPolicyPayload(target, confirmAutonomous),
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        managerHeader(manager)
      );
      if (!this.govMounted) return;
      this.form.data = res;
      this.autonomousConfirmOpen = false;
      settingsV2StateStore.ingestAssistantRecord(this.model, res);
      this.model.refreshAssistantSettings().catch(() => undefined);
      toastCenter.success(tr('saved'));
    } catch (err) {
      if (!this.govMounted) return;
      if (err instanceof HttpFailure && isAutonomousConfirmationRequiredError(err.status, err.code)) {
        this.policyError = tr('orchestration_autonomous_unconfirmed');
        this.autonomousConfirmOpen = true;
      } else {
        this.policyError = trError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      if (this.govMounted) this.policySaving = false;
    }
  }

  private async savePromptSlim(field:string, on:boolean):Promise<void> {
    if (this.promptSlimSaving || this.policySaving || !this.model.connected || this.model.demo) return;
    const manager = this.activeManager();
    this.promptSlimSaving = field;
    this.promptSlimError = '';
    try {
      const res = await this.model.repo().call(
        assistantProfilePathForManager(manager),
        'PUT',
        buildPromptSlimPayload(field, on),
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        managerHeader(manager)
      );
      if (!this.govMounted) return;
      this.form.data = res;
      settingsV2StateStore.ingestAssistantRecord(this.model, res);
      this.model.refreshAssistantSettings().catch(() => undefined);
      toastCenter.success(tr('saved'));
    } catch (err) {
      if (!this.govMounted) return;
      this.promptSlimError = trError(err instanceof Error ? err.message : String(err));
    } finally {
      if (this.govMounted) this.promptSlimSaving = '';
    }
  }

  private onSelectOrchestrationTier(tier:OrchestrationPolicyTier):void {
    if (!orchestrationTierChangeNeeded(this.currentOrchestrationPolicy(), tier) || this.policySaving) return;
    Haptics.tap();
    if (requiresAutonomousConfirmation(tier)) {
      this.policyError = '';
      this.autonomousConfirmOpen = true;
      return;
    }
    void this.applyOrchestrationPolicy(tier, false);
  }

  @Builder private autonomousConfirmSheetBuilder() {
    Column({ space: Tokens.spaceM }) {
      PersonaSheetHeader({
        title: tr('orchestration_autonomous_confirm_title'),
        closeIdentity: 'settings.agent.orchestration.autonomous.close',
        onClose: () => { this.autonomousConfirmOpen = false; }
      })

      Column({ space: Tokens.spaceM }) {
        if (this.policyError) {
          Text(this.policyError)
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .padding(Tokens.spaceM)
            .width('100%')
            .backgroundColor(Colors.dangerWash)
            .borderRadius(Tokens.radiusCard)
        }

        Text(tr('orchestration_autonomous_confirm_intro'))
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink)
          .width('100%')

        Column({ space: Tokens.spaceS }) {
          Text('• ' + tr('orchestration_autonomous_boundary_physical'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
          Text('• ' + tr('orchestration_autonomous_boundary_owner_only'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
          Text('• ' + tr('orchestration_autonomous_boundary_downgrade'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
        }
        .width('100%')
        .padding(Tokens.spaceM)
        .backgroundColor(Colors.card(true))
        .borderRadius(Tokens.radiusCard)

        Row({ space: Tokens.spaceS }) {
          Button(tr('cancel'), { type: ButtonType.Capsule })
            .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
            .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .layoutWeight(1)
            .constraintSize({ minHeight: Tokens.controlBar })
            .onClick(() => {
              Haptics.tap();
              this.autonomousConfirmOpen = false;
            })
          Button(this.policySaving ? tr('saving') : tr('orchestration_autonomous_confirm_action'), { type: ButtonType.Capsule })
            .attributeModifier(ButtonStyles.primaryFor(this.environment.isCompactSlab))
            .fontSize(Tokens.typeSize('buttonPrimary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .layoutWeight(1)
            .constraintSize({ minHeight: Tokens.controlBar })
            .enabled(!this.policySaving)
            .accessibilityText(tr('orchestration_autonomous_confirm_action'))
            .onClick(() => {
              Haptics.tap();
              void this.applyOrchestrationPolicy('autonomous', true);
            })
            .id('settings.agent.orchestration.autonomous.confirm')
        }
        .width('100%')
      }
      .width('100%')
      .padding({ left: PhoneStyle.page, right: PhoneStyle.page, bottom: Tokens.spaceXl })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
  }

  @Computed get machines():ResourceRow[] { return this.form.machines(this.model); }
  @Computed get options():Record<string,Object>[] { return Wire.rows(this.form.data,'settings'); }
  @Computed get rules():Record<string,Object>[] { return Wire.rows(this.form.data,'rules'); }
  @Computed get follow():string[] { return Object.keys(FOLLOW_FIELDS).filter((key:string) => typeof this.form.data[key] === 'boolean' && (!this.model.demo || !isGovernanceGuardField(key))); }
  private canEdit():boolean { return this.model.connected && !this.form.saving && !this.form.loading && !this.form.error && (this.page!=='phone_agent_folders' || Wire.bool(this.form.data,'supports_expected_rules')); }
  private canEditFollowKey(key:string):boolean {
    return this.canEdit() && (!isGovernanceGuardField(key) || (!this.model.demo && isAssistantProfileOwnerEditable(this.form.data, this.activeManager())));
  }
  private save(key:string,value:Object):void {
    void this.form.setOption(key,value).then((ok:boolean) => {
      if (!ok || !this.govMounted || this.page !== 'phone_agent_followup') return;
      if (isGovernanceGuardField(key)) {
        settingsV2StateStore.ingestAssistantRecord(this.model, this.form.data);
        this.model.refreshAssistantSettings().catch(() => undefined);
        toastCenter.success(tr('saved'));
      }
    }).catch(() => undefined);
  }

  @Builder separator() { Divider().strokeWidth(0.5).color(Colors.divider).margin({left:15}) }
  private inputHeight():number { return Math.max(40,Math.ceil(24*Math.min(this.environment.fontScale,Tokens.interfaceScaleFor(17)))+10); }
  @Builder machinePicker() {
    Select(this.machines.map((r:ResourceRow) => ({value:r.title || r.id} as SelectOption)))
      .attributeModifier(SelectStyles.inline)
      .value(this.machines.find((r:ResourceRow) => r.id===this.form.machine)?.title || this.form.machine)
      .constraintSize({maxWidth:'100%',minHeight:this.inputHeight()}).enabled(!this.form.saving && this.machines.length>0)
      .onSelect((index:number) => { if(this.machines[index]) this.open(this.machines[index].id); }).id('settings.agent.machine')
  }
  @Builder machineSelector() {
    if (this.environment.fontScale >= 1.35) Column({space:5}) {
      Text(tr('machines'))
        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink)
      this.machinePicker()
    }.width('100%').alignItems(HorizontalAlign.Start).padding({left:15,right:12,top:8,bottom:8}).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
    else Row({space:10}) {
      Text(tr('machines'))
        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink).layoutWeight(1)
      this.machinePicker()
    }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:5,bottom:5})
      .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
  }
  @Builder optionAction(row:Record<string,Object>) {
    if (Wire.text(row,'type')==='bool') Toggle({type:ToggleType.Switch,isOn:agentSettingValue(row)===true})
      .selectedColor(Colors.action).enabled(this.canEdit())
      .onChange((v:boolean) => this.save(Wire.text(row,'key'),v)).id('settings.agent.option.'+Wire.text(row,'key'))
    else if (Wire.text(row,'type')==='enum') Select(Wire.strings(row,'options').map((v:string) => ({value:v} as SelectOption)))
      .attributeModifier(SelectStyles.inline)
      .constraintSize({maxWidth:'100%',minHeight:this.inputHeight()}).value(String(agentSettingValue(row)??'')).enabled(this.canEdit())
      .onSelect((_index:number,v:string) => this.save(Wire.text(row,'key'),v)).id('settings.agent.option.'+Wire.text(row,'key'))
    else if (Wire.text(row,'type')==='string' && !this.textDraft.isEditing(this.textTarget(),Wire.text(row,'key')))
      Button(String(agentSettingValue(row)??'') || tr('edit'),{buttonStyle:ButtonStyleMode.TEXTUAL})
        .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('buttonSecondary'))
        .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
        .constraintSize({maxWidth:'100%',minHeight:this.inputHeight()})
        .fontColor(Colors.link).enabled(this.canEdit()).onClick(() => { this.textDraft.begin(this.textTarget(),Wire.text(row,'key'),String(agentSettingValue(row)??'')); })
        .id('settings.agent.option.'+Wire.text(row,'key'))
  }
  @Builder option(row:Record<string,Object>) {
    Column({space:5}) {
      if (this.environment.fontScale >= 1.35 && Wire.text(row,'type')!=='bool') Column({space:5}) {
        Text(Wire.text(row,'title') || Wire.text(row,'key'))
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink)
        this.optionAction(row)
      }.width('100%').alignItems(HorizontalAlign.Start)
      else Row({space:8}) {
        Text(Wire.text(row,'title') || Wire.text(row,'key'))
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink).layoutWeight(1)
        this.optionAction(row)
      }.width('100%')
      if (this.textDraft.isEditing(this.textTarget(),Wire.text(row,'key'))) Row({space:6}) {
        TextInput({text:this.textDraft.text})
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .placeholderFont({size:Tokens.cappedFontVp('bodyUi', this.environment.fontScale, this.environment.isCompactSlab)})
          .constraintSize({minHeight:this.inputHeight()}).layoutWeight(1).onChange((value:string) => this.textDraft.edit(value))
          .id('settings.agent.option.editor')
        Button(tr('save'),{buttonStyle:ButtonStyleMode.TEXTUAL})
          .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .constraintSize({minHeight:this.inputHeight()}).enabled(this.canEdit())
          .onClick(() => this.textDraft.save(this.form,this.textTarget())).id('settings.agent.option.save')
      }.width('100%')
      if (Wire.text(row,'detail')) Text(Wire.text(row,'detail'))
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.secondary).width('100%')
    }.width('100%').alignItems(HorizontalAlign.Start).padding({left:15,right:12,top:8,bottom:8})
  }

  private folderChange(rule:Record<string,Object>,enabled:boolean,action:string):void {
    const next=Wire.parse(JSON.stringify(rule));next['enabled']=enabled;next['action']=action;
    this.form.changeFolder(Wire.text(rule,'pattern'),next).catch(() => undefined);
  }
  @Builder actionPicker(value:string,action:(s:string)=>void) {
    Select([{value:tr('phone_folder_block')},{value:tr('phone_folder_hide')}]).attributeModifier(SelectStyles.inline)
      .value(tr(value==='block'?'phone_folder_block':'phone_folder_hide'))
      .enabled(this.canEdit()).onSelect((i:number) => action(i===0?'block':'hide'))
  }
  @Builder folderRules() {
    Column() {
      ForEach(this.rules,(rule:Record<string,Object>) => {
        Column() {
          Row({space:8}) {
            Text(Wire.text(rule,'pattern')).fontFamily('monospace')
              .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .layoutWeight(1).fontColor(Colors.ink)
            Toggle({type:ToggleType.Switch,isOn:Wire.bool(rule,'enabled')}).selectedColor(Colors.action).enabled(this.canEdit())
              .onChange((v:boolean) => this.folderChange(rule,v,Wire.text(rule,'action','hide')))
          }.width('100%')
          Row() {
            this.actionPicker(Wire.text(rule,'action','hide'),(s:string) => this.folderChange(rule,Wire.bool(rule,'enabled'),s))
            Blank()
            Button(tr('delete'),{buttonStyle:ButtonStyleMode.TEXTUAL})
              .constraintSize({minHeight:Tokens.controlBar})
              .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontColor(Colors.danger).enabled(this.canEdit())
              .onClick(() => this.form.changeFolder(Wire.text(rule,'pattern'),undefined))
          }.width('100%')
        }.padding({left:15,right:12,top:7,bottom:7}).width('100%')
        this.separator()
      },(r:Record<string,Object>) => JSON.stringify(r))
      TextInput({text:this.draft,placeholder:tr('phone_folder_pattern')})
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .placeholderFont({size:Tokens.cappedFontVp('secondary', this.environment.fontScale, this.environment.isCompactSlab)})
        .constraintSize({minHeight:this.inputHeight()}).fontFamily('monospace').onChange((s:string) => this.draft=s)
        .enabled(this.canEdit()).id('settings.agent.folder.pattern')
      Row() {
        this.actionPicker(this.folderAction,(s:string) => this.folderAction=s)
        Blank()
        Button(tr('add'),{buttonStyle:ButtonStyleMode.TEXTUAL})
          .constraintSize({minHeight:Tokens.controlBar})
          .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .enabled(this.canEdit() && !!cleanAgentFolder(this.draft) &&
          !this.rules.some((r:Record<string,Object>) => Wire.text(r,'pattern')===cleanAgentFolder(this.draft)))
          .onClick(() => {
            const pattern=cleanAgentFolder(this.draft);
            this.form.changeFolder(pattern,Wire.payload(['pattern','action','enabled'],[pattern,this.folderAction,true]),true)
              .then((saved:boolean) => { if (saved && cleanAgentFolder(this.draft)===pattern) this.draft=''; });
          }).id('settings.agent.folder.add')
      }.width('100%').padding({left:15,right:12,top:4,bottom:6})
    }.width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
  }

  build() {
    Stack() {
      Scroll() {
        Column({space:12}) {
        if (this.page!=='phone_agent_followup') this.machineSelector()
        if (this.form.loading || this.form.saving) LoadingProgress().height(23).width(23)
        if (this.page==='phone_agent_folders' && !this.form.loading && Array.isArray(this.form.data['rules']) && !Wire.bool(this.form.data,'supports_expected_rules'))
          Text(tr('phone_conditional_read_only'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary).width('100%').id('settings.agent.folder.read_only')
        if (this.form.notice) Text(tr(this.form.notice))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.needs).width('100%').id('settings.agent.folder.notice')
        if (this.form.error) Row({space:8}) {
          Text(tr(this.form.error))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .layoutWeight(1).fontColor(Colors.secondary)
          Button(tr('retry'),{buttonStyle:ButtonStyleMode.TEXTUAL})
            .constraintSize({minHeight:Tokens.controlBar})
            .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .onClick(() => this.form.read()).id('settings.agent.retry')
        }.width('100%')
        if (this.page==='phone_agent_folders' && Array.isArray(this.form.data['rules'])) this.folderRules()
        else if (this.page==='phone_agent_followup') Column() {
          ForEach(this.follow,(key:string,index:number) => {
            Row({space:8}) {
              Column({space:2}) {
                Text(tr(FOLLOW_FIELDS[key]))
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                if (FOLLOW_FIELD_HINTS[key]) {
                  Text(tr(FOLLOW_FIELD_HINTS[key]))
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                }
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              Toggle({type:ToggleType.Switch,isOn:Wire.bool(this.form.data,key)}).enabled(this.canEditFollowKey(key)).selectedColor(Colors.action)
                .accessibilityText(tr(FOLLOW_FIELDS[key]))
                .onChange((v:boolean) => this.save(key,v)).id('settings.agent.option.'+key)
            }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:5,bottom:5})
            if (index<this.follow.length-1) this.separator()
          },(key:string) => key + ':' + String(this.form.data[key]))
        }.width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
        else if (this.options.length) Column() {
          ForEach(this.options,(row:Record<string,Object>,index:number) => {
            this.option(row)
            if(index<this.options.length-1) this.separator()
          },(row:Record<string,Object>) => Wire.text(row,'key') + ':' + Wire.text(row,'title') + ':' + Wire.text(row,'type') + ':' + String(row['value']))
        }.width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
        if (this.page==='phone_agent_followup' && this.model.keepSeenUnreadSupported) Row({space:8}) {
          Column({space:2}) {
            Text(tr('agents_keep_seen_unread'))
              .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink)
            Text(tr('agents_keep_seen_unread_hint'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
          }.layoutWeight(1).alignItems(HorizontalAlign.Start)
          Toggle({type:ToggleType.Switch,isOn:this.model.keepSeenUnread})
            .enabled(!this.model.agentsDisplaySaving && (this.model.connected || this.model.demo))
            .selectedColor(Colors.action)
            .onChange((v:boolean) => {
              if (v !== this.model.keepSeenUnread) {
                this.model.setKeepSeenUnread(v).catch(() => undefined);
              }
            }).id('settings.agent.option.keep_seen_unread')
        }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:8,bottom:8})
          .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
        if (this.page==='phone_agent_followup' && !this.model.demo &&
            (this.model.connected || this.model.turnChangesShown !== null || this.model.turnChangesUnsupported)) Column({space:6}) {
          Row({space:8}) {
            Column({space:2}) {
              Text(tr('agents_turn_changes_card'))
                .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
              Text(tr(this.model.turnChangesUnsupported ? 'agents_turn_changes_unsupported' : 'agents_turn_changes_hint'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            Toggle({type:ToggleType.Switch,isOn:this.model.turnChangesShown === true})
              .enabled(!this.model.turnChangesUnsupported && !this.model.turnChangesSaving && this.model.connected &&
                this.model.turnChangesCanWrite)
              .selectedColor(Colors.action)
              .accessibilityText(tr('agents_turn_changes_card'))
              .onChange((v:boolean) => {
                if (this.model.turnChangesShown === null && !v) return;
                if (v !== (this.model.turnChangesShown === true)) {
                  this.form.setTurnChangesShown(this.model, v).catch(() => undefined);
                }
              }).id('settings.agent.option.turn_changes')
          }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:8,bottom:8})
            .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
          if (this.model.turnChangesSaving) {
            Row({space:6}) {
              LoadingProgress().width(14).height(14)
              Text(tr('agents_turn_changes_saving'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.padding({left:6}).id('settings.agent.option.turn_changes.saving')
          }
          if (this.model.turnChangesError) {
            Row({space:8}) {
              Text(trError(this.model.turnChangesError))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger).layoutWeight(1)
              Button(tr('retry'), {type:ButtonType.Normal})
                .buttonStyle(ButtonStyleMode.TEXTUAL)
                .constraintSize({minHeight:Tokens.controlBar})
                .padding({left:Tokens.spaceM,right:Tokens.spaceM})
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.link)
                .enabled(!this.model.turnChangesSaving)
                .onClick(() => { this.form.retryTurnChanges(this.model).catch(() => undefined); })
                .id('settings.agent.option.turn_changes.retry')
            }.width('100%').padding({left:6,right:6})
          }
        }.width('100%').alignItems(HorizontalAlign.Start)
        if (this.page==='phone_agent_followup' && this.model.showBotmuxSupported && !this.model.demo) Column() {
          Row({space:8}) {
            Column({space:2}) {
              Text(tr('agents_show_botmux'))
                .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
              Text(tr('agents_show_botmux_hint'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            Toggle({type:ToggleType.Switch,isOn:this.model.showBotmux})
              .enabled(!this.model.agentsDisplaySaving && this.model.connected)
              .selectedColor(Colors.action)
              .accessibilityText(tr('agents_show_botmux'))
              .onChange((v:boolean) => {
                if (v !== this.model.showBotmux) {
                  this.form.setShowBotmux(this.model, v).catch(() => undefined);
                }
              }).id('settings.agent.option.show_botmux')
          }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:8,bottom:8})
          if (this.model.showBotmux) {
            this.separator()
            Row({space:8}) {
              Column({space:2}) {
                Text(tr('agents_show_raw_botmux'))
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                Text(tr('agents_show_raw_botmux_hint'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              Toggle({type:ToggleType.Switch,isOn:this.model.botmuxDisplayMode === 'all'})
                .selectedColor(Colors.action)
                .accessibilityText(tr('agents_show_raw_botmux'))
                .onChange((v:boolean) => {
                  const next = v ? 'all' : 'decode';
                  if (next !== this.model.botmuxDisplayMode) {
                    this.form.setBotmuxDisplayMode(this.model, next).catch(() => undefined);
                  }
                }).id('settings.agent.option.botmux_mode')
            }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:8,bottom:8})
          }
        }.width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
        if (this.page==='phone_agent_followup' && isKnownOrchestrationPolicy(this.currentOrchestrationPolicy())) Column({space:Tokens.spaceS}) {
          Column({space:Tokens.spaceXs}) {
            Text(tr('orchestration_policy_title'))
              .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
            Text(tr('orchestration_policy_hint'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
          }.width('100%').alignItems(HorizontalAlign.Start)

          Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
            ForEach(ORCHESTRATION_POLICY_TIERS.slice(), (tier:OrchestrationPolicyTier) => {
              Button(tr(orchestrationPolicyTitleKey(tier)), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .backgroundColor(displayedOrchestrationPolicy(this.currentOrchestrationPolicy()) === tier ? Colors.selectedFilterFill : Colors.control)
                .fontColor(displayedOrchestrationPolicy(this.currentOrchestrationPolicy()) === tier ? Colors.selectedFilterInk : Colors.ink)
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .enabled(!this.policySaving && this.model.connected && !this.model.demo)
                .accessibilityText(tr(orchestrationPolicyTitleKey(tier)))
                .onClick(() => this.onSelectOrchestrationTier(tier))
                .id('settings.agent.orchestration.' + tier)
            }, (tier:OrchestrationPolicyTier) => 'orch.tier:' + tier)
          }.width('100%')

          Text(tr(orchestrationPolicyDescKey(displayedOrchestrationPolicy(this.currentOrchestrationPolicy()))))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')

          if (this.policyError) {
            Text(this.policyError)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
          }

          if (hasModelLedRetiredNotice(this.form.data) && !this.notice.modelLedRetiredSeen) {
            Column({space:Tokens.spaceS}) {
              Text(tr('orchestration_policy_model_led_retired'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.ink)
                .width('100%')
              Button(tr('orchestration_policy_notice_dismiss'), { type: ButtonType.Capsule })
                .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
                .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .constraintSize({ minHeight: Tokens.controlBar })
                .onClick(() => {
                  Haptics.tap();
                  this.notice.dismissModelLedRetired();
                })
                .id('settings.agent.orchestration.notice.dismiss')
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.card(true))
            .borderRadius(Tokens.radiusCard)
            .id('settings.agent.orchestration.notice')
          }

          if (promptSlimRows(this.form.data).length > 0) {
            Divider().strokeWidth(0.5).color(Colors.divider)
            ForEach(promptSlimRows(this.form.data), (row:PromptSlimRow) => {
              Row({space:8}) {
                Column({space:2}) {
                  Text(tr(promptSlimLabelKey(row.field)))
                    .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontColor(Colors.ink)
                  if (row.locked) {
                    PersonaStatusPill({ tone: 'neutral', label: tr('orchestration_prompt_slim_with_autonomous') })
                  }
                  Text(tr(promptSlimHintKey(row.field)))
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                }.layoutWeight(1).alignItems(HorizontalAlign.Start)
                Toggle({ type: ToggleType.Switch, isOn: row.on })
                  .selectedColor(Colors.action)
                  .enabled(!row.locked && !this.promptSlimSaving && !this.policySaving && this.model.connected && !this.model.demo)
                  .accessibilityText(tr(promptSlimLabelKey(row.field)))
                  .onChange((v:boolean) => {
                    if (!row.locked && v !== row.on) {
                      void this.savePromptSlim(row.field, v);
                    }
                  })
                  .id('settings.agent.orchestration.' + row.field)
              }.width('100%').constraintSize({minHeight:Tokens.controlBar})
            }, (row:PromptSlimRow) => 'orch.slim:' + row.field + ':' + String(row.on) + ':' + String(row.locked))
          }
          if (this.promptSlimError) {
            Text(this.promptSlimError)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
          }
        }.width('100%').padding({left:15,right:12,top:10,bottom:10}).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)

        if (this.page==='phone_agent_followup' && !this.model.demo) Column({space:Tokens.spaceXs}) {
          Row({space:8}) {
            Column({space:2}) {
              Text(tr('read_settings_manual_title'))
                .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
              Text(
                this.readSettingsUnsupported
                  ? tr('read_settings_manual_unsupported')
                  : (!this.readSettings.can_write ? tr('read_settings_manual_readonly') : tr('read_settings_manual_hint'))
              )
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            if (this.readSettingsLoading) {
              LoadingProgress().width(20).height(20)
            } else if (!this.readSettingsUnsupported) {
              Toggle({ type: ToggleType.Switch, isOn: this.readSettings.manual })
                .selectedColor(Colors.action)
                .enabled(this.readSettings.can_write && !this.readSettingsSaving && this.model.connected)
                .accessibilityText(tr('read_settings_manual_title'))
                .onChange((v:boolean) => {
                  if (v !== this.readSettings.manual) {
                    void this.saveManualMarkRead(v);
                  }
                })
                .id('settings.agent.manual_mark_read')
            }
          }.width('100%').constraintSize({minHeight:Tokens.controlBar})
          if (this.readSettingsError) {
            Text(this.readSettingsError)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
          }
        }.width('100%').padding({left:15,right:12,top:8,bottom:8}).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)

        if (this.page==='phone_agent_followup' && !this.model.demo) Column({space:Tokens.spaceXs}) {
          if (isAutopullIdleDirectionsSupported(this.form.data)) {
            Row({space:8}) {
              Column({space:2}) {
                Text(tr('model_led_setting_autopull_idle_directions'))
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                Text(tr('autonomy_autopull_hint'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              Toggle({ type: ToggleType.Switch, isOn: resolveAutopullIdleDirections(this.form.data) })
                .selectedColor(Colors.action)
                .enabled(!this.autopullSaving && this.canEdit() && this.model.connected)
                .accessibilityText(tr('model_led_setting_autopull_idle_directions'))
                .onChange((v:boolean) => {
                  if (v !== resolveAutopullIdleDirections(this.form.data)) {
                    void this.saveAutopullIdleDirections(v);
                  }
                })
                .id('settings.agent.autopull_idle_directions')
            }.width('100%').constraintSize({minHeight:Tokens.controlBar})
            this.separator()
          }
          Row({space:8}) {
            Column({space:2}) {
              Text(tr('autonomy_audit_title'))
                .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
              Text(tr('autonomy_audit_entry_hint'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            Button(tr('disclosure_details'), { type: ButtonType.Capsule })
              .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .accessibilityText(tr('autonomy_audit_title'))
              .enabled(this.model.connected && !this.model.demo)
              .onClick(() => {
                Haptics.selection();
                this.autonomyAuditOpen = true;
              })
              .id('settings.agent.autonomy.audit')
          }.width('100%').constraintSize({minHeight:Tokens.controlBar})
          if (this.autopullError) {
            Text(this.autopullError)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
          }
        }.width('100%').padding({left:15,right:12,top:8,bottom:8}).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)

        if (this.page === 'phone_agent_followup' && typeof this.form.data['delivery_gate'] === 'string') {
          Column({ space: Tokens.spaceS }) {
            Row({ space: 8 }) {
              Column({ space: 2 }) {
                Text(tr('delivery_gate'))
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                Text(tr('delivery_gate_hint'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }
              .layoutWeight(1)
              .alignItems(HorizontalAlign.Start)

              Select(this.deliveryGateSelectItems())
                .attributeModifier(SelectStyles.inline)
                .selected(Math.max(0, DELIVERY_GATE_MODES.indexOf(this.currentDeliveryGate())))
                .value(tr(deliveryGateLabelKey(this.currentDeliveryGate())))
                .enabled(!this.deliveryGateSaving && (this.model.connected || this.model.demo))
                .onSelect((index: number) => {
                  const chosen = DELIVERY_GATE_MODES[index];
                  if (chosen) void this.saveDeliveryGate(chosen);
                })
                .id('settings.agent.delivery_gate')
            }
            .width('100%')
            .constraintSize({ minHeight: Tokens.controlBar })

            if (this.deliveryGateError) {
              Text(this.deliveryGateError)
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger)
                .width('100%')
                .id('settings.agent.delivery_gate.error')
            }

            DeliveryGateAuthStatusNotice({
              deliveryGate: this.currentDeliveryGate(),
              authStatus: this.effectiveGitHubAuthStatus(),
              compact: this.environment.isCompactSlab
            })
          }
          .width('100%')
          .padding({ left: 15, right: 12, top: 8, bottom: 8 })
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .id('settings.agent.delivery_gate.card')
        }

        if (this.page === 'phone_agent_followup' && (this.model.connected || this.model.demo)) {
          CollabGroupsStatusCard({
            model: this.model,
            compact: this.environment.isCompactSlab
          })
        }

        if (this.page === 'phone_agent_followup' && this.model.connected && !this.model.demo) {
          DiscoveredLaunchersSection({ model: this.model })
        }

        if (this.page==='phone_default_permissions' && this.model.connected && !this.model.demo) {
          AgentCommunicationScopesCard({
            model: this.model,
            elevated: false,
            managerOverride: this.activeManager()
          })
        }

        if (this.canEdit() && !this.options.length && !this.follow.length && this.page!=='phone_agent_folders' &&
            this.page!=='phone_agent_followup')
          Text(tr('empty'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary).width('100%')
      }.width('100%').alignItems(HorizontalAlign.Start).padding(PhoneStyle.page)
      }.width('100%').height('100%').align(Alignment.TopStart).backgroundColor(Colors.grouped).id('settings.agent.configuration')
      Column().width(0).height(0).bindSheet($$this.autonomousConfirmOpen, this.autonomousConfirmSheetBuilder(), {
        height: SheetSize.MEDIUM,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground
      })
      Column().width(0).height(0).bindSheet($$this.autonomyAuditOpen, this.autonomyAuditSheetBuilder(), {
        height: SheetSize.LARGE,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground
      })
    }.width('100%').height('100%')
  }
}
