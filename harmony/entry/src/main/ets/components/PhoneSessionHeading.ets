import { sessionModelFacts } from '../core/ModelDisplay';
import { i18n } from '@kit.LocalizationKit';
import { Colors } from '../design/Colors';
import { IconActions } from '../design/IconActions';
import { PhoneIconButton } from '../design/PhoneStyle';
import { PhoneOutlineIcon } from '../design/PhoneOutlineIcon';
import { tr, trError } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { AgentHeaderWords, AgentSessionInfo, agentHeaderWords, sessionInfoPath } from '../models/AgentSessionInfo';
import { ClientModel } from '../models/ClientModel';
import { SessionSpace } from '../models/SessionSpace';
import { Wire } from '../models/Wire';
import { TokenFormat } from '../core/TokenFormat';
import { computeContextUsage } from '../core/ContextUsage';
import type { UnifiedContextUsage } from '../core/ContextUsage';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { Haptics } from '../platform/Haptics';
import { AgentCommunicationScopesCard } from './AgentCommunicationScopesCard';
import { ContextUsageDetailRow } from './ContextUsageGauge';
import { NeedsYouPulseDot, WorkingArcSpinner } from './StatusMotionMarks';

class InfoLine {
  readonly id: string;
  readonly label: string;
  readonly value: string;
  readonly icon?: Resource;
  constructor(id: string, label: string, value: string, icon?: Resource) {
    this.id = id; this.label = label; this.value = value; this.icon = icon;
  }
}

@ComponentV2
export struct PhoneSessionHeading {
  @Require @Param model: ClientModel;
  @Require @Param space: SessionSpace;
  @Require @Param heading: string;
  @Param slim:boolean=false;
  @Event expand:() => void=() => {};
  @Event onSheetChange:(shown:boolean) => void=() => {};
  @Monitor('info.shown') sheetChanged():void { this.onSheetChange(this.info.shown); }
  @Local info: AgentSessionInfo = new AgentSessionInfo();
  @Local available: number = 0;
  @Local private env: NativeEnvironment = nativeEnvironment;
  aboutToDisappear(): void { this.info.close(); }
  @Monitor('model','model.profile','model.selected','model.connected') retarget(): void {
    if (this.info.shown && !this.info.owns(this.model)) this.info.close();
  }
  @Computed get words(): AgentHeaderWords {
    const row = this.model.selected;
    return agentHeaderWords(row,this.model.machineName(row.machine),this.space.title || Wire.text(row.data(),'space_name'),this.space.tabs.length > 0,tr);
  }
  private mark(): string {
    const data = this.model.selected.data();
    return Wire.text(data,'agent',Wire.text(data,'launcher')).toLowerCase();
  }
  private tone(): ResourceColor {
    const state = this.words.state;
    return state === 'needs_you' ? Colors.needs : state === 'error' ? Colors.danger : state === 'working' ? Colors.working :
      state === 'unread' ? Colors.unread : Colors.secondary;
  }
  @Computed get visibleSubtitle(): string {
    if (!this.model.connected) return tr('offline');
    if (this.words.short === this.words.full || !this.available) return this.words.full;
    const ui = this.getUIContext(), scale = this.env.fontScale;
    const width = ui.px2vp(ui.getMeasureUtils().measureText({textContent:this.words.full,fontSize:Tokens.cappedFontVp('caption',scale,this.env.isCompactSlab)}));
    // A quiet compact title keeps the place first. An expanded or accessibility-size bar can also name its machine.
    const compactQuiet = this.words.state === 'idle' && this.available <= 270 && scale <= 1.1;
    return compactQuiet || width + 30 > this.available ? this.words.short : this.words.full;
  }
  private markSize(): number { return 12*Math.min(this.env.fontScale,Tokens.navigationTextMaxScale); }
  private raw(key: string): string { return Wire.text(this.info.detail,key,Wire.text(this.model.selected.data(),key)); }
  private folder(): string {
    const host = this.model.machines.find((machine) => machine.id === this.model.selected.machine);
    return sessionInfoPath(this.raw('cwd'),host ? Wire.text(host.data(),'home') : '');
  }
  private permission(): string {
    const value = this.raw('permission_mode');
    return ['default','plan','auto'].includes(value) ? tr('assistant_feed_permission_'+value) : value;
  }
  private tokenCount(key: string): string {
    const n = this.info.detail[key];
    if (typeof n !== 'number' || !Number.isFinite(n)) return '';
    return TokenFormat.count(n) + ' tokens';
  }
  private displayLanguage(): string {
    return this.model.language === 'default' ? i18n.System.getSystemLanguage() : this.model.language;
  }
  @Computed get contextUsage(): UnifiedContextUsage | null {
    return computeContextUsage(this.model.selected.data(), this.info.detail);
  }
  private started(): string {
    const date = new Date(this.raw('started_at'));
    if (!Number.isFinite(date.getTime())) return '';
    return date.toLocaleString(this.displayLanguage(),{year:'numeric',month:'short',day:'numeric',hour:'numeric',minute:'2-digit'});
  }
  @Builder emblem() {
    if (this.mark().includes('claude')) Image($r('app.media.project_agent_claude')).width(this.markSize()).height(this.markSize()).objectFit(ImageFit.Contain)
    else if (this.mark().includes('codex') || this.mark()==='openai') {
      Stack() {
        Image($r('app.media.project_agent_openai'))
          .width(this.env.dark ? Math.max(10, this.markSize() - 2) : this.markSize())
          .height(this.env.dark ? Math.max(10, this.markSize() - 2) : this.markSize())
          .objectFit(ImageFit.Contain)
      }
      .width(this.env.dark ? this.markSize() + 4 : this.markSize())
      .height(this.env.dark ? this.markSize() + 4 : this.markSize())
      .borderRadius((this.markSize() + 4) / 2)
      .backgroundColor(this.env.dark ? Colors.ink : Color.Transparent)
      .accessibilityLevel('no')
    }
    else SymbolGlyph(Symbols.agent).fontSize(Tokens.cappedFontVp('badge',this.env.fontScale,this.env.isCompactSlab)).fontColor([Colors.secondary])
  }
  private runtimeRows(): InfoLine[] {
    const facts = sessionModelFacts(this.model.revisionSessionRow().data(), this.info.detail, tr);
    const agent = this.mark().includes('claude') ? 'Claude Code' : this.mark().includes('codex') ? 'Codex' : tr('version');
    return [
      new InfoLine('model',tr('rm_reply_model_picked'),facts.picked),
      new InfoLine('answered',tr('rm_reply_model_answered'),facts.answered),
      new InfoLine('launcher',tr('launcher'),facts.launcher,$r('sys.symbol.bolt')),
      new InfoLine('version',agent,this.raw('version')),
      new InfoLine('permissions',tr('phone_session_permissions'),this.permission(),$r('sys.symbol.lock_open')),
      new InfoLine('effort',tr('phone_session_effort'),facts.effort,Symbols.health),
      new InfoLine('window',tr('rm_window'),facts.window,Symbols.health),
    ];
  }
  private usageRows(): InfoLine[] {
    const turns = this.info.detail['turns'];
    const lines: InfoLine[] = [];
    if (this.contextUsage === null) {
      lines.push(new InfoLine('context',tr('phone_session_context'),this.tokenCount('context_tokens'),Symbols.health));
    }
    lines.push(
      new InfoLine('turns',tr('chat'),typeof turns === 'number' ?
        tr(turns === 1 ? 'phone_session_turn_one' : 'phone_session_turns').replace('{n}',String(turns)) : '',Symbols.persona),
      new InfoLine('output',tr('phone_session_output'),this.tokenCount('output_tokens'),$r('sys.symbol.textformat')),
      new InfoLine('started',tr('phone_session_started'),this.started(),$r('sys.symbol.clock')),
    );
    return lines;
  }
  private locationRows(): InfoLine[] {
    return [
      new InfoLine('folder',tr('phone_session_folder'),this.folder(),Symbols.folder),
      new InfoLine('branch',tr('branch'),this.raw('git_branch'),$r('sys.symbol.arrow_triangle_divide')),
    ];
  }
  @Computed get infoScale(): number {
    return Math.min(this.env.fontScale,Tokens.interfaceFontMaxScale);
  }
  private iconColumn(): number { return 8+20*this.infoScale; }
  @Builder entry(line: InfoLine) {
    Row({space:13}) {
      Stack() {
        if (line.icon) {
          SymbolGlyph(line.icon).fontSize(String(22*this.infoScale)+'vp').fontColor([Colors.link])
        } else {
          PhoneOutlineIcon({name:line.id === 'version' ? 'package' : 'cube',iconScale:this.infoScale})
        }
      }.width(this.iconColumn()).accessibilityLevel('no').id('session.info.icon.'+line.id)
      if (line.id === 'model' || line.id === 'answered') {
        Column({ space: Tokens.spaceXs }) {
          Text(line.label).fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.ink)
          Text(line.value).fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontFamily('monospace').wordBreak(WordBreak.BREAK_ALL).fontColor(Colors.secondary)
        }.layoutWeight(1).alignItems(HorizontalAlign.Start)
      } else {
        Text(line.label)
          .fontSize(Tokens.typeSize('bodyUi',this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink)
          .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
        Text(line.value)
          .fontSize(Tokens.typeSize('secondary',this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(Colors.secondary)
          .fontFamily(line.id === 'folder' || line.id === 'branch' ? 'monospace' : 'sans-serif').textAlign(TextAlign.End)
          .constraintSize({maxWidth:'59%'}).maxLines(2).textOverflow({overflow:TextOverflow.Ellipsis}).ellipsisMode(EllipsisMode.CENTER)
      }
    }.width('100%').constraintSize({minHeight:30+20*this.infoScale}).padding({left:16,right:18,top:7,bottom:7})
      .accessibilityGroup(true).id('session.info.'+line.id)
  }
  @Builder usageSection(lines: InfoLine[]) {
    Column() {
      if (this.contextUsage !== null) {
        ContextUsageDetailRow({
          usage: this.contextUsage,
          iconColumn: this.iconColumn(),
          infoScale: this.infoScale,
          language: this.displayLanguage(),
        })
      }
      ForEach(lines.filter((line: InfoLine) => !!line.value),(line: InfoLine,index: number) => {
        Stack({alignContent:Alignment.TopStart}) {
          this.entry(line)
          if (this.contextUsage !== null || index > 0) {
            Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({left:29+this.iconColumn(),right:18})
              .hitTestBehavior(HitTestMode.None).accessibilityLevel('no').id('session.info.divider.'+line.id)
          }
        }.width('100%')
      },(line: InfoLine) => line.id+':'+line.label+':'+line.value)
    }.width('100%').backgroundColor(Colors.surface).borderRadius(20).clip(true)
  }
  @Builder rows(lines: InfoLine[]) {
    Column() {
      ForEach(lines.filter((line: InfoLine) => !!line.value),(line: InfoLine,index: number) => {
        Stack({alignContent:Alignment.TopStart}) {
          this.entry(line)
          if (index > 0) {
            Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({left:29+this.iconColumn(),right:18})
              .hitTestBehavior(HitTestMode.None).accessibilityLevel('no').id('session.info.divider.'+line.id)
          }
        }.width('100%')
      },(line: InfoLine) => line.id+':'+line.label+':'+line.value)
    }.width('100%').backgroundColor(Colors.surface).borderRadius(20).clip(true)
  }
  @Builder sectionTitle(key: string) {
    Text(tr(key)).width('100%')
      .fontSize(Tokens.typeSize('sectionHeader',this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('sectionHeader'))
      .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
      .fontWeight(500)
      .fontColor(Colors.secondary).padding({left:16,top:18,bottom:8})
  }
  @Builder statusDot() {
    if (this.words.state === 'working') {
      WorkingArcSpinner({ diameter: 11, tint: Colors.working, surface: Color.Transparent, showCoreDot: false })
    } else if (this.words.state === 'needs_you') {
      NeedsYouPulseDot({ dotSize: 7, tint: Colors.needs, surface: Colors.canvas, bordered: false })
    } else {
      Circle().width(7).height(7).fill(this.tone()).accessibilityLevel('no')
    }
  }
  @Builder summary() {
    Column({space:6}) {
      Text(this.heading).width('100%')
        .fontSize(Tokens.typeSize('pageTitle',this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('pageTitle'))
        .maxFontScale(Tokens.typeMaxScale('pageTitle'))
        .fontWeight(600)
        .fontColor(Colors.ink).maxLines(2).textOverflow({overflow:TextOverflow.Ellipsis}).id('session.info.title')
      Row({space:5}) {
        Row({space:4}) {
          this.statusDot()
          Text(this.words.status)
            .fontSize(Tokens.typeSize('badge',this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('badge'))
            .maxFontScale(Tokens.typeMaxScale('badge'))
            .fontFeature(Tokens.tabularNumerals)
            .fontWeight(600)
            .fontColor(this.tone()).maxLines(1)
        }.padding({left:7,right:7,top:4,bottom:4}).backgroundColor(Colors.control).borderRadius(50)
          .accessibilityGroup(true).id('session.info.status')
        if (this.words.location) {
          Text(this.words.location)
            .fontSize(Tokens.typeSize('badge',this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('badge'))
            .maxFontScale(Tokens.typeMaxScale('badge'))
            .fontColor(Colors.secondary)
            .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).ellipsisMode(EllipsisMode.CENTER)
            .flexShrink(1).id('session.info.place')
        }
      }.width('100%')
    }.width('100%').alignItems(HorizontalAlign.Start).padding({left:4,right:4,bottom:4})
  }
  @Builder contents() {
    Column() {
      Row() {
        PhoneIconButton({symbol:IconActions.symbol('close'),label:tr('close'),identity:'session.info.close',action:() => this.info.close()})
        Text(tr('phone_session_info')).layoutWeight(1).textAlign(TextAlign.Center)
          .fontSize(Tokens.typeSize('navTitle',this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('navTitle'))
          .maxFontScale(Tokens.typeMaxScale('navTitle'))
          .fontWeight(600).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
        Blank().width(44)
      }.width('100%').padding({left:14,right:14,top:6,bottom:5})
      Scroll() {
        Column() {
          this.summary()
          if (this.info.loading) LoadingProgress().width(24).height(24).margin({top:14})
          if (this.info.error) Text(trError(this.info.error))
            .fontSize(Tokens.typeSize('secondary',this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary).width('100%').margin({top:12})
          if (this.info.owns(this.model) && this.model.selected.machine && (this.model.selected.session || this.model.selected.id)) {
            AgentCommunicationScopesCard({
              model: this.model, showSwitch: false, collapsible: true, machineId: this.model.selected.machine,
              sessionId: this.model.selected.session || this.model.selected.id, managerOverride: this.model.selected.manager
            })
          }
          if (Object.keys(this.info.detail).length) {
            this.sectionTitle('phone_session_runtime')
            this.rows(this.runtimeRows())
            if (!Wire.bool(this.info.detail,'usage_unknown')) {
              this.sectionTitle('phone_session_usage')
              this.usageSection(this.usageRows())
            }
            this.sectionTitle('location')
            this.rows(this.locationRows())
          }
        }.width('100%').padding({left:24,right:24,top:38,bottom:32}).alignItems(HorizontalAlign.Start)
      }.width('100%').layoutWeight(1)
    }.width('100%').height('100%').backgroundColor(Colors.grouped).id('session.info')
  }
  @Builder compactTitle() {
    Row() {
      Button({type:ButtonType.Capsule}) {
        Row({space:6}) {
          if (this.model.connected) {
            this.emblem()
            this.statusDot()
          } else LoadingProgress().width(12).height(12)
          Text(this.model.connected ? this.heading : tr('offline'))
            .fontSize(Tokens.typeSize('caption',this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(600).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).flexShrink(1)
        }.padding({left:12,right:12,top:4,bottom:4})
      }.padding(0).constraintSize({maxWidth:'100%',minHeight:28*Math.min(this.env.fontScale,Tokens.navigationTextMaxScale)})
        .backgroundColor(Colors.control).accessibilityText(tr('agent_reading_expand_header').replace('{title}',this.model.connected ? this.heading : tr('offline')))
        .onClick(() => { Haptics.tap(); this.expand(); }).id('chat.compactTitle')
    }.width('100%').constraintSize({minHeight:40}).justifyContent(FlexAlign.Center)
  }
  build() {
    if (this.slim) this.compactTitle()
    else Column({space:2}) {
      Text(this.heading)
        .fontSize(Tokens.typeSize('navTitle',this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('navTitle'))
        .maxFontScale(Tokens.typeMaxScale('navTitle'))
        .fontWeight(600).fontColor(Colors.ink)
        .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
      Row({space:4}) {
        this.emblem()
        this.statusDot()
        Text() {
          if (this.model.connected && this.words.state !== 'idle') {
            Span(this.words.status).fontColor(this.tone()).fontWeight(600)
            Span(this.visibleSubtitle.slice(this.words.status.length)).fontColor(Colors.secondary)
          } else Span(this.visibleSubtitle).fontColor(Colors.secondary)
        }
          .fontSize(Tokens.typeSize('caption',this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(Colors.secondary)
          .constraintSize({ maxWidth: this.available > 0 ? Math.max(40, this.available - 44) : '100%' })
          .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).flexShrink(1).id('chat.title.subtitle')
      }.justifyContent(FlexAlign.Center).constraintSize({maxWidth:'100%'}).padding({ left: Tokens.spaceS, right: Tokens.spaceS })
    }.width('100%').alignItems(HorizontalAlign.Center).justifyContent(FlexAlign.Center).constraintSize({minHeight:44})
      .onAreaChange((_:Area,area:Area) => { this.available = Number(area.width); })
      .onClick(() => { Haptics.tap(); this.info.open(this.model).catch(() => undefined); }).accessibilityGroup(true).accessibilityRole(AccessibilityRoleType.BUTTON)
      .accessibilityText(tr('phone_session_info_action').replace('{title}',this.heading)).id('chat.title')
      .bindSheet(this.info.shown,this.contents(),{height:'56%',detents:['56%',SheetSize.LARGE],dragBar:true,showClose:false,
        backgroundColor:Colors.grouped,onWillDismiss:(action:DismissSheetAction) => { this.info.close(); action.dismiss(); }})
  }
}
