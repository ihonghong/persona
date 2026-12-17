import { LengthMetrics } from '@kit.ArkUI';
import type { ExtensionViewRecord } from '../core/ExtensionViewTree';
import {
  annotationText,
  axisModel,
  axisOfSeries,
  buildAreaCurveRuns,
  buildChartAccessibilitySummary,
  buildChartReadout,
  buildLineCurveRuns,
  compactChartNumber,
  dotsFit,
  drawChartSeries,
  edgeLabels,
  estimateLabelWidth,
  hasAxisContent,
  layoutAreas,
  layoutBars,
  layoutReferenceLabels,
  linearScale,
  nearestCategoryIndex,
  normalizeChartV17,
  resolveChartSeriesColors,
  resolveChartToneColor,
  thinLabels,
  usesRightAxis,
  valueRuns
} from '../core/AssistantChartV17';
import type {
  ChartV17Axis,
  ChartV17AxisScale,
  ChartV17CubicSegment,
  ChartV17Readout,
  ChartV17ReadoutRow,
  ChartV17ReferenceLabelInput,
  DrawChartV17Series,
  NormalizedChartV17
} from '../core/AssistantChartV17';
import { resolveV35Palette } from '../core/ViewV14Render';
import { Colors } from '../design/Colors';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

const TICK_FONT: number = 11.5;
const LABEL_AREA_H: number = 22;
const PLOT_TOP_PAD: number = 8;

interface IsolatedAreaPoint {
  readonly x: number;
  readonly y: number;
  readonly color: string;
}

interface PlotGeometry {
  readonly plotX: number;
  readonly plotW: number;
  readonly plotRight: number;
  readonly plotBottom: number;
  readonly banded: boolean;
  readonly band: number;
  readonly pad: number;
  readonly xs: number[];
  readonly leftContent: boolean;
  readonly rightActive: boolean;
  readonly leftAxis: ChartV17AxisScale;
  readonly rightAxis: ChartV17AxisScale;
}

/**
 * Native Canvas + touch inspection renderer for UI v17 XY charts:
 * mixed bar/line/area series, independent left/right axes, reference lines & bands, and missing-point gaps.
 */
@ComponentV2
export struct AssistantChartV17View {
  @Require @Param item: ExtensionViewRecord;
  @Param compact: boolean = false;
  @Param dark: boolean = false;
  @Local private plotWidth: number = 0;
  @Local private inspectedIndex: number = -1;
  @Local private env: NativeEnvironment = nativeEnvironment;
  private ctx: CanvasRenderingContext2D = new CanvasRenderingContext2D(new RenderingContextSettings(true));
  private canvasReady: boolean = false;
  private lastShapeKey: string = '';

  private chartData(): NormalizedChartV17 {
    return normalizeChartV17(this.item);
  }

  private shapeSignature(chart: NormalizedChartV17): string {
    const parts: string[] = [chart.kind, String(chart.stacked), chart.labels.join('\u0000')];
    for (let i = 0; i < chart.series.length; i++) {
      const s = chart.series[i];
      parts.push((s.kind || chart.kind) + ':' + (s.axis || 'left') + ':' + String(s.points.length));
    }
    return parts.join('|');
  }

  @Monitor('item', 'compact', 'dark', 'plotWidth', 'inspectedIndex')
  onChartStateChanged(): void {
    const chart = this.chartData();
    const shape = this.shapeSignature(chart);
    if (shape !== this.lastShapeKey) {
      this.lastShapeKey = shape;
      if (this.inspectedIndex >= chart.labels.length) {
        this.inspectedIndex = -1;
      }
    }
    this.paint();
  }

  private plotHeight(): number {
    return this.compact ? 116 : 168;
  }

  private totalCanvasHeight(): number {
    return this.plotHeight() + LABEL_AREA_H;
  }

  private axisTickColumnWidth(ticks: readonly number[]): number {
    if (this.compact) return 0;
    let maxW = 30;
    for (let i = 0; i < ticks.length; i++) {
      const w = estimateLabelWidth(compactChartNumber(ticks[i]), TICK_FONT) + 10;
      if (w > maxW) maxW = w;
    }
    return Math.ceil(maxW);
  }

  private computeGeometry(chart: NormalizedChartV17, totalWidth: number): PlotGeometry {
    const tickCount = this.compact ? 2 : 4;
    const leftContent = hasAxisContent(chart, 'left');
    const rightActive = usesRightAxis(chart);
    const leftAxis = axisModel(chart, 'left', tickCount);
    const rightAxis = axisModel(chart, 'right', tickCount);
    const leftW = rightActive && leftContent ? this.axisTickColumnWidth(leftAxis.ticks) : 0;
    const rightW = this.axisTickColumnWidth((rightActive ? rightAxis : leftAxis).ticks);
    const plotX = leftW;
    const plotW = Math.max(0, totalWidth - leftW - rightW);
    const plotRight = plotX + plotW;
    const plotBottom = this.plotHeight();

    const drawn = drawChartSeries(chart);
    let banded = false;
    for (let i = 0; i < drawn.length; i++) {
      if (drawn[i].kind === 'bar') {
        banded = true;
        break;
      }
    }
    const n = chart.labels.length;
    const band = n > 0 ? plotW / n : 0;
    const pad = this.compact ? 4 : 6;
    const xs: number[] = [];
    for (let i = 0; i < n; i++) {
      if (banded) {
        xs.push(plotX + band * (i + 0.5));
      } else if (n === 1) {
        xs.push(plotX + plotW / 2);
      } else {
        xs.push(plotX + pad + (i * Math.max(0, plotW - 2 * pad)) / (n - 1));
      }
    }
    return {
      plotX: plotX,
      plotW: plotW,
      plotRight: plotRight,
      plotBottom: plotBottom,
      banded: banded,
      band: band,
      pad: pad,
      xs: xs,
      leftContent: leftContent,
      rightActive: rightActive,
      leftAxis: leftAxis,
      rightAxis: rightAxis
    };
  }

  private yForAxis(geom: PlotGeometry, side: ChartV17Axis, val: number): number {
    const scale = side === 'right' ? geom.rightAxis : geom.leftAxis;
    return linearScale(scale.lo, scale.hi, geom.plotBottom, PLOT_TOP_PAD, val);
  }

  private zeroForAxis(geom: PlotGeometry, side: ChartV17Axis): number {
    const scale = side === 'right' ? geom.rightAxis : geom.leftAxis;
    const clampedZero = Math.max(scale.lo, Math.min(scale.hi, 0));
    return linearScale(scale.lo, scale.hi, geom.plotBottom, PLOT_TOP_PAD, clampedZero);
  }

  private strokeCubicSegments(segments: readonly ChartV17CubicSegment[], continuePath: boolean = false): void {
    if (segments.length === 0) return;
    if (!continuePath) {
      this.ctx.moveTo(segments[0].x0, segments[0].y0);
    } else {
      this.ctx.lineTo(segments[0].x0, segments[0].y0);
    }
    for (let i = 0; i < segments.length; i++) {
      const s = segments[i];
      this.ctx.bezierCurveTo(s.cx1, s.cy1, s.cx2, s.cy2, s.x1, s.y1);
    }
  }

  private fillBarPath(x: number, w: number, base: number, end: number, r: number, round: boolean): void {
    const h = Math.abs(end - base);
    const rr = round ? Math.min(r, w / 2, h) : 0;
    const shoulder = end <= base ? end + rr : end - rr;
    this.ctx.beginPath();
    this.ctx.moveTo(x, base);
    this.ctx.lineTo(x, shoulder);
    if (rr > 0) {
      this.ctx.quadraticCurveTo(x, end, x + rr, end);
      this.ctx.lineTo(x + w - rr, end);
      this.ctx.quadraticCurveTo(x + w, end, x + w, shoulder);
    } else {
      this.ctx.lineTo(x + w, end);
    }
    this.ctx.lineTo(x + w, base);
    this.ctx.closePath();
    this.ctx.fill();
  }

  private paint(): void {
    if (!this.canvasReady) return;
    const width = this.plotWidth > 0 ? this.plotWidth : this.ctx.width;
    const totalH = this.totalCanvasHeight();
    if (width <= 0 || totalH <= 0) return;
    this.ctx.clearRect(0, 0, width, totalH);

    const chart = this.chartData();
    const n = chart.labels.length;
    if (n === 0 || chart.series.length === 0) return;

    const geom = this.computeGeometry(chart, width);
    if (geom.plotW <= 4) return;

    const isDark = this.dark || this.env.dark;
    const palette = resolveV35Palette(isDark);
    const colors = resolveChartSeriesColors(chart.series, isDark);
    const gridHairline = isDark ? 'rgba(255,255,255,0.10)' : 'rgba(24,24,27,0.08)';
    const zeroHairline = isDark ? 'rgba(255,255,255,0.22)' : 'rgba(24,24,27,0.18)';

    // 1. Reference bands
    for (let i = 0; i < chart.referenceBands.length; i++) {
      const band = chart.referenceBands[i];
      const y1 = this.yForAxis(geom, band.axis, band.from);
      const y2 = this.yForAxis(geom, band.axis, band.to);
      const top = Math.min(y1, y2);
      const h = Math.abs(y2 - y1);
      if (h <= 0) continue;
      this.ctx.save();
      this.ctx.globalAlpha = isDark ? 0.13 : 0.08;
      this.ctx.fillStyle = resolveChartToneColor(band.tone, isDark);
      this.ctx.fillRect(geom.plotX, top, geom.plotW, h);
      this.ctx.restore();
    }

    // 2. Grid lines and axis tick labels
    const gridSide: ChartV17Axis = geom.leftContent ? 'left' : 'right';
    const gridAxis = geom.leftContent ? geom.leftAxis : geom.rightAxis;
    if (!this.compact) {
      this.ctx.save();
      this.ctx.font = String(TICK_FONT) + 'px sans-serif';
      this.ctx.textBaseline = 'middle';
      for (let i = 0; i < gridAxis.ticks.length; i++) {
        const tick = gridAxis.ticks[i];
        const yy = this.yForAxis(geom, gridSide, tick);
        this.ctx.strokeStyle = tick === 0 ? zeroHairline : gridHairline;
        this.ctx.lineWidth = 1;
        this.ctx.beginPath();
        this.ctx.moveTo(geom.plotX, yy);
        this.ctx.lineTo(geom.plotRight, yy);
        this.ctx.stroke();

        if (geom.rightActive && geom.leftContent) {
          this.ctx.fillStyle = palette.inkTertiary;
          this.ctx.textAlign = 'right';
          this.ctx.fillText(compactChartNumber(tick), geom.plotX - 5, yy);
        }
      }
      const rightTicksAxis = geom.rightActive ? geom.rightAxis : geom.leftAxis;
      const rightTicksSide: ChartV17Axis = geom.rightActive ? 'right' : 'left';
      this.ctx.fillStyle = palette.inkTertiary;
      this.ctx.textAlign = 'left';
      for (let i = 0; i < rightTicksAxis.ticks.length; i++) {
        const tick = rightTicksAxis.ticks[i];
        const yy = this.yForAxis(geom, rightTicksSide, tick);
        this.ctx.fillText(compactChartNumber(tick), geom.plotRight + 5, yy);
      }
      this.ctx.restore();
    } else {
      const compactSides: ChartV17Axis[] = [];
      if (geom.leftContent) compactSides.push('left');
      if (geom.rightActive) compactSides.push('right');
      for (let si = 0; si < compactSides.length; si++) {
        const side = compactSides[si];
        const scale = side === 'right' ? geom.rightAxis : geom.leftAxis;
        if (scale.lo <= 0 && scale.hi >= 0) {
          const yy = this.zeroForAxis(geom, side);
          this.ctx.save();
          this.ctx.strokeStyle = zeroHairline;
          this.ctx.lineWidth = 1;
          this.ctx.beginPath();
          this.ctx.moveTo(geom.plotX, yy);
          this.ctx.lineTo(geom.plotRight, yy);
          this.ctx.stroke();
          this.ctx.restore();
        }
      }
    }

    // 3. Inspected category band behind bars
    if (this.inspectedIndex >= 0 && this.inspectedIndex < n && geom.banded) {
      this.ctx.save();
      this.ctx.fillStyle = isDark ? 'rgba(255,255,255,0.06)' : 'rgba(24,24,27,0.05)';
      this.ctx.fillRect(geom.plotX + geom.band * this.inspectedIndex, PLOT_TOP_PAD - 2, geom.band, geom.plotBottom - PLOT_TOP_PAD + 2);
      this.ctx.restore();
    }

    // 4. Bars (grouped / stacked per axis)
    const barGroups = layoutBars(chart);
    const barSlotCount = barGroups.length;
    const barW = barSlotCount > 0
      ? Math.max(1, Math.min(this.compact ? 16 : 24, (geom.band * (this.compact ? 0.66 : 0.62) - 2 * (barSlotCount - 1)) / barSlotCount))
      : 0;
    const barRadius = this.compact ? 3 : 4;
    for (let gi = 0; gi < barGroups.length; gi++) {
      const group = barGroups[gi];
      for (let i = 0; i < group.spans.length && i < n; i++) {
        const col = group.spans[i];
        for (let bi = 0; bi < col.length; bi++) {
          const span = col[bi];
          const member = group.members[span.series];
          if (!member) continue;
          const x = geom.xs[i] - (barSlotCount * barW + 2 * (barSlotCount - 1)) / 2 + group.slot * (barW + 2);
          let base = this.yForAxis(geom, member.axis, span.from);
          let end = this.yForAxis(geom, member.axis, span.to);
          if (Math.abs(end - base) < 0.5) continue;
          const dir = end < base ? -1 : 1;
          if (chart.stacked && span.from !== 0) base += dir;
          if (chart.stacked && !span.end) end -= dir;
          if ((end - base) * dir <= 0) continue;
          this.ctx.save();
          this.ctx.fillStyle = colors[member.index];
          this.fillBarPath(x, barW, base, end, barRadius, span.end);
          this.ctx.restore();
        }
      }
    }

    // 5. Area series (per continuous run between missing gaps)
    const areaGroups = layoutAreas(chart);
    const areaAlpha = chart.stacked ? 0.32 : chart.series.length > 1 ? 0.14 : 0.2;
    const isolatedAreaPoints: IsolatedAreaPoint[] = [];
    for (let gi = 0; gi < areaGroups.length; gi++) {
      const group = areaGroups[gi];
      for (let mi = 0; mi < group.members.length; mi++) {
        const member = group.members[mi];
        const bands = group.bands[mi] || [];
        const axis = member.axis === 'right' ? geom.rightAxis : geom.leftAxis;
        const runs = buildAreaCurveRuns(member.source, bands, geom.xs, axis, PLOT_TOP_PAD, geom.plotBottom, n);
        const color = colors[member.index];
        for (let ri = 0; ri < runs.length; ri++) {
          const run = runs[ri];
          if (run.indexes.length === 1) {
            const idx = run.indexes[0];
            if (idx < bands.length) {
              isolatedAreaPoints.push({
                x: geom.xs[idx],
                y: this.yForAxis(geom, member.axis, bands[idx].to),
                color: color
              });
            }
            continue;
          }
          if (run.lineSegments.length > 0 && run.bottomSegmentsReverse.length > 0) {
            this.ctx.save();
            this.ctx.globalAlpha = areaAlpha;
            this.ctx.fillStyle = color;
            this.ctx.beginPath();
            this.strokeCubicSegments(run.lineSegments, false);
            this.strokeCubicSegments(run.bottomSegmentsReverse, true);
            this.ctx.closePath();
            this.ctx.fill();
            this.ctx.restore();

            this.ctx.save();
            this.ctx.strokeStyle = color;
            this.ctx.lineWidth = 2;
            this.ctx.lineJoin = 'round';
            this.ctx.lineCap = 'round';
            this.ctx.beginPath();
            this.strokeCubicSegments(run.lineSegments, false);
            this.ctx.stroke();
            this.ctx.restore();
          }
        }
      }
    }

    // 6. Line series (per continuous run between missing gaps)
    const drawn = drawChartSeries(chart);
    for (let di = 0; di < drawn.length; di++) {
      const member = drawn[di];
      if (member.kind !== 'line') continue;
      const axis = member.axis === 'right' ? geom.rightAxis : geom.leftAxis;
      const runs = buildLineCurveRuns(member.source, geom.xs, axis, PLOT_TOP_PAD, geom.plotBottom, n);
      const color = colors[member.index];
      const zeroY = this.zeroForAxis(geom, member.axis);
      for (let ri = 0; ri < runs.length; ri++) {
        const run = runs[ri];
        if (run.indexes.length < 2 || run.lineSegments.length === 0) continue;
        if (chart.series.length === 1) {
          const firstX = geom.xs[run.indexes[0]];
          const lastX = geom.xs[run.indexes[run.indexes.length - 1]];
          this.ctx.save();
          this.ctx.globalAlpha = 0.1;
          this.ctx.fillStyle = color;
          this.ctx.beginPath();
          this.strokeCubicSegments(run.lineSegments, false);
          this.ctx.lineTo(lastX, zeroY);
          this.ctx.lineTo(firstX, zeroY);
          this.ctx.closePath();
          this.ctx.fill();
          this.ctx.restore();
        }
        this.ctx.save();
        this.ctx.strokeStyle = color;
        this.ctx.lineWidth = 2;
        this.ctx.lineJoin = 'round';
        this.ctx.lineCap = 'round';
        this.ctx.beginPath();
        this.strokeCubicSegments(run.lineSegments, false);
        this.ctx.stroke();
        this.ctx.restore();
      }
    }

    // 7. Dashed reference lines
    for (let i = 0; i < chart.referenceLines.length; i++) {
      const line = chart.referenceLines[i];
      const yy = this.yForAxis(geom, line.axis, line.value);
      this.ctx.save();
      this.ctx.strokeStyle = resolveChartToneColor(line.tone, isDark);
      this.ctx.lineWidth = 1.5;
      this.ctx.setLineDash([4, 4]);
      this.ctx.beginPath();
      this.ctx.moveTo(geom.plotX, yy);
      this.ctx.lineTo(geom.plotRight, yy);
      this.ctx.stroke();
      this.ctx.setLineDash([]);
      this.ctx.restore();
    }

    // 8. Collision-free reference labels (hidden while inspecting, drawn below data dots)
    if (this.inspectedIndex < 0) {
      const labelRoom = Math.max(0, Math.min(140, geom.plotW / 2 - 8));
      const labelInputs: ChartV17ReferenceLabelInput[] = [];
      for (let i = 0; i < chart.referenceBands.length; i++) {
        const band = chart.referenceBands[i];
        if (!band.label) continue;
        const labelStr = annotationText(band.label, labelRoom, TICK_FONT);
        if (!labelStr) continue;
        const topY = Math.min(this.yForAxis(geom, band.axis, band.from), this.yForAxis(geom, band.axis, band.to));
        labelInputs.push({
          id: 'band-' + String(i),
          kind: 'band',
          axis: band.axis,
          y: topY + 12,
          text: labelStr,
          title: band.label
        });
      }
      for (let i = 0; i < chart.referenceLines.length; i++) {
        const line = chart.referenceLines[i];
        if (!line.label) continue;
        const labelStr = annotationText(line.label, labelRoom, TICK_FONT);
        if (!labelStr) continue;
        const yy = this.yForAxis(geom, line.axis, line.value);
        labelInputs.push({
          id: 'line-' + String(i),
          kind: 'line',
          axis: line.axis,
          y: yy < PLOT_TOP_PAD + 14 ? yy + 12 : yy - 5,
          text: labelStr,
          title: line.label
        });
      }
      const placed = layoutReferenceLabels(labelInputs, PLOT_TOP_PAD, geom.plotBottom);
      this.ctx.save();
      this.ctx.font = String(TICK_FONT) + 'px sans-serif';
      this.ctx.textBaseline = 'alphabetic';
      for (let i = 0; i < placed.length; i++) {
        const lbl = placed[i];
        if (!lbl.visible) continue;
        const x = lbl.axis === 'right' ? geom.plotRight - 4 : geom.plotX + 4;
        this.ctx.textAlign = lbl.axis === 'right' ? 'right' : 'left';
        this.ctx.lineWidth = 3;
        this.ctx.lineJoin = 'round';
        this.ctx.strokeStyle = palette.card;
        this.ctx.strokeText(lbl.text, x, lbl.placedY);
        this.ctx.fillStyle = isDark ? palette.ink : palette.inkSecondary;
        this.ctx.fillText(lbl.text, x, lbl.placedY);
      }
      this.ctx.restore();
    }

    // 9. Line dots + isolated area dots
    const every = dotsFit(n, Math.max(0, geom.plotW - 2 * geom.pad));
    for (let di = 0; di < drawn.length; di++) {
      const member = drawn[di];
      if (member.kind !== 'line') continue;
      const runs = valueRuns(member.source.points, n);
      const valid: number[] = [];
      const isolated = new Set<number>();
      for (let ri = 0; ri < runs.length; ri++) {
        for (let j = 0; j < runs[ri].length; j++) valid.push(runs[ri][j]);
        if (runs[ri].length === 1) isolated.add(runs[ri][0]);
      }
      const lastIdx = valid.length > 0 ? valid[valid.length - 1] : -1;
      const color = colors[member.index];
      for (let vi = 0; vi < valid.length; vi++) {
        const idx = valid[vi];
        if (!every && idx !== lastIdx && !isolated.has(idx)) continue;
        const cx = geom.xs[idx];
        const cy = this.yForAxis(geom, member.axis, member.source.points[idx].value);
        const radius = idx === lastIdx ? (this.compact ? 3 : 3.5) : (this.compact ? 2 : 2.5);
        this.ctx.save();
        this.ctx.beginPath();
        this.ctx.arc(cx, cy, radius, 0, Math.PI * 2);
        this.ctx.fillStyle = color;
        this.ctx.fill();
        this.ctx.strokeStyle = palette.card;
        this.ctx.lineWidth = 1.5;
        this.ctx.stroke();
        this.ctx.restore();
      }
    }
    for (let i = 0; i < isolatedAreaPoints.length; i++) {
      const pt = isolatedAreaPoints[i];
      this.ctx.save();
      this.ctx.beginPath();
      this.ctx.arc(pt.x, pt.y, 3, 0, Math.PI * 2);
      this.ctx.fillStyle = pt.color;
      this.ctx.fill();
      this.ctx.strokeStyle = palette.card;
      this.ctx.lineWidth = 1.5;
      this.ctx.stroke();
      this.ctx.restore();
    }

    // 10. Inspection crosshair & active point rings for line/area series
    let hasLineOrArea = false;
    for (let di = 0; di < drawn.length; di++) {
      if (drawn[di].kind === 'line' || drawn[di].kind === 'area') {
        hasLineOrArea = true;
        break;
      }
    }
    if (this.inspectedIndex >= 0 && this.inspectedIndex < n && hasLineOrArea) {
      const at = this.inspectedIndex;
      const crossX = geom.xs[at];
      this.ctx.save();
      this.ctx.strokeStyle = palette.inkTertiary;
      this.ctx.lineWidth = 1;
      this.ctx.beginPath();
      this.ctx.moveTo(crossX, PLOT_TOP_PAD);
      this.ctx.lineTo(crossX, geom.plotBottom);
      this.ctx.stroke();
      this.ctx.restore();

      const areas = layoutAreas(chart);
      for (let di = 0; di < drawn.length; di++) {
        const member = drawn[di];
        if (member.kind !== 'line' && member.kind !== 'area') continue;
        const p = at < member.source.points.length ? member.source.points[at] : undefined;
        if (!p || p.missing) continue;
        let val = p.value;
        if (member.kind === 'area') {
          let found = false;
          for (let gi = 0; gi < areas.length && !found; gi++) {
            for (let mi = 0; mi < areas[gi].members.length; mi++) {
              if (areas[gi].members[mi].index === member.index && at < areas[gi].bands[mi].length) {
                val = areas[gi].bands[mi][at].to;
                found = true;
                break;
              }
            }
          }
        }
        if (!Number.isFinite(val)) continue;
        const cy = this.yForAxis(geom, member.axis, val);
        this.ctx.save();
        this.ctx.beginPath();
        this.ctx.arc(crossX, cy, 4, 0, Math.PI * 2);
        this.ctx.fillStyle = colors[member.index];
        this.ctx.fill();
        this.ctx.strokeStyle = palette.card;
        this.ctx.lineWidth = 2;
        this.ctx.stroke();
        this.ctx.restore();
      }
    }

    // 11. X-axis category labels
    const localXs: number[] = [];
    for (let i = 0; i < geom.xs.length; i++) localXs.push(geom.xs[i] - geom.plotX);
    const shown = this.compact
      ? edgeLabels(chart.labels, geom.plotW, TICK_FONT)
      : thinLabels(chart.labels, localXs, geom.plotW, TICK_FONT);
    this.ctx.save();
    this.ctx.font = String(TICK_FONT) + 'px sans-serif';
    this.ctx.textBaseline = 'alphabetic';
    for (let si = 0; si < shown.length; si++) {
      const idx = shown[si];
      const lblText = annotationText(chart.labels[idx], Math.max(24, geom.plotW - 12), TICK_FONT);
      const w = estimateLabelWidth(lblText, TICK_FONT);
      const local = geom.xs[idx] - geom.plotX;
      let tx = geom.xs[idx];
      let align: CanvasTextAlign = 'center';
      if (local - w / 2 < 0) {
        align = 'left';
        tx = geom.plotX;
      } else if (local + w / 2 > geom.plotW) {
        align = 'right';
        tx = geom.plotRight;
      }
      this.ctx.textAlign = align;
      this.ctx.fillStyle = palette.inkSecondary;
      this.ctx.globalAlpha = this.inspectedIndex >= 0 && this.inspectedIndex !== idx ? 0.55 : 1;
      this.ctx.fillText(lblText, tx, geom.plotBottom + 14);
    }
    this.ctx.restore();
  }

  private indexFromGesture(event: GestureEvent): number {
    if (!event.fingerList || event.fingerList.length === 0) return -1;
    const localX = event.fingerList[0].localX;
    if (!Number.isFinite(localX)) return -1;
    const width = this.plotWidth > 0 ? this.plotWidth : this.ctx.width;
    if (width <= 0) return -1;
    const chart = this.chartData();
    const geom = this.computeGeometry(chart, width);
    return nearestCategoryIndex(localX, geom.xs);
  }

  private handleTap(event: GestureEvent): void {
    const idx = this.indexFromGesture(event);
    if (idx < 0) return;
    Haptics.selection();
    this.inspectedIndex = this.inspectedIndex === idx ? -1 : idx;
  }

  private handlePan(event: GestureEvent): void {
    const idx = this.indexFromGesture(event);
    if (idx < 0 || idx === this.inspectedIndex) return;
    Haptics.selection();
    this.inspectedIndex = idx;
  }

  private readout(): ChartV17Readout | undefined {
    if (this.inspectedIndex < 0) return undefined;
    const chart = this.chartData();
    const isDark = this.dark || this.env.dark;
    const colors = resolveChartSeriesColors(chart.series, isDark);
    return buildChartReadout(chart, this.inspectedIndex, colors);
  }

  private legendSeries(): DrawChartV17Series[] {
    return drawChartSeries(this.chartData());
  }

  private seriesColors(): string[] {
    return resolveChartSeriesColors(this.chartData().series, this.dark || this.env.dark);
  }

  private accessibilitySummary(): string {
    const chart = this.chartData();
    return buildChartAccessibilitySummary(chart, {
      kindBar: tr('chart_v17_kind_bar'),
      kindLine: tr('chart_v17_kind_line'),
      kindArea: tr('chart_v17_kind_area'),
      titledTemplate: tr('chart_v17_titled'),
      summaryTemplate: tr('chart_v17_summary'),
      summarySeriesTemplate: tr('chart_v17_summary_series'),
      seriesSep: tr('chart_v17_series_sep'),
      referencesTemplate: tr('chart_v17_references'),
      referenceLineTemplate: tr('chart_v17_reference_line'),
      referenceLineLabeledTemplate: tr('chart_v17_reference_line_labeled'),
      referenceBandTemplate: tr('chart_v17_reference_band'),
      referenceBandLabeledTemplate: tr('chart_v17_reference_band_labeled')
    });
  }

  build() {
    Column({ space: Tokens.gap }) {
      if (this.chartData().title) {
        Text(this.chartData().title)
          .fontSize(Tokens.typeSize('cardTitle', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.env.fontScale, this.compact || this.env.isCompactSlab))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.v35Ink)
          .width('100%')
      }

      if (this.legendSeries().length > 1 || usesRightAxis(this.chartData())) {
        Flex({
          wrap: FlexWrap.Wrap,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.inset), cross: LengthMetrics.vp(Tokens.fine) }
        }) {
          ForEach(this.legendSeries(), (entry: DrawChartV17Series) => {
            Row({ space: Tokens.spaceSm }) {
              if (entry.kind === 'line') {
                Row()
                  .width(12)
                  .height(2.5)
                  .borderRadius(2)
                  .backgroundColor(this.seriesColors()[entry.index])
              } else {
                Row()
                  .width(8)
                  .height(8)
                  .borderRadius(2)
                  .backgroundColor(this.seriesColors()[entry.index])
              }
              Text(entry.source.name)
                .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.v35InkSecondary)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
              if (usesRightAxis(this.chartData()) && entry.axis === 'right') {
                Text(tr('chart_v17_right_axis_badge'))
                  .fontSize(Tokens.typeSize('badge', this.compact || this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('badge'))
                  .maxFontScale(Tokens.typeMaxScale('badge'))
                  .fontColor(Colors.v35InkTertiary)
                  .padding({ left: 4, right: 4, top: 1, bottom: 1 })
                  .backgroundColor(Colors.v35Wash)
                  .borderRadius(Tokens.radiusBadge)
              }
            }
            .alignItems(VerticalAlign.Center)
          }, (entry: DrawChartV17Series) => String(entry.index) + ':' + entry.source.name + ':' + entry.kind + ':' + entry.axis)
        }
        .width('100%')
      }

      if (!this.compact && (this.chartData().unit || (usesRightAxis(this.chartData()) && this.chartData().rightUnit))) {
        Row() {
          if (usesRightAxis(this.chartData()) && hasAxisContent(this.chartData(), 'left') && this.chartData().unit) {
            Text(this.chartData().unit)
              .fontSize(Tokens.typeSize('badge', this.compact || this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('badge'))
              .maxFontScale(Tokens.typeMaxScale('badge'))
              .fontColor(Colors.v35InkTertiary)
          }
          Blank().layoutWeight(1)
          if (usesRightAxis(this.chartData()) && this.chartData().rightUnit) {
            Text(this.chartData().rightUnit)
              .fontSize(Tokens.typeSize('badge', this.compact || this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('badge'))
              .maxFontScale(Tokens.typeMaxScale('badge'))
              .fontColor(Colors.v35InkTertiary)
          } else if (this.chartData().unit) {
            Text(this.chartData().unit)
              .fontSize(Tokens.typeSize('badge', this.compact || this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('badge'))
              .maxFontScale(Tokens.typeMaxScale('badge'))
              .fontColor(Colors.v35InkTertiary)
          }
        }
        .width('100%')
      }

      Stack() {
        Canvas(this.ctx)
          .width('100%')
          .height(this.totalCanvasHeight())
          .onReady((): void => {
            this.canvasReady = true;
            this.paint();
          })
          .onAreaChange((_: Area, nextArea: Area): void => {
            const w = Number(nextArea.width);
            if (Number.isFinite(w) && w > 0 && w !== this.plotWidth) {
              this.plotWidth = w;
            }
          })
      }
      .width('100%')
      .height(this.totalCanvasHeight())
      .gesture(TapGesture({ count: 1 }).onAction((event: GestureEvent): void => this.handleTap(event)))
      .parallelGesture(
        PanGesture({ fingers: 1, direction: PanDirection.Horizontal, distance: 4 })
          .onActionStart((event: GestureEvent): void => this.handlePan(event))
          .onActionUpdate((event: GestureEvent): void => this.handlePan(event))
      )
      .id('assistant.chart.v17.canvas')

      if (this.readout() !== undefined) {
        Column({ space: Tokens.fine }) {
          Text(this.readout()!.label)
            .fontSize(Tokens.typeSize('label', this.compact || this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.v35InkSecondary)
            .fontFeature(Tokens.tabularNumerals)
            .width('100%')
          ForEach(this.readout()!.rows, (row: ChartV17ReadoutRow) => {
            Row({ space: Tokens.spaceSm }) {
              if (row.kind === 'line') {
                Row()
                  .width(10)
                  .height(2)
                  .borderRadius(2)
                  .backgroundColor(row.color)
              } else {
                Row()
                  .width(8)
                  .height(8)
                  .borderRadius(2)
                  .backgroundColor(row.color)
              }
              if (row.name) {
                Text(row.name)
                  .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.v35InkSecondary)
                  .layoutWeight(1)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
              } else {
                Blank().layoutWeight(1)
              }
              Text(row.valueText)
                .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.v35Ink)
                .maxLines(1)
            }
            .width('100%')
            .alignItems(VerticalAlign.Center)
          }, (row: ChartV17ReadoutRow) => String(row.seriesIndex) + ':' + row.valueText)
        }
        .width('100%')
        .padding(Tokens.spaceM)
        .backgroundColor(Colors.v35Inset)
        .borderRadius(Tokens.radiusControl)
        .id('assistant.chart.v17.readout')
      }

      if (this.chartData().detail) {
        Text(this.chartData().detail)
          .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.compact || this.env.isCompactSlab))
          .fontColor(Colors.v35InkSecondary)
          .width('100%')
      }
    }
    .width('100%')
    .padding(Tokens.inset)
    .backgroundColor(Colors.v35Card)
    .borderRadius(Tokens.radiusCard)
    .alignItems(HorizontalAlign.Start)
    .accessibilityText(this.accessibilitySummary())
    .id('assistant.chart.v17')
  }
}
