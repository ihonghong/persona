import { abilityDelegatorRegistry, Component, Driver, MatchPattern, ON, On } from '@kit.TestKit';
import { describe, expect, it } from '@ohos/hypium';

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

function logSmoke(message: string): void {
  console.error('[NativeUiSmoke] ' + message);
}

function assertPresent<T>(found: T | undefined | null, step: string, target: string): T {
  if (found !== undefined && found !== null) {
    return found;
  }
  const detail = 'missing:' + step + ':' + target;
  console.error('[NativeUiSmoke] ' + detail);
  expect(detail).assertEqual('found');
  throw new Error(detail);
}

async function dismissPermissionDialogIds(driver: Driver): Promise<boolean> {
  let dismissedAny = false;
  for (let round = 0; round < 3; round++) {
    let dismissed = false;
    for (const id of PERMISSION_DIALOG_IDS) {
      try {
        const button = await driver.findComponent(ON.id(id));
        if (button) {
          logSmoke('dismissing permission dialog by id=' + id);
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
        logSmoke('dismissing system dialog bundle=' + windowBundle + ' text=' + label);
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
    logSmoke('waitForComponent error step=' + step + ' id=' + id + ' err=' + String(err));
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
        logSmoke('waitForGone cleared step=' + step + ' id=' + id);
        await driver.delayMs(500);
        return;
      }
    } catch (_) {
      logSmoke('waitForGone cleared(err) step=' + step + ' id=' + id);
      await driver.delayMs(500);
      return;
    }
    await driver.delayMs(120);
  }
  logSmoke('waitForGone timed out step=' + step + ' id=' + id);
}

async function scrollSearchContainers(
  driver: Driver,
  containerType: string,
  target: On,
  step: string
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
        const hit = await scroller.scrollSearch(target, true, offset);
        if (hit) return hit;
      } catch (err) {
        logSmoke(step + ' ' + containerType + '[' + i + '] scrollSearch err=' + String(err));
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
      logSmoke(step + ' modal swipe err=' + String(err));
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
    logSmoke('waitForPrefix error step=' + step + ' prefix=' + prefix + ' err=' + String(err));
  }
  if (!found) {
    found = await scrollSearchContainers(driver, 'Scroll', matcher, step) ??
      await scrollSearchContainers(driver, 'List', matcher, step);
  }
  return assertPresent(found, step, prefix + '*');
}

async function waitOrScrollForId(
  driver: Driver,
  id: string,
  timeoutMs: number = 5000,
  step: string = 'waitOrScrollForId'
): Promise<Component> {
  const matcher = ON.id(id);
  try {
    const direct = await driver.waitForComponent(matcher, Math.min(timeoutMs, 1500));
    if (direct) return direct;
  } catch (_) {}
  const listHit = await scrollSearchContainers(driver, 'List', matcher, step);
  if (listHit) return listHit;
  try {
    const displaySize = await driver.getDisplaySize();
    const x = Math.floor(displaySize.x / 2);
    const yStart = Math.floor(displaySize.y * 0.65);
    const yEnd = Math.floor(displaySize.y * 0.28);
    for (let swipeIdx = 0; swipeIdx < 4; swipeIdx++) {
      await driver.swipe(x, yStart, x, yEnd, 1400);
      await driver.delayMs(250);
      const hit = await driver.findComponent(matcher);
      if (hit) return hit;
    }
  } catch (err) {
    logSmoke(step + ' swipe err=' + String(err));
  }
  const scrollHit = await scrollSearchContainers(driver, 'Scroll', matcher, step);
  if (scrollHit) return scrollHit;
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
    try {
      await delegator.startAbility({
        bundleName: bundleName,
        moduleName: 'entry',
        abilityName: 'EntryAbility'
      });
    } catch (err) {
      const msg = 'startAbility_failed:' + bundleName + ':' + String(err);
      console.error('[NativeUiSmoke] ' + msg);
      expect(msg).assertEqual('started');
      throw new Error(msg);
    }
  };

  await startEntry();
  await driver.delayMs(1200);
  await dismissSystemDialogs(driver, bundleName);

  let demoBtn: Component | undefined = undefined;
  let shellBtn: Component | undefined = undefined;
  try {
    demoBtn = await driver.waitForComponent(ON.id('welcome.demo'), 5000);
  } catch (_) {}

  if (!demoBtn) {
    try {
      shellBtn = await driver.waitForComponent(ON.id('shell.quick.palette'), 1500);
    } catch (_) {}
  }

  if (!demoBtn && !shellBtn) {
    let topInfo = 'unknown';
    try {
      const top = await delegator.getCurrentTopAbility();
      topInfo = String(top?.context?.abilityInfo?.bundleName || '') + '/' + String(top?.context?.abilityInfo?.name || '');
    } catch (err) {
      topInfo = 'topAbilityError:' + String(err);
    }
    logSmoke('welcome.demo and shell.quick.palette not found after 5s; topAbility=' + topInfo + '; retrying dialogs + startAbility');
    await dismissSystemDialogs(driver, bundleName);
    await startEntry();
    await driver.delayMs(1500);
    await dismissSystemDialogs(driver, bundleName);
    try {
      demoBtn = await driver.waitForComponent(ON.id('welcome.demo'), 5000);
    } catch (_) {}
  }

  if (demoBtn) {
    logSmoke('clicking welcome.demo');
    await demoBtn.click();
    await driver.delayMs(1000);
    await dismissSystemDialogs(driver, bundleName);
    let tourBtn: Component | undefined = undefined;
    try {
      tourBtn = await driver.waitForComponent(ON.id('tour.demo'), 2500);
    } catch (_) {}
    if (!tourBtn) {
      tourBtn = await scrollModalUpForId(driver, 'tour.demo', 'launch_demo_tour');
    }
    if (tourBtn) {
      logSmoke('clicking tour.demo');
      await tourBtn.click();
      await driver.delayMs(1200);
      await dismissSystemDialogs(driver, bundleName);
    }
  }

  await waitForId(driver, 'shell.quick.palette', 10000, 'launch_demo_shell');
}

async function openQuickPaletteWithQuery(driver: Driver, query: string, step: string): Promise<void> {
  logSmoke('openQuickPalette start step=' + step + ' query="' + query + '"');
  await waitForGone(driver, 'quick.palette.sheet', 3000, step + ':pre_sheet_gone');
  const trigger = await waitForId(driver, 'shell.quick.palette', 8000, step + ':open_trigger');
  try {
    const bounds = await trigger.getBounds();
    logSmoke(step + ' trigger bounds=' + JSON.stringify(bounds));
  } catch (_) {}
  await trigger.click();
  let sheet: Component | undefined = undefined;
  try {
    sheet = await driver.waitForComponent(ON.id('quick.palette.sheet'), 3000);
  } catch (_) {}
  if (!sheet) {
    logSmoke(step + ' quick.palette.sheet did not appear on first tap; retrying shell.quick.palette click');
    await dismissPermissionDialogIds(driver);
    const retryTrigger = await waitForId(driver, 'shell.quick.palette', 4000, step + ':retry_trigger');
    await retryTrigger.click();
  }
  await waitForId(driver, 'quick.palette.sheet', 6000, step + ':sheet');
  logSmoke(step + ' quick.palette.sheet visible');
  const search = await waitForId(driver, 'quick.palette.search', 4000, step + ':search');
  if (query.length > 0) {
    try {
      await search.inputText(query, { paste: true, addition: false });
    } catch (_) {
      await search.inputText(query);
    }
    await driver.delayMs(350);
    try {
      const actualText = await search.getText();
      logSmoke(step + ' query="' + query + '" actualSearchText="' + actualText + '"');
    } catch (_) {}
  }
}

async function scrollHorizontalForId(
  driver: Driver,
  scrollerId: string,
  targetId: string,
  timeoutMs: number = 8000,
  step: string = 'scrollHorizontalForId'
): Promise<Component> {
  const scroller = await waitForId(driver, scrollerId, timeoutMs, step + ':scroller');
  try {
    const displaySize = await driver.getDisplaySize();
    const sBounds = await scroller.getBounds();
    const y = Math.floor((sBounds.top + sBounds.bottom) / 2);
    const startX = Math.max(40, Math.min(displaySize.x - 40, sBounds.right - 24));
    const endX = Math.max(20, sBounds.left + 24);
    for (let attempt = 0; attempt < 4; attempt++) {
      const current = await driver.findComponent(ON.id(targetId));
      if (current) {
        const b = await current.getBounds();
        if (b.left >= 0 && b.right <= displaySize.x - 16) return current;
      }
      if (startX > endX + 40) {
        await driver.swipe(startX, y, endX, y, 1200);
        await driver.delayMs(250);
      } else break;
    }
  } catch (err) {
    logSmoke(step + ' horizontal swipe err=' + String(err));
  }
  return await waitForId(driver, targetId, 4000, step);
}

export default function nativeUiSmokeTests(): void {
  describe('NativeUiSmoke', (): void => {
    it('launches_demo_and_exercises_core_flagship_ui_journeys', 0, async (): Promise<void> => {
      const driver = Driver.create();
      const delegator = abilityDelegatorRegistry.getAbilityDelegator();
      const args = abilityDelegatorRegistry.getArguments();
      const bundleName = args.bundleName || 'com.example.persona.harmony';

      // 1. Enter Demo mode if on welcome screen; otherwise verify shell is already active.
      await launchEntryAbilityAndEnterDemo(driver, delegator, bundleName);

      // 2. Next-Message Suggestions on Main Demo conversation (exercises chat.suggestion.0 -> chat.input)
      const suggestion0 = await waitOrScrollForId(driver, 'chat.suggestion.0', 8000, 'main_chat:suggestion_0');
      await suggestion0.click();
      await driver.delayMs(350);

      // 3. Quick Command Palette open + search + close
      await openQuickPaletteWithQuery(driver, '', 'palette_open_close');
      const closePalette = await waitForId(driver, 'quick.palette.close', 4000, 'palette_open_close:close');
      await closePalette.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000, 'palette_open_close:gone');

      // 4. Token Usage via Quick Command Palette
      await openQuickPaletteWithQuery(driver, 'Token', 'token_usage');
      const usageItem = await waitOrScrollForId(driver, 'quick.palette.item.action:open_token_usage', 5000, 'token_usage:item');
      await usageItem.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000, 'token_usage:palette_gone');
      await waitForId(driver, 'token.usage.sheet', 6000, 'token_usage:sheet');
      await waitForId(driver, 'token.usage.summary', 8000, 'token_usage:summary');
      const closeUsage = await waitForId(driver, 'token.usage.close', 4000, 'token_usage:close');
      await closeUsage.click();
      await waitForGone(driver, 'token.usage.sheet', 4000, 'token_usage:gone');

      // 5. Starred Messages via Quick Command Palette
      await openQuickPaletteWithQuery(driver, 'Starred', 'starred');
      const starredItem = await waitOrScrollForId(driver, 'quick.palette.item.action:open_starred', 5000, 'starred:item');
      await starredItem.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000, 'starred:palette_gone');
      await waitForId(driver, 'starred.sheet', 6000, 'starred:sheet');
      await waitOrScrollForId(driver, 'starred.card.demo-star-1', 8000, 'starred:card');
      const closeStarred = await waitForId(driver, 'starred.close', 4000, 'starred:close');
      await closeStarred.click();
      await waitForGone(driver, 'starred.sheet', 4000, 'starred:gone');

      // 5b. ChatExportSheet (Markdown -> Card mode -> dark theme toggle -> close)
      await openQuickPaletteWithQuery(driver, 'Export', 'chat_export');
      const exportItem = await waitOrScrollForId(driver, 'quick.palette.item.action:export_chat', 5000, 'chat_export:item');
      await exportItem.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000, 'chat_export:palette_gone');
      await waitForId(driver, 'export.sheet', 6000, 'chat_export:sheet');
      const cardModeBtn = await waitForId(driver, 'export.mode.card', 4000, 'chat_export:card_mode');
      await cardModeBtn.click();
      await waitForId(driver, 'chat.export.card.canvas', 6000, 'chat_export:card_canvas');
      const cardDarkBtn = await waitForId(driver, 'export.card.theme.dark', 4000, 'chat_export:card_dark');
      await cardDarkBtn.click();
      const closeExport = await waitForId(driver, 'export.close', 4000, 'chat_export:close');
      await closeExport.click();
      await waitForGone(driver, 'export.sheet', 4000, 'chat_export:gone');

      // 5c. SpacesSheet (open -> release-ops -> verify spaces.md.edit -> back/close)
      await openQuickPaletteWithQuery(driver, 'Spaces', 'spaces');
      const spacesItem = await waitOrScrollForId(driver, 'quick.palette.item.action:open_spaces', 5000, 'spaces:item');
      await spacesItem.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000, 'spaces:palette_gone');
      await waitForId(driver, 'spaces.sheet', 6000, 'spaces:sheet');
      const releaseOps = await waitOrScrollForId(driver, 'spaces.item.release-ops', 8000, 'spaces:release_ops');
      await releaseOps.click();
      await waitOrScrollForId(driver, 'spaces.md.edit', 6000, 'spaces:md_edit');
      const backSpaces = await waitForId(driver, 'spaces.sheet.close', 4000, 'spaces:back');
      await backSpaces.click();
      await driver.delayMs(250);
      const closeSpaces = await waitForId(driver, 'spaces.sheet.close', 4000, 'spaces:close');
      await closeSpaces.click();
      await waitForGone(driver, 'spaces.sheet', 4000, 'spaces:gone');

      // 5d. DirectionsSheet (open -> tap row -> verify detail -> back/close)
      await openQuickPaletteWithQuery(driver, 'Directions', 'directions');
      const directionsItem = await waitOrScrollForId(driver, 'quick.palette.item.action:open_directions', 5000, 'directions:item');
      await directionsItem.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000, 'directions:palette_gone');
      await waitForId(driver, 'directions.sheet', 6000, 'directions:sheet');
      const releaseDir = await waitOrScrollForId(driver, 'directions.row.demo-dir-release', 8000, 'directions:row');
      await releaseDir.click();
      await waitOrScrollForId(driver, 'directions.filed.demo-agent-review', 6000, 'directions:filed');
      const backDirections = await waitForId(driver, 'directions.sheet.close', 4000, 'directions:back');
      await backDirections.click();
      await driver.delayMs(250);
      const closeDirections = await waitForId(driver, 'directions.sheet.close', 4000, 'directions:close');
      await closeDirections.click();
      await waitForGone(driver, 'directions.sheet', 4000, 'directions:gone');

      // 5e. StorageUsageSheet (open -> verify storage.map.volume -> close)
      await openQuickPaletteWithQuery(driver, 'Storage', 'storage_map');
      const storageItem = await waitOrScrollForId(driver, 'quick.palette.item.action:open_storage_map', 5000, 'storage_map:item');
      await storageItem.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000, 'storage_map:palette_gone');
      await waitForId(driver, 'storage.map.sheet', 6000, 'storage_map:sheet');
      await waitOrScrollForId(driver, 'storage.map.volume', 8000, 'storage_map:volume');
      const closeStorage = await waitForId(driver, 'storage.map.close', 4000, 'storage_map:close');
      await closeStorage.click();
      await waitForGone(driver, 'storage.map.sheet', 4000, 'storage_map:gone');

      // 6. Plan Card controls in demo-agent-review ("Review release checks")
      await openQuickPaletteWithQuery(driver, 'Review release checks', 'plan_card');
      const reviewAgent = await waitForPrefix(driver, 'quick.palette.item.agent:', 5000, 'plan_card:agent_item');
      await reviewAgent.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000, 'plan_card:palette_gone');
      await waitForId(driver, 'interaction.task.approve', 8000, 'plan_card:approve');
      await waitForId(driver, 'interaction.task.edits', 4000, 'plan_card:edits');
      let backFromSession: Component | undefined = undefined;
      try {
        backFromSession = await driver.waitForComponent(ON.id('shell.back'), 1500);
      } catch (_) {}
      if (backFromSession) {
        await backFromSession.click();
      }
      await waitForId(driver, 'shell.quick.palette', 6000, 'plan_card:back_to_main');

      // 7. Todos -> CoreTasksView (default) or legacy Personal Todos -> demo-todo-docs detail
      await openQuickPaletteWithQuery(driver, 'Todos', 'todos');
      const todosItem = await waitOrScrollForId(driver, 'quick.palette.item.workspace:todos', 5000, 'todos:item');
      await todosItem.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000, 'todos:palette_gone');
      let coreTaskRow: Component | undefined = undefined;
      try {
        coreTaskRow = await driver.waitForComponent(ON.id('core_tasks.row.demo-todo-docs'), 5000);
      } catch (_) {}
      if (!coreTaskRow) {
        coreTaskRow = await scrollSearchContainers(driver, 'List', ON.id('core_tasks.row.demo-todo-docs'), 'todos:core_row') ??
          await scrollSearchContainers(driver, 'Scroll', ON.id('core_tasks.row.demo-todo-docs'), 'todos:core_row');
      }
      if (coreTaskRow) {
        await coreTaskRow.click();
        await waitOrScrollForId(driver, 'todo.decisions.section', 8000, 'todos:core_decisions');
        let closeTaskSheet: Component | undefined = undefined;
        try {
          closeTaskSheet = await driver.waitForComponent(ON.id('core_tasks.detail.close'), 1500);
        } catch (_) {}
        if (closeTaskSheet) {
          await closeTaskSheet.click();
          await waitForGone(driver, 'core_tasks.detail.close', 4000, 'todos:core_close');
        }
      } else {
        const waitLine = await waitOrScrollForId(driver, 'todo.wait.line.demo-todo-docs', 8000, 'todos:wait_line');
        await waitLine.click();
        await waitForId(driver, 'todo.stage', 8000, 'todos:stage');
        await waitOrScrollForId(driver, 'todo.decisions.section', 8000, 'todos:decisions');
      }
      let backFromTodoDetail: Component | undefined = undefined;
      try {
        const existingPalette = await driver.findComponent(ON.id('shell.quick.palette'));
        if (!existingPalette) {
          backFromTodoDetail = await driver.waitForComponent(ON.id('shell.back'), 3000);
        }
      } catch (_) {}
      if (backFromTodoDetail) {
        await backFromTodoDetail.click();
      }
      await waitForId(driver, 'shell.quick.palette', 6000, 'todos:back_to_list');

      // 8. Knowledge Recordings -> demo-recording-notes -> Minutes
      await openQuickPaletteWithQuery(driver, 'Knowledge', 'knowledge');
      const kbItem = await waitOrScrollForId(driver, 'quick.palette.item.workspace:knowledge', 5000, 'knowledge:item');
      await kbItem.click();
      await waitForGone(driver, 'quick.palette.sheet', 4000, 'knowledge:palette_gone');
      const recordingsTab = await scrollHorizontalForId(driver, 'knowledge.kinds', 'knowledge.kind.recordings', 8000, 'knowledge:recordings_tab');
      await recordingsTab.click();
      const recordingEntry = await waitOrScrollForId(driver, 'knowledge.entry.recordings.demo-recording-notes', 8000, 'knowledge:recording_entry');
      await recordingEntry.click();
      await driver.delayMs(450);
      let minutesSection: Component | undefined = undefined;
      try {
        minutesSection = await driver.waitForComponent(ON.id('knowledge.recording.minutes'), 2000);
      } catch (_) {}
      if (!minutesSection) {
        let toolsBtn: Component | undefined = undefined;
        try {
          toolsBtn = await driver.waitForComponent(ON.id('knowledge.recording.tools'), 1500);
        } catch (_) {}
        if (!toolsBtn) {
          toolsBtn = await scrollSearchContainers(driver, 'Scroll', ON.id('knowledge.recording.tools'), 'knowledge:recording_tools');
        }
        if (toolsBtn) {
          logSmoke('expanding knowledge.recording.tools on wide layout');
          await toolsBtn.click();
          await driver.delayMs(400);
        }
        await waitOrScrollForId(driver, 'knowledge.recording.minutes', 8000, 'knowledge:recording_minutes');
      }
    });
  });
}
