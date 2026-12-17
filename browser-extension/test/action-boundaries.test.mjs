import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import "../lib/actions.js";

const { shortcuts, popup, contextMenu } = globalThis.PersonaActions;
const root = new URL("../", import.meta.url);
const read = path => readFileSync(new URL(path, root), "utf8");
const manifest = JSON.parse(read("manifest.json"));
const runtime = JSON.parse(read("runtime-files.json"));
const html = read("popup.html");

// The zip also carries worker-only modules. Only this ordered subset can run
// on a host page. An extra script in both JSON files still widens that boundary.
const classic = [
  "lib/url-rules.js", "lib/compatibility.js", "lib/annotation-logic.js",
  "lib/actions.js", "lib/hotkeys.js", "lib/extension-theme.js",
  "lib/destination-picker.js", "lib/draft-queue.js", "annotation-mode.js", "content.js",
];

function checkRelease(m, files) {
  assert.equal(m.action.default_popup, "popup.html");
  assert.deepEqual(m.background, { service_worker: "background.js", type: "module" });
  assert.deepEqual(Object.keys(m.commands).sort(), Object.values(shortcuts).map(s => s.command).sort(), "commands");
  for (const entry of Object.values(m.commands)) {
    assert.deepEqual(Object.keys(entry), ["description"], "commands must remain unbound");
  }
  assert.deepEqual(m.content_scripts, [{
    matches: ["http://*/*", "https://*/*"], js: classic, run_at: "document_idle",
  }], "page injection");
  assert.ok(![...m.permissions, ...(m.optional_permissions ?? [])].includes("scripting"), "no programmatic injection");
  const shipped = [
    ...classic, "manifest.json", "background.js", "popup.html", "popup.css", "popup.js",
    "lib/context-xml.js", "lib/hub-client.js", "lib/popover-logic.js", "lib/qr-render.js", "lib/storage.js",
    ...Object.values(m.icons), ...["en", "ja", "zh_CN"].map(locale => `_locales/${locale}/messages.json`),
  ];
  assert.deepEqual([...files].sort(), shipped.sort(), "runtime files");
  for (const path of files) assert.ok(readFileSync(new URL(path, root)).length, path);
}

test("the published MV3 entry points and all packaged files agree with the catalog", () => {
  checkRelease(manifest, runtime);
  const copy = structuredClone(manifest);
  copy.commands["toggle-persona"].description = "Revised label";
  checkRelease(copy, runtime);
  for (const [why, change] of [
    ["commands", m => { m.commands.extra = { description: "Extra" }; }],
    ["unbound", m => { m.commands["toggle-persona"].suggested_key = { mac: "Command+Shift+P" }; }],
    ["page injection", m => m.content_scripts[0].js.push("lib/storage.js")],
    ["page injection", m => m.content_scripts.push({ js: ["extra.js"] })],
    ["page injection", m => { m.content_scripts[0].all_frames = true; }],
    ["page injection", m => m.content_scripts[0].js.reverse()],
    ["programmatic", m => m.permissions.push("scripting")],
  ]) {
    const mutant = structuredClone(manifest);
    change(mutant);
    assert.throws(() => checkRelease(mutant, runtime), new RegExp(why));
  }
  assert.throws(() => checkRelease(manifest, runtime.filter(f => f !== "lib/actions.js")), /runtime files/);
  assert.throws(() => checkRelease(manifest, [...runtime, "test/debug.js"]), /runtime files/);
});

// Only inspect tags and attributes. Ignore copy, comments, class names,
// attribute order and the spelling of quotes in the popup markup.
function checkPopup(source) {
  const ids = [], keys = [], scripts = [], submits = [];
  const parents = [];
  for (const [, closing, tag, attrs] of source.matchAll(/<!--[\s\S]*?-->|<(\/?)([\w-]+)\b((?:[^>"']|"[^"]*"|'[^']*')*)>/g)) {
    if (!tag) continue;
    if (closing) {
      parents.pop();
      continue;
    }
    const fields = Object.fromEntries([...attrs.matchAll(/([^\s=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s]+)))?/g)]
      .map(([, name, double, single, bare]) => [name.toLowerCase(), double ?? single ?? bare ?? ""]));
    const name = tag.toLowerCase();
    const type = fields.type?.toLowerCase();
    assert.ok(!Object.keys(fields).some(key => key.startsWith("on")), "inline handler");
    if ([popup.openPersonaBtn.elementId, popup.shortcutsSettingsBtn.elementId].includes(fields.id)) {
      assert.ok(parents.some(p => p.id === "view-connected"), "connected navigation");
      assert.ok(![...parents, fields].some(p => p.id !== "view-connected" && ("hidden" in p || "disabled" in p)),
        "navigation must remain reachable");
    }
    if (name === "script") scripts.push([type, fields.src]);
    if (name === "kbd") keys.push(fields.id);
    if (type === "submit") submits.push(fields.form ?? parents.find(p => p.tag === "form")?.id);
    if (!["meta", "link", "img", "input", "br", "hr"].includes(name)) parents.push({ ...fields, tag: name });
    if (name === "button" || name === "form" || name === "a" ||
        name === "input" && ["button", "checkbox", "radio", "image"].includes(type) ||
        ["button", "link", "switch", "menuitem"].includes(fields.role)) ids.push(fields.id);
  }
  assert.deepEqual(scripts, [["module", "popup.js"]], "popup module");
  assert.deepEqual(ids.sort(), Object.values(popup).map(c => c.elementId).sort(), "popup controls");
  assert.deepEqual(submits.sort(), Object.values(popup).filter(c => c.event === "submit").map(c => c.elementId).sort(), "submit actions");
  assert.deepEqual(keys.sort(), Object.values(shortcuts).map(s => s.label).sort(), "shortcut labels");
}

test("only declared popup controls can launch actions", () => {
  checkPopup(html);
  checkPopup(html.replace("Open Persona", "New copy").replace('class="shell"', "class='layout'") +
    "<!-- <button>Example</button> -->");
  for (const extra of ["<button id='extra'>", "<a href='/'>", "<span role=button>", "<input type=submit>",
    "<button id=signout-btn>", "<input type='checkbox' id='opt-in'>"]) {
    assert.throws(() => checkPopup(html + extra), /popup controls|submit actions/);
  }
  assert.throws(() => checkPopup(html.replace('class="shortcuts-card"', 'class="shortcuts-card" hidden')), /reachable/);
  assert.throws(() => checkPopup(html + "<script src='bypass.js'></script>"), /popup module/);
  assert.throws(() => checkPopup(html + "<span onclick='launch()'>"), /inline handler/);
});

// Count real registration sites, including those behind a conditional that a
// runtime test might not take. Skip comments and quoted copy / CSS as a unit.
function registrations(source) {
  const words = source.match(/\/\/[^\n]*|\/\*[\s\S]*?\*\/|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`|[\w$]+|[^\s]/g)
    .filter(word => !word.startsWith("//") && !word.startsWith("/*"));
  const result = [];
  for (let i = 0; i < words.length; i++) {
    const name = words[i], receiver = words[i - 2] === ")" ? "querySelector" : words[i - 2];
    if (["onclick", "onkeydown", "onkeyup"].includes(name) && words[i + 1] === "=") result.push(name);
    if (name === "__personaStartAnnotation" && words[i + 1] !== "=") result.push("start picker");
    if (words[i + 1] !== "(") continue;
    if (["button", "startAnnotation", "startAnnotationFromPage", "openPopover", "ensureUI"].includes(name) && words[i - 1] !== "function") {
      result.push(name);
    }
    if (name === "addListener" && ["onMessage", "onCommand", "onClicked"].includes(receiver)) result.push(receiver);
    if (name === "create" && receiver === "contextMenus") result.push("menu");
    if (name === "attachShadow") result.push("shadow");
    if (["executeScript", "registerContentScripts"].includes(name)) result.push(name);
    if (name === "addEventListener") {
      const event = words[i + 2].slice(1, -1);
      if (["click", "keydown", "keyup"].includes(event) ||
          ["window", "document", "globalThis"].includes(receiver)) {
        result.push(`${receiver}:${event}`);
      }
    }
  }
  return result.sort();
}

// Page listeners are either entry points or controls inside an existing editor.
// The popup's static listeners are checked against actual DOM bindings separately.
const sites = {
  "background.js": ["onCommand", "onClicked", "onMessage", ...Object.keys(contextMenu).map(() => "menu")],
  "popup.js": ["window:unload", "del:click", ...Object.entries(popup)
    .filter(([, control]) => control.event === "click").map(([name]) => name + ":click")],
  "content.js": [
    "ensureUI", "ensureUI", "ensureUI", // toast, popover and selection
    "start picker", "startAnnotationFromPage", "startAnnotationFromPage", "startAnnotationFromPage",
    "openPopover", "openPopover", "onMessage", "shadow", "window:scroll",
    "document:mouseup", "document:keyup", "document:mousedown", "document:keydown",
    "floatingBtn:click", "addDraftBtn:click", "closeBtn:click", "disableSiteBtn:click", "querySelector:click",
    "cancelBtn:click", "sendBtn:click", "commentInput:keydown",
  ],
  "annotation-mode.js": [
    "shadow", "document:mousemove", "document:mousedown", "document:mouseup", "document:wheel",
    "document:keydown", "document:keyup", "modeBtn:click", "cancel:click", "querySelector:click", "addBtn:click",
    "sendBtn:click", "ta:keydown",
  ],
  "lib/destination-picker.js": ["item:click", "trigger:click", "trigger:keydown", "clear:click", "panel:keydown"],
  "lib/draft-queue.js": [
    ...Array(7).fill("button"), // edit, save, remove, cancel, send, clear and undo
    "onMessage", "shadow", "element:click", "globalThis:pagehide", "globalThis:resize", "globalThis:scroll",
  ],
};

function checkSites(path, source) {
  assert.deepEqual(registrations(source), [...(sites[path] ?? [])].sort(), path + " registration");
}

test("new menu, popup, keyboard and page registrations cannot bypass the catalog", () => {
  for (const path of runtime.filter(f => f.endsWith(".js"))) checkSites(path, read(path));
  checkSites("content.js", read("content.js") + '\n// window.addEventListener("keyup", demo)\nconst style = ".extra { color: red }";');
  checkSites("popup.js", read("popup.js").replace("current.urlRulesMode", "state.urlRulesMode"));
  for (const [path, addition] of [
    ["background.js", 'chrome.contextMenus.create({ id: "extra" });'],
    ["background.js", "chrome.commands.onCommand.addListener(extra);"],
    ["popup.js", 'openPersonaBtn.addEventListener("click", extra);'],
    ["content.js", "ensureUI();"],
    ["content.js", 'if (ready) document.addEventListener("keydown", bypass);'],
    ["content.js", 'if (message.type === "extra") startAnnotationFromPage();'],
    ["annotation-mode.js", "startAnnotation();"],
    ["annotation-mode.js", "window.onkeydown = startAnnotation;"],
    ["lib/hotkeys.js", "window.addEventListener('keypress', extra);"],
    ["lib/destination-picker.js", 'button.addEventListener("click", extra);'],
    ["lib/draft-queue.js", 'actions.append(button("Extra", bypass));'],
    ["lib/draft-queue.js", 'extra.attachShadow({mode: "open"});'],
    ["lib/url-rules.js", "chrome.runtime.onMessage.addListener(extra);"],
  ]) assert.throws(() => checkSites(path, read(path) + "\n" + addition), /registration/);
});
