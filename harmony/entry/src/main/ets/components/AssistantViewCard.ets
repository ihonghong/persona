import { IconActions } from '../design/IconActions';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import type { AssistantActionDisplayEntry } from '../core/ExtensionPresentation';
import { usesBareHTMLSurface } from '../core/AssistantHTMLCard';
import { ClientModel } from '../models/ClientModel';
import { AssistantFeedModel } from '../models/AssistantFeed';
import { AssistantViewModel } from '../models/AssistantView';
import { Wire } from '../models/Wire';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { ExtensionView } from './ExtensionView';

/** Native assistant card host. The presentation itself lives in a bounded owner-scoped cache. */
@ComponentV2
export struct AssistantViewCard {
  @Require @Param model: ClientModel;
  @Require @Param feed: AssistantFeedModel;
  @Require @Param item: Record<string, Object>;
  @Require @Param cardKey: string;
  @Param active: boolean = false;
  @Param showTitle: boolean = true;
  @Param stripLeadingStatus: boolean = false;
  @Event onLink: (address: string) => void = (_address: string): void => {};
  @Event onOpenResource: (address: string) => void = (_address: string): void => {};
  @Local presentation: AssistantViewModel | undefined = undefined;
  @Local mounted: boolean = false;
  @Local visible: boolean = false;
  @Local hostVisit: number = 0;
  @Local compactExpanded: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  aboutToAppear(): void { this.hostVisit++; this.mounted = true; this.bindPresentation(); }
  aboutToDisappear(): void {
    this.hostVisit++;
    this.mounted = false;
    this.visible = false;
    this.presentation?.hide();
  }

  private effectiveActive(): boolean { return this.mounted && this.visible && this.active; }

  private updateVisibility(): void {
    if (this.presentation) this.presentation.setVisible(this.effectiveActive());
    else if (this.mounted) this.bindPresentation();
  }

  private bindPresentation(): void {
    const previous = this.presentation;
    const next = AssistantViewModel.acquire(this.model, this.feed, this.item, this.cardKey, this.effectiveActive());
    if (previous !== next) this.hostVisit++;
    if (previous && previous !== next) previous.hide();
    this.presentation = next;
  }

  @Monitor('active') activeChanged(): void {
    this.hostVisit++;
    this.updateVisibility();
  }

  private visibleAreaChanged(visible: boolean, ratio: number): void {
    const nextVisible = visible && ratio > 0;
    if (this.visible === nextVisible) return;
    this.visible = nextVisible;
    this.hostVisit++;
    this.updateVisibility();
  }

  @Monitor('item', 'cardKey', 'model.profile', 'model.connected') sourceChanged(): void {
    if (this.mounted) this.bindPresentation();
  }

  @Monitor('feed.views', 'feed.viewActions', 'feed.viewBlocks', 'feed.surfaceRevision') feedChanged(): void {
    if (this.mounted) this.bindPresentation();
  }

  private hostLeaseCurrent(presentation: AssistantViewModel, client: ClientModel, cardKey: string, visit: number,
    generation: number, scope: string, target: string): boolean {
    return this.presentation === presentation && this.model === client && this.cardKey === cardKey &&
      this.hostVisit === visit && this.effectiveActive() && client.connectionGeneration() === generation &&
      client.scope() === scope && client.target() === target;
  }

  private handleConfirmationChanged(presentation: AssistantViewModel | undefined): void {
    if (!presentation || !this.effectiveActive()) return;
    if (this.presentation !== presentation) return;
    const selection = presentation.selectionSnapshot;
    const token = Wire.text(selection, 'token');
    if (!token) return;
    const client = this.model;
    const cardKey = this.cardKey;
    const visit = this.hostVisit;
    const generation = client.connectionGeneration();
    const scope = client.scope();
    const target = client.target();
    const lease = presentation.confirmationLease(token);
    if (!lease || !this.hostLeaseCurrent(presentation, client, cardKey, visit, generation, scope, target) ||
      !presentation.confirmationLeaseIsCurrent(lease)) return;
    const action = Wire.object(selection, 'action');
    const title = Wire.text(action, 'confirm') || tr('assistant_view_confirm_title');
    this.getUIContext().showAlertDialog({ title: title, message: Wire.text(selection, 'message'),
      cancel: () => presentation.declineConfirmation(token),
      primaryButton: { value: tr('cancel'), action: () => presentation.declineConfirmation(token) },
      secondaryButton: { value: tr('confirm'), action: () => {
        if (!this.hostLeaseCurrent(presentation, client, cardKey, visit, generation, scope, target) ||
          !presentation.confirmationLeaseIsCurrent(lease)) {
          presentation.declineConfirmation(token);
          return;
        }
        const captured = presentation.takeConfirmation(token);
        if (!captured) return;
        if (!this.hostLeaseCurrent(presentation, client, cardKey, visit, generation, scope, target) ||
          !presentation.selectionMatchesLease(captured, lease)) {
          presentation.declineConfirmation(token);
          return;
        }
        presentation.confirmSelection(captured, lease).catch(() => {});
      } } });
  }

  private handleEffectChanged(presentation: AssistantViewModel): void {
    if (this.presentation !== presentation || !this.effectiveActive() || !presentation.canDispatchEffects()) {
      presentation.clearEffect();
      return;
    }
    const effect = presentation.effect;
    const address = Wire.text(effect, 'address');
    if (address && Wire.text(effect, 'kind') === 'link') this.onLink(address);
    else if (address && Wire.text(effect, 'kind') === 'resource') this.onOpenResource(address);
    presentation.clearEffect();
  }

  private hasContent(view: Record<string, Object>): boolean {
    for (const section of Wire.rows(view, 'sections')) if (Wire.rows(section, 'items').length > 0) return true;
    return false;
  }

  private hasComplexVisual(view: Record<string, Object>): boolean {
    for (const section of Wire.rows(view, 'sections')) {
      for (const item of Wire.rows(section, 'items')) {
        const t = Wire.text(item, 'type');
        if (t === 'html' || t === 'diagram' || t === 'matrix_grid' || t === 'cell_strip' || t === 'formula' || t === 'chart' || t === 'graph') {
          return true;
        }
      }
    }
    return false;
  }

  private densityCollapsed(): boolean {
    if (!this.presentation) return false;
    return this.presentation.visualAnswersDensity === 'compact' && !this.compactExpanded &&
      this.hasComplexVisual(this.presentation.view);
  }

  private densityTextOnly(): boolean {
    return this.presentation?.visualAnswersDensity === 'text_only';
  }

  private isDenoised(): boolean {
    return this.presentation?.intelligentUIV1 === true;
  }

  private hasDuplicateLeadingHeaderTitle(p: AssistantViewModel | undefined): boolean {
    if (!p || p.pageStack.length > 0) return false;
    const rootTitle = (p.pageTitle || '').trim();
    if (!rootTitle) return false;
    const sections = p.view['sections'];
    if (!Array.isArray(sections) || sections.length === 0) return false;
    const firstSection = sections[0] as Record<string, Object>;
    const items = firstSection ? firstSection['items'] : undefined;
    if (!Array.isArray(items) || items.length === 0) return false;
    const firstItem = items[0] as Record<string, Object>;
    return Wire.text(firstItem, 'type') === 'header' && Wire.text(firstItem, 'title').trim() === rootTitle;
  }

  private usesBareSurface(): boolean {
    const p = this.presentation;
    if (!p) return false;
    const visiblePageTitle = this.hasDuplicateLeadingHeaderTitle(p) ? '' : p.pageTitle;
    const hasTitleChrome = (this.showTitle || p.pageStack.length > 0) && (!!visiblePageTitle || p.pageStack.length > 0);
    const hasRecord = !!(p.actionRecordText || p.actionRecordEntries.length > 0 || p.selectedSummaryKey);
    const hasAttempt = !!(p.canRetryOriginal || p.actionError || p.error || p.acknowledged);
    return !hasTitleChrome && !this.densityCollapsed() && usesBareHTMLSurface({
      view: p.view,
      intelligentUIV1: p.intelligentUIV1,
      density: p.visualAnswersDensity,
      onSubPage: p.pageStack.length > 0,
      hasRecord: hasRecord,
      hasAttempt: hasAttempt,
      valid: p.valid,
      complete: p.complete
    });
  }

  @Builder private cardInnerContent() {
    if (!this.presentation) {
      Text(tr('assistant_feed_view_unavailable'))
        .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.v35InkSecondary)
    } else {
      if ((this.showTitle || this.presentation.pageStack.length > 0) && ((!!this.presentation.pageTitle && !this.hasDuplicateLeadingHeaderTitle(this.presentation)) || this.presentation.pageStack.length > 0)) Row({ space: Tokens.gap }) {
        if (this.presentation.pageStack.length > 0) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('back')).fontSize(Tokens.symbolFont).fontColor([Colors.v35Ink]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('back')).bindTips(tr('back')).onClick(() => this.presentation?.back())
        if (this.presentation.pageTitle && !this.hasDuplicateLeadingHeaderTitle(this.presentation)) Text(this.presentation.pageTitle)
          .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.v35Ink)
          .layoutWeight(1).accessibilityLevel('yes')
      }.width('100%')
      if (this.presentation.error) Text(tr(this.presentation.error))
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.v35InkSecondary).width('100%')
      if (this.presentation.selectedSummaryKey) Text(tr(this.presentation.selectedSummaryKey))
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.v35InkSecondary).width('100%')
      if (this.presentation.actionRecordText) Text(this.presentation.actionRecordText)
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.v35Ink).width('100%')
        .copyOption(CopyOptions.LocalDevice)
      if (this.presentation.actionRecordEntries.length > 0) Column({ space: Tokens.fine }) {
        ForEach(this.presentation.actionRecordEntries, (entry: AssistantActionDisplayEntry) => {
          Text(entry.label + ': ' + entry.value)
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.v35InkSecondary).width('100%')
        }, (entry: AssistantActionDisplayEntry) => entry.label + ':' + entry.value)
      }.width('100%').alignItems(HorizontalAlign.Start)
      if (this.presentation.actionError) Text(tr('assistant_view_submit_failed'))
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.v35Terracotta).width('100%')
      if (this.presentation.canRetryOriginal) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('assistant_view_retry_original')).fontSize(Tokens.symbolFont).fontColor([Colors.v35Ink]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('assistant_view_retry_original')).bindTips(tr('assistant_view_retry_original'))
        .enabled(this.effectiveActive() && !this.presentation.busy)
        .onClick(() => this.presentation?.retryOriginal().catch(() => {}))
      if (!this.presentation.valid || !this.presentation.complete || this.densityTextOnly()) {
        Text(this.presentation.fallbackText || tr('assistant_feed_view_unavailable'))
          .fontSize(Tokens.typeSize('bodyReading', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .fontColor(Colors.v35Ink)
          .width('100%')
      } else if (this.densityCollapsed()) {
        Column({ space: 10 }) {
          if (this.presentation.fallbackText) {
            Text(this.presentation.fallbackText)
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.v35InkSecondary)
              .maxLines(3)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .width('100%')
          }
          Button(tr('html_card_expand'), { type: ButtonType.Capsule, stateEffect: true })
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.v35Ink)
            .backgroundColor(Colors.v35ButtonBg)
            .constraintSize({ minHeight: 36 })
            .responseRegion(ButtonStyles.barTouchRegion(36))
            .padding({ left: 16, right: 16, top: 8, bottom: 8 })
            .onClick((): void => {
              this.compactExpanded = true;
            })
            .id('assistant.view.density_expand')
        }.width('100%').alignItems(HorizontalAlign.Start)
      } else {
        ExtensionView({ model: this.presentation, compact: true, active: this.effectiveActive(), showTitle: false,
          unified: true, stripLeadingStatus: this.stripLeadingStatus && this.presentation.pageStack.length === 0,
          onLink: (address: string) => this.onLink(address) })
        if (!this.hasContent(this.presentation.view) && this.presentation.fallbackText) {
          Text(this.presentation.fallbackText)
            .fontSize(Tokens.typeSize('bodyReading', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .fontColor(Colors.v35Ink)
            .width('100%')
        }
      }
    }
  }

  build() {
    Column({ space: 0 }) {
      if (this.presentation) {
        AssistantViewEffectsMonitor({
          presentation: this.presentation,
          onConfirmation: (target: AssistantViewModel): void => this.handleConfirmationChanged(target),
          onEffect: (target: AssistantViewModel): void => this.handleEffectChanged(target)
        })
      }
      if (this.usesBareSurface()) {
        Column({ space: 0 }) {
          this.cardInnerContent()
        }.width('100%').alignItems(HorizontalAlign.Start)
          .onVisibleAreaChange([0, 1], (visible: boolean, ratio: number) => this.visibleAreaChanged(visible, ratio))
          .id('assistant.view.bare_html')
      } else {
        Column({ space: 18 }) {
          this.cardInnerContent()
        }.width('100%').alignItems(HorizontalAlign.Start)
          .padding(this.isDenoised() ? (this.env.isCompactSlab ? 16 : 22) : (this.env.isCompactSlab ? 16 : 20))
          .backgroundColor(Colors.v35Card)
          .borderRadius(Tokens.radiusSheetCard)
          .onVisibleAreaChange([0, 1], (visible: boolean, ratio: number) => this.visibleAreaChanged(visible, ratio))
      }
    }.width('100%')
  }
}

@ComponentV2
struct AssistantViewEffectsMonitor {
  @Require @Param presentation: AssistantViewModel;
  @Param onConfirmation: (presentation: AssistantViewModel) => void = () => {};
  @Param onEffect: (presentation: AssistantViewModel) => void = () => {};

  @Monitor('presentation.confirmationRevision')
  confirmationChanged(): void {
    this.onConfirmation(this.presentation);
  }

  @Monitor('presentation.effectRevision')
  effectChanged(): void {
    this.onEffect(this.presentation);
  }

  build() {
    Row().width(0).height(0).visibility(Visibility.None).accessibilityLevel('no')
  }
}
