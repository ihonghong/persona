import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import test from "node:test";
import ts from "typescript";
import { FILE, LIVE, NATIVE_ROLES, SHORTCUTS, TRAY, UPDATE } from "../src/shell-actions.js";

// Count the actual bindings, including duplicates. Copy, styles, status lines and
// separators have no identity here. A new host cannot silently publish a second menu.
const root = join(import.meta.dirname, "../../src");
const sources = Object.fromEntries(readdirSync(root, { recursive: true, encoding: "utf8" })
  .filter(path => /\.[cm]?[jt]sx?$/.test(path)).map(path => [path, readFileSync(join(root, path), "utf8")]));

function bindings(path: string, source: string): string[] {
  const file = ts.createSourceFile(path, source, ts.ScriptTarget.Latest, true);
  const found: string[] = [];
  const name = (node?: ts.Node): string => {
    if (!node) return "";
    if (ts.isIdentifier(node) || ts.isStringLiteralLike(node)) return node.text;
    if (ts.isPropertyAccessExpression(node)) return name(node.expression) + "." + name(node.name);
    if (ts.isElementAccessExpression(node)) return name(node.expression) + "." + name(node.argumentExpression);
    if (ts.isNonNullExpression(node)) return name(node.expression);
    return "?";
  };
  function visit(node: ts.Node) {
    if (ts.isObjectLiteralExpression(node)) {
      const fields = new Map(node.properties.map(p => [name(p.name), ts.isPropertyAssignment(p) ? p.initializer : p]));
      if (fields.has("role") && (path.endsWith("-menu.ts") || fields.has("label") || fields.has("submenu"))) {
        found.push("role " + name(fields.get("role")));
      }
      if ((fields.has("role") || path === "tray-menu.ts" && fields.has("click")) &&
          (fields.has("visible") || fields.has("enabled"))) found.push("conditional native control");
      if (fields.has("accelerator")) found.push("accelerator");
      if (fields.has("action") && (fields.has("label") || path === "island-model.ts" || path === "live.ts")) {
        found.push("action " + name(fields.get("action")));
      }
      if (fields.has("click") && (fields.has("label") || path.endsWith("-menu.ts"))) {
        const click = fields.get("click")!;
        if (path === "file-menu.ts") found.push("file " + name(fields.get("label")));
        else if (ts.isArrowFunction(click) && ts.isCallExpression(click.body)) found.push("dispatch " + name(click.body.expression));
        else found.push("click " + name(click));
      }
      if (fields.has("surface") && fields.has("hint") && fields.has("title")) {
        found.push("shortcut " + (ts.isPropertyAssignment(node.parent) ? name(node.parent.name) : name(fields.get("key"))));
      }
    }
    if (ts.isVariableDeclaration(node) && name(node.name) === "LIVE_ACTIONS" && node.initializer && ts.isArrayLiteralExpression(node.initializer)) {
      for (const value of node.initializer.elements) found.push("accept " + name(value));
    }
    if (ts.isNewExpression(node) && /(^|\.)(Menu|MenuItem|Tray)$/.test(name(node.expression))) found.push("new " + name(node.expression));
    if (ts.isImportSpecifier(node) && name(node.propertyName ?? node.name) === "globalShortcut") found.push("globalShortcut");
    if (ts.isCallExpression(node)) {
      const target = name(node.expression);
      const arg = name(node.arguments[0]);
      if (/(^|\.)(buildFromTemplate|setApplicationMenu|setContextMenu|globalShortcut\.register(All)?)$/.test(target)) found.push(target);
      if (arg === "before-input-event" && target.endsWith(".on")) found.push("key listener");
      if (target === "entries.enabled") found.push("preference " + arg);
      if (target === "window.desktopSetup.setShortcut") found.push("save " + arg);
      if (target === "tray.on" && arg === "click") found.push("tray click " + name(node.arguments[1]));
      if (target === "window.islandShell.live" || target === "window.islandShell.open") {
        const value = node.arguments[0];
        found.push(target + " " + (value && ts.isStringLiteralLike(value) ? JSON.stringify(arg) : arg));
      }
      if (path === "island.js") {
        if (target === "document.createElement" && arg === "button") found.push("button");
        if (target.endsWith(".addEventListener") && arg === "click") found.push("listener");
      }
    }
    ts.forEachChild(node, visit);
  }
  visit(file);
  return found.sort();
}

const tray = Object.entries(LIVE).flatMap(([id, p]) => "tray" in p ? [id] : []);
const island = Object.entries(LIVE).flatMap(([id, p]) => "island" in p ? [id] : []);
const nativeBindings = (roles: readonly string[]) => roles.map(role => "role " + role);
const expected: Record<string, string[]> = {
  "shell-actions.ts": Object.keys(SHORTCUTS).map(key => "shortcut " + key),
  "app-menu.ts": [...nativeBindings(NATIVE_ROLES), ...Object.entries(SHORTCUTS).flatMap(([key, entry]) =>
    entry.surface === "view" ? ["click actions." + key, "preference " + key] : [])],
  "main.ts": ["Menu.buildFromTemplate", "Menu.setApplicationMenu", "preference locateInSidebar"],
  "tray.ts": ["new Tray", "Menu.buildFromTemplate", "tray.setContextMenu", "tray click open"],
  "tray-menu.ts": [...Object.keys(TRAY).map(key => "click run." + key), "dispatch act"],
  "file-menu.ts": [...Object.keys(FILE).map(key => "file strings.FILE." + key), "Menu.buildFromTemplate", "preference fileMenu", "preference fileMenu"],
  "live.ts": [...tray.map(id => "action " + id), ...Object.values(LIVE).flatMap(p => "tray" in p && p.tray !== "required" ? ["preference " + p.tray] : [])],
  "update-state.ts": Object.keys(UPDATE).map(id => "action " + id),
  "window-zoom.ts": ["key listener"],
  "setup.js": ["save key"],
  "island.ts": ["preference ISLAND", ...island.map(id => "accept " + id)],
  "island-model.ts": island.filter(id => id !== "open").map(id => "action " + id),
  "island.js": ["button", "button", "button", "listener", "listener", "listener",
    "window.islandShell.open item.route", 'window.islandShell.live "open"', "window.islandShell.live action"],
};

test("every desktop shell binding belongs to its registered host exactly once", () => {
  for (const path of new Set([...Object.keys(sources), ...Object.keys(expected)])) {
    assert.deepEqual(bindings(path, sources[path]!), (expected[path] ?? []).toSorted(), path);
  }
});

test("a new entry, duplicate, accelerator or direct island dispatch changes the bindings", () => {
  for (const [path, addition] of [
    ["app-menu.ts", 'const extra = { label: "Extra", click: run };'],
    ["file-menu.ts", 'items.push({ label: strings.extra, click: () => launch() });'],
    ["tray-menu.ts", 'items.push({ label: labels.open, click: run.open });'],
    ["tray.ts", 'tray.on("click", other);'],
    ["live.ts", 'items.push({ label: labels.extra, action: "share" });'],
    ["update-state.ts", 'const extra = { label: text, action: "silent" };'],
    ["entry-preferences.ts", 'const extra = { debug: { title: "Debug", hint: "Help", surface: "tray" } };'],
    ["extra.ts", 'globalShortcut.register("Alt+X", run);'],
    ["extra.ts", 'import { globalShortcut as keys } from "electron"; keys.registerAll(keysToBind, run);'],
    ["extra.ts", 'const item = { accelerator: "Alt+X" };'],
    ["extra.ts", 'contents.on("before-input-event", run);'],
    ["island-model.ts", 'const extra = { action: "share", label: words.share };'],
    ["island.js", 'window.islandShell.live("call");'],
  ] as const) {
    const source = sources[path] ?? "";
    assert.notDeepEqual(bindings(path, source + "\n" + addition), bindings(path, source), addition);
  }
});

test("copy and style are free to change and a registered native role is a legal binding", () => {
  const menu = (label: string) => 'const item = { label: ' + JSON.stringify(label) + ', role: "reload" };';
  assert.deepEqual(bindings("app-menu.ts", menu("Refresh")), bindings("app-menu.ts", menu("click: launch")));
  assert.deepEqual(bindings("island.js", 'button.className = "button"; button.textContent = "Share";'), []);
  const extended = menu("Refresh") + 'const extra = { role: "help", type: "normal" };';
  assert.notDeepEqual(bindings("app-menu.ts", extended), nativeBindings(["reload"]));
  assert.deepEqual(bindings("app-menu.ts", extended), nativeBindings(["help", "reload"]));
});
