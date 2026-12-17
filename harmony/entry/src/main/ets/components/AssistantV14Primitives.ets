import { LengthMetrics } from '@kit.ArkUI';
import type { ExtensionPresentation } from '../core/ExtensionPresentation';
import type { ExtensionViewRecord } from '../core/ExtensionViewTree';
import {
  expandSvgPathSegments,
  parseSafeSvgPath,
  resolveCellStrip,
  resolveControlBar,
  resolveDiagram,
  resolveFormula,
  resolveMatrixGrid,
  resolveV14CanvasInkHex,
  resolveV14CanvasStrokeHex,
  resolveV14DiagramPaintHex,
  resolveV14FormulaTermColors,
  resolveV14MatrixTileColors,
  resolveV14StripSegmentHex
} from '../core/ViewV14Render';
import type {
  ResolvedCellItem,
  ResolvedCellStrip,
  ResolvedControlBar,
  ResolvedControlBarOption,
  ResolvedDiagram,
  ResolvedDiagramNode,
  ResolvedFormula,
  ResolvedFormulaTerm,
  ResolvedMatrixGrid,
  SvgPathCommand
} from '../core/ViewV14Render';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

function currentDataModel(presentation: ExtensionPresentation): Record<string, Object> {
  return presentation.dataModel || {};
}

/** UI v14 `cell_strip`: borderless 7vp proportional capsule strip + dot legend with v3.5 Slate-Indigo / Ochre-Sand palette. */
@ComponentV2
export struct AssistantCellStripView {
  @Require @Param model: ExtensionPresentation;
  @Require @Param item: ExtensionViewRecord;
  @Param compact: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private resolved(): ResolvedCellStrip {
    const _rev = this.model.dataModelRevision || 0;
    return resolveCellStrip(this.item, currentDataModel(this.model));
  }

  private hasWeightedRatios(cells: ResolvedCellItem[]): boolean {
    for (let i = 0; i < cells.length; i++) {
      if (cells[i].widthRatio > 0) return true;
    }
    return false;
  }

  private ratioTotal(cells: ResolvedCellItem[]): number {
    let sum = 0;
    for (let i = 0; i < cells.length; i++) {
      if (cells[i].widthRatio > 0) sum += cells[i].widthRatio;
    }
    return sum;
  }

  private cellWeight(cell: ResolvedCellItem, weighted: boolean): number {
    if (!weighted) return 100;
    return Math.max(4, Math.round((cell.widthRatio > 0 ? cell.widthRatio : 0.05) * 1000));
  }

  private computedPercent(cells: ResolvedCellItem[], cell: ResolvedCellItem): string {
    if (cell.widthRatio <= 0 || cell.value.includes('%')) return '';
    const total = this.ratioTotal(cells);
    if (total <= 0) return '';
    return ((cell.widthRatio / total) * 100).toFixed(1) + '%';
  }

  build() {
    Column({ space: 10 }) {
      if (this.resolved().title) {
        Text(this.resolved().title)
          .fontSize(Tokens.typeSize('label', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.v35InkTertiary)
          .width('100%')
      }
      // Sleek 7vp borderless proportional track (Seg 1: Muted Slate-Indigo, Seg 2: Warm Ochre-Sand)
      Row({ space: 2 }) {
        ForEach(this.resolved().cells, (cell: ResolvedCellItem, idx: number) => {
          Row()
            .layoutWeight(this.cellWeight(cell, this.hasWeightedRatios(this.resolved().cells)))
            .height(7)
            .constraintSize({ minWidth: 6 })
            .backgroundColor(resolveV14StripSegmentHex(idx, cell.tone, cell.color, this.env.dark))
            .borderRadius(2)
        }, (cell: ResolvedCellItem, index: number) => cell.id + ':' + String(index) + ':' + String(cell.widthRatio))
      }
      .width('100%')
      .height(7)
      .backgroundColor(Colors.v35Track)
      .borderRadius(Tokens.radiusCapsule)
      .clip(true)

      // Borderless dot legend with wrapping for narrow widths
      Flex({
        wrap: FlexWrap.Wrap,
        justifyContent: FlexAlign.SpaceBetween,
        alignItems: ItemAlign.Center,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(14), cross: LengthMetrics.vp(6) }
      }) {
        ForEach(this.resolved().cells, (cell: ResolvedCellItem, idx: number) => {
          Row({ space: 6 }) {
            Circle()
              .width(6)
              .height(6)
              .fill(resolveV14StripSegmentHex(idx, cell.tone, cell.color, this.env.dark))
              .flexShrink(0)
            Text(cell.label)
              .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.v35InkSecondary)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
            if (this.computedPercent(this.resolved().cells, cell)) {
              Text(this.computedPercent(this.resolved().cells, cell))
                .fontSize(Tokens.typeSize('label', this.compact || this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.v35InkTertiary)
                .maxLines(1)
            }
            if (cell.value) {
              Text(cell.value)
                .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.v35Ink)
                .maxLines(1)
            }
          }
          .alignItems(VerticalAlign.Center)
        }, (cell: ResolvedCellItem, index: number) => 'leg:' + cell.id + ':' + String(index) + ':' + cell.value)
      }
      .width('100%')

      if (this.resolved().caption) {
        Text(this.resolved().caption)
          .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.v35InkTertiary)
          .width('100%')
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .id('assistant.v14.cell_strip')
  }
}

/** UI v14 `matrix_grid`: 2D borderless flat tonal heat-map grid with Slate-Indigo active washes (zero tile strokes). */
@ComponentV2
export struct AssistantMatrixGridView {
  @Require @Param model: ExtensionPresentation;
  @Require @Param item: ExtensionViewRecord;
  @Param compact: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private resolved(): ResolvedMatrixGrid {
    const _rev = this.model.dataModelRevision || 0;
    return resolveMatrixGrid(this.item, currentDataModel(this.model));
  }

  private rowIndices(grid: ResolvedMatrixGrid): number[] {
    const count = Math.ceil(grid.cells.length / grid.columns);
    const out: number[] = [];
    for (let r = 0; r < count; r++) out.push(r);
    return out;
  }

  private rowCells(grid: ResolvedMatrixGrid, rowIndex: number): ResolvedCellItem[] {
    const start = rowIndex * grid.columns;
    return grid.cells.slice(start, start + grid.columns);
  }

  private fitsWithoutScroll(grid: ResolvedMatrixGrid): boolean {
    return grid.columns <= 5;
  }

  private tileStyle(grid: ResolvedMatrixGrid, cell: ResolvedCellItem, rowIdx: number, colIdx: number) {
    const linearIdx = rowIdx * grid.columns + colIdx;
    return resolveV14MatrixTileColors(cell.active, linearIdx, Math.max(1, grid.cells.length), this.env.dark);
  }

  @Builder
  private renderTile(grid: ResolvedMatrixGrid, cell: ResolvedCellItem, rowIdx: number, colIdx: number) {
    Column({ space: 2 }) {
      Text(cell.label)
        .fontSize(Tokens.typeSize('label', this.compact || this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontFamily('monospace')
        .fontWeight(cell.active ? FontWeight.Medium : FontWeight.Normal)
        .fontColor(this.tileStyle(grid, cell, rowIdx, colIdx).labelHex)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
      if (cell.value) {
        Text(cell.value)
          .fontSize(Tokens.typeSize('badge', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('badge'))
          .maxFontScale(Tokens.typeMaxScale('badge'))
          .fontFamily('monospace')
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(cell.active ? FontWeight.Medium : FontWeight.Normal)
          .fontColor(this.tileStyle(grid, cell, rowIdx, colIdx).valueHex)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }
    }
    .layoutWeight(this.fitsWithoutScroll(grid) ? 1 : 0)
    .width(this.fitsWithoutScroll(grid) ? undefined : 64)
    .constraintSize({ minWidth: 48, minHeight: 46 })
    .padding({ left: 6, right: 6, top: 8, bottom: 8 })
    .backgroundColor(this.tileStyle(grid, cell, rowIdx, colIdx).backgroundHex)
    .borderRadius(10)
    .justifyContent(FlexAlign.Center)
    .alignItems(HorizontalAlign.Center)
  }

  @Builder
  private matrixContent(grid: ResolvedMatrixGrid) {
    Column({ space: 6 }) {
      if (grid.colLabels.length > 0) {
        Row({ space: 6 }) {
          if (grid.rowLabels.length > 0) {
            Blank().width(32)
          }
          ForEach(grid.colLabels, (colLabel: string) => {
            Text(colLabel)
              .fontSize(Tokens.typeSize('label', this.compact || this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontFamily('monospace')
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.v35InkTertiary)
              .textAlign(TextAlign.Center)
              .layoutWeight(this.fitsWithoutScroll(grid) ? 1 : 0)
              .width(this.fitsWithoutScroll(grid) ? undefined : 64)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
          }, (colLabel: string, index: number) => 'col:' + String(index) + ':' + colLabel)
        }
        .width(this.fitsWithoutScroll(grid) ? '100%' : undefined)
      }
      ForEach(this.rowIndices(grid), (rowIdx: number) => {
        Row({ space: 6 }) {
          if (grid.rowLabels.length > 0) {
            Text(rowIdx < grid.rowLabels.length ? grid.rowLabels[rowIdx] : '')
              .fontSize(Tokens.typeSize('label', this.compact || this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontFamily('monospace')
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.v35InkTertiary)
              .width(32)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
          }
          ForEach(this.rowCells(grid, rowIdx), (cell: ResolvedCellItem, cIdx: number) => {
            this.renderTile(grid, cell, rowIdx, cIdx)
          }, (cell: ResolvedCellItem, cIdx: number) => cell.id + ':' + String(rowIdx) + ':' + String(cIdx) + ':' + cell.value + ':' + String(cell.active))
        }
        .width(this.fitsWithoutScroll(grid) ? '100%' : undefined)
        .alignItems(VerticalAlign.Center)
      }, (rowIdx: number) => 'row:' + String(rowIdx))
    }
    .width(this.fitsWithoutScroll(grid) ? '100%' : undefined)
    .alignItems(HorizontalAlign.Start)
  }

  build() {
    Column({ space: 10 }) {
      if (this.resolved().title) {
        Text(this.resolved().title)
          .fontSize(Tokens.typeSize('label', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.v35InkTertiary)
          .width('100%')
      }
      if (this.fitsWithoutScroll(this.resolved())) {
        this.matrixContent(this.resolved())
      } else {
        Scroll() {
          this.matrixContent(this.resolved())
        }
        .scrollable(ScrollDirection.Horizontal)
        .scrollBar(BarState.Off)
        .width('100%')
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .id('assistant.v14.matrix_grid')
  }
}

/** UI v14 `diagram`: borderless ArkUI `Canvas` renderer with v3.5 Botanical Teal-Sage fill bars & 1.5vp Muted Terracotta ridge ticks. */
@ComponentV2
export struct AssistantDiagramView {
  @Require @Param model: ExtensionPresentation;
  @Require @Param item: ExtensionViewRecord;
  @Param compact: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private settings: RenderingContextSettings = new RenderingContextSettings(true);
  private ctx: CanvasRenderingContext2D = new CanvasRenderingContext2D(this.settings);
  private canvasReady: boolean = false;

  private resolved(): ResolvedDiagram {
    const _rev = this.model.dataModelRevision || 0;
    return resolveDiagram(this.item, currentDataModel(this.model));
  }

  @Monitor('item', 'env.dark')
  redrawOnStateChange(): void {
    if (this.canvasReady) {
      this.drawDiagram();
    }
  }

  private drawRoundedRect(x: number, y: number, w: number, h: number, r: number): void {
    const radius = Math.max(0, Math.min(r, w / 2, h / 2));
    this.ctx.beginPath();
    this.ctx.moveTo(x + radius, y);
    this.ctx.lineTo(x + w - radius, y);
    this.ctx.quadraticCurveTo(x + w, y, x + w, y + radius);
    this.ctx.lineTo(x + w, y + h - radius);
    this.ctx.quadraticCurveTo(x + w, y + h, x + w - radius, y + h);
    this.ctx.lineTo(x + radius, y + h);
    this.ctx.quadraticCurveTo(x, y + h, x, y + h - radius);
    this.ctx.lineTo(x, y + radius);
    this.ctx.quadraticCurveTo(x, y, x + radius, y);
    this.ctx.closePath();
  }

  private traceSvgPath(commands: SvgPathCommand[]): void {
    this.ctx.beginPath();
    const segments = expandSvgPathSegments(commands);
    for (let i = 0; i < segments.length; i++) {
      const seg = segments[i];
      const a = seg.args;
      if (seg.op === 'moveTo') {
        this.ctx.moveTo(a[0], a[1]);
      } else if (seg.op === 'lineTo') {
        this.ctx.lineTo(a[0], a[1]);
      } else if (seg.op === 'quadraticCurveTo') {
        this.ctx.quadraticCurveTo(a[0], a[1], a[2], a[3]);
      } else if (seg.op === 'bezierCurveTo') {
        this.ctx.bezierCurveTo(a[0], a[1], a[2], a[3], a[4], a[5]);
      } else if (seg.op === 'closePath') {
        this.ctx.closePath();
      }
    }
  }

  private drawNodes(nodes: ResolvedDiagramNode[], dark: boolean): void {
    for (let i = 0; i < nodes.length; i++) {
      const node = nodes[i];
      this.ctx.save();
      this.ctx.globalAlpha = node.opacity * node.fillOpacity;
      const hasFill = !!(node.fillTone || node.fillColor);
      const hasStroke = !!(node.strokeTone || node.strokeColor);
      const fillHex = resolveV14DiagramPaintHex(node.kind, node.fillTone, node.fillColor, dark);
      const strokeHex = resolveV14DiagramPaintHex(node.kind, node.strokeTone, node.strokeColor, dark);
      const isRidgeTick = node.kind === 'line' && (node.strokeColor === 'red' || node.strokeTone === 'danger');
      if (hasFill) this.ctx.fillStyle = fillHex;
      if (hasStroke) {
        this.ctx.strokeStyle = strokeHex;
        // Canonical v3.5 Roofline ridge tick is a crisp 1.5vp Muted Terracotta vertical mark
        this.ctx.lineWidth = isRidgeTick ? 1.5 : (node.strokeWidth > 0 ? node.strokeWidth : 1);
      }
      if (node.strokeDasharray.length > 0) {
        this.ctx.setLineDash(node.strokeDasharray);
      }

      if (node.kind === 'group') {
        this.ctx.translate(node.x, node.y);
        this.drawNodes(node.children, dark);
      } else if (node.kind === 'rect') {
        if (node.rx > 0) {
          this.drawRoundedRect(node.x, node.y, node.w, node.h, node.rx);
          if (hasFill) this.ctx.fill();
          if (hasStroke) this.ctx.stroke();
        } else {
          if (hasFill) this.ctx.fillRect(node.x, node.y, node.w, node.h);
          if (hasStroke) this.ctx.strokeRect(node.x, node.y, node.w, node.h);
        }
      } else if (node.kind === 'circle') {
        this.ctx.beginPath();
        this.ctx.arc(node.x, node.y, node.r, 0, Math.PI * 2);
        if (hasFill) this.ctx.fill();
        if (hasStroke) this.ctx.stroke();
      } else if (node.kind === 'line') {
        this.ctx.globalAlpha = node.opacity;
        this.ctx.beginPath();
        this.ctx.moveTo(node.x, node.y);
        this.ctx.lineTo(node.x2, node.y2);
        if (!hasStroke) {
          this.ctx.strokeStyle = resolveV14CanvasStrokeHex(dark);
          this.ctx.lineWidth = node.strokeWidth > 0 ? node.strokeWidth : 1.25;
        }
        this.ctx.stroke();
      } else if (node.kind === 'path' && node.d) {
        this.traceSvgPath(parseSafeSvgPath(node.d));
        if (hasFill) this.ctx.fill();
        if (hasStroke) this.ctx.stroke();
      } else if (node.kind === 'text' && node.text) {
        this.ctx.globalAlpha = node.opacity;
        const weightPrefix = node.fontWeight && node.fontWeight !== 'normal' ? node.fontWeight + ' ' : '';
        this.ctx.font = weightPrefix + String(node.fontSize) + 'px ' + node.fontFamily;
        // Plain Ridge caption — never drawn inside a pink pill
        this.ctx.fillStyle = hasFill ? fillHex : resolveV14CanvasInkHex(dark);
        this.ctx.textAlign = node.textAnchor === 'middle' ? 'center' : node.textAnchor === 'end' ? 'right' : 'left';
        this.ctx.fillText(node.text, node.x, node.y);
      }
      this.ctx.restore();
    }
  }

  private drawDiagram(): void {
    const diagram = this.resolved();
    const width = this.ctx.width;
    const height = this.ctx.height;
    if (width <= 0 || height <= 0) return;
    this.ctx.clearRect(0, 0, width, height);
    const scaleX = width / diagram.viewBoxW;
    const scaleY = height / diagram.viewBoxH;
    const scale = Math.min(scaleX, scaleY);
    const offsetX = (width - diagram.viewBoxW * scale) / 2 - diagram.viewBoxX * scale;
    const offsetY = (height - diagram.viewBoxH * scale) / 2 - diagram.viewBoxY * scale;
    this.ctx.save();
    this.ctx.translate(offsetX, offsetY);
    this.ctx.scale(scale, scale);
    this.drawNodes(diagram.nodes, this.env.dark);
    this.ctx.restore();
  }

  build() {
    Column({ space: 8 }) {
      if (this.resolved().title) {
        Text(this.resolved().title)
          .fontSize(Tokens.typeSize('label', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.v35InkTertiary)
          .width('100%')
      }
      Canvas(this.ctx)
        .width('100%')
        .aspectRatio(this.resolved().aspectRatio)
        .constraintSize({ minHeight: 56, maxHeight: 280 })
        .backgroundColor(Color.Transparent)
        .accessibilityText(this.resolved().alt)
        .onReady((): void => {
          this.canvasReady = true;
          this.drawDiagram();
        })
        .id('assistant.v14.diagram.canvas')
      if (this.resolved().alt) {
        Text(this.resolved().alt)
          .fontSize(Tokens.typeSize('label', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.v35InkTertiary)
          .width('100%')
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .id('assistant.v14.diagram')
  }
}

/** UI v14 `formula`: frameless editorial math formula (Slate-Indigo numerator, Ochre-Sand denominator, Teal-Sage result wash). */
@ComponentV2
export struct AssistantFormulaView {
  @Require @Param model: ExtensionPresentation;
  @Require @Param item: ExtensionViewRecord;
  @Param compact: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private resolved(): ResolvedFormula {
    const _rev = this.model.dataModelRevision || 0;
    return resolveFormula(this.item, currentDataModel(this.model));
  }

  private termStyle(term: ResolvedFormulaTerm, role: 'numerator' | 'denominator' | 'result' | 'inline') {
    return resolveV14FormulaTermColors(role, term.tone, term.color, this.env.dark);
  }

  @Builder
  private renderTerm(term: ResolvedFormulaTerm) {
    if (term.kind === 'fraction') {
      Column({ space: 4 }) {
        Row({ space: 4 }) {
          ForEach(term.num, (child: ResolvedFormulaTerm) => {
            this.renderLeafTerm(child, 'numerator')
          }, (child: ResolvedFormulaTerm, idx: number) => 'num:' + String(idx) + ':' + child.text)
        }
        .alignItems(VerticalAlign.Center)
        .padding({ left: 6, right: 6 })
        // Mathematical fraction vinculum hairline (not a card divider)
        Row()
          .height(1)
          .width('100%')
          .backgroundColor(Colors.v35FractionLine)
        Row({ space: 4 }) {
          ForEach(term.den, (child: ResolvedFormulaTerm) => {
            this.renderLeafTerm(child, 'denominator')
          }, (child: ResolvedFormulaTerm, idx: number) => 'den:' + String(idx) + ':' + child.text)
        }
        .alignItems(VerticalAlign.Center)
        .padding({ left: 6, right: 6 })
      }
      .alignItems(HorizontalAlign.Center)
      .padding({ left: 2, right: 2 })
    } else if (term.kind === 'group') {
      Row({ space: 4 }) {
        ForEach(term.children, (child: ResolvedFormulaTerm) => {
          this.renderLeafTerm(child, 'inline')
        }, (child: ResolvedFormulaTerm, idx: number) => 'grp:' + String(idx) + ':' + child.text)
      }
      .padding({ left: 6, right: 6, top: 2, bottom: 2 })
      .backgroundColor(Colors.v35Wash)
      .borderRadius(7)
      .alignItems(VerticalAlign.Center)
    } else {
      this.renderLeafTerm(term, term.kind === 'value' ? 'result' : 'inline')
    }
  }

  @Builder
  private renderLeafTerm(term: ResolvedFormulaTerm, role: 'numerator' | 'denominator' | 'result' | 'inline') {
    Row({ space: 1 }) {
      Text(term.text)
        .fontSize(
          term.kind === 'symbol'
            ? Tokens.typeSize('bodyReading', this.compact || this.env.isCompactSlab)
            : Tokens.typeSize('caption', this.compact || this.env.isCompactSlab)
        )
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontFamily(term.kind === 'symbol' ? 'serif' : 'monospace')
        .fontStyle(term.kind === 'symbol' ? FontStyle.Italic : FontStyle.Normal)
        .fontWeight(
          role === 'result' ? FontWeight.Bold : (term.kind === 'value' || term.kind === 'symbol' ? FontWeight.Medium : FontWeight.Normal)
        )
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(
          term.kind === 'op'
            ? Colors.v35InkTertiary
            : (term.kind === 'symbol' ? Colors.v35Ink : this.termStyle(term, role).inkHex)
        )
      if (term.sub) {
        Text(term.sub)
          .fontSize(Tokens.typeSize('badge', true))
          .minFontScale(Tokens.typeMinScale('badge'))
          .maxFontScale(Tokens.typeMaxScale('badge'))
          .fontColor(Colors.v35InkSecondary)
          .margin({ top: 6 })
      }
      if (term.sup) {
        Text(term.sup)
          .fontSize(Tokens.typeSize('badge', true))
          .minFontScale(Tokens.typeMinScale('badge'))
          .maxFontScale(Tokens.typeMaxScale('badge'))
          .fontColor(Colors.v35InkSecondary)
          .margin({ bottom: 6 })
      }
    }
    .padding(role === 'result' ? { left: 10, right: 10, top: 3, bottom: 3 } : 0)
    .backgroundColor(role === 'result' ? this.termStyle(term, role).washHex : Color.Transparent)
    .borderRadius(role === 'result' ? 8 : 0)
    .alignItems(VerticalAlign.Center)
  }

  build() {
    Column({ space: 10 }) {
      if (this.resolved().title) {
        Text(this.resolved().title)
          .fontSize(Tokens.typeSize('label', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.v35InkTertiary)
          .width('100%')
      }
      // Frameless formula layout: zero wrapper box, wraps cleanly on narrow screens
      Flex({
        wrap: FlexWrap.Wrap,
        alignItems: ItemAlign.Center,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(8), cross: LengthMetrics.vp(8) }
      }) {
        ForEach(this.resolved().terms, (term: ResolvedFormulaTerm) => {
          this.renderTerm(term)
        }, (term: ResolvedFormulaTerm, idx: number) => 'term:' + String(idx) + ':' + term.kind + ':' + term.text)
      }
      .width('100%')
      .padding({ top: 2, bottom: 2 })
      if (this.resolved().caption) {
        Text(this.resolved().caption)
          .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.v35InkTertiary)
          .width('100%')
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .id('assistant.v14.formula')
  }
}

/** UI v14 `control_bar`: matte-ink borderless segmented pills and Slate-Indigo flat slider bound to `View.model`. */
@ComponentV2
export struct AssistantControlBarView {
  @Require @Param model: ExtensionPresentation;
  @Require @Param item: ExtensionViewRecord;
  @Param compact: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private resolved(): ResolvedControlBar | undefined {
    return resolveControlBar(this.item);
  }

  private currentValue(bind: string): Object | undefined {
    const _rev = this.model.dataModelRevision || 0;
    const data = currentDataModel(this.model);
    return data[bind];
  }

  private currentNumeric(bar: ResolvedControlBar): number {
    const cur = this.currentValue(bar.bind);
    if (typeof cur === 'number' && Number.isFinite(cur as number)) {
      return Math.max(bar.min, Math.min(bar.max, cur as number));
    }
    return bar.min;
  }

  private optionSelected(bar: ResolvedControlBar, opt: ResolvedControlBarOption, idx: number): boolean {
    const cur = this.currentValue(bar.bind);
    if (cur === undefined) return idx === 0;
    return cur === opt.value;
  }

  private selectValue(bind: string, value: string | number | boolean): void {
    Haptics.selection();
    this.model.setDataModelValue?.(bind, value as Object);
  }

  build() {
    Column({ space: 8 }) {
      if (this.resolved()) {
        if (this.resolved()!.kind === 'pills') {
          Column({ space: 8 }) {
            if (this.resolved()!.label) {
              Text(this.resolved()!.label)
                .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.v35InkSecondary)
                .width('100%')
            }
            // Borderless inset groove with matte-ink active pill
            Flex({
              wrap: FlexWrap.Wrap,
              alignItems: ItemAlign.Center,
              alignContent: FlexAlign.Center,
              space: { main: LengthMetrics.vp(2), cross: LengthMetrics.vp(4) }
            }) {
              ForEach(this.resolved()!.options, (opt: ResolvedControlBarOption, idx: number) => {
                // The label is a Text child so the pill's digits keep tabular numerals:
                // fontFeature is a text attribute, not a ButtonAttribute one.
                Button({ type: ButtonType.Capsule, stateEffect: true }) {
                  Text(opt.label)
                    .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontWeight(FontWeight.Medium)
                    .fontFeature(Tokens.tabularNumerals)
                    .fontColor(this.optionSelected(this.resolved()!, opt, idx) ? Colors.v35InkInverse : Colors.v35InkTertiary)
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                }
                .backgroundColor(this.optionSelected(this.resolved()!, opt, idx) ? Colors.v35Ink : Color.Transparent)
                .constraintSize({ minHeight: 32 })
                .responseRegion(ButtonStyles.barTouchRegion(32))
                .padding({ left: 13, right: 13, top: 5, bottom: 5 })
                .onClick((): void => {
                  this.selectValue(this.resolved()!.bind, opt.value);
                })
              }, (opt: ResolvedControlBarOption, idx: number) => String(idx) + ':' + opt.label + ':' + String(opt.value))
            }
            .padding(3)
            .backgroundColor(Colors.v35Inset)
            .borderRadius(Tokens.radiusCapsule)
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
        } else if (this.resolved()!.kind === 'slider') {
          Column({ space: 6 }) {
            Row({ space: Tokens.gap }) {
              Text(this.resolved()!.label || this.resolved()!.bind)
                .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.v35InkSecondary)
                .layoutWeight(1)
              Row({ space: 3 }) {
                Text(String(this.currentNumeric(this.resolved()!)))
                  .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontFamily('monospace')
                  .fontFeature(Tokens.tabularNumerals)
                  .fontWeight(FontWeight.Bold)
                  .fontColor(Colors.v35Ink)
                if (this.resolved()!.unit) {
                  Text(this.resolved()!.unit)
                    .fontSize(Tokens.typeSize('label', this.compact || this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontFamily('monospace')
                    .fontColor(Colors.v35InkTertiary)
                }
              }
              .alignItems(VerticalAlign.Bottom)
            }
            .width('100%')
            .alignItems(VerticalAlign.Center)

            Slider({
              value: this.currentNumeric(this.resolved()!),
              min: this.resolved()!.min,
              max: this.resolved()!.max,
              step: this.resolved()!.step
            })
              .width('100%')
              .selectedColor(Colors.v35SlateIndigo)
              .blockColor(Colors.v35SlateIndigo)
              .trackColor(Colors.v35Track)
              .trackThickness(3)
              .onChange((val: number): void => {
                this.selectValue(this.resolved()!.bind, val);
              })

            Row() {
              Text(String(this.resolved()!.min) + (this.resolved()!.unit ? ' ' + this.resolved()!.unit : ''))
                .fontSize(Tokens.typeSize('badge', this.compact || this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('badge'))
                .maxFontScale(Tokens.typeMaxScale('badge'))
                .fontFamily('monospace')
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.v35InkTertiary)
              Blank().layoutWeight(1)
              Text(String(this.resolved()!.max) + (this.resolved()!.unit ? ' ' + this.resolved()!.unit : ''))
                .fontSize(Tokens.typeSize('badge', this.compact || this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('badge'))
                .maxFontScale(Tokens.typeMaxScale('badge'))
                .fontFamily('monospace')
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.v35InkTertiary)
            }
            .width('100%')
          }
          .width('100%')
        }
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .id('assistant.v14.control_bar')
  }
}
