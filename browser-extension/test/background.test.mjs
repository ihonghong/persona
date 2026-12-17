import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

function event() {
  return { addListener(listener) { this.fire = listener; } };
}

async function worker(t, data = {}) {
  const menus = new Map();
  const sent = [];
  const chrome = {
    storage: {
      local: {
        async get() { return data; },
        async set(patch) { Object.assign(data, patch); },
      },
      onChanged: event(),
    },
    runtime: { onInstalled: event(), onStartup: event(), onMessage: event() },
    contextMenus: {
      removeAll(callback) { menus.clear(); callback?.(); },
      create(menu) { menus.set(menu.id, menu.contexts); },
      onClicked: event(),
    },
    commands: { onCommand: event() },
    tabs: {
      async query() { return [{ id: 1 }]; },
      sendMessage(id, message) { sent.push(message); },
    },
  };
  globalThis.chrome = chrome;
  t.after(() => { delete globalThis.chrome; });
  await import(`../background.js?${t.name}`);
  const message = (type) => new Promise(resolve => chrome.runtime.onMessage.fire({ type }, {}, resolve));
  return { ...chrome, menus, sent, message };
}

test("install and upgrade clear legacy menus, only local opt-in installs both entries", async (t) => {
  const data = {};
  const w = await worker(t, data);
  w.menus.set("persona-comment-selection", ["selection"]);
  await w.runtime.onInstalled.fire();
  assert.equal(w.menus.size, 0);
  data["persona.contextMenusEnabled"] = true;
  const changes = { "persona.contextMenusEnabled": { newValue: true } };
  await w.storage.onChanged.fire(changes, "sync");
  assert.equal(w.menus.size, 0);
  await w.storage.onChanged.fire(changes, "local");
  assert.deepEqual(w.menus.get("persona-comment-selection"), ["selection"]);
  assert.ok(w.menus.get("persona-disable-site").includes("page"));
  w.menus.clear();
  await w.runtime.onStartup.fire();
  assert.equal(w.menus.size, 2);
  const click = { menuItemId: "persona-comment-selection", selectionText: "quote" };
  await w.contextMenus.onClicked.fire(click, { id: 1 });
  assert.equal(w.sent[0].type, "persona.openPopover");

  delete data["persona.contextMenusEnabled"];
  await w.storage.onChanged.fire({ "persona.contextMenusEnabled": { oldValue: true } }, "local");
  assert.equal(w.menus.size, 0);
  await w.contextMenus.onClicked.fire(click, { id: 1 });
  await w.contextMenus.onClicked.fire({ menuItemId: "persona-disable-site", pageUrl: "https://example.com" });
  assert.equal(w.sent.length, 1);
  assert.deepEqual(data, {});
});

test("commands reserve no chords and ignore stale bindings until explicitly enabled", async (t) => {
  const manifest = JSON.parse(readFileSync(new URL("../manifest.json", import.meta.url)));
  for (const name of ["toggle-persona", "annotate-page"]) {
    assert.equal(manifest.commands[name].suggested_key, undefined);
  }
  const data = { "persona.annotateEnabled": true };
  const w = await worker(t, data);
  await w.commands.onCommand.fire("toggle-persona");
  await w.commands.onCommand.fire("annotate-page");
  await w.message("persona.toggleEnabled");
  assert.equal(data["persona.showSelectionButton"], undefined);
  assert.deepEqual(w.sent, []);

  data["persona.inPageHotkeys"] = true;
  data["persona.annotateEnabled"] = false;
  await w.commands.onCommand.fire("annotate-page");
  assert.deepEqual(w.sent, []);
  data["persona.annotateEnabled"] = true;
  await w.commands.onCommand.fire("annotate-page");
  assert.equal(w.sent[0].type, "persona.startAnnotation");
  await w.commands.onCommand.fire("toggle-persona");
  assert.equal(data["persona.showSelectionButton"], true);
});

test("a failed settings read cannot turn on page tools", async (t) => {
  const w = await worker(t);
  w.storage.local.get = async () => { throw new Error("unavailable"); };
  w.menus.set("persona-comment-selection", ["selection"]);
  await w.runtime.onInstalled.fire();
  assert.equal(w.menus.size, 0);
  const settings = await w.message("persona.getSettings");
  for (const key of ["showSelectionButton", "annotateEnabled", "inPageHotkeys", "contextMenusEnabled"]) {
    assert.ok(!settings?.[key]);
  }
});

test("turning menus off while removal is pending supersedes the earlier opt-in", async (t) => {
  const data = { "persona.contextMenusEnabled": true };
  const w = await worker(t, data);
  const callbacks = [];
  w.contextMenus.removeAll = callback => { w.menus.clear(); callbacks.push(callback); };
  await w.runtime.onStartup.fire();
  data["persona.contextMenusEnabled"] = false;
  await w.storage.onChanged.fire({ "persona.contextMenusEnabled": { newValue: false } }, "local");
  for (const callback of callbacks) callback();
  assert.equal(w.menus.size, 0);
});

test("only catalog menus and commands dispatch, even when every tool is enabled", async t => {
  const data = { "persona.inPageHotkeys": true, "persona.contextMenusEnabled": true, "persona.annotateEnabled": true };
  const w = await worker(t, data);
  const { contextMenu, shortcuts } = globalThis.PersonaActions;
  await w.runtime.onInstalled.fire();
  const expected = Object.values(contextMenu).map(({ id, contexts }) => [id, contexts]);
  const check = menus => assert.deepEqual([...menus], expected, "registered menus");
  check(w.menus);
  assert.throws(() => check([...w.menus, ["extra", ["page"]]]), /registered menus/);
  await w.contextMenus.onClicked.fire({ menuItemId: "extra", selectionText: "quote" }, { id: 1 });
  await w.commands.onCommand.fire("extra");
  assert.deepEqual(w.sent, []);
  assert.equal(data["persona.showSelectionButton"], undefined);

  await w.contextMenus.onClicked.fire({ menuItemId: contextMenu.disableSite.id, pageUrl: "https://article.example.com/" });
  assert.equal(data["persona.urlRulesList"], "article.example.com");
  await w.contextMenus.onClicked.fire({ menuItemId: contextMenu.comment.id, selectionText: "quote" }, { id: 2 });
  await w.commands.onCommand.fire(shortcuts.annotate.command);
  assert.deepEqual(w.sent.map(m => m.type), [contextMenu.comment.message, shortcuts.annotate.message]);
  await w.commands.onCommand.fire(shortcuts.toggle.command);
  await w.message(shortcuts.toggle.message);
  assert.equal(data["persona.showSelectionButton"], true, "one gesture toggles only once");
});
