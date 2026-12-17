import { MeetingAttendanceRow } from './MeetingAttendanceRow';
import { MeetingsBookingSection } from './MeetingsBookingSection';
import { MeetingsBookingModel } from '../models/MeetingsBookingModel';
import { isMeetingsJoinSupported } from '../core/MeetingsBooking';
import { ProjectMemoryCard } from './MemoryDreamingCard';
import { phoneWhenText } from '../core/PhoneDate';
import { isMeaningfulTime } from '../core/TimeRule';
import { MinutesWaitResult, resolveMinutesWait } from '../core/MinutesWait';
import { isKnownDebateStatus, MinutesDebateItem, MinutesDebatePosition, parseMinutesDebates } from '../core/MinutesDebates';
import {
  buildTranscriptView,
  exportTranscriptText,
  filterTranscriptBookmarks,
  findTranscriptMatches,
  formatOffsetClock,
  splitTranscriptMatchParts,
  stepTranscriptMatch,
  TranscriptMatchPart,
  TranscriptRow,
  transcriptRowDisplayText,
  TranscriptViewData
} from '../core/TranscriptSearch';
import {
  artifactAnchorId,
  demoSampleArtifactsForRecording,
  evaluateMeetingLiveArtifactsEvent,
  evictMissingArtifactImageKeys,
  parseKBRecordingMeta,
  parseMinutesReferences,
  parsePositiveArtifactRef,
  parseRecordingArtifacts,
  parseRecordingMinutesCitations,
  recordingArtifactDisplayTitle,
  recordingArtifactIconSymbol,
  recordingArtifactSourceKey,
  resolveMinutesFailureMessage,
  safeArtifactHttpUrl,
  splitMinutesBoldParts
} from '../core/RecordingArtifacts';
import type {
  KBRecordingMeta,
  MinutesBoldPart,
  MinutesCitationLine,
  MinutesOverview,
  MinutesReference,
  MinutesStructuredItem,
  MinutesTopic,
  MinutesTopicGroup,
  ParsedMinutesCitations,
  RecordingArtifact
} from '../core/RecordingArtifacts';
import { image } from '@kit.ImageKit';
import { pasteboard } from '@kit.BasicServicesKit';
import { toastCenter } from '../models/ToastCenter';
import { KBChatInboxPage, KBChatInboxPiece, KBInboxItem, kbInboxLine, kbInboxTier, parseChatInboxPage } from '../core/KBChatInbox';
import { isHubPageHidden } from '../core/HubModules';
import { PersonaSectionLabel, PersonaStatusPill, PersonaStatusTone } from '../design/NormalizedPrimitives';
import { i18n } from '@kit.LocalizationKit';
import { KnowledgeLandingMenu, knowledgeInk, knowledgePriorityTone, knowledgeRelevanceTone, knowledgeWash } from '../models/KnowledgeListPresentation';
import { IconActions } from '../design/IconActions';
import { Symbols } from '../design/Symbols';
import { PhoneSectionTitle, PhoneStyle } from '../design/PhoneStyle';
import { Motion } from '../design/Motion';
import { PhoneOutlineIcon } from '../design/PhoneOutlineIcon';
import { Haptics } from '../platform/Haptics';
import { NeedsYouPulseDot } from './StatusMotionMarks';
import { workspaceGridColumns, workspaceGridGutter, workspaceHorizontalPadding } from '../core/WorkspaceGrid';
import type { KnowledgeRecordingEntry } from '../models/KnowledgeRecording';
import { Colors } from '../design/Colors';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { ClientModel } from '../models/ClientModel';
import { KnowledgeDirectory, KnowledgeListEntry, KnowledgeSearchHit, KnowledgeWorkspace, RecordingFactsDraft } from '../models/KnowledgeWorkspace';
import { ResourceRow, Wire } from '../models/Wire';
import { BoundRow, reconcileBoundRows } from '../models/RowBinding';
import { MarkdownText } from './MarkdownText';
import { Tokens } from '../design/Tokens';
import { DeviceLook, deviceLook } from '../models/DeviceLook';
import { tr, trError } from '../design/Strings';
import { KBConfirmedFactsCard, KBCorrectionsSection, KBTrashSheet } from './KBCorrectionsViews';
import { common } from '@kit.AbilityKit';
import { nativeMeetingServices } from '../platform/NativeMeetingServices';
import { MeetingOccurrence } from '../models/MeetingCalendarReminders';
import { MeetingPreferences, meetingRoleLabel } from '../models/MeetingPreferences';
import { KnowledgeRecording } from '../models/KnowledgeRecording';
import { NativeRecording } from '../platform/NativeRecording';
import { KnowledgeRecordingView } from './KnowledgeRecordingView';
import { LengthMetrics, UIUtils } from '@kit.ArkUI';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { nativeReadAloud, NativeReadAloudController } from '../platform/NativeReadAloud';
import { PhoneMeetingOptions, meetingCaptureHeight, meetingDefaultTitle, meetingPlaceholderVp } from '../models/PhoneMeetingOptions';
import { PhoneMeetingTranscription } from '../models/PhoneMeetingTranscription';
import { SpeechSetupSheet } from './SpeechSetupSheet';
import { MeetingHubChoice } from '../models/MeetingHubAudio';
import { meetingAudioNetwork } from '../platform/MeetingAudioNetwork';
import { ActiveRecordingsStore, activeRecordingsStore } from '../models/ActiveRecordingsStore';
import type { ActiveHubRecording } from '../core/SupervisionFleet';
import { formatElapsedRecordingClock, recordingDeviceLabelKey } from '../core/SupervisionFleet';
import { matchReviewSnapshotForFile } from '../core/ReviewShares';
import type { ReviewShareDraft, ReviewSnapshotSummary } from '../core/ReviewShares';
import { ReviewCenterStore, reviewCenterStore } from '../models/ReviewCenterStore';
import { ReviewCenterPage } from './ReviewCenterPage';
import { ReviewShareSheet } from './ReviewShareSheet';
import type { Binding } from '@kit.ArkUI';

const KB_KINDS: string[] = ['projects', 'topics', 'chats', 'people', 'docs', 'meetings', 'events'];
// The iPhone's caption symbols have different advances and optical bounds; ArkUI's glyphs use a square em.
// Express their native measurements in em, so the same proportions apply to every width and font setting.
class KindSymbolMetrics {
  advance: number;
  size: number;
  horizontalScale: number;
  constructor(advance: number, size: number, horizontalScale: number) {
    this.advance = advance; this.size = size; this.horizontalScale = horizontalScale;
  }
}
const KIND_SYMBOLS: Map<string, KindSymbolMetrics> = new Map<string, KindSymbolMetrics>([
  ['projects', new KindSymbolMetrics(1.28, 1.20, 1.00)], ['topics', new KindSymbolMetrics(1.30, 1.15, 1.22)],
  ['chats', new KindSymbolMetrics(1.70, 1.32, 1.23)], ['people', new KindSymbolMetrics(2.14, 1.18, 1.55)],
  ['docs', new KindSymbolMetrics(1.11, 1.15, 0.95)], ['meetings', new KindSymbolMetrics(1.46, 1.34, 0.96)],
  ['events', new KindSymbolMetrics(1.26, 1.04, 1.11)], ['recordings', new KindSymbolMetrics(1.26, 1.15, 1.00)]
]);

@ComponentV2
struct KnowledgeLibraryRow {
  @Require @Param row: ResourceRow;
  @Require @Param symbol: Resource;
  @Param language:string='default';
  @Param cardSurface: boolean = false;
  @Event open: () => void = () => {};
  @Local badgesWidth:number=0;
  @Local environment:NativeEnvironment=nativeEnvironment;
  @Computed get entry(): KnowledgeListEntry { return new KnowledgeListEntry(this.row); }

  private dateLabel(): string {
    const locale = this.language === 'default' ? i18n.System.getSystemLanguage() : this.language;
    return phoneWhenText(this.entry.updated, Date.now(), locale);
  }
  private textWidth(label:string,points:number,bold:boolean):number {
    const ctx=this.getUIContext(), scale=Math.min(nativeEnvironment.fontScale,Tokens.interfaceScaleFor(points));
    return ctx.px2vp(ctx.getMeasureUtils().measureText({textContent:label,fontSize:String(points*scale)+'vp',fontWeight:bold ? FontWeight.Bold : FontWeight.Medium}));
  }
  @Computed get fittedTags():string[] {
    const pills:string[]=[];
    if (this.entry.priority) pills.push(this.entry.priority);
    if (this.entry.duration) pills.push(tr(this.entry.duration==='long' ? 'knowledge_project_long' : 'knowledge_project_short'));
    if (this.entry.relevance>0) pills.push(tr('kb_relevance_value').replace('{n}',String(this.entry.relevance)));
    let used=0;
    for (const label of pills) used+=this.textWidth(label,12,label===this.entry.priority)+12+(used ? 6 : 0);
    const tags:string[]=[];
    for (const tag of this.entry.tags.slice(0,2)) {
      const width=this.textWidth('#'+tag,12,false)+(used ? 6 : 0);
      if (used+width>this.badgesWidth) break; used+=width;tags.push(tag);
    }
    return tags;
  }
  private priority():string { return knowledgePriorityTone(this.entry.priority); }
  private rowLineHeight(ordinary:number,largest:number):string {
    return PhoneStyle.settingsExampleLineHeight(ordinary,largest,this.environment.fontScale);
  }
  @Builder badge(value:string,tone:string,bold:boolean=false) {
    Text(value).fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
      .fontFeature(Tokens.tabularNumerals)
      .fontWeight(bold ? FontWeight.Bold : FontWeight.Medium)
      .lineHeight(this.rowLineHeight(14.33,21.67))
      .maxLines(1).fontColor(knowledgeInk(tone,nativeEnvironment.dark)).padding({left:6,right:6,top:2,bottom:2})
      .borderRadius(Tokens.radiusCapsule).backgroundColor(knowledgeWash(tone,nativeEnvironment.dark)).flexShrink(0)
  }
  build() {
    Row({space:12}) {
      Stack() {
        Rect().width(36).height(36).radius(Tokens.radiusControl).fill(knowledgeWash(this.priority(),nativeEnvironment.dark))
        SymbolGlyph(this.symbol).fontSize('16vp').fontWeight(FontWeight.Medium).fontColor([knowledgeInk(this.priority(),nativeEnvironment.dark)])
      }.width(36).height(36).flexShrink(0)
      Column({space:4}) {
        Flex({direction:FlexDirection.Row,alignItems:ItemAlign.Baseline,space:{main:LengthMetrics.vp(6)}}) {
          Text(this.row.title || this.row.id)
            .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .lineHeight(this.rowLineHeight(20.33,27.67))
            .fontWeight(600).fontColor(Colors.ink).layoutWeight(1).maxLines(2)
          if (this.dateLabel())
            Text(this.dateLabel())
              .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
              .fontFeature(Tokens.tabularNumerals)
              .lineHeight(this.rowLineHeight(14.33,21.67))
              .fontColor(Colors.mutedInk).flexShrink(0).maxLines(1)
        }.width('100%')
        if (this.entry.summary) Text(this.entry.summary)
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).maxLines(2)
          .lineHeight(this.rowLineHeight(18,25.33))
          .lineSpacing(LengthMetrics.vp(PhoneStyle.formSize(2,0.67,this.environment.fontScale)),{onlyBetweenLines:true})
          .textOverflow({overflow:TextOverflow.Ellipsis})
        Flex({wrap:FlexWrap.Wrap,alignItems:ItemAlign.Center,alignContent:FlexAlign.Center,space:{main:LengthMetrics.vp(6),cross:LengthMetrics.vp(4)}}) {
          if (this.entry.priority) this.badge(this.entry.priority,this.priority(),true)
          if (this.entry.duration) this.badge(tr(this.entry.duration==='long' ? 'knowledge_project_long' : 'knowledge_project_short'),this.entry.duration==='long' ? 'blue' : 'neutral')
          if (this.entry.relevance>0) this.badge(tr('kb_relevance_value').replace('{n}',String(this.entry.relevance)),knowledgeRelevanceTone(this.entry.relevance))
          ForEach(this.fittedTags,(tag:string)=>{
            Text('#'+tag).fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
              .lineHeight(this.rowLineHeight(14.33,21.67)).fontColor(Colors.secondary).maxLines(1)
          },(tag:string)=>tag)
        }.width('100%').padding({top:1}).onAreaChange((_previous:Area,area:Area)=>{ const width=Number(area.width);if (this.badgesWidth!==width) this.badgesWidth=width; })
      }.layoutWeight(1).alignItems(HorizontalAlign.Start)
      SymbolGlyph(Symbols.expand).fontSize('12vp').width(12).fontColor([Colors.secondary]).alignSelf(ItemAlign.Center)
    }.width('100%').alignItems(VerticalAlign.Top).padding({left:this.cardSurface ? 16 : 20,right:this.cardSurface ? 14 : 18,top:this.cardSurface ? 16 : 19,bottom:this.cardSurface ? 16 : 19}).constraintSize({minHeight:63})
      .backgroundColor(Colors.surface).borderRadius(this.cardSurface ? PhoneStyle.cardRadius : 0)
      .border(this.cardSurface ? {width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:PhoneStyle.cardRadius} : {width:0})
      .shadow(this.cardSurface ? PhoneStyle.cardElevation(this.environment.dark) : {radius:0,color:Color.Transparent})
      .accessibilityGroup(true).onClick(() => { Haptics.tap(); this.open(); }).id('knowledge.entry.'+this.row.path+'.'+this.row.id)
  }
}

// Keep the selectable text mounted when only the native appearance changes.
@ComponentV2
struct RecordingProfileCard {
  @BuilderParam content:()=>void;
  @Local environment:NativeEnvironment=nativeEnvironment;
  @Local measuredHeight:number=0;
  build() {
    Stack({alignContent:Alignment.TopStart}) {
      if (this.environment.dark) {
        Rect().width('100%').height(this.measuredHeight).radius(Tokens.radiusPanel).fill(Colors.surface)
          .hitTestBehavior(HitTestMode.None).accessibilityLevel('no')
      } else {
        Rect().width('100%').height(this.measuredHeight).radius(Tokens.radiusPanel).fill(Colors.surface)
          .hitTestBehavior(HitTestMode.None).accessibilityLevel('no')
      }
      Column() { this.content() }.width('100%').alignItems(HorizontalAlign.Start)
        .padding({left:20,right:20,top:21,bottom:21})
        .onAreaChange((_:Area,next:Area)=>{
          const height=Number(next.height);
          if (Number.isFinite(height) && this.measuredHeight!==height) this.measuredHeight=height;
        })
    }.width('100%').borderRadius(Tokens.radiusPanel)
      .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:Tokens.radiusPanel})
      .shadow(PhoneStyle.cardElevation(this.environment.dark)).id('knowledge.summary')
  }
}

@ComponentV2
export struct KnowledgeWorkspacePage {
  @Local look: DeviceLook = deviceLook;
  @Local environment:NativeEnvironment=nativeEnvironment;
  @Local private readAloud: NativeReadAloudController = nativeReadAloud;
  @Local private rootWidth: number = 0;
  @Local dispatchExpanded: boolean = false;
  @Local facts: RecordingFactsDraft = new RecordingFactsDraft();
  @Local removedFacts: string = '';
  private removedFactsOwner: string = '';
  private removedFactsNotice: number = 0;
  @Local recordingTools: boolean = false;
  @Local transcriptReviewOpen: boolean = false;
  @Local transcriptSearchQuery: string = '';
  @Local transcriptSelectedId: string = '';
  @Local transcriptBookmarksOnly: boolean = false;
  @Require @Param model: ClientModel;
  @Param row: ResourceRow | undefined = undefined;
  @Param list: ResourceRow[] = [];
  @Param visible: boolean = true;
  @Param rail: boolean = false;
  @Param initialKind: string = '';
  @Param landingMenu:KnowledgeLandingMenu|undefined=undefined;
  @Event onOpenMap:()=>void=()=>{};
  @Event onOpenMemory:()=>void=()=>{};
  @Param editRevision: number = 0;
  @Param phoneRecordingDetail: boolean = false;
  @Local metadataSheet: boolean = false;
  @Local trashSheetOpen: boolean = false;
  @Local localMeetings: boolean = false;
  @Param meetingMenu:PhoneMeetingOptions|undefined=undefined;
  @Local fallbackMeetingMenu:PhoneMeetingOptions=new PhoneMeetingOptions();
  private options():PhoneMeetingOptions { return this.meetingMenu || this.fallbackMeetingMenu; }
  private editingMeeting():boolean {
    return this.pageAvailable && this.visible && this.initialKind==='recordings' && !this.row && !this.recordingOpen &&
      this.recording.captureState!=='requesting' && this.recording.captureState!=='recording';
  }
  @Monitor('meetingMenu','meetingKind','privateMeeting','recording.captureState','recordingOpen','model.features','model.connected','visible')
  syncMeetingOptions():void {
    const menu=this.options();
    if (!this.editingMeeting()) { menu.clear(this.recording);return; }
    const key=this.recordingScope(),generation=this.model.connectionGeneration();
    const permitted=():boolean=>this.editingMeeting() && this.recordingScope()===key && this.model.connectionGeneration()===generation;
    const canMark=this.meetingKind==='meeting' && this.model.connected && this.model.features.includes('meeting_conversation');
    menu.bind(this.recording,true,canMark,this.privateMeeting,permitted,(mark:boolean):void=>{
      if (permitted() && this.meetingKind==='meeting' && this.model.features.includes('meeting_conversation')) this.privateMeeting=mark;
    },()=>NativeRecording.meetingLanguages(),()=>NativeRecording.meetingInputs());
  }
  @Local recordingTitleWidth:number=0;
  @Local recordingPageHeight: number = 0;
  private placeholderSize():string {
    const ctx=this.getUIContext(),preferred=17*Math.min(nativeEnvironment.fontScale,Tokens.interfaceScaleFor(17));
    const width=this.recordingTitleWidth || (nativeEnvironment.windowWidthPx ? ctx.px2vp(nativeEnvironment.windowWidthPx)-72 : 0);
    const label=this.defaultRecordingTitle(this.meetingKind);
    const measured=ctx.px2vp(ctx.getMeasureUtils().measureText({textContent:label,fontSize:String(preferred)+'vp',fontWeight:FontWeight.Medium}));
    return meetingPlaceholderVp(width,measured,preferred);
  }
  private defaultRecordingTitle(kind:string):string {
    return meetingDefaultTitle(kind,new Date(),this.model.language==='default' ? i18n.System.getSystemLanguage() : this.model.language,
      tr('phone_record_meeting'),tr('phone_record_note'));
  }
  @Local meetingKind: string = 'meeting';
  @Local meetingPreferences:MeetingPreferences = new MeetingPreferences();
  @Local meetingSpeech:PhoneMeetingTranscription = new PhoneMeetingTranscription();
  @Local meetingsBooking:MeetingsBookingModel = new MeetingsBookingModel();
  @Local meetingNetworkReady:boolean=false;
  @Local selectedAudioOwner:string='';
  @Local private speechSetupOpen:boolean=false;
  private confirmVersion:number=0;
  private stopMeetingEvents:(()=>void)|undefined;
  @Local invitationOverride:string='';
  @Local privateMeeting:boolean=false;
  private canInvite():boolean { return this.model.connected && this.model.features.includes('meeting_attendance') && this.model.features.includes('meeting_conversation'); }
  private roomRole():string {
    if (this.meetingKind!=='meeting' || !this.canInvite() || this.invitationOverride==='off') return 'off';
    if (!this.invitationOverride) return this.meetingPreferences.role;
    return this.meetingPreferences.role==='participant' ? 'participant' : 'listener';
  }
  @Monitor('model.features') meetingFeaturesChanged():void {
    this.stopMeetingEvents?.();this.stopMeetingEvents=undefined;this.resetMeetingMode();
    if (!this.model.features.includes('meeting_conversation')) this.privateMeeting=false;
    if (!this.pageAvailable || !this.visible || this.initialKind!=='recordings' || this.row) return;
    this.meetingPreferences.open(this.model);
    this.meetingSpeech.open(this.model);
    void this.meetingsBooking.refresh(this.model);
    const model=this.model;
    if (model.connected && !model.demo) this.stopMeetingEvents=model.observeEvents((raw:string):void => {
      if (!this.pageAvailable || !this.visible || this.model!==model || raw.length>2*1024*1024) return;
      const kind=Wire.text(Wire.parse(raw),'type');
      if (['assistant','assistant_config','assistant_settings','plugin','plugins','extensions','features'].includes(kind)) {
        this.resetMeetingMode();this.meetingSpeech.open(model);
      }
    });
    const context=this.getUIContext().getHostContext() as common.UIAbilityContext,owner=this.recordingScope();
    this.meetingNetworkReady=false;
    if (context) meetingAudioNetwork.initialize(context).then(()=>{
      if (this.pageAvailable && owner===this.recordingScope()) this.meetingNetworkReady=true;
    }).catch(()=>{});
  }

  private resetMeetingMode():void { this.confirmVersion++; this.selectedAudioOwner=''; }
  private readyForHub():boolean {
    return this.meetingKind==='meeting' && this.pageAvailable && this.visible && this.model.connected && !this.model.demo &&
      this.meetingNetworkReady && this.meetingSpeech.offered && this.meetingSpeech.ready &&
      ['meeting_conversation','meeting_live_view','meeting_transcription'].every((key:string)=>this.model.features.includes(key));
  }
  private modeOwner():string {
    return JSON.stringify([this.recordingScope(),this.model.connectionGeneration(),this.model.profile.baseUrl,this.model.profile.pin,
      this.meetingSpeech.extensionRef,this.meetingSpeech.serviceName(),meetingAudioNetwork.wifiOnly]);
  }
  private pickedHub():boolean { return this.readyForHub() && this.selectedAudioOwner===this.modeOwner(); }
  private chooseMode(hub:boolean):void { this.confirmVersion++; this.selectedAudioOwner=hub && this.readyForHub() ? this.modeOwner() : ''; }
  private hubService():string { return this.meetingSpeech.serviceName() || tr('persona'); }
  private hasMeetingSpeechSetupOffer():boolean {
    return this.meetingKind==='meeting' && !this.readyForHub() && !!this.meetingSpeech.setupOffer && this.model.connected && !this.model.demo;
  }
  private hubUnavailable():boolean {
    return this.meetingKind==='meeting' && this.meetingSpeech.offered && this.meetingSpeech.mode==='hub' && !this.readyForHub();
  }
  private sourceName(hub:boolean):string {
    return hub ? tr('meeting_cloud_service').replace('{service}',this.hubService()) : tr('meeting_this_device');
  }
  private setMeetingKind(kind:string):void {
    if (kind!==this.meetingKind) { this.resetMeetingMode(); this.meetingKind=kind; this.privateMeeting=false; }
  }
  private startContext():string {
    return JSON.stringify([this.modeOwner(),this.meetingKind,this.meetingTitle,this.roomRole(),this.privateMeeting,this.selectedCalendarEvent,this.options().selectedInput]);
  }
  private modePrivacy(hub:boolean):string {
    const days=this.meetingSpeech.retentionDays;
    const invited=this.roomRole()!=='off';
    if (invited && !hub) return tr(days ? 'meeting_room_privacy_local_days' : 'phone_meeting_live_note').replace('{days}',String(days));
    const message=tr(hub ? (days ? 'meeting_start_privacy_cloud_days' : 'meeting_start_privacy_cloud') : (days ? 'meeting_start_privacy_local_days' : 'phone_record_audio_local'))
      .replace('{service}',this.meetingSpeech.serviceName() || tr('meeting_configured_service')).replace('{days}',String(days));
    return invited ? message+' '+tr('meeting_room_text_shared') : message;
  }

  @Local meetingTitle: string = '';
  @Local calendarEvents:MeetingOccurrence[]=[];
  private selectedCalendarEvent:string='';
  private recordingCalendarEvent:string='';
  @Monitor('recording.captureState') meetingCaptureChanged():void {
    if (this.recordingCalendarEvent && this.recording.captureState!=='recording') { this.recordingCalendarEvent='';nativeMeetingServices.setRecordingEvent(''); }
  }
  @Local calendarState: string = '';
  private calendarRequest: number = 0;
  @Local showIgnored: boolean = false;
  @Local refreshing: boolean = false;
  @Local filterWidth:number=0;
  private separateTagLine():boolean {
    return this.filterWidth>0 && this.filterWidth<215*Math.min(nativeEnvironment.fontScale,Tokens.interfaceScaleFor(14));
  }
  @Event onAllMeetings: () => void = () => { this.localMeetings = true; this.workspace.setKind('meetings'); };
  private localOwner: string = '';
  private localOpening: Promise<void> | undefined;
  @Event onOpenResource: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onChat: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onLink: (url: string) => void = (_url: string) => {};
  @Local workspace: KnowledgeWorkspace = new KnowledgeWorkspace();
  @Local entryRowBindings: BoundRow<ResourceRow>[] = [];
  @Local resultRowBindings: BoundRow<KnowledgeSearchHit>[] = [];
  @Local agentRowBindings: BoundRow<ResourceRow>[] = [];
  private rowBindingOwner: Object | undefined;
  private rowBindingScope: string = '';
  @Local momentText: string = '';
  @Local selectedActions: string[] = [];
  @Local chatInboxDoneShown: boolean = false;
  @Local recordingOpen: boolean = false;
  @Local recording: KnowledgeRecording = new KnowledgeRecording(new NativeRecording());
  @Local private activeRecordings: ActiveRecordingsStore = activeRecordingsStore;
  @Local private recordingClockNow: number = Date.now();
  private recordingClockTimer: number = -1;
  private recordingScroller: Scroller = new Scroller();
  private detailScroller: Scroller = new Scroller();
  @Local private litArtifact: number = -1;
  private litArtifactToken: number = 0;
  @Local private expandedArtifactExcerpts: number[] = [];
  @Local private artifactImageRevision: number = 0;
  @Local private artifactPreviewOpen: boolean = false;
  @Local private previewArtifact: RecordingArtifact | undefined = undefined;
  @Local private previewArtifactPixels: image.PixelMap | undefined = undefined;
  @Local private previewArtifactFailed: boolean = false;
  private artifactImageGeneration: number = 0;
  private artifactThumbMap: Map<string, image.PixelMap> = new Map<string, image.PixelMap>();
  private artifactThumbOrder: string[] = [];
  private artifactBytesMap: Map<string, ArrayBuffer> = new Map<string, ArrayBuffer>();
  private artifactBytesOrder: string[] = [];
  private artifactBytesTotal: number = 0;
  private artifactThumbFailed: Set<string> = new Set<string>();
  private artifactThumbInflight: Set<string> = new Set<string>();
  private lastArtifactList: RecordingArtifact[] = [];
  private stopRecordingArtifactEvents: (() => void) | undefined;
  private knownArtifactsRev: number | undefined = undefined;
  private lastVisible: boolean = true;
  private workspaceOpening: boolean = false;
  private queuedRefresh: boolean = false;
  private openSerial: number = 0;
  private pageAvailable: boolean = false;
  @Local private reviewStore: ReviewCenterStore = reviewCenterStore;
  @Local private reviewShareOpen: boolean = false;
  @Local private reviewCenterOpen: boolean = false;
  @Local private reviewTargetId: string = '';
  @Local private reviewDraft: ReviewShareDraft = { title: '', markdown: '' };
  private releaseReviewStore: (() => void) | undefined = undefined;

  private menuCurrent():boolean { return this.pageAvailable && this.visible && !this.row && (!this.initialKind || this.initialKind === 'meetings'); }
  @Monitor('workspace.tags','workspace.tag','workspace.query','model.profile','model.connected','visible','row','landingMenu')
  syncLandingMenu():void {
    if (this.menuCurrent()) {
      const scope=this.model.scope(),generation=this.model.connectionGeneration();
      this.landingMenu?.bind(this.workspace,()=>this.menuCurrent() && this.model.owns(generation,scope),()=>this.onOpenMap());
    } else this.landingMenu?.clear(this.workspace);
  }
  aboutToAppear(): void {
    this.pageAvailable = true; this.syncMeetingOptions();this.syncLandingMenu(); this.meetingFeaturesChanged(); this.lastVisible = this.visible; this.syncRowBindings(); this.openWorkspace();
    this.releaseReviewStore = this.reviewStore.attach(this.model);
    this.syncRecordingArtifactObserver();
    if (!this.row || this.initialKind === 'recordings') {
      this.activeRecordings.configure(this.model);
    }
    this.syncRecordingClockTimer();
    if (this.initialKind === 'recordings' && !this.row) {
      this.loadRecordings().catch(() => undefined);
      this.activeRecordings.refresh(this.model).catch(() => undefined);
    }
  }
  aboutToDisappear(): void {
    if (this.releaseReviewStore) {
      this.releaseReviewStore();
      this.releaseReviewStore = undefined;
    }
    if (this.recordingClockTimer !== -1) { clearInterval(this.recordingClockTimer); this.recordingClockTimer = -1; }
    this.landingMenu?.clear(this.workspace);
    this.pageAvailable=false;this.options().clear(this.recording);this.stopMeetingEvents?.();this.stopMeetingEvents=undefined;
    this.stopRecordingArtifactEvents?.(); this.stopRecordingArtifactEvents = undefined;
    this.litArtifactToken++; this.litArtifact = -1;
    this.releaseAllArtifactImages();
    this.resetMeetingMode(); this.meetingSpeech.close(); this.meetingPreferences.close(); this.calendarRequest++; this.localOwner=''; this.localOpening=undefined; this.openSerial++; this.workspaceOpening=false; this.queuedRefresh=false;
    this.workspace.hide(); this.recording.dispose().catch(() => undefined);
  }

  @Monitor('editRevision') editTagsRequested(): void {
    if (!this.pageAvailable || !this.visible || this.row?.path!=='recordings' || this.workspace.selected.id!==this.row.id) return;
    if (this.phoneRecordingDetail) this.recordingTools=false;
    this.workspace.beginEdit();
    this.metadataSheet=this.workspace.editOpen;
  }
  @Monitor('workspace.editOpen') metadataChanged():void { if (!this.workspace.editOpen) this.metadataSheet=false; }
  @Monitor('row') rowChanged(): void {
    this.metadataSheet=false; this.facts.close(); this.removedFacts=''; this.removedFactsOwner=''; this.recordingTools=false; this.transcriptReviewOpen=false; this.transcriptSearchQuery=''; this.transcriptSelectedId=''; this.transcriptBookmarksOnly=false; this.chatInboxDoneShown=false;
    this.resetRecordingArtifactUiState();
    this.syncRecordingArtifactObserver();
    this.syncRowBindings(); this.openWorkspace();
  }

  @Monitor('model.profile') profileChanged(): void {
    this.reviewStore.configure(this.model);
    if (!this.row || this.initialKind === 'recordings') {
      this.activeRecordings.configure(this.model);
    }
    this.options().clear(this.recording);
    this.metadataSheet=false; this.facts.close(); this.removedFacts=''; this.removedFactsOwner=''; this.recordingTools=false; this.transcriptReviewOpen=false; this.transcriptSearchQuery=''; this.transcriptSelectedId=''; this.transcriptBookmarksOnly=false; this.chatInboxDoneShown=false; this.showIgnored=false; this.recordingOpen = false;
    this.resetRecordingArtifactUiState();
    this.selectedCalendarEvent=''; this.calendarRequest++; this.calendarEvents=[]; this.calendarState=''; this.meetingTitle=''; this.meetingKind='meeting';
    this.privateMeeting=false; this.invitationOverride='';this.syncMeetingOptions();this.meetingFeaturesChanged(); this.localMeetings = false; this.localOwner = ''; this.localOpening = undefined;
    this.recording.stopForBackground().catch(() => undefined); this.syncRecordingArtifactObserver(); this.syncRowBindings(); this.openWorkspace();
    if (this.initialKind === 'recordings' && !this.row) this.loadRecordings().catch(() => undefined);
  }
  @Monitor('model.connected') connectionChanged(): void {
    this.reviewStore.configure(this.model);
    this.meetingFeaturesChanged();
    this.syncRecordingArtifactObserver();
    if (this.model.connected) {
      this.refreshWhenReady();
      if (this.recordingOpen || this.initialKind === 'recordings') {
        this.loadRecordings().catch(() => undefined);
      }
      if (!this.row || this.initialKind === 'recordings') {
        this.activeRecordings.refresh(this.model).catch(() => undefined);
      }
    }
  }
  @Monitor('visible') visibilityChanged(): void {
    const becameVisible = !this.lastVisible && this.visible;
    this.lastVisible = this.visible;
    if (!this.visible) {
      this.stopMeetingEvents?.();this.stopMeetingEvents=undefined;
      this.stopRecordingArtifactEvents?.(); this.stopRecordingArtifactEvents = undefined;
      this.resetMeetingMode();
    } else if (becameVisible && this.pageAvailable) {
      this.syncRecordingArtifactObserver();
      if (this.initialKind === 'recordings') {
        this.meetingFeaturesChanged();
        if (!this.row || this.initialKind === 'recordings') {
          this.activeRecordings.refresh(this.model).catch(() => undefined);
        }
      }
    }
    this.syncRecordingClockTimer();
    if (becameVisible && this.pageAvailable && !this.row) this.refreshWhenReady();
  }
  @Monitor('workspace.artifactsRaw') recordingArtifactsChanged(): void {
    const next = this.activeRecordingArtifacts();
    const evicted = evictMissingArtifactImageKeys(this.lastArtifactList, next);
    const recId = this.activeRecordingId();
    for (const n of evicted) {
      this.forgetArtifactImage(recId, n);
    }
    this.lastArtifactList = next;
  }
  @Monitor('workspace.entries', 'workspace.results', 'workspace.agents') rowSourcesChanged(): void { this.syncRowBindings(); }

  private openWorkspace(): void {
    const serial = ++this.openSerial;
    this.workspaceOpening = true;
    this.workspace.open(this.model, this.row, this.list, this.initialKind).catch(() => undefined).finally(() => {
      if (serial !== this.openSerial) return;
      this.workspaceOpening = false;
      const shouldRefresh = this.queuedRefresh; this.queuedRefresh = false;
      if (shouldRefresh && this.pageAvailable) this.workspace.refresh().catch(() => undefined);
    });
  }

  private refreshWhenReady(): void {
    if (!this.pageAvailable) return;
    if (this.workspaceOpening) { this.queuedRefresh = true; return; }
    this.workspace.refresh().catch(() => undefined);
  }

  private syncRowBindings(): void {
    const scope = JSON.stringify([this.model.scope(), this.model.profile.id, this.model.profile.manager, this.row?.key() || 'list']);
    this.entryRowBindings = reconcileBoundRows(this.entryRowBindings, this.workspace.entries, (row: ResourceRow) => row.key(),
      this.rowBindingOwner, this.model, this.rowBindingScope, scope);
    this.resultRowBindings = reconcileBoundRows(this.resultRowBindings, this.workspace.results, (hit: KnowledgeSearchHit) => hit.entry.key(),
      this.rowBindingOwner, this.model, this.rowBindingScope, scope);
    this.agentRowBindings = reconcileBoundRows(this.agentRowBindings, this.workspace.agents, (row: ResourceRow) => row.key(),
      this.rowBindingOwner, this.model, this.rowBindingScope, scope);
    this.rowBindingOwner = this.model; this.rowBindingScope = scope;
  }

  private recordingScope(): string {
    return JSON.stringify([this.model.scope(),this.model.pairingRevision(),this.row?.manager || this.model.profile.manager]);
  }
  private async loadRecordings(): Promise<boolean> {
    const context = this.getUIContext().getHostContext(), key = this.recordingScope();
    if (!this.pageAvailable || !context || this.model.demo || !this.model.profile.id) return false;
    if (key !== this.localOwner) {
      this.localOwner = key;
      this.localOpening = this.recording.open(this.model,this.row?.manager || this.model.profile.manager,context as common.UIAbilityContext);
    }
    const pending = this.localOpening;
    if (pending) {
      try { await pending; } finally { if (this.localOpening === pending) this.localOpening = undefined; }
    }
    return this.pageAvailable && this.visible && key === this.localOwner && this.recordingScope() === key;
  }
  @Monitor('activeRecordings.recordings', 'visible', 'initialKind')
  syncRecordingClockTimer(): void {
    const needsTick = this.pageAvailable && this.visible && this.initialKind === 'recordings' && this.otherActiveRecordings().length > 0;
    if (needsTick && this.recordingClockTimer === -1) {
      this.recordingClockNow = Date.now();
      this.recordingClockTimer = setInterval(() => { this.recordingClockNow = Date.now(); }, 1000);
    } else if (!needsTick && this.recordingClockTimer !== -1) {
      clearInterval(this.recordingClockTimer);
      this.recordingClockTimer = -1;
    }
  }
  private confirmStopActiveRecording(item: ActiveHubRecording): void {
    const owner = this.model;
    const scope = owner.scope(), generation = owner.connectionGeneration();
    this.getUIContext().showAlertDialog({
      title: tr('supervision_meeting_stop_title'),
      message: tr('supervision_meeting_stop_body'),
      primaryButton: { value: tr('supervision_meeting_keep_recording'), action: () => {} },
      secondaryButton: {
        value: tr('supervision_meeting_stop'),
        fontColor: Colors.danger,
        action: () => {
          if (!owner.owns(generation, scope)) return;
          Haptics.attention();
          void this.activeRecordings.stopRecording(owner, item.id).then((state) => {
            if (!owner.owns(generation, scope)) return;
            if (!state && this.activeRecordings.lastError) {
              toastCenter.error(tr(this.activeRecordings.lastError));
            }
          });
        }
      }
    });
  }
  private requestRecordingStart():void {
    if (!this.model.isRecordingModuleAllowed()) {
      this.getUIContext().getPromptAction().showToast({ message: tr('xiaoyi_recording_module_off') });
      return;
    }
    if (!this.pageAvailable || !this.visible || !this.recording.canStart()) return;
    const other = this.otherActiveRecordings()[0];
    if (other && this.meetingKind === 'meeting') {
      const device = tr(recordingDeviceLabelKey(other.device));
      this.getUIContext().showAlertDialog({
        title: tr('supervision_meeting_already_title').replace('{device}', device),
        message: tr('supervision_meeting_already_body').replace('{device}', device).replace('{name}', other.name || tr('knowledge_kind_meetings')),
        primaryButton: { value: tr('cancel'), action: () => {} },
        secondaryButton: {
          value: tr('supervision_meeting_start_anyway'),
          action: () => { this.proceedRecordingStart(); }
        }
      });
      return;
    }
    this.proceedRecordingStart();
  }
  private proceedRecordingStart(): void {
    if (!this.pageAvailable || !this.visible || !this.recording.canStart()) return;
    if (!this.pickedHub()) {
      this.openRecording('',true).catch(() => undefined);
      return;
    }
    const version=++this.confirmVersion, context=this.startContext();
    this.getUIContext().showAlertDialog({title:tr('meeting_start_confirm_title'),message:this.modePrivacy(true),
      primaryButton:{value:tr('cancel'),action:() => { if (version===this.confirmVersion) this.confirmVersion++; }},
      secondaryButton:{value:tr('meeting_start_send'),action:() => {
        if (version!==this.confirmVersion || !this.pickedHub() || !this.recording.canStart() || context!==this.startContext()) return;
        this.confirmVersion++;
        const choice=new MeetingHubChoice(this.model,this.meetingSpeech.extensionRef,this.meetingSpeech.serviceName(),meetingAudioNetwork.wifiOnly);
        this.openRecording('',true,choice,context).catch(() => undefined);
      }}
    });
  }

  private async openRecording(id:string='', start:boolean=false, choice?:MeetingHubChoice, context:string=''):Promise<void> {
    const kind=this.meetingKind, role=this.roomRole(), privateMark=kind==='meeting' && this.privateMeeting, input=this.options().selectedInput, event=kind==='meeting' ? this.selectedCalendarEvent : '';
    const title=this.meetingTitle.trim() || this.defaultRecordingTitle(kind);
    if (!await this.loadRecordings()) return;
    if (id) this.recording.selectEntry(id);
    if (choice && (!choice.matches(this.model) || !this.pickedHub() || context!==this.startContext())) {
      this.recordingOpen=true;this.recording.error='request_updated';
      return;
    }
    this.recordingOpen=true;
    if (!start || !this.recording.canStart()) return;
    this.resetMeetingMode();
    if (await this.recording.start(kind,title,role,privateMark,choice,input)) {
      this.recordingCalendarEvent=event;nativeMeetingServices.setRecordingEvent(event);this.selectedCalendarEvent='';
      this.meetingTitle=''; this.calendarEvents=[]; this.calendarState=''; this.invitationOverride=''; this.privateMeeting=false;this.meetingKind='meeting';
    }
  }

  private otherActiveRecordings(): ActiveHubRecording[] {
    const ownId = this.recording?.captureState === 'recording' ? (this.recording.entry?.id || '') : '';
    return this.activeRecordings ? this.activeRecordings.otherThan(ownId) : [];
  }

  // Calendar lookup only fills the local draft. Starting an attended or cloud-transcribed meeting uses the selected title.
  private async readMeetingCalendar(): Promise<void> {
    const context=this.getUIContext().getHostContext() as common.UIAbilityContext, owner=this.recordingScope();
    if (!context || this.calendarState==='loading') return;
    const revision=++this.calendarRequest;
    this.calendarState='loading'; this.calendarEvents=[];
    try {
      const events=await nativeMeetingServices.today(context);
      if (!this.pageAvailable || revision!==this.calendarRequest || owner!==this.recordingScope()) return;
      this.calendarEvents=events;
      this.calendarState=this.calendarEvents.length ? 'ready' : 'phone_meeting_calendar_empty';
    } catch (error) {
      if (this.pageAvailable && revision===this.calendarRequest && owner===this.recordingScope())
        this.calendarState=(error as Error).message==='permission_denied' ? 'permission_denied' : 'failed';
    }
  }

  private deleteRecording(): void {
    const id = this.recording.entry?.id, scope = this.model.scope(), pairing = this.model.pairingRevision();
    this.getUIContext().showAlertDialog({ title: tr('knowledge_recording_delete_local'), message: this.recording.entry?.startedAt || tr('confirm'),
      primaryButton: { value: tr('cancel'), action: (): void => {} },
      secondaryButton: { value: tr('delete'), action: (): void => {
        if (this.recordingOpen && this.model.scope() === scope && this.model.pairingRevision() === pairing && this.recording.entry?.id === id) this.recording.deleteLocal();
      } } });
  }

  @Builder recordingSheet() {
    Scroll() { KnowledgeRecordingView({ model:this.recording,clientModel:this.model,recordingAllowed:this.model.isRecordingModuleAllowed(),onStart:():void => this.requestRecordingStart(),onDeleteLocal: (): void => this.deleteRecording() }) }
      .width('100%').height('100%').align(Alignment.TopStart).backgroundColor(Colors.grouped)
  }

  private visibleKinds(): string[] {
    return this.model.canPreviewDemoRecordings() ? KB_KINDS.concat(['recordings']) : KB_KINDS;
  }

  @Local kindsWidth: number = 0;
  @Computed get kindLabelWidths(): Map<string, number> {
    const context = this.getUIContext(), widths = new Map<string, number>();
    for (const kind of this.visibleKinds()) {
      const pixels = context.getMeasureUtils().measureText({
        textContent: this.kindLabel(kind), fontSize: Tokens.interfaceFontVp(15, nativeEnvironment.fontScale),
        fontWeight: 600
      });
      widths.set(kind, context.px2vp(Math.ceil(pixels)));
    }
    return widths;
  }
  private kindSymbolPointSize(): number {
    return 13 * Math.min(nativeEnvironment.fontScale, Tokens.interfaceScaleFor(13));
  }
  @Computed get kindsLayout(): number {
    const context = this.getUIContext();
    const width = this.kindsWidth || (nativeEnvironment.windowWidthPx ? context.px2vp(nativeEnvironment.windowWidthPx)-32 : 360);
    const kinds = this.visibleKinds();
    let labels = 0, symbols = 0;
    for (const kind of kinds) {
      labels += this.kindLabelWidths.get(kind) || 0;
      symbols += this.kindSymbolPointSize() * KIND_SYMBOLS.get(kind)!.advance;
    }
    const count = kinds.length;
    if (labels + symbols + count*28 + (count-1)*8 <= width) return 0;
    if (labels + count*24 + (count-1)*6 <= width) return 1;
    if (labels + count*16 + (count-1)*4 <= width) return 2;
    return 3;
  }
  private kindLabel(kind: string): string { return tr(kind==='people' ? 'kb_people' : kind==='events' ? 'kb_events' : 'knowledge_kind_' + kind); }
  private kindIcon(kind: string): Resource {
    if (kind === 'projects') return $r('sys.symbol.square_stack_3d');
    if (kind === 'chats') return $r('sys.symbol.text_bubble_left_2');
    if (kind === 'people') return $r('sys.symbol.person_3');
    if (kind === 'meetings') return $r('sys.symbol.video');
    if (kind === 'events') return Symbols.calendar;
    if (kind === 'recordings') return $r('sys.symbol.mic');
    return kind === 'topics' ? $r('sys.symbol.lightbulb') : Symbols.document;
  }
  private clock(seconds: number): string {
    const whole = Number.isFinite(seconds) ? Math.max(0,Math.floor(seconds)) : 0;
    return String(Math.floor(whole / 60)) + ':' + String(whole % 60).padStart(2,'0');
  }
  private clockTime(ms:number): string {
    const date=new Date(ms);
    return String(date.getHours()).padStart(2,'0')+':'+String(date.getMinutes()).padStart(2,'0');
  }
  private localDate(raw:string): string {
    if (!isMeaningfulTime(raw, Date.now(), false)) return '';
    const date = new Date(raw);
    return Number.isFinite(date.getTime()) ? date.toLocaleDateString() + ' ' + String(date.getHours()).padStart(2,'0') + ':' + String(date.getMinutes()).padStart(2,'0') : '';
  }
  private projectRows(section: string): BoundRow<ResourceRow>[] {
    return this.entryRowBindings.filter((binding: BoundRow<ResourceRow>) => new KnowledgeListEntry(binding.value).section === section);
  }
  @Computed get visibleProjectSections():string[] {
    return ['focus','active','done','ignored'].filter((section:string)=>this.projectRows(section).length>0);
  }
  private sectionLabel(section: string): string {
    if (section === 'focus') return tr('knowledge_focus');
    if (section === 'active') return tr(this.projectRows('focus').length ? 'knowledge_other_active' : 'knowledge_status_active');
    if (section === 'ignored') return tr('knowledge_not_project');
    return tr('knowledge_status_done');
  }
  private isProjectList(): boolean { return this.workspace.kind === 'projects' && !this.workspace.query.trim(); }

  private visibleLocal(): KnowledgeRecordingEntry[] {
    const q = this.workspace.query.trim().toLowerCase();
    return this.recording.entries.filter((v:KnowledgeRecordingEntry) =>
      v.uploadState !== 'stored' && (!q || [v.title,v.startedAt,v.transcript].join(' ').toLowerCase().includes(q)));
  }

  private tagOptions(): SelectOption[] {
    const options: SelectOption[] = [{ value: tr('knowledge_all_tags') }];
    this.workspace.tags.forEach((tag: string) => options.push({ value: '#' + tag }));
    return options;
  }


  private selectTag(index: number): void { this.workspace.setTag(index === 0 ? '' : this.workspace.tags[index - 1] || ''); }

  @Builder knowledgeFilters() {
    Menu() {
      if (!this.workspace.query.trim()) MenuItemGroup({ header: tr('knowledge_filter_tag') }) {
        ForEach(this.tagOptions(), (option: SelectOption, index: number) => {
          MenuItem({ content: option.value }).selected((this.workspace.tag ? '#' + this.workspace.tag : tr('knowledge_all_tags')) === option.value).selectIcon(true)
            .onClick(() => this.selectTag(index))
        }, (option: SelectOption) => String(option.value))
      }
    }.width(Tokens.popupWidth)
  }

  private listCompact(): boolean {
    return this.environment.isCompactSlab || Tokens.isCompactWidth(this.rootWidth);
  }
  private knowledgeColumns(): number {
    return workspaceGridColumns(this.rootWidth, this.environment.fontScale, 3);
  }
  private knowledgeSidePadding(): number {
    return workspaceHorizontalPadding(this.rootWidth);
  }

  @Builder searchField(meetings:boolean) {
    Search({value:this.workspace.query,placeholder:tr(meetings ? 'phone_record_search' : 'kb_search_profiles')})
      .textFont({size:Tokens.cappedFontVp('bodyUi', this.environment.fontScale, this.listCompact())})
      .placeholderFont({size:Tokens.cappedFontVp('bodyUi', this.environment.fontScale, this.listCompact())})
      .minFontScale(Tokens.typeMinScale('bodyUi'))
      .maxFontScale(Tokens.typeMaxScale('bodyUi'))
      .constraintSize({minHeight:this.landingMenu ? PhoneStyle.formSize(44,58,this.environment.fontScale) : Math.max(44,Math.ceil(28*Math.min(this.environment.fontScale,Tokens.interfaceScaleFor(17)))+10)})
      .margin({top:this.landingMenu ? 0 : 8,bottom:this.landingMenu ? 0 : 8})
      .borderRadius(Tokens.radiusCapsule).backgroundColor(Colors.control)
      .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:Tokens.radiusCapsule})
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .onChange((value:string) => this.workspace.setQuery(value)).id('knowledge.search')
  }
  @Builder libraryRow(row: ResourceRow, cardSurface: boolean = false) {
    KnowledgeLibraryRow({row:row, language:this.model.language, symbol:this.kindIcon(row.path), cardSurface:cardSurface, open:():void => {
      this.workspace.openEntry(row).then((next:ResourceRow) => this.onOpenResource(next)).catch(() => undefined);
    }})
  }
  @Builder searchHit(hit:KnowledgeSearchHit) {
    Column({space:4}) {
      Text(hit.entry.title || hit.entry.id).fontSize(Tokens.typeSize('cardTitle', this.listCompact()))
        .minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle')).fontWeight(600).fontColor(Colors.ink).maxLines(2)
      Text(this.kindLabel(hit.entry.path) + ' · ' + String(hit.count)).fontSize(Tokens.typeSize('label', this.listCompact()))
        .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
      ForEach(hit.hits.slice(0,2), (line:string,index:number) => Text(line).fontSize(Tokens.typeSize('secondary', this.listCompact()))
        .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.secondary)
        .maxLines(2).textOverflow({overflow:TextOverflow.Ellipsis}), (line:string,index:number) => String(index) + ':' + line)
    }.width('100%').padding(14).alignItems(HorizontalAlign.Start).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
      .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:PhoneStyle.cardRadius})
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .onClick(() => { Haptics.tap(); this.workspace.openEntry(hit.entry).then((next:ResourceRow) => this.onOpenResource(next)).catch(() => undefined); })
      .id('knowledge.hit.' + hit.entry.path + '.' + hit.entry.id)
  }
  @Builder sectionEntries() {
    if (this.workspace.query.trim()) {
      ForEach(this.resultRowBindings, (binding:BoundRow<KnowledgeSearchHit>) => {
        ListItem() { this.searchHit(binding.value) }
      }, (binding:BoundRow<KnowledgeSearchHit>) => binding.key)
    } else {
      ForEach(this.entryRowBindings, (binding:BoundRow<ResourceRow>) => {
        ListItem() { this.libraryRow(binding.value) }
      }, (binding:BoundRow<ResourceRow>) => binding.key)
    }
  }
  @Builder listStatus() {
    if (this.workspace.error) ListItem() {
      Row({space:8}) {
        Text(tr(this.workspace.error)).fontSize(Tokens.typeSize('secondary', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.secondary).layoutWeight(1)
        Button(tr('retry'),{buttonStyle:ButtonStyleMode.TEXTUAL})
          .fontSize(Tokens.typeSize('buttonSecondary', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .constraintSize({minHeight:Tokens.controlBar}).fontColor(Colors.link).onClick(() => this.workspace.refresh()).id('knowledge.retry')
      }.width('100%').padding(10)
    }
    if (this.workspace.loading && !this.workspace.entries.length && !this.workspace.results.length)
      ListItem() { LoadingProgress().width(26).height(26).margin(10) }
    if (!this.workspace.loading && !this.workspace.error && (this.initialKind !== 'recordings' || !this.visibleLocal().length) && (this.workspace.query.trim() ? !this.workspace.results.length : !this.workspace.entries.length))
      ListItem() { Text(tr(this.workspace.query.trim() ? 'knowledge_no_results' : this.workspace.kind === 'recordings' ? 'phone_read_only_recording' : 'knowledge_empty'))
        .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary).padding(10) }
  }
  @Builder kindGlyph(kind: string, metrics: KindSymbolMetrics) {
    Stack({alignContent:Alignment.Center}) {
      SymbolGlyph(this.kindIcon(kind)).fontSize(String(this.kindSymbolPointSize() * metrics.size)+'vp')
        .width(this.kindSymbolPointSize() * metrics.size).height(this.kindSymbolPointSize() * metrics.size)
        .fontColor([kind===this.workspace.kind ? Colors.onAction : Colors.ink])
    }.width(this.kindSymbolPointSize() * metrics.advance).height(Tokens.interfaceFontVp(18, nativeEnvironment.fontScale)).clip(true)
  }
  @Builder kindChip(kind:string) {
    Button({type:ButtonType.Capsule}) {
      Row({space:4}) {
        if (this.kindsLayout===0 || this.kindsLayout===3) this.kindGlyph(kind, KIND_SYMBOLS.get(kind)!)
        Text(this.kindLabel(kind)).fontSize(Tokens.typeSize('secondary', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .lineHeight(String(18 * Math.min(nativeEnvironment.fontScale, Tokens.interfaceScaleFor(15)))+'vp')
          .width(this.kindLabelWidths.get(kind)).maxLines(1)
          .fontWeight(kind===this.workspace.kind ? 600 : FontWeight.Medium)
          .fontColor(kind===this.workspace.kind ? Colors.onAction : Colors.ink)
      }
    }.constraintSize({minHeight:34}).padding({left:this.kindsLayout===2 ? 8 : 12,right:this.kindsLayout===2 ? 8 : 12,top:8,bottom:8})
      .backgroundColor(kind===this.workspace.kind ? Colors.action : Colors.control)
      .animation(Motion.state(this.environment.reduceMotion))
      .accessibilitySelected(kind===this.workspace.kind).onClick(() => {
        Haptics.selection();
        Motion.run(this.getUIContext(), Motion.state(this.environment.reduceMotion), () => { this.workspace.setKind(kind); });
      }).id('knowledge.kind.'+kind)
  }
  @Computed get compactKinds(): boolean {
    return !!this.landingMenu || (this.rootWidth > 0 && this.rootWidth < 600);
  }
  @Builder kindBar() {
    if (this.compactKinds) {
      Stack({ alignContent: Alignment.End }) {
        Scroll() {
          Row({ space: Tokens.spaceS }) {
            ForEach(this.visibleKinds(), (kind: string) => { this.kindChip(kind); }, (kind: string) => kind)
          }
          .padding({ right: 20 })
        }
        .scrollable(ScrollDirection.Horizontal)
        .scrollBar(BarState.Off)
        .align(Alignment.Start)
        .width('100%')
        .id('knowledge.kinds')

        Row()
          .width(24)
          .height(PhoneStyle.formSize(38, 50, this.environment.fontScale))
          .linearGradient({
            direction: GradientDirection.Right,
            colors: [
              [Colors.groupedTransparent, 0],
              [Colors.grouped, 1]
            ]
          })
          .hitTestBehavior(HitTestMode.None)
          .accessibilityLevel('no')
      }
      .width('100%')
      .onAreaChange((_previous: Area, area: Area) => { const width = Number(area.width); if (width !== this.kindsWidth) this.kindsWidth = width; })
    } else {
      Flex({wrap:FlexWrap.Wrap,alignItems:ItemAlign.Center,alignContent:FlexAlign.Center,space:{main:LengthMetrics.vp(this.kindsLayout===2 ? 4 : this.kindsLayout===0 ? 8 : 6),cross:LengthMetrics.vp(8)}}) {
        ForEach(this.visibleKinds(),(kind:string)=>{ this.kindChip(kind) },(kind:string)=>kind)
      }.width('100%').onAreaChange((_previous:Area,area:Area)=>{ const width=Number(area.width);if (width!==this.kindsWidth)this.kindsWidth=width; })
        .id('knowledge.kinds')
    }
  }
  @Builder tagFilter() {
    if (this.workspace.tags.length || this.workspace.tag) {
      Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
        Row({space:5}) {
          Text(this.workspace.tag ? '#' + this.workspace.tag : tr('knowledge_all_tags'))
            .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.link).flexShrink(1).maxLines(2).textOverflow({overflow:TextOverflow.Ellipsis})
            .id('knowledge.filters.label')
          SymbolGlyph(Symbols.down).fontSize('12vp').fontColor([Colors.link])
        }
      }.constraintSize({minHeight:Math.max(34,Math.ceil(21*Math.min(nativeEnvironment.fontScale,Tokens.interfaceScaleFor(17)))+10),maxWidth:'100%'})
        .padding({left:8,right:8,top:5,bottom:5}).backgroundColor(Color.Transparent)
        .accessibilityText(tr('knowledge_filter_tag')).bindMenu(this.knowledgeFilters).id('knowledge.filters')
    }
  }
  @Builder libraryHeading(title:string,count:number,section:string) {
    Row({space:6}) {
      Text(title).fontSize(Tokens.typeSize('sectionHeader', this.listCompact())).minFontScale(Tokens.typeMinScale('sectionHeader')).maxFontScale(Tokens.typeMaxScale('sectionHeader')).fontWeight(600)
        .fontColor(Colors.secondary).id('knowledge.group.title.'+section)
      Text(String(count)).fontSize(Tokens.typeSize('sectionHeader', this.listCompact())).minFontScale(Tokens.typeMinScale('sectionHeader')).maxFontScale(Tokens.typeMaxScale('sectionHeader')).fontWeight(600)
        .fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary).opacity(0.7)
      if (section==='ignored') SymbolGlyph(this.showIgnored ? Symbols.down : Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
    }.width('100%').padding({left:20,right:20,top:10,bottom:10}).accessibilityGroup(true)
      .accessibilityText(title+' '+String(count)).onClick(section==='ignored' ? ():void=>{
        Haptics.tap();
        Motion.run(this.getUIContext(), Motion.layout(this.environment.reduceMotion), () => { this.showIgnored=!this.showIgnored; });
      } : undefined).id('knowledge.group.'+section)
  }
  @Builder rootList() {
    Column({space:6}) {
      Row({space:4}) {
        Column() { this.searchField(false) }.layoutWeight(1)
        if (!this.landingMenu && !this.separateTagLine() && !this.workspace.query.trim() && (this.workspace.tags.length || this.workspace.tag))
          Button({type:ButtonType.Circle}) { SymbolGlyph(Symbols.filter).fontSize('16vp').fontColor([Colors.link]) }
            .width(38).height(38).padding(0).backgroundColor(Colors.surface).accessibilityText(tr('knowledge_filter_tag')+' · '+(this.workspace.tag || tr('knowledge_all_tags')))
            .responseRegion(ButtonStyles.touchRegion(38))
            .bindMenu(this.knowledgeFilters).id('knowledge.filters')
        if (this.initialKind !== 'recordings') {
          if (this.workspace.kind === 'projects') {
            Button({ type: ButtonType.Circle }) {
              SymbolGlyph($r('sys.symbol.trash')).fontSize('16vp').fontColor([Colors.link])
            }
            .width(38).height(38).padding(0).backgroundColor(Colors.surface)
            .responseRegion(ButtonStyles.touchRegion(38))
            .accessibilityText(tr('kb_trash_title'))
            .onClick(() => { Haptics.tap(); this.trashSheetOpen = true; })
            .id('knowledge.trash.open')
          }
          Button({type:ButtonType.Capsule}) {
            Row({space:4}) {
              SymbolGlyph($r('sys.symbol.book')).fontSize('14vp').fontColor([Colors.link]).accessibilityLevel('no')
              Text(tr('memory_open_button'))
                .fontSize(Tokens.typeSize('caption', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.link)
                .maxLines(1)
            }
          }
          .constraintSize({minHeight:36})
          .padding({left:12,right:12,top:6,bottom:6})
          .backgroundColor(Colors.surface)
          .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:Tokens.radiusCapsule})
          .responseRegion(ButtonStyles.barTouchRegion(36))
          .accessibilityText(tr('admin_memory'))
          .onClick(() => { Haptics.tap(); this.onOpenMemory(); })
          .id('knowledge.open_memory')
        }
      }.width('100%').onAreaChange((_:Area,area:Area)=>{this.filterWidth=Number(area.width);})
      if (!this.workspace.query.trim()) {
        Column() { this.kindBar() }.width('100%').margin({
          top: this.compactKinds ? Tokens.spaceS : (this.environment.fontScale > 1.3 ? 28 : 36),
          bottom: this.compactKinds ? Tokens.spaceXs : 0
        })
        if (!this.landingMenu && this.separateTagLine() && (this.workspace.tags.length || this.workspace.tag)) this.tagFilter()
      }
      Refresh({ refreshing: $$this.refreshing }) { List() {
        this.listStatus()
        if (!this.workspace.query.trim() && !this.isProjectList() && this.entryRowBindings.length) ListItem() {
          this.libraryHeading(this.workspace.tag ? '#' + this.workspace.tag : tr('all'),this.workspace.entries.length,'all')
        }
        if (this.isProjectList()) {
          ForEach(this.visibleProjectSections, (section: string) => {
            ListItem() {
              this.libraryHeading(this.sectionLabel(section),this.projectRows(section).length,section)
            }.margin({top:section===this.visibleProjectSections[0] ? 0 : 17.33})
            if (section !== 'ignored' || this.showIgnored) {
              if (this.knowledgeColumns() > 1) {
                ListItem() {
                  GridRow({columns:this.knowledgeColumns(),gutter:{x:workspaceGridGutter(this.knowledgeColumns()),y:workspaceGridGutter(this.knowledgeColumns())}}) {
                    ForEach(this.projectRows(section), (binding: BoundRow<ResourceRow>) => {
                      GridCol({span:1}) { this.libraryRow(binding.value, true) }
                    }, (binding: BoundRow<ResourceRow>) => binding.key)
                  }.width('100%')
                }
              } else {
                ListItemGroup() {
                  ForEach(this.projectRows(section), (binding: BoundRow<ResourceRow>) => {
                    ListItem() { this.libraryRow(binding.value) }
                  }, (binding: BoundRow<ResourceRow>) => binding.key)
                }.divider({strokeWidth:0.5,color:Colors.divider,startMargin:68,endMargin:20}).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
                  .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:PhoneStyle.cardRadius})
                  .shadow(PhoneStyle.cardElevation(this.environment.dark)).clip(true)
              }
            }
          }, (section: string) => section)
        } else if (this.entryRowBindings.length || this.resultRowBindings.length) {
          if (this.knowledgeColumns() > 1) {
            ListItem() {
              GridRow({columns:this.knowledgeColumns(),gutter:{x:workspaceGridGutter(this.knowledgeColumns()),y:workspaceGridGutter(this.knowledgeColumns())}}) {
                if (this.workspace.query.trim()) {
                  ForEach(this.resultRowBindings, (binding:BoundRow<KnowledgeSearchHit>) => {
                    GridCol({span:1}) { this.searchHit(binding.value) }
                  }, (binding:BoundRow<KnowledgeSearchHit>) => binding.key)
                } else {
                  ForEach(this.entryRowBindings, (binding:BoundRow<ResourceRow>) => {
                    GridCol({span:1}) { this.libraryRow(binding.value, true) }
                  }, (binding:BoundRow<ResourceRow>) => binding.key)
                }
              }.width('100%')
            }
          } else {
            ListItemGroup() {
              this.sectionEntries()
            }.divider({strokeWidth:0.5,color:Colors.divider,startMargin:this.workspace.query.trim() ? 56 : 68,endMargin:this.workspace.query.trim() ? 0 : 20})
              .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
              .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:PhoneStyle.cardRadius})
              .shadow(PhoneStyle.cardElevation(this.environment.dark)).clip(true)
          }
        }

      }.cachedCount(5).width('100%').height('100%') }.onRefreshing(() => {
        this.workspace.refresh().finally(() => { this.refreshing=false; });
      }).layoutWeight(1).width('100%').id('knowledge.entries')
      Column() {}
        .width(0).height(0)
        .bindSheet($$this.trashSheetOpen, this.trashSheetBuilder(), {
          height: SheetSize.LARGE,
          showClose: false,
          backgroundColor: Colors.sheetBackground
        })
    }.width('100%').height('100%').padding({left:this.knowledgeSidePadding(),right:this.knowledgeSidePadding(),top:this.landingMenu ? 4 : 6,bottom:8}).backgroundColor(Colors.grouped)
      .onAreaChange((_:Area,area:Area)=>{ const w=Number(area.width); if (Number.isFinite(w) && w>0 && Math.abs(w-this.rootWidth)>0.5) this.rootWidth=w; })
  }
  @Builder transcriptionLine() {
    Row({space:8}) {
      if (this.pickedHub()) SymbolGlyph($r('sys.symbol.ellipsis_bubble')).fontSize(Tokens.interfaceFontVp(17,nativeEnvironment.fontScale)).fontColor([Colors.secondary])
      else Image($r('sys.media.ohos_ic_public_device_phone')).width(this.recordingMetric(15,21.3)).height(this.recordingMetric(17,23))
        .fillColor(this.hubUnavailable() && !this.hasMeetingSpeechSetupOffer() ? Colors.working : Colors.secondary).accessibilityLevel('no')
      Text(tr('meeting_transcription_label'))
        .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(this.readyForHub() ? Colors.link : Colors.secondary).opacity(this.readyForHub() ? 0.5 : 1)
      Text(this.hubUnavailable() && !this.hasMeetingSpeechSetupOffer() ? tr('meeting_hub_unavailable') : this.sourceName(this.pickedHub()))
        .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontWeight(FontWeight.Medium)
        .fontColor(this.hubUnavailable() && !this.hasMeetingSpeechSetupOffer() ? Colors.working : Colors.ink).layoutWeight(1).textAlign(TextAlign.Start)
      if (this.readyForHub()) Row() {
        PhoneOutlineIcon({name:'choices',iconScale:this.recordingMetric(1,1.33),color:Colors.link})
      }.opacity(0.25)
    }.width('100%').constraintSize({minHeight:PhoneStyle.groupedRowHeight(nativeEnvironment.fontScale)}).padding({left:20,right:20})
  }
  @Builder transcriptionMenu() {
    Menu() {
      ForEach(['device','hub'],(mode:string) => {
        MenuItem({content:this.sourceName(mode==='hub')}).contentFont({size:Tokens.interfaceFontVp(16,nativeEnvironment.fontScale)}).selected(this.pickedHub()===(mode==='hub')).selectIcon(true)
          .onClick(() => this.chooseMode(mode==='hub')).id('recordings.transcription.'+mode)
      },(mode:string)=>mode)
    }.width(250)
  }

  @Builder meetingFormDivider() {
    Divider().strokeWidth(1).color(Colors.divider).margin({left:20,right:20})
  }

  @Builder meetingInviteMenu() {
    Menu() {
      MenuItem({content:tr('phone_meeting_remove')}).contentFontColor(Colors.danger)
        .onClick(() => { this.invitationOverride='off'; }).id('recordings.invite.remove')
    }
  }

  @Builder meetingPeople() {
    Row({space:16}) {
      Column({space:4}) {
        Text(tr('you').slice(0,1)).width(40).height(40).fontSize(Tokens.cappedFontVp('cardTitle', nativeEnvironment.fontScale, this.listCompact()))
          .fontWeight(FontWeight.Medium).textAlign(TextAlign.Center).backgroundColor(Colors.control).borderRadius(Tokens.radiusCapsule).fontColor(Colors.ink)
        Text(tr('you')).fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.ink)
          .lineHeight(String(this.recordingMetric(15.7,23))+'vp')
      }
      if (this.roomRole()==='off') {
        Button({type:ButtonType.Normal}) {
          Column({space:4}) {
            Stack() {
              SymbolGlyph($r('sys.symbol.person_badge_plus')).fontSize(Tokens.interfaceFontVp(19,nativeEnvironment.fontScale)).fontColor([Colors.link])
            }.width(40).height(40).border({width:1,radius:Tokens.radiusCapsule,color:Colors.link,style:BorderStyle.Dashed})
            Text(tr('phone_meeting_invite')).fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.link)
              .lineHeight(String(this.recordingMetric(15.7,23))+'vp')
          }
        }.padding(0).backgroundColor(Color.Transparent).accessibilityText(tr('phone_meeting_invite'))
          .onClick(() => { this.invitationOverride='invite'; }).id('recordings.invite')
      } else {
        Button({type:ButtonType.Normal}) {
          Column({space:4}) {
            Image(this.look.avatarUri || $r('app.media.phone_persona_face')).width(40).height(40).objectFit(ImageFit.Cover).borderRadius(Tokens.radiusCapsule)
            Text(tr('persona')).fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.ink)
              .lineHeight(String(this.recordingMetric(15.7,23))+'vp')
            Text(tr(meetingRoleLabel(this.roomRole()))).fontSize(Tokens.typeSize('label', this.listCompact())).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontColor(Colors.secondary)
              .lineHeight(String(this.recordingMetric(14.3,21.7))+'vp').id('recordings.invite.detail')
          }
        }.padding(0).backgroundColor(Color.Transparent).accessibilitySelected(true)
          .accessibilityText(tr('persona')+' · '+tr(meetingRoleLabel(this.roomRole())))
          .bindMenu(this.meetingInviteMenu).id('recordings.invite')
      }
    }.width('100%').alignItems(VerticalAlign.Top).padding({left:20,right:20,top:18.5,bottom:18.5})
  }

  @Builder recordingHome() {
    Column({space:6}) {
      Refresh({ refreshing: $$this.refreshing }) {
      List() {
        ListItem() {
          Column() {
            Button({type:ButtonType.Normal}) {
              Row({space:12}) {
                PhoneOutlineIcon({name:'calendarAgenda',iconScale:this.recordingMetric(1,1.33),color:Colors.link})
                Text(tr('phone_meeting_calendar')).fontSize(Tokens.typeSize('cardTitle', this.listCompact())).minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle')).fontColor(Colors.link).layoutWeight(1)
                if (this.calendarState==='loading') LoadingProgress().width(18).height(18)
              }.width('100%')
            }.width('100%').constraintSize({minHeight:this.recordingMetric(52.3,59.3)}).padding({left:20,right:20,top:8,bottom:8})
              .backgroundColor(Color.Transparent).onClick(() => this.readMeetingCalendar()).id('recordings.calendar')
            if (this.calendarState && !['loading','ready'].includes(this.calendarState))
              Text(tr(this.calendarState)).fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.secondary).width('100%').padding({left:15,right:15,bottom:9})
            ForEach(this.calendarEvents,(event:MeetingOccurrence) => {
              Button({type:ButtonType.Normal}) {
                Text(this.clockTime(event.start)+'  '+event.title)
                  .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontFeature(Tokens.tabularNumerals).fontColor(Colors.ink).width('100%')
              }.width('100%').constraintSize({minHeight:44}).padding({left:15,right:15}).backgroundColor(Color.Transparent)
                .onClick(() => { this.setMeetingKind('meeting'); this.meetingTitle=event.title; this.selectedCalendarEvent=event.id; this.calendarEvents=[]; this.calendarState=''; })
            },(event:MeetingOccurrence) => event.key())
          }.width('100%').borderRadius(Tokens.radiusPanel).backgroundColor(Colors.surface)
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:Tokens.radiusPanel})
            .shadow(PhoneStyle.cardElevation(this.environment.dark))
        }
        ListItem() {
          Column() {
            Row() {
              TextInput({text:this.meetingTitle,placeholder:this.defaultRecordingTitle(this.meetingKind)})
                .fontSize(Tokens.typeSize('bodyUi', this.listCompact()))
                .placeholderFont({size:this.placeholderSize(),weight:FontWeight.Medium}).placeholderColor(Colors.tertiary).width('100%')
                .onAreaChange((_:Area,next:Area)=>{this.recordingTitleWidth=Number(next.width);})
                .constraintSize({minHeight:this.meetingTitle ? Math.max(44,Math.ceil(24*nativeEnvironment.fontScale)+8) : 44})
                .padding(0).borderRadius(0).enterKeyType(EnterKeyType.Done)
                .backgroundColor(Color.Transparent).onChange((v:string) => { this.meetingTitle=v; this.selectedCalendarEvent=''; }).id('recordings.title')
            }.width('100%').padding({left:20,right:20}).constraintSize({minHeight:this.recordingMetric(51.3,58.3)})
            this.meetingFormDivider()
            Row() {
              Row() {
                ForEach(['meeting','note'],(kind:string) => {
                  Button({type:ButtonType.Capsule}) {
                    Text(tr(kind==='meeting' ? 'phone_record_meeting' : 'phone_record_note'))
                      .fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.navigationTextMaxScale)
                      .fontWeight(this.meetingKind===kind ? 600 : FontWeight.Normal).fontColor(Colors.ink)
                      .width('100%').constraintSize({minHeight:29}).textAlign(TextAlign.Center).borderRadius(Tokens.radiusCapsule)
                      .backgroundColor(this.meetingKind===kind ? Colors.surface : Color.Transparent)
                      .animation(Motion.state(this.environment.reduceMotion))
                  }.layoutWeight(1).constraintSize({minHeight:32}).padding({left:1.5,right:1.5}).responseRegion({x:0,y:-6,width:'100%',height:44})
                    .backgroundColor(Color.Transparent)
                    .accessibilitySelected(this.meetingKind===kind).onClick(() => { Haptics.selection(); this.setMeetingKind(kind); }).id('recordings.kind.'+kind)
                },(kind:string) => kind)
              }.width('100%').constraintSize({minHeight:32}).borderRadius(Tokens.radiusCapsule).backgroundColor(Colors.control)
            }.width('100%').constraintSize({minHeight:60}).padding({left:20,right:20})
            if (this.meetingKind==='meeting' && this.canInvite()) {
              this.meetingFormDivider()
              this.meetingPeople()
            }
            if (this.meetingKind==='note') {
              this.meetingFormDivider()
              Row() {
                Text(tr('meeting_note_without_minutes')).fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.secondary)
                  .layoutWeight(1)
              }.width('100%').constraintSize({minHeight:this.recordingMetric(51.3,58.3)}).padding({left:20,right:20,top:7,bottom:7})
                .accessibilityGroup(true).id('recordings.kind.detail')
            }
            this.meetingFormDivider()
              if (this.readyForHub()) {
                Button({type:ButtonType.Normal}) { this.transcriptionLine() }
                  .width('100%').padding(0).backgroundColor(Color.Transparent)
                  .accessibilityText(tr('meeting_transcription_label')+' · '+this.sourceName(this.pickedHub()))
                  .bindMenu(this.transcriptionMenu).id('recordings.transcription')
              } else if (this.hasMeetingSpeechSetupOffer()) {
                Row({ space: Tokens.spaceXs }) {
                  Column() { this.transcriptionLine() }.layoutWeight(1)
                    .accessibilityGroup(true)
                    .accessibilityText(tr('meeting_transcription_label')+' · '+this.sourceName(false))
                    .id('recordings.transcription')
                  Button({ type: ButtonType.Normal }) {
                    Row({ space: 3 }) {
                      Text(tr('speech_setup_use_service').replace('{service}', this.meetingSpeech.setupOffer?.name || ''))
                        .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                        .minFontScale(Tokens.typeMinScale('secondary'))
                        .maxFontScale(Tokens.typeMaxScale('secondary'))
                        .fontWeight(FontWeight.Medium)
                        .fontColor(Colors.link)
                        .maxLines(1)
                        .textOverflow({ overflow: TextOverflow.Ellipsis })
                      SymbolGlyph($r('sys.symbol.chevron_right'))
                        .fontSize('12vp')
                        .fontColor([Colors.link])
                    }
                  }
                  .buttonStyle(ButtonStyleMode.TEXTUAL)
                  .backgroundColor(Color.Transparent)
                  .constraintSize({ minWidth: 44, minHeight: Math.max(44, PhoneStyle.groupedRowHeight(nativeEnvironment.fontScale)) })
                  .responseRegion(ButtonStyles.barTouchRegion(Math.max(44, PhoneStyle.groupedRowHeight(nativeEnvironment.fontScale))))
                  .padding({ left: 4, right: 20 })
                  .accessibilityText(tr('speech_setup_use_service').replace('{service}', this.meetingSpeech.setupOffer?.name || ''))
                  .onClick(() => {
                    Haptics.tap();
                    this.speechSetupOpen = true;
                  })
                  .id('recordings.speech_setup.open')
                }.width('100%').alignItems(VerticalAlign.Center)
              } else Column() { this.transcriptionLine() }.width('100%').accessibilityGroup(true)
                .accessibilityText(tr('meeting_transcription_label')+' · '+(this.hubUnavailable() ? tr('meeting_hub_unavailable') : this.sourceName(false)))
                .id('recordings.transcription')
          }.width('100%').alignItems(HorizontalAlign.Start).borderRadius(Tokens.radiusPanel).backgroundColor(Colors.surface)
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:Tokens.radiusPanel})
            .shadow(PhoneStyle.cardElevation(this.environment.dark))
        }.margin({top:35})
        ListItem() {
          Text(this.modePrivacy(this.pickedHub())).id('recordings.privacy').width('100%')
            .fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(String(this.recordingMetric(15.7,22.5))+'vp').fontColor(Colors.secondary).padding({left:20,right:20,top:7,bottom:7})
        }
        ForEach(this.otherActiveRecordings(), (activeItem: ActiveHubRecording) => {
          ListItem() {
            Row({ space: 10 }) {
              NeedsYouPulseDot({ dotSize: 8, tint: Colors.danger, surface: Colors.surface, bordered: false })
              Column({ space: 2 }) {
                Text(tr('supervision_meeting_now_on').replace('{device}', tr(recordingDeviceLabelKey(activeItem.device))))
                  .fontSize(Tokens.typeSize('bodyUi', this.listCompact()))
                  .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontWeight(600).fontColor(Colors.ink).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
                Text([activeItem.name || tr('knowledge_kind_meetings'), formatElapsedRecordingClock(activeItem.startedAtMs, this.recordingClockNow)].filter((s: string) => !!s).join(' · '))
                  .fontSize(Tokens.typeSize('caption', this.listCompact()))
                  .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontFeature(Tokens.tabularNumerals)
                  .fontColor(Colors.secondary).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              if (this.activeRecordings.isStopping(activeItem.id)) {
                Text(tr('supervision_meeting_stopping'))
                  .fontSize(Tokens.typeSize('caption', this.listCompact()))
                  .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .id('recordings.active.stopping.' + activeItem.id)
              } else {
                Button(tr('supervision_meeting_stop'), { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.controlCompact })
                  .padding({ left: 12, right: 12 })
                  .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
                  .fontSize(Tokens.typeSize('buttonSecondary', this.listCompact()))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .fontColor(Colors.danger)
                  .backgroundColor(Colors.dangerWash)
                  .onClick(() => {
                    Haptics.attention();
                    this.confirmStopActiveRecording(activeItem);
                  })
                  .id('recordings.active.stop.' + activeItem.id)
              }
            }
            .width('100%')
            .padding(14)
            .borderRadius(PhoneStyle.cardRadius)
            .backgroundColor(Colors.surface)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
            .shadow(PhoneStyle.cardElevation(this.environment.dark))
            .id('recordings.active.' + activeItem.id)
          }.margin({ top: 10 })
        }, (activeItem: ActiveHubRecording) => activeItem.id + ':' + activeItem.name + ':' + (this.activeRecordings.isStopping(activeItem.id) ? '1' : '0'))
        if (isMeetingsJoinSupported(this.model.features) && this.meetingsBooking.isAvailable(this.model)) ListItem() {
          MeetingsBookingSection({
            model: this.model,
            bookingsModel: this.meetingsBooking,
            compact: this.listCompact()
          })
        }.margin({ top: 18 })
        if (this.visibleLocal().length) ListItem() { PhoneSectionTitle({text:tr('phone_record_local'),trailing:String(this.visibleLocal().length)}) }.margin({top:18})
        ForEach(this.visibleLocal(), (entry:KnowledgeRecordingEntry) => {
          ListItem() {
            Row({space:10}) {
              SymbolGlyph($r('sys.symbol.mic')).fontSize('19vp').fontColor([Colors.danger])
              Column({space:3}) {
                Text(entry.title || this.localDate(entry.startedAt))
                  .fontSize(Tokens.typeSize('bodyUi', this.listCompact())).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontWeight(FontWeight.Medium).fontColor(Colors.ink).maxLines(2)
                Text(this.clock(entry.duration) + ' · ' + this.localDate(entry.startedAt))
                  .fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
            }.width('100%').padding(14).borderRadius(PhoneStyle.cardRadius).backgroundColor(Colors.surface)
              .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:PhoneStyle.cardRadius})
              .shadow(PhoneStyle.cardElevation(this.environment.dark))
              .onClick(() => { Haptics.tap(); this.openRecording(entry.id); }).id('recordings.local.' + entry.id)
          }.margin({top:10})
        }, (entry:KnowledgeRecordingEntry) => entry.id + ':' + entry.title + ':' + String(entry.duration) + ':' + entry.uploadState + ':' + entry.transcriptionState)
        if (this.demoRecordingEntries().length > 0) ListItem() {
          PhoneSectionTitle({ text: tr('knowledge_kind_recordings'), trailing: String(this.demoRecordingEntries().length) })
        }.margin({ top: 18 })
        ForEach(this.demoRecordingEntries(), (entry: ResourceRow) => {
          ListItem() { this.libraryRow(entry, true) }.margin({ top: 10 })
        }, (entry: ResourceRow) => entry.key())
        if (!this.workspace.query.trim()) ListItem() {
          Row({space:12}) {
            PhoneOutlineIcon({name:'books',iconScale:this.recordingMetric(1,1.33),color:Colors.link})
            Text(tr('phone_all_meetings')).fontSize(Tokens.typeSize('cardTitle', this.listCompact())).minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle')).fontColor(Colors.ink).layoutWeight(1)
            SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
          }.width('100%').padding({left:20,right:20,top:6,bottom:6}).constraintSize({minHeight:this.recordingMetric(52.3,59.3)}).backgroundColor(Colors.surface).borderRadius(Tokens.radiusPanel)
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:Tokens.radiusPanel})
            .shadow(PhoneStyle.cardElevation(this.environment.dark))
            .onClick(() => { Haptics.tap(); this.onAllMeetings(); }).id('recordings.all')
        }.margin({top:18})
      }.cachedCount(5).width('100%').height('100%').contentStartOffset(35).id('recordings.list')
      }.layoutWeight(1).width('100%').onRefreshing(() => {
        this.refreshing = true;
        this.workspace.refresh().finally(() => { this.refreshing = false; });
      })
      if (this.model.isRecordingModuleAllowed() || this.recording.canStop()) {
        Row() {
          Button({type:ButtonType.Capsule}) {
            Row({space:8}) {
              if (this.recording.captureState === 'recording') {
                NeedsYouPulseDot({ dotSize: 8, tint: Colors.onAction, surface: Colors.danger, bordered: false })
              }
              SymbolGlyph($r('sys.symbol.waveform_circle')).fontSize(Tokens.cappedFontVp('cardTitle', nativeEnvironment.fontScale, this.listCompact())).fontWeight(600).fontColor([Colors.onAction])
              Text(tr(this.recording.captureState === 'recording' ? 'knowledge_recording_active' : this.meetingKind==='meeting' ? 'phone_meeting_start' : 'phone_start_note'))
                .fontSize(Tokens.typeSize('cardTitle', this.listCompact())).minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .minFontSize(10.2).maxFontSize(Tokens.typeSize('cardTitle', this.listCompact())).fontWeight(600)
                .fontColor(Colors.onAction).textAlign(TextAlign.Center).maxLines(1).flexShrink(1).id('recordings.capture.label')
            }.width('100%').justifyContent(FlexAlign.Center)
          }.width('100%').constraintSize({minHeight:meetingCaptureHeight(nativeEnvironment.fontScale, this.recordingPageHeight)})
            .padding({left:14,right:14,top:6,bottom:6}).backgroundColor(this.recording.canStop() ? Colors.danger : Colors.action)
            .borderWidth(Colors.systemControls && !this.recording.canStop() ? 0.67 : 0).borderColor(Colors.prominentRim)
            .shadow(PhoneStyle.cardElevation(this.environment.dark))
            .enabled(!this.model.demo && (this.recording.canStart() || this.recording.canStop()))
            .onTouch((event: TouchEvent) => { if (event.type === TouchType.Down && !this.model.demo && (this.recording.canStart() || this.recording.canStop())) Haptics.tap(); })
            .onClick(() => {
              if (this.recording.canStop()) this.openRecording().catch(() => undefined);
              else this.requestRecordingStart();
            }).id('recordings.capture')
        }.width('100%').padding({top:4,bottom:4}).id('knowledge.recording.open')
      } else {
        Text(tr('xiaoyi_recording_module_off'))
          .fontSize(Tokens.typeSize('secondary', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .width('100%')
          .padding({left:16,right:16,top:12,bottom:12})
          .backgroundColor(Colors.surface)
          .borderRadius(Tokens.radiusCard)
          .id('recordings.module.off')
      }
    }.width('100%').height('100%').padding({left:this.knowledgeSidePadding(),right:this.knowledgeSidePadding(),top:4,bottom:14}).backgroundColor(Colors.grouped).id('recordings.home')
      .onAreaChange((_: Area, next: Area) => {
        const height = Number(next.height); if (height !== this.recordingPageHeight) this.recordingPageHeight = height;
        const width = Number(next.width); if (Number.isFinite(width) && width > 0 && Math.abs(width - this.rootWidth) > 0.5) this.rootWidth = width;
      })
      .bindSheet($$this.recordingOpen,this.recordingSheet(),{title:{title:tr('knowledge_recording_open')},height:SheetSize.LARGE,showClose:true,
        onDisappear:() => { this.recording.stopForBackground().catch(() => undefined); }})
      Column().width(0).height(0).bindSheet($$this.speechSetupOpen, this.speechSetupSheetBuilder(), {
        height: SheetSize.LARGE,
        showClose: false,
        backgroundColor: Colors.sheetBackground,
        onDisappear: () => { this.speechSetupOpen = false; }
      })
  }
  @Builder speechSetupSheetBuilder() {
    if (this.meetingSpeech.setupOffer) {
      SpeechSetupSheet({
        offer: this.meetingSpeech.setupOffer,
        onSubmit: async (key: string): Promise<void> => {
          await this.meetingSpeech.setupMeetings(key);
          this.resetMeetingMode();
        },
        onDone: () => {
          this.speechSetupOpen = false;
        },
        onClose: () => {
          this.speechSetupOpen = false;
        }
      })
    }
  }
  @Builder listContent() {
    if (this.initialKind === 'recordings' && !this.localMeetings) this.recordingHome()
    else this.rootList()
  }

  private openSafeLink(url: string): void { if (/^https?:\/\//i.test(url.trim())) this.onLink(url.trim()); }

  private askPersona(): void {
    this.workspace.askPersona().then((row: ResourceRow | undefined) => { if (row) this.onChat(row); }).catch(() => undefined);
  }

  @Builder trashSheetBuilder() {
    KBTrashSheet({
      workspace: this.workspace,
      onRestored: () => { void this.workspace.refresh(); },
      onClose: () => { this.trashSheetOpen = false; }
    })
  }

  private confirmDeleteProject(): void {
    if (!this.workspace.canDeleteProject()) return;
    const title = this.workspace.selected.title || this.workspace.selected.id;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.workspace.selected.key();
    this.getUIContext().showAlertDialog({
      title: tr('kb_project_delete'),
      message: tr('kb_project_delete_confirm') + '\n' + title,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: {
        value: tr('delete'),
        action: () => {
          if (!this.model.owns(generation, scope) || this.workspace.selected.key() !== target) return;
          void this.runDeleteProject();
        }
      }
    });
  }

  private async runDeleteProject(): Promise<void> {
    const trashed = await this.workspace.deleteProject();
    if (!trashed) {
      if (this.workspace.error) toastCenter.error(trError(this.workspace.error));
      return;
    }
    Haptics.success();
    const id = trashed.id;
    toastCenter.success(tr('kb_project_deleted_toast').replace('{name}', trashed.name || trashed.slug), tr('undo'), () => {
      void this.workspace.restoreTrashedProject(id);
    });
  }

  private confirmDeleteRecording(): void {
    if (!this.workspace.canDeleteRecording()) return;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.workspace.selected.key();
    this.getUIContext().showAlertDialog({ title: tr('knowledge_forget_recording'), message: tr('knowledge_forget_recording_note'),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('delete'), action: () => {
        if (!this.model.owns(generation, scope) || this.workspace.selected.key() !== target) return;
        this.workspace.deleteRecording().catch(() => undefined);
      } } });
  }

  private confirmDispatch(): void {
    const machine = this.workspace.machineForDirectory(this.workspace.targetMachines);
    if (!machine || !this.workspace.agentDraft.trim() || !this.workspace.agentLauncher.trim()) return;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.workspace.selected.key();
    this.getUIContext().showAlertDialog({ title: tr('knowledge_start_agent'), message: machine.title + ' · ' + this.workspace.directoryTargets[this.workspace.selectedDirectory]?.path,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('knowledge_start_agent'), action: () => {
        if (!this.model.owns(generation, scope) || this.workspace.selected.key() !== target) return;
        this.workspace.dispatchAgent(machine, this.workspace.agentDraft, this.workspace.agentLauncher)
          .then((row: ResourceRow | undefined) => { if (row) this.onChat(row); }).catch(() => undefined);
      } } });
  }

  private toggleAction(id: string): void {
    this.selectedActions = this.selectedActions.includes(id) ? this.selectedActions.filter((value: string) => value !== id) : this.selectedActions.concat([id]);
  }

  private confirmAddTodos(): void {
    if (!this.selectedActions.length) return;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.workspace.selected.key();
    this.getUIContext().showAlertDialog({ title: tr('knowledge_minutes_add_todos'), message: String(this.selectedActions.length),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('knowledge_minutes_add_todos'), action: () => {
        if (!this.model.owns(generation, scope) || this.workspace.selected.key() !== target) return;
        this.workspace.addMinutesTodos(this.selectedActions.slice()).then((saved: boolean) => { if (saved) this.selectedActions = []; }).catch(() => undefined);
      } } });
  }

  private editSaveKey(): string {
    if (this.workspace.writeState === 'unknown') return 'result_unknown';
    return ['sending', 'pending'].includes(this.workspace.writeState) ? this.workspace.writeState : 'save';
  }

  @Builder metadataForm() {
    Scroll() {
      Column({space:Tokens.gap}) {
        if (this.phoneRecordingDetail && this.recordingTools) {
          Button(tr('back'),{buttonStyle:ButtonStyleMode.TEXTUAL})
            .fontSize(Tokens.typeSize('buttonSecondary', this.listCompact())).minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.navigationTextMaxScale)
            .constraintSize({minHeight:Tokens.controlBar}).fontColor(Colors.link)
            .onClick(() => this.recordingTools=false).id('knowledge.recording.tools.back')
          this.recordingToolContents()
        } else {
          this.editForm()
          if (this.phoneRecordingDetail) this.recordingToolsButton()
        }
      }.width('100%').alignItems(HorizontalAlign.Start).padding(16)
    }
      .width('100%').height('100%').align(Alignment.TopStart).backgroundColor(Colors.grouped)
      .id(this.phoneRecordingDetail && this.recordingTools ? 'knowledge.recording.tools.sheet' : 'knowledge.recording.metadata.sheet')
  }

  @Builder editForm() {
    Column({ space: Tokens.gap }) {
      PersonaSectionLabel({ text: tr('knowledge_edit_metadata') })
      Select(['P0', 'P1', 'P2', 'P3'].map((value: string): SelectOption => ({ value: value }))).attributeModifier(SelectStyles.inline).value(this.workspace.editImportance)
        .onSelect((index: number) => this.workspace.setEditImportance(['P0', 'P1', 'P2', 'P3'][index] || 'P2')).id('knowledge.edit.importance')
      TextInput({ text: this.workspace.editRelevance, placeholder: tr('knowledge_relevance') }).type(InputType.Number)
        .fontSize(Tokens.typeSize('bodyUi', this.listCompact())).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontFeature(Tokens.tabularNumerals)
        .onChange((value: string) => this.workspace.setEditRelevance(value)).id('knowledge.edit.relevance')
      TextInput({ text: this.workspace.editTags, placeholder: tr('knowledge_tags') })
        .fontSize(Tokens.typeSize('bodyUi', this.listCompact())).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .onChange((value: string) => this.workspace.setEditTags(value)).id('knowledge.edit.tags')
      if (this.workspace.selected.path === 'projects') {
        Select([{ value: tr('knowledge_project_short') }, { value: tr('knowledge_project_long') }]).attributeModifier(SelectStyles.inline)
          .value(this.workspace.editProjectKind === 'long' ? tr('knowledge_project_long') : tr('knowledge_project_short') )
          .onSelect((index: number) => this.workspace.setEditProjectKind(index === 1 ? 'long' : 'short')).id('knowledge.edit.project_kind')
        Select([{ value: tr('knowledge_status_active') }, { value: tr('knowledge_status_paused') },
          { value: tr('knowledge_status_done') }, { value: tr('knowledge_status_ignored') }]).attributeModifier(SelectStyles.inline)
          .value(tr('knowledge_status_' + this.workspace.editStatus))
          .onSelect((index: number) => this.workspace.setEditStatus(['active', 'paused', 'done', 'ignored'][index] || 'active')).id('knowledge.edit.status')
      }
      Row({ space: Tokens.gap }) {
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('cancel')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('cancel', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('cancel')).bindTips(tr('cancel')).onClick(() => this.workspace.editOpen = false)
        Button({ type: ButtonType.Circle }) { if (IconActions.busy(this.editSaveKey())) LoadingProgress().width(Tokens.symbol).height(Tokens.symbol).color(Colors.onAction); else SymbolGlyph(IconActions.symbol(this.editSaveKey())).fontSize(Tokens.symbolFont).fontColor([IconActions.color(this.editSaveKey(), true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr(this.editSaveKey())).bindTips(tr(this.editSaveKey())).enabled(this.workspace.canSaveEdit())
          .onClick(() => this.workspace.saveEdit()).id('knowledge.edit.save')
      }.width('100%').justifyContent(FlexAlign.End)
    }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.inset)
  }

  private openFacts():void { this.facts.begin(Wire.text(Wire.object(this.workspace.detail,'meta'),'pinned')); }

  @Builder entryEvidence() {
    if (this.visible && this.row?.path === 'projects' && this.workspace.selected.id === this.row.id && !this.model.demo) {
      ProjectMemoryCard({ model: this.model, project: this.row })
    }
    if (this.workspace.agents.length) {
      Column({ space: Tokens.gap }) {
        PersonaSectionLabel({ text: tr('knowledge_project_agents') })
        ForEach(this.agentRowBindings, (binding: BoundRow<ResourceRow>) => Button({ type: ButtonType.Normal }) { this.navigationLabel(binding.value.title || binding.value.id) }.buttonStyle(ButtonStyleMode.TEXTUAL).backgroundColor(Color.Transparent).padding(0).width('100%')
          .onClick(() => this.onChat(binding.value)).id('knowledge.agent.' + binding.value.id), (binding: BoundRow<ResourceRow>) => binding.key)
      }.width('100%').alignItems(HorizontalAlign.Start)
    }
    if (this.workspace.matches.length) {
      Column({ space: Tokens.gap }) {
        PersonaSectionLabel({ text: tr('knowledge_search_matches') })
        ForEach(this.workspace.matches, (match: Record<string, Object>, index: number) => Text(Wire.text(match, 'line'))
          .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .width('100%').id('knowledge.match.' + String(index)),
          (match: Record<string, Object>, index: number) => String(index) + ':' + Wire.text(match, 'id') + ':' + Wire.text(match, 'line'))
      }.width('100%').alignItems(HorizontalAlign.Start)
    }
    if (Wire.strings(this.workspace.detail, 'log').length) {
      Column({ space: Tokens.gap }) {
        PersonaSectionLabel({ text: tr('knowledge_timeline') })
        ForEach(Wire.strings(this.workspace.detail, 'log').slice().reverse(), (line: string, index: number) => Text(line)
          .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontFeature(Tokens.tabularNumerals).width('100%')
          .id('knowledge.timeline.' + String(index)), (line: string, index: number) => String(index) + ':' + line)
      }.width('100%').alignItems(HorizontalAlign.Start)
    }
  }

  private factsChanged():boolean { return this.facts.text.trim()!==this.facts.baseline.trim(); }
  private factsOwner():string { return JSON.stringify([this.model.scope(),this.model.connectionGeneration(),this.workspace.selected.key()]); }
  private focusEmptyFacts():void {
    if (this.facts.baseline || !this.facts.open) return;
    const owner=this.factsOwner();
    setTimeout(() => {
      if (this.facts.open && !this.facts.baseline && this.factsOwner()===owner) {
        try { this.getUIContext().getFocusController().requestFocus('knowledge.facts.text'); } catch (_) { }
      }
    },150);
  }
  private async deleteFacts():Promise<void> {
    const owner=this.factsOwner(), previous=this.facts.baseline;
    if (!previous || this.workspace.busy) return;
    this.facts.close();
    if (await this.workspace.saveFacts('',previous) && owner===this.factsOwner()) {
      this.removedFactsOwner=owner; this.removedFacts=previous;
      const notice=++this.removedFactsNotice;
      setTimeout(() => {
        if (this.removedFactsNotice===notice && this.removedFactsOwner===owner) {
          this.removedFacts=''; this.removedFactsOwner='';
        }
      },5000);
    }
  }
  private async undoFacts():Promise<void> {
    const value=this.removedFacts,owner=this.factsOwner();
    if (!value || this.removedFactsOwner!==owner || this.workspace.busy) return;
    this.removedFacts=''; this.removedFactsOwner='';
    await this.workspace.saveFacts(value,'');
  }
  private async submitFacts():Promise<void> {
    if (this.facts.baseline && !this.facts.text.trim()) await this.deleteFacts();
    else await this.facts.save(this.workspace);
  }

  @Builder recordingUndoNotice() {
    if (this.removedFacts && this.removedFactsOwner===this.factsOwner() && !Wire.text(Wire.object(this.workspace.detail,'meta'),'pinned')) {
      Row({space:12}) {
        Stack() { SymbolGlyph(Symbols.check).fontSize('11vp').fontColor([Color.White]) }
          .width(20).height(20).borderRadius(Tokens.radiusCapsule).backgroundColor(Colors.positive)
        Text(tr('recording_facts_deleted')).fontSize(Tokens.typeSecondary).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSecondary)).fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink).maxLines(3).flexShrink(1)
        Button({type:ButtonType.Normal}) {
          Text(tr('ks_undo')).fontSize(Tokens.typeSize('buttonSecondary', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .fontWeight(FontWeight.Medium).fontColor(Colors.link)
        }.constraintSize({minHeight:32}).padding(0).backgroundColor(Color.Transparent).enabled(!this.workspace.busy)
          .responseRegion({ x: 0, y: -6, width: '100%', height: Tokens.controlBar })
          .accessibilityText(tr('ks_undo')).onClick(() => { this.undoFacts().catch(() => {}); }).id('knowledge.facts.undo')
      }.constraintSize({maxWidth:'94%',minHeight:44}).margin({top:8}).padding({left:16,right:16,top:4,bottom:4})
        .backgroundColor(Colors.surface).borderRadius(Tokens.radiusCapsule)
        .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.floatingBorder(this.environment.dark),radius:Tokens.radiusCapsule})
        .shadow(PhoneStyle.floatingElevation(this.environment.dark)).hitTestBehavior(HitTestMode.Transparent).id('knowledge.facts.undo_notice')
    }
  }

  @Builder recordingFactsEditor() {
    Column() {
      Row({space:8}) {
        Button({type:ButtonType.Circle}) { SymbolGlyph($r('sys.symbol.xmark')).fontSize('16vp').fontColor([Colors.ink]) }
          .height(44).width(44).padding(0).backgroundColor(Colors.control)
          .accessibilityText(tr('close')).enabled(!this.workspace.busy).onClick(() => this.facts.close()).id('knowledge.facts.cancel')
        Text(tr('phone_kb_confirmed')).fontSize(Tokens.typeHeading).minFontScale(Tokens.typeMinScale('navTitle')).maxFontScale(Tokens.interfaceFontMaxScale).fontWeight(600)
          .fontColor(Colors.ink).textAlign(TextAlign.Center).layoutWeight(1).maxLines(2)
        Button({type:ButtonType.Capsule}) {
          if (this.workspace.busy) LoadingProgress().width(19).height(19).color(Colors.link)
          else Text(tr('save')).fontSize(Tokens.typeHeading).minFontScale(Tokens.typeMinScale('buttonPrimary')).maxFontScale(Tokens.interfaceFontMaxScale).fontWeight(600).fontColor(this.factsChanged() ? Colors.link : Colors.secondary)
        }.constraintSize({minWidth:50,minHeight:44}).padding({left:9,right:9}).backgroundColor(Colors.control)
          .enabled(this.workspace.supportsExpectedPinned && !this.workspace.busy && !['pending','unknown'].includes(this.workspace.writeState) && this.factsChanged())
          .onClick(() => this.submitFacts()).id('knowledge.facts.save')
      }.width('100%').constraintSize({minHeight:74}).padding({left:16,right:16,top:4,bottom:4})
      Scroll() {
        Column({space:8}) {
          TextArea({text:this.facts.text}).accessibilityText(tr('phone_kb_confirmed'))
            .width('100%').constraintSize({minHeight:this.recordingMetric(170,214)}).padding({left:20,right:20,top:15,bottom:15})
            .fontSize(Tokens.typeSize('bodyReading', this.listCompact())).minFontScale(Tokens.typeMinScale('bodyReading')).maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .fontColor(Colors.ink).backgroundColor(Colors.surface).borderRadius(Tokens.radiusPanel)
            .enabled(!this.workspace.busy).onChange((v:string) => this.facts.edit(v)).id('knowledge.facts.text').onAppear(() => this.focusEmptyFacts())
          Text(tr('recording_facts_instruction').replace('{name}',this.workspace.selected.title || this.workspace.selected.id))
            .fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption)).fontColor(Colors.secondary).width('100%')
            .padding({left:20,right:20,bottom:9}).id('knowledge.facts.instruction')
          if (this.facts.conflict) {
            Text(tr('phone_facts_changed')).fontSize(Tokens.typeSecondary).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSecondary)).fontColor(Colors.needs).width('100%')
            Text(this.facts.baseline || tr('empty')).fontSize(Tokens.typeSecondary).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSecondary)).fontColor(Colors.ink)
              .width('100%').padding(16).backgroundColor(Colors.surface).borderRadius(Tokens.radiusCard).copyOption(CopyOptions.LocalDevice).id('knowledge.facts.latest')
          } else if (this.workspace.error) Text(tr(this.workspace.error)).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor(Colors.danger).width('100%')
          if (this.facts.baseline) Button(tr('recording_facts_delete'),{type:ButtonType.Capsule})
            .fontSize(Tokens.typeSize('buttonPrimary', this.listCompact())).minFontScale(Tokens.typeMinScale('buttonPrimary')).maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .width('100%').constraintSize({minHeight:52}).fontColor(Colors.danger).backgroundColor(Colors.surface)
            .enabled(!this.workspace.busy).onClick(() => { this.deleteFacts().catch(() => {}); }).id('knowledge.facts.delete')
        }.width('100%').alignItems(HorizontalAlign.Start).padding({left:16,right:16,top:30,bottom:32})
      }.layoutWeight(1).width('100%').align(Alignment.TopStart)
    }.width('100%').height('100%').backgroundColor(Colors.grouped).id('knowledge.facts.sheet')
  }

  private recordingMetric(regular:number,largest:number):number {
    return PhoneStyle.formSize(regular,largest,nativeEnvironment.fontScale);
  }
  private demoRecordingEntries(): ResourceRow[] {
    if (!this.model.canPreviewDemoRecordings()) return [];
    const q = this.workspace.query.trim().toLowerCase();
    return this.workspace.entries.filter((row: ResourceRow) =>
      row.path === 'recordings' && (!q || [row.title, row.detail].join(' ').toLowerCase().includes(q))
    );
  }

  private transcriptView(detail: Record<string, Object>): TranscriptViewData {
    return buildTranscriptView(detail);
  }

  private transcriptRowsShown(view: TranscriptViewData): TranscriptRow[] {
    if (this.transcriptReviewOpen && this.transcriptBookmarksOnly) {
      return filterTranscriptBookmarks(view.rows);
    }
    return view.rows;
  }

  private transcriptMatches(detail: Record<string, Object>): TranscriptRow[] {
    if (!this.transcriptReviewOpen) return [];
    const view = this.transcriptView(detail);
    return findTranscriptMatches(
      view.rows,
      this.transcriptSearchQuery,
      tr('recording_bookmark'),
      this.transcriptBookmarksOnly
    );
  }

  private jumpTranscriptMatch(matches: readonly TranscriptRow[], direction: 1 | -1): void {
    const nextId = stepTranscriptMatch(matches, this.transcriptSelectedId || null, direction);
    if (!nextId) return;
    Haptics.tap();
    this.transcriptSelectedId = nextId;
  }

  private copyRetainedTranscript(rows: readonly TranscriptRow[]): void {
    const text = exportTranscriptText(rows, tr('recording_bookmark'));
    if (!text) return;
    Haptics.success();
    const board = pasteboard.getSystemPasteboard();
    board.setData(pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, text)).then(() => {
      toastCenter.success(tr('recording_transcript_copied'));
    }).catch(() => {
      toastCenter.error(tr('failed'));
    });
  }

  @Builder recordingHeading(key:string) {
    Column() {
      PersonaSectionLabel({ text: tr(key) })
    }.width('100%').padding({ left: Tokens.spaceL, right: Tokens.spaceL })
  }
  @Builder recordingFootnote(key:string) {
    Text(tr(key)).fontSize(Tokens.typeSize('caption', this.listCompact()))
      .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.secondary)
      .lineHeight(String(this.recordingMetric(15.7,22.5))+'vp').width('100%').padding({left:20,right:20,top:7,bottom:7})
  }

  @Computed get importedRecordingNotes():Record<string,Object>|undefined {
    const id=Wire.text(Wire.object(Wire.object(this.workspace.detail,'meta'),'imported_meeting'),'id');
    if (!id) return undefined;
    const linked=Wire.rows(this.workspace.detail,'links').find((item:Record<string,Object>) => Wire.text(item,'kind')==='meetings' && Wire.text(item,'id')===id);
    return linked && /^https?:\/\//i.test(Wire.text(linked,'extra').trim()) ? linked : undefined;
  }
  private recordingToolsTitle():string { return tr('knowledge_minutes')+' · '+tr('knowledge_transcript'); }
  @Builder recordingToolsButton() {
    Button({type:ButtonType.Normal}) {
      Row() {
        Text(this.recordingToolsTitle()).fontSize(Tokens.typeSize('bodyUi', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).layoutWeight(1)
        SymbolGlyph(this.recordingTools ? Symbols.down : Symbols.expand).fontSize('14vp').fontColor([Colors.secondary])
      }.width('100%')
    }.width('100%').constraintSize({minHeight:44}).margin({top:16}).padding(12).backgroundColor(Colors.surface).borderRadius(Tokens.radiusCard)
      .accessibilityDescription(tr(this.recordingTools ? 'control_expanded' : 'control_collapsed')).onClick(() => this.recordingTools=!this.recordingTools).id('knowledge.recording.tools')
  }
  @Builder recordingToolContents() {
    if (!this.phoneRecordingDetail) this.recordingSection(UIUtils.makeBinding(():Record<string,Object> => this.workspace.detail))
    this.relatedEntries(UIUtils.makeBinding(():Record<string,Object> => this.workspace.detail))
    if (this.importedMeeting()) Button(this.importedMeeting()!.title,{buttonStyle:ButtonStyleMode.TEXTUAL})
      .fontSize(Tokens.typeSize('buttonSecondary', this.listCompact())).minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
      .constraintSize({minHeight:Tokens.controlBar}).onClick(() => {
      const item=this.importedMeeting(); if (item) this.onOpenResource(item);
    }).id('knowledge.recording.imported')
    if (!this.phoneRecordingDetail) Button(tr('knowledge_edit_metadata'),{buttonStyle:ButtonStyleMode.TEXTUAL})
      .fontSize(Tokens.typeSize('buttonSecondary', this.listCompact())).minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
      .constraintSize({minHeight:Tokens.controlBar}).onClick(() => this.workspace.beginEdit()).id('knowledge.edit.open')
    if (!this.phoneRecordingDetail && this.workspace.editOpen && !this.metadataSheet) this.editForm()
    Button(tr('knowledge_forget_recording'),{buttonStyle:ButtonStyleMode.TEXTUAL})
      .fontSize(Tokens.typeSize('buttonSecondary', this.listCompact())).minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
      .constraintSize({minHeight:Tokens.controlBar}).fontColor(Colors.danger)
      .enabled(this.workspace.canDeleteRecording()).onClick(() => this.confirmDeleteRecording()).id('knowledge.recording.delete')
  }

  @Builder recordingDetail() {
    Stack({alignContent:Alignment.Top}) {
      this.recordingDetailScroll()
      this.recordingUndoNotice()
      Column().width(0).height(0).bindContentCover($$this.artifactPreviewOpen, this.artifactImagePreviewCover(), {
        onDisappear: () => {
          if (!this.artifactPreviewOpen) {
            this.closeArtifactImagePreview();
          }
        }
      })
    }.width('100%').height('100%')
  }

  @Builder recordingDetailScroll() {
    Scroll(this.recordingScroller) {
      Column() {
        Column() {
          Row({space:12}) {
            Stack() { SymbolGlyph($r('sys.symbol.waveform_circle')).fontSize('22vp').fontColor([Colors.secondary]) }
              .width(48).height(48).backgroundColor(Colors.control).borderRadius(Tokens.radiusCard).id('knowledge.recording.avatar')
            Text(this.workspace.selected.title || this.workspace.selected.id).fontSize(Tokens.typeTitle).minFontScale(Tokens.typeMinScale('pageTitle')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeTitle)).fontWeight(600).fontColor(Colors.ink).layoutWeight(1).maxLines(3)
          }.width('100%')
          if (this.workspace.selected.detail) Text(this.workspace.selected.detail).fontSize(Tokens.body)
            .maxFontScale(Tokens.interfaceScaleFor(Tokens.body)).minFontScale(Tokens.typeMinScale('bodyUi')).fontColor(Colors.ink).opacity(0.85).lineHeight(String(this.recordingMetric(20.3,28.35))+'vp').width('100%').margin({top:12}).id('knowledge.recording.intro')
          Button({type:ButtonType.Capsule}) {
            Row({space:12}) {
              PhoneOutlineIcon({name:'sparkles',iconScale:this.recordingMetric(1,1.33),color:Colors.onAction})
              Text(tr('recording_detail_ask'))
                .fontSize(Tokens.typeSize('buttonPrimary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('buttonPrimary'))
                .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
                .fontColor(Colors.onAction).textAlign(TextAlign.Center)
                .flexShrink(1).id('knowledge.ask.label')
            }.width('100%').justifyContent(FlexAlign.Center)
          }.width('100%').constraintSize({minHeight:PhoneStyle.formSize(50.3,57.7,nativeEnvironment.fontScale)}).margin({top:14})
            .padding({left:14,right:14}).backgroundColor(Colors.action).borderWidth(Colors.systemControls ? 0.67 : 0)
            .borderColor(Colors.prominentRim).accessibilityText(tr('recording_detail_ask'))
            .onClick(() => this.askPersona()).id('knowledge.ask')
        }.width('100%').alignItems(HorizontalAlign.Start).padding({left:4,right:4,bottom:25.7})
        this.entryEvidence()
        this.recordingMetaSection()
        if (this.phoneRecordingDetail && this.importedRecordingNotes) {
          Button({type:ButtonType.Normal}) {
            Row({space:12}) {
              SymbolGlyph(Symbols.document).fontSize('17vp').fontColor([Colors.link])
              Text(tr(['lark','larkcli'].includes(Wire.text(this.importedRecordingNotes,'source')) ? 'phone_lark_meeting_notes' : 'phone_original_meeting_notes'))
                .fontSize(Tokens.typeSize('cardTitle', this.listCompact())).minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontColor(Colors.link).layoutWeight(1).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
            }.width('100%')
          }.width('100%').constraintSize({minHeight:44}).padding({left:20,right:20}).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:PhoneStyle.cardRadius})
            .shadow(PhoneStyle.cardElevation(this.environment.dark))
            .onClick(() => {
              Haptics.tap();
              const notes=this.importedRecordingNotes;
              if (notes) this.openSafeLink(Wire.text(notes,'extra'));
            }).id('knowledge.recording.imported_notes')
        }
        if (this.workspace.supportsExpectedPinned || !!Wire.text(Wire.object(this.workspace.detail, 'meta'), 'pinned')) {
          this.recordingHeading('phone_kb_confirmed')
          Column({space:6}) {
            if (Wire.text(Wire.object(this.workspace.detail,'meta'),'pinned')) Text(Wire.text(Wire.object(this.workspace.detail,'meta'),'pinned'))
              .fontSize(Tokens.typeSize('bodyReading', this.listCompact())).minFontScale(Tokens.typeMinScale('bodyReading')).maxFontScale(Tokens.typeMaxScale('bodyReading'))
              .fontColor(Colors.ink).width('100%').padding({left:20,right:20,top:4,bottom:4}).copyOption(CopyOptions.LocalDevice).id('knowledge.facts.value')
            if (!this.workspace.loading && !this.workspace.error && Object.keys(this.workspace.detail).length>0 && !this.workspace.supportsExpectedPinned) Text(tr('phone_conditional_read_only'))
              .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary).width('100%').padding({left:20,right:20,top:8,bottom:8}).id('knowledge.facts.read_only')
            if (this.workspace.supportsExpectedPinned) Button({type:ButtonType.Normal}) {
              Row({space:12}) {
                SymbolGlyph(Wire.text(Wire.object(this.workspace.detail,'meta'),'pinned') ? Symbols.edit : Symbols.plus).fontSize('17vp').fontColor([Colors.link])
                Text(tr(Wire.text(Wire.object(this.workspace.detail,'meta'),'pinned') ? 'recording_facts_edit' : 'phone_kb_add_fact'))
                  .fontSize(Tokens.typeSize('cardTitle', this.listCompact())).minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).fontColor(Colors.link)
              }.width('100%').padding({top:16.15,bottom:16.15})
            }.width('100%').constraintSize({minHeight:this.recordingMetric(52.3,59.3)})
              .padding({left:20,right:20,top:0,bottom:0}).backgroundColor(Color.Transparent)
              .onClick(() => this.openFacts()).id('knowledge.facts.open')
          }.width('100%').alignItems(HorizontalAlign.Start).backgroundColor(Colors.surface).borderRadius(Tokens.radiusPanel)
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:Tokens.radiusPanel})
            .shadow(PhoneStyle.cardElevation(this.environment.dark))
            .bindSheet(this.facts.open,this.recordingFactsEditor(),{height:this.facts.baseline ? SheetSize.MEDIUM : SheetSize.LARGE,
              detents:this.facts.baseline ? [SheetSize.MEDIUM,SheetSize.LARGE] : [SheetSize.LARGE,SheetSize.MEDIUM],
              dragBar:true,showClose:false,backgroundColor:Colors.grouped,keyboardAvoidMode:SheetKeyboardAvoidMode.TRANSLATE_AND_RESIZE,
              onWillDismiss:(action:DismissSheetAction) => { if (!this.workspace.busy && !this.factsChanged()) { this.facts.close(); action.dismiss(); } }})
          this.recordingFootnote('phone_kb_fact_note')
        }
        if (Wire.text(this.workspace.detail,'summary').trim() && Wire.text(this.workspace.detail,'summary').trim() !== this.workspace.selected.detail.trim()) {
          this.recordingHeading('phone_kb_profile')
          RecordingProfileCard() {
            MarkdownText({text:Wire.text(this.workspace.detail,'summary'),recapReading:true,profileReading:true,
              agentFontScale:this.environment.fontScale,paragraphLineSpacingEm:0.45,chatReply:true,onLink:(url:string) => this.openSafeLink(url)})
          }
        }
        if (Wire.text(this.workspace.detail,'path')) {
          if (Wire.text(this.workspace.detail,'summary')) Blank().height(17.3)
          this.recordingHeading('directory')
          Text(Wire.text(this.workspace.detail,'path')).fontFamily('monospace')
            .fontSize(Tokens.typeSize('codeBlock', this.listCompact())).minFontScale(Tokens.typeMinScale('codeBlock')).maxFontScale(Tokens.typeMaxScale('codeBlock'))
            .fontColor(Colors.secondary).width('100%')
            .padding({left:20,right:20,top:15,bottom:15}).backgroundColor(Colors.surface).borderRadius(Tokens.radiusPanel)
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:Tokens.radiusPanel})
            .shadow(PhoneStyle.cardElevation(this.environment.dark)).copyOption(CopyOptions.LocalDevice).id('knowledge.recording.directory')
          this.recordingFootnote('recording_detail_folder_access')
        }
        if (this.workspace.error && !(this.facts.open && this.facts.conflict && this.workspace.error==='phone_facts_changed')) Text(tr(this.workspace.error))
          .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.danger).width('100%')
        if (this.phoneRecordingDetail) {
          Column() {
            this.recordingSection(UIUtils.makeBinding((): Record<string, Object> => this.workspace.detail))
          }.width('100%').margin({ top: 17.3 })
        }
        if (!this.phoneRecordingDetail) {
          Column() {
            this.recordingArtifactsSection()
          }.width('100%').margin({ bottom: 17.3 })
        }
        if (!this.phoneRecordingDetail) {
          this.recordingToolsButton()
          if (this.recordingTools) this.recordingToolContents()
        }
      }.width('100%').alignItems(HorizontalAlign.Start).padding({left:16,right:16,top:31,bottom:24})
    }.width('100%').height('100%').align(Alignment.TopStart).backgroundColor(Colors.grouped).id('knowledge.recording.detail')
      .bindSheet($$this.metadataSheet,this.metadataForm(),{title:{title:this.phoneRecordingDetail && this.recordingTools ? this.recordingToolsTitle() : tr('knowledge_edit_metadata')},height:SheetSize.LARGE,showClose:true,
        onWillDismiss:(dismiss:DismissSheetAction) => {
          if (this.phoneRecordingDetail && this.recordingTools && dismiss.reason===DismissReason.PRESS_BACK) this.recordingTools=false;
          else dismiss.dismiss();
        },
        onDisappear:() => { if (this.phoneRecordingDetail) this.recordingTools=false; this.workspace.editOpen=false; }})
  }

  private kbSourceItemId(): string {
    const filePath = Wire.text(this.workspace.detail, 'path').trim();
    if (filePath) return filePath;
    const kind = this.workspace.selected.path || '';
    const id = this.workspace.selected.id || '';
    return id ? kind + ':' + id : '';
  }

  private matchedKbReview(): ReviewSnapshotSummary | undefined {
    return matchReviewSnapshotForFile(this.reviewStore.reviews, this.kbSourceItemId());
  }

  private kbDetailShareMarkdown(): string {
    const path = this.workspace.selected.path;
    if (path === 'recordings') {
      const minutesMd = Wire.text(Wire.object(this.workspace.detail, 'minutes'), 'markdown').trim();
      if (minutesMd) return minutesMd;
      const summary = Wire.text(this.workspace.detail, 'summary').trim();
      if (summary) return summary;
      return (this.workspace.selected.detail || '').trim();
    }
    const md = Wire.text(this.workspace.detail, 'markdown').trim();
    if (md) return md;
    const summary = Wire.text(this.workspace.detail, 'summary').trim();
    if (summary) return summary;
    const detailText = (this.workspace.selected.detail || '').trim();
    if (detailText) return detailText;
    const points = Wire.rows(this.workspace.detail, 'points');
    if (points.length > 0) {
      return points.map((pt: Record<string, Object>) => '- ' + Wire.text(pt, 'text')).filter((s: string) => s.length > 2).join('\n');
    }
    return '';
  }

  private openKbShareSheet(): void {
    const md = this.kbDetailShareMarkdown().trim();
    if (!md) return;
    const metaName = Wire.text(Wire.object(this.workspace.detail, 'meta'), 'name').trim();
    const title = (this.workspace.selected.title || metaName || tr('knowledge_minutes')).trim();
    const matched = this.matchedKbReview();
    this.reviewDraft = {
      title,
      markdown: md,
      source_item_id: this.kbSourceItemId() || undefined,
      supersedes_snapshot_id: matched?.id || undefined
    };
    this.reviewShareOpen = true;
  }

  @Builder kbShareReviewSheetBuilder() {
    ReviewShareSheet({
      model: this.model,
      store: this.reviewStore,
      draft: this.reviewDraft,
      existingReviewId: this.matchedKbReview()?.id || '',
      onClose: () => {
        this.reviewShareOpen = false;
      },
      onOpenReviewCenter: (snapshotId: string) => {
        this.reviewTargetId = snapshotId;
        this.reviewCenterOpen = true;
      }
    })
  }

  @Builder kbReviewCenterSheetBuilder() {
    ReviewCenterPage({
      model: this.model,
      store: this.reviewStore,
      initialSnapshotId: this.reviewTargetId,
      onClose: () => {
        this.reviewCenterOpen = false;
      }
    })
  }

  @Builder detailContent() {
    Scroll(this.detailScroller) {
      Column({ space: Tokens.section }) {
        Column({ space: Tokens.gap }) {
          if (Wire.text(Wire.object(this.workspace.detail, 'meta'), 'importance')) Text(Wire.text(Wire.object(this.workspace.detail, 'meta'), 'importance') + ' · ' + tr('knowledge_relevance') + ' ' + String(Wire.number(Wire.object(this.workspace.detail, 'meta'), 'relevance')))
            .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontFeature(Tokens.tabularNumerals).fontColor($r('sys.color.font_secondary')).width('100%')
          if (this.workspace.selected.detail) Text(this.workspace.selected.detail)
            .fontSize(Tokens.typeSize('bodyReading', this.listCompact())).minFontScale(Tokens.typeMinScale('bodyReading')).maxFontScale(Tokens.typeMaxScale('bodyReading')).width('100%')
        if (Wire.text(this.workspace.detail, 'summary').trim() && Wire.text(this.workspace.detail, 'summary').trim() !== this.workspace.selected.detail.trim()) {
          Column({ space: Tokens.gap }) {
            PersonaSectionLabel({ text: tr(this.workspace.selected.path === 'recordings' ? 'knowledge_recording_summary' : 'knowledge_profile') })
            MarkdownText({ text: Wire.text(this.workspace.detail, 'summary'), chatReply: true, onLink: (url: string) => this.openSafeLink(url) })
          }.width('100%').alignItems(HorizontalAlign.Start).padding(16).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:PhoneStyle.cardRadius})
            .shadow(PhoneStyle.cardElevation(this.environment.dark)).id('knowledge.summary')
        }

          if (this.workspace.selected.path === 'topics' && Wire.rows(this.workspace.detail,'points').length) {
            ForEach(Wire.rows(this.workspace.detail,'points'), (point:Record<string,Object>) => {
              Column({space:5}) {
                if (Wire.strings(point,'path').length) Text(Wire.strings(point,'path').join(' › '))
                  .fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.link)
                Text(Wire.text(point,'text'))
                  .fontSize(Tokens.typeSize('bodyReading', this.listCompact())).minFontScale(Tokens.typeMinScale('bodyReading')).maxFontScale(Tokens.typeMaxScale('bodyReading'))
                  .fontColor(Colors.ink).copyOption(CopyOptions.LocalDevice)
                if (Wire.text(point,'why')) Text(Wire.text(point,'why'))
                  .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.secondary)
                if (Wire.text(point,'when')) Text(Wire.text(point,'when'))
                  .fontSize(Tokens.typeSize('label', this.listCompact())).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
                  .fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
                ForEach(Wire.rows(point,'sources'), (source:Record<string,Object>) => {
                  if (Wire.text(source,'id') && KB_KINDS.includes(Wire.text(source,'kind'))) {
                    Button(Wire.text(source,'name') || Wire.text(source,'id'),{buttonStyle:ButtonStyleMode.TEXTUAL})
                      .fontSize(Tokens.typeSize('buttonSecondary', this.listCompact())).minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                      .constraintSize({minHeight:Tokens.controlBar}).fontColor(Colors.link).onClick(() => this.openRelated(source))
                  }
                }, (source:Record<string,Object>) => Wire.text(source,'kind') + ':' + Wire.text(source,'id') + ':' + Wire.text(source,'name'))
              }.width('100%').alignItems(HorizontalAlign.Start).padding(14).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
                .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:PhoneStyle.cardRadius})
                .shadow(PhoneStyle.cardElevation(this.environment.dark))
                .id('knowledge.point.' + Wire.text(point,'id'))
            }, (point:Record<string,Object>, index: number) => String(index) + ':' + Wire.text(point,'id') + ':' + Wire.text(point,'text') + ':' + Wire.text(point,'when'))
          }
          if (this.workspace.selected.path === 'recordings' && this.importedMeeting()) {
            Button({type:ButtonType.Normal}) {
              Row({space:8}) {
                SymbolGlyph(Symbols.calendar).fontSize('17vp').fontColor([Colors.link])
                Text(this.importedMeeting()!.title).fontSize(Tokens.typeSize('bodyUi', this.listCompact()))
                  .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).layoutWeight(1)
                SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
              }.width('100%').padding(12)
            }.padding(0).width('100%').backgroundColor(Colors.surface).onClick(() => {
              const row = this.importedMeeting(); if (row) this.onOpenResource(row);
            }).id('knowledge.recording.imported')
          }
          Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
            Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('knowledge_ask_persona')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('knowledge_ask_persona', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('knowledge_ask_persona')).bindTips(tr('knowledge_ask_persona')).margin({ right: Tokens.gap, bottom: Tokens.spaceXs }).onClick(() => this.askPersona()).id('knowledge.ask')
            Button({ type: ButtonType.Circle }) { SymbolGlyph(Symbols.edit).fontSize(Tokens.symbolFont).fontColor([Colors.link]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('knowledge_edit_metadata'))
              .margin({ right: Tokens.gap, bottom: Tokens.spaceXs })
              .onClick(() => this.workspace.beginEdit()).id('knowledge.edit.open')
            if (this.kbDetailShareMarkdown().length > 0 && !this.model.demo) {
              Button({ type: ButtonType.Capsule }) {
                Row({ space: Tokens.spaceXs }) {
                  SymbolGlyph($r('sys.symbol.share')).fontSize('15vp').fontColor([Colors.link]).accessibilityLevel('no')
                  Text(tr('review_center_action_share'))
                    .fontSize(Tokens.typeSize('buttonSecondary', this.listCompact()))
                    .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                    .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.link)
                    .maxLines(1)
                }
              }
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .margin({ right: Tokens.gap, bottom: Tokens.spaceXs })
              .accessibilityText(tr('review_center_action_share'))
              .onClick(() => this.openKbShareSheet())
              .id('knowledge.share_review')
            }
            if (this.matchedKbReview()) {
              Button({ type: ButtonType.Capsule }) {
                Row({ space: Tokens.spaceXs }) {
                  SymbolGlyph($r('sys.symbol.text_bubble_left_2')).fontSize('15vp').fontColor([Colors.link]).accessibilityLevel('no')
                  Text(tr('review_center_manage_reviews'))
                    .fontSize(Tokens.typeSize('buttonSecondary', this.listCompact()))
                    .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                    .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.link)
                    .maxLines(1)
                }
              }
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .margin({ bottom: Tokens.spaceXs })
              .accessibilityText(tr('review_center_manage_reviews'))
              .onClick(() => {
                this.reviewTargetId = this.matchedKbReview()?.id || '';
                this.reviewCenterOpen = true;
              })
              .id('knowledge.manage_review')
            }
          }.width('100%')
          if (this.workspace.selected.path === 'projects') Button({ type: ButtonType.Normal }) {
            Row({ space: Tokens.gap }) {
            SymbolGlyph(Symbols.agent).fontSize(Tokens.symbolFont).fontColor([Colors.ai])
            Text(tr('knowledge_agent_configuration')).fontSize(Tokens.typeSize('cardTitle', this.listCompact()))
              .minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle')).fontColor(Colors.link).layoutWeight(1)
            SymbolGlyph(this.dispatchExpanded ? Symbols.up : Symbols.down).fontSize('14vp').fontColor([Colors.secondary])
          }.width('100%')
          }.attributeModifier(ButtonStyles.quiet).width('100%').onClick(() => this.dispatchExpanded = !this.dispatchExpanded).accessibilityText(tr('knowledge_agent_configuration')).accessibilityDescription(tr(this.dispatchExpanded ? 'control_expanded' : 'control_collapsed')).id('knowledge.dispatch.toggle')
          if (this.workspace.selected.path === 'projects' && this.dispatchExpanded) {
            TextArea({ text: this.workspace.agentDraft, placeholder: tr('knowledge_agent_prompt') })
              .fontSize(Tokens.typeSize('bodyUi', this.listCompact())).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .constraintSize({ minHeight: Tokens.inputExpanded })
              .onChange((value: string) => this.workspace.setAgentDraft(value)).id('knowledge.agent.prompt')
            if (this.workspace.directoryTargets.length) {
              Select(this.directoryOptions()).attributeModifier(SelectStyles.inline).value(this.workspace.directoryTargets[this.workspace.selectedDirectory]?.label || '').onSelect((index: number) => this.workspace.selectedDirectory = index)
                .id('knowledge.agent.directory')
              TextInput({ text: this.workspace.agentLauncher, placeholder: tr('launcher') })
                .fontSize(Tokens.typeSize('bodyUi', this.listCompact())).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .onChange((value: string) => this.workspace.setAgentLauncher(value))
                .id('knowledge.agent.launcher')
              Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('knowledge_start_agent')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('knowledge_start_agent', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('knowledge_start_agent')).bindTips(tr('knowledge_start_agent')).enabled(!!this.workspace.agentDraft.trim() && !!this.workspace.agentLauncher.trim() && !this.workspace.busy).onClick(() => this.confirmDispatch()).id('knowledge.agent.start')
            } else Text(tr('knowledge_agent_unavailable')).fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor($r('sys.color.font_secondary'))
          }
          if (this.workspace.error) Text(tr(this.workspace.error)).fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor($r('app.color.persona_danger')).width('100%')
        }.alignItems(HorizontalAlign.Start).width('100%')
        if (this.workspace.editOpen) this.editForm()
        this.entryEvidence()
        if (this.workspace.selected.path === 'recordings') this.recordingMetaSection()
        if (this.workspace.selected.path === 'recordings') this.recordingSection(UIUtils.makeBinding((): Record<string, Object> => this.workspace.detail))
        this.chatInboxSection()
        if (this.workspace.selected.path !== 'recordings' && Wire.text(this.workspace.detail, 'recent')) {
          Column({ space: Tokens.gap }) {
            PersonaSectionLabel({ text: tr('knowledge_recent') })
            if (this.chatInboxData()?.pieces) {
              Column({ space: Tokens.spaceXs }) {
                ForEach(this.chatInboxData()!.pieces!, (piece: KBChatInboxPiece) => {
                  if (piece.item) {
                    Button({ type: ButtonType.Normal }) {
                      Row({ space: Tokens.spaceS }) {
                        Text(piece.text)
                          .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                          .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
                          .fontColor(Colors.link)
                          .layoutWeight(1)
                        SymbolGlyph(Symbols.inbox)
                          .fontSize('14vp')
                          .fontColor([Colors.link])
                      }
                      .width('100%')
                      .alignItems(VerticalAlign.Top)
                    }
                    .width('100%')
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .padding({ top: Tokens.spaceXs, bottom: Tokens.spaceXs })
                    .backgroundColor(Color.Transparent)
                    .onClick(() => this.openChatInboxItem(piece.item!))
                    .id('knowledge.recent.inbox')
                  } else {
                    Text(piece.text).fontSize(Tokens.typeSize('secondary', this.listCompact()))
                      .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).width('100%')
                  }
                }, (piece: KBChatInboxPiece) => String(piece.id) + ':' + (piece.item?.id || 'plain'))
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
            } else {
              Text(Wire.text(this.workspace.detail, 'recent')).fontSize(Tokens.typeSize('secondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).width('100%')
            }
          }.width('100%').alignItems(HorizontalAlign.Start)
        }
        if (this.workspace.selected.path === 'projects' && Wire.rows(this.workspace.detail, 'moments').length) {
          Column({ space: Tokens.gap }) {
            PersonaSectionLabel({ text: tr('knowledge_related_moments') })
            ForEach(Wire.rows(this.workspace.detail, 'moments'), (moment: Record<string, Object>) => Button({ type: ButtonType.Normal }) { this.navigationLabel(Wire.text(moment, 'author') + ' · ' + Wire.text(moment, 'text')) }.buttonStyle(ButtonStyleMode.TEXTUAL).backgroundColor(Color.Transparent).padding(0).width('100%').onClick(() => this.loadMoment(Wire.text(moment, 'id'))).id('knowledge.moment.' + Wire.text(moment, 'id')),
              (moment: Record<string, Object>, index: number) => String(index) + ':' + Wire.text(moment, 'id') + ':' + Wire.text(moment, 'text'))
            if (this.momentText) MarkdownText({ text: this.momentText, chatReply: true, onLink: (url: string) => this.openSafeLink(url) })
          }.width('100%').alignItems(HorizontalAlign.Start)
        }
        this.relatedEntries(UIUtils.makeBinding((): Record<string, Object> => this.workspace.detail))
        if (this.workspace.selected.path !== 'recordings') {
          KBConfirmedFactsCard({ workspace: this.workspace, compact: this.listCompact() })
        }
        KBCorrectionsSection({
          workspace: this.workspace,
          compact: this.listCompact(),
          onOpenLink: (item: Record<string, Object>) => this.openRelated(item)
        })
        if (Wire.text(Wire.object(this.workspace.detail, 'meta'), 'url')) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('knowledge_open_link')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('knowledge_open_link', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('knowledge_open_link')).bindTips(tr('knowledge_open_link')).onClick(() => this.openSafeLink(Wire.text(Wire.object(this.workspace.detail, 'meta'), 'url')))
        if (Wire.text(this.workspace.detail, 'path')) Text(Wire.text(this.workspace.detail, 'path'))
          .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary')).width('100%')
        if (this.workspace.selected.path === 'projects') {
          Button(tr('kb_project_delete')).attributeModifier(ButtonStyles.quiet)
            .fontColor(Colors.danger)
            .enabled(this.workspace.canDeleteProject())
            .onClick(() => this.confirmDeleteProject())
            .id('knowledge.project.delete')
        }
        if (this.workspace.selected.path === 'recordings') Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('knowledge_forget_recording')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('knowledge_forget_recording', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('knowledge_forget_recording')).bindTips(tr('knowledge_forget_recording')).enabled(this.workspace.canDeleteRecording()).onClick(() => this.confirmDeleteRecording()).id('knowledge.recording.delete')
      }.padding(Tokens.page).width('100%').alignItems(HorizontalAlign.Start)
    }.align(Alignment.TopStart).scrollable(ScrollDirection.Vertical).scrollBar(BarState.Auto).width('100%').height('100%').id('knowledge.detail.scroll')
  }

  @Builder navigationLabel(label: string) {
    Row({ space: Tokens.gap }) {
      Text(label).fontSize(Tokens.typeSize('cardTitle', this.listCompact()))
        .minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle')).fontColor(Colors.ink).layoutWeight(1)
      SymbolGlyph(Symbols.expand).fontSize('14vp').fontColor([Colors.secondary])
    }.width('100%').constraintSize({ minHeight: Tokens.touch }).padding({ top: Tokens.inset, bottom: Tokens.inset })
  }

  @Builder relatedEntries(detail: Binding<Record<string, Object>>) {
    if (Wire.rows(detail.value, 'links').length) {
      Column({ space: Tokens.gap }) {
        PersonaSectionLabel({ text: tr('knowledge_related') })
        ForEach(Wire.rows(detail.value, 'links'), (item: Record<string, Object>) => {
          Button({ type: ButtonType.Normal }) { this.navigationLabel(Wire.text(item, 'title', Wire.text(item, 'id'))) }.buttonStyle(ButtonStyleMode.TEXTUAL).backgroundColor(Color.Transparent).padding(0).width('100%').onClick(() => this.openRelated(item)).id('knowledge.related.' + Wire.text(item, 'kind') + '.' + Wire.text(item, 'id'))
        }, (item: Record<string, Object>, index: number) => String(index) + ':' + Wire.text(item, 'kind') + '/' + Wire.text(item, 'id') + ':' + Wire.text(item, 'title'))
      }.width('100%').alignItems(HorizontalAlign.Start)
    }
  }

  private chatInboxData(): KBChatInboxPage | null {
    if (this.workspace.selected.path !== 'chats') return null;
    if (isHubPageHidden('inbox', this.model.sidebarConfig, this.model.demo)) return null;
    return parseChatInboxPage('chats', Wire.text(this.workspace.detail, 'recent'), this.workspace.inboxItems);
  }

  private openChatInboxItem(item: KBInboxItem): void {
    Haptics.tap();
    const target = new ResourceRow(item.id, item.title || item.id, 'inbox');
    target.manager = this.workspace.selected.manager;
    target.group = this.workspace.selected.group || this.model.profile.id;
    this.onOpenResource(target);
  }

  private kbInboxTierTone(tier: string, done: boolean): PersonaStatusTone {
    if (tier === 'action' && !done) return 'needs';
    if (tier === 'working' && !done) return 'working';
    return 'neutral';
  }

  private kbInboxTierLabel(tier: string): string {
    if (tier === 'action') return tr('needs_you');
    if (tier === 'working') return tr('flow_inbox_progress');
    if (tier === 'fyi') return tr('flow_inbox_fyi');
    return tr('flow_inbox_collapsed');
  }

  @Builder chatInboxRow(item: KBInboxItem) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: Tokens.spaceM }) {
        SymbolGlyph(item.doneAt ? Symbols.check : Symbols.inbox)
          .fontSize('16vp')
          .fontColor([item.doneAt ? Colors.secondary : Colors.link])
        Column({ space: Tokens.spaceXxs }) {
          Text(item.title || item.id)
            .fontSize(Tokens.typeSecondary)
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSecondary))
            .fontWeight(FontWeight.Medium)
            .fontColor(item.doneAt ? Colors.secondary : Colors.ink)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
          Row({ space: Tokens.spaceS }) {
            if (kbInboxTier(item)) {
              PersonaStatusPill({
                tone: this.kbInboxTierTone(kbInboxTier(item)!, !!item.doneAt),
                label: this.kbInboxTierLabel(kbInboxTier(item)!)
              })
            }
            if (kbInboxLine(item)) {
              Text(kbInboxLine(item))
                .fontSize(Tokens.typeLabel)
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.interfaceScaleFor(Tokens.typeLabel))
                .fontColor(Colors.secondary)
                .maxLines(2)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .layoutWeight(1)
            }
          }
          .width('100%')
          .alignItems(VerticalAlign.Center)
        }
        .layoutWeight(1)
        .alignItems(HorizontalAlign.Start)
        SymbolGlyph(Symbols.expand)
          .fontSize('12vp')
          .fontColor([Colors.tertiary])
      }
      .width('100%')
      .padding({ left: Tokens.spaceL, right: Tokens.spaceM, top: Tokens.spaceM, bottom: Tokens.spaceM })
      .alignItems(VerticalAlign.Center)
    }
    .width('100%')
    .padding(0)
    .backgroundColor(Color.Transparent)
    .onClick(() => this.openChatInboxItem(item))
    .id('knowledge.inbox.item.' + item.id)
  }

  @Builder chatInboxSection() {
    if (this.chatInboxData()) {
      Column({ space: Tokens.spaceS }) {
        PersonaSectionLabel({
          text: tr('kb_chat_in_inbox'),
          trailing: this.chatInboxData()!.open.length > 0 ? String(this.chatInboxData()!.open.length) : ''
        })
        Column() {
          ForEach(this.chatInboxData()!.open, (item: KBInboxItem, idx: number) => {
            if (idx > 0) {
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: 48 })
            }
            this.chatInboxRow(item)
          }, (item: KBInboxItem) => 'open:' + item.id)
          if (this.chatInboxDoneShown) {
            ForEach(this.chatInboxData()!.done, (item: KBInboxItem, idx: number) => {
              if (idx > 0 || this.chatInboxData()!.open.length > 0) {
                Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: 48 })
              }
              this.chatInboxRow(item)
            }, (item: KBInboxItem) => 'done:' + item.id)
          }
          if (this.chatInboxData()!.done.length > 0) {
            if (this.chatInboxData()!.open.length > 0 || this.chatInboxDoneShown) {
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
            }
            Button({ type: ButtonType.Normal }) {
              Text(
                this.chatInboxDoneShown
                  ? tr('agent_collapse')
                  : tr('kb_chat_inbox_done_count').replace('{count}', String(this.chatInboxData()!.done.length))
              )
                .fontSize(Tokens.typeSize('buttonSecondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.link)
            }
              .buttonStyle(ButtonStyleMode.TEXTUAL)
              .constraintSize({ minHeight: Tokens.controlBar })
              .width('100%')
              .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
              .onClick(() => {
                Haptics.tap();
                Motion.run(this.getUIContext(), Motion.state(this.environment.reduceMotion), () => {
                  this.chatInboxDoneShown = !this.chatInboxDoneShown;
                });
              })
              .id('knowledge.inbox.done')
          }
        }
        .width('100%')
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.environment.dark))
        .clip(true)
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .id('knowledge.inbox.section')
    }
  }

  private minutesDebates(detail: Record<string, Object>): MinutesDebateItem[] {
    const minutes = Wire.object(detail, 'minutes');
    return parseMinutesDebates(minutes['debates'], Wire.rows(minutes, 'decisions').length);
  }

  @Builder minutesDebatesSection(detail: Record<string, Object>) {
    if (this.minutesDebates(detail).length > 0) {
      Column({ space: Tokens.spaceS }) {
        PersonaSectionLabel({
          text: tr('knowledge_minutes_debates'),
          trailing: String(this.minutesDebates(detail).length)
        })
        ForEach(this.minutesDebates(detail), (debate: MinutesDebateItem, idx: number) => {
          Column({ space: Tokens.spaceS }) {
            Row({ space: Tokens.spaceS }) {
              Text(debate.question)
                .fontSize(Tokens.typeSize('cardTitle', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.environment.fontScale, this.listCompact()))
                .fontWeight(600)
                .fontColor(Colors.ink)
                .layoutWeight(1)
              if (isKnownDebateStatus(debate.status)) {
                PersonaStatusPill({
                  tone: debate.status === 'open' ? 'working' : 'unread',
                  label: tr(debate.status === 'open' ? 'knowledge_minutes_debate_open' : 'knowledge_minutes_debate_settled')
                })
              }
            }
            .width('100%')
            .alignItems(VerticalAlign.Top)

            if (debate.topic) {
              Text(debate.topic)
                .fontSize(Tokens.typeSize('label', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .fontColor(Colors.secondary)
            }

            Column({ space: Tokens.spaceXs }) {
              ForEach(debate.positions, (pos: MinutesDebatePosition, pIdx: number) => {
                Row({ space: Tokens.spaceS }) {
                  Circle()
                    .width(Tokens.spaceSm)
                    .height(Tokens.spaceSm)
                    .fill(Colors.secondary)
                    .margin({ top: Math.round(Tokens.effectiveFontVp('secondary', this.environment.fontScale, this.listCompact()) * 0.42) })
                  Column({ space: Tokens.spaceXxs }) {
                    Text(pos.stance)
                      .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.listCompact()))
                      .fontColor(Colors.ink)
                    if (pos.who || pos.at > 0) {
                      Row({ space: Tokens.spaceSm }) {
                        if (pos.who) {
                          PersonaStatusPill({ tone: 'neutral', label: pos.who })
                        }
                        if (pos.at > 0) {
                          Text(this.clock(pos.at))
                            .fontSize(Tokens.typeSize('label', this.listCompact()))
                            .minFontScale(Tokens.typeMinScale('label'))
                            .maxFontScale(Tokens.typeMaxScale('label'))
                            .fontColor(Colors.secondary)
                            .fontFeature(Tokens.tabularNumerals)
                        }
                      }
                    }
                  }
                  .layoutWeight(1)
                  .alignItems(HorizontalAlign.Start)
                }
                .width('100%')
                .alignItems(VerticalAlign.Top)
              }, (pos: MinutesDebatePosition, pIdx: number) => String(pIdx) + ':' + pos.stance)
            }
            .width('100%')

            if (debate.outcome) {
              Row({ space: Tokens.spaceS }) {
                SymbolGlyph(Symbols.check)
                  .fontSize('14vp')
                  .fontColor([Colors.unread])
                Column({ space: Tokens.spaceXxs }) {
                  Text(tr('knowledge_minutes_debate_outcome'))
                    .fontSize(Tokens.typeSize('label', this.listCompact()))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.unread)
                  Text(debate.outcome.text)
                    .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.listCompact()))
                    .fontColor(Colors.ink)
                }
                .layoutWeight(1)
                .alignItems(HorizontalAlign.Start)
              }
              .width('100%')
              .padding(Tokens.spaceS)
              .backgroundColor(Colors.unreadWash)
              .borderRadius(Tokens.radiusControl)
              .alignItems(VerticalAlign.Top)
            }
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
          .shadow(PhoneStyle.cardElevation(this.environment.dark))
          .id('knowledge.minutes.debate.' + String(idx))
        }, (debate: MinutesDebateItem, idx: number) => String(idx) + ':' + debate.question)
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .margin({ top: Tokens.spaceS })
      .id('knowledge.minutes.debates')
    }
  }

  private minutesWaitLine(detail: Record<string, Object>): MinutesWaitResult {
    const meta = Wire.object(detail, 'meta');
    const transcription = Wire.object(meta, 'transcription');
    const minutesState = Wire.text(meta, 'minutes_state');
    const hasMinutes = Object.keys(Wire.object(detail, 'minutes')).length > 0;
    return resolveMinutesWait(transcription, minutesState, hasMinutes);
  }

  private minutesWaitText(wait: MinutesWaitResult): string {
    if (wait.line === 'checking') {
      if (wait.doneMinutes !== undefined && wait.totalMinutes !== undefined) {
        return tr('knowledge_minutes_checking_progress')
          .replace('{done}', String(wait.doneMinutes))
          .replace('{total}', String(wait.totalMinutes));
      }
      return tr('knowledge_minutes_checking');
    }
    if (wait.line === 'writing') {
      return tr('knowledge_minutes_writing');
    }
    return '';
  }

  private hasAnyMinutesContent(detail: Record<string, Object>): boolean {
    const minutes = Wire.object(detail, 'minutes');
    const parsed = this.minutesParsed(detail);
    return !!(Wire.text(minutes, 'markdown') || this.hasStructuredMinutesCards(parsed) || this.minutesDebates(detail).length > 0 || Wire.rows(minutes, 'actions').length > 0);
  }

  private isRecordingTrimmed(detail: Record<string, Object>): boolean {
    const meta = Wire.object(detail, 'meta');
    return !!(Wire.text(meta, 'trimmed_at') || Wire.text(meta, 'trimmedAt') || Wire.text(detail, 'trimmed_at'));
  }

  private isMinutesFailed(detail: Record<string, Object>): boolean {
    const meta = Wire.object(detail, 'meta');
    return !this.isRecordingTrimmed(detail) && Wire.text(meta, 'minutes_state') === 'failed';
  }

  private minutesFailureText(detail: Record<string, Object>, hasEarlierMinutes: boolean): string {
    const meta = Wire.object(detail, 'meta');
    return resolveMinutesFailureMessage(meta['minutes_fail_reason'], hasEarlierMinutes, (key: string): string => tr(key));
  }

  @Builder private minutesMaterialsTrimmedNote(truncated: boolean) {
    if (truncated) {
      Text(tr('recording_minutes_materials_truncated'))
        .fontSize(Tokens.typeSize('label', this.listCompact()))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontColor(Colors.secondary)
        .width('100%')
        .id('knowledge.minutes.materials_truncated')
    }
  }

  @Builder private minutesFailureBanner(detail: Record<string, Object>, hasEarlierMinutes: boolean) {
    if (this.isMinutesFailed(detail)) {
      Text(this.minutesFailureText(detail, hasEarlierMinutes))
        .fontSize(Tokens.typeSize('secondary', this.listCompact()))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary)
        .width('100%')
        .id('knowledge.minutes.failed')
    }
  }

  private resetRecordingArtifactUiState(): void {
    this.litArtifactToken++;
    this.litArtifact = -1;
    this.expandedArtifactExcerpts = [];
    this.knownArtifactsRev = undefined;
    this.lastArtifactList = [];
    this.closeArtifactImagePreview();
    this.releaseAllArtifactImages();
  }

  private activeRecordingId(): string {
    if (this.workspace.selected.path === 'recordings' && this.workspace.selected.id) {
      return this.workspace.selected.id;
    }
    if (this.row?.path === 'recordings' && this.row.id) {
      return this.row.id;
    }
    return '';
  }

  private syncRecordingArtifactObserver(): void {
    this.stopRecordingArtifactEvents?.();
    this.stopRecordingArtifactEvents = undefined;
    const model = this.model;
    const recId = this.row?.path === 'recordings' ? this.row.id : '';
    if (!this.pageAvailable || !this.visible || !recId || !model.connected || model.demo) return;
    this.stopRecordingArtifactEvents = model.observeEvents((raw: string): void => {
      if (!this.pageAvailable || !this.visible || this.model !== model) return;
      const activeId = this.activeRecordingId();
      if (!activeId) return;
      const signal = evaluateMeetingLiveArtifactsEvent(raw, activeId, this.knownArtifactsRev);
      if (!signal.shouldRefresh) return;
      void this.refreshLiveRecordingArtifacts(activeId, signal.rev);
    });
  }

  private async refreshLiveRecordingArtifacts(recordingId: string, rev?: number): Promise<void> {
    const ok = await this.workspace.refreshRecordingArtifacts(recordingId, rev);
    if (!ok || !this.pageAvailable) return;
    if (typeof rev === 'number' && Number.isFinite(rev) && rev >= 0) {
      this.knownArtifactsRev = this.knownArtifactsRev === undefined ? rev : Math.max(this.knownArtifactsRev, rev);
    }
  }

  private activeRecordingMeta(): KBRecordingMeta | undefined {
    const meta = parseKBRecordingMeta(this.workspace.detail);
    if (!meta) return undefined;
    if (!meta.deviceLabelKey && !meta.startedAt && !(meta.duration !== undefined && meta.duration > 0)) {
      return undefined;
    }
    return meta;
  }

  private activeRecordingArtifacts(): RecordingArtifact[] {
    const parsed = parseRecordingArtifacts(this.workspace.artifactsRaw);
    if (parsed.length > 0) return parsed;
    if (this.model.demo && this.workspace.artifactsLoaded) {
      return demoSampleArtifactsForRecording(this.activeRecordingId());
    }
    return [];
  }

  private minutesParsed(detail: Record<string, Object>): ParsedMinutesCitations {
    return parseRecordingMinutesCitations(Wire.object(detail, 'minutes'));
  }

  private hasStructuredMinutesCards(parsed: ParsedMinutesCitations): boolean {
    return !!parsed.overview || parsed.points.length > 0 || parsed.decisions.length > 0 || parsed.open.length > 0;
  }

  private minutesFactsLine(parsed: ParsedMinutesCitations): string {
    const parts: string[] = [];
    if (parsed.when) parts.push(parsed.when);
    if (parsed.where) parts.push(parsed.where);
    if (parsed.attendees.length > 0) parts.push(parsed.attendees.join(' · '));
    return parts.join(' · ');
  }

  private minutesRefByNumber(parsed: ParsedMinutesCitations, n: number): MinutesReference | undefined {
    return parsed.references.find((ref: MinutesReference) => ref.n === n);
  }

  private listedArtifactByNumber(n: number): RecordingArtifact | undefined {
    return this.activeRecordingArtifacts().find((a: RecordingArtifact) => a.n === n);
  }

  private citationBadgeTitle(n: number, ref?: MinutesReference): string {
    const listed = this.listedArtifactByNumber(n);
    if (listed) {
      return recordingArtifactDisplayTitle(listed.n, listed.title, listed.url, tr('recording_artifact_label'));
    }
    if (ref) {
      return recordingArtifactDisplayTitle(ref.n, ref.title, ref.url, tr('recording_artifact_label'));
    }
    return tr('recording_artifact_label').replace('{n}', String(n));
  }

  private citationBadgeKind(n: number, ref?: MinutesReference): string {
    const listed = this.listedArtifactByNumber(n);
    if (listed) return listed.kind;
    return ref ? ref.kind : 'doc';
  }

  private citationBadgeUrl(n: number, ref?: MinutesReference): string | undefined {
    const listed = this.listedArtifactByNumber(n);
    if (listed) return safeArtifactHttpUrl(listed.url);
    return ref ? safeArtifactHttpUrl(ref.url) : undefined;
  }

  private artifactKindGlyph(kind: string): Resource {
    const token = recordingArtifactIconSymbol(kind);
    if (token === 'picture') return $r('sys.symbol.picture');
    if (token === 'paperclip') return $r('sys.symbol.paperclip');
    if (token === 'link') return $r('sys.symbol.link');
    return Symbols.document;
  }

  private artifactTitle(artifact: RecordingArtifact): string {
    return recordingArtifactDisplayTitle(artifact.n, artifact.title, artifact.url, tr('recording_artifact_label'));
  }

  private referenceTitle(ref: MinutesReference): string {
    return recordingArtifactDisplayTitle(ref.n, ref.title, ref.url, tr('recording_artifact_label'));
  }

  private previewArtifactTitle(): string {
    return this.previewArtifact ? this.artifactTitle(this.previewArtifact) : '';
  }

  private artifactRowKey(artifact: RecordingArtifact): string {
    const body = artifact.content || '';
    const head = body.slice(0, 24);
    const tail = body.length > 24 ? body.slice(-24) : '';
    return [
      String(artifact.n),
      artifact.id,
      artifact.kind,
      artifact.source,
      String(Math.round(artifact.at * 10)),
      artifact.sharer || '',
      artifact.title || '',
      artifact.url || '',
      artifact.caption || '',
      artifact.note || '',
      artifact.unreadableReason || '',
      artifact.cited ? '1' : '0',
      artifact.hasImage ? '1' : '0',
      String(body.length) + ':' + head + ':' + tail
    ].join('|');
  }

  private topicRowKey(gIdx: number, tIdx: number, topic: MinutesTopic): string {
    const bulletSig = topic.bullets
      .map((b: MinutesCitationLine) => String(b.artifact || 0) + ':' + String(b.strong.length) + ':' + b.text.slice(0, 24))
      .join('|');
    return 't:' + String(gIdx) + ':' + String(tIdx) + ':' + topic.title + ':' + String(topic.bullets.length) + ':' + bulletSig;
  }

  private artifactCacheKey(recordingId: string, n: number): string {
    return recordingId.trim().toLowerCase() + ':' + String(n);
  }

  private resolvedArtifactThumb(recordingId: string, artifact: RecordingArtifact): image.PixelMap | undefined {
    if (this.artifactImageRevision < 0 || !artifact.hasImage || !recordingId) return undefined;
    return this.artifactThumbMap.get(this.artifactCacheKey(recordingId, artifact.n));
  }

  private isArtifactThumbFailed(recordingId: string, artifact: RecordingArtifact): boolean {
    if (this.artifactImageRevision < 0 || !recordingId) return false;
    return this.artifactThumbFailed.has(this.artifactCacheKey(recordingId, artifact.n));
  }

  private storeArtifactBytes(key: string, bytes: ArrayBuffer): void {
    const maxItems = 24;
    const maxTotal = 24 * 1024 * 1024;
    const existing = this.artifactBytesMap.get(key);
    if (existing) {
      this.artifactBytesTotal = Math.max(0, this.artifactBytesTotal - existing.byteLength);
      this.artifactBytesMap.delete(key);
      this.artifactBytesOrder = this.artifactBytesOrder.filter((k: string) => k !== key);
    }
    while (this.artifactBytesOrder.length >= maxItems || (this.artifactBytesOrder.length > 0 && this.artifactBytesTotal + bytes.byteLength > maxTotal)) {
      const oldest = this.artifactBytesOrder.shift();
      if (oldest) {
        const oldBuf = this.artifactBytesMap.get(oldest);
        if (oldBuf) this.artifactBytesTotal = Math.max(0, this.artifactBytesTotal - oldBuf.byteLength);
        this.artifactBytesMap.delete(oldest);
      }
    }
    this.artifactBytesMap.set(key, bytes);
    this.artifactBytesOrder.push(key);
    this.artifactBytesTotal += bytes.byteLength;
  }

  private storeArtifactThumb(key: string, pm: image.PixelMap): void {
    const maxThumbs = 24;
    const prev = this.artifactThumbMap.get(key);
    if (prev) {
      try { prev.release(); } catch (_) {}
      this.artifactThumbMap.delete(key);
      this.artifactThumbOrder = this.artifactThumbOrder.filter((k: string) => k !== key);
    }
    while (this.artifactThumbOrder.length >= maxThumbs) {
      const oldest = this.artifactThumbOrder.shift();
      if (oldest) {
        const oldPm = this.artifactThumbMap.get(oldest);
        if (oldPm) {
          try { oldPm.release(); } catch (_) {}
        }
        this.artifactThumbMap.delete(oldest);
      }
    }
    this.artifactThumbMap.set(key, pm);
    this.artifactThumbOrder.push(key);
  }

  private forgetArtifactImage(recordingId: string, n: number): void {
    const key = this.artifactCacheKey(recordingId, n);
    const pm = this.artifactThumbMap.get(key);
    if (pm) {
      try { pm.release(); } catch (_) {}
      this.artifactThumbMap.delete(key);
    }
    this.artifactThumbOrder = this.artifactThumbOrder.filter((k: string) => k !== key);
    const buf = this.artifactBytesMap.get(key);
    if (buf) {
      this.artifactBytesTotal = Math.max(0, this.artifactBytesTotal - buf.byteLength);
      this.artifactBytesMap.delete(key);
    }
    this.artifactBytesOrder = this.artifactBytesOrder.filter((k: string) => k !== key);
    this.artifactThumbFailed.delete(key);
    this.artifactImageRevision++;
  }

  private releaseAllArtifactImages(): void {
    this.artifactImageGeneration++;
    if (this.previewArtifactPixels) {
      try { this.previewArtifactPixels.release(); } catch (_) {}
      this.previewArtifactPixels = undefined;
    }
    this.artifactThumbMap.forEach((pm: image.PixelMap) => {
      try { pm.release(); } catch (_) {}
    });
    this.artifactThumbMap.clear();
    this.artifactThumbOrder = [];
    this.artifactBytesMap.clear();
    this.artifactBytesOrder = [];
    this.artifactBytesTotal = 0;
    this.artifactThumbFailed.clear();
    this.artifactThumbInflight.clear();
    this.artifactImageRevision++;
  }

  private async decodeArtifactPixelMap(bytes: ArrayBuffer, maxSide: number): Promise<image.PixelMap | undefined> {
    let source: image.ImageSource | undefined;
    try {
      source = image.createImageSource(bytes);
      const info = await source.getImageInfo();
      if (info.size.width <= 0 || info.size.height <= 0 || info.size.width * info.size.height > 40000000) {
        return undefined;
      }
      const scale = Math.min(1, maxSide / Math.max(info.size.width, info.size.height));
      return await source.createPixelMap({
        desiredSize: {
          width: Math.max(1, Math.round(info.size.width * scale)),
          height: Math.max(1, Math.round(info.size.height * scale))
        }
      });
    } catch (_) {
      return undefined;
    } finally {
      try { await source?.release(); } catch (_) {}
    }
  }

  private async ensureArtifactThumb(recordingId: string, artifact: RecordingArtifact): Promise<void> {
    if (!this.pageAvailable || !artifact.hasImage || !recordingId) return;
    const key = this.artifactCacheKey(recordingId, artifact.n);
    if (this.artifactThumbMap.has(key) || this.artifactThumbInflight.has(key) || this.artifactThumbFailed.has(key)) return;
    const gen = this.artifactImageGeneration;
    this.artifactThumbInflight.add(key);
    try {
      let bytes = this.artifactBytesMap.get(key);
      if (!bytes) {
        bytes = await this.workspace.fetchRecordingArtifactImageBytes(recordingId, artifact.n);
        if (!this.pageAvailable || gen !== this.artifactImageGeneration) return;
        if (bytes) this.storeArtifactBytes(key, bytes);
      }
      if (!bytes) {
        this.artifactThumbFailed.add(key);
        this.artifactImageRevision++;
        return;
      }
      const pm = await this.decodeArtifactPixelMap(bytes, 256);
      if (!this.pageAvailable || gen !== this.artifactImageGeneration) {
        if (pm) {
          try { await pm.release(); } catch (_) {}
        }
        return;
      }
      if (!pm) {
        this.artifactThumbFailed.add(key);
        this.artifactImageRevision++;
        return;
      }
      this.storeArtifactThumb(key, pm);
      this.artifactThumbFailed.delete(key);
      this.artifactImageRevision++;
    } finally {
      this.artifactThumbInflight.delete(key);
    }
  }

  private async openArtifactImagePreview(recordingId: string, artifact: RecordingArtifact): Promise<void> {
    Haptics.tap();
    const gen = this.artifactImageGeneration;
    if (this.previewArtifactPixels) {
      try { this.previewArtifactPixels.release(); } catch (_) {}
      this.previewArtifactPixels = undefined;
    }
    this.previewArtifact = artifact;
    this.previewArtifactFailed = false;
    this.artifactPreviewOpen = true;
    this.artifactImageRevision++;

    const key = this.artifactCacheKey(recordingId, artifact.n);
    let bytes = this.artifactBytesMap.get(key);
    if (!bytes) {
      bytes = await this.workspace.fetchRecordingArtifactImageBytes(recordingId, artifact.n);
      if (!this.pageAvailable || gen !== this.artifactImageGeneration || !this.artifactPreviewOpen || this.previewArtifact?.n !== artifact.n) return;
      if (bytes) this.storeArtifactBytes(key, bytes);
    }
    if (!bytes) {
      this.previewArtifactFailed = true;
      return;
    }
    const pm = await this.decodeArtifactPixelMap(bytes, 1600);
    if (!this.pageAvailable || gen !== this.artifactImageGeneration || !this.artifactPreviewOpen || this.previewArtifact?.n !== artifact.n) {
      if (pm) {
        try { await pm.release(); } catch (_) {}
      }
      return;
    }
    if (!pm) {
      this.previewArtifactFailed = true;
      return;
    }
    this.previewArtifactPixels = pm;
    this.artifactImageRevision++;
  }

  private closeArtifactImagePreview(): void {
    this.artifactPreviewOpen = false;
    this.previewArtifactFailed = false;
    this.previewArtifact = undefined;
    if (this.previewArtifactPixels) {
      try { this.previewArtifactPixels.release(); } catch (_) {}
      this.previewArtifactPixels = undefined;
    }
    this.artifactImageRevision++;
  }

  private toggleArtifactExcerpt(n: number): void {
    Haptics.tap();
    Motion.run(this.getUIContext(), Motion.state(this.environment.reduceMotion), () => {
      if (this.expandedArtifactExcerpts.includes(n)) {
        this.expandedArtifactExcerpts = this.expandedArtifactExcerpts.filter((x: number) => x !== n);
      } else {
        this.expandedArtifactExcerpts = this.expandedArtifactExcerpts.concat([n]);
      }
    });
  }

  private jumpToArtifact(n: number): void {
    Haptics.tap();
    this.litArtifact = n;
    const token = ++this.litArtifactToken;
    setTimeout(() => {
      if (this.pageAvailable && this.litArtifactToken === token && this.litArtifact === n) {
        this.litArtifact = -1;
      }
    }, 2000);
    try {
      const ctx = this.getUIContext();
      const utils = ctx.getComponentUtils();
      const targetId = 'knowledge.recording.artifact.' + String(n);
      const scrollId = this.workspace.selected.path === 'recordings' ? 'knowledge.recording.detail' : 'knowledge.detail.scroll';
      const scroller = this.workspace.selected.path === 'recordings' ? this.recordingScroller : this.detailScroller;
      const rowRect = utils.getRectangleById(targetId);
      const scrollRect = utils.getRectangleById(scrollId);
      if (rowRect.size.height > 0 && scrollRect.size.height > 0) {
        const currentOffset = scroller.currentOffset()?.yOffset || 0;
        const deltaVp = ctx.px2vp(rowRect.windowOffset.y - scrollRect.windowOffset.y);
        const targetY = Math.max(0, currentOffset + deltaVp - 80);
        scroller.scrollTo({ xOffset: 0, yOffset: targetY, animation: !this.environment.reduceMotion });
      }
    } catch (_) {}
  }

  @Builder artifactImagePreviewCover() {
    Column({ space: 0 }) {
      Row({ space: Tokens.spaceS }) {
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph($r('sys.symbol.xmark'))
            .fontSize('16vp')
            .fontColor([Colors.onAction])
        }
        .attributeModifier(ButtonStyles.icon)
        .backgroundColor(Colors.photoViewerControl)
        .accessibilityText(tr('close'))
        .onClick(() => this.closeArtifactImagePreview())
        .id('knowledge.recording.artifact.viewer.close')

        Column({ space: Tokens.spaceXxs }) {
          Text(this.previewArtifactTitle())
            .fontSize(Tokens.typeSize('navTitle', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('navTitle'))
            .maxFontScale(Tokens.typeMaxScale('navTitle'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.onAction)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
          if (this.previewArtifact) {
            Text(formatOffsetClock(this.previewArtifact.at))
              .fontSize(Tokens.typeSize('caption', this.listCompact()))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.onAction)
              .opacity(0.8)
              .maxLines(1)
          }
        }
        .layoutWeight(1)
        .alignItems(HorizontalAlign.Start)
      }
      .width('100%')
      .constraintSize({ minHeight: Tokens.controlTouch })
      .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
      .alignItems(VerticalAlign.Center)

      Stack({ alignContent: Alignment.Center }) {
        if (this.previewArtifactPixels && this.artifactImageRevision >= 0) {
          Image(this.previewArtifactPixels)
            .width('100%')
            .height('100%')
            .objectFit(ImageFit.Contain)
            .id('knowledge.recording.artifact.viewer.image')
        } else if (this.previewArtifactFailed) {
          Column({ space: Tokens.spaceM }) {
            SymbolGlyph($r('sys.symbol.exclamationmark_triangle_fill'))
              .fontSize('28vp')
              .fontColor([Colors.needs])
              .accessibilityLevel('no')
            Text(tr('recording_artifact_image_failed'))
              .fontSize(Tokens.typeSize('secondary', this.listCompact()))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.onAction)
            Button({ type: ButtonType.Capsule }) {
              Text(tr('retry'))
                .fontSize(Tokens.typeSize('buttonSecondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontColor(Colors.ink)
            }
              .attributeModifier(ButtonStyles.secondaryFor(this.listCompact()))
              .accessibilityText(tr('retry'))
              .onClick(() => {
                if (this.previewArtifact) {
                  void this.openArtifactImagePreview(this.activeRecordingId(), this.previewArtifact);
                }
              })
              .id('knowledge.recording.artifact.viewer.retry')
          }
          .alignItems(HorizontalAlign.Center)
          .padding(Tokens.spaceXl)
        } else {
          LoadingProgress()
            .width(Tokens.touch)
            .height(Tokens.touch)
            .color(Colors.onAction)
        }
      }
      .layoutWeight(1)
      .width('100%')
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.photoViewerBackdrop)
    .id('knowledge.recording.artifact.viewer')
  }

  @Builder recordingMetaSection() {
    // A fast detail reply can arrive in the same render pass as the previous recording's teardown.
    ForEach([this.workspace.selected.key()], (_key: string) => {
      this.recordingMetaRows()
    }, (key: string) => key)
  }

  @Builder recordingMetaRows() {
    if (this.activeRecordingMeta()) {
      Column({ space: Tokens.spaceS }) {
        PersonaSectionLabel({ text: tr('recording_meta_section') })
        Column({ space: Tokens.spaceS }) {
          if (this.activeRecordingMeta()!.deviceLabelKey) {
            Row({ space: Tokens.spaceS }) {
              Text(tr('recording_meta_device'))
                .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary)
                .layoutWeight(1)
              Text(tr(this.activeRecordingMeta()!.deviceLabelKey!))
                .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .maxLines(1)
                .id('knowledge.recording.meta.device')
            }
            .width('100%')
            .alignItems(VerticalAlign.Center)
          }
          if (this.activeRecordingMeta()!.startedAt && this.localDate(this.activeRecordingMeta()!.startedAt!)) {
            Row({ space: Tokens.spaceS }) {
              Text(tr('recording_meta_started'))
                .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary)
                .layoutWeight(1)
              Text(this.localDate(this.activeRecordingMeta()!.startedAt!))
                .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.ink)
                .maxLines(1)
                .id('knowledge.recording.meta.started')
            }
            .width('100%')
            .alignItems(VerticalAlign.Center)
          }
          if (this.activeRecordingMeta()!.duration !== undefined && this.activeRecordingMeta()!.duration! > 0) {
            Row({ space: Tokens.spaceS }) {
              Text(tr('recording_meta_duration'))
                .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary)
                .layoutWeight(1)
              Text(formatOffsetClock(this.activeRecordingMeta()!.duration!))
                .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.ink)
                .maxLines(1)
                .id('knowledge.recording.meta.duration')
            }
            .width('100%')
            .alignItems(VerticalAlign.Center)
          }
          if (this.activeRecordingMeta()!.deviceLabelKey === 'supervision_device_lark') {
            MeetingAttendanceRow({ model: this.model, recording: this.workspace.selected, detail: this.workspace.detail,
              visible: this.visible })
          }
        }
        .width('100%')
        .padding(Tokens.spaceL)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.environment.dark))
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .margin({ bottom: Tokens.spaceL })
      .id('knowledge.recording.meta')
    }
  }

  @Builder minutesArtifactBadge(n: number, ref?: MinutesReference) {
    if (this.listedArtifactByNumber(n)) {
      Button({ type: ButtonType.Capsule }) {
        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph(this.artifactKindGlyph(this.citationBadgeKind(n, ref)))
            .fontSize('12vp')
            .fontColor([Colors.link])
            .accessibilityLevel('no')
          Text('[M' + String(n) + '] ' + this.citationBadgeTitle(n, ref))
            .fontSize(Tokens.typeSize('label', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.link)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
      }
      .constraintSize({ minHeight: Tokens.controlCompact })
      .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
      .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXxs, bottom: Tokens.spaceXxs })
      .backgroundColor(Colors.accentWell)
      .accessibilityText(tr('recording_artifact_jump').replace('{title}', this.citationBadgeTitle(n, ref)))
      .onClick(() => this.jumpToArtifact(n))
      .id('knowledge.minutes.artifact.' + String(n))
    } else if (this.citationBadgeUrl(n, ref)) {
      Button({ type: ButtonType.Capsule }) {
        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph(this.artifactKindGlyph(this.citationBadgeKind(n, ref)))
            .fontSize('12vp')
            .fontColor([Colors.link])
            .accessibilityLevel('no')
          Text('[M' + String(n) + '] ' + this.citationBadgeTitle(n, ref))
            .fontSize(Tokens.typeSize('label', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.link)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
          SymbolGlyph($r('sys.symbol.arrow_up_right'))
            .fontSize('11vp')
            .fontColor([Colors.link])
            .accessibilityLevel('no')
        }
      }
      .constraintSize({ minHeight: Tokens.controlCompact })
      .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
      .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXxs, bottom: Tokens.spaceXxs })
      .backgroundColor(Colors.accentWell)
      .accessibilityText(tr('recording_artifact_jump').replace('{title}', this.citationBadgeTitle(n, ref)))
      .onClick(() => {
        const safe = this.citationBadgeUrl(n, ref);
        if (safe) {
          Haptics.tap();
          this.openSafeLink(safe);
        }
      })
      .id('knowledge.minutes.artifact.' + String(n))
    } else {
      Row({ space: Tokens.spaceXs }) {
        SymbolGlyph(this.artifactKindGlyph(this.citationBadgeKind(n, ref)))
          .fontSize('12vp')
          .fontColor([Colors.secondary])
          .accessibilityLevel('no')
        Text('[M' + String(n) + '] ' + this.citationBadgeTitle(n, ref))
          .fontSize(Tokens.typeSize('label', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }
      .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
      .backgroundColor(Colors.control)
      .borderRadius(Tokens.radiusCapsule)
      .alignItems(VerticalAlign.Center)
      .id('knowledge.minutes.artifact.' + String(n))
    }
  }

  @Builder minutesBoldLine(text: string, strong: string[]) {
    Text() {
      ForEach(
        splitMinutesBoldParts(text, strong),
        (part: MinutesBoldPart, _idx: number) => {
          Span(part.text)
            .fontWeight(part.bold ? FontWeight.Bold : FontWeight.Normal)
        },
        (part: MinutesBoldPart, idx: number) => String(idx) + ':' + (part.bold ? '1' : '0') + ':' + part.text
      )
    }
    .fontSize(Tokens.typeSize('secondary', this.listCompact()))
    .minFontScale(Tokens.typeMinScale('secondary'))
    .maxFontScale(Tokens.typeMaxScale('secondary'))
    .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.listCompact()))
    .fontColor(Colors.ink)
    .copyOption(CopyOptions.LocalDevice)
    .width('100%')
  }

  @Builder minutesStructuredItemList(heading: string, items: MinutesStructuredItem[], parsed: ParsedMinutesCitations, prefix: string) {
    if (items.length > 0) {
      Column({ space: Tokens.spaceS }) {
        PersonaSectionLabel({ text: heading, trailing: String(items.length) })
        Column({ space: Tokens.spaceM }) {
          ForEach(items, (item: MinutesStructuredItem, idx: number) => {
            if (idx > 0) {
              Divider().strokeWidth(Tokens.divider).color(Colors.divider)
            }
            Column({ space: Tokens.spaceXs }) {
              Text(item.text)
                .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.listCompact()))
                .fontColor(Colors.ink)
                .copyOption(CopyOptions.LocalDevice)
                .width('100%')
              if (item.who || item.at !== undefined || item.artifact) {
                Flex({
                  wrap: FlexWrap.Wrap,
                  alignItems: ItemAlign.Center,
                  alignContent: FlexAlign.Center,
                  space: { main: LengthMetrics.vp(6), cross: LengthMetrics.vp(4) }
                }) {
                  if (item.who) {
                    PersonaStatusPill({ tone: 'neutral', label: item.who })
                  }
                  if (item.at !== undefined) {
                    Text(formatOffsetClock(item.at))
                      .fontSize(Tokens.typeSize('label', this.listCompact()))
                      .minFontScale(Tokens.typeMinScale('label'))
                      .maxFontScale(Tokens.typeMaxScale('label'))
                      .fontFeature(Tokens.tabularNumerals)
                      .fontColor(Colors.secondary)
                  }
                  if (item.artifact) {
                    this.minutesArtifactBadge(item.artifact, this.minutesRefByNumber(parsed, item.artifact))
                  }
                }
                .width('100%')
              }
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .id('knowledge.minutes.' + prefix + '.' + String(idx))
          }, (item: MinutesStructuredItem, idx: number) => prefix + ':' + String(idx) + ':' + item.text + ':' + String(item.artifact || 0))
        }
        .width('100%')
        .alignItems(HorizontalAlign.Start)
        .padding(Tokens.spaceL)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.environment.dark))
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .id('knowledge.minutes.' + prefix)
    }
  }

  @Builder minutesOverviewCard(parsed: ParsedMinutesCitations) {
    if (parsed.overview) {
      Column({ space: Tokens.spaceM }) {
        Column({ space: Tokens.spaceS }) {
          if (parsed.overview.headline || parsed.title) {
            Text(parsed.overview.headline || parsed.title || '')
              .fontSize(Tokens.typeSize('cardTitle', this.listCompact()))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.environment.fontScale, this.listCompact()))
              .fontWeight(600)
              .fontColor(Colors.ink)
              .width('100%')
          }
          if (this.minutesFactsLine(parsed)) {
            Text(this.minutesFactsLine(parsed))
              .fontSize(Tokens.typeSize('caption', this.listCompact()))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
          }
          this.minutesMaterialsTrimmedNote(parsed.materialsTruncated)
          if (parsed.overview.conclusions.length > 0) {
            Column({ space: Tokens.spaceS }) {
              Row({ space: Tokens.spaceXs }) {
                SymbolGlyph($r('sys.symbol.lightbulb'))
                  .fontSize('15vp')
                  .fontColor([Colors.ai])
                  .accessibilityLevel('no')
                Text(tr('recording_minutes_conclusions'))
                  .fontSize(Tokens.typeSize('cardTitle', this.listCompact()))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontWeight(600)
                  .fontColor(Colors.ink)
              }
              .width('100%')
              .alignItems(VerticalAlign.Center)

              ForEach(parsed.overview.conclusions, (line: MinutesCitationLine, cIdx: number) => {
                Column({ space: Tokens.spaceXs }) {
                  this.minutesBoldLine(line.text, line.strong)
                  if (line.at !== undefined || line.artifact) {
                    Flex({
                      wrap: FlexWrap.Wrap,
                      alignItems: ItemAlign.Center,
                      alignContent: FlexAlign.Center,
                      space: { main: LengthMetrics.vp(6), cross: LengthMetrics.vp(4) }
                    }) {
                      if (line.at !== undefined) {
                        Text(formatOffsetClock(line.at))
                          .fontSize(Tokens.typeSize('label', this.listCompact()))
                          .minFontScale(Tokens.typeMinScale('label'))
                          .maxFontScale(Tokens.typeMaxScale('label'))
                          .fontFeature(Tokens.tabularNumerals)
                          .fontColor(Colors.secondary)
                      }
                      if (line.artifact) {
                        this.minutesArtifactBadge(line.artifact, this.minutesRefByNumber(parsed, line.artifact))
                      }
                    }
                    .width('100%')
                  }
                }
                .width('100%')
                .alignItems(HorizontalAlign.Start)
                .id('knowledge.minutes.conclusion.' + String(cIdx))
              }, (line: MinutesCitationLine, cIdx: number) => 'conc:' + String(cIdx) + ':' + line.text + ':' + String(line.artifact || 0))
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.aiWash)
            .borderRadius(Tokens.radiusCard)
          }
        }
        .width('100%')
        .alignItems(HorizontalAlign.Start)
        .padding(Tokens.spaceL)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.environment.dark))

        ForEach(parsed.overview.groups, (group: MinutesTopicGroup, gIdx: number) => {
          Column({ space: Tokens.spaceS }) {
            if (group.title) {
              PersonaSectionLabel({ text: group.title })
            }
            ForEach(group.topics, (topic: MinutesTopic, tIdx: number) => {
              Column({ space: Tokens.spaceS }) {
                Text(topic.title)
                  .fontSize(Tokens.typeSize('cardTitle', this.listCompact()))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontWeight(600)
                  .fontColor(Colors.ink)
                  .width('100%')
                ForEach(topic.bullets, (bullet: MinutesCitationLine, bIdx: number) => {
                  if (bIdx > 0) {
                    Divider().strokeWidth(Tokens.divider).color(Colors.divider)
                  }
                  Column({ space: Tokens.spaceXs }) {
                    this.minutesBoldLine(bullet.text, bullet.strong)
                    if (bullet.decision || bullet.who || bullet.at !== undefined || bullet.artifact) {
                      Flex({
                        wrap: FlexWrap.Wrap,
                        alignItems: ItemAlign.Center,
                        alignContent: FlexAlign.Center,
                        space: { main: LengthMetrics.vp(6), cross: LengthMetrics.vp(4) }
                      }) {
                        if (bullet.decision) {
                          PersonaStatusPill({ tone: 'unread', label: tr('recording_minutes_decision_badge') })
                        } else if (bullet.who) {
                          PersonaStatusPill({ tone: 'neutral', label: bullet.who })
                        }
                        if (bullet.at !== undefined) {
                          Text(formatOffsetClock(bullet.at))
                            .fontSize(Tokens.typeSize('label', this.listCompact()))
                            .minFontScale(Tokens.typeMinScale('label'))
                            .maxFontScale(Tokens.typeMaxScale('label'))
                            .fontFeature(Tokens.tabularNumerals)
                            .fontColor(Colors.secondary)
                        }
                        if (bullet.artifact) {
                          this.minutesArtifactBadge(bullet.artifact, this.minutesRefByNumber(parsed, bullet.artifact))
                        }
                      }
                      .width('100%')
                    }
                  }
                  .width('100%')
                  .alignItems(HorizontalAlign.Start)
                  .id('knowledge.minutes.bullet.' + String(gIdx) + '.' + String(tIdx) + '.' + String(bIdx))
                }, (bullet: MinutesCitationLine, bIdx: number) => 'b:' + String(gIdx) + ':' + String(tIdx) + ':' + String(bIdx) + ':' + bullet.text + ':' + String(bullet.artifact || 0))
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding(Tokens.spaceL)
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
              .shadow(PhoneStyle.cardElevation(this.environment.dark))
            }, (topic: MinutesTopic, tIdx: number) => this.topicRowKey(gIdx, tIdx, topic))
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
        }, (group: MinutesTopicGroup, gIdx: number) => 'g:' + String(gIdx) + ':' + group.title + ':' + String(group.topics.length))
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .id('knowledge.minutes.overview')
    }
  }

  @Builder minutesReferencesSection(references: MinutesReference[]) {
    if (references.length > 0) {
      Column({ space: Tokens.spaceS }) {
        Row({ space: Tokens.spaceS }) {
          SymbolGlyph(Symbols.document)
            .fontSize('15vp')
            .fontColor([Colors.link])
            .accessibilityLevel('no')
          Text(tr('recording_minutes_references'))
            .fontSize(Tokens.typeSize('cardTitle', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(600)
            .fontColor(Colors.ink)
            .layoutWeight(1)
          PersonaStatusPill({ tone: 'neutral', label: String(references.length) })
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)

        Column({ space: Tokens.spaceM }) {
          ForEach(references, (ref: MinutesReference, idx: number) => {
            if (idx > 0) {
              Divider().strokeWidth(Tokens.divider).color(Colors.divider)
            }
            Row({ space: Tokens.spaceS }) {
              if (this.listedArtifactByNumber(ref.n)) {
                Button({ type: ButtonType.Normal }) {
                  Text('[M' + String(ref.n) + ']')
                    .fontSize(Tokens.typeSize('label', this.listCompact()))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontFeature(Tokens.tabularNumerals)
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.link)
                }
                .buttonStyle(ButtonStyleMode.TEXTUAL)
                .backgroundColor(Color.Transparent)
                .padding(0)
                .constraintSize({ minHeight: Tokens.controlCompact })
                .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
                .accessibilityText(tr('recording_artifact_jump').replace('{title}', this.referenceTitle(ref)))
                .onClick(() => this.jumpToArtifact(ref.n))
              } else {
                Text('[M' + String(ref.n) + ']')
                  .fontSize(Tokens.typeSize('label', this.listCompact()))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontFeature(Tokens.tabularNumerals)
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.secondary)
              }

              Column({ space: Tokens.spaceXxs }) {
                if (safeArtifactHttpUrl(ref.url)) {
                  Button({ type: ButtonType.Normal }) {
                    Row({ space: Tokens.spaceXs }) {
                      Text(this.referenceTitle(ref))
                        .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                        .minFontScale(Tokens.typeMinScale('secondary'))
                        .maxFontScale(Tokens.typeMaxScale('secondary'))
                        .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.listCompact()))
                        .fontColor(Colors.link)
                        .layoutWeight(1)
                      SymbolGlyph($r('sys.symbol.arrow_up_right'))
                        .fontSize('12vp')
                        .fontColor([Colors.link])
                        .accessibilityLevel('no')
                    }
                    .width('100%')
                    .alignItems(VerticalAlign.Center)
                  }
                  .buttonStyle(ButtonStyleMode.TEXTUAL)
                  .backgroundColor(Color.Transparent)
                  .padding(0)
                  .width('100%')
                  .constraintSize({ minHeight: Tokens.controlCompact })
                  .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
                  .accessibilityText(this.referenceTitle(ref))
                  .onClick(() => {
                    const safe = safeArtifactHttpUrl(ref.url);
                    if (safe) {
                      Haptics.tap();
                      this.openSafeLink(safe);
                    }
                  })
                } else if (this.listedArtifactByNumber(ref.n)) {
                  Button({ type: ButtonType.Normal }) {
                    Text(this.referenceTitle(ref))
                      .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.listCompact()))
                      .fontColor(Colors.link)
                      .width('100%')
                  }
                  .buttonStyle(ButtonStyleMode.TEXTUAL)
                  .backgroundColor(Color.Transparent)
                  .padding(0)
                  .width('100%')
                  .constraintSize({ minHeight: Tokens.controlCompact })
                  .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
                  .accessibilityText(tr('recording_artifact_jump').replace('{title}', this.referenceTitle(ref)))
                  .onClick(() => this.jumpToArtifact(ref.n))
                } else {
                  Text(this.referenceTitle(ref))
                    .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.listCompact()))
                    .fontColor(Colors.ink)
                    .width('100%')
                }
                if (ref.sharer) {
                  Text(ref.sharer)
                    .fontSize(Tokens.typeSize('caption', this.listCompact()))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                }
                if (ref.unreadableReason) {
                  Text(tr('recording_artifact_unreadable').replace('{reason}', ref.unreadableReason))
                    .fontSize(Tokens.typeSize('caption', this.listCompact()))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.needs)
                }
              }
              .layoutWeight(1)
              .alignItems(HorizontalAlign.Start)
            }
            .width('100%')
            .alignItems(VerticalAlign.Top)
            .id('knowledge.minutes.reference.' + String(ref.n))
          }, (ref: MinutesReference) => String(ref.n) + ':' + (ref.title || '') + ':' + (ref.url || '') + ':' + (ref.sharer || '') + ':' + (ref.unreadableReason || ''))
        }
        .width('100%')
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .padding(Tokens.spaceL)
      .backgroundColor(Colors.surface)
      .borderRadius(PhoneStyle.cardRadius)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .id('knowledge.minutes.references')
    }
  }

  @Builder recordingArtifactRow(artifact: RecordingArtifact) {
    Row({ space: Tokens.spaceM }) {
      if (artifact.hasImage) {
        if (this.resolvedArtifactThumb(this.activeRecordingId(), artifact)) {
          Button({ type: ButtonType.Normal }) {
            Image(this.resolvedArtifactThumb(this.activeRecordingId(), artifact)!)
              .width(64)
              .height(64)
              .objectFit(ImageFit.Cover)
              .borderRadius(Tokens.radiusControl)
          }
          .buttonStyle(ButtonStyleMode.TEXTUAL)
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusControl)
          .padding(0)
          .constraintSize({ minWidth: 64, minHeight: 64 })
          .accessibilityText(tr('recording_artifact_open_image').replace('{n}', String(artifact.n)))
          .onClick(() => {
            void this.openArtifactImagePreview(this.activeRecordingId(), artifact);
          })
          .id('knowledge.recording.artifact.image.' + String(artifact.n))
        } else {
          Stack({ alignContent: Alignment.Center }) {
            if (this.isArtifactThumbFailed(this.activeRecordingId(), artifact)) {
              SymbolGlyph($r('sys.symbol.picture'))
                .fontSize('20vp')
                .fontColor([Colors.secondary])
                .accessibilityLevel('no')
            } else {
              LoadingProgress()
                .width(20)
                .height(20)
                .color(Colors.link)
            }
          }
          .width(64)
          .height(64)
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusControl)
          .onAppear(() => {
            void this.ensureArtifactThumb(this.activeRecordingId(), artifact);
          })
        }
      } else {
        Stack({ alignContent: Alignment.Center }) {
          SymbolGlyph(this.artifactKindGlyph(artifact.kind))
            .fontSize('18vp')
            .fontColor([Colors.link])
            .accessibilityLevel('no')
        }
        .width(40)
        .height(40)
        .backgroundColor(Colors.control)
        .borderRadius(Tokens.radiusControl)
        .flexShrink(0)
      }

      Column({ space: Tokens.spaceXs }) {
        if (safeArtifactHttpUrl(artifact.url)) {
          Button({ type: ButtonType.Normal }) {
            Row({ space: Tokens.spaceXs }) {
              Text(this.artifactTitle(artifact))
                .fontSize(Tokens.typeSize('cardTitle', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.environment.fontScale, this.listCompact()))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.link)
                .layoutWeight(1)
              SymbolGlyph($r('sys.symbol.arrow_up_right'))
                .fontSize('13vp')
                .fontColor([Colors.link])
                .accessibilityLevel('no')
            }
            .width('100%')
            .alignItems(VerticalAlign.Center)
          }
          .buttonStyle(ButtonStyleMode.TEXTUAL)
          .backgroundColor(Color.Transparent)
          .padding(0)
          .width('100%')
          .constraintSize({ minHeight: Tokens.controlCompact })
          .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
          .accessibilityText(this.artifactTitle(artifact))
          .onClick(() => {
            const safe = safeArtifactHttpUrl(artifact.url);
            if (safe) {
              Haptics.tap();
              this.openSafeLink(safe);
            }
          })
          .id('knowledge.recording.artifact.link.' + String(artifact.n))
        } else {
          Text(this.artifactTitle(artifact))
            .fontSize(Tokens.typeSize('cardTitle', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.environment.fontScale, this.listCompact()))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .width('100%')
        }

        Flex({
          wrap: FlexWrap.Wrap,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(6), cross: LengthMetrics.vp(4) }
        }) {
          Text(formatOffsetClock(artifact.at))
            .fontSize(Tokens.typeSize('label', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary)
          if (artifact.sharer) {
            Text(artifact.sharer)
              .fontSize(Tokens.typeSize('label', this.listCompact()))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.secondary)
              .maxLines(1)
          }
          PersonaStatusPill({ tone: 'neutral', label: tr(recordingArtifactSourceKey(artifact.source)) })
          if (artifact.cited) {
            PersonaStatusPill({
              tone: 'ai',
              label: tr('recording_artifact_cited'),
              identity: 'knowledge.recording.artifact.cited.' + String(artifact.n)
            })
          }
        }
        .width('100%')

        if (artifact.caption) {
          Text(artifact.caption)
            .fontSize(Tokens.typeSize('secondary', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.listCompact()))
            .fontColor(Colors.ink)
            .copyOption(CopyOptions.LocalDevice)
            .width('100%')
        }
        if (artifact.note) {
          Row({ space: Tokens.spaceXs }) {
            PhoneOutlineIcon({ name: 'sparkles', iconScale: 0.9, color: Colors.ai })
            Text(artifact.note)
              .fontSize(Tokens.typeSize('secondary', this.listCompact()))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.listCompact()))
              .fontColor(Colors.secondary)
              .copyOption(CopyOptions.LocalDevice)
              .layoutWeight(1)
          }
          .width('100%')
          .alignItems(VerticalAlign.Top)
        }
        if (!artifact.content && !artifact.hasImage && artifact.unreadableReason) {
          Row({ space: Tokens.spaceXs }) {
            SymbolGlyph($r('sys.symbol.exclamationmark_triangle_fill'))
              .fontSize('13vp')
              .fontColor([Colors.needs])
              .accessibilityLevel('no')
            Text(tr('recording_artifact_unreadable').replace('{reason}', artifact.unreadableReason))
              .fontSize(Tokens.typeSize('caption', this.listCompact()))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .lineHeight(Tokens.typeLineHeightVp('caption', this.environment.fontScale, this.listCompact()))
              .fontColor(Colors.needs)
              .layoutWeight(1)
          }
          .width('100%')
          .alignItems(VerticalAlign.Top)
          .id('knowledge.recording.artifact.unreadable.' + String(artifact.n))
        }
        if (artifact.content) {
          Button({ type: ButtonType.Normal }) {
            Row({ space: Tokens.spaceXs }) {
              Text(tr('recording_artifact_excerpt'))
                .fontSize(Tokens.typeSize('caption', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.link)
              SymbolGlyph(this.expandedArtifactExcerpts.includes(artifact.n) ? Symbols.up : Symbols.down)
                .fontSize('12vp')
                .fontColor([Colors.link])
                .accessibilityLevel('no')
            }
            .alignItems(VerticalAlign.Center)
          }
          .buttonStyle(ButtonStyleMode.TEXTUAL)
          .backgroundColor(Color.Transparent)
          .padding(0)
          .constraintSize({ minHeight: Tokens.controlCompact })
          .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
          .accessibilityText(tr('recording_artifact_excerpt'))
          .accessibilityDescription(tr(this.expandedArtifactExcerpts.includes(artifact.n) ? 'control_expanded' : 'control_collapsed'))
          .onClick(() => this.toggleArtifactExcerpt(artifact.n))
          .id('knowledge.recording.artifact.excerpt.toggle.' + String(artifact.n))

          if (this.expandedArtifactExcerpts.includes(artifact.n)) {
            Text(artifact.content)
              .fontSize(Tokens.typeSize('secondary', this.listCompact()))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.listCompact()))
              .fontColor(Colors.ink)
              .copyOption(CopyOptions.LocalDevice)
              .width('100%')
              .padding(Tokens.spaceM)
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
              .id('knowledge.recording.artifact.excerpt.' + String(artifact.n))
          }
        }
      }
      .layoutWeight(1)
      .alignItems(HorizontalAlign.Start)
    }
    .width('100%')
    .padding(Tokens.spaceL)
    .alignItems(VerticalAlign.Top)
    .backgroundColor(this.litArtifact === artifact.n ? Colors.accentWell : Color.Transparent)
    .animation(Motion.state(this.environment.reduceMotion))
    .id('knowledge.recording.artifact.' + String(artifact.n))
  }

  @Builder recordingArtifactsSection() {
    if (this.activeRecordingArtifacts().length > 0) {
      Column({ space: Tokens.spaceS }) {
        PersonaSectionLabel({
          text: tr('recording_artifacts_title'),
          trailing: String(this.activeRecordingArtifacts().length)
        })
        Column({ space: 0 }) {
          ForEach(
            this.activeRecordingArtifacts(),
            (artifact: RecordingArtifact, idx: number) => {
              if (idx > 0) {
                Divider().strokeWidth(Tokens.divider).color(Colors.divider)
              }
              this.recordingArtifactRow(artifact)
            },
            (artifact: RecordingArtifact) => this.artifactRowKey(artifact)
          )
        }
        .width('100%')
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.environment.dark))
        .clip(true)

        if (this.activeRecordingMeta()?.isTrimmed) {
          Text(tr('recording_artifacts_trimmed'))
            .fontSize(Tokens.typeSize('caption', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.environment.fontScale, this.listCompact()))
            .fontColor(Colors.secondary)
            .width('100%')
            .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .id('knowledge.recording.artifacts')
    }
  }

  @Builder recordingSection(detail: Binding<Record<string, Object>>) {
    Column({ space: Tokens.spaceM }) {
      if (this.hasAnyMinutesContent(detail.value)) {
        Row({ space: Tokens.spaceS }) {
          PersonaSectionLabel({ text: tr('knowledge_minutes') })
            .layoutWeight(1)
            .id('knowledge.recording.minutes')
          if (Wire.text(Wire.object(detail.value, 'minutes'), 'markdown')) {
            Button({ type: ButtonType.Capsule }) {
              Row({ space: Tokens.spaceXs }) {
                SymbolGlyph($r('sys.symbol.speaker_wave_2'))
                  .fontSize('14vp')
                  .fontColor([this.readAloud.active && this.readAloud.activeArticleId === ('minutes:' + (this.row?.id || 'rec')) ? Colors.onAction : Colors.ink])
                Text(tr(this.readAloud.active && this.readAloud.activeArticleId === ('minutes:' + (this.row?.id || 'rec')) ? 'read_aloud_stop' : 'read_aloud'))
                  .fontSize(Tokens.typeCaption)
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(this.readAloud.active && this.readAloud.activeArticleId === ('minutes:' + (this.row?.id || 'rec')) ? Colors.onAction : Colors.ink)
                  .maxLines(1)
              }
            }
            .constraintSize({ minHeight: Tokens.controlCompact })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(this.readAloud.active && this.readAloud.activeArticleId === ('minutes:' + (this.row?.id || 'rec')) ? Colors.action : Colors.control)
            .responseRegion(ButtonStyles.touchRegion(Tokens.controlBar))
            .accessibilityText(tr('read_aloud'))
            .onClick(() => {
              const articleId = 'minutes:' + (this.row?.id || 'rec');
              if (this.readAloud.active && this.readAloud.activeArticleId === articleId) {
                void this.readAloud.stop();
                return;
              }
              const md = Wire.text(Wire.object(detail.value, 'minutes'), 'markdown');
              const title = this.row?.title || tr('knowledge_minutes');
              const ctx = this.getUIContext().getHostContext() as common.Context | undefined;
              void this.readAloud.speak(ctx, md, title, articleId);
            })
            .id('knowledge.recording.read_aloud')
          }
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)
        if ((this.kbDetailShareMarkdown().length > 0 && !this.model.demo) || !!this.matchedKbReview()) {
          Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
            if (this.kbDetailShareMarkdown().length > 0 && !this.model.demo) {
              Button({ type: ButtonType.Capsule }) {
                Row({ space: Tokens.spaceXs }) {
                  SymbolGlyph($r('sys.symbol.share')).fontSize('14vp').fontColor([Colors.link]).accessibilityLevel('no')
                  Text(tr('review_center_action_share'))
                    .fontSize(Tokens.typeCaption)
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.link)
                    .maxLines(1)
                }
              }
              .constraintSize({ minHeight: Tokens.controlCompact })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
              .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
              .accessibilityText(tr('review_center_action_share'))
              .onClick(() => this.openKbShareSheet())
              .id('knowledge.recording.share_review')
            }
            if (this.matchedKbReview()) {
              Button({ type: ButtonType.Capsule }) {
                Row({ space: Tokens.spaceXs }) {
                  SymbolGlyph($r('sys.symbol.text_bubble_left_2')).fontSize('14vp').fontColor([Colors.link]).accessibilityLevel('no')
                  Text(tr('review_center_manage_reviews'))
                    .fontSize(Tokens.typeCaption)
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.link)
                    .maxLines(1)
                }
              }
              .constraintSize({ minHeight: Tokens.controlCompact })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .margin({ bottom: Tokens.spaceXs })
              .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
              .accessibilityText(tr('review_center_manage_reviews'))
              .onClick(() => {
                this.reviewTargetId = this.matchedKbReview()?.id || '';
                this.reviewCenterOpen = true;
              })
              .id('knowledge.recording.manage_review')
            }
          }.width('100%')
        }
        this.minutesFailureBanner(detail.value, this.hasAnyMinutesContent(detail.value))
        if (this.minutesParsed(detail.value).overview) {
          this.minutesOverviewCard(this.minutesParsed(detail.value))
          this.minutesDebatesSection(detail.value)
        } else {
          this.minutesMaterialsTrimmedNote(this.minutesParsed(detail.value).materialsTruncated)
          if (this.hasStructuredMinutesCards(this.minutesParsed(detail.value))) {
            this.minutesStructuredItemList(tr('recording_minutes_points'), this.minutesParsed(detail.value).points, this.minutesParsed(detail.value), 'points')
            this.minutesStructuredItemList(tr('recording_minutes_decisions'), this.minutesParsed(detail.value).decisions, this.minutesParsed(detail.value), 'decisions')
            this.minutesDebatesSection(detail.value)
          } else {
            if (Wire.text(Wire.object(detail.value, 'minutes'), 'markdown')) {
              Column({ space: Tokens.spaceS }) {
                MarkdownText({ text: Wire.text(Wire.object(detail.value, 'minutes'), 'markdown'), chatReply: true, onLink: (url: string) => this.openSafeLink(url) })
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding(Tokens.spaceL)
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
              .shadow(PhoneStyle.cardElevation(this.environment.dark))
            }
            this.minutesDebatesSection(detail.value)
          }
        }
        if (Wire.rows(Wire.object(detail.value, 'minutes'), 'actions').length > 0) {
          Column({ space: Tokens.spaceS }) {
            PersonaSectionLabel({
              text: tr('todos'),
              trailing: String(Wire.rows(Wire.object(detail.value, 'minutes'), 'actions').length)
            })
            Column({ space: Tokens.spaceS }) {
              ForEach(Wire.rows(Wire.object(detail.value, 'minutes'), 'actions'), (action: Record<string, Object>) => {
                Column({ space: Tokens.spaceXs }) {
                  Row({ space: Tokens.gap }) {
                    Toggle({ type: ToggleType.Checkbox, isOn: this.selectedActions.includes(Wire.text(action, 'id')) }).onChange(() => this.toggleAction(Wire.text(action, 'id')))
                    Text(Wire.text(action, 'what') || Wire.text(action, 'text')).fontSize(Tokens.typeSize('secondary', this.listCompact()))
                      .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
                      .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.listCompact()))
                      .layoutWeight(1)
                  }.width('100%')
                  if (parsePositiveArtifactRef(action)) {
                    this.minutesArtifactBadge(parsePositiveArtifactRef(action)!, this.minutesRefByNumber(this.minutesParsed(detail.value), parsePositiveArtifactRef(action)!))
                  }
                }
                .width('100%')
                .alignItems(HorizontalAlign.Start)
                .id('knowledge.minutes.action.' + Wire.text(action, 'id'))
              }, (action: Record<string, Object>, index: number) => String(index) + ':' + Wire.text(action, 'id') + ':' + Wire.text(action, 'what') + ':' + Wire.text(action, 'text') + ':' + String(parsePositiveArtifactRef(action) || 0))
              if (this.selectedActions.length) {
                Button({ type: ButtonType.Capsule }) {
                  Row({ space: Tokens.spaceXs }) {
                    SymbolGlyph(IconActions.symbol('knowledge_minutes_add_todos'))
                      .fontSize('14vp')
                      .fontColor([Colors.link])
                    Text(tr('knowledge_minutes_add_todos'))
                      .fontSize(Tokens.typeSize('caption', this.listCompact()))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.link)
                      .maxLines(1)
                      .textOverflow({ overflow: TextOverflow.Ellipsis })
                      .flexShrink(1)
                  }
                }
                .constraintSize({ minHeight: Tokens.controlCompact })
                .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(Colors.control)
                .accessibilityText(tr('knowledge_minutes_add_todos'))
                .onClick(() => this.confirmAddTodos())
              }
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .padding(Tokens.spaceL)
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: PhoneStyle.cardRadius })
            .shadow(PhoneStyle.cardElevation(this.environment.dark))
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
        }
        if (this.minutesParsed(detail.value).open.length > 0) {
          this.minutesStructuredItemList(tr('recording_minutes_open'), this.minutesParsed(detail.value).open, this.minutesParsed(detail.value), 'open')
        }
        this.minutesReferencesSection(this.minutesParsed(detail.value).references)
      } else if (this.isMinutesFailed(detail.value)) {
        PersonaSectionLabel({ text: tr('knowledge_minutes') })
        this.minutesFailureBanner(detail.value, false)
      } else if (this.minutesWaitLine(detail.value).line !== 'none') {
        PersonaSectionLabel({ text: tr('knowledge_minutes') })
        Row({ space: Tokens.gap }) {
          LoadingProgress().width(16).height(16).color(Colors.link)
          Text(this.minutesWaitText(this.minutesWaitLine(detail.value)))
            .fontSize(Tokens.typeSize('secondary', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary)
            .layoutWeight(1)
        }.width('100%').alignItems(VerticalAlign.Center).id('knowledge.minutes.wait')
      }
      if (!this.isRecordingTrimmed(detail.value)) {
        Button({ type: ButtonType.Capsule }) {
          Row({ space: Tokens.spaceXs }) {
            SymbolGlyph(IconActions.symbol('knowledge_minutes_make'))
              .fontSize('14vp')
              .fontColor([Colors.link])
            Text(tr(this.hasAnyMinutesContent(detail.value) || this.isMinutesFailed(detail.value) ? 'recording_minutes_regenerate' : 'knowledge_minutes_make'))
              .fontSize(Tokens.typeSize('caption', this.listCompact()))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.link)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .flexShrink(1)
          }
        }
        .constraintSize({ minHeight: Tokens.controlCompact })
        .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .backgroundColor(Colors.control)
        .accessibilityText(tr(this.hasAnyMinutesContent(detail.value) || this.isMinutesFailed(detail.value) ? 'recording_minutes_regenerate' : 'knowledge_minutes_make'))
        .enabled(!this.workspace.busy && this.workspace.writeState !== 'pending' && this.workspace.writeState !== 'unknown' && this.workspace.minutesState() !== 'pending')
        .onClick(() => this.workspace.makeMinutes())
        .id('knowledge.minutes.make')
      }
      if (this.phoneRecordingDetail) {
        this.recordingArtifactsSection()
      }
      if (this.transcriptView(detail.value).rows.length > 0 || this.transcriptView(detail.value).trimmedAt || Wire.rows(detail.value, 'segments').length) {
        Column({ space: Tokens.spaceS }) {
          Row({ space: Tokens.spaceS }) {
            PersonaSectionLabel({
              text: this.transcriptView(detail.value).segmentCount > 0
                ? tr('knowledge_transcript') + ' · ' + String(this.transcriptView(detail.value).segmentCount)
                : tr('knowledge_transcript')
            }).layoutWeight(1)

            if (this.transcriptView(detail.value).rows.length > 0) {
              Button(tr(this.transcriptReviewOpen ? 'close' : 'recording_transcript_review'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .fontSize(Tokens.typeSize('caption', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .backgroundColor(this.transcriptReviewOpen ? Colors.accentWell : Colors.control)
                .fontColor(this.transcriptReviewOpen ? Colors.link : Colors.ink)
                .onClick(() => {
                  Haptics.tap();
                  this.transcriptReviewOpen = !this.transcriptReviewOpen;
                  if (!this.transcriptReviewOpen) {
                    this.transcriptSearchQuery = '';
                    this.transcriptSelectedId = '';
                    this.transcriptBookmarksOnly = false;
                  }
                })
                .id('knowledge.recording.review_toggle')
            }
          }
          .width('100%')
          .alignItems(VerticalAlign.Center)

          if (this.transcriptReviewOpen && this.transcriptView(detail.value).rows.length > 0) {
            Column({ space: Tokens.spaceS }) {
              Row({ space: Tokens.spaceXs }) {
                TextInput({ text: this.transcriptSearchQuery, placeholder: tr('recording_transcript_find') })
                  .layoutWeight(1)
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.ink)
                  .backgroundColor(Colors.control)
                  .borderRadius(Tokens.radiusControl)
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .onChange((value: string) => {
                    this.transcriptSearchQuery = value;
                    this.transcriptSelectedId = '';
                  })
                  .id('knowledge.recording.search')

                Button({ type: ButtonType.Normal }) {
                  SymbolGlyph($r('sys.symbol.chevron_left'))
                    .fontSize('16vp')
                    .fontColor([this.transcriptMatches(detail.value).length > 0 ? Colors.ink : Colors.tertiary])
                }
                .buttonStyle(ButtonStyleMode.TEXTUAL)
                .width(Tokens.controlBar)
                .height(Tokens.controlBar)
                .backgroundColor(Colors.control)
                .borderRadius(Tokens.radiusControl)
                .enabled(this.transcriptMatches(detail.value).length > 0)
                .accessibilityText(tr('recording_transcript_previous'))
                .onClick(() => this.jumpTranscriptMatch(this.transcriptMatches(detail.value), -1))
                .id('knowledge.recording.prev')

                Button({ type: ButtonType.Normal }) {
                  SymbolGlyph($r('sys.symbol.chevron_right'))
                    .fontSize('16vp')
                    .fontColor([this.transcriptMatches(detail.value).length > 0 ? Colors.ink : Colors.tertiary])
                }
                .buttonStyle(ButtonStyleMode.TEXTUAL)
                .width(Tokens.controlBar)
                .height(Tokens.controlBar)
                .backgroundColor(Colors.control)
                .borderRadius(Tokens.radiusControl)
                .enabled(this.transcriptMatches(detail.value).length > 0)
                .accessibilityText(tr('recording_transcript_next'))
                .onClick(() => this.jumpTranscriptMatch(this.transcriptMatches(detail.value), 1))
                .id('knowledge.recording.next')
              }
              .width('100%')

              Row({ space: Tokens.spaceS }) {
                if (this.transcriptView(detail.value).hasBookmarks) {
                  Button(tr('recording_transcript_bookmarks'), { type: ButtonType.Capsule })
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                    .fontSize(Tokens.typeCaption)
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
                    .fontWeight(FontWeight.Medium)
                    .backgroundColor(this.transcriptBookmarksOnly ? Colors.accentWell : Colors.control)
                    .fontColor(this.transcriptBookmarksOnly ? Colors.link : Colors.ink)
                    .onClick(() => {
                      Haptics.tap();
                      this.transcriptBookmarksOnly = !this.transcriptBookmarksOnly;
                      this.transcriptSelectedId = '';
                    })
                    .id('knowledge.recording.bookmarks')
                }

                Button(tr('recording_transcript_copy'), { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .fontSize(Tokens.typeCaption)
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
                  .fontWeight(FontWeight.Medium)
                  .backgroundColor(Colors.control)
                  .fontColor(Colors.link)
                  .onClick(() => this.copyRetainedTranscript(this.transcriptView(detail.value).rows))
                  .id('knowledge.recording.copy')

                Blank().layoutWeight(1)

                if (this.transcriptSearchQuery.trim()) {
                  Text(
                    this.transcriptMatches(detail.value).length === 0
                      ? tr('recording_transcript_no_matches')
                      : this.transcriptSelectedId
                        ? String(Math.max(1, this.transcriptMatches(detail.value).findIndex((m: TranscriptRow) => m.id === this.transcriptSelectedId) + 1)) +
                          ' / ' + String(this.transcriptMatches(detail.value).length)
                        : String(this.transcriptMatches(detail.value).length) + ' ' + tr('recording_transcript_matches')
                  )
                    .fontSize(Tokens.typeSize('label', this.listCompact()))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontFeature(Tokens.tabularNumerals)
                    .fontColor(Colors.secondary)
                    .id('knowledge.recording.match_count')
                }
              }
              .width('100%')
              .alignItems(VerticalAlign.Center)
            }
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.surface)
            .borderRadius(Tokens.radiusCard)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: Tokens.radiusCard })
            .id('knowledge.recording.review_bar')
          }

          if (this.transcriptView(detail.value).trimmedAt || this.transcriptView(detail.value).rows.length === 0) {
            Text(tr(this.transcriptView(detail.value).trimmedAt ? 'recording_transcript_expired' : 'recording_transcript_empty'))
              .fontSize(Tokens.typeSize('caption', this.listCompact()))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
              .id('knowledge.recording.transcript_notice')
          }

          ForEach(this.transcriptRowsShown(this.transcriptView(detail.value)), (line: TranscriptRow, index: number) => {
            Row({ space: Tokens.spaceS }) {
              Text(line.clock)
                .fontSize(Tokens.typeSize('label', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .fontColor(line.bookmark ? Colors.link : Colors.secondary)
                .fontWeight(line.bookmark ? FontWeight.Medium : FontWeight.Normal)
                .fontFeature(Tokens.tabularNumerals)
                .constraintSize({ minWidth: 56 })
              Text() {
                if (this.transcriptReviewOpen && this.transcriptSearchQuery.trim()) {
                  ForEach(
                    splitTranscriptMatchParts(transcriptRowDisplayText(line, tr('recording_bookmark')), this.transcriptSearchQuery),
                    (part: TranscriptMatchPart, _partIdx: number) => {
                      if (part.hit) {
                        Span(part.text)
                          .fontWeight(FontWeight.Bold)
                          .fontColor(Colors.link)
                      } else {
                        Span(part.text)
                      }
                    },
                    (part: TranscriptMatchPart, partIdx: number) => String(partIdx) + ':' + (part.hit ? '1' : '0') + ':' + part.text
                  )
                } else {
                  Span(transcriptRowDisplayText(line, tr('recording_bookmark')))
                }
              }
                .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.listCompact()))
                .fontColor(line.bookmark ? Colors.link : Colors.ink)
                .layoutWeight(1)
            }
            .width('100%')
            .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
            .borderRadius(Tokens.radiusControl)
            .backgroundColor(
              this.transcriptReviewOpen && this.transcriptSelectedId === line.id
                ? Colors.accentWell
                : this.transcriptReviewOpen && this.transcriptSearchQuery.trim() &&
                    this.transcriptMatches(detail.value).some((m: TranscriptRow) => m.id === line.id)
                  ? Colors.aiWash
                  : Color.Transparent
            )
            .alignItems(VerticalAlign.Top)
            .id('knowledge.transcript.' + String(index))
          }, (line: TranscriptRow, index: number) => String(index) + ':' + line.id + ':' + line.clock + ':' + line.speaker + ':' + String(line.bookmark) + ':' + line.text)
        }
        .width('100%')
        .alignItems(HorizontalAlign.Start)
        .margin({ top: Tokens.spaceS })
      } else if (Wire.text(detail.value, 'recent')) Text(Wire.text(detail.value, 'recent'))
        .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).width('100%')
    }.width('100%').alignItems(HorizontalAlign.Start).id('knowledge.recording.transcript')
  }

  private importedMeeting(): ResourceRow | undefined {
    const selected = this.workspace.selected;
    const merged = Wire.object(selected.data(),'imported_meeting');
    const data = Wire.text(merged,'id') ? merged : Wire.object(Wire.object(this.workspace.detail,'meta'),'imported_meeting');
    if (!Wire.text(data,'id')) return undefined;
    const row = ResourceRow.from(data,'knowledge');
    row.path = 'meetings'; row.group = selected.group; row.manager = selected.manager;
    if (!row.title || row.title === row.id) row.title = tr('knowledge_kind_meetings');
    return row;
  }
  private directoryOptions(): SelectOption[] { return this.workspace.directoryTargets.map((target: KnowledgeDirectory): SelectOption => ({ value: target.label })); }
  private openRelated(item: Record<string, Object>): void { const target = ResourceRow.from(item, 'knowledge'); target.path = Wire.text(item, 'kind'); target.manager = this.workspace.selected.manager; this.onOpenResource(target); }
  private async loadMoment(id: string): Promise<void> { this.momentText = await this.workspace.openMoment(id).catch(() => ''); }

  build() {
    Stack({ alignContent: Alignment.TopStart }) {
      if (this.row && this.workspace.selected.id && this.workspace.selected.path==='recordings') this.recordingDetail();
      else if (this.row && this.workspace.selected.id) this.detailContent();
      else this.listContent();
      Column().width(0).height(0).bindSheet($$this.reviewShareOpen, this.kbShareReviewSheetBuilder(), {
        height: SheetSize.LARGE,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground,
        onDisappear: () => {
          this.reviewShareOpen = false;
        }
      })
      Column().width(0).height(0).bindSheet($$this.reviewCenterOpen, this.kbReviewCenterSheetBuilder(), {
        height: SheetSize.LARGE,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground,
        onDisappear: () => {
          this.reviewCenterOpen = false;
        }
      })
    }.width('100%').height('100%')
  }
}
