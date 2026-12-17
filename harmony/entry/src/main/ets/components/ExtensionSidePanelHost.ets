import { IconActions } from '../design/IconActions';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { ExtensionSidePanelModel } from '../models/ExtensionSidePanelModel';
import type { ExtensionUINavigationEffect } from '../models/ExtensionUI';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { ExtensionPage } from './ExtensionPage';

/**
 * Persistent right-hand side panel host for `side_panel` extension contributions (#29519).
 * Uses only atomic `retry` and `close` controls in its chrome header and keeps its own page stack.
 */
@ComponentV2
export struct ExtensionSidePanelHost {
  @Require @Param model: ClientModel;
  @Require @Param panel: ExtensionSidePanelModel;
  @Param active: boolean = true;
  @Event onLink: (address: string) => void = (_address: string): void => {};
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private paneWidth: number = 0;

  private isCompact(): boolean {
    return this.env.isCompactSlab || Tokens.isCompactWidth(this.paneWidth);
  }

  private retry(): void {
    this.panel.retry();
  }

  private close(): void {
    this.panel.close();
  }

  build() {
    if (this.panel.open && this.panel.activePlace) {
      Column() {
        Row({ space: Tokens.gap }) {
          Column({ space: 2 }) {
            Text(this.panel.currentTitle || this.panel.activePlace.title)
              .fontSize(Tokens.typeSize('navTitle', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('navTitle'))
              .maxFontScale(Tokens.typeMaxScale('navTitle'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .width('100%')
            if (this.panel.currentSubtitle) {
              Text(this.panel.currentSubtitle)
                .fontSize(Tokens.typeSize('caption', this.isCompact()))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .width('100%')
            }
          }
          .layoutWeight(1)
          .alignItems(HorizontalAlign.Start)

          Button({ type: ButtonType.Circle }) {
            SymbolGlyph(IconActions.symbol('retry'))
              .fontSize(Tokens.symbolFont)
              .fontColor([Colors.ink])
          }
          .attributeModifier(ButtonStyles.icon)
          .accessibilityText(tr('extension_side_panel_redraw'))
          .bindTips(tr('extension_side_panel_redraw'))
          .onClick(() => this.retry())
          .id('extension.side_panel.retry')

          Button({ type: ButtonType.Circle }) {
            SymbolGlyph(IconActions.symbol('close'))
              .fontSize(Tokens.symbolFont)
              .fontColor([Colors.ink])
          }
          .attributeModifier(ButtonStyles.icon)
          .accessibilityText(tr('extension_side_panel_close'))
          .bindTips(tr('extension_side_panel_close'))
          .onClick(() => this.close())
          .id('extension.side_panel.close')
        }
        .width('100%')
        .constraintSize({ minHeight: Tokens.touch })
        .padding({ left: Tokens.page, right: Tokens.inset, top: Tokens.gap, bottom: Tokens.gap })
        .alignItems(VerticalAlign.Center)

        if (this.panel.error) {
          Text(tr(this.panel.error))
            .fontSize(Tokens.typeSize('caption', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .padding({ left: Tokens.page, right: Tokens.page, bottom: Tokens.gap })
            .width('100%')
        }

        Column() {
          ExtensionPage({
            model: this.model,
            extensionId: this.panel.activePlace.extensionId,
            uiId: this.panel.currentUiId,
            state: this.panel.currentState,
            uploadSpec: this.panel.activePlace.upload,
            compact: true,
            active: this.active && this.panel.open,
            refreshRevision: this.panel.reloadRevision,
            onNavigate: (effect: ExtensionUINavigationEffect): void => {
              this.panel.handleNavigation(effect);
            },
            onLink: (address: string): void => this.onLink(address),
            onBack: (): void => {
              this.panel.pop();
            },
            onViewState: (state: string): void => {
              this.panel.updateState(state);
            }
          })
        }
        .layoutWeight(1)
        .width('100%')
      }
      .width('100%')
      .height('100%')
      .backgroundColor(Colors.canvas)
      .onAreaChange((_old: Area, area: Area): void => {
        const w = Number(area.width);
        if (Number.isFinite(w) && w > 0 && Math.abs(w - this.paneWidth) > 0.5) {
          this.paneWidth = w;
        }
      })
      .id('extension.side_panel.host')
    }
  }
}
