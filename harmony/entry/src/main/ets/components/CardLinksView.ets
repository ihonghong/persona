import { LengthMetrics } from '@kit.ArkUI';
import type { CardDeliverableInput, CardDeliverableLink } from '../core/CardLinks';
import {
  cardDeliverableBadgeText,
  cardDeliverableItemKey,
  cardDeliverableKindMetadata,
  formatCardDeliverableAccessibility,
  normalizeCardDeliverableLinks
} from '../core/CardLinks';
import { Colors } from '../design/Colors';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { parseTodoCardLinkKind, type TodoCardLink } from '../models/CardLinksWire';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

function symbolForName(name: string): Resource {
  switch (name) {
    case 'eye':
      return $r('sys.symbol.eye');
    case 'waveform':
      return $r('sys.symbol.waveform');
    case 'doc_plaintext':
      return Symbols.document;
    case 'square_grid_2x2':
      return Symbols.apps;
    case 'arrow_left_arrow_right':
      return $r('sys.symbol.arrow_left_arrow_right');
    default:
      return $r('sys.symbol.link');
  }
}

@ComponentV2
export struct CardLinksView {
  @Param links: readonly CardDeliverableLink[] = [];
  @Param wireLinks: readonly TodoCardLink[] | undefined = undefined;
  @Param legacyUrl: string = '';
  @Param todoId: string = '';
  @Param idPrefix: string = 'card.link';
  @Param sectionTitle: string = '';
  @Param compact: boolean = false;
  @Param useSurfaceFill: boolean = false;
  @Event onLink: (url: string) => void = (_url: string) => {};

  @Local private env: NativeEnvironment = nativeEnvironment;

  @Computed
  get resolvedLinks(): CardDeliverableLink[] {
    if (this.links.length > 0) {
      return this.links.slice();
    }
    const structured: CardDeliverableInput[] = [];
    if (this.wireLinks && this.wireLinks.length > 0) {
      for (let i = 0; i < this.wireLinks.length; i++) {
        const entry = this.wireLinks[i];
        const parsedKind = entry.kind ? parseTodoCardLinkKind(String(entry.kind)) : undefined;
        structured.push({
          label: entry.label,
          url: entry.url,
          kind: parsedKind
        });
      }
    }
    const legacy = this.legacyUrl ? [this.legacyUrl] : [];
    if (structured.length === 0 && legacy.length === 0) {
      return [];
    }
    return normalizeCardDeliverableLinks(structured, legacy, this.todoId);
  }

  private linkAccessibility(link: CardDeliverableLink): string {
    return formatCardDeliverableAccessibility(link, (key: string) => tr(key));
  }

  private badgeLabel(link: CardDeliverableLink): string {
    return cardDeliverableBadgeText(link, (key: string) => tr(key));
  }

  @Builder
  private linkPill(link: CardDeliverableLink, index: number) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: Tokens.spaceXs }) {
        SymbolGlyph(symbolForName(cardDeliverableKindMetadata(link).symbolName))
          .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
          .fontColor([Colors.link])
          .accessibilityLevel('no')

        if (this.badgeLabel(link)) {
          Text(this.badgeLabel(link))
            .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.secondary)
            .maxLines(1)
            .padding({
              left: Tokens.spaceXs,
              right: Tokens.spaceXs,
              top: 2,
              bottom: 2
            })
            .backgroundColor(this.useSurfaceFill ? Colors.control : Colors.surface)
            .borderRadius(Tokens.radiusCapsule)
            .accessibilityLevel('no')
        }

        Text(link.label)
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.link)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .flexShrink(1)

        SymbolGlyph($r('sys.symbol.arrow_up_right'))
          .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
          .fontColor([Colors.secondary])
          .accessibilityLevel('no')
      }
      .alignItems(VerticalAlign.Center)
      .constraintSize({ maxWidth: '100%' })
    }
    .buttonStyle(ButtonStyleMode.TEXTUAL)
    .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar, maxWidth: '100%' })
    .padding({
      left: this.compact ? Tokens.spaceS : Tokens.spaceM,
      right: this.compact ? Tokens.spaceS : Tokens.spaceM,
      top: Tokens.spaceXs,
      bottom: Tokens.spaceXs
    })
    .backgroundColor(this.useSurfaceFill ? Colors.surface : Colors.control)
    .borderRadius(Tokens.radiusControl)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: PhoneStyle.cardBorder(this.env.dark),
      radius: Tokens.radiusControl
    })
    .accessibilityRole(AccessibilityRoleType.BUTTON)
    .accessibilityText(this.linkAccessibility(link))
    .onClick(() => {
      Haptics.tap();
      this.onLink(link.url);
    })
    .id(this.idPrefix + '.' + String(index))
  }

  build() {
    if (this.resolvedLinks.length > 0) {
      Column({ space: Tokens.spaceXs }) {
        if (this.sectionTitle) {
          Text(this.sectionTitle)
            .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.secondary)
        }
        Flex({
          wrap: FlexWrap.Wrap,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
        }) {
          ForEach(
            this.resolvedLinks,
            (link: CardDeliverableLink, index: number) => {
              this.linkPill(link, index);
            },
            (link: CardDeliverableLink, index: number) => cardDeliverableItemKey(link, index)
          )
        }
        .width('100%')
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .id(this.idPrefix + '.group')
    }
  }
}
