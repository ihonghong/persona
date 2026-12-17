import { Colors } from '../design/Colors';
import { PersonaSheetHeader } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { AllChatActions, ChatActionTarget, ChatDirection } from '../models/AllChatActions';
import { sidebarConversationTitle } from '../models/AssistantRecentChats';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

type DirectionMode = 'standalone' | 'filed' | 'direction';

/**
 * Unified 3-state Direction membership sheet shown when `conversation_pins_orthogonal`
 * is active (Standalone chat / File under a direction / Standalone direction).
 */
@ComponentV2
export struct DirectionMembershipSheet {
  @Require @Param actions: AllChatActions;
  @Require @Param target: ChatActionTarget;
  @Event onClose: () => void = (): void => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private mode: DirectionMode = 'standalone';
  @Local private query: string = '';
  @Local private confirmingEnd: boolean = false;
  @Local private busy: boolean = false;

  aboutToAppear(): void {
    this.confirmingEnd = false;
    this.query = '';
    if (this.actions.isDirection(this.target)) {
      this.mode = 'direction';
    } else if (this.actions.filedDirectionId(this.target)) {
      this.mode = 'filed';
    } else {
      this.mode = 'standalone';
    }
  }

  private titleText(): string {
    const row = this.actions.row(this.target);
    return row ? sidebarConversationTitle(row, tr) : this.target.session;
  }

  private currentFiledId(): string {
    return this.actions.filedDirectionId(this.target);
  }

  private availableDirections(): ChatDirection[] {
    const all = this.actions.choices(this.target);
    const q = this.query.trim().toLowerCase();
    if (!q) return all;
    return all.filter((item: ChatDirection) =>
      (item.name || tr('phone_new_chat_title')).toLowerCase().includes(q)
    );
  }

  private selectStandalone(): void {
    if (this.busy) return;
    this.mode = 'standalone';
    if (!this.currentFiledId()) return;
    Haptics.selection();
    this.busy = true;
    this.actions.file(this.target, undefined).finally(() => {
      this.busy = false;
      this.onClose();
    });
  }

  private selectFiled(choice: ChatDirection): void {
    if (this.busy || choice.id === this.currentFiledId()) return;
    Haptics.selection();
    this.busy = true;
    this.actions.file(this.target, choice).finally(() => {
      this.busy = false;
      this.onClose();
    });
  }

  private cancel(): void {
    Haptics.tap();
    if (this.actions.isDirection(this.target)) {
      this.confirmingEnd = false;
    } else {
      this.mode = this.currentFiledId() ? 'filed' : 'standalone';
    }
  }

  private confirm(): void {
    if (this.busy) return;
    Haptics.selection();
    this.busy = true;
    if (this.actions.isDirection(this.target)) {
      this.actions.endDirection(this.target).finally(() => {
        this.busy = false;
        this.onClose();
      });
    } else {
      this.actions.makeDirection(this.target).finally(() => {
        this.busy = false;
        this.onClose();
      });
    }
  }

  build() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr('phone_chat_direction_title'),
        subtitle: this.titleText(),
        closeIdentity: 'direction.membership.close',
        showDivider: true,
        onClose: () => this.onClose()
      })

      Scroll() {
        Column({ space: Tokens.spaceM }) {
          if (this.actions.isDirection(this.target)) {
            Column({ space: Tokens.spaceS }) {
              Row({ space: Tokens.spaceS }) {
                SymbolGlyph($r('sys.symbol.compass'))
                  .fontSize('18vp')
                  .fontColor([Colors.link])
                  .accessibilityLevel('no')
                Column({ space: Tokens.spaceXxs }) {
                  Text(tr('phone_chat_direction_active_title'))
                    .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.ink)
                  Text(tr('phone_chat_direction_active_desc'))
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.secondary)
                }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              }.width('100%').alignItems(VerticalAlign.Top)

              Row({ space: Tokens.spaceS }) {
                Radio({ value: 'active', group: 'direction-active-membership' })
                  .checked(!this.confirmingEnd)
                  .enabled(!this.busy)
                  .onChange((checked: boolean) => { if (checked) this.confirmingEnd = false; })
                  .id('direction.membership.keep')
                Text(tr('phone_chat_direction_active_title'))
                  .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                  .layoutWeight(1)
              }.width('100%').constraintSize({ minHeight: Tokens.touch }).alignItems(VerticalAlign.Center)

              Row({ space: Tokens.spaceS }) {
                Radio({ value: 'end', group: 'direction-active-membership' })
                  .checked(this.confirmingEnd)
                  .enabled(!this.busy)
                  .onChange((checked: boolean) => { if (checked) this.confirmingEnd = true; })
                  .id('direction.membership.end_choice')
                Text(tr('phone_chat_end_direction'))
                  .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.danger)
                  .layoutWeight(1)
              }.width('100%').constraintSize({ minHeight: Tokens.touch }).alignItems(VerticalAlign.Center)

              if (this.confirmingEnd) {
                Column({ space: Tokens.spaceS }) {
                  Text(tr('phone_chat_direction_end_confirm'))
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.secondary)
                    .width('100%')
                  Row({ space: Tokens.spaceS }) {
                    Button(tr('cancel'), { type: ButtonType.Capsule })
                      .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                      .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                      .layoutWeight(1)
                      .constraintSize({ minHeight: Tokens.touch })
                      .backgroundColor(Colors.control)
                      .fontColor(Colors.ink)
                      .enabled(!this.busy)
                      .onClick(() => this.cancel())
                      .id('direction.membership.cancel')
                    Button(tr('phone_chat_end_direction'), { type: ButtonType.Capsule })
                      .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                      .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                      .layoutWeight(1)
                      .constraintSize({ minHeight: Tokens.touch })
                      .backgroundColor(Colors.danger)
                      .fontColor(Colors.onAction)
                      .enabled(!this.busy)
                      .onClick(() => this.confirm())
                      .id('direction.membership.confirm_end')
                  }.width('100%')
                }
                .width('100%')
                .padding(Tokens.spaceM)
                .backgroundColor(Colors.control)
                .borderRadius(PhoneStyle.cardRadius)
              }
            }
            .width('100%')
            .padding(Tokens.spaceL)
            .backgroundColor(Colors.sheetCard)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          } else {
            Column({ space: Tokens.spaceS }) {
              Row({ space: Tokens.spaceS }) {
                Radio({ value: 'standalone', group: 'direction-membership' })
                  .checked(this.mode === 'standalone')
                  .enabled(!this.busy)
                  .onChange((checked: boolean) => { if (checked) this.selectStandalone(); })
                  .id('direction.membership.standalone')
                Column({ space: Tokens.spaceXxs }) {
                  Text(tr('phone_chat_direction_standalone'))
                    .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.ink)
                  Text(tr('phone_chat_direction_standalone_desc'))
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.secondary)
                }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              }.width('100%').constraintSize({ minHeight: Tokens.touch }).alignItems(VerticalAlign.Top)

              Divider().strokeWidth(Tokens.divider).color(Colors.divider)

              Row({ space: Tokens.spaceS }) {
                Radio({ value: 'filed', group: 'direction-membership' })
                  .checked(this.mode === 'filed')
                  .enabled(!this.busy && this.actions.choices(this.target).length > 0)
                  .onChange((checked: boolean) => { if (checked) this.mode = 'filed'; })
                  .id('direction.membership.filed')
                Column({ space: Tokens.spaceXxs }) {
                  Text(tr('phone_chat_direction_file_under'))
                    .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(this.actions.choices(this.target).length > 0 ? Colors.ink : Colors.secondary)
                  Text(tr('phone_chat_direction_file_under_desc'))
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.secondary)
                }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              }.width('100%').constraintSize({ minHeight: Tokens.touch }).alignItems(VerticalAlign.Top)

              if (this.mode === 'filed' || this.currentFiledId()) {
                Column({ space: Tokens.spaceXs }) {
                  if (this.actions.choices(this.target).length > 4) {
                    TextInput({ placeholder: tr('phone_chat_direction_search'), text: this.query })
                      .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('bodyUi'))
                      .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                      .onChange((value: string) => { this.query = value; })
                      .width('100%')
                      .id('direction.membership.search')
                  }
                  if (this.availableDirections().length === 0) {
                    Text(tr('phone_chat_direction_none_available'))
                      .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .fontColor(Colors.secondary)
                      .padding({ left: Tokens.spaceL, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
                  } else {
                    ForEach(this.availableDirections(), (choice: ChatDirection) => {
                      Row({ space: Tokens.spaceS }) {
                        Radio({ value: choice.id, group: 'direction-target' })
                          .checked(this.currentFiledId() === choice.id)
                          .enabled(!this.busy)
                          .onChange((checked: boolean) => { if (checked) this.selectFiled(choice); })
                          .id('direction.membership.target.' + choice.id)
                        Text(choice.name || tr('phone_new_chat_title'))
                          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                          .minFontScale(Tokens.typeMinScale('bodyUi'))
                          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                          .fontColor(Colors.ink)
                          .maxLines(1)
                          .textOverflow({ overflow: TextOverflow.Ellipsis })
                          .layoutWeight(1)
                      }
                      .width('100%')
                      .constraintSize({ minHeight: Tokens.touch })
                      .padding({ left: Tokens.spaceL })
                      .alignItems(VerticalAlign.Center)
                    }, (choice: ChatDirection) => choice.id)
                  }
                }.width('100%')
              }

              Divider().strokeWidth(Tokens.divider).color(Colors.divider)

              Row({ space: Tokens.spaceS }) {
                Radio({ value: 'direction', group: 'direction-membership' })
                  .checked(this.mode === 'direction')
                  .enabled(!this.busy)
                  .onChange((checked: boolean) => { if (checked) this.mode = 'direction'; })
                  .id('direction.membership.promote')
                Column({ space: Tokens.spaceXxs }) {
                  Text(tr('phone_chat_direction_promote'))
                    .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.ink)
                  Text(tr('phone_chat_direction_promote_desc'))
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.secondary)
                }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              }.width('100%').constraintSize({ minHeight: Tokens.touch }).alignItems(VerticalAlign.Top)

              if (this.mode === 'direction') {
                Column({ space: Tokens.spaceS }) {
                  Text(tr('phone_chat_direction_promote_confirm'))
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.secondary)
                    .width('100%')
                  Row({ space: Tokens.spaceS }) {
                    Button(tr('cancel'), { type: ButtonType.Capsule })
                      .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                      .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                      .layoutWeight(1)
                      .constraintSize({ minHeight: Tokens.touch })
                      .backgroundColor(Colors.control)
                      .fontColor(Colors.ink)
                      .enabled(!this.busy)
                      .onClick(() => this.cancel())
                      .id('direction.membership.cancel')
                    Button(tr('phone_chat_make_direction'), { type: ButtonType.Capsule })
                      .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                      .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                      .layoutWeight(1)
                      .constraintSize({ minHeight: Tokens.touch })
                      .backgroundColor(Colors.action)
                      .fontColor(Colors.onAction)
                      .enabled(!this.busy)
                      .onClick(() => this.confirm())
                      .id('direction.membership.confirm_make')
                  }.width('100%')
                }
                .width('100%')
                .padding(Tokens.spaceM)
                .backgroundColor(Colors.control)
                .borderRadius(PhoneStyle.cardRadius)
              }
            }
            .width('100%')
            .padding(Tokens.spaceL)
            .backgroundColor(Colors.sheetCard)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          }
        }
        .width('100%')
        .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceL })
      }
      .layoutWeight(1)
      .width('100%')
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('direction.membership.sheet')
  }
}
