import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import {
  axisModel,
  isV17Chart,
  layoutBars,
  normalizeChartV17,
  parseHeaderThumbnail,
  usesRightAxis
} from '../entry/src/main/ets/core/AssistantChartV17.ts';
import {
  DEMO_ACTION_BATCH_SUMMARY,
  DEMO_V17_HEALTH_CHART_BLOCK
} from '../entry/src/main/ets/core/DemoRichMediaFixtures.ts';
import { parseMemoryDreamSource } from '../entry/src/main/ets/core/MemoryDreaming.ts';
import { parseCoreTaskDetailResponse } from '../entry/src/main/ets/core/TasksKernel.ts';

function readRepoFile(relPath) {
  return readFileSync(new URL('../' + relPath, import.meta.url), 'utf8');
}

const stubs = new Map([
  ['w55-stub:transport', `
    export class EndpointConfig {
      constructor(baseUrl, hubId, token, pin, managerId = '') {
        Object.assign(this, { baseUrl, hubId, token, pin, managerId });
      }
    }
    export class HttpFailure extends Error {
      constructor(status, code, resultUnknown = false, resultPending = false) {
        super(code || 'request_failed');
        this.status = status;
        this.code = code;
        this.resultUnknown = resultUnknown;
        this.resultPending = resultPending;
      }
    }
    export class HubTransport {}
  `],
  ['w55-stub:local-store', 'export class LocalStore {}'],
  ['w55-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { return new MutationStore(); } }'],
  ['w55-stub:arkts', 'export const util = { TextDecoder: { create: () => ({ decodeToString: () => "" }) } };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/Compatibility.ets') && specifier === '../core/ChatForwardWire') {
      return { url: new URL('../core/ChatForwardWire.ts', context.parentURL).href, shortCircuit: true };
    }
    if (specifier === '../platform/HubTransport') return { url: 'w55-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w55-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w55-stub:mutation-store', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'w55-stub:arkts', shortCircuit: true };
    if (specifier === '../core/DemoRichMediaFixtures') {
      return { url: new URL('../core/DemoRichMediaFixtures.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && (
      specifier === '../core/OutboundSenders' ||
      specifier === '../core/ClientLocale' ||
      specifier === '../core/SupervisionFleet'
    )) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier.endsWith('.ets') ? specifier : specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');

test('Wave 55 DEMO_V17_HEALTH_CHART_BLOCK satisfies UI v16 header.thumbnail and UI v17 dual-axis contracts', () => {
  const sections = DEMO_V17_HEALTH_CHART_BLOCK.sections;
  assert.equal(sections.length, 1);
  const items = sections[0].items;
  assert.equal(items.length, 2);

  const thumb = parseHeaderThumbnail(items[0]);
  assert.deepEqual(thumb, {
    path: '/demo/ReleaseDesk/preview-card.png',
    url: '',
    aspect: 'wide'
  });

  assert.equal(isV17Chart(items[1]), true);
  const chart = normalizeChartV17(items[1]);
  assert.equal(chart.series.length, 2);
  assert.equal(usesRightAxis(chart), true);
  assert.ok(axisModel(chart, 'left').ticks.length >= 2);
  assert.ok(axisModel(chart, 'right').ticks.length >= 2);
  assert.equal(layoutBars(chart).length, 1);

  assert.match(DEMO_ACTION_BATCH_SUMMARY, /^Review 2 personal Lark messages/);
});

test('Wave 55 DemoRepository showcases v17 chart, memory dreams + undo, labeled deliverables & batch Lark card', async () => {
  const repo = new DemoRepository();

  // 1. Main transcript appends v17 health chart after existing 3 items
  const assistant = await repo.call('/api/v1/assistant', 'GET');
  const mainId = assistant.main;
  const itemsRes = await repo.call(`/api/v1/sessions/demo-mac/${encodeURIComponent(mainId)}/items`, 'GET');
  assert.ok(itemsRes.items.length >= 4);
  assert.match(itemsRes.items[3].text, /Weekly Steps & Resting HR/);

  // 2. Open interactions preserves demo-plan-review first and includes demo-action-batch-lark-1
  const openIx = await repo.call('/api/v1/interactions?status=open', 'GET');
  assert.equal(openIx.interactions[0].id, 'demo-plan-review');
  const batchIx = openIx.interactions.find((row) => row.id === 'demo-action-batch-lark-1');
  assert.ok(batchIx);
  assert.equal(batchIx.interaction.tool_name, 'propose_external_actions');
  assert.equal(batchIx.interaction.always_honored, false);

  // 3. Memory dreaming history GET + undo POST + 409 second undo
  const dreams = await repo.call('/api/v1/assistant/memory/dreams', 'GET');
  assert.equal(dreams.current.state, 'waiting');
  assert.equal(dreams.last.id, 'dream-run-2');
  const srcTarget = parseMemoryDreamSource(dreams.last.change.sources[0].href);
  assert.equal(srcTarget?.session, mainId);
  assert.equal(srcTarget?.machine, 'demo-mac');

  const undone = await repo.call('/api/v1/assistant/memory/dreams/dream-run-2/undo', 'POST');
  assert.equal(undone.last.change.undo, 'undone');
  await assert.rejects(
    repo.call('/api/v1/assistant/memory/dreams/dream-run-2/undo', 'POST'),
    (err) => err && err.status === 409 && err.code === 'memory_dream_undo_conflict'
  );

  // 4. Labeled task deliverables on demo-todo-release & demo-todo-docs
  const releaseDetail = parseCoreTaskDetailResponse(await repo.call('/api/v1/tasks/demo-todo-release', 'GET'));
  assert.equal(releaseDetail?.deliverableLinks?.length, 3);
  assert.deepEqual(
    releaseDetail?.deliverableLinks?.map((d) => d.label),
    ['Release Desk Preview', 'Wave 54 Verification Report', 'HarmonyOS Parity Diff']
  );
  const docsDetail = parseCoreTaskDetailResponse(await repo.call('/api/v1/tasks/demo-todo-docs', 'GET'));
  assert.equal(docsDetail?.deliverableLinks?.length, 2);
  assert.equal(docsDetail?.deliverableLinks?.[0]?.label, 'Release Notes Draft');
});

test('Wave 55 ohosTest List.test.ets registers Wave55MegaE2E suite', () => {
  const listSrc = readRepoFile('entry/src/ohosTest/ets/test/List.test.ets');
  assert.match(listSrc, /import\s+wave55MegaE2ETests\s+from\s+'\.\/Wave55MegaE2E\.test'/);
  assert.match(listSrc, /wave55MegaE2ETests\(\);/);
});
