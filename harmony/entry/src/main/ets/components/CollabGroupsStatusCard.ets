import {
  buildCollabLarkChangePayload,
  buildSetCollabEnabledPayload,
  COLLAB_GROUPS_PATH,
  COLLAB_LARK_SETTING_PATH,
  COLLAB_SETTING_PATH,
  collabRunStatusLabelKey,
  parseCollabGroupList,
  parseCollabLarkSetting,
  parseCollabSetting
} from '../core/LabsSettings';
import type {
  CollabGroup,
  CollabLarkBinding,
  CollabLarkRequest,
  CollabLarkSetting,
  CollabSetting
} from '../core/LabsSettings';
import { Colors } from '../design/Colors';
import { SelectStyles } from '../design/Controls';
import { PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { toastCenter } from '../models/ToastCenter';
import { Haptics } from '../platform/Haptics';
import { HttpFailure } from '../platform/HubTransport';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { Disclosure } from './Disclosure';

@ComponentV2
export struct CollabGroupsStatusCard {
  @Require @Param model: ClientModel;
  @Param compact: boolean = false;

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private setting: CollabSetting | undefined = undefined;
  @Local private lark: CollabLarkSetting | undefined = undefined;
  @Local private groups: CollabGroup[] = [];
  @Local private unsupported: boolean = false;
  @Local private loading: boolean = false;
  @Local private saving: boolean = false;
  @Local private errorText: string = '';
  @Local private groupsOpen: boolean = false;
  @Local private requestsOpen: boolean = false;
  @Local private bindingsOpen: boolean = false;

  private mounted: boolean = false;
  private loadSeq: number = 0;
  private lastScope: string = '';

  aboutToAppear(): void {
    this.mounted = true;
    this.lastScope = this.model.scope();
    void this.loadAll();
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.loadSeq += 1;
  }

  @Monitor('model', 'model.connected', 'model.profile')
  onModelChanged(): void {
    const scope = this.model.scope();
    if (scope !== this.lastScope) {
      this.lastScope = scope;
      this.setting = undefined;
      this.lark = undefined;
      this.groups = [];
      this.unsupported = false;
      this.errorText = '';
    }
    void this.loadAll();
  }

  private async loadAll(): Promise<void> {
    if (!this.mounted || (!this.model.connected && !this.model.demo)) return;
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const seq = ++this.loadSeq;
    const current = (): boolean => this.mounted && seq === this.loadSeq && owner === this.model && owner.owns(gen, scope);

    this.loading = true;
    this.errorText = '';
    try {
      const rawSetting = await owner.repo().call(COLLAB_SETTING_PATH, 'GET');
      if (!current()) return;
      const parsed = parseCollabSetting(rawSetting);
      if (!parsed) {
        this.unsupported = true;
        this.setting = undefined;
        return;
      }
      this.unsupported = false;
      this.setting = parsed;
      if (parsed.enabled) {
        await this.loadCollabDetails(owner, current);
      } else {
        this.lark = undefined;
        this.groups = [];
      }
    } catch (err) {
      if (!current()) return;
      if (err instanceof HttpFailure && (err.status === 404 || err.status === 403)) {
        this.unsupported = true;
        this.setting = undefined;
      } else {
        this.errorText = trError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      if (this.mounted && seq === this.loadSeq) this.loading = false;
    }
  }

  private async loadCollabDetails(owner: ClientModel, current: () => boolean): Promise<void> {
    try {
      const rawLark = await owner.repo().call(COLLAB_LARK_SETTING_PATH, 'GET');
      if (!current()) return;
      this.lark = parseCollabLarkSetting(rawLark);
    } catch (_) {
      if (!current()) return;
      this.lark = undefined;
    }
    try {
      const rawGroups = await owner.repo().call(COLLAB_GROUPS_PATH, 'GET');
      if (!current()) return;
      this.groups = parseCollabGroupList(rawGroups);
    } catch (_) {
      if (!current()) return;
      this.groups = [];
    }
  }

  private async setCollabEnabled(nextEnabled: boolean): Promise<void> {
    if (!this.setting || !this.setting.writable || this.saving || this.setting.enabled === nextEnabled) return;
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const seq = ++this.loadSeq;
    const current = (): boolean => this.mounted && seq === this.loadSeq && owner === this.model && owner.owns(gen, scope);

    this.saving = true;
    this.errorText = '';
    try {
      const res = await owner.repo().call(COLLAB_SETTING_PATH, 'PUT', buildSetCollabEnabledPayload(nextEnabled));
      if (!current()) return;
      const parsed = parseCollabSetting(res);
      if (parsed) {
        this.setting = parsed;
        if (parsed.enabled) {
          await this.loadCollabDetails(owner, current);
        } else {
          this.lark = undefined;
          this.groups = [];
        }
      }
      Haptics.success();
      toastCenter.success(tr('saved'));
    } catch (err) {
      if (!current()) return;
      this.errorText = trError(err instanceof Error ? err.message : String(err));
      Haptics.error();
    } finally {
      if (this.mounted && seq === this.loadSeq) this.saving = false;
    }
  }

  private async updateLarkSetting(payload: Record<string, Object>): Promise<void> {
    if (!this.setting || !this.setting.writable || this.saving) return;
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const seq = ++this.loadSeq;
    const current = (): boolean => this.mounted && seq === this.loadSeq && owner === this.model && owner.owns(gen, scope);

    this.saving = true;
    this.errorText = '';
    try {
      const res = await owner.repo().call(COLLAB_LARK_SETTING_PATH, 'PUT', payload);
      if (!current()) return;
      const parsed = parseCollabLarkSetting(res);
      if (parsed) this.lark = parsed;
      Haptics.success();
      toastCenter.success(tr('saved'));
    } catch (err) {
      if (!current()) return;
      this.errorText = trError(err instanceof Error ? err.message : String(err));
      Haptics.error();
    } finally {
      if (this.mounted && seq === this.loadSeq) this.saving = false;
    }
  }

  private enabledSelectItems(): SelectOption[] {
    return [
      { value: tr('collab_state_off') } as SelectOption,
      { value: tr('collab_state_on') } as SelectOption
    ];
  }

  private larkModeSelectItems(): SelectOption[] {
    return [
      { value: tr('collab_state_off') } as SelectOption,
      { value: tr('collab_lark_requests_on') } as SelectOption
    ];
  }

  private templateSelectItems(): SelectOption[] {
    const entries: SelectOption[] = [];
    for (const group of this.groups) {
      entries.push({ value: group.name || group.id } as SelectOption);
    }
    return entries;
  }

  private selectedTemplateLabel(): string {
    const currentId = this.lark?.template_group_id || '';
    const match = this.groups.find((g: CollabGroup) => g.id === currentId);
    if (match) return match.name || match.id;
    return currentId || tr('collab_template_none');
  }

  private defaultTemplateId(): string {
    if (this.lark?.template_group_id) return this.lark.template_group_id;
    return this.groups.length > 0 ? this.groups[0].id : '';
  }

  private requestDecisionItems(): SelectOption[] {
    return [
      { value: tr('collab_choose_action') } as SelectOption,
      { value: tr('approve') } as SelectOption,
      { value: tr('collab_reject_request') } as SelectOption
    ];
  }

  private bindingDecisionItems(binding: CollabLarkBinding): SelectOption[] {
    const entries: SelectOption[] = [{ value: tr('collab_choose_action') } as SelectOption];
    if (binding.summary && binding.summary.id) {
      entries.push({ value: tr('collab_share_summary') } as SelectOption);
      entries.push({ value: tr('collab_discard_summary') } as SelectOption);
    }
    entries.push({ value: tr('collab_revoke_topic') } as SelectOption);
    return entries;
  }

  private requestList(): CollabLarkRequest[] {
    return this.lark?.requests ? this.lark.requests : [];
  }

  private bindingList(): CollabLarkBinding[] {
    return this.lark?.bindings ? this.lark.bindings : [];
  }

  build() {
    if (!this.unsupported && this.setting) {
      Column({ space: Tokens.spaceS }) {
        Row({ space: Tokens.spaceS }) {
          Column({ space: 2 }) {
            Row({ space: Tokens.spaceXs }) {
              Text(tr('collab_settings_title'))
                .fontSize(Tokens.typeSize('bodyUi', this.compact))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
              PersonaStatusPill({
                label: tr(this.setting.enabled ? 'collab_state_on' : 'collab_state_off'),
                tone: this.setting.enabled ? 'teal' : 'neutral'
              })
            }
            .alignItems(VerticalAlign.Center)

            Text(tr('collab_settings_hint'))
              .fontSize(Tokens.typeSize('caption', this.compact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .wordBreak(WordBreak.BREAK_WORD)
          }
          .layoutWeight(1)
          .alignItems(HorizontalAlign.Start)

          if (this.setting.writable) {
            Select(this.enabledSelectItems())
              .attributeModifier(SelectStyles.inline)
              .selected(this.setting.enabled ? 1 : 0)
              .value(tr(this.setting.enabled ? 'collab_state_on' : 'collab_state_off'))
              .enabled(!this.saving && !this.loading)
              .onSelect((index: number) => {
                void this.setCollabEnabled(index === 1);
              })
              .id('settings.collab.enabled')
          }
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)

        if (this.setting.enabled) {
          if (this.lark) {
            Divider().strokeWidth(0.5).color(Colors.divider)

            Row({ space: Tokens.spaceS }) {
              Column({ space: 2 }) {
                Text(tr('collab_lark_liaison_label'))
                  .fontSize(Tokens.typeSize('secondary', this.compact))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.ink)
                Text(tr('collab_lark_topics_count').replace('{count}', String(this.lark.topics)))
                  .fontSize(Tokens.typeSize('caption', this.compact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }
              .layoutWeight(1)
              .alignItems(HorizontalAlign.Start)

              if (this.setting.writable && (this.lark.enabled || this.defaultTemplateId())) {
                Select(this.larkModeSelectItems())
                  .attributeModifier(SelectStyles.inline)
                  .selected(this.lark.enabled ? 1 : 0)
                  .value(tr(this.lark.enabled ? 'collab_lark_requests_on' : 'collab_state_off'))
                  .enabled(!this.saving)
                  .onSelect((index: number) => {
                    if (index === 0) {
                      void this.updateLarkSetting(buildCollabLarkChangePayload('disable'));
                    } else if (this.defaultTemplateId()) {
                      void this.updateLarkSetting(
                        buildCollabLarkChangePayload('enable_requests', this.defaultTemplateId())
                      );
                    }
                  })
                  .id('settings.collab.lark.enabled')
              }
            }
            .width('100%')
            .alignItems(VerticalAlign.Center)

            if (this.groups.length > 0) {
              Row({ space: Tokens.spaceS }) {
                Text(tr('collab_template_label'))
                  .fontSize(Tokens.typeSize('caption', this.compact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .layoutWeight(1)

                Select(this.templateSelectItems())
                  .attributeModifier(SelectStyles.inline)
                  .value(this.selectedTemplateLabel())
                  .enabled(this.setting.writable && !this.saving)
                  .onSelect((index: number) => {
                    if (this.groups[index]) {
                      void this.updateLarkSetting(
                        buildCollabLarkChangePayload('set_template', this.groups[index].id)
                      );
                    }
                  })
                  .id('settings.collab.lark.template')
              }
              .width('100%')
              .alignItems(VerticalAlign.Center)
            }
          }

          if (this.groups.length > 0) {
            Disclosure({
              open: this.groupsOpen,
              count: this.groups.length,
              label: tr('collab_groups_count').replace('{count}', String(this.groups.length)),
              compact: true,
              fullWidth: true,
              viewId: 'settings.collab.groups.toggle',
              onToggle: () => {
                this.groupsOpen = !this.groupsOpen;
              }
            }) {
              Column({ space: Tokens.spaceXs }) {
                ForEach(this.groups, (group: CollabGroup) => {
                  Column({ space: 2 }) {
                    Row({ space: Tokens.spaceXs }) {
                      Text(group.name || group.id)
                        .fontSize(Tokens.typeSize('secondary', this.compact))
                        .minFontScale(Tokens.typeMinScale('secondary'))
                        .maxFontScale(Tokens.typeMaxScale('secondary'))
                        .fontWeight(FontWeight.Medium)
                        .fontColor(Colors.ink)
                        .layoutWeight(1)
                      PersonaStatusPill({
                        label: group.active_run_id ? tr(collabRunStatusLabelKey('running')) : (group.default_policy.mode || 'roundtable'),
                        tone: group.active_run_id ? 'working' : 'neutral'
                      })
                    }
                    .width('100%')
                    if (group.topic) {
                      Text(group.topic)
                        .fontSize(Tokens.typeSize('caption', this.compact))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontColor(Colors.secondary)
                        .wordBreak(WordBreak.BREAK_WORD)
                        .width('100%')
                    }
                  }
                  .width('100%')
                  .alignItems(HorizontalAlign.Start)
                  .padding(Tokens.spaceS)
                  .backgroundColor(Colors.subtle)
                  .borderRadius(Tokens.radiusControl)
                  .id('settings.collab.group.' + group.id)
                }, (group: CollabGroup) => group.id + ':' + group.updated_at)
              }
              .width('100%')
            }
          }

          if (this.requestList().length > 0) {
            Disclosure({
              open: this.requestsOpen,
              label: tr('collab_pending_requests_count').replace('{count}', String(this.requestList().length)),
              compact: true,
              fullWidth: true,
              viewId: 'settings.collab.requests.toggle',
              onToggle: () => {
                this.requestsOpen = !this.requestsOpen;
              }
            }) {
              Column({ space: Tokens.spaceXs }) {
                ForEach(this.requestList(), (req: CollabLarkRequest) => {
                  Row({ space: Tokens.spaceS }) {
                    Column({ space: 2 }) {
                      Text(req.chat_name || req.chat_id)
                        .fontSize(Tokens.typeSize('secondary', this.compact))
                        .minFontScale(Tokens.typeMinScale('secondary'))
                        .maxFontScale(Tokens.typeMaxScale('secondary'))
                        .fontWeight(FontWeight.Medium)
                        .fontColor(Colors.ink)
                      Text(req.topic)
                        .fontSize(Tokens.typeSize('caption', this.compact))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontColor(Colors.secondary)
                        .wordBreak(WordBreak.BREAK_WORD)
                    }
                    .layoutWeight(1)
                    .alignItems(HorizontalAlign.Start)

                    if (this.setting?.writable) {
                      Select(this.requestDecisionItems())
                        .attributeModifier(SelectStyles.inline)
                        .selected(0)
                        .value(tr('collab_choose_action'))
                        .enabled(!this.saving)
                        .onSelect((index: number) => {
                          if (index === 1) {
                            void this.updateLarkSetting(buildCollabLarkChangePayload('approve_request', req.id));
                          } else if (index === 2) {
                            void this.updateLarkSetting(buildCollabLarkChangePayload('reject_request', req.id));
                          }
                        })
                        .id('settings.collab.request.' + req.id)
                    }
                  }
                  .width('100%')
                  .padding(Tokens.spaceS)
                  .backgroundColor(Colors.subtle)
                  .borderRadius(Tokens.radiusControl)
                }, (req: CollabLarkRequest) => req.id + ':' + req.topic)
              }
              .width('100%')
            }
          }

          if (this.bindingList().length > 0) {
            Disclosure({
              open: this.bindingsOpen,
              label: tr('collab_bound_topics_count').replace('{count}', String(this.bindingList().length)),
              compact: true,
              fullWidth: true,
              viewId: 'settings.collab.bindings.toggle',
              onToggle: () => {
                this.bindingsOpen = !this.bindingsOpen;
              }
            }) {
              Column({ space: Tokens.spaceXs }) {
                ForEach(this.bindingList(), (binding: CollabLarkBinding) => {
                  Column({ space: Tokens.spaceXxs }) {
                    Row({ space: Tokens.spaceS }) {
                      Column({ space: 2 }) {
                        Text(binding.chat_name || binding.chat_id)
                          .fontSize(Tokens.typeSize('secondary', this.compact))
                          .minFontScale(Tokens.typeMinScale('secondary'))
                          .maxFontScale(Tokens.typeMaxScale('secondary'))
                          .fontWeight(FontWeight.Medium)
                          .fontColor(Colors.ink)
                        if (binding.delivery_failed) {
                          PersonaStatusPill({ label: tr('collab_delivery_failed'), tone: 'danger' })
                        }
                      }
                      .layoutWeight(1)
                      .alignItems(HorizontalAlign.Start)

                      if (this.setting?.writable) {
                        Select(this.bindingDecisionItems(binding))
                          .attributeModifier(SelectStyles.inline)
                          .selected(0)
                          .value(tr('collab_choose_action'))
                          .enabled(!this.saving)
                          .onSelect((index: number) => {
                            const hasSummary = !!(binding.summary && binding.summary.id);
                            if (hasSummary && index === 1) {
                              void this.updateLarkSetting(buildCollabLarkChangePayload('share_summary', binding.summary!.id));
                            } else if (hasSummary && index === 2) {
                              void this.updateLarkSetting(buildCollabLarkChangePayload('discard_summary', binding.summary!.id));
                            } else if ((hasSummary && index === 3) || (!hasSummary && index === 1)) {
                              void this.updateLarkSetting(buildCollabLarkChangePayload('revoke_binding', binding.id));
                            }
                          })
                          .id('settings.collab.binding.' + binding.id)
                      }
                    }
                    .width('100%')

                    if (binding.summary && binding.summary.text) {
                      Text(binding.summary.text)
                        .fontSize(Tokens.typeSize('caption', this.compact))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontColor(Colors.secondary)
                        .wordBreak(WordBreak.BREAK_WORD)
                        .width('100%')
                    }
                  }
                  .width('100%')
                  .alignItems(HorizontalAlign.Start)
                  .padding(Tokens.spaceS)
                  .backgroundColor(Colors.subtle)
                  .borderRadius(Tokens.radiusControl)
                }, (binding: CollabLarkBinding) => binding.id + ':' + (binding.summary?.id || '') + ':' + String(binding.delivery_failed === true))
              }
              .width('100%')
            }
          }
        }

        if (this.errorText) {
          Text(this.errorText)
            .fontSize(Tokens.typeSize('caption', this.compact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .width('100%')
            .id('settings.collab.error')
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .padding({ left: 15, right: 12, top: 10, bottom: 10 })
      .backgroundColor(Colors.surface)
      .borderRadius(PhoneStyle.cardRadius)
      .border({
        width: PhoneStyle.surfaceEdgeWidth(0.5),
        color: PhoneStyle.cardBorder(this.env.dark),
        radius: PhoneStyle.cardRadius
      })
      .id('settings.collab.card')
    }
  }
}
