/**
 * Pure TypeScript / ArkTS-strict UI v17 chart normalization, geometry, dual-axis scales,
 * monotone cubic curves, gap splitting, label placement, and UI v16 header thumbnail parsing.
 *
 * Zero ArkUI imports so Node host unit tests exercise every contract and calculation directly.
 */

import { resolveV35Palette } from './ViewV14Render.ts';

export type ChartV17Axis = 'left' | 'right';
export type ChartV17SeriesKind = 'bar' | 'line' | 'area';
export type ChartV17Tone = 'neutral' | 'positive' | 'caution' | 'danger';

export interface ChartV17Point {
  readonly label: string;
  readonly value: number;
  readonly display: string;
  readonly missing: boolean;
}

export interface ChartV17Series {
  readonly name: string;
  readonly tone: string;
  readonly color: string;
  readonly kind?: ChartV17SeriesKind;
  readonly axis?: ChartV17Axis;
  readonly points: ChartV17Point[];
}

export interface ChartV17ReferenceLine {
  readonly value: number;
  readonly label: string;
  readonly tone: ChartV17Tone;
  readonly axis: ChartV17Axis;
}

export interface ChartV17ReferenceBand {
  readonly from: number;
  readonly to: number;
  readonly label: string;
  readonly tone: ChartV17Tone;
  readonly axis: ChartV17Axis;
}

export interface NormalizedChartV17 {
  readonly kind: string;
  readonly title: string;
  readonly unit: string;
  readonly rightUnit: string;
  readonly detail: string;
  readonly stacked: boolean;
  readonly labels: string[];
  readonly series: ChartV17Series[];
  readonly referenceLines: ChartV17ReferenceLine[];
  readonly referenceBands: ChartV17ReferenceBand[];
}

export interface DrawChartV17Series {
  readonly source: ChartV17Series;
  readonly index: number;
  readonly kind: ChartV17SeriesKind;
  readonly axis: ChartV17Axis;
}

export interface ChartV17AxisScale {
  readonly lo: number;
  readonly hi: number;
  readonly ticks: number[];
}

export interface ChartV17BarSpan {
  readonly series: number;
  readonly from: number;
  readonly to: number;
  readonly end: boolean;
}

export interface ChartV17BarGroup {
  readonly members: DrawChartV17Series[];
  readonly spans: ChartV17BarSpan[][];
  readonly slot: number;
}

export interface ChartV17AreaBand {
  readonly from: number;
  readonly to: number;
  readonly missing: boolean;
}

export interface ChartV17AreaGroup {
  readonly members: DrawChartV17Series[];
  readonly bands: ChartV17AreaBand[][];
}

export interface ChartV17CubicSegment {
  readonly x0: number;
  readonly y0: number;
  readonly cx1: number;
  readonly cy1: number;
  readonly cx2: number;
  readonly cy2: number;
  readonly x1: number;
  readonly y1: number;
}

export interface ChartV17CurveRun {
  readonly indexes: number[];
  readonly lineSegments: ChartV17CubicSegment[];
  readonly bottomSegmentsReverse: ChartV17CubicSegment[];
}

export interface ChartV17ReferenceLabelInput {
  readonly id: string;
  readonly kind: 'line' | 'band';
  readonly axis: ChartV17Axis;
  readonly y: number;
  readonly text: string;
  readonly title: string;
}

export interface ChartV17PlacedReferenceLabel {
  readonly id: string;
  readonly kind: 'line' | 'band';
  readonly axis: ChartV17Axis;
  readonly y: number;
  readonly placedY: number;
  readonly text: string;
  readonly title: string;
  readonly visible: boolean;
}

export interface ChartV17ReadoutRow {
  readonly seriesIndex: number;
  readonly name: string;
  readonly valueText: string;
  readonly kind: ChartV17SeriesKind;
  readonly color: string;
  readonly axis: ChartV17Axis;
  readonly missing: boolean;
}

export interface ChartV17Readout {
  readonly index: number;
  readonly label: string;
  readonly rows: ChartV17ReadoutRow[];
}

export interface ChartV17AccessibilityStrings {
  readonly kindBar: string;
  readonly kindLine: string;
  readonly kindArea: string;
  readonly titledTemplate: string;
  readonly summaryTemplate: string;
  readonly summarySeriesTemplate: string;
  readonly seriesSep: string;
  readonly referencesTemplate: string;
  readonly referenceLineTemplate: string;
  readonly referenceLineLabeledTemplate: string;
  readonly referenceBandTemplate: string;
  readonly referenceBandLabeledTemplate: string;
}

export interface HeaderThumbnailSpec {
  readonly path: string;
  readonly url: string;
  readonly aspect: 'wide' | 'square';
}

const VALID_TONES: readonly string[] = ['neutral', 'positive', 'caution', 'danger'];
const COLOR_TOKENS: readonly string[] = [
  'blue', 'green', 'amber', 'red', 'purple', 'pink', 'cyan', 'orange', 'teal', 'indigo', 'gray'
];

function asRecord(value: Object | null | undefined): Record<string, Object> | undefined {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) {
    return undefined;
  }
  return value as Record<string, Object>;
}

function asArray(value: Object | null | undefined): Object[] {
  return Array.isArray(value) ? value as Object[] : [];
}

function textVal(rec: Record<string, Object>, key: string, fallback: string = ''): string {
  const raw = rec[key];
  return typeof raw === 'string' ? raw as string : fallback;
}

function normalizeTone(raw: Object | undefined): ChartV17Tone {
  const value = typeof raw === 'string' ? raw as string : '';
  return VALID_TONES.includes(value) ? value as ChartV17Tone : 'neutral';
}

function normalizeChartKind(raw: string): string {
  if (raw === 'line' || raw === 'area' || raw === 'bar' || raw === 'candlestick' || raw === 'donut' || raw === 'pie') {
    return raw;
  }
  return 'bar';
}

function parseSeriesKind(raw: Object | undefined): ChartV17SeriesKind | undefined {
  if (raw === 'bar' || raw === 'line' || raw === 'area') return raw as ChartV17SeriesKind;
  return undefined;
}

function parseAxis(raw: Object | undefined): ChartV17Axis | undefined {
  if (raw === 'left' || raw === 'right') return raw as ChartV17Axis;
  return undefined;
}

function isCartesianKind(kind: string): boolean {
  return kind === 'bar' || kind === 'line' || kind === 'area';
}

export function isV17Chart(item: Record<string, Object>): boolean {
  const kind = normalizeChartKind(textVal(item, 'kind', 'bar'));
  if (!isCartesianKind(kind)) return false;
  if (typeof item['right_unit'] === 'string' && (item['right_unit'] as string).length > 0) return true;
  if (asArray(item['reference_lines']).length > 0) return true;
  if (asArray(item['reference_bands']).length > 0) return true;
  const rawSeries = asArray(item['series']);
  for (let i = 0; i < rawSeries.length; i++) {
    const s = asRecord(rawSeries[i]);
    if (!s) continue;
    if (typeof s['kind'] === 'string' && (s['kind'] as string).length > 0) return true;
    if (typeof s['axis'] === 'string' && (s['axis'] as string).length > 0) return true;
    const pts = asArray(s['points']);
    for (let j = 0; j < pts.length; j++) {
      const p = asRecord(pts[j]);
      if (p && p['missing'] === true) return true;
    }
  }
  return false;
}

export function normalizeChartV17(raw: Record<string, Object>): NormalizedChartV17 {
  const kind = normalizeChartKind(textVal(raw, 'kind', 'bar'));
  const cartesian = isCartesianKind(kind);
  const title = textVal(raw, 'title');
  const unit = textVal(raw, 'unit');
  const rightUnit = cartesian && typeof raw['right_unit'] === 'string' ? raw['right_unit'] as string : '';
  const detail = textVal(raw, 'detail');
  const stacked = raw['stacked'] === true;

  const rawSeries = asArray(raw['series']);
  const series: ChartV17Series[] = [];
  for (let i = 0; i < rawSeries.length; i++) {
    const sRec = asRecord(rawSeries[i]);
    if (!sRec) continue;
    const rawPoints = asArray(sRec['points']);
    const points: ChartV17Point[] = [];
    for (let j = 0; j < rawPoints.length; j++) {
      const pRec = asRecord(rawPoints[j]);
      if (!pRec) continue;
      const isMissing = cartesian && pRec['missing'] === true;
      const rawVal = pRec['value'];
      const numericVal = typeof rawVal === 'number' && Number.isFinite(rawVal as number)
        ? rawVal as number
        : 0;
      points.push({
        label: textVal(pRec, 'label'),
        value: isMissing ? 0 : numericVal,
        display: textVal(pRec, 'display'),
        missing: isMissing
      });
    }
    series.push({
      name: textVal(sRec, 'name'),
      tone: typeof sRec['tone'] === 'string' ? normalizeTone(sRec['tone']) : '',
      color: textVal(sRec, 'color'),
      kind: cartesian ? parseSeriesKind(sRec['kind']) : undefined,
      axis: cartesian ? parseAxis(sRec['axis']) : undefined,
      points: points
    });
  }

  const labels: string[] = [];
  if (series.length > 0) {
    for (let i = 0; i < series[0].points.length; i++) {
      labels.push(series[0].points[i].label);
    }
  }

  const referenceLines: ChartV17ReferenceLine[] = [];
  if (cartesian) {
    const rawLines = asArray(raw['reference_lines']);
    for (let i = 0; i < rawLines.length && referenceLines.length < 8; i++) {
      const lineRec = asRecord(rawLines[i]);
      if (!lineRec) continue;
      const val = lineRec['value'];
      if (typeof val !== 'number' || !Number.isFinite(val as number)) continue;
      const axis = parseAxis(lineRec['axis']) || 'left';
      referenceLines.push({
        value: val as number,
        label: textVal(lineRec, 'label'),
        tone: normalizeTone(lineRec['tone']),
        axis: axis
      });
    }
  }

  const referenceBands: ChartV17ReferenceBand[] = [];
  if (cartesian) {
    const rawBands = asArray(raw['reference_bands']);
    for (let i = 0; i < rawBands.length && referenceBands.length < 6; i++) {
      const bandRec = asRecord(rawBands[i]);
      if (!bandRec) continue;
      const from = bandRec['from'];
      const to = bandRec['to'];
      if (typeof from !== 'number' || !Number.isFinite(from as number)) continue;
      if (typeof to !== 'number' || !Number.isFinite(to as number)) continue;
      if ((from as number) >= (to as number)) continue;
      const axis = parseAxis(bandRec['axis']) || 'left';
      referenceBands.push({
        from: from as number,
        to: to as number,
        label: textVal(bandRec, 'label'),
        tone: normalizeTone(bandRec['tone']),
        axis: axis
      });
    }
  }

  return {
    kind: kind,
    title: title,
    unit: unit,
    rightUnit: rightUnit,
    detail: detail,
    stacked: stacked,
    labels: labels,
    series: series,
    referenceLines: referenceLines,
    referenceBands: referenceBands
  };
}

export function kindOfSeries(series: ChartV17Series, fallbackKind: string): ChartV17SeriesKind {
  if (series.kind === 'bar' || series.kind === 'line' || series.kind === 'area') return series.kind;
  if (fallbackKind === 'line' || fallbackKind === 'area') return fallbackKind as ChartV17SeriesKind;
  return 'bar';
}

export function axisOfSeries(series: ChartV17Series): ChartV17Axis {
  return series.axis === 'right' ? 'right' : 'left';
}

export function drawChartSeries(chart: NormalizedChartV17): DrawChartV17Series[] {
  const out: DrawChartV17Series[] = [];
  for (let i = 0; i < chart.series.length; i++) {
    const source = chart.series[i];
    out.push({
      source: source,
      index: i,
      kind: kindOfSeries(source, chart.kind),
      axis: axisOfSeries(source)
    });
  }
  return out;
}

export function hasAxisContent(chart: NormalizedChartV17, side: ChartV17Axis): boolean {
  for (let i = 0; i < chart.series.length; i++) {
    if (axisOfSeries(chart.series[i]) === side) return true;
  }
  for (let i = 0; i < chart.referenceLines.length; i++) {
    if (chart.referenceLines[i].axis === side) return true;
  }
  for (let i = 0; i < chart.referenceBands.length; i++) {
    if (chart.referenceBands[i].axis === side) return true;
  }
  return false;
}

export function usesRightAxis(chart: NormalizedChartV17): boolean {
  return hasAxisContent(chart, 'right');
}

function formatShortNumber(x: number): string {
  const d = x >= 100 ? 0 : x >= 10 ? 1 : 2;
  return String(Number(x.toFixed(d)));
}

export function compactChartNumber(v: number): string {
  if (!Number.isFinite(v)) return '—';
  const a = Math.abs(v);
  const sign = v < 0 ? '-' : '';
  const suffixes: [number, string][] = [
    [1e12, 'T'],
    [1e9, 'B'],
    [1e6, 'M'],
    [1e3, 'K']
  ];
  for (let i = 0; i < suffixes.length; i++) {
    const n = suffixes[i][0];
    const u = suffixes[i][1];
    if (a >= n * 0.9995) return sign + formatShortNumber(a / n) + u;
  }
  return sign + formatShortNumber(a);
}

export function formatChartPointValue(point: ChartV17Point, unit: string): string {
  if (point.missing) return '—';
  if (point.display) return point.display;
  const numText = compactChartNumber(point.value);
  return unit ? numText + ' ' + unit : numText;
}

export function linearScale(d0: number, d1: number, r0: number, r1: number, v: number): number {
  const t = d1 === d0 ? 0.5 : (v - d0) / (d1 - d0);
  return Number.isFinite(t) ? r0 + Math.min(1, Math.max(0, t)) * (r1 - r0) : (r0 + r1) / 2;
}

export function niceTicks(min: number, max: number, count: number = 4, includeZero: boolean = true): ChartV17AxisScale {
  let lo = includeZero ? Math.min(0, min) : min;
  let hi = includeZero ? Math.max(0, max) : max;
  if (!Number.isFinite(lo) || !Number.isFinite(hi)) return { lo: 0, hi: 1, ticks: [0, 1] };
  if (hi === lo) hi = lo + 1;
  const raw = (hi - lo) / Math.max(1, count);
  const mag = Math.pow(10, Math.floor(Math.log10(raw)));
  const multiples: number[] = [1, 2, 2.5, 5, 10];
  let chosen = 10;
  for (let i = 0; i < multiples.length; i++) {
    if (multiples[i] * mag >= raw - 1e-12) {
      chosen = multiples[i];
      break;
    }
  }
  const step = chosen * mag;
  lo = Math.floor(lo / step + 1e-9) * step;
  hi = Math.ceil(hi / step - 1e-9) * step;
  if (!(step > 0 && Number.isFinite(lo) && Number.isFinite(hi + step / 2) && lo + step > lo && hi + step > hi)) {
    return { lo: 0, hi: 1, ticks: [0, 1] };
  }
  const ticks: number[] = [];
  for (let v = lo; v <= hi + step / 2; v += step) {
    ticks.push(Number(v.toPrecision(12)));
  }
  return { lo: lo, hi: hi, ticks: ticks };
}

export function valueAxis(min: number, max: number, kind: string, count: number = 4): ChartV17AxisScale {
  if (kind !== 'line' || !Number.isFinite(min) || !Number.isFinite(max) || (min <= 0 && max >= 0)) {
    return niceTicks(min, max, count, true);
  }
  const span = max - min;
  const gap = min > 0 ? min : -max;
  if (gap <= span) return niceTicks(min, max, count, true);
  const pad = span > 0 ? span * 0.15 : Math.abs(max) * 0.05;
  const lo = min > 0 ? Math.max(0, min - pad) : min - pad;
  const hi = max < 0 ? Math.min(0, max + pad) : max + pad;
  if (!Number.isFinite(lo) || !Number.isFinite(hi)) return { lo: 0, hi: 1, ticks: [0, 1] };
  for (let c = count; c <= count + 8; c++) {
    const scale = niceTicks(lo, hi, c, false);
    if (min > 0 ? scale.lo > 0 : scale.hi < 0) return scale;
  }
  const rawTicks = niceTicks(lo, hi, count, false).ticks;
  const filtered: number[] = [];
  for (let i = 0; i < rawTicks.length; i++) {
    if (rawTicks[i] >= lo && rawTicks[i] <= hi) filtered.push(rawTicks[i]);
  }
  return { lo: lo, hi: hi, ticks: filtered };
}

export function barSpans(series: readonly ChartV17Series[], stacked: boolean): ChartV17BarSpan[][] {
  const n = series.length > 0 ? series[0].points.length : 0;
  const out: ChartV17BarSpan[][] = [];
  for (let i = 0; i < n; i++) {
    const col: ChartV17BarSpan[] = [];
    let up = 0;
    let down = 0;
    for (let k = 0; k < series.length; k++) {
      const s = series[k];
      if (i >= s.points.length) continue;
      const p = s.points[i];
      if (!p || p.missing || !Number.isFinite(p.value)) continue;
      const v = p.value;
      if (!stacked) {
        col.push({ series: k, from: 0, to: v, end: true });
      } else if (v >= 0) {
        const nextUp = up + v;
        col.push({ series: k, from: up, to: nextUp, end: false });
        up = nextUp;
      } else {
        const nextDown = down + v;
        col.push({ series: k, from: down, to: nextDown, end: false });
        down = nextDown;
      }
    }
    if (stacked) {
      let lastTop = -1;
      let lastBottom = -1;
      for (let idx = 0; idx < col.length; idx++) {
        if (col[idx].to > col[idx].from) lastTop = idx;
        else if (col[idx].to < col[idx].from) lastBottom = idx;
      }
      if (lastTop >= 0) {
        const prev = col[lastTop];
        col[lastTop] = { series: prev.series, from: prev.from, to: prev.to, end: true };
      }
      if (lastBottom >= 0) {
        const prev = col[lastBottom];
        col[lastBottom] = { series: prev.series, from: prev.from, to: prev.to, end: true };
      }
    }
    out.push(col);
  }
  return out;
}

export function areaBands(series: readonly ChartV17Series[], stacked: boolean): ChartV17AreaBand[][] {
  const n = series.length > 0 ? series[0].points.length : 0;
  const acc: number[] = [];
  for (let i = 0; i < n; i++) acc.push(0);
  const out: ChartV17AreaBand[][] = [];
  for (let k = 0; k < series.length; k++) {
    const s = series[k];
    const row: ChartV17AreaBand[] = [];
    for (let i = 0; i < n; i++) {
      const p = i < s.points.length ? s.points[i] : undefined;
      if (!p || p.missing || !Number.isFinite(p.value)) {
        row.push({ from: stacked ? acc[i] : 0, to: stacked ? acc[i] : 0, missing: true });
        continue;
      }
      const v = p.value;
      if (!stacked) {
        row.push({ from: 0, to: v, missing: false });
      } else {
        const from = acc[i];
        acc[i] += v;
        row.push({ from: from, to: acc[i], missing: false });
      }
    }
    out.push(row);
  }
  return out;
}

function chartExtent(series: readonly ChartV17Series[], kind: string, stacked: boolean): [number, number] {
  const vals: number[] = [];
  if (kind === 'bar' && stacked) {
    const spans = barSpans(series, true);
    for (let i = 0; i < spans.length; i++) {
      for (let j = 0; j < spans[i].length; j++) {
        if (Number.isFinite(spans[i][j].to)) vals.push(spans[i][j].to);
      }
    }
  } else if (kind === 'area' && stacked) {
    const bands = areaBands(series, true);
    for (let i = 0; i < bands.length; i++) {
      for (let j = 0; j < bands[i].length; j++) {
        if (!bands[i][j].missing && Number.isFinite(bands[i][j].to)) vals.push(bands[i][j].to);
      }
    }
  } else {
    for (let i = 0; i < series.length; i++) {
      const pts = series[i].points;
      for (let j = 0; j < pts.length; j++) {
        if (!pts[j].missing && Number.isFinite(pts[j].value)) vals.push(pts[j].value);
      }
    }
  }
  if (vals.length === 0) return [0, 1];
  let lo = vals[0];
  let hi = vals[0];
  for (let i = 1; i < vals.length; i++) {
    if (vals[i] < lo) lo = vals[i];
    if (vals[i] > hi) hi = vals[i];
  }
  return [lo, hi];
}

function hasRealValue(series: readonly ChartV17Series[]): boolean {
  for (let i = 0; i < series.length; i++) {
    const pts = series[i].points;
    for (let j = 0; j < pts.length; j++) {
      if (!pts[j].missing && Number.isFinite(pts[j].value)) return true;
    }
  }
  return false;
}

export function axisModel(chart: NormalizedChartV17, side: ChartV17Axis, count: number = 4): ChartV17AxisScale {
  const all = drawChartSeries(chart);
  const members: DrawChartV17Series[] = [];
  for (let i = 0; i < all.length; i++) {
    if (all[i].axis === side) members.push(all[i]);
  }
  const extents: number[] = [];
  const kinds: ChartV17SeriesKind[] = ['bar', 'area', 'line'];
  for (let ki = 0; ki < kinds.length; ki++) {
    const k = kinds[ki];
    const group: ChartV17Series[] = [];
    for (let i = 0; i < members.length; i++) {
      if (members[i].kind === k) group.push(members[i].source);
    }
    if (group.length > 0 && hasRealValue(group)) {
      const pair = chartExtent(group, k, chart.stacked && k !== 'line');
      extents.push(pair[0]);
      extents.push(pair[1]);
    }
  }
  for (let i = 0; i < chart.referenceLines.length; i++) {
    const line = chart.referenceLines[i];
    if (line.axis === side && Number.isFinite(line.value)) extents.push(line.value);
  }
  for (let i = 0; i < chart.referenceBands.length; i++) {
    const band = chart.referenceBands[i];
    if (band.axis !== side) continue;
    if (Number.isFinite(band.from)) extents.push(band.from);
    if (Number.isFinite(band.to)) extents.push(band.to);
  }
  let minVal = 0;
  let maxVal = 1;
  if (extents.length > 0) {
    minVal = extents[0];
    maxVal = extents[0];
    for (let i = 1; i < extents.length; i++) {
      if (extents[i] < minVal) minVal = extents[i];
      if (extents[i] > maxVal) maxVal = extents[i];
    }
  }
  let baseline = 'line';
  for (let i = 0; i < members.length; i++) {
    if (members[i].kind === 'bar') { baseline = 'bar'; break; }
    if (members[i].kind === 'area') baseline = 'area';
  }
  return valueAxis(minVal, maxVal, baseline, count);
}

export function valueRuns(points: readonly ChartV17Point[], n: number): number[][] {
  const limit = Math.min(n, points.length);
  const runs: number[][] = [];
  let run: number[] = [];
  for (let i = 0; i < limit; i++) {
    const p = points[i];
    if (p && !p.missing && Number.isFinite(p.value)) {
      run.push(i);
    } else {
      if (run.length > 0) runs.push(run);
      run = [];
    }
  }
  if (run.length > 0) runs.push(run);
  return runs;
}

export function layoutBars(chart: NormalizedChartV17): ChartV17BarGroup[] {
  const all = drawChartSeries(chart);
  const members: DrawChartV17Series[] = [];
  for (let i = 0; i < all.length; i++) {
    if (all[i].kind === 'bar') members.push(all[i]);
  }
  const groups: DrawChartV17Series[][] = [];
  if (chart.stacked) {
    const sides: ChartV17Axis[] = ['left', 'right'];
    for (let si = 0; si < sides.length; si++) {
      const side = sides[si];
      const selected: DrawChartV17Series[] = [];
      for (let i = 0; i < members.length; i++) {
        if (members[i].axis === side) selected.push(members[i]);
      }
      if (selected.length > 0) groups.push(selected);
    }
  } else {
    for (let i = 0; i < members.length; i++) {
      groups.push([members[i]]);
    }
  }
  const out: ChartV17BarGroup[] = [];
  for (let slot = 0; slot < groups.length; slot++) {
    const g = groups[slot];
    const sources: ChartV17Series[] = [];
    for (let i = 0; i < g.length; i++) sources.push(g[i].source);
    out.push({
      members: g,
      spans: barSpans(sources, chart.stacked),
      slot: slot
    });
  }
  return out;
}

export function layoutAreas(chart: NormalizedChartV17): ChartV17AreaGroup[] {
  const all = drawChartSeries(chart);
  const members: DrawChartV17Series[] = [];
  for (let i = 0; i < all.length; i++) {
    if (all[i].kind === 'area') members.push(all[i]);
  }
  const groups: DrawChartV17Series[][] = [];
  if (chart.stacked) {
    const sides: ChartV17Axis[] = ['left', 'right'];
    for (let si = 0; si < sides.length; si++) {
      const side = sides[si];
      const selected: DrawChartV17Series[] = [];
      for (let i = 0; i < members.length; i++) {
        if (members[i].axis === side) selected.push(members[i]);
      }
      if (selected.length > 0) groups.push(selected);
    }
  } else {
    for (let i = 0; i < members.length; i++) {
      groups.push([members[i]]);
    }
  }
  const out: ChartV17AreaGroup[] = [];
  for (let gi = 0; gi < groups.length; gi++) {
    const g = groups[gi];
    const sources: ChartV17Series[] = [];
    for (let i = 0; i < g.length; i++) sources.push(g[i].source);
    out.push({
      members: g,
      bands: areaBands(sources, chart.stacked)
    });
  }
  return out;
}

/** Fritsch-Carlson monotone cubic Hermite segments matching Web/iOS curve geometry. */
export function monotoneCubicSegments(xs: readonly number[], ys: readonly number[]): ChartV17CubicSegment[] {
  const n = Math.min(xs.length, ys.length);
  if (n < 2) return [];
  const secants: number[] = [];
  for (let i = 0; i < n - 1; i++) {
    const dx = xs[i + 1] - xs[i];
    secants.push(dx === 0 ? 0 : (ys[i + 1] - ys[i]) / dx);
  }
  const slopes: number[] = [];
  for (let i = 0; i < n; i++) slopes.push(0);
  for (let i = 1; i < n - 1; i++) {
    const h0 = xs[i] - xs[i - 1];
    const h1 = xs[i + 1] - xs[i];
    const s0 = secants[i - 1];
    const s1 = secants[i];
    if (s0 * s1 <= 0) {
      slopes[i] = 0;
    } else {
      const sign = s0 < 0 ? -1 : 1;
      const denom = h0 + h1 || 1;
      const weighted = Math.abs((s0 * h1 + s1 * h0) / denom);
      slopes[i] = sign * Math.min(2 * Math.abs(s0), 2 * Math.abs(s1), weighted);
    }
  }
  slopes[0] = n > 2 ? (3 * secants[0] - slopes[1]) / 2 : secants[0];
  slopes[n - 1] = n > 2 ? (3 * secants[n - 2] - slopes[n - 2]) / 2 : secants[n - 2];

  const segments: ChartV17CubicSegment[] = [];
  for (let i = 0; i < n - 1; i++) {
    const dx = (xs[i + 1] - xs[i]) / 3;
    segments.push({
      x0: xs[i],
      y0: ys[i],
      cx1: xs[i] + dx,
      cy1: ys[i] + dx * slopes[i],
      cx2: xs[i + 1] - dx,
      cy2: ys[i + 1] - dx * slopes[i + 1],
      x1: xs[i + 1],
      y1: ys[i + 1]
    });
  }
  return segments;
}

export function buildAreaCurveRuns(
  series: ChartV17Series,
  bands: readonly ChartV17AreaBand[],
  xs: readonly number[],
  axis: ChartV17AxisScale,
  topY: number,
  bottomY: number,
  n: number
): ChartV17CurveRun[] {
  const rawRuns = valueRuns(series.points, n);
  const filteredRuns: number[][] = [];
  for (let ri = 0; ri < rawRuns.length; ri++) {
    const indices = rawRuns[ri];
    let current: number[] = [];
    for (let j = 0; j < indices.length; j++) {
      const idx = indices[j];
      const b = idx < bands.length ? bands[idx] : undefined;
      if (b && !b.missing && Number.isFinite(b.from) && Number.isFinite(b.to) && idx < xs.length && Number.isFinite(xs[idx])) {
        current.push(idx);
      } else {
        if (current.length > 0) filteredRuns.push(current);
        current = [];
      }
    }
    if (current.length > 0) filteredRuns.push(current);
  }

  const out: ChartV17CurveRun[] = [];
  for (let ri = 0; ri < filteredRuns.length; ri++) {
    const idxs = filteredRuns[ri];
    const px: number[] = [];
    const topPy: number[] = [];
    const revPx: number[] = [];
    const revBotPy: number[] = [];
    for (let j = 0; j < idxs.length; j++) {
      const idx = idxs[j];
      px.push(xs[idx]);
      topPy.push(linearScale(axis.lo, axis.hi, bottomY, topY, bands[idx].to));
    }
    for (let j = idxs.length - 1; j >= 0; j--) {
      const idx = idxs[j];
      revPx.push(xs[idx]);
      revBotPy.push(linearScale(axis.lo, axis.hi, bottomY, topY, bands[idx].from));
    }
    out.push({
      indexes: idxs,
      lineSegments: monotoneCubicSegments(px, topPy),
      bottomSegmentsReverse: idxs.length > 1 ? monotoneCubicSegments(revPx, revBotPy) : []
    });
  }
  return out;
}

export function buildLineCurveRuns(
  series: ChartV17Series,
  xs: readonly number[],
  axis: ChartV17AxisScale,
  topY: number,
  bottomY: number,
  n: number
): ChartV17CurveRun[] {
  const runs = valueRuns(series.points, n);
  const out: ChartV17CurveRun[] = [];
  for (let ri = 0; ri < runs.length; ri++) {
    const idxs = runs[ri];
    const px: number[] = [];
    const py: number[] = [];
    for (let j = 0; j < idxs.length; j++) {
      const idx = idxs[j];
      px.push(xs[idx]);
      py.push(linearScale(axis.lo, axis.hi, bottomY, topY, series.points[idx].value));
    }
    out.push({
      indexes: idxs,
      lineSegments: monotoneCubicSegments(px, py),
      bottomSegmentsReverse: []
    });
  }
  return out;
}

export function estimateLabelWidth(text: string, px: number = 10.5): number {
  let w = 0;
  const chars = Array.from(text);
  for (let i = 0; i < chars.length; i++) {
    w += /[\u2e80-\u9fff\uac00-\ud7af\uff00-\uffef]/.test(chars[i]) ? px : px * 0.6;
  }
  return w;
}

export function annotationText(text: string, maxWidth: number, px: number = 10.5): string {
  if (!text || maxWidth <= 0) return '';
  if (estimateLabelWidth(text, px) <= maxWidth) return text;
  const chars = Array.from(text);
  let out = '';
  for (let i = 0; i < chars.length; i++) {
    if (estimateLabelWidth(out + chars[i] + '…', px) > maxWidth) break;
    out += chars[i];
  }
  return out ? out + '…' : '…';
}

export function thinLabels(labels: readonly string[], xs: readonly number[], width: number, px: number = 10.5, gap: number = 8): number[] {
  const n = labels.length;
  if (n === 0) return [];
  const spanLeft = (idx: number): number => {
    const w = estimateLabelWidth(labels[idx], px);
    return Math.min(Math.max(0, xs[idx] - w / 2), Math.max(0, width - w));
  };
  const spanRight = (idx: number): number => spanLeft(idx) + estimateLabelWidth(labels[idx], px);
  const fits = (list: number[]): boolean => {
    for (let j = 1; j < list.length; j++) {
      if (spanRight(list[j - 1]) + gap > spanLeft(list[j])) return false;
    }
    return true;
  };
  for (let k = 1; k <= n; k++) {
    const list: number[] = [];
    for (let i = 0; i < n; i += k) list.push(i);
    if (!fits(list)) continue;
    if (list[list.length - 1] !== n - 1) {
      const withLast: number[] = list.concat([n - 1]);
      if (fits(withLast)) return withLast;
      if (list.length >= 1) {
        const swapped: number[] = list.slice(0, list.length - 1).concat([n - 1]);
        if (fits(swapped)) return swapped;
      }
    }
    return list;
  }
  return [n - 1];
}

export function edgeLabels(labels: readonly string[], width: number, px: number = 10.5, gap: number = 8): number[] {
  const n = labels.length;
  if (n <= 1) return n === 1 ? [0] : [];
  return estimateLabelWidth(labels[0], px) + estimateLabelWidth(labels[n - 1], px) + gap <= width ? [0, n - 1] : [n - 1];
}

export const CHART_V17_DOT_ROOM: number = 14;

export function dotsFit(n: number, width: number): boolean {
  return n >= 2 && width / (n - 1) >= CHART_V17_DOT_ROOM;
}

export function layoutReferenceLabels(
  labels: readonly ChartV17ReferenceLabelInput[],
  top: number,
  bottom: number,
  gap: number = 13
): ChartV17PlacedReferenceLabel[] {
  const out: ChartV17PlacedReferenceLabel[] = [];
  for (let i = 0; i < labels.length; i++) {
    const l = labels[i];
    out.push({
      id: l.id,
      kind: l.kind,
      axis: l.axis,
      y: l.y,
      placedY: l.y,
      text: l.text,
      title: l.title,
      visible: false
    });
  }
  const minY = top + 12;
  const maxY = bottom - 2;
  const capacity = Math.max(0, Math.floor((maxY - minY) / gap) + 1);
  if (capacity === 0) return out;

  const sides: ChartV17Axis[] = ['left', 'right'];
  for (let si = 0; si < sides.length; si++) {
    const axis = sides[si];
    const group: { label: ChartV17ReferenceLabelInput; index: number }[] = [];
    for (let i = 0; i < labels.length; i++) {
      const lbl = labels[i];
      if (lbl.axis === axis && lbl.text.length > 0 && Number.isFinite(lbl.y)) {
        group.push({ label: lbl, index: i });
      }
    }
    group.sort((a, b) => a.label.y - b.label.y || a.index - b.index);
    const trimmed = group.slice(0, capacity);
    if (trimmed.length === 0) continue;
    const placed: number[] = [];
    let previous = minY - gap;
    for (let i = 0; i < trimmed.length; i++) {
      const y = Math.max(minY, Math.min(maxY, trimmed[i].label.y), previous + gap);
      placed.push(y);
      previous = y;
    }
    if (placed[placed.length - 1] > maxY) {
      placed[placed.length - 1] = maxY;
      for (let i = placed.length - 2; i >= 0; i--) {
        placed[i] = Math.min(placed[i], placed[i + 1] - gap);
      }
    }
    for (let i = 0; i < trimmed.length; i++) {
      const targetIndex = trimmed[i].index;
      const lbl = trimmed[i].label;
      out[targetIndex] = {
        id: lbl.id,
        kind: lbl.kind,
        axis: lbl.axis,
        y: lbl.y,
        placedY: placed[i],
        text: lbl.text,
        title: lbl.title,
        visible: true
      };
    }
  }
  return out;
}

export function resolveChartToneColor(tone: string, dark: boolean): string {
  const palette = resolveV35Palette(dark);
  const t = normalizeTone(tone);
  if (t === 'positive') return palette.tealSage;
  if (t === 'caution') return palette.ochreSand;
  if (t === 'danger') return palette.terracotta;
  return palette.inkTertiary;
}

function namedColorHex(color: string, dark: boolean): string {
  const palette = resolveV35Palette(dark);
  if (color === 'blue') return palette.slateIndigo;
  if (color === 'green' || color === 'teal' || color === 'cyan') return palette.tealSage;
  if (color === 'amber' || color === 'orange') return palette.ochreSand;
  if (color === 'red' || color === 'pink') return palette.terracotta;
  if (color === 'purple' || color === 'indigo') return palette.iris;
  if (color === 'gray') return palette.inkTertiary;
  return '';
}

export function resolveChartSeriesColors(series: readonly ChartV17Series[], dark: boolean): string[] {
  const palette = resolveV35Palette(dark);
  const slots: string[] = [palette.slateIndigo, palette.ochreSand, palette.tealSage, palette.iris];
  let slot = 0;
  const out: string[] = [];
  for (let i = 0; i < series.length; i++) {
    const s = series[i];
    if (s.color && COLOR_TOKENS.includes(s.color)) {
      out.push(namedColorHex(s.color, dark) || slots[slot++ % slots.length]);
    } else if (s.tone) {
      out.push(resolveChartToneColor(s.tone, dark));
    } else {
      out.push(slots[slot++ % slots.length]);
    }
  }
  return out;
}

export function nearestCategoryIndex(localX: number, xs: readonly number[]): number {
  if (xs.length === 0) return -1;
  let best = 0;
  let bestDist = Math.abs(xs[0] - localX);
  for (let i = 1; i < xs.length; i++) {
    const d = Math.abs(xs[i] - localX);
    if (d < bestDist) {
      bestDist = d;
      best = i;
    }
  }
  return best;
}

export function buildChartReadout(chart: NormalizedChartV17, at: number, colors: readonly string[]): ChartV17Readout | undefined {
  if (at < 0 || at >= chart.labels.length || chart.series.length === 0) return undefined;
  const byValue = chart.kind === 'line' || (chart.kind === 'area' && !chart.stacked);
  const readoutIndices: number[] = [];
  for (let i = 0; i < chart.series.length; i++) {
    if (at < chart.series[i].points.length) readoutIndices.push(i);
  }
  if (byValue) {
    readoutIndices.sort((a, b) => {
      const pa = chart.series[a].points[at];
      const pb = chart.series[b].points[at];
      if (pa.missing !== pb.missing) return pa.missing ? 1 : -1;
      if (pa.missing) return chart.series[a].name.localeCompare(chart.series[b].name) || a - b;
      const diff = pb.value - pa.value;
      if (diff !== 0) return diff;
      return chart.series[a].name.localeCompare(chart.series[b].name) || a - b;
    });
  }
  const rows: ChartV17ReadoutRow[] = [];
  for (let i = 0; i < readoutIndices.length; i++) {
    const k = readoutIndices[i];
    const s = chart.series[k];
    const pt = s.points[at];
    const axis = axisOfSeries(s);
    const unit = axis === 'right' ? chart.rightUnit : chart.unit;
    rows.push({
      seriesIndex: k,
      name: s.name,
      valueText: formatChartPointValue(pt, unit),
      kind: kindOfSeries(s, chart.kind),
      color: k < colors.length ? colors[k] : '#3B6399',
      axis: axis,
      missing: pt.missing
    });
  }
  return {
    index: at,
    label: chart.labels[at],
    rows: rows
  };
}

function interpolateTemplate(template: string, vars: Record<string, string>): string {
  let out = template;
  const keys = Object.keys(vars);
  for (let i = 0; i < keys.length; i++) {
    const key = keys[i];
    out = out.split('{' + key + '}').join(vars[key]);
  }
  return out;
}

export function buildChartAccessibilitySummary(chart: NormalizedChartV17, strings: ChartV17AccessibilityStrings): string {
  const kindName = chart.kind === 'line'
    ? strings.kindLine
    : chart.kind === 'area'
      ? strings.kindArea
      : strings.kindBar;
  const names: string[] = [];
  for (let i = 0; i < chart.series.length; i++) {
    if (chart.series[i].name) names.push(chart.series[i].name);
  }
  const countText = String(chart.labels.length);
  const body = chart.series.length > 1 && names.length > 0
    ? interpolateTemplate(strings.summarySeriesTemplate, {
      kind: kindName,
      count: countText,
      series: names.join(strings.seriesSep)
    })
    : interpolateTemplate(strings.summaryTemplate, {
      kind: kindName,
      count: countText
    });
  const base = chart.title
    ? interpolateTemplate(strings.titledTemplate, { title: chart.title, text: body })
    : body;

  const refs: string[] = [];
  for (let i = 0; i < chart.referenceLines.length; i++) {
    const line = chart.referenceLines[i];
    const unit = line.axis === 'right' ? chart.rightUnit : chart.unit;
    const valStr = compactChartNumber(line.value) + (unit ? ' ' + unit : '');
    refs.push(line.label
      ? interpolateTemplate(strings.referenceLineLabeledTemplate, { label: line.label, value: valStr })
      : interpolateTemplate(strings.referenceLineTemplate, { value: valStr }));
  }
  for (let i = 0; i < chart.referenceBands.length; i++) {
    const band = chart.referenceBands[i];
    const unit = band.axis === 'right' ? chart.rightUnit : chart.unit;
    const fromStr = compactChartNumber(band.from) + (unit ? ' ' + unit : '');
    const toStr = compactChartNumber(band.to) + (unit ? ' ' + unit : '');
    refs.push(band.label
      ? interpolateTemplate(strings.referenceBandLabeledTemplate, { label: band.label, from: fromStr, to: toStr })
      : interpolateTemplate(strings.referenceBandTemplate, { from: fromStr, to: toStr }));
  }
  if (refs.length === 0) return base;
  const refSummary = interpolateTemplate(strings.referencesTemplate, { references: refs.join(strings.seriesSep) });
  return base + ' ' + refSummary;
}

function isCredentialFreeHttpsUrl(raw: string): boolean {
  if (!raw || raw.length > 4096 || !raw.startsWith('https://')) return false;
  if (/[\s\\\u0000-\u001f\u007f]/.test(raw)) return false;
  const afterScheme = raw.slice(8);
  if (!afterScheme) return false;
  let slashIdx = afterScheme.length;
  for (let i = 0; i < afterScheme.length; i++) {
    const ch = afterScheme[i];
    if (ch === '/' || ch === '?' || ch === '#') {
      slashIdx = i;
      break;
    }
  }
  const authority = afterScheme.slice(0, slashIdx);
  if (!authority || authority.includes('@')) return false;
  return !authority.startsWith('.') && !authority.startsWith(':');
}

/** UI v16 `header.thumbnail` parser: mutually exclusive with `header.avatar`, requires `path` or credential-free HTTPS `url`. */
export function parseHeaderThumbnail(item: Record<string, Object>): HeaderThumbnailSpec | undefined {
  if (asRecord(item['avatar']) !== undefined) return undefined;
  const thumb = asRecord(item['thumbnail']);
  if (!thumb) return undefined;
  const path = textVal(thumb, 'path').trim();
  const rawUrl = textVal(thumb, 'url').trim();
  const validUrl = isCredentialFreeHttpsUrl(rawUrl) ? rawUrl : '';
  if (!path && !validUrl) return undefined;
  const rawAspect = textVal(thumb, 'aspect');
  const aspect: 'wide' | 'square' = rawAspect === 'wide' ? 'wide' : 'square';
  return {
    path: path,
    url: path ? '' : validUrl,
    aspect: aspect
  };
}
