import assert from 'node:assert/strict';
import test from 'node:test';
import { resolveViewVisibility, ViewDataModelStore } from '../entry/src/main/ets/core/ViewExpr.ts';
import { HARMONY_VIEW_UI_VERSION, SurfaceStreamReducer } from '../entry/src/main/ets/core/SurfaceStream.ts';

test('section and component visibility follow local tab, step, and filter changes', () => {
  const store = new ViewDataModelStore({ tab: 'summary', step: 1, filter: 'all' });
  const section = { visible: { $expr: ['eq', { $expr: ['get', 'tab'] }, 'details'] } };
  const component = { visible: { $expr: ['and',
    { $expr: ['gte', { $expr: ['get', 'step'] }, 2] },
    { $expr: ['ne', { $expr: ['get', 'filter'] }, 'hidden'] }
  ] } };
  const visible = node => resolveViewVisibility(node.visible, store.snapshot());

  assert.equal(visible(section), false);
  assert.equal(visible(component), false);
  assert.equal(store.setKey('tab', 'details'), true);
  assert.equal(store.setKey('step', 2), true);
  assert.equal(visible(section), true);
  assert.equal(visible(component), true);
  assert.equal(store.setKey('filter', 'hidden'), true);
  assert.equal(visible(component), false);
  assert.equal(visible(section), true);
});

test('legacy and malformed visibility default to shown, while false is honored', () => {
  assert.equal(resolveViewVisibility(undefined, {}), true);
  assert.equal(resolveViewVisibility(false, {}), false);
  assert.equal(resolveViewVisibility({ $expr: ['get', 'absent'] }, {}), true);
  assert.equal(resolveViewVisibility({ $expr: ['invalid'] }, {}), true);
});

test('the v17 client still consumes the v14 begin frame defined by Surface Patch protocol 2', () => {
  const reducer = new SurfaceStreamReducer();
  const begin = { protocol: 2, surface_id: 'surface', seq: 1, op: 'surface_begin', fallback: 'Summary' };
  assert.equal(HARMONY_VIEW_UI_VERSION, 17);
  assert.equal(reducer.applyFrame({ ...begin, ui_version: 14 }).ok, true);
  assert.equal(reducer.isReadOnly(), true);
  assert.equal(reducer.fallbackText(), 'Summary');
});
