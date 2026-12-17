import { abilityDelegatorRegistry, Component, Driver, MatchPattern, ON, On } from '@kit.TestKit';
import { describe, expect, it } from '@ohos/hypium';
import { nativeTestContext } from './NativeContext';
import { fixtureArgument } from './NativeTransport.test';

const PERMISSION_DIALOG_IDS: readonly string[] = [
  'permission_dialog_allow_button',
  'Paf.Permission.button_confirm'
];

const SYSTEM_DIALOG_BUNDLES: readonly string[] = [
  'com.ohos.permissionmanager',
  'com.huawei.hmos.permissioncontroller',
  'com.huawei.hmos.inputmethod'
];

const SYSTEM_DIALOG_LABELS: readonly string[] = [
  '允许',
  '始终允许',
  '仅使用期间允许',
  'Allow',
  'While using the app',
  '同意',
  'Agree',
  '下一步',
  'Next',
  '完成',
  'Done',
  '确定',
  'OK',
  '开始使用',
  'Get started',
  '知道了'
];

function logVisual(message: string): void {
  console.error('[Wave56Visual] ' + message);
}

function assertPresent<T>(found: T | undefined | null, step: string, target: string): T {
  if (found !== undefined && found !== null) {
    return found;
  }
  const detail = 'missing:' + step + ':' + target;
  logVisual(detail);
  expect(detail).assertEqual('found');
  throw new Error(detail);
}

function colorModeLabel(): string {
  return fixtureArgument('cardDark') === '1' ? 'dark' : 'light';
}

async function captureShot(driver: Driver, tag: string): Promise<void> {
  const mode = colorModeLabel();
  const path = nativeTestContext().filesDir + '/w56_' + mode + '_' + tag + '.png';
  try {
    await driver.delayMs(350);
    const ok = await driver.screenCap(path);
    logVisual('SHOT:' + path + ' ok=' + String(ok));
  } catch (err) {
    logVisual('SHOT:' + path + ' err=' + String(err));
  }
}

async function dismissPermissionDialogIds(driver: Driver): Promise<boolean> {
  let dismissedAny = false;
  for (let round = 0; round < 3; round++) {
    let dismissed = false;
    for (const id of PERMISSION_DIALOG_IDS) {
      try {
        const button = await driver.findComponent(ON.id(id));
        if (button) {
          logVisual('dismissing permission dialog by id=' + id);
          await button.click();
          await driver.delayMs(350);
          dismissed = true;
          dismissedAny = true;
          break;
        }
      } catch (_) {}
    }
    if (!dismissed) break;
  }
  return dismissedAny;
}

async function clickSystemWindowLabel(driver: Driver, windowBundle: string, label: string): Promise<boolean> {
  const matchers: readonly On[] = [
    ON.inWindow(windowBundle).type('Button').text(label),
    ON.inWindow(windowBundle).text(label)
  ];
  for (const matcher of matchers) {
    try {
      const button = await driver.findComponent(matcher);
      if (button) {
        logVisual('dismissing system dialog bundle=' + windowBundle + ' text=' + label);
        await button.click();
        await driver.delayMs(350);
        return true;
      }
    } catch (_) {}
  }
  return false;
}

async function dismissSystemDialogs(driver: Driver, appBundleName: string): Promise<void> {
  for (let round = 0; round < 5; round++) {
    if (await dismissPermissionDialogIds(driver)) continue;
    const candidateBundles: string[] = SYSTEM_DIALOG_BUNDLES.slice();
    try {
      const focusedWindow = await driver.findWindow({ focused: true });
      const focusedBundle = focusedWindow ? await focusedWindow.getBundleName() : '';
      if (focusedBundle && focusedBundle !== appBundleName && !candidateBundles.includes(focusedBundle)) {
        candidateBundles.unshift(focusedBundle);
      }
    } catch (_) {}
    let dismissed = false;
    for (const sysBundle of candidateBundles) {
      for (const label of SYSTEM_DIALOG_LABELS) {
        if (await clickSystemWindowLabel(driver, sysBundle, label)) {
          dismissed = true;
          break;
        }
      }
      if (dismissed) break;
    }
    if (!dismissed) break;
  }
}

async function tryFindId(driver: Driver, id: string, timeoutMs: number = 1500): Promise<Component | undefined> {
  try {
    return await driver.waitForComponent(ON.id(id), timeoutMs);
  } catch (_) {
    return undefined;
  }
}

async function waitForId(
  driver: Driver,
  id: string,
  timeoutMs: number = 8000,
  step: string = 'waitForId'
): Promise<Component> {
  let found: Component | undefined = undefined;
  try {
    found = await driver.waitForComponent(ON.id(id), timeoutMs);
  } catch (err) {
    logVisual('waitForComponent error step=' + step + ' id=' + id + ' err=' + String(err));
  }
  return assertPresent(found, step, id);
}

async function waitForGone(
  driver: Driver,
  id: string,
  timeoutMs: number = 4000,
  step: string = 'waitForGone'
): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try {
      const existing = await driver.findComponent(ON.id(id));
      if (!existing) {
        await driver.delayMs(350);
        return;
      }
    } catch (_) {
      await driver.delayMs(350);
      return;
    }
    await driver.delayMs(120);
  }
  logVisual('waitForGone timed out step=' + step + ' id=' + id);
}

async function scrollSearchContainers(
  driver: Driver,
  containerType: string,
  target: On,
  step: string,
  down: boolean = true
): Promise<Component | undefined> {
  try {
    const scrollers = await driver.findComponents(ON.type(containerType));
    if (!Array.isArray(scrollers)) return undefined;
    for (let i = scrollers.length - 1; i >= 0; i--) {
      const scroller = scrollers[i];
      try {
        const bounds = await scroller.getBounds();
        const width = bounds.right - bounds.left;
        const height = bounds.bottom - bounds.top;
        if (height < 200 || width < 100) continue;
        const offset = Math.min(320, Math.max(80, Math.floor(height * 0.25)));
        const hit = await scroller.scrollSearch(target, down, offset);
        if (hit) return hit;
      } catch (err) {
        logVisual(step + ' ' + containerType + '[' + i + '] scrollSearch(' + String(down) + ') err=' + String(err));
      }
    }
  } catch (_) {}
  return undefined;
}

async function scrollModalUpForId(
  driver: Driver,
  id: string,
  step: string
): Promise<Component | undefined> {
  const matcher = ON.id(id);
  try {
    const immediate = await driver.findComponent(matcher);
    if (immediate) return immediate;
  } catch (_) {}

  let rectLeft = 0;
  let rectTop = 0;
  let rectRight = 0;
  let rectBottom = 0;
  let hasRect = false;
  try {
    const scrollers = await driver.findComponents(ON.type('Scroll'));
    if (Array.isArray(scrollers)) {
      for (let i = scrollers.length - 1; i >= 0; i--) {
        try {
          const b = await scrollers[i].getBounds();
          const w = b.right - b.left;
          const h = b.bottom - b.top;
          if (h >= 200 && w >= 100) {
            rectLeft = b.left;
            rectTop = b.top;
            rectRight = b.right;
            rectBottom = b.bottom;
            hasRect = true;
            break;
          }
        } catch (_) {}
      }
    }
  } catch (_) {}

  if (!hasRect) {
    try {
      const player = await driver.findComponent(ON.id('tour.player'));
      if (player) {
        const pb = await player.getBounds();
        if (pb.bottom - pb.top >= 150 && pb.right - pb.left >= 100) {
          rectLeft = pb.left;
          rectTop = pb.top;
          rectRight = pb.right;
          rectBottom = pb.bottom;
          hasRect = true;
        }
      }
    } catch (_) {}
  }

  if (!hasRect) {
    try {
      const displaySize = await driver.getDisplaySize();
      rectLeft = 0;
      rectTop = 0;
      rectRight = displaySize.x;
      rectBottom = displaySize.y;
      hasRect = rectBottom > 0 && rectRight > 0;
    } catch (_) {}
  }

  if (!hasRect) return undefined;

  const height = rectBottom - rectTop;
  const x = Math.floor((rectLeft + rectRight) / 2);
  const yStart = rectTop + Math.floor(height * 0.78);
  const yEnd = rectTop + Math.floor(height * 0.25);

  for (let swipeIdx = 0; swipeIdx < 6; swipeIdx++) {
    try {
      await driver.swipe(x, yStart, x, yEnd, 1400);
      await driver.delayMs(300);
      const hit = await driver.findComponent(matcher);
      if (hit) {
        try {
          const hb = await hit.getBounds();
          if (hb.bottom > rectBottom - 16) {
            await driver.swipe(
              x,
              rectTop + Math.floor(height * 0.65),
              x,
              rectTop + Math.floor(height * 0.40),
              1400
            );
            await driver.delayMs(250);
            const nudged = await driver.findComponent(matcher);
            if (nudged) return nudged;
          }
        } catch (_) {}
        return hit;
      }
    } catch (err) {
      logVisual(step + ' modal swipe err=' + String(err));
    }
  }
  return undefined;
}

async function waitForPrefix(
  driver: Driver,
  prefix: string,
  timeoutMs: number = 5000,
  step: string = 'waitForPrefix'
): Promise<Component> {
  const matcher = ON.id(prefix, MatchPattern.STARTS_WITH);
  let found: Component | undefined = undefined;
  try {
    found = await driver.waitForComponent(matcher, timeoutMs);
  } catch (err) {
    logVisual('waitForPrefix error step=' + step + ' prefix=' + prefix + ' err=' + String(err));
  }
  if (!found) {
    found = await scrollSearchContainers(driver, 'Scroll', matcher, step, true) ??
      await scrollSearchContainers(driver, 'List', matcher, step, true) ??
      await scrollSearchContainers(driver, 'Scroll', matcher, step, false) ??
      await scrollSearchContainers(driver, 'List', matcher, step, false);
  }
  return assertPresent(found, step, prefix + '*');
}

async function waitOrScrollForId(
  driver: Driver,
  id: string,
  timeoutMs: number = 5000,
  step: string = 'waitOrScrollForId',
  allowReverseScroll: boolean = false
): Promise<Component> {
  const matcher = ON.id(id);
  const direct = await tryFindId(driver, id, Math.min(timeoutMs, 1500));
  if (direct) return direct;

  const listDown = await scrollSearchContainers(driver, 'List', matcher, step, true);
  if (listDown) return listDown;

  const scrollDown = await scrollSearchContainers(driver, 'Scroll', matcher, step, true);
  if (scrollDown) return scrollDown;

  if (allowReverseScroll) {
    const listUp = await scrollSearchContainers(driver, 'List', matcher, step, false);
    if (listUp) return listUp;

    const scrollUp = await scrollSearchContainers(driver, 'Scroll', matcher, step, false);
    if (scrollUp) return scrollUp;
  }

  try {
    const displaySize = await driver.getDisplaySize();
    const x = Math.floor(displaySize.x / 2);
    const yHigh = Math.floor(displaySize.y * 0.35);
    const yLow = Math.floor(displaySize.y * 0.72);
    for (let swipeIdx = 0; swipeIdx < 3; swipeIdx++) {
      await driver.swipe(x, yLow, x, yHigh, 1400);
      await driver.delayMs(250);
      const hit = await driver.findComponent(matcher);
      if (hit) return hit;
    }
    if (allowReverseScroll) {
      for (let swipeIdx = 0; swipeIdx < 4; swipeIdx++) {
        await driver.swipe(x, yHigh, x, yLow, 1400);
        await driver.delayMs(250);
        const hit = await driver.findComponent(matcher);
        if (hit) return hit;
      }
    }
  } catch (err) {
    logVisual(step + ' swipe err=' + String(err));
  }

  let fallback: Component | undefined = undefined;
  try {
    fallback = await driver.waitForComponent(matcher, Math.min(timeoutMs, 2000));
  } catch (_) {}
  return assertPresent(fallback, step, id);
}

async function launchEntryAbilityAndEnterDemo(
  driver: Driver,
  delegator: abilityDelegatorRegistry.AbilityDelegator,
  bundleName: string
): Promise<void> {
  const startEntry = async (): Promise<void> => {
    await delegator.startAbility({
      bundleName: bundleName,
      moduleName: 'entry',
      abilityName: 'EntryAbility'
    });
  };

  await startEntry();
  await driver.delayMs(1200);
  await dismissSystemDialogs(driver, bundleName);

  let demoBtn = await tryFindId(driver, 'welcome.demo', 5000);
  let shellBtn = demoBtn ? undefined : await tryFindId(driver, 'shell.quick.palette', 1500);

  if (!demoBtn && !shellBtn) {
    logVisual('retrying EntryAbility launch');
    await dismissSystemDialogs(driver, bundleName);
    await startEntry();
    await driver.delayMs(1500);
    await dismissSystemDialogs(driver, bundleName);
    demoBtn = await tryFindId(driver, 'welcome.demo', 5000);
  }

  if (demoBtn) {
    await demoBtn.click();
    await driver.delayMs(1000);
    await dismissSystemDialogs(driver, bundleName);
    let tourBtn = await tryFindId(driver, 'tour.demo', 2500);
    if (!tourBtn) {
      tourBtn = await scrollModalUpForId(driver, 'tour.demo', 'launch_demo_tour');
    }
    if (tourBtn) {
      await tourBtn.click();
      await driver.delayMs(1200);
      await dismissSystemDialogs(driver, bundleName);
    }
  }

  await waitForId(driver, 'shell.quick.palette', 10000, 'launch_demo_shell');
}

async function ensureQuickPaletteTrigger(driver: Driver, step: string): Promise<Component> {
  for (let round = 0; round < 5; round++) {
    const closeTaskSheet = await tryFindId(driver, 'core_tasks.detail.close', 400);
    if (closeTaskSheet) {
      await closeTaskSheet.click();
      await waitForGone(driver, 'core_tasks.detail.close', 3000, step + ':close_task_sheet');
    }
    const closeHistorySheet = await tryFindId(driver, 'assistant.memory.history.close', 400);
    if (closeHistorySheet) {
      await closeHistorySheet.click();
      await waitForGone(driver, 'assistant.memory.history.close', 3000, step + ':close_history_sheet');
    }
    const existing = await tryFindId(driver, 'shell.quick.palette', 800);
    if (existing) return existing;
    const backBtn = await tryFindId(driver, 'shell.back', 1000);
    if (backBtn) {
      await backBtn.click();
      await driver.delayMs(400);
    } else {
      break;
    }
  }
  return await waitForId(driver, 'shell.quick.palette', 6000, step + ':quick_palette_trigger');
}

async function openQuickPaletteWithQuery(driver: Driver, query: string, step: string): Promise<void> {
  logVisual('openQuickPalette start step=' + step + ' query="' + query + '"');
  await waitForGone(driver, 'quick.palette.sheet', 3000, step + ':pre_sheet_gone');
  const trigger = await ensureQuickPaletteTrigger(driver, step);
  await trigger.click();
  let sheet = await tryFindId(driver, 'quick.palette.sheet', 3000);
  if (!sheet) {
    await dismissPermissionDialogIds(driver);
    const retryTrigger = await waitForId(driver, 'shell.quick.palette', 4000, step + ':retry_trigger');
    await retryTrigger.click();
  }
  await waitForId(driver, 'quick.palette.sheet', 6000, step + ':sheet');
  const search = await waitForId(driver, 'quick.palette.search', 4000, step + ':search');
  if (query.length > 0) {
    try {
      await search.inputText(query, { paste: true, addition: false });
    } catch (_) {
      await search.inputText(query);
    }
    await driver.delayMs(350);
  }
}

export default function wave56VisualAcceptanceTests(): void {
  describe('Wave56VisualAcceptance', (): void => {
    it('verifies_waves_46_to_55_visual_surfaces_and_captures_screenshots', 0, async (): Promise<void> => {
      const driver = Driver.create();
      const delegator = abilityDelegatorRegistry.getAbilityDelegator();
      const args = abilityDelegatorRegistry.getArguments();
      const bundleName = args.bundleName || 'com.example.persona.harmony';

      await launchEntryAbilityAndEnterDemo(driver, delegator, bundleName);
      if (fixtureArgument('cardDark') === '1') {
        await openQuickPaletteWithQuery(driver, 'Dark', 'dark_theme');
        const themeItem = await waitOrScrollForId(driver, 'quick.palette.item.action:toggle_theme', 5000, 'dark_theme:item');
        await themeItem.click();
        await waitForGone(driver, 'quick.palette.sheet', 4000, 'dark_theme:palette_gone');
        await driver.delayMs(600);
      }
      await captureShot(driver, '00_main_initial');

      const dockFoldBtn = await tryFindId(driver, 'interaction.task.fold', 2000);
      if (dockFoldBtn) {
        await dockFoldBtn.click();
        await driver.delayMs(500);
      }
      await captureShot(driver, '00b_after_fold');

      // 1. Main Chat -> UI v17 dual-axis chart + UI v16 header thumbnail
      await waitOrScrollForId(driver, 'assistant.chart.v17', 8000, 'main_chat:v17_chart', true);
      await waitOrScrollForId(driver, 'assistant.chart.v17.canvas', 5000, 'main_chat:v17_canvas', true);
      await captureShot(driver, '01_main_chat_v17_chart');

      // 2. CoreTasksView -> demo-todo-release (RolePipelineWorkflowCard + CardLinksView deliverables) & demo-todo-docs (TaskPRAuthFailureNotice)
      await openQuickPaletteWithQuery(driver, 'Todos', 'todos');
      const todosItem = await waitOrScrollForId(driver, 'quick.palette.item.workspace:todos', 5000, 'todos:item');
      await todosItem.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000, 'todos:palette_gone');

      const releaseRow = await waitOrScrollForId(driver, 'core_tasks.row.demo-todo-release', 8000, 'core_tasks:release_row');
      await releaseRow.click();
      await driver.delayMs(500);
      await waitOrScrollForId(driver, 'core_tasks.detail.workflow', 8000, 'core_tasks:workflow');
      await waitOrScrollForId(driver, 'core_tasks.detail.link.group', 8000, 'core_tasks:deliverables');
      await captureShot(driver, '02b_core_tasks_release_deliverables');
      await waitOrScrollForId(driver, 'todo.decisions.section', 8000, 'core_tasks:decisions');
      await captureShot(driver, '02_core_tasks_release_workflow_deliverables');

      const closeRelease = await tryFindId(driver, 'core_tasks.detail.close', 1200);
      if (closeRelease) {
        await closeRelease.click();
        await waitForGone(driver, 'core_tasks.detail.close', 4000, 'core_tasks:release_close');
        await driver.delayMs(500);
      }

      const docsRow = await waitOrScrollForId(driver, 'core_tasks.row.demo-todo-docs', 8000, 'core_tasks:docs_row');
      await docsRow.click();
      await driver.delayMs(600);
      await waitOrScrollForId(driver, 'core_tasks.detail.delivery_pr_auth_notice', 8000, 'core_tasks:pr_auth_notice');
      await driver.delayMs(350);
      await captureShot(driver, '03_core_tasks_docs_pr_auth');

      const closeDocs = await tryFindId(driver, 'core_tasks.detail.close', 1200);
      if (closeDocs) {
        await closeDocs.click();
        await waitForGone(driver, 'core_tasks.detail.close', 4000, 'core_tasks:docs_close');
        await driver.delayMs(500);
      }

      // 3. Knowledge -> Memory Dreaming history & diff (#26247)
      await openQuickPaletteWithQuery(driver, 'Knowledge', 'knowledge');
      const kbItem = await waitOrScrollForId(driver, 'quick.palette.item.workspace:knowledge', 5000, 'knowledge:item');
      await kbItem.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000, 'knowledge:palette_gone');

      const openMemoryBtn = await waitOrScrollForId(driver, 'knowledge.open_memory', 8000, 'knowledge:open_memory');
      await openMemoryBtn.click();
      await driver.delayMs(600);
      await waitOrScrollForId(driver, 'assistant.memory.dreaming', 8000, 'memory:dreaming_card');
      await waitOrScrollForId(driver, 'assistant.memory.history.current', 8000, 'memory:history_current');
      await captureShot(driver, '04_memory_dreaming_history');

      const reviewRow = await waitForPrefix(driver, 'assistant.memory.history.review.', 4000, 'memory:review_row');
      await reviewRow.click();
      const closeHistorySheet = await waitForId(driver, 'assistant.memory.history.close', 6000, 'memory:diff_sheet');
      await captureShot(driver, '05_memory_dreaming_diff');
      await closeHistorySheet.click();
      await waitForGone(driver, 'assistant.memory.history.close', 4000, 'memory:diff_closed');

      // 4. ActionBatchApprovalCard (propose_external_actions, Wave 54) on demo-agent-changelog
      await openQuickPaletteWithQuery(driver, 'Prepare the changelog', 'action_batch');
      const changelogItem = await waitForPrefix(driver, 'quick.palette.item.agent:', 5000, 'action_batch:agent_item');
      await changelogItem.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000, 'action_batch:palette_gone');
      let batchCard = await tryFindId(driver, 'interaction.permission.action_batch', 2000);
      if (!batchCard) {
        const reopenFold = await tryFindId(driver, 'interaction.task.fold', 1500);
        if (reopenFold) {
          await reopenFold.click();
          await driver.delayMs(400);
        }
      }
      await waitOrScrollForId(driver, 'interaction.permission.action_batch', 8000, 'action_batch:card');
      await captureShot(driver, '06_action_batch_approval');

      // 5. Settings v2 Overview
      await openQuickPaletteWithQuery(driver, 'Settings', 'settings');
      const settingsItem = await waitOrScrollForId(driver, 'quick.palette.item.workspace:settings', 5000, 'settings:item');
      await settingsItem.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000, 'settings:palette_gone');
      await waitForId(driver, 'settings_v2.home', 6000, 'settings:home');
      await captureShot(driver, '07_settings_v2_home');
    });
  });
}