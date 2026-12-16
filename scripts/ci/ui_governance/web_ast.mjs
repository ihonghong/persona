import { createInterface } from "node:readline";
import { createRequire } from "node:module";

const [, , compiler, version] = process.argv;
const ts = createRequire(import.meta.url)(compiler);

const functionNode = node => ts.isFunctionDeclaration(node) || ts.isFunctionExpression(node) || ts.isArrowFunction(node);
const jsx = node => ts.isJsxElement(node) || ts.isJsxSelfClosingElement(node);
const opening = node => node.openingElement ?? node;
const independent = name => /(?:Dialog|Modal|Form)$|^(form|dialog)$/.test(name);
const controls = new Set(["Button", "IconButton", "button", "MenuItem", "DropdownMenu.Item", "DropdownMenuItem"]);
const branch = node => ts.isBinaryExpression(node) &&
  [ts.SyntaxKind.AmpersandAmpersandToken, ts.SyntaxKind.BarBarToken, ts.SyntaxKind.QuestionQuestionToken].includes(node.operatorToken.kind);

function unwrap(node) {
  while (node && (ts.isParenthesizedExpression(node) || ts.isAsExpression(node) ||
         ts.isSatisfiesExpression(node) || ts.isNonNullExpression(node) || ts.isJsxExpression(node))) node = node.expression;
  return node;
}

function ref(node) {
  node = unwrap(node);
  if (!node) return "";
  if (ts.isIdentifier(node) || ts.isStringLiteralLike(node) || ts.isNumericLiteral(node)) return node.text;
  if ([ts.SyntaxKind.TrueKeyword, ts.SyntaxKind.FalseKeyword, ts.SyntaxKind.NullKeyword].includes(node.kind))
    return node.getText();
  if (ts.isPropertyAccessExpression(node)) return `${ref(node.expression)}.${node.name.text}`;
  return "";
}

function props(node) {
  const fields = ts.isObjectLiteralExpression(node) ? node.properties : opening(node).attributes.properties;
  return Object.fromEntries(fields.filter(field => field.name).map(field =>
    [field.name.text, unwrap(ts.isMethodDeclaration(field) ? field : field.initializer ?? field.name)]));
}

function key(fields, names) {
  for (const name of names) {
    const value = ref(fields[name]);
    if (value) return `${name}=${value}`;
  }
  return "";
}

function lazyImport(node, imports) {
  if (!ts.isCallExpression(node)) return;
  const callee = ref(node.expression);
  if (!/^(React\.)?lazy$/.test(callee) && imports[callee]?.[1] !== "lazy") return;
  let load = unwrap(node.arguments[0]?.body);
  let name = "default";
  if (load && ts.isCallExpression(load) && load.expression.name?.text === "then") {
    const result = unwrap(load.arguments[0]?.body);
    if (result && ts.isObjectLiteralExpression(result)) name = props(result).default?.name?.text ?? name;
    load = load.expression.expression;
  }
  if (load && ts.isCallExpression(load) && load.expression.kind === ts.SyntaxKind.ImportKeyword &&
      load.arguments[0] && ts.isStringLiteralLike(load.arguments[0])) return [load.arguments[0].text, name];
}

function bindings(source) {
  const imports = Object.create(null), exports = Object.create(null), stars = [], functions = new Map();
  function declare(name, value) {
    value = unwrap(value);
    if (!value) return;
    const lazy = lazyImport(value, imports);
    if (lazy) imports[name] = lazy;
    if (ts.isCallExpression(value) && /^(React\.)?(memo|forwardRef)$/.test(ref(value.expression))) {
      value = value.arguments[0];
      if (value && ts.isIdentifier(value)) exports[name] = [null, value.text];
    }
    if (value && functionNode(value) && value.body) functions.set(name, value);
  }
  for (const statement of source.statements) {
    const path = statement.moduleSpecifier?.text;
    if (ts.isImportDeclaration(statement)) {
      const clause = statement.importClause;
      if (clause?.name) imports[clause.name.text] = [path, "default"];
      for (const item of clause?.namedBindings?.elements ?? []) imports[item.name.text] = [path, (item.propertyName ?? item.name).text];
    } else if (ts.isExportDeclaration(statement)) {
      if (!statement.exportClause) stars.push(path);
      for (const item of statement.exportClause?.elements ?? []) exports[item.name.text] = [path, (item.propertyName ?? item.name).text];
    } else if (ts.isVariableStatement(statement)) {
      for (const item of statement.declarationList.declarations) declare(item.name.text, item.initializer);
    } else if (ts.isFunctionDeclaration(statement)) {
      const name = statement.name?.text ?? "default";
      declare(name, statement);
      if (statement.modifiers?.some(token => token.kind === ts.SyntaxKind.DefaultKeyword)) exports.default = [null, name];
    } else if (ts.isExportAssignment(statement)) {
      if (ts.isIdentifier(statement.expression)) exports.default = [null, statement.expression.text];
      else declare("default", statement.expression);
    }
  }
  return { imports, exports, stars, functions };
}

function scope(body, offers) {
  const values = new Map(), writes = new Map(), returns = [];
  let projected = false;
  function visit(node, guarded) {
    if (functionNode(node) || jsx(node)) return;
    if (ts.isVariableDeclaration(node) && node.initializer) values.set(node.name.text, node.initializer);
    if (ts.isReturnStatement(node)) { returns.push([node.expression, guarded]); return; }
    if (ts.isIfStatement(node)) {
      visit(node.thenStatement, true);
      if (node.elseStatement) visit(node.elseStatement, true);
      return;
    }
    if (ts.isBlock(node)) {
      for (const statement of node.statements) {
        visit(statement, guarded);
        if (ts.isIfStatement(statement)) {
          const arm = statement.thenStatement;
          if (ts.isReturnStatement(arm) || (ts.isBlock(arm) && arm.statements.some(ts.isReturnStatement))) guarded = true;
        }
      }
      return;
    }
    if (branch(node)) { visit(node.right, true); return; }
    if (ts.isCallExpression(node) && ref(node.expression) === "resolveConversationHeaderPlacements" &&
        ref(node.arguments[1]) === offers) projected = true;
    if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
        ts.isIdentifier(node.left)) values.set(node.left.text, node.right);
    if (ts.isCallExpression(node) && ["push", "unshift"].includes(node.expression.name?.text)) {
      const name = ref(node.expression.expression);
      if (!writes.has(name)) writes.set(name, []);
      for (const arg of node.arguments) writes.get(name).push([arg, guarded]);
    }
    ts.forEachChild(node, child => visit(child, guarded));
  }
  if (ts.isBlock(body)) visit(body, false);
  else returns.push([body, false]);
  return { values, writes, returns, projected };
}

function placementBinding(source, binding, regionId) {
  const constants = new Map();
  for (const statement of source.statements) {
    if (!ts.isVariableStatement(statement)) continue;
    for (const item of statement.declarationList.declarations) {
      const value = unwrap(item.initializer);
      if (value && ts.isStringLiteralLike(value)) constants.set(item.name.text, value.text);
      if (item.name.text !== binding || !value || !ts.isObjectLiteralExpression(value)) continue;
      const { region, entries } = props(value);
      if (constants.get(ref(region)) !== regionId || !entries || !ts.isObjectLiteralExpression(entries)) continue;
      const keys = entries.properties.map(field => ref(field.name?.expression));
      return Object.fromEntries(keys.filter(name => constants.has(name)).map(name => [name, constants.get(name)]));
    }
  }
  return {};
}

// Only the actual projection may connect a false cold-start default to a bound banner.
function bannerSwitches(source, functions) {
  const ids = placementBinding(source, "conversationChromePlacementBinding", "core/conversation.chrome");
  const defaults = source.statements.filter(ts.isVariableStatement).flatMap(s => [...s.declarationList.declarations])
    .find(d => ref(d.name) === "DEFAULT_CONVERSATION_CHROME")?.initializer;
  const projection = functions.get("projectConversationChrome");
  if (!defaults || !ts.isObjectLiteralExpression(defaults) || !projection) return {};
  const cold = props(defaults), switches = {};
  for (const [result] of scope(projection.body).returns) {
    if (!result || !ts.isObjectLiteralExpression(result)) continue;
    for (const [name, value] of Object.entries(props(result))) {
      if (cold[name]?.kind !== ts.SyntaxKind.FalseKeyword || !ts.isCallExpression(value) || ref(value.expression) !== "shown") continue;
      const symbol = ref(value.arguments[0]);
      if (ids[symbol]) switches[name] = { symbol, id: ids[symbol] };
    }
  }
  return switches;
}

// The operation and its dispatch argument survive copy, icon, and test selector edits.
function target(node) {
  node = unwrap(node);
  if (!node) return "";
  if (functionNode(node) || ts.isMethodDeclaration(node)) return target(node.body);
  if (ts.isBlock(node)) return node.statements.map(target).filter(Boolean).join("+");
  if (ts.isExpressionStatement(node) || ts.isReturnStatement(node) || ts.isVoidExpression(node) ||
      ts.isAwaitExpression(node)) return target(node.expression);
  if (ts.isCallExpression(node)) {
    const name = ref(node.expression);
    if (/^(console\.)?(log|debug|trace)$/.test(name)) return "";
    if (/(?:^|\.)(?:copy|copyText|copyToClipboard|writeText)$/.test(name)) return name;
    const arg = unwrap(node.arguments[0]);
    return arg && ts.isStringLiteralLike(arg) ? name + "(" + arg.text + ")" : name;
  }
  return ref(node);
}

function operation(fields) {
  return target(fields.onClick ?? fields.onSelect ?? fields.onPress ?? fields.click ?? fields.run ??
                fields.action ?? fields.onToggle ?? fields.onChange ?? fields.href ?? fields.to);
}

const compact = node => node.getText().replace(/\s+/g, "");

const popupPreferences = new Map([
  ["toggleSelectionBtn", "showSelectionButton"], ["toggleAnnotateBtn", "annotateEnabled"],
  ["toggleInPageHotkeys", "inPageHotkeys"], ["toggleContextMenus", "contextMenusEnabled"],
]);

// Only the matching storage write and local presentation updates are preference changes.
function preferenceSave(toggle, handler) {
  const key = popupPreferences.get(toggle);
  if (!key || !handler || !functionNode(handler)) return false;
  const save = "save" + key[0].toUpperCase() + key.slice(1) + "(" + toggle + ".checked)";
  const body = handler.body;
  if (!ts.isBlock(body)) return compact(body) === save;
  const [first, ...rest] = body.statements;
  if (!first || !ts.isExpressionStatement(first)) return false;
  const call = first.expression;
  if (compact(ts.isAwaitExpression(call) ? call.expression : call) !== save) return false;
  const updates = new Set(["renderPageTools()", "hidePickerStatus()", "setPickerCtaEnabled(toggleAnnotateBtn.checked)",
                           "if(toggleAnnotateBtn.checked)hidePickerStatus()"]);
  return rest.every(statement => updates.has(compact(statement).replace(/;$/, "")));
}

// Only positive conjunctions can be tightened one term at a time. Keep alternatives and negations intact.
function* conjuncts(expr) {
  expr = unwrap(expr);
  if (ts.isBinaryExpression(expr) && expr.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken) {
    yield* conjuncts(expr.left);
    yield* conjuncts(expr.right);
  } else yield expr;
}

function visibility(node, bannerGates) {
  const conditions = [];
  function positive(expr, suffix = "") {
    for (const term of bannerGates ? conjuncts(expr) : [expr]) {
      conditions.push(compact(term) + suffix);
      if (bannerGates && ts.isPropertyAccessExpression(term) && ref(term.expression) === "chromePlacements")
        bannerGates.push(term.name.text);
    }
  }
  for (let parent = node.parent; parent && !functionNode(parent); node = parent, parent = parent.parent) {
    if (branch(parent) && node === parent.right) {
      if (parent.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken) positive(parent.left, "&&");
      else conditions.push(compact(parent.left) + parent.operatorToken.getText());
    }
    if (ts.isConditionalExpression(parent) && node !== parent.condition) {
      if (node === parent.whenFalse) conditions.push("!" + compact(parent.condition));
      else positive(parent.condition);
    }
    if (ts.isIfStatement(parent)) {
      if (node === parent.elseStatement) conditions.push("!" + compact(parent.expression));
      else positive(parent.expression);
    }
    if (ts.isBlock(parent)) {
      for (const statement of parent.statements) {
        if (statement === node) break;
        if (ts.isIfStatement(statement) && ts.isReturnStatement(statement.thenStatement))
          conditions.push("!" + compact(statement.expression));
      }
    }
  }
  return conditions.join(" && ");
}

// A row owns its display components, including marks wrapped in plain spans.
// The popover also owns search and filter controls. Only its options are rows.
function rowMark(node, rows, condition, claimedPlacements) {
  // A layout wrapper does not add a second mark around its child.
  const tagName = ref(opening(node).tagName);
  if (node.children?.length && tagName !== "span" && tagName !== "svg" && !tagName.endsWith("Badge")) return;
  let placement, option = false, decorative = false;
  for (let p = node; p; p = p.parent) {
    if (functionNode(p) || ts.isVariableDeclaration(p)) {
      const owner = ref(p.name);
      if (!Object.hasOwn(rows, owner)) continue;
      if (rows[owner] === "containers" && !option) return;
      if (decorative && !condition && !placement) return;
      if (placement) claimedPlacements.add(placement);
      return { owner, placement: ref(placement) || (placement ? compact(placement) : ""),
        literal: !!placement && ts.isStringLiteralLike(placement) };
    }
    if (!jsx(p)) continue;
    const fields = props(p), tag = ref(opening(p).tagName);
    if (controls.has(tag) || fields.onPress || fields.onSelect ||
        fields.onClick && tag !== "a" && !fields["data-row-key"]) return;
    if (p !== node && tag.endsWith("Badge")) return;
    option ||= ref(fields.role) === "option";
    decorative ||= ["true", "aria-hidden"].includes(ref(fields["aria-hidden"])) ||
      ["true", "decorative"].includes(ref(fields.decorative));
    placement ??= fields["data-ui-placement"] ?? fields.placementId;
  }
}

// The page owns the strips above the chat pane, including children supplied to the frame.
// Do not treat the message stream or the dock as banners.
function bannerOwner(node, banners) {
  for (let p = node; p; p = p.parent) {
    if (jsx(p) && props(p)["data-chat-pane"]) return;
    if ((ts.isVariableDeclaration(p) || functionNode(p)) && Object.hasOwn(banners, ref(p.name))) return ref(p.name);
  }
}

function discover(source, imports, line, offers, rows, banners) {
  const entries = [], filters = [];
  const claimedPlacements = new Set();
  const lists = /(?:actions?|tools?|buttons?|filters?|options?|tabs?|shortcuts?|menus?|menuItems|commands?|categories|badges?|features?|toolbar|overflow)$/i;
  const component = /(?:Button|Toggle|Switch|Shortcut|MenuItem|Action|Link|Badge|FilterChip|Launcher)$/;
  function add(node, kind, fields = {}, value = "", local = "", supplier = "", banner) {
    const id = key(fields, ["data-ui-placement", "placementId", "id", "key", "value", "command", "role"]);
    const owner = ts.findAncestor(node, p => ts.isFunctionDeclaration(p) || ts.isVariableDeclaration(p));
    const slot = ts.findAncestor(node, p => jsx(p) && /^(?:Menu|Toolbar|header|footer|nav)$/.test(ref(opening(p).tagName)));
    const position = key(fields, ["slot", "placement", "region", "position", "surface"]) ||
      (slot ? ref(opening(slot).tagName) : "");
    const guard = ["visible", "hidden", "when", "show"].find(name => fields[name]);
    const bannerGates = banner ? [] : undefined;
    const condition = [visibility(node, bannerGates), guard && guard + "=" + compact(fields[guard])].filter(Boolean).join(" && ");
    const mark = rows && jsx(node) && (kind === "mount" || kind.endsWith("Badge"))
      ? rowMark(node, rows, condition, claimedPlacements) : undefined;
    entries.push({ kind, id: id || value, owner: supplier || ref(owner?.name), position, condition, mark, banner, bannerGates,
      target: operation(fields), local, line: line(node) });
    if (kind === "button" && fields["data-ui-placement"]) entries.at(-1).preview = previewChoice(node, fields);
  }
  // The workbench renders a selectable sample of the registered entry.
  // Keep the button in the comparison and distinguish direct selection from execution.
  function previewChoice(node, fields) {
    const click = fields.onClick, id = fields["data-ui-placement"];
    if (!ts.isStringLiteralLike(id) || !click || !ts.isCallExpression(click) ||
        ref(click.expression) !== "pickItem" || click.arguments.length !== 2 ||
        !click.arguments.every(ts.isStringLiteralLike) || click.arguments[1].text !== id.text ||
        ref(fields.type) !== "button" ||
        opening(node).attributes.properties.some(p => !p.name?.text || (p.name.text.startsWith("on") && p.name.text !== "onClick"))) return;
    const scene = ts.findAncestor(node, functionNode);
    if (ref(scene?.name) !== "ChatScene" || imports.createPickItem?.[0] !== "../previewShared" ||
        imports.createPickItem[1] !== "createPickItem") return;
    const gate = ts.findAncestor(node, branch);
    if (gate?.operatorToken.kind !== ts.SyntaxKind.AmpersandAmpersandToken ||
        !ts.isCallExpression(gate.left) || ref(gate.left.expression) !== "shown") return;
    const { values } = scope(scene.body);
    const picker = values.get("pickItem"), entry = values.get(ref(gate.left.arguments[0]));
    if (!picker || compact(picker) !== "createPickItem(onSelectItem)" || !entry ||
        !ts.isCallExpression(entry) || ref(entry.expression) !== "entryOf" || ref(entry.arguments[1]) !== id.text) return;
    const region = unwrap(values.get(ref(entry.arguments[0])));
    if (region && ts.isCallExpression(region) && ref(region.expression) === "regionsById.get" &&
        ref(region.arguments[0]) === click.arguments[0].text) return [click.arguments[0].text, id.text];
  }
  function collection(node) {
    for (let p = node.parent; p; p = p.parent) {
      if (ts.isVariableDeclaration(p) || ts.isPropertyAssignment(p) || ts.isJsxAttribute(p)) return ref(p.name);
      if (ts.isCallExpression(p) && /^(push|unshift|concat)$/.test(p.expression.name?.text))
        return ref(p.expression.expression);
      if (functionNode(p)) return ref(p.name);
    }
    return "";
  }
  function visit(node) {
    if (jsx(node)) {
      const local = ref(opening(node).tagName), fields = props(node);
      const imported = imports[local]?.[1];
      const name = imported && imported !== "default" ? imported : local;
      const input = name === "input" && /^(checkbox|radio|button|submit)$/.test(ref(fields.type));
      const control = controls.has(name) || component.test(name) || input || name === "a" || name === "option" ||
        fields.onClick || fields.onPress || fields.onSelect || /^(button|switch|link|menuitem)$/.test(ref(fields.role));
      const banner = banners && !control && !/^(React\.)?(Suspense|Fragment)$/.test(name) &&
        (/^[A-Z]/.test(local) || /^(aside|output)$/.test(name) || /^(alert|status|banner)$/.test(ref(fields.role)) ||
          node.children?.some(child => ts.isJsxText(child) && child.text.trim() ||
            ts.isJsxExpression(child) && child.expression && ref(child.expression) !== "children" &&
              !branch(child.expression) && !jsx(child.expression))) &&
        bannerOwner(node, banners);
      if (control || banner || /^[A-Z]/.test(local) || rows && (name === "img" || name === "svg"))
        add(node, control ? name : "mount", fields, "", local, "", banner);
      const placement = fields["data-ui-placement"];
      if (banner && placement && ts.isIdentifier(placement)) entries.at(-1).bannerImport = imports[placement.text];
      for (const prop of ["items", "actions", "more", "toolbar", "overflow"]) {
        const feed = fields[prop];
        if (feed && ref(feed)) add(node, "feed " + prop, {}, ref(feed));
      }
    } else if (ts.isObjectLiteralExpression(node) && !offers.has(node)) {
      const fields = props(node), list = collection(node);
      // An explicit opt-in is a registered, hidden default. Retain any other expression for comparison.
      if (source.fileName === "browser-extension/lib/storage.js" && ts.isReturnStatement(node.parent)) {
        for (const key of popupPreferences.values()) {
          if (!fields[key]) continue;
          const value = compact(fields[key]);
          if (value === `raw[STORAGE_KEYS.${key}]===true` || value === "false")
            add(node, "opt-in preference", {}, key);
          else add(node, "entry preference", { visible: fields[key] }, key);
        }
      }
      if (fields.click || fields.onSelect || fields.onClick || fields.onPress ||
          fields.role && /Menu|quit|close|reload|toggleDevTools/.test(ref(fields.role)) ||
          (fields.label || fields.title) && (fields.action || fields.run || fields.href || fields.role) ||
          lists.test(list) && (fields.key || fields.id || fields.value || fields.action || fields.run) ||
          fields.id && (fields.clients || fields.hosts || fields.surfaces || fields.positions)) {
        add(node, "item " + list, fields);
        for (const prop of ["clients", "hosts", "surfaces", "positions", "platforms", "formFactors"]) {
          const values = fields[prop];
          if (values && ts.isArrayLiteralExpression(values))
            for (const item of values.elements) add(item, prop + " " + key(fields, ["id", "key"]), {}, ref(item));
        }
      }
    } else if (ts.isArrayLiteralExpression(node) || ts.isCallExpression(node) &&
               /^(push|unshift|concat)$/.test(node.expression.name?.text)) {
      const list = ts.isCallExpression(node) ? ref(node.expression.expression) : collection(node);
      if (lists.test(list) || list === "items" || list === "out") {
        for (const item of node.elements ?? node.arguments) {
          if (ts.isStringLiteralLike(item) || ts.isIdentifier(item) || ts.isPropertyAccessExpression(item) ||
              ts.isCallExpression(item) || ts.isSpreadElement(item))
            add(item, "item " + list, {}, target(ts.isSpreadElement(item) ? item.expression : item));
        }
      }
    }
    if (ts.isSpreadElement(node) && ts.isArrayLiteralExpression(node.parent) &&
        node.parent.elements.length > 1 && /ordered|sorted|\.sort\(/i.test(compact(node.expression))) {
      for (const item of node.parent.elements)
        if (item !== node) add(item, "after ordering", {}, target(ts.isSpreadElement(item) ? item.expression : item));
    }
    if (ts.isIfStatement(node) && /\.visibility\s*[!=]==?\s*["'](?:hidden|pinned|more)["']/.test(node.expression.getText()))
      filters.push(compact(node.expression));
    if (ts.isCallExpression(node)) {
      const name = ref(node.expression), arg = ref(node.arguments[0]);
      if (/\.contextMenus\.create$/.test(name) && node.arguments[0] && ts.isObjectLiteralExpression(node.arguments[0]))
        add(node, "context menu", props(node.arguments[0]));
      const popup = source.fileName === "browser-extension/popup.js";
      if (name.endsWith(".addEventListener") && (arg === "click" || popup && arg === "change")) {
        const owner = popup ? ref(node.expression.expression) : "";
        if (arg === "change" && preferenceSave(owner, node.arguments[1]))
          add(node, "opt-in preference", {}, name, "", owner);
        else add(node, arg, { click: node.arguments[1] }, name, "", owner);
      }
      if (source.fileName === "desktop/src/main.ts" && (name === "appMenuTemplate" || name === "installTray")) {
        const handlers = node.arguments.at(-1);
        if (handlers && ts.isObjectLiteralExpression(handlers)) {
          for (const [key, click] of Object.entries(props(handlers))) add(node, "menu binding", { click }, key, "", name);
        } else add(node, "menu binding", { click: handlers }, name, "", name);
      }
      if (name.endsWith(".createElement") && /^(button|a|option)$/.test(arg)) add(node, arg);
      if (/\.(?:filter|sort|toSorted)$/.test(name) && /action|menu|toolbar|placement|visible|hidden|pinned/i.test(compact(node)))
        filters.push(name + ":" + node.arguments.map(compact).join(","));
      if (name === "resolveConversationHeaderPlacements") filters.push(name + ":" + ref(node.arguments[1]));
      if (name.endsWith(".concat") && /ordered|sorted|\.sort\(|placement/i.test(compact(node.expression)))
        for (const item of node.arguments) add(item, "after ordering", {}, target(item));
    }
    ts.forEachChild(node, visit);
    // Count a placed text span only if no nested mark claimed its placement.
    if (rows && jsx(node) && ref(opening(node).tagName) === "span") {
      const fields = props(node);
      const placement = fields["data-ui-placement"] ?? fields.placementId;
      if (placement && !claimedPlacements.has(placement)) add(node, "mount", fields, "", "span");
    }
  }
  visit(source);
  return { entries, filters };
}

function analyze(path, text, config, optional) {
  const offers = new Set();
  const { container = { shellHeaders: {} }, builders = { menu: [], arrays: {} }, bindings: display = {} } = config;
  const host = path === container.path;
  const source = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true);
  const error = source.parseDiagnostics[0];
  const line = node => source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
  if (error) throw new Error(`${path}:${source.getLineAndCharacterOfPosition(error.start).line + 1}: ${error.messageText}`);
  const { imports, exports, stars, functions } = bindings(source);
  const components = Object.create(null), supplied = [];
  function tag(node) {
    const local = ref(opening(node).tagName);
    const imported = imports[local]?.[1];
    return imported && imported !== "default" ? imported : local;
  }
  const transparent = name => /^(React\.)?(Suspense|Fragment)$/.test(name);

  function collect(body, slots, array) {
    const { values, writes, returns, projected } = scope(body, builders.offers);
    const entries = [], resolving = new Set();
    const roots = new Set([...builders.menu, builders.offers]);
    function walk(node, guarded = false, surface = "") {
      node = unwrap(node);
      if (!node) return;
      const next = (child, conditional = guarded) => walk(child, conditional, surface);
      if (ts.isConditionalExpression(node)) {
        next(node.whenTrue, true);
        next(node.whenFalse, true);
      } else if (branch(node)) {
        next(node.right, true);
      } else if (ts.isIdentifier(node)) {
        if (slots && surface && node.text === builders.offers) {
          entries.push({ surface, name: "action", id: "unfiltered offers", guarded, line: line(node) });
        } else if (!slots || !surface || !roots.has(node.text)) variable(node.text, guarded, surface);
      } else if (ts.isArrayLiteralExpression(node)) {
        node.elements.forEach(item => next(item));
      } else if (ts.isSpreadElement(node)) {
        next(node.expression);
      } else if (surface && ts.isCallExpression(node) && node.expression.name?.text === "concat") {
        next(node.expression.expression);
        node.arguments.forEach(item => next(item));
      } else if (ts.isCallExpression(node) && ["map", "flatMap"].includes(node.expression.name?.text)) {
        const callback = node.arguments[0];
        if (callback && functionNode(callback)) {
          for (const [result, condition] of scope(callback.body).returns) next(result, guarded || condition);
        }
      } else if (surface === "overflow" && ts.isCallExpression(node) && ts.isIdentifier(node.expression) &&
                 (ts.isArrayLiteralExpression(node.parent) || ts.isCallExpression(node.parent))) {
        entries.push({ surface, name: "action", id: `factory=${ref(node.expression)}`, guarded, line: line(node) });
      } else if (surface && ts.isObjectLiteralExpression(node)) {
        const fields = props(node);
        if (surface === "panel") {
          walk(fields.openPage, guarded, "panel launcher");
          for (const field of ["lead", "beside", "eyebrow"]) walk(fields[field], guarded, "toolbar");
          walk(fields.items, guarded, "overflow");
          return;
        }
        const id = key(fields, ["id", "key", "placementId"]);
        const offer = projected && surface === "offers" && fields.id && ts.isIdentifier(fields.id) ? imports[fields.id.text] : null;
        if (offer) offers.add(node);
        if (id || fields.onSelect || fields.onClick) entries.push({ surface, name: "action", id, offer, guarded,
          target: operation(fields), condition: visibility(node), line: line(node) });
      } else if (ts.isJsxFragment(node)) {
        node.children.forEach(child => next(child));
      } else if (jsx(node)) {
        const name = tag(node), fields = props(node);
        const local = ref(opening(node).tagName);
        const knownHost = name === "ChatView" || name === container.component;
        const suppliedProps = fields.headerActions || fields.actions || fields.panel;
        const embedded = fields.embedded;
        const hidden = (name === "ChatView" || fields.headerActions) && embedded &&
          (ts.isJsxAttribute(embedded.parent) || embedded.kind === ts.SyntaxKind.TrueKeyword);
        if (!slots && !hidden && (knownHost ? imports[local] || host : imports[local] && suppliedProps)) {
          const start = entries.length;
          if (!fields.panel || !ts.isObjectLiteralExpression(fields.panel)) {
            walk(fields.headerActions ?? fields.actions);
          }
          walk(fields.panel, false, "panel");
          if (entries.length > start) supplied.push({ local, mounts: entries.splice(start) });
        }
        // The host guard resolves supplied props by import path. Keep unrelated components as mounts.
        if (!slots && knownHost && (imports[local] || host)) return;
        if (independent(name) && surface !== "panel launcher") return;
        const interactive = controls.has(name) || /^(a|input|select|textarea)$/.test(name) || !!fields.onClick;
        const children = node.children ?? [];
        let mount;
        if (!transparent(name) && (interactive || /^[A-Z]/.test(name))) {
          const id = key(fields, ["data-ui-placement", "placementId", "id", "key"]);
          const primitive = controls.has(name) || [display.menu, display.toolbar, display.shell].includes(name);
          mount = { name, local, id, target: operation(fields), condition: visibility(node), hint: key(fields, ["testId", "data-testid"]), interactive, primitive, guarded, bucket: surface || "toolbar", line: line(node) };
          entries.push(mount);
        }
        if (name === display.shell) next(fields.end);
        if (name === display.toolbar) {
          walk(fields.actions ?? fields.action, guarded, "toolbar actions");
          return;
        }
        if (independent(name)) return;
        if (name === display.menu) walk(fields.items, guarded, "overflow");
        if (transparent(name)) next(fields.fallback, true);
        const start = entries.length;
        if (name === display.menu) children.forEach(child => walk(child, guarded, "overflow"));
        else if (!controls.has(name)) children.forEach(child => next(child));
        if (mount) mount.wrapper = entries.length > start;
      }
    }
    function variable(name, guarded, surface) {
      if (resolving.has(name)) return;
      resolving.add(name);
      walk(values.get(name), guarded, surface);
      for (const [arg, conditional] of writes.get(name) ?? []) walk(arg, guarded || conditional, surface);
      resolving.delete(name);
    }
    if (array) {
      variable(array, false, "actions");
    } else if (slots) {
      for (const root of slots) {
        let guarded = returns.some(([result, condition]) => condition && result &&
          result.pos <= root.pos && root.end <= result.end);
        for (let parent = root.parent; parent && parent !== body; parent = parent.parent) {
          if (branch(parent) || ts.isConditionalExpression(parent)) guarded = true;
        }
        walk(root, guarded);
      }
      if (host) {
        for (const name of roots) variable(name, false, name === builders.offers ? "offers" : "overflow");
      }
    } else {
      for (const [result, guarded] of returns) walk(result, guarded);
    }
    return entries;
  }

  let slot;
  const headerOwner = host ? container.component : container.shellHeaders[path];
  if (headerOwner) {
    const owner = functions.get(headerOwner);
    const headers = new Set();
    let bound = false;
    function find(node) {
      if (jsx(node) && independent(tag(node))) return;
      if (jsx(node) && tag(node) === container.element) headers.add(node);
      if (jsx(node) && (host ? tag(node) === display.toolbar && props(node).actions : tag(node) === display.shell)) {
        bound = !!ts.findAncestor(node, parent => headers.has(parent)) || bound;
      }
      ts.forEachChild(node, find);
    }
    if (owner) find(owner.body);
    if (!bound && !optional) throw new Error(`${path}: header action slot not found in ${headerOwner}`);
    slot = owner ? collect(owner.body, headers) : [];
  }
  for (const [name, component] of functions) {
    if ((name === "default" || /^[A-Z]/.test(name)) && component.body) components[name] = collect(component.body);
  }
  for (const [name, array] of Object.entries(builders.arrays[path] ?? {})) {
    const builder = functions.get(name);
    if (!builder && optional) continue;
    if (!builder) throw new Error(`${path}: missing action builder ${name}`);
    components[name] = collect(builder.body, null, array);
  }
  let registered;
  if (path === display.placements)
    registered = placementBinding(source, "conversationHeaderPlacementBinding", "core/conversation.header");
  if (path === config.sidebarPlacements)
    registered = placementBinding(source, "sidebarConversationsPlacementBinding", "core/navigation.sidebar-conversations");
  if (path === config.chromePlacements) registered = bannerSwitches(source, functions);
  return { imports, exports, stars, components, slot, supplied, registered,
    ...discover(source, imports, line, offers, config.rowHosts?.[path], config.bannerHosts?.[path]) };
}

for await (const line of createInterface({ input: process.stdin })) {
  try {
    if (version && ts.version !== version) throw new Error(`Expected TypeScript ${version}, found ${ts.version}; reinstall in the trusted web directory`);
    const { config, files, optional } = JSON.parse(line);
    const summaries = Object.entries(files).map(([path, text]) => [path, analyze(path, text, config, optional)]);
    console.log(JSON.stringify({ files: Object.fromEntries(summaries) }));
  } catch (error) {
    console.log(JSON.stringify({ error: error.message }));
  }
}
