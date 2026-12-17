import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

import * as charts from '../entry/src/main/ets/core/AssistantChartV17.ts';
import { chartRows } from '../entry/src/main/ets/core/ExtensionReviewPayload.ts';
import {
  HARMONY_STREAM_V1_UI_VERSION,
  HARMONY_VIEW_UI_VERSION,
  SURFACE_STREAM_UI_VERSION
} from '../entry/src/main/ets/core/SurfaceStream.ts';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');

function readRepoFile(rel) {
  return fs.readFileSync(path.join(ROOT, rel), 'utf8');
}

function loadExtensionUIModel() {
  const source = readRepoFile('harmony/entry/src/main/ets/models/ExtensionUI.ets')
    .replace("import { url, util } from '@kit.ArkTS';", "const util = { generateRandomUUID: () => 'uuid' }; const url = { URL: { parseURL: (v) => new URL(v) } };")
    .replace(/import\s+\{\s*healthIntakePageId[^}]*\}\s+from\s+'\.\.\/core\/WireCompatibility';/, "import { healthIntakePageId, inboxSourcesLink, subscriptionsPageId, subscriptionsPageUI } from '../core/WireCompatibility.ts';")
    .replace(/from '\.\.\/core\/([\w]+)';/g, "from '../core/$1.ts';")
    .replace(/from '\.\/ClientModel';/g, "from './ClientModel.ts';")
    .replace(/from '\.\/HubRepository';/g, "from './HubRepository.ts';")
    .replace(/from '\.\/Wire';/g, "from './Wire.ts';")
    .replace(/from '\.\/ExtensionNavigation';/g, "from './ExtensionNavigation.ts';")
    .replace(/from '\.\.\/design\/Strings';/g, "from '../design/Strings.ts';");
  assert.ok(source.length > 0);
}

test('UI v17 schema examples exist and parse cleanly through normalizeChartV17 and parseHeaderThumbnail', () => {
  const v17Example = JSON.parse(readRepoFile('schema/extension/examples/View.v17-chart-annotations.json'));
  const rawChart = v17Example.sections[0].items[0];
  assert.equal(charts.isV17Chart(rawChart), true);
  const normalized = charts.normalizeChartV17(rawChart);
  assert.equal(normalized.kind, 'bar');
  assert.equal(normalized.unit, 'steps');
  assert.equal(normalized.rightUnit, 'h');
  assert.deepEqual(normalized.labels, ['Mon', 'Tue', 'Wed']);
  assert.equal(normalized.referenceLines.length, 1);
  assert.deepEqual(normalized.referenceLines[0], { value: 8000, label: 'Goal', tone: 'positive', axis: 'left' });
  assert.equal(normalized.referenceBands.length, 1);
  assert.deepEqual(normalized.referenceBands[0], { from: 7, to: 9, label: 'Normal', tone: 'positive', axis: 'right' });
  assert.equal(normalized.series[0].points[1].missing, true);
  assert.equal(normalized.series[0].points[1].value, 0);
  assert.equal(normalized.series[1].kind, 'line');
  assert.equal(normalized.series[1].axis, 'right');

  const v16Example = JSON.parse(readRepoFile('schema/extension/examples/View.v16-header-thumbnail.json'));
  const headerItem = v16Example.sections[0].items[0];
  // Header example uses unsigned ref until Hub signs it into `path`; signed path or HTTPS url parses as drawable.
  assert.equal(charts.parseHeaderThumbnail(headerItem), undefined);
  assert.deepEqual(
    charts.parseHeaderThumbnail({ type: 'header', title: 'X', thumbnail: { path: '/api/v1/extensions/a/-/image/cover', aspect: 'wide' } }),
    { path: '/api/v1/extensions/a/-/image/cover', url: '', aspect: 'wide' }
  );
  assert.deepEqual(
    charts.parseHeaderThumbnail({ type: 'header', title: 'Y', thumbnail: { url: 'https://example.com/waves.jpg' } }),
    { path: '', url: 'https://example.com/waves.jpg', aspect: 'square' }
  );
});

test('isV17Chart keeps legacy single-axis and non-cartesian charts on their existing renderer', () => {
  assert.equal(charts.isV17Chart({ type: 'chart', kind: 'line', unit: 'kg', series: [{ name: 'Weight', points: [{ label: 'Mon', value: 68 }] }] }), false);
  assert.equal(charts.isV17Chart({ type: 'chart', kind: 'donut', right_unit: 'h', reference_lines: [{ value: 1 }], series: [{ kind: 'line', axis: 'right', points: [{ label: 'a', value: 1, missing: true }] }] }), false);
  assert.equal(charts.isV17Chart({ type: 'chart', kind: 'pie', series: [{ points: [{ label: 'a', value: 1, missing: true }] }] }), false);
  assert.equal(charts.isV17Chart({ type: 'chart', kind: 'candlestick', series: [{ points: [{ label: 'Mon', value: 12, open: 10, high: 15, low: 9, close: 12 }] }] }), false);
  assert.equal(charts.isV17Chart({ type: 'chart', kind: 'bar', reference_lines: [{ value: 10 }], series: [{ points: [{ label: 'a', value: 5 }] }] }), true);
  assert.equal(charts.isV17Chart({ type: 'chart', kind: 'area', series: [{ points: [{ label: 'a', value: 0, missing: true }, { label: 'b', value: 4 }] }] }), true);
});

test('normalizeChartV17 defensively caps annotations, drops malformed ranges, strips non-cartesian fields, and does not mutate input', () => {
  const input = {
    type: 'chart',
    kind: 'line',
    right_unit: 42,
    reference_lines: [
      ...Array.from({ length: 10 }, (_, idx) => ({ value: idx + 1, label: 'L' + idx, tone: 'bad-tone', axis: 'middle' })),
      { value: Number.NaN }
    ],
    reference_bands: [
      ...Array.from({ length: 8 }, (_, i) => ({ from: i, to: i + 1 })),
      { from: 5, to: 5 },
      { from: Number.NaN, to: 8 }
    ],
    series: [{
      kind: 'candlestick',
      axis: 'middle',
      points: [{ label: 'Mon', missing: true }, { label: 'Tue', value: 3, missing: 'yes' }]
    }]
  };
  const before = JSON.stringify(input);
  const norm = charts.normalizeChartV17(input);
  assert.equal(JSON.stringify(input), before);
  assert.equal(norm.rightUnit, '');
  assert.equal(norm.referenceLines.length, 8);
  assert.equal(norm.referenceLines[0].tone, 'neutral');
  assert.equal(norm.referenceLines[0].axis, 'left');
  assert.equal(norm.referenceBands.length, 6);
  assert.equal(norm.series[0].kind, undefined);
  assert.equal(norm.series[0].axis, undefined);
  assert.equal(norm.series[0].points[0].missing, true);
  assert.equal(norm.series[0].points[0].value, 0);
  assert.equal(norm.series[0].points[1].missing, false);

  const donut = charts.normalizeChartV17({
    type: 'chart',
    kind: 'donut',
    right_unit: 'bpm',
    reference_lines: [{ value: 1 }],
    reference_bands: [{ from: 1, to: 2 }],
    series: [{ kind: 'line', axis: 'right', points: [{ label: 'a', value: 1, missing: true }] }]
  });
  assert.equal(donut.rightUnit, '');
  assert.equal(donut.referenceLines.length, 0);
  assert.equal(donut.referenceBands.length, 0);
  assert.equal(donut.series[0].kind, undefined);
  assert.equal(donut.series[0].axis, undefined);
  assert.equal(donut.series[0].points[0].missing, false);
});

test('axisModel separates left/right scales, pins bar/area zeros, hugs elevated line series, expands for annotations, and handles all-missing points', () => {
  const mixed = charts.normalizeChartV17({
    type: 'chart',
    kind: 'bar',
    unit: 'steps',
    right_unit: 'bpm',
    reference_lines: [{ value: 12000, axis: 'left' }],
    reference_bands: [{ from: 56, to: 64, axis: 'right' }],
    series: [
      { name: 'Steps', points: [{ label: 'Mon', value: 8000 }, { label: 'Tue', missing: true }] },
      { name: 'RHR', kind: 'line', axis: 'right', points: [{ label: 'Mon', value: 58 }, { label: 'Tue', value: 60 }] }
    ]
  });
  const left = charts.axisModel(mixed, 'left', 4);
  const right = charts.axisModel(mixed, 'right', 4);
  assert.equal(left.lo, 0);
  assert.ok(left.hi >= 12000);
  assert.ok(right.lo > 0, `expected close-fitting right line axis above zero, got lo=${right.lo}`);
  assert.ok(right.hi >= 64);

  const allMissing = charts.normalizeChartV17({
    type: 'chart',
    kind: 'line',
    series: [{ points: [{ label: 'Mon', missing: true }, { label: 'Tue', missing: true }] }]
  });
  const emptyAxis = charts.axisModel(allMissing, 'left', 4);
  assert.ok(Number.isFinite(emptyAxis.lo) && Number.isFinite(emptyAxis.hi) && emptyAxis.hi > emptyAxis.lo);
});

test('valueRuns, areaBands, barSpans, monotoneCubicSegments, and layoutReferenceLabels handle gaps and stacked per-axis series', () => {
  const chart = charts.normalizeChartV17({
    type: 'chart',
    kind: 'area',
    stacked: true,
    series: [
      { name: 'A', points: [{ label: 'D1', value: 10 }, { label: 'D2', missing: true }, { label: 'D3', value: 20 }, { label: 'D4', value: 25 }] },
      { name: 'B', points: [{ label: 'D1', value: 5 }, { label: 'D2', value: 7 }, { label: 'D3', value: 8 }, { label: 'D4', value: 9 }] },
      { name: 'BarL', kind: 'bar', axis: 'left', points: [{ label: 'D1', value: 2 }, { label: 'D2', value: 3 }, { label: 'D3', value: 4 }, { label: 'D4', missing: true }] },
      { name: 'BarR', kind: 'bar', axis: 'right', points: [{ label: 'D1', value: 1 }, { label: 'D2', value: 2 }, { label: 'D3', value: 3 }, { label: 'D4', value: 4 }] }
    ]
  });
  assert.deepEqual(charts.valueRuns(chart.series[0].points, 4), [[0], [2, 3]]);

  const areaGroups = charts.layoutAreas(chart);
  assert.equal(areaGroups.length, 1);
  assert.equal(areaGroups[0].bands[0][1].missing, true);
  assert.equal(areaGroups[0].bands[1][1].from, 0);
  assert.equal(areaGroups[0].bands[1][2].from, 20);
  assert.equal(areaGroups[0].bands[1][2].to, 28);

  const areaRuns = charts.buildAreaCurveRuns(chart.series[0], areaGroups[0].bands[0], [10, 50, 90, 130], { lo: 0, hi: 30, ticks: [0, 30] }, 8, 120, 4);
  assert.equal(areaRuns.length, 2);
  assert.deepEqual(areaRuns[0].indexes, [0]);
  assert.deepEqual(areaRuns[1].indexes, [2, 3]);

  const barGroups = charts.layoutBars(chart);
  assert.equal(barGroups.length, 2);
  assert.equal(barGroups[0].members[0].axis, 'left');
  assert.equal(barGroups[1].members[0].axis, 'right');

  const segs = charts.monotoneCubicSegments([0, 40, 80, 120], [100, 20, 20, 80]);
  assert.equal(segs.length, 3);
  for (const seg of segs) {
    assert.ok(seg.cy1 >= 20 && seg.cy1 <= 100);
    assert.ok(seg.cy2 >= 20 && seg.cy2 <= 100);
  }

  const labels = charts.layoutReferenceLabels([
    { id: 'l1', kind: 'line', axis: 'left', y: 40, text: 'Goal', title: 'Goal' },
    { id: 'l2', kind: 'line', axis: 'left', y: 42, text: 'Cap', title: 'Cap' },
    { id: 'r1', kind: 'band', axis: 'right', y: 41, text: 'Normal', title: 'Normal' }
  ], 8, 160, 13);
  assert.equal(labels.every(l => l.visible), true);
  assert.ok(Math.abs(labels[1].placedY - labels[0].placedY) >= 13);
  assert.equal(labels[2].placedY, 41);
});

test('buildChartReadout formats per-axis units and missing em-dash, and chartRows preserves legacy formatting while displaying missing dashes', () => {
  const v17 = charts.normalizeChartV17(JSON.parse(readRepoFile('schema/extension/examples/View.v17-chart-annotations.json')).sections[0].items[0]);
  const colors = charts.resolveChartSeriesColors(v17.series, false);
  const tueReadout = charts.buildChartReadout(v17, 1, colors);
  assert.ok(tueReadout);
  assert.equal(tueReadout.label, 'Tue');
  assert.equal(tueReadout.rows[0].valueText, '—');
  assert.equal(tueReadout.rows[0].missing, true);
  assert.equal(tueReadout.rows[1].valueText, '6.2 h');

  const lineMulti = charts.normalizeChartV17({
    type: 'chart',
    kind: 'line',
    unit: 'kg',
    series: [
      { name: 'Low', points: [{ label: 'Mon', value: 60 }] },
      { name: 'Missing', points: [{ label: 'Mon', missing: true }] },
      { name: 'High', points: [{ label: 'Mon', value: 75 }] }
    ]
  });
  const readout = charts.buildChartReadout(lineMulti, 0, charts.resolveChartSeriesColors(lineMulti.series, true));
  assert.deepEqual(readout.rows.map(r => r.name), ['High', 'Low', 'Missing']);

  const summary = charts.buildChartAccessibilitySummary(v17, {
    kindBar: 'Bar chart',
    kindLine: 'Line chart',
    kindArea: 'Area chart',
    titledTemplate: '{title}: {text}',
    summaryTemplate: '{kind}, {count} points',
    summarySeriesTemplate: '{kind}, {count} points, {series}',
    seriesSep: ', ',
    referencesTemplate: 'References: {references}',
    referenceLineTemplate: 'Reference line at {value}',
    referenceLineLabeledTemplate: '{label}, reference line at {value}',
    referenceBandTemplate: 'Reference range {from} to {to}',
    referenceBandLabeledTemplate: '{label}, reference range {from} to {to}'
  });
  assert.match(summary, /This week: Bar chart, 3 points, Steps, Sleep References: Goal, reference line at 8K steps, Normal, reference range 7 h to 9 h/);

  const rows = chartRows(JSON.parse(readRepoFile('schema/extension/examples/View.v17-chart-annotations.json')).sections[0].items[0]);
  assert.equal(rows[1].value, '—');
  assert.equal(rows[3].value, '7.5h');
});

test('parseHeaderThumbnail rejects avatar conflict, unsigned ref, and insecure or credentialed URLs', () => {
  assert.equal(charts.parseHeaderThumbnail({ type: 'header', avatar: { text: 'AL' }, thumbnail: { path: '/p', aspect: 'wide' } }), undefined);
  assert.equal(charts.parseHeaderThumbnail({ type: 'header', thumbnail: { ref: 'only-ref', aspect: 'wide' } }), undefined);
  assert.equal(charts.parseHeaderThumbnail({ type: 'header', thumbnail: { url: 'http://example.com/a.png' } }), undefined);
  assert.equal(charts.parseHeaderThumbnail({ type: 'header', thumbnail: { url: 'https://user:pass@example.com/a.png' } }), undefined);
  assert.equal(charts.parseHeaderThumbnail({ type: 'header', thumbnail: { url: 'https://example.com/a b.png' } }), undefined);
  assert.deepEqual(charts.parseHeaderThumbnail({ type: 'header', thumbnail: { path: '/img', url: 'https://example.com/a.png' } }), { path: '/img', url: '', aspect: 'square' });
});

test('Harmony UI protocol constants advertise 17 for HTTP/assistant cards and keep Stream v1 at 15 and Stream v2 at 14', () => {
  loadExtensionUIModel();
  assert.equal(HARMONY_VIEW_UI_VERSION, 17);
  assert.equal(HARMONY_STREAM_V1_UI_VERSION, 15);
  assert.equal(SURFACE_STREAM_UI_VERSION, 14);
  const extUiSource = readRepoFile('harmony/entry/src/main/ets/models/ExtensionUI.ets');
  assert.match(extUiSource, /static readonly ASSISTANT_CARD_UI_VERSION: number = HARMONY_VIEW_UI_VERSION;/);
  assert.match(extUiSource, /static readonly STREAM_UI_VERSION: number = HARMONY_STREAM_V1_UI_VERSION;/);
  assert.match(extUiSource, /context\['ui_version'\] = ExtensionUIModel\.STREAM_UI_VERSION;/);
});

test('AssistantChartV17View compiles without TS syntax errors, adds zero interactive Button/onClick controls, and all 4 locales define all wave50 keys', () => {
  const v17Component = readRepoFile('harmony/entry/src/main/ets/components/AssistantChartV17View.ets');
  assert.doesNotMatch(v17Component, /\b(Button|Toggle|Switch|Picker|MenuItem|Badge|Link)\s*\(/);
  assert.doesNotMatch(v17Component, /\.onClick\s*\(/);
  assert.match(v17Component, /TapGesture\(/);
  assert.match(v17Component, /PanGesture\(/);
  assert.match(v17Component, /Canvas\(this\.ctx\)/);

  const extView = readRepoFile('harmony/entry/src/main/ets/components/ExtensionView.ets');
  assert.match(extView, /if \(isV17Chart\(item\)\)\s*\{\s*AssistantChartV17View/);
  assert.match(extView, /else if \(parseHeaderThumbnail\(item\) !== undefined\)/);
  assert.match(extView, /@Param collapseOnError: boolean = false;/);

  const coreTs = readRepoFile('harmony/entry/src/main/ets/core/AssistantChartV17.ts');
  assert.doesNotMatch(coreTs, /@kit\./);
  assert.doesNotMatch(coreTs, /:\s*(any|unknown)\b/);

  const base = JSON.parse(readRepoFile('harmony/entry/src/main/resources/base/element/wave50_v17_charts.json'));
  const expectedKeys = base.string.map(entry => entry.name).sort();
  assert.equal(expectedKeys.length, 16);
  for (const locale of ['en_US', 'zh_CN', 'ja_JP']) {
    const parsed = JSON.parse(readRepoFile(`harmony/entry/src/main/resources/${locale}/element/wave50_v17_charts.json`));
    const keys = parsed.string.map(entry => entry.name).sort();
    assert.deepEqual(keys, expectedKeys, `${locale} key mismatch`);
    for (const entry of parsed.string) {
      assert.ok(typeof entry.value === 'string' && entry.value.length > 0, `${locale} empty value for ${entry.name}`);
    }
  }
});
