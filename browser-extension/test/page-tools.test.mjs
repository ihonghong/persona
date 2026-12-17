import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { readState } from "../lib/storage.js";

const read = path => readFileSync(new URL("../" + path, import.meta.url), "utf8");
const scripts = JSON.parse(read("manifest.json")).content_scripts[0].js;

// Run the actual classic scripts in manifest order. Record page interactions
// at the DOM boundary, without depending on the layout of either shadow tree.
async function page(data = {}, getSettings = readState) {
  const handlers = new Map(), messages = [], requests = [];
  const listeners = {
    addEventListener(type, fn) {
      if (!handlers.has(type)) handlers.set(type, new Set());
      handlers.get(type).add(fn);
    },
    removeEventListener(type, fn) { handlers.get(type)?.delete(fn); },
  };
  const fire = (type, event) => handlers.get(type)?.forEach(fn => fn(event));
  const area = { get: async () => data };
  const hosts = new Set();
  const document = {
    ...listeners,
    documentElement: {
      appendChild(el) { hosts.add(el); },
      contains(el) { return hosts.has(el); },
    },
    querySelectorAll() { return []; },
    querySelector() { return null; },
    createElement() {
      return {
        ownerDocument: document,
        style: {},
        addEventListener() {}, setAttribute() {}, append() {}, appendChild() {},
        querySelector() { return null; },
        attachShadow() { return document.createElement(); },
        remove() { hosts.delete(this); },
      };
    },
  };
  let changed, selectionReads = 0;
  const world = vm.createContext({
    ...listeners, document, URL, location: { href: "https://article.example.com/" },
    getSelection() { selectionReads++; return null; },
    clearTimeout() {}, setTimeout(fn) { fn(); },
    chrome: {
      runtime: {
        id: "test",
        onMessage: { addListener(fn) { messages.push(fn); } },
        sendMessage({ type }, callback) {
          requests.push(type);
          if (type === "persona.getSettings") return getSettings(area).then(callback);
          if (type === "persona.getCommandBindings") callback({ ok: true, commands: [] });
        },
      },
      storage: { onChanged: { addListener(fn) { changed = fn; } } },
    },
  });
  world.window = world;
  for (const path of scripts) vm.runInContext(read(path), world, { filename: path });
  await new Promise(setImmediate);
  return {
    hosts, requests, runtime: world.chrome.runtime,
    message(type) {
      let result;
      for (const listener of messages) listener({ type }, { id: "test" }, res => { result = res; });
      return result;
    },
    async set(key, value) {
      if (value === undefined) delete data[key];
      else data[key] = value;
      changed({ [key]: { newValue: value } }, "local");
      await new Promise(setImmediate);
    },
    select() {
      const before = selectionReads;
      fire("mouseup", { composedPath: () => [] });
      return selectionReads > before;
    },
    key(key) {
      let intercepted = false;
      fire("keydown", {
        isTrusted: true, key, ctrlKey: true, shiftKey: true,
        preventDefault() { intercepted = true; }, stopPropagation() {},
      });
      return intercepted;
    },
  };
}

test("a clean page leaves text and shortcuts alone but accepts an explicit popup request", async () => {
  const p = await page();
  assert.equal(p.select(), false);
  assert.equal(p.key("e"), false);
  assert.equal(p.key("p"), false);
  assert.equal(p.message("persona.startAnnotationFromPopup").reason, "disabled");
  assert.equal(p.message("persona.openPopover").ok, false);
  assert.equal(p.message("persona.commentSelection").reason, "no-selection");
  assert.equal(p.hosts.size, 0);
  assert.deepEqual(p.requests, ["persona.getSettings"]);
});

test("selection, menu and shortcuts opt in independently and reset on removal", async () => {
  const p = await page({ "persona.showSelectionButton": true });
  assert.equal(p.select(), true);
  await p.set("persona.showSelectionButton", undefined);
  assert.equal(p.select(), false);
  await p.set("persona.contextMenusEnabled", true);
  assert.equal(p.message("persona.openPopover").reason, "no-selection");
  assert.equal(p.select(), false);
  await p.set("persona.inPageHotkeys", true);
  assert.equal(p.key("p"), true);
  assert.ok(p.requests.includes("persona.toggleEnabled"));
  assert.equal(p.key("e"), false);
  await p.set("persona.inPageHotkeys", undefined);
  assert.equal(p.key("p"), false);
  assert.equal(p.hosts.size, 0);
});

test("a stale tab handles a rejected toggle without changing the selection preference", async () => {
  const p = await page({ "persona.inPageHotkeys": true });
  p.runtime.sendMessage = () => Promise.reject(new Error("Extension context invalidated"));
  assert.equal(p.key("p"), true);
  await new Promise(setImmediate);
  assert.equal(p.select(), false);
});

test("picker requires its own opt-in, stops on removal and obeys site rules", async () => {
  const p = await page({ "persona.annotateEnabled": true });
  assert.equal(p.message("persona.startAnnotation").ok, false);
  assert.equal(p.message("persona.startAnnotationFromPopup").ok, true);
  assert.equal([...p.hosts][0].id, "persona-annotation-host");
  await p.set("persona.annotateEnabled", undefined);
  assert.equal(p.hosts.size, 0);
  await p.set("persona.inPageHotkeys", true);
  await p.set("persona.annotateEnabled", true);
  assert.equal(p.key("e"), true);
  assert.equal(p.hosts.size, 1);
  await p.set("persona.urlRulesList", "article.example.com");
  assert.equal(p.hosts.size, 0);
  assert.equal(p.key("e"), false);
  assert.equal(p.message("persona.startAnnotationFromPopup").reason, "url-blocked");
  assert.equal(p.message("persona.commentSelection").reason, "url-blocked");
  assert.equal(p.hosts.size, 0);
});

test("a cached pre-update worker cannot present implicit defaults as saved choices", async () => {
  const p = await page({}, async () => ({
    showSelectionButton: true, annotateEnabled: true, inPageHotkeys: true,
    urlRulesMode: "blacklist", urlRules: "", hubUrl: "",
  }));
  assert.equal(p.select(), false);
  assert.equal(p.key("e"), false);
  assert.equal(p.message("persona.startAnnotationFromPopup").ok, false);
  assert.equal(p.hosts.size, 0);
});

test("a late settings reply cannot re-enable injection after all page tools are turned off", async () => {
  const first = Promise.withResolvers();
  let reads = 0;
  const p = await page({}, area => reads++ ? readState(area) : first.promise);
  const keys = ["showSelectionButton", "inPageHotkeys", "annotateEnabled", "contextMenusEnabled"];
  for (const key of keys) await p.set("persona." + key, true);
  assert.equal(p.select(), true);
  assert.equal(p.key("e"), true);
  assert.equal(p.hosts.size, 1);
  for (const key of keys) await p.set("persona." + key, false);
  const before = p.requests.length;
  first.resolve(Object.fromEntries(keys.map(k => [k, true])));
  await new Promise(setImmediate);
  assert.equal(p.select(), false);
  assert.equal(p.key("e"), false);
  assert.equal(p.key("p"), false);
  for (const type of ["persona.startAnnotation", "persona.startAnnotationFromPopup", "persona.openPopover"]) {
    assert.equal(p.message(type).reason, "disabled");
  }
  assert.equal(p.message("persona.unregistered"), undefined);
  assert.equal(p.message("persona.commentSelection").reason, "no-selection");
  assert.equal(p.requests.length, before);
  assert.equal(p.hosts.size, 0);
});
