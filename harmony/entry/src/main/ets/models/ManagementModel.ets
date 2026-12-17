import { sessionModeAvailable, sessionModelLauncher, sessionModeSettingsPage } from './SessionModes';
import { supportedInterfaceLocale } from '../core/ClientLocale';
import { ClientModel } from './ClientModel';
import { ResourceRow, Wire } from './Wire';
import { normalizeScheduleTags, sameScheduleTags, scheduleTagError } from '../core/ScheduleTags';
import { extractScheduledRunRecords, resolveScheduledRunChatTarget } from '../core/ScheduledRunOutcomes';
import type { ScheduledRunChatTarget, ScheduledRunRecord } from '../core/ScheduledRunOutcomes';
import { HttpFailure } from '../platform/HubTransport';
import {
  buildScheduleTaskPayload,
  findScheduleTemplate,
  SCHEDULE_REPEAT_MODES,
  validateCronExpression
} from '../core/ScheduleTemplates';
import { bindingPermission, purposePermissionChoices } from '../core/PhoneSettingsPermissions';
import { buildServiceTierPayload, speedOptionsForSession, speedUnavailableReason } from '../core/ModelSpeed';
import type { HarmonySettingsConflict } from '../core/IntegrationsV2';
import {
  buildChannelPutBody,
  buildExtensionConfigPutBody,
  INTEGRATIONS_MANAGER_HEADER,
  parseSettingsMovedConflict
} from '../core/IntegrationsV2';

function segment(value: string): string { return encodeURIComponent(value); }

export class PurposeDraft {
  provider: string = '';
  model: string = '';
  effort: string = '';
  permissionMode: string = '';
  constructor(provider: string = '', model: string = '', effort: string = '', permissionMode: string = '') {
    this.provider = provider; this.model = model; this.effort = effort; this.permissionMode = permissionMode;
  }
}

function jsonNull(): Object { return Wire.parse('{"value":null}')['value']; }

export class ManagementRow {
  scheduleTags: string[] = [];
  id: string = '';
  title: string = '';
  detail: string = '';
  raw: Record<string, Object> = {};
  group: string = '';
  manager: string = '';
  forgetEpoch: number = -1;
  scope: string = '';
  connectionGeneration: number = -1;
  constructor(id: string = '', title: string = '', detail: string = '', raw: Record<string, Object> = {}) {
    this.id = id; this.title = title; this.detail = detail; this.raw = raw;
  }
}

interface ScheduleOwnerLease {
  group: string;
  manager: string;
  forgetEpoch: number;
  scope: string;
  connectionGeneration: number;
}

export function defaultSchedulePush(repeat: string): string {
  return repeat === 'once' ? '' : 'asked';
}

@ObservedV2
export class ScheduleDraft {
  @Trace id: string = '';
  @Trace title: string = '';
  @Trace prompt: string = '';
  @Trace repeat: string = 'once';
  @Trace at: string = '';
  @Trace time: string = '';
  @Trace weekdays: string = '';
  @Trace everyMinutes: string = '60';
  @Trace cron: string = '';
  @Trace cronText: string = '';
  @Trace enabled: boolean = true;
  @Trace sessionId: string = '';
  @Trace permissionMode: string = '';
  @Trace push: string = '';
  @Trace tags: string[] = [];
  @Trace tagInput: string = '';
  readonly originalTags: string[];
  constructor(row: Record<string, Object> = {}) {
    this.id = Wire.text(row, 'id'); this.title = Wire.text(row, 'title'); this.prompt = Wire.text(row, 'prompt');
    this.repeat = Wire.text(row, 'repeat', 'once'); this.at = Wire.text(row, 'at'); this.time = Wire.text(row, 'time');
    const weekdays = row['weekdays'];
    this.weekdays = Array.isArray(weekdays) ? (weekdays as Object[]).map((value: Object) => String(value)).join(',') : '';
    this.everyMinutes = String(Wire.number(row, 'every_minutes', 60));
    this.cron = Wire.text(row, 'cron');
    this.cronText = Wire.text(row, 'cron_text');
    this.enabled = Wire.bool(row, 'enabled', true);
    this.sessionId = Wire.text(row, 'session_id');
    this.permissionMode = Wire.text(row, 'permission_mode');
    this.push = this.id || row['push'] !== undefined ? Wire.text(row, 'push') : defaultSchedulePush(this.repeat);
    this.originalTags = normalizeScheduleTags(Wire.strings(row, 'tags'));
    this.tags = this.originalTags.slice();
  }

  // Saving includes the last typed label even if the user did not tap Add.
  pendingTags(): string[] {
    return normalizeScheduleTags(this.tags.concat([this.tagInput]));
  }

  tagError(): string { return scheduleTagError(this.pendingTags()); }

  addTag(): void {
    if (this.tagError()) return;
    this.tags = this.pendingTags();
    this.tagInput = '';
  }

  removeTag(tag: string): void {
    this.tags = this.tags.filter((item: string) => item !== tag);
  }
}

@ObservedV2
export class ManagementInput {
  @Trace key: string = '';
  @Trace label: string = '';
  @Trace placeholder: string = '';
  @Trace value: string = '';
  @Trace secret: boolean = false;
  @Trace kind: string = 'text';
  @Trace options: string[] = [];
  @Trace description: string = '';
  @Trace required: boolean = false;
  @Trace set: boolean = false;
  @Trace useReference: boolean = false;
  @Trace referenceProvider: string = '';
  @Trace referenceProviderName: string = '';
  @Trace referenceTitle: string = '';
  @Trace referenceUri: string = '';
  constructor(key: string = '', label: string = '', placeholder: string = '', secret: boolean = false, value: string = '') {
    this.key = key; this.label = label; this.placeholder = placeholder; this.secret = secret; this.value = value;
  }
}

@ObservedV2
export class ManagementModel {
  @Trace page: string = '';
  @Trace loading: boolean = false;
  @Trace saving: boolean = false;
  @Trace error: string = '';
  @Trace rows: ManagementRow[] = [];
  @Trace data: Record<string, Object> = {};
  @Trace selectedId: string = '';
  @Trace purpose: Record<string, Object> = {};
  @Trace providers: Record<string, Object>[] = [];
  @Trace catalogPurposes: Record<string, Object>[] = [];
  @Trace purposeDraft: PurposeDraft = new PurposeDraft();
  @Trace purposeConflict:boolean=false;
  @Trace providerModels: Record<string, Object>[] = [];
  @Trace pairing: Record<string, Object> = {};
  @Trace catalogRows: ManagementRow[] = [];
  @Trace catalogMarkets: Record<string, Object>[] = [];
  @Trace catalogMarket: string = '';
  @Trace catalogQuery: string = '';
  @Trace catalogSelectedId: string = '';
  @Trace catalogSelectedMarket: string = '';
  @Trace preview: Record<string, Object> = {};
  @Trace operation: Record<string, Object> = {};
  @Trace extensionDetail: Record<string, Object> = {};
  @Trace extensionDetailMissing: boolean = false;
  @Trace extensionRevision: string = '';
  @Trace extensionConfigConflict: HarmonySettingsConflict | undefined = undefined;
  @Trace extensionConfigFields: ManagementInput[] = [];
  @Trace extensionSecretFields: ManagementInput[] = [];
  @Trace extensionSecretUsers: Record<string, Object>[] = [];
  @Trace extensionHandoffRules: Record<string, Object>[] = [];
  @Trace extensionSchemaSupported: boolean = true;
  @Trace auth: Record<string, Object> = {};
  @Trace authPrompt: Record<string, Object> = {};
  @Trace authFields: ManagementInput[] = [];
  @Trace connectorPrompt: Record<string, Object> = {};
  @Trace connectorFields: ManagementInput[] = [];
  @Trace channelDetail: Record<string, Object> = {};
  @Trace channelRevision: string = '';
  @Trace channelConflict: HarmonySettingsConflict | undefined = undefined;
  @Trace channelPrompt: Record<string, Object> = {};
  @Trace channelFields: ManagementInput[] = [];
  private pendingChannelPatch: Record<string, Object> | undefined = undefined;
  @Trace scheduleDraft: ScheduleDraft = new ScheduleDraft();
  @Trace scheduleTag: string = '';
  @Trace scheduleTagOptions: string[] = [];
  @Trace scheduleRuns: ManagementRow[] = [];
  @Trace lastRunReceipt: Record<string, Object> = {};
  @Trace triageUnsupported: boolean = false;
  private generation: number = 0;
  private clientGeneration: number = -1;
  private modelsRequest: number = 0;
  private scope: string = '';
  private selectedTarget: string = '';
  private owner: string = '';
  private group: string = '';
  private ownerForgetEpoch: number = 0;
  private receiptGroup: string = '';
  private receiptManager: string = '';
  private receiptForgetEpoch: number = -1;
  private receiptTitle: string = '';
  private scheduleDraftLease: ScheduleOwnerLease | undefined;
  private schedulePushTouched: boolean = false;
  private scheduleOriginalPush: string = '';
  private connectorDetailRevision: number = 0;
  private connectorRefreshing: boolean = false;

  private admission: (() => boolean) | undefined;
  setAdmission(admit: () => boolean): void { this.admission = admit; }
  private active(model: ClientModel, generation: number, scope: string, target: string = ''): boolean {
    return (!this.admission || this.admission()) && model.owns(this.clientGeneration, scope) && this.generation === generation && this.scope === scope &&
      (!target || model.target() === target);
  }

  private scheduleForgetEpoch(model: ClientModel, group: string): number {
    return model.forgottenProfile === group ? model.forgottenEpoch : 0;
  }

  private captureScheduleLease(): ScheduleOwnerLease | undefined {
    if (this.page !== 'schedules' || !this.group || !this.scope) return undefined;
    return { group: this.group, manager: this.owner, forgetEpoch: this.ownerForgetEpoch, scope: this.scope,
      connectionGeneration: this.clientGeneration };
  }

  private scheduleDraftLeaseMatchesLoaded(): boolean {
    const lease = this.scheduleDraftLease;
    return !!lease && this.page === 'schedules' && lease.group === this.group && lease.manager === this.owner &&
      lease.forgetEpoch === this.ownerForgetEpoch && lease.scope === this.scope && lease.connectionGeneration === this.clientGeneration;
  }

  private scheduleDraftCurrent(model: ClientModel): boolean {
    const lease = this.scheduleDraftLease;
    return this.scheduleDraftLeaseMatchesLoaded() && !!lease && this.active(model, this.generation, this.scope) &&
      lease.group === model.profile.id && lease.manager === model.profile.manager &&
      lease.forgetEpoch === this.scheduleForgetEpoch(model, lease.group) && lease.scope === model.scope() &&
      lease.connectionGeneration === model.connectionGeneration();
  }

  private scheduleDraftTaskIdentityCurrent(): boolean {
    const lease = this.scheduleDraftLease, id = this.scheduleDraft.id;
    if (!id) return true;
    return !!lease && this.scheduleDraftLeaseMatchesLoaded() && this.rows.some((row: ManagementRow) => row.id === id &&
      row.group === lease.group && row.manager === lease.manager && row.forgetEpoch === lease.forgetEpoch &&
      row.scope === lease.scope && row.connectionGeneration === lease.connectionGeneration);
  }

  private scheduleTaskRowCurrent(model: ClientModel, row: ManagementRow): boolean {
    return this.page === 'schedules' && this.rows.includes(row) && row.group === this.group && row.manager === this.owner &&
      row.forgetEpoch === this.ownerForgetEpoch && row.scope === this.scope && row.connectionGeneration === this.clientGeneration &&
      row.connectionGeneration === model.connectionGeneration() && this.scope === model.scope() &&
      this.group === model.profile.id && this.owner === model.profile.manager &&
      this.ownerForgetEpoch === this.scheduleForgetEpoch(model, this.group) && this.active(model, this.generation, this.scope);
  }

  /** Keep the native page lease through the durable journal's final dispatch boundary. */
  private async call(model: ClientModel, path: string, method: string = 'GET', body: Record<string, Object> = {},
    operation: string = '', admit?: () => boolean, completedAsAck: boolean = false): Promise<Record<string, Object>> {
    const manager = (model.profile.manager || model.rosterDefaultId || '').trim();
    const language = (model.language || '').trim();
    let extraHeaders: Record<string, string> | undefined = undefined;
    if (manager) {
      extraHeaders = {};
      extraHeaders[INTEGRATIONS_MANAGER_HEADER] = manager;
    }
    if (language && language !== 'default') {
      if (!extraHeaders) extraHeaders = {};
      extraHeaders['Accept-Language'] = supportedInterfaceLocale(language);
    }
    if (method === 'GET') return model.repo().call(path, method, body, operation, admit, completedAsAck, undefined, false, undefined, extraHeaders);
    const generation = this.generation, scope = this.scope, owner = this.owner, page = this.page,
      selected = this.selectedId, target = this.selectedTarget, connection = model.connectionGeneration();
    const captured = Wire.parse(JSON.stringify(body));
    return model.repo().call(path, method, captured, operation, (): boolean =>
      this.active(model, generation, scope) && this.page === page && this.owner === owner && model.profile.manager === owner &&
      this.selectedId === selected && this.selectedTarget === target && model.connectionGeneration() === connection && (!admit || admit()),
      completedAsAck, undefined, false, undefined, extraHeaders);
  }

  private async reloadConnectors(model: ClientModel): Promise<void> {
    const id = this.selectedId, scope = this.scope, owner = this.owner, generation = this.generation;
    await this.load('connectors', model);
    if (!id || this.generation !== generation + 1 || !this.active(model, this.generation, scope) || this.owner !== owner) return;
    const row = this.rows.find((item: ManagementRow) => item.id === id);
    if (row) this.openConnector(row);
    else if (!this.error) this.error = 'not_found';
  }

  private async reloadExtensions(model: ClientModel): Promise<void> {
    const id = this.selectedId, scope = this.scope, owner = this.owner, generation = this.generation;
    await this.load('extensions', model);
    if (!id || this.generation !== generation + 1 || !this.active(model, this.generation, scope) || this.owner !== owner) return;
    const row = this.rows.find((item: ManagementRow) => item.id === id);
    if (row) await this.openExtension(model, row);
    else if (!this.error) this.extensionDetailMissing = true;
  }

  private async read(path: string, model: ClientModel): Promise<Record<string, Object>> {
    return this.call(model, path);
  }

  private fail(error: Error): void {
    if (error instanceof HttpFailure) {
      if (!error.userMessage && ['no_rule', 'invalid_secret', 'secret_handoff_elsewhere', 'secret_run_env_elsewhere'].includes(error.code)) {
        this.error = error.code;
        return;
      }
      this.error = error.resultPending ? 'pending' : error.userMessage ? error.userMessage : error.resultUnknown ? 'result_unknown' : error.status === 404 ? 'unsupported' :
        error.status === 409 || error.status === 410 ? 'request_updated' : 'failed';
    } else this.error = 'failed';
  }

  modelCategories():Record<string,Object>[] {
    return this.catalogPurposes.filter((row:Record<string,Object>)=>Array.isArray(row['uses']));
  }

  modelCatalogRows():Record<string,Object>[] {
    const categories=this.modelCategories();
    const independent=this.catalogPurposes.filter((row:Record<string,Object>):boolean=>{
      const category=Wire.text(row,'category_id');
      return !Array.isArray(row['uses']) && !!category && category!==Wire.text(row,'id') &&
        Wire.strings(row,'fields').some((field:string)=>['provider','model','effort','runtime','permission_mode'].includes(field));
    });
    if (categories.length) return categories.concat(independent);
    // Hubs without category metadata advertised a flat catalog. Keep those concrete uses reachable.
    return this.catalogPurposes.filter((row:Record<string,Object>)=>!Wire.text(row,'category_id') && Wire.text(row,'id')!=='inbox.agent');
  }

  async load(page: string, model: ClientModel, purposeID: string = ''): Promise<void> {
    const group = model.profile.id, owner = model.profile.manager, forgetEpoch = this.scheduleForgetEpoch(model, model.profile.id),
      scope = model.scope(), draftLease = this.scheduleDraftLease;
    const keepScheduleReceipt = page === 'schedules' && this.page === 'schedules' && this.group === group &&
      this.owner === owner && this.ownerForgetEpoch === forgetEpoch && this.scope === scope;
    const keepScheduleDraft = page === 'schedules' && this.page === 'schedules' && this.group === group &&
      this.owner === owner && this.ownerForgetEpoch === forgetEpoch && this.scope === scope && !!draftLease &&
      draftLease.group === group && draftLease.manager === owner && draftLease.forgetEpoch === forgetEpoch &&
      draftLease.scope === scope && draftLease.connectionGeneration === model.connectionGeneration();
    if (!keepScheduleReceipt) {
      this.clearScheduleReceipt();
      this.scheduleTag = '';
    }
    this.scheduleTagOptions = [];
    if (!keepScheduleDraft) { this.scheduleDraft = new ScheduleDraft(); this.scheduleDraftLease = undefined; this.schedulePushTouched = false; this.scheduleOriginalPush = ''; }
    const generation = ++this.generation;
    this.connectorDetailRevision++;
    this.clientGeneration = model.connectionGeneration();
    this.page = page; this.scope = scope; this.group = group; this.owner = owner; this.ownerForgetEpoch = forgetEpoch;
    const modePage = ['session_permissions', 'session_effort', 'session_model', 'session_speed'].includes(page);
    const target = modePage ? model.target() : '';
    this.selectedTarget = target;
    this.error = ''; this.loading = true; this.saving = false; this.rows = []; this.data = {}; this.purpose = {}; this.providers = [];
    this.catalogPurposes = []; this.providerModels = []; this.selectedId = '';
    this.catalogRows = []; this.catalogMarkets = []; this.preview = {}; this.operation = {}; this.extensionDetail = {}; this.extensionDetailMissing = false;
    this.extensionRevision = ''; this.extensionConfigConflict = undefined;
    this.extensionConfigFields = []; this.extensionSecretFields = []; this.extensionSecretUsers = []; this.extensionHandoffRules = []; this.auth = {}; this.authPrompt = {}; this.authFields = [];
    this.extensionSchemaSupported = true;
    this.connectorPrompt = {}; this.connectorFields = []; this.channelDetail = {}; this.channelRevision = ''; this.channelConflict = undefined; this.pendingChannelPatch = undefined; this.channelPrompt = {}; this.channelFields = [];
    this.scheduleRuns = []; this.triageUnsupported = false;
    try {
      if (page === 'appearance' || page === 'notifications' || page === 'urgent_calls' || page === 'translation' || page === 'privacy' || page === 'diagnostics' || page === 'phone') return;
      if (['models','models_catalog','model_purpose'].includes(page)) {
        const catalog = await this.read('/api/v1/model-config', model);
        if (!this.active(model, generation, scope)) return;
        this.data = catalog;
        this.catalogPurposes = Wire.rows(catalog, 'purposes');
        this.providers = Wire.rows(catalog, 'providers');
        if (page==='models_catalog') return;
        if (page==='model_purpose') {
          const target=this.modelCatalogRows().find((row:Record<string,Object>)=>!!purposeID && Wire.text(row,'id')===purposeID);
          if (target) {
            await this.loadPurpose(model,target,generation,scope);
          } else if (purposeID.startsWith('plugin.')) {
            try {
              await this.loadPurpose(model,Wire.payload(['id'],[purposeID]),generation,scope);
            } catch (purposeErr) {
              if (!this.active(model, generation, scope)) return;
              if (purposeErr instanceof HttpFailure && purposeErr.status === 404) this.error='no_capability';
              else throw purposeErr as Error;
            }
          } else {
            this.error='no_capability';
          }
          return;
        }
        const preferred = 'assistant';
        const selected = this.catalogPurposes.find((row: Record<string, Object>) => Wire.text(row, 'id') === (this.selectedId || preferred)) || this.catalogPurposes[0];
        if (selected) await this.loadPurpose(model, selected, generation, scope);
      } else if (modePage) {
        const row = model.selected;
        this.data = row.data();
        this.selectedId = row.session || row.id;
        if (page === 'session_model' && this.canEditSessionMode(model, 'model')) {
          const launcher = sessionModelLauncher(this.data);
          const catalog = await this.read('/api/v1/machines/' + segment(row.machine) + '/launchers/' + segment(launcher) + '/models', model);
          if (!this.active(model, generation, scope, target) || !this.canEditSessionMode(model, 'model') ||
            sessionModelLauncher(model.selected.data()) !== launcher) return;
          if (!Wire.text(catalog, 'locked')) this.providerModels = Wire.rows(catalog, 'models').filter((item: Record<string, Object>) => !!Wire.text(item, 'id'));
        }
      } else if (page === 'machines') {
        const result = await this.read('/api/v1/machines', model);
        if (!this.active(model, generation, scope)) return;
        this.data = result; this.rows = Wire.rows(result, 'machines').map((item: Record<string, Object>) =>
          new ManagementRow(Wire.text(item, 'id'), Wire.text(item, 'name', Wire.text(item, 'id')),
            Wire.text(item, 'error', Wire.text(item, 'state')), item));
        if (!this.rows.some((row: ManagementRow) => row.id === this.selectedId)) this.selectedId = this.rows[0]?.id || '';
      } else if (page === 'schedules') {
        const result = await this.read('/api/v1/assistant/tasks', model);
        if (!this.active(model, generation, scope) || this.scheduleForgetEpoch(model, group) !== forgetEpoch) return;
        this.data = result; this.rows = Wire.rows(result, 'tasks').map((item: Record<string, Object>) => {
          const row = new ManagementRow(Wire.text(item, 'id'), Wire.text(item, 'title', Wire.text(item, 'id')),
            Wire.text(item, 'next_run'), item);
          row.group = group; row.manager = owner; row.forgetEpoch = forgetEpoch; row.scope = scope;
          row.connectionGeneration = this.clientGeneration;
          row.scheduleTags = normalizeScheduleTags(Wire.strings(item, 'tags'));
          return row;
        });
        const tags = new Set<string>();
        this.rows.forEach((row: ManagementRow) => row.scheduleTags.forEach((tag: string) => { tags.add(tag); }));
        this.scheduleTagOptions = Array.from(tags);
        if (this.scheduleTag && !tags.has(this.scheduleTag)) this.scheduleTag = '';
        if (this.scheduleDraft.id && !this.scheduleDraftTaskIdentityCurrent()) {
          this.scheduleDraft = new ScheduleDraft(); this.scheduleDraftLease = undefined; this.schedulePushTouched = false; this.scheduleOriginalPush = ''; this.selectedId = '';
        }
        try {
          const runs = await this.read('/api/v1/assistant/runs', model);
          if (!this.active(model, generation, scope) || this.scheduleForgetEpoch(model, group) !== forgetEpoch) return;
          this.scheduleRuns = extractScheduledRunRecords(runs).map((parsed: ScheduledRunRecord) => {
            const row = new ManagementRow(
              parsed.id,
              parsed.title || Wire.text(parsed.raw, 'kind'),
              parsed.phase,
              parsed.raw
            );
            row.group = group; row.manager = owner; row.forgetEpoch = forgetEpoch; row.scope = scope;
            return row;
          });
        } catch (_) { if (this.active(model, generation, scope)) this.scheduleRuns = []; }
      } else if (page === 'triage') {
        try {
          const result = await this.read('/api/v1/agents/triage', model);
          if (!this.active(model, generation, scope)) return;
          this.data = result;
          this.triageUnsupported = false;
        } catch (triageErr) {
          if (!this.active(model, generation, scope)) return;
          if (triageErr instanceof HttpFailure && triageErr.status === 404) {
            this.triageUnsupported = true;
            this.error = '';
            return;
          }
          throw triageErr as Error;
        }
        try {
          const catalog = await this.read('/api/v1/model-config', model);
          if (this.active(model, generation, scope)) {
            this.catalogPurposes = Wire.rows(catalog, 'purposes');
          }
        } catch (_) {
          // Optional model catalog lookup for Triage Model shortcut.
        }
      } else if (page === 'extensions') {
        const result = await this.read('/api/v1/extensions', model);
        if (!this.active(model, generation, scope)) return;
        this.data = result; this.rows = Wire.rows(result, 'extensions').map((item: Record<string, Object>) =>
          new ManagementRow(Wire.text(item, 'id'), Wire.text(item, 'name', Wire.text(item, 'id')),
            Wire.text(item, 'status'), item));
        if (model.features.includes('extension_operations')) {
          try {
            const operations = await this.read('/api/v1/extensions/-/operations', model);
            if (!this.active(model, generation, scope)) return;
            const latest = Wire.rows(operations, 'operations')[0];
            if (latest) { this.operation = latest; if (Wire.text(latest, 'state') === 'needs_consent') await this.refreshExtensionOperation(model, Wire.text(latest, 'id')); }
          } catch (_) { if (this.active(model, generation, scope)) this.operation = {}; }
        }
      } else if (page === 'connectors') {
        const result = await this.read('/api/v1/connectors?all=1', model);
        if (!this.active(model, generation, scope)) return;
        this.data = result; this.rows = Wire.rows(result, 'connectors').map((item: Record<string, Object>) =>
          new ManagementRow(Wire.text(item, 'id'), Wire.text(item, 'name', Wire.text(item, 'id')),
            Wire.text(item, 'status'), item));
      } else if (page === 'channels') {
        const result = await this.read('/api/v1/channels', model);
        if (!this.active(model, generation, scope)) return;
        this.data = result; this.rows = Wire.rows(result, 'channels').map((item: Record<string, Object>) =>
          new ManagementRow(Wire.text(item, 'id'), Wire.text(item, 'name', Wire.text(item, 'id')),
            Wire.text(item, 'status'), item));
      } else if (page === 'ledger') {
        const result = await this.read('/api/v1/connectors/sent?limit=50', model);
        if (!this.active(model, generation, scope)) return;
        this.data = result; this.rows = Wire.rows(result, 'items').map((item: Record<string, Object>) => {
          const target = Wire.object(item, 'target');
          return new ManagementRow(Wire.identifier(item, 'id'), Wire.text(item, 'connector'),
            Wire.text(target, 'to', Wire.text(target, 'subject', Wire.text(item, 'summary'))), item);
        });
      }
    } catch (error) { if (this.active(model, generation, scope, target)) this.fail(error as Error); }
    finally { if (this.active(model, generation, scope)) this.loading = false; }
  }

  private async loadPurpose(model: ClientModel, selected: Record<string, Object>, generation: number, scope: string): Promise<void> {
    const id = Wire.text(selected, 'id'); if (!id) return;
    const detail = await this.call(model, '/api/v1/model-config/purposes/' + segment(id));
    if (!this.active(model, generation, scope)) return;
    const purpose = Wire.object(detail, 'purpose');
    const receivedId=Wire.text(purpose,'id');
    if (receivedId && receivedId!==id) { this.purpose={};this.error='request_updated';return; }
    this.selectedId = id; this.purpose = purpose; this.providers = Wire.rows(detail, 'providers');
    this.purposeConflict=false;
    const binding=Wire.object(purpose,'override');
    this.purposeDraft = new PurposeDraft(Wire.text(binding,'provider'),Wire.text(binding,'model'),Wire.text(binding,'effort'),
      bindingPermission(id,Wire.text(binding,'permission_mode')));
    await this.loadPurposeModels(model, generation, scope);
  }

  async selectPurpose(model: ClientModel, id: string): Promise<void> {
    if (!this.active(model, this.generation, this.scope) || this.saving) return;
    const selected = this.catalogPurposes.find((item: Record<string, Object>) => Wire.text(item, 'id') === id);
    if (!selected) return;
    const generation = ++this.generation, scope = model.scope(); this.scope = scope;
    this.error = ''; this.loading = true; this.selectedId = id;
    try { await this.loadPurpose(model, selected, generation, scope); }
    catch (error) { if (this.active(model, generation, scope)) this.fail(error as Error); }
    finally { if (this.active(model, generation, scope)) this.loading = false; }
  }

  private supports(field: string): boolean {
    const fields = this.purpose['fields'];
    return Array.isArray(fields) ? (fields as Object[]).includes(field) : field === 'provider' || field === 'model';
  }

  draftValue(field: string): string {
    if (field === 'provider') return this.purposeDraft.provider;
    if (field === 'model') return this.purposeDraft.model;
    if (field === 'effort') return this.purposeDraft.effort;
    if (field === 'permission_mode') return this.purposeDraft.permissionMode;
    return '';
  }

  purposeChanged(): boolean {
    const override = Wire.object(this.purpose, 'override');
    return ['provider', 'model', 'effort'].some((field: string) => Wire.text(override, field) !== this.draftValue(field)) ||
      this.supports('permission_mode') && bindingPermission(this.selectedId,Wire.text(override,'permission_mode'))!==this.purposeDraft.permissionMode;
  }

  purposePermissionInEffect():string {
    if (Wire.text(this.purpose,'kind')!=='launcher') return '';
    if (this.selectedId==='inbox.agent') return bindingPermission(this.selectedId,Wire.text(Wire.object(this.purpose,'override'),'permission_mode')) || 'default';
    return Wire.text(Wire.object(this.purpose,'effective'),'permission_mode');
  }

  permissionChoices():string[] {
    const id=this.purposeDraft.provider || Wire.text(Wire.object(this.purpose,'effective'),'provider');
    const provider=this.providers.find((row:Record<string,Object>)=>Wire.text(row,'id')===id) || {};
    return purposePermissionChoices(this.selectedId,this.supports('permission_mode'),id,Wire.text(provider,'agent'),Wire.strings(provider,'permission_modes'));
  }

  restoreInboxInheritance():void {
    if (this.selectedId!=='inbox.agent' || this.saving || !this.supports('permission_mode')) return;
    this.purposeDraft=new PurposeDraft();this.modelsRequest++;this.providerModels=[];
  }

  async loadPurposeModels(model: ClientModel, generation: number = this.generation, scope: string = this.scope): Promise<void> {
    if (!this.active(model, this.generation, this.scope)) return;
    const request = ++this.modelsRequest, purpose = this.selectedId;
    const providerId = this.purposeDraft.provider || Wire.text(Wire.object(this.purpose, 'effective'), 'provider');
    const provider = this.providers.find((item: Record<string, Object>) => Wire.text(item, 'id') === providerId);
    if (!provider || Wire.text(provider, 'kind', 'launcher') !== 'launcher' || !this.supports('model')) {
      this.providerModels = []; return;
    }
    const machine = Wire.text(this.purpose, 'machine_id');
    const path = '/api/v1/model-config/providers/' + segment(providerId) + '/models' + (machine ? '?machine=' + segment(machine) : '');
    try {
      const result = await this.read(path, model);
      if (!this.purposeModelsOwner(model, generation, scope, request, purpose, providerId, machine)) return;
      this.providerModels = Wire.rows(result, 'models');
    } catch (error) { if (this.purposeModelsOwner(model, generation, scope, request, purpose, providerId, machine)) { this.providerModels = []; this.fail(error as Error); } }
  }

  private purposeModelsOwner(model: ClientModel, generation: number, scope: string, request: number, purpose: string, provider: string, machine: string): boolean {
    return this.active(model, generation, scope) && this.modelsRequest === request && this.selectedId === purpose &&
      (this.purposeDraft.provider || Wire.text(Wire.object(this.purpose, 'effective'), 'provider')) === provider && Wire.text(this.purpose, 'machine_id') === machine;
  }

  changePurposeDraft(key: string, value: string): void {
    if (this.saving || !['provider', 'model', 'effort','permission_mode'].includes(key) || !this.supports(key)) return;
    if (key==='permission_mode' && value && !this.permissionChoices().includes(value)) return;
    const next = new PurposeDraft(this.purposeDraft.provider, this.purposeDraft.model, this.purposeDraft.effort,this.purposeDraft.permissionMode);
    if (key === 'provider' && value !== next.provider) { next.model = ''; next.effort = ''; next.permissionMode=''; }
    if (key === 'provider') next.provider = value;
    if (key === 'model') next.model = value;
    if (key === 'effort') next.effort = value;
    if (key === 'permission_mode') next.permissionMode=value;
    this.purposeDraft = next;
    if (key === 'provider') { this.modelsRequest++; this.providerModels = []; }
  }

  async savePurpose(model: ClientModel): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    if (!this.selectedId || !Object.keys(this.purpose).length || this.saving || this.purposeConflict) return false;
    const generation = this.generation, scope = this.scope, id = this.selectedId, purpose = this.purpose;
    const patchKeys: string[] = ['revision'];
    const patchValues: Object[] = [purpose['revision']];
    for (const key of ['provider', 'model', 'effort','permission_mode']) {
      if (!this.supports(key)) continue;
      patchKeys.push(key);
      const value = this.draftValue(key); patchValues.push(value ? value : jsonNull());
    }
    const body = Wire.payload(patchKeys, patchValues);
    this.saving = true; this.error = '';
    try {
      await this.call(model, '/api/v1/model-config/purposes/' + segment(id), 'PATCH', body);
      if (!this.active(model, generation, scope)) return false;
      this.saving = false;
      await this.selectPurpose(model, id);
      return this.active(model, this.generation, scope) && !this.error;
    } catch (error) {
      if (this.active(model,generation,scope)) { this.purposeConflict=error instanceof HttpFailure && error.status===409;this.fail(error as Error); }
      return false;
    }
    finally { if (this.active(model, generation, scope)) this.saving = false; }
  }

  canEditSessionMode(model: ClientModel, field: string): boolean {
    const row = model.selected;
    const sid = row.session || row.id;
    return model.connected && (!model.demo || field === 'service_tier') && this.page === sessionModeSettingsPage(field) &&
      this.selectedTarget === model.target(row) && this.selectedId === sid && this.active(model, this.generation, this.scope, this.selectedTarget) &&
      (!row.group || row.group === model.profile.id) && (!row.manager || row.manager === model.profile.manager) &&
      sessionModeAvailable(row, field);
  }

  private sessionModeChoice(model: ClientModel, field: string, value: string): boolean {
    if (!value || !this.canEditSessionMode(model, field)) return false;
    const data = model.selected.data();
    if (field === 'service_tier') return speedOptionsForSession(data).some((opt) => opt.id === value) && !speedUnavailableReason(data);
    if (field === 'model') return sessionModelLauncher(data) === sessionModelLauncher(this.data) &&
      this.providerModels.some((item: Record<string, Object>) => Wire.text(item, 'id') === value);
    if (field === 'effort') return Wire.strings(data, 'efforts').includes(value);
    return ['default', 'acceptEdits', 'plan', 'auto'].includes(value) || value === 'bypassPermissions' && Wire.bool(data, 'bypass_available');
  }

  async saveMode(model: ClientModel, field: string, value: string): Promise<boolean> {
    if (this.saving || this.loading || !this.sessionModeChoice(model, field, value)) return false;
    const row = model.selected, generation = this.generation, scope = model.scope(), target = model.target(row);
    const sid = row.session || row.id;
    if (Wire.text(row.data(), field) === value) return false;
    this.saving = true; this.error = '';
    try {
      const body = field === 'service_tier' ? buildServiceTierPayload(value) : Wire.payload([field], [value]);
      await this.call(model, '/api/v1/sessions/' + segment(row.machine) + '/' + segment(sid) + '/modes', 'POST', body, '',
        (): boolean => this.active(model, generation, scope, target) && this.sessionModeChoice(model, field, value));
      if (!this.active(model, generation, scope, target)) return false;
      await model.refresh();
      return this.active(model, generation, scope, target);
    } catch (error) { if (this.active(model, generation, scope, target)) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope)) this.saving = false; }
  }

  async setTriage(model: ClientModel, switches: Record<string, Object>): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    if (this.saving || this.page !== 'triage' || this.triageUnsupported || Object.keys(this.data).length === 0) return false;
    const generation = this.generation, scope = this.scope;
    const before = this.data;
    this.data = switches;
    this.saving = true;
    this.error = '';
    try {
      const result = await this.call(model, '/api/v1/agents/triage', 'PUT', switches);
      if (!this.active(model, generation, scope)) return false;
      this.data = result;
      return true;
    } catch (error) {
      if (this.active(model, generation, scope)) {
        this.data = before;
        this.fail(error as Error);
      }
      return false;
    } finally {
      if (this.active(model, generation, scope)) this.saving = false;
    }
  }

  selectScheduleTag(tag: string): void {
    if (this.page === 'schedules' && (!tag || this.scheduleTagOptions.includes(tag))) this.scheduleTag = tag;
  }

  matchesScheduleTag(row: ManagementRow): boolean {
    return !this.scheduleTag || row.scheduleTags.includes(this.scheduleTag);
  }

  async setScheduleEnabled(model: ClientModel, row: ManagementRow, enabled: boolean): Promise<boolean> {
    if (!this.scheduleTaskRowCurrent(model, row)) return false;
    const generation = this.generation, scope = this.scope, owner = model.profile.manager, id = row.id;
    if (!this.taskId(id) || this.saving) return false;
    const draft = new ScheduleDraft(row.raw); draft.enabled = enabled;
    const weekdays = draft.repeat === 'cron' ? [] : this.scheduleWeekdays(draft.weekdays);
    if (weekdays === undefined) return false;
    const body = buildScheduleTaskPayload({
      id,
      title: draft.title,
      prompt: draft.prompt,
      repeat: draft.repeat,
      at: draft.at,
      time: draft.time,
      weekdays,
      everyMinutes: draft.repeat === 'interval' ? Wire.number(row.raw, 'every_minutes') : 0,
      cron: draft.cron,
      enabled,
      sessionId: draft.sessionId,
      permissionMode: draft.permissionMode,
      includePush: false,
      push: ''
    });
    this.saving = true; this.error = '';
    try {
      await this.call(model, '/api/v1/assistant/tasks/' + segment(id), 'PUT', body);
      if (!this.active(model, generation, scope) || model.profile.manager !== owner || !this.scheduleTaskRowCurrent(model, row)) return false;
      this.saving = false;
      await this.load('schedules', model); return this.error === '';
    } catch (error) { if (this.active(model, generation, scope) && model.profile.manager === owner) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope) && model.profile.manager === owner) this.saving = false; }
  }

  beginSchedule(row?: ManagementRow): void {
    this.error = '';
    const lease = this.captureScheduleLease();
    const currentRow = !row || this.rows.includes(row) && row.group === this.group && row.manager === this.owner &&
      row.forgetEpoch === this.ownerForgetEpoch && row.scope === this.scope && row.connectionGeneration === this.clientGeneration;
    if (!lease || !currentRow) {
      this.selectedId = ''; this.scheduleDraft = new ScheduleDraft(); this.scheduleDraftLease = undefined;
      this.schedulePushTouched = false; this.scheduleOriginalPush = '';
      return;
    }
    this.selectedId = row?.id || '';
    this.scheduleDraft = new ScheduleDraft(row?.raw || {});
    this.scheduleDraftLease = lease;
    this.schedulePushTouched = false;
    this.scheduleOriginalPush = row ? Wire.text(row.raw, 'push') : '';
  }

  /** Apply a native template to the editable draft only; saving remains an explicit user action. */
  applyScheduleTemplate(id: string, title: string, prompt: string): boolean {
    if (!this.scheduleDraftLeaseMatchesLoaded() || this.saving || this.scheduleDraft.id) return false;
    const template = findScheduleTemplate(id);
    if (!template || !title.trim() || !prompt.trim()) return false;
    const draft = new ScheduleDraft();
    draft.title = title; draft.prompt = prompt; draft.repeat = template.repeat; draft.at = '';
    draft.time = template.time; draft.weekdays = template.weekdays.join(','); draft.everyMinutes = String(template.everyMinutes);
    draft.cron = template.cron || '';
    draft.push = defaultSchedulePush(template.repeat);
    this.scheduleDraft = draft; this.schedulePushTouched = false; this.scheduleOriginalPush = ''; this.selectedId = ''; this.error = '';
    return true;
  }

  /** Discard the unsubmitted native schedule draft without contacting the hub. */
  cancelSchedule(): boolean {
    if (this.page !== 'schedules' || this.saving) return false;
    this.scheduleDraft = new ScheduleDraft(); this.scheduleDraftLease = undefined; this.schedulePushTouched = false;
    this.scheduleOriginalPush = ''; this.selectedId = ''; this.error = '';
    return true;
  }

  changeSchedule(field: string, value: string | boolean): void {
    const draft = this.scheduleDraft;
    if (field === 'title' && typeof value === 'string') draft.title = value;
    else if (field === 'prompt' && typeof value === 'string') draft.prompt = value;
    else if (field === 'tagInput' && typeof value === 'string' && !this.saving) draft.tagInput = value;
    else if (field === 'repeat' && typeof value === 'string' && (SCHEDULE_REPEAT_MODES as readonly string[]).includes(value)) {
      draft.repeat = value;
      if (value === 'cron' && !draft.cron.trim()) {
        draft.cron = '0 9 * * 1-5';
      }
      if (!draft.id && !this.schedulePushTouched) {
        draft.push = defaultSchedulePush(value);
        if (draft.push === 'asked') draft.sessionId = '';
      }
    }
    else if (field === 'push' && typeof value === 'string' && ['', 'asked'].includes(value)) {
      draft.push = value;
      if (value === 'asked') draft.sessionId = '';
      this.schedulePushTouched = true;
    }
    else if (field === 'at' && typeof value === 'string') draft.at = value;
    else if (field === 'time' && typeof value === 'string') draft.time = value;
    else if (field === 'weekdays' && typeof value === 'string') draft.weekdays = value;
    else if (field === 'every_minutes' && typeof value === 'string') draft.everyMinutes = value;
    else if (field === 'cron' && typeof value === 'string') draft.cron = value;
    else if (field === 'enabled' && typeof value === 'boolean') draft.enabled = value;
  }

  private taskId(id: string): boolean { return !!id && !['.', '..'].includes(id) && !id.includes('/') && !id.includes('\\'); }

  private scheduleWeekdays(value: string): number[] | undefined {
    if (!value.trim()) return [];
    const parts = value.split(',').map((part: string) => part.trim());
    if (parts.some((part: string) => !/^[1-7]$/.test(part))) return undefined;
    const days = parts.map((part: string) => Number(part));
    return new Set(days).size === days.length ? days : undefined;
  }

  scheduleValid(): boolean {
    const draft = this.scheduleDraft;
    if (draft.tagError()) return false;
    if (!draft.title.trim() || !draft.prompt.trim() || !(SCHEDULE_REPEAT_MODES as readonly string[]).includes(draft.repeat)) return false;
    if (draft.id && !this.taskId(draft.id)) return false;
    if (draft.repeat === 'once' && (!draft.at.trim() || !Number.isFinite(Date.parse(draft.at)))) return false;
    if (draft.repeat === 'daily' && !/^([01]\d|2[0-3]):[0-5]\d$/.test(draft.time)) return false;
    if (draft.repeat === 'cron') {
      return validateCronExpression(draft.cron).valid;
    }
    if (this.scheduleWeekdays(draft.weekdays) === undefined) return false;
    const minutes = Number(draft.everyMinutes);
    return draft.repeat !== 'interval' || Number.isInteger(minutes) && minutes >= 1 && minutes <= 10080;
  }

  async saveSchedule(model: ClientModel): Promise<boolean> {
    if (!this.scheduleDraftCurrent(model)) return false;
    const generation = this.generation, scope = this.scope, lease = this.scheduleDraftLease;
    if (!lease) return false;
    const owner = lease.manager;
    const draft = this.scheduleDraft, id = draft.id;
    if (this.page !== 'schedules' || this.scope !== scope || this.owner !== owner || this.saving || !this.scheduleValid() ||
      !this.scheduleDraftTaskIdentityCurrent() ||
      id && !this.taskId(id)) return false;
    if (draft.repeat === 'once' && (!draft.at.trim() || !Number.isFinite(Date.parse(draft.at)))) return false;
    if (draft.repeat === 'daily' && !/^([01]\d|2[0-3]):[0-5]\d$/.test(draft.time)) return false;
    if (draft.repeat === 'cron' && !validateCronExpression(draft.cron).valid) return false;
    const weekdays = draft.repeat === 'cron' ? [] : this.scheduleWeekdays(draft.weekdays);
    if (weekdays === undefined) return false;
    const minutes = Number(draft.everyMinutes);
    if (draft.repeat === 'interval' && (!Number.isInteger(minutes) || minutes < 1 || minutes > 10080)) return false;
    const includePush = id ? draft.push !== this.scheduleOriginalPush : draft.repeat !== 'once' || draft.push !== '';
    const body = buildScheduleTaskPayload({
      id,
      title: draft.title,
      prompt: draft.prompt,
      repeat: draft.repeat,
      at: draft.at,
      time: draft.time,
      weekdays,
      everyMinutes: minutes,
      cron: draft.cron,
      enabled: draft.enabled,
      sessionId: draft.sessionId,
      permissionMode: draft.permissionMode,
      includePush,
      push: draft.push
    });
    const tags = draft.pendingTags();
    // Omission preserves labels on unrelated edits, while [] is an explicit clear.
    if (!sameScheduleTags(tags, draft.originalTags)) {
      const latest = id ? this.rows.find((row: ManagementRow) => row.id === id) : undefined;
      if (latest && !sameScheduleTags(latest.scheduleTags, draft.originalTags) &&
        !sameScheduleTags(latest.scheduleTags, tags)) {
        this.error = 'schedule_tags_changed';
        return false;
      }
      body['tags'] = tags;
    }
    const path = '/api/v1/assistant/tasks' + (id ? '/' + segment(id) : '');
    this.saving = true; this.error = '';
    try {
      await this.call(model, path, id ? 'PUT' : 'POST', body);
      if (!this.active(model, generation, scope) || !this.scheduleDraftCurrent(model) || model.profile.manager !== owner) return false;
      this.saving = false;
      await this.load('schedules', model);
      return this.error === '';
    } catch (error) { if (this.active(model, generation, scope) && model.profile.manager === owner) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope) && model.profile.manager === owner) this.saving = false; }
  }

  schedulePushVisible(model: ClientModel): boolean {
    return this.modelHasTaskPush(model) || this.scheduleOriginalPush === 'asked';
  }

  private modelHasTaskPush(model: ClientModel): boolean { return model.features.includes('task_push'); }

  async deleteSchedule(model: ClientModel, row: ManagementRow): Promise<boolean> {
    if (!this.scheduleTaskRowCurrent(model, row)) return false;
    const generation = this.generation, scope = this.scope, owner = model.profile.manager, id = row.id;
    if (!this.taskId(id) || this.saving) return false;
    this.saving = true; this.error = '';
    try {
      await this.call(model, '/api/v1/assistant/tasks/' + segment(id), 'DELETE');
      if (!this.active(model, generation, scope) || model.profile.manager !== owner || !this.scheduleTaskRowCurrent(model, row)) return false;
      this.saving = false;
      await this.load('schedules', model); return this.error === '';
    } catch (error) { if (this.active(model, generation, scope) && model.profile.manager === owner) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope) && model.profile.manager === owner) this.saving = false; }
  }

  async runSchedule(model: ClientModel, row: ManagementRow): Promise<boolean> {
    if (!this.scheduleTaskRowCurrent(model, row)) return false;
    const generation = this.generation, scope = this.scope, owner = model.profile.manager, group = model.profile.id,
      forgetEpoch = this.scheduleForgetEpoch(model, group), id = row.id;
    if (!this.taskId(id) || this.saving) return false;
    this.clearScheduleReceipt(); this.saving = true; this.error = '';
    try {
      const receipt = await this.call(model, '/api/v1/assistant/tasks/' + segment(id) + '/run', 'POST', Wire.payload([], []));
      if (!this.active(model, generation, scope) || model.profile.id !== group || model.profile.manager !== owner ||
        this.scheduleForgetEpoch(model, group) !== forgetEpoch || !this.scheduleTaskRowCurrent(model, row)) return false;
      this.lastRunReceipt = receipt; this.receiptGroup = group; this.receiptManager = owner;
      this.receiptForgetEpoch = forgetEpoch; this.receiptTitle = row.title; this.saving = false;
      await this.load('schedules', model); return this.error === '';
    } catch (error) { if (this.active(model, generation, scope) && model.profile.manager === owner) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope) && model.profile.manager === owner) this.saving = false; }
  }

  /** Clear an acknowledged run target when its owning hub is forgotten. */
  clearScheduleReceipt(): void {
    this.lastRunReceipt = {}; this.receiptGroup = ''; this.receiptManager = '';
    this.receiptForgetEpoch = -1; this.receiptTitle = '';
  }

  /** Open only the exact conversation returned by the acknowledged Run Now response. */
  scheduleReceiptChat(model: ClientModel): ResourceRow | undefined {
    if (!this.receiptGroup || this.page !== 'schedules' || this.receiptGroup !== model.profile.id ||
      this.receiptManager !== model.profile.manager || this.receiptForgetEpoch !== this.scheduleForgetEpoch(model, model.profile.id)) {
      this.clearScheduleReceipt(); return undefined;
    }
    if (!this.active(model, this.generation, this.scope)) return undefined;
    return this.scheduleResultChat(this.lastRunReceipt, this.receiptGroup, this.receiptManager,
      this.receiptForgetEpoch, this.receiptTitle);
  }

  /** Return raw wire object for the schedule task currently open in `scheduleDraft`, if loaded. */
  selectedScheduleRaw(): Record<string, Object> | undefined {
    const id = this.scheduleDraft.id;
    if (!id) return undefined;
    return this.rows.find((row: ManagementRow) => row.id === id)?.raw;
  }

  /** Return execution or explicitly identified source chat metadata for a loaded history run. */
  scheduleRunChatTarget(model: ClientModel, run: ManagementRow): ScheduledRunChatTarget | null {
    if (this.page !== 'schedules' || !this.scheduleRuns.includes(run) || !this.active(model, this.generation, this.scope) ||
      run.group !== model.profile.id || run.manager !== model.profile.manager ||
      run.forgetEpoch !== this.scheduleForgetEpoch(model, model.profile.id) || run.scope !== this.scope ||
      !run.group || run.forgetEpoch !== this.ownerForgetEpoch) return null;
    return resolveScheduledRunChatTarget({
      machineId: Wire.text(run.raw, 'machine_id'),
      sessionId: Wire.text(run.raw, 'session_id'),
      originMachineId: Wire.text(run.raw, 'origin_machine_id'),
      originSessionId: Wire.text(run.raw, 'origin_session_id')
    });
  }

  /** Open only a history entry that belongs to the currently loaded schedule owner. */
  scheduleRunChat(model: ClientModel, run: ManagementRow): ResourceRow | undefined {
    if (this.page !== 'schedules' || !this.scheduleRuns.includes(run) || !this.active(model, this.generation, this.scope) ||
      run.group !== model.profile.id || run.manager !== model.profile.manager ||
      run.forgetEpoch !== this.scheduleForgetEpoch(model, model.profile.id) || run.scope !== this.scope) return undefined;
    return this.scheduleResultChat(run.raw, run.group, run.manager, run.forgetEpoch, run.title);
  }

  private scheduleResultChat(data: Record<string, Object>, group: string, manager: string, forgetEpoch: number,
    title: string): ResourceRow | undefined {
    if (!group || forgetEpoch !== this.ownerForgetEpoch) return undefined;
    // These are the run API's documented destination fields; history IDs and task IDs are not chat IDs.
    const target = resolveScheduledRunChatTarget({
      machineId: Wire.text(data, 'machine_id'),
      sessionId: Wire.text(data, 'session_id'),
      originMachineId: Wire.text(data, 'origin_machine_id'),
      originSessionId: Wire.text(data, 'origin_session_id')
    });
    if (!target) return undefined;
    const row = new ResourceRow(target.sessionId, title, 'session');
    row.group = group; row.manager = manager; row.machine = target.machineId; row.session = target.sessionId;
    row.raw = JSON.stringify(Wire.payload(['id', 'session_id', 'machine_id', 'title'], [target.sessionId, target.sessionId, target.machineId, title]));
    return row;
  }

  async createPairing(model: ClientModel, name: string, os: string): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = this.scope;
    if (!model.features.includes('machines_add') || !name.trim() || !['mac', 'linux', 'windows'].includes(os)) return false;
    this.saving = true; this.error = '';
    try {
      const add = Wire.payload(['name', 'os', 'manager'], [name.trim(), os, model.profile.manager]);
      const body = Wire.payload(['add'], [add]);
      const result = await this.call(model, '/api/v1/auth/pair-codes', 'POST', body, '', (): boolean => this.active(model, generation, scope));
      if (!this.active(model, generation, scope)) return false;
      this.pairing = result; this.saving = false; const clientGeneration = this.clientGeneration; await this.load('machines', model);
      return model.owns(clientGeneration, scope) && this.scope === scope && (!this.admission || this.admission());
    } catch (error) { if (this.active(model, generation, scope)) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope)) this.saving = false; }
  }

  async renewPairing(model: ClientModel): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const pairing = this.pairing, id = Wire.text(pairing, 'machine');
    if (!this.canRenewPairing() || this.saving) return false;
    const generation = this.generation, scope = this.scope; this.saving = true; this.error = '';
    try {
      const latest = await this.call(model, '/api/v1/machines');
      if (!this.active(model, generation, scope)) return false;
      const machine = Wire.rows(latest, 'machines').find((item: Record<string, Object>) => Wire.text(item, 'id') === id);
      if (!machine || !this.neverConnected(machine)) { this.error = 'request_updated'; return false; }
      const body = Wire.payload(['machine'], [id]);
      const result = await this.call(model, '/api/v1/auth/pair-codes', 'POST', body, '', (): boolean => this.active(model, generation, scope));
      if (!this.active(model, generation, scope)) return false;
      this.pairing = result; return true;
    } catch (error) { if (this.active(model, generation, scope)) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope)) this.saving = false; }
  }

  private neverConnected(machine: Record<string, Object>): boolean {
    return Wire.text(machine, 'trust') === 'pending' && !Wire.bool(machine, 'online') &&
      ['', '0001-01-01T00:00:00Z'].includes(Wire.text(machine, 'last_seen')) && (!Wire.has(machine, 'link') || machine['link'] === null);
  }
  canRenewPairing(): boolean {
    const id = Wire.text(this.pairing, 'machine'), expires = Date.parse(Wire.text(this.pairing, 'expires_at'));
    const machine = this.rows.find((row: ManagementRow) => row.id === id);
    return !!machine && this.neverConnected(machine.raw) && Number.isFinite(expires) && expires <= Date.now();
  }

  canRenameMachine(model: ClientModel, row: ManagementRow): boolean {
    return model.connected && !model.demo && model.features.includes('machine_rename') &&
      this.detailOwner(model, this.generation, this.scope, model.profile.manager, 'machines', row.id) &&
      this.rows.includes(row) && Wire.text(row.raw, 'kind') !== 'hub' && Wire.text(row.raw, 'trust') !== 'pending';
  }

  async renameMachine(model: ClientModel, row: ManagementRow, name: string): Promise<boolean> {
    if (this.saving || !this.canRenameMachine(model, row)) return false;
    const clean = name.trim();
    if (Array.from(clean).length > 40 || /[\x00-\x1f\x7f]/.test(clean)) { this.error = 'machine_name_invalid'; return false; }
    const generation = this.generation, scope = this.scope, owner = model.profile.manager;
    const current = (): boolean => this.detailOwner(model, generation, scope, owner, 'machines', row.id);
    this.saving = true; this.error = '';
    try {
      const reply = await this.call(model, '/api/v1/machines/' + segment(row.id) + '/name', 'PUT',
        Wire.payload(['name'], [clean]), '', current);
      if (!current()) return false;
      if (!Wire.bool(reply, 'ok')) { this.error = 'result_unknown'; return false; }
      await model.refresh();
      return current();
    } catch (error) {
      if (current()) {
        if (error instanceof HttpFailure && error.status === 403) this.error = 'machine_rename_forbidden';
        else this.fail(error as Error);
      }
      return false;
    } finally { if (current()) this.saving = false; }
  }

  async trustMachine(model: ClientModel, row: ManagementRow, trust: boolean): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = this.scope, owner = model.profile.manager, id = row.id;
    if (Wire.text(row.raw, 'trust') !== 'pending') return false;
    this.saving = true; this.error = '';
    try {
      await this.call(model, '/api/v1/machines/' + segment(id) + (trust ? '/confirm' : '/reject'), 'POST', Wire.payload([], []), '', (): boolean => this.active(model, generation, scope) && model.profile.manager === owner);
      if (!this.active(model, generation, scope) || model.profile.manager !== owner || !this.rows.some((item: ManagementRow) => item.id === id)) return false;
      this.saving = false;
      await this.load('machines', model); return this.error === '';
    } catch (error) { if (this.active(model, generation, scope) && model.profile.manager === owner) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope) && model.profile.manager === owner) this.saving = false; }
  }

  async setConnectorEnabled(model: ClientModel, row: ManagementRow, enabled: boolean): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = this.scope, id = row.id;
    this.connectorDetailRevision++;
    this.saving = true; this.error = '';
    try {
      const body = Wire.payload(['enabled'], [enabled]);
      await this.call(model, '/api/v1/connectors/' + segment(id) + '/settings', 'PUT', body);
      if (!this.active(model, generation, scope)) return false;
      this.saving = false;
      await this.reloadConnectors(model); return true;
    } catch (error) { if (this.active(model, generation, scope)) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope)) this.saving = false; }
  }

  async setConnectorSetting(model: ClientModel, row: ManagementRow, key: string, value: boolean): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager, id = row.id;
    if (!['enabled', 'archive', 'inbox'].includes(key) || !Wire.has(row.raw, key) || this.page !== 'connectors' ||
      this.scope !== scope || this.owner !== owner || this.saving || !this.rows.some((item: ManagementRow) => item.id === id)) return false;
    this.connectorDetailRevision++;
    this.saving = true; this.error = '';
    try {
      await this.call(model, '/api/v1/connectors/' + segment(id) + '/settings', 'PUT', Wire.payload([key], [value]));
      if (!this.active(model, generation, scope) || model.profile.manager !== owner) return false;
      this.saving = false; await this.reloadConnectors(model); return true;
    } catch (error) { if (this.active(model, generation, scope) && model.profile.manager === owner) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope) && model.profile.manager === owner) this.saving = false; }
  }

  openConnector(row: ManagementRow): void {
    this.connectorDetailRevision++;
    this.selectedId = row.id; this.selectedTarget = 'connector:' + row.id;
    this.connectorPrompt = {}; this.connectorFields = []; this.error = '';
  }

  async refreshConnectorDetail(model: ClientModel): Promise<void> {
    if (!this.active(model, this.generation, this.scope) || this.page !== 'connectors' ||
      !this.selectedId || this.saving || this.loading || this.connectorRefreshing) return;
    const generation = this.generation, scope = this.scope, owner = this.owner, selectedId = this.selectedId,
      rev = ++this.connectorDetailRevision;
    this.connectorRefreshing = true;
    try {
      const result = await this.read('/api/v1/connectors?all=1', model);
      if (!this.detailOwner(model, generation, scope, owner, 'connectors', selectedId) ||
        this.connectorDetailRevision !== rev || this.saving || this.loading) return;
      this.data = result;
      this.rows = Wire.rows(result, 'connectors').map((item: Record<string, Object>) =>
        new ManagementRow(Wire.text(item, 'id'), Wire.text(item, 'name', Wire.text(item, 'id')),
          Wire.text(item, 'status'), item));
    } catch (_) {
      // Background startup polling stays silent on transient errors; manual refresh surfaces errors.
    } finally {
      this.connectorRefreshing = false;
    }
  }

  async connectorLogin(model: ClientModel, row: ManagementRow, start: boolean): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager, id = row.id;
    if (this.page !== 'connectors' || this.selectedId !== id || this.owner !== owner || this.scope !== scope || this.saving ||
      !Wire.strings(row.raw, 'capabilities').includes('login')) return false;
    this.connectorDetailRevision++;
    const prompt = this.connectorPrompt, step = start ? '' : Wire.text(prompt, 'step');
    const values = start || Wire.text(prompt, 'kind') ? Wire.payload([], []) : this.promptValues(this.connectorFields);
    const body = Wire.payload(['step', 'values'], [step, values]);
    this.saving = true; this.error = '';
    try {
      const result = await this.call(model, '/api/v1/connectors/' + segment(id) + '/login', 'POST', body);
      if (!this.detailOwner(model, generation, scope, owner, 'connectors', id)) return false;
      this.connectorPrompt = result; this.connectorFields = this.promptInputs(result);
      if (Wire.bool(result, 'done')) { this.saving = false; await this.reloadConnectors(model); }
      return true;
    } catch (error) { if (this.detailOwner(model, generation, scope, owner, 'connectors', id)) this.fail(error as Error); return false; }
    finally { if (this.detailOwner(model, generation, scope, owner, 'connectors', id)) this.saving = false; }
  }

  async connectorLogout(model: ClientModel, row: ManagementRow): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager, id = row.id;
    if (!this.detailOwner(model, generation, scope, owner, 'connectors', id) || this.saving) return false;
    this.connectorDetailRevision++;
    this.saving = true; this.error = '';
    try {
      await this.call(model, '/api/v1/connectors/' + segment(id) + '/logout', 'POST', Wire.payload([], []));
      if (!this.detailOwner(model, generation, scope, owner, 'connectors', id)) return false;
      this.connectorPrompt = {}; this.connectorFields = []; this.saving = false;
      await this.reloadConnectors(model); return true;
    } catch (error) { if (this.detailOwner(model, generation, scope, owner, 'connectors', id)) this.fail(error as Error); return false; }
    finally { if (this.detailOwner(model, generation, scope, owner, 'connectors', id)) this.saving = false; }
  }

  private syncChannelRevision(): void {
    const data = this.channelData();
    this.channelRevision = Wire.text(data, 'revision', Wire.text(this.channelDetail, 'revision'));
  }

  private async handleChannelConflict(
    model: ClientModel,
    generation: number,
    scope: string,
    owner: string,
    id: string,
    patch: Record<string, Object>,
    error: Error
  ): Promise<boolean> {
    if (!(error instanceof HttpFailure)) return false;
    const conflict = parseSettingsMovedConflict('channel', id, error.status, error.code, error.rawBody, error.userMessage);
    if (!conflict) return false;
    this.pendingChannelPatch = Wire.parse(JSON.stringify(patch));
    let latestRev = conflict.currentRevision;
    if (!latestRev) {
      try {
        const fresh = await this.call(model, '/api/v1/channels/' + segment(id));
        if (this.detailOwner(model, generation, scope, owner, 'channels', id)) {
          const nested = Wire.object(fresh, 'channel');
          latestRev = Wire.text(nested, 'revision', Wire.text(fresh, 'revision'));
        }
      } catch (_) {}
    }
    if (!this.detailOwner(model, generation, scope, owner, 'channels', id)) return true;
    this.channelConflict = {
      resourceKind: 'channel',
      resourceId: id,
      code: conflict.code,
      message: conflict.message,
      currentRevision: latestRev,
      currentTrust: '',
      currentCategories: []
    };
    this.error = '';
    return true;
  }

  async reloadChannelAfterConflict(model: ClientModel): Promise<boolean> {
    const id = this.selectedId;
    if (!id) return false;
    this.channelConflict = undefined;
    this.pendingChannelPatch = undefined;
    return this.openChannel(model, new ManagementRow(id));
  }

  async overwriteChannelAfterConflict(model: ClientModel): Promise<boolean> {
    const conflict = this.channelConflict;
    const patch = this.pendingChannelPatch;
    if (!conflict || !patch || !this.active(model, this.generation, this.scope) || this.saving) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager, id = this.selectedId;
    if (!this.detailOwner(model, generation, scope, owner, 'channels', id)) return false;
    this.saving = true; this.error = '';
    try {
      let expectedRev = conflict.currentRevision;
      if (!expectedRev) {
        const fresh = await this.call(model, '/api/v1/channels/' + segment(id));
        if (!this.detailOwner(model, generation, scope, owner, 'channels', id)) return false;
        const nested = Wire.object(fresh, 'channel');
        expectedRev = Wire.text(nested, 'revision', Wire.text(fresh, 'revision')) || this.channelRevision;
      }
      const body = buildChannelPutBody(patch, expectedRev);
      const received = await this.call(model, '/api/v1/channels/' + segment(id), 'PUT', body);
      if (!this.detailOwner(model, generation, scope, owner, 'channels', id)) return false;
      this.channelDetail = received;
      this.syncChannelRevision();
      this.channelConflict = undefined;
      this.pendingChannelPatch = undefined;
      return true;
    } catch (error) {
      if (this.detailOwner(model, generation, scope, owner, 'channels', id)) {
        const handled = await this.handleChannelConflict(model, generation, scope, owner, id, patch, error as Error);
        if (!handled) this.fail(error as Error);
      }
      return false;
    } finally {
      if (this.detailOwner(model, generation, scope, owner, 'channels', id)) this.saving = false;
    }
  }

  async setChannelEnabled(model: ClientModel, row: ManagementRow, enabled: boolean): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager, id = row.id;
    if (this.page === 'channels' && this.selectedId === id) {
      if (Wire.bool(this.channelData(), 'read_only')) return false;
      this.saving = true; this.error = '';
      const patch = Wire.payload(['enabled'], [enabled]);
      try {
        const body = buildChannelPutBody(patch, this.channelRevision);
        const received = await this.call(model, '/api/v1/channels/' + segment(id), 'PUT', body);
        if (!this.detailOwner(model, generation, scope, owner, 'channels', id)) return false;
        this.channelDetail = received;
        this.syncChannelRevision();
        this.channelConflict = undefined;
        this.pendingChannelPatch = undefined;
        return this.detailOwner(model, generation, scope, owner, 'channels', id);
      } catch (error) {
        if (this.detailOwner(model, generation, scope, owner, 'channels', id)) {
          const handled = await this.handleChannelConflict(model, generation, scope, owner, id, patch, error as Error);
          if (!handled) this.fail(error as Error);
        }
        return false;
      } finally { if (this.detailOwner(model, generation, scope, owner, 'channels', id)) this.saving = false; }
    }
    this.saving = true; this.error = '';
    try {
      const rowRev = Wire.text(row.raw, 'revision');
      const body = buildChannelPutBody(Wire.payload(['enabled'], [enabled]), rowRev);
      await this.call(model, '/api/v1/channels/' + segment(id), 'PUT', body);
      if (!this.active(model, generation, scope) || model.profile.manager !== owner) return false;
      this.saving = false;
      await this.load('channels', model); return this.error === '';
    } catch (error) { if (this.active(model, generation, scope)) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope)) this.saving = false; }
  }

  async openChannel(model: ClientModel, row: ManagementRow): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager, id = row.id;
    if (this.page !== 'channels' || !/^[a-z][a-z0-9_]{0,63}$/.test(id)) return false;
    this.saving = false; this.selectedId = id; this.selectedTarget = 'channel:' + id; this.channelDetail = {}; this.channelRevision = ''; this.channelConflict = undefined; this.pendingChannelPatch = undefined; this.error = ''; this.loading = true;
    try {
      const detail = await this.call(model, '/api/v1/channels/' + segment(id));
      if (!this.detailOwner(model, generation, scope, owner, 'channels', id)) return false;
      this.channelDetail = detail; this.syncChannelRevision(); this.channelPrompt = {}; this.channelFields = []; return true;
    } catch (error) { if (this.detailOwner(model, generation, scope, owner, 'channels', id)) this.fail(error as Error); return false; }
    finally { if (this.detailOwner(model, generation, scope, owner, 'channels', id)) this.loading = false; }
  }

  channelData(): Record<string, Object> {
    const nested = Wire.object(this.channelDetail, 'channel');
    return Object.keys(nested).length ? nested : this.channelDetail;
  }

  async setChannelFeature(model: ClientModel, id: string, feature: string, enabled: boolean): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    const channel = this.channelData();
    if (!this.detailOwner(model, generation, scope, owner, 'channels', id) || Wire.bool(channel, 'read_only') ||
      !Wire.rows(channel, 'features').some((item: Record<string, Object>) => Wire.text(item, 'id') === feature) || this.saving) return false;
    this.saving = true; this.error = '';
    const changes = Wire.payload([feature], [enabled]);
    const patch = Wire.payload(['features'], [changes]);
    try {
      const body = buildChannelPutBody(patch, this.channelRevision);
      const received = await this.call(model, '/api/v1/channels/' + segment(id), 'PUT', body);
      if (!this.detailOwner(model, generation, scope, owner, 'channels', id)) return false;
      this.channelDetail = received;
      this.syncChannelRevision();
      this.channelConflict = undefined;
      this.pendingChannelPatch = undefined;
      return this.detailOwner(model, generation, scope, owner, 'channels', id);
    } catch (error) {
      if (this.detailOwner(model, generation, scope, owner, 'channels', id)) {
        const handled = await this.handleChannelConflict(model, generation, scope, owner, id, patch, error as Error);
        if (!handled) this.fail(error as Error);
      }
      return false;
    } finally { if (this.detailOwner(model, generation, scope, owner, 'channels', id)) this.saving = false; }
  }

  async setChannelTarget(model: ClientModel, id: string, kind: string, machine: string = '', session: string = ''): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    const channel = this.channelData();
    if (!this.detailOwner(model, generation, scope, owner, 'channels', id) || Wire.bool(channel, 'read_only') ||
      !['main', 'new', 'conversation'].includes(kind) || kind === 'conversation' && (!machine || !session) || this.saving) return false;
    const keys = ['kind'], values: Object[] = [kind];
    if (kind === 'conversation') { keys.push('machine_id'); values.push(machine); keys.push('session_id'); values.push(session); }
    this.saving = true; this.error = '';
    const target = Wire.payload(keys, values), patch = Wire.payload(['target'], [target]);
    try {
      const body = buildChannelPutBody(patch, this.channelRevision);
      const received = await this.call(model, '/api/v1/channels/' + segment(id), 'PUT', body);
      if (!this.detailOwner(model, generation, scope, owner, 'channels', id)) return false;
      this.channelDetail = received;
      this.syncChannelRevision();
      this.channelConflict = undefined;
      this.pendingChannelPatch = undefined;
      return this.detailOwner(model, generation, scope, owner, 'channels', id);
    } catch (error) {
      if (this.detailOwner(model, generation, scope, owner, 'channels', id)) {
        const handled = await this.handleChannelConflict(model, generation, scope, owner, id, patch, error as Error);
        if (!handled) this.fail(error as Error);
      }
      return false;
    } finally { if (this.detailOwner(model, generation, scope, owner, 'channels', id)) this.saving = false; }
  }

  async channelBind(model: ClientModel, id: string, start: boolean): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    const channel = this.channelData();
    if (!this.detailOwner(model, generation, scope, owner, 'channels', id) || Wire.bool(channel, 'read_only') || Wire.text(channel, 'bind', 'none') === 'none' || this.saving) return false;
    const prompt = this.channelPrompt, step = start ? '' : Wire.text(prompt, 'step');
    const values = start || Wire.text(prompt, 'kind') ? Wire.payload([], []) : this.promptValues(this.channelFields);
    const body = start ? Wire.payload([], []) : Wire.payload(['step', 'values'], [step, values]);
    this.saving = true; this.error = '';
    try {
      const result = await this.call(model, '/api/v1/channels/' + segment(id) + '/bind', 'POST', body);
      if (!this.detailOwner(model, generation, scope, owner, 'channels', id)) return false;
      this.channelPrompt = result; this.channelFields = this.promptInputs(result);
      if (Wire.bool(result, 'done')) { const received = await this.call(model, '/api/v1/channels/' + segment(id)); if (!this.detailOwner(model, generation, scope, owner, 'channels', id)) return false; this.channelDetail = received; this.syncChannelRevision(); this.channelPrompt = {}; this.channelFields = []; }
      return true;
    } catch (error) { if (this.detailOwner(model, generation, scope, owner, 'channels', id)) this.fail(error as Error); return false; }
    finally { if (this.detailOwner(model, generation, scope, owner, 'channels', id)) this.saving = false; }
  }

  async channelUnbind(model: ClientModel, id: string): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    if (!this.detailOwner(model, generation, scope, owner, 'channels', id) || this.saving) return false;
    this.saving = true; this.error = '';
    try {
      const received = await this.call(model, '/api/v1/channels/' + segment(id) + '/binding', 'DELETE'); if (!this.detailOwner(model, generation, scope, owner, 'channels', id)) return false; this.channelDetail = received; this.syncChannelRevision();
      if (this.detailOwner(model, generation, scope, owner, 'channels', id)) { this.channelPrompt = {}; this.channelFields = []; }
      return true;
    } catch (error) { if (this.detailOwner(model, generation, scope, owner, 'channels', id)) this.fail(error as Error); return false; }
    finally { if (this.detailOwner(model, generation, scope, owner, 'channels', id)) this.saving = false; }
  }

  async channelTest(model: ClientModel, id: string): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    if (!this.detailOwner(model, generation, scope, owner, 'channels', id) || this.saving) return false;
    this.saving = true; this.error = '';
    try {
      await this.call(model, '/api/v1/channels/' + segment(id) + '/test', 'POST', Wire.payload([], []));
      if (!this.detailOwner(model, generation, scope, owner, 'channels', id)) return false;
      const received = await this.call(model, '/api/v1/channels/' + segment(id)); if (!this.detailOwner(model, generation, scope, owner, 'channels', id)) return false; this.channelDetail = received; this.syncChannelRevision(); return true;
    } catch (error) { if (this.detailOwner(model, generation, scope, owner, 'channels', id)) this.fail(error as Error); return false; }
    finally { if (this.detailOwner(model, generation, scope, owner, 'channels', id)) this.saving = false; }
  }

  async setExtensionEnabled(model: ClientModel, row: ManagementRow, enabled: boolean): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = this.scope, id = row.id;
    this.saving = true; this.error = '';
    try {
      const body = Wire.payload(['enabled'], [enabled]);
      await this.call(model, '/api/v1/extensions/' + segment(id) + '/-/enabled', 'PUT', body);
      if (!this.active(model, generation, scope)) return false;
      this.saving = false;
      await this.load('extensions', model); return this.error === '';
    } catch (error) { if (this.active(model, generation, scope)) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope)) this.saving = false; }
  }

  private valueText(value: Object | undefined): string {
    if (value === undefined || value === null) return '';
    if (typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean') return String(value);
    return '';
  }

  private configAt(root: Record<string, Object>, path: string): Object | undefined {
    const parts = path.split('.'); let current = root;
    for (let index = 0; index < parts.length; index++) {
      if (!Wire.has(current, parts[index])) return undefined;
      const value = current[parts[index]];
      if (index === parts.length - 1) return value;
      current = Wire.record(value);
    }
    return undefined;
  }

  private schemaInputs(fields: Record<string, Object>[], config: Record<string, Object>, prefix: string = ''): ManagementInput[] {
    const result: ManagementInput[] = [];
    fields.forEach((schema: Record<string, Object>) => {
      const name = Wire.text(schema, 'name');
      if (!name || !/^[A-Za-z0-9_-]+$/.test(name)) { this.extensionSchemaSupported = false; return; }
      const path = prefix ? prefix + '.' + name : name;
      const type = Wire.text(schema, 'type', 'string'), format = Wire.text(schema, 'format');
      if (type === 'object' && Array.isArray(schema['fields'])) {
        result.push(...this.schemaInputs(Wire.rows(schema, 'fields'), config, path)); return;
      }
      const enumRows = Wire.rows(schema, 'enum');
      const options: string[] = [];
      let supported = ['string', 'boolean', 'integer', 'number'].includes(type) && !['machine', 'launcher'].includes(format);
      if (enumRows.length > 0) {
        enumRows.forEach((choice: Record<string, Object>) => {
          const value = choice['value'];
          if (typeof value !== 'string') supported = false;
          else options.push(value as string);
        });
        supported = supported && type === 'string';
      }
      if (!supported) { this.extensionSchemaSupported = false; return; }
      const input = new ManagementInput(path, Wire.text(schema, 'title', name), '', false,
        this.valueText(this.configAt(config, path) ?? schema['default']));
      input.kind = enumRows.length > 0 ? 'enum' : type;
      input.options = options;
      result.push(input);
    });
    return result;
  }

  private promptInputs(prompt: Record<string, Object>): ManagementInput[] {
    return Wire.rows(prompt, 'fields').filter((field: Record<string, Object>) => !!Wire.text(field, 'name'))
      .map((field: Record<string, Object>) => new ManagementInput(Wire.text(field, 'name'),
        Wire.text(field, 'label', Wire.text(field, 'name')), Wire.text(field, 'placeholder'), Wire.bool(field, 'secret')));
  }

  private promptValues(fields: ManagementInput[]): Record<string, Object> {
    const keys: string[] = [], values: Object[] = [];
    fields.forEach((field: ManagementInput) => { keys.push(field.key); values.push(field.value); });
    return Wire.payload(keys, values);
  }

  private detailOwner(model: ClientModel, generation: number, scope: string, owner: string, page: string, id: string): boolean {
    return this.active(model, generation, scope) && this.page === page && this.selectedId === id &&
      this.owner === owner && model.profile.manager === owner;
  }

  supportsExtensionSecretReferences(model: ClientModel): boolean {
    const extFeatures = Wire.strings(this.extensionDetail, 'features');
    return model.features.includes('extension_secret_references') ||
      model.features.includes('plugin_secret_references') ||
      extFeatures.includes('secret_references');
  }

  private buildExtensionSecretInput(field: Record<string, Object>): ManagementInput {
    const key = Wire.text(field, 'name');
    const title = Wire.text(field, 'title', key);
    const input = new ManagementInput(key, title, '', true, '');
    input.description = Wire.text(field, 'description');
    input.required = Wire.bool(field, 'required');
    input.set = Wire.bool(field, 'set');
    const ref = Wire.object(field, 'reference');
    input.referenceUri = Wire.text(ref, 'reference');
    input.referenceProvider = Wire.text(ref, 'provider');
    input.referenceProviderName = Wire.text(ref, 'provider_name');
    input.referenceTitle = Wire.text(ref, 'title');
    input.useReference = !!(input.referenceUri || input.referenceProvider || input.referenceProviderName);
    if (input.useReference && input.referenceUri) input.value = input.referenceUri;
    return input;
  }

  async openExtension(model: ClientModel, row: ManagementRow): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager, id = row.id;
    if (this.page !== 'extensions' || !id) return false;
    this.saving = false; this.selectedId = id; this.selectedTarget = 'extension:' + id; this.extensionRevision = ''; this.extensionConfigConflict = undefined; this.error = ''; this.loading = true;
    try {
      const detail = await this.call(model, '/api/v1/extensions/' + segment(id) + '/-/');
      if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return false;
      this.extensionDetail = detail; this.extensionRevision = Wire.text(detail, 'revision'); this.extensionSchemaSupported = true;
      this.extensionConfigFields = this.schemaInputs(Wire.rows(Wire.object(detail, 'form'), 'fields'), Wire.object(detail, 'config'));
      this.extensionSecretFields = Wire.rows(detail, 'secrets').map((field: Record<string, Object>) => this.buildExtensionSecretInput(field));
      this.extensionSecretUsers = Wire.rows(detail, 'secret_users');
      this.extensionHandoffRules = Wire.rows(detail, 'handoff_rules');
      const authEnabled = model.features.includes('extension_auth');
      if (authEnabled) await this.loadExtensionAuth(model, id);
      return true;
    } catch (error) { if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) this.fail(error as Error); return false; }
    finally { if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) this.loading = false; }
  }

  changeInput(fields: ManagementInput[], key: string, value: string): void {
    const field = fields.find((item: ManagementInput) => item.key === key);
    if (field) field.value = value;
  }

  setSecretUseReference(key: string, useRef: boolean): void {
    const field = this.extensionSecretFields.find((item: ManagementInput) => item.key === key);
    if (!field || field.useReference === useRef) return;
    field.useReference = useRef;
    field.value = useRef ? field.referenceUri : '';
  }

  extensionConfigChanged(): boolean {
    const config = Wire.object(this.extensionDetail, 'config');
    return this.extensionConfigFields.some((field: ManagementInput) => this.valueText(this.configAt(config, field.key)) !== field.value);
  }

  private assignConfig(root: Record<string, Object>, path: string, value: Object): void {
    const parts = path.split('.'); let current = root;
    for (let index = 0; index < parts.length - 1; index++) {
      let next = Wire.record(current[parts[index]]);
      if (!Object.keys(next).length) { next = Wire.payload([], []); current[parts[index]] = next; }
      current = next;
    }
    current[parts[parts.length - 1]] = value;
  }

  async reloadExtensionAfterConflict(model: ClientModel): Promise<boolean> {
    const id = this.selectedId;
    if (!id) return false;
    this.extensionConfigConflict = undefined;
    return this.openExtension(model, new ManagementRow(id));
  }

  async overwriteExtensionAfterConflict(model: ClientModel): Promise<boolean> {
    const conflict = this.extensionConfigConflict;
    if (!conflict || !this.active(model, this.generation, this.scope)) return false;
    const id = this.selectedId, generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return false;
    let rev = conflict.currentRevision;
    if (!rev) {
      try {
        const fresh = await this.call(model, '/api/v1/extensions/' + segment(id) + '/-/');
        if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return false;
        rev = Wire.text(fresh, 'revision');
      } catch (_) {
        if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return false;
      }
    }
    if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return false;
    return this.saveExtensionConfig(model, rev || this.extensionRevision);
  }

  async saveExtensionConfig(model: ClientModel, expectedRevisionOverride: string = ''): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const id = this.selectedId, generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    if (!this.extensionSchemaSupported || !this.extensionConfigFields.length || Wire.bool(this.extensionDetail, 'read_only') ||
      !this.detailOwner(model, generation, scope, owner, 'extensions', id) || this.saving) return false;
    const baseConfig = this.extensionConfigConflict?.currentConfig || Wire.object(this.extensionDetail, 'config');
    const config = Wire.parse(JSON.stringify(baseConfig));
    for (const field of this.extensionConfigFields) {
      if (!field.value.trim() && field.kind !== 'string' && field.kind !== 'enum' && field.kind !== 'boolean') return false;
      if (!field.value.trim() && field.kind !== 'string' && field.kind !== 'enum') return false;
      let value: Object = field.value;
      if (field.kind === 'boolean') { if (!['true', 'false'].includes(field.value)) return false; value = field.value === 'true'; }
      else if (field.kind === 'integer') { const number = Number(field.value); if (!Number.isInteger(number)) return false; value = number; }
      else if (field.kind === 'number') { const number = Number(field.value); if (!Number.isFinite(number)) return false; value = number; }
      else if (field.kind === 'enum' && !field.options.includes(field.value)) return false;
      this.assignConfig(config, field.key, value);
    }
    this.saving = true; this.error = '';
    try {
      const expected = expectedRevisionOverride || this.extensionRevision;
      const body = buildExtensionConfigPutBody(config, expected);
      await this.call(model, '/api/v1/extensions/' + segment(id) + '/-/config', 'PUT', body);
      if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return false;
      this.extensionConfigConflict = undefined;
      return await this.openExtension(model, new ManagementRow(id));
    } catch (error) {
      if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) {
        if (error instanceof HttpFailure) {
          const conflict = parseSettingsMovedConflict('extension_config', id, error.status, error.code, error.rawBody, error.userMessage);
          if (conflict) {
            // Preserve user's draft edits in `extensionConfigFields` and record latest server revision/config.
            this.extensionConfigConflict = conflict;
            if (conflict.currentRevision) this.extensionRevision = conflict.currentRevision;
            this.error = '';
            return false;
          }
        }
        this.fail(error as Error);
      }
      return false;
    } finally { if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) this.saving = false; }
  }

  async saveExtensionSecret(model: ClientModel, field: ManagementInput): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const id = this.selectedId, generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    const useRef = field.useReference && this.supportsExtensionSecretReferences(model);
    const cleaned = useRef ? field.value.trim() : field.value;
    if (!field.key || !cleaned.trim() || Wire.bool(this.extensionDetail, 'read_only') || !this.detailOwner(model, generation, scope, owner, 'extensions', id) || this.saving) return false;
    this.saving = true; this.error = '';
    try {
      const body = useRef ? Wire.payload(['reference'], [cleaned]) : Wire.payload(['value'], [cleaned]);
      await this.call(model, '/api/v1/extensions/' + segment(id) + '/-/secrets/' + segment(field.key), 'PUT', body);
      if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return false;
      if (!useRef) field.value = '';
      return await this.openExtension(model, new ManagementRow(id));
    } catch (error) { if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) this.fail(error as Error); return false; }
    finally { if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) this.saving = false; }
  }

  async clearExtensionSecret(model: ClientModel, field: ManagementInput): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const id = this.selectedId, generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    if (!field.key || Wire.bool(this.extensionDetail, 'read_only') || !this.detailOwner(model, generation, scope, owner, 'extensions', id) || this.saving) return false;
    this.saving = true; this.error = '';
    try {
      await this.call(model, '/api/v1/extensions/' + segment(id) + '/-/secrets/' + segment(field.key), 'DELETE');
      if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return false;
      field.value = '';
      return await this.openExtension(model, new ManagementRow(id));
    } catch (error) { if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) this.fail(error as Error); return false; }
    finally { if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) this.saving = false; }
  }

  async removeExtensionHandoffRule(model: ClientModel, ruleId: string): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const id = this.selectedId, generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    if (!id || !ruleId || Wire.bool(this.extensionDetail, 'read_only') || !this.detailOwner(model, generation, scope, owner, 'extensions', id) || this.saving) return false;
    this.saving = true; this.error = '';
    try {
      await this.call(model, '/api/v1/extensions/' + segment(id) + '/-/handoff-rules/' + segment(ruleId), 'DELETE');
      if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return false;
      return await this.openExtension(model, new ManagementRow(id));
    } catch (error) {
      if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return false;
      this.fail(error as Error);
      if (error instanceof HttpFailure && (error.status === 404 || error.code === 'no_rule')) {
        this.extensionHandoffRules = this.extensionHandoffRules.filter((rule: Record<string, Object>) => Wire.text(rule, 'id') !== ruleId);
      }
      return false;
    } finally {
      if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) this.saving = false;
    }
  }

  async loadExtensionAuth(model: ClientModel, id: string): Promise<void> {
    if (!this.active(model, this.generation, this.scope)) return;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    if (!model.features.includes('extension_auth') || !id || !this.detailOwner(model, generation, scope, owner, 'extensions', id)) return;
    try {
      const received = await this.call(model, '/api/v1/extensions/' + segment(id) + '/-/auth'); if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return; this.auth = received;
      if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) { this.authPrompt = {}; this.authFields = []; }
    } catch (error) {
      if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return;
      if (error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
        this.auth = {}; this.authPrompt = {}; this.authFields = [];
      } else this.fail(error as Error);
    }
  }

  async extensionAuthStep(model: ClientModel, id: string, start: boolean): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    if (!model.features.includes('extension_auth') || !this.detailOwner(model, generation, scope, owner, 'extensions', id) || this.saving) return false;
    const prompt = this.authPrompt;
    const step = start ? '' : Wire.text(prompt, 'step');
    const values = start || Wire.text(prompt, 'kind') !== '' ? Wire.payload([], []) : this.promptValues(this.authFields);
    const body = Wire.payload(['step', 'values'], [step, values]);
    this.saving = true; this.error = '';
    try {
      const result = await this.call(model, '/api/v1/extensions/' + segment(id) + '/-/auth/step', 'POST', body);
      if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return false;
      this.authPrompt = result; this.authFields = this.promptInputs(result);
      if (Wire.bool(result, 'done')) await this.loadExtensionAuth(model, id);
      return true;
    } catch (error) { if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) this.fail(error as Error); return false; }
    finally { if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) this.saving = false; }
  }

  async extensionLogout(model: ClientModel, id: string): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    if (!this.detailOwner(model, generation, scope, owner, 'extensions', id) || this.saving) return false;
    this.saving = true; this.error = '';
    try {
      const received = await this.call(model, '/api/v1/extensions/' + segment(id) + '/-/auth/logout', 'POST', Wire.payload([], [])); if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return false; this.auth = received;
      if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) { this.authPrompt = {}; this.authFields = []; }
      return true;
    } catch (error) { if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) this.fail(error as Error); return false; }
    finally { if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) this.saving = false; }
  }

  async loadExtensionCatalog(model: ClientModel, query: string = this.catalogQuery, market: string = this.catalogMarket): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    if (this.page !== 'extensions' || !Wire.bool(this.data, 'markets') || this.owner !== owner) return false;
    this.catalogQuery = query; this.catalogMarket = market; this.error = ''; this.loading = true;
    const params: string[] = [];
    if (query.trim()) params.push('q=' + segment(query.trim()));
    if (market) params.push('market=' + segment(market));
    try {
      const result = await this.read('/api/v1/extensions/-/catalog' + (params.length ? '?' + params.join('&') : ''), model);
      if (!this.active(model, generation, scope) || this.page !== 'extensions' || model.profile.manager !== owner) return false;
      this.catalogMarkets = Wire.rows(result, 'markets');
      this.catalogRows = Wire.rows(result, 'extensions').map((item: Record<string, Object>) =>
        new ManagementRow(Wire.text(item, 'id'), Wire.text(item, 'name', Wire.text(item, 'id')),
          Wire.text(item, 'problem', Wire.text(item, 'version')), item));
      return true;
    } catch (error) { if (this.active(model, generation, scope) && model.profile.manager === owner) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope) && model.profile.manager === owner) this.loading = false; }
  }

  async previewExtension(model: ClientModel, row: ManagementRow): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    const market = Wire.text(row.raw, 'market'), id = row.id;
    if (this.page !== 'extensions' || this.owner !== owner || !this.catalogRows.some((item: ManagementRow) => item.id === id && Wire.text(item.raw, 'market') === market) ||
      !Wire.bool(this.data, 'can_install') || !market || !id || this.saving) return false;
    this.catalogSelectedId = id; this.catalogSelectedMarket = market; this.selectedTarget = 'catalog:' + market + ':' + id;
    this.error = ''; this.preview = {}; this.operation = {}; this.saving = true;
    try {
      const stepped = model.features.includes('extension_operations');
      const keys = ['market', 'extension']; const values: Object[] = [market, id];
      if (stepped) { keys.push('async'); values.push(true); }
      const result = await this.call(model, '/api/v1/extensions/-/catalog/preview', 'POST', Wire.payload(keys, values));
      if (!this.active(model, generation, scope) || model.profile.manager !== owner || this.selectedTarget !== 'catalog:' + market + ':' + id) return false;
      if (stepped) {
        this.operation = Wire.object(result, 'operation');
        const opId = Wire.text(this.operation, 'id');
        if (!opId) throw new Error('protocol');
        if (Wire.text(this.operation, 'state') === 'needs_consent') await this.refreshExtensionOperation(model, opId);
      } else this.preview = result;
      return true;
    } catch (error) { if (this.active(model, generation, scope) && model.profile.manager === owner) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope) && model.profile.manager === owner) this.saving = false; }
  }

  previewReady(): boolean {
    if (!Wire.text(this.preview, 'preview_id') || !Wire.text(this.preview, 'permissions_digest') || Wire.strings(this.preview, 'unresolved').length > 0) return false;
    const expiry = Date.parse(Wire.text(this.preview, 'expires_at'));
    if (Number.isFinite(expiry) && expiry <= Date.now()) return false;
    const bundle = Wire.rows(this.preview, 'bundle');
    if (bundle.some((item: Record<string, Object>) => !Wire.text(item, 'preview_id') || !Wire.text(item, 'permissions_digest') ||
      Wire.strings(item, 'unresolved').length > 0 || Date.parse(Wire.text(item, 'expires_at')) <= Date.now())) return false;
    const bundled = bundle.map((item: Record<string, Object>) => Wire.text(Wire.object(item, 'manifest'), 'id'));
    return Wire.rows(this.preview, 'depends').every((item: Record<string, Object>) => {
      const state = Wire.text(item, 'state');
      return state === 'ok' || ['missing', 'old'].includes(state) && bundled.includes(Wire.text(item, 'id'));
    });
  }

  async confirmExtensionPreview(model: ClientModel): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    const preview = this.preview, id = this.catalogSelectedId, market = this.catalogSelectedMarket;
    const target = 'catalog:' + market + ':' + id;
    if (this.page !== 'extensions' || !id || !market || this.selectedTarget !== target || this.owner !== owner ||
      !this.active(model, generation, scope) || !this.previewReady() || this.saving) return false;
    const upgrade = Wire.bool(preview, 'upgrade');
    const bodyKeys = ['preview_id', 'permissions_digest'], bodyValues: Object[] = [Wire.text(preview, 'preview_id'), Wire.text(preview, 'permissions_digest')];
    bodyKeys.push('bundle'); bodyValues.push(Wire.rows(preview, 'bundle').map((item: Record<string, Object>) =>
      Wire.payload(['preview_id', 'permissions_digest'], [Wire.text(item, 'preview_id'), Wire.text(item, 'permissions_digest')])));
    const stepped = model.features.includes('extension_operations');
    if (stepped) { bodyKeys.push('async'); bodyValues.push(true); }
    this.saving = true; this.error = '';
    try {
      const path = upgrade ? '/api/v1/extensions/' + segment(id) + '/-/upgrade' : '/api/v1/extensions/-/install';
      const result = await this.call(model, path, 'POST', Wire.payload(bodyKeys, bodyValues));
      if (!this.active(model, generation, scope) || model.profile.manager !== owner || this.selectedTarget !== target) return false;
      if (stepped) this.operation = Wire.object(result, 'operation');
      else { this.preview = {}; await this.load('extensions', model); await this.loadExtensionCatalog(model, this.catalogQuery, market); }
      this.preview = {};
      return true;
    } catch (error) { if (this.active(model, generation, scope) && model.profile.manager === owner) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope) && model.profile.manager === owner) this.saving = false; }
  }

  async refreshExtensionOperation(model: ClientModel, id: string = Wire.text(this.operation, 'id')): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    if (!model.features.includes('extension_operations') || this.page !== 'extensions' || !id || this.owner !== owner) return false;
    try {
      const result = await this.read('/api/v1/extensions/-/operations/' + segment(id), model);
      if (!this.active(model, generation, scope) || model.profile.manager !== owner || Wire.text(this.operation, 'id') && Wire.text(this.operation, 'id') !== id) return false;
      this.operation = result;
      const state = Wire.text(result, 'state');
      if (state === 'needs_consent') {
        const preview = Wire.object(result, 'preview');
        if (Object.keys(preview).length) {
          this.preview = preview; this.catalogSelectedId = Wire.text(result, 'extension'); this.catalogSelectedMarket = Wire.text(result, 'market');
          this.selectedTarget = 'catalog:' + this.catalogSelectedMarket + ':' + this.catalogSelectedId;
        }
      } else if (state === 'succeeded') {
        this.preview = {}; this.operation = {}; await this.reloadExtensions(model);
      } else if (['failed', 'canceled'].includes(state)) this.preview = {};
      return true;
    } catch (error) { if (this.active(model, generation, scope) && model.profile.manager === owner) this.fail(error as Error); return false; }
  }

  async cancelExtensionOperation(model: ClientModel): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const id = Wire.text(this.operation, 'id'), generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    if (!id || !this.detailOrCatalogOwner(model, generation, scope, owner) || this.saving) return false;
    this.saving = true; this.error = '';
    try {
      await this.call(model, '/api/v1/extensions/-/operations/' + segment(id), 'DELETE');
      if (!this.active(model, generation, scope) || model.profile.manager !== owner) return false;
      const detail = !!this.selectedId;
      this.operation = {}; this.preview = {}; this.saving = false;
      if (detail) await this.reloadExtensions(model);
      else { await this.load('extensions', model); await this.loadExtensionCatalog(model, this.catalogQuery, this.catalogMarket); }
      return true;
    } catch (error) { if (this.active(model, generation, scope) && model.profile.manager === owner) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope) && model.profile.manager === owner) this.saving = false; }
  }

  async retryExtensionOperation(model: ClientModel): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const id = Wire.text(this.operation, 'id'), generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    if (!id || !Wire.bool(this.operation, 'retryable') || !this.detailOrCatalogOwner(model, generation, scope, owner) || this.saving) return false;
    this.saving = true; this.error = '';
    try {
      const result = await this.call(model, '/api/v1/extensions/-/operations/' + segment(id) + '/retry', 'POST', Wire.payload([], []));
      if (!this.active(model, generation, scope) || model.profile.manager !== owner) return false;
      this.operation = Wire.object(result, 'operation'); return true;
    } catch (error) { if (this.active(model, generation, scope) && model.profile.manager === owner) this.fail(error as Error); return false; }
    finally { if (this.active(model, generation, scope) && model.profile.manager === owner) this.saving = false; }
  }

  private detailOrCatalogOwner(model: ClientModel, generation: number, scope: string, owner: string): boolean {
    return this.active(model, generation, scope) && this.page === 'extensions' && this.owner === owner && model.profile.manager === owner;
  }

  async removeExtension(model: ClientModel): Promise<boolean> {
    if (!this.active(model, this.generation, this.scope)) return false;
    const id = this.selectedId, generation = this.generation, scope = model.scope(), owner = model.profile.manager;
    if (!id || Wire.bool(this.extensionDetail, 'read_only') || !this.detailOwner(model, generation, scope, owner, 'extensions', id) || this.saving || !Wire.text(this.extensionDetail, 'origin').startsWith('market:')) return false;
    this.saving = true; this.error = '';
    try {
      const stepped = model.features.includes('extension_operations');
      const path = '/api/v1/extensions/' + segment(id) + '/-/?keep_data=1' + (stepped ? '&async=1' : '');
      const result = await this.call(model, path, 'DELETE');
      if (!this.detailOwner(model, generation, scope, owner, 'extensions', id)) return false;
      if (stepped) this.operation = Wire.object(result, 'operation');
      else { this.extensionDetail = {}; this.selectedId = ''; this.saving = false; await this.load('extensions', model); }
      return true;
    } catch (error) { if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) this.fail(error as Error); return false; }
    finally { if (this.detailOwner(model, generation, scope, owner, 'extensions', id)) this.saving = false; }
  }

  async loadMoreLedger(model: ClientModel): Promise<void> {
    if (!this.active(model, this.generation, this.scope)) return;
    const next = Wire.identifier(this.data, 'next'); if (!next || this.loading) return;
    const generation = this.generation, scope = this.scope; this.loading = true; this.error = '';
    try {
      const result = await this.read('/api/v1/connectors/sent?limit=50&before=' + segment(next), model);
      if (!this.active(model, generation, scope)) return;
      this.data = result;
      const prior = this.rows;
      this.rows = prior.concat(Wire.rows(result, 'items').map((item: Record<string, Object>) => {
        const target = Wire.object(item, 'target');
        return new ManagementRow(Wire.identifier(item, 'id'), Wire.text(item, 'connector'), Wire.text(target, 'to', Wire.text(target, 'subject', Wire.text(item, 'summary'))), item);
      }));
    } catch (error) { if (this.active(model, generation, scope)) this.fail(error as Error); }
    finally { if (this.active(model, generation, scope)) this.loading = false; }
  }
}
