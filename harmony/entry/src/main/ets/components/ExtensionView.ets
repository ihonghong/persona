import { i18n } from '@kit.LocalizationKit';
import { parseExtensionComposeLink, parseExtensionOpenTarget } from '../core/ExtensionLinks';
import { IconActions } from '../design/IconActions';
import { Colors } from '../design/Colors';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { PhoneStyle } from '../design/PhoneStyle';
import { LengthMetrics, UIUtils } from '@kit.ArkUI';
import type { Binding } from '@kit.ArkUI';
import { reconcileJsonProjection } from '../core/JsonProjection';
import { image } from '@kit.ImageKit';
import { url } from '@kit.ArkTS';
import type { ExtensionPresentation } from '../core/ExtensionPresentation';
import { ExtensionViewRecord } from '../core/ExtensionViewTree';
import type { ExtensionChartRow, ExtensionDiffContextRange, ExtensionDiffDirection, ExtensionDiffExpandRequest } from '../core/ExtensionReviewPayload';
import { boundedImageSize, chartRows, diffContextRanges, diffContextValues, diffExpandRequests, ExtensionImageBudget,
  controlInputAllowed, ExtensionImageLease, ExtensionImageTicket, formatCodeCommentTime, LatestControlValue, lineWindowOffset, multiChoiceValue,
  sliderShouldCommit, threadReplyValues, toggleMultiChoice } from '../core/ExtensionReviewPayload';
import { Wire } from '../models/Wire';
import { PersonaTypeRole, Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { resolveBindableNumber, resolveBindableString, resolveBindableTone, resolveViewVisibility } from '../core/ViewExpr';
import { isV17Chart, parseHeaderThumbnail } from '../core/AssistantChartV17';
import { splitMetricValueUnit } from '../core/ViewV14Render';
import type { MetricValueParts } from '../core/ViewV14Render';
import { AssistantChartV17View } from './AssistantChartV17View';
import { AssistantHTMLCard } from './AssistantHTMLCard';
import {
  AssistantCellStripView,
  AssistantControlBarView,
  AssistantDiagramView,
  AssistantFormulaView,
  AssistantMatrixGridView
} from './AssistantV14Primitives';
import { MarkdownText } from './MarkdownText';
import { AssistantGraphView } from './AssistantGraphView';
import { AssistantTableView } from './AssistantTableView';

function records(value: Object | undefined): ExtensionViewRecord[] {
  if (!Array.isArray(value)) return [];
  return (value as Object[]).map((item: Object) => Wire.record(item));
}

function objectValues(value: Object | undefined): Object[] { return Array.isArray(value) ? value as Object[] : []; }

function commentSideChoices(): ExtensionViewRecord[] {
  const newer: ExtensionViewRecord = { value: 'new' };
  const older: ExtensionViewRecord = { value: 'old' };
  return [newer, older];
}

function codeLineAddress(item: ExtensionViewRecord): string {
  const start = Wire.number(item, 'start_line', 1), text = Wire.text(item, 'text');
  return Wire.text(item, 'line_url').replace('{start}', String(start)).replace('{end}', String(start + displayedLineCount(text) - 1));
}

function diffLineText(value: Object): string { return typeof value === 'string' ? value as string : ''; }

function safeHTTPS(value: string): boolean {
  if (!value || value.length > 4096 || !value.startsWith('https://') || /[\r\n\\]/.test(value)) return false;
  try {
    const parsed: url.URL = url.URL.parseURL(value);
    return parsed.protocol === 'https:' && !!parsed.hostname && !parsed.username && !parsed.password;
  } catch (_) { return false; }
}

function initials(value: string, fallback: string): string {
  const text: string = value || fallback;
  return Array.from(text).slice(0, 2).join('').toUpperCase();
}

function toneColor(value: string): ResourceColor {
  if (value === 'positive') return Colors.positive;
  if (value === 'caution') return Colors.working;
  if (value === 'danger') return Colors.danger;
  return Colors.secondary;
}

function toneWash(value: string): ResourceColor {
  if (value === 'positive') return Colors.unreadWash;
  if (value === 'caution') return Colors.workingWash;
  if (value === 'danger') return Colors.dangerWash;
  return Colors.control;
}

function v35ToneColor(value: string): ResourceColor {
  if (value === 'positive') return Colors.v35TealSage;
  if (value === 'caution') return Colors.v35OchreSand;
  if (value === 'danger') return Colors.v35Terracotta;
  if (value === 'accent') return Colors.v35SlateIndigo;
  return Colors.v35InkSecondary;
}

function v35ToneWash(value: string): ResourceColor {
  if (value === 'positive') return Colors.v35TealFormulaWash;
  if (value === 'caution') return Colors.v35OchreWash;
  if (value === 'danger') return Colors.v35TerracottaWash;
  if (value === 'accent') return Colors.v35SlateTileWash;
  return Colors.v35Wash;
}

function displayedLineCount(value: string): number {
  const rows = value.split('\n').length - (value.endsWith('\n') ? 1 : 0);
  return Math.max(1, rows);
}

interface NativeActionButton {
  action: ExtensionViewRecord;
  key: string;
  title: string;
  event: string;
  role: string;
  tone?: string;
  identity?: string;
  summary: string;
  values: ExtensionViewRecord;
}

interface ExtensionControlFlight {
  queue: LatestControlValue;
  timer: number;
  submitted: string;
  previous: string;
  errorAtStart: string;
  observedBusy: boolean;
  authoritativeView: boolean;
  waitingForModel: boolean;
  awaitingUnlock: boolean;
}

interface ExtensionControlEntry {
  control: ExtensionViewRecord;
  key: string;
}

interface ExtensionLineRequest {
  root: string;
  key: string;
  path: string;
  side: string;
  from: number;
  to: number;
  revision: number;
}

interface ExtensionLineWindow {
  offset: number;
  limit: number;
}

class ExtensionLineState {
  sourceIdentity: string = "";
  result: ExtensionViewRecord = {};
  request: ExtensionLineRequest | undefined = undefined;
  revision: number = -1;
  offset: number = 0;
  limit: number = 500;
  history: ExtensionLineWindow[] = [];
}

/** A picture never receives a Hub token through a web view; extension paths use the authenticated native transport. */
@ComponentV2
struct ExtensionImage {
  @Require @Param ui: ExtensionPresentation;
  @Require @Param budget: ExtensionImageBudget;
  @Param source: ExtensionViewRecord = {};
  @Param active: boolean = true;
  @Param alt: string = '';
  @Param aspect: string = 'landscape';
  @Param fit: string = 'fill';
  @Param imageHeight: number = 180;
  @Param boxWidth: number = 0;
  @Param boxRadius: number = 0;
  @Param collapseOnError: boolean = false;
  @Local pixels: image.PixelMap | undefined = undefined;
  @Local loading: boolean = false;
  @Local failed: boolean = false;
  @Local remote: string = '';
  @Local private env: NativeEnvironment = nativeEnvironment;
  private visible: boolean = false;
  private generation: number = 0;
  private sourceKey: string = '';
  private ticket: ExtensionImageTicket | undefined = undefined;
  private lease: ExtensionImageLease | undefined = undefined;

  aboutToAppear(): void { this.sourceKey = this.sourceIdentity(); if (this.active && this.visible) this.load(); }
  aboutToDisappear(): void { this.visible = false; this.releaseImage(); }
  @Monitor('source', 'source.path', 'source.url') sourceChanged(): void { this.reset(); }
  @Monitor('active') activeChanged(): void { if (this.active) { if (this.visible) this.load(); } else this.releaseImage(); }

  private reset(): void {
    const next = this.sourceIdentity();
    if (next === this.sourceKey) return;
    this.sourceKey = next; this.releaseImage(); this.failed = false;
    if (this.active && this.visible) this.load();
  }

  private sourceIdentity(): string { return Wire.text(this.source, 'path') + '\u0000' + Wire.text(this.source, 'url'); }

  private releaseImage(): void {
    this.generation++;
    const ticket = this.ticket; this.ticket = undefined;
    if (ticket) this.budget.cancel(ticket);
    const lease = this.lease; this.lease = undefined; lease?.release();
    this.pixels?.release(); this.pixels = undefined;
    this.remote = ''; this.loading = false;
  }

  private async load(): Promise<void> {
    if (!this.active || !this.visible || this.loading || this.pixels || this.remote || this.failed) return;
    const path = Wire.text(this.source, 'path'), address = Wire.text(this.source, 'url');
    const generation = ++this.generation;
    this.loading = true;
    const ticket = this.budget.request(this.displayPixelBudget()); this.ticket = ticket;
    let lease: ExtensionImageLease | undefined = undefined;
    let retained = false;
    let stream: image.ImageSource | undefined;
    try {
      lease = await ticket.promise;
      if (!lease || !this.isCurrent(generation)) return;
      this.ticket = undefined;
      if (!path && safeHTTPS(address)) {
        this.lease = lease; lease.finishLoad(); this.remote = address; retained = true; return;
      }
      if (!path) { this.failed = true; return; }
      const data = await this.ui.imageBytes(path);
      if (!this.isCurrent(generation)) return;
      stream = image.createImageSource(data);
      const info = await stream.getImageInfo();
      if (info.size.width <= 0 || info.size.height <= 0 || info.size.width * info.size.height > 40000000) throw new Error('invalid_image');
      const size = boundedImageSize(info.size.width, info.size.height, this.displayPixelBudget());
      if (size.width <= 0 || size.height <= 0) throw new Error('invalid_image');
      const pixels = await stream.createPixelMap({ desiredSize: { width: size.width, height: size.height } });
      if (!this.isCurrent(generation)) { await pixels.release(); return; }
      this.lease = lease; lease.finishLoad(); this.pixels = pixels; retained = true;
    } catch (_) {
      if (this.isCurrent(generation)) this.failed = true;
    } finally {
      await stream?.release();
      if (!retained) lease?.release();
      if (generation === this.generation) this.loading = false;
    }
  }

  private isCurrent(generation: number): boolean { return this.active && this.visible && generation === this.generation; }

  private imageAspectRatio(): number {
    if (this.aspect === 'square') return 1;
    if (this.aspect === 'wide') return 16 / 9;
    if (this.aspect === 'portrait') return 3 / 4;
    return 4 / 3;
  }

  private displayPixelBudget(): number {
    const width = Math.max(1, Math.round(this.imageHeight * this.imageAspectRatio()));
    return boundedImageSize(width, this.imageHeight).pixels;
  }

  build() {
    Column() {
      if (!this.collapseOnError || !this.failed) {
        if (this.pixels) Image(this.pixels).width('100%').height(this.imageHeight)
          .objectFit(this.fit === 'fit' ? ImageFit.Contain : ImageFit.Cover).accessibilityText(this.alt)
        else if (this.remote) Image(this.remote).width('100%').height(this.imageHeight)
          .objectFit(this.fit === 'fit' ? ImageFit.Contain : ImageFit.Cover).accessibilityText(this.alt)
          .onError((): void => { this.failed = true; })
        else if (this.loading) LoadingProgress().width(Tokens.touch).height(Tokens.touch)
        else Text(this.alt || tr('extension_ui_image_unavailable'))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
          .fontColor(Colors.secondary)
          .textAlign(TextAlign.Center)
          .maxLines(3)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .width('100%')
          .constraintSize({ minHeight: this.imageHeight })
          .padding(Tokens.inset)
          .backgroundColor(Colors.control)
      }
    }
    .width(this.collapseOnError && this.failed ? 0 : (this.boxWidth > 0 ? this.boxWidth : '100%'))
    .height(this.collapseOnError && this.failed ? 0 : (this.boxWidth > 0 ? this.imageHeight : undefined))
    .aspectRatio(this.collapseOnError && this.failed ? undefined : (this.boxWidth > 0 ? undefined : this.imageAspectRatio()))
    .borderRadius(this.boxRadius > 0 ? this.boxRadius : 0)
    .clip(this.boxRadius > 0)
    .visibility(this.collapseOnError && this.failed ? Visibility.None : Visibility.Visible)
      .onVisibleAreaChange([0, 1], (visible: boolean, ratio: number) => {
        const next = visible && ratio > 0;
        if (this.visible === next) return;
        this.visible = next;
        if (next && this.active) this.load();
        else if (!next) this.releaseImage();
      })
  }
}

/** Native renderer for extension views. Unknown nodes stay visible as a safe plain-text notice. */
@ComponentV2
export struct ExtensionView {
  @Require @Param model: ExtensionPresentation;
  @Param compact: boolean = false;
  @Param active: boolean = true;
  @Param showTitle: boolean = true;
  @Param unified: boolean = false;
  @Param stripLeadingStatus: boolean = false;
  @Event onLink: (address: string) => void = (_address: string): void => {};
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private paneWidth: number = 0;
  @Local presentedView: ExtensionViewRecord | undefined = undefined;
  @Local projectionError: boolean = false;
  @Local projectionGeneration: number = 0;
  private projectionOwner: ExtensionPresentation | undefined = undefined;
  private projectionScope: string = '';
  private menuEpoch: number = 0;
  @Local searchDraft: string = '';
  @Local filterDraft: string = '';
  @Local tabDraft: string = '';
  @Local localValues: Record<string, string> = {};
  @Local lineResultsRevision: number = 0;
  @Local linePagingRevision: number = 0;
  private imageBudget: ExtensionImageBudget = new ExtensionImageBudget(2, 64, 4000000);
  private controlFlights: Map<string, ExtensionControlFlight> = new Map();
  private controlServerValues: Map<string, string> = new Map();
  private controlView: string = '';
  private lineStates: Map<string, ExtensionLineState> = new Map();
  private lineOwner: ExtensionPresentation | undefined = undefined;
  private lineRoot: string = '';
  private lineIdentityView: ExtensionViewRecord | undefined = undefined;
  private lineIdentityRevision: number = -1;
  private lineIdentities: Map<string, string> = new Map();
  private toolbarView: string = '';
  private searchIdentity: string = '';
  private filterIdentity: string = '';
  private tabIdentity: string = '';
  private searchDirty: boolean = false;
  private filterDirty: boolean = false;
  private tabDirty: boolean = false;
  private searchTimer: number = -1;

  aboutToAppear(): void { this.syncProjection(); this.lineResultsRevision = this.model.lineResultRevision; this.syncToolbar(); this.syncControls(); }
  aboutToDisappear(): void { this.menuEpoch++; this.clearSearchTimer(); this.cancelControlFlights(); }
  @Monitor('active') visibilityChanged(): void {
    if (this.active) { this.syncProjection(); this.syncToolbar(); this.syncControls(); this.resumeControlFlights(); }
    else { this.menuEpoch++; this.clearSearchTimer(); this.cancelControlFlights(); }
  }
  @Monitor('model', 'model.revision', 'model.viewVersion') viewChanged(): void { this.syncProjection(); this.syncToolbar(); this.syncControls(); this.settleControlFlights(); }
  @Monitor('model.busy', 'model.error') actionStateChanged(): void {
    if (this.model.busy) for (const state of this.controlFlights.values()) if (state.queue.inFlight()) state.observedBusy = true;
    this.settleControlFlights();
  }
  @Monitor('model.lineResultRevision') lineResultsChanged(): void { this.lineResultsRevision = this.model.lineResultRevision; }

  private renderView(): ExtensionViewRecord { return this.presentedView || this.model.view; }
  private syncProjection(): void {
    const scope = this.model.presentationKey || this.rootKey();
    if (!this.presentedView || this.projectionOwner !== this.model || this.projectionScope !== scope) {
      this.clearSearchTimer(); this.cancelControlFlights(); this.controlFlights.clear(); this.controlServerValues.clear();
      this.controlView = ''; this.localValues = {}; this.toolbarView = '';
      this.searchIdentity = ''; this.filterIdentity = ''; this.tabIdentity = '';
      this.searchDirty = false; this.filterDirty = false; this.tabDirty = false;
      this.lineStates.clear(); this.lineIdentities.clear(); this.lineIdentityView = undefined; this.lineIdentityRevision = -1;
      this.projectionOwner = this.model; this.projectionScope = scope; this.projectionGeneration++;
      this.presentedView = UIUtils.makeObserved<ExtensionViewRecord>({});
    }
    try { reconcileJsonProjection(this.presentedView, this.model.view); this.projectionError = false; }
    catch (_) { this.clearSearchTimer(); this.cancelControlFlights(); this.controlFlights.clear(); this.projectionError = true; }
  }

  private clearSearchTimer(): void { if (this.searchTimer !== -1) clearTimeout(this.searchTimer); this.searchTimer = -1; }
  private toolbarIdentity(name: string): string {
    const part = Wire.object(this.renderView(), name), choices = this.choices(part['choices'] || part['items']);
    return JSON.stringify([this.rootKey(), Wire.text(this.renderView(), 'title'), Wire.text(part, 'name'), Wire.text(part, 'key'),
      Wire.text(Wire.object(part, 'action'), 'id'), choices.map((choice: Record<string, Object>) => Wire.text(choice, 'value'))]);
  }
  private syncToolbar(): void {
    const encoded = JSON.stringify(this.renderView());
    if (encoded === this.toolbarView) return;
    this.toolbarView = encoded;
    const searchIdentity = this.toolbarIdentity('search'), filterIdentity = this.toolbarIdentity('filter'), tabIdentity = this.toolbarIdentity('tabs');
    const search = Wire.object(this.renderView(), 'search'), filter = Wire.object(this.renderView(), 'filter'), tabs = Wire.object(this.renderView(), 'tabs');
    const searchValue = Wire.text(search, 'value'), filterValue = Wire.text(filter, 'value'), tabValue = Wire.text(tabs, 'value');
    if (searchIdentity !== this.searchIdentity) { this.searchIdentity = searchIdentity; this.searchDraft = searchValue; this.searchDirty = false; }
    else if (this.searchDirty) { if (searchValue === this.searchDraft) this.searchDirty = false; }
    else this.searchDraft = searchValue;
    if (filterIdentity !== this.filterIdentity) { this.filterIdentity = filterIdentity; this.filterDraft = filterValue; this.filterDirty = false; }
    else if (this.filterDirty) { if (filterValue === this.filterDraft) this.filterDirty = false; }
    else this.filterDraft = filterValue;
    if (tabIdentity !== this.tabIdentity) { this.tabIdentity = tabIdentity; this.tabDraft = tabValue; this.tabDirty = false; }
    else if (this.tabDirty) { if (tabValue === this.tabDraft) this.tabDirty = false; }
    else this.tabDraft = tabValue;
  }
  private sections(): ExtensionViewRecord[] {
    const raw = records(this.renderView()['sections']);
    if (this.stripLeadingStatus && raw.length > 0 && Wire.text(raw[0], 'key') === 'status') {
      return raw.slice(1);
    }
    return raw;
  }
  private itemKey(section: ExtensionViewRecord, sectionIndex: number, item: ExtensionViewRecord, itemIndex: number): string {
    return Wire.text(item, 'key', '@item:' + String(sectionIndex) + ':' + String(itemIndex));
  }
  private sectionKey(section: ExtensionViewRecord, sectionIndex: number): string {
    return Wire.text(section, 'key', '@section:' + String(sectionIndex));
  }
  private rootKey(): string { return this.model.getSnapshot()?.root_key || '@root'; }
  private sectionItems(section: ExtensionViewRecord): ExtensionViewRecord[] { return records(section['items']); }
  private allowedLink(address: string): boolean {
    return safeHTTPS(address) || !!parseExtensionComposeLink(address) || !!parseExtensionOpenTarget(address);
  }
  private link(address: string): void {
    if (this.model.isContextEvidence !== true && this.allowedLink(address)) {
      this.onLink(address);
    }
  }
  private runAction(action: ExtensionViewRecord, key: string, event: string = 'press', values: ExtensionViewRecord = {}, role: string = '', title: string = ''): void {
    if (this.model.isContextEvidence === true) return;
    const id = Wire.text(action, 'id');
    const isLocalSet = Object.keys(Wire.object(action, 'set')).length > 0;
    if (!id || (!isLocalSet && !this.model.canInteract())) return;
    const payload: ExtensionViewRecord = {};
    for (const name of Object.keys(values)) payload[name] = values[name];
    if (role) payload['__role'] = role;
    if (this.reuseLineResult(key, payload)) return;
    const lineRequest = this.rememberLineRequest(key, payload);
    void this.model.performAction(key, id, event, payload, title).catch((): void => {
      if (lineRequest) {
        const state = this.lineState(key, lineRequest.path);
        if (state.request === lineRequest) state.request = undefined;
      }
    });
  }
  private rememberLineRequest(key: string, values: ExtensionViewRecord): ExtensionLineRequest | undefined {
    const path = Wire.text(values, 'path');
    if (!path) return undefined;
    const rawFrom = values['from'], rawTo = values['to'];
    const from = typeof rawFrom === 'number' ? rawFrom : typeof rawFrom === 'string' ? Number(rawFrom) : 0;
    const to = typeof rawTo === 'number' ? rawTo : typeof rawTo === 'string' && rawTo !== 'end' ? Number(rawTo) : 0;
    const request: ExtensionLineRequest = {
      root: this.rootKey(), key: key, path: path, side: Wire.text(values, 'side'),
      from: Number.isSafeInteger(from) && from > 0 ? from : 0,
      to: Number.isSafeInteger(to) && to > 0 ? to : 0,
      revision: this.lineResultsRevision
    };
    this.lineState(key, path).request = request;
    return request;
  }
  private setLocal(name: string, value: string): void {
    const next: Record<string, string> = {};
    for (const key of Object.keys(this.localValues)) next[key] = this.localValues[key];
    next[name] = value; this.localValues = next;
  }
  private local(name: string, fallback: string): string { return Object.keys(this.localValues).includes(name) ? this.localValues[name] : fallback; }
  private choices(value: Object | undefined): Record<string, Object>[] { return records(value); }
  private choiceTitle(choice: Record<string, Object>): string { return Wire.text(choice, 'title', Wire.text(choice, 'value')); }
  private choiceOptions(choices: Record<string, Object>[]): SelectOption[] {
    return choices.map((choice: Record<string, Object>): SelectOption => ({ value: this.choiceTitle(choice) }));
  }
  private choiceIndex(choices: Record<string, Object>[], value: string): number {
    const found = choices.findIndex((choice: Record<string, Object>) => Wire.text(choice, 'value') === value);
    return found < 0 ? 0 : found;
  }
  private fieldName(item: ExtensionViewRecord): string { return Wire.text(item, 'name'); }
  private safeActionValues(name: string, value: string): ExtensionViewRecord {
    const result: ExtensionViewRecord = {}; if (name) result[name] = value; return result;
  }
  private controlIdentity(control: ExtensionViewRecord, key: string): string { return this.rootKey() + ':' + key + ':' + Wire.text(control, 'name'); }
  private serverControlValue(control: ExtensionViewRecord): string {
    const value = control['value']; return value === undefined ? String(Wire.number(control, 'value')) : String(value);
  }
  private controlCanEdit(control: ExtensionViewRecord, key: string): boolean {
    const state = this.controlFlights.get(this.controlIdentity(control, key));
    return controlInputAllowed(Wire.bool(control, 'disabled'), this.active, this.model.canInteract(), this.model.busy,
      !!state && state.queue.inFlight(), !!state && state.observedBusy, !state || this.model.error === state.errorAtStart);
  }
  private controlDraft(control: ExtensionViewRecord, key: string): string {
    const name = this.controlIdentity(control, key);
    return this.local(name, this.serverControlValue(control));
  }
  private controlDisplay(control: ExtensionViewRecord, key: string): string {
    const value = this.controlDraft(control, key);
    if (value === this.serverControlValue(control) && Wire.text(control, 'display')) return Wire.text(control, 'display');
    return value + Wire.text(control, 'unit');
  }
  private ensureControlFlight(identity: string, value: string): ExtensionControlFlight {
    const existing = this.controlFlights.get(identity); if (existing) return existing;
    const state: ExtensionControlFlight = { queue: new LatestControlValue(value), timer: -1, submitted: '', previous: value,
      errorAtStart: '', observedBusy: false, authoritativeView: false, waitingForModel: false, awaitingUnlock: false };
    this.controlFlights.set(identity, state); return state;
  }
  private controlsInView(): Map<string, ExtensionControlEntry> {
    const result = new Map<string, ExtensionControlEntry>();
    const add = (control: ExtensionViewRecord, key: string): void => {
      const identity = this.controlIdentity(control, key);
      if (Wire.text(control, 'name')) result.set(identity, { control: control, key: key });
    };
    const sections = this.sections();
    for (let sectionIndex = 0; sectionIndex < sections.length; sectionIndex++) {
      const section = sections[sectionIndex], items = this.sectionItems(section);
      for (let itemIndex = 0; itemIndex < items.length; itemIndex++) {
        const item = items[itemIndex], key = this.itemKey(section, sectionIndex, item, itemIndex);
        if (Wire.text(item, 'type') === 'row' && Wire.has(item, 'control')) add(Wire.object(item, 'control'), key);
        if (['grid', 'carousel'].includes(Wire.text(item, 'type'))) {
          const tiles = this.choices(item['tiles']);
          for (let tileIndex = 0; tileIndex < tiles.length; tileIndex++) {
            const tile = tiles[tileIndex]; if (Wire.has(tile, 'control')) add(Wire.object(tile, 'control'), this.tileKey(key, tile, tileIndex));
          }
        }
      }
    }
    return result;
  }
  private syncControls(): void {
    const encodedView = JSON.stringify(this.renderView()), viewChanged = encodedView !== this.controlView;
    this.controlView = encodedView;
    const current = this.controlsInView(), present = new Set<string>();
    for (const identity of current.keys()) {
      const entry = current.get(identity); if (!entry) continue;
      present.add(identity);
      const serverValue = this.serverControlValue(entry.control), previous = this.controlServerValues.get(identity);
      const changed = previous !== undefined && previous !== serverValue;
      this.controlServerValues.set(identity, serverValue);
      const state = this.ensureControlFlight(identity, serverValue);
      if (state.queue.inFlight()) { if (viewChanged) state.authoritativeView = true; continue; }
      if (changed || viewChanged && state.queue.hasQueued()) {
        if (state.timer !== -1) clearTimeout(state.timer);
        state.timer = -1; state.queue.discardPending(serverValue); this.setLocal(identity, serverValue); continue;
      }
      if (state.queue.hasQueued()) continue;
      state.queue.discardPending(serverValue); this.setLocal(identity, serverValue);
    }
    for (const identity of Array.from(this.controlFlights.keys())) {
      if (present.has(identity)) continue;
      const state = this.controlFlights.get(identity); if (!state) continue;
      if (state.timer !== -1) clearTimeout(state.timer);
      state.queue.fail(''); this.controlFlights.delete(identity); this.removeLocal(identity);
      this.controlServerValues.delete(identity);
    }
  }
  private removeLocal(name: string): void {
    if (!Object.keys(this.localValues).includes(name)) return;
    const next: Record<string, string> = {};
    for (const key of Object.keys(this.localValues)) if (key !== name) next[key] = this.localValues[key];
    this.localValues = next;
  }
  private queueControlValue(control: ExtensionViewRecord, key: string, value: string, delay: number): void {
    if (!this.controlCanEdit(control, key)) return;
    const identity = this.controlIdentity(control, key), state = this.ensureControlFlight(identity, this.serverControlValue(control));
    if (!state.queue.hasQueued() && (state.queue.inFlight() ? value === state.submitted : value === state.queue.value())) return;
    state.queue.queue(value, delay === 0); this.setLocal(identity, value);
    if (state.timer !== -1) clearTimeout(state.timer);
    state.timer = -1;
    if (delay > 0) {
      state.timer = setTimeout(() => { state.timer = -1; state.queue.markReady(); this.flushControl(control, key, state); }, delay);
    } else if (delay === 0) this.flushControl(control, key, state);
  }
  private releaseSlider(control: ExtensionViewRecord, key: string): void {
    const identity = this.controlIdentity(control, key), state = this.controlFlights.get(identity);
    if (state) { state.queue.markReady(); this.flushControl(control, key, state); }
  }
  private stepControl(control: ExtensionViewRecord, key: string, direction: number): void {
    const current = Number(this.controlDraft(control, key)), step = Wire.number(control, 'step', 1);
    const min = Wire.number(control, 'min', -9007199254740991), max = Wire.number(control, 'max', 9007199254740991);
    const next = Math.max(min, Math.min(max, current + step * direction));
    this.queueControlValue(control, key, String(next), 600);
  }
  private flushControl(control: ExtensionViewRecord, key: string, state: ExtensionControlFlight): void {
    if (!this.active || !this.model.canInteract() || state.queue.inFlight()) return;
    const value = state.queue.take(); if (value === undefined) return;
    this.sendControlValue(control, key, this.controlIdentity(control, key), state, value);
  }
  private sendControlValue(control: ExtensionViewRecord, key: string, identity: string, state: ExtensionControlFlight, value: string): void {
    const action = Wire.object(control, 'action'), actionId = Wire.text(action, 'id');
    if (!actionId || !this.model.canInteract() || !this.active) { state.queue.fail(this.serverControlValue(control)); this.setLocal(identity, this.serverControlValue(control)); return; }
    state.previous = state.queue.value(); state.submitted = value; state.errorAtStart = this.model.error;
    state.observedBusy = this.model.busy; state.authoritativeView = false; state.waitingForModel = false; state.awaitingUnlock = false;
    this.setLocal(identity, value);
    this.model.performAction(key, actionId, 'change', this.safeActionValues(Wire.text(control, 'name'), value))
      .then((): void => {
        if (this.controlFlights.get(identity) !== state || !state.queue.inFlight()) return;
        if (this.model.busy) { state.observedBusy = true; state.waitingForModel = true; return; }
        this.finishControl(identity, state);
      }).catch((): void => this.failControl(identity, state));
    if (this.model.busy) state.observedBusy = true;
  }
  private uncertainAction(error: string): boolean {
    return error.includes('uncertain') || error.includes('ambiguous') || error.includes('receipt_timeout') || error === 'manager_unavailable';
  }
  private failedAction(error: string): boolean {
    return ['request_updated', 'extension_ui_action_stale', 'extension_ui_action_rejected', 'extension_ui_value_invalid',
      'extension_ui_queue_limit'].includes(error);
  }
  private settleControlFlights(): void {
    if (!this.active) return;
    const controls = this.controlsInView();
    for (const identity of this.controlFlights.keys()) {
      const state = this.controlFlights.get(identity); if (!state) continue;
      const entry = controls.get(identity); if (!entry) continue;
      if (state.queue.inFlight() && !this.model.busy && state.awaitingUnlock && this.model.canInteract()) {
        state.awaitingUnlock = false; this.finishControl(identity, state); continue;
      }
      if (state.queue.inFlight() && !this.model.busy && state.waitingForModel && state.observedBusy) this.finishControl(identity, state);
      else if (!state.queue.inFlight() && state.queue.hasQueued() && state.timer === -1 && this.model.canInteract())
        this.flushControl(entry.control, entry.key, state);
    }
  }
  private finishControl(identity: string, state: ExtensionControlFlight): void {
    if (this.controlFlights.get(identity) !== state || !state.queue.inFlight()) return;
    const error = this.model.error;
    if (error && error !== state.errorAtStart) {
      if (this.uncertainAction(error) && this.active) { state.awaitingUnlock = true; state.waitingForModel = false; return; }
      if (this.failedAction(error)) { this.failControl(identity, state); return; }
    }
    const entry = this.controlsInView().get(identity), serverValue = entry ? this.serverControlValue(entry.control) : state.submitted;
    const accepted = state.authoritativeView || serverValue !== state.previous ? serverValue : state.submitted;
    const next = state.queue.complete(accepted);
    state.waitingForModel = false; state.awaitingUnlock = false; state.observedBusy = false; state.authoritativeView = false;
    if (next !== undefined && entry) { this.setLocal(identity, next); this.sendControlValue(entry.control, entry.key, identity, state, next); }
    else if (state.queue.hasQueued()) this.setLocal(identity, state.queue.queuedValue());
    else this.setLocal(identity, accepted);
  }
  private failControl(identity: string, state: ExtensionControlFlight): void {
    if (this.controlFlights.get(identity) !== state) return;
    const entry = this.controlsInView().get(identity), serverValue = entry ? this.serverControlValue(entry.control) : state.previous;
    state.queue.fail(serverValue); state.waitingForModel = false; state.awaitingUnlock = false; state.observedBusy = false; state.authoritativeView = false;
    if (state.timer !== -1) clearTimeout(state.timer);
    state.timer = -1; this.setLocal(identity, serverValue);
  }
  private cancelControlFlights(): void {
    const controls = this.controlsInView();
    for (const identity of this.controlFlights.keys()) {
      const state = this.controlFlights.get(identity); if (!state) continue;
      if (state.timer !== -1) clearTimeout(state.timer);
      state.timer = -1;
      const entry = controls.get(identity), serverValue = entry ? this.serverControlValue(entry.control) : state.previous;
      state.queue.fail(serverValue); state.waitingForModel = false; state.awaitingUnlock = false; state.observedBusy = false; state.authoritativeView = false;
      this.setLocal(identity, serverValue);
    }
  }
  private resumeControlFlights(): void { this.settleControlFlights(); }
  private mergedActionValues(base: ExtensionViewRecord, name: string, value: Object): ExtensionViewRecord {
    const result: ExtensionViewRecord = {};
    for (const field of Object.keys(base)) result[field] = base[field];
    if (name) result[name] = value;
    return result;
  }

  private isCompact(): boolean {
    return this.compact || this.env.isCompactSlab || Tokens.isCompactWidth(this.paneWidth);
  }
  private textNodeRole(style: string): PersonaTypeRole {
    if (style === 'title') return 'pageTitle';
    if (style === 'headline') return 'cardTitle';
    if (style === 'caption') return 'caption';
    if (style === 'secondary') return 'secondary';
    if (style === 'code') return 'inlineCode';
    return 'bodyReading';
  }

  private bindText(item: ExtensionViewRecord, key: string, fallback: string = ''): string {
    const _rev = this.model.dataModelRevision || 0;
    return resolveBindableString(item[key], this.model.dataModel || {}, fallback);
  }
  private bindNumber(item: ExtensionViewRecord, key: string, fallback: number = 0): number {
    const _rev = this.model.dataModelRevision || 0;
    return resolveBindableNumber(item[key], this.model.dataModel || {}, fallback);
  }
  private bindTone(item: ExtensionViewRecord, key: string, fallback: string = ''): string {
    const _rev = this.model.dataModelRevision || 0;
    return resolveBindableTone(item[key], this.model.dataModel || {}, fallback);
  }
  private metricParts(raw: string): MetricValueParts | undefined {
    return splitMetricValueUnit(raw);
  }
  private actionEnabled(action: ExtensionViewRecord): boolean {
    if (this.model.isContextEvidence === true) return false;
    if (Object.keys(Wire.object(action, 'set')).length > 0) return this.active;
    return this.model.canInteract();
  }

  @Builder private badgeView(badge: ExtensionViewRecord) {
    if (this.bindText(badge, 'text')) {
      if (this.unified) {
        Text(this.bindText(badge, 'text'))
          .fontSize(Tokens.typeSize('badge', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('badge'))
          .maxFontScale(Tokens.typeMaxScale('badge'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(FontWeight.Medium)
          .fontColor(v35ToneColor(this.bindTone(badge, 'tone')))
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .padding({ left: Tokens.gap, right: Tokens.gap, top: Tokens.fine, bottom: Tokens.fine })
          .backgroundColor(v35ToneWash(this.bindTone(badge, 'tone')))
          .borderRadius(Tokens.radiusCapsule)
      } else {
        Text(this.bindText(badge, 'text'))
          .fontSize(Tokens.typeSize('badge', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('badge'))
          .maxFontScale(Tokens.typeMaxScale('badge'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(FontWeight.Medium)
          .fontColor(toneColor(this.bindTone(badge, 'tone')))
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .padding({ left: Tokens.gap, right: Tokens.gap, top: Tokens.fine, bottom: Tokens.fine })
          .backgroundColor(toneWash(this.bindTone(badge, 'tone')))
          .borderRadius(Tokens.radiusCapsule)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusCapsule })
      }
    }
  }

  @Builder private spark(value: ExtensionViewRecord) {
    Row({ space: Tokens.fine }) {
      ForEach(this.numberValues(value, 'values').slice(0, 16), (point: number, index: number) => {
        Column() {}.width(4).height(Math.max(3, Math.min(18, Math.abs(point) + 3)))
          .backgroundColor(toneColor(Wire.text(value, 'tone'))).borderRadius(Tokens.fine)
      }, (point: number, index: number) => String(index) + ':' + String(point))
    }.height(20).alignItems(VerticalAlign.Bottom)
  }
  private numberValues(value: ExtensionViewRecord, name: string): number[] {
    if (!Array.isArray(value[name])) return [];
    return (value[name] as Object[]).filter((item: Object) => typeof item === 'number' && Number.isFinite(item as number)).map((item: Object) => item as number);
  }

  @Builder private toolbarSearchInput() {
    Search({ value: this.searchDraft, placeholder: Wire.text(Wire.object(this.renderView(), 'search'), 'placeholder', tr('search')) })
      .textFont({ size: Tokens.typeSize('bodyUi', this.isCompact()) })
      .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact()) })
      .fontColor(Colors.ink)
      .placeholderColor(Colors.secondary)
      .minFontScale(Tokens.typeMinScale('bodyUi'))
      .maxFontScale(Tokens.typeMaxScale('bodyUi'))
      .constraintSize({ minHeight: Tokens.touch })
      .onChange((value: string) => { this.searchDraft = value; this.searchDirty = true; this.clearSearchTimer(); this.searchTimer = setTimeout(() => {
        this.searchTimer = -1; this.runAction(Wire.object(Wire.object(this.renderView(), 'search'), 'action'), this.rootKey(), 'change', this.safeActionValues('q', value));
      }, 300); })
  }

  @Builder private toolbarFilterSelect() {
    if (this.choices(Wire.object(this.renderView(), 'filter')['choices']).length) Select(this.choiceOptions(this.choices(Wire.object(this.renderView(), 'filter')['choices'])))
      .attributeModifier(SelectStyles.inline)
      .value(this.filterTitle(this.choices(Wire.object(this.renderView(), 'filter')['choices']), this.filterDraft))
      .enabled(this.model.canInteract())
      .onSelect((index: number) => {
        const choice = this.choices(Wire.object(this.renderView(), 'filter')['choices'])[index]; if (!choice) return;
        this.filterDraft = Wire.text(choice, 'value'); this.filterDirty = true;
        const values = this.safeActionValues(Wire.text(Wire.object(this.renderView(), 'filter'), 'name'), this.filterDraft);
        if (Wire.has(this.renderView(), 'search')) values['q'] = this.searchDraft;
        this.runAction(Wire.object(Wire.object(this.renderView(), 'filter'), 'action'), this.rootKey(), 'change', values);
      })
  }

  @Builder private toolbarContent() {
    if (Wire.has(this.renderView(), 'search') || Wire.has(this.renderView(), 'filter')) {
      if (this.isCompact() && Wire.has(this.renderView(), 'search') && Wire.has(this.renderView(), 'filter')) {
        Column({ space: Tokens.gap }) {
          this.toolbarSearchInput()
          this.toolbarFilterSelect()
        }.width('100%').alignItems(HorizontalAlign.Start).padding({ top: Tokens.gap, bottom: Tokens.gap })
      } else {
        Row({ space: Tokens.gap }) {
          if (Wire.has(this.renderView(), 'search')) this.toolbarSearchInput()
          if (Wire.has(this.renderView(), 'filter')) this.toolbarFilterSelect()
        }.width('100%').alignItems(VerticalAlign.Center).padding({ top: Tokens.gap, bottom: Tokens.gap })
      }
    }
    if (Wire.has(this.renderView(), 'tabs')) {
      Scroll() {
        Row({ space: Tokens.fine }) {
          ForEach(this.choices(Wire.object(this.renderView(), 'tabs')['items']), (tab: Record<string, Object>, index: number) => {
            Button(this.choiceTitle(tab), { buttonStyle: Wire.text(tab, 'value') === this.tabDraft ? ButtonStyleMode.NORMAL : ButtonStyleMode.TEXTUAL })
              .fontSize(Tokens.typeSize('buttonSecondary', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
              .constraintSize({ minHeight: Tokens.touch })
              .padding({ left: Tokens.inset, right: Tokens.inset, top: Tokens.gap, bottom: Tokens.gap })
              .enabled(this.model.canInteract()).onClick(() => {
                Haptics.selection();
                this.tabDraft = Wire.text(tab, 'value'); this.tabDirty = true;
                const values = this.safeActionValues(Wire.text(Wire.object(this.renderView(), 'tabs'), 'name'), this.tabDraft);
                if (Wire.has(this.renderView(), 'search')) values['q'] = this.searchDraft;
                this.runAction(Wire.object(Wire.object(this.renderView(), 'tabs'), 'action'), this.rootKey(), 'change', values);
              })
          }, (tab: Record<string, Object>, index: number) => Wire.text(tab, 'value', String(index)))
        }
      }.scrollable(ScrollDirection.Horizontal).scrollBar(BarState.Off).width('100%')
    }
  }
  private filterTitle(choices: Record<string, Object>[], value: string): string {
    const found = choices.find((choice: Record<string, Object>) => Wire.text(choice, 'value') === value);
    return found ? this.choiceTitle(found) : Wire.text(Wire.object(this.renderView(), 'filter'), 'title', value);
  }

  @Builder private v35InlineButton(item: ExtensionViewRecord, key: string) {
    if (Wire.text(Wire.object(item, 'action'), 'id')) {
      Button(Wire.text(item, 'title') || Wire.text(Wire.object(item, 'action'), 'id'), { type: ButtonType.Capsule, stateEffect: true })
        .fontSize(Tokens.typeSize('caption', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontWeight(FontWeight.Medium)
        .labelStyle({ maxLines: 2, overflow: TextOverflow.Ellipsis })
        .fontColor(
          Wire.text(item, 'role') === 'destructive'
            ? Colors.v35Terracotta
            : (Wire.bool(Wire.object(item, 'action'), 'submit') ? Colors.v35InkInverse : Colors.v35Ink)
        )
        .backgroundColor(
          Wire.bool(Wire.object(item, 'action'), 'submit') ? Colors.v35Ink : Colors.v35ButtonBg
        )
        .constraintSize({ minHeight: Tokens.touch })
        .accessibilityText(Wire.text(item, 'title') || Wire.text(Wire.object(item, 'action'), 'id'))
        .padding({ left: 16, right: 16, top: 8, bottom: 8 })
        .enabled(this.actionEnabled(Wire.object(item, 'action')))
        .onClick((): void => {
          Haptics.tap();
          this.runAction(Wire.object(item, 'action'), key, 'press', {}, Wire.text(item, 'role'), Wire.text(item, 'title'));
        })
    }
  }

  private visibleInModel(node: ExtensionViewRecord): boolean {
    const _revision = this.model.dataModelRevision || 0;
    return resolveViewVisibility(node['visible'], this.model.dataModel || {});
  }

  @Builder private sectionComponents(section: ExtensionViewRecord, sectionIndex: Binding<number>) {
    ForEach(this.sectionItems(section), (item: ExtensionViewRecord, itemIndex: number) => {
      if (this.visibleInModel(item)) this.componentView(item, this.itemKey(section, sectionIndex.value, item, itemIndex))
    }, (item: ExtensionViewRecord, itemIndex: number) => this.itemKey(section, sectionIndex.value, item, itemIndex))
  }

  @Builder private sectionView(section: ExtensionViewRecord, sectionIndex: Binding<number>) {
    if (this.unified) {
      Column({ space: 18 }) {
        if (Wire.text(section, 'title')) Text(Wire.text(section, 'title'))
          .fontSize(Tokens.typeSize('label', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.v35InkTertiary)
          .width('100%')
        this.sectionComponents(section, sectionIndex)
        if (Wire.has(section, 'more')) this.actionButton(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(Wire.object(section, 'more'), 'action'), key: this.sectionKey(section, sectionIndex.value), title: Wire.text(Wire.object(section, 'more'), 'title', tr('more')), event: 'press', role: '', summary: '', values: {} })))
        if (Wire.text(section, 'footer')) Text(Wire.text(section, 'footer'))
          .fontSize(Tokens.typeSize('caption', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.isCompact()))
          .fontColor(Colors.v35InkTertiary)
          .width('100%')
      }.width('100%').alignItems(HorizontalAlign.Start)
    } else {
      Column({ space: Tokens.gap }) {
        if (Wire.text(section, 'title')) Text(Wire.text(section, 'title'))
          .fontSize(Tokens.typeSize('pageTitle', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('pageTitle'))
          .maxFontScale(Tokens.typeMaxScale('pageTitle'))
          .lineHeight(Tokens.typeLineHeightVp('pageTitle', this.env.fontScale, this.isCompact()))
          .fontWeight(FontWeight.Bold)
          .fontColor(Colors.ink)
          .width('100%')
        this.sectionComponents(section, sectionIndex)
        if (Wire.has(section, 'more')) this.actionButton(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(Wire.object(section, 'more'), 'action'), key: this.sectionKey(section, sectionIndex.value), title: Wire.text(Wire.object(section, 'more'), 'title', tr('more')), event: 'press', role: '', summary: '', values: {} })))
        if (Wire.text(section, 'footer')) Text(Wire.text(section, 'footer'))
          .fontSize(Tokens.typeSize('caption', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.isCompact()))
          .fontColor(Colors.secondary)
          .width('100%')
      }.width('100%').alignItems(HorizontalAlign.Start).padding(this.compact ? Tokens.inset : Tokens.page)
        .backgroundColor(Colors.surface)
        .borderRadius(Tokens.radiusCard)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
    }
  }

  @Builder private componentView(item: ExtensionViewRecord, key: string) {
    if (Wire.text(item, 'type') === 'text') this.textView(item)
    else if (Wire.text(item, 'type') === 'metric') this.metricView(item)
    else if (Wire.text(item, 'type') === 'progress') this.progressView(item)
    else if (Wire.text(item, 'type') === 'row') this.rowView(item, key)
    else if (Wire.text(item, 'type') === 'button') {
      if (this.unified) this.v35InlineButton(item, key)
      else this.labeledActionButton(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(item, 'action'), key: key, title: Wire.text(item, 'title'), event: 'press', role: Wire.text(item, 'role'), summary: '', values: {} })))
    }
    else if (Wire.text(item, 'type') === 'link') this.linkView(item)
    else if (Wire.text(item, 'type') === 'field') this.fieldView(item, key)
    else if (Wire.text(item, 'type') === 'divider') {
      if (this.unified) Blank().height(6)
      else Divider().strokeWidth(Tokens.divider).color(Colors.divider).width('100%')
    }
    else if (Wire.text(item, 'type') === 'chart') this.chartView(item)
    else if (Wire.text(item, 'type') === 'stat_grid') this.statsView(item)
    else if (Wire.text(item, 'type') === 'segmented') this.segmentedView(item, key)
    else if (Wire.text(item, 'type') === 'markdown') MarkdownText({ text: Wire.text(item, 'text'),
      linksEnabled: this.model.isContextEvidence !== true, onLink: (address: string) => this.link(address) })
    else if (Wire.text(item, 'type') === 'table') AssistantTableView({ model: this.model, item: item,
      contentRevision: this.model.revision, compact: this.isCompact(), unified: this.unified })
    else if (Wire.text(item, 'type') === 'graph') AssistantGraphView({ model: this.model, item: item, compact: this.isCompact(),
      readOnly: this.model.isContextEvidence === true, revision: this.model.revision,
      onLink: (address: string) => this.link(address),
      onAction: (action: ExtensionViewRecord, title: string) => this.runAction(action, key, 'press', {}, '', title) })
    else if (Wire.text(item, 'type') === 'empty') this.emptyView(item, key)
    else if (Wire.text(item, 'type') === 'loading') this.loadingView(item)
    else if (Wire.text(item, 'type') === 'html') this.htmlNode(item, key)
    else if (Wire.text(item, 'type') === 'header') this.headerView(item)
    else if (Wire.text(item, 'type') === 'breadcrumb') this.breadcrumbView(item, key)
    else if (Wire.text(item, 'type') === 'file_tree') this.fileTreeView(item, key)
    else if (Wire.text(item, 'type') === 'code') this.codeView(item, key)
    else if (Wire.text(item, 'type') === 'diff') this.diffView(item, key)
    else if (Wire.text(item, 'type') === 'comment_thread') this.threadView(item, key)
    else if (Wire.text(item, 'type') === 'composer') this.composerView(item, key)
    else if (Wire.text(item, 'type') === 'image') this.imageView(item)
    else if (Wire.text(item, 'type') === 'grid') this.gridView(item, key)
    else if (Wire.text(item, 'type') === 'carousel') this.carouselView(item, key)
    else if (Wire.text(item, 'type') === 'cell_strip') AssistantCellStripView({ model: this.model, item: item, compact: this.isCompact() })
    else if (Wire.text(item, 'type') === 'matrix_grid') AssistantMatrixGridView({ model: this.model, item: item, compact: this.isCompact() })
    else if (Wire.text(item, 'type') === 'diagram') AssistantDiagramView({ model: this.model, item: item, compact: this.isCompact() })
    else if (Wire.text(item, 'type') === 'formula') AssistantFormulaView({ model: this.model, item: item, compact: this.isCompact() })
    else if (Wire.text(item, 'type') === 'control_bar') {
      if (this.model.isContextEvidence !== true) AssistantControlBarView({ model: this.model, item: item, compact: this.isCompact() })
    }
    else Column({ space: Tokens.fine }) {
      Text(tr('extension_ui_unknown_node'))
        .fontSize(Tokens.typeSize('caption', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.isCompact()))
        .fontColor(Colors.secondary)
      if (Wire.text(item, 'type')) Text(Wire.text(item, 'type'))
        .fontSize(Tokens.typeSize('codeBlock', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('codeBlock'))
        .maxFontScale(Tokens.typeMaxScale('codeBlock'))
        .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.env.fontScale, this.isCompact()))
        .fontFamily('monospace')
        .fontColor(Colors.ink)
      if (Wire.text(item, 'title', Wire.text(item, 'text', Wire.text(item, 'label', Wire.text(item, 'detail'))))) Text(Wire.text(item, 'title', Wire.text(item, 'text', Wire.text(item, 'label', Wire.text(item, 'detail')))))
        .fontSize(Tokens.typeSize('bodyReading', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('bodyReading'))
        .maxFontScale(Tokens.typeMaxScale('bodyReading'))
        .lineHeight(Tokens.typeLineHeightVp('bodyReading', this.env.fontScale, this.isCompact()))
        .fontColor(Colors.ink)
        .width('100%').wordBreak(WordBreak.BREAK_WORD)
    }.width('100%').padding(Tokens.inset).backgroundColor(Colors.control).borderRadius(Tokens.radiusControl)
  }

  @Builder private textView(item: ExtensionViewRecord) {
    Text(this.bindText(item, 'text'))
      .fontSize(Tokens.typeSize(this.textNodeRole(Wire.text(item, 'style', 'body')), this.isCompact()))
      .minFontScale(Tokens.typeMinScale(this.textNodeRole(Wire.text(item, 'style', 'body'))))
      .maxFontScale(Tokens.typeMaxScale(this.textNodeRole(Wire.text(item, 'style', 'body'))))
      .lineHeight(Tokens.typeLineHeightVp(this.textNodeRole(Wire.text(item, 'style', 'body')), this.env.fontScale, this.isCompact()))
      .fontFeature(Tokens.tabularNumerals)
      .fontWeight(Wire.text(item, 'style', 'body') === 'title' || Wire.text(item, 'style', 'body') === 'headline' ? FontWeight.Bold : FontWeight.Normal)
      .fontFamily(Wire.text(item, 'style', 'body') === 'code' ? 'monospace' : 'sans-serif')
      .fontColor(
        this.unified
          ? (Wire.text(item, 'style', 'body') === 'caption'
            ? Colors.v35InkTertiary
            : (Wire.text(item, 'style', 'body') === 'secondary' ? Colors.v35InkSecondary : Colors.v35Ink))
          : (Wire.text(item, 'style', 'body') === 'secondary' || Wire.text(item, 'style', 'body') === 'caption' ? Colors.secondary : Colors.ink)
      )
      .wordBreak(WordBreak.BREAK_WORD).copyOption(CopyOptions.LocalDevice).width('100%')
  }
  @Builder private splitValueText(rawValue: string, tone: string) {
    if (this.metricParts(rawValue)) {
      Flex({
        wrap: FlexWrap.Wrap,
        alignItems: ItemAlign.Baseline,
        alignContent: FlexAlign.Start,
        space: { main: LengthMetrics.vp(this.metricParts(rawValue)!.sep ? 4 : 1.5), cross: LengthMetrics.vp(2) }
      }) {
        Text(this.metricParts(rawValue)!.main)
          .fontSize(Tokens.typeSize('metricHero', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('metricHero'))
          .maxFontScale(Tokens.typeMaxScale('metricHero'))
          .lineHeight(Tokens.typeLineHeightVp('metricHero', this.env.fontScale, this.isCompact()))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(FontWeight.Bold)
          .fontColor(this.unified ? Colors.v35Ink : toneColor(tone))
          .maxLines(1)
        Text(this.metricParts(rawValue)!.unit)
          .fontSize(Tokens.typeSize(this.metricParts(rawValue)!.sep ? 'label' : 'secondary', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.v35InkTertiary)
          .maxLines(1)
      }
      .width('100%')
    } else {
      Text(rawValue)
        .fontSize(Tokens.typeSize('metricHero', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('metricHero'))
        .maxFontScale(Tokens.typeMaxScale('metricHero'))
        .lineHeight(Tokens.typeLineHeightVp('metricHero', this.env.fontScale, this.isCompact()))
        .fontFeature(Tokens.tabularNumerals)
        .fontWeight(FontWeight.Bold)
        .fontColor(this.unified ? Colors.v35Ink : toneColor(tone))
        .wordBreak(WordBreak.BREAK_WORD)
        .width('100%')
    }
  }

  @Builder private v35DetailLine(detail: string, tone: string) {
    Row({ space: 6 }) {
      if (tone === 'positive' || tone === 'caution' || tone === 'danger') {
        Circle()
          .width(5.5)
          .height(5.5)
          .fill(v35ToneColor(tone))
          .flexShrink(0)
      }
      Text(detail)
        .fontSize(Tokens.typeSize('caption', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.isCompact()))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(Colors.v35InkSecondary)
        .wordBreak(WordBreak.BREAK_WORD)
        .layoutWeight(1)
    }
    .width('100%')
    .alignItems(VerticalAlign.Center)
  }

  @Builder private metricView(item: ExtensionViewRecord) {
    Column({ space: Tokens.fine }) {
      Text(this.bindText(item, 'label'))
        .fontSize(Tokens.typeSize(this.unified ? 'label' : 'secondary', this.isCompact()))
        .minFontScale(Tokens.typeMinScale(this.unified ? 'label' : 'secondary'))
        .maxFontScale(Tokens.typeMaxScale(this.unified ? 'label' : 'secondary'))
        .lineHeight(Tokens.typeLineHeightVp(this.unified ? 'label' : 'secondary', this.env.fontScale, this.isCompact()))
        .fontWeight(this.unified ? FontWeight.Medium : FontWeight.Normal)
        .fontColor(this.unified ? Colors.v35InkTertiary : Colors.secondary)
        .width('100%')
      if (this.unified) {
        this.splitValueText(this.bindText(item, 'value'), this.bindTone(item, 'tone'))
        if (Wire.has(item, 'spark')) this.spark(Wire.object(item, 'spark'))
      } else {
        Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.fine) } }) {
          Text(this.bindText(item, 'value'))
            .fontSize(Tokens.typeSize('metricHero', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('metricHero'))
            .maxFontScale(Tokens.typeMaxScale('metricHero'))
            .lineHeight(Tokens.typeLineHeightVp('metricHero', this.env.fontScale, this.isCompact()))
            .fontFeature(Tokens.tabularNumerals)
            .fontWeight(FontWeight.Bold)
            .fontColor(toneColor(this.bindTone(item, 'tone')))
          if (Wire.has(item, 'spark')) this.spark(Wire.object(item, 'spark'))
        }.width('100%')
      }
      if (this.bindText(item, 'detail')) {
        if (this.unified) {
          this.v35DetailLine(this.bindText(item, 'detail'), this.bindTone(item, 'tone'))
        } else {
          Text(this.bindText(item, 'detail'))
            .fontSize(Tokens.typeSize('caption', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.isCompact()))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary)
            .width('100%')
        }
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }
  @Builder private progressView(item: ExtensionViewRecord) {
    Column({ space: Tokens.fine }) {
      Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.fine) } }) {
        Text(this.bindText(item, 'label'))
          .fontSize(Tokens.typeSize('secondary', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
          .fontColor(this.unified ? Colors.v35InkSecondary : Colors.ink)
          .flexGrow(1)
        Text(String(Math.round(this.bindNumber(item, 'ratio', 0) * 100)) + '%')
          .fontSize(Tokens.typeSize('secondary', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(this.unified ? Colors.v35Ink : Colors.ink)
      }.width('100%')
      if (this.unified) {
        Progress({ value: Math.max(0, Math.min(100, this.bindNumber(item, 'ratio', 0) * 100)), total: 100, type: ProgressType.Linear })
          .color(Colors.v35TealSage)
          .backgroundColor(Colors.v35Track)
          .width('100%')
      } else {
        Progress({ value: Math.max(0, Math.min(100, this.bindNumber(item, 'ratio', 0) * 100)), total: 100, type: ProgressType.Linear }).width('100%')
      }
      if (this.bindText(item, 'detail')) Text(this.bindText(item, 'detail'))
        .fontSize(Tokens.typeSize('caption', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.isCompact()))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(this.unified ? Colors.v35InkTertiary : Colors.secondary)
        .width('100%')
    }.width('100%')
  }
  @Builder private rowTrailing(item: ExtensionViewRecord) {
    if (this.bindText(item, 'value')) Text(this.bindText(item, 'value'))
      .fontSize(Tokens.typeSize('secondary', this.isCompact()))
      .minFontScale(Tokens.typeMinScale('secondary'))
      .maxFontScale(Tokens.typeMaxScale('secondary'))
      .fontFeature(Tokens.tabularNumerals)
      .fontColor(Colors.secondary)
      .maxLines(1)
      .textOverflow({ overflow: TextOverflow.Ellipsis })
    if (Wire.has(item, 'badge')) this.badgeView(Wire.object(item, 'badge'))
    if (Wire.has(item, 'spark')) this.spark(Wire.object(item, 'spark'))
  }
  @Builder private rowView(item: ExtensionViewRecord, key: string) {
    Column({ space: Tokens.gap }) {
      Row({ space: Tokens.gap }) {
        if (Wire.text(item, 'icon')) Text(Wire.text(item, 'icon'))
          .fontSize(Tokens.typeSize('secondary', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .constraintSize({ minWidth: Tokens.controlCompact })
          .textAlign(TextAlign.Center)
        if (Wire.has(item, 'avatar')) this.avatarView(Wire.object(item, 'avatar'), UIUtils.makeBinding((): string => this.bindText(item, 'title')))
        if (Wire.has(item, 'thumbnail')) this.thumbnailView(Wire.object(item, 'thumbnail'))
        Column({ space: Tokens.fine }) {
          Text(this.bindText(item, 'title'))
            .fontSize(Tokens.typeSize('bodyUi', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .lineHeight(Tokens.typeLineHeightVp('bodyUi', this.env.fontScale, this.isCompact()))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
          if (this.bindText(item, 'subtitle')) Text(this.bindText(item, 'subtitle'))
            .fontSize(Tokens.typeSize('secondary', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
          if (this.isCompact() && (this.bindText(item, 'value') || Wire.has(item, 'badge') || Wire.has(item, 'spark'))) {
            Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.fine) } }) {
              this.rowTrailing(item)
            }.width('100%')
          }
        }.layoutWeight(1).alignItems(HorizontalAlign.Start)
        if (!this.isCompact()) {
          this.rowTrailing(item)
        }
      }.width('100%').constraintSize({ minHeight: Tokens.touch }).alignItems(VerticalAlign.Center)
        .onClick(() => { if (Wire.has(item, 'action')) { Haptics.tap(); this.runAction(Wire.object(item, 'action'), key, 'press', {}, '', Wire.text(item, 'title')); } })
      if (Wire.has(item, 'control')) this.rowControl(Wire.object(item, 'control'), key, UIUtils.makeBinding((): string => Wire.text(item, 'title')))
      if (this.choices(item['actions']).some((candidate: Record<string, Object>) => !!Wire.text(Wire.object(candidate, 'action'), 'id'))) Button({ type: ButtonType.Circle }) {
        SymbolGlyph($r('sys.symbol.ellipsis_circle')).fontSize(Tokens.symbolFont).fontColor([Colors.link])
      }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('more')).enabled(this.model.canInteract())
        .bindMenu(this.rowActionMenu(item, key))
    }.width('100%').padding(this.unified ? 12 : Tokens.inset).backgroundColor(this.unified ? Colors.v35Inset : Colors.sheetCard)
      .borderRadius(this.unified ? 12 : Tokens.radiusCard)
      .border(this.unified
        ? { width: 0, color: Color.Transparent, radius: 12 }
        : { width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
      .shadow(this.unified ? { radius: 0, color: Color.Transparent } : PhoneStyle.cardElevation(this.env.dark))
  }
  @Builder private avatarView(avatar: ExtensionViewRecord, title: Binding<string>) {
    if (Wire.text(avatar, 'path') || Wire.text(avatar, 'url')) ExtensionImage({ ui: this.model, budget: this.imageBudget, active: this.active, source: avatar, alt: title.value, aspect: 'square', imageHeight: 36 })
      .width(36).height(36).borderRadius(Tokens.touch)
    else Text(initials(Wire.text(avatar, 'text'), title.value))
      .fontSize(Tokens.typeSize('secondary', this.isCompact()))
      .minFontScale(Tokens.typeMinScale('secondary'))
      .maxFontScale(Tokens.typeMaxScale('badge'))
      .fontWeight(FontWeight.Medium)
      .fontColor(Colors.ink)
      .maxLines(1)
      .width(36).height(36).textAlign(TextAlign.Center).backgroundColor(Colors.control).borderRadius(Tokens.touch)
  }
  @Builder private thumbnailView(thumbnail: ExtensionViewRecord) {
    if (Wire.text(thumbnail, 'path') || Wire.text(thumbnail, 'url')) ExtensionImage({ ui: this.model, budget: this.imageBudget, active: this.active, source: thumbnail, alt: '', aspect: Wire.text(thumbnail, 'aspect', 'square'), imageHeight: 56 }).width(72).height(56)
  }
  @Builder private actionGroup(buttons: Binding<NativeActionButton>[]) {
    if (buttons.some((button: Binding<NativeActionButton>) => !!Wire.text(button.value.action, 'id'))) {
      Button({ type: ButtonType.Circle }) {
        SymbolGlyph($r('sys.symbol.ellipsis_circle')).fontSize(Tokens.symbolFont).fontColor([Colors.link])
      }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('more')).enabled(this.model.canInteract())
        .bindMenu(this.actionGroupMenu(buttons))
    }
  }
  @Builder private actionGroupMenu(buttons: Binding<NativeActionButton>[]) {
    Menu() {
      ForEach(buttons, (button: Binding<NativeActionButton>) => {
        if (Wire.text(button.value.action, 'id')) this.actionMenuItem(button)
      }, (button: Binding<NativeActionButton>, index: number) => button.value.identity || Wire.text(button.value.action, 'id') + ':' + String(index))
    }
  }
  private tileActions(tile: ExtensionViewRecord, key: string): Binding<NativeActionButton>[] {
    const buttons: Binding<NativeActionButton>[] = [];
    if (Wire.has(tile, 'action')) buttons.push(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(tile, 'action'), key: key, title: Wire.text(tile, 'title'), event: 'press', role: '', summary: Wire.text(tile, 'title'), values: {} })));
    this.choices(tile['actions']).forEach((entry: Record<string, Object>) => buttons.push(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(entry, 'action'), key: key, title: Wire.text(entry, 'title'), event: 'press', role: Wire.text(entry, 'role'), summary: '', values: {} }))));
    return buttons;
  }
  private reviewActions(): Binding<NativeActionButton>[] {
    const buttons: Binding<NativeActionButton>[] = [];
    if (Wire.has(Wire.object(this.renderView(), 'review'), 'discard')) buttons.push(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(Wire.object(this.renderView(), 'review'), 'discard'), key: this.rootKey(), title: tr('discard'), event: 'press', role: 'destructive', summary: Wire.text(Wire.object(this.renderView(), 'review'), 'name'), values: {} })));
    this.choices(Wire.object(this.renderView(), 'review')['buttons']).forEach((button: Record<string, Object>) => buttons.push(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(button, 'action'), key: this.rootKey(), title: Wire.text(button, 'title'), event: 'submit', role: Wire.text(button, 'role'), tone: Wire.text(button, 'tone'), summary: Wire.text(Wire.object(this.renderView(), 'review'), 'name'), values: this.safeActionValues(Wire.text(Wire.object(this.renderView(), 'review'), 'name'), this.model.fieldValue('@review')) }))));
    return buttons;
  }
  @Builder private rowActionMenu(item: ExtensionViewRecord, key: string) {
    Menu() {
      ForEach(this.choices(item['actions']), (candidate: Record<string, Object>) => {
        if (Wire.text(Wire.object(candidate, 'action'), 'id')) this.actionMenuItem(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(candidate, 'action'), key: key,
          title: Wire.text(candidate, 'title'), event: 'press', role: Wire.text(candidate, 'role'), summary: '', values: {} })))
      }, (candidate: Record<string, Object>, index: number) => Wire.text(Wire.object(candidate, 'action'), 'id', String(index)))
    }
  }
  @Builder private actionMenuItem(button: Binding<NativeActionButton>) {
    MenuItem({ content: button.value.title || Wire.text(button.value.action, 'id') })
      .contentFontColor(button.value.role === 'destructive' || button.value.tone === 'danger' ? Colors.danger : Colors.ink).constraintSize({ minHeight: Tokens.touch })
      .enabled(this.actionEnabled(button.value.action)).onClick(this.menuAction(button))
  }
  private menuAction(button: Binding<NativeActionButton>): () => void {
    const owner = this.model, scope = owner.presentationKey || this.rootKey();
    const generation = this.projectionGeneration, epoch = this.menuEpoch;
    return (): void => {
      const current = button.value;
      const isLocalSet = Object.keys(Wire.object(current.action, 'set')).length > 0;
      if (!this.active || this.model !== owner || (owner.presentationKey || this.rootKey()) !== scope ||
        this.projectionGeneration !== generation || this.menuEpoch !== epoch || (!isLocalSet && !owner.canInteract())) return;
      if (!Wire.text(current.action, 'id')) return;
      this.runAction(current.action, current.key, current.event, current.values, current.role, current.summary || current.title);
    };
  }

  @Builder private actionMenu(button: Binding<NativeActionButton>) {
    Menu() { this.actionMenuItem(button) }
  }
  @Builder private labeledActionButton(button: Binding<NativeActionButton>) {
    if (Wire.text(button.value.action, 'id')) {
      Button(button.value.title || Wire.text(button.value.action, 'id'), { type: ButtonType.Capsule })
        .attributeModifier(ButtonStyles.secondaryFor(this.isCompact()))
        .fontSize(Tokens.typeSize('buttonSecondary', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
        .constraintSize({ minHeight: Tokens.touch })
        .accessibilityText(button.value.title || Wire.text(button.value.action, 'id'))
        .enabled(this.actionEnabled(button.value.action)).bindMenu(this.actionMenu(button))
    }
  }

  @Builder private actionButton(button: Binding<NativeActionButton>) {
    if (Wire.text(button.value.action, 'id')) Button({ type: ButtonType.Circle }) {
      SymbolGlyph($r('sys.symbol.ellipsis_circle')).fontSize(Tokens.symbolFont)
        .fontColor([button.value.role === 'destructive' || button.value.tone === 'danger' ? Colors.danger : Colors.link])
    }.attributeModifier(ButtonStyles.icon).accessibilityText(button.value.title || Wire.text(button.value.action, 'id'))
      .enabled(this.actionEnabled(button.value.action)).bindMenu(this.actionMenu(button))
  }

  @Builder private rowControl(control: ExtensionViewRecord, key: string, label: Binding<string>) {
    if (Wire.text(control, 'kind') === 'switch') {
      Toggle({ type: ToggleType.Switch, isOn: Wire.bool(control, 'on') }).enabled(!Wire.bool(control, 'disabled') && this.model.canInteract())
        .onChange((on: boolean) => { Haptics.selection(); this.runAction(Wire.object(control, 'action'), key, 'change', this.safeActionValues(Wire.text(control, 'name'), String(on))); })
        .accessibilityText(label.value)
    } else if (Wire.text(control, 'kind') === 'slider') {
      Row({ space: Tokens.gap }) {
        Slider({ value: Number(this.controlDraft(control, key)), min: Wire.number(control, 'min', 0), max: Wire.number(control, 'max', 100), step: Wire.number(control, 'step', 1) })
          .enabled(this.controlCanEdit(control, key)).layoutWeight(1)
          .onChange((value: number, mode: SliderChangeMode) => {
            this.queueControlValue(control, key, String(value), -1);
            if (sliderShouldCommit(mode)) this.releaseSlider(control, key);
            if (sliderShouldCommit(mode)) Haptics.selection();
          })
        Text(this.controlDisplay(control, key))
          .fontSize(Tokens.typeSize('secondary', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(Colors.ink)
      }.width('100%').alignItems(VerticalAlign.Center)
    } else if (Wire.text(control, 'kind') === 'stepper') {
      Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.fine) } }) {
        Button({ type: ButtonType.Circle }) { SymbolGlyph($r('sys.symbol.minus')).fontSize(Tokens.symbolFont).fontColor([Colors.link]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('decrease') + ' ' + label.value).enabled(this.controlCanEdit(control, key)).onClick(() => { Haptics.tap(); this.stepControl(control, key, -1); })
        Text(this.controlDisplay(control, key))
          .fontSize(Tokens.typeSize('metricCompact', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('metricCompact'))
          .maxFontScale(Tokens.typeMaxScale('metricCompact'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(Colors.ink)
        Button({ type: ButtonType.Circle }) { SymbolGlyph($r('sys.symbol.plus')).fontSize(Tokens.symbolFont).fontColor([Colors.link]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('increase') + ' ' + label.value).enabled(this.controlCanEdit(control, key)).onClick(() => { Haptics.tap(); this.stepControl(control, key, 1); })
      }.width('100%')
    }
  }

  @Builder private linkView(item: ExtensionViewRecord) {
    if (this.allowedLink(Wire.text(item, 'url'))) Button(Wire.text(item, 'title')).buttonStyle(ButtonStyleMode.TEXTUAL).fontColor(Colors.link)
      .fontSize(Tokens.typeSize('buttonPrimary', this.isCompact()))
      .minFontScale(Tokens.typeMinScale('buttonPrimary'))
      .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
      .labelStyle({ maxLines: 2, overflow: TextOverflow.Ellipsis })
      .constraintSize({ minHeight: Tokens.touch })
      .onClick(() => { Haptics.tap(); this.link(Wire.text(item, 'url')); })
    else Text(Wire.text(item, 'title') + ' · ' + Wire.text(item, 'url'))
      .fontSize(Tokens.typeSize('bodyUi', this.isCompact()))
      .minFontScale(Tokens.typeMinScale('bodyUi'))
      .maxFontScale(Tokens.typeMaxScale('bodyUi'))
      .lineHeight(Tokens.typeLineHeightVp('bodyUi', this.env.fontScale, this.isCompact()))
      .fontColor(Colors.secondary)
      .wordBreak(WordBreak.BREAK_WORD)
  }
  @Builder private fieldView(item: ExtensionViewRecord, key: string) {
    Column({ space: Tokens.fine }) {
      Text(Wire.text(item, 'label'))
        .fontSize(Tokens.typeSize('secondary', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.ink)
        .width('100%')
      if (Wire.text(item, 'kind') === 'toggle') Toggle({ type: ToggleType.Switch, isOn: this.model.fieldValue(key, Wire.text(item, 'kind') === 'secret' ? '' : Wire.text(item, 'value')) === 'true' })
        .onChange((checked: boolean) => { Haptics.selection(); this.model.setFieldValue(key, String(checked), false); })
      else if (Wire.text(item, 'kind') === 'choice' && this.choices(item['choices']).length) {
        Select(this.choiceOptions(this.choices(item['choices'])))
          .attributeModifier(SelectStyles.inline)
          .value(this.fieldChoiceTitle(this.choices(item['choices']), this.model.fieldValue(key, Wire.text(item, 'kind') === 'secret' ? '' : Wire.text(item, 'value')))).onSelect((index: number) => {
          const choice = this.choices(item['choices'])[index]; if (choice) this.model.setFieldValue(key, Wire.text(choice, 'value'), false);
        })
      } else if (Wire.text(item, 'kind') === 'multichoice' && this.choices(item['choices']).length) this.multiChoiceView(item, key)
      else if (Wire.text(item, 'kind') === 'multiline') TextArea({ text: this.model.fieldValue(key, Wire.text(item, 'kind') === 'secret' ? '' : Wire.text(item, 'value')), placeholder: Wire.text(item, 'placeholder') })
        .fontSize(Tokens.typeSize('bodyUi', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink)
        .placeholderColor(Colors.secondary)
        .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact()) })
        .backgroundColor(Colors.control)
        .borderRadius(Tokens.radiusControl)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusControl })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
        .constraintSize({ minHeight: Tokens.inputExpanded })
        .onChange((next: string) => this.model.setFieldValue(key, next, false))
      else TextInput({ text: this.model.fieldValue(key, Wire.text(item, 'kind') === 'secret' ? '' : Wire.text(item, 'value')), placeholder: Wire.text(item, 'placeholder') || Wire.text(item, 'label') })
        .type(Wire.text(item, 'kind') === 'secret' ? InputType.Password : Wire.text(item, 'kind') === 'number' ? InputType.Number : InputType.Normal)
        .fontSize(Tokens.typeSize('bodyUi', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink)
        .placeholderColor(Colors.secondary)
        .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact()) })
        .backgroundColor(Colors.control)
        .borderRadius(Tokens.radiusControl)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusControl })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .constraintSize({ minHeight: Tokens.touch })
        .showPasswordIcon(false).onChange((next: string) => this.model.setFieldValue(key, next, Wire.text(item, 'kind') === 'secret'))
      if (Wire.text(item, 'detail')) Text(Wire.text(item, 'detail'))
        .fontSize(Tokens.typeSize('caption', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.isCompact()))
        .fontColor(Colors.secondary)
        .width('100%')
    }.width('100%').alignItems(HorizontalAlign.Start)
  }
  private fieldChoiceTitle(choices: Record<string, Object>[], value: string): string {
    const found = choices.find((choice: Record<string, Object>) => Wire.text(choice, 'value') === value);
    return found ? this.choiceTitle(found) : value;
  }
  private selectedValues(raw: string): string[] {
    try {
      const parsed: Object = JSON.parse(raw) as Object;
      if (Array.isArray(parsed)) return (parsed as Object[]).filter((item: Object) => typeof item === 'string').map((item: Object) => item as string);
    } catch (_) { }
    return [];
  }
  @Builder private multiChoiceView(item: ExtensionViewRecord, key: string) {
    Column({ space: Tokens.fine }) {
      ForEach(this.choices(item['choices']), (choice: Record<string, Object>, index: number) => {
        Row({ space: Tokens.gap }) {
          Toggle({ type: ToggleType.Checkbox, isOn: this.selectedValues(this.model.fieldValue(key, multiChoiceValue(item))).includes(Wire.text(choice, 'value')) })
            .onChange(() => { Haptics.selection(); this.model.setFieldValue(key,
              toggleMultiChoice(this.model.fieldValue(key, multiChoiceValue(item)), Wire.text(choice, 'value')), false); })
          Text(this.choiceTitle(choice))
            .fontSize(Tokens.typeSize('bodyUi', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .lineHeight(Tokens.typeLineHeightVp('bodyUi', this.env.fontScale, this.isCompact()))
            .fontColor(Colors.ink)
            .layoutWeight(1)
        }.width('100%').constraintSize({ minHeight: Tokens.touch }).alignItems(VerticalAlign.Center)
      }, (choice: Record<string, Object>, index: number) => Wire.text(choice, 'value', String(index)))
    }.width('100%')
  }

  @Builder private segmentedView(item: ExtensionViewRecord, key: string) {
    Scroll() { Row({ space: Tokens.fine }) {
      ForEach(this.choices(item['choices']), (choice: Record<string, Object>, index: number) => {
        Button(this.choiceTitle(choice), { buttonStyle: Wire.text(choice, 'value') === this.local(key + ':' + Wire.text(item, 'name'), Wire.text(item, 'value')) ? ButtonStyleMode.NORMAL : ButtonStyleMode.TEXTUAL })
          .fontSize(Tokens.typeSize('buttonSecondary', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
          .constraintSize({ minHeight: Tokens.touch })
          .padding({ left: Tokens.inset, right: Tokens.inset, top: Tokens.gap, bottom: Tokens.gap })
          .enabled(this.model.canInteract()).onClick(() => {
            Haptics.selection();
            const value = Wire.text(choice, 'value'); this.setLocal(key + ':' + Wire.text(item, 'name'), value);
            this.runAction(Wire.object(item, 'action'), key, 'change', this.safeActionValues(Wire.text(item, 'name'), value));
          })
      }, (choice: Record<string, Object>, index: number) => Wire.text(choice, 'value', String(index)))
    }}.scrollable(ScrollDirection.Horizontal).scrollBar(BarState.Off).width('100%')
  }
  @Builder private statsView(item: ExtensionViewRecord) {
    if (this.unified) {
      // Borderless open stat columns: zero box fill, zero strokes, split value/unit with tabular wrap
      Flex({
        direction: FlexDirection.Row,
        wrap: FlexWrap.Wrap,
        justifyContent: FlexAlign.Start,
        alignItems: ItemAlign.Start,
        alignContent: FlexAlign.Start,
        space: { main: LengthMetrics.vp(18), cross: LengthMetrics.vp(16) }
      }) {
        ForEach(this.choices(item['stats']), (stat: Record<string, Object>, _index: number) => Column({ space: 6 }) {
          Text(this.bindText(stat, 'label'))
            .fontSize(Tokens.typeSize('label', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .lineHeight(Tokens.typeLineHeightVp('label', this.env.fontScale, this.isCompact()))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.v35InkTertiary)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
          this.splitValueText(this.bindText(stat, 'value'), this.bindTone(stat, 'tone'))
          if (Wire.has(stat, 'spark')) this.spark(Wire.object(stat, 'spark'))
          if (this.bindText(stat, 'detail')) {
            this.v35DetailLine(this.bindText(stat, 'detail'), this.bindTone(stat, 'tone'))
          }
        }
        .width(this.env.fontScale >= 1.6 ? '100%' : (this.isCompact() || this.paneWidth < 400 ? '45%' : (this.choices(item['stats']).length >= 3 ? '30%' : '46%')))
        .constraintSize({ minWidth: 120 })
        .flexGrow(1)
        .alignItems(HorizontalAlign.Start), (_stat: Record<string, Object>, index: number) => String(index))
      }.width('100%').padding({ top: 2, bottom: 2 })
    } else {
      Flex({ direction: FlexDirection.Row, wrap: FlexWrap.Wrap, justifyContent: FlexAlign.Start, alignItems: ItemAlign.Stretch, alignContent: FlexAlign.Start, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.gap) } }) {
        ForEach(this.choices(item['stats']), (stat: Record<string, Object>, index: number) => Column({ space: Tokens.fine }) {
          Text(this.bindText(stat, 'label'))
            .fontSize(Tokens.typeSize('caption', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.isCompact()))
            .fontColor(Colors.secondary)
            .width('100%')
          Text(this.bindText(stat, 'value'))
            .fontSize(Tokens.typeSize('metricHero', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('metricHero'))
            .maxFontScale(Tokens.typeMaxScale('metricHero'))
            .lineHeight(Tokens.typeLineHeightVp('metricHero', this.env.fontScale, this.isCompact()))
            .fontFeature(Tokens.tabularNumerals)
            .fontWeight(FontWeight.Bold)
            .fontColor(toneColor(this.bindTone(stat, 'tone')))
            .width('100%')
          if (this.bindText(stat, 'detail')) Text(this.bindText(stat, 'detail'))
            .fontSize(Tokens.typeSize('caption', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.isCompact()))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary)
            .width('100%')
          if (Wire.has(stat, 'spark')) this.spark(Wire.object(stat, 'spark'))
        }.width(this.isCompact() || this.env.fontScale >= 1.6 ? '100%' : '48%').padding(Tokens.inset).alignItems(HorizontalAlign.Start)
          .backgroundColor(Colors.control).borderRadius(Tokens.radiusCard)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusCard }), (_stat: Record<string, Object>, index: number) => String(index))
      }.width('100%')
    }
  }
  @Builder private chartView(item: ExtensionViewRecord) {
    if (isV17Chart(item)) {
      AssistantChartV17View({ item: item, compact: this.isCompact(), dark: this.env.dark })
    } else {
      Column({ space: Tokens.gap }) {
        if (Wire.text(item, 'title')) Text(Wire.text(item, 'title'))
          .fontSize(Tokens.typeSize('cardTitle', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.env.fontScale, this.isCompact()))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .width('100%')
        if (Wire.text(item, 'kind') === 'candlestick') {
          ForEach(chartRows(item), (point: ExtensionChartRow, pointIndex: number) => Column({ space: Tokens.fine }) {
            Text(this.chartPointLabel(point))
              .fontSize(Tokens.typeSize('secondary', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
              .width('100%')
            Text('O ' + point.open + '   H ' + point.high + '   L ' + point.low + '   C ' + point.close + (point.volume ? '   V ' + point.volume : ''))
              .fontSize(Tokens.typeSize('codeBlock', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('codeBlock'))
              .maxFontScale(Tokens.typeMaxScale('codeBlock'))
              .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.env.fontScale, this.isCompact()))
              .fontFamily('monospace')
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.ink)
              .width('100%')
              .wordBreak(WordBreak.BREAK_WORD)
          }.width('100%').padding(Tokens.gap).backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusControl)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusControl }),
            (point: ExtensionChartRow, pointIndex: number) => String(pointIndex) + ':' + point.series + ':' + point.label + ':' + point.open + ':' + point.close)
        } else {
          ForEach(chartRows(item), (point: ExtensionChartRow, pointIndex: number) => Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.fine) } }) {
            Text(this.chartPointLabel(point))
              .fontSize(Tokens.typeSize('caption', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.isCompact()))
              .fontColor(Colors.ink)
              .flexGrow(1)
              .wordBreak(WordBreak.BREAK_WORD)
            Text(point.value)
              .fontSize(Tokens.typeSize('caption', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.isCompact()))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.secondary)
              .textAlign(TextAlign.End)
              .wordBreak(WordBreak.BREAK_WORD)
          }.width('100%').padding({ top: Tokens.fine, bottom: Tokens.fine }), (point: ExtensionChartRow, pointIndex: number) => String(pointIndex) + ':' + point.series + ':' + point.label + ':' + point.value)
        }
        if (Wire.text(item, 'detail')) Text(Wire.text(item, 'detail'))
          .fontSize(Tokens.typeSize('caption', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.isCompact()))
          .fontColor(Colors.secondary)
      }.width('100%').padding(Tokens.inset).backgroundColor(Colors.control).borderRadius(Tokens.radiusCard)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusCard })
    }
  }
  private chartPointLabel(point: ExtensionChartRow): string { return point.series ? point.series + ' · ' + point.label : point.label; }
  @Builder private emptyView(item: ExtensionViewRecord, key: string) {
    Column({ space: Tokens.gap }) {
      Text(Wire.text(item, 'icon', '○'))
        .fontSize(Tokens.typeSize('pageTitle', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('pageTitle'))
        .maxFontScale(Tokens.typeMaxScale('pageTitle'))
        .fontColor(Colors.secondary)
      Text(Wire.text(item, 'title'))
        .fontSize(Tokens.typeSize('cardTitle', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.env.fontScale, this.isCompact()))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.ink)
        .width('100%')
        .textAlign(TextAlign.Center)
      if (Wire.text(item, 'detail')) Text(Wire.text(item, 'detail'))
        .fontSize(Tokens.typeSize('secondary', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
        .fontColor(Colors.secondary)
        .width('100%')
        .textAlign(TextAlign.Center)
      if (Wire.has(item, 'button')) this.actionButton(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(Wire.object(item, 'button'), 'action'), key: key, title: Wire.text(Wire.object(item, 'button'), 'title'), event: 'press', role: '', summary: '', values: {} })))
    }.width('100%').alignItems(HorizontalAlign.Center).padding(Tokens.page)
  }
  @Builder private loadingView(item: ExtensionViewRecord) {
    Row({ space: Tokens.gap }) {
      LoadingProgress().width(Tokens.touch).height(Tokens.touch)
      Text(Wire.text(item, 'title', tr('loading')))
        .fontSize(Tokens.typeSize('secondary', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
        .fontColor(Colors.secondary)
    }.width('100%').alignItems(VerticalAlign.Center).padding(Tokens.inset)
  }
  @Builder private htmlNode(item: ExtensionViewRecord, key: string) {
    if (this.model.performHTMLAction !== undefined) {
      AssistantHTMLCard({
        model: this.model,
        item: item,
        componentKey: key,
        active: this.active,
        onOpenLink: (address: string) => this.onLink(address)
      })
    } else {
      this.htmlFallback(item)
    }
  }
  @Builder private htmlFallback(item: ExtensionViewRecord) {
    Column({ space: Tokens.gap }) {
      Text(Wire.text(item, 'title', tr('extension_ui_html_unsupported')))
        .fontSize(Tokens.typeSize('secondary', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
        .fontColor(Colors.secondary)
      Text(Wire.text(item, 'html'))
        .fontSize(Tokens.typeSize('codeBlock', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('codeBlock'))
        .maxFontScale(Tokens.typeMaxScale('codeBlock'))
        .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.env.fontScale, this.isCompact()))
        .fontFamily('monospace')
        .fontColor(Colors.ink)
        .wordBreak(WordBreak.BREAK_WORD)
        .copyOption(CopyOptions.LocalDevice)
        .width('100%')
    }.width('100%').padding(Tokens.inset).backgroundColor(Colors.codeSurface).borderRadius(Tokens.radiusControl)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusControl })
  }
  @Builder private headerThumbnailView(thumbnail: ExtensionViewRecord, aspect: string) {
    ExtensionImage({
      ui: this.model,
      budget: this.imageBudget,
      active: this.active,
      source: thumbnail,
      alt: '',
      aspect: aspect,
      imageHeight: 64,
      boxWidth: aspect === 'wide' ? 110 : 64,
      boxRadius: Tokens.radiusControl,
      collapseOnError: true
    }).accessibilityLevel('no')
  }
  @Builder private headerView(item: ExtensionViewRecord) {
    Column({ space: Tokens.gap }) {
      if (Wire.has(item, 'avatar')) Row({ space: Tokens.gap }) {
        this.avatarView(Wire.object(item, 'avatar'), UIUtils.makeBinding((): string => Wire.text(item, 'title')))
        Column({ space: Tokens.fine }) {
          Text(Wire.text(item, 'title'))
            .fontSize(Tokens.typeSize('pageTitle', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('pageTitle'))
            .maxFontScale(Tokens.typeMaxScale('pageTitle'))
            .lineHeight(Tokens.typeLineHeightVp('pageTitle', this.env.fontScale, this.isCompact()))
            .fontWeight(FontWeight.Bold)
            .fontColor(Colors.ink)
          if (Wire.text(item, 'subtitle')) Text(Wire.text(item, 'subtitle'))
            .fontSize(Tokens.typeSize('secondary', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
            .fontColor(Colors.secondary)
        }.layoutWeight(1).alignItems(HorizontalAlign.Start)
      }.width('100%')
      else if (parseHeaderThumbnail(item) !== undefined) {
        if (parseHeaderThumbnail(item)!.aspect === 'wide' && this.isCompact()) {
          Column({ space: Tokens.gap }) {
            this.headerThumbnailView(Wire.object(item, 'thumbnail'), 'wide')
            Text(Wire.text(item, 'title'))
              .fontSize(Tokens.typeSize('pageTitle', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('pageTitle'))
              .maxFontScale(Tokens.typeMaxScale('pageTitle'))
              .lineHeight(Tokens.typeLineHeightVp('pageTitle', this.env.fontScale, this.isCompact()))
              .fontWeight(FontWeight.Bold)
              .fontColor(Colors.ink)
              .width('100%')
            if (Wire.text(item, 'subtitle')) Text(Wire.text(item, 'subtitle'))
              .fontSize(Tokens.typeSize('secondary', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
              .fontColor(Colors.secondary)
              .width('100%')
          }.width('100%').alignItems(HorizontalAlign.Start)
        } else {
          Row({ space: Tokens.gap }) {
            this.headerThumbnailView(Wire.object(item, 'thumbnail'), parseHeaderThumbnail(item)!.aspect)
            Column({ space: Tokens.fine }) {
              Text(Wire.text(item, 'title'))
                .fontSize(Tokens.typeSize('pageTitle', this.isCompact()))
                .minFontScale(Tokens.typeMinScale('pageTitle'))
                .maxFontScale(Tokens.typeMaxScale('pageTitle'))
                .lineHeight(Tokens.typeLineHeightVp('pageTitle', this.env.fontScale, this.isCompact()))
                .fontWeight(FontWeight.Bold)
                .fontColor(Colors.ink)
              if (Wire.text(item, 'subtitle')) Text(Wire.text(item, 'subtitle'))
                .fontSize(Tokens.typeSize('secondary', this.isCompact()))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
                .fontColor(Colors.secondary)
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
          }.width('100%').alignItems(VerticalAlign.Top)
        }
      }
      else {
        Text(Wire.text(item, 'title'))
          .fontSize(Tokens.typeSize('pageTitle', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('pageTitle'))
          .maxFontScale(Tokens.typeMaxScale('pageTitle'))
          .lineHeight(Tokens.typeLineHeightVp('pageTitle', this.env.fontScale, this.isCompact()))
          .fontWeight(FontWeight.Bold)
          .fontColor(Colors.ink)
          .width('100%')
        if (Wire.text(item, 'subtitle')) Text(Wire.text(item, 'subtitle'))
          .fontSize(Tokens.typeSize('secondary', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
          .fontColor(Colors.secondary)
          .width('100%')
      }
      Flex({ direction: FlexDirection.Row, wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceSm), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
        ForEach(this.choices(item['badges']), (badge: Record<string, Object>, index: number) => this.badgeView(badge), (_badge: Record<string, Object>, index: number) => String(index))
      }.width('100%')
      ForEach(this.choices(item['facts']), (fact: Record<string, Object>, index: number) => Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.fine) } }) {
        if (Wire.text(fact, 'icon')) Text(Wire.text(fact, 'icon'))
          .fontSize(Tokens.typeSize('secondary', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .constraintSize({ minWidth: 24 })
        if (!Wire.text(fact, 'icon')) Text(Wire.text(fact, 'label'))
          .fontSize(Tokens.typeSize('secondary', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .constraintSize({ minWidth: 56 })
        Text(Wire.text(fact, 'value'))
          .fontSize(Tokens.typeSize('secondary', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(Colors.ink)
          .flexGrow(1)
      }.width('100%'), (_fact: Record<string, Object>, index: number) => String(index))
    }.width('100%').padding(Tokens.inset)
  }
  @Builder private breadcrumbView(item: ExtensionViewRecord, key: string) {
    Scroll() { Row({ space: Tokens.fine }) {
      ForEach(this.choices(item['crumbs']), (crumb: Record<string, Object>, index: number) => {
        if (index > 0) Text('/')
          .fontSize(Tokens.typeSize('caption', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
        if (Wire.has(crumb, 'action') && index < this.choices(item['crumbs']).length - 1) Button(Wire.text(crumb, 'title'), { buttonStyle: ButtonStyleMode.TEXTUAL })
          .fontSize(Tokens.typeSize('buttonSecondary', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
          .constraintSize({ minHeight: Tokens.touch })
          .enabled(!this.model.busy).onClick(() => { Haptics.tap(); this.runAction(Wire.object(crumb, 'action'), key, 'press'); })
        else Text(Wire.text(crumb, 'title'))
          .fontSize(Tokens.typeSize('secondary', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.ink)
          .fontWeight(index === this.choices(item['crumbs']).length - 1 ? FontWeight.Bold : FontWeight.Normal)
      }, (_crumb: Record<string, Object>, index: number) => String(index))
    }.alignItems(VerticalAlign.Center) }.scrollable(ScrollDirection.Horizontal).scrollBar(BarState.Off).width('100%')
  }
  @Builder private fileTreeView(item: ExtensionViewRecord, key: string) {
    Column({ space: Tokens.fine }) {
      ForEach(this.choices(item['entries']), (entry: Record<string, Object>, index: number) => {
        Row({ space: Tokens.gap }) {
          Text(Wire.text(entry, 'kind') === 'dir' ? '▸' : '·')
            .fontSize(Tokens.typeSize('secondary', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary)
            .width(20)
            .textAlign(TextAlign.Center)
          Button(Wire.text(entry, 'path'), { buttonStyle: ButtonStyleMode.TEXTUAL }).enabled(!this.model.busy)
            .fontSize(Tokens.typeSize('buttonSecondary', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .constraintSize({ minHeight: Tokens.touch })
            .layoutWeight(1).onClick(() => {
              Haptics.tap();
              const path = Wire.text(entry, 'path');
              const action = Wire.text(entry, 'kind') === 'dir' ? Wire.object(item, 'expand') : Wire.object(item, 'action');
              if (Object.keys(action).length) this.runAction(action, key, 'press', this.safeActionValues('path', path));
            })
          Text('+' + String(Wire.number(entry, 'additions')) + ' −' + String(Wire.number(entry, 'deletions')))
            .fontSize(Tokens.typeSize('badge', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('badge'))
            .maxFontScale(Tokens.typeMaxScale('badge'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary)
            .maxLines(1)
        }.width('100%').alignItems(VerticalAlign.Center).padding({ left: Math.min(this.isCompact() ? 24 : 48, Wire.text(entry, 'path').split('/').length * Tokens.gap), right: Tokens.gap })
      }, (entry: Record<string, Object>, index: number) => Wire.text(entry, 'path', String(index)))
    }.width('100%').padding({ top: Tokens.fine, bottom: Tokens.fine })
  }
  @Builder private codeView(item: ExtensionViewRecord, key: string) {
    Column({ space: Tokens.gap }) {
      if (Wire.text(item, 'path')) Text(Wire.text(item, 'path'))
        .fontSize(Tokens.typeSize('secondary', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.ink)
        .wordBreak(WordBreak.BREAK_WORD)
        .width('100%')
      Scroll() {
        Column() {
          ForEach(Wire.text(item, 'text').split('\n'), (line: string, index: number) => Row() {
            Text(String(Wire.number(item, 'start_line', 1) + index))
              .fontSize(Tokens.typeSize('codeBlock', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('codeBlock'))
              .maxFontScale(Tokens.typeMaxScale('codeBlock'))
              .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.env.fontScale, this.isCompact()))
              .fontFamily('monospace')
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.secondary)
              .constraintSize({ minWidth: 44 })
              .textAlign(TextAlign.End)
              .padding({ right: Tokens.gap })
            Text(line || ' ')
              .fontSize(Tokens.typeSize('codeBlock', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('codeBlock'))
              .maxFontScale(Tokens.typeMaxScale('codeBlock'))
              .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.env.fontScale, this.isCompact()))
              .fontFamily('monospace')
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.ink)
              .backgroundColor(Wire.number(item, 'start_line', 1) + index >= Wire.number(Wire.object(item, 'highlight'), 'start', -1) && Wire.number(item, 'start_line', 1) + index <= Wire.number(Wire.object(item, 'highlight'), 'end', -1) ? Colors.selection : Color.Transparent)
              .copyOption(CopyOptions.LocalDevice).layoutWeight(1)
          }.width('100%'), (line: string, index: number) => String(index) + ':' + line)
        }
      }.scrollable(ScrollDirection.Horizontal).scrollBar(BarState.Auto).width('100%')
        .backgroundColor(Colors.codeSurface).borderRadius(Tokens.radiusCard)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusCard })
        .padding(Tokens.gap)
      if (Wire.bool(item, 'truncated') && Wire.has(item, 'load')) this.actionButton(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(item, 'load'), key: key, title: tr('extension_ui_load_more'), event: 'press', role: '', summary: '', values: { path: Wire.text(item, 'path'), from: String(Wire.number(item, 'start_line', 1) + displayedLineCount(Wire.text(item, 'text'))) } })))
      if (this.model.isContextEvidence !== true && Wire.text(item, 'line_url')) {
        if (safeHTTPS(codeLineAddress(item))) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('extension_ui_open_lines')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('extension_ui_open_lines', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('extension_ui_open_lines')).bindTips(tr('extension_ui_open_lines')).onClick(() => this.link(codeLineAddress(item)))
      }
      this.returnedLines(key, UIUtils.makeBinding((): string => Wire.text(item, 'path')))
    }.width('100%')
  }
  private lineComponentIdentity(key: string, path: string): string {
    if (this.lineIdentityView !== this.renderView() || this.lineIdentityRevision !== this.model.revision) {
      this.lineIdentities.clear();
      for (const section of this.sections()) for (const item of this.sectionItems(section)) {
        if (['code', 'diff'].includes(Wire.text(item, 'type'))) {
          this.lineIdentities.set(JSON.stringify([Wire.text(item, 'key'), Wire.text(item, 'path')]), JSON.stringify(item));
        }
      }
      this.lineIdentityView = this.renderView(); this.lineIdentityRevision = this.model.revision;
    }
    return this.lineIdentities.get(JSON.stringify([key, path])) || '';
  }
  private lineState(key: string, path: string): ExtensionLineState {
    const snapshot = this.model.getSnapshot();
    const root = JSON.stringify([this.rootKey(), snapshot?.session || '', snapshot?.epoch || '']);
    if (this.lineOwner !== this.model || this.lineRoot !== root) {
      this.lineStates.clear(); this.lineOwner = this.model; this.lineRoot = root;
    }
    const identity = JSON.stringify([key, path]);
    let state = this.lineStates.get(identity);
    const sourceIdentity = this.lineComponentIdentity(key, path);
    if (!state) {
      // Retain independent windows, bounded even for dynamically generated components.
      if (this.lineStates.size >= 64) for (const entry of this.lineStates.keys()) { this.lineStates.delete(entry); break; }
      state = new ExtensionLineState(); state.sourceIdentity = sourceIdentity; this.lineStates.set(identity, state);
    } else if (state.sourceIdentity !== sourceIdentity) {
      // A branch/commit/content change can keep the same key and path. Old FileLines are then invalid.
      state = new ExtensionLineState(); state.sourceIdentity = sourceIdentity;
      state.revision = this.lineResultsRevision; this.lineStates.set(identity, state);
    }
    return state;
  }
  private matchingLineResult(key: string, path: string): ExtensionViewRecord {
    const state = this.lineState(key, path);
    if (state.revision !== this.lineResultsRevision) {
      const result = this.model.lineResultFor(key);
      const side = Wire.text(result, 'side', 'new');
      const request = state.request;
      const resultMatches = Wire.text(result, 'path') === path && Array.isArray(result['lines']);
      const requestMatches = !!request && request.root === this.rootKey() && request.key === key && request.path === path;
      const correlated = resultMatches && (!requestMatches || !!request && (!request.side || request.side === side) &&
        request.revision + 1 === this.lineResultsRevision);
      if (correlated && result !== state.result) {
        state.result = result;
        const lines = objectValues(result['lines']), start = Wire.number(result, 'start', 1);
        const requestedStart = requestMatches && request && request.from > 0 ? request.from : start;
        state.offset = lineWindowOffset(requestedStart, start, lines.length);
        state.limit = requestMatches && request && request.from > 0 && request.to >= request.from
          ? Math.max(1, Math.min(500, request.to - request.from + 1)) : 500;
        state.history = []; state.request = undefined;
        // Each protocol result is bounded to 4 MiB. Keep at most four result bodies.
        let retained = 0;
        for (const entry of this.lineStates.values()) if (Object.keys(entry.result).length) retained++;
        for (const entry of this.lineStates.values()) {
          if (retained <= 4) break;
          if (entry !== state && Object.keys(entry.result).length) { entry.result = {}; retained--; }
        }
      }
      // An unrelated component's reply never erases this component's cache or window.
      state.revision = this.lineResultsRevision;
    }
    return state.result;
  }
  private reuseLineResult(key: string, values: ExtensionViewRecord): boolean {
    const path = Wire.text(values, 'path');
    if (!path || !Wire.has(values, 'from')) return false;
    const result = this.matchingLineResult(key, path), lines = objectValues(result['lines']);
    const start = Wire.number(result, 'start', 1), end = start + lines.length - 1;
    const from = Number(values['from']), rawTo = values['to'];
    const to = rawTo === 'end' ? Wire.number(result, 'total', -1) : rawTo === undefined ? end : Number(rawTo);
    if (!lines.length || !Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from < start || to < from || to > end ||
      Wire.text(values, 'side', 'new') !== Wire.text(result, 'side', 'new')) return false;
    const state = this.lineState(key, path);
    state.offset = from - start; state.limit = Math.min(500, to - from + 1); state.history = [];
    state.request = undefined; this.linePagingRevision++;
    return true;
  }
  private lineResultValues(key: string, path: string): Object[] {
    const revision = this.linePagingRevision; // Native render dependency for plain per-component windows.
    const lines = objectValues(this.matchingLineResult(key, path)['lines']);
    const state = this.lineState(key, path);
    return lines.slice(state.offset, state.offset + state.limit);
  }
  private lineResultOffset(key: string, path: string): number {
    this.matchingLineResult(key, path);
    return this.lineState(key, path).offset;
  }
  private lineResultHeader(key: string, path: string): string {
    const result = this.matchingLineResult(key, path);
    const start = Wire.number(result, 'start', 1) + this.lineResultOffset(key, path);
    const visible = this.lineResultValues(key, path), end = visible.length ? start + visible.length - 1 : start;
    return Wire.text(result, 'path') + ' · ' + Wire.text(result, 'side', 'new') + ' · ' + String(start) + '–' + String(end);
  }
  private moveLineWindow(key: string, path: string, next: boolean): void {
    const result = this.matchingLineResult(key, path), lines = objectValues(result['lines']);
    if (!lines.length) return;
    const state = this.lineState(key, path);
    if (next) {
      const offset = state.offset + this.lineResultValues(key, path).length;
      if (offset >= lines.length) return;
      state.history.push({ offset: state.offset, limit: state.limit });
      state.offset = offset; state.limit = 500;
    } else if (state.history.length) {
      const last = state.history.pop();
      if (last) { state.offset = last.offset; state.limit = last.limit; }
    } else { state.offset = Math.max(0, state.offset - 500); state.limit = 500; }
    this.linePagingRevision++;
  }
  private hasEarlierLineWindow(key: string, path: string): boolean {
    return this.lineResultOffset(key, path) > 0;
  }
  private hasMoreLineWindows(key: string, path: string): boolean {
    const result = this.matchingLineResult(key, path), lines = objectValues(result['lines']);
    return this.lineResultOffset(key, path) + this.lineResultValues(key, path).length < lines.length;
  }
  @Builder private returnedLines(key: string, path: Binding<string>) {
    if (this.lineResultValues(key, path.value).length) {
      Text(this.lineResultHeader(key, path.value))
        .fontSize(Tokens.typeSize('secondary', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
        .fontFeature(Tokens.tabularNumerals)
        .fontWeight(FontWeight.Medium)
        .width('100%')
      ForEach(this.lineResultValues(key, path.value), (line: Object, index: number) => Text(String(Wire.number(this.matchingLineResult(key, path.value), 'start', 1) + this.lineResultOffset(key, path.value) + index) + '  ' + String(line))
        .fontSize(Tokens.typeSize('codeBlock', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('codeBlock'))
        .maxFontScale(Tokens.typeMaxScale('codeBlock'))
        .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.env.fontScale, this.isCompact()))
        .fontFamily('monospace')
        .fontFeature(Tokens.tabularNumerals)
        .width('100%'), (line: Object, index: number) => String(index) + ':' + String(line))
      Row({ space: Tokens.gap }) {
        if (this.hasEarlierLineWindow(key, path.value)) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('back')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('back', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('back')).bindTips(tr('back')).onClick(() => this.moveLineWindow(key, path.value, false))
        if (this.hasMoreLineWindows(key, path.value)) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('more')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('more', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('more')).bindTips(tr('more')).onClick(() => this.moveLineWindow(key, path.value, true))
      }.width('100%')
    }
  }
  private contextRanges(item: ExtensionViewRecord): ExtensionDiffContextRange[] {
    return diffContextRanges(Wire.text(item, 'status'), this.choices(item['hunks']));
  }
  private contextRangesAt(item: ExtensionViewRecord, boundary: 'top' | 'between' | 'bottom', afterHunk: number = -1): ExtensionDiffContextRange[] {
    return this.contextRanges(item).filter((range: ExtensionDiffContextRange) => range.boundary === boundary &&
      (boundary !== 'between' || range.afterHunk === afterHunk));
  }
  private contextTitle(range: ExtensionDiffContextRange): string {
    return tr('extension_ui_load_context') + ' ' + range.side + ' ' + String(range.from) + '–' + String(range.to);
  }
  @Builder private diffContextButtons(item: ExtensionViewRecord, key: string, boundary: 'top' | 'between' | 'bottom', afterHunk: number = -1) {
    this.actionGroup(this.contextRangeActions(item, key, boundary, afterHunk))
  }
  private contextRangeActions(item: ExtensionViewRecord, key: string, boundary: 'top' | 'between' | 'bottom', afterHunk: number): Binding<NativeActionButton>[] {
    const path = Wire.text(item, 'path');
    return this.contextRangesAt(item, boundary, afterHunk).map((range: ExtensionDiffContextRange): Binding<NativeActionButton> => {
      const identity = path + ':' + range.side + ':' + String(range.from) + ':' + String(range.to);
      return UIUtils.makeBinding((): NativeActionButton => {
        const current = this.contextRangesAt(item, boundary, afterHunk).find((value: ExtensionDiffContextRange) =>
          value.side === range.side && value.from === range.from && value.to === range.to);
        const valid = !!current && Wire.text(item, 'path') === path;
        return { action: valid ? Wire.object(item, 'context') : {}, key: key, title: this.contextTitle(range), event: 'press', role: '', summary: '',
          identity: identity, values: valid && current ? diffContextValues(path, current) : {} };
      });
    });
  }

  private expandRequests(item: ExtensionViewRecord): ExtensionDiffExpandRequest[] {
    return diffExpandRequests(Wire.text(item, 'path'), Wire.text(item, 'status'), this.choices(item['hunks']));
  }
  @Builder private diffExpandButtons(item: ExtensionViewRecord, key: string, hunk: number, direction: ExtensionDiffDirection) {
    ForEach(this.expandRequests(item).filter((request: ExtensionDiffExpandRequest) => request.hunk === hunk && request.direction === direction),
      (request: ExtensionDiffExpandRequest, index: number) => this.actionButton(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(item, 'expand'), key: key, title: tr('extension_ui_expand_diff') + ' ' + request.direction, event: 'press', role: '', summary: '', values: { path: request.path, hunk: String(request.hunk), direction: request.direction } }))),
      (request: ExtensionDiffExpandRequest, _index: number) => request.path + ':' + String(request.hunk) + ':' + request.direction)
  }
  @Builder private diffView(item: ExtensionViewRecord, key: string) {
    Column({ space: Tokens.gap }) {
      Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.fine) } }) {
        Column({ space: Tokens.fine }) {
          Text(Wire.text(item, 'path'))
            .fontSize(Tokens.typeSize('secondary', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .wordBreak(WordBreak.BREAK_WORD)
            .width('100%')
          if (Wire.text(item, 'old_path')) Text(Wire.text(item, 'old_path') + ' → ' + Wire.text(item, 'path'))
            .fontSize(Tokens.typeSize('caption', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.isCompact()))
            .fontColor(Colors.secondary)
            .wordBreak(WordBreak.BREAK_WORD)
            .width('100%')
        }.flexGrow(1).alignItems(HorizontalAlign.Start)
        Text('+' + String(Wire.number(item, 'additions')) + ' −' + String(Wire.number(item, 'deletions')))
          .fontSize(Tokens.typeSize('badge', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('badge'))
          .maxFontScale(Tokens.typeMaxScale('badge'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(Colors.secondary)
          .maxLines(1)
      }.width('100%')
      if (Wire.bool(item, 'binary')) Text(tr('extension_ui_binary_diff'))
        .fontSize(Tokens.typeSize('secondary', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
        .fontColor(Colors.secondary)
      else if ((Wire.bool(item, 'collapsed') || !this.choices(item['hunks']).length) && Wire.has(item, 'load')) this.actionButton(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(item, 'load'), key: key, title: tr('extension_ui_load_diff'), event: 'press', role: '', summary: '', values: this.safeActionValues('path', Wire.text(item, 'path')) })))
      else {
        if (Wire.has(item, 'context')) this.diffContextButtons(item, key, 'top')
        ForEach(this.choices(item['hunks']), (hunk: Record<string, Object>, hunkIndex: number) => {
          if (Wire.has(item, 'context')) this.diffContextButtons(item, key, 'between', hunkIndex - 1)
          else if (Wire.has(item, 'expand')) this.diffExpandButtons(item, key, hunkIndex, 'up')
          Column({ space: Tokens.fine }) {
            if (Wire.text(hunk, 'header')) Text(Wire.text(hunk, 'header'))
              .fontSize(Tokens.typeSize('codeBlock', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('codeBlock'))
              .maxFontScale(Tokens.typeMaxScale('codeBlock'))
              .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.env.fontScale, this.isCompact()))
              .fontFamily('monospace')
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.secondary)
              .width('100%')
            if (Array.isArray(hunk['lines'])) ForEach(objectValues(hunk['lines']), (line: Object, lineIndex: number) => {
              Text(diffLineText(line) || ' ')
                .fontSize(Tokens.typeSize('codeBlock', this.isCompact()))
                .minFontScale(Tokens.typeMinScale('codeBlock'))
                .maxFontScale(Tokens.typeMaxScale('codeBlock'))
                .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.env.fontScale, this.isCompact()))
                .fontFamily('monospace')
                .fontFeature(Tokens.tabularNumerals)
                .wordBreak(WordBreak.BREAK_ALL)
                .width('100%')
                .fontColor(diffLineText(line).charAt(0) === '+' ? Colors.diffAdded : diffLineText(line).charAt(0) === '-' ? Colors.danger : Colors.ink)
            }, (line: Object, lineIndex: number) => String(lineIndex) + ':' + diffLineText(line))
          }.width('100%').padding(Tokens.gap).backgroundColor(Colors.codeSurface).borderRadius(Tokens.radiusControl)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusControl })
          if (Wire.has(item, 'expand') && !Wire.has(item, 'context')) this.diffExpandButtons(item, key, hunkIndex, 'down')
        }, (_hunk: Record<string, Object>, hunkIndex: number) => String(hunkIndex))
        if (Wire.has(item, 'context')) this.diffContextButtons(item, key, 'bottom', this.choices(item['hunks']).length - 1)
      }
      if (Wire.has(item, 'mark_viewed')) Toggle({ type: ToggleType.Switch, isOn: Wire.bool(item, 'viewed') })
        .enabled(this.model.canInteract()).accessibilityText(tr('extension_ui_mark_viewed'))
        .onChange((viewed: boolean) => { Haptics.selection(); this.runAction(Wire.object(item, 'mark_viewed'), key, 'press',
          { path: Wire.text(item, 'path'), viewed: String(viewed) }); })
      this.comments(UIUtils.makeBinding((): Object | undefined => item['threads']), key)
      if (Wire.has(item, 'comment') || Wire.has(item, 'draft')) this.commentComposer(item, key)
      this.returnedLines(key, UIUtils.makeBinding((): string => Wire.text(item, 'path')))
    }.width('100%').padding(Tokens.inset).backgroundColor(Colors.control).borderRadius(Tokens.radiusCard)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
      .shadow(PhoneStyle.cardElevation(this.env.dark))
  }
  private commentTime(comment: Record<string, Object>): string {
    return formatCodeCommentTime(Wire.text(comment, 'at'), Date.now(), i18n.System.getSystemLanguage());
  }
  @Builder private comments(threadsValue: Binding<Object | undefined>, key: string) {
    ForEach(records(threadsValue.value), (thread: Record<string, Object>, index: number) => {
      Column({ space: Tokens.gap }) {
        Text(tr('extension_ui_comment_line') + ' ' + String(Wire.number(thread, 'line')))
          .fontSize(Tokens.typeSize('secondary', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
        ForEach(this.choices(thread['comments']), (comment: Record<string, Object>, commentIndex: number) => {
          Column({ space: Tokens.fine }) {
            Row({ space: Tokens.gap }) {
              Text(Wire.text(comment, 'author'))
                .fontSize(Tokens.typeSize('secondary', this.isCompact()))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .layoutWeight(1)
              if (this.commentTime(comment)) {
                Text(this.commentTime(comment))
                  .fontSize(Tokens.typeSize('caption', this.isCompact()))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontFeature(Tokens.tabularNumerals)
                  .fontColor(Colors.secondary)
              }
            }.width('100%').alignItems(VerticalAlign.Center)
            MarkdownText({ text: Wire.text(comment, 'body'), onLink: (address: string) => this.link(address) })
          }.width('100%').padding(Tokens.gap).backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusControl)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusControl })
        }, (comment: Record<string, Object>, commentIndex: number) => Wire.text(comment, 'id', String(commentIndex)))
        if (Wire.has(thread, 'reply')) {
          TextArea({ text: this.model.fieldValue(key + ':reply:' + String(index)), placeholder: tr('reply') })
            .fontSize(Tokens.typeSize('bodyUi', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.ink)
            .placeholderColor(Colors.secondary)
            .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact()) })
            .backgroundColor(Colors.control)
            .borderRadius(Tokens.radiusControl)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusControl })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
            .constraintSize({ minHeight: Tokens.input })
            .onChange((value: string) => this.model.setFieldValue(key + ':reply:' + String(index), value))
        }
        this.actionGroup(this.threadActions(thread, key, index))
      }.width('100%')
    }, (_thread: Record<string, Object>, index: number) => String(index))
  }
  private threadActions(thread: ExtensionViewRecord, key: string, index: number): Binding<NativeActionButton>[] {
    const buttons: Binding<NativeActionButton>[] = [];
    if (Wire.has(thread, 'reply')) buttons.push(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(thread, 'reply'), key: key, title: tr('reply'), event: 'submit', role: '', summary: Wire.text(thread, 'id'), values: threadReplyValues(Wire.text(thread, 'id'), this.model.fieldValue(key + ':reply:' + String(index))) })));
    if (Wire.has(thread, 'resolve')) buttons.push(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(thread, 'resolve'), key: key, title: Wire.bool(thread, 'resolved') ? tr('extension_ui_reopen_thread') : tr('extension_ui_resolve_thread'), event: 'press', role: '', summary: '', values: { thread: Wire.text(thread, 'id'), resolved: String(!Wire.bool(thread, 'resolved')) } })));
    return buttons;
  }
  @Builder private commentComposer(item: ExtensionViewRecord, key: string) {
    Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.gap) } }) {
      Text(tr('extension_ui_comment_line'))
        .fontSize(Tokens.typeSize('secondary', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.ink)
      TextInput({ text: this.local(key + ':comment-line', '1'), placeholder: tr('extension_ui_comment_line') }).type(InputType.Number)
        .fontSize(Tokens.typeSize('bodyUi', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink)
        .placeholderColor(Colors.secondary)
        .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact()) })
        .fontFeature(Tokens.tabularNumerals)
        .backgroundColor(Colors.control)
        .borderRadius(Tokens.radiusControl)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusControl })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .constraintSize({ minWidth: 80, maxWidth: 108, minHeight: Tokens.touch })
        .onChange((value: string) => this.setLocal(key + ':comment-line', value))
      Select(this.choiceOptions(commentSideChoices())).attributeModifier(SelectStyles.inline).value(this.local(key + ':comment-side', 'new')).onSelect((index: number) => {
        const side = commentSideChoices()[index]; if (side) this.setLocal(key + ':comment-side', Wire.text(side, 'value'));
      }).constraintSize({ minWidth: 96, minHeight: Tokens.touch })
    }.width('100%')
    TextArea({ text: this.model.fieldValue(key + ':comment'), placeholder: tr('extension_ui_comment_placeholder') })
      .fontSize(Tokens.typeSize('bodyUi', this.isCompact()))
      .minFontScale(Tokens.typeMinScale('bodyUi'))
      .maxFontScale(Tokens.typeMaxScale('bodyUi'))
      .fontColor(Colors.ink)
      .placeholderColor(Colors.secondary)
      .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact()) })
      .backgroundColor(Colors.control)
      .borderRadius(Tokens.radiusControl)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusControl })
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
      .constraintSize({ minHeight: Tokens.inputExpanded })
      .onChange((value: string) => this.model.setFieldValue(key + ':comment', value))
    this.actionButton(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.has(item, 'draft') ? Wire.object(item, 'draft') : Wire.object(item, 'comment'), key: key, title: tr('comment'), event: 'submit', role: '', summary: Wire.text(item, 'path'), values: {
      path: Wire.text(item, 'path'), side: this.local(key + ':comment-side', 'new'), line: this.local(key + ':comment-line', '1'), body: this.model.fieldValue(key + ':comment')
    } })))
  }
  @Builder private threadView(item: ExtensionViewRecord, key: string) {
    Column({ space: Tokens.gap }) {
      if (Wire.text(item, 'title')) Text(Wire.text(item, 'title'))
        .fontSize(Tokens.typeSize('cardTitle', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.env.fontScale, this.isCompact()))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.ink)
        .width('100%')
      ForEach(this.choices(item['comments']), (comment: Record<string, Object>, index: number) => {
        Column({ space: Tokens.fine }) {
          Row({ space: Tokens.gap }) {
            Text(Wire.text(comment, 'author'))
              .fontSize(Tokens.typeSize('secondary', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
              .layoutWeight(1)
            if (this.commentTime(comment)) {
              Text(this.commentTime(comment))
                .fontSize(Tokens.typeSize('caption', this.isCompact()))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.secondary)
            }
          }.width('100%').alignItems(VerticalAlign.Center)
          if (Wire.text(comment, 'body')) MarkdownText({ text: Wire.text(comment, 'body'), onLink: (address: string) => this.link(address) })
          if (Wire.has(comment, 'badge')) this.badgeView(Wire.object(comment, 'badge'))
        }.width('100%').padding(Tokens.inset).backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusControl)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusControl })
      }, (comment: Record<string, Object>, index: number) => Wire.text(comment, 'id', String(index)))
      if (Wire.has(item, 'reply')) {
        TextArea({ text: this.model.fieldValue(key + ':reply'), placeholder: tr('reply') })
          .fontSize(Tokens.typeSize('bodyUi', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink)
          .placeholderColor(Colors.secondary)
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact()) })
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusControl)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusControl })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
          .constraintSize({ minHeight: Tokens.input })
          .onChange((value: string) => this.model.setFieldValue(key + ':reply', value))
        this.actionButton(UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(item, 'reply'), key: key, title: tr('reply'), event: 'submit', role: '', summary: Wire.text(item, 'title'), values: threadReplyValues(Wire.text(item, 'id'), this.model.fieldValue(key + ':reply')) })))
      }
    }.width('100%').padding(Tokens.inset)
  }
  @Builder private composerView(item: ExtensionViewRecord, key: string) {
    Column({ space: Tokens.gap }) {
      TextArea({ text: this.model.fieldValue(key + ':' + Wire.text(item, 'name'), Wire.text(item, 'value')), placeholder: Wire.text(item, 'placeholder') })
        .fontSize(Tokens.typeSize('bodyUi', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink)
        .placeholderColor(Colors.secondary)
        .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact()) })
        .backgroundColor(Colors.control)
        .borderRadius(Tokens.radiusControl)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusControl })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
        .constraintSize({ minHeight: Tokens.inputExpanded })
        .onChange((value: string) => this.model.setFieldValue(key + ':' + Wire.text(item, 'name'), value))
      Flex({ direction: FlexDirection.Row, wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
        this.actionGroup(this.choices(item['buttons']).map((button: Record<string, Object>): Binding<NativeActionButton> => UIUtils.makeBinding((): NativeActionButton => ({ action: Wire.object(button, 'action'), key: key, title: Wire.text(button, 'title'), event: 'submit', role: Wire.text(button, 'role'), tone: Wire.text(button, 'tone'), summary: Wire.text(item, 'title'), values: this.safeActionValues(Wire.text(item, 'name'), this.model.fieldValue(key + ':' + Wire.text(item, 'name'), Wire.text(item, 'value'))) }))))
      }.width('100%')
    }.width('100%')
  }
  @Builder private imageView(item: ExtensionViewRecord) {
    ExtensionImage({ ui: this.model, budget: this.imageBudget, active: this.active, source: Wire.object(item, 'src'), alt: Wire.text(item, 'alt'),
      aspect: Wire.text(item, 'aspect', 'landscape'), fit: Wire.text(item, 'fit', 'fill'), imageHeight: this.compact ? 160 : 320 })
    if (Wire.text(item, 'caption')) Text(Wire.text(item, 'caption'))
      .fontSize(Tokens.typeSize('caption', this.isCompact()))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.isCompact()))
      .fontColor(Colors.secondary)
      .width('100%')
  }
  @Builder private gridView(item: ExtensionViewRecord, parentKey: string) {
    Flex({ direction: FlexDirection.Row, wrap: FlexWrap.Wrap, justifyContent: FlexAlign.Start, alignItems: ItemAlign.Stretch, alignContent: FlexAlign.Start, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.gap) } }) {
      ForEach(this.choices(item['tiles']).slice(0, this.compact ? 8 : 60), (tile: Record<string, Object>, index: number) => this.tileView(tile, this.tileKey(parentKey, tile, index), false),
        (tile: Record<string, Object>, index: number) => this.tileKey(parentKey, tile, index))
    }.width('100%')
  }
  private tileKey(parentKey: string, tile: ExtensionViewRecord, index: number): string {
    return Wire.text(tile, 'key', parentKey + ':tile:' + String(index));
  }
  @Builder private carouselView(item: ExtensionViewRecord, parentKey: string) {
    if (Wire.text(item, 'title')) Text(Wire.text(item, 'title'))
      .fontSize(Tokens.typeSize('cardTitle', this.isCompact()))
      .minFontScale(Tokens.typeMinScale('cardTitle'))
      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
      .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.env.fontScale, this.isCompact()))
      .fontWeight(FontWeight.Medium)
      .fontColor(Colors.ink)
      .width('100%')
    Scroll() {
      Row({ space: Tokens.gap }) {
        ForEach(this.choices(item['tiles']).slice(0, this.compact ? 6 : 20), (tile: Record<string, Object>, index: number) => this.tileView(tile, this.tileKey(parentKey, tile, index), true),
          (tile: Record<string, Object>, index: number) => this.tileKey(parentKey, tile, index))
      }.alignItems(VerticalAlign.Top)
    }.scrollable(ScrollDirection.Horizontal).scrollBar(BarState.Auto).width('100%')
  }
  @Builder private tileView(tile: ExtensionViewRecord, key: string, inCarousel: boolean = false) {
    Column({ space: Tokens.gap }) {
      if (Wire.has(tile, 'image')) this.thumbnailView(Wire.object(tile, 'image'))
      else if (Wire.text(tile, 'icon')) Text(Wire.text(tile, 'icon'))
        .fontSize(Tokens.typeSize('pageTitle', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('pageTitle'))
        .maxFontScale(Tokens.typeMaxScale('pageTitle'))
        .fontColor(Colors.secondary)
      Text(Wire.text(tile, 'title'))
        .fontSize(Tokens.typeSize('cardTitle', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.env.fontScale, this.isCompact()))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.ink)
        .width('100%')
      if (Wire.text(tile, 'subtitle')) Text(Wire.text(tile, 'subtitle'))
        .fontSize(Tokens.typeSize('secondary', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
        .fontColor(Colors.secondary)
        .width('100%')
      if (Wire.text(tile, 'value')) Text(Wire.text(tile, 'value'))
        .fontSize(Tokens.typeSize('metricHero', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('metricHero'))
        .maxFontScale(Tokens.typeMaxScale('metricHero'))
        .lineHeight(Tokens.typeLineHeightVp('metricHero', this.env.fontScale, this.isCompact()))
        .fontFeature(Tokens.tabularNumerals)
        .fontWeight(FontWeight.Bold)
        .fontColor(Colors.ink)
        .width('100%')
      if (Wire.has(tile, 'badge')) this.badgeView(Wire.object(tile, 'badge'))
      if (Wire.has(tile, 'spark')) this.spark(Wire.object(tile, 'spark'))
      if (Wire.has(tile, 'control')) this.rowControl(Wire.object(tile, 'control'), key, UIUtils.makeBinding((): string => Wire.text(tile, 'title')))
      this.actionGroup(this.tileActions(tile, key))
    }.width(inCarousel ? (this.isCompact() ? 176 : 200) : (this.isCompact() || this.env.fontScale >= 1.6 ? '100%' : '48%'))
      .constraintSize({ maxWidth: '100%' }).padding(Tokens.inset).backgroundColor(this.unified ? Colors.v35Inset : Colors.sheetCard)
      .borderRadius(this.unified ? 12 : Tokens.radiusCard)
      .border(this.unified
        ? { width: 0, color: Color.Transparent, radius: 12 }
        : { width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
      .shadow(this.unified ? { radius: 0, color: Color.Transparent } : PhoneStyle.cardElevation(this.env.dark))
  }

  @Builder private reviewBar() {
    if (Wire.has(this.renderView(), 'review')) {
      Column({ space: Tokens.gap }) {
        Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.fine) } }) {
          Text(Wire.text(Wire.object(this.renderView(), 'review'), 'name'))
            .fontSize(Tokens.typeSize('cardTitle', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.env.fontScale, this.isCompact()))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .flexGrow(1)
          Text(String(Wire.number(Wire.object(this.renderView(), 'review'), 'count')))
            .fontSize(Tokens.typeSize('secondary', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary)
        }.width('100%')
        TextArea({ text: this.model.fieldValue('@review'), placeholder: Wire.text(Wire.object(this.renderView(), 'review'), 'placeholder') })
          .fontSize(Tokens.typeSize('bodyUi', this.isCompact()))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink)
          .placeholderColor(Colors.secondary)
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact()) })
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusControl)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusControl })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
          .constraintSize({ minHeight: Tokens.input })
          .onChange((value: string) => this.model.setFieldValue('@review', value))
        this.actionGroup(this.reviewActions())
      }.width('100%').padding(Tokens.inset).backgroundColor(Colors.surface).borderRadius(Tokens.radiusCard)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
    }
  }

  private hasDuplicateLeadingHeaderTitle(): boolean {
    const rootTitle = Wire.text(this.renderView(), 'title').trim();
    if (!rootTitle) return false;
    const sections = this.sections();
    if (sections.length === 0) return false;
    const items = this.choices(sections[0]['items']);
    if (items.length === 0) return false;
    return Wire.text(items[0], 'type') === 'header' && Wire.text(items[0], 'title').trim() === rootTitle;
  }

  build() {
    Column({ space: this.unified ? 22 : (this.compact ? Tokens.gap : Tokens.page) }) {
      ForEach([this.projectionGeneration], (_generation: number) => {
      if (this.projectionError) Text(tr('extension_ui_invalid_view'))
        .fontSize(Tokens.typeSize('secondary', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.isCompact()))
        .fontColor(this.unified ? Colors.v35InkSecondary : Colors.secondary)
        .width('100%')
      else {
      if (this.model.isContextEvidence !== true) this.toolbarContent()
      if (this.showTitle && Wire.text(this.renderView(), 'title')) if (!this.hasDuplicateLeadingHeaderTitle()) Text(Wire.text(this.renderView(), 'title'))
        .fontSize(Tokens.typeSize(this.unified ? 'cardTitle' : 'pageTitle', this.isCompact()))
        .minFontScale(Tokens.typeMinScale(this.unified ? 'cardTitle' : 'pageTitle'))
        .maxFontScale(Tokens.typeMaxScale(this.unified ? 'cardTitle' : 'pageTitle'))
        .lineHeight(Tokens.typeLineHeightVp(this.unified ? 'cardTitle' : 'pageTitle', this.env.fontScale, this.isCompact()))
        .fontWeight(FontWeight.Bold)
        .fontColor(this.unified ? Colors.v35Ink : Colors.ink)
        .width('100%')
      ForEach(this.sections(), (section: ExtensionViewRecord) => {
        if (this.visibleInModel(section)) this.sectionView(section, UIUtils.makeBinding((): number => this.sections().indexOf(section)))
      },
        (section: ExtensionViewRecord, index: number) => this.projectionScope + ':' + this.sectionKey(section, index))
      if (this.model.isContextEvidence !== true && Wire.has(this.renderView(), 'review')) this.reviewBar()
      }
      }, (generation: number) => String(generation))
    }.width('100%').padding(this.unified ? 0 : (this.compact ? Tokens.inset : 0)).alignItems(HorizontalAlign.Start)
      .id('extension.view')
      .onAreaChange((_old: Area, area: Area) => {
        const w = Number(area.width);
        if (Number.isFinite(w) && w > 0 && Math.abs(w - this.paneWidth) > 0.5) this.paneWidth = w;
      })
  }
}
